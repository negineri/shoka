package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/negineri/shoka/internal/meta"
)

// pageCacheMIMEs はキャッシュする画像形式。ヒット判定はこの順に探す。
var pageCacheMIMEs = []string{meta.MIMEJPEG, meta.MIMEWebP, meta.MIMEPNG, meta.MIMEGIF}

// pageCacheKey は圧縮済みページ 1 枚のキャッシュ上の位置 (拡張子なし)。
type pageCacheKey struct {
	dir  string // 書籍・版ごとのディレクトリ
	stem string // 圧縮設定とページ番号
}

func (k pageCacheKey) id() string { return filepath.Join(k.dir, k.stem) }

// path は形式 mime で保存するときのファイルパスを返す。
func (k pageCacheKey) path(mime string) string { return k.id() + meta.ImageExt(mime, "") }

type cachedPage struct {
	data        []byte
	contentType string
}

// pageCache は圧縮済みページ画像のディスクキャッシュ。合計サイズが上限を超えると古いものから削除する。
type pageCache struct {
	dir      string
	maxBytes int64 // 0 以下なら無効
	flights  flightGroup[*cachedPage]

	mu    sync.Mutex // total と、ヒット時の最終利用日時の更新・退避を排他する
	total int64
}

func newPageCache(dir string, maxBytes int64) (*pageCache, error) {
	c := &pageCache{dir: dir, maxBytes: maxBytes}
	if maxBytes <= 0 {
		return c, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c.total = totalSize(listCacheFiles(dir))
	return c, nil
}

func (c *pageCache) enabled() bool { return c != nil && c.maxBytes > 0 }

// key は書籍の版・圧縮設定・ページ番号からキャッシュキーを作る。
func (c *pageCache) key(b *Book, enc meta.PageEncoding, pageNum int) (pageCacheKey, error) {
	rev, err := bookRevision(b)
	if err != nil {
		return pageCacheKey{}, err
	}
	format := strings.TrimPrefix(enc.ContentType(), "image/")
	return pageCacheKey{
		dir:  filepath.Join(c.dir, rev),
		stem: fmt.Sprintf("%s-%d-q%d-p%d", format, enc.MaxLongSide, enc.Quality, pageNum),
	}, nil
}

// lookup はキャッシュ済みファイルのパスと Content-Type を返す。
func (c *pageCache) lookup(k pageCacheKey) (string, string, bool) {
	for _, mime := range pageCacheMIMEs {
		p := k.path(mime)
		if _, err := os.Stat(p); err == nil {
			return p, mime, true
		}
	}
	return "", "", false
}

// Has はページがキャッシュ済みかを返す。
func (c *pageCache) Has(k pageCacheKey) bool {
	if !c.enabled() {
		return false
	}
	_, _, ok := c.lookup(k)
	return ok
}

// Get はキャッシュ済みのページを返す。未キャッシュなら produce で生成して保存する。
// 同一キーの同時要求 (リクエストと先読みの競合など) は 1 回の生成を共有する。
func (c *pageCache) Get(ctx context.Context, k pageCacheKey, produce func() (*cachedPage, error)) (*cachedPage, error) {
	if !c.enabled() {
		return produce()
	}
	load := func() (*cachedPage, bool) { return c.load(k) }
	// 通常のヒットは flights のロックを取らずに返し、別ページの読み込みを待たせない。
	if page, ok := load(); ok {
		return page, nil
	}
	return c.flights.do(ctx, k.id(), load, func() (*cachedPage, error) {
		page, err := produce()
		if err == nil {
			c.save(k, page)
		}
		return page, err
	})
}

// load はキャッシュ済みのページを読み込む。読み込み中に退避された場合などは未キャッシュとして扱う。
func (c *pageCache) load(k pageCacheKey) (*cachedPage, bool) {
	c.mu.Lock()
	p, mime, ok := c.lookup(k)
	if ok {
		touch(p)
	}
	c.mu.Unlock()
	if !ok {
		return nil, false
	}
	data, err := os.ReadFile(p) //nolint:gosec // パスは UUID とページ番号から組み立てる
	if err != nil {
		return nil, false
	}
	return &cachedPage{data: data, contentType: mime}, true
}

// save はページを書き込み、上限を超えたら古いものを退避する。失敗しても配信は続けるためエラーは返さない。
func (c *pageCache) save(k pageCacheKey, page *cachedPage) {
	size := int64(len(page.data))
	if !slices.Contains(pageCacheMIMEs, page.contentType) || size > c.maxBytes {
		return
	}
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return
	}
	p := k.path(page.contentType)
	if err := writeAtomic(p, page.data); err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total += size
	if c.total > c.maxBytes {
		c.evictLocked(p)
	}
}

// evictLocked は最終利用の古い順に削除し、合計を上限の 9 割以下にする。
func (c *pageCache) evictLocked(keepPath string) {
	total, removed := evictOldest(listCacheFiles(c.dir), c.maxBytes/10*9, keepPath)
	for _, p := range removed {
		_ = os.Remove(filepath.Dir(p)) // 空になったディレクトリだけ消える
	}
	c.total = total
}

// RemoveBook は指定書籍のキャッシュ (全版・全設定) を削除する。
func (c *pageCache) RemoveBook(bookID string) {
	if !c.enabled() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if removeRevisions(c.dir, bookID) {
		c.total = totalSize(listCacheFiles(c.dir))
	}
}
