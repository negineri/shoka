package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/crypto"
	"github.com/negineri/shoka/internal/db"
	"github.com/negineri/shoka/internal/device"
	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/smbfs"
)

type fixture struct {
	srv    *httptest.Server
	client *http.Client
	csrf   string
	as     *auth.Store
	lib    *library.Service
	user   *auth.User
	dev    *device.Store
}

func setup(t *testing.T) *fixture {
	t.Helper()
	libDir := t.TempDir()
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	box, _ := crypto.New(bytes.Repeat([]byte{3}, 32))
	lib, _ := library.NewService(library.Options{Store: library.NewStore(d), Box: box, DataDir: t.TempDir(),
		Dial: func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) {
			// テスト用: ホスト "nas" のみ接続でき、パスワード "secret" 以外は拒否する。
			if c.Host != "nas" || c.Password != "secret" {
				return nil, errors.New("connection refused")
			}
			return smbfs.LocalFS{Root: libDir}, nil
		}})
	as := auth.NewStore(d)
	sessions := &auth.Sessions{Store: as, TTL: time.Hour}
	logger := slog.New(slog.DiscardHandler)
	h := &Handler{Auth: as, Lib: lib, Sessions: sessions, BaseURL: "https://opds.example.com", Logger: logger,
		OIDC:    &auth.OIDC{Store: as, Sessions: sessions, Box: box, Logger: logger},
		Devices: device.NewStore(), DeviceLimiter: auth.NewRateLimiter(3, time.Minute)}
	mux := http.NewServeMux()
	if err := h.Register(mux); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(SecurityHeaders(mux))
	t.Cleanup(srv.Close)

	u, _ := as.UpsertUser(ctx, "sub", "a@example.com", "Alice", "alice")
	tok, _ := as.CreateSession(ctx, u.ID, time.Hour)
	sess, _ := as.GetSession(ctx, tok)
	jar, _ := cookiejar.New(nil)
	su, _ := url.Parse(srv.URL)
	jar.SetCookies(su, []*http.Cookie{{Name: auth.SessionCookieName, Value: tok}})
	return &fixture{srv: srv, client: &http.Client{Jar: jar}, csrf: sess.CSRF, as: as, lib: lib, user: u, dev: h.Devices}
}

