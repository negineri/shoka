// Package cors は、別オリジンのブラウザで動く OPDS リーダーに /opds と端末接続 API を公開するための CORS 対応を提供する。
package cors

import (
	"net/http"
	"slices"
	"strconv"
)

// maxAge はプリフライト結果をブラウザにキャッシュさせる秒数。
const maxAge = 600

// Policy は CORS を許可するオリジンの設定。Origins に完全一致したオリジンにだけヘッダーを付ける。
// nil または Origins が空なら無効で、何もしない。
// 認証は Authorization ヘッダー (Basic) で行う前提で、Cookie は使わないため Allow-Credentials は付けない。
type Policy struct {
	Origins []string // 正規化済みのオリジン (例: https://reader.example.com)
}

// Enabled は CORS が有効かを返す。
func (p *Policy) Enabled() bool { return p != nil && len(p.Origins) > 0 }

const (
	allowMethods  = "GET, HEAD, OPTIONS"
	allowHeaders  = "Authorization, Range"
	exposeHeaders = "Content-Disposition, Content-Range, Accept-Ranges, WWW-Authenticate, Retry-After"
)

func (p *Policy) allowed(origin string) bool {
	return p.Enabled() && origin != "" && slices.Contains(p.Origins, origin)
}

// Wrap は next のレスポンスに CORS ヘッダーを付ける。認証ミドルウェアより外側に置くこと
// (401 / 429 にもヘッダーを付けないと、ブラウザ側でステータスを読めないため)。
func (p *Policy) Wrap(next http.Handler) http.Handler {
	if !p.Enabled() {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); p.allowed(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", exposeHeaders)
		}
		next.ServeHTTP(w, r)
	})
}

// Preflight は OPTIONS リクエスト (プリフライト) に認証なしで答えるハンドラ。
// 許可していないオリジンには CORS ヘッダーを付けずに返すので、ブラウザ側で拒否される。
func (p *Policy) Preflight(w http.ResponseWriter, r *http.Request) {
	p.preflight(w, r, allowMethods, allowHeaders, http.MethodGet, http.MethodHead)
}

// PreflightPost は POST だけを受け付けるエンドポイント (端末の接続 API など) のプリフライトに答える。
func (p *Policy) PreflightPost(w http.ResponseWriter, r *http.Request) {
	p.preflight(w, r, "POST, OPTIONS", "Content-Type", http.MethodPost)
}

func (p *Policy) preflight(w http.ResponseWriter, r *http.Request, methodList, headerList string, methods ...string) {
	h := w.Header()
	h.Add("Vary", "Origin")
	h.Add("Vary", "Access-Control-Request-Method")
	h.Add("Vary", "Access-Control-Request-Headers")
	h.Set("Allow", methodList)
	origin := r.Header.Get("Origin")
	method := r.Header.Get("Access-Control-Request-Method")
	if p.allowed(origin) && slices.Contains(methods, method) {
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Methods", methodList)
		h.Set("Access-Control-Allow-Headers", headerList)
		h.Set("Access-Control-Max-Age", strconv.Itoa(maxAge))
	}
	w.WriteHeader(http.StatusNoContent)
}
