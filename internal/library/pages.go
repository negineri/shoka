package library

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/negineri/shoka/internal/meta"
)

const defaultPDFCacheMaxBytes = 512 << 20 // 512 MiB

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
	switch b.MIME {
	case meta.MIMEEPUB:
		page, err := s.GetBookPage(ctx, userID, b.ID, pageNum)
		if err != nil {
			return nil, err
		}
		f, err := s.OpenBook(ctx, userID, b)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		raw, err := meta.ExtractEPUBPage(f, b.Size, page.EntryPath)
		if err != nil {
			return nil, err
		}
		mime := meta.DetectImageMIME(raw, page.MediaType)
		if meta.IsUniversalImageMIME(mime) || opts.Passthrough[mime] {
			return &PageData{
				Data:        raw,
				ContentType: mime,
				Filename:    pageFilename(page.EntryPath, mime, pageNum),
			}, nil
		}
		jpg, err := meta.ConvertPageToJPEG(ctx, raw, mime)
		if err != nil {
			return nil, err
		}
		return &PageData{
			Data:        jpg,
			ContentType: "image/jpeg",
			Filename:    pageFilename(page.EntryPath, "image/jpeg", pageNum),
		}, nil

	case meta.MIMEPDF:
		localPath, err := s.pdfCache.Get(ctx, b, func() (*BookFile, error) {
			return s.OpenBook(ctx, userID, b)
		})
		if err != nil {
			return nil, err
		}
		jpg, ct, err := meta.RenderPDFPage(ctx, localPath, pageNum+1, meta.PageEncoding{})
		if err != nil {
			return nil, err
		}
		return &PageData{
			Data:        jpg,
			ContentType: ct,
			Filename:    pageFilename("", ct, pageNum),
		}, nil
	}
	return nil, ErrNotFound
}

// pageSource は 1 冊の書籍からページを続けて取り出すためのハンドル。
// EPUB は最初に必要になった時点で SMB 接続を開き、zip の中央ディレクトリを 1 回だけ読む。
// 先読みでは複数のワーカーから同時に使う (ReadAt はオフセットを持たないため並行に読める)。
type pageSource struct {
	s      *Service
	ctx    context.Context
	userID int64
	b      *Book

	mu      sync.Mutex
	gen     int // reset のたびに増える世代。どの接続で失敗したかの判定に使う
	file    *BookFile
	entries *meta.EPUBEntries
}

func (s *Service) newPageSource(ctx context.Context, userID int64, b *Book) *pageSource {
	return &pageSource{s: s, ctx: ctx, userID: userID, b: b}
}

func (ps *pageSource) epub() (*meta.EPUBEntries, error) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.entries != nil {
		return ps.entries, nil
	}
	f, err := ps.s.OpenBook(ps.ctx, ps.userID, ps.b)
	if err != nil {
		return nil, err
	}
	entries, err := meta.OpenEPUBEntries(f, ps.b.Size)
	if err != nil {
		f.Close()
		return nil, err
	}
	ps.file, ps.entries = f, entries
	return entries, nil
}

func (ps *pageSource) pdf() (string, error) {
	return ps.s.pdfCache.Get(ps.ctx, ps.b, func() (*BookFile, error) {
		return ps.s.OpenBook(ps.ctx, ps.userID, ps.b)
	})
}

// generation は現在の接続の世代を返す。
func (ps *pageSource) generation() int {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.gen
}

// reset は世代 gen の接続を捨て、次の読み出しで接続し直すようにする。
// 他のワーカーが既に reset 済みなら何もせず false を返す (1 回の切断を重複して数えないため)。
func (ps *pageSource) reset(gen int) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.gen != gen {
		return false
	}
	ps.closeLocked()
	ps.gen++
	return true
}

func (ps *pageSource) close() {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.closeLocked()
}

func (ps *pageSource) closeLocked() {
	if ps.file != nil {
		ps.file.Close()
		ps.file, ps.entries = nil, nil
	}
}

// getCompressedPage は圧縮済みページをキャッシュから返す。未キャッシュなら生成して保存する。
// ctx は DB 参照と生成待ちに、src.ctx は生成処理そのものに使う。
func (s *Service) getCompressedPage(ctx context.Context, src *pageSource, pageNum int, enc meta.PageEncoding) (*PageData, error) {
	b := src.b
	var entry meta.Page
	switch b.MIME {
	case meta.MIMEEPUB:
		var err error
		if entry, err = s.GetBookPage(ctx, src.userID, b.ID, pageNum); err != nil {
			return nil, err
		}
	case meta.MIMEPDF:
	default:
		return nil, ErrNotFound
	}
	key, err := s.pageCache.key(b, enc, pageNum)
	if err != nil {
		return nil, err
	}
	page, err := s.pageCache.Get(ctx, key, func() (*cachedPage, error) {
		return renderCompressedPageFn(src.ctx, src, entry, pageNum, enc)
	})
	if err != nil {
		return nil, err
	}
	return &PageData{
		Data:        page.data,
		ContentType: page.contentType,
		Filename:    pageFilename(entry.EntryPath, page.contentType, pageNum),
	}, nil
}

