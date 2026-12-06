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
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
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
	img, err := decodeRasterImage(data)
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

// RenderErrorPage は OPDS PSE クライアント向けにエラー内容を表示する JPEG ページ画像を生成する。
// basicfont を用いるため title / lines には ASCII 文字列を渡す。
func RenderErrorPage(title string, lines ...string) ([]byte, error) {
	const (
		logicalW = 300
		logicalH = 420
		scale    = 3
	)
	canvas := image.NewRGBA(image.Rect(0, 0, logicalW, logicalH))
	bg := color.RGBA{R: 244, G: 245, B: 247, A: 255}
	cardBg := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	border := color.RGBA{R: 209, G: 213, B: 219, A: 255}
	accent := color.RGBA{R: 220, G: 38, B: 38, A: 255}
	titleCol := color.RGBA{R: 185, G: 28, B: 28, A: 255}
	textCol := color.RGBA{R: 55, G: 65, B: 81, A: 255}

	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)

	card := image.Rect(16, 100, logicalW-16, logicalH-100)
	draw.Draw(canvas, card, &image.Uniform{C: border}, image.Point{}, draw.Src)
	draw.Draw(canvas, card.Inset(1), &image.Uniform{C: cardBg}, image.Point{}, draw.Src)
	draw.Draw(canvas, image.Rect(card.Min.X, card.Min.Y, card.Max.X, card.Min.Y+4), &image.Uniform{C: accent}, image.Point{}, draw.Src)

	face := basicfont.Face7x13
	drawCentered := func(text string, y int, c color.Color, bold bool) {
		adv := font.MeasureString(face, text).Round()
		x := (logicalW - adv) / 2
		if x < card.Min.X+8 {
			x = card.Min.X + 8
		}
		d := &font.Drawer{
			Dst:  canvas,
			Src:  image.NewUniform(c),
			Face: face,
			Dot:  fixed.P(x, y),
		}
		d.DrawString(text)
		if bold {
			d.Dot = fixed.P(x+1, y)
			d.DrawString(text)
		}
	}

	const lineH = 18
	totalH := 28 + len(lines)*lineH
	startY := card.Min.Y + (card.Dy()-totalH)/2 + 13
	drawCentered(title, startY, titleCol, true)
	for i, line := range lines {
		drawCentered(line, startY+28+i*lineH, textCol, false)
	}

	out := image.NewRGBA(image.Rect(0, 0, logicalW*scale, logicalH*scale))
	draw.NearestNeighbor.Scale(out, out.Bounds(), canvas, canvas.Bounds(), draw.Src, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
