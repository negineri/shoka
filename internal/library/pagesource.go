package library

import (
	"context"
	"sync"

	"github.com/negineri/shoka/internal/meta"
)

// pageSource は 1 冊の書籍からページを続けて取り出すためのハンドル。
// EPUB は最初に必要になった時点で SMB 接続を開き、zip の中央ディレクトリを 1 回だけ読む。
// 先読みでは複数のワーカーから同時に使う (ReadAt はオフセットを持たないため並行に読める)。
type pageSource struct {
	s      *Service
	ctx    context.Context
	userID int64
	b      *Book

	mu      sync.Mutex
	gen     int // reset のたびに増える世代。どの接続で失敗したかの判定に使う
	file    *BookFile
	entries *meta.EPUBEntries
}

func (s *Service) newPageSource(ctx context.Context, userID int64, b *Book) *pageSource {
	return &pageSource{s: s, ctx: ctx, userID: userID, b: b}
}

func (ps *pageSource) epub() (*meta.EPUBEntries, error) {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.entries != nil {
		return ps.entries, nil
	}
	f, err := ps.s.OpenBook(ps.ctx, ps.userID, ps.b)
	if err != nil {
		return nil, err
	}
	entries, err := meta.OpenEPUBEntries(f, ps.b.Size)
	if err != nil {
		f.Close()
		return nil, err
	}
	ps.file, ps.entries = f, entries
	return entries, nil
}

func (ps *pageSource) pdf() (string, error) {
	return ps.s.pdfCache.Get(ps.ctx, ps.b, func() (*BookFile, error) {
		return ps.s.OpenBook(ps.ctx, ps.userID, ps.b)
	})
}

// generation は現在の接続の世代を返す。
func (ps *pageSource) generation() int {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	return ps.gen
}

// reset は世代 gen の接続を捨て、次の読み出しで接続し直すようにする。
// 他のワーカーが既に reset 済みなら何もせず false を返す (1 回の切断を重複して数えないため)。
func (ps *pageSource) reset(gen int) bool {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	if ps.gen != gen {
		return false
	}
	ps.closeLocked()
	ps.gen++
	return true
}

func (ps *pageSource) close() {
	ps.mu.Lock()
	defer ps.mu.Unlock()
	ps.closeLocked()
}

func (ps *pageSource) closeLocked() {
	if ps.file != nil {
		ps.file.Close()
		ps.file, ps.entries = nil, nil
	}
}

// image は EPUB のページ画像を変換せずに読み出し、内容から判別した MIME type とともに返す。
func (ps *pageSource) image(entry meta.Page) ([]byte, string, error) {
	entries, err := ps.epub()
	if err != nil {
		return nil, "", err
	}
	raw, err := entries.Read(entry.EntryPath)
	if err != nil {
		return nil, "", err
	}
	return raw, meta.DetectImageMIME(raw, entry.MediaType), nil
}
