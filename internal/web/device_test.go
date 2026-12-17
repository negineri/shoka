package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/negineri/shoka/internal/device"
)

func TestDeviceApproveIssuesAppPassword(t *testing.T) {
	fx := setup(t)
	deviceCode, userCode, _, err := fx.dev.Start("Quest <Reader>")
	if err != nil {
		t.Fatal(err)
	}

	// 確認画面 (URL のコードは小文字・区切りなしでもよい)
	code, body := fx.get(t, "/device?code="+strings.ToLower(userCode))
	if code != 200 || !strings.Contains(body, "この端末を接続しますか") || !strings.Contains(body, device.FormatUserCode(userCode)) {
		t.Fatalf("confirm page: %d %s", code, body)
	}
	if strings.Contains(body, "Quest <Reader>") {
		t.Error("client name not escaped")
	}

	// CSRF なしの承認は拒否
	if code, _ := fx.post(t, "/device/approve", url.Values{"code": {userCode}, "csrf": {"bad"}}); code != 403 {
		t.Errorf("approve without csrf: %d", code)
	}

	code, body = fx.post(t, "/device/approve", url.Values{"code": {device.FormatUserCode(userCode)}})
	if code != 200 || !strings.Contains(body, "接続しました") {
		t.Fatalf("approve: %d %s", code, body)
	}

	cred, err := fx.dev.Poll(deviceCode)
	if err != nil {
		t.Fatal(err)
	}
	if cred.Username != "alice" {
		t.Errorf("username = %q", cred.Username)
	}
	if _, err := fx.as.VerifyAppPassword(context.Background(), "alice", cred.Password); err != nil {
		t.Errorf("issued password does not verify: %v", err)
	}
	list, _ := fx.as.ListAppPasswords(context.Background(), fx.user.ID)
	if len(list) != 1 || !strings.HasSuffix(list[0].Name, "(コードで接続)") {
		t.Errorf("app passwords = %+v", list)
	}

	// 2 回目の承認はできない
	if code, _ := fx.post(t, "/device/approve", url.Values{"code": {userCode}}); code != 404 {
		t.Errorf("second approve: %d", code)
	}
}

func TestDeviceDeny(t *testing.T) {
	fx := setup(t)
	deviceCode, userCode, _, _ := fx.dev.Start("Quest")
	code, body := fx.post(t, "/device/deny", url.Values{"code": {userCode}})
	if code != 200 || !strings.Contains(body, "拒否しました") {
		t.Fatalf("deny: %d", code)
	}
	if _, err := fx.dev.Poll(deviceCode); !errors.Is(err, device.ErrDenied) {
		t.Errorf("poll after deny: %v", err)
	}
	list, _ := fx.as.ListAppPasswords(context.Background(), fx.user.ID)
	if len(list) != 0 {
		t.Errorf("password issued on deny")
	}
}

func TestDeviceUnknownCodeIsRateLimited(t *testing.T) {
	fx := setup(t)
	for range 3 {
		if code, _ := fx.post(t, "/device", url.Values{"code": {"BBBB-BBBB"}}); code != 404 {
			t.Fatalf("unknown code: %d", code)
		}
	}
	if code, _ := fx.post(t, "/device", url.Values{"code": {"BBBB-BBBB"}}); code != http.StatusTooManyRequests {
		t.Errorf("after misses: %d", code)
	}
}

func TestDeviceApproveDenyAreRateLimited(t *testing.T) {
	fx := setup(t)
	_, userCode, _, _ := fx.dev.Start("Quest")
	for _, p := range []string{"/device/approve", "/device/deny", "/device/approve"} {
		if code, _ := fx.post(t, p, url.Values{"code": {"BBBB-BBBB"}}); code != 404 {
			t.Fatalf("%s unknown code: %d", p, code)
		}
	}
	// 制限中は正しいコードでも承認できない
	if code, _ := fx.post(t, "/device/approve", url.Values{"code": {userCode}}); code != http.StatusTooManyRequests {
		t.Errorf("approve while limited: %d", code)
	}
	if code, _ := fx.post(t, "/device/deny", url.Values{"code": {userCode}}); code != http.StatusTooManyRequests {
		t.Errorf("deny while limited: %d", code)
	}
}

func TestDeviceLoginRedirectKeepsCode(t *testing.T) {
	fx := setup(t)
	res, err := http.Get(fx.srv.URL + "/device?code=ABCD-EFGH")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Request.URL.Path != "/login" || res.Request.URL.Query().Get("next") != "/device?code=ABCD-EFGH" {
		t.Fatalf("redirected to %s", res.Request.URL)
	}
	// ログイン済みなら next に戻すが、外部への next は / にする
	noFollow := *fx.client
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for next, want := range map[string]string{
		"%2F%2Fevil.example":            "/",
		"https%3A%2F%2Fevil.example%2F": "/",
		"%2Fdevice%3Fcode%3DABCD-EFGH":  "/device?code=ABCD-EFGH",
	} {
		r, err := noFollow.Get(fx.srv.URL + "/login?next=" + next)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		if r.StatusCode != http.StatusFound || r.Header.Get("Location") != want {
			t.Errorf("next=%s: %d Location=%q, want %q", next, r.StatusCode, r.Header.Get("Location"), want)
		}
	}
	res, err = http.Get(fx.srv.URL + "/login?next=%2Fdevice%3Fcode%3DABCD-EFGH")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	buf := new(strings.Builder)
	_, _ = io.Copy(buf, res.Body)
	if !strings.Contains(buf.String(), `/auth/login?next=%2Fdevice%3Fcode%3DABCD-EFGH`) {
		t.Errorf("login link does not carry next: %s", buf.String())
	}
}
