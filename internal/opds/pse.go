package opds

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/negineri/shoka/internal/library"
	"github.com/negineri/shoka/internal/meta"
)

// psePrefix は PSE 設定をパスに含む URL (/opds/pse/<opts>/...) のプレフィックス。
const psePrefix = "/opds/pse/"

// pseFormatMIMEs は無変換配信を許可できる形式 (pseFormats のトークンと MIME type)。
var pseFormatMIMEs = map[string]string{
	"jxl":  meta.MIMEJXL,
	"webp": meta.MIMEWebP,
	"avif": meta.MIMEAVIF,
}

// pseQualityPresets は pseQuality で選べる圧縮プリセット (長辺上限 px, JPEG 品質, WebP 品質)。
var pseQualityPresets = map[string]struct{ maxLongSide, jpegQuality, webpQuality int }{
	"low":    {1600, 70, 65},
	"medium": {2048, 80, 75},
}

// pseOpts はクライアントが OPDS URL に付けた PSE 関連の設定。パス (/opds/pse/<opts>) として全リンクに引き継ぐ。
type pseOpts struct {
	quality string   // 圧縮プリセット名 (空なら圧縮しない)
	formats []string // 無変換配信を許可する形式のトークン (重複なし・昇順。例: ["jxl", "webp"])
}

// parsePSE はリクエストの PSE 設定を返す。パスの指定より、従来のクエリパラメータ (pseQuality / pseFormats) を優先する。
// クエリパラメータの未知の値は無視する。
func parsePSE(r *http.Request) pseOpts {
	o, _ := r.Context().Value(pseCtxKey{}).(pseOpts)
	q := r.URL.Query()
	var formats []string
	for _, part := range strings.Split(q.Get("pseFormats"), ",") {
		tok := strings.ToLower(strings.TrimSpace(part))
		if _, ok := pseFormatMIMEs[tok]; ok {
			formats = append(formats, tok)
		}
	}
	if len(formats) > 0 {
		o.formats = normalizeFormats(formats)
	}
	quality := strings.ToLower(strings.TrimSpace(q.Get("pseQuality")))
	if _, ok := pseQualityPresets[quality]; ok {
		o.quality = quality
	}
	return o
}

// parsePSEPath はパスセグメント (例: "low-jxl-webp") を解釈する。
// 未知のトークンや矛盾する画質の指定があれば ok=false を返す。
func parsePSEPath(seg string) (o pseOpts, ok bool) {
	for _, part := range strings.Split(seg, "-") {
		tok := strings.ToLower(part)
		if _, isQuality := pseQualityPresets[tok]; isQuality {
			if o.quality != "" && o.quality != tok {
				return pseOpts{}, false
			}
			o.quality = tok
			continue
		}
		if _, isFormat := pseFormatMIMEs[tok]; !isFormat {
			return pseOpts{}, false
		}
		o.formats = append(o.formats, tok)
	}
	o.formats = normalizeFormats(o.formats)
	return o, true
}

func normalizeFormats(tokens []string) []string {
	slices.Sort(tokens)
	return slices.Compact(tokens)
}

// path は設定を正規化したパスセグメント (例: "low-jxl-webp") にする。設定がなければ空文字。
func (o pseOpts) path() string {
	tokens := o.formats
	if o.quality != "" {
		tokens = append([]string{o.quality}, tokens...)
	}
	return strings.Join(tokens, "-")
}

// passthrough は無変換配信を許可する MIME type を返す。
func (o pseOpts) passthrough() map[string]bool {
	mimes := make(map[string]bool, len(o.formats))
	for _, f := range o.formats {
		mimes[pseFormatMIMEs[f]] = true
	}
	return mimes
}

// encoding は圧縮プリセットからページのエンコード設定を返す。
// クライアントが pseFormats で WebP を受け付けるなら WebP、そうでなければ JPEG で出力する。
func (o pseOpts) encoding() meta.PageEncoding {
	p, ok := pseQualityPresets[o.quality]
	if !ok {
		return meta.PageEncoding{}
	}
	if slices.Contains(o.formats, "webp") {
		return meta.PageEncoding{MaxLongSide: p.maxLongSide, Quality: p.webpQuality, Format: meta.MIMEWebP}
	}
	return meta.PageEncoding{MaxLongSide: p.maxLongSide, Quality: p.jpegQuality, Format: meta.MIMEJPEG}
}

func (o pseOpts) pageOptions() library.PageOptions {
	return library.PageOptions{Passthrough: o.passthrough(), Encoding: o.encoding()}
}

// streamMIME は stream リンクの type 属性を返す。圧縮配信時は出力形式そのもの。
func (o pseOpts) streamMIME(b *library.Book) string {
	if enc := o.encoding(); enc.Enabled() {
		return enc.ContentType()
	}
	return streamMIME(b, o.passthrough())
}

// streamMIME は OPDS-PSE の stream リンクに付与する type 属性を返す。
// 配信される画像形式 (非汎用形式は passthrough 指定がなければ image/jpeg に変換) のページ数を集計し、
// 単独最多の形式を返す。PDF や同数混在時は image/jpeg にフォールバックする。
func streamMIME(b *library.Book, passthrough map[string]bool) string {
	if b.MIME != meta.MIMEEPUB || len(b.PageMIMEs) == 0 {
		return meta.MIMEJPEG
	}
	counts := map[string]int{}
	for mime, n := range b.PageMIMEs {
		delivered := meta.MIMEJPEG
		if meta.IsUniversalImageMIME(mime) || passthrough[mime] {
			delivered = mime
		}
		counts[delivered] += n
	}
	best := meta.MIMEJPEG
	bestCount := 0
	tie := false
	for mime, n := range counts {
		switch {
		case n > bestCount:
			best = mime
			bestCount = n
			tie = false
		case n == bestCount:
			tie = true
		}
	}
	if tie || bestCount == 0 {
		return meta.MIMEJPEG
	}
	return best
}

type (
	pseCtxKey     struct{}
	origURICtxKey struct{}
)

// withPSEPrefix は /opds/pse/<opts>/... のプレフィックスを解釈し、PSE 設定と元の URI を
// コンテキストに載せて内部 mux へ渡す。不正なオプションは 404 を返す。
func (h *Handler) withPSEPrefix(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seg, ok := strings.CutPrefix(r.URL.Path, psePrefix)
		if !ok {
			http.NotFound(w, r)
			return
		}
		optsStr, rest, hasSlash := strings.Cut(seg, "/")
		pse, ok := parsePSEPath(optsStr)
		if !ok {
			http.NotFound(w, r)
			return
		}
		target := "/opds"
		if hasSlash && rest != "" {
			target += "/" + rest
		}
		ctx := context.WithValue(r.Context(), pseCtxKey{}, pse)
		ctx = context.WithValue(ctx, origURICtxKey{}, r.URL.RequestURI())
		r2 := r.Clone(ctx)
		r2.URL.Path = target
		r2.URL.RawPath = ""
		next.ServeHTTP(w, r2)
	})
}
