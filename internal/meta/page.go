package meta

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/image/draw"
)

const imageToolTimeout = 30 * time.Second

// DetectImageMIME は先頭バイトから画像の MIME type を推定する。判別できない場合は fallback を使う。
func DetectImageMIME(data []byte, fallback string) string {
	switch {
	case isJXL(data):
		return "image/jxl"
	case len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "image/webp"
	case len(data) >= 12 && string(data[4:8]) == "ftyp" && (string(data[8:12]) == "avif" || string(data[8:12]) == "avis"):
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

func isJXL(data []byte) bool {
	if len(data) >= 2 && data[0] == 0xff && data[1] == 0x0a {
		return true
	}
	if len(data) >= 12 && bytes.Equal(data[:12], []byte{0x00, 0x00, 0x00, 0x0c, 'J', 'X', 'L', ' ', 0x0d, 0x0a, 0x87, 0x0a}) {
		return true
	}
	return false
}

// IsUniversalImageMIME は OPDS PSE クライアントが広くそのまま表示できる形式かを返す。
func IsUniversalImageMIME(mime string) bool {
	switch mime {
	case "image/jpeg", "image/png", "image/gif":
		return true
	}
	return false
}

// ConvertPageToJPEG はページ画像 (JPEG XL / WebP 等) を JPEG に変換する。
func ConvertPageToJPEG(ctx context.Context, data []byte, mediaType string) ([]byte, error) {
	mime := DetectImageMIME(data, mediaType)
	if mime == "image/jxl" {
		return convertJXLToJPEG(ctx, data)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("decode %s config: %w", mime, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return nil, errors.New("image dimensions out of range")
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
	inPath := filepath.Join(dir, "in.jxl")
	outPath := filepath.Join(dir, "out.jpg")
	if err := os.WriteFile(inPath, data, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "djxl", inPath, outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("djxl: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.ReadFile(outPath)
}
