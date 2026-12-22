package runtimepkg

import (
	"bytes"
	"io"
	"path"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
)

// Comments in a runtime's JavaScript are for the people reading integrations/, not for the runtime: every personad
// embeds the packages and every update sends them (TestDistBudget bounds them), so Generate packs a runtime package's
// .js and .mjs files without their comments (#28442). Assets, such as the Claude Code plugin, are packed as they are.
func packedJS(rel string, data []byte) []byte {
	if ext := path.Ext(rel); ext != ".js" && ext != ".mjs" {
		return data
	}
	if out, ok := stripJSComments(data, compactJS(rel)); ok {
		return out
	}
	return data
}

// compactJS keeps line numbers, literals and the syntax check intact.
// Apply the spacing pass only to bridge libraries and selected runtime scripts.
func compactJS(rel string) bool {
	switch path.Dir(rel) {
	case "opencode/lib", "paseo/lib", "kiro/lib", "pi/lib":
		return path.Ext(rel) == ".js"
	}
	switch rel {
	case "antigravity/lib/runtime.js", "antigravity/lib/map.js", "antigravity/mcp-proxy.mjs",
		"runtime-sdk/lib/runtime.js", "runtime-sdk/lib/shell-gates.js", "runtime-sdk/lib/package.js", "runtime-sdk/lib/queue-journal.js":
		return true
	}
	return false
}

// stripJSComments returns src without its `//` and `/* */` comments. Every line break stays, so a stack trace's line
// numbers are still those of integrations/; the spaces before a removed comment on its line go with it. A leading `#!`
// line stays, and so do `/*!` comments, comments naming @license or @preserve, and HTML-like comments (`<!--`,
// `-->`), which are code in a module. ok is false, and the caller packs src as it is, when src does not lex or parse,
// or when the stripped text does not parse to the same syntax tree as src. trimIndent also removes leading
// horizontal indentation and spaces after delimiters outside literals. Line breaks are preserved.
func stripJSComments(src []byte, trimIndent bool) (out []byte, ok bool) {
	head, body := splitHashbang(src)
	stripped, changed, ok := withoutComments(body, trimIndent)
	if !ok {
		return src, false
	}
	if !changed {
		return src, true
	}
	if !sameSyntax(body, stripped) {
		return src, false
	}
	return append(append([]byte(nil), head...), stripped...), true
}

// splitHashbang separates a leading `#!` line (kept as it is, line break excluded) from the code after it.
func splitHashbang(src []byte) (head, body []byte) {
	if !bytes.HasPrefix(src, []byte("#!")) {
		return nil, src
	}
	end := bytes.IndexAny(src, "\r\n")
	if end < 0 {
		return src, nil
	}
	return src[:end], src[end:]
}

// withoutComments drops the comments of src, telling the lexer where a `/` starts a regular expression the way a
// parser would (regexAfter). A guess that is wrong comes out in sameSyntax, which the caller runs on the result.
func withoutComments(src []byte, trimIndent bool) (out []byte, changed, ok bool) {
	l := js.NewLexer(parse.NewInputBytes(src))
	var b bytes.Buffer
	b.Grow(len(src))
	prev, prevText := js.ErrorToken, []byte(nil)
	cut := false   // a comment went since the last token: spaces before the next line break go too
	space := false // and it sat between two tokens with nothing else apart them (`a/**/b`)
	for {
		tt, text := l.Next()
		switch tt {
		case js.ErrorToken:
			if l.Err() != io.EOF {
				return nil, false, false
			}
			if cut {
				trimTrailingSpace(&b)
			}
			return b.Bytes(), changed, true
		case js.DivToken, js.DivEqToken:
			if regexAfter(prev, prevText) {
				if tt, text = l.RegExp(); tt == js.ErrorToken {
					return nil, false, false
				}
			}
		case js.CommentToken, js.CommentLineTerminatorToken:
			if !keptComment(text) {
				changed, cut = true, true
				if breaks := lineBreaks(text); len(breaks) > 0 {
					trimTrailingSpace(&b)
					b.Write(breaks)
					space = false
				} else if bytes.HasPrefix(text, []byte("/*")) && b.Len() > 0 && !endsInSpace(b.Bytes()) {
					space = true
				}
				continue
			}
			if space {
				b.WriteByte(' ')
			}
			cut, space = false, false
			b.Write(text) // a kept comment is no token: the `/` after it is read as after the token before it
			continue
		case js.LineTerminatorToken:
			if cut {
				trimTrailingSpace(&b)
			}
			cut, space = false, false
			b.Write(text)
			continue
		case js.WhitespaceToken:
			data := b.Bytes()
			// These delimiters already separate tokens. Keep line terminators for ASI and the
			// original stack trace locations. sameSyntax still validates every packed file.
			if trimIndent && (len(data) == 0 || bytes.IndexByte([]byte("\r\n,;:([{"), data[len(data)-1]) >= 0) {
				trimmed := bytes.TrimLeft(text, " \t")
				changed = changed || len(trimmed) != len(text)
				text = trimmed
			}
			space = false // these spaces keep the tokens apart
			if !cut || !endsInSpace(b.Bytes()) {
				b.Write(text)
			}
			continue
		}
		if space {
			b.WriteByte(' ')
		}
		cut, space = false, false
		b.Write(text)
		prev, prevText = tt, text
	}
}

