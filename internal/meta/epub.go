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

// ParseEPUB は EPUB を解析する。r は EPUB 全体を指す ReaderAt。
func ParseEPUB(r io.ReaderAt, size int64, filename string) (*Book, error) {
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

	book := &Book{Metadata: pkg.metadata()}
	book.Normalize(filename)

	opfDir := path.Dir(opfPath)
	if href := pkg.coverHref(); href != "" {
		if f := lookup(resolveHref(opfDir, href)); f != nil {
			if data, err := readEntry(f); err == nil {
				book.Cover = data
			}
		}
	}
	if pages := extractEPUBPages(pkg, opfDir, lookup); len(pages) > 0 {
		book.Pages = pages
		book.PageCount = len(pages)
	}
	return book, nil
}

// ExtractEPUBPage は EPUB 内の指定エントリ (画像) だけを読み出す。
// archive/zip の ReaderAt により中央ディレクトリと対象エントリだけを Range 読みする。
func ExtractEPUBPage(r io.ReaderAt, size int64, entryPath string) ([]byte, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("open zip: %w", err)
	}
	var fallback *zip.File
	for _, f := range zr.File {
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

func (p *opfPackage) coverHref() string {
	isImage := func(it opfItem) bool { return strings.HasPrefix(it.MediaType, "image/") }
	for _, it := range p.Items {
		if isImage(it) && containsWord(it.Properties, "cover-image") {
			return it.Href
		}
	}
	for _, meta := range p.Metadata.Metas {
		if meta.Name != "cover" || meta.Content == "" {
			continue
		}
		for _, it := range p.Items {
			if it.ID == meta.Content && isImage(it) {
				return it.Href
			}
		}
	}
	for _, it := range p.Items {
		if isImage(it) && (strings.Contains(strings.ToLower(it.ID), "cover") || strings.Contains(strings.ToLower(it.Href), "cover")) {
			return it.Href
		}
	}
	for _, it := range p.Items {
		if isImage(it) {
			return it.Href
		}
	}
	return ""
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
