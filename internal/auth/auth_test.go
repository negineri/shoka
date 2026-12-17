package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/negineri/shoka/internal/db"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	d, err := db.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return NewStore(d)
}

func TestUpsertUserUsernames(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	a, err := s.UpsertUser(ctx, "sub-a", "Taro@example.com", "Taro", "Taro Yamada")
	if err != nil || a.OPDSUsername != "taro-yamada" {
		t.Fatalf("a = %+v, %v", a, err)
	}
	b, _ := s.UpsertUser(ctx, "sub-b", "x@example.com", "", "taro yamada")
	if b.OPDSUsername != "taro-yamada-2" {
		t.Errorf("b = %q", b.OPDSUsername)
	}
	c, _ := s.UpsertUser(ctx, "sub-c", "hanako@example.com", "", "")
	if c.OPDSUsername != "hanako" {
		t.Errorf("c = %q", c.OPDSUsername)
	}
	d, _ := s.UpsertUser(ctx, "sub-d", "", "", "山田")
	if d.OPDSUsername != "user" {
		t.Errorf("d = %q", d.OPDSUsername)
	}
	a2, _ := s.UpsertUser(ctx, "sub-a", "new@example.com", "Taro2", "ignored")
	if a2.ID != a.ID || a2.OPDSUsername != "taro-yamada" || a2.Email != "new@example.com" {
		t.Errorf("a2 = %+v", a2)
	}
}

