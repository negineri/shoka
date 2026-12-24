package opds

import (
	"encoding/xml"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/cors"
	"github.com/negineri/shoka/internal/library"
)

// Handler は OPDS カタログのハンドラ群。すべて認証済み (auth.UserFrom が非 nil) で呼ばれる前提。
type Handler struct {
	Lib     *library.Service
	BaseURL string // 例: https://opds.example.com (末尾スラッシュなし)
	Title   string
	Logger  *slog.Logger
	// CORS は別オリジンのブラウザからのアクセスを許可する設定。nil なら CORS ヘッダーを付けない。
	CORS *cors.Policy
}

// Register は mux に /opds 配下のルートを登録する。wrap には認証ミドルウェアを渡す。
func (h *Handler) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	routes := map[string]http.HandlerFunc{
		"GET /opds":                               h.root,
		"GET /opds/{$}":                           h.root,
		"GET /opds/search":                        h.search,
		"GET /opds/opensearch.xml":                h.openSearch,
		"GET /opds/authors":                       h.facets(library.FacetAuthor),
		"GET /opds/authors/{id}":                  h.facetBooks(library.FacetAuthor),
		"GET /opds/series":                        h.facets(library.FacetSeries),
		"GET /opds/series/{id}":                   h.facetBooks(library.FacetSeries),
		"GET /opds/tags":                          h.facets(library.FacetTag),
		"GET /opds/tags/{id}":                     h.facetBooks(library.FacetTag),
		"GET /opds/books/{id}/file":               h.download,
		"GET /opds/books/{id}/cover":              h.cover(false),
		"GET /opds/books/{id}/thumb":              h.cover(true),
		"GET /opds/books/{id}/pages/{pageNumber}": h.pageImage,
	}
	for _, s := range shelves {
		routes["GET /opds/"+s.path] = h.shelf(s)
	}
	inner := http.NewServeMux()
	for pattern, fn := range routes {
		inner.HandleFunc(pattern, fn)
		// CORS は認証より外側に置き、401 / 429 にもヘッダーを付ける。
		mux.Handle(pattern, h.CORS.Wrap(wrap(fn)))
	}
	// クエリを落とす OPDS クライアント (ComicShare の検索など) 向けに、/opds/pse/<opts>/... 形式も受け付ける。
	mux.Handle("GET "+psePrefix, h.CORS.Wrap(wrap(h.withPSEPrefix(inner))))
	if h.CORS.Enabled() {
		// プリフライトには Authorization が付かないので、認証を通さずに答える。
		mux.HandleFunc("OPTIONS /opds", h.CORS.Preflight)
		mux.HandleFunc("OPTIONS /opds/", h.CORS.Preflight)
	}
}

func (h *Handler) url(p string) string { return h.BaseURL + p }

// urlWithPSE は /opds 配下のパス p に PSE 設定のプレフィックスを付けた URL を返す。
func (h *Handler) urlWithPSE(p string, pse pseOpts) string {
	opts := pse.path()
	if opts == "" {
		return h.url(p)
	}
	return h.url(psePrefix + opts + strings.TrimPrefix(p, "/opds"))
}

func userID(r *http.Request) int64 { return auth.UserFrom(r.Context()).ID }

func page(r *http.Request) int {
	p, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || p < 1 {
		return 1
	}
	return p
}

func (h *Handler) write(w http.ResponseWriter, contentType string, v any) {
	w.Header().Set("Content-Type", contentType+";charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Write([]byte(xml.Header))
	enc := xml.NewEncoder(w)
	enc.Indent("", " ")
	if err := enc.Encode(v); err != nil {
		h.Logger.Warn("encode feed", "err", err)
	}
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	if errors.Is(err, library.ErrNotFound) {
		http.NotFound(w, nil)
		return
	}
	h.Logger.Error("opds", "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// baseFeed は全フィード共通のリンク (self, start, search) を付ける。
func (h *Handler) baseFeed(r *http.Request, id, title, kind string, pse pseOpts) *Feed {
	selfURI := r.URL.RequestURI()
	if orig, ok := r.Context().Value(origURICtxKey{}).(string); ok && orig != "" {
		selfURI = orig
	}
	f := NewFeed("urn:shoka:"+id, title, time.Now())
	f.Links = []Link{
		{Rel: "self", Href: h.url(selfURI), Type: kind},
		{Rel: "start", Href: h.urlWithPSE("/opds", pse), Type: TypeNavigation, Title: h.Title},
		{Rel: "search", Href: h.urlWithPSE("/opds/opensearch.xml", pse), Type: TypeOpenSearch},
		{Rel: "search", Href: h.urlWithPSE("/opds/search?q={searchTerms}", pse), Type: TypeAcquisition},
	}
	return f
}
