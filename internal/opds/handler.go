package opds

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/meta"
)

// PageSize は 1 ページの件数。
const PageSize = 50

// pseFormats クエリパラメータで無変換配信を許可できる形式。
var pseFormatMIMEs = map[string]string{
	"jxl":  "image/jxl",
	"webp": "image/webp",
	"avif": "image/avif",
}

// Handler は OPDS カタログのハンドラ群。すべて認証済み (auth.UserFrom が非 nil) で呼ばれる前提。
type Handler struct {
	Lib     *library.Service
	BaseURL string // 例: https://opds.example.com (末尾スラッシュなし)
	Title   string
	Logger  *slog.Logger
	// CORS は別オリジンのブラウザからのアクセスを許可する設定。nil または Origins が空なら CORS ヘッダーを付けない。
	CORS *CORS
}

// Register は mux に /opds 配下のルートを登録する。wrap には認証ミドルウェアを渡す。
func (h *Handler) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	routes := map[string]http.HandlerFunc{
		"GET /opds":                               h.root,
		"GET /opds/{$}":                           h.root,
		"GET /opds/recent":                        h.recent,
		"GET /opds/reading":                       h.reading,
		"GET /opds/unread":                        h.unread,
		"GET /opds/all":                           h.all,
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
	inner := http.NewServeMux()
	for pattern, fn := range routes {
		inner.HandleFunc(pattern, fn)
		// CORS は認証より外側に置き、401 / 429 にもヘッダーを付ける。
		mux.Handle(pattern, h.CORS.Wrap(wrap(fn)))
	}
	// クエリを落とす OPDS クライアント (ComicShare の検索など) 向けに、/opds/pse/<opts>/... 形式も受け付ける。
	mux.Handle("GET /opds/pse/", h.CORS.Wrap(wrap(h.withPSEPrefix(inner))))
	if h.CORS != nil && len(h.CORS.Origins) > 0 {
		// プリフライトには Authorization が付かないので、認証を通さずに答える。
		mux.HandleFunc("OPTIONS /opds", h.CORS.Preflight)
		mux.HandleFunc("OPTIONS /opds/", h.CORS.Preflight)
	}
}

type (
	pseCtxKey     struct{}
	origURICtxKey struct{}
)

// withPSEPrefix は /opds/pse/<opts>/... のプレフィックスを解釈し、PSE 設定と元の URI を
// コンテキストに載せて内部 mux へ渡す。不正なオプションは 404 を返す。
func (h *Handler) withPSEPrefix(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seg, ok := strings.CutPrefix(r.URL.Path, "/opds/pse/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		optsStr, rest, hasSlash := strings.Cut(seg, "/")
		pse, ok := parsePSEPath(optsStr)
		if !ok {
			http.NotFound(w, r)
			return
		}
		target := "/opds"
		if hasSlash && rest != "" {
			target += "/" + rest
		}
		ctx := context.WithValue(r.Context(), pseCtxKey{}, pse)
		ctx = context.WithValue(ctx, origURICtxKey{}, r.URL.RequestURI())
		r2 := r.Clone(ctx)
		r2.URL.Path = target
		r2.URL.RawPath = ""
		next.ServeHTTP(w, r2)
	})
}

func (h *Handler) url(p string) string { return h.BaseURL + p }

// urlWithPSE は /opds 配下のパス p に PSE 関連のプレフィックス (pseOpts.path) を付ける。
func (h *Handler) urlWithPSE(p, psePath string) string {
	if psePath == "" {
		return h.url(p)
	}
	return h.url("/opds/pse/" + psePath + strings.TrimPrefix(p, "/opds"))
}

// pseQualityPresets は pseQuality で選べる圧縮プリセット (長辺上限 px, JPEG 品質, WebP 品質)。
var pseQualityPresets = map[string]struct{ maxLongSide, jpegQuality, webpQuality int }{
	"low":    {1600, 70, 65},
	"medium": {2048, 80, 75},
}

