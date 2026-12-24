package library

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/negineri/shoka/internal/meta"
	"github.com/negineri/shoka/internal/smbfs"
)

// scanTimeout は画面から始めたスキャン 1 回あたりの上限時間。
const scanTimeout = 6 * time.Hour

// TriggerScan はソースの差分スキャンをバックグラウンドで開始する。実行中なら false。
func (s *Service) TriggerScan(src *Source) bool {
	return s.triggerScan(src, false)
}

// TriggerForceScan は mtime / サイズによるスキップを行わない強制再スキャンをバックグラウンドで開始する。
// 実行中なら false。
func (s *Service) TriggerForceScan(src *Source) bool {
	return s.triggerScan(src, true)
}

func (s *Service) triggerScan(src *Source, force bool) bool {
	if !s.beginScan(src.ID) {
		return false
	}
	go func() {
		defer s.endScan(src.ID)
		ctx, cancel := context.WithTimeout(context.Background(), scanTimeout)
		defer cancel()
		s.scanAndRecord(ctx, src, force)
	}()
	return true
}

// beginScan はソースをスキャン中として登録する。既にスキャン中なら false。
func (s *Service) beginScan(sourceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.running[sourceID] {
		return false
	}
	s.running[sourceID] = true
	return true
}

func (s *Service) endScan(sourceID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.running, sourceID)
}

// IsScanning はソースがスキャン中かを返す。
func (s *Service) IsScanning(sourceID int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running[sourceID]
}

// Run は ctx が終わるまで定期的に全ソースをスキャンする。
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		srcs, err := s.EnabledSources(ctx)
		if err != nil {
			s.log.Error("list sources", "err", err)
		}
		for _, src := range srcs {
			if ctx.Err() != nil {
				return
			}
			if !s.beginScan(src.ID) {
				continue
			}
			s.scanAndRecord(ctx, src, false)
			s.endScan(src.ID)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) scanAndRecord(ctx context.Context, src *Source, force bool) {
	start := time.Now()
	stats, err := s.safeScan(ctx, src, force)
	var status, msg string
	if err != nil {
		status, msg = "error", err.Error()
		s.log.Warn("scan failed", "source", src.ID, "user", src.UserID, "err", err)
	} else {
		status = fmt.Sprintf("ok: %d added, %d updated, %d removed, %d failed", stats.Added, stats.Updated, stats.Removed, stats.Failed)
		s.log.Info("scan finished", "source", src.ID, "user", src.UserID, "force", force, "stats", status, "elapsed", time.Since(start))
	}
	if err := s.SetScanResult(context.WithoutCancel(ctx), src.ID, status, msg); err != nil {
		s.log.Error("record scan result", "err", err)
	}
}

// safeScan は ScanSource の panic を回復する。SMB サーバーはユーザーが任意に登録できるため、
// 不正な応答でサーバー全体が停止しないようにする。
func (s *Service) safeScan(ctx context.Context, src *Source, force bool) (stats ScanStats, err error) {
	defer recoverAsError(&err, "scan panicked")
	return s.scanSource(ctx, src, force)
}

// recoverAsError は panic を err に変換する。必ず defer で直接呼ぶこと。
func recoverAsError(err *error, msg string) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("%s: %v", msg, r)
	}
}

// ScanStats はスキャン結果の件数。
type ScanStats struct {
	Added, Updated, Removed, Failed int
}

// ScanSource はソースを差分スキャンし、書籍を登録・更新・削除する。
func (s *Service) ScanSource(ctx context.Context, src *Source) (ScanStats, error) {
	return s.scanSource(ctx, src, false)
}

// ForceScanSource は mtime やサイズを無視してソース配下の全書籍を再インデックスする。
func (s *Service) ForceScanSource(ctx context.Context, src *Source) (ScanStats, error) {
	return s.scanSource(ctx, src, true)
}

func (s *Service) scanSource(ctx context.Context, src *Source, force bool) (ScanStats, error) {
	var stats ScanStats
	fs, err := s.open(ctx, src)
	if err != nil {
		return stats, err
	}
	defer fs.Close()

	existing, err := s.FileStates(ctx, src.ID)
	if err != nil {
		return stats, err
	}
	jobs, removed, err := planScan(ctx, fs, existing, force)
	if err != nil {
		return stats, err
	}
	if err := s.DeleteBooks(ctx, src.UserID, removed); err != nil {
		return stats, err
	}
	s.removeBookFiles(src.UserID, removed)
	stats.Removed = len(removed)

	if err := s.indexAll(ctx, fs, src, jobs, &stats); err != nil {
		return stats, err
	}
	if err := s.CleanupOrphans(ctx, src.UserID); err != nil {
		return stats, err
	}
	return stats, ctx.Err()
}

// scanJob は登録または更新が必要なファイル。
type scanJob struct {
	entry smbfs.Entry
	mime  string
	id    string
	isNew bool
}

