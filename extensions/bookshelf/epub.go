package main

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"sort"
	"strings"
	"unicode/utf8"
)

// maxEntry: a file inside an epub larger than this is not read (a guard against zip bombs).
const maxEntry = 32 << 20

type epubFile struct {
	zr    *zip.Reader
	files map[string]*zip.File
}

func (e *epubFile) read(name string) ([]byte, error) {
	f, ok := e.files[name]
	if !ok {
		// some packages differ in case or URL-encoding
		if dec, err := url.PathUnescape(name); err == nil {
			f, ok = e.files[dec]
		}
		if !ok {
			return nil, fmt.Errorf("no %s in the epub", name)
		}
	}
	if f.UncompressedSize64 > maxEntry {
		return nil, fmt.Errorf("%s is too large", name)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, maxEntry))
}

type opfPackage struct {
	Metadata struct {
		Titles   []string `xml:"title"`
		Creators []string `xml:"creator"`
	} `xml:"metadata"`
	Manifest []struct {
		ID         string `xml:"id,attr"`
		Href       string `xml:"href,attr"`
		MediaType  string `xml:"media-type,attr"`
		Properties string `xml:"properties,attr"`
	} `xml:"manifest>item"`
	Spine struct {
		Toc   string `xml:"toc,attr"`
		Items []struct {
			IDRef  string `xml:"idref,attr"`
			Linear string `xml:"linear,attr"`
		} `xml:"itemref"`
	} `xml:"spine"`
}

// tocEntry is a table-of-contents entry: its title and where it points (a file in the package, and an anchor).
type tocEntry struct {
	Title, File, Fragment string
}

// EpubMeta reads only an epub's title and author (for listing the shelf).
func EpubMeta(r io.ReaderAt, size int64) (title, author string, err error) {
	_, opf, _, err := openEpub(r, size)
	if err != nil {
		return "", "", err
	}
	return first(opf.Metadata.Titles), first(opf.Metadata.Creators), nil
}

