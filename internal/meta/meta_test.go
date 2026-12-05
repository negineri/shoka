package meta

import (
	"archive/zip"
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 100, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildEPUB(t *testing.T, files map[string][]byte) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buf.Bytes())
}

const containerXML = `<?xml version="1.0"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/></rootfiles>
</container>`

func TestParseEPUB3(t *testing.T) {
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="uid">
 <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
  <dc:title id="t2">サブタイトル</dc:title>
  <dc:title id="t1">テスト  書籍</dc:title>
  <meta refines="#t1" property="title-type">main</meta>
  <dc:creator id="c1">山田 太郎</dc:creator>
  <meta refines="#c1" property="role" scheme="marc:relators">aut</meta>
  <meta refines="#c1" property="file-as">ヤマダ タロウ</meta>
  <dc:creator id="c2">佐藤 花子</dc:creator>
  <meta refines="#c2" property="role" scheme="marc:relators">ill</meta>
  <dc:subject>漫画</dc:subject><dc:subject>SF</dc:subject><dc:subject>漫画</dc:subject>
  <dc:language>ja</dc:language>
  <dc:publisher>出版社</dc:publisher>
  <meta property="belongs-to-collection" id="s1">テストシリーズ</meta>
  <meta refines="#s1" property="collection-type">series</meta>
  <meta refines="#s1" property="group-position">3</meta>
 </metadata>
 <manifest>
  <item id="img1" href="images/p1.png" media-type="image/png"/>
  <item id="cov" href="images/c%20over.png" media-type="image/png" properties="cover-image"/>
 </manifest>
</package>`
	cover := pngBytes(t, 20, 30)
	r := buildEPUB(t, map[string][]byte{
		"mimetype":                []byte("application/epub+zip"),
		"META-INF/container.xml":  []byte(containerXML),
		"OEBPS/content.opf":       []byte(opf),
		"OEBPS/images/p1.png":     pngBytes(t, 5, 5),
		"OEBPS/images/c over.png": cover,
	})
	b, err := ParseEPUB(r, r.Size(), "dir/file.epub")
	if err != nil {
		t.Fatal(err)
	}
	if b.Title != "テスト 書籍" {
		t.Errorf("Title = %q", b.Title)
	}
	if len(b.Authors) != 1 || b.Authors[0].Name != "山田 太郎" || b.Authors[0].SortName != "ヤマダ タロウ" {
		t.Errorf("Authors = %+v", b.Authors)
	}
	if len(b.Tags) != 2 {
		t.Errorf("Tags = %v", b.Tags)
	}
	if b.Series != "テストシリーズ" || b.SeriesIndex == nil || *b.SeriesIndex != 3 {
		t.Errorf("Series = %q %v", b.Series, b.SeriesIndex)
	}
	if b.Language != "ja" || b.Publisher != "出版社" {
		t.Errorf("Language/Publisher = %q %q", b.Language, b.Publisher)
	}
	if !bytes.Equal(b.Cover, cover) {
		t.Error("cover-image not selected")
	}
}

func TestParseEPUB2Calibre(t *testing.T) {
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
 <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
  <dc:creator opf:role="aut" opf:file-as="Doe, John">John Doe</dc:creator>
  <meta name="calibre:series" content="Saga"/>
  <meta name="calibre:series_index" content="1.5"/>
  <meta name="cover" content="cimg"/>
 </metadata>
 <manifest>
  <item id="other" href="a.png" media-type="image/png"/>
  <item id="cimg" href="b.png" media-type="image/png"/>
 </manifest>
</package>`
	cover := pngBytes(t, 4, 4)
	r := buildEPUB(t, map[string][]byte{
		"META-INF/container.xml": []byte(containerXML),
		"OEBPS/content.opf":      []byte(opf),
		"OEBPS/a.png":            pngBytes(t, 2, 2),
		"OEBPS/b.png":            cover,
	})
	b, err := ParseEPUB(r, r.Size(), "Some Book.epub")
	if err != nil {
		t.Fatal(err)
	}
	if b.Title != "Some Book" {
		t.Errorf("Title fallback = %q", b.Title)
	}
	if len(b.Authors) != 1 || b.Authors[0].SortName != "Doe, John" {
		t.Errorf("Authors = %+v", b.Authors)
	}
	if b.Series != "Saga" || b.SeriesIndex == nil || *b.SeriesIndex != 1.5 {
		t.Errorf("Series = %q %v", b.Series, b.SeriesIndex)
	}
	if !bytes.Equal(b.Cover, cover) {
		t.Error("meta cover not selected")
	}
}

func TestParseEPUBBroken(t *testing.T) {
	r := bytes.NewReader([]byte("not a zip"))
	if _, err := ParseEPUB(r, r.Size(), "x.epub"); err == nil {
		t.Error("expected error")
	}
}

func TestPDFMetadata(t *testing.T) {
	m := pdfMetadata("Title:          My PDF\nAuthor:         A; B、C\nKeywords:       x, y\nCreationDate:   Tue Mar  5 10:00:00 2024 UTC\nPages:          10\n")
	m.Normalize("f.pdf")
	if m.Title != "My PDF" || len(m.Authors) != 3 || len(m.Tags) != 2 || m.Published != "2024-03-05" {
		t.Errorf("unexpected: %+v", m)
	}
}

func TestParsePDF(t *testing.T) {
	if _, err := exec.LookPath("pdfinfo"); err != nil {
		t.Skip("poppler-utils not installed")
	}
	// 最小構成の PDF (xref オフセットは pdfinfo が修復するため不正確でも可)。
	pdf := "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
		"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
		"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 300]>>endobj\n" +
		"4 0 obj<</Title(Sample Title)/Author(Someone)>>endobj\n" +
		"trailer<</Root 1 0 R/Info 4 0 R/Size 5>>\n%%EOF\n"
	p := filepath.Join(t.TempDir(), "s.pdf")
	if err := os.WriteFile(p, []byte(pdf), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := ParsePDF(context.Background(), p, "s.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if b.Title != "Sample Title" || len(b.Authors) != 1 {
		t.Errorf("unexpected: %+v", b.Metadata)
	}
	if b.Cover == nil {
		t.Error("cover not rendered")
	}
}

func TestImages(t *testing.T) {
	cover, thumb, err := Images(pngBytes(t, 300, 2000))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		data []byte
		h    int
	}{{cover, CoverMaxHeight}, {thumb, ThumbMaxHeight}} {
		img, err := jpeg.Decode(bytes.NewReader(tc.data))
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds().Dy() != tc.h {
			t.Errorf("height = %d, want %d", img.Bounds().Dy(), tc.h)
		}
	}
	if _, _, err := Images([]byte("garbage")); err == nil {
		t.Error("expected error")
	}
}
