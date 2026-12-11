package meta

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	_ "image/gif" // register decoder
	"image/jpeg"
	_ "image/png" // register decoder
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // register decoder
)

// 画像サイズの上限 (展開爆弾対策)。
const maxPixels = 100_000_000

// 外部画像デコーダの実行タイムアウト。
const imageToolTimeout = 60 * time.Second

// Image sizes.
const (
	CoverMaxHeight = 1600
	ThumbMaxHeight = 400
)

var (
	jxlContainerSig = []byte{0x00, 0x00, 0x00, 0x0C, 'J', 'X', 'L', ' ', 0x0D, 0x0A, 0x87, 0x0A}
	jxlDimsRe       = regexp.MustCompile(`JPEG XL image,\s*(\d+)x(\d+)`)
)

// Images は表紙画像から配信用の表紙とサムネイル (いずれも JPEG) を生成する。
// 標準デコーダで扱えない JPEG XL / AVIF は外部ツール (djxl / avifdec) で PNG に変換してから縮小する。
func Images(ctx context.Context, src []byte) (cover, thumb []byte, err error) {
	switch {
	case isJXL(src):
		src, err = decodeJXL(ctx, src)
		if err != nil {
			return nil, nil, err
		}
	case isAVIF(src):
		src, err = decodeAVIF(ctx, src)
		if err != nil {
			return nil, nil, err
		}
	}
	img, err := decodeRasterImage(src)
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

var (
	pngSig = []byte("\x89PNG\r\n\x1a\n")
	// Adobe APP14 セグメント (transform=0: CMYK)。
	// APP14 を欠く 4 コンポーネント JPEG を Go の image/jpeg で CMYK としてデコードするために補完する。
	adobeAPP14CMYK = []byte{
		0xFF, 0xEE, 0x00, 0x0E,
		'A', 'd', 'o', 'b', 'e',
		0x00, 0x64, // version 100
		0x00, 0x00, // flags0
		0x00, 0x00, // flags1
		0x00, // color transform: 0 (CMYK)
	}
)

func isPNG(src []byte) bool {
	return bytes.HasPrefix(src, pngSig)
}

func isJPEG(src []byte) bool {
	return len(src) >= 3 && src[0] == 0xff && src[1] == 0xd8 && src[2] == 0xff
}

// decodeRasterImage は寸法上限を検証しつつラスター画像をデコードする。
// Go の image/png は補助チャンク (tEXt / iTXt 等) の CRC 不一致でも失敗するため、
// PNG で失敗した場合は CRC 不正な補助チャンクのみを除外して再試行する。
// また、Go の image/jpeg は Adobe APP14 マーカーを欠く 4 コンポーネント JPEG で失敗するため、
// libjpeg と同様に CMYK として扱う APP14 マーカーを補完して再試行する。
func decodeRasterImage(src []byte) (image.Image, error) {
	img, err := decodeCheckedImage(src)
	if err == nil {
		return img, nil
	}
	if isPNG(src) {
		if cleaned, ok := stripBadPNGAncillaryChunks(src); ok {
			return decodeCheckedImage(cleaned)
		}
		return nil, err
	}
	if isJPEG(src) && isMissingAdobeAPP14Error(err) {
		patched := injectAdobeAPP14CMYK(src)
		return decodeCheckedImage(patched)
	}
	return nil, err
}

func isMissingAdobeAPP14Error(err error) bool {
	var unsupported jpeg.UnsupportedError
	return errors.As(err, &unsupported) && strings.Contains(string(unsupported), "Adobe APP14")
}

func injectAdobeAPP14CMYK(src []byte) []byte {
	out := make([]byte, 0, len(src)+len(adobeAPP14CMYK))
	out = append(out, src[:2]...)
	out = append(out, adobeAPP14CMYK...)
	out = append(out, src[2:]...)
	return out
}

func decodeCheckedImage(src []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	if err := checkDimensions(cfg.Width, cfg.Height); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(src))
	if err != nil {
		return nil, err
	}
	return img, nil
}