func first(s []string) string {
	for _, v := range s {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func openEpub(r io.ReaderAt, size int64) (*epubFile, *opfPackage, string, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, nil, "", fmt.Errorf("not a valid epub (zip): %w", err)
	}
	e := &epubFile{zr: zr, files: map[string]*zip.File{}}
	for _, f := range zr.File {
		e.files[f.Name] = f
	}
	raw, err := e.read("META-INF/container.xml")
	if err != nil {
		return nil, nil, "", err
	}
	var container struct {
		Rootfiles []struct {
			FullPath string `xml:"full-path,attr"`
		} `xml:"rootfiles>rootfile"`
	}
	if err := xml.Unmarshal(raw, &container); err != nil || len(container.Rootfiles) == 0 {
		return nil, nil, "", errors.New("cannot read the epub's container.xml")
	}
	opfPath := container.Rootfiles[0].FullPath
	raw, err = e.read(opfPath)
	if err != nil {
		return nil, nil, "", err
	}
	var opf opfPackage
	if err := newDecoder(raw).Decode(&opf); err != nil {
		return nil, nil, "", fmt.Errorf("cannot read the epub's OPF: %w", err)
	}
	return e, &opf, opfPath, nil
}

// ParseEPUB reads an epub: its spine as text, cut into chapters where the table of contents points.
func ParseEPUB(r io.ReaderAt, size int64) (*Book, error) {
	e, opf, opfPath, err := openEpub(r, size)
	if err != nil {
		return nil, err
	}
	base := path.Dir(opfPath)
	byID := map[string]int{}
	for i, it := range opf.Manifest {
		byID[it.ID] = i
	}

	// the table of contents: EPUB 3's nav document, else EPUB 2's NCX
	var toc []tocEntry
	for _, it := range opf.Manifest {
		if strings.Contains(" "+it.Properties+" ", " nav ") {
			toc = readNav(e, resolve(base, it.Href))
			break
		}
	}
	if len(toc) == 0 {
		ncx := opf.Spine.Toc
		for _, it := range opf.Manifest {
			if it.ID == ncx || (ncx == "" && it.MediaType == "application/x-dtbncx+xml") {
				toc = readNCX(e, resolve(base, it.Href))
				break
			}
		}
	}

	// the spine as one run of paragraphs, remembering where each file and anchor starts
	var paras []string
	fileStart := map[string]int{}
	anchors := map[string]int{} // file#id → paragraph index
	var docTitles []struct {
		para  int
		title string
	}
	for _, ref := range opf.Spine.Items {
		i, ok := byID[ref.IDRef]
		if !ok || ref.Linear == "no" {
			continue
		}
		it := opf.Manifest[i]
		if !strings.Contains(it.MediaType, "html") {
			continue
		}
		file := resolve(base, it.Href)
		raw, err := e.read(file)
		if err != nil {
			continue
		}
		doc := htmlText(raw)
		fileStart[file] = len(paras)
		for id, p := range doc.Anchors {
			anchors[file+"#"+id] = len(paras) + p
		}
		if doc.Heading != "" {
			docTitles = append(docTitles, struct {
				para  int
				title string
			}{len(paras), doc.Heading})
		}
		paras = append(paras, doc.Paragraphs...)
	}
	if len(paras) == 0 {
		return nil, errors.New("no readable text in the epub")
	}

	// chapter starts: from the table of contents, else every file with a heading
	type start struct {
		para  int
		title string
	}
	var starts []start
	for _, t := range toc {
		p, ok := fileStart[t.File]
		if !ok {
			continue
		}
		if t.Fragment != "" {
			if a, ok := anchors[t.File+"#"+t.Fragment]; ok {
				p = a
			}
		}
		starts = append(starts, start{p, t.Title})
	}
	if len(starts) == 0 {
		for _, d := range docTitles {
			starts = append(starts, start{d.para, d.title})
		}
	}
	sort.SliceStable(starts, func(i, j int) bool { return starts[i].para < starts[j].para })
	// one chapter per start; entries pointing at the same place keep the first title
	var uniq []start
	for _, s := range starts {
		if s.para >= len(paras) {
			continue
		}
		if len(uniq) > 0 && uniq[len(uniq)-1].para == s.para {
			continue
		}
		uniq = append(uniq, s)
	}

	b := &Book{Title: first(opf.Metadata.Titles), Author: first(opf.Metadata.Creators), Format: "epub"}
	if len(uniq) == 0 {
		b.Chapters = chunk(paras)
		return b, nil
	}
	if uniq[0].para > 0 && hasText(paras[:uniq[0].para]) {
		b.Chapters = append(b.Chapters, Chapter{Title: "开头", Paragraphs: paras[:uniq[0].para]})
	}
	for k, s := range uniq {
		end := len(paras)
		if k+1 < len(uniq) {
			end = uniq[k+1].para
		}
		title := strings.TrimSpace(s.title)
		if title == "" {
			title = fmt.Sprintf("第 %d 节", k+1)
		}
		body := paras[s.para:end]
		if len(body) > 1 && body[0] == title { // the chapter's own heading, already its title
			body = body[1:]
		}
		b.Chapters = append(b.Chapters, Chapter{Title: title, Paragraphs: body})
	}
	return b, nil
}

func hasText(p []string) bool {
	n := 0
	for _, s := range p {
		n += utf8.RuneCountInString(s)
	}
	return n > 0
}

// resolve is href (relative to dir, maybe URL-encoded) as a path in the package.
func resolve(dir, href string) string {
	if u, err := url.Parse(href); err == nil {
		href = u.Path
	}
	if dir == "." || dir == "" {
		return path.Clean(href)
	}
	return path.Clean(path.Join(dir, href))
}

func splitHref(dir, href string) (file, fragment string) {
	h, frag, _ := strings.Cut(href, "#")
	if h == "" {
		return "", frag
	}
	return resolve(dir, h), frag
}

// newDecoder reads XML leniently (HTML entities, unknown charsets read as UTF-8). It does not auto-close HTML's void
// elements: OPF files have <meta>…</meta>; htmlDecoder is for XHTML that turns out not to be well-formed.
func newDecoder(raw []byte) *xml.Decoder {
	d := xml.NewDecoder(bytes.NewReader(raw))
	d.Strict = false
	d.Entity = xml.HTMLEntity
	d.CharsetReader = func(_ string, in io.Reader) (io.Reader, error) { return in, nil }
	return d
}

func htmlDecoder(raw []byte) *xml.Decoder {
	d := newDecoder(raw)
	d.AutoClose = xml.HTMLAutoClose
	return d
}

// tokens is every token of an (X)HTML document: read as XML, and again as HTML (void elements left open) when that
// stops early on a syntax error, whichever reads further.
func tokens(raw []byte) []xml.Token {
	read := func(d *xml.Decoder) ([]xml.Token, bool) {
		var out []xml.Token
		for {
			tok, err := d.Token()
			if err == io.EOF {
				return out, true
			}
			if err != nil {
				return out, false
			}
			out = append(out, xml.CopyToken(tok))
		}
	}
	toks, ok := read(newDecoder(raw))
	if ok {
		return toks
	}
	if html, _ := read(htmlDecoder(raw)); len(html) > len(toks) {
		return html
	}
	return toks
}

// readNav reads an EPUB 3 nav document's toc.
func readNav(e *epubFile, file string) []tocEntry {
	raw, err := e.read(file)
	if err != nil {
		return nil
	}
	dir := path.Dir(file)
	var out []tocEntry
	inTOC, depth := false, 0
	var cur *tocEntry
	var text strings.Builder
	for _, tok := range tokens(raw) {
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "nav" {
				if inTOC {
					depth++
				} else if attr(t, "type") == "toc" {
					inTOC, depth = true, 0
				}
			}
			if inTOC && t.Name.Local == "a" {
				f, frag := splitHref(dir, attr(t, "href"))
				cur = &tocEntry{File: f, Fragment: frag}
				text.Reset()
			}
		case xml.CharData:
			if cur != nil {
				text.Write(t)
			}
		case xml.EndElement:
			if t.Name.Local == "a" && cur != nil {
				cur.Title = cleanParagraph(text.String())
				if cur.File != "" {
					out = append(out, *cur)
				}
				cur = nil
			}
			if t.Name.Local == "nav" && inTOC {
				if depth == 0 {
					return out
				}
				depth--
			}
		}
	}
	return out
}

