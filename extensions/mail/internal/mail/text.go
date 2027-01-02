package mail

import (
	"bufio"
	"bytes"
	"html"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	gomessage "github.com/emersion/go-message"
)

// Snippet renders the header and fetched body prefix. A cut at the fetch
// limit may split a character, an HTML reference or an encoding escape.
func Snippet(header, body []byte, cut bool, maxRunes int) string {
	if len(body) == 0 {
		return ""
	}
	if cut {
		body = dropSplitQPEscape(body)
	}
	e, err := gomessage.Read(io.MultiReader(bytes.NewReader(header), bytes.NewReader(body)))
	if e == nil && len(header) != 0 {
		// Only a failed header parse justifies trying a self-contained body.
		// An empty result from a valid multipart is not a parse failure.
		e, err = gomessage.Read(bytes.NewReader(body))
	}
	if e == nil {
		// The IMAP sections are separate. Even if the header is missing or
		// malformed we know where the body starts.
		e, err = gomessage.New(gomessage.Header{}, bytes.NewReader(body))
	}
	if err != nil && !gomessage.IsUnknownCharset(err) {
		return ""
	}
	scanLeft := maxBodyBytes
	text := textFromEntity(e, 0, cut, &scanLeft)
	if cut {
		text = dropSplitRune(text)
	}
	return previewText(text, maxRunes)
}

// previewText is s on one line, white space collapsed, cut to at most n Unicode characters. It stops reading s once it
// has more than n*utf8.UTFMax bytes, which always hold more than n characters.
func previewText(s string, n int) string {
	var b strings.Builder
	for field := range strings.FieldsSeq(s) {
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(field)
		if b.Len() > n*utf8.UTFMax {
			break
		}
	}
	return TruncateRunes(b.String(), n)
}

// dropSplitQPEscape drops a quoted-printable escape cut after its first hex digit ("=E"), which the decoder would pass
// through as the literal text "=E". In a body in another encoding those two bytes are only text at the cut.
func dropSplitQPEscape(b []byte) []byte {
	if n := len(b); n >= 2 && b[n-2] == '=' && strings.IndexByte("0123456789ABCDEFabcdef", b[n-1]) >= 0 {
		return b[:n-2]
	}
	return b
}