// pseOpts はクライアントが OPDS URL に付けた PSE 関連の設定。パス (/opds/pse/<opts>) として全リンクに引き継ぐ。
type pseOpts struct {
	path        string          // 正規化済みパスセグメント (例: "low-jxl-webp")
	formats     []string        // 正規化・昇順ソート済み pseFormats (例: ["jxl", "webp"])
	passthrough map[string]bool // 無変換配信を許可する MIME type
	quality     string          // 圧縮プリセット名 (空なら圧縮しない)
}

func formatPSEPath(quality string, formats []string) string {
	tokens := make([]string, 0, 1+len(formats))
	if quality != "" {
		tokens = append(tokens, quality)
	}
	tokens = append(tokens, formats...)
	return strings.Join(tokens, "-")
}

func parsePSEPath(seg string) (pseOpts, bool) {
	if seg == "" {
		return pseOpts{}, false
	}
	var o pseOpts
	seenFmt := map[string]bool{}
	for _, part := range strings.Split(seg, "-") {
		tok := strings.ToLower(part)
		if tok == "" {
			return pseOpts{}, false
		}
		if _, ok := pseQualityPresets[tok]; ok {
			if o.quality != "" && o.quality != tok {
				return pseOpts{}, false
			}
			o.quality = tok
			continue
		}
		if mime, ok := pseFormatMIMEs[tok]; ok {
			if !seenFmt[tok] {
				seenFmt[tok] = true
				o.formats = append(o.formats, tok)
				if o.passthrough == nil {
					o.passthrough = map[string]bool{}
				}
				o.passthrough[mime] = true
			}
			continue
		}
		return pseOpts{}, false
	}
	sort.Strings(o.formats)
	return o, true
}

func parsePSE(r *http.Request) pseOpts {
	var o pseOpts
	if fromPath, ok := r.Context().Value(pseCtxKey{}).(pseOpts); ok {
		o = fromPath
	}
	if fmts, mimes := parsePSEFormats(r); len(fmts) > 0 {
		o.formats = fmts
		o.passthrough = mimes
	}
	if q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("pseQuality"))); q != "" {
		if _, ok := pseQualityPresets[q]; ok {
			o.quality = q
		}
	}
	o.path = formatPSEPath(o.quality, o.formats)
	return o
}

// encoding は圧縮プリセットからページのエンコード設定を返す。
// クライアントが pseFormats で WebP を受け付けるなら WebP、そうでなければ JPEG で出力する。
func (o pseOpts) encoding() meta.PageEncoding {
	p, ok := pseQualityPresets[o.quality]
	if !ok {
		return meta.PageEncoding{}
	}
	if o.passthrough["image/webp"] {
		return meta.PageEncoding{MaxLongSide: p.maxLongSide, Quality: p.webpQuality, Format: "image/webp"}
	}
	return meta.PageEncoding{MaxLongSide: p.maxLongSide, Quality: p.jpegQuality, Format: "image/jpeg"}
}

func (o pseOpts) pageOptions() library.PageOptions {
	return library.PageOptions{Passthrough: o.passthrough, Encoding: o.encoding()}
}

func parsePSEFormats(r *http.Request) (tokens []string, mimes map[string]bool) {
	raw := r.URL.Query().Get("pseFormats")
	if raw == "" {
		return nil, nil
	}
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		tok := strings.ToLower(strings.TrimSpace(part))
		mime, ok := pseFormatMIMEs[tok]
		if !ok || seen[tok] {
			continue
		}
		seen[tok] = true
		tokens = append(tokens, tok)
		if mimes == nil {
			mimes = map[string]bool{}
		}
		mimes[mime] = true
	}
	if len(tokens) == 0 {
		return nil, nil
	}
	sort.Strings(tokens)
	return tokens, mimes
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
func (h *Handler) baseFeed(r *http.Request, id, title, kind, pf string) *Feed {
	selfURI := r.URL.RequestURI()
	if orig, ok := r.Context().Value(origURICtxKey{}).(string); ok && orig != "" {
		selfURI = orig
	}
	f := NewFeed("urn:shoka:"+id, title, time.Now())
	f.Links = []Link{
		{Rel: "self", Href: h.url(selfURI), Type: kind},
		{Rel: "start", Href: h.urlWithPSE("/opds", pf), Type: TypeNavigation, Title: h.Title},
		{Rel: "search", Href: h.urlWithPSE("/opds/opensearch.xml", pf), Type: TypeOpenSearch},
		{Rel: "search", Href: h.urlWithPSE("/opds/search?q={searchTerms}", pf), Type: TypeAcquisition},
	}
	return f
}

