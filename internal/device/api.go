package device

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/opds"
)

// API は端末向けの (認証なしの) エンドポイント。
type API struct {
	Store *Store
	// BaseURL は外部から見た URL (末尾の / なし)。
	BaseURL string
	// Limiter は IP 毎の認可開始の回数を制限する。
	Limiter    *auth.RateLimiter
	TrustProxy bool
	Logger     *slog.Logger
	// CORS があれば、ブラウザで動く別オリジンのリーダーからも呼べるようにする (CORS_ALLOWED_ORIGINS)。
	CORS *opds.CORS
}

// Register は mux に端末向けのルートを登録する。
func (a *API) Register(mux *http.ServeMux) {
	mux.Handle("POST /api/device/code", a.CORS.Wrap(http.HandlerFunc(a.code)))
	mux.Handle("POST /api/device/token", a.CORS.Wrap(http.HandlerFunc(a.token)))
	if a.CORS != nil && len(a.CORS.Origins) > 0 {
		// フォーム送信なら単純リクエストだが、JSON などで送るクライアントのためにプリフライトにも答える。
		mux.HandleFunc("OPTIONS /api/device/", a.CORS.PreflightPost)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func (a *API) code(w http.ResponseWriter, r *http.Request) {
	ip := auth.ClientIP(r, a.TrustProxy)
	if a.Limiter.Blocked(ip) {
		w.Header().Set("Retry-After", "600")
		writeError(w, http.StatusTooManyRequests, "slow_down")
		return
	}
	// 失敗ではないが、短時間に大量の認可待ちを作られないよう回数として数える。
	a.Limiter.Fail(ip)

	deviceCode, userCode, expires, err := a.Store.Start(r.PostFormValue("client_name"))
	if err != nil {
		if errors.Is(err, ErrBusy) {
			writeError(w, http.StatusServiceUnavailable, "temporarily_unavailable")
			return
		}
		a.Logger.Error("device code", "err", err)
		writeError(w, http.StatusInternalServerError, "server_error")
		return
	}
	formatted := FormatUserCode(userCode)
	writeJSON(w, http.StatusOK, map[string]any{
		"device_code":               deviceCode,
		"user_code":                 formatted,
		"verification_uri":          a.BaseURL + "/device",
		"verification_uri_complete": a.BaseURL + "/device?code=" + formatted,
		"expires_in":                int(time.Until(expires).Round(time.Second).Seconds()),
		"interval":                  int(a.Store.Interval.Seconds()),
		"opds_url":                  a.BaseURL + "/opds",
	})
}

func (a *API) token(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimSpace(r.PostFormValue("device_code"))
	if code == "" {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	cred, err := a.Store.Poll(code)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]string{
			"opds_url": a.BaseURL + "/opds",
			"username": cred.Username,
			"password": cred.Password,
		})
	case errors.Is(err, ErrPending), errors.Is(err, ErrSlowDown), errors.Is(err, ErrExpired), errors.Is(err, ErrDenied):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		a.Logger.Error("device token", "err", err)
		writeError(w, http.StatusInternalServerError, "server_error")
	}
}
