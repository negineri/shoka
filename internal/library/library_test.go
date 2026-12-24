package library

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/negineri/shoka/internal/crypto"
	"github.com/negineri/shoka/internal/db"
	"github.com/negineri/shoka/internal/meta"
	"github.com/negineri/shoka/internal/smbfs"
)

func writeEPUB(t *testing.T, p, title, author, series string, idx int, withCover bool) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) {
		w, _ := zw.Create(name)
		w.Write(data)
	}
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`))
	manifest := ""
	if withCover {
		var img bytes.Buffer
		png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 10, 15)))
		add("cover.png", img.Bytes())
		manifest = `<item id="c" href="cover.png" media-type="image/png" properties="cover-image"/>`
	}
	add("content.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf" version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
<dc:title>%s</dc:title><dc:creator>%s</dc:creator><dc:subject>tag-%s</dc:subject>
<meta name="calibre:series" content="%s"/><meta name="calibre:series_index" content="%d"/></metadata>
<manifest>%s</manifest></package>`, title, author, series, series, idx, manifest))
	zw.Close()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

type env struct {
	svc  *Service
	db   *sql.DB
	root map[int64]string // source ID → local dir
}

func newEnv(t *testing.T) *env {
	t.Helper()
	// テストでは Host にローカルディレクトリを入れる。
	return newEnvWithDial(t, func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) {
		return smbfs.LocalFS{Root: c.Host}, nil
	})
}

func newEnvWithDial(t *testing.T, dial smbfs.Dialer) *env {
	t.Helper()
	ctx := context.Background()
	d, err := db.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	for _, u := range []int64{1, 2} {
		if _, err := d.Exec(`INSERT INTO users (id, oidc_sub, opds_username, created_at) VALUES (?, ?, ?, 0)`, u, fmt.Sprint("sub", u), fmt.Sprint("user", u)); err != nil {
			t.Fatal(err)
		}
	}
	box, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	e := &env{db: d, root: map[int64]string{}}
	svc, err := NewService(Options{
		Store: NewStore(d), Box: box, DataDir: t.TempDir(), Workers: 2, Dial: dial,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	e.svc = svc
	return e
}

func (e *env) addSource(t *testing.T, userID int64, dir string) *Source {
	t.Helper()
	ctx := context.Background()
	id, err := e.svc.CreateSource(ctx, &Source{UserID: userID, Name: "s", Host: dir, Port: 445, Share: "x", SMBUser: "u", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := e.svc.SealPassword(id, "pw")
	if err := e.svc.SetSourcePassword(ctx, userID, id, enc); err != nil {
		t.Fatal(err)
	}
	src, err := e.svc.GetSource(ctx, userID, id)
	if err != nil {
		t.Fatal(err)
	}
	return src
}

func TestScanLifecycle(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	dir := t.TempDir()
	writeEPUB(t, filepath.Join(dir, "a/one.epub"), "Book One", "Alice", "Saga", 1, true)
	writeEPUB(t, filepath.Join(dir, "b/two.epub"), "Book Two", "Alice", "Saga", 2, false)
	os.WriteFile(filepath.Join(dir, "broken.epub"), []byte("nope"), 0o644)
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644)
	src := e.addSource(t, 1, dir)

	stats, err := e.svc.ScanSource(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Added != 3 || stats.Failed != 0 {
		t.Fatalf("stats = %+v", stats)
	}

	books, total, err := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 50, 0)
	if err != nil || total != 3 {
		t.Fatalf("ListBooks total=%d err=%v", total, err)
	}
	if books[0].Title != "Book One" || books[2].Title != "broken" {
		t.Errorf("titles: %q %q", books[0].Title, books[2].Title)
	}
	if !books[0].HasCover || books[1].HasCover {
		t.Errorf("covers: %v %v", books[0].HasCover, books[1].HasCover)
	}
	if _, err := os.Stat(e.svc.Covers().Path(1, books[0].ID, true)); err != nil {
		t.Errorf("thumb not saved: %v", err)
	}

	authors, _, _ := e.svc.ListFacets(ctx, 1, FacetAuthor, 50, 0)
	if len(authors) != 1 || authors[0].Name != "Alice" || authors[0].Count != 2 {
		t.Errorf("authors = %+v", authors)
	}
	series, _, _ := e.svc.ListFacets(ctx, 1, FacetSeries, 50, 0)
	if len(series) != 1 {
		t.Fatalf("series = %+v", series)
	}
	inSeries, _, _ := e.svc.ListBooks(ctx, 1, BookFilter{SeriesID: series[0].ID}, OrderSeries, 50, 0)
	if len(inSeries) != 2 || inSeries[0].Title != "Book One" {
		t.Errorf("series books = %+v", inSeries)
	}
	found, n, _ := e.svc.ListBooks(ctx, 1, BookFilter{Query: "alice two"}, OrderTitle, 50, 0)
	if n != 1 || found[0].Title != "Book Two" {
		t.Errorf("search = %d", n)
	}

	// 他ユーザーからは見えない。
	if _, n, _ := e.svc.ListBooks(ctx, 2, BookFilter{}, OrderTitle, 50, 0); n != 0 {
		t.Errorf("user 2 sees %d books", n)
	}
	if _, err := e.svc.GetBook(ctx, 2, books[0].ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetBook by other user: %v", err)
	}

	// 変更なしの再スキャンは何もしない。
	stats, _ = e.svc.ScanSource(ctx, src)
	if stats != (ScanStats{}) {
		t.Errorf("rescan stats = %+v", stats)
	}

	// 更新と削除。
	oneID := books[0].ID
	writeEPUB(t, filepath.Join(dir, "a/one.epub"), "Book One Revised", "Bob", "", 0, true)
	future := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(dir, "a/one.epub"), future, future)
	os.Remove(filepath.Join(dir, "b/two.epub"))
	stats, err = e.svc.ScanSource(ctx, src)
	if err != nil || stats.Updated != 1 || stats.Removed != 1 {
		t.Fatalf("stats = %+v err=%v", stats, err)
	}
	b, err := e.svc.GetBook(ctx, 1, oneID)
	if err != nil || b.Title != "Book One Revised" || b.Series != nil || b.Authors[0].Name != "Bob" {
		t.Fatalf("updated book = %+v err=%v", b, err)
	}
	authors, _, _ = e.svc.ListFacets(ctx, 1, FacetAuthor, 50, 0)
	if len(authors) != 1 || authors[0].Name != "Bob" {
		t.Errorf("orphan cleanup failed: %+v", authors)
	}

	// ダウンロード用のオープン。
	f, err := e.svc.OpenBook(ctx, 1, b)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()

	// ソース削除で書籍と表紙が消える。
	if err := e.svc.DeleteSourceAndCovers(ctx, 1, src.ID); err != nil {
		t.Fatal(err)
	}
	if _, n, _ := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 50, 0); n != 0 {
		t.Errorf("books remain after source delete: %d", n)
	}
	if _, err := os.Stat(e.svc.Covers().Path(1, oneID, false)); !os.IsNotExist(err) {
		t.Errorf("cover remains: %v", err)
	}
}

func TestSourceIsolation(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src := e.addSource(t, 1, t.TempDir())
	if _, err := e.svc.GetSource(ctx, 2, src.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("GetSource by other user: %v", err)
	}
	if err := e.svc.DeleteSourceAndCovers(ctx, 2, src.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("DeleteSource by other user: %v", err)
	}
	src.UserID = 2
	if err := e.svc.UpdateSource(ctx, src); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdateSource by other user: %v", err)
	}
	cfg, err := e.svc.SMBConfig(src)
	if err != nil || cfg.Password != "pw" {
		t.Errorf("SMBConfig = %+v, %v", cfg, err)
	}
}

