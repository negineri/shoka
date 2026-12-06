package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/negineri/shoka/internal/meta"
)

// pageCacheExts はキャッシュファイルの拡張子と Content-Type の対応。ヒット判定はこの順に探す。
var pageCacheExts = []struct{ ext, mime string }{
	{".jpg", "image/jpeg"},
	{".webp", "image/webp"},
	{".png", "image/png"},
	{".gif", "image/gif"},
}

func pageCacheExt(mime string) (string, bool) {
	for _, e := range pageCacheExts {
		if e.mime == mime {
			return e.ext, true
		}
	}
	return "", false
}

// pageCacheKey は圧縮済みページ 1 枚のキャッシュ上の位置 (拡張子なし)。
type pageCacheKey struct {
	dir  string // 書籍・版ごとのディレクトリ
	stem string // 圧縮設定とページ番号
}

type cachedPage struct {
	data        []byte
	contentType string
}

type inflightPage struct {
	done chan struct{}
	page *cachedPage
	err  error
}

// pageCache は圧縮済みページ画像のディスクキャッシュ。合計サイズが上限を超えると古いものから削除する。
type pageCache struct {
	dir      string
	maxBytes int64 // 0 以下なら無効

	mu       sync.Mutex
	total    int64
	inflight map[string]*inflightPage
}

func newPageCache(dir string, maxBytes int64) (*pageCache, error) {
	c := &pageCache{dir: dir, maxBytes: maxBytes, inflight: map[string]*inflightPage{}}
	if maxBytes <= 0 {
		return c, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	for _, f := range c.files() {
		c.total += f.size
	}
	return c, nil
}

func (c *pageCache) enabled() bool { return c != nil && c.maxBytes > 0 }

// key は書籍の版 (mtime / size)・圧縮設定・ページ番号からキャッシュキーを作る。
// 書籍が更新されるとディレクトリ名が変わるため古いキャッシュは参照されなくなる。
func (c *pageCache) key(b *Book, enc meta.PageEncoding, pageNum int) (pageCacheKey, error) {
	if _, err := uuid.Parse(b.ID); err != nil {
		return pageCacheKey{}, ErrNotFound
	}
	format := strings.TrimPrefix(enc.ContentType(), "image/")
	return pageCacheKey{
		dir:  filepath.Join(c.dir, fmt.Sprintf("%s-%d-%d", b.ID, b.MTime.Unix(), b.Size)),
		stem: fmt.Sprintf("%s-%d-q%d-p%d", format, enc.MaxLongSide, enc.Quality, pageNum),
	}, nil
}

func (k pageCacheKey) id() string { return filepath.Join(k.dir, k.stem) }

// lookup はキャッシュ済みファイルのパスと Content-Type を返す。
func (c *pageCache) lookup(k pageCacheKey) (string, string, bool) {
	for _, e := range pageCacheExts {
		p := filepath.Join(k.dir, k.stem+e.ext)
		if _, err := os.Stat(p); err == nil {
			return p, e.mime, true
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
	id := k.id()
	c.mu.Lock()
	if p, ct, ok := c.lookup(k); ok {
		now := time.Now()
		_ = os.Chtimes(p, now, now)
		c.mu.Unlock()
		data, err := os.ReadFile(p) //nolint:gosec // パスは UUID とページ番号から組み立てる
		if err == nil {
			return &cachedPage{data: data, contentType: ct}, nil
		}
		// 読み込み中に退避された場合などは作り直す。
		c.mu.Lock()
	}
	if f, ok := c.inflight[id]; ok {
		c.mu.Unlock()
		select {
		case <-f.done:
			return f.page, f.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f := &inflightPage{done: make(chan struct{})}
	c.inflight[id] = f
	c.mu.Unlock()

	page, err := produce()
	var size int64
	var saved string
	if err == nil {
		saved, size = c.save(k, page)
	}

	c.mu.Lock()
	f.page, f.err = page, err
	close(f.done)
	delete(c.inflight, id)
	if size > 0 {
		c.total += size
		if c.total > c.maxBytes {
			c.evictLocked(saved)
		}
	}
	c.mu.Unlock()
	return page, err
}

// save はページを書き込み、保存先と書き込んだバイト数を返す。失敗しても配信は続けるため 0 を返すだけ。
func (c *pageCache) save(k pageCacheKey, page *cachedPage) (string, int64) {
	ext, ok := pageCacheExt(page.contentType)
	if !ok || int64(len(page.data)) > c.maxBytes {
		return "", 0
	}
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return "", 0
	}
	p := filepath.Join(k.dir, k.stem+ext)
	if err := writeAtomic(p, page.data); err != nil {
		return "", 0
	}
	return p, int64(len(page.data))
}

type pageCacheFile struct {
	path  string
	size  int64
	mtime time.Time
}

func (c *pageCache) files() []pageCacheFile {
	var out []pageCacheFile
	_ = filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		out = append(out, pageCacheFile{path: p, size: fi.Size(), mtime: fi.ModTime()})
		return nil
	})
	return out
}

// evictLocked は最終利用の古い順に削除し、合計を上限の 9 割以下にする。
func (c *pageCache) evictLocked(keepPath string) {
	files := c.files()
	var total int64
	for _, f := range files {
		total += f.size
	}
	target := c.maxBytes / 10 * 9
	sort.Slice(files, func(i, j int) bool { return files[i].mtime.Before(files[j].mtime) })
	dirs := map[string]bool{}
	for _, f := range files {
		if total <= target {
			break
		}
		if f.path == keepPath {
			continue
		}
		if os.Remove(f.path) == nil {
			total -= f.size
			dirs[filepath.Dir(f.path)] = true
		}
	}
	for d := range dirs {
		_ = os.Remove(d) // 空になったディレクトリだけ消える
	}
	c.total = total
}

// RemoveBook は指定書籍のキャッシュ (全版・全設定) を削除する。
func (c *pageCache) RemoveBook(bookID string) {
	if !c.enabled() {
		return
	}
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
	removed := false
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), prefix) {
			if os.RemoveAll(filepath.Join(c.dir, e.Name())) == nil {
				removed = true
			}
		}
	}
	if removed {
		var total int64
		for _, f := range c.files() {
			total += f.size
		}
		c.total = total
	}
}
