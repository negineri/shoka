// Package meta は EPUB / PDF から書誌情報と表紙画像を抽出する。
// 入力はファイルシステムに依存しない (io.ReaderAt やローカル一時ファイル) ため単体でテストできる。
package meta

import (
	"path"
	"strings"
)

// Author は著者名と並べ替え用の名前。
type Author struct {
	Name     string
	SortName string
}

// Metadata は抽出した書誌情報。
type Metadata struct {
	Title   string
	Authors []Author
	// Contributors は著者 (role=aut) 以外の作成者 (イラスト・翻訳など)。検索用にのみ使う。
	Contributors []Author
	Tags         []string
	Language     string
	Publisher    string
	Published    string
	Description  string
	Series       string
	SeriesIndex  *float64
}

// Page は EPUB 内の 1 ページ分の画像エントリ情報。
type Page struct {
	EntryPath string
	MediaType string
}

// Book は抽出結果。Cover は画像ファイルのバイト列 (未検出なら nil)。
// PageCount が 0 より大きい書籍は OPDS PSE によるページ単位の配信対象になる。
type Book struct {
	Metadata
	Cover     []byte
	PageCount int
	Pages     []Page
}

// MIME types.
const (
	MIMEEPUB = "application/epub+zip"
	MIMEPDF  = "application/pdf"
)

// MIMEFor は拡張子から対応する MIME type を返す。対象外なら空文字。
func MIMEFor(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".epub":
		return MIMEEPUB
	case ".pdf":
		return MIMEPDF
	}
	return ""
}

// TitleFromFilename はファイル名 (拡張子を除く) をタイトルとして返す。
func TitleFromFilename(name string) string {
	base := path.Base(strings.ReplaceAll(name, `\`, "/"))
	return strings.TrimSpace(strings.TrimSuffix(base, path.Ext(base)))
}

// Normalize は欠けた値を補い、重複や空白を整理する。
func (m *Metadata) Normalize(filename string) {
	m.Title = cleanSpace(m.Title)
	if m.Title == "" {
		m.Title = TitleFromFilename(filename)
	}
	seen := map[string]bool{}
	authors := m.Authors[:0]
	for _, a := range m.Authors {
		a.Name = cleanSpace(a.Name)
		a.SortName = cleanSpace(a.SortName)
		if a.Name == "" || seen[a.Name] {
			continue
		}
		seen[a.Name] = true
		if a.SortName == "" {
			a.SortName = a.Name
		}
		authors = append(authors, a)
	}
	m.Authors = authors
	contributors := m.Contributors[:0]
	for _, a := range m.Contributors {
		a.Name = cleanSpace(a.Name)
		a.SortName = cleanSpace(a.SortName)
		if a.Name == "" || seen[a.Name] {
			continue
		}
		seen[a.Name] = true
		contributors = append(contributors, a)
	}
	m.Contributors = contributors
	seen = map[string]bool{}
	tags := m.Tags[:0]
	for _, t := range m.Tags {
		t = cleanSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		tags = append(tags, t)
	}
	m.Tags = tags
	m.Series = cleanSpace(m.Series)
	if m.Series == "" {
		m.SeriesIndex = nil
	}
	m.Language = cleanSpace(m.Language)
	m.Publisher = cleanSpace(m.Publisher)
	m.Published = cleanSpace(m.Published)
	m.Description = strings.TrimSpace(m.Description)
}

// SortKey はタイトル・著者の並べ替えキーを作る。
func SortKey(s string) string {
	return strings.ToLower(cleanSpace(s))
}

func cleanSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