// planScan はファイルを列挙して既存の書籍と比べ、索引し直すファイルと、ファイルが無くなった書籍の ID を返す。
// force なら mtime / サイズが変わっていないファイルも対象にする。
func planScan(ctx context.Context, fs smbfs.FS, existing map[string]FileState, force bool) (jobs []scanJob, removed []string, err error) {
	seen := map[string]bool{}
	if err := fs.Walk(ctx, func(e smbfs.Entry) error {
		mime := meta.MIMEFor(e.RelPath)
		if mime == "" {
			return nil
		}
		seen[e.RelPath] = true
		old, ok := existing[e.RelPath]
		if !force && ok && old.PageCountKnown && old.Size == e.Size && old.MTime == e.ModTime.Unix() {
			return nil
		}
		j := scanJob{entry: e, mime: mime, id: old.ID, isNew: !ok}
		if !ok {
			j.id = uuid.Must(uuid.NewRandomFromReader(rand.Reader)).String()
		}
		jobs = append(jobs, j)
		return nil
	}); err != nil {
		return nil, nil, err
	}
	for p, st := range existing {
		if !seen[p] {
			removed = append(removed, st.ID)
		}
	}
	return jobs, removed, nil
}

// indexAll は jobs を並列に索引し、件数を stats に加える。同時実行数は s.sem でサーバー全体を通して制限する。
func (s *Service) indexAll(ctx context.Context, fs smbfs.FS, src *Source, jobs []scanJob, stats *ScanStats) error {
	var wg sync.WaitGroup
	defer wg.Wait()
	var mu sync.Mutex
	for _, j := range jobs {
		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		wg.Go(func() {
			defer func() { <-s.sem }()
			err := s.safeIndexFile(ctx, fs, src, j)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				stats.Failed++
				s.log.Warn("index failed", "source", src.ID, "path", j.entry.RelPath, "err", err)
			case j.isNew:
				stats.Added++
			default:
				stats.Updated++
			}
		})
	}
	return nil
}

// safeIndexFile は indexFile の panic を回復し、壊れた 1 ファイルのためにスキャン全体が止まらないようにする。
func (s *Service) safeIndexFile(ctx context.Context, fs smbfs.FS, src *Source, j scanJob) (err error) {
	defer recoverAsError(&err, "panic")
	return s.indexFile(ctx, fs, src, j.entry, j.mime, j.id)
}

// indexFile はファイルのメタデータを抽出して保存する。抽出に失敗してもファイル名で登録する。
func (s *Service) indexFile(ctx context.Context, fs smbfs.FS, src *Source, e smbfs.Entry, mime, id string) error {
	book, extractErr := s.extract(ctx, fs, e, mime)
	if book == nil {
		book = &meta.Book{}
		book.Normalize(e.RelPath)
	}
	rec := &BookRecord{ID: id, UserID: src.UserID, SourceID: src.ID, RelPath: e.RelPath, MIME: mime,
		Size: e.Size, MTime: e.ModTime.Unix(), PageCount: book.PageCount, Pages: book.Pages, Meta: book.Metadata}
	s.removePageCaches(id)
	if book.Cover != nil {
		if err := s.covers.Save(ctx, src.UserID, id, book.Cover); err != nil {
			if mime == meta.MIMEEPUB && s.saveEPUBFallbackCover(ctx, fs, e, src.UserID, id) {
				rec.HasCover = true
				s.log.Warn("cover failed; using fallback image", "path", e.RelPath, "err", err)
			} else {
				s.log.Warn("cover failed", "path", e.RelPath, "err", err)
			}
		} else {
			rec.HasCover = true
		}
	}
	if !rec.HasCover {
		s.covers.Remove(src.UserID, id)
	}
	if err := s.UpsertBook(ctx, rec); err != nil {
		return err
	}
	if extractErr != nil {
		s.log.Info("metadata extraction failed; using filename", "path", e.RelPath, "err", extractErr)
	}
	return nil
}

const maxCoverFallbacks = 4

func (s *Service) saveEPUBFallbackCover(ctx context.Context, fs smbfs.FS, e smbfs.Entry, userID int64, bookID string) bool {
	f, err := fs.Open(e.RelPath)
	if err != nil {
		return false
	}
	defer f.Close()
	for _, data := range meta.EPUBFallbackCovers(f, e.Size, maxCoverFallbacks) {
		if err := s.covers.Save(ctx, userID, bookID, data); err == nil {
			return true
		}
	}
	return false
}

func (s *Service) extract(ctx context.Context, fs smbfs.FS, e smbfs.Entry, mime string) (*meta.Book, error) {
	f, err := fs.Open(e.RelPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	switch mime {
	case meta.MIMEEPUB:
		return meta.ParseEPUB(f, e.Size, e.RelPath)
	case meta.MIMEPDF:
		return s.extractPDF(ctx, f, e.RelPath)
	}
	return nil, errors.New("unsupported type")
}

// extractPDF は PDF を一時ファイルに写してから解析する (poppler-utils はローカルファイルしか読めないため)。
func (s *Service) extractPDF(ctx context.Context, r io.Reader, relPath string) (*meta.Book, error) {
	tmp, err := os.CreateTemp(s.tmpDir, "pdf-*.pdf")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, r)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return meta.ParsePDF(ctx, tmp.Name(), relPath)
}