func TestCheckHost(t *testing.T) {
	s := &Service{allowedHosts: []string{"nas.local"}}
	if s.CheckHost("NAS.local") != nil || s.CheckHost("evil") == nil {
		t.Error("CheckHost mismatch")
	}
}

func TestGetPageAndPDFCache(t *testing.T) {
	ctx := context.Background()
	var opens atomic.Int32
	e := newEnvWithDial(t, func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) {
		return countingFS{LocalFS: smbfs.LocalFS{Root: c.Host}, opens: &opens}, nil
	})
	dir := t.TempDir()

	// 固定レイアウト EPUB (PNG 1 枚)
	var epubBuf bytes.Buffer
	zw := zip.NewWriter(&epubBuf)
	add := func(name string, data []byte) { w, _ := zw.Create(name); w.Write(data) }
	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
	add("c.opf", []byte(`<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Comic</dc:title><meta property="rendition:layout">pre-paginated</meta></metadata>
<manifest><item id="p1" href="p1.xhtml" media-type="application/xhtml+xml"/><item id="i1" href="i1.png" media-type="image/png"/></manifest>
<spine><itemref idref="p1"/></spine></package>`))
	add("p1.xhtml", []byte(`<html><body><img src="i1.png"/></body></html>`))
	add("i1.png", pngBuf.Bytes())
	zw.Close()
	os.WriteFile(filepath.Join(dir, "comic.epub"), epubBuf.Bytes(), 0o644)

	// 2 ページの最小 PDF
	hasPoppler := true
	if _, err := exec.LookPath("pdfinfo"); err != nil {
		hasPoppler = false
	}
	if hasPoppler {
		pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
			"2 0 obj<</Type/Pages/Kids[3 0 R 4 0 R]/Count 2>>endobj\n" +
			"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 300]>>endobj\n" +
			"4 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 300]>>endobj\n" +
			"trailer<</Root 1 0 R/Size 5>>\n%%EOF\n"
		os.WriteFile(filepath.Join(dir, "doc.pdf"), []byte(pdf), 0o644)
	}

	src := e.addSource(t, 1, dir)
	if _, err := e.svc.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}

	books, _, err := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]*Book{}
	for _, b := range books {
		byTitle[b.Title] = b
	}
	comic := byTitle["Comic"]
	if comic == nil || comic.PageCount != 1 {
		t.Fatalf("comic = %+v", comic)
	}
	pg, err := e.svc.GetPage(ctx, 1, comic, 0, PageOptions{})
	if err != nil || pg.ContentType != "image/png" || pg.Filename != "i1.png" || !bytes.Equal(pg.Data, pngBuf.Bytes()) {
		t.Fatalf("GetPage(epub, 0) ct=%q name=%q err=%v", pg.ContentType, pg.Filename, err)
	}
	if _, err := e.svc.GetPage(ctx, 1, comic, 1, PageOptions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("out of range: %v", err)
	}

	// UpdateLastRead の永続化。
	if err := e.svc.UpdateLastRead(ctx, 1, comic.ID, 1); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.GetBook(ctx, 1, comic.ID)
	if err != nil || got.LastReadPage != 1 || got.LastReadAt == nil {
		t.Errorf("last read not recorded: %+v err=%v", got, err)
	}

	// 既存行の page_count が NULL の場合は再スキャン対象になる (マイグレーション互換)。
	if _, err := e.db.Exec(`UPDATE books SET page_count = NULL WHERE id = ?`, comic.ID); err != nil {
		t.Fatal(err)
	}
	stats, err := e.svc.ScanSource(ctx, src)
	if err != nil || stats.Updated != 1 {
		t.Errorf("rescan after NULL page_count: stats=%+v err=%v", stats, err)
	}

	if hasPoppler {
		pdfBook := byTitle["doc"]
		if pdfBook == nil || pdfBook.PageCount != 2 {
			t.Fatalf("pdfBook = %+v", pdfBook)
		}
		opens.Store(0)
		// 同時リクエストでも PDF のダウンロードは 1 回だけ。
		var wg sync.WaitGroup
		for p := range 2 {
			wg.Add(1)
			go func(page int) {
				defer wg.Done()
				res, err := e.svc.GetPage(ctx, 1, pdfBook, page, PageOptions{})
				if err != nil {
					t.Errorf("GetPage(pdf, %d): %v", page, err)
					return
				}
				if res.ContentType != "image/jpeg" {
					t.Errorf("pdf page ct = %q", res.ContentType)
				}
				wantName := fmt.Sprintf("page-%d.jpg", page+1)
				if res.Filename != wantName {
					t.Errorf("pdf page filename = %q, want %q", res.Filename, wantName)
				}
				if _, err := jpeg.Decode(bytes.NewReader(res.Data)); err != nil {
					t.Errorf("pdf page not valid jpeg: %v", err)
				}
			}(p)
		}
		wg.Wait()
		if got := opens.Load(); got != 1 {
			t.Errorf("pdf SMB opens = %d, want 1 (cached)", got)
		}
	}
}