// dropSplitRune drops what a byte cut leaves of the last character: the U+FFFD a charset decoder (GBK, Shift_JIS)
// writes for a lead byte without its trail byte, the U+FFFD and ASCII digit (and U+FFFD) GB18030 writes for the first
// two (three) bytes of a four-byte character, or the at most utf8.UTFMax-1 bytes of an incomplete UTF-8 sequence.
func dropSplitRune(s string) string {
	const bad = string(utf8.RuneError)
	t, lone := strings.CutSuffix(s, bad)
	if n := len(t) - 1; n >= len(bad) && '0' <= t[n] && t[n] <= '9' && strings.HasSuffix(t[:n], bad) {
		return t[:n-len(bad)]
	}
	if lone {
		return t
	}
	for range utf8.UTFMax - 1 {
		if r, size := utf8.DecodeLastRuneInString(s); r != utf8.RuneError || size != 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return s
}

// splitReference is the start of an HTML character reference at the end of a text: its "&" and what of the name or
// number follows, without the ";" that would end it.
var splitReference = regexp.MustCompile(`&(?:#[0-9]{0,7}|#[xX][0-9a-fA-F]{0,6}|[A-Za-z][A-Za-z0-9]{0,31})?$`)

// dropSplitReference drops a character reference a byte cut left unfinished at the end of s: html.UnescapeString would
// leave "&nb" as it is, and read "&#82", the start of "&#8212;", as an "R".
func dropSplitReference(s string) string {
	if i := strings.LastIndexByte(s, '&'); i >= 0 && len(s)-i <= 34 {
		if loc := splitReference.FindStringIndex(s[i:]); loc != nil {
			return s[:i]
		}
	}
	return s
}

// TextFromRaw extracts readable text from a possibly truncated raw message.
func TextFromRaw(raw []byte) string {
	e, err := gomessage.Read(bytes.NewReader(raw))
	if e == nil || (err != nil && !gomessage.IsUnknownCharset(err)) {
		return ""
	}
	scanLeft := maxBodyBytes
	return textFromEntity(e, 0, false, &scanLeft)
}

// Require both a delimiter line (RFC 2046 section 5.1.1) and a part
// header. A signature, a dashed separator or a mention of MIME is text.
var partStart = regexp.MustCompile(`(?i)^--([a-z0-9'()+_,./:=? -]{1,70})[ \t]*\r?\n(?:content-(?:type|transfer-encoding|disposition)|mime-version)[ \t]*:`)

// recoverMultipart gives both body walkers the same view of a part whose
// enclosing Content-Type is missing, mislabeled or has a broken boundary.
// Leave transfer decoding, charset conversion and nesting to go-message.
func recoverMultipart(e *gomessage.Entity, scanLeft *int, cut bool) *gomessage.Entity {
	mt := headerToken(e.Header.Get("Content-Type"))
	if mt != "" && !strings.HasPrefix(mt, "multipart/") && mt != "text/plain" && mt != "text/html" {
		return e
	}
	const lookahead = 256
	r := bufio.NewReaderSize(e.Body, lookahead)
	e.Body = r
	prefix, _ := r.Peek(lookahead)
	prefix = bytes.TrimLeft(prefix, " \t\r\n")
	if !bytes.HasPrefix(prefix, []byte("--")) {
		return e
	}
	match := partStart.FindSubmatch(prefix)
	if match == nil {
		return e
	}
	boundary := strings.TrimRight(string(match[1]), " ")
	if boundary == "" {
		return e // signature separator
	}
	if strings.HasPrefix(mt, "multipart/") {
		_, params, _ := e.Header.ContentType()
		if declared := params["boundary"]; declared != "" {
			if declared == boundary {
				return e
			}
			// The observed part may be a preamble. Check complete delimiter
			// lines, then replay every byte to the chosen parser. Share the
			// scan budget across the walk. A nested part may need to inspect
			// bytes already replayed by its parent, so the shared limit is
			// independent of the fetched prefix length.
			if *scanLeft <= 0 {
				return e
			}
			body, err := io.ReadAll(io.LimitReader(r, int64(*scanLeft)+1))
			e.Body = io.MultiReader(bytes.NewReader(body), r)
			*scanLeft -= len(body)
			if err != nil || *scanLeft < 0 || hasDelimiter(body, declared, false) ||
				(cut && !hasDelimiter(body, boundary, true)) {
				return e
			}
		}
	}
	if mt != "multipart/alternative" {
		mt = "multipart/mixed"
	}
	var h gomessage.Header
	h.SetContentType(mt, map[string]string{"boundary": boundary})
	recovered, _ := gomessage.New(h, e.Body)
	return recovered
}

// A longer boundary sharing a prefix is a different delimiter.
func hasDelimiter(body []byte, boundary string, closingOnly bool) bool {
	open, closeLine := []byte("--"+boundary), []byte("--"+boundary+"--")
	for line := range bytes.Lines(body) {
		line = bytes.TrimRight(line, " \t\r\n")
		if bytes.Equal(line, closeLine) || (!closingOnly && bytes.Equal(line, open)) {
			return true
		}
	}
	return false
}

// TextFromEntityMaxDepth bounds MIME nesting for previews and full messages.
const TextFromEntityMaxDepth = 20

// textFromEntity returns the first non-empty text/* part, depth-first; multipart parts (e.g. alternative inside mixed)
// are descended into.
func textFromEntity(e *gomessage.Entity, depth int, cut bool, scanLeft *int) string {
	if depth > TextFromEntityMaxDepth || isFilePart(e.Header) {
		return ""
	}
	e = recoverMultipart(e, scanLeft, cut)
	if mr := e.MultipartReader(); mr != nil {
		for {
			p, err := mr.NextPart()
			if gomessage.IsUnknownEncoding(err) {
				continue // a transfer encoding go-message cannot decode: skip the part, the next one is still readable
			}
			// A part in an unknown charset comes back with its raw body, as go-message intends.
			if p == nil || (err != nil && !gomessage.IsUnknownCharset(err)) {
				return "" // end of this multipart (or a truncated tail)
			}
			if text := textFromEntity(p, depth+1, cut, scanLeft); strings.TrimSpace(text) != "" {
				return text
			}
		}
	}
	mt := contentMediaType(e.Header)
	if !strings.HasPrefix(mt, "text/") {
		return ""
	}
	return renderText(mt, readAllTolerant(e.Body, 8<<10), cut)
}

// readAllTolerant reads at most n bytes, ignoring decode errors at a truncated
// tail.
func readAllTolerant(r io.Reader, n int) string {
	if r == nil {
		return ""
	}
	buf := &bytes.Buffer{}
	_, _ = io.CopyN(buf, r, int64(n))
	return buf.String()
}

// renderText converts text/plain or text/html to preview text.
func renderText(mediaType string, s string, cut bool) string {
	if strings.HasPrefix(mediaType, "text/html") {
		if cut {
			s = dropSplitReference(s)
		}
		return StripHTML(s)
	}
	return s
}

// StripHTML removes tags, comments and script, style and title content and unescapes entities.
func StripHTML(s string) string {
	var b strings.Builder
	lower := asciiLower(s) // same length as s: tags are matched at s's offsets
	i := 0
	var last byte // the last byte written
	for i < len(s) {
		if s[i] != '<' {
			text := s[i:]
			if next := strings.IndexByte(text, '<'); next >= 0 {
				text = text[:next]
			}
			b.WriteString(text)
			last = text[len(text)-1]
			i += len(text)
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+len("<!--"):], "-->")
			if end < 0 {
				break // the rest is a comment
			}
			i += len("<!--") + end + len("-->")
			continue
		}
		end := tagEnd(s, i)
		if end < 0 {
			break
		}
		tag := lower[i : end+1]
		i = end + 1
		if name := bodyHidden(tag); name != "" {
			j := hiddenEnd(lower, i, name)
			if j < 0 {
				break // a preview cut off inside a <style> block: the rest is CSS, not text
			}
			i = j
		} else if strings.HasPrefix(tag, "<br") || strings.HasPrefix(tag, "</p") || strings.HasPrefix(tag, "</div") {
			b.WriteByte(' ')
			last = ' '
		} else if b.Len() > 0 && !strings.ContainsRune(" \t\r\n", rune(last)) && isBlockTag(tag) {
			b.WriteByte(' ')
			last = ' '
		}
	}
	return dropPadding(html.UnescapeString(b.String()))
}