// stripBadPNGAncillaryChunks は PNG バイト列から CRC が不正な補助チャンクを除外する。
// 1 つも除外しなかった場合や構造が壊れている場合は ok=false を返す。
func stripBadPNGAncillaryChunks(src []byte) ([]byte, bool) {
	if !isPNG(src) {
		return nil, false
	}
	var out bytes.Buffer
	out.Grow(len(src))
	out.Write(src[:len(pngSig)])

	stripped := false
	pos := len(pngSig)
	for pos+12 <= len(src) {
		rawLen := binary.BigEndian.Uint32(src[pos : pos+4])
		if rawLen > math.MaxInt32 {
			return nil, false
		}
		length := int(rawLen)
		if length > len(src)-pos-12 {
			return nil, false
		}
		dataEnd := pos + 8 + length
		chunkEnd := dataEnd + 4
		ctype := src[pos+4 : pos+8]
		cdata := src[pos+8 : dataEnd]
		stored := binary.BigEndian.Uint32(src[dataEnd:chunkEnd])

		isAncillary := (ctype[0] & 0x20) != 0
		if isAncillary && pngChunkCRC(ctype, cdata) != stored {
			stripped = true
		} else {
			out.Write(src[pos:chunkEnd])
		}
		pos = chunkEnd
		if string(ctype) == "IEND" {
			break
		}
	}
	if !stripped {
		return nil, false
	}
	return out.Bytes(), true
}

func pngChunkCRC(ctype, cdata []byte) uint32 {
	h := crc32.NewIEEE()
	h.Write(ctype)
	h.Write(cdata)
	return h.Sum32()
}

func checkDimensions(w, h int) error {
	if w <= 0 || h <= 0 || int64(w) > maxPixels/int64(h) {
		return errors.New("image dimensions out of range")
	}
	return nil
}

func isJXL(src []byte) bool {
	if len(src) >= 2 && src[0] == 0xFF && src[1] == 0x0A {
		return true
	}
	return bytes.HasPrefix(src, jxlContainerSig)
}

func isAVIF(src []byte) bool {
	if len(src) < 12 || string(src[4:8]) != "ftyp" {
		return false
	}
	isBrand := func(b []byte) bool {
		return string(b) == "avif" || string(b) == "avis"
	}
	if isBrand(src[8:12]) {
		return true
	}
	rawSize := binary.BigEndian.Uint32(src[0:4])
	for off := 16; off+4 <= len(src) && (rawSize == 0 || uint64(off+4) <= uint64(rawSize)); off += 4 {
		if isBrand(src[off : off+4]) {
			return true
		}
	}
	return false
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

func decodeJXL(ctx context.Context, src []byte) ([]byte, error) {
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
	outPath := filepath.Join(dir, "out.png")

	// 展開爆弾対策として、デコード前に jxlinfo で寸法を検証する。
	w, h, err := jxlDimensions(ctx, inPath)
	if err != nil {
		return nil, err
	}
	if err := checkDimensions(w, h); err != nil {
		return nil, err
	}

	cmd := exec.CommandContext(ctx, "djxl", "--quiet", "--num_threads=1", inPath, outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("djxl: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.ReadFile(outPath)
}

func jxlDimensions(ctx context.Context, p string) (w, h int, err error) {
	cmd := exec.CommandContext(ctx, "jxlinfo", p)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, fmt.Errorf("jxlinfo: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return parseJXLInfoDimensions(string(out))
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

func decodeAVIF(ctx context.Context, src []byte) ([]byte, error) {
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

	cmd := exec.CommandContext(ctx, "avifdec", "--jobs", "1", "--size-limit", strconv.Itoa(maxPixels), inPath, outPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("avifdec: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return os.ReadFile(outPath)
}

func encodeScaled(img image.Image, maxH int) ([]byte, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if h > maxH {
		w = max(1, w*maxH/h)
		h = maxH
	}
	return encodeJPEG(scaleOnWhite(img, w, h), 85)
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