// readNCX reads an EPUB 2 NCX's navPoints, in document order.
func readNCX(e *epubFile, file string) []tocEntry {
	raw, err := e.read(file)
	if err != nil {
		return nil
	}
	dir := path.Dir(file)
	d := newDecoder(raw)
	var out []tocEntry
	var title string
	inLabel := false
	var text strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "navLabel":
				inLabel = true
				text.Reset()
			case "content":
				f, frag := splitHref(dir, attr(t, "src"))
				if f != "" {
					out = append(out, tocEntry{Title: title, File: f, Fragment: frag})
				}
			}
		case xml.CharData:
			if inLabel {
				text.Write(t)
			}
		case xml.EndElement:
			if t.Name.Local == "navLabel" {
				inLabel = false
				title = cleanParagraph(text.String())
			}
		}
	}
	return out
}

func attr(t xml.StartElement, local string) string {
	for _, a := range t.Attr {
		if a.Name.Local == local {
			return a.Value
		}
	}
	return ""
}

// htmlDoc is an (X)HTML file as text.
type htmlDoc struct {
	Paragraphs []string
	Anchors    map[string]int // element id → the paragraph it starts in
	Heading    string         // the first h1–h3
}

var blockTags = map[string]bool{
	"p": true, "div": true, "br": true, "li": true, "tr": true, "td": true, "th": true, "h1": true, "h2": true,
	"h3": true, "h4": true, "h5": true, "h6": true, "blockquote": true, "pre": true, "hr": true, "section": true,
	"article": true, "dd": true, "dt": true, "figcaption": true, "header": true, "footer": true, "aside": true, "body": true,
}

var skipTags = map[string]bool{"head": true, "script": true, "style": true, "title": true, "svg": true}

// htmlText turns an (X)HTML document into paragraphs.
func htmlText(raw []byte) htmlDoc {
	doc := htmlDoc{Anchors: map[string]int{}}
	var cur strings.Builder
	skip := 0
	heading := 0
	var head strings.Builder
	end := func() {
		if p := cleanParagraph(cur.String()); p != "" {
			doc.Paragraphs = append(doc.Paragraphs, p)
		}
		cur.Reset()
	}
	for _, tok := range tokens(raw) {
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if skipTags[name] {
				skip++
				continue
			}
			if blockTags[name] {
				end()
			}
			if id := attr(t, "id"); id != "" {
				if _, seen := doc.Anchors[id]; !seen {
					doc.Anchors[id] = len(doc.Paragraphs)
				}
			}
			if doc.Heading == "" && (name == "h1" || name == "h2" || name == "h3") {
				heading++
				head.Reset()
			}
			if name == "img" && skip == 0 {
				if alt := strings.TrimSpace(attr(t, "alt")); alt != "" && !strings.EqualFold(alt, "cover") {
					cur.WriteString("［图：" + alt + "］")
				}
			}
		case xml.EndElement:
			name := strings.ToLower(t.Name.Local)
			if skipTags[name] {
				if skip > 0 {
					skip--
				}
				continue
			}
			if heading > 0 && (name == "h1" || name == "h2" || name == "h3") {
				heading--
				if heading == 0 && doc.Heading == "" {
					doc.Heading = cleanParagraph(head.String())
				}
			}
			if blockTags[name] {
				end()
			}
		case xml.CharData:
			if skip > 0 {
				continue
			}
			cur.Write(t)
			if heading > 0 {
				head.Write(t)
			}
		}
	}
	end()
	return doc
}
