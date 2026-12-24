package opds

import (
	"net/http"
	"strings"
	"testing"

	"github.com/negineri/shoka/internal/cors"
)

const testOrigin = "https://reader.example.com"

func (fx *fixture) do(t *testing.T, method, user, p string, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(method, fx.srv.URL+p, nil)
	if user != "" {
		req.SetBasicAuth(user, fx.pw[user])
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func TestCORSPreflight(t *testing.T) {
	fx := setupWithCORS(t, &cors.Policy{Origins: []string{testOrigin}})

	for _, p := range []string{"/opds", "/opds/", "/opds/all", "/opds/books/" + fx.books["alice"] + "/file"} {
		res := fx.do(t, "OPTIONS", "", p, "Origin", testOrigin,
			"Access-Control-Request-Method", "GET", "Access-Control-Request-Headers", "authorization,range")
		if res.StatusCode != http.StatusNoContent {
			t.Fatalf("%s: preflight status %d", p, res.StatusCode)
		}
		h := res.Header
		if h.Get("Access-Control-Allow-Origin") != testOrigin {
			t.Errorf("%s: Allow-Origin = %q", p, h.Get("Access-Control-Allow-Origin"))
		}
		if !strings.Contains(h.Get("Access-Control-Allow-Headers"), "Authorization") ||
			!strings.Contains(h.Get("Access-Control-Allow-Headers"), "Range") {
			t.Errorf("%s: Allow-Headers = %q", p, h.Get("Access-Control-Allow-Headers"))
		}
		if !strings.Contains(h.Get("Access-Control-Allow-Methods"), "GET") || h.Get("Access-Control-Max-Age") == "" {
			t.Errorf("%s: preflight headers = %v", p, h)
		}
		if h.Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("%s: Allow-Credentials must not be set", p)
		}
	}

	// 許可していないオリジン・メソッドには CORS ヘッダーを付けない。
	for _, hdr := range [][]string{
		{"Origin", "https://evil.example.com", "Access-Control-Request-Method", "GET"},
		{"Origin", testOrigin, "Access-Control-Request-Method", "POST"},
		{"Origin", testOrigin},
	} {
		res := fx.do(t, "OPTIONS", "", "/opds", hdr...)
		if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("%v: status %d, Allow-Origin %q", hdr, res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
		}
	}
	// OPTIONS は /opds 配下だけ。
	if res := fx.do(t, "OPTIONS", "", "/opdsx", "Origin", testOrigin, "Access-Control-Request-Method", "GET"); res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("/opdsx must not answer preflight")
	}
}

func TestCORSActualRequests(t *testing.T) {
	fx := setupWithCORS(t, &cors.Policy{Origins: []string{testOrigin}})

	res := fx.get(t, "alice", "/opds", "Origin", testOrigin)
	if res.StatusCode != 200 || res.Header.Get("Access-Control-Allow-Origin") != testOrigin {
		t.Fatalf("status %d, Allow-Origin %q", res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
	}
	if !strings.Contains(res.Header.Get("Access-Control-Expose-Headers"), "Content-Disposition") {
		t.Errorf("Expose-Headers = %q", res.Header.Get("Access-Control-Expose-Headers"))
	}
	if !strings.Contains(strings.Join(res.Header.Values("Vary"), ","), "Origin") {
		t.Errorf("Vary = %v", res.Header.Values("Vary"))
	}

	// 認証失敗の 401 にも付ける (ブラウザ側でステータスを読めるように)。
	res = fx.get(t, "", "/opds/all", "Origin", testOrigin)
	if res.StatusCode != 401 || res.Header.Get("Access-Control-Allow-Origin") != testOrigin {
		t.Errorf("401: status %d, Allow-Origin %q", res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
	}

	// Range 付きのダウンロード。
	res = fx.get(t, "alice", "/opds/books/"+fx.books["alice"]+"/file", "Origin", testOrigin, "Range", "bytes=0-9")
	if res.StatusCode != http.StatusPartialContent || res.Header.Get("Access-Control-Allow-Origin") != testOrigin {
		t.Errorf("range: status %d, Allow-Origin %q", res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
	}

	// 許可していないオリジンには付けない。
	res = fx.get(t, "alice", "/opds", "Origin", "https://evil.example.com")
	if res.StatusCode != 200 || res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("evil: status %d, Allow-Origin %q", res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
	}
}

func TestCORSDisabled(t *testing.T) {
	fx := setup(t)
	res := fx.get(t, "alice", "/opds", "Origin", testOrigin)
	if res.Header.Get("Access-Control-Allow-Origin") != "" || res.Header.Get("Vary") != "" {
		t.Errorf("CORS headers set while disabled: %v", res.Header)
	}
	if res := fx.do(t, "OPTIONS", "", "/opds", "Origin", testOrigin, "Access-Control-Request-Method", "GET"); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("OPTIONS while disabled: status %d", res.StatusCode)
	}
}
