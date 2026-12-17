// Package web はブラウザ向けの管理画面 (ログイン、アプリパスワード、ソース管理) を提供する。
package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/device"
	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/smbfs"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static
var staticFS embed.FS

// Handler は管理画面のハンドラ群。
type Handler struct {
	Auth     *auth.Store
	Lib      *library.Service
	Sessions *auth.Sessions
	OIDC     *auth.OIDC
	BaseURL  string
	Logger   *slog.Logger
	// Devices がある場合、コードで端末を接続する画面 (/device) を有効にする。
	Devices *device.Store
	// DeviceLimiter はユーザー毎のコード入力ミスを制限する。
	DeviceLimiter *auth.RateLimiter

	pages map[string]*template.Template
}

var jst = time.FixedZone("JST", 9*60*60)

func fmtTime(v any) string {
	switch t := v.(type) {
	case time.Time:
		return t.In(jst).Format("2006-01-02 15:04")
	case *time.Time:
		if t == nil {
			return ""
		}
		return t.In(jst).Format("2006-01-02 15:04")
	}
	return ""
}

func (h *Handler) parse() error {
	h.pages = map[string]*template.Template{}
	for _, name := range []string{"login", "home", "app_passwords", "sources", "source_form", "device"} {
		t, err := template.New(name).Funcs(template.FuncMap{"fmtTime": fmtTime}).
			ParseFS(templateFS, "templates/layout.html", "templates/"+name+".html")
		if err != nil {
			return fmt.Errorf("parse template %s: %w", name, err)
		}
		h.pages[name] = t
	}
	return nil
}

// Register は mux に管理画面のルートを登録する。
func (h *Handler) Register(mux *http.ServeMux) error {
	if err := h.parse(); err != nil {
		return err
	}
	static, _ := fs.Sub(staticFS, "static")
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))

	mux.HandleFunc("GET /login", h.login)
	mux.HandleFunc("GET /login/done", h.loginDone)
	mux.HandleFunc("GET /auth/login", h.OIDC.Login)
	mux.HandleFunc("GET /auth/callback", h.OIDC.Callback)

	authed := map[string]http.HandlerFunc{
		"GET /{$}":                                 h.home,
		"POST /logout":                             h.OIDC.Logout,
		"GET /settings/app-passwords":              h.appPasswords,
		"POST /settings/app-passwords":             h.createAppPassword,
		"POST /settings/app-passwords/{id}/revoke": h.revokeAppPassword,
		"GET /settings/sources":                    h.sources,
		"GET /settings/sources/status":             h.sourcesStatus,
		"GET /settings/sources/new":                h.newSource,
		"POST /settings/sources":                   h.saveSource,
		"GET /settings/sources/{id}":               h.editSource,
		"POST /settings/sources/{id}":              h.saveSource,
		"POST /settings/sources/{id}/delete":       h.deleteSource,
		"POST /settings/sources/{id}/scan":         h.scanSource,
	}
	if h.Devices != nil {
		authed["GET /device"] = h.deviceForm
		authed["POST /device"] = h.deviceSubmit
		authed["POST /device/approve"] = h.deviceApprove
		authed["POST /device/deny"] = h.deviceDeny
	}
	for pattern, fn := range authed {
		mux.Handle(pattern, h.Sessions.Require(fn))
	}
	return nil
}

type pageData struct {
	User  *auth.User
	CSRF  string
	Flash string
	Error string
	Data  any
}

// フラッシュメッセージは固定文言のキーで受け渡し、任意文字列を反映しない。
var flashes = map[string]string{
	"revoked":            "アプリパスワードを失効させました。",
	"source-saved":       "ソースを保存しました。バックグラウンドでスキャンを開始しました。",
	"source-deleted":     "ソースを削除しました。",
	"scan-started":       "スキャンを開始しました。",
	"force-scan-started": "強制再スキャンを開始しました。",
	"scan-running":       "このソースは既にスキャン中です。",
}

