package meta

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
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
	if len(b.Contributors) != 1 || b.Contributors[0].Name != "佐藤 花子" {
		t.Errorf("Contributors = %+v", b.Contributors)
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
	m, pages := parsePDFInfo("Title:          My PDF\nAuthor:         A; B、C\nKeywords:       x, y\nCreationDate:   Tue Mar  5 10:00:00 2024 UTC\nPages:          10\n")
	m.Normalize("f.pdf")
	if m.Title != "My PDF" || len(m.Authors) != 3 || len(m.Tags) != 2 || pages != 10 || m.Published != "2024-03-05" {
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
	if b.PageCount != 1 {
		t.Errorf("PageCount = %d, want 1", b.PageCount)
	}
	pageJPG, _, err := RenderPDFPage(context.Background(), p, 1, PageEncoding{})
	if err != nil {
		t.Fatalf("RenderPDFPage: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(pageJPG)); err != nil {
		t.Errorf("RenderPDFPage did not return valid JPEG: %v", err)
	}
}

// 4x4 赤単色の最小 JPEG XL バイト列。
var testJXLBytes = []byte{
	0xff, 0x0a, 0x18, 0x90, 0x01, 0x00, 0x13, 0x88, 0x02, 0x00, 0xc0, 0x00,
	0xb5, 0x9f, 0x20, 0x00, 0x00, 0x15, 0x2a, 0xa3, 0x8c, 0x1b, 0xbc, 0x9c,
	0xeb, 0xf9, 0xf2, 0x43, 0x87, 0xc5, 0xb4, 0x8d, 0xeb, 0x0c, 0x6d, 0xb5,
	0x6d, 0x61, 0x09, 0x63, 0xb3, 0xbd, 0x30, 0x48, 0x48, 0x38, 0x83, 0x8d,
	0x8b, 0x04, 0xdf, 0x9c, 0xa5, 0x91, 0x69, 0x06, 0x24, 0xa2, 0x92, 0x04,
}

func TestParseEPUBFixedLayoutPages(t *testing.T) {
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
 <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
  <dc:title>Fixed Manga</dc:title>
  <meta property="rendition:layout">pre-paginated</meta>
 </metadata>
 <manifest>
  <item id="p1" href="text/p1.xhtml" media-type="application/xhtml+xml"/>
  <item id="p2" href="text/p2.xhtml" media-type="application/xhtml+xml"/>
  <item id="p3" href="images/p3.png" media-type="image/png"/>
  <item id="img1" href="images/p1.png" media-type="image/png" properties="cover-image"/>
  <item id="img2" href="images/p2.jxl" media-type="image/jxl"/>
 </manifest>
 <spine>
  <itemref idref="p1"/>
  <itemref idref="p2"/>
  <itemref idref="p3"/>
 </spine>
</package>`
	p1Img := pngBytes(t, 8, 12)
	p3Img := pngBytes(t, 6, 9)
	r := buildEPUB(t, map[string][]byte{
		"META-INF/container.xml": []byte(containerXML),
		"OEBPS/content.opf":      []byte(opf),
		"OEBPS/text/p1.xhtml":    []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><img src="../images/p1.png"/></body></html>`),
		"OEBPS/text/p2.xhtml":    []byte(`<html xmlns="http://www.w3.org/1999/xhtml"><body><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="../images/p2.jxl"/></svg></body></html>`),
		"OEBPS/images/p1.png":    p1Img,
		"OEBPS/images/p2.jxl":    testJXLBytes,
		"OEBPS/images/p3.png":    p3Img,
	})
	b, err := ParseEPUB(r, r.Size(), "manga.epub")
	if err != nil {
		t.Fatal(err)
	}
	if b.PageCount != 3 || len(b.Pages) != 3 {
		t.Fatalf("Pages = %d (%+v), want 3", b.PageCount, b.Pages)
	}
	want := []Page{
		{EntryPath: "OEBPS/images/p1.png", MediaType: "image/png"},
		{EntryPath: "OEBPS/images/p2.jxl", MediaType: "image/jxl"},
		{EntryPath: "OEBPS/images/p3.png", MediaType: "image/png"},
	}
	for i, w := range want {
		if b.Pages[i] != w {
			t.Errorf("page[%d] = %+v, want %+v", i, b.Pages[i], w)
		}
	}
	got1, err := extractEPUBPage(r, r.Size(), b.Pages[1].EntryPath)
	if err != nil || !bytes.Equal(got1, testJXLBytes) {
		t.Errorf("ExtractEPUBPage(1) err=%v len=%d", err, len(got1))
	}
}

