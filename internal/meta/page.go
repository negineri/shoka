package meta

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
)

// DetectImageMIME は先頭バイトから画像の MIME type を推定する。判別できない場合は fallback を使う。
func DetectImageMIME(data []byte, fallback string) string {
	switch {
	case isJXL(data):
		return "image/jxl"
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	case isAVIF(data):
		return "image/avif"
	case len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return "image/jpeg"
	case len(data) >= 8 && string(data[0:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png"
	case len(data) >= 6 && (string(data[0:6]) == "GIF87a" || string(data[0:6]) == "GIF89a"):
		return "image/gif"
	}
	if fallback != "" {
		return fallback
	}
	if len(data) > 0 {
		return http.DetectContentType(data)
	}
	return "application/octet-stream"
}

// IsUniversalImageMIME は OPDS PSE クライアントが広くそのまま表示できる形式かを返す。
func IsUniversalImageMIME(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/gif":
		return true
	}
	return false
}

// ConvertPageToJPEG はページ画像 (JPEG XL / AVIF / WebP 等) を JPEG に変換する。
func ConvertPageToJPEG(ctx context.Context, data []byte, mediaType string) ([]byte, error) {
	mime := DetectImageMIME(data, mediaType)
	switch mime {
	case "image/jxl":
		return convertJXLToJPEG(ctx, data)
	case "image/avif":
		var err error
		if data, err = decodeAVIF(ctx, data); err != nil {
			return nil, err
		}
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode %s config: %w", mime, err)
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", mime, err)
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func convertJXLToJPEG(ctx context.Context, data []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, imageToolTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "shoka-jxl-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	inPath, err := writeTempFile(dir, "in-*.jxl", data)
	if err != nil {
		return nil, err
	}
	w, h, err := jxlDimensions(ctx, inPath)
	if err != nil {
		return nil, err
	}
	if err := checkDimensions(w, h); err != nil {
		return nil, err
	}
	outPath := filepath.Join(dir, "out.jpg")
	cmd := exec.CommandContext(ctx, "djxl", "--quiet", "--num_threads=1", inPath, outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("djxl: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.ReadFile(outPath)
}