// isPadding: the characters a mail pads its hidden preheader with, so that mail apps pull no body text into the
// preview, and that strings.Fields does not take for white space: zero-width space, non-joiner and joiner, word
// joiner, byte order mark, soft hyphen and combining grapheme joiner.
func isPadding(r rune) bool {
	switch r {
	case '\u200b', '\u200c', '\u200d', '\u2060', '\ufeff', '\u00ad', '\u034f':
		return true
	}
	return false
}

// dropPadding is s without runs of padding characters that stand next to white space or at an end of s. A run between
// two other characters is part of a word and stays: U+200C in Persian and Indic words, U+200D in emoji sequences and
// Indic conjuncts, U+00AD where a word may be broken.
func dropPadding(s string) string {
	if !strings.ContainsFunc(s, isPadding) {
		return s
	}
	rs := []rune(s)
	out := make([]rune, 0, len(rs))
	for i := 0; i < len(rs); {
		if !isPadding(rs[i]) {
			out = append(out, rs[i])
			i++
			continue
		}
		j := i
		for j < len(rs) && isPadding(rs[j]) {
			j++
		}
		if i > 0 && j < len(rs) && !unicode.IsSpace(rs[i-1]) && !unicode.IsSpace(rs[j]) {
			out = append(out, rs[i:j]...)
		}
		i = j
	}
	return string(out)
}

// tagEnd is the index of the ">" that ends the tag s[i] (a "<") starts, -1 when there is none: a ">" inside a quoted
// attribute value (one opened right after "=") does not end it.
func tagEnd(s string, i int) int {
	var quote byte
	for j := i + 1; j < len(s); j++ {
		switch c := s[j]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			k := j - 1
			for k > i && (s[k] == ' ' || s[k] == '\t' || s[k] == '\r' || s[k] == '\n') {
				k--
			}
			if s[k] == '=' {
				quote = c
			}
		case c == '>':
			return j
		}
	}
	return -1
}

// bodyHidden is the name of the element tag (lower-cased) opens when what it holds is no part of the text: script,
// style and title; "" for any other tag or a self-closing tag (<title/>, <style/>).
func bodyHidden(tag string) string {
	for _, name := range []string{"script", "style", "title"} {
		if rest, ok := strings.CutPrefix(tag[1:], name); ok && strings.IndexByte(">/ \t\r\n", rest[0]) >= 0 && !isSelfClosingTag(tag) {
			return name
		}
	}
	return ""
}

// isSelfClosingTag reports whether tag (delimited by "<" and ">") ends with a self-closing "/" outside an unquoted
// attribute value.
func isSelfClosingTag(tag string) bool {
	if len(tag) < 3 {
		return false
	}
	body := strings.TrimRight(tag[1:len(tag)-1], " \t\r\n")
	if !strings.HasSuffix(body, "/") {
		return false
	}
	before := body[:len(body)-1]
	if before == "" {
		return false
	}
	last := before[len(before)-1]
	if last == '"' || last == '\'' || strings.IndexByte(" \t\r\n", last) >= 0 {
		return true
	}
	token := before
	if sp := strings.LastIndexAny(before, " \t\r\n"); sp >= 0 {
		token = before[sp+1:]
	}
	return !strings.ContainsRune(token, '=')
}