func (fx *fixture) get(t *testing.T, p string) (int, string) {
	t.Helper()
	res, err := fx.client.Get(fx.srv.URL + p)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func (fx *fixture) post(t *testing.T, p string, v url.Values) (int, string) {
	t.Helper()
	if v == nil {
		v = url.Values{}
	}
	if !v.Has("csrf") {
		v.Set("csrf", fx.csrf)
	}
	res, err := fx.client.PostForm(fx.srv.URL+p, v)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestPagesRequireLogin(t *testing.T) {
	fx := setup(t)
	res, err := http.Get(fx.srv.URL + "/settings/sources")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Request.URL.Path != "/login" {
		t.Errorf("redirected to %s", res.Request.URL.Path)
	}
	if res.Header.Get("Content-Security-Policy") == "" {
		t.Error("CSP header missing")
	}
}

func TestHomeAndAppPasswords(t *testing.T) {
	fx := setup(t)
	code, body := fx.get(t, "/")
	if code != 200 || !strings.Contains(body, "https://opds.example.com/opds") || !strings.Contains(body, "alice") {
		t.Fatalf("home: %d", code)
	}
	for _, want := range []string{`data-opds-base="https://opds.example.com/opds"`, `name="pseQuality"`, `name="pseFormats"`, `value="low"`, `value="webp"`} {
		if !strings.Contains(body, want) {
			t.Errorf("home missing %s", want)
		}
	}
	code, body = fx.post(t, "/settings/app-passwords", url.Values{"name": {"iPad <b>"}})
	if code != 200 {
		t.Fatalf("create: %d %s", code, body)
	}
	pw := regexp.MustCompile(`[a-z2-7]{4}(-[a-z2-7]{4}){7}`).FindString(body)
	if pw == "" {
		t.Fatal("password not shown")
	}
	if strings.Contains(body, "iPad <b>") {
		t.Error("name not escaped")
	}
	if _, err := fx.as.VerifyAppPassword(context.Background(), "alice", pw); err != nil {
		t.Errorf("issued password does not verify: %v", err)
	}
	if code, _ := fx.post(t, "/settings/app-passwords", url.Values{"name": {"x"}, "csrf": {"bad"}}); code != 403 {
		t.Errorf("bad csrf: %d", code)
	}
	list, _ := fx.as.ListAppPasswords(context.Background(), fx.user.ID)
	code, body = fx.post(t, "/settings/app-passwords/"+strconv.FormatInt(list[0].ID, 10)+"/revoke", nil)
	if code != 200 || !strings.Contains(body, "失効させました") {
		t.Errorf("revoke: %d", code)
	}
	if _, body := fx.get(t, "/settings/app-passwords"); strings.Contains(body, pw) {
		t.Error("password shown again")
	}
}

func TestSourceLifecycle(t *testing.T) {
	ctx := context.Background()
	fx := setup(t)
	form := func(kv ...string) url.Values {
		v := url.Values{"name": {"NAS"}, "host": {"nas"}, "port": {"445"}, "share": {"books"},
			"base_path": {"ebooks/"}, "smb_user": {"u"}, "password": {"secret"}, "enabled": {"1"}}
		for i := 0; i+1 < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return v
	}
	if code, body := fx.post(t, "/settings/sources", form("base_path", "../etc")); code != 400 || !strings.Contains(body, "..") {
		t.Errorf("invalid base path: %d", code)
	}
	if code, body := fx.post(t, "/settings/sources", form("share", `books\sub`)); code != 400 || !strings.Contains(body, "共有名") {
		t.Errorf("invalid share: %d", code)
	}
	if code, body := fx.post(t, "/settings/sources", form("password", "wrong")); code != 400 || !strings.Contains(body, "接続できませんでした") {
		t.Errorf("connection test: %d", code)
	}
	if srcs, _ := fx.lib.ListSources(ctx, fx.user.ID); len(srcs) != 0 {
		t.Fatalf("sources created on failure: %d", len(srcs))
	}

	code, body := fx.post(t, "/settings/sources", form())
	if code != 200 || !strings.Contains(body, "ソースを保存しました") {
		t.Fatalf("create: %d", code)
	}
	srcs, _ := fx.lib.ListSources(ctx, fx.user.ID)
	if len(srcs) != 1 || srcs[0].BasePath != "ebooks" {
		t.Fatalf("sources = %+v", srcs)
	}
	id := strconv.FormatInt(srcs[0].ID, 10)

	code, body = fx.get(t, "/settings/sources/"+id)
	if code != 200 || strings.Contains(body, "secret") || !strings.Contains(body, `value="nas"`) {
		t.Errorf("edit page: %d", code)
	}
	// パスワード空欄の更新は既存パスワードで接続テストする。
	if code, body := fx.post(t, "/settings/sources/"+id, form("password", "", "name", "Renamed")); code != 200 || !strings.Contains(body, "Renamed") {
		t.Errorf("update: %d", code)
	}
	src, _ := fx.lib.GetSource(ctx, fx.user.ID, srcs[0].ID)
	if cfg, _ := fx.lib.SMBConfig(src); cfg.Password != "secret" {
		t.Errorf("password changed: %q", cfg.Password)
	}

	// 他ユーザーのソースは操作できない。
	other, _ := fx.as.UpsertUser(ctx, "sub-other", "", "", "other")
	oid, _ := fx.lib.CreateSource(ctx, &library.Source{UserID: other.ID, Name: "o", Host: "nas", Share: "s", SMBUser: "u"})
	for _, p := range []string{"/settings/sources/%d", "/settings/sources/%d/scan", "/settings/sources/%d/delete"} {
		if code, _ := fx.post(t, fmt.Sprintf(p, oid), form()); code != 404 {
			t.Errorf("POST %s on other user's source: %d", p, code)
		}
	}

	for fx.lib.IsScanning(srcs[0].ID) {
		time.Sleep(10 * time.Millisecond)
	}
	if code, body := fx.post(t, "/settings/sources/"+id+"/delete", nil); code != 200 || !strings.Contains(body, "削除しました") {
		t.Errorf("delete: %d", code)
	}
}

func TestSourcesLocationFormat(t *testing.T) {
	ctx := context.Background()
	fx := setup(t)
	if _, err := fx.lib.CreateSource(ctx, &library.Source{
		UserID: fx.user.ID, Name: "Root", Host: "nas.example.com", Port: 445, Share: "books", SMBUser: "u", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.lib.CreateSource(ctx, &library.Source{
		UserID: fx.user.ID, Name: "Nested", Host: "nas.example.com", Port: 445, Share: "books", BasePath: "vera/epub", SMBUser: "u", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	code, body := fx.get(t, "/settings/sources")
	if code != 200 {
		t.Fatalf("GET /settings/sources: %d", code)
	}
	for _, want := range []string{
		"<code>smb://nas.example.com/books</code>",
		"<code>smb://nas.example.com/books/vera/epub</code>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sources page missing %s", want)
		}
	}
	if strings.Contains(body, `\\nas.example.com`) {
		t.Error("sources page still contains UNC backslash path")
	}
}

func TestForceRescanAndStatusAPI(t *testing.T) {
	ctx := context.Background()
	fx := setup(t)
	id, err := fx.lib.CreateSource(ctx, &library.Source{
		UserID: fx.user.ID, Name: "NAS", Host: "nas", Port: 445, Share: "books", SMBUser: "u", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	enc, err := fx.lib.SealPassword(id, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.lib.SetSourcePassword(ctx, fx.user.ID, id, enc); err != nil {
		t.Fatal(err)
	}

	code, body := fx.get(t, "/settings/sources")
	if code != 200 {
		t.Fatalf("GET /settings/sources: %d", code)
	}
	for _, want := range []string{"再スキャン", "強制再スキャン", `data-poll-sources="/settings/sources/status"`} {
		if !strings.Contains(body, want) {
			t.Errorf("sources page missing %q", want)
		}
	}

	idStr := strconv.FormatInt(id, 10)
	code, body = fx.post(t, "/settings/sources/"+idStr+"/scan", url.Values{"force": {"1"}})
	if code != 200 || !strings.Contains(body, "強制再スキャンを開始しました") {
		t.Fatalf("force scan: code=%d body=%s", code, body)
	}
	for fx.lib.IsScanning(id) {
		time.Sleep(10 * time.Millisecond)
	}

	code, statusBody := fx.get(t, "/settings/sources/status")
	if code != 200 {
		t.Fatalf("GET /settings/sources/status: %d", code)
	}
	var statuses []sourceStatusJSON
	if err := json.Unmarshal([]byte(statusBody), &statuses); err != nil {
		t.Fatalf("unmarshal status: %v (%s)", err, statusBody)
	}
	if len(statuses) != 1 || statuses[0].ID != id || statuses[0].Scanning || !strings.HasPrefix(statuses[0].LastScanStatus, "ok:") {
		t.Errorf("unexpected statuses = %+v", statuses)
	}
}
