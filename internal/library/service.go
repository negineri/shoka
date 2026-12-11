package library

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/negineri/shoka/internal/crypto"
	"github.com/negineri/shoka/internal/meta"
	"github.com/negineri/shoka/internal/smbfs"
)

// Service は書庫の操作 (スキャン、書籍ファイルの取得、表紙) をまとめる。
type Service struct {
	*Store
	box       *crypto.Box
	dial      smbfs.Dialer
	covers    *Covers
	pdfCache  *pdfCache
	pageCache *pageCache
	prefetch  *prefetcher
	// bgCtx はバックグラウンド処理 (先読み) 用。Close でキャンセルする。
	bgCtx        context.Context
	bgCancel     context.CancelFunc
	tmpDir       string
	allowedHosts []string
	log          *slog.Logger

	sem     chan struct{} // メタデータ抽出の同時実行数
	mu      sync.Mutex
	running map[int64]bool
}

// Options は Service の設定。
type Options struct {
	Store        *Store
	Box          *crypto.Box
	Dial         smbfs.Dialer
	DataDir      string
	Workers      int
	AllowedHosts []string
	Logger       *slog.Logger
	// PageCacheMaxBytes は圧縮済みページキャッシュの上限。0 以下ならキャッシュしない。
	PageCacheMaxBytes int64
	// PrefetchPages は圧縮配信時に先読みする後続ページ数。0 以下なら先読みしない。
	PrefetchPages int
	// PrefetchParallel は先読みで同時に圧縮するページ数の上限 (サーバー全体)。0 以下なら CPU 数 (最大 4)。
	PrefetchParallel int
}

