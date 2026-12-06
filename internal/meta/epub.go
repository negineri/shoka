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

// MaxEPUBEntrySize は EPUB 内の 1 エントリ (表紙・ページ画像・OPF 等) として読み込む上限。
var MaxEPUBEntrySize int64 = 128 << 20 // 128 MiB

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
	if pages := extractEPUBPages(arc.pkg, base, arc.lookup); len(pages) > 0 {
		book.Pages = pages
		book.PageCount = len(pages)
	}
	return book, nil
}

// ExtractEPUBPage は EPUB 内の指定エントリ (画像) だけを読み出す。
// archive/zip の ReaderAt により中央ディレクトリと対象エントリだけを Range 読みする。
func ExtractEPUBPage(r io.ReaderAt, size int64, entryPath string) ([]byte, error) {
	entries, err := OpenEPUBEntries(r, size)
	if err != nil {
		return nil, err
	}
	return entries.Read(entryPath)
}

// EPUBEntries は中央ディレクトリを読み込み済みの EPUB。複数エントリを続けて読み出すときに使う。
type EPUBEntries struct {
	zr *zip.Reader
}

// OpenEPUBEntries は EPUB の中央ディレクトリだけを読み込む。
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
	limit := MaxEPUBEntrySize
	if limit <= 0 {
		limit = 128 << 20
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

type opfItemref struct {
	IDRef      string `xml:"idref,attr"`
	Linear     string `xml:"linear,attr"`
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
	Items []opfItem    `xml:"manifest>item"`
	Spine []opfItemref `xml:"spine>itemref"`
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
		sortName := c.FileAs
		if s := ref[c.ID]["file-as"]; s != "" {
			sortName = s
		}
		a := Author{Name: c.Value, SortName: sortName}
		if role != "" && role != "aut" {
			m.Contributors = append(m.Contributors, a)
			continue
		}
		m.Authors = append(m.Authors, a)
	}
	// role 指定が aut 以外しかない場合は先頭の creator を著者として扱う。
	if len(m.Authors) == 0 && len(m.Contributors) > 0 {
		m.Authors = append(m.Authors, m.Contributors[0])
		m.Contributors = m.Contributors[1:]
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

func (p *opfPackage) isFixedLayout() bool {
	for _, m := range p.Metadata.Metas {
		if m.Property == "rendition:layout" && m.Refines == "" && strings.TrimSpace(m.Value) == "pre-paginated" {
			return true
		}
		if strings.EqualFold(m.Name, "fixed-layout") && strings.EqualFold(strings.TrimSpace(m.Content), "true") {
			return true
		}
	}
	for _, ref := range p.Spine {
		if containsWord(ref.Properties, "rendition:layout-pre-paginated") {
			return true
		}
	}
	return false
}

// extractEPUBPages は固定レイアウトまたは画像のみの EPUB から spine 順のページ画像一覧を抽出する。
// リフロー (文章の本) と判定した場合は nil を返す。
func extractEPUBPages(pkg *opfPackage, opfDir string, lookup func(string) *zip.File) []Page {
	if len(pkg.Spine) == 0 {
		return nil
	}
	fixed := pkg.isFixedLayout()
	byID := make(map[string]opfItem, len(pkg.Items))
	mediaByPath := make(map[string]string, len(pkg.Items))
	for _, it := range pkg.Items {
		byID[it.ID] = it
		resolved := resolveHref(opfDir, it.Href)
		mediaByPath[strings.ToLower(resolved)] = it.MediaType
	}

	var pages []Page
	for _, ref := range pkg.Spine {
		if strings.EqualFold(ref.Linear, "no") {
			continue
		}
		it, ok := byID[ref.IDRef]
		if !ok {
			continue
		}
		itemPath := resolveHref(opfDir, it.Href)
		if isRasterImageMIME(it.MediaType) {
			if f := lookup(itemPath); f != nil {
				pages = append(pages, Page{EntryPath: f.Name, MediaType: it.MediaType})
			}
			continue
		}
		if !isXHTMLItem(it) {
			if !fixed {
				return nil
			}
			continue
		}
		f := lookup(itemPath)
		if f == nil {
			if !fixed {
				return nil
			}
			continue
		}
		data, err := readEntry(f)
		if err != nil {
			if !fixed {
				return nil
			}
			continue
		}
		hrefs, hasText := extractXHTMLImages(data)
		if !fixed && hasText {
			return nil
		}
		added := 0
		seenInPage := map[string]bool{}
		baseDir := path.Dir(f.Name)
		for _, href := range hrefs {
			resolved := resolveHref(baseDir, href)
			imgFile := lookup(resolved)
			if imgFile == nil || seenInPage[imgFile.Name] {
				continue
			}
			mime := mediaByPath[strings.ToLower(imgFile.Name)]
			if mime == "" {
				mime = imageMIMEByExt(imgFile.Name)
			}
			if !isRasterImageMIME(mime) {
				continue
			}
			seenInPage[imgFile.Name] = true
			pages = append(pages, Page{EntryPath: imgFile.Name, MediaType: mime})
			added++
		}
		if !fixed && added == 0 {
			return nil
		}
	}
	return pages
}

func isRasterImageMIME(mime string) bool {
	return strings.HasPrefix(mime, "image/") && mime != "image/svg+xml"
}

func isXHTMLItem(it opfItem) bool {
	switch it.MediaType {
	case "application/xhtml+xml", "text/html", "image/svg+xml":
		return true
	}
	switch strings.ToLower(path.Ext(it.Href)) {
	case ".xhtml", ".html", ".htm", ".svg":
		return true
	}
	return false
}

func imageMIMEByExt(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".jxl":
		return "image/jxl"
	case ".avif":
		return "image/avif"
	}
	return ""
}

// extractXHTMLImages は XHTML/SVG から <img> / <image> の参照先を文書順に抽出し、
// body 内に空白以外のテキストがあるかも判定する。
func extractXHTMLImages(data []byte) (hrefs []string, hasBodyText bool) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity
	dec.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		return input, nil
	}
	inBody := 0
	skipDepth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			switch name {
			case "body":
				inBody++
			case "head", "title", "style", "script", "desc":
				skipDepth++
			case "img":
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Local, "src") && strings.TrimSpace(a.Value) != "" {
						hrefs = append(hrefs, strings.TrimSpace(a.Value))
					}
				}
			case "image":
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Local, "href") && strings.TrimSpace(a.Value) != "" {
						hrefs = append(hrefs, strings.TrimSpace(a.Value))
					}
				}
			}
		case xml.EndElement:
			switch strings.ToLower(t.Name.Local) {
			case "body":
				if inBody > 0 {
					inBody--
				}
			case "head", "title", "style", "script", "desc":
				if skipDepth > 0 {
					skipDepth--
				}
			}
		case xml.CharData:
			if inBody > 0 && skipDepth == 0 && strings.TrimSpace(string(t)) != "" {
				hasBodyText = true
			}
		}
	}
	return hrefs, hasBodyText
}
