package meta

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
)

const maxEntrySize = 32 << 20 // 表紙や OPF として読み込むエントリの上限

type epubArchive struct {
	opfPath string
	pkg     *opfPackage
	lookup  func(string) *zip.File
}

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

	base := path.Dir(arc.opfPath)
	for _, href := range arc.pkg.coverHrefs() {
		if f := arc.lookup(resolveHref(base, href)); f != nil {
			if data, err := readEntry(f); err == nil {
				book.Cover = data
				break
			}
		}
	}
	return book, nil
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
	base := path.Dir(arc.opfPath)
	var out [][]byte
	skippedFirst := false
	for _, href := range arc.pkg.coverHrefs() {
		f := arc.lookup(resolveHref(base, href))
		if f == nil {
			continue
		}
		data, err := readEntry(f)
		if err != nil {
			continue
		}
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
	if f.UncompressedSize64 > maxEntrySize {
		return nil, fmt.Errorf("entry %s too large", f.Name)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxEntrySize))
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

type dcElem struct {
	ID     string `xml:"id,attr"`
	FileAs string `xml:"file-as,attr"`
	Role   string `xml:"role,attr"`
	Value  string `xml:",chardata"`
}

type opfMeta struct {
	ID       string `xml:"id,attr"`
	Name     string `xml:"name,attr"`
	Content  string `xml:"content,attr"`
	Property string `xml:"property,attr"`
	Refines  string `xml:"refines,attr"`
	Value    string `xml:",chardata"`
}

type opfItem struct {
	ID         string `xml:"id,attr"`
	Href       string `xml:"href,attr"`
	MediaType  string `xml:"media-type,attr"`
	Properties string `xml:"properties,attr"`
}

type opfPackage struct {
	Metadata struct {
		Titles       []dcElem  `xml:"title"`
		Creators     []dcElem  `xml:"creator"`
		Subjects     []dcElem  `xml:"subject"`
		Publishers   []dcElem  `xml:"publisher"`
		Dates        []dcElem  `xml:"date"`
		Languages    []dcElem  `xml:"language"`
		Descriptions []dcElem  `xml:"description"`
		Metas        []opfMeta `xml:"meta"`
	} `xml:"metadata"`
	Items []opfItem `xml:"manifest>item"`
	Guide []struct {
		Type string `xml:"type,attr"`
		Href string `xml:"href,attr"`
	} `xml:"guide>reference"`
}

func parseOPF(data []byte) (*opfPackage, error) {
	var pkg opfPackage
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		// UTF-8 以外の宣言は稀なので、そのまま読む。
		return input, nil
	}
	if err := dec.Decode(&pkg); err != nil {
		return nil, fmt.Errorf("parse OPF: %w", err)
	}
	return &pkg, nil
}

// refinements は EPUB3 の refines="#id" を id → property → 値 にまとめる。
func (p *opfPackage) refinements() map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, m := range p.Metadata.Metas {
		if m.Refines == "" || m.Property == "" {
			continue
		}
		id := strings.TrimPrefix(m.Refines, "#")
		if out[id] == nil {
			out[id] = map[string]string{}
		}
		if _, ok := out[id][m.Property]; !ok {
			out[id][m.Property] = strings.TrimSpace(m.Value)
		}
	}
	return out
}

func (p *opfPackage) metadata() Metadata {
	md := p.Metadata
	ref := p.refinements()
	var m Metadata

	// タイトル: title-type=main を優先、なければ先頭。
	for _, t := range md.Titles {
		if ref[t.ID]["title-type"] == "main" {
			m.Title = t.Value
			break
		}
	}
	if m.Title == "" && len(md.Titles) > 0 {
		m.Title = md.Titles[0].Value
	}

	for _, c := range md.Creators {
		role := c.Role
		if r := ref[c.ID]["role"]; r != "" {
			role = r
		}
		if role != "" && role != "aut" {
			continue
		}
		sortName := c.FileAs
		if s := ref[c.ID]["file-as"]; s != "" {
			sortName = s
		}
		m.Authors = append(m.Authors, Author{Name: c.Value, SortName: sortName})
	}
	// role 指定が aut 以外しかない場合は先頭の creator を著者として扱う。
	if len(m.Authors) == 0 && len(md.Creators) > 0 {
		m.Authors = append(m.Authors, Author{Name: md.Creators[0].Value, SortName: md.Creators[0].FileAs})
	}

	for _, s := range md.Subjects {
		m.Tags = append(m.Tags, s.Value)
	}
	m.Publisher = first(md.Publishers)
	m.Published = first(md.Dates)
	m.Language = first(md.Languages)
	m.Description = first(md.Descriptions)

	// シリーズ: EPUB3 belongs-to-collection → Calibre。
	for _, meta := range md.Metas {
		if meta.Property != "belongs-to-collection" || meta.Refines != "" {
			continue
		}
		r := ref[meta.ID]
		if t := r["collection-type"]; t != "" && t != "series" {
			continue
		}
		m.Series = strings.TrimSpace(meta.Value)
		m.SeriesIndex = parseIndex(r["group-position"])
		break
	}
	if m.Series == "" {
		for _, meta := range md.Metas {
			switch meta.Name {
			case "calibre:series":
				m.Series = meta.Content
			case "calibre:series_index":
				m.SeriesIndex = parseIndex(meta.Content)
			}
		}
	}
	return m
}

func (p *opfPackage) coverHrefs() []string {
	isImage := func(it opfItem) bool { return strings.HasPrefix(it.MediaType, "image/") }
	var out []string
	seen := map[string]bool{}
	add := func(href string) {
		if href == "" || seen[href] {
			return
		}
		seen[href] = true
		out = append(out, href)
	}
	for _, it := range p.Items {
		if isImage(it) && containsWord(it.Properties, "cover-image") {
			add(it.Href)
		}
	}
	for _, meta := range p.Metadata.Metas {
		if meta.Name != "cover" || meta.Content == "" {
			continue
		}
		for _, it := range p.Items {
			if it.ID == meta.Content && isImage(it) {
				add(it.Href)
			}
		}
	}
	for _, it := range p.Items {
		if isImage(it) && (strings.Contains(strings.ToLower(it.ID), "cover") || strings.Contains(strings.ToLower(it.Href), "cover")) {
			add(it.Href)
		}
	}
	for _, it := range p.Items {
		if isImage(it) {
			add(it.Href)
		}
	}
	return out
}

func first(es []dcElem) string {
	for _, e := range es {
		if v := strings.TrimSpace(e.Value); v != "" {
			return v
		}
	}
	return ""
}

func parseIndex(s string) *float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil {
		return nil
	}
	return &f
}

func containsWord(s, w string) bool {
	for _, f := range strings.Fields(s) {
		if f == w {
			return true
		}
	}
	return false
}