func (h *Handler) root(w http.ResponseWriter, r *http.Request) {
	pf := parsePSE(r).path
	f := h.baseFeed(r, "root", h.Title, TypeNavigation, pf)
	f.Author = &Person{Name: auth.UserFrom(r.Context()).OPDSUsername}
	nav := func(id, title, desc, href, rel string) Entry {
		return Entry{ID: "urn:shoka:" + id, Title: title, Updated: f.Updated,
			Content: &Text{Type: "text", Value: desc},
			Links:   []Link{{Rel: rel, Href: h.urlWithPSE(href, pf), Type: TypeAcquisition}}}
	}
	navNav := func(id, title, desc, href string) Entry {
		e := nav(id, title, desc, href, "subsection")
		e.Links[0].Type = TypeNavigation
		return e
	}
	f.Entries = []Entry{
		nav("recent", "最近追加された本", "追加日時の新しい順", "/opds/recent", RelSortNew),
		nav("reading", "読みかけの本", "最近読んだ順", "/opds/reading", "subsection"),
		nav("unread", "未読の本", "追加日時の新しい順", "/opds/unread", "subsection"),
		nav("all", "すべての本", "タイトル順", "/opds/all", "subsection"),
		navNav("authors", "著者", "著者別", "/opds/authors"),
		navNav("series", "シリーズ", "シリーズ別", "/opds/series"),
		navNav("tags", "タグ", "タグ別", "/opds/tags"),
	}
	h.write(w, TypeNavigation, f)
}

func (h *Handler) recent(w http.ResponseWriter, r *http.Request) {
	h.bookList(w, r, "recent", "最近追加された本", library.BookFilter{}, library.OrderRecent)
}

func (h *Handler) reading(w http.ResponseWriter, r *http.Request) {
	h.bookList(w, r, "reading", "読みかけの本", library.BookFilter{ReadStatus: library.ReadStatusReading}, library.OrderLastRead)
}

func (h *Handler) unread(w http.ResponseWriter, r *http.Request) {
	h.bookList(w, r, "unread", "未読の本", library.BookFilter{ReadStatus: library.ReadStatusUnread}, library.OrderRecent)
}

func (h *Handler) all(w http.ResponseWriter, r *http.Request) {
	h.bookList(w, r, "all", "すべての本", library.BookFilter{}, library.OrderTitle)
}

func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) > 200 {
		http.Error(w, "query too long", http.StatusBadRequest)
		return
	}
	h.bookList(w, r, "search", fmt.Sprintf("検索: %s", q), library.BookFilter{Query: q}, library.OrderTitle)
}

func (h *Handler) openSearch(w http.ResponseWriter, r *http.Request) {
	pf := parsePSE(r).path
	d := OpenSearchDescription{Xmlns: "http://a9.com/-/spec/opensearch/1.1/", ShortName: h.Title,
		Description: "タイトル・著者・シリーズ・タグ・出版社で検索", InputEncoding: "UTF-8", OutputEncoding: "UTF-8"}
	d.URL.Type = TypeAcquisition
	d.URL.Template = h.urlWithPSE("/opds/search?q={searchTerms}", pf)
	h.write(w, TypeOpenSearch, d)
}

var facetMeta = map[library.FacetKind]struct{ path, title string }{
	library.FacetAuthor: {"authors", "著者"},
	library.FacetSeries: {"series", "シリーズ"},
	library.FacetTag:    {"tags", "タグ"},
}