// hiddenEnd returns the index in lower (at or after start) of the closing tag </name followed by a tag delimiter
// (>, /, ASCII whitespace) or end of input, or -1 if none is found.
func hiddenEnd(lower string, start int, name string) int {
	needle := "</" + name
	for pos := start; pos < len(lower); {
		j := strings.Index(lower[pos:], needle)
		if j < 0 {
			return -1
		}
		idx := pos + j
		after := idx + len(needle)
		if after == len(lower) || strings.IndexByte(">/ \t\r\n", lower[after]) >= 0 {
			return idx
		}
		pos = after
	}
	return -1
}

// blockTags are the elements that lay out what is inside them apart from what is around them, as a paragraph does:
// table cells and rows, lists and their items, headings and block quotes.
var blockTags = map[string]bool{"td": true, "th": true, "tr": true, "table": true, "li": true, "ul": true, "ol": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "blockquote": true}

// isBlockTag reports whether tag, lower-cased, starts or ends one of blockTags.
func isBlockTag(tag string) bool {
	name := strings.TrimPrefix(strings.TrimPrefix(tag, "<"), "/")
	if end := strings.IndexFunc(name, func(r rune) bool { return !('a' <= r && r <= 'z' || '0' <= r && r <= '9') }); end >= 0 {
		name = name[:end]
	}
	return blockTags[name]
}

// asciiLower lowers A–Z only, byte for byte. strings.ToLower can change the length (U+0130 and the Kelvin sign lower
// to one byte, an invalid byte becomes U+FFFD's three), and StripHTML indexes the lowered copy with s's offsets.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

// TruncateRunes keeps at most n Unicode characters.
func TruncateRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return string([]rune(s[:i])) // an invalid byte becomes U+FFFD
		}
		n--
	}
	return s
}

// PlainText is an HTML body as readable text (styles and scripts dropped, whitespace collapsed).
func PlainText(html string) string { return strings.Join(strings.Fields(StripHTML(html)), " ") }

var (
	// lineBreaks are the tags a new line starts at. U+212A, the Kelvin sign, is a "k" in another case.
	lineBreaks = []string{"br", "/p", "/div", "/ul", "/ol", "/tr", "/h1", "/h2", "/h3", "/h4", "/h5", "/h6",
		"/blockquote", "/bloc\u212aquote", "/table"}
	blankLines = regexp.MustCompile(`\n{3,}`)
)

// breakBefore puts br before every tag of h that has one of names, in any case.
func breakBefore(h, br string, names ...string) string {
	var b strings.Builder
	b.Grow(len(h))
	for {
		start := strings.IndexByte(h, '<')
		if start < 0 {
			break
		}
		b.WriteString(h[:start])
		h = h[start:]
		end := 0
		if hasTagName(h[1:], names) {
			if end = strings.IndexByte(h, '>'); end < 0 {
				break // no tag ends after this
			}
			b.WriteString(br)
		}
		b.WriteString(h[:end+1])
		h = h[end+1:]
	}
	b.WriteString(h)
	return b.String()
}

// hasTagName reports whether tag, what follows a "<", starts with one of names as a whole word.
func hasTagName(tag string, names []string) bool {
	tag = strings.TrimLeft(tag, " \t\f")
	for _, name := range names {
		if len(tag) > len(name) && strings.EqualFold(tag[:len(name)], name) {
			c := tag[len(name)]
			return c != '_' && (c < '0' || '9' < c) && (c < 'A' || 'Z' < c) && (c < 'a' || 'z' < c)
		}
	}
	return false
}

// ReadableText is an HTML mail as text that keeps its paragraphs and list items (PlainText flattens everything onto
// one line, fine for a preview but not for reading or translating).
func ReadableText(h string) string {
	h = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(h) // line breaks in the source are only spaces
	h = breakBefore(h, "\n", lineBreaks...)
	h = breakBefore(h, "\n• ", "li")
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(StripHTML(h), "\r", ""), "\n") {
		var line strings.Builder
		line.Grow(len(l) + 1) // a space goes before every word, the first one too
		for word := range strings.FieldsFuncSeq(l, func(r rune) bool { return r == ' ' || r == '\t' || r == '\u00a0' }) {
			line.WriteByte(' ')
			line.WriteString(word)
		}
		lines = append(lines, strings.TrimSpace(line.String()))
	}
	return strings.TrimSpace(blankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
