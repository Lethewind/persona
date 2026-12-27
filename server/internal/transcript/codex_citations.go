package transcript

import (
	"bytes"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// A marker ends on the same line. A new opener starts a fresh candidate;
// only the final candidate in a streaming snapshot may still be open.
var (
	codexMarker       = lazyre.New(string(vizStart) + "[^" + string(vizStart) + string(vizEnd) + "\r\n]*(?:" + string(vizEnd) + "|$)")
	codexSourceID     = lazyre.New("^turn[0-9]+[a-z]+[0-9]+$")
	codexSourcePrefix = lazyre.New("^turn[0-9]+[a-z]*[0-9]*$")
	codexCodeParser   = sync.OnceValue(goldmark.DefaultParser)
)

// The same delimiters also carry visualize cards. Only discard citation tags
// and lists of bare source IDs, never arbitrary private-use text.
func codexCitation(body string, partial bool) bool {
	tag, _, separated := strings.Cut(body, string(vizSep))
	for _, name := range []string{"cite", "entity", "navlist"} {
		if tag == name || partial && !separated && strings.HasPrefix(name, tag) {
			return true
		}
	}
	for {
		id, rest, more := strings.Cut(body, string(vizSep))
		if partial && !more {
			return strings.HasPrefix("turn", id) || codexSourcePrefix.MatchString(id)
		}
		if !codexSourceID.MatchString(id) {
			return false
		}
		if !more {
			return true
		}
		body = rest
	}
}

// CodexLiveText projects a cumulative preview. Hold back a possible unfinished
// marker until the next snapshot identifies it. The underlying buffer stays raw.
func CodexLiveText(s string) string {
	return stripCodexCitations(s, true)
}

func codexCitationRanges(s string, live bool) [][]int {
	if !strings.ContainsRune(s, vizStart) {
		return nil
	}
	code := codexCodeRanges(s)
	matches := codexMarker.FindAllStringIndex(s, -1)
	citations := matches[:0]
	for _, match := range matches {
		start, end := match[0], match[1]
		for len(code) > 0 && code[0].Stop <= start {
			code = code[1:]
		}
		if len(code) > 0 && code[0].Start < end {
			continue
		}
		body, closed := strings.CutSuffix(s[start+len(string(vizStart)):end], string(vizEnd))
		if (closed || live) && codexCitation(body, !closed) {
			citations = append(citations, match)
		}
	}
	return citations
}

func stripCodexCitations(s string, live bool) string {
	var out []byte
	keep := 0
	for _, match := range codexCitationRanges(s, live) {
		start, end := match[0], match[1]
		out = append(out, s[keep:start]...)
		keep = end
		// Remove only padding orphaned by the marker. Keep the line breaks
		// and the space between words on either side.
		next := strings.TrimLeft(s[end:], " \t")
		r, _ := utf8.DecodeRuneInString(next)
		if next == "" || strings.ContainsRune("\r\n.,;:!?\u3002\uff0c\uff1b\uff1a\uff01\uff1f", r) {
			out = bytes.TrimRight(out, " \t")
			keep = len(s) - len(next)
		} else if len(next) < len(s)-end {
			out = bytes.TrimRight(out, " \t")
		}
	}
	if keep == 0 {
		return s
	}
	return string(append(out, s[keep:]...))
}

// Keep source offsets rather than re-rendering Markdown. Nested fences, indented
// code and inline code spans are literal examples, even inside lists or quotes.
func codexCodeRanges(s string) []text.Segment {
	if !strings.ContainsAny(s, "`\t") && !strings.Contains(s, "~~~") && !strings.Contains(s, "    ") {
		return nil
	}
	var code []text.Segment
	doc := codexCodeParser().Parse(text.NewReader([]byte(s)))
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.CodeBlock, *ast.FencedCodeBlock:
			if lines := v.Lines(); lines.Len() > 0 {
				code = append(code, text.NewSegment(lines.At(0).Start, lines.At(lines.Len()-1).Stop))
			}
		case *ast.Text:
			if v.Parent().Kind() == ast.KindCodeSpan {
				code = append(code, v.Segment)
			}
		}
		return ast.WalkContinue, nil
	})
	return code
}
