package meta

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// imageToolTimeout は外部の画像変換コマンドのタイムアウト。
	imageToolTimeout = 60 * time.Second
	// pdfToolTimeout は poppler-utils のタイムアウト。
	pdfToolTimeout = 60 * time.Second
)

var jxlDimsRe = regexp.MustCompile(`JPEG XL image,\s*(\d+)x(\d+)`)

// runTool は外部コマンドを実行して標準出力を返す。失敗時は標準エラー出力をエラーに含める。
func runTool(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// runDJXL は JPEG XL を djxl で変換する。出力形式は outName の拡張子で決まる。
func runDJXL(ctx context.Context, src []byte, outName string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, imageToolTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "shoka-jxl-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	inPath, err := writeTempFile(dir, "in-*.jxl", src)
	if err != nil {
		return nil, err
	}
	// 展開爆弾対策として、デコード前に jxlinfo で寸法を検証する。
	info, err := runTool(ctx, "jxlinfo", inPath)
	if err != nil {
		return nil, err
	}
	w, h, err := parseJXLInfoDimensions(string(info))
	if err != nil {
		return nil, err
	}
	if err := checkDimensions(w, h); err != nil {
		return nil, err
	}
	outPath := filepath.Join(dir, outName)
	if _, err := runTool(ctx, "djxl", "--quiet", "--num_threads=1", inPath, outPath); err != nil {
		return nil, err
	}
	return os.ReadFile(outPath)
}

func parseJXLInfoDimensions(out string) (w, h int, err error) {
	m := jxlDimsRe.FindStringSubmatch(out)
	if m == nil {
		return 0, 0, errors.New("jxlinfo: dimensions not found")
	}
	w, err = strconv.Atoi(m[1])
	if err != nil {
		return 0, 0, fmt.Errorf("jxlinfo width: %w", err)
	}
	h, err = strconv.Atoi(m[2])
	if err != nil {
		return 0, 0, fmt.Errorf("jxlinfo height: %w", err)
	}
	return w, h, nil
}

// runAVIFDec は AVIF を avifdec で PNG に変換する。
func runAVIFDec(ctx context.Context, src []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, imageToolTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "shoka-avif-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	inPath, err := writeTempFile(dir, "in-*.avif", src)
	if err != nil {
		return nil, err
	}
	outPath := filepath.Join(dir, "out.png")
	if _, err := runTool(ctx, "avifdec", "--jobs", "1", "--size-limit", strconv.Itoa(maxPixels), inPath, outPath); err != nil {
		return nil, err
	}
	return os.ReadFile(outPath)
}

// runCWebP は PNG / JPEG ファイルを cwebp で WebP に変換して返す。
func runCWebP(ctx context.Context, inPath string, quality int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, imageToolTimeout)
	defer cancel()
	outPath := inPath + ".webp"
	if _, err := runTool(ctx, "cwebp", "-quiet", "-mt", "-m", "4", "-metadata", "none",
		"-q", strconv.Itoa(quality), inPath, "-o", outPath); err != nil {
		return nil, err
	}
	return os.ReadFile(outPath)
}

// runPDFInfo は pdfinfo の出力を返す。
func runPDFInfo(ctx context.Context, p string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, pdfToolTimeout)
	defer cancel()
	out, err := runTool(ctx, "pdfinfo", "-enc", "UTF-8", "--", p)
	return string(out), err
}

// runPDFToPPM は PDF の page ページ目 (1 始まり) を長辺 scaleTo px で描画し、prefix + 拡張子 に書き出す。
func runPDFToPPM(ctx context.Context, p string, page, scaleTo int, prefix string, format ...string) error {
	ctx, cancel := context.WithTimeout(ctx, pdfToolTimeout)
	defer cancel()
	ps := strconv.Itoa(page)
	args := []string{"-f", ps, "-l", ps, "-singlefile", "-scale-to", strconv.Itoa(scaleTo)}
	args = append(args, format...)
	args = append(args, "--", p, prefix)
	_, err := runTool(ctx, "pdftoppm", args...)
	return err
}

func writeTempFile(dir, pattern string, data []byte) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return f.Name(), nil
}