func TestPageFilename(t *testing.T) {
	tests := []struct {
		entryPath   string
		contentType string
		pageNum     int
		want        string
	}{
		{"OEBPS/images/p001.png", "image/png", 0, "p001.png"},
		{"OEBPS/images/cover.jpeg", "image/jpeg", 0, "cover.jpeg"},
		{"OEBPS/images/002.JPG", "image/jpeg", 1, "002.JPG"},
		{"OEBPS/images/i2.jxl", "image/jxl", 1, "i2.jxl"},
		{"OEBPS/images/i2.jxl", "image/jpeg", 1, "i2.jpg"},
		{"OEBPS/images/page1", "image/webp", 0, "page1.webp"},
		{"OEBPS/images/wrong.png", "image/jpeg", 2, "wrong.jpg"},
		{"OEBPS/images/表紙 01.png", "image/png", 0, "表紙 01.png"},
		{"", "image/jpeg", 0, "page-1.jpg"},
		{".png", "image/png", 3, "page-4.png"},
	}
	for _, tc := range tests {
		if got := pageFilename(tc.entryPath, tc.contentType, tc.pageNum); got != tc.want {
			t.Errorf("pageFilename(%q, %q, %d) = %q, want %q", tc.entryPath, tc.contentType, tc.pageNum, got, tc.want)
		}
	}
}

type countingFS struct {
	smbfs.LocalFS
	opens *atomic.Int32
}

func (c countingFS) Open(rel string) (smbfs.File, error) {
	c.opens.Add(1)
	return c.LocalFS.Open(rel)
}

func writeCustomEPUB(t *testing.T, p, title, manifest string, entries map[string][]byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) {
		w, _ := zw.Create(name)
		w.Write(data)
	}
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`))
	add("content.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf" version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>%s</dc:title></metadata><manifest>%s</manifest></package>`, title, manifest))
	for name, data := range entries {
		add(name, data)
	}
	zw.Close()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCoverFallbackAndWarnLog(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	var logBuf bytes.Buffer
	e.svc.log = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))

	var validPNG bytes.Buffer
	png.Encode(&validPNG, image.NewRGBA(image.Rect(0, 0, 20, 30)))

	dir := t.TempDir()
	// 1 枚目が壊れていて 2 枚目が有効な PNG → フォールバック成功 + Warn ログ
	writeCustomEPUB(t, filepath.Join(dir, "fallback.epub"), "Fallback Book",
		`<item id="c1" href="p1.png" media-type="image/png" properties="cover-image"/>`+
			`<item id="c2" href="p2.png" media-type="image/png"/>`,
		map[string][]byte{
			"p1.png": []byte("not-an-image"),
			"p2.png": validPNG.Bytes(),
		})
	// 壊れた表紙のみ → HasCover=false + Warn ログ
	writeCustomEPUB(t, filepath.Join(dir, "broken-cover.epub"), "Broken Cover Book",
		`<item id="c1" href="p1.png" media-type="image/png" properties="cover-image"/>`,
		map[string][]byte{
			"p1.png": []byte("not-an-image"),
		})

	src := e.addSource(t, 1, dir)
	stats, err := e.svc.ScanSource(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Added != 2 || stats.Failed != 0 {
		t.Fatalf("stats = %+v", stats)
	}

	books, _, err := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 50, 0)
	if err != nil || len(books) != 2 {
		t.Fatalf("ListBooks = %d, %v", len(books), err)
	}
	byTitle := map[string]*Book{}
	for _, b := range books {
		byTitle[b.Title] = b
	}
	if !byTitle["Fallback Book"].HasCover {
		t.Error("Fallback Book should have cover from second image")
	}
	if _, err := os.Stat(e.svc.Covers().Path(1, byTitle["Fallback Book"].ID, true)); err != nil {
		t.Errorf("fallback thumb not saved: %v", err)
	}
	if byTitle["Broken Cover Book"].HasCover {
		t.Error("Broken Cover Book should not have cover")
	}

	logs := logBuf.String()
	if !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "broken-cover.epub") || !strings.Contains(logs, "fallback.epub") {
		t.Errorf("expected WARN logs for cover failures, got:\n%s", logs)
	}
}

