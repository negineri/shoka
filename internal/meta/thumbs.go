package meta

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"

	"golang.org/x/image/draw"
)

// Image sizes.
const (
	CoverMaxHeight = 1600
	ThumbMaxHeight = 400
)

// defaultJPEGQuality は圧縮プリセットを指定しないときの JPEG 品質。
const defaultJPEGQuality = 85

// Images は表紙画像から配信用の表紙とサムネイル (いずれも JPEG) を生成する。
func Images(ctx context.Context, src []byte) (cover, thumb []byte, err error) {
	img, err := decodeImage(ctx, src, DetectImageMIME(src, ""))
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
	return encodeJPEG(scaleOnWhite(img, w, h), defaultJPEGQuality)
}

// fitLongSide は長辺が maxLong 以下になる寸法を返す (拡大はしない)。maxLong <= 0 なら元の寸法。
func fitLongSide(w, h, maxLong int) (int, int) {
	if maxLong <= 0 || (w <= maxLong && h <= maxLong) {
		return w, h
	}
	if w >= h {
		return maxLong, max(1, h*maxLong/w)
	}
	return max(1, w*maxLong/h), maxLong
}

// scaleOnWhite は img を w x h に縮小し、白背景に合成した RGBA を返す (透過 PNG 等は白背景になる)。
func scaleOnWhite(img image.Image, w, h int) *image.RGBA {
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Over)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	}
	return dst
}

func encodeJPEG(img image.Image, quality int) ([]byte, error) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