func (h *Handler) facets(kind library.FacetKind) http.HandlerFunc {
	fm := facetMeta[kind]
	return func(w http.ResponseWriter, r *http.Request) {
		p := page(r)
		pse := parsePSE(r)
		pf := pse.path
		items, total, err := h.Lib.ListFacets(r.Context(), userID(r), kind, PageSize, (p-1)*PageSize)
		if err != nil {
			h.fail(w, err)
			return
		}
		f := h.baseFeed(r, fm.path, fm.title, TypeNavigation, pf)
		h.paginate(f, "/opds/"+fm.path, pf, url.Values{}, p, total, TypeNavigation)
		for _, it := range items {
			links := []Link{{Rel: "subsection", Href: h.urlWithPSE(fmt.Sprintf("/opds/%s/%d", fm.path, it.ID), pf),
				Type: TypeAcquisition, Count: it.Count}}
			if it.CoverBookID != "" {
				links = append(links, h.coverLinks(it.CoverBookID, it.CoverUpdatedAt)...)
			}
			f.Entries = append(f.Entries, Entry{
				ID: fmt.Sprintf("urn:shoka:%s:%d", fm.path, it.ID), Title: it.Name, Updated: f.Updated,
				Content: &Text{Type: "text", Value: fmt.Sprintf("%d 冊", it.Count)},
				Links:   links,
			})
		}
		h.write(w, TypeNavigation, f)
	}
}

func (h *Handler) facetBooks(kind library.FacetKind) http.HandlerFunc {
	fm := facetMeta[kind]
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		name, err := h.Lib.FacetName(r.Context(), userID(r), kind, id)
		if err != nil {
			h.fail(w, err)
			return
		}
		var filter library.BookFilter
		order := library.OrderTitle
		switch kind {
		case library.FacetAuthor:
			filter.AuthorID = id
		case library.FacetSeries:
			filter.SeriesID = id
			order = library.OrderSeries
		case library.FacetTag:
			filter.TagID = id
		}
		h.bookList(w, r, fmt.Sprintf("%s:%d", fm.path, id), name, filter, order)
	}
}

func (h *Handler) paginate(f *Feed, basePath, pf string, q url.Values, p, total int, kind string) {
	link := func(n int) string {
		v := url.Values{}
		for k, vs := range q {
			v[k] = vs
		}
		if n > 1 {
			v.Set("page", strconv.Itoa(n))
		}
		u := h.urlWithPSE(basePath, pf)
		if len(v) == 0 {
			return u
		}
		return u + "?" + v.Encode()
	}
	last := max(1, (total+PageSize-1)/PageSize)
	if p > 1 {
		f.Links = append(f.Links, Link{Rel: "first", Href: link(1), Type: kind}, Link{Rel: "previous", Href: link(p - 1), Type: kind})
	}
	if p < last {
		f.Links = append(f.Links, Link{Rel: "next", Href: link(p + 1), Type: kind}, Link{Rel: "last", Href: link(last), Type: kind})
	}
	per, start := PageSize, (p-1)*PageSize+1
	f.TotalResults, f.ItemsPerPage, f.StartIndex = &total, &per, &start
}

func (h *Handler) bookList(w http.ResponseWriter, r *http.Request, id, title string, filter library.BookFilter, order library.Order) {
	p := page(r)
	pse := parsePSE(r)
	pf := pse.path
	books, total, err := h.Lib.ListBooks(r.Context(), userID(r), filter, order, PageSize, (p-1)*PageSize)
	if err != nil {
		h.fail(w, err)
		return
	}
	f := h.baseFeed(r, id, title, TypeAcquisition, pf)
	f.Links = append(f.Links, Link{Rel: "up", Href: h.urlWithPSE("/opds", pf), Type: TypeNavigation})
	q := url.Values{}
	if filter.Query != "" {
		q.Set("q", filter.Query)
	}
	h.paginate(f, r.URL.Path, pf, q, p, total, TypeAcquisition)
	for _, b := range books {
		f.Entries = append(f.Entries, h.bookEntry(b, pse))
	}
	h.write(w, TypeAcquisition, f)
}