// NewService creates a Service.
func NewService(o Options) (*Service, error) {
	if o.Dial == nil {
		o.Dial = smbfs.DialSMB
	}
	if o.Workers < 1 {
		o.Workers = 1
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	tmp := filepath.Join(o.DataDir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	cache, err := newPDFCache(filepath.Join(o.DataDir, "cache", "pdf"), defaultPDFCacheMaxBytes)
	if err != nil {
		return nil, err
	}
	pages, err := newPageCache(filepath.Join(o.DataDir, "cache", "pages"), o.PageCacheMaxBytes)
	if err != nil {
		return nil, err
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	return &Service{
		bgCtx:        bgCtx,
		bgCancel:     bgCancel,
		Store:        o.Store,
		box:          o.Box,
		dial:         o.Dial,
		covers:       &Covers{Dir: filepath.Join(o.DataDir, "covers")},
		pdfCache:     cache,
		pageCache:    pages,
		prefetch:     newPrefetcher(o.PrefetchPages, o.PrefetchParallel),
		tmpDir:       tmp,
		allowedHosts: o.AllowedHosts,
		log:          o.Logger,
		sem:          make(chan struct{}, o.Workers),
		running:      map[int64]bool{},
	}, nil
}

// Close は先読みなどのバックグラウンド処理を止め、終了を待つ。DB を閉じる前に呼ぶ。
func (s *Service) Close() {
	s.bgCancel()
	s.prefetch.wg.Wait()
}

// Covers returns the cover store.
func (s *Service) Covers() *Covers { return s.covers }

// CheckHost は接続先ホストが許可リストに含まれるかを検証する (未設定なら全許可)。
func (s *Service) CheckHost(host string) error {
	if len(s.allowedHosts) == 0 {
		return nil
	}
	for _, h := range s.allowedHosts {
		if strings.EqualFold(h, host) {
			return nil
		}
	}
	return fmt.Errorf("host %q is not allowed", host)
}

func passwordAAD(sourceID int64) []byte {
	return []byte("source-password:" + strconv.FormatInt(sourceID, 10))
}

// SealPassword はソースのパスワードを暗号化する。
func (s *Service) SealPassword(sourceID int64, password string) ([]byte, error) {
	return s.box.Seal([]byte(password), passwordAAD(sourceID))
}

// SMBConfig はソースから接続設定を組み立てる (パスワードを復号する)。
func (s *Service) SMBConfig(src *Source) (smbfs.Config, error) {
	pw, err := s.box.Open(src.PasswordEnc, passwordAAD(src.ID))
	if err != nil {
		return smbfs.Config{}, fmt.Errorf("decrypt password: %w", err)
	}
	return smbfs.Config{Host: src.Host, Port: src.Port, Share: src.Share, BasePath: src.BasePath,
		User: src.SMBUser, Domain: src.SMBDomain, Password: string(pw)}, nil
}

// TestConnection は接続設定で SMB に接続できるかを確認する。
func (s *Service) TestConnection(ctx context.Context, c smbfs.Config) error {
	if err := s.CheckHost(c.Host); err != nil {
		return err
	}
	fs, err := s.dial(ctx, c)
	if err != nil {
		return err
	}
	return fs.Close()
}

func (s *Service) open(ctx context.Context, src *Source) (smbfs.FS, error) {
	if err := s.CheckHost(src.Host); err != nil {
		return nil, err
	}
	c, err := s.SMBConfig(src)
	if err != nil {
		return nil, err
	}
	return s.dial(ctx, c)
}

// BookFile はダウンロード用に開いた書籍ファイル。Close で SMB 接続も閉じる。
type BookFile struct {
	smbfs.File
	fs smbfs.FS
}

// Close closes the file and the underlying connection.
func (f *BookFile) Close() error {
	err := f.File.Close()
	if cerr := f.fs.Close(); err == nil {
		err = cerr
	}
	return err
}

// OpenBook はユーザーの書籍ファイルを開く。
func (s *Service) OpenBook(ctx context.Context, userID int64, b *Book) (*BookFile, error) {
	src, err := s.GetSource(ctx, userID, b.SourceID)
	if err != nil {
		return nil, err
	}
	fs, err := s.open(ctx, src)
	if err != nil {
		return nil, err
	}
	f, err := fs.Open(b.RelPath)
	if err != nil {
		fs.Close()
		return nil, err
	}
	return &BookFile{File: f, fs: fs}, nil
}

// DeleteSourceAndCovers はソースを削除し、配下の表紙キャッシュも消す。
func (s *Service) DeleteSourceAndCovers(ctx context.Context, userID, id int64) error {
	ids, err := s.DeleteSource(ctx, userID, id)
	if err != nil {
		return err
	}
	for _, bid := range ids {
		s.covers.Remove(userID, bid)
		s.pdfCache.RemoveBook(bid)
		s.pageCache.RemoveBook(bid)
	}
	return nil
}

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
	s.mu.Lock()
	if s.running[src.ID] {
		s.mu.Unlock()
		return false
	}
	s.running[src.ID] = true
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.running, src.ID)
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
		defer cancel()
		s.scanAndRecord(ctx, src, force)
	}()
	return true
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
			s.mu.Lock()
			busy := s.running[src.ID]
			if !busy {
				s.running[src.ID] = true
			}
			s.mu.Unlock()
			if busy {
				continue
			}
			s.scanAndRecord(ctx, src, false)
			s.mu.Lock()
			delete(s.running, src.ID)
			s.mu.Unlock()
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
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("scan panicked: %v", r)
		}
	}()
	return s.scanSource(ctx, src, force)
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
	type job struct {
		entry smbfs.Entry
		mime  string
		id    string
		isNew bool
	}
	var jobs []job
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
		j := job{entry: e, mime: mime, id: old.ID, isNew: !ok}
		if !ok {
			j.id = uuid.Must(uuid.NewRandomFromReader(rand.Reader)).String()
		}
		jobs = append(jobs, j)
		return nil
	}); err != nil {
		return stats, err
	}

	var removed []string
	for p, st := range existing {
		if !seen[p] {
			removed = append(removed, st.ID)
		}
	}
	if err := s.DeleteBooks(ctx, src.UserID, removed); err != nil {
		return stats, err
	}
	for _, id := range removed {
		s.covers.Remove(src.UserID, id)
		s.pdfCache.RemoveBook(id)
		s.pageCache.RemoveBook(id)
	}
	stats.Removed = len(removed)

	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, j := range jobs {
		select {
		case s.sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return stats, ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-s.sem }()
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panic: %v", r)
					}
				}()
				return s.indexFile(ctx, fs, src, j.entry, j.mime, j.id)
			}()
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
		}()
	}
	wg.Wait()
	if err := s.CleanupOrphans(ctx, src.UserID); err != nil {
		return stats, err
	}
	return stats, ctx.Err()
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
	s.pdfCache.RemoveBook(id)
	s.pageCache.RemoveBook(id)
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
		tmp, err := os.CreateTemp(s.tmpDir, "pdf-*.pdf")
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmp.Name())
		_, err = io.Copy(tmp, f)
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		return meta.ParsePDF(ctx, tmp.Name(), e.RelPath)
	}
	return nil, errors.New("unsupported type")
}
