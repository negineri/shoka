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
	ctx := context.Background()
	cover, thumb, err := Images(ctx, pngBytes(t, 300, 2000))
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
	if _, _, err := Images(ctx, []byte("garbage")); err == nil {
		t.Error("expected error")
	}
}

func TestImageFormatDetection(t *testing.T) {
	if !isJXL([]byte{0xFF, 0x0A, 0x00}) {
		t.Error("naked JXL not detected")
	}
	if !isJXL(append(append([]byte{}, jxlContainerSig...), 0x00)) {
		t.Error("container JXL not detected")
	}
	if isJXL([]byte{0xFF, 0xD8, 0xFF}) {
		t.Error("JPEG misdetected as JXL")
	}

	// major brand = avif
	avifMajor := []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'a', 'v', 'i', 'f', 0, 0, 0, 0, 'm', 'i', 'f', '1'}
	if !isAVIF(avifMajor) {
		t.Error("AVIF major brand not detected")
	}
	// compatible brand = avis
	avifCompat := []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'm', 'i', 'f', '1', 0, 0, 0, 0, 'm', 'i', 'a', 'f', 'a', 'v', 'i', 's'}
	if !isAVIF(avifCompat) {
		t.Error("AVIF compatible brand not detected")
	}
	// non-AVIF ftyp (heic)
	heic := []byte{0, 0, 0, 20, 'f', 't', 'y', 'p', 'h', 'e', 'i', 'c', 0, 0, 0, 0, 'm', 'i', 'f', '1'}
	if isAVIF(heic) {
		t.Error("HEIC misdetected as AVIF")
	}
	if isAVIF([]byte("short")) {
		t.Error("short bytes misdetected as AVIF")
	}

	w, h, err := parseJXLInfoDimensions("JPEG XL file format container (ISO/IEC 18181-2)\nJPEG XL image, 1200x1800, lossy, 8-bit RGB\n")
	if err != nil || w != 1200 || h != 1800 {
		t.Errorf("parseJXLInfoDimensions = %d, %d, %v", w, h, err)
	}
	if _, _, err := parseJXLInfoDimensions("unexpected output"); err == nil {
		t.Error("expected parseJXLInfoDimensions error")
	}
	if err := checkDimensions(10000, 10000); err != nil {
		t.Errorf("10000x10000 should be allowed: %v", err)
	}
	if err := checkDimensions(10001, 10000); err == nil {
		t.Error("10001x10000 should exceed maxPixels")
	}
	if err := checkDimensions(0, 100); err == nil {
		t.Error("zero width should fail")
	}
}

func TestImagesJXL(t *testing.T) {
	for _, bin := range []string{"cjxl", "djxl", "jxlinfo"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "in.png")
	if err := os.WriteFile(pngPath, pngBytes(t, 300, 2000), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"naked", []string{"--quiet"}},
		{"container", []string{"--quiet", "--container=1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jxlPath := filepath.Join(dir, tc.name+".jxl")
			args := append([]string{pngPath, jxlPath}, tc.args...)
			if out, err := exec.Command("cjxl", args...).CombinedOutput(); err != nil {
				t.Fatalf("cjxl failed: %v: %s", err, out)
			}
			jxlBytes, err := os.ReadFile(jxlPath)
			if err != nil {
				t.Fatal(err)
			}
			cover, thumb, err := Images(context.Background(), jxlBytes)
			if err != nil {
				t.Fatalf("Images(jxl) failed: %v", err)
			}
			for _, want := range []struct {
				data []byte
				h    int
			}{{cover, CoverMaxHeight}, {thumb, ThumbMaxHeight}} {
				img, err := jpeg.Decode(bytes.NewReader(want.data))
				if err != nil {
					t.Fatal(err)
				}
				if img.Bounds().Dy() != want.h {
					t.Errorf("height = %d, want %d", img.Bounds().Dy(), want.h)
				}
			}
		})
	}
}

func TestImagesAVIF(t *testing.T) {
	for _, bin := range []string{"avifenc", "avifdec"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "in.png")
	avifPath := filepath.Join(dir, "in.avif")
	if err := os.WriteFile(pngPath, pngBytes(t, 300, 2000), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("avifenc", pngPath, avifPath).CombinedOutput(); err != nil {
		t.Fatalf("avifenc failed: %v: %s", err, out)
	}
	avifBytes, err := os.ReadFile(avifPath)
	if err != nil {
		t.Fatal(err)
	}
	cover, thumb, err := Images(context.Background(), avifBytes)
	if err != nil {
		t.Fatalf("Images(avif) failed: %v", err)
	}
	for _, want := range []struct {
		data []byte
		h    int
	}{{cover, CoverMaxHeight}, {thumb, ThumbMaxHeight}} {
		img, err := jpeg.Decode(bytes.NewReader(want.data))
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds().Dy() != want.h {
			t.Errorf("height = %d, want %d", img.Bounds().Dy(), want.h)
		}
	}
}

func TestEPUBFallbackCovers(t *testing.T) {
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
 <metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Fallback</dc:title></metadata>
 <manifest>
  <item id="p1" href="images/p1.png" media-type="image/png" properties="cover-image"/>
  <item id="p2" href="images/p2.png" media-type="image/png"/>
  <item id="p3" href="images/p3.png" media-type="image/png"/>
 </manifest>
</package>`
	img1 := []byte("broken-cover")
	img2 := pngBytes(t, 10, 20)
	img3 := pngBytes(t, 15, 25)
	r := buildEPUB(t, map[string][]byte{
		"META-INF/container.xml": []byte(containerXML),
		"OEBPS/content.opf":      []byte(opf),
		"OEBPS/images/p1.png":    img1,
		"OEBPS/images/p2.png":    img2,
		"OEBPS/images/p3.png":    img3,
	})
	b, err := ParseEPUB(r, r.Size(), "f.epub")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b.Cover, img1) {
		t.Fatal("expected p1 as primary cover")
	}
	fallbacks := EPUBFallbackCovers(r, r.Size(), 1)
	if len(fallbacks) != 1 || !bytes.Equal(fallbacks[0], img2) {
		t.Fatalf("fallbacks(1) = len %d, want [img2]", len(fallbacks))
	}
	fallbacks = EPUBFallbackCovers(r, r.Size(), 5)
	if len(fallbacks) != 2 || !bytes.Equal(fallbacks[0], img2) || !bytes.Equal(fallbacks[1], img3) {
		t.Fatalf("fallbacks(5) = len %d, want [img2, img3]", len(fallbacks))
	}
}
