package opds

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/negineri/shoka/internal/auth"
	"github.com/negineri/shoka/internal/cors"
	"github.com/negineri/shoka/internal/crypto"
	"github.com/negineri/shoka/internal/db"
	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/meta"
	"github.com/negineri/shoka/internal/smbfs"
)

func writeEPUB(t *testing.T, p, title, author string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) { w, _ := zw.Create(name); w.Write(data) }
	var img bytes.Buffer
	png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 10, 15)))
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
	add("cover.png", img.Bytes())
	add("c.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:title>%s</dc:title><dc:creator>%s</dc:creator><dc:subject>SF</dc:subject>
<meta name="calibre:series" content="S"/><meta name="calibre:series_index" content="1"/></metadata>
<manifest><item id="c" href="cover.png" media-type="image/png" properties="cover-image"/></manifest></package>`, title, author))
	zw.Close()
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, buf.Bytes(), 0o644)
}

type fixture struct {
	srv   *httptest.Server
	pw    map[string]string
	books map[string]string // username → book ID
}

func setup(t *testing.T) *fixture {
	t.Helper()
	return setupWithCORS(t, nil)
}

func setupWithCORS(t *testing.T, policy *cors.Policy) *fixture {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	box, _ := crypto.New(bytes.Repeat([]byte{2}, 32))
	lib, err := library.NewService(library.Options{Store: library.NewStore(d), Box: box, DataDir: t.TempDir(),
		Dial: func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) { return smbfs.LocalFS{Root: c.Host}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	as := auth.NewStore(d)
	fx := &fixture{pw: map[string]string{}, books: map[string]string{}}
	for _, name := range []string{"alice", "bob"} {
		u, _ := as.UpsertUser(ctx, "sub-"+name, "", "", name)
		fx.pw[name], _ = as.CreateAppPassword(ctx, u.ID, "")
		dir := t.TempDir()
		writeEPUB(t, filepath.Join(dir, "x", name+" 本.epub"), name+"'s book", "Author "+name)
		id, _ := lib.CreateSource(ctx, &library.Source{UserID: u.ID, Name: "s", Host: dir, Share: "s", SMBUser: "u", Enabled: true})
		enc, _ := lib.SealPassword(id, "pw")
		lib.SetSourcePassword(ctx, u.ID, id, enc)
		src, _ := lib.GetSource(ctx, u.ID, id)
		if _, err := lib.ScanSource(ctx, src); err != nil {
			t.Fatal(err)
		}
		books, _, _ := lib.ListBooks(ctx, u.ID, library.BookFilter{}, library.OrderTitle, 10, 0)
		fx.books[name] = books[0].ID
	}
	mux := http.NewServeMux()
	ba := &auth.BasicAuth{Store: as, Limiter: auth.NewRateLimiter(100, 0), Realm: "OPDS"}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	h := &Handler{Lib: lib, BaseURL: srv.URL, Title: "Test", Logger: slog.New(slog.DiscardHandler), CORS: policy}
	h.Register(mux, ba.Wrap)
	fx.srv = srv
	return fx
}

func (fx *fixture) get(t *testing.T, user, p string, hdr ...string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("GET", fx.srv.URL+p, nil)
	if user != "" {
		req.SetBasicAuth(user, fx.pw[user])
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func decodeFeed(t *testing.T, res *http.Response) *Feed {
	t.Helper()
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	var f Feed
	if err := xml.NewDecoder(res.Body).Decode(&f); err != nil {
		t.Fatal(err)
	}
	return &f
}

func TestCatalog(t *testing.T) {
	fx := setup(t)
	if res := fx.get(t, "", "/opds"); res.StatusCode != 401 {
		t.Errorf("anonymous: %d", res.StatusCode)
	}

	root := decodeFeed(t, fx.get(t, "alice", "/opds"))
	if len(root.Entries) != 7 {
		t.Errorf("root entries = %d", len(root.Entries))
	}
	if !strings.HasPrefix(fx.get(t, "alice", "/opds").Header.Get("Content-Type"), TypeNavigation) {
		t.Error("root content type")
	}

	all := decodeFeed(t, fx.get(t, "alice", "/opds/all"))
	if len(all.Entries) != 1 || all.Entries[0].Title != "alice's book" {
		t.Fatalf("all = %+v", all.Entries)
	}
	e := all.Entries[0]
	rels := map[string]Link{}
	for _, l := range e.Links {
		rels[l.Rel] = l
	}
	if rels[RelAcquisition].Type != "application/epub+zip" || rels[RelThumbnail].Href == "" || rels["related"].Href == "" {
		t.Errorf("links = %+v", e.Links)
	}
	if len(e.Authors) != 1 || len(e.Categories) != 1 {
		t.Errorf("entry = %+v", e)
	}

	for _, p := range []string{"/opds/recent", "/opds/reading", "/opds/unread", "/opds/authors", "/opds/series", "/opds/tags", "/opds/opensearch.xml"} {
		if res := fx.get(t, "alice", p); res.StatusCode != 200 {
			t.Errorf("%s: %d", p, res.StatusCode)
		}
	}
	for _, p := range []string{"/opds/authors", "/opds/series", "/opds/tags"} {
		feed := decodeFeed(t, fx.get(t, "alice", p))
		if len(feed.Entries) != 1 {
			t.Fatalf("%s entries = %+v", p, feed.Entries)
		}
		frels := map[string]Link{}
		for _, l := range feed.Entries[0].Links {
			frels[l.Rel] = l
		}
		for _, rel := range []string{RelImage, RelThumbnail} {
			l, ok := frels[rel]
			if !ok || l.Type != "image/jpeg" {
				t.Errorf("%s missing %s link: %+v", p, rel, feed.Entries[0].Links)
				continue
			}
			res := fx.get(t, "alice", strings.TrimPrefix(l.Href, fx.srv.URL))
			if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/jpeg" {
				t.Errorf("%s %s fetch: status=%d ct=%q", p, rel, res.StatusCode, res.Header.Get("Content-Type"))
			}
		}
	}

	authors := decodeFeed(t, fx.get(t, "alice", "/opds/authors"))
	if len(authors.Entries) != 1 {
		t.Fatalf("authors = %+v", authors.Entries)
	}
	byAuthor := decodeFeed(t, fx.get(t, "alice", strings.TrimPrefix(authors.Entries[0].Links[0].Href, fx.srv.URL)))
	if len(byAuthor.Entries) != 1 {
		t.Errorf("by author = %d", len(byAuthor.Entries))
	}

	search := decodeFeed(t, fx.get(t, "alice", "/opds/search?q=alice"))
	if len(search.Entries) != 1 {
		t.Errorf("search = %d", len(search.Entries))
	}
	if s := decodeFeed(t, fx.get(t, "alice", "/opds/search?q=bob")); len(s.Entries) != 0 {
		t.Errorf("search leaks other user's books")
	}

	// ダウンロード (Range、日本語ファイル名)。
	res := fx.get(t, "alice", strings.TrimPrefix(rels[RelAcquisition].Href, fx.srv.URL), "Range", "bytes=0-3")
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 206 || string(body) != "PK\x03\x04" {
		t.Errorf("range download: %d %q", res.StatusCode, body)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.Contains(cd, "filename*=UTF-8''alice%20%E6%9C%AC.epub") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if res := fx.get(t, "alice", strings.TrimPrefix(rels[RelThumbnail].Href, fx.srv.URL)); res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("thumb: %d", res.StatusCode)
	}

	// 他ユーザーの書籍には到達できない。
	for _, p := range []string{"/file", "/cover", "/thumb"} {
		if res := fx.get(t, "bob", "/opds/books/"+fx.books["alice"]+p); res.StatusCode != 404 {
			t.Errorf("bob accessing alice's %s: %d", p, res.StatusCode)
		}
	}
	if res := fx.get(t, "bob", "/opds/books/../../etc/passwd/thumb"); res.StatusCode == 200 {
		t.Error("traversal")
	}
}

func TestContentDisposition(t *testing.T) {
	got := ContentDisposition(`a;b "本".pdf`)
	want := `attachment; filename="a;b ___.pdf"; filename*=UTF-8''a%3Bb%20%22%E6%9C%AC%22.pdf`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// 4x4 赤単色の最小 JPEG XL バイト列。
var testJXL = []byte{
	0xff, 0x0a, 0x18, 0x90, 0x01, 0x00, 0x13, 0x88, 0x02, 0x00, 0xc0, 0x00,
	0xb5, 0x9f, 0x20, 0x00, 0x00, 0x15, 0x2a, 0xa3, 0x8c, 0x1b, 0xbc, 0x9c,
	0xeb, 0xf9, 0xf2, 0x43, 0x87, 0xc5, 0xb4, 0x8d, 0xeb, 0x0c, 0x6d, 0xb5,
	0x6d, 0x61, 0x09, 0x63, 0xb3, 0xbd, 0x30, 0x48, 0x48, 0x38, 0x83, 0x8d,
	0x8b, 0x04, 0xdf, 0x9c, 0xa5, 0x91, 0x69, 0x06, 0x24, 0xa2, 0x92, 0x04,
}

func writeFixedEPUB(t *testing.T, p, title string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) { w, _ := zw.Create(name); w.Write(data) }
	var p0 bytes.Buffer
	png.Encode(&p0, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
	add("c.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
 <dc:title>%s</dc:title><dc:creator>Manga Author</dc:creator>
 <meta name="calibre:series" content="MangaSeries"/>
 <meta property="rendition:layout">pre-paginated</meta>
</metadata>
<manifest>
 <item id="p1" href="p1.xhtml" media-type="application/xhtml+xml"/>
 <item id="p2" href="p2.xhtml" media-type="application/xhtml+xml"/>
 <item id="i1" href="i1.png" media-type="image/png" properties="cover-image"/>
 <item id="i2" href="i2.jxl" media-type="image/jxl"/>
</manifest>
<spine><itemref idref="p1"/><itemref idref="p2"/></spine></package>`, title))
	add("p1.xhtml", []byte(`<html><body><img src="i1.png"/></body></html>`))
	add("p2.xhtml", []byte(`<html><body><img src="i2.jxl"/></body></html>`))
	add("i1.png", p0.Bytes())
	add("i2.jxl", testJXL)
	zw.Close()
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, buf.Bytes(), 0o644)
	return p0.Bytes()
}

