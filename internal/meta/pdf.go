package meta

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// PDF のページを描画するときの長辺 (px)。
const (
	pdfCoverLongSide = 1200
	pdfPageLongSide  = 2048
)

// ParsePDF はローカルの PDF ファイルを poppler-utils (pdfinfo / pdftoppm) で解析する。
// 表紙生成に失敗してもメタデータは返す。
func ParsePDF(ctx context.Context, localPath, filename string) (*Book, error) {
	info, err := runPDFInfo(ctx, localPath)
	if err != nil {
		return nil, err
	}
	meta, pages := parsePDFInfo(info)
	book := &Book{Metadata: meta, PageCount: pages}
	book.Normalize(filename)
	if cover, err := renderPDFPageScaled(ctx, localPath, 1, pdfCoverLongSide, defaultJPEGQuality); err == nil {
		book.Cover = cover
	}
	return book, nil
}

// RenderPDFPage はローカルの PDF ファイルの指定ページ (1 始まり) を画像として描画する。
// enc が無効 (ゼロ値) なら長辺 2048px の JPEG (品質 85)。戻り値は画像データと Content-Type。
func RenderPDFPage(ctx context.Context, localPath string, page int, enc PageEncoding) ([]byte, string, error) {
	if page < 1 {
		return nil, "", fmt.Errorf("invalid page number: %d", page)
	}
	if !enc.Enabled() {
		out, err := renderPDFPageScaled(ctx, localPath, page, pdfPageLongSide, defaultJPEGQuality)
		return out, MIMEJPEG, err
	}
	if enc.ContentType() == MIMEWebP {
		out, err := renderPDFPageWebP(ctx, localPath, page, enc)
		return out, MIMEWebP, err
	}
	out, err := renderPDFPageScaled(ctx, localPath, page, enc.MaxLongSide, enc.Quality)
	return out, MIMEJPEG, err
}

// renderPDFPageWebP は pdftoppm で PNG に描画してから cwebp で WebP に変換する。
func renderPDFPageWebP(ctx context.Context, p string, page int, enc PageEncoding) ([]byte, error) {
	dir, err := os.MkdirTemp("", "shoka-pdf-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	prefix := filepath.Join(dir, "page")
	if err := runPDFToPPM(ctx, p, page, enc.MaxLongSide, prefix, "-png"); err != nil {
		return nil, err
	}
	return runCWebP(ctx, prefix+".png", enc.Quality)
}

// parsePDFInfo は pdfinfo の出力から書誌情報とページ数を取り出す。
func parsePDFInfo(out string) (Metadata, int) {
	fields := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if _, dup := fields[k]; !dup {
			fields[k] = strings.TrimSpace(v)
		}
	}
	m := Metadata{Title: fields["Title"]}
	for _, a := range splitAny(fields["Author"], ";、") {
		m.Authors = append(m.Authors, Author{Name: a})
	}
	m.Tags = splitAny(fields["Keywords"], ",;、")
	if s := fields["Subject"]; s != "" {
		m.Description = s
	}
	if d := fields["CreationDate"]; d != "" {
		if t, err := time.Parse("Mon Jan 2 15:04:05 2006 MST", d); err == nil {
			m.Published = t.Format("2006-01-02")
		}
	}
	pages := 0
	if p, err := strconv.Atoi(fields["Pages"]); err == nil && p > 0 {
		pages = p
	}
	return m, pages
}

func splitAny(s, seps string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(seps, r) }) {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

func renderPDFPageScaled(ctx context.Context, p string, page, scaleTo, quality int) ([]byte, error) {
	dir, err := os.MkdirTemp("", "shoka-pdf-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	prefix := filepath.Join(dir, "page")
	if err := runPDFToPPM(ctx, p, page, scaleTo, prefix, "-jpeg", "-jpegopt", "quality="+strconv.Itoa(quality)); err != nil {
		return nil, err
	}
	return os.ReadFile(prefix + ".jpg")
}
