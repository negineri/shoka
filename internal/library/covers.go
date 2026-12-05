package library

import (
	"context"
	"os"
	"path/filepath"
	"strconv"

	"github.com/google/uuid"
	"github.com/negineri/shoka/internal/meta"
)

// Covers は表紙とサムネイルのディスクキャッシュ。
type Covers struct{ Dir string }

// Path は表紙 (thumb=false) またはサムネイルのパスを返す。bookID が UUID でなければ空文字。
func (c *Covers) Path(userID int64, bookID string, thumb bool) string {
	if _, err := uuid.Parse(bookID); err != nil {
		return ""
	}
	name := bookID + ".jpg"
	if thumb {
		name = bookID + ".thumb.jpg"
	}
	return filepath.Join(c.Dir, strconv.FormatInt(userID, 10), name)
}

// Save は元画像から表紙とサムネイルを生成して保存する。
func (c *Covers) Save(ctx context.Context, userID int64, bookID string, src []byte) error {
	cover, thumb, err := meta.Images(ctx, src)
	if err != nil {
		return err
	}
	p := c.Path(userID, bookID, false)
	if p == "" {
		return os.ErrInvalid
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		return err
	}
	if err := writeAtomic(p, cover); err != nil {
		return err
	}
	return writeAtomic(c.Path(userID, bookID, true), thumb)
}

// Remove は表紙キャッシュを削除する。
func (c *Covers) Remove(userID int64, bookID string) {
	for _, thumb := range []bool{false, true} {
		if p := c.Path(userID, bookID, thumb); p != "" {
			os.Remove(p)
		}
	}
}

func writeAtomic(p string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), p)
}
