package opds

import (
	"net/http"
	"slices"
	"strconv"
)

// corsMaxAge はプリフライト結果をブラウザにキャッシュさせる秒数。
const corsMaxAge = 600

// CORS は /opds 配下にブラウザ (別オリジンの Web リーダー) からアクセスするための CORS ミドルウェア。
// Origins に完全一致したオリジンにだけヘッダーを付ける。Origins が空なら何もしない。
// 認証は Authorization ヘッダー (Basic) で行う前提で、Cookie は使わないため Allow-Credentials は付けない。
type CORS struct {
	Origins []string // 正規化済みのオリジン (例: https://reader.example.com)
}

var (
	corsAllowMethods  = "GET, HEAD, OPTIONS"
	corsAllowHeaders  = "Authorization, Range"
	corsExposeHeaders = "Content-Disposition, Content-Range, Accept-Ranges, WWW-Authenticate, Retry-After"
)

func (c *CORS) allowed(origin string) bool {
	return origin != "" && slices.Contains(c.Origins, origin)
}

// Wrap は next のレスポンスに CORS ヘッダーを付ける。認証ミドルウェアより外側に置くこと
// (401 / 429 にもヘッダーを付けないと、ブラウザ側でステータスを読めないため)。
func (c *CORS) Wrap(next http.Handler) http.Handler {
	if c == nil || len(c.Origins) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); c.allowed(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", corsExposeHeaders)
		}
		next.ServeHTTP(w, r)
	})
}

// Preflight は OPTIONS リクエスト (プリフライト) に認証なしで答えるハンドラ。
// 許可していないオリジンには CORS ヘッダーを付けずに返すので、ブラウザ側で拒否される。
func (c *CORS) Preflight(w http.ResponseWriter, r *http.Request) {
	c.preflight(w, r, corsAllowMethods, corsAllowHeaders, http.MethodGet, http.MethodHead)
}

// PreflightPost は POST だけを受け付けるエンドポイント (端末の接続 API など) のプリフライトに答える。
func (c *CORS) PreflightPost(w http.ResponseWriter, r *http.Request) {
	c.preflight(w, r, "POST, OPTIONS", "Content-Type", http.MethodPost)
}

func (c *CORS) preflight(w http.ResponseWriter, r *http.Request, allowMethods, allowHeaders string, methods ...string) {
	h := w.Header()
	h.Add("Vary", "Origin")
	h.Add("Vary", "Access-Control-Request-Method")
	h.Add("Vary", "Access-Control-Request-Headers")
	h.Set("Allow", allowMethods)
	origin := r.Header.Get("Origin")
	method := r.Header.Get("Access-Control-Request-Method")
	if c != nil && c.allowed(origin) && slices.Contains(methods, method) {
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Methods", allowMethods)
		h.Set("Access-Control-Allow-Headers", allowHeaders)
		h.Set("Access-Control-Max-Age", strconv.Itoa(corsMaxAge))
	}
	w.WriteHeader(http.StatusNoContent)
}