func TestScanJXLCoverEPUB(t *testing.T) {
	for _, bin := range []string{"cjxl", "djxl", "jxlinfo"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	tmp := t.TempDir()
	pngPath := filepath.Join(tmp, "cover.png")
	jxlPath := filepath.Join(tmp, "cover.jxl")
	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 40, 60)))
	if err := os.WriteFile(pngPath, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("cjxl", pngPath, jxlPath, "--quiet").CombinedOutput(); err != nil {
		t.Fatalf("cjxl: %v: %s", err, out)
	}
	jxlBytes, err := os.ReadFile(jxlPath)
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	e := newEnv(t)
	dir := t.TempDir()
	writeCustomEPUB(t, filepath.Join(dir, "jxl.epub"), "JXL Book",
		`<item id="img-p001" href="images/p001.jxl" media-type="image/jxl" properties="cover-image"/>`,
		map[string][]byte{"images/p001.jxl": jxlBytes})

	src := e.addSource(t, 1, dir)
	if _, err := e.svc.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	books, _, err := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 50, 0)
	if err != nil || len(books) != 1 {
		t.Fatalf("ListBooks = %d, %v", len(books), err)
	}
	if !books[0].HasCover {
		t.Fatal("JXL EPUB should have HasCover=true")
	}
	for _, thumb := range []bool{false, true} {
		if _, err := os.Stat(e.svc.Covers().Path(1, books[0].ID, thumb)); err != nil {
			t.Errorf("cover (thumb=%v) not saved: %v", thumb, err)
		}
	}
}

func TestListFacetsCoverSelection(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	dir := t.TempDir()

	// Series "Ordered": Vol 1 (title "Zeta") has cover, Vol 2 (title "Alpha") has cover → Vol 1 should win by series_index.
	writeEPUB(t, filepath.Join(dir, "o1.epub"), "Zeta", "AuthorA", "Ordered", 1, true)
	writeEPUB(t, filepath.Join(dir, "o2.epub"), "Alpha", "AuthorA", "Ordered", 2, true)
	// Series "Fallback": Vol 1 has no cover, Vol 2 has cover, Vol 3 has cover → Vol 2 should win.
	writeEPUB(t, filepath.Join(dir, "f1.epub"), "Beta 1", "AuthorB", "Fallback", 1, false)
	writeEPUB(t, filepath.Join(dir, "f2.epub"), "Beta 2", "AuthorB", "Fallback", 2, true)
	writeEPUB(t, filepath.Join(dir, "f3.epub"), "Beta 3", "AuthorB", "Fallback", 3, true)
	// Series "NoCover": no book has cover → CoverBookID should be empty.
	writeEPUB(t, filepath.Join(dir, "n1.epub"), "Gamma 1", "AuthorC", "NoCover", 1, false)

	src := e.addSource(t, 1, dir)
	if _, err := e.svc.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}

	books, _, err := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	byTitle := map[string]*Book{}
	for _, b := range books {
		byTitle[b.Title] = b
	}

	// Series facets
	series, total, err := e.svc.ListFacets(ctx, 1, FacetSeries, 50, 0)
	if err != nil || total != 3 {
		t.Fatalf("series total=%d err=%v", total, err)
	}
	seriesByName := map[string]Facet{}
	for _, f := range series {
		seriesByName[f.Name] = f
	}
	if got := seriesByName["Ordered"]; got.CoverBookID != byTitle["Zeta"].ID || got.CoverUpdatedAt.IsZero() {
		t.Errorf("Ordered cover = %+v, want %s", got, byTitle["Zeta"].ID)
	}
	if got := seriesByName["Fallback"]; got.CoverBookID != byTitle["Beta 2"].ID || got.CoverUpdatedAt.IsZero() {
		t.Errorf("Fallback cover = %+v, want %s", got, byTitle["Beta 2"].ID)
	}
	if got := seriesByName["NoCover"]; got.CoverBookID != "" || !got.CoverUpdatedAt.IsZero() {
		t.Errorf("NoCover cover = %+v, want empty", got)
	}

	// Author facets (ordered by sort_title, skipping coverless books)
	authors, total, err := e.svc.ListFacets(ctx, 1, FacetAuthor, 50, 0)
	if err != nil || total != 3 {
		t.Fatalf("authors total=%d err=%v", total, err)
	}
	authorByName := map[string]Facet{}
	for _, f := range authors {
		authorByName[f.Name] = f
	}
	if got := authorByName["AuthorA"]; got.CoverBookID != byTitle["Alpha"].ID {
		t.Errorf("AuthorA cover = %q, want %q (Alpha)", got.CoverBookID, byTitle["Alpha"].ID)
	}
	if got := authorByName["AuthorB"]; got.CoverBookID != byTitle["Beta 2"].ID {
		t.Errorf("AuthorB cover = %q, want %q (Beta 2)", got.CoverBookID, byTitle["Beta 2"].ID)
	}
	if got := authorByName["AuthorC"]; got.CoverBookID != "" {
		t.Errorf("AuthorC cover = %q, want empty", got.CoverBookID)
	}

	// Tag facets (writeEPUB creates "tag-<series>")
	tags, total, err := e.svc.ListFacets(ctx, 1, FacetTag, 50, 0)
	if err != nil || total != 3 {
		t.Fatalf("tags total=%d err=%v", total, err)
	}
	tagByName := map[string]Facet{}
	for _, f := range tags {
		tagByName[f.Name] = f
	}
	if got := tagByName["tag-Ordered"]; got.CoverBookID != byTitle["Alpha"].ID {
		t.Errorf("tag-Ordered cover = %q, want %q (Alpha)", got.CoverBookID, byTitle["Alpha"].ID)
	}
	if got := tagByName["tag-Fallback"]; got.CoverBookID != byTitle["Beta 2"].ID {
		t.Errorf("tag-Fallback cover = %q, want %q (Beta 2)", got.CoverBookID, byTitle["Beta 2"].ID)
	}
	if got := tagByName["tag-NoCover"]; got.CoverBookID != "" {
		t.Errorf("tag-NoCover cover = %q, want empty", got.CoverBookID)
	}
}

