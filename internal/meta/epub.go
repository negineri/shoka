package meta

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/url"
	"path"
	"strings"
)

const defaultMaxEPUBEntrySize = 128 << 20 // 128 MiB

// MaxEPUBEntrySize は EPUB 内の 1 エントリ (表紙・ページ画像・OPF 等) として読み込む上限。
var MaxEPUBEntrySize int64 = defaultMaxEPUBEntrySize

// ErrEntryTooLarge は EPUB 内のエントリが読み込み上限を超えたことを示す。
var ErrEntryTooLarge = errors.New("entry too large")

// EntryTooLargeError はサイズ上限を超えた EPUB エントリの詳細。
type EntryTooLargeError struct {
	Name  string
	Size  uint64
	Limit uint64
}

func (e *EntryTooLargeError) Error() string {
	return fmt.Sprintf("entry %s too large (%d bytes, limit %d bytes)", e.Name, e.Size, e.Limit)
}

// Unwrap は ErrEntryTooLarge を返す。
func (e *EntryTooLargeError) Unwrap() error { return ErrEntryTooLarge }

type epubArchive struct {
	opfPath string
	pkg     *opfPackage
	lookup  func(string) *zip.File
}

// baseDir は OPF 内の href の基準になるディレクトリ。
func (a *epubArchive) baseDir() string { return path.Dir(a.opfPath) }

func openEPUB(r io.ReaderAt, size int64) (*epubArchive, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
	}
	files := map[string]*zip.File{}
	lower := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
		lower[strings.ToLower(f.Name)] = f
	}
	lookup := func(name string) *zip.File {
		if f, ok := files[name]; ok {
			return f
		}
		return lower[strings.ToLower(name)]
	}

	containerFile := lookup("META-INF/container.xml")
	if containerFile == nil {
		return nil, errors.New("META-INF/container.xml not found")
	}
	containerXML, err := readEntry(containerFile)
	if err != nil {
		return nil, err
	}
	var container struct {
		Rootfiles []struct {
			FullPath  string `xml:"full-path,attr"`
			MediaType string `xml:"media-type,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if err := xml.Unmarshal(containerXML, &container); err != nil {
		return nil, fmt.Errorf("parse container.xml: %w", err)
	}
	opfPath := ""
	for _, rf := range container.Rootfiles {
		if rf.MediaType == "" || rf.MediaType == "application/oebps-package+xml" {
			opfPath = rf.FullPath
			break
		}
	}
	opfFile := lookup(opfPath)
	if opfFile == nil {
		return nil, fmt.Errorf("package document %q not found", opfPath)
	}
	opfXML, err := readEntry(opfFile)
	if err != nil {
		return nil, err
	}
	pkg, err := parseOPF(opfXML)
	if err != nil {
		return nil, err
	}
	return &epubArchive{opfPath: opfPath, pkg: pkg, lookup: lookup}, nil
}

// ParseEPUB は EPUB を解析する。r は EPUB 全体を指す ReaderAt。
func ParseEPUB(r io.ReaderAt, size int64, filename string) (*Book, error) {
	arc, err := openEPUB(r, size)
	if err != nil {
		return nil, err
	}

	book := &Book{Metadata: arc.pkg.metadata()}
	book.Normalize(filename)

	for data := range arc.covers() {
		book.Cover = data
		break
	}
	if pages := arc.pages(); len(pages) > 0 {
		book.Pages = pages
		book.PageCount = len(pages)
	}
	return book, nil
}

// covers は読み出せる表紙候補の画像を優先順に返す。候補は必要になった時点で読み出す。
func (a *epubArchive) covers() iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for _, href := range a.pkg.coverHrefs() {
			f := a.lookup(resolveHref(a.baseDir(), href))
			if f == nil {
				continue
			}
			data, err := readEntry(f)
			if err != nil {
				continue
			}
			if !yield(data) {
				return
			}
		}
	}
}

// EPUBEntries は中央ディレクトリを読み込み済みの EPUB。複数エントリを続けて読み出すときに使う。
type EPUBEntries struct {
	zr *zip.Reader
}

// OpenEPUBEntries は EPUB の中央ディレクトリだけを読み込む。
// archive/zip の ReaderAt により、以降の Read では対象エントリの範囲だけを読む。
func OpenEPUBEntries(r io.ReaderAt, size int64) (*EPUBEntries, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
	}
	return &EPUBEntries{zr: zr}, nil
}

// Read は指定エントリを読み出す。完全一致がなければ大文字小文字を無視して探す。
func (e *EPUBEntries) Read(entryPath string) ([]byte, error) {
	var fallback *zip.File
	for _, f := range e.zr.File {
		if f.Name == entryPath {
			return readEntry(f)
		}
		if fallback == nil && strings.EqualFold(f.Name, entryPath) {
			fallback = f
		}
	}
	if fallback != nil {
		return readEntry(fallback)
	}
	return nil, fmt.Errorf("entry %q not found", entryPath)
}

// EPUBFallbackCovers は ParseEPUB が選んだ表紙の次以降の画像候補を最大 limit 枚返す。
// 最初の表紙がデコードできなかったときのフォールバック用。
func EPUBFallbackCovers(r io.ReaderAt, size int64, limit int) [][]byte {
	if limit <= 0 {
		return nil
	}
	arc, err := openEPUB(r, size)
	if err != nil {
		return nil
	}
	var out [][]byte
	skippedFirst := false
	for data := range arc.covers() {
		if !skippedFirst {
			skippedFirst = true
			continue
		}
		out = append(out, data)
		if len(out) >= limit {
			break
		}
	}
	return out
}

func readEntry(f *zip.File) ([]byte, error) {
	limit := MaxEPUBEntrySize
	if limit <= 0 {
		limit = defaultMaxEPUBEntrySize
	}
	uLimit := uint64(limit)
	if f.UncompressedSize64 > uLimit {
		return nil, &EntryTooLargeError{Name: f.Name, Size: f.UncompressedSize64, Limit: uLimit}
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, &EntryTooLargeError{Name: f.Name, Size: uLimit + 1, Limit: uLimit}
	}
	return data, nil
}

func resolveHref(base, href string) string {
	if i := strings.IndexAny(href, "#?"); i >= 0 {
		href = href[:i]
	}
	if u, err := url.PathUnescape(href); err == nil {
		href = u
	}
	p := path.Join(base, href)
	return strings.TrimPrefix(p, "./")
}
