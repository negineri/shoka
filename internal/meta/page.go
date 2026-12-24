package meta

import (
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
)

// ConvertPageToJPEG はページ画像 (JPEG XL / AVIF / WebP 等) を JPEG に変換する。
func ConvertPageToJPEG(ctx context.Context, data []byte, mediaType string) ([]byte, error) {
	mime := DetectImageMIME(data, mediaType)
	if mime == MIMEJXL {
		// djxl は JPEG を直接出力できる (JPEG から可逆変換された JXL なら元の JPEG に戻る)。
		return runDJXL(ctx, data, "out.jpg")
	}
	img, err := decodeImage(ctx, data, mime)
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	return encodeJPEG(scaleOnWhite(img, b.Dx(), b.Dy()), defaultJPEGQuality)
}

// PageEncoding はページ画像を縮小・再圧縮するときの設定。ゼロ値は「圧縮しない」を表す。
type PageEncoding struct {
	MaxLongSide int    // 長辺の上限 (px)。これより小さい画像は拡大しない
	Quality     int    // JPEG 品質 / cwebp の -q
	Format      string // 出力形式: MIMEJPEG または MIMEWebP
}

// Enabled は圧縮設定が有効かを返す。
func (e PageEncoding) Enabled() bool { return e.MaxLongSide > 0 && e.Quality > 0 }

// ContentType は出力形式の MIME type を返す (未指定なら image/jpeg)。
func (e PageEncoding) ContentType() string {
	if e.Format == MIMEWebP {
		return MIMEWebP
	}
	return MIMEJPEG
}

// CompressPage はページ画像をデコードし、enc に従って縮小・再圧縮する。
// 戻り値は出力データと Content-Type。
func CompressPage(ctx context.Context, data []byte, mediaType string, enc PageEncoding) ([]byte, string, error) {
	img, err := decodeImage(ctx, data, DetectImageMIME(data, mediaType))
	if err != nil {
		return nil, "", err
	}
	b := img.Bounds()
	w, h := fitLongSide(b.Dx(), b.Dy(), enc.MaxLongSide)
	scaled := scaleOnWhite(img, w, h)
	ct := enc.ContentType()
	if ct == MIMEWebP {
		out, err := encodeWebP(ctx, scaled, enc.Quality)
		return out, ct, err
	}
	out, err := encodeJPEG(scaled, enc.Quality)
	return out, ct, err
}

// encodeWebP は画像を PNG に書き出し、外部コマンド cwebp で WebP に変換する。
func encodeWebP(ctx context.Context, img image.Image, quality int) ([]byte, error) {
	dir, err := os.MkdirTemp("", "shoka-webp-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	inPath := filepath.Join(dir, "in.png")
	f, err := os.Create(inPath)
	if err != nil {
		return nil, err
	}
	pngEnc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := pngEnc.Encode(f, img); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return runCWebP(ctx, inPath, quality)
}
