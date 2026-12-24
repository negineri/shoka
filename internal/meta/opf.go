package meta

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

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

// newLenientDecoder は仕様から多少外れた XML / XHTML も読めるデコーダを返す。
func newLenientDecoder(data []byte) *xml.Decoder {
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = false
	dec.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) {
		// UTF-8 以外の宣言は稀なので、そのまま読む。
		return input, nil
	}
	return dec
}

func parseOPF(data []byte) (*opfPackage, error) {
	var pkg opfPackage
	if err := newLenientDecoder(data).Decode(&pkg); err != nil {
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
		if isImage(it) && slices.Contains(strings.Fields(it.Properties), "cover-image") {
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
		if slices.Contains(strings.Fields(ref.Properties), "rendition:layout-pre-paginated") {
			return true
		}
	}
	return false
}
