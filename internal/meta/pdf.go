package meta

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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
	book := &Book{Metadata: pdfMetadata(info)}
	book.Normalize(filename)
	if cover, err := renderFirstPage(ctx, localPath); err == nil {
		book.Cover = cover
	}
	return book, nil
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
	return m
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

func renderFirstPage(ctx context.Context, p string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, pdfToolTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "opds-cover-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	prefix := filepath.Join(dir, "cover")
	cmd := exec.CommandContext(ctx, "pdftoppm", "-f", "1", "-l", "1", "-singlefile",
		"-scale-to", "1200", "-jpeg", "-jpegopt", "quality=85", "--", p, prefix)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("pdftoppm: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.ReadFile(prefix + ".jpg")
}