func TestOPDSPSEAndFormatsPropagation(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	box, _ := crypto.New(bytes.Repeat([]byte{3}, 32))
	lib, err := library.NewService(library.Options{Store: library.NewStore(d), Box: box, DataDir: t.TempDir(),
		Dial: func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) { return smbfs.LocalFS{Root: c.Host}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	as := auth.NewStore(d)
	alice, _ := as.UpsertUser(ctx, "sub-alice", "", "", "alice")
	alicePW, _ := as.CreateAppPassword(ctx, alice.ID, "")
	bob, _ := as.UpsertUser(ctx, "sub-bob", "", "", "bob")
	bobPW, _ := as.CreateAppPassword(ctx, bob.ID, "")

	dir := t.TempDir()
	p0PNG := writeFixedEPUB(t, filepath.Join(dir, "manga.epub"), "Manga Book")
	writeEPUB(t, filepath.Join(dir, "novel.epub"), "Novel Book", "Novelist")
	id, _ := lib.CreateSource(ctx, &library.Source{UserID: alice.ID, Name: "s", Host: dir, Share: "s", SMBUser: "u", Enabled: true})
	enc, _ := lib.SealPassword(id, "pw")
	lib.SetSourcePassword(ctx, alice.ID, id, enc)
	src, _ := lib.GetSource(ctx, alice.ID, id)
	if _, err := lib.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	ba := &auth.BasicAuth{Store: as, Limiter: auth.NewRateLimiter(100, 0), Realm: "OPDS"}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	(&Handler{Lib: lib, BaseURL: srv.URL, Title: "Test", Logger: slog.New(slog.DiscardHandler)}).Register(mux, ba.Wrap)

	fx := &fixture{srv: srv, pw: map[string]string{"alice": alicePW, "bob": bobPW}}

	// 1. pseFormats の正規化と全リンクへの引き継ぎ (パス形式 /opds/pse/<opts> で発行する)。
	rootBody, _ := io.ReadAll(fx.get(t, "alice", "/opds?pseFormats=WebP,bogus,jxl,jxl").Body)
	rootXML := string(rootBody)
	if !strings.Contains(rootXML, `xmlns:pse="http://vaemendis.net/opds-pse/ns"`) {
		t.Error("missing xmlns:pse")
	}
	for _, want := range []string{
		`/opds/pse/jxl-webp"`,
		`/opds/pse/jxl-webp/opensearch.xml"`,
		`/opds/pse/jxl-webp/search?q={searchTerms}"`,
		`/opds/pse/jxl-webp/recent"`,
		`/opds/pse/jxl-webp/reading"`,
		`/opds/pse/jxl-webp/unread"`,
		`/opds/pse/jxl-webp/all"`,
		`/opds/pse/jxl-webp/authors"`,
		`/opds/pse/jxl-webp/series"`,
		`/opds/pse/jxl-webp/tags"`,
	} {
		if !strings.Contains(rootXML, want) {
			t.Errorf("root feed missing %q", want)
		}
	}
	var rootFeed Feed
	if err := xml.Unmarshal(rootBody, &rootFeed); err != nil {
		t.Fatal(err)
	}
	for _, l := range rootFeed.Links {
		if l.Rel != "self" && strings.Contains(l.Href, "bogus") {
			t.Errorf("unknown pseFormats token leaked into link %q: %s", l.Rel, l.Href)
		}
	}
	for _, e := range rootFeed.Entries {
		for _, l := range e.Links {
			if strings.Contains(l.Href, "bogus") {
				t.Errorf("unknown pseFormats token leaked into entry %q: %s", e.Title, l.Href)
			}
		}
	}

	osBody, _ := io.ReadAll(fx.get(t, "alice", "/opds/opensearch.xml?pseFormats=jxl").Body)
	if !strings.Contains(string(osBody), `/opds/pse/jxl/search?q={searchTerms}"`) {
		t.Errorf("opensearch missing pseFormats: %s", osBody)
	}

	authorsBody, _ := io.ReadAll(fx.get(t, "alice", "/opds/authors?pseFormats=jxl").Body)
	if !strings.Contains(string(authorsBody), `/opds/pse/jxl/authors/`) {
		t.Errorf("authors feed missing pseFormats: %s", authorsBody)
	}

	// 2. /opds/all?pseFormats=jxl で固定レイアウト EPUB のみに pse:stream が付く。
	allBody, _ := io.ReadAll(fx.get(t, "alice", "/opds/all?pseFormats=jxl").Body)
	allXML := string(allBody)
	var allFeed Feed
	if err := xml.Unmarshal(allBody, &allFeed); err != nil {
		t.Fatal(err)
	}
	var mangaID, streamHref string
	for _, e := range allFeed.Entries {
		hasStream := false
		for _, l := range e.Links {
			if l.Rel == RelStream {
				hasStream = true
				streamHref = l.Href
			}
		}
		if e.Title == "Manga Book" {
			mangaID = strings.TrimPrefix(e.ID, "urn:uuid:")
			if !hasStream {
				t.Fatal("Manga Book missing pse:stream link")
			}
		} else if hasStream {
			t.Errorf("non-PSE book %q unexpectedly has pse:stream", e.Title)
		}
	}
	if !strings.HasSuffix(streamHref, "/opds/pse/jxl/books/"+mangaID+"/pages/{pageNumber}") {
		t.Errorf("stream href = %q", streamHref)
	}
	if !strings.Contains(allXML, `pse:count="2"`) {
		t.Errorf("missing pse:count=2 in %s", allXML)
	}

	// 3. ページ 0 (PNG) は常に無変換。元のファイル名・拡張子が Content-Disposition に載る。
	res0 := fx.get(t, "alice", "/opds/books/"+mangaID+"/pages/0")
	body0, _ := io.ReadAll(res0.Body)
	if res0.StatusCode != 200 || res0.Header.Get("Content-Type") != "image/png" || !bytes.Equal(body0, p0PNG) {
		t.Fatalf("page 0: status=%d ct=%q len=%d", res0.StatusCode, res0.Header.Get("Content-Type"), len(body0))
	}
	if cd := res0.Header.Get("Content-Disposition"); cd != `inline; filename="i1.png"; filename*=UTF-8''i1.png` {
		t.Errorf("page 0 Content-Disposition = %q", cd)
	}

	// 4. ページ 1 (JXL) は pseFormats=jxl で無変換、無指定・未知値では JPEG に変換。
	res1Raw := fx.get(t, "alice", "/opds/books/"+mangaID+"/pages/1?pseFormats=jxl")
	body1Raw, _ := io.ReadAll(res1Raw.Body)
	if res1Raw.StatusCode != 200 || res1Raw.Header.Get("Content-Type") != "image/jxl" || !bytes.Equal(body1Raw, testJXL) {
		t.Fatalf("page 1 raw jxl: status=%d ct=%q len=%d", res1Raw.StatusCode, res1Raw.Header.Get("Content-Type"), len(body1Raw))
	}
	if cd := res1Raw.Header.Get("Content-Disposition"); cd != `inline; filename="i2.jxl"; filename*=UTF-8''i2.jxl` {
		t.Errorf("page 1 raw jxl Content-Disposition = %q", cd)
	}
	if _, err := exec.LookPath("djxl"); err == nil {
		for _, q := range []string{"", "?pseFormats=unknown"} {
			res1 := fx.get(t, "alice", "/opds/books/"+mangaID+"/pages/1"+q)
			body1, _ := io.ReadAll(res1.Body)
			if res1.StatusCode != 200 || res1.Header.Get("Content-Type") != "image/jpeg" {
				t.Fatalf("page 1 converted (%q): status=%d ct=%q", q, res1.StatusCode, res1.Header.Get("Content-Type"))
			}
			if cd := res1.Header.Get("Content-Disposition"); cd != `inline; filename="i2.jpg"; filename*=UTF-8''i2.jpg` {
				t.Errorf("page 1 converted (%q) Content-Disposition = %q", q, cd)
			}
			if _, err := jpeg.Decode(bytes.NewReader(body1)); err != nil {
				t.Errorf("page 1 converted (%q) not valid jpeg: %v", q, err)
			}
		}
	}

	// 5. ページ取得後に pse:lastRead="2" (1 始まり) と pse:lastReadDate が反映される。
	afterBody, _ := io.ReadAll(fx.get(t, "alice", "/opds/all").Body)
	if !strings.Contains(string(afterBody), `pse:lastRead="2"`) || !strings.Contains(string(afterBody), `pse:lastReadDate="`) {
		t.Errorf("missing pse:lastRead=2 after reading page 1: %s", afterBody)
	}

	// 6. 範囲外・不正番号・他ユーザーは 404。
	for _, p := range []string{"-1", "2", "abc"} {
		if res := fx.get(t, "alice", "/opds/books/"+mangaID+"/pages/"+p); res.StatusCode != 404 {
			t.Errorf("invalid page %s: %d", p, res.StatusCode)
		}
	}
	if res := fx.get(t, "bob", "/opds/books/"+mangaID+"/pages/0"); res.StatusCode != 404 {
		t.Errorf("bob accessing alice's page: %d", res.StatusCode)
	}

	// 7. ページ画像がサイズ上限を超えている場合はエラー表示用の JPEG ページを返す。
	origLimit := meta.MaxEPUBEntrySize
	meta.MaxEPUBEntrySize = int64(len(p0PNG) - 1)
	t.Cleanup(func() { meta.MaxEPUBEntrySize = origLimit })
	resLarge := fx.get(t, "alice", "/opds/books/"+mangaID+"/pages/0")
	bodyLarge, _ := io.ReadAll(resLarge.Body)
	if resLarge.StatusCode != 200 || resLarge.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("too large page: status=%d ct=%q", resLarge.StatusCode, resLarge.Header.Get("Content-Type"))
	}
	if cc := resLarge.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("too large page Cache-Control = %q, want no-store", cc)
	}
	if _, err := jpeg.Decode(bytes.NewReader(bodyLarge)); err != nil {
		t.Errorf("too large error page not valid jpeg: %v", err)
	}
}

