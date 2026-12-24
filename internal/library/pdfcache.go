package library

import (
	"context"
	"os"
	"path/filepath"
	"sync"
)

const defaultPDFCacheMaxBytes = 512 << 20 // 512 MiB

// pdfCache はページ描画用にダウンロードした PDF のディスクキャッシュ。合計サイズが上限を超えると古いものから削除する。
type pdfCache struct {
	dir      string
	maxBytes int64
	flights  flightGroup[string]

	mu sync.Mutex // ヒット時の最終利用日時の更新と退避を排他する
}

func newPDFCache(dir string, maxBytes int64) (*pdfCache, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		maxBytes = defaultPDFCacheMaxBytes
	}
	return &pdfCache{dir: dir, maxBytes: maxBytes}, nil
}

// Get はキャッシュ済みの PDF パスを返す。未キャッシュなら fetch で取得して保存する。
// 同一キーの同時リクエストは 1 回のダウンロードを共有する。
func (c *pdfCache) Get(ctx context.Context, b *Book, fetch func() (*BookFile, error)) (string, error) {
	rev, err := bookRevision(b)
	if err != nil {
		return "", err
	}
	target := filepath.Join(c.dir, rev+".pdf")
	return c.flights.do(ctx, rev, func() (string, bool) {
		return target, c.hit(target)
	}, func() (string, error) {
		f, err := fetch()
		if err != nil {
			return "", err
		}
		defer f.Close()
		if err := copyAtomic(target, f); err != nil {
			return "", err
		}
		c.evict(target)
		return target, nil
	})
}

func (c *pdfCache) hit(p string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := os.Stat(p); err != nil {
		return false
	}
	touch(p)
	return true
}

func (c *pdfCache) evict(keepPath string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	evictOldest(listCacheFiles(c.dir), c.maxBytes, keepPath)
}

// RemoveBook は指定書籍 ID に対応するキャッシュ済み PDF を削除する。
func (c *pdfCache) RemoveBook(bookID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	removeRevisions(c.dir, bookID)
}