func (h *Handler) render(w http.ResponseWriter, r *http.Request, status int, name string, d pageData) {
	if s := auth.SessionFrom(r.Context()); s != nil {
		d.User, d.CSRF = s.User, s.CSRF
	}
	if d.Flash == "" {
		d.Flash = flashes[r.URL.Query().Get("msg")]
	}
	var buf bytes.Buffer
	if err := h.pages[name].ExecuteTemplate(&buf, "layout", d); err != nil {
		h.Logger.Error("render", "page", name, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, library.ErrNotFound) || errors.Is(err, auth.ErrNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h.Logger.Error("web", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	next := auth.SafeNext(r.URL.Query().Get("next"))
	if c, err := r.Cookie(auth.SessionCookieName); err == nil {
		if _, err := h.Auth.GetSession(r.Context(), c.Value); err == nil {
			http.Redirect(w, r, next, http.StatusFound) //nolint:gosec // next は SafeNext で自サーバー内のパスに限定済み
			return
		}
	}
	loginURL := "/auth/login"
	if next != "/" {
		loginURL += "?next=" + url.QueryEscape(next)
	}
	h.render(w, r, http.StatusOK, "login", pageData{Data: map[string]any{"LoginURL": loginURL}})
}

func (h *Handler) loginDone(w http.ResponseWriter, r *http.Request) {
	h.render(w, r, http.StatusOK, "login", pageData{Data: map[string]any{"LoginURL": "/auth/login", "LoggedOut": true}})
}

func (h *Handler) home(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	srcs, err := h.Lib.ListSources(r.Context(), u.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	count := 0
	for _, s := range srcs {
		count += s.BookCount
	}
	h.render(w, r, http.StatusOK, "home", pageData{Data: map[string]any{
		"OPDSURL": h.BaseURL + "/opds", "Sources": srcs, "BookCount": count,
	}})
}

func (h *Handler) appPasswordsPage(w http.ResponseWriter, r *http.Request, status int, newPassword, errMsg string) {
	u := auth.UserFrom(r.Context())
	list, err := h.Auth.ListAppPasswords(r.Context(), u.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.render(w, r, status, "app_passwords", pageData{Error: errMsg, Data: map[string]any{
		"Passwords": list, "NewPassword": newPassword, "OPDSURL": h.BaseURL + "/opds",
	}})
}

func (h *Handler) appPasswords(w http.ResponseWriter, r *http.Request) {
	h.appPasswordsPage(w, r, http.StatusOK, "", "")
}

func (h *Handler) createAppPassword(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	pw, err := h.Auth.CreateAppPassword(r.Context(), u.ID, r.PostFormValue("name"))
	if err != nil {
		h.appPasswordsPage(w, r, http.StatusBadRequest, "", "アプリパスワードを発行できませんでした: "+err.Error())
		return
	}
	h.Logger.Info("app password created", "user", u.ID)
	// 平文はこのレスポンスでのみ表示する (リダイレクトしない)。
	h.appPasswordsPage(w, r, http.StatusOK, pw, "")
}

func (h *Handler) revokeAppPassword(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := h.Auth.RevokeAppPassword(r.Context(), u.ID, id); err != nil {
		h.fail(w, err)
		return
	}
	h.Logger.Info("app password revoked", "user", u.ID, "id", id)
	http.Redirect(w, r, "/settings/app-passwords?msg=revoked", http.StatusSeeOther)
}

func (h *Handler) sources(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	srcs, err := h.Lib.ListSources(r.Context(), u.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	scanning := map[int64]bool{}
	hasScanning := false
	for _, s := range srcs {
		if h.Lib.IsScanning(s.ID) {
			scanning[s.ID] = true
			hasScanning = true
		}
	}
	h.render(w, r, http.StatusOK, "sources", pageData{Data: map[string]any{
		"Sources":     srcs,
		"Scanning":    scanning,
		"HasScanning": hasScanning,
	}})
}

type sourceStatusJSON struct {
	ID             int64  `json:"id"`
	BookCount      int    `json:"bookCount"`
	Scanning       bool   `json:"scanning"`
	LastScanAt     string `json:"lastScanAt"`
	LastScanStatus string `json:"lastScanStatus"`
	LastError      string `json:"lastError"`
}

func (h *Handler) sourcesStatus(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	srcs, err := h.Lib.ListSources(r.Context(), u.ID)
	if err != nil {
		h.fail(w, err)
		return
	}
	out := make([]sourceStatusJSON, 0, len(srcs))
	for _, s := range srcs {
		out = append(out, sourceStatusJSON{
			ID:             s.ID,
			BookCount:      s.BookCount,
			Scanning:       h.Lib.IsScanning(s.ID),
			LastScanAt:     fmtTime(s.LastScanAt),
			LastScanStatus: s.LastScanStatus,
			LastError:      s.LastError,
		})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		h.Logger.Warn("encode sources status", "err", err)
	}
}

type sourceForm struct {
	Name, Host, Share, BasePath, SMBUser, SMBDomain, Password string
	Port                                                      int
	Enabled, SkipTest                                         bool
}

func (h *Handler) renderSourceForm(w http.ResponseWriter, r *http.Request, status int, id int64, f sourceForm, errMsg string) {
	h.render(w, r, status, "source_form", pageData{Error: errMsg, Data: map[string]any{"ID": id, "Form": f}})
}

func (h *Handler) newSource(w http.ResponseWriter, r *http.Request) {
	h.renderSourceForm(w, r, http.StatusOK, 0, sourceForm{Port: 445, Enabled: true}, "")
}

func (h *Handler) editSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s, err := h.Lib.GetSource(r.Context(), u.ID, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	h.renderSourceForm(w, r, http.StatusOK, id, sourceForm{Name: s.Name, Host: s.Host, Port: s.Port, Share: s.Share,
		BasePath: s.BasePath, SMBUser: s.SMBUser, SMBDomain: s.SMBDomain, Enabled: s.Enabled}, "")
}

func parseSourceForm(r *http.Request) (sourceForm, error) {
	f := sourceForm{
		Name:      strings.TrimSpace(r.PostFormValue("name")),
		Host:      strings.TrimSpace(r.PostFormValue("host")),
		Share:     strings.Trim(strings.TrimSpace(r.PostFormValue("share")), `\/`),
		SMBUser:   strings.TrimSpace(r.PostFormValue("smb_user")),
		SMBDomain: strings.TrimSpace(r.PostFormValue("smb_domain")),
		Password:  r.PostFormValue("password"),
		Enabled:   r.PostFormValue("enabled") != "",
		SkipTest:  r.PostFormValue("skip_test") != "",
	}
	var errs []string
	port, err := strconv.Atoi(r.PostFormValue("port"))
	if err != nil || port < 1 || port > 65535 {
		errs = append(errs, "ポート番号が不正です")
		port = 445
	}
	f.Port = port
	bp, err := smbfs.CleanRel(strings.TrimSpace(r.PostFormValue("base_path")))
	if err != nil {
		errs = append(errs, "フォルダに「..」は使えません")
	}
	f.BasePath = bp
	if f.Name == "" || len([]rune(f.Name)) > 64 {
		errs = append(errs, "表示名は 1〜64 文字で入力してください")
	}
	if f.Host == "" || strings.ContainsAny(f.Host, `/\ @`) {
		errs = append(errs, "SMB サーバーが不正です")
	}
	if f.Share == "" || strings.ContainsAny(f.Share, `/\`) {
		errs = append(errs, "共有名が不正です (共有名のみを入力し、フォルダは「共有内のフォルダ」に入力してください)")
	}
	if f.SMBUser == "" {
		errs = append(errs, "ユーザー名を入力してください")
	}
	if len(errs) > 0 {
		return f, errors.New(strings.Join(errs, " / "))
	}
	return f, nil
}

func (h *Handler) saveSource(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := auth.UserFrom(ctx)
	var id int64
	var existing *library.Source
	if v := r.PathValue("id"); v != "" {
		var err error
		if id, err = strconv.ParseInt(v, 10, 64); err != nil {
			http.NotFound(w, r)
			return
		}
		if existing, err = h.Lib.GetSource(ctx, u.ID, id); err != nil {
			h.fail(w, err)
			return
		}
	}
	f, err := parseSourceForm(r)
	if err == nil {
		err = h.Lib.CheckHost(f.Host)
	}
	if err == nil && existing == nil && f.Password == "" {
		err = errors.New("パスワードを入力してください")
	}
	if err != nil {
		f.Password = ""
		h.renderSourceForm(w, r, http.StatusBadRequest, id, f, err.Error())
		return
	}

	password := f.Password
	if password == "" {
		cfg, err := h.Lib.SMBConfig(existing)
		if err != nil {
			h.fail(w, err)
			return
		}
		password = cfg.Password
	}
	if !f.SkipTest {
		tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := h.Lib.TestConnection(tctx, smbfs.Config{Host: f.Host, Port: f.Port, Share: f.Share, BasePath: f.BasePath,
			User: f.SMBUser, Domain: f.SMBDomain, Password: password})
		cancel()
		if err != nil {
			f.Password = ""
			h.renderSourceForm(w, r, http.StatusBadRequest, id, f, "SMB に接続できませんでした: "+err.Error())
			return
		}
	}

	src := &library.Source{ID: id, UserID: u.ID, Name: f.Name, Host: f.Host, Port: f.Port, Share: f.Share,
		BasePath: f.BasePath, SMBUser: f.SMBUser, SMBDomain: f.SMBDomain, Enabled: f.Enabled}
	if existing == nil {
		if id, err = h.Lib.CreateSource(ctx, src); err != nil {
			h.fail(w, err)
			return
		}
		src.ID = id
	} else if err := h.Lib.UpdateSource(ctx, src); err != nil {
		h.fail(w, err)
		return
	}
	if f.Password != "" {
		enc, err := h.Lib.SealPassword(id, f.Password)
		if err == nil {
			err = h.Lib.SetSourcePassword(ctx, u.ID, id, enc)
		}
		if err != nil {
			h.fail(w, err)
			return
		}
	}
	h.Logger.Info("source saved", "user", u.ID, "source", id)
	if saved, err := h.Lib.GetSource(ctx, u.ID, id); err == nil && saved.Enabled {
		h.Lib.TriggerScan(saved)
	}
	http.Redirect(w, r, "/settings/sources?msg=source-saved", http.StatusSeeOther)
}

func (h *Handler) deleteSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := h.Lib.DeleteSourceAndCovers(r.Context(), u.ID, id); err != nil {
		h.fail(w, err)
		return
	}
	h.Logger.Info("source deleted", "user", u.ID, "source", id)
	http.Redirect(w, r, "/settings/sources?msg=source-deleted", http.StatusSeeOther)
}

func (h *Handler) scanSource(w http.ResponseWriter, r *http.Request) {
	u := auth.UserFrom(r.Context())
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	src, err := h.Lib.GetSource(r.Context(), u.ID, id)
	if err != nil {
		h.fail(w, err)
		return
	}
	force := r.PostFormValue("force") == "1"
	msg := "scan-started"
	var started bool
	if force {
		msg = "force-scan-started"
		started = h.Lib.TriggerForceScan(src)
	} else {
		started = h.Lib.TriggerScan(src)
	}
	if !started {
		msg = "scan-running"
	}
	http.Redirect(w, r, "/settings/sources?msg="+msg, http.StatusSeeOther)
}

// SecurityHeaders はブラウザ向けのセキュリティヘッダを付与する。
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := w.Header()
		hd.Set("X-Content-Type-Options", "nosniff")
		hd.Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/opds") {
			hd.Set("X-Frame-Options", "DENY")
			hd.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; frame-ancestors 'none'; form-action 'self'; base-uri 'none'")
		}
		next.ServeHTTP(w, r)
	})
}