func (h *Handler) bookEntry(b *library.Book, pse pseOpts) Entry {
	pf := pse.path
	updated := b.MTime
	if updated.Unix() <= 0 {
		updated = b.UpdatedAt
	}
	e := Entry{
		ID:        "urn:uuid:" + b.ID,
		Title:     b.Title,
		Updated:   updated.UTC().Format(time.RFC3339),
		Language:  b.Language,
		Publisher: b.Publisher,
		Issued:    b.Published,
	}
	for _, a := range b.Authors {
		e.Authors = append(e.Authors, Person{Name: a.Name, URI: h.urlWithPSE(fmt.Sprintf("/opds/authors/%d", a.ID), pf)})
	}
	for _, t := range b.Tags {
		e.Categories = append(e.Categories, Category{Term: t.Name, Label: t.Name})
	}
	summary := b.Description
	if b.Series != nil {
		s := b.Series.Name
		if b.SeriesIndex != nil {
			s += " #" + strconv.FormatFloat(*b.SeriesIndex, 'f', -1, 64)
		}
		summary = strings.TrimSpace(s + "\n" + summary)
	}
	if summary != "" {
		e.Summary = &Text{Type: "text", Value: summary}
	}
	base := "/opds/books/" + b.ID
	e.Links = append(e.Links, Link{Rel: RelAcquisition, Href: h.url(base + "/file"), Type: b.MIME,
		Title: path.Base(b.RelPath), Length: b.Size})
	if b.PageCount > 0 {
		stream := Link{
			Rel:      RelStream,
			Href:     h.urlWithPSE(base+"/pages/{pageNumber}", pf),
			Type:     pse.streamMIME(b),
			PSECount: b.PageCount,
		}
		if b.LastReadPage > 0 {
			stream.PSELastRead = b.LastReadPage
			if b.LastReadAt != nil {
				stream.PSELastReadDate = b.LastReadAt.UTC().Format(time.RFC3339)
			}
		}
		e.Links = append(e.Links, stream)
	}
	if b.HasCover {
		e.Links = append(e.Links, h.coverLinks(b.ID, b.UpdatedAt)...)
	}
	if b.Series != nil {
		e.Links = append(e.Links, Link{Rel: "related", Href: h.urlWithPSE(fmt.Sprintf("/opds/series/%d", b.Series.ID), pf),
			Type: TypeAcquisition, Title: b.Series.Name})
	}
	return e
}

// streamMIME は stream リンクの type 属性を返す。圧縮配信時は出力形式そのもの。
func (o pseOpts) streamMIME(b *library.Book) string {
	if enc := o.encoding(); enc.Enabled() {
		return enc.ContentType()
	}
	return streamMIME(b, o.passthrough)
}

// streamMIME は OPDS-PSE の stream リンクに付与する type 属性を返す。
// 配信される画像形式 (非汎用形式は passthrough 指定がなければ image/jpeg に変換) のページ数を集計し、
// 単独最多の形式を返す。PDF や同数混在時は image/jpeg にフォールバックする。
func streamMIME(b *library.Book, passthrough map[string]bool) string {
	if b.MIME != meta.MIMEEPUB || len(b.PageMIMEs) == 0 {
		return "image/jpeg"
	}
	counts := map[string]int{}
	for mime, n := range b.PageMIMEs {
		delivered := "image/jpeg"
		if meta.IsUniversalImageMIME(mime) || passthrough[mime] {
			delivered = mime
		}
		counts[delivered] += n
	}
	best := "image/jpeg"
	bestCount := 0
	tie := false
	for mime, n := range counts {
		switch {
		case n > bestCount:
			best = mime
			bestCount = n
			tie = false
		case n == bestCount:
			tie = true
		}
	}
	if tie || bestCount == 0 {
		return "image/jpeg"
	}
	return best
}