func writeCoverlessEPUB(t *testing.T, p, title, author, series, tag string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) { w, _ := zw.Create(name); w.Write(data) }
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
	add("c.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:title>%s</dc:title><dc:creator>%s</dc:creator><dc:subject>%s</dc:subject>
<meta name="calibre:series" content="%s"/><meta name="calibre:series_index" content="1"/></metadata>
<manifest></manifest></package>`, title, author, tag, series))
	zw.Close()
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, buf.Bytes(), 0o644)
}

func TestFacetWithoutCoverOmitsThumbnailLinks(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	box, _ := crypto.New(bytes.Repeat([]byte{4}, 32))
	lib, err := library.NewService(library.Options{Store: library.NewStore(d), Box: box, DataDir: t.TempDir(),
		Dial: func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) { return smbfs.LocalFS{Root: c.Host}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	as := auth.NewStore(d)
	u, _ := as.UpsertUser(ctx, "sub-u", "", "", "alice")
	pw, _ := as.CreateAppPassword(ctx, u.ID, "")

	dir := t.TempDir()
	writeCoverlessEPUB(t, filepath.Join(dir, "plain.epub"), "Plain", "PlainAuthor", "PlainSeries", "PlainTag")
	id, _ := lib.CreateSource(ctx, &library.Source{UserID: u.ID, Name: "s", Host: dir, Share: "s", SMBUser: "u", Enabled: true})
	enc, _ := lib.SealPassword(id, "pw")
	lib.SetSourcePassword(ctx, u.ID, id, enc)
	src, _ := lib.GetSource(ctx, u.ID, id)
	if _, err := lib.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	ba := &auth.BasicAuth{Store: as, Limiter: auth.NewRateLimiter(100, 0), Realm: "OPDS"}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	(&Handler{Lib: lib, BaseURL: srv.URL, Title: "Test", Logger: slog.New(slog.DiscardHandler)}).Register(mux, ba.Wrap)
	fx := &fixture{srv: srv, pw: map[string]string{"alice": pw}}

	for _, p := range []string{"/opds/authors", "/opds/series", "/opds/tags"} {
		feed := decodeFeed(t, fx.get(t, "alice", p))
		if len(feed.Entries) != 1 {
			t.Fatalf("%s entries = %d", p, len(feed.Entries))
		}
		for _, l := range feed.Entries[0].Links {
			if l.Rel == RelImage || l.Rel == RelThumbnail {
				t.Errorf("%s unexpectedly has image link: %+v", p, l)
			}
		}
	}
}

func TestStreamMIME(t *testing.T) {
	tests := []struct {
		name        string
		book        *library.Book
		passthrough map[string]bool
		want        string
	}{
		{
			name: "png only",
			book: &library.Book{MIME: meta.MIMEEPUB, PageMIMEs: map[string]int{"image/png": 5}},
			want: "image/png",
		},
		{
			name:        "jxl only with passthrough",
			book:        &library.Book{MIME: meta.MIMEEPUB, PageMIMEs: map[string]int{"image/jxl": 10}},
			passthrough: map[string]bool{"image/jxl": true},
			want:        "image/jxl",
		},
		{
			name: "jxl only without passthrough converts to jpeg",
			book: &library.Book{MIME: meta.MIMEEPUB, PageMIMEs: map[string]int{"image/jxl": 10}},
			want: "image/jpeg",
		},
		{
			name:        "majority jxl with png cover and passthrough",
			book:        &library.Book{MIME: meta.MIMEEPUB, PageMIMEs: map[string]int{"image/png": 1, "image/jxl": 20}},
			passthrough: map[string]bool{"image/jxl": true},
			want:        "image/jxl",
		},
		{
			name: "majority jxl with png cover without passthrough",
			book: &library.Book{MIME: meta.MIMEEPUB, PageMIMEs: map[string]int{"image/png": 1, "image/jxl": 20}},
			want: "image/jpeg",
		},
		{
			name:        "equal tie falls back to jpeg",
			book:        &library.Book{MIME: meta.MIMEEPUB, PageMIMEs: map[string]int{"image/png": 1, "image/jxl": 1}},
			passthrough: map[string]bool{"image/jxl": true},
			want:        "image/jpeg",
		},
		{
			name: "pdf always jpeg",
			book: &library.Book{MIME: meta.MIMEPDF, PageMIMEs: map[string]int{"image/png": 5}},
			want: "image/jpeg",
		},
		{
			name: "empty page mimes falls back to jpeg",
			book: &library.Book{MIME: meta.MIMEEPUB},
			want: "image/jpeg",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := streamMIME(tc.book, tc.passthrough); got != tc.want {
				t.Errorf("streamMIME = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOPDSPSEStreamLinkType(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	box, _ := crypto.New(bytes.Repeat([]byte{5}, 32))
	lib, err := library.NewService(library.Options{Store: library.NewStore(d), Box: box, DataDir: t.TempDir(),
		Dial: func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) { return smbfs.LocalFS{Root: c.Host}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	as := auth.NewStore(d)
	u, _ := as.UpsertUser(ctx, "sub-u", "", "", "alice")
	pw, _ := as.CreateAppPassword(ctx, u.ID, "")

	dir := t.TempDir()
	type epubImg struct {
		name, mime string
		data       []byte
	}
	writeCustomFixedEPUB := func(filename, title string, imgs []epubImg) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		add := func(name string, data []byte) { w, _ := zw.Create(name); w.Write(data) }
		add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
		var manifest, spine strings.Builder
		for i, im := range imgs {
			pid := fmt.Sprintf("p%d", i+1)
			iid := fmt.Sprintf("i%d", i+1)
			pname := pid + ".xhtml"
			fmt.Fprintf(&manifest, `<item id="%s" href="%s" media-type="application/xhtml+xml"/>`, pid, pname)
			fmt.Fprintf(&manifest, `<item id="%s" href="%s" media-type="%s"/>`, iid, im.name, im.mime)
			fmt.Fprintf(&spine, `<itemref idref="%s"/>`, pid)
			add(pname, fmt.Appendf(nil, `<html><body><img src="%s"/></body></html>`, im.name))
			add(im.name, im.data)
		}
		add("c.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
 <dc:title>%s</dc:title><meta property="rendition:layout">pre-paginated</meta>
</metadata>
<manifest>%s</manifest><spine>%s</spine></package>`, title, manifest.String(), spine.String()))
		zw.Close()
		os.WriteFile(filepath.Join(dir, filename), buf.Bytes(), 0o644)
	}

	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	writeCustomFixedEPUB("png.epub", "PNG Book", []epubImg{
		{"01.png", "image/png", pngBuf.Bytes()},
		{"02.png", "image/png", pngBuf.Bytes()},
	})
	writeCustomFixedEPUB("jxl.epub", "JXL Book", []epubImg{
		{"cover.png", "image/png", pngBuf.Bytes()},
		{"01.jxl", "image/jxl", testJXL},
		{"02.jxl", "image/jxl", testJXL},
	})

	id, _ := lib.CreateSource(ctx, &library.Source{UserID: u.ID, Name: "s", Host: dir, Share: "s", SMBUser: "u", Enabled: true})
	enc, _ := lib.SealPassword(id, "pw")
	lib.SetSourcePassword(ctx, u.ID, id, enc)
	src, _ := lib.GetSource(ctx, u.ID, id)
	if _, err := lib.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	ba := &auth.BasicAuth{Store: as, Limiter: auth.NewRateLimiter(100, 0), Realm: "OPDS"}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	(&Handler{Lib: lib, BaseURL: srv.URL, Title: "Test", Logger: slog.New(slog.DiscardHandler)}).Register(mux, ba.Wrap)
	fx := &fixture{srv: srv, pw: map[string]string{"alice": pw}}

	streamTypeByTitle := func(path string) map[string]string {
		feed := decodeFeed(t, fx.get(t, "alice", path))
		out := map[string]string{}
		for _, e := range feed.Entries {
			for _, l := range e.Links {
				if l.Rel == RelStream {
					out[e.Title] = l.Type
				}
			}
		}
		return out
	}

	gotDefault := streamTypeByTitle("/opds/all")
	if gotDefault["PNG Book"] != "image/png" {
		t.Errorf("default PNG Book stream type = %q, want image/png", gotDefault["PNG Book"])
	}
	if gotDefault["JXL Book"] != "image/jpeg" {
		t.Errorf("default JXL Book stream type = %q, want image/jpeg", gotDefault["JXL Book"])
	}

	gotJXL := streamTypeByTitle("/opds/all?pseFormats=jxl")
	if gotJXL["PNG Book"] != "image/png" {
		t.Errorf("pseFormats=jxl PNG Book stream type = %q, want image/png", gotJXL["PNG Book"])
	}
	if gotJXL["JXL Book"] != "image/jxl" {
		t.Errorf("pseFormats=jxl JXL Book stream type = %q, want image/jxl", gotJXL["JXL Book"])
	}
}