func TestParseEPUBImageOnlyAndReflowable(t *testing.T) {
	// 画像だけの EPUB (rendition:layout 指定なし) は PSE 対象になる。
	imgOnlyOPF := `<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
 <metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Images</dc:title></metadata>
 <manifest>
  <item id="p1" href="p1.xhtml" media-type="application/xhtml+xml"/>
  <item id="i1" href="i1.png" media-type="image/png"/>
 </manifest>
 <spine><itemref idref="p1"/></spine>
</package>`
	r1 := buildEPUB(t, map[string][]byte{
		"META-INF/container.xml": []byte(containerXML),
		"OEBPS/content.opf":      []byte(imgOnlyOPF),
		"OEBPS/p1.xhtml":         []byte(`<html><head><title>Page 1</title></head><body><div><img src="i1.png"/></div></body></html>`),
		"OEBPS/i1.png":           pngBytes(t, 4, 4),
	})
	b1, err := ParseEPUB(r1, r1.Size(), "img.epub")
	if err != nil {
		t.Fatal(err)
	}
	if b1.PageCount != 1 {
		t.Errorf("image-only PageCount = %d, want 1", b1.PageCount)
	}

	// リフローの文章 EPUB は表紙や挿絵があっても PSE 対象外。
	reflowOPF := `<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
 <metadata xmlns:dc="http://purl.org/dc/elements/1.1/"><dc:title>Novel</dc:title></metadata>
 <manifest>
  <item id="cov" href="cov.xhtml" media-type="application/xhtml+xml"/>
  <item id="ch1" href="ch1.xhtml" media-type="application/xhtml+xml"/>
  <item id="i1" href="i1.png" media-type="image/png"/>
 </manifest>
 <spine><itemref idref="cov"/><itemref idref="ch1"/></spine>
</package>`
	r2 := buildEPUB(t, map[string][]byte{
		"META-INF/container.xml": []byte(containerXML),
		"OEBPS/content.opf":      []byte(reflowOPF),
		"OEBPS/cov.xhtml":        []byte(`<html><body><img src="i1.png"/></body></html>`),
		"OEBPS/ch1.xhtml":        []byte(`<html><body><p>吾輩は猫である。</p><img src="i1.png"/></body></html>`),
		"OEBPS/i1.png":           pngBytes(t, 4, 4),
	})
	b2, err := ParseEPUB(r2, r2.Size(), "novel.epub")
	if err != nil {
		t.Fatal(err)
	}
	if b2.PageCount != 0 || len(b2.Pages) != 0 {
		t.Errorf("reflowable PageCount = %d, want 0", b2.PageCount)
	}
}

