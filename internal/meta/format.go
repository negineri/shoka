package meta

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"path"
	"slices"
	"strings"
)

// 画像の MIME types.
const (
	MIMEJPEG = "image/jpeg"
	MIMEPNG  = "image/png"
	MIMEGIF  = "image/gif"
	MIMEWebP = "image/webp"
	MIMEJXL  = "image/jxl"
	MIMEAVIF = "image/avif"

	mimeSVG = "image/svg+xml"
)

// imageExts は画像形式ごとの拡張子。先頭が標準の拡張子。
var imageExts = map[string][]string{
	MIMEJPEG: {".jpg", ".jpeg"},
	MIMEPNG:  {".png"},
	MIMEGIF:  {".gif"},
	MIMEWebP: {".webp"},
	MIMEJXL:  {".jxl"},
	MIMEAVIF: {".avif"},
}

// ImageExt は画像形式 mime に合う拡張子を返す。current が既に合っていればそのまま (大文字小文字も維持して) 返す。
// 未知の形式でも current を返す。
func ImageExt(mime, current string) string {
	exts := imageExts[mime]
	if len(exts) == 0 || slices.Contains(exts, strings.ToLower(current)) {
		return current
	}
	return exts[0]
}

// imageMIMEByExt は拡張子から画像形式を返す。対象外なら空文字。
func imageMIMEByExt(name string) string {
	ext := strings.ToLower(path.Ext(name))
	for mime, exts := range imageExts {
		if slices.Contains(exts, ext) {
			return mime
		}
	}
	return ""
}

func isRasterImageMIME(mime string) bool {
	return strings.HasPrefix(mime, "image/") && mime != mimeSVG
}

// IsUniversalImageMIME は OPDS PSE クライアントが広くそのまま表示できる形式かを返す。
func IsUniversalImageMIME(mime string) bool {
	switch mime {
	case MIMEJPEG, MIMEPNG, MIMEGIF:
		return true
	}
	return false
}

// DetectImageMIME は先頭バイトから画像の MIME type を推定する。判別できない場合は fallback を使う。
func DetectImageMIME(data []byte, fallback string) string {
	switch {
	case isJXL(data):
		return MIMEJXL
	case isWebP(data):
		return MIMEWebP
	case isAVIF(data):
		return MIMEAVIF
	case isJPEG(data):
		return MIMEJPEG
	case isPNG(data):
		return MIMEPNG
	case isGIF(data):
		return MIMEGIF
	}
	if fallback != "" {
		return fallback
	}
	if len(data) > 0 {
		return http.DetectContentType(data)
	}
	return "application/octet-stream"
}

var (
	pngSig          = []byte("\x89PNG\r\n\x1a\n")
	jxlContainerSig = []byte{0x00, 0x00, 0x00, 0x0C, 'J', 'X', 'L', ' ', 0x0D, 0x0A, 0x87, 0x0A}
)

func isPNG(src []byte) bool { return bytes.HasPrefix(src, pngSig) }

func isJPEG(src []byte) bool { return bytes.HasPrefix(src, []byte{0xFF, 0xD8, 0xFF}) }

func isGIF(src []byte) bool {
	return bytes.HasPrefix(src, []byte("GIF87a")) || bytes.HasPrefix(src, []byte("GIF89a"))
}

func isWebP(src []byte) bool {
	return len(src) >= 12 && string(src[0:4]) == "RIFF" && string(src[8:12]) == "WEBP"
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
