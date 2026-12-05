// Package opds は OPDS 1.2 (Atom) カタログを生成・配信する。
package opds

import (
	"encoding/xml"
	"time"
)

// MIME types used in OPDS.
const (
	TypeNavigation  = "application/atom+xml;profile=opds-catalog;kind=navigation"
	TypeAcquisition = "application/atom+xml;profile=opds-catalog;kind=acquisition"
	TypeOpenSearch  = "application/opensearchdescription+xml"
	TypeAtomEntry   = "application/atom+xml;type=entry;profile=opds-catalog"
)

// Link relations.
const (
	RelAcquisition = "http://opds-spec.org/acquisition"
	RelImage       = "http://opds-spec.org/image"
	RelThumbnail   = "http://opds-spec.org/image/thumbnail"
	RelSortNew     = "http://opds-spec.org/sort/new"
	RelStream      = "http://vaemendis.net/opds-pse/stream"
)

// Feed は Atom feed。
type Feed struct {
	XMLName      xml.Name `xml:"feed"`
	Xmlns        string   `xml:"xmlns,attr"`
	XmlnsDC      string   `xml:"xmlns:dc,attr"`
	XmlnsOPDS    string   `xml:"xmlns:opds,attr"`
	XmlnsOS      string   `xml:"xmlns:opensearch,attr"`
	XmlnsThr     string   `xml:"xmlns:thr,attr"`
	XmlnsPSE     string   `xml:"xmlns:pse,attr"`
	ID           string   `xml:"id"`
	Title        string   `xml:"title"`
	Updated      string   `xml:"updated"`
	Author       *Person  `xml:"author,omitempty"`
	TotalResults *int     `xml:"opensearch:totalResults,omitempty"`
	ItemsPerPage *int     `xml:"opensearch:itemsPerPage,omitempty"`
	StartIndex   *int     `xml:"opensearch:startIndex,omitempty"`
	Links        []Link   `xml:"link"`
	Entries      []Entry  `xml:"entry"`
}

// NewFeed は名前空間を設定した Feed を作る。
func NewFeed(id, title string, updated time.Time) *Feed {
	return &Feed{
		Xmlns:     "http://www.w3.org/2005/Atom",
		XmlnsDC:   "http://purl.org/dc/terms/",
		XmlnsOPDS: "http://opds-spec.org/2010/catalog",
		XmlnsOS:   "http://a9.com/-/spec/opensearch/1.1/",
		XmlnsThr:  "http://purl.org/syndication/thread/1.0",
		XmlnsPSE:  "http://vaemendis.net/opds-pse/ns",
		ID:        id,
		Title:     title,
		Updated:   updated.UTC().Format(time.RFC3339),
	}
}

// Person は Atom の author。
type Person struct {
	Name string `xml:"name"`
	URI  string `xml:"uri,omitempty"`
}

// Link は Atom link。
type Link struct {
	Rel             string `xml:"rel,attr,omitempty"`
	Href            string `xml:"href,attr"`
	Type            string `xml:"type,attr,omitempty"`
	Title           string `xml:"title,attr,omitempty"`
	Length          int64  `xml:"length,attr,omitempty"`
	Count           int    `xml:"thr:count,attr,omitempty"`
	PSECount        int    `xml:"pse:count,attr,omitempty"`
	PSELastRead     int    `xml:"pse:lastRead,attr,omitempty"`
	PSELastReadDate string `xml:"pse:lastReadDate,attr,omitempty"`
}

// Category は Atom category。
type Category struct {
	Term  string `xml:"term,attr"`
	Label string `xml:"label,attr,omitempty"`
}

// Text は type 属性付きのテキスト要素。
type Text struct {
	Type  string `xml:"type,attr,omitempty"`
	Value string `xml:",chardata"`
}

// Entry は Atom entry。
type Entry struct {
	ID         string     `xml:"id"`
	Title      string     `xml:"title"`
	Updated    string     `xml:"updated"`
	Authors    []Person   `xml:"author,omitempty"`
	Language   string     `xml:"dc:language,omitempty"`
	Publisher  string     `xml:"dc:publisher,omitempty"`
	Issued     string     `xml:"dc:issued,omitempty"`
	Categories []Category `xml:"category,omitempty"`
	Summary    *Text      `xml:"summary,omitempty"`
	Content    *Text      `xml:"content,omitempty"`
	Links      []Link     `xml:"link"`
}

// OpenSearchDescription は OpenSearch 記述文書。
type OpenSearchDescription struct {
	XMLName        xml.Name `xml:"OpenSearchDescription"`
	Xmlns          string   `xml:"xmlns,attr"`
	ShortName      string   `xml:"ShortName"`
	Description    string   `xml:"Description"`
	InputEncoding  string   `xml:"InputEncoding"`
	OutputEncoding string   `xml:"OutputEncoding"`
	URL            struct {
		Type     string `xml:"type,attr"`
		Template string `xml:"template,attr"`
	} `xml:"Url"`
}
