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

// PageData は 1 ページ分の配信画像データ・Content-Type・ファイル名。
type PageData struct {
	Data        []byte
	ContentType string
	Filename    string
}

// GetPage は書籍の指定ページ (0 始まり) の画像を返す。
// JPEG / PNG / GIF と passthroughMIMEs に含まれる形式は無変換で返し、それ以外は JPEG に変換する。
func (s *Service) GetPage(ctx context.Context, userID int64, b *Book, pageNum int, passthroughMIMEs map[string]bool) (*PageData, error) {
	if b.PageCount <= 0 || pageNum < 0 || pageNum >= b.PageCount {
		return nil, ErrNotFound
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
		if meta.IsUniversalImageMIME(mime) || passthroughMIMEs[mime] {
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
		jpg, err := meta.RenderPDFPage(ctx, localPath, pageNum+1)
		if err != nil {
			return nil, err
		}
		return &PageData{
			Data:        jpg,
			ContentType: "image/jpeg",
			Filename:    pageFilename("", "image/jpeg", pageNum),
		}, nil
	}
	return nil, ErrNotFound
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
