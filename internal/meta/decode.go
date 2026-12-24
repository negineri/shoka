package meta

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	_ "image/gif" // register decoder
	"image/jpeg"
	_ "image/png" // register decoder
	"math"
	"strings"

	_ "golang.org/x/image/webp" // register decoder
)

// 画像サイズの上限 (展開爆弾対策)。
const maxPixels = 100_000_000

// Adobe APP14 セグメント (transform=0: CMYK)。
// APP14 を欠く 4 コンポーネント JPEG を Go の image/jpeg で CMYK としてデコードするために補完する。
var adobeAPP14CMYK = []byte{
	0xFF, 0xEE, 0x00, 0x0E,
	'A', 'd', 'o', 'b', 'e',
	0x00, 0x64, // version 100
	0x00, 0x00, // flags0
	0x00, 0x00, // flags1
	0x00, // color transform: 0 (CMYK)
}

// decodeImage は配信対象の画像をデコードする。mime は DetectImageMIME の結果を渡す。
// 標準デコーダで扱えない JPEG XL / AVIF は外部ツール (djxl / avifdec) で PNG に変換してから読む。
func decodeImage(ctx context.Context, data []byte, mime string) (image.Image, error) {
	var err error
	switch mime {
	case MIMEJXL:
		data, err = runDJXL(ctx, data, "out.png")
	case MIMEAVIF:
		data, err = runAVIFDec(ctx, data)
	}
	if err != nil {
		return nil, err
	}
	img, err := decodeRasterImage(data)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", mime, err)
	}
	return img, nil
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
