// Package smbfs はライブラリの格納先 (SMB 共有) への読み取り専用アクセスを抽象化する。
package smbfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cloudsoda/go-smb2"
)

// File はライブラリ内のファイル。http.ServeContent と archive/zip の両方で使える。
type File interface {
	io.ReadSeeker
	io.ReaderAt
	io.Closer
}

// Entry は Walk で列挙されるファイル情報。RelPath は "/" 区切りのベースパスからの相対パス。
type Entry struct {
	RelPath string
	Size    int64
	ModTime time.Time
}

// FS はライブラリの読み取り操作。
type FS interface {
	// Walk はベースパス配下のファイルを再帰的に列挙する。隠しファイル/ディレクトリは除外する。
	Walk(ctx context.Context, fn func(Entry) error) error
	Open(relPath string) (File, error)
	Close() error
}

// Config は SMB 接続情報。
type Config struct {
	Host     string
	Port     int
	Share    string
	BasePath string
	User     string
	Domain   string
	Password string
}

// Dialer は Config から FS を開く。テストで差し替えられるよう関数型にしている。
type Dialer func(ctx context.Context, c Config) (FS, error)

// ErrInvalidPath は不正な相対パス。
var ErrInvalidPath = errors.New("invalid path")

// CleanRel は相対パスを正規化し、ベースパス外への脱出を拒否する。
func CleanRel(p string) (string, error) {
	p = strings.ReplaceAll(p, `\`, "/")
	if p == "" {
		return "", nil
	}
	if strings.HasPrefix(p, "/") {
		p = strings.TrimLeft(p, "/")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", ErrInvalidPath
		}
	}
	c := path.Clean(p)
	if c == "." {
		return "", nil
	}
	return c, nil
}

func hidden(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "@") || // .DS_Store, @eaDir (Synology)
		strings.EqualFold(name, "#recycle") || strings.EqualFold(name, "$RECYCLE.BIN")
}

// DialSMB は SMB2/3 で共有へ接続する。
func DialSMB(ctx context.Context, c Config) (FS, error) {
	base, err := CleanRel(c.BasePath)
	if err != nil {
		return nil, fmt.Errorf("base path: %w", err)
	}
	port := c.Port
	if port == 0 {
		port = 445
	}
	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	addr := net.JoinHostPort(c.Host, strconv.Itoa(port))
	var nd net.Dialer
	conn, err := nd.DialContext(dialCtx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	d := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: c.User, Password: c.Password, Domain: c.Domain}}
	sess, err := d.DialConn(dialCtx, conn, addr)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("login: %w", err)
	}
	share, err := sess.Mount(c.Share)
	if err != nil {
		_ = sess.Logoff()
		_ = conn.Close()
		return nil, fmt.Errorf("mount %q: %w", c.Share, err)
	}
	s := &smbFS{conn: conn, sess: sess, share: share, base: base}
	if base != "" {
		st, err := share.Stat(base)
		if err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("base path: %w", err)
		}
		if !st.IsDir() {
			_ = s.Close()
			return nil, fmt.Errorf("base path %q is not a directory", base)
		}
	}
	return s, nil
}

type smbFS struct {
	conn  net.Conn
	sess  *smb2.Session
	share *smb2.Share
	base  string
}

func (s *smbFS) full(rel string) string {
	if s.base == "" {
		return rel
	}
	if rel == "" {
		return s.base
	}
	return s.base + "/" + rel
}

func (s *smbFS) Walk(ctx context.Context, fn func(Entry) error) error {
	share := s.share.WithContext(ctx)
	var walk func(rel string) error
	walk = func(rel string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		infos, err := share.ReadDir(s.full(rel))
		if err != nil {
			return fmt.Errorf("readdir %q: %w", rel, err)
		}
		for _, fi := range infos {
			if hidden(fi.Name()) {
				continue
			}
			child := path.Join(rel, fi.Name())
			switch {
			case fi.IsDir():
				if err := walk(child); err != nil {
					return err
				}
			case fi.Mode().IsRegular():
				if err := fn(Entry{RelPath: child, Size: fi.Size(), ModTime: fi.ModTime()}); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return walk("")
}

func (s *smbFS) Open(rel string) (File, error) {
	rel, err := CleanRel(rel)
	if err != nil || rel == "" {
		return nil, ErrInvalidPath
	}
	return s.share.Open(s.full(rel))
}

func (s *smbFS) Close() error {
	umountErr := s.share.Umount()
	logoffErr := s.sess.Logoff()
	// go-smb2 の Logoff は TCP 接続も閉じるため、その後の Close は net.ErrClosed を返す。
	connErr := s.conn.Close()
	if errors.Is(connErr, net.ErrClosed) {
		connErr = nil
	}
	return errors.Join(umountErr, logoffErr, connErr)
}

// LocalFS はローカルディレクトリを FS として扱う (テスト・開発用)。
type LocalFS struct{ Root string }

// Walk implements FS.
func (l LocalFS) Walk(ctx context.Context, fn func(Entry) error) error {
	return filepath.WalkDir(l.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == l.Root {
			return nil
		}
		if hidden(d.Name()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(l.Root, p)
		return fn(Entry{RelPath: filepath.ToSlash(rel), Size: fi.Size(), ModTime: fi.ModTime()})
	})
}

// Open implements FS.
func (l LocalFS) Open(rel string) (File, error) {
	rel, err := CleanRel(rel)
	if err != nil || rel == "" {
		return nil, ErrInvalidPath
	}
	return os.Open(filepath.Join(l.Root, filepath.FromSlash(rel)))
}

// Close implements FS.
func (LocalFS) Close() error { return nil }
