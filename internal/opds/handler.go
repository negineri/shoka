package opds

import (
	"encoding/xml"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/library"
)

// PageSize は 1 ページの件数。
const PageSize = 50

// Handler は OPDS カタログのハンドラ群。すべて認証済み (auth.UserFrom が非 nil) で呼ばれる前提。
type Handler struct {
	Lib     *library.Service
	BaseURL string // 例: https://opds.example.com (末尾スラッシュなし)
	Title   string
	Logger  *slog.Logger
}

// Register は mux に /opds 配下のルートを登録する。wrap には認証ミドルウェアを渡す。
func (h *Handler) Register(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	routes := map[string]http.HandlerFunc{
		"GET /opds":                  h.root,
		"GET /opds/{$}":              h.root,
		"GET /opds/recent":           h.recent,
		"GET /opds/all":              h.all,
		"GET /opds/search":           h.search,
		"GET /opds/opensearch.xml":   h.openSearch,
		"GET /opds/authors":          h.facets(library.FacetAuthor),
		"GET /opds/authors/{id}":     h.facetBooks(library.FacetAuthor),
		"GET /opds/series":           h.facets(library.FacetSeries),
		"GET /opds/series/{id}":      h.facetBooks(library.FacetSeries),
		"GET /opds/tags":             h.facets(library.FacetTag),
		"GET /opds/tags/{id}":        h.facetBooks(library.FacetTag),
		"GET /opds/books/{id}/file":  h.download,
		"GET /opds/books/{id}/cover": h.cover(false),
		"GET /opds/books/{id}/thumb": h.cover(true),
	}
	for pattern, fn := range routes {
		mux.Handle(pattern, wrap(fn))
	}
}

func (h *Handler) url(p string) string { return h.BaseURL + p }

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
func (h *Handler) baseFeed(r *http.Request, id, title, kind string) *Feed {
	f := NewFeed("urn:shoka:"+id, title, time.Now())
	f.Links = []Link{
		{Rel: "self", Href: h.url(r.URL.RequestURI()), Type: kind},
		{Rel: "start", Href: h.url("/opds"), Type: TypeNavigation, Title: h.Title},
		{Rel: "search", Href: h.url("/opds/opensearch.xml"), Type: TypeOpenSearch},
		{Rel: "search", Href: h.url("/opds/search?q={searchTerms}"), Type: TypeAcquisition},
	}
	return f
}

func (h *Handler) root(w http.ResponseWriter, r *http.Request) {
	f := h.baseFeed(r, "root", h.Title, TypeNavigation)
	f.Author = &Person{Name: auth.UserFrom(r.Context()).OPDSUsername}
	nav := func(id, title, desc, href, rel string) Entry {
		return Entry{ID: "urn:shoka:" + id, Title: title, Updated: f.Updated,
			Content: &Text{Type: "text", Value: desc},
			Links:   []Link{{Rel: rel, Href: h.url(href), Type: TypeAcquisition}}}
	}
	navNav := func(id, title, desc, href string) Entry {
		e := nav(id, title, desc, href, "subsection")
		e.Links[0].Type = TypeNavigation
		return e
	}
	f.Entries = []Entry{
		nav("recent", "最近追加された本", "追加日時の新しい順", "/opds/recent", RelSortNew),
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
	d := OpenSearchDescription{Xmlns: "http://a9.com/-/spec/opensearch/1.1/", ShortName: h.Title,
		Description: "タイトル・著者・シリーズで検索", InputEncoding: "UTF-8", OutputEncoding: "UTF-8"}
	d.URL.Type = TypeAcquisition
	d.URL.Template = h.url("/opds/search?q={searchTerms}")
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
		items, total, err := h.Lib.ListFacets(r.Context(), userID(r), kind, PageSize, (p-1)*PageSize)
		if err != nil {
			h.fail(w, err)
			return
		}
		f := h.baseFeed(r, fm.path, fm.title, TypeNavigation)
		h.paginate(f, "/opds/"+fm.path, nil, p, total, TypeNavigation)
		for _, it := range items {
			f.Entries = append(f.Entries, Entry{
				ID: fmt.Sprintf("urn:shoka:%s:%d", fm.path, it.ID), Title: it.Name, Updated: f.Updated,
				Content: &Text{Type: "text", Value: fmt.Sprintf("%d 冊", it.Count)},
				Links: []Link{{Rel: "subsection", Href: h.url(fmt.Sprintf("/opds/%s/%d", fm.path, it.ID)),
					Type: TypeAcquisition, Count: it.Count}},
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

func (h *Handler) paginate(f *Feed, basePath string, q url.Values, p, total int, kind string) {
	link := func(n int) string {
		v := url.Values{}
		for k, vs := range q {
			v[k] = vs
		}
		if n > 1 {
			v.Set("page", strconv.Itoa(n))
		}
		if len(v) == 0 {
			return h.url(basePath)
		}
		return h.url(basePath + "?" + v.Encode())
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
	books, total, err := h.Lib.ListBooks(r.Context(), userID(r), filter, order, PageSize, (p-1)*PageSize)
	if err != nil {
		h.fail(w, err)
		return
	}
	f := h.baseFeed(r, id, title, TypeAcquisition)
	f.Links = append(f.Links, Link{Rel: "up", Href: h.url("/opds"), Type: TypeNavigation})
	q := url.Values{}
	if filter.Query != "" {
		q.Set("q", filter.Query)
	}
	h.paginate(f, r.URL.Path, q, p, total, TypeAcquisition)
	for _, b := range books {
		f.Entries = append(f.Entries, h.bookEntry(b))
	}
	h.write(w, TypeAcquisition, f)
}

func (h *Handler) bookEntry(b *library.Book) Entry {
	e := Entry{
		ID:        "urn:uuid:" + b.ID,
		Title:     b.Title,
		Updated:   b.UpdatedAt.UTC().Format(time.RFC3339),
		Language:  b.Language,
		Publisher: b.Publisher,
		Issued:    b.Published,
	}
	for _, a := range b.Authors {
		e.Authors = append(e.Authors, Person{Name: a.Name, URI: h.url(fmt.Sprintf("/opds/authors/%d", a.ID))})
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
	if b.HasCover {
		v := "?v=" + strconv.FormatInt(b.UpdatedAt.Unix(), 10)
		e.Links = append(e.Links,
			Link{Rel: RelImage, Href: h.url(base + "/cover" + v), Type: "image/jpeg"},
			Link{Rel: RelThumbnail, Href: h.url(base + "/thumb" + v), Type: "image/jpeg"})
	}
	if b.Series != nil {
		e.Links = append(e.Links, Link{Rel: "related", Href: h.url(fmt.Sprintf("/opds/series/%d", b.Series.ID)),
			Type: TypeAcquisition, Title: b.Series.Name})
	}
	return e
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

// ContentDisposition は日本語ファイル名に対応した Content-Disposition を作る (RFC 6266 / 5987)。
func ContentDisposition(name string) string {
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
	return fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, ascii, enc.String())
}
