package mail

import (
	"fmt"
	"html"
	"math/rand/v2"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/emersion/go-imap/v2/imapclient"
)

// The old functions are the text functions before they stopped at the preview's length and scanned HTML directly. What
// did not change (asciiLower, tagEnd, hiddenEnd, isSelfClosingTag, isBlockTag, dropPadding) they share with the new ones.

func oldTruncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	rs := []rune(s)
	return string(rs[:n])
}

func oldPreview(s string, n int) string {
	return oldTruncateRunes(strings.Join(strings.Fields(s), " "), n)
}

func oldStripHTML(s string) string {
	var b strings.Builder
	lower := asciiLower(s)
	i := 0
	var last byte
	for i < len(s) {
		if s[i] != '<' {
			b.WriteByte(s[i])
			last = s[i]
			i++
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			end := strings.Index(s[i+len("<!--"):], "-->")
			if end < 0 {
				break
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
		if name := oldBodyHidden(tag); name != "" {
			j := hiddenEnd(lower, i, name)
			if j < 0 {
				break
			}
			i = j
		} else if strings.HasPrefix(tag, "<br") || strings.HasPrefix(tag, "</p") || strings.HasPrefix(tag, "</div") {
			b.WriteByte(' ')
			last = ' '
		} else if isBlockTag(tag) && b.Len() > 0 && !strings.ContainsRune(" \t\r\n", rune(last)) {
			b.WriteByte(' ')
			last = ' '
		}
	}
	return dropPadding(html.UnescapeString(b.String()))
}

func oldBodyHidden(tag string) string {
	if isSelfClosingTag(tag) {
		return ""
	}
	for _, name := range []string{"script", "style", "title"} {
		if rest, ok := strings.CutPrefix(tag, "<"+name); ok && rest != "" && strings.IndexByte(">/ \t\r\n", rest[0]) >= 0 {
			return name
		}
	}
	return ""
}

var (
	oldBlockTag   = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/ul|/ol|/tr|/h[1-6]|/blockquote|/table)\b[^>]*>`)
	oldListItem   = regexp.MustCompile(`(?i)<\s*li\b[^>]*>`)
	oldSpaces     = regexp.MustCompile(`[ \t\x{00a0}]+`)
	oldBlankLines = regexp.MustCompile(`\n{3,}`)
)

func oldReadableText(h string) string {
	h = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(h)
	h = oldBlockTag.ReplaceAllString(h, "\n$0")
	h = oldListItem.ReplaceAllString(h, "\n• $0")
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(oldStripHTML(h), "\r", ""), "\n") {
		lines = append(lines, strings.TrimSpace(oldSpaces.ReplaceAllString(l, " ")))
	}
	return strings.TrimSpace(oldBlankLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

var htmlPieces = []string{
	// a new line, in any case
	"<br>", "<BR/>", "<Br class=x>", "</p>", "</P >", "</div>", "</DIV\t>", "</ul>", "</Ol>", "</tr>", "</h1>", "</H2>",
	"</h3>", "</h4>", "</h5>", "</h6>", "</blockquote>", "</BLOCKQUOTE>", "</bloc\u212aquote>", "</table>", "</TABLE x>",
	"<li>", "<LI value=1>", "<li><li>", "<br><br><br><br>",
	// white space after "<": \s, and what only looks like it
	"< br>", "<\t\f/p>", "< \n li>", "<\vbr>", "<\u00a0br>", "<\u0085/p>", "<\u2003li>",
	// other words
	"<br1>", "<br_>", "<brZ>", "<br->", "<br中>", "<br\xff>", "<li9>", "<link>", "<li:x>", "</h0>", "</h7>", "</pre>", "</ p>",
	// unclosed, a "<" inside a tag, a ">" inside a quoted value
	"<br", "<li", "</p", "</bloc\u212a", "<", ">", "<a <br>", "<br <li>", "<li <br>", `<br title="a>b">`, `<li id='x>y'>`,
	`<a href="`, `"`, "'", "=",
	// script, style, title and comments
	"<script>", "</script>", "<SCRIPT\n>x<y</SCRIPT >", "<style>p{}", "</style>", "<style>p>a{}</style>", "<title>t</title>",
	"<title/>", "<style />", "<script src=a/>", `<script src="a"/>`, "<styles>", "<titles/>", "</scripts>", "<!-- c > -->",
	"<!--", "-->",
	// other blocks
	"<td>", "</td>", "<th>", "<h1>", "<blockquote>", "<tdx>", "<p>", "<b>",
	// white space and padding
	" ", "  ", "\t", "\v", "\n", "\r\n", "\r", "\f", "\u00a0", "&nbsp;", "\u0085", "\u2003", "\u200b", "\u200c", "&shy;",
	// text
	"a", "word", "é", "中文", "😀", "\xff", "\xe4\xb8", "&amp;", "&lt;br&gt;", "•",
}

func TestHTMLTextMatchesOld(t *testing.T) {
	check := func(in string) {
		t.Helper()
		if got, want := StripHTML(in), oldStripHTML(in); got != want {
			t.Fatalf("StripHTML(%q) = %q, want %q", in, got, want)
		}
		if got, want := ReadableText(in), oldReadableText(in); got != want {
			t.Fatalf("ReadableText(%q) = %q, want %q", in, got, want)
		}
	}
	check("<title <br x=<br/>t</title>y") // no new line inside a tag that starts one
	check("<title/x>t</title>y")
	for c := range 256 {
		b := string([]byte{byte(c)})
		for _, in := range []string{"x<br" + b + ">y", "x</table" + b + ">y", "x<" + b + "li>y", "x<title" + b + ">y", "x" + b + "<td>y"} {
			check(in)
		}
	}
	for _, p := range htmlPieces {
		check(p)
		for _, q := range htmlPieces {
			check("x" + p + q + "y")
			check(p + " x " + q)
		}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		var b strings.Builder
		for range 1 + rng.IntN(30) {
			b.WriteString(htmlPieces[rng.IntN(len(htmlPieces))])
		}
		check(b.String())
	}
}

const (
	plainHeader = "Content-Type: text/plain; charset=utf-8\r\n\r\n"
	htmlHeader  = "Content-Type: text/html; charset=utf-8\r\n\r\n"
)

func fetchedMessage(raw []byte) *MailMessage {
	return MessageFrom(&MailAccount{ID: "a"}, "INBOX", &imapclient.FetchMessageBuffer{
		BodySection: []imapclient.FetchBodySectionBuffer{{Bytes: raw}},
	})
}

func TestPreviewsMatchOld(t *testing.T) {
	check := func(text string) {
		t.Helper()
		for _, n := range []int{0, 1, 159, 160, 161} {
			if got, want := TruncateRunes(text, n), oldTruncateRunes(text, n); got != want {
				t.Fatalf("TruncateRunes(%q, %d) = %q, want %q", text, n, got, want)
			}
			if got, want := Snippet([]byte(plainHeader), []byte(text), false, n), oldPreview(text, n); got != want {
				t.Fatalf("Snippet(%q, %d) = %q, want %q", text, n, got, want)
			}
		}
		if got, want := fetchedMessage([]byte(plainHeader+text)).Snippet, oldPreview(text, SnippetRunes); got != want {
			t.Fatalf("MessageFrom(%q).Snippet = %q, want %q", text, got, want)
		}
		// A blank text part: the preview comes from the HTML.
		page := "<p>" + text + "</p>"
		header, body := "Content-Type: multipart/alternative; boundary=b\r\n\r\n", "--b\r\n"+plainHeader+" \t\r\n--b\r\n"+htmlHeader+page+"\r\n--b--\r\n"
		want := oldPreview(oldStripHTML(page), SnippetRunes)
		if got := fetchedMessage([]byte(header + body)).Snippet; got != want {
			t.Fatalf("MessageFrom(blank text, %q).Snippet = %q, want %q", page, got, want)
		}
		if got := Snippet([]byte(header), []byte(body), false, SnippetRunes); got != want {
			t.Fatalf("Snippet(blank text, %q) = %q, want %q", page, got, want)
		}
	}
	check("")
	check(" \r\n\t")
	check(strings.Repeat("x", 6000))
	check("a " + strings.Repeat("中", 2000) + " b")
	units := []string{"a", "é", "中", "😀"}
	for _, unit := range units {
		for _, n := range []int{159, 160, 161} {
			run := strings.Repeat(unit, n)
			check(run)
			check(strings.Repeat(unit, n-2) + " \n" + unit + "\n") // n characters once on one line
			check("\xff" + run[len(unit):])
			check(run + "\xff " + run)
			check(run[:len(run)-1] + " " + run)
		}
	}
	pieces := append([]string{"\xff", "\xe4\xb8", " ", "\n", "\t ", "\v", "\u00a0", "\u0085", "\u2003", "word"}, units...)
	rng := rand.New(rand.NewPCG(3, 4))
	for range 1000 {
		var b strings.Builder
		for range rng.IntN(400) {
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
		check(b.String())
	}
}

// allocated is how many bytes f allocates.
func allocated(f func()) int {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return int(after.TotalAlloc - before.TotalAlloc)
}

// A preview costs what it shows and not what the body holds, and text is copied in runs and not by the byte or the match.
func TestTextAllocations(t *testing.T) {
	long := strings.Repeat("word ", 200_000)
	raw := []byte(plainHeader + long)
	parsed := allocated(func() { ParseMessage(raw, &MailMessage{}) })
	if got := allocated(func() { fetchedMessage(raw) }) - parsed; got > len(long)/4 {
		t.Errorf("the preview of a %d-byte message allocates %d bytes", len(long), got)
	}
	row := long[:8<<10]
	read := allocated(func() { TextFromRaw([]byte(plainHeader + row)) })
	if got := allocated(func() { Snippet([]byte(plainHeader), []byte(row), false, SnippetRunes) }) - read; got > len(row) {
		t.Errorf("the preview of a %d-byte row allocates %d bytes", len(row), got)
	}
	if got := testing.AllocsPerRun(10, func() { StripHTML(long) }); got > 8 {
		t.Errorf("StripHTML allocates %v times for one run of text", got)
	}
	const lines = 1000
	rows := strings.Repeat("</tr>exactly 16 bytes", lines) // a size the allocator does not round up
	if got := testing.AllocsPerRun(10, func() { ReadableText(rows) }); got > 2*lines {
		t.Errorf("ReadableText allocates %v times for %d lines", got, lines)
	}
}

// newsletter is a mail of about size bytes: a style sheet, then table rows with attributes, links and entities.
func newsletter(size int) string {
	var b strings.Builder
	b.WriteString("<html><head><title>News</title><style>td{color:#333;padding:4px}</style></head><body><table>\r\n")
	for i := 0; b.Len() < size; i++ {
		fmt.Fprintf(&b, "<tr><td style=\"padding:8px\" align=\"left\"><a href=\"https://example.com/?id=%d&amp;u=1\">Item %d</a>"+
			"</td>\r\n<td><p>A few words about the item,&nbsp;which cost a little.</p><br/><ul><li>one</li><li>two</li></ul></td></tr>\r\n", i, i)
	}
	return b.String() + "</table></body></html>"
}

func BenchmarkSnippet(b *testing.B) {
	for _, c := range []struct{ name, header, body string }{
		{"plain-100", plainHeader, strings.Repeat("some words ", 9)},
		{"plain-2k", plainHeader, strings.Repeat("some words ", 186)},
		{"plain-2k-wide", plainHeader, strings.Repeat("中文字符 ", 157)},
		{"plain-2k-one-word", plainHeader, strings.Repeat("x", SnippetBytes)},
		{"html-2k", htmlHeader, newsletter(SnippetBytes)[:SnippetBytes]},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				Snippet([]byte(c.header), []byte(c.body), true, SnippetRunes)
			}
		})
	}
}

func BenchmarkMessageFrom(b *testing.B) {
	for _, c := range []struct{ name, raw string }{
		{"plain-100", plainHeader + strings.Repeat("some words ", 9)},
		{"plain-60k", plainHeader + strings.Repeat("some words ", 5600)},
		{"html-2k", htmlHeader + newsletter(2<<10)},
		{"html-60k", htmlHeader + newsletter(60<<10)},
	} {
		b.Run(c.name, func(b *testing.B) {
			raw := []byte(c.raw)
			b.ReportAllocs()
			for b.Loop() {
				fetchedMessage(raw)
			}
		})
	}
}

// The 240k shapes show whether the time grows with the square of the size.
func BenchmarkHTMLText(b *testing.B) {
	shapes := []struct{ name, in string }{
		{"tiny", "<p>Hi</p>"},
		{"html-2k", newsletter(2 << 10)},
		{"html-60k", newsletter(60 << 10)},
		{"text-60k", strings.Repeat("some words ", 5600)},
		{"short-runs-60k", strings.Repeat("a<b>b</b>", 6800)},
	}
	for _, c := range []struct{ name, unit string }{
		{"lt", "<"}, {"lt-gt", "<>"}, {"open-br", "<br"}, {"lt-space", "<   "}, {"near-miss", "<br1>"}, {"all-br", "<br>"},
	} {
		for _, kb := range []int{60, 240} {
			shapes = append(shapes, struct{ name, in string }{fmt.Sprintf("%s-%dk", c.name, kb), strings.Repeat(c.unit, kb<<10/len(c.unit))})
		}
	}
	for _, f := range []struct {
		name string
		call func(string) string
	}{{"strip", StripHTML}, {"readable", ReadableText}} {
		for _, c := range shapes {
			b.Run(f.name+"/"+c.name, func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					f.call(c.in)
				}
			})
		}
	}
}
