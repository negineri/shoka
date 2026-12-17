package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/negineri/shoka/internal/crypto"
	"golang.org/x/oauth2"
)

// OIDCConfig は OIDC ログインの設定。
type OIDCConfig struct {
	Issuer        string
	ClientID      string
	ClientSecret  string
	RedirectURL   string
	Scopes        []string
	AllowedEmails []string
	AllowedGroups []string
	GroupsClaim   string
}

// OIDC はログイン / コールバック / ログアウトのハンドラ。
type OIDC struct {
	Config   OIDCConfig
	Store    *Store
	Sessions *Sessions
	Box      *crypto.Box // フロー状態 Cookie の暗号化
	Logger   *slog.Logger

	mu       sync.Mutex
	provider *oidc.Provider
}

const flowCookieName = "shoka_oidc_flow"

type flowState struct {
	State    string    `json:"s"`
	Nonce    string    `json:"n"`
	Verifier string    `json:"v"`
	Expires  time.Time `json:"e"`
	// Next はログイン後に戻るパス (SafeNext で検証済み)。
	Next string `json:"x,omitempty"`
}

// IdP が起動時に到達できなくてもサーバーは起動できるよう、プロバイダは初回利用時に取得する。
func (o *OIDC) init(ctx context.Context) (*oidc.Provider, *oauth2.Config, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider == nil {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		p, err := oidc.NewProvider(ctx, o.Config.Issuer)
		if err != nil {
			return nil, nil, fmt.Errorf("discover OIDC provider: %w", err)
		}
		o.provider = p
	}
	scopes := o.Config.Scopes
	if !slices.Contains(scopes, oidc.ScopeOpenID) {
		scopes = append([]string{oidc.ScopeOpenID}, scopes...)
	}
	return o.provider, &oauth2.Config{
		ClientID:     o.Config.ClientID,
		ClientSecret: o.Config.ClientSecret,
		RedirectURL:  o.Config.RedirectURL,
		Endpoint:     o.provider.Endpoint(),
		Scopes:       scopes,
	}, nil
}

func randomString() string {
	b := make([]byte, 24)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Login は IdP の認可エンドポイントへリダイレクトする。
func (o *OIDC) Login(w http.ResponseWriter, r *http.Request) {
	_, oc, err := o.init(r.Context())
	if err != nil {
		o.Logger.Error("oidc init", "err", err)
		http.Error(w, "identity provider is unavailable", http.StatusBadGateway)
		return
	}
	st := flowState{State: randomString(), Nonce: randomString(), Verifier: oauth2.GenerateVerifier(),
		Expires: time.Now().Add(10 * time.Minute), Next: SafeNext(r.URL.Query().Get("next"))}
	raw, _ := json.Marshal(st)
	sealed, err := o.Box.Seal(raw, []byte(flowCookieName))
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: flowCookieName, Value: base64.RawURLEncoding.EncodeToString(sealed), //nolint:gosec // Secure は BASE_URL の scheme に従う
		Path: "/auth/", HttpOnly: true, Secure: o.Sessions.Secure, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	http.Redirect(w, r, oc.AuthCodeURL(st.State, oidc.Nonce(st.Nonce), oauth2.S256ChallengeOption(st.Verifier)), http.StatusFound)
}

func (o *OIDC) readFlow(r *http.Request) (*flowState, error) {
	c, err := r.Cookie(flowCookieName)
	if err != nil {
		return nil, errors.New("login flow cookie missing")
	}
	sealed, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return nil, err
	}
	raw, err := o.Box.Open(sealed, []byte(flowCookieName))
	if err != nil {
		return nil, err
	}
	var st flowState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	if time.Now().After(st.Expires) {
		return nil, errors.New("login flow expired")
	}
	return &st, nil
}

// Claims は ID トークンから利用するクレーム。
type Claims struct {
	Subject           string
	Email             string
	EmailVerified     *bool
	Name              string
	PreferredUsername string
	Groups            []string
}

func parseClaims(raw map[string]any, groupsClaim string) Claims {
	str := func(k string) string { s, _ := raw[k].(string); return s }
	c := Claims{Subject: str("sub"), Email: str("email"), Name: str("name"), PreferredUsername: str("preferred_username")}
	switch v := raw["email_verified"].(type) {
	case bool:
		c.EmailVerified = &v
	case string: // 一部の IdP は文字列で返す
		b := v == "true"
		c.EmailVerified = &b
	}
	switch v := raw[groupsClaim].(type) {
	case []any:
		for _, g := range v {
			if s, ok := g.(string); ok {
				c.Groups = append(c.Groups, s)
			}
		}
	case string:
		c.Groups = strings.Fields(strings.ReplaceAll(v, ",", " "))
	}
	return c
}

