package library

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// errFlightPanicked は、待っていた生成処理が panic で終わったことを示す。
var errFlightPanicked = errors.New("cache producer panicked")

// flightGroup は同一キーの生成処理が同時に要求されたとき、1 回の実行結果を共有する。ゼロ値で使える。
type flightGroup[T any] struct {
	mu    sync.Mutex
	calls map[string]*flight[T]
}

type flight[T any] struct {
	done chan struct{}
	val  T
	err  error
}

// do は cached がヒットすればその値を、なければ produce の結果を返す。
// 実行中の生成があれば完了を待つ (ctx が終われば待つのをやめる)。
// 生成が終わってから要求が登録される隙間で二重に生成しないよう、cached は登録と同じロックの中で呼ぶ。
func (g *flightGroup[T]) do(ctx context.Context, key string, cached func() (T, bool), produce func() (T, error)) (T, error) {
	g.mu.Lock()
	if v, ok := cached(); ok {
		g.mu.Unlock()
		return v, nil
	}
	if f, ok := g.calls[key]; ok {
		g.mu.Unlock()
		select {
		case <-f.done:
			return f.val, f.err
		case <-ctx.Done():
			var zero T
			return zero, ctx.Err()
		}
	}
	f := &flight[T]{done: make(chan struct{})}
	if g.calls == nil {
		g.calls = map[string]*flight[T]{}
	}
	g.calls[key] = f
	g.mu.Unlock()

	// produce が panic しても登録を残さず、待っている側にはエラーを返す (panic 自体は呼び出し元へ伝わる)。
	f.err = errFlightPanicked
	defer func() {
		g.mu.Lock()
		delete(g.calls, key)
		g.mu.Unlock()
		close(f.done)
	}()
	f.val, f.err = produce()
	return f.val, f.err
}

// bookRevision は書籍の版 (mtime / size) ごとに変わるキャッシュ名を返す。
// 書籍が更新されると名前が変わるため、古いキャッシュは参照されなくなる。
func bookRevision(b *Book) (string, error) {
	if _, err := uuid.Parse(b.ID); err != nil {
		return "", ErrNotFound
	}
	return fmt.Sprintf("%s-%d-%d", b.ID, b.MTime.Unix(), b.Size), nil
}

// removeRevisions は dir 直下から指定書籍の全版のキャッシュを削除し、1 つでも削除したかを返す。
func removeRevisions(dir, bookID string) bool {
	if _, err := uuid.Parse(bookID); err != nil {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	removed := false
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), bookID+"-") && os.RemoveAll(filepath.Join(dir, e.Name())) == nil {
			removed = true
		}
	}
	return removed
}

type cacheFile struct {
	path  string
	size  int64
	mtime time.Time
}

// listCacheFiles は dir 配下のキャッシュファイルを返す。書き込み中の一時ファイル (先頭が ".") は含めない。
func listCacheFiles(dir string) []cacheFile {
	var out []cacheFile
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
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
		out = append(out, cacheFile{path: p, size: fi.Size(), mtime: fi.ModTime()})
		return nil
	})
	return out
}

func totalSize(files []cacheFile) int64 {
	var total int64
	for _, f := range files {
		total += f.size
	}
	return total
}

// evictOldest は合計が target 以下になるまで、最終利用の古い順に keepPath 以外を削除する。
// 残りの合計サイズと削除したパスを返す。
func evictOldest(files []cacheFile, target int64, keepPath string) (total int64, removed []string) {
	total = totalSize(files)
	sort.Slice(files, func(i, j int) bool { return files[i].mtime.Before(files[j].mtime) })
	for _, f := range files {
		if total <= target {
			break
		}
		if f.path != keepPath && os.Remove(f.path) == nil {
			total -= f.size
			removed = append(removed, f.path)
		}
	}
	return total, removed
}

// touch は最終利用日時を更新する (退避の順序に使う)。
func touch(p string) {
	now := time.Now()
	_ = os.Chtimes(p, now, now)
}

// writeAtomic は一時ファイルに書き込んでから p に置き換える。
func writeAtomic(p string, data []byte) error {
	return copyAtomic(p, bytes.NewReader(data))
}

// copyAtomic は r の内容を一時ファイルに書き込んでから p に置き換える。
func copyAtomic(p string, r io.Reader) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), p)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}
