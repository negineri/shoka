package library

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/meta"
)

// pageGenerateTimeout はリクエスト起点で圧縮ページを生成するときの上限時間。
const pageGenerateTimeout = 2 * time.Minute

// PageData は 1 ページ分の配信画像データ・Content-Type・ファイル名。
type PageData struct {
	Data        []byte
	ContentType string
	Filename    string
}

// PageOptions はページ画像の配信方法。
type PageOptions struct {
	// Passthrough は無変換で返してよい非汎用形式 (image/jxl 等)。
	Passthrough map[string]bool
	// Encoding が有効なら縮小・再圧縮した画像を返す (結果はディスクにキャッシュする)。
	Encoding meta.PageEncoding
}

// GetPage は書籍の指定ページ (0 始まり) の画像を返す。
// opts.Encoding が有効なら縮小・再圧縮した画像を返す。
// そうでなければ JPEG / PNG / GIF と opts.Passthrough に含まれる形式は無変換で返し、それ以外は JPEG に変換する。
func (s *Service) GetPage(ctx context.Context, userID int64, b *Book, pageNum int, opts PageOptions) (*PageData, error) {
	if b.PageCount <= 0 || pageNum < 0 || pageNum >= b.PageCount {
		return nil, ErrNotFound
	}
	if opts.Encoding.Enabled() {
		// 生成はクライアントの切断で中断しない (同じページを待つ他の要求や先読みを巻き込まず、結果はキャッシュに残す)。
		// 待機は呼び出し元の ctx に従う。
		genCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pageGenerateTimeout)
		defer cancel()
		src := s.newPageSource(genCtx, userID, b)
		defer src.close()
		return s.getCompressedPage(ctx, src, pageNum, opts.Encoding)
	}
	entry, err := s.pageEntry(ctx, userID, b, pageNum)
	if err != nil {
		return nil, err
	}
	src := s.newPageSource(ctx, userID, b)
	defer src.close()
	page, err := renderPage(ctx, src, entry, pageNum, opts.Passthrough)
	if err != nil {
		return nil, err
	}
	return newPageData(page, entry, pageNum), nil
}

// pageEntry はページに対応する EPUB エントリを返す。PDF はエントリを持たないためゼロ値を返す。
func (s *Service) pageEntry(ctx context.Context, userID int64, b *Book, pageNum int) (meta.Page, error) {
	switch b.MIME {
	case meta.MIMEEPUB:
		return s.GetBookPage(ctx, userID, b.ID, pageNum)
	case meta.MIMEPDF:
		return meta.Page{}, nil
	}
	return meta.Page{}, ErrNotFound
}

func newPageData(page *cachedPage, entry meta.Page, pageNum int) *PageData {
	return &PageData{
		Data:        page.data,
		ContentType: page.contentType,
		Filename:    pageFilename(entry.EntryPath, page.contentType, pageNum),
	}
}

// renderPage はページを縮小せずに取り出す。汎用形式と passthrough の形式以外は JPEG に変換する。
func renderPage(ctx context.Context, src *pageSource, entry meta.Page, pageNum int, passthrough map[string]bool) (*cachedPage, error) {
	if src.b.MIME == meta.MIMEPDF {
		return renderPDFPage(ctx, src, pageNum, meta.PageEncoding{})
	}
	raw, mime, err := src.image(entry)
	if err != nil {
		return nil, err
	}
	if meta.IsUniversalImageMIME(mime) || passthrough[mime] {
		return &cachedPage{data: raw, contentType: mime}, nil
	}
	jpg, err := meta.ConvertPageToJPEG(ctx, raw, mime)
	if err != nil {
		return nil, err
	}
	return &cachedPage{data: jpg, contentType: meta.MIMEJPEG}, nil
}

func renderPDFPage(ctx context.Context, src *pageSource, pageNum int, enc meta.PageEncoding) (*cachedPage, error) {
	localPath, err := src.pdf()
	if err != nil {
		return nil, err
	}
	data, ct, err := meta.RenderPDFPage(ctx, localPath, pageNum+1, enc)
	if err != nil {
		return nil, err
	}
	return &cachedPage{data: data, contentType: ct}, nil
}

// getCompressedPage は圧縮済みページをキャッシュから返す。未キャッシュなら生成して保存する。
// ctx は DB 参照と生成待ちに、src.ctx は生成処理そのものに使う。
func (s *Service) getCompressedPage(ctx context.Context, src *pageSource, pageNum int, enc meta.PageEncoding) (*PageData, error) {
	entry, err := s.pageEntry(ctx, src.userID, src.b, pageNum)
	if err != nil {
		return nil, err
	}
	key, err := s.pageCache.key(src.b, enc, pageNum)
	if err != nil {
		return nil, err
	}
	page, err := s.pageCache.Get(ctx, key, func() (*cachedPage, error) {
		return renderCompressedPageFn(src.ctx, src, entry, pageNum, enc)
	})
	if err != nil {
		return nil, err
	}
	return newPageData(page, entry, pageNum), nil
}

// renderCompressedPageFn はテストで生成処理を差し替えるためのフック。
var renderCompressedPageFn = renderCompressedPage

func renderCompressedPage(ctx context.Context, src *pageSource, entry meta.Page, pageNum int, enc meta.PageEncoding) (*cachedPage, error) {
	if src.b.MIME == meta.MIMEPDF {
		return renderPDFPage(ctx, src, pageNum, enc)
	}
	raw, mime, err := src.image(entry)
	if err != nil {
		return nil, err
	}
	data, ct, err := meta.CompressPage(ctx, raw, mime, enc)
	if err != nil {
		return nil, err
	}
	// 元が既に小さい画像は再圧縮で大きくなることがある。そのまま返せる形式なら元データを使う。
	// (パススルー指定に依存させないことで、キャッシュ内容がクライアントの pseFormats に左右されない)
	if len(data) >= len(raw) && (meta.IsUniversalImageMIME(mime) || mime == enc.ContentType()) {
		return &cachedPage{data: raw, contentType: mime}, nil
	}
	return &cachedPage{data: data, contentType: ct}, nil
}

// pageFilename は EPUB のエントリパスと配信する Content-Type からページファイル名を決める。
// 元のファイル名を活かしつつ、配信形式に合う拡張子に揃える (変換時や拡張子欠落・不一致時は補完・置換する)。
func pageFilename(entryPath, contentType string, pageNum int) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(entryPath), "\\", "/")
	base := path.Base(normalized)
	if normalized == "" || base == "." || base == "/" {
		base = ""
	}
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = fmt.Sprintf("page-%d", pageNum+1)
	}
	return stem + meta.ImageExt(contentType, ext)
}