// endsInSpace: data is empty or ends in a space, tab or line break, so nothing written next sticks to a token.
func endsInSpace(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	switch data[len(data)-1] {
	case ' ', '\t', '\v', '\f', '\n', '\r':
		return true
	}
	return false
}

// regexAfter reports whether a `/` after a token of type tt (js.ErrorToken: nothing before it) starts a regular
// expression rather than a division.
func regexAfter(tt js.TokenType, text []byte) bool {
	switch {
	case tt == js.ErrorToken, tt == js.TemplateStartToken, tt == js.TemplateMiddleToken:
		return true
	case tt == js.CloseParenToken, tt == js.CloseBracketToken, tt == js.IncrToken, tt == js.DecrToken:
		return false
	case js.IsPunctuator(tt), js.IsOperator(tt):
		return true // `}` included: a block's end comes before a statement far more often than an object literal's
	case js.IsIdentifierName(tt):
		return regexKeywords[string(text)]
	}
	return false // a string, number, template's end, regular expression or private name
}

// regexKeywords are the words after which an expression, so a regular expression, starts.
var regexKeywords = map[string]bool{
	"return": true, "typeof": true, "instanceof": true, "in": true, "of": true, "new": true, "delete": true,
	"void": true, "throw": true, "case": true, "do": true, "else": true, "yield": true, "await": true,
}

// keptComment: a comment packed as it is (stripJSComments says which).
func keptComment(text []byte) bool {
	if !bytes.HasPrefix(text, []byte("//")) && !bytes.HasPrefix(text, []byte("/*")) {
		return true // HTML-like
	}
	return bytes.HasPrefix(text, []byte("/*!")) || bytes.Contains(text, []byte("@license")) || bytes.Contains(text, []byte("@preserve"))
}

// lineBreaks is the line terminators in a block comment, in order: what keeps line numbers, and automatic semicolon
// insertion, as they were.
func lineBreaks(comment []byte) []byte {
	var out []byte
	for i := 0; i < len(comment); i++ {
		switch {
		case comment[i] == '\n' || comment[i] == '\r':
			out = append(out, comment[i])
		case bytes.HasPrefix(comment[i:], []byte(" ")) || bytes.HasPrefix(comment[i:], []byte(" ")):
			out = append(out, comment[i:i+3]...)
			i += 2
		}
	}
	return out
}

// trimTrailingSpace drops the spaces and tabs at the end of b, which only whitespace tokens put there.
func trimTrailingSpace(b *bytes.Buffer) {
	data := b.Bytes()
	n := len(data)
	for n > 0 && (data[n-1] == ' ' || data[n-1] == '\t' || data[n-1] == '\v' || data[n-1] == '\f') {
		n--
	}
	b.Truncate(n)
}

// sameSyntax reports whether a and b both parse and print the same syntax tree. Comments are not in the tree, so a and b
// differing only in comments print the same; any other difference, or a parse error, prints differently.
func sameSyntax(a, b []byte) bool {
	ta, err := js.Parse(parse.NewInputBytes(a), js.Options{})
	if err != nil {
		return false
	}
	tb, err := js.Parse(parse.NewInputBytes(b), js.Options{})
	if err != nil {
		return false
	}
	return ta.JSString() == tb.JSString()
}
