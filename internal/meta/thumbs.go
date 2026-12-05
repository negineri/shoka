package meta

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/gif" // register decoder
	"image/jpeg"
	_ "image/png" // register decoder

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register decoder
)

// 画像サイズの上限 (展開爆弾対策)。
const maxPixels = 100_000_000

// Image sizes.
const (
	CoverMaxHeight = 1600
	ThumbMaxHeight = 400
)

// Images は表紙画像から配信用の表紙とサムネイル (いずれも JPEG) を生成する。
func Images(src []byte) (cover, thumb []byte, err error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return nil, nil, err
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxPixels {
		return nil, nil, errors.New("image dimensions out of range")
	}
	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, nil, err
	}
	if cover, err = encodeScaled(img, CoverMaxHeight); err != nil {
		return nil, nil, err
	}
	if thumb, err = encodeScaled(img, ThumbMaxHeight); err != nil {
		return nil, nil, err
	}
	return cover, thumb, nil
}

func encodeScaled(img image.Image, maxH int) ([]byte, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if h > maxH {
		w = max(1, w*maxH/h)
		h = maxH
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	// 透過 PNG 等は白背景に合成する。
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