func TestAppPasswords(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	u, _ := s.UpsertUser(ctx, "sub", "u@example.com", "", "alice")
	other, _ := s.UpsertUser(ctx, "sub2", "o@example.com", "", "bob")
	pw, err := s.CreateAppPassword(ctx, u.ID, "iPad")
	if err != nil {
		t.Fatal(err)
	}
	if len(pw) != 39 {
		t.Errorf("password %q has unexpected length", pw)
	}
	got, err := s.VerifyAppPassword(ctx, "Alice", strings.ToUpper(strings.ReplaceAll(pw, "-", "")))
	if err != nil || got.ID != u.ID {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	if _, err := s.VerifyAppPassword(ctx, "bob", pw); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("verify with other username: %v", err)
	}
	if _, err := s.VerifyAppPassword(ctx, "alice", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("verify wrong: %v", err)
	}
	list, _ := s.ListAppPasswords(ctx, u.ID)
	if len(list) != 1 || list[0].Name != "iPad" || list[0].LastUsedAt == nil {
		t.Fatalf("list = %+v", list)
	}
	if err := s.RevokeAppPassword(ctx, other.ID, list[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("revoke by other user: %v", err)
	}
	if err := s.RevokeAppPassword(ctx, u.ID, list[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.VerifyAppPassword(ctx, "alice", pw); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("verify revoked: %v", err)
	}
}

func TestSessions(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	u, _ := s.UpsertUser(ctx, "sub", "", "", "alice")
	tok, err := s.CreateSession(ctx, u.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := s.GetSession(ctx, tok)
	if err != nil || sess.User.ID != u.ID || sess.CSRF == "" {
		t.Fatalf("GetSession = %+v, %v", sess, err)
	}
	s.now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if _, err := s.GetSession(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Errorf("expired session: %v", err)
	}
	s.PurgeExpiredSessions(ctx)
}

func TestBasicAuthMiddleware(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	u, _ := s.UpsertUser(ctx, "sub", "", "", "alice")
	pw, _ := s.CreateAppPassword(ctx, u.ID, "")
	ba := &BasicAuth{Store: s, Limiter: NewRateLimiter(3, time.Minute), Realm: "OPDS"}
	h := ba.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(UserFrom(r.Context()).OPDSUsername))
	}))
	do := func(user, pass string, set bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/opds", nil)
		if set {
			r.SetBasicAuth(user, pass)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := do("", "", false); w.Code != 401 || !strings.Contains(w.Header().Get("WWW-Authenticate"), "Basic") {
		t.Errorf("no auth: %d %v", w.Code, w.Header())
	}
	if w := do("alice", pw, true); w.Code != 200 || w.Body.String() != "alice" {
		t.Errorf("valid: %d %s", w.Code, w.Body)
	}
	for range 3 {
		do("alice", "bad", true)
	}
	if w := do("alice", pw, true); w.Code != 429 {
		t.Errorf("after failures: %d", w.Code)
	}
}

func TestSessionsRequireCSRF(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	u, _ := s.UpsertUser(ctx, "sub", "", "", "alice")
	tok, _ := s.CreateSession(ctx, u.ID, time.Hour)
	sess, _ := s.GetSession(ctx, tok)
	m := &Sessions{Store: s, TTL: time.Hour}
	h := m.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))

	r := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 302 {
		t.Errorf("no cookie GET: %d", w.Code)
	}
	post := func(csrf string) int {
		r := httptest.NewRequest("POST", "/x", strings.NewReader(url.Values{"csrf": {csrf}}.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(&http.Cookie{Name: SessionCookieName, Value: tok})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if c := post("bad"); c != 403 {
		t.Errorf("bad csrf: %d", c)
	}
	if c := post(sess.CSRF); c != 204 {
		t.Errorf("good csrf: %d", c)
	}
}

func TestSessionsCookie(t *testing.T) {
	for _, secure := range []bool{false, true} {
		m := &Sessions{Secure: secure, TTL: time.Hour}

		w := httptest.NewRecorder()
		m.SetCookie(w, "tok")
		cookies := w.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("SetCookie (secure=%v): got %d cookies, want 1", secure, len(cookies))
		}
		c := cookies[0]
		if c.Name != SessionCookieName || c.Value != "tok" || c.Path != "/" || !c.HttpOnly ||
			c.Secure != secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 3600 {
			t.Errorf("SetCookie (secure=%v): got %+v", secure, c)
		}

		w = httptest.NewRecorder()
		m.ClearCookie(w)
		cookies = w.Result().Cookies()
		if len(cookies) != 1 {
			t.Fatalf("ClearCookie (secure=%v): got %d cookies, want 1", secure, len(cookies))
		}
		c = cookies[0]
		if c.Name != SessionCookieName || c.Value != "" || c.Path != "/" || !c.HttpOnly ||
			c.Secure != secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != -1 {
			t.Errorf("ClearCookie (secure=%v): got %+v", secure, c)
		}
	}
}

func TestAllowed(t *testing.T) {
	c := OIDCConfig{AllowedEmails: []string{"a@example.com"}, AllowedGroups: []string{"books"}}
	f, tr := false, true
	cases := []struct {
		cl   Claims
		want bool
	}{
		{Claims{Email: "A@example.com"}, true},
		{Claims{Email: "a@example.com", EmailVerified: &f}, false},
		{Claims{Email: "a@example.com", EmailVerified: &tr}, true},
		{Claims{Email: "b@example.com", Groups: []string{"books"}}, true},
		{Claims{Email: "b@example.com", Groups: []string{"other"}}, false},
	}
	for i, tc := range cases {
		if got := c.Allowed(tc.cl); got != tc.want {
			t.Errorf("case %d: got %v", i, got)
		}
	}
	cl := parseClaims(map[string]any{"sub": "x", "groups": []any{"g1", "g2"}, "email_verified": "true"}, "groups")
	if len(cl.Groups) != 2 || cl.EmailVerified == nil || !*cl.EmailVerified {
		t.Errorf("parseClaims = %+v", cl)
	}
}

func TestSafeNext(t *testing.T) {
	cases := map[string]string{
		"":                       "/",
		"/device?code=ABCD-EFGH": "/device?code=ABCD-EFGH",
		"//evil.example/x":       "/",
		"/\\evil.example":        "/",
		"https://evil.example/":  "/",
		"device":                 "/",
		"/a\r\nb":                "/",
	}
	for in, want := range cases {
		if got := SafeNext(in); got != want {
			t.Errorf("SafeNext(%q) = %q, want %q", in, got, want)
		}
	}
}
