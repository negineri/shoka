package library

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/negineri/shoka/internal/meta"
)

const (
	// prefetchBehind は先読みで前方向に用意するページ数 (見開きの戻りや読み返し用)。
	prefetchBehind = 2
	// maxDefaultPrefetchParallel は並列数の既定値 (CPU 数) の上限。
	maxDefaultPrefetchParallel = 4
	// prefetchTimeout は先読みジョブ 1 件あたりの上限時間。
	prefetchTimeout = 5 * time.Minute
	// prefetchMaxFailures は先読みジョブを打ち切る連続失敗回数。
	prefetchMaxFailures = 3
)

// prefetcher は圧縮配信中の書籍について、閲覧位置の周辺ページを事前に圧縮してキャッシュする。
// 1 冊の中でも parallel ページまで同時に圧縮する。sem はサーバー全体の同時圧縮数の上限で、
// 複数の本の先読みが同時に動いても合計が parallel を超えない。
type prefetcher struct {
	ahead    int
	parallel int
	sem      chan struct{}

	mu   sync.Mutex
	jobs map[string]*prefetchJob
	wg   sync.WaitGroup // テスト用に完了待ちできるようにする
}

// prefetchJob は (ユーザー, 書籍, 圧縮設定) ごとに 1 つだけ動く先読み。
// 実行中に別ページが要求されると center を更新し、ジョブは新しい位置から続ける。
type prefetchJob struct {
	center int
	moved  bool
}

// defaultPrefetchParallel は並列数の既定値 (CPU 数、最大 4)。
func defaultPrefetchParallel() int {
	return max(1, min(runtime.NumCPU(), maxDefaultPrefetchParallel))
}

func newPrefetcher(ahead, parallel int) *prefetcher {
	if parallel <= 0 {
		parallel = defaultPrefetchParallel()
	}
	return &prefetcher{
		ahead:    ahead,
		parallel: parallel,
		sem:      make(chan struct{}, parallel),
		jobs:     map[string]*prefetchJob{},
	}
}

// prefetchWindow は先読み対象のページ番号 (0 始まり) を優先順に返す。中心ページ自体は含めない。
func prefetchWindow(center, ahead, behind, pageCount int) []int {
	var out []int
	for i := 1; i <= ahead && center+i < pageCount; i++ {
		out = append(out, center+i)
	}
	for i := 1; i <= behind && center-i >= 0; i++ {
		out = append(out, center-i)
	}
	return out
}

// PrefetchAround は圧縮配信で pageNum (0 始まり) が要求されたときに呼び、周辺ページの圧縮をバックグラウンドで始める。
// 圧縮が無効、キャッシュが無効、先読みが無効のいずれかなら何もしない。
func (s *Service) PrefetchAround(userID int64, b *Book, pageNum int, opts PageOptions) {
	p := s.prefetch
	enc := opts.Encoding
	if p == nil || p.ahead <= 0 || !enc.Enabled() || !s.pageCache.enabled() || b.PageCount <= 1 || s.bgCtx.Err() != nil {
		return
	}
	key := fmt.Sprintf("%d/%s/%s-%d-%d", userID, b.ID, enc.ContentType(), enc.MaxLongSide, enc.Quality)
	p.mu.Lock()
	if job, ok := p.jobs[key]; ok {
		if job.center != pageNum {
			job.center, job.moved = pageNum, true
		}
		p.mu.Unlock()
		return
	}
	job := &prefetchJob{center: pageNum}
	p.jobs[key] = job
	p.wg.Add(1)
	p.mu.Unlock()

	book := *b
	go s.runPrefetch(key, job, userID, &book, enc)
}

func (s *Service) runPrefetch(key string, job *prefetchJob, userID int64, b *Book, enc meta.PageEncoding) {
	p := s.prefetch
	defer p.wg.Done()
	defer func() {
		// 終了処理中に同じキーで新しいジョブが登録されている場合があるので、自分のジョブだけを消す。
		p.mu.Lock()
		if p.jobs[key] == job {
			delete(p.jobs, key)
		}
		p.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(s.bgCtx, prefetchTimeout)
	defer cancel()

	src := s.newPageSource(ctx, userID, b)
	defer src.close()

	var failures atomic.Int32
	for {
		p.mu.Lock()
		center := job.center
		job.moved = false
		p.mu.Unlock()

		moved := s.prefetchPages(ctx, cancel, job, src, &failures, prefetchWindow(center, p.ahead, prefetchBehind, b.PageCount), enc)
		if ctx.Err() != nil {
			return
		}
		if !moved {
			// 窓を処理し終えた後に位置が変わっていなければ終了する。
			p.mu.Lock()
			if !job.moved {
				delete(p.jobs, key)
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
		}
	}
}

// prefetchPages は pages を優先順にワーカーへ渡し、最大 parallel ページを同時に圧縮する。
// 途中で閲覧位置が変わったら新しいページの投入をやめ、処理中のページを待って true を返す。
func (s *Service) prefetchPages(ctx context.Context, cancel context.CancelFunc, job *prefetchJob, src *pageSource,
	failures *atomic.Int32, pages []int, enc meta.PageEncoding) (moved bool) {
	p := s.prefetch
	b := src.b
	work := make(chan int)
	var wg sync.WaitGroup
	for range min(p.parallel, len(pages)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := range work {
				s.prefetchPage(ctx, cancel, src, failures, n, enc)
			}
		}()
	}

dispatch:
	for _, n := range pages {
		p.mu.Lock()
		moved = job.moved
		p.mu.Unlock()
		if moved {
			break
		}
		k, err := s.pageCache.key(b, enc, n)
		if err != nil {
			break
		}
		if s.pageCache.Has(k) {
			continue
		}
		select {
		case work <- n:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(work)
	wg.Wait()
	return moved
}

// prefetchPage は 1 ページを圧縮してキャッシュする。サーバー全体の同時圧縮数は sem で制限する。
func (s *Service) prefetchPage(ctx context.Context, cancel context.CancelFunc, src *pageSource, failures *atomic.Int32, n int, enc meta.PageEncoding) {
	p := s.prefetch
	select {
	case p.sem <- struct{}{}:
		defer func() { <-p.sem }()
	case <-ctx.Done():
		return
	}
	gen := src.generation()
	if _, err := s.getCompressedPage(ctx, src, n, enc); err != nil {
		if ctx.Err() != nil {
			return
		}
		s.log.Debug("prefetch page", "book", src.b.ID, "page", n, "err", err)
		// SMB 接続が切れている可能性があるので接続を捨て、次のページでは接続し直す。
		// 同じ接続での失敗は (並行して失敗した他のワーカーの分も含め) 1 回と数える。
		// 失敗が続く場合はジョブを終え、次のページ要求での再起動に任せる。
		if src.reset(gen) && failures.Add(1) >= prefetchMaxFailures {
			s.log.Warn("prefetch aborted", "book", src.b.ID, "err", err)
			cancel()
		}
		return
	}
	failures.Store(0)
}