func TestDetectAndConvertPage(t *testing.T) {
	if got := DetectImageMIME(testJXLBytes, ""); got != "image/jxl" {
		t.Errorf("DetectImageMIME(jxl) = %q", got)
	}
	if got := DetectImageMIME(pngBytes(t, 4, 4), ""); got != "image/png" {
		t.Errorf("DetectImageMIME(png) = %q", got)
	}
	if !IsUniversalImageMIME("image/jpeg") || !IsUniversalImageMIME("image/png") || !IsUniversalImageMIME("image/gif") {
		t.Error("universal MIME check failed")
	}
	if IsUniversalImageMIME("image/jxl") || IsUniversalImageMIME("image/webp") {
		t.Error("non-universal MIME marked universal")
	}

	jpg, err := ConvertPageToJPEG(context.Background(), pngBytes(t, 6, 8), "image/png")
	if err != nil {
		t.Fatalf("ConvertPageToJPEG(png): %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(jpg)); err != nil {
		t.Errorf("converted PNG is not valid JPEG: %v", err)
	}

	if _, err := exec.LookPath("djxl"); err != nil {
		t.Skip("libjxl-tools (djxl) not installed")
	}
	jxlJPG, err := ConvertPageToJPEG(context.Background(), testJXLBytes, "image/jxl")
	if err != nil {
		t.Fatalf("ConvertPageToJPEG(jxl): %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(jxlJPG)); err != nil {
		t.Errorf("converted JXL is not valid JPEG: %v", err)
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

func TestParseEPUBNoAutCreator(t *testing.T) {
	opf := `<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="2.0">
 <metadata xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:opf="http://www.idpf.org/2007/opf">
  <dc:title>T</dc:title>
  <dc:creator opf:role="ill" opf:file-as="イチ">一郎</dc:creator>
  <dc:creator opf:role="trl">二郎</dc:creator>
 </metadata>
 <manifest></manifest>
</package>`
	r := buildEPUB(t, map[string][]byte{
		"META-INF/container.xml": []byte(containerXML),
		"OEBPS/content.opf":      []byte(opf),
	})
	b, err := ParseEPUB(r, r.Size(), "x.epub")
	if err != nil {
		t.Fatal(err)
	}
	// aut がなければ先頭の creator を著者とし、残りは Contributors に入る。
	if len(b.Authors) != 1 || b.Authors[0].Name != "一郎" || b.Authors[0].SortName != "イチ" {
		t.Errorf("Authors = %+v", b.Authors)
	}
	if len(b.Contributors) != 1 || b.Contributors[0].Name != "二郎" {
		t.Errorf("Contributors = %+v", b.Contributors)
	}
}

func injectPNGChunk(t *testing.T, src []byte, ctype string, data []byte, crc uint32) []byte {
	t.Helper()
	if len(ctype) != 4 {
		t.Fatalf("invalid chunk type %q", ctype)
	}
	// IHDR (8 + 12 + 13 = 33 bytes) の直後に挿入する。
	ihdrEnd := 8 + 12 + int(binary.BigEndian.Uint32(src[8:12]))
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(data)))
	chunk.WriteString(ctype)
	chunk.Write(data)
	_ = binary.Write(&chunk, binary.BigEndian, crc)

	out := make([]byte, 0, len(src)+chunk.Len())
	out = append(out, src[:ihdrEnd]...)
	out = append(out, chunk.Bytes()...)
	out = append(out, src[ihdrEnd:]...)
	return out
}

func TestImagesPNGBadAncillaryCRC(t *testing.T) {
	ctx := context.Background()
	base := pngBytes(t, 300, 2000)

	// 補助チャンク (tEXt / iTXt) に不正な CRC を埋め込む。
	withBadAncillary := injectPNGChunk(t, base, "tEXt", []byte("Comment\x00bad"), 0xdeadbeef)
	withBadAncillary = injectPNGChunk(t, withBadAncillary, "iTXt", []byte("XML:com.adobe.xmp\x00\x00\x00\x00\x00<x/>"), 0x12345678)

	// 標準の image.Decode だけでは失敗する前提を確認。
	if _, _, err := image.Decode(bytes.NewReader(withBadAncillary)); err == nil {
		t.Fatal("expected image.Decode to fail on bad ancillary CRC")
	}

	cover, thumb, err := Images(ctx, withBadAncillary)
	if err != nil {
		t.Fatalf("Images failed on bad ancillary CRC: %v", err)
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

	jpg, err := ConvertPageToJPEG(ctx, withBadAncillary, "image/png")
	if err != nil {
		t.Fatalf("ConvertPageToJPEG failed on bad ancillary CRC: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(jpg)); err != nil {
		t.Fatalf("converted JPEG invalid: %v", err)
	}

	// 必須チャンク (IDAT) の CRC が壊れている場合は引き続きエラーになること。
	badCritical := append([]byte(nil), base...)
	idatPos := bytes.Index(badCritical, []byte("IDAT"))
	if idatPos < 4 {
		t.Fatal("IDAT chunk not found")
	}
	idatLen := int(binary.BigEndian.Uint32(badCritical[idatPos-4 : idatPos]))
	badCritical[idatPos+4+idatLen] ^= 0xff
	if _, _, err := Images(ctx, badCritical); err == nil {
		t.Error("expected error on bad IDAT CRC")
	}

	// 途中で切れた PNG でもパニックせずエラーになること。
	if _, _, err := Images(ctx, withBadAncillary[:40]); err == nil {
		t.Error("expected error on truncated PNG")
	}
}

// minimalCMYKJPEGWithoutAPP14 は Adobe APP14 マーカーを欠く 8x8 の 4 コンポーネント (CMYK) ベースライン JPEG を返す。
func minimalCMYKJPEGWithoutAPP14() []byte {
	return []byte{
		// SOI
		0xff, 0xd8,
		// DQT (id=0, all 1s)
		0xff, 0xdb, 0x00, 0x43, 0x00,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
		// SOF0 (8x8, 4 components: 'C','M','Y','K', 1x1 sampling, quant table 0)
		0xff, 0xc0, 0x00, 0x14, 0x08, 0x00, 0x08, 0x00, 0x08, 0x04,
		0x43, 0x11, 0x00, 0x4d, 0x11, 0x00, 0x59, 0x11, 0x00, 0x4b, 0x11, 0x00,
		// DHT (DC table 0: 1-bit code 0 -> symbol 0)
		0xff, 0xc4, 0x00, 0x14, 0x00,
		0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		// DHT (AC table 0: 1-bit code 0 -> symbol 0 EOB)
		0xff, 0xc4, 0x00, 0x14, 0x10,
		0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
		// SOS (4 components) + 1 MCU (8 zero bits) + EOI
		0xff, 0xda, 0x00, 0x0e, 0x04,
		0x43, 0x00, 0x4d, 0x00, 0x59, 0x00, 0x4b, 0x00,
		0x00, 0x3f, 0x00, 0x00, 0xff, 0xd9,
	}
}

func TestImagesJPEGCMYKWithoutAPP14(t *testing.T) {
	ctx := context.Background()
	raw := minimalCMYKJPEGWithoutAPP14()

	// 標準の image.Decode だけでは失敗する前提を確認。
	if _, _, err := image.Decode(bytes.NewReader(raw)); err == nil {
		t.Fatal("expected image.Decode to fail on 4-component JPEG without APP14")
	}

	cover, thumb, err := Images(ctx, raw)
	if err != nil {
		t.Fatalf("Images failed on 4-component JPEG without APP14: %v", err)
	}
	for _, data := range [][]byte{cover, thumb} {
		img, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("decoded output invalid JPEG: %v", err)
		}
		if img.Bounds().Dx() != 8 || img.Bounds().Dy() != 8 {
			t.Errorf("bounds = %v, want 8x8", img.Bounds())
		}
	}

	out, ct, err := CompressPage(ctx, raw, "image/jpeg", PageEncoding{MaxLongSide: 100, Quality: 80, Format: "image/jpeg"})
	if err != nil || ct != "image/jpeg" {
		t.Fatalf("CompressPage: ct=%q err=%v", ct, err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(out)); err != nil {
		t.Fatalf("compressed JPEG invalid: %v", err)
	}

	jpg, err := ConvertPageToJPEG(ctx, raw, "image/jpeg")
	if err != nil {
		t.Fatalf("ConvertPageToJPEG: %v", err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(jpg)); err != nil {
		t.Fatalf("converted JPEG invalid: %v", err)
	}

	// 途中で切れた JPEG でもパニックせずエラーになること。
	if _, _, err := Images(ctx, raw[:20]); err == nil {
		t.Error("expected error on truncated JPEG")
	}
}

func TestEPUBEntryTooLargeAndRenderErrorPage(t *testing.T) {
	orig := MaxEPUBEntrySize
	MaxEPUBEntrySize = 1024
	t.Cleanup(func() { MaxEPUBEntrySize = orig })

	bigImg := bytes.Repeat([]byte("A"), 2048)
	r := buildEPUB(t, map[string][]byte{
		"OEBPS/images/big.jpg": bigImg,
	})
	_, err := extractEPUBPage(r, r.Size(), "OEBPS/images/big.jpg")
	if !errors.Is(err, ErrEntryTooLarge) {
		t.Fatalf("ExtractEPUBPage err = %v, want ErrEntryTooLarge", err)
	}
	var tooLarge *EntryTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Size != 2048 || tooLarge.Limit != 1024 {
		t.Fatalf("EntryTooLargeError = %+v, want Size=2048 Limit=1024", tooLarge)
	}

	jpg, err := RenderErrorPage("FILE TOO LARGE", "Page 1 cannot be displayed.", "Size: 135.0 MiB", "Limit: 128 MiB")
	if err != nil {
		t.Fatalf("RenderErrorPage: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(jpg))
	if err != nil {
		t.Fatalf("RenderErrorPage invalid JPEG: %v", err)
	}
	if img.Bounds().Dx() <= 0 || img.Bounds().Dy() <= 0 {
		t.Fatalf("unexpected bounds: %v", img.Bounds())
	}
}

func TestCompressPage(t *testing.T) {
	ctx := context.Background()
	enc := PageEncoding{MaxLongSide: 100, Quality: 70, Format: "image/jpeg"}

	// 横長の画像は幅が長辺として縮小される。
	out, ct, err := CompressPage(ctx, pngBytes(t, 300, 150), "", enc)
	if err != nil || ct != "image/jpeg" {
		t.Fatalf("CompressPage: ct=%q err=%v", ct, err)
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(out))
	if err != nil || cfg.Width != 100 || cfg.Height != 50 {
		t.Errorf("landscape: %dx%d err=%v, want 100x50", cfg.Width, cfg.Height, err)
	}

	// 長辺上限より小さい画像は拡大しない。
	out, _, err = CompressPage(ctx, pngBytes(t, 40, 60), "", enc)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(out)); err != nil || cfg.Width != 40 || cfg.Height != 60 {
		t.Errorf("small: %dx%d err=%v, want 40x60", cfg.Width, cfg.Height, err)
	}

	// WebP 出力 (cwebp が必要)。
	if _, err := exec.LookPath("cwebp"); err != nil {
		t.Skip("cwebp not installed")
	}
	out, ct, err = CompressPage(ctx, pngBytes(t, 150, 300), "", PageEncoding{MaxLongSide: 100, Quality: 65, Format: "image/webp"})
	if err != nil || ct != "image/webp" || DetectImageMIME(out, "") != "image/webp" {
		t.Fatalf("webp: ct=%q err=%v", ct, err)
	}
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(out)); err != nil || cfg.Width != 50 || cfg.Height != 100 {
		t.Errorf("webp: %dx%d err=%v, want 50x100", cfg.Width, cfg.Height, err)
	}
}

func TestFitLongSide(t *testing.T) {
	for _, tc := range []struct{ w, h, max, ww, wh int }{
		{3000, 2000, 1600, 1600, 1066},
		{2000, 3000, 1600, 1066, 1600},
		{800, 600, 1600, 800, 600},
		{800, 600, 0, 800, 600},
	} {
		if w, h := fitLongSide(tc.w, tc.h, tc.max); w != tc.ww || h != tc.wh {
			t.Errorf("fitLongSide(%d,%d,%d) = %d,%d want %d,%d", tc.w, tc.h, tc.max, w, h, tc.ww, tc.wh)
		}
	}
}

// extractEPUBPage は 1 エントリだけを読み出す。
func extractEPUBPage(r io.ReaderAt, size int64, entryPath string) ([]byte, error) {
	entries, err := OpenEPUBEntries(r, size)
	if err != nil {
		return nil, err
	}
	return entries.Read(entryPath)
}