func TestSearchBooks(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	dir := t.TempDir()
	writeEPUB(t, filepath.Join(dir, "a.epub"), "ノルウェイの森", "村上 春樹", "上下巻", 1, false)
	writeEPUB(t, filepath.Join(dir, "b.epub"), "Other Book", "Bob Smith", "Misc", 1, false)
	writeMetadataEPUB(t, filepath.Join(dir, "c.epub"), `<dc:title>Comic</dc:title>
<dc:creator id="c1">原作 太郎</dc:creator><meta refines="#c1" property="role">aut</meta>
<dc:creator id="c2">作画 花子</dc:creator><meta refines="#c2" property="role">ill</meta>
<meta refines="#c2" property="file-as">サクガ ハナコ</meta>
<dc:creator opf:role="trl" xmlns:opf="http://www.idpf.org/2007/opf">Translator Jane</dc:creator>
<dc:publisher>架空 出版</dc:publisher>`)
	src := e.addSource(t, 1, dir)
	if _, err := e.svc.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		q    string
		want string // 期待する唯一のヒットのタイトル。空ならヒットなし。
	}{
		{"村上", "ノルウェイの森"},
		{"村上春樹", "ノルウェイの森"}, // 保存値の空白を無視する
		{"村上 春樹", "ノルウェイの森"},
		{"村上　春樹", "ノルウェイの森"}, // 全角空白区切り
		{"ノルウェイ", "ノルウェイの森"},
		{"上下", "ノルウェイの森"},           // シリーズ
		{"tag-misc", "Other Book"},  // タグ
		{"bobsmith", "Other Book"},  // 英字の大文字小文字と空白を無視する
		{"作画花子", "Comic"},           // aut 以外の creator (ill)
		{"サクガ", "Comic"},            // その読み
		{"translatorjane", "Comic"}, // aut 以外の creator (EPUB2 の opf:role)
		{"架空出版", "Comic"},           // 出版社
		{"花子サクガ", ""},               // 名前と読みをまたいでは一致しない
		{"村上 bob", ""},              // 全語に一致する必要がある
		{"%", ""},
	}
	for _, c := range cases {
		books, n, err := e.svc.ListBooks(ctx, 1, BookFilter{Query: c.q}, OrderTitle, 50, 0)
		if err != nil {
			t.Fatalf("%q: %v", c.q, err)
		}
		if c.want == "" {
			if n != 0 {
				t.Errorf("%q: got %d hits, want 0", c.q, n)
			}
			continue
		}
		if n != 1 || books[0].Title != c.want {
			t.Errorf("%q: got %d hits %+v, want %q", c.q, n, books, c.want)
		}
	}
	// 他ユーザーの書籍は検索に出ない。
	if _, n, _ := e.svc.ListBooks(ctx, 2, BookFilter{Query: "村上"}, OrderTitle, 50, 0); n != 0 {
		t.Errorf("user 2 search hits = %d", n)
	}
}

// writeMetadataEPUB は OPF の metadata 要素の中身を指定して EPUB を書き出す。
func writeMetadataEPUB(t *testing.T, p, metadata string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) {
		w, _ := zw.Create(name)
		w.Write(data)
	}
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="content.opf" media-type="application/oebps-package+xml"/></rootfiles></container>`))
	add("content.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf" version="3.0"><metadata xmlns:dc="http://purl.org/dc/elements/1.1/">%s</metadata><manifest></manifest></package>`, metadata))
	zw.Close()
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestForceScanSource(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	dir := t.TempDir()
	writeEPUB(t, filepath.Join(dir, "a.epub"), "Book A", "Author A", "", 0, true)
	src := e.addSource(t, 1, dir)

	stats, err := e.svc.ScanSource(ctx, src)
	if err != nil || stats.Added != 1 {
		t.Fatalf("initial scan: stats=%+v err=%v", stats, err)
	}
	books, _, err := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 10, 0)
	if err != nil || len(books) != 1 {
		t.Fatalf("list books: %v %d", err, len(books))
	}
	coverPath := e.svc.Covers().Path(1, books[0].ID, false)
	if err := os.Remove(coverPath); err != nil {
		t.Fatalf("remove cover: %v", err)
	}

	// 通常スキャンではサイズ・mtime が同じためスキップされ、表紙は再生成されない。
	stats, err = e.svc.ScanSource(ctx, src)
	if err != nil || stats.Updated != 0 {
		t.Fatalf("normal rescan: stats=%+v err=%v", stats, err)
	}
	if _, err := os.Stat(coverPath); !os.IsNotExist(err) {
		t.Fatalf("cover unexpectedly recreated on normal scan: %v", err)
	}

	// 強制再スキャンではサイズ・mtime が同じでも再インデックスされ、表紙が再生成される。
	stats, err = e.svc.ForceScanSource(ctx, src)
	if err != nil || stats.Updated != 1 {
		t.Fatalf("force rescan: stats=%+v err=%v", stats, err)
	}
	if _, err := os.Stat(coverPath); err != nil {
		t.Fatalf("cover not recreated on force scan: %v", err)
	}
}

