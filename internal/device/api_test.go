package device

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/cors"
)

func newAPI(t *testing.T) (*httptest.Server, *Store) {
	t.Helper()
	s := NewStore()
	s.Interval = 0
	mux := http.NewServeMux()
	(&API{Store: s, BaseURL: "https://shoka.example.com", Limiter: auth.NewRateLimiter(2, time.Minute),
		Logger: slog.New(slog.DiscardHandler)}).Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, s
}

func postForm(t *testing.T, u string, v url.Values) (int, map[string]any) {
	t.Helper()
	res, err := http.PostForm(u, v)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not json: %s", b)
	}
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Error("missing Cache-Control: no-store")
	}
	return res.StatusCode, m
}

func TestAPIFlow(t *testing.T) {
	srv, s := newAPI(t)
	code, m := postForm(t, srv.URL+"/api/device/code", url.Values{"client_name": {"Quest Reader"}})
	if code != 200 {
		t.Fatalf("code: %d %v", code, m)
	}
	uc, _ := m["user_code"].(string)
	if len(uc) != 9 || uc[4] != '-' {
		t.Errorf("user_code %q", uc)
	}
	if m["verification_uri"] != "https://shoka.example.com/device" ||
		m["verification_uri_complete"] != "https://shoka.example.com/device?code="+uc ||
		m["opds_url"] != "https://shoka.example.com/opds" {
		t.Errorf("uris: %v", m)
	}
	dc, _ := m["device_code"].(string)

	code, m = postForm(t, srv.URL+"/api/device/token", url.Values{"device_code": {dc}})
	if code != 400 || m["error"] != "authorization_pending" {
		t.Errorf("pending: %d %v", code, m)
	}
	_ = s.Approve(uc, func(string) (Credentials, error) { return Credentials{"alice", "pw"}, nil })
	code, m = postForm(t, srv.URL+"/api/device/token", url.Values{"device_code": {dc}})
	if code != 200 || m["username"] != "alice" || m["password"] != "pw" || m["opds_url"] != "https://shoka.example.com/opds" {
		t.Errorf("token: %d %v", code, m)
	}
	code, m = postForm(t, srv.URL+"/api/device/token", url.Values{"device_code": {dc}})
	if code != 400 || m["error"] != "expired_token" {
		t.Errorf("reuse: %d %v", code, m)
	}
	code, m = postForm(t, srv.URL+"/api/device/token", url.Values{})
	if code != 400 || m["error"] != "invalid_request" {
		t.Errorf("missing: %d %v", code, m)
	}
}

func TestAPICodeRateLimit(t *testing.T) {
	srv, _ := newAPI(t)
	for range 2 {
		if code, _ := postForm(t, srv.URL+"/api/device/code", nil); code != 200 {
			t.Fatalf("code: %d", code)
		}
	}
	code, m := postForm(t, srv.URL+"/api/device/code", nil)
	if code != http.StatusTooManyRequests || !strings.Contains(m["error"].(string), "slow_down") {
		t.Errorf("limited: %d %v", code, m)
	}
}

func TestAPICORS(t *testing.T) {
	s := NewStore()
	mux := http.NewServeMux()
	(&API{Store: s, BaseURL: "https://shoka.example.com", Limiter: auth.NewRateLimiter(10, time.Minute),
		Logger: slog.New(slog.DiscardHandler), CORS: &cors.Policy{Origins: []string{"https://reader.example.com"}}}).Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/device/code", strings.NewReader("client_name=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://reader.example.com")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("Access-Control-Allow-Origin") != "https://reader.example.com" {
		t.Errorf("allowed origin: %v", res.Header)
	}

	req, _ = http.NewRequest(http.MethodOptions, srv.URL+"/api/device/token", nil)
	req.Header.Set("Origin", "https://reader.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Methods") != "POST, OPTIONS" {
		t.Errorf("preflight: %d %v", res.StatusCode, res.Header)
	}

	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/api/device/code", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Error("disallowed origin got CORS header")
	}
}