func TestOPDSPSEQuality(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	box, _ := crypto.New(bytes.Repeat([]byte{6}, 32))
	lib, err := library.NewService(library.Options{Store: library.NewStore(d), Box: box, DataDir: t.TempDir(),
		PageCacheMaxBytes: 64 << 20,
		Dial:              func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) { return smbfs.LocalFS{Root: c.Host}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	as := auth.NewStore(d)
	u, _ := as.UpsertUser(ctx, "sub-u", "", "", "alice")
	pw, _ := as.CreateAppPassword(ctx, u.ID, "")

	// 長辺 2000px の画像 1 枚の固定レイアウト EPUB (再圧縮で確実に小さくなるようノイズを入れる)。
	img := image.NewRGBA(image.Rect(0, 0, 1000, 2000))
	seed := uint32(7)
	for i := range img.Pix {
		seed = seed*1664525 + 1013904223
		img.Pix[i] = uint8(seed >> 24)
	}
	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, img)
	dir := t.TempDir()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) { w, _ := zw.Create(name); w.Write(data) }
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
	add("c.opf", []byte(`<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Big</dc:title><meta property="rendition:layout">pre-paginated</meta></metadata>
<manifest><item id="p1" href="p1.xhtml" media-type="application/xhtml+xml"/><item id="i1" href="big.png" media-type="image/png"/></manifest>
<spine><itemref idref="p1"/></spine></package>`))
	add("p1.xhtml", []byte(`<html><body><img src="big.png"/></body></html>`))
	add("big.png", pngBuf.Bytes())
	zw.Close()
	os.WriteFile(filepath.Join(dir, "big.epub"), buf.Bytes(), 0o644)

	id, _ := lib.CreateSource(ctx, &library.Source{UserID: u.ID, Name: "s", Host: dir, Share: "s", SMBUser: "u", Enabled: true})
	enc, _ := lib.SealPassword(id, "pw")
	lib.SetSourcePassword(ctx, u.ID, id, enc)
	src, _ := lib.GetSource(ctx, u.ID, id)
	if _, err := lib.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	books, _, _ := lib.ListBooks(ctx, u.ID, library.BookFilter{}, library.OrderTitle, 10, 0)
	bookID := books[0].ID

	mux := http.NewServeMux()
	ba := &auth.BasicAuth{Store: as, Limiter: auth.NewRateLimiter(100, 0), Realm: "OPDS"}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	(&Handler{Lib: lib, BaseURL: srv.URL, Title: "Test", Logger: slog.New(slog.DiscardHandler)}).Register(mux, ba.Wrap)
	fx := &fixture{srv: srv, pw: map[string]string{"alice": pw}}

	// 1. pseQuality は正規化して pseFormats と共にパス形式 (/opds/pse/<opts>) で全リンクへ引き継ぐ。不正値は無視する。
	rootBody, _ := io.ReadAll(fx.get(t, "alice", "/opds?pseQuality=LOW&pseFormats=jxl").Body)
	for _, want := range []string{`/opds/pse/low-jxl/all"`, `/opds/pse/low-jxl/search?q={searchTerms}"`, `/opds/pse/low-jxl/opensearch.xml"`} {
		if !strings.Contains(string(rootBody), want) {
			t.Errorf("root feed missing %q: %s", want, rootBody)
		}
	}
	bogusBody, _ := io.ReadAll(fx.get(t, "alice", "/opds?pseQuality=ultra").Body)
	if !strings.Contains(string(bogusBody), `/opds/all"`) {
		t.Errorf("invalid pseQuality leaked: %s", bogusBody)
	}

	// 2. stream リンクは圧縮後の形式 (JPEG) を示し、pseQuality をパスで引き継ぐ。
	feed := decodeFeed(t, fx.get(t, "alice", "/opds/all?pseQuality=low"))
	var stream *Link
	for i, l := range feed.Entries[0].Links {
		if l.Rel == RelStream {
			stream = &feed.Entries[0].Links[i]
		}
	}
	if stream == nil || stream.Type != "image/jpeg" || !strings.HasSuffix(stream.Href, "/opds/pse/low/books/"+bookID+"/pages/{pageNumber}") {
		t.Fatalf("stream link = %+v", stream)
	}
	if got := decodeFeed(t, fx.get(t, "alice", "/opds/all?pseQuality=low&pseFormats=webp")).Entries[0].Links; !slices.ContainsFunc(got, func(l Link) bool {
		return l.Rel == RelStream && l.Type == "image/webp" && strings.HasSuffix(l.Href, "/opds/pse/low-webp/books/"+bookID+"/pages/{pageNumber}")
	}) {
		t.Errorf("webp stream type missing: %+v", got)
	}

	// 3. パス形式 (/opds/pse/<opts>) でのルート・OpenSearch・検索・ページ配信・self リンク・正規化・クエリ併用。
	pseRoot := decodeFeed(t, fx.get(t, "alice", "/opds/pse/WebP-LOW-webp"))
	if !slices.ContainsFunc(pseRoot.Links, func(l Link) bool { return l.Rel == "self" && strings.HasSuffix(l.Href, "/opds/pse/WebP-LOW-webp") }) {
		t.Errorf("pse root self link = %+v", pseRoot.Links)
	}
	if !slices.ContainsFunc(pseRoot.Links, func(l Link) bool {
		return l.Rel == "search" && l.Type == TypeOpenSearch && strings.HasSuffix(l.Href, "/opds/pse/low-webp/opensearch.xml")
	}) {
		t.Errorf("pse root opensearch link = %+v", pseRoot.Links)
	}
	osBody, _ := io.ReadAll(fx.get(t, "alice", "/opds/pse/low/opensearch.xml").Body)
	if !strings.Contains(string(osBody), `/opds/pse/low/search?q={searchTerms}"`) {
		t.Errorf("pse opensearch template = %s", osBody)
	}
	searchFeed := decodeFeed(t, fx.get(t, "alice", "/opds/pse/low/search?q=Big"))
	if len(searchFeed.Entries) != 1 || !slices.ContainsFunc(searchFeed.Entries[0].Links, func(l Link) bool {
		return l.Rel == RelStream && l.Type == "image/jpeg" && strings.HasSuffix(l.Href, "/opds/pse/low/books/"+bookID+"/pages/{pageNumber}")
	}) {
		t.Errorf("pse search stream link = %+v", searchFeed.Entries)
	}
	if !slices.ContainsFunc(searchFeed.Links, func(l Link) bool { return l.Rel == "self" && strings.HasSuffix(l.Href, "/opds/pse/low/search?q=Big") }) {
		t.Errorf("pse search self link = %+v", searchFeed.Links)
	}
	// パス + クエリ併用ではクエリ側で上書き・補完する。
	merged := decodeFeed(t, fx.get(t, "alice", "/opds/pse/low/all?pseFormats=webp"))
	if !slices.ContainsFunc(merged.Links, func(l Link) bool { return l.Rel == "start" && strings.HasSuffix(l.Href, "/opds/pse/low-webp") }) {
		t.Errorf("merged start link = %+v", merged.Links)
	}
	override := decodeFeed(t, fx.get(t, "alice", "/opds/pse/low/all?pseQuality=medium"))
	if !slices.ContainsFunc(override.Links, func(l Link) bool { return l.Rel == "start" && strings.HasSuffix(l.Href, "/opds/pse/medium") }) {
		t.Errorf("override start link = %+v", override.Links)
	}
	// 不正な PSE パスは 404。
	for _, bad := range []string{"/opds/pse/", "/opds/pse/bogus", "/opds/pse/low-medium", "/opds/pse/low--webp", "/opds/pse/low/pse/medium"} {
		if r := fx.get(t, "alice", bad); r.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s status = %d, want 404", bad, r.StatusCode)
		}
	}

	// 4. ページは長辺 1600px の JPEG に縮小される (パス形式・従来クエリ形式とも)。無指定なら元の PNG。
	for _, pageURL := range []string{"/opds/pse/low/books/" + bookID + "/pages/0", "/opds/books/" + bookID + "/pages/0?pseQuality=low"} {
		res := fx.get(t, "alice", pageURL)
		body, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/jpeg" {
			t.Fatalf("compressed page (%s): status=%d ct=%q", pageURL, res.StatusCode, res.Header.Get("Content-Type"))
		}
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(body))
		if err != nil || cfg.Width != 800 || cfg.Height != 1600 {
			t.Errorf("compressed page (%s) = %dx%d err=%v, want 800x1600", pageURL, cfg.Width, cfg.Height, err)
		}
		if len(body) >= pngBuf.Len() {
			t.Errorf("compressed page (%s) not smaller: %d >= %d", pageURL, len(body), pngBuf.Len())
		}
		if cd := res.Header.Get("Content-Disposition"); !strings.Contains(cd, `filename="big.jpg"`) {
			t.Errorf("Content-Disposition (%s) = %q", pageURL, cd)
		}
	}
	raw := fx.get(t, "alice", "/opds/books/"+bookID+"/pages/0")
	if raw.Header.Get("Content-Type") != "image/png" {
		t.Errorf("uncompressed page ct = %q", raw.Header.Get("Content-Type"))
	}
}

