package library

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/negineri/shoka/internal/crypto"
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
	s.removeBookFiles(userID, ids)
	return nil
}

// removeBookFiles は書籍の表紙とページ配信用キャッシュを削除する。
func (s *Service) removeBookFiles(userID int64, ids []string) {
	for _, id := range ids {
		s.covers.Remove(userID, id)
		s.removePageCaches(id)
	}
}

func (s *Service) removePageCaches(bookID string) {
	s.pdfCache.RemoveBook(bookID)
	s.pageCache.RemoveBook(bookID)
}
