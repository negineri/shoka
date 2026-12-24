package meta

import (
	"image"
	"image/color"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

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

	return encodeJPEG(out, defaultJPEGQuality)
}