// writeFixedLayoutEPUB は images をページ順に並べた固定レイアウト EPUB を書き出す。
func writeFixedLayoutEPUB(t *testing.T, p string, images [][]byte) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, data []byte) { w, _ := zw.Create(name); w.Write(data) }
	add("META-INF/container.xml", []byte(`<container><rootfiles><rootfile full-path="c.opf"/></rootfiles></container>`))
	var manifest, spine strings.Builder
	for i, img := range images {
		fmt.Fprintf(&manifest, `<item id="p%d" href="p%d.xhtml" media-type="application/xhtml+xml"/><item id="i%d" href="i%d.png" media-type="image/png"/>`, i, i, i, i)
		fmt.Fprintf(&spine, `<itemref idref="p%d"/>`, i)
		add(fmt.Sprintf("p%d.xhtml", i), fmt.Appendf(nil, `<html><body><img src="i%d.png"/></body></html>`, i))
		add(fmt.Sprintf("i%d.png", i), img)
	}
	add("c.opf", fmt.Appendf(nil, `<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Fixed</dc:title><meta property="rendition:layout">pre-paginated</meta></metadata>
<manifest>%s</manifest><spine>%s</spine></package>`, manifest.String(), spine.String()))
	zw.Close()
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// noisyPNG は再圧縮で確実に小さくなる (PNG では圧縮しにくい) 画像を返す。
func noisyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(1)
	for i := range img.Pix {
		seed = seed*1664525 + 1013904223
		img.Pix[i] = uint8(seed >> 24)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCompressedPageCacheAndPrefetch(t *testing.T) {
	ctx := context.Background()
	var opens atomic.Int32
	dial := func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) {
		return countingFS{LocalFS: smbfs.LocalFS{Root: c.Host}, opens: &opens}, nil
	}
	e := newEnvWithDial(t, dial)
	// キャッシュと先読みを有効にした Service に差し替える。
	box, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	svc, err := NewService(Options{Store: NewStore(e.db), Box: box, DataDir: t.TempDir(), Workers: 1, Dial: dial,
		PageCacheMaxBytes: 64 << 20, PrefetchPages: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	e.svc = svc

	dir := t.TempDir()
	var tinyBuf bytes.Buffer
	png.Encode(&tinyBuf, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	tiny := tinyBuf.Bytes()
	writeFixedLayoutEPUB(t, filepath.Join(dir, "fixed.epub"), [][]byte{
		noisyPNG(t, 300, 200), noisyPNG(t, 200, 300), noisyPNG(t, 200, 300), noisyPNG(t, 200, 300), tiny,
	})
	src := e.addSource(t, 1, dir)
	if _, err := svc.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	books, _, _ := svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 10, 0)
	if len(books) != 1 || books[0].PageCount != 5 {
		t.Fatalf("books = %+v", books)
	}
	b := books[0]
	opts := PageOptions{Encoding: meta.PageEncoding{MaxLongSide: 100, Quality: 70, Format: "image/jpeg"}}

	// 1. 縮小 JPEG が返り、ファイル名の拡張子も揃う。
	pg, err := svc.GetPage(ctx, 1, b, 0, opts)
	if err != nil || pg.ContentType != "image/jpeg" || pg.Filename != "i0.jpg" {
		t.Fatalf("GetPage compressed: %+v err=%v", pg, err)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(pg.Data)); err != nil || cfg.Width != 100 || cfg.Height != 66 {
		t.Errorf("compressed size = %dx%d err=%v", cfg.Width, cfg.Height, err)
	}

	// 2. 先読みで後続 2 ページだけがキャッシュされる。
	svc.PrefetchAround(1, b, 0, opts)
	svc.prefetch.wg.Wait()
	for n, want := range []bool{true, true, true, false, false} {
		k, _ := svc.pageCache.key(b, opts.Encoding, n)
		if got := svc.pageCache.Has(k); got != want {
			t.Errorf("page %d cached = %v, want %v", n, got, want)
		}
	}

	// 3. キャッシュ済みページは SMB を開かずに返る。
	opens.Store(0)
	if _, err := svc.GetPage(ctx, 1, b, 2, opts); err != nil {
		t.Fatal(err)
	}
	if got := opens.Load(); got != 0 {
		t.Errorf("SMB opens for cached page = %d, want 0", got)
	}

	// 4. 再圧縮で大きくなる小さな PNG は元データのまま返す。
	pg, err = svc.GetPage(ctx, 1, b, 4, opts)
	if err != nil || pg.ContentType != "image/png" || !bytes.Equal(pg.Data, tiny) {
		t.Errorf("tiny page: ct=%q err=%v", pg.ContentType, err)
	}

	// 5. 書籍の削除でキャッシュも消える。
	svc.pageCache.RemoveBook(b.ID)
	k, _ := svc.pageCache.key(b, opts.Encoding, 0)
	if svc.pageCache.Has(k) || svc.pageCache.total != 0 {
		t.Errorf("cache not cleared: total=%d", svc.pageCache.total)
	}
}

func TestPageCacheEviction(t *testing.T) {
	ctx := context.Background()
	c, err := newPageCache(t.TempDir(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	b := &Book{ID: "11111111-1111-1111-1111-111111111111", MTime: time.Unix(1, 0), Size: 1}
	enc := meta.PageEncoding{MaxLongSide: 10, Quality: 10, Format: "image/jpeg"}
	for n := range 5 {
		k, _ := c.key(b, enc, n)
		if _, err := c.Get(ctx, k, func() (*cachedPage, error) {
			return &cachedPage{data: bytes.Repeat([]byte{byte(n)}, 300), contentType: "image/jpeg"}, nil
		}); err != nil {
			t.Fatal(err)
		}
		// mtime の順序を確実にする。
		p, _, _ := c.lookup(k)
		ts := time.Unix(int64(100+n), 0)
		os.Chtimes(p, ts, ts)
	}
	if c.total > 1000 {
		t.Errorf("total = %d, want <= 1000", c.total)
	}
	k4, _ := c.key(b, enc, 4)
	k0, _ := c.key(b, enc, 0)
	if !c.Has(k4) || c.Has(k0) {
		t.Errorf("eviction order wrong: has4=%v has0=%v", c.Has(k4), c.Has(k0))
	}
}

func TestPrefetchWindow(t *testing.T) {
	if got := fmt.Sprint(prefetchWindow(5, 3, 2, 8)); got != "[6 7 4 3]" {
		t.Errorf("window = %s", got)
	}
	if got := fmt.Sprint(prefetchWindow(0, 2, 2, 1)); got != "[]" {
		t.Errorf("window = %s", got)
	}
}

func TestPrefetchStopsAfterClose(t *testing.T) {
	e := newEnv(t)
	box, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	svc, err := NewService(Options{Store: NewStore(e.db), Box: box, DataDir: t.TempDir(), PageCacheMaxBytes: 1 << 20, PrefetchPages: 5})
	if err != nil {
		t.Fatal(err)
	}
	svc.Close()
	b := &Book{ID: "11111111-1111-1111-1111-111111111111", MIME: meta.MIMEEPUB, PageCount: 10}
	svc.PrefetchAround(1, b, 0, PageOptions{Encoding: meta.PageEncoding{MaxLongSide: 10, Quality: 10}})
	svc.prefetch.mu.Lock()
	n := len(svc.prefetch.jobs)
	svc.prefetch.mu.Unlock()
	if n != 0 {
		t.Errorf("prefetch started after Close: %d jobs", n)
	}
}

func TestPrefetchFailingJobEnds(t *testing.T) {
	// 書籍ファイルが無い (SMB 読み取りが失敗し続ける) 場合、ジョブは打ち切られて終了する。
	e := newEnv(t)
	box, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	svc, err := NewService(Options{Store: NewStore(e.db), Box: box, DataDir: t.TempDir(), PageCacheMaxBytes: 1 << 20, PrefetchPages: 10,
		Dial: func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) {
			return nil, errors.New("connection reset")
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	b := &Book{ID: "11111111-1111-1111-1111-111111111111", MIME: meta.MIMEPDF, PageCount: 20}
	svc.PrefetchAround(1, b, 0, PageOptions{Encoding: meta.PageEncoding{MaxLongSide: 10, Quality: 10}})
	done := make(chan struct{})
	go func() { svc.prefetch.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("failing prefetch job did not end")
	}
}

func TestPrefetchParallel(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	box, _ := crypto.New(bytes.Repeat([]byte{1}, 32))
	svc, err := NewService(Options{Store: NewStore(e.db), Box: box, DataDir: t.TempDir(), Workers: 1,
		Dial:              func(ctx context.Context, c smbfs.Config) (smbfs.FS, error) { return smbfs.LocalFS{Root: c.Host}, nil },
		PageCacheMaxBytes: 64 << 20, PrefetchPages: 10, PrefetchParallel: 3})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	e.svc = svc

	// 生成処理を差し替え、同時実行数を計測する。
	var cur, peak atomic.Int32
	orig := renderCompressedPageFn
	t.Cleanup(func() { renderCompressedPageFn = orig })
	renderCompressedPageFn = func(ctx context.Context, src *pageSource, entry meta.Page, pageNum int, enc meta.PageEncoding) (*cachedPage, error) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		defer cur.Add(-1)
		return orig(ctx, src, entry, pageNum, enc)
	}

	var pngBuf bytes.Buffer
	png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 8, 8)))
	dir := t.TempDir()
	imgs := make([][]byte, 8)
	for i := range imgs {
		imgs[i] = pngBuf.Bytes()
	}
	writeFixedLayoutEPUB(t, filepath.Join(dir, "a.epub"), imgs)
	writeFixedLayoutEPUB(t, filepath.Join(dir, "b.epub"), imgs)
	src := e.addSource(t, 1, dir)
	if _, err := svc.ScanSource(ctx, src); err != nil {
		t.Fatal(err)
	}
	books, _, _ := svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 10, 0)
	if len(books) != 2 {
		t.Fatalf("books = %d", len(books))
	}
	opts := PageOptions{Encoding: meta.PageEncoding{MaxLongSide: 100, Quality: 70, Format: "image/jpeg"}}

	// 1 冊だけでも複数ページを同時に圧縮する。
	svc.PrefetchAround(1, books[0], 0, opts)
	svc.prefetch.wg.Wait()
	if got := peak.Load(); got != 3 {
		t.Errorf("single book peak concurrency = %d, want 3", got)
	}
	for n := 1; n < 8; n++ {
		k, _ := svc.pageCache.key(books[0], opts.Encoding, n)
		if !svc.pageCache.Has(k) {
			t.Errorf("page %d not prefetched", n)
		}
	}

	// 2 冊同時でもサーバー全体の同時圧縮数は上限を超えない。
	peak.Store(0)
	svc.PrefetchAround(1, books[1], 0, opts)
	svc.PrefetchAround(1, books[0], 0, PageOptions{Encoding: meta.PageEncoding{MaxLongSide: 50, Quality: 70, Format: "image/jpeg"}})
	svc.prefetch.wg.Wait()
	if got := peak.Load(); got > 3 || got < 2 {
		t.Errorf("two books peak concurrency = %d, want 2..3", got)
	}
}

func TestPageSourceResetCountsOnce(t *testing.T) {
	ps := &pageSource{}
	gen := ps.generation()
	// 同じ接続で並行して失敗したワーカーのうち、reset できるのは 1 つだけ。
	if !ps.reset(gen) || ps.reset(gen) {
		t.Error("reset should succeed exactly once per generation")
	}
	if ps.generation() != gen+1 {
		t.Errorf("generation = %d", ps.generation())
	}
}

func TestListBooksReadStatus(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	src1 := e.addSource(t, 1, t.TempDir())
	src2 := e.addSource(t, 2, t.TempDir())

	upsert := func(id string, uid, sid int64, title string, pageCount int) {
		t.Helper()
		if err := e.svc.UpsertBook(ctx, &BookRecord{
			ID: id, UserID: uid, SourceID: sid, RelPath: id + ".epub",
			MIME: meta.MIMEEPUB, Size: 100, MTime: 1, PageCount: pageCount,
			Meta: meta.Metadata{Title: title},
		}); err != nil {
			t.Fatal(err)
		}
	}

	upsert("unread-old", 1, src1.ID, "Unread Old", 10)
	upsert("unread-new", 1, src1.ID, "Unread New", 10)
	upsert("unread-reflow", 1, src1.ID, "Unread Reflow", 0)
	upsert("reading-old", 1, src1.ID, "Reading Old", 10)
	upsert("reading-new", 1, src1.ID, "Reading New", 10)
	upsert("finished", 1, src1.ID, "Finished", 10)
	upsert("other-user", 2, src2.ID, "Other User", 10)

	// added_at を明示して並び順を固定する。
	for id, ts := range map[string]int64{
		"unread-old":    100,
		"unread-reflow": 200,
		"unread-new":    300,
	} {
		if _, err := e.db.ExecContext(ctx, `UPDATE books SET added_at = ? WHERE id = ?`, ts, id); err != nil {
			t.Fatal(err)
		}
	}
	// 読書進捗を設定する。
	for _, u := range []struct {
		id     string
		page   int
		readAt int64
	}{
		{"reading-old", 3, 1000},
		{"reading-new", 1, 2000},
		{"finished", 10, 3000},
		{"other-user", 2, 4000},
	} {
		if _, err := e.db.ExecContext(ctx, `UPDATE books SET last_read_page = ?, last_read_at = ? WHERE id = ?`, u.page, u.readAt, u.id); err != nil {
			t.Fatal(err)
		}
	}

	// 未読 (追加日時の新しい順): last_read_page = 0 のみ (リフロー本も含む)。
	unread, total, err := e.svc.ListBooks(ctx, 1, BookFilter{ReadStatus: ReadStatusUnread}, OrderRecent, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(unread) != 3 {
		t.Fatalf("unread total=%d len=%d", total, len(unread))
	}
	wantUnread := []string{"unread-new", "unread-reflow", "unread-old"}
	for i, w := range wantUnread {
		if unread[i].ID != w {
			t.Errorf("unread[%d] = %q, want %q", i, unread[i].ID, w)
		}
	}

	// 読みかけ (最近読んだ順): 0 < last_read_page < page_count のみ。完読・未読・他ユーザーは除外。
	reading, total, err := e.svc.ListBooks(ctx, 1, BookFilter{ReadStatus: ReadStatusReading}, OrderLastRead, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(reading) != 2 {
		t.Fatalf("reading total=%d len=%d", total, len(reading))
	}
	wantReading := []string{"reading-new", "reading-old"}
	for i, w := range wantReading {
		if reading[i].ID != w {
			t.Errorf("reading[%d] = %q, want %q", i, reading[i].ID, w)
		}
	}
}

func TestFlightGroupSharesResult(t *testing.T) {
	var g flightGroup[int]
	miss := func() (int, bool) { return 0, false }
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	produce := func() (int, error) {
		calls.Add(1)
		close(started)
		<-release
		return 42, nil
	}
	results := make(chan int, 2)
	do := func() {
		v, err := g.do(context.Background(), "k", miss, produce)
		if err != nil {
			t.Error(err)
		}
		results <- v
	}
	go do()
	<-started

	// 待っている側の ctx が終わったら、生成の完了を待たずに戻る。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.do(ctx, "k", miss, produce); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled waiter: err = %v", err)
	}

	go do()
	time.Sleep(20 * time.Millisecond) // 2 つ目の要求を待機に入らせる
	close(release)
	if a, b := <-results, <-results; a != 42 || b != 42 {
		t.Errorf("results = %d, %d, want 42", a, b)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("produce called %d times, want 1", got)
	}
}

func TestFlightGroupPanic(t *testing.T) {
	var g flightGroup[int]
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	miss := func() (int, bool) { return 0, false }
	started, release := make(chan struct{}), make(chan struct{})
	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		g.do(ctx, "k", miss, func() (int, error) {
			close(started)
			<-release
			panic("boom")
		})
	}()
	<-started

	// 待っている側にはゼロ値ではなくエラーが返る。
	waiter := make(chan error, 1)
	waiting := make(chan struct{})
	go func() {
		_, err := g.do(ctx, "k", func() (int, bool) { close(waiting); return 0, false },
			func() (int, error) { return 0, errors.New("must not be called") })
		waiter <- err
	}()
	<-waiting
	// cached と待機の判定は同じロック内なので、ロックを取得できた時点で待機側の判定は終わっている。
	g.mu.Lock()
	inflight := len(g.calls)
	g.mu.Unlock()
	if inflight != 1 {
		t.Errorf("inflight = %d, want 1", inflight)
	}
	close(release)
	if err := <-waiter; !errors.Is(err, errFlightPanicked) {
		t.Errorf("waiter err = %v, want errFlightPanicked", err)
	}
	if r := <-recovered; r != "boom" {
		t.Errorf("recovered = %v, want boom", r)
	}

	// 同じキーで再試行できる。
	if v, err := g.do(ctx, "k", miss, func() (int, error) { return 7, nil }); v != 7 || err != nil {
		t.Errorf("retry = %d, %v", v, err)
	}
}
