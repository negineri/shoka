package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/negineri/opds-server/internal/crypto"
)

// fakeIdP は最小限の OIDC プロバイダ。認可エンドポイントはテストが直接 URL を解析して代替する。
type fakeIdP struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	codes  map[string]codeInfo
	claims map[string]any
}

type codeInfo struct {
	nonce, challenge string
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	f := &fakeIdP{key: key, codes: map[string]codeInfo{}}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		ci, ok := f.codes[r.PostForm.Get("code")]
		delete(f.codes, r.PostForm.Get("code"))
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != ci.challenge {
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		claims := map[string]any{"iss": f.srv.URL, "aud": "client", "exp": time.Now().Add(time.Hour).Unix(),
			"iat": time.Now().Unix(), "nonce": ci.nonce}
		for k, v := range f.claims {
			claims[k] = v
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": f.sign(t, claims)})
	})
	return f
}

func (f *fakeIdP) sign(t *testing.T, claims map[string]any) string {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	jws, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	s, _ := jws.CompactSerialize()
	return s
}

func TestOIDCFlow(t *testing.T) {
	idp := newFakeIdP(t)
	store := newStore(t)
	box, _ := crypto.New(bytes.Repeat([]byte{9}, 32))
	sessions := &Sessions{Store: store, TTL: time.Hour}
	o := &OIDC{
		Config: OIDCConfig{Issuer: idp.srv.URL, ClientID: "client", RedirectURL: "http://app/auth/callback",
			Scopes: []string{"profile", "email"}, AllowedEmails: []string{"alice@example.com"}, GroupsClaim: "groups"},
		Store: store, Sessions: sessions, Box: box, Logger: slog.New(slog.DiscardHandler),
	}

	login := func() (state string, cookie *http.Cookie) {
		w := httptest.NewRecorder()
		o.Login(w, httptest.NewRequest("GET", "/auth/login", nil))
		if w.Code != http.StatusFound {
			t.Fatalf("login status %d", w.Code)
		}
		u, _ := url.Parse(w.Header().Get("Location"))
		q := u.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("nonce") == "" {
			t.Fatalf("authorize URL lacks PKCE/nonce: %s", u)
		}
		idp.mu.Lock()
		idp.codes["code-"+q.Get("state")] = codeInfo{nonce: q.Get("nonce"), challenge: q.Get("code_challenge")}
		idp.mu.Unlock()
		return q.Get("state"), w.Result().Cookies()[0]
	}
	callback := func(state, code string, c *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/auth/callback?state="+url.QueryEscape(state)+"&code="+url.QueryEscape(code), nil)
		if c != nil {
			r.AddCookie(c)
		}
		w := httptest.NewRecorder()
		o.Callback(w, r)
		return w
	}

	// 許可されたユーザー。
	idp.claims = map[string]any{"sub": "u1", "email": "alice@example.com", "email_verified": true, "preferred_username": "alice"}
	state, c := login()
	w := callback(state, "code-"+state, c)
	if w.Code != http.StatusFound {
		t.Fatalf("callback status %d: %s", w.Code, w.Body)
	}
	var token string
	for _, ck := range w.Result().Cookies() {
		if ck.Name == SessionCookieName {
			token = ck.Value
		}
	}
	sess, err := store.GetSession(context.Background(), token)
	if err != nil || sess.User.OPDSUsername != "alice" {
		t.Fatalf("session = %+v, %v", sess, err)
	}

	// state 不一致、Cookie なし。
	state, c = login()
	if w := callback("other", "code-"+state, c); w.Code != http.StatusBadRequest {
		t.Errorf("state mismatch: %d", w.Code)
	}
	state, _ = login()
	if w := callback(state, "code-"+state, nil); w.Code != http.StatusBadRequest {
		t.Errorf("missing cookie: %d", w.Code)
	}

	// 許可されていないユーザー。
	idp.claims = map[string]any{"sub": "u2", "email": "mallory@example.com", "email_verified": true}
	state, c = login()
	if w := callback(state, "code-"+state, c); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "not allowed") {
		t.Errorf("not allowed: %d", w.Code)
	}
	// 未検証メールは拒否。
	idp.claims = map[string]any{"sub": "u3", "email": "alice@example.com", "email_verified": false}
	state, c = login()
	if w := callback(state, "code-"+state, c); w.Code != http.StatusForbidden {
		t.Errorf("unverified email: %d", w.Code)
	}
}
