package meta

import (
	"encoding/xml"
	"path"
	"strings"
)

// pages は固定レイアウトまたは画像のみの EPUB から spine 順のページ画像一覧を抽出する。
// リフロー (文章の本) と判定した場合は nil を返す。
func (a *epubArchive) pages() []Page {
	pkg := a.pkg
	if len(pkg.Spine) == 0 {
		return nil
	}
	fixed := pkg.isFixedLayout()
	byID := make(map[string]opfItem, len(pkg.Items))
	mediaByPath := make(map[string]string, len(pkg.Items))
	for _, it := range pkg.Items {
		byID[it.ID] = it
		mediaByPath[strings.ToLower(resolveHref(a.baseDir(), it.Href))] = it.MediaType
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
		if isRasterImageMIME(it.MediaType) {
			if f := a.lookup(resolveHref(a.baseDir(), it.Href)); f != nil {
				pages = append(pages, Page{EntryPath: f.Name, MediaType: it.MediaType})
			}
			continue
		}
		images, hasText := a.documentImages(it, mediaByPath)
		// 固定レイアウトの指定がない本は、全ページが画像だけで構成されている場合に限りページ配信の対象にする。
		if !fixed && (hasText || len(images) == 0) {
			return nil
		}
		pages = append(pages, images...)
	}
	return pages
}

// documentImages は spine の 1 文書 (XHTML / SVG) が参照する画像を文書順に返し、本文テキストの有無も判定する。
// 文書として読めない項目では何も返さない。
func (a *epubArchive) documentImages(it opfItem, mediaByPath map[string]string) (images []Page, hasText bool) {
	if !isXHTMLItem(it) {
		return nil, false
	}
	f := a.lookup(resolveHref(a.baseDir(), it.Href))
	if f == nil {
		return nil, false
	}
	data, err := readEntry(f)
	if err != nil {
		return nil, false
	}
	hrefs, hasText := extractXHTMLImages(data)
	seen := map[string]bool{}
	for _, href := range hrefs {
		img := a.lookup(resolveHref(path.Dir(f.Name), href))
		if img == nil || seen[img.Name] {
			continue
		}
		mime := mediaByPath[strings.ToLower(img.Name)]
		if mime == "" {
			mime = imageMIMEByExt(img.Name)
		}
		if !isRasterImageMIME(mime) {
			continue
		}
		seen[img.Name] = true
		images = append(images, Page{EntryPath: img.Name, MediaType: mime})
	}
	return images, hasText
}

func isXHTMLItem(it opfItem) bool {
	switch it.MediaType {
	case "application/xhtml+xml", "text/html", mimeSVG:
		return true
	}
	switch strings.ToLower(path.Ext(it.Href)) {
	case ".xhtml", ".html", ".htm", ".svg":
		return true
	}
	return false
}

// extractXHTMLImages は XHTML/SVG から <img> / <image> の参照先を文書順に抽出し、
// body 内に空白以外のテキストがあるかも判定する。
func extractXHTMLImages(data []byte) (hrefs []string, hasBodyText bool) {
	dec := newLenientDecoder(data)
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity
	inBody := 0
	skipDepth := 0
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch strings.ToLower(t.Name.Local) {
			case "body":
				inBody++
			case "head", "title", "style", "script", "desc":
				skipDepth++
			case "img":
				hrefs = append(hrefs, attrValues(t, "src")...)
			case "image":
				hrefs = append(hrefs, attrValues(t, "href")...)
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

// attrValues は名前空間と大文字小文字を無視して、name 属性の空でない値を返す。
func attrValues(el xml.StartElement, name string) []string {
	var out []string
	for _, a := range el.Attr {
		if v := strings.TrimSpace(a.Value); v != "" && strings.EqualFold(a.Name.Local, name) {
			out = append(out, v)
		}
	}
	return out
}