func (h *Handler) pageImage(w http.ResponseWriter, r *http.Request) {
	pageNum, err := strconv.Atoi(r.PathValue("pageNumber"))
	if err != nil || pageNum < 0 {
		http.NotFound(w, r)
		return
	}
	uid := userID(r)
	b, err := h.Lib.GetBook(r.Context(), uid, r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	if b.PageCount <= 0 || pageNum >= b.PageCount {
		http.NotFound(w, r)
		return
	}
	opts := parsePSE(r).pageOptions()
	pg, err := h.Lib.GetPage(r.Context(), uid, b, pageNum, opts)
	if err != nil {
		if errors.Is(err, library.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		var tooLarge *meta.EntryTooLargeError
		if errors.As(err, &tooLarge) {
			h.Logger.Warn("page entry too large", "book", b.ID, "page", pageNum, "size", tooLarge.Size, "limit", tooLarge.Limit)
			img, rerr := meta.RenderErrorPage(
				"FILE TOO LARGE",
				fmt.Sprintf("Page %d cannot be displayed.", pageNum+1),
				fmt.Sprintf("Size: %s", formatByteSize(tooLarge.Size)),
				fmt.Sprintf("Limit: %s", formatByteSize(tooLarge.Limit)),
			)
			if rerr == nil {
				w.Header().Set("Content-Type", "image/jpeg")
				w.Header().Set("Cache-Control", "no-store")
				http.ServeContent(w, r, "", b.MTime, bytes.NewReader(img))
				return
			}
			h.Logger.Warn("render error page", "err", rerr)
		}
		h.Logger.Warn("get page", "book", b.ID, "page", pageNum, "err", err)
		http.Error(w, "failed to load page", http.StatusBadGateway)
		return
	}
	if r.Method == http.MethodGet {
		if err := h.Lib.UpdateLastRead(r.Context(), uid, b.ID, pageNum+1); err != nil {
			h.Logger.Warn("update last read", "book", b.ID, "page", pageNum+1, "err", err)
		}
		h.Lib.PrefetchAround(uid, b, pageNum, opts)
	}
	w.Header().Set("Content-Type", pg.ContentType)
	if pg.Filename != "" {
		w.Header().Set("Content-Disposition", formatContentDisposition("inline", pg.Filename))
	}
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, pg.Filename, b.MTime, bytes.NewReader(pg.Data))
}

func formatByteSize(n uint64) string {
	const mib = 1 << 20
	if n >= mib {
		if n%mib == 0 {
			return fmt.Sprintf("%d MiB", n/mib)
		}
		return fmt.Sprintf("%.1f MiB", float64(n)/mib)
	}
	const kib = 1 << 10
	if n >= kib {
		return fmt.Sprintf("%.1f KiB", float64(n)/kib)
	}
	return fmt.Sprintf("%d B", n)
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request) {
	uid := userID(r)
	b, err := h.Lib.GetBook(r.Context(), uid, r.PathValue("id"))
	if err != nil {
		h.fail(w, err)
		return
	}
	f, err := h.Lib.OpenBook(r.Context(), uid, b)
	if err != nil {
		h.Logger.Warn("open book", "book", b.ID, "err", err)
		http.Error(w, "failed to open the book on the storage server", http.StatusBadGateway)
		return
	}
	defer f.Close()
	name := path.Base(b.RelPath)
	w.Header().Set("Content-Type", b.MIME)
	w.Header().Set("Content-Disposition", ContentDisposition(name))
	w.Header().Set("Cache-Control", "private, no-cache")
	http.ServeContent(w, r, name, b.MTime, f)
}

func (h *Handler) coverLinks(bookID string, updatedAt time.Time) []Link {
	base := "/opds/books/" + bookID
	v := "?v=" + strconv.FormatInt(updatedAt.Unix(), 10)
	return []Link{
		{Rel: RelImage, Href: h.url(base + "/cover" + v), Type: "image/jpeg"},
		{Rel: RelThumbnail, Href: h.url(base + "/thumb" + v), Type: "image/jpeg"},
	}
}

func (h *Handler) cover(thumb bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := h.Lib.Covers().Path(userID(r), r.PathValue("id"), thumb)
		if p == "" {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(p) //nolint:gosec // Covers.Path は UUID 形式の ID のみ受け付ける
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			h.fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "private, max-age=604800")
		http.ServeContent(w, r, "", st.ModTime(), f)
	}
}

// ContentDisposition は日本語ファイル名に対応した attachment 用 Content-Disposition を作る (RFC 6266 / 5987)。
func ContentDisposition(name string) string {
	return formatContentDisposition("attachment", name)
}

func formatContentDisposition(disposition, name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	var enc strings.Builder
	for _, c := range []byte(name) {
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') || strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			enc.WriteByte(c)
		} else {
			fmt.Fprintf(&enc, "%%%02X", c)
		}
	}
	return fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disposition, ascii, enc.String())
}
