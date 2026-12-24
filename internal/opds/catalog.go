package opds

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/meta"
)

// PageSize は 1 ページの件数。
const PageSize = 50

const relSubsection = "subsection"

// shelf は固定の条件で並べた書籍一覧 (/opds/<path>)。
type shelf struct {
	path, title, desc, rel string
	filter                 library.BookFilter
	order                  library.Order
}

// shelves はルートに表示する順の書籍一覧。
var shelves = []shelf{
	{path: "recent", title: "最近追加された本", desc: "追加日時の新しい順", rel: RelSortNew,
		order: library.OrderRecent},
	{path: "reading", title: "読みかけの本", desc: "最近読んだ順", rel: relSubsection,
		filter: library.BookFilter{ReadStatus: library.ReadStatusReading}, order: library.OrderLastRead},
	{path: "unread", title: "未読の本", desc: "追加日時の新しい順", rel: relSubsection,
		filter: library.BookFilter{ReadStatus: library.ReadStatusUnread}, order: library.OrderRecent},
	{path: "all", title: "すべての本", desc: "タイトル順", rel: relSubsection,
		order: library.OrderTitle},
}

var facetMeta = map[library.FacetKind]struct{ path, title string }{
	library.FacetAuthor: {"authors", "著者"},
	library.FacetSeries: {"series", "シリーズ"},
	library.FacetTag:    {"tags", "タグ"},
}

func (h *Handler) root(w http.ResponseWriter, r *http.Request) {
	pse := parsePSE(r)
	f := h.baseFeed(r, "root", h.Title, TypeNavigation, pse)
	f.Author = &Person{Name: auth.UserFrom(r.Context()).OPDSUsername}
	nav := func(id, title, desc, rel, kind string) Entry {
		return Entry{ID: "urn:shoka:" + id, Title: title, Updated: f.Updated,
			Content: &Text{Type: "text", Value: desc},
			Links:   []Link{{Rel: rel, Href: h.urlWithPSE("/opds/"+id, pse), Type: kind}}}
	}
	for _, s := range shelves {
		f.Entries = append(f.Entries, nav(s.path, s.title, s.desc, s.rel, TypeAcquisition))
	}
	for _, kind := range []library.FacetKind{library.FacetAuthor, library.FacetSeries, library.FacetTag} {
		fm := facetMeta[kind]
		f.Entries = append(f.Entries, nav(fm.path, fm.title, fm.title+"別", relSubsection, TypeNavigation))
	}
	h.write(w, TypeNavigation, f)
}

func (h *Handler) shelf(s shelf) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.bookList(w, r, s.path, s.title, s.filter, s.order)
	}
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
	pse := parsePSE(r)
	d := OpenSearchDescription{Xmlns: "http://a9.com/-/spec/opensearch/1.1/", ShortName: h.Title,
		Description: "タイトル・著者・シリーズ・タグ・出版社で検索", InputEncoding: "UTF-8", OutputEncoding: "UTF-8"}
	d.URL.Type = TypeAcquisition
	d.URL.Template = h.urlWithPSE("/opds/search?q={searchTerms}", pse)
	h.write(w, TypeOpenSearch, d)
}

func (h *Handler) facets(kind library.FacetKind) http.HandlerFunc {
	fm := facetMeta[kind]
	return func(w http.ResponseWriter, r *http.Request) {
		p := page(r)
		pse := parsePSE(r)
		items, total, err := h.Lib.ListFacets(r.Context(), userID(r), kind, PageSize, (p-1)*PageSize)
		if err != nil {
			h.fail(w, err)
			return
		}
		f := h.baseFeed(r, fm.path, fm.title, TypeNavigation, pse)
		h.paginate(f, "/opds/"+fm.path, pse, url.Values{}, p, total, TypeNavigation)
		for _, it := range items {
			links := []Link{{Rel: relSubsection, Href: h.urlWithPSE(fmt.Sprintf("/opds/%s/%d", fm.path, it.ID), pse),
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

func (h *Handler) paginate(f *Feed, basePath string, pse pseOpts, q url.Values, p, total int, kind string) {
	link := func(n int) string {
		v := url.Values{}
		for k, vs := range q {
			v[k] = vs
		}
		if n > 1 {
			v.Set("page", strconv.Itoa(n))
		}
		u := h.urlWithPSE(basePath, pse)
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
	books, total, err := h.Lib.ListBooks(r.Context(), userID(r), filter, order, PageSize, (p-1)*PageSize)
	if err != nil {
		h.fail(w, err)
		return
	}
	f := h.baseFeed(r, id, title, TypeAcquisition, pse)
	f.Links = append(f.Links, Link{Rel: "up", Href: h.urlWithPSE("/opds", pse), Type: TypeNavigation})
	q := url.Values{}
	if filter.Query != "" {
		q.Set("q", filter.Query)
	}
	h.paginate(f, r.URL.Path, pse, q, p, total, TypeAcquisition)
	for _, b := range books {
		f.Entries = append(f.Entries, h.bookEntry(b, pse))
	}
	h.write(w, TypeAcquisition, f)
}

func (h *Handler) bookEntry(b *library.Book, pse pseOpts) Entry {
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
		e.Authors = append(e.Authors, Person{Name: a.Name, URI: h.urlWithPSE(fmt.Sprintf("/opds/authors/%d", a.ID), pse)})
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
			Href:     h.urlWithPSE(base+"/pages/{pageNumber}", pse),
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
		e.Links = append(e.Links, Link{Rel: "related", Href: h.urlWithPSE(fmt.Sprintf("/opds/series/%d", b.Series.ID), pse),
			Type: TypeAcquisition, Title: b.Series.Name})
	}
	return e
}

func (h *Handler) coverLinks(bookID string, updatedAt time.Time) []Link {
	base := "/opds/books/" + bookID
	v := "?v=" + strconv.FormatInt(updatedAt.Unix(), 10)
	return []Link{
		{Rel: RelImage, Href: h.url(base + "/cover" + v), Type: meta.MIMEJPEG},
		{Rel: RelThumbnail, Href: h.url(base + "/thumb" + v), Type: meta.MIMEJPEG},
	}
}
