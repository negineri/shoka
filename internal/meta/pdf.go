package meta

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// PDF の外部コマンド実行のタイムアウト。
const pdfToolTimeout = 60 * time.Second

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
	if cover, err := renderPDFPageScaled(ctx, localPath, 1, 1200); err == nil {
		book.Cover = cover
	}
	return book, nil
}

// RenderPDFPage はローカルの PDF ファイルの指定ページ (1 始まり) を JPEG として描画する。
func RenderPDFPage(ctx context.Context, localPath string, page int) ([]byte, error) {
	if page < 1 {
		return nil, fmt.Errorf("invalid page number: %d", page)
	}
	return renderPDFPageScaled(ctx, localPath, page, 2048)
}

func runPDFInfo(ctx context.Context, p string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, pdfToolTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "pdfinfo", "-enc", "UTF-8", "--", p)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pdfinfo: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// pdfMetadata は pdfinfo の出力を解析する。
func pdfMetadata(out string) Metadata {
	m, _ := parsePDFInfo(out)
	return m
}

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

func renderPDFPageScaled(ctx context.Context, p string, page, scaleTo int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, pdfToolTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "opds-page-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	prefix := filepath.Join(dir, "page")
	ps := strconv.Itoa(page)
	cmd := exec.CommandContext(ctx, "pdftoppm", "-f", ps, "-l", ps, "-singlefile",
		"-scale-to", strconv.Itoa(scaleTo), "-jpeg", "-jpegopt", "quality=85", "--", p, prefix)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("pdftoppm: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.ReadFile(prefix + ".jpg")
}