// renderCompressedPageFn はテストで生成処理を差し替えるためのフック。
var renderCompressedPageFn = renderCompressedPage

func renderCompressedPage(ctx context.Context, src *pageSource, entry meta.Page, pageNum int, enc meta.PageEncoding) (*cachedPage, error) {
	if src.b.MIME == meta.MIMEPDF {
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
	entries, err := src.epub()
	if err != nil {
		return nil, err
	}
	raw, err := entries.Read(entry.EntryPath)
	if err != nil {
		return nil, err
	}
	mime := meta.DetectImageMIME(raw, entry.MediaType)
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
	return stem + resolveImageExt(contentType, ext)
}

func resolveImageExt(contentType, origExt string) string {
	lower := strings.ToLower(origExt)
	switch contentType {
	case "image/jpeg":
		if lower == ".jpg" || lower == ".jpeg" {
			return origExt
		}
		return ".jpg"
	case "image/png":
		if lower == ".png" {
			return origExt
		}
		return ".png"
	case "image/gif":
		if lower == ".gif" {
			return origExt
		}
		return ".gif"
	case "image/webp":
		if lower == ".webp" {
			return origExt
		}
		return ".webp"
	case "image/jxl":
		if lower == ".jxl" {
			return origExt
		}
		return ".jxl"
	case "image/avif":
		if lower == ".avif" {
			return origExt
		}
		return ".avif"
	default:
		return origExt
	}
}

type inflightDownload struct {
	done chan struct{}
	path string
	err  error
}

type pdfCache struct {
	dir      string
	maxBytes int64

	mu       sync.Mutex
	inflight map[string]*inflightDownload
}

func newPDFCache(dir string, maxBytes int64) (*pdfCache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		maxBytes = defaultPDFCacheMaxBytes
	}
	return &pdfCache{
		dir:      dir,
		maxBytes: maxBytes,
		inflight: map[string]*inflightDownload{},
	}, nil
}

func (c *pdfCache) cacheKey(b *Book) (string, error) {
	if _, err := uuid.Parse(b.ID); err != nil {
		return "", ErrNotFound
	}
	return fmt.Sprintf("%s-%d-%d.pdf", b.ID, b.MTime.Unix(), b.Size), nil
}

// Get はキャッシュ済みの PDF パスを返す。未キャッシュなら fetch で取得して保存する。
// 同一キーの同時リクエストは 1 回のダウンロードを共有する。
func (c *pdfCache) Get(ctx context.Context, b *Book, fetch func() (*BookFile, error)) (string, error) {
	key, err := c.cacheKey(b)
	if err != nil {
		return "", err
	}
	target := filepath.Join(c.dir, key)

	c.mu.Lock()
	if _, err := os.Stat(target); err == nil {
		now := time.Now()
		_ = os.Chtimes(target, now, now)
		c.mu.Unlock()
		return target, nil
	}
	if dl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		select {
		case <-dl.done:
			return dl.path, dl.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	dl := &inflightDownload{done: make(chan struct{})}
	c.inflight[key] = dl
	c.mu.Unlock()

	path, err := c.download(target, fetch)

	c.mu.Lock()
	dl.path, dl.err = path, err
	close(dl.done)
	delete(c.inflight, key)
	if err == nil {
		c.evictLocked(target)
	}
	c.mu.Unlock()
	return path, err
}

func (c *pdfCache) download(target string, fetch func() (*BookFile, error)) (string, error) {
	f, err := fetch()
	if err != nil {
		return "", err
	}
	defer f.Close()

	tmp, err := os.CreateTemp(c.dir, ".dl-*.tmp")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	_, copyErr := io.Copy(tmp, f)
	closeErr := tmp.Close()
	if copyErr != nil {
		os.Remove(tmpName)
		return "", copyErr
	}
	if closeErr != nil {
		os.Remove(tmpName)
		return "", closeErr
	}
	if err := os.Rename(tmpName, target); err != nil {
		os.Remove(tmpName)
		return "", err
	}
	return target, nil
}

// RemoveBook は指定書籍 ID に対応するキャッシュ済み PDF を削除する。
func (c *pdfCache) RemoveBook(bookID string) {
	if _, err := uuid.Parse(bookID); err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	prefix := bookID + "-"
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && strings.HasSuffix(e.Name(), ".pdf") {
			os.Remove(filepath.Join(c.dir, e.Name()))
		}
	}
}

func (c *pdfCache) evictLocked(keepPath string) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type item struct {
		path  string
		size  int64
		mtime time.Time
	}
	var items []item
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".pdf") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		p := filepath.Join(c.dir, e.Name())
		items = append(items, item{path: p, size: fi.Size(), mtime: fi.ModTime()})
		total += fi.Size()
	}
	if total <= c.maxBytes {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mtime.Before(items[j].mtime) })
	for _, it := range items {
		if total <= c.maxBytes {
			break
		}
		if it.path == keepPath {
			continue
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}
