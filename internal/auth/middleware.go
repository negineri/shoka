package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type ctxKey int

const (
	userKey ctxKey = iota
	sessionKeyCtx
)

// UserFrom はリクエストコンテキストの認証済みユーザーを返す。
func UserFrom(ctx context.Context) *User {
	u, _ := ctx.Value(userKey).(*User)
	return u
}

// SessionFrom はリクエストコンテキストのブラウザセッションを返す。
func SessionFrom(ctx context.Context) *Session {
	s, _ := ctx.Value(sessionKeyCtx).(*Session)
	return s
}

// WithUser はコンテキストにユーザーを設定する (テスト用にも使う)。
func WithUser(ctx context.Context, u *User) context.Context {
	return context.WithValue(ctx, userKey, u)
}

// ClientIP はクライアント IP を返す。trustProxy の場合は X-Forwarded-For の末尾 (直前のプロキシが付けた値) を使う。
func ClientIP(r *http.Request, trustProxy bool) string {
	if trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
		if ip := strings.TrimSpace(r.Header.Get("X-Real-IP")); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// BasicAuth は OPDS 用の Basic 認証ミドルウェア。
type BasicAuth struct {
	Store      *Store
	Limiter    *RateLimiter
	TrustProxy bool
	Realm      string
	Logger     *slog.Logger
}

// Wrap は next を Basic 認証で保護する。
func (b *BasicAuth) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := ClientIP(r, b.TrustProxy)
		if b.Limiter.Blocked(ip) {
			w.Header().Set("Retry-After", "600")
			http.Error(w, "too many failed attempts", http.StatusTooManyRequests)
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok {
			b.challenge(w)
			return
		}
		u, err := b.Store.VerifyAppPassword(r.Context(), user, pass)
		if err != nil {
			if !errors.Is(err, ErrInvalidCredentials) && b.Logger != nil {
				b.Logger.Error("verify app password", "err", err)
			}
			b.Limiter.Fail(ip)
			b.challenge(w)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), u)))
	})
}

func (b *BasicAuth) challenge(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="`+b.Realm+`", charset="UTF-8"`)
	http.Error(w, "unauthorized", http.StatusUnauthorized)
}

// SessionCookieName はブラウザセッションの Cookie 名。
const SessionCookieName = "shoka_session"

// Sessions はブラウザセッションのミドルウェア。
type Sessions struct {
	Store  *Store
	Secure bool
	TTL    time.Duration
}

// SetCookie はセッション Cookie を設定する。
func (s *Sessions) SetCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, s.cookie(SessionCookieName, token, "/", int(s.TTL.Seconds())))
}

// ClearCookie はセッション Cookie を削除する。
func (s *Sessions) ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, s.cookie(SessionCookieName, "", "/", -1))
}

// cookie は共通の属性を付けた Cookie を作る。maxAge が負なら削除を表す。
// Secure は BASE_URL が https の場合に付与する (ローカル開発の http を許容するため)。
func (s *Sessions) cookie(name, value, path string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: path, MaxAge: maxAge, //nolint:gosec // Secure は BASE_URL の scheme に従う
		HttpOnly: true, Secure: s.Secure, SameSite: http.SameSiteLaxMode}
}

// Require はログイン済みでなければ /login へリダイレクトし、POST 等では CSRF トークンを検証する。
func (s *Sessions) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var sess *Session
		if c, err := r.Cookie(SessionCookieName); err == nil {
			sess, _ = s.Store.GetSession(r.Context(), c.Value)
		}
		if sess == nil {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				target := "/login"
				if next := SafeNext(r.URL.RequestURI()); next != "/" {
					target += "?next=" + url.QueryEscape(next)
				}
				http.Redirect(w, r, target, http.StatusFound)
			} else {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			token := r.PostFormValue("csrf")
			if subtle.ConstantTimeCompare([]byte(token), []byte(sess.CSRF)) != 1 {
				http.Error(w, "invalid CSRF token", http.StatusForbidden)
				return
			}
		}
		ctx := context.WithValue(WithUser(r.Context(), sess.User), sessionKeyCtx, sess)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// SafeNext はログイン後に戻る先として、このサーバー内のパスだけを許す。
// 外部 URL やプロトコル相対 URL (//evil.example) は "/" にする。
func SafeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.HasPrefix(next, "/\\") {
		return "/"
	}
	u, err := url.Parse(next)
	if err != nil || u.Scheme != "" || u.Host != "" || strings.ContainsAny(next, "\r\n\\") {
		return "/"
	}
	return next
}
