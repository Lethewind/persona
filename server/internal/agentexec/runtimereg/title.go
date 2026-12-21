package runtimereg

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/nwverse/persona/server/internal/proto"
)

// PaseoTitleMax is the most UTF-16 code units of a title Paseo derives from a
// prompt (MAX_INITIAL_AGENT_TITLE_CHARS).
const PaseoTitleMax = 60

// PromptTitle reports whether title, a runtime session's (its row's own, cwd
// its folder), is its first prompt as Paseo titles an agent after it, the
// prompt as the node reads it (first: one that opens with one of Persona's
// context blocks is titled after the block's first line), or the folder name
// the bridge stands in with for an agent Paseo has not titled.
func PromptTitle(title, cwd, first string) bool {
	if title == "" {
		return false
	}
	return title == PaseoPromptTitle(first) || cwd != "" && title == filepath.Base(cwd)
}

// PaseoPromptTitle is the title Paseo gives an agent from its first prompt when
// nobody named it (deriveInitialAgentTitle): the first line with anything but
// white space on it, its white space runs one space each, at most
// PaseoTitleMax UTF-16 code units, trimmed. White space is JavaScript's. A cut
// inside a character outside the BMP keeps the first half of its surrogate
// pair, which reaches Go as U+FFFD. "" for a prompt without such a line.
func PaseoPromptTitle(prompt string) string {
	var line string
	for l := range strings.SplitSeq(prompt, "\n") {
		if l = strings.TrimFunc(l, JSSpace); l != "" {
			line = l
			break
		}
	}
	var b strings.Builder
	units, space := 0, false
	for _, r := range line {
		if JSSpace(r) {
			space = true
			continue
		}
		if space {
			if units == PaseoTitleMax {
				break
			}
			b.WriteByte(' ')
			units++
			space = false
		}
		n := utf16.RuneLen(r)
		if n < 0 {
			n = 1
		}
		if units+n > PaseoTitleMax {
			if units < PaseoTitleMax {
				b.WriteRune(unicode.ReplacementChar)
			}
			break
		}
		b.WriteRune(r)
		units += n
	}
	return strings.TrimRightFunc(b.String(), JSSpace)
}

// JSSpace is JavaScript's white space (\s, String.prototype.trim): Go's, without
// U+0085 and with U+FEFF.
func JSSpace(r rune) bool {
	return r == '\uFEFF' || r != '\u0085' && unicode.IsSpace(r)
}

// TitleSource is s's title provenance once it is known whether its title is the
// first prompt (setRuntimeContext): the transcript's word for it unless that is
// "prompt", which holds only for a title that is that prompt.
func TitleSource(s *proto.Session, first string) {
	if s.TitleSource == proto.TitleSourcePrompt && !PromptTitle(s.Title, s.Cwd, first) {
		s.TitleSource = proto.TitleSourceUnknown
	}
}