// Allowed は利用許可を判定する。メールアドレスは検証済み (または検証状態不明) の場合のみ照合する。
func (c OIDCConfig) Allowed(cl Claims) bool {
	if cl.Email != "" && (cl.EmailVerified == nil || *cl.EmailVerified) {
		for _, e := range c.AllowedEmails {
			if strings.EqualFold(e, cl.Email) {
				return true
			}
		}
	}
	for _, g := range cl.Groups {
		if slices.Contains(c.AllowedGroups, g) {
			return true
		}
	}
	return false
}

// Callback は認可コードを交換し、ID トークンを検証してセッションを開始する。
func (o *OIDC) Callback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	fail := func(status int, msg string, err error) {
		o.Logger.Warn("oidc callback failed", "reason", msg, "err", err)
		http.Error(w, msg, status)
	}
	http.SetCookie(w, &http.Cookie{Name: flowCookieName, Path: "/auth/", MaxAge: -1, HttpOnly: true, //nolint:gosec // Secure は BASE_URL の scheme に従う
		Secure: o.Sessions.Secure, SameSite: http.SameSiteLaxMode})

	if e := r.URL.Query().Get("error"); e != "" {
		fail(http.StatusUnauthorized, "login was cancelled or denied", errors.New(e))
		return
	}
	st, err := o.readFlow(r)
	if err != nil {
		fail(http.StatusBadRequest, "login session expired; please try again", err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.URL.Query().Get("state")), []byte(st.State)) != 1 {
		fail(http.StatusBadRequest, "invalid state", nil)
		return
	}
	provider, oc, err := o.init(ctx)
	if err != nil {
		fail(http.StatusBadGateway, "identity provider is unavailable", err)
		return
	}
	tok, err := oc.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(st.Verifier))
	if err != nil {
		fail(http.StatusUnauthorized, "failed to exchange authorization code", err)
		return
	}
	rawID, ok := tok.Extra("id_token").(string)
	if !ok {
		fail(http.StatusUnauthorized, "id_token missing", nil)
		return
	}
	idt, err := provider.Verifier(&oidc.Config{ClientID: o.Config.ClientID}).Verify(ctx, rawID)
	if err != nil {
		fail(http.StatusUnauthorized, "invalid id_token", err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(st.Nonce)) != 1 {
		fail(http.StatusUnauthorized, "invalid nonce", nil)
		return
	}
	var raw map[string]any
	if err := idt.Claims(&raw); err != nil {
		fail(http.StatusUnauthorized, "invalid claims", err)
		return
	}
	cl := parseClaims(raw, o.Config.GroupsClaim)
	// ID トークンにメールアドレスやグループが無い IdP 向けに UserInfo で補完する。
	if cl.Email == "" || (len(o.Config.AllowedGroups) > 0 && len(cl.Groups) == 0) {
		if ui, err := provider.UserInfo(ctx, oauth2.StaticTokenSource(tok)); err == nil && ui.Subject == cl.Subject {
			var uraw map[string]any
			if ui.Claims(&uraw) == nil {
				ucl := parseClaims(uraw, o.Config.GroupsClaim)
				if cl.Email == "" {
					cl.Email, cl.EmailVerified = ucl.Email, ucl.EmailVerified
				}
				if len(cl.Groups) == 0 {
					cl.Groups = ucl.Groups
				}
				if cl.PreferredUsername == "" {
					cl.PreferredUsername = ucl.PreferredUsername
				}
				if cl.Name == "" {
					cl.Name = ucl.Name
				}
			}
		}
	}
	if !o.Config.Allowed(cl) {
		fail(http.StatusForbidden, "you are not allowed to use this server", fmt.Errorf("sub=%s email=%s", cl.Subject, cl.Email))
		return
	}
	u, err := o.Store.UpsertUser(ctx, idt.Subject, cl.Email, cl.Name, cl.PreferredUsername)
	if err != nil {
		fail(http.StatusInternalServerError, "internal error", err)
		return
	}
	token, err := o.Store.CreateSession(ctx, u.ID, o.Sessions.TTL)
	if err != nil {
		fail(http.StatusInternalServerError, "internal error", err)
		return
	}
	o.Sessions.SetCookie(w, token)
	o.Logger.Info("login", "user", u.ID, "username", u.OPDSUsername)
	http.Redirect(w, r, SafeNext(st.Next), http.StatusFound)
}

// Logout はセッションを破棄する (POST、CSRF 検証済みであること)。
func (o *OIDC) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(SessionCookieName); err == nil {
		if err := o.Store.DeleteSession(r.Context(), c.Value); err != nil {
			o.Logger.Warn("delete session", "err", err)
		}
	}
	o.Sessions.ClearCookie(w)
	http.Redirect(w, r, "/login/done", http.StatusSeeOther)
}
