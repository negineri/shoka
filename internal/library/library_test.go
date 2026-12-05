package library

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/png"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/negineri/shoka/internal/crypto"
	"github.com/negineri/shoka/internal/db"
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