func TestReadingAndUnreadNavigation(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	box, _ := crypto.New(bytes.Repeat([]byte{7}, 32))
	lib, err := library.NewService(library.Options{Store: library.NewStore(d), Box: box, DataDir: t.TempDir(),
		Dial: func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) { return smbfs.LocalFS{Root: c.Host}, nil }})
	if err != nil {
		t.Fatal(err)
	}
	as := auth.NewStore(d)
	alice, _ := as.UpsertUser(ctx, "sub-alice", "", "", "alice")
	alicePW, _ := as.CreateAppPassword(ctx, alice.ID, "")

	dir := t.TempDir()
	writeFixedEPUB(t, filepath.Join(dir, "manga1.epub"), "Manga 1")
	writeFixedEPUB(t, filepath.Join(dir, "manga2.epub"), "Manga 2")
	writeEPUB(t, filepath.Join(dir, "novel.epub"), "Novel", "Author")
	id, _ := lib.CreateSource(ctx, &library.Source{UserID: alice.ID, Name: "s", Host: dir, Share: "s", SMBUser: "u", Enabled: true})
	enc, _ := lib.SealPassword(id, "pw")
	lib.SetSourcePassword(ctx, alice.ID, id, enc)
	src, _ := lib.GetSource(ctx, alice.ID, id)
	if _, err := lib.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}

	books, _, _ := lib.ListBooks(ctx, alice.ID, library.BookFilter{}, library.OrderTitle, 10, 0)
	byTitle := map[string]string{}
	for _, b := range books {
		byTitle[b.Title] = b.ID
	}
	// added_at を固定して /opds/unread の並び順 (追加日時の新しい順) を検証できるようにする。
	for title, ts := range map[string]int64{"Manga 1": 100, "Novel": 200, "Manga 2": 300} {
		if _, err := d.ExecContext(ctx, `UPDATE books SET added_at = ? WHERE id = ?`, ts, byTitle[title]); err != nil {
			t.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	ba := &auth.BasicAuth{Store: as, Limiter: auth.NewRateLimiter(100, 0), Realm: "OPDS"}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	(&Handler{Lib: lib, BaseURL: srv.URL, Title: "Test", Logger: slog.New(slog.DiscardHandler)}).Register(mux, ba.Wrap)
	fx := &fixture{srv: srv, pw: map[string]string{"alice": alicePW}}

	titles := func(path string) []string {
		feed := decodeFeed(t, fx.get(t, "alice", path))
		out := make([]string, len(feed.Entries))
		for i, e := range feed.Entries {
			out[i] = e.Title
		}
		return out
	}

	// 1. 初期状態: 全 3 冊が未読 (追加日時の新しい順)、読みかけは 0 冊。
	if got := titles("/opds/unread"); !slices.Equal(got, []string{"Manga 2", "Novel", "Manga 1"}) {
		t.Errorf("initial unread = %v, want [Manga 2 Novel Manga 1]", got)
	}
	if got := titles("/opds/reading"); len(got) != 0 {
		t.Errorf("initial reading = %v, want empty", got)
	}

	// 2. Manga 1 の 1 ページ目 (page 0 / 全 2 ページ) を読む → 未読から外れ、読みかけに入る。
	if res := fx.get(t, "alice", "/opds/books/"+byTitle["Manga 1"]+"/pages/0"); res.StatusCode != 200 {
		t.Fatalf("read Manga 1 page 0: status %d", res.StatusCode)
	}
	if got := titles("/opds/unread"); !slices.Equal(got, []string{"Manga 2", "Novel"}) {
		t.Errorf("after reading Manga 1 p0, unread = %v", got)
	}
	if got := titles("/opds/reading"); !slices.Equal(got, []string{"Manga 1"}) {
		t.Errorf("after reading Manga 1 p0, reading = %v", got)
	}

	// 3. Manga 1 の最終ページ (page 1 / 全 2 ページ) を読む → 完読となり、読みかけからも外れる。
	if res := fx.get(t, "alice", "/opds/books/"+byTitle["Manga 1"]+"/pages/1?pseFormats=jxl"); res.StatusCode != 200 {
		t.Fatalf("read Manga 1 page 1: status %d", res.StatusCode)
	}
	if got := titles("/opds/unread"); !slices.Equal(got, []string{"Manga 2", "Novel"}) {
		t.Errorf("after finishing Manga 1, unread = %v", got)
	}
	if got := titles("/opds/reading"); len(got) != 0 {
		t.Errorf("after finishing Manga 1, reading = %v, want empty", got)
	}

	// 4. Manga 2 の 1 ページ目を読む → 読みかけに入り、未読は Novel のみ。
	if res := fx.get(t, "alice", "/opds/books/"+byTitle["Manga 2"]+"/pages/0"); res.StatusCode != 200 {
		t.Fatalf("read Manga 2 page 0: status %d", res.StatusCode)
	}
	if got := titles("/opds/unread"); !slices.Equal(got, []string{"Novel"}) {
		t.Errorf("after reading Manga 2 p0, unread = %v", got)
	}
	if got := titles("/opds/reading"); !slices.Equal(got, []string{"Manga 2"}) {
		t.Errorf("after reading Manga 2 p0, reading = %v", got)
	}
}

func TestBookEntryUpdatedUsesMTime(t *testing.T) {
	h := &Handler{BaseURL: "https://example.com"}
	mtime := time.Date(2024, 5, 10, 12, 34, 56, 0, time.UTC)
	scanned := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	e := h.bookEntry(&library.Book{
		ID:        "id-1",
		Title:     "Book",
		MTime:     mtime,
		UpdatedAt: scanned,
	}, pseOpts{})
	if e.Updated != "2024-05-10T12:34:56Z" {
		t.Errorf("Updated = %q, want %q", e.Updated, "2024-05-10T12:34:56Z")
	}

	// mtime が 0 の場合 (マイグレーションで再スキャン待ちになった場合など) は UpdatedAt にフォールバックする。
	fallback := h.bookEntry(&library.Book{
		ID:        "id-2",
		Title:     "Book 2",
		MTime:     time.Unix(0, 0),
		UpdatedAt: scanned,
	}, pseOpts{})
	if fallback.Updated != "2026-01-02T03:04:05Z" {
		t.Errorf("fallback Updated = %q, want %q", fallback.Updated, "2026-01-02T03:04:05Z")
	}
}
