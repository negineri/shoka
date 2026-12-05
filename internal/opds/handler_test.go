package opds

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/negineri/opds-server/internal/auth"
	"github.com/negineri/opds-server/internal/crypto"
	"github.com/negineri/opds-server/internal/db"
	"github.com/negineri/opds-server/internal/library"
	"github.com/negineri/opds-server/internal/smbfs"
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
	h := &Handler{Lib: lib, BaseURL: srv.URL, Title: "Test", Logger: slog.New(slog.DiscardHandler)}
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
	if len(root.Entries) != 5 {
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

	for _, p := range []string{"/opds/recent", "/opds/authors", "/opds/series", "/opds/tags", "/opds/opensearch.xml"} {
		if res := fx.get(t, "alice", p); res.StatusCode != 200 {
			t.Errorf("%s: %d", p, res.StatusCode)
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
