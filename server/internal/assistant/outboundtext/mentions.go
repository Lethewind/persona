// Package outboundtext is the checks on an outbound message's text: the @mention parsing and validation of a
// message_send (the wire text a connector sends, the editable text the owner's approval card shows and the bindings
// between them), the sanitizing of remote metadata and owner notes before a card shows them, and the size limits. It
// is text alone, with no IO, model call or Service; the assistant's root keeps the sends, the approval cards and the
// privacy screen's setting and model check (outbound_privacy.go), and calls these.
//
//persona:layer library
package outboundtext

import (
	"errors"
	"fmt"
	"html"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
)

const (
	MaxMessageBytes                = 16000
	MaxMentions                    = 50
	MaxMentionNameRunes            = 80
	maxOutboundNumericMentionBytes = 32
	MaxChatTitleRunes              = 120
	MaxReplyPreviewRunes           = 160
)

// Mention is an optional structured @mention entry supplied to message_send.
type Mention struct {
	UserID string `json:"user_id"`
	Name   string `json:"name"`
}

// Binding links a human-readable @token shown in the approval
// card and EditableText to a validated Feishu/Lark user_id and wire name.
type Binding struct {
	UserID         string `json:"-"` // canonical "all", "ou_...", or numeric "^[0-9]{1,32}$"
	wireName       string // unescaped display name written inside <at>...</at> (XML-escaped on emit)
	Token          string `json:"-"` // display label without leading '@' used in Summary and EditableText
	IsAll          bool   `json:"-"`
	SupportsLarkAt bool   `json:"-"` // true for "all" and "ou_..."; false for numeric user_id (degrades to plain text on larkcli)
	order          int
}

// Message is a message_send's text, prepared: the wire text the connector sends, the text the owner's card shows and
// edits, the labels of its mentions and the bindings between the two texts' @tokens.
type Message struct {
	WireText      string    `json:"-"`
	EditableText  string    `json:"-"`
	MentionLabels []string  `json:"-"`
	Bindings      []Binding `json:"-"`
}

var (
	// RawAtTagRe matches any raw <at ...> or </at> XML markup. A send rejects it in user-supplied or inbox reply text
	// on outbound-selected sends, so untrusted markup can never smuggle <at user_id="all"> into lark-cli or leak raw XML
	// to external plugins, and the tone adaptation counts it so a model cannot add one.
	RawAtTagRe = lazyre.New(`(?i)<\s*/?\s*at(?:\s|/|>|$)`)

	outboundExactAtTagRe = lazyre.New(`^<at\s+user_id="([^"]+)">([^<]*)</at>$`)
	outboundXMLEscaper   = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;")
	ErrMentionBad        = errors.New("invalid mention in message_send")
	ErrEditedEmpty       = errors.New("edited message text must not be blank")
	ErrEditedLimit       = errors.New("edited message text exceeds the 16000 UTF-8 byte limit")
	ErrEditedUTF8        = errors.New("edited message text must be valid UTF-8")
)

// IsUnsafeBidiRune reports whether r is a Unicode BiDi control (an embedding, override, isolate or mark).
func IsUnsafeBidiRune(r rune) bool {
	return r == 0x061C || r == 0x200E || r == 0x200F ||
		(r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069)
}

// stripUnsafeOutboundDisplay removes ANSI/CSI/OSC escape sequences, C0/C1
// control characters, Unicode Cf format/BiDi/zero-width controls, and invalid
// UTF-8 from untrusted remote read-only metadata (such as chat titles) or owner
// deny notes. Never call this on outgoing user-approved message text.
func stripUnsafeOutboundDisplay(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			i++
			if i >= len(s) {
				break
			}
			switch s[i] {
			case '[': // CSI: ESC [ <params> <intermediates> <final>
				i++
				for i < len(s) && s[i] >= 0x30 && s[i] <= 0x3f {
					i++
				}
				for i < len(s) && s[i] >= 0x20 && s[i] <= 0x2f {
					i++
				}
				if i < len(s) && s[i] >= 0x40 && s[i] <= 0x7e {
					i++
				}
			case ']': // OSC: ESC ] ... (BEL or ESC \)
				i++
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
			default:
				if s[i] >= 0x40 && s[i] <= 0x5f {
					i++
				}
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r == utf8.RuneError && size == 1 {
			continue
		}
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.Is(unicode.Cf, r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// HasUnsafeDisplay reports whether s contains ESC/ANSI, disallowed C0/C1
// control characters, Unicode BiDi controls, line/paragraph separators, or
// invalid UTF-8 bytes.
func HasUnsafeDisplay(s string, allowNewlines bool) bool {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			return true
		}
		i += size
		if r == 0x1b || r == 0x7f || (r >= 0x80 && r <= 0x9f) || IsUnsafeBidiRune(r) || r == 0x2028 || r == 0x2029 {
			return true
		}
		if r < 0x20 {
			if allowNewlines && (r == '\n' || r == '\r' || r == '\t') {
				continue
			}
			return true
		}
	}
	return false
}

// SanitizeDisplay cleans untrusted remote metadata into a bounded
// single-line display string safe to embed in approval cards.
func SanitizeDisplay(s string, maxRunes int) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(s)), " ")
	if maxRunes <= 0 {
		return clean
	}
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return clean
}

// SanitizeOwnerDenyNote strips ANSI/CSI/OSC, C0/C1 controls, NUL, BiDi
// controls, and invalid UTF-8 from an owner's rejection note and bounds it to
// at most maxRunes runes (at least 1; the root's clarify question bound) before forwarding it to the agent.
func SanitizeOwnerDenyNote(raw string, maxRunes int) string {
	clean := strings.Join(strings.Fields(stripUnsafeOutboundDisplay(raw)), " ")
	runes := []rune(clean)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes-1]) + "…"
	}
	return clean
}

// IsNumericMentionUserID reports whether id is a valid non-zero ASCII decimal
// user_id ("^[0-9]{1,32}$" with at least one non-zero digit).
func IsNumericMentionUserID(id string) bool {
	if len(id) == 0 || len(id) > maxOutboundNumericMentionBytes {
		return false
	}
	hasNonZero := false
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
		if id[i] != '0' {
			hasNonZero = true
		}
	}
	return hasNonZero
}

// classifyOutboundMentionUserID validates and classifies a Feishu/Lark mention
// identifier into "all" (case-folded), an exact open_id ("ou_" + 1..125 ASCII
// letters/digits/underscore/hyphen), or a pure non-zero numeric user_id
// ("^[0-9]{1,32}$"). Leading or trailing whitespace is rejected fail-closed.
// supportsLarkAt is true only for "all" and "ou_..." (numeric IDs bind on the
// lark connector and degrade honestly to plain text on lark-cli).
func classifyOutboundMentionUserID(raw string) (canon string, isAll bool, supportsLarkAt bool, ok bool) {
	if raw == "" || strings.TrimSpace(raw) != raw || len(raw) > 128 {
		return "", false, false, false
	}
	if strings.EqualFold(raw, "all") {
		return "all", true, true, true
	}
	if strings.HasPrefix(raw, "ou_") {
		if len(raw) < 4 {
			return "", false, false, false
		}
		for _, ch := range raw[3:] {
			if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
				return "", false, false, false
			}
		}
		return raw, false, true, true
	}
	if IsNumericMentionUserID(raw) {
		return raw, false, false, true
	}
	return "", false, false, false
}

// normalizeMentionUserID validates an outbound mention identifier:
// "all" (case-folded), an exact "ou_..." open_id, or a pure numeric user_id
// ("^[0-9]{1,32}$").
func normalizeMentionUserID(raw string) (canon string, isAll bool, ok bool) {
	canon, isAll, _, ok = classifyOutboundMentionUserID(raw)
	return canon, isAll, ok
}

// NormalizeLarkCLIAtUserID validates strictly those identifiers that lark-cli
// can render as a legal <at user_id="..."> XML tag: only "all" and "ou_...".
// Pure numeric user_id values MUST NOT be rendered as <at> tags for lark-cli.
func NormalizeLarkCLIAtUserID(raw string) (canon string, isAll bool, ok bool) {
	canon, isAll, supportsLarkAt, ok := classifyOutboundMentionUserID(raw)
	if !ok || !supportsLarkAt {
		return "", false, false
	}
	return canon, isAll, true
}

func isAllOutboundMentionLabel(label string) bool {
	switch strings.ToLower(strings.TrimSpace(label)) {
	case "all", "everyone", "所有人", "全体成员", "全員": // i18n-ignore: matches Feishu/Lark localized @all mention labels in input text
		return true
	}
	return false
}

func xmlEscapeOutboundMention(name string) string {
	return outboundXMLEscaper.Replace(name)
}

func FormatAtTag(userID, wireName string) (string, error) {
	canon, _, ok := NormalizeLarkCLIAtUserID(userID)
	if !ok {
		return "", fmt.Errorf("%w: invalid lark-cli <at> user_id", ErrMentionBad)
	}
	return `<at user_id="` + canon + `">` + xmlEscapeOutboundMention(wireName) + `</at>`, nil
}

func plainOutboundMentionText(b Binding) string {
	if b.wireName != "" {
		return "@" + b.wireName
	}
	if b.Token != "" {
		return "@" + b.Token
	}
	return "@" + b.UserID
}

// formatOutboundMentionForLarkCLI renders a validated binding for lark-cli:
// "ou_..." and "all" become XML-escaped <at user_id="..."> tags; pure numeric
// user_id bindings degrade honestly to plain text "@Name" and never emit an
// invalid <at user_id="12345"> tag.
func formatOutboundMentionForLarkCLI(b Binding) (string, error) {
	if b.SupportsLarkAt {
		return FormatAtTag(b.UserID, b.wireName)
	}
	return plainOutboundMentionText(b), nil
}

func mentionBaseToken(userID, wireName string, isAll bool) string {
	label := wireName
	if label == "" {
		if isAll {
			label = "all"
		} else {
			label = userID
		}
	}
	if isAll && !isAllOutboundMentionLabel(label) {
		label += " (all)"
	}
	return label
}

type outboundRawLine struct {
	Start int    `json:"-"`
	End   int    `json:"-"` // exclusive byte offset including eol
	Body  string `json:"-"`
	eol   string
}

// SplitLines splits text on \r\n, \n, and bare \r uniformly while
// preserving exact byte offsets and original line endings.
func SplitLines(text string) []outboundRawLine {
	var lines []outboundRawLine
	for start := 0; start < len(text); {
		i := start
		for i < len(text) && text[i] != '\n' && text[i] != '\r' {
			i++
		}
		if i >= len(text) {
			lines = append(lines, outboundRawLine{Start: start, End: len(text), Body: text[start:]})
			break
		}
		eol := text[i : i+1]
		next := i + 1
		if text[i] == '\r' && i+1 < len(text) && text[i+1] == '\n' {
			eol = "\r\n"
			next = i + 2
		}
		lines = append(lines, outboundRawLine{Start: start, End: next, Body: text[start:i], eol: eol})
		start = next
	}
	return lines
}

type outboundSpan struct {
	start int
	end   int
	isAt  bool
}

// parseMentionFenceOpen parses a CommonMark opening code fence line: optional
// leading spaces/tabs, 3+ identical backticks or tildes; backtick info strings
// must not contain backticks (preventing single-line ```@Alice``` from opening
// a multi-line fence).
func parseMentionFenceOpen(line string) (fenceChar byte, fenceLen int, ok bool) {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, false
	}
	ch := line[i]
	start := i
	for i < len(line) && line[i] == ch {
		i++
	}
	n := i - start
	if n < 3 {
		return 0, 0, false
	}
	if ch == '`' && strings.IndexByte(line[i:], '`') >= 0 {
		return 0, 0, false
	}
	return ch, n, true
}

// isMentionFenceClose reports whether line closes an open CommonMark code fence
// of (fenceChar, fenceLen): optional leading spaces/tabs, >= fenceLen matching
// fence characters, and only optional trailing spaces/tabs.
func isMentionFenceClose(line string, fenceChar byte, fenceLen int) bool {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	start := i
	for i < len(line) && line[i] == fenceChar {
		i++
	}
	if i-start < fenceLen {
		return false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return i == len(line)
}

func matchHTTPSchemeLen(s string, idx int) int {
	rem := len(s) - idx
	if rem >= 8 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		(s[idx+4] == 's' || s[idx+4] == 'S') &&
		s[idx+5] == ':' && s[idx+6] == '/' && s[idx+7] == '/' {
		return 8
	}
	if rem >= 7 &&
		(s[idx] == 'h' || s[idx] == 'H') &&
		(s[idx+1] == 't' || s[idx+1] == 'T') &&
		(s[idx+2] == 't' || s[idx+2] == 'T') &&
		(s[idx+3] == 'p' || s[idx+3] == 'P') &&
		s[idx+4] == ':' && s[idx+5] == '/' && s[idx+6] == '/' {
		return 7
	}
	return 0
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func indexCaseFoldCloseAt(s string, from int) int {
	for i := from; i+5 <= len(s); i++ {
		if s[i] == '<' && s[i+1] == '/' &&
			(s[i+2] == 'a' || s[i+2] == 'A') &&
			(s[i+3] == 't' || s[i+3] == 'T') &&
			s[i+4] == '>' {
			return i
		}
	}
	return -1
}

// scanNonFencedOutboundSpans scans chunk [chunkStart, chunkEnd) in linear O(N)
// time for protected non-prose spans: inline code spans (1+ backticks),
// Markdown HTTP(S) links with single-level balanced [...] label and (...) URL,
// bare HTTP(S) URLs bounded cleanly before non-ASCII/CJK punctuation and , ; !,
// and <at ...>...</at> tags.
func scanNonFencedOutboundSpans(text string, chunkStart, chunkEnd int, dst []outboundSpan) []outboundSpan {
	if chunkEnd <= chunkStart {
		return dst
	}
	chunk := text[chunkStart:chunkEnd]
	noBacktickClose := map[int]int{} // tickLen -> exclusive lineEnd where no closing run exists
	noGtFrom := -1
	noAtCloseFrom := -1

	for i := 0; i < len(chunk); {
		switch chunk[i] {
		case '`':
			ticks := 1
			for i+ticks < len(chunk) && chunk[i+ticks] == '`' {
				ticks++
			}
			if endLine, failed := noBacktickClose[ticks]; failed && i < endLine {
				i += ticks
				continue
			}
			k := i + ticks
			found := -1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '`' {
					runLen := 1
					for k+runLen < len(chunk) && chunk[k+runLen] == '`' {
						runLen++
					}
					if runLen == ticks && k > i+ticks {
						found = k + runLen
						break
					}
					k += runLen
					continue
				}
				k++
			}
			if found > 0 {
				dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + found, isAt: false})
				i = found
				continue
			}
			noBacktickClose[ticks] = k
			i += ticks

		case '[':
			// Single-level balanced [...] label on one line, immediately followed by (http(s)://...) with single-level balanced (...).
			depth := 1
			k := i + 1
			for k < len(chunk) && chunk[k] != '\r' && chunk[k] != '\n' {
				if chunk[k] == '[' {
					if depth == 1 {
						depth = 2
					} else {
						depth = -1
						break
					}
				} else if chunk[k] == ']' {
					depth--
					if depth == 0 {
						break
					}
				}
				k++
			}
			if depth == 0 && k > i+1 && k+1 < len(chunk) && chunk[k+1] == '(' {
				urlStart := k + 2
				if schemeLen := matchHTTPSchemeLen(chunk, urlStart); schemeLen > 0 {
					schemeEnd := urlStart + schemeLen
					u := schemeEnd
					parenDepth := 0
					linkEnd := -1
					for u < len(chunk) {
						b := chunk[u]
						if b <= 0x20 || b == 0x7f || b == '<' || b == '>' {
							break
						}
						if b == '(' {
							if parenDepth == 0 {
								parenDepth = 1
							} else {
								break
							}
						} else if b == ')' {
							if parenDepth == 1 {
								parenDepth = 0
							} else {
								if u > schemeEnd {
									linkEnd = u + 1
								}
								break
							}
						}
						u++
					}
					if linkEnd > 0 {
						dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + linkEnd, isAt: false})
						i = linkEnd
						continue
					}
				}
			}
			i++

		case 'h', 'H':
			if schemeLen := matchHTTPSchemeLen(chunk, i); schemeLen > 0 {
				schemeEnd := i + schemeLen
				u := schemeEnd
				parenDepth := 0
				openParen := -1
				for u < len(chunk) {
					b := chunk[u]
					if b <= 0x20 || b >= 0x7f || b == '<' || b == '>' || b == '"' || b == '\'' || b == ',' || b == ';' || b == '!' {
						break
					}
					if b == '(' {
						if parenDepth == 0 {
							parenDepth = 1
							openParen = u
						} else {
							break
						}
					} else if b == ')' {
						if parenDepth == 1 {
							parenDepth = 0
							openParen = -1
						} else {
							break
						}
					}
					u++
				}
				if parenDepth > 0 && openParen >= schemeEnd {
					u = openParen
				}
				for u > schemeEnd && (chunk[u-1] == '.' || chunk[u-1] == '?' || chunk[u-1] == ':') {
					u--
				}
				if u > schemeEnd {
					dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + u, isAt: false})
					i = u
					continue
				}
			}
			i++

		case '<':
			if i+3 < len(chunk) &&
				(chunk[i+1] == 'a' || chunk[i+1] == 'A') &&
				(chunk[i+2] == 't' || chunk[i+2] == 'T') &&
				(chunk[i+3] == '>' || isASCIIWhitespace(chunk[i+3])) {
				openEnd := -1
				if noGtFrom < 0 || i+3 < noGtFrom {
					if rel := strings.IndexByte(chunk[i+3:], '>'); rel >= 0 {
						openEnd = i + 3 + rel
					} else {
						noGtFrom = i + 3
					}
				}
				if openEnd >= 0 {
					closeIdx := -1
					if noAtCloseFrom < 0 || openEnd+1 < noAtCloseFrom {
						closeIdx = indexCaseFoldCloseAt(chunk, openEnd+1)
						if closeIdx < 0 {
							noAtCloseFrom = openEnd + 1
						}
					}
					if closeIdx >= 0 {
						end := closeIdx + 5
						dst = append(dst, outboundSpan{start: chunkStart + i, end: chunkStart + end, isAt: true})
						i = end
						continue
					}
				}
			}
			i++

		default:
			i++
		}
	}
	return dst
}

// findProtectedOutboundSpans returns sorted, disjoint non-prose spans: closed
// CommonMark fenced code blocks (backticks and tildes), inline code spans,
// Markdown HTTP(S) links, bare HTTP(S) URLs, and <at ...>...</at> tags outside
// code/links/URLs.
func findProtectedOutboundSpans(text string) []outboundSpan {
	if text == "" {
		return nil
	}
	lines := SplitLines(text)
	var spans []outboundSpan

	chunkStart := 0
	for i := 0; i < len(lines); {
		if fenceChar, fenceLen, ok := parseMentionFenceOpen(lines[i].Body); ok {
			j := i + 1
			for j < len(lines) && !isMentionFenceClose(lines[j].Body, fenceChar, fenceLen) {
				j++
			}
			if j < len(lines) {
				spans = scanNonFencedOutboundSpans(text, chunkStart, lines[i].Start, spans)
				spans = append(spans, outboundSpan{start: lines[i].Start, end: lines[j].End, isAt: false})
				chunkStart = lines[j].End
				i = j + 1
				continue
			}
		}
		i++
	}
	spans = scanNonFencedOutboundSpans(text, chunkStart, len(text), spans)
	return spans
}

// Prepare parses valid inline <at user_id="...">Name</at> tags
// and optional structured mentions into a clean human-readable editableText
// (free of raw XML tags), readable mention labels for the approval card summary,
// and the validated Feishu wire text. Invalid or unsafe inline tags are left
// verbatim so nothing is silently hidden from the owner.
func Prepare(rawText string, structured []Mention) (Message, error) {
	if !utf8.ValidString(rawText) {
		return Message{}, errors.New("message text must be valid UTF-8")
	}
	if len(structured) > MaxMentions {
		return Message{}, fmt.Errorf("%w: at most %d mentions are allowed", ErrMentionBad, MaxMentions)
	}

	spans := findProtectedOutboundSpans(rawText)
	byUser := map[string]*Binding{}
	var ordered []*Binding
	validAt := map[int]string{} // span index -> canonical userID
	inlineBound := map[string]bool{}

	for idx, sp := range spans {
		if !sp.isAt {
			continue
		}
		m := outboundExactAtTagRe.FindStringSubmatch(rawText[sp.start:sp.end])
		if m == nil {
			continue
		}
		canonID, isAll, supportsLarkAt, ok := classifyOutboundMentionUserID(m[1])
		if !ok {
			continue
		}
		rawBody := m[2]
		if HasUnsafeDisplay(rawBody, false) {
			continue
		}
		unescaped := html.UnescapeString(rawBody)
		if HasUnsafeDisplay(unescaped, false) {
			continue
		}
		name := strings.TrimSpace(unescaped)
		if name != "" && (strings.Contains(name, "@") || utf8.RuneCountInString(name) > MaxMentionNameRunes) {
			continue
		}
		if existing, exists := byUser[canonID]; exists {
			// Reject conflicting inline names (including empty vs non-empty) so
			// card display and wire payload stay strictly 1:1 WYSIWYG.
			if existing.wireName != name {
				return Message{}, fmt.Errorf("%w: duplicate user_id has conflicting inline mention names", ErrMentionBad)
			}
		} else {
			b := &Binding{
				UserID:         canonID,
				wireName:       name,
				IsAll:          isAll,
				SupportsLarkAt: supportsLarkAt,
				order:          len(ordered),
			}
			byUser[canonID] = b
			ordered = append(ordered, b)
		}
		validAt[idx] = canonID
		inlineBound[canonID] = true
	}

	// Validate structured mentions strictly (fail closed).
	type cleanStructured struct {
		userID         string
		name           string
		isAll          bool
		supportsLarkAt bool
	}
	var extra []cleanStructured
	structByID := map[string]string{}
	structByName := map[string]string{}
	for _, m := range structured {
		canonID, isAll, supportsLarkAt, ok := classifyOutboundMentionUserID(m.UserID)
		if !ok {
			return Message{}, fmt.Errorf("%w: user_id must be an exact ou_ open_id, numeric user_id, or all", ErrMentionBad)
		}
		if m.Name == "" || strings.TrimSpace(m.Name) != m.Name || !utf8.ValidString(m.Name) ||
			HasUnsafeDisplay(m.Name, false) || strings.Contains(m.Name, "@") ||
			utf8.RuneCountInString(m.Name) > MaxMentionNameRunes {
			return Message{}, fmt.Errorf("%w: name must be a single clean non-empty line without @ (at most %d characters)", ErrMentionBad, MaxMentionNameRunes)
		}
		if prev, exists := structByID[canonID]; exists {
			if prev != m.Name {
				return Message{}, fmt.Errorf("%w: duplicate user_id has conflicting names", ErrMentionBad)
			}
			continue
		}
		if prevID, exists := structByName[m.Name]; exists && prevID != canonID {
			return Message{}, fmt.Errorf("%w: two mentioned users cannot share the same name", ErrMentionBad)
		}
		if existing, exists := byUser[canonID]; exists && existing.wireName != m.Name {
			return Message{}, fmt.Errorf("%w: mention name conflicts with inline tag for the same user_id", ErrMentionBad)
		}
		for _, existing := range ordered {
			if existing.UserID != canonID && existing.wireName == m.Name {
				return Message{}, fmt.Errorf("%w: mention name conflicts with another mentioned user", ErrMentionBad)
			}
		}
		structByID[canonID] = m.Name
		structByName[m.Name] = canonID
		extra = append(extra, cleanStructured{
			userID:         canonID,
			name:           m.Name,
			isAll:          isAll,
			supportsLarkAt: supportsLarkAt,
		})
	}
	for _, m := range extra {
		if _, exists := byUser[m.userID]; !exists {
			b := &Binding{
				UserID:         m.userID,
				wireName:       m.name,
				IsAll:          m.isAll,
				SupportsLarkAt: m.supportsLarkAt,
				order:          len(ordered),
			}
			byUser[m.userID] = b
			ordered = append(ordered, b)
		}
	}
	if len(ordered) > MaxMentions {
		return Message{}, fmt.Errorf("%w: at most %d distinct mentions are allowed", ErrMentionBad, MaxMentions)
	}

	// Assign display tokens and resolve all collisions to a fixpoint so every
	// binding has a globally unique @token (preventing @all or cross-user hijack).
	for _, b := range ordered {
		b.Token = mentionBaseToken(b.UserID, b.wireName, b.IsAll)
	}
	for {
		tokenCounts := make(map[string]int, len(ordered))
		for _, b := range ordered {
			tokenCounts[b.Token]++
		}
		collided := false
		for _, b := range ordered {
			if tokenCounts[b.Token] > 1 {
				b.Token = b.Token + " (" + b.UserID + ")"
				collided = true
			}
		}
		if !collided {
			break
		}
	}

	// Precompute canonical lark-cli wire representations for all bindings
	// (<at user_id="..."> for ou_/all; plain @Name for numeric user_id).
	wireTagByUser := make(map[string]string, len(ordered))
	for _, b := range ordered {
		tag, err := formatOutboundMentionForLarkCLI(*b)
		if err != nil {
			return Message{}, err
		}
		wireTagByUser[b.UserID] = tag
	}

	// Structured mentions not already embedded via inline <at> tags participate
	// in the single-pass raw prose scan, longest-name first.
	type proseCandidate struct {
		matchName string
		binding   *Binding
		wireTag   string
	}
	var candidates []proseCandidate
	for _, m := range extra {
		if inlineBound[m.userID] {
			continue
		}
		b := byUser[m.userID]
		candidates = append(candidates, proseCandidate{
			matchName: m.name,
			binding:   b,
			wireTag:   wireTagByUser[b.UserID],
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if len(candidates[i].matchName) != len(candidates[j].matchName) {
			return len(candidates[i].matchName) > len(candidates[j].matchName)
		}
		return candidates[i].binding.order < candidates[j].binding.order
	})

	// Single-pass scan over rawText: rewrite valid inline <at> spans and raw
	// prose @Name occurrences into editBuf and wireBuf simultaneously while
	// leaving fences, inline code, links, bare URLs, and invalid <at> spans intact.
	var editBuf, wireBuf strings.Builder
	editBuf.Grow(len(rawText))
	wireBuf.Grow(len(rawText))

	matchedInProse := map[string]bool{}
	writeProseGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := rawText[segStart:segEnd]
		if len(candidates) == 0 || !strings.ContainsRune(seg, '@') {
			editBuf.WriteString(seg)
			wireBuf.WriteString(seg)
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' && isMentionLeadingBoundary(rawText, segStart+i) {
				rest := seg[i+1:]
				matched := false
				for _, c := range candidates {
					if strings.HasPrefix(rest, c.matchName) && isMentionTrailingBoundary(rawText[segStart+i+1+len(c.matchName):]) {
						if !isMentionLeadingBoundaryPrefix(editBuf.String()) {
							editBuf.WriteByte(' ')
						}
						editBuf.WriteByte('@')
						editBuf.WriteString(c.binding.Token)
						wireBuf.WriteString(c.wireTag)
						matchedInProse[c.binding.UserID] = true
						i += 1 + len(c.matchName)
						matched = true
						break
					}
				}
				if matched {
					continue
				}
			}
			editBuf.WriteByte(seg[i])
			wireBuf.WriteByte(seg[i])
			i++
		}
	}

	pos := 0
	for idx, sp := range spans {
		writeProseGap(pos, sp.start)
		if uid, ok := validAt[idx]; ok {
			b := byUser[uid]
			// Preserve leading boundary in EditableText so editing does not fuse
			// @token onto an invalid leading prefix (e.g. "1.", "cc", or a preceding @token).
			if !isMentionLeadingBoundaryPrefix(editBuf.String()) {
				editBuf.WriteByte(' ')
			}
			editBuf.WriteByte('@')
			editBuf.WriteString(b.Token)
			// Preserve trailing boundary in EditableText if the original tag abutted an identifier character.
			if sp.end < len(rawText) && !isMentionTrailingBoundary(rawText[sp.end:]) {
				editBuf.WriteByte(' ')
			}
			if !b.SupportsLarkAt && !isMentionLeadingBoundaryPrefix(wireBuf.String()) {
				wireBuf.WriteByte(' ')
			}
			wireBuf.WriteString(wireTagByUser[b.UserID])
			if !b.SupportsLarkAt && sp.end < len(rawText) && !isMentionTrailingBoundary(rawText[sp.end:]) {
				wireBuf.WriteByte(' ')
			}
		} else {
			raw := rawText[sp.start:sp.end]
			editBuf.WriteString(raw)
			wireBuf.WriteString(raw)
		}
		pos = sp.end
	}
	writeProseGap(pos, len(rawText))

	editableText := editBuf.String()
	wireText := wireBuf.String()

	// Prepend any structured mentions that were neither inline nor matched in raw prose.
	var toPrepend []*Binding
	for _, m := range extra {
		if inlineBound[m.userID] || matchedInProse[m.userID] {
			continue
		}
		toPrepend = append(toPrepend, byUser[m.userID])
	}
	if len(toPrepend) > 0 {
		var editPrefix, wirePrefix strings.Builder
		for _, b := range toPrepend {
			editPrefix.WriteByte('@')
			editPrefix.WriteString(b.Token)
			editPrefix.WriteByte(' ')
			wirePrefix.WriteString(wireTagByUser[b.UserID])
			wirePrefix.WriteByte(' ')
		}
		editableText = editPrefix.String() + editableText
		wireText = wirePrefix.String() + wireText
	}

	bindings := make([]Binding, len(ordered))
	labels := make([]string, len(ordered))
	for i, b := range ordered {
		bindings[i] = *b
		labels[i] = "@" + b.Token
	}
	return Message{
		WireText:      wireText,
		EditableText:  editableText,
		MentionLabels: labels,
		Bindings:      bindings,
	}, nil
}

// ApplyEdit validates owner-edited text and safely restores
// <at user_id="...">escapedName</at> tags for bound @tokens still present in
// prose. Mentions removed by the owner are pruned; unverified @names stay plain
// text; final UTF-8 byte length is enforced after tag restoration (fail-closed).
func ApplyEdit(orig Message, edited string) (wireText string, changed bool, err error) {
	if !utf8.ValidString(edited) {
		return "", false, ErrEditedUTF8
	}
	if strings.TrimSpace(edited) == "" {
		return "", false, ErrEditedEmpty
	}
	if edited == orig.EditableText {
		// Unchanged editable body keeps the exact original wire representation.
		if len(orig.WireText) > MaxMessageBytes {
			return "", false, ErrEditedLimit
		}
		return orig.WireText, false, nil
	}
	wire := edited
	if len(orig.Bindings) > 0 {
		wire, err = replaceOutboundMentionTokens(edited, orig.Bindings)
		if err != nil {
			return "", false, err
		}
	}
	if strings.TrimSpace(wire) == "" {
		return "", false, ErrEditedEmpty
	}
	if len(wire) > MaxMessageBytes {
		return "", false, ErrEditedLimit
	}
	return wire, wire != orig.WireText, nil
}

func IsEmailLocalChar(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '.' || b == '_' || b == '%' || b == '+' || b == '-'
}

func IsCJK(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

// isMentionLeadingBoundaryPrefix reports whether a '@' immediately following
// prefix sits at a valid leading mention boundary. Start of text, whitespace,
// CJK characters (e.g. "请@Alice今天看下"), and non-email-local punctuation
// (including CJK punctuation such as "（@Alice）", "：@Alice", "、@Alice")
// are valid. ASCII email-local characters ([A-Za-z0-9._%+-], such as
// "cc@Alice", "user@Alice.example.com", "1.@Alice") and non-CJK letters/digits
// (e.g. "café@Alice") are rejected.
func isMentionLeadingBoundaryPrefix(prefix string) bool {
	if prefix == "" {
		return true
	}
	last := prefix[len(prefix)-1]
	if last < utf8.RuneSelf {
		return !IsEmailLocalChar(last)
	}
	r, _ := utf8.DecodeLastRuneInString(prefix)
	if IsCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r))
}

// isMentionLeadingBoundary reports whether the '@' at byte offset atIdx in
// text satisfies the unified leading mention boundary rule shared across
// inbox_suggest, inbox_senders_api, and this package's mention checks.
func isMentionLeadingBoundary(text string, atIdx int) bool {
	if atIdx <= 0 {
		return true
	}
	return isMentionLeadingBoundaryPrefix(text[:atIdx])
}

// isMentionTrailingBoundary allows non-spaced CJK prose immediately following a
// mention (e.g. "请@Alice今天看下" or "请@张三今天看下") while still rejecting
// identifier/Latin continuations such as "@AliceSmith", "@Alice_2", "@Alice1",
// "@Alice\u0301", or "@Alicehttps://example.com".
func isMentionTrailingBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if IsCJK(r) {
		return true
	}
	return !(unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || r == '_' || r == '-')
}

type ProseMentionCandidate struct {
	Name  string `json:"-"`
	Order int    `json:"-"`
}

type proseMentionHit struct {
	Start int `json:"-"` // byte offset of '@' in text
	End   int `json:"-"` // exclusive byte offset past name in text
	Order int `json:"-"` // candidate.order
}

// FindProseMentionHits is the single shared single-pass prose @mention scanner
// used by inbox_suggest, inbox_senders_api, and this package's mention checks. It skips
// fenced code blocks, inline code spans, Markdown HTTP(S) links, bare HTTP(S)
// URLs, and <at ...>...</at> tags, enforces unified leading and trailing
// mention boundaries, and resolves overlapping names longest-first.
func FindProseMentionHits(text string, candidates []ProseMentionCandidate) []proseMentionHit {
	if len(candidates) == 0 || text == "" || !strings.ContainsRune(text, '@') {
		return nil
	}
	sorted := make([]ProseMentionCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.Name != "" {
			sorted = append(sorted, c)
		}
	}
	if len(sorted) == 0 {
		return nil
	}
	sort.Slice(sorted, func(i, j int) bool {
		if len(sorted[i].Name) != len(sorted[j].Name) {
			return len(sorted[i].Name) > len(sorted[j].Name)
		}
		return sorted[i].Order < sorted[j].Order
	})

	var hits []proseMentionHit
	scanGap := func(segStart, segEnd int) {
		if segEnd <= segStart {
			return
		}
		seg := text[segStart:segEnd]
		if !strings.ContainsRune(seg, '@') {
			return
		}
		for i := 0; i < len(seg); {
			if seg[i] == '@' && isMentionLeadingBoundary(text, segStart+i) {
				rest := seg[i+1:]
				matched := false
				for _, c := range sorted {
					if strings.HasPrefix(rest, c.Name) && isMentionTrailingBoundary(text[segStart+i+1+len(c.Name):]) {
						hits = append(hits, proseMentionHit{
							Start: segStart + i,
							End:   segStart + i + 1 + len(c.Name),
							Order: c.Order,
						})
						i += 1 + len(c.Name)
						matched = true
						break
					}
				}
				if matched {
					continue
				}
			}
			i++
		}
	}

	spans := findProtectedOutboundSpans(text)
	pos := 0
	for _, sp := range spans {
		scanGap(pos, sp.start)
		pos = sp.end
	}
	scanGap(pos, len(text))
	return hits
}

// replaceOutboundMentionTokens rewrites prose occurrences of @<binding.token>
// for lark-cli: valid ou_/all bindings become XML-escaped <at> tags while
// numeric user_id bindings stay plain text "@Name". Protected spans (fenced
// code blocks, inline code, links, bare URLs, and existing <at> tags) and
// invalid leading/trailing boundaries are never rewritten.
func replaceOutboundMentionTokens(text string, bindings []Binding) (string, error) {
	if len(bindings) == 0 || text == "" {
		return text, nil
	}
	rendered := make([]string, len(bindings))
	candidates := make([]ProseMentionCandidate, 0, len(bindings))
	for i, b := range bindings {
		tag, err := formatOutboundMentionForLarkCLI(b)
		if err != nil {
			return "", err
		}
		rendered[i] = tag
		if b.Token != "" {
			candidates = append(candidates, ProseMentionCandidate{Name: b.Token, Order: i})
		}
	}
	hits := FindProseMentionHits(text, candidates)
	if len(hits) == 0 {
		return text, nil
	}
	var out strings.Builder
	out.Grow(len(text))
	pos := 0
	for _, h := range hits {
		out.WriteString(text[pos:h.Start])
		out.WriteString(rendered[h.Order])
		pos = h.End
	}
	out.WriteString(text[pos:])
	return out.String(), nil
}

// PreparedMentions converts validated mention bindings into generic
// connectorwire.OutboundMention entries using the human-readable display token
// that appears literally after '@' in editableText.
func PreparedMentions(bindings []Binding) []connectorwire.OutboundMention {
	if len(bindings) == 0 {
		return nil
	}
	out := make([]connectorwire.OutboundMention, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, connectorwire.OutboundMention{
			Ref:  b.UserID,
			Name: b.Token,
		})
	}
	return out
}

// PreviewLabels splits validated mention bindings into genuinely
// bound @labels and plain-text degraded @labels for approval previews when no
// live connector prepare result is available.
func PreviewLabels(bindings []Binding, larkCLIOnly bool) (boundLabels, plainLabels []string) {
	if len(bindings) == 0 {
		return nil, nil
	}
	for _, b := range bindings {
		label := "@" + b.Token
		if larkCLIOnly && !b.SupportsLarkAt {
			plainLabels = append(plainLabels, label)
		} else {
			boundLabels = append(boundLabels, label)
		}
	}
	return boundLabels, plainLabels
}

// ParseLarkCLIDegradedHint extracts the degraded mention list emitted by
// larkcli.PrepareOutbound in any supported locale so approval card previews
// show plain-text warnings only for mentions that truly failed resolution.
func ParseLarkCLIDegradedHint(hint string) (list string, hasHint, truncated bool) {
	if hint == "" {
		return "", false, false
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		tpl := i18n.T(l, "assistant-outbound.larkcli_mentions_plain_text", i18n.Args{"mentions": "\x00"})
		prefix, suffix, ok := strings.Cut(tpl, "\x00")
		if !ok || prefix == "" {
			continue
		}
		idx := strings.Index(hint, prefix)
		if idx < 0 {
			continue
		}
		rest := strings.TrimSpace(hint[idx+len(prefix):])
		for _, bl := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			btpl := i18n.T(bl, "assistant-outbound.mentions_boundary_plain_text", i18n.Args{"mentions": "\x00"})
			bpre, bsuf, bok := strings.Cut(btpl, "\x00")
			if !bok {
				continue
			}
			if bpre != "" {
				if bi := strings.Index(rest, " "+bpre); bi >= 0 {
					rest = strings.TrimSpace(rest[:bi])
					break
				}
			} else if bsuf != "" && suffix != "" && strings.Contains(rest, bsuf) {
				if bi := strings.Index(rest, suffix+" @"); bi >= 0 {
					rest = rest[:bi+len(suffix)]
					break
				}
			}
		}
		if suffix != "" {
			if strings.HasSuffix(rest, suffix) {
				rest = strings.TrimSuffix(rest, suffix)
			} else {
				truncated = true
			}
		}
		rest = strings.TrimSpace(rest)
		if plus := strings.LastIndex(rest, " +"); plus >= 0 {
			head, digits := strings.TrimSpace(rest[:plus]), rest[plus+2:]
			if strings.Count(head, ", @") >= 2 && IsNumericMentionUserID(digits) && digits != "0" && digits != "1" {
				rest = head
				truncated = true
			}
		}
		return rest, true, truncated
	}
	return "", false, false
}

func MentionListContainsLabel(list, label string) bool {
	if list == "" || label == "" {
		return false
	}
	return list == label ||
		strings.HasPrefix(list, label+", @") ||
		strings.HasSuffix(list, ", "+label) ||
		strings.Contains(list, ", "+label+", @")
}

func formatMentionHintList(labels []string) string {
	const maxListed = 4
	if len(labels) <= maxListed {
		return strings.Join(labels, ", ")
	}
	return strings.Join(labels[:3], ", ") + fmt.Sprintf(" +%d", len(labels)-3)
}

func appendOutboundHint(existing, addition string) string {
	existing = strings.TrimSpace(existing)
	addition = strings.TrimSpace(addition)
	if addition == "" {
		return existing
	}
	if existing == "" {
		return addition
	}
	if strings.Contains(existing, addition) {
		return existing
	}
	if truncated := SanitizeDisplay(addition, 200); truncated != "" && strings.Contains(existing, truncated) {
		return existing
	}
	return existing + " " + addition
}

// hintContainsMentionTemplate reports whether existing already contains the
// static prefix of the localized hint template key in any supported locale, so
// hints already emitted by a connector are never appended a second time.
func hintContainsMentionTemplate(existing, key string) bool {
	if existing == "" {
		return false
	}
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		tpl := i18n.T(l, key, i18n.Args{"mentions": "\x00"})
		prefix, suffix, ok := strings.Cut(tpl, "\x00")
		if !ok {
			continue
		}
		if p := strings.TrimSpace(prefix); p != "" && strings.Contains(existing, p) {
			return true
		}
		if s := strings.TrimSpace(suffix); len([]rune(s)) >= 8 && strings.Contains(existing, s) {
			return true
		}
	}
	return false
}

// AnnotateMentionHints attaches localized boundary-mismatch hints
// (unmatchedPlain) to enabled sender options without modifying disabled or
// excluded options. larkcli plain-text mention degradation hints are emitted
// authoritatively by larkcli.PrepareOutbound after target-chat resolution.
func AnnotateMentionHints(lang i18n.Lang, options []assistantwire.InboxOutboundOption, unmatchedPlain []string) {
	if len(options) == 0 || len(unmatchedPlain) == 0 {
		return
	}
	boundaryHint := i18n.T(lang, "assistant-outbound.mentions_boundary_plain_text", i18n.Args{
		"mentions": formatMentionHintList(unmatchedPlain),
	})
	for i := range options {
		if options[i].Disabled {
			continue
		}
		if !hintContainsMentionTemplate(options[i].Hint, "assistant-outbound.mentions_boundary_plain_text") {
			options[i].Hint = appendOutboundHint(options[i].Hint, boundaryHint)
		}
	}
}

// SurvivingMentions returns only the validated mention bindings whose
// @<token> still appears in prose (outside code fences, inline code, links,
// bare URLs, email addresses, and raw <at> tags) in edited, preserving their
// original binding order and deduplicating repeated occurrences.
func SurvivingMentions(edited string, bindings []Binding) []connectorwire.OutboundMention {
	if len(bindings) == 0 || edited == "" || !strings.ContainsRune(edited, '@') {
		return nil
	}
	candidates := make([]ProseMentionCandidate, 0, len(bindings))
	for i, b := range bindings {
		if b.Token != "" {
			candidates = append(candidates, ProseMentionCandidate{Name: b.Token, Order: i})
		}
	}
	hits := FindProseMentionHits(edited, candidates)
	if len(hits) == 0 {
		return nil
	}
	survived := make(map[int]bool, len(hits))
	for _, h := range hits {
		survived[h.Order] = true
	}
	out := make([]connectorwire.OutboundMention, 0, len(survived))
	for i, b := range bindings {
		if survived[i] {
			out = append(out, connectorwire.OutboundMention{
				Ref:  b.UserID,
				Name: b.Token,
			})
		}
	}
	return out
}

const maxInboxMentionRefBytes = 128

// ValidInboxMentionRef reports whether raw is a safe non-empty mention reference token without whitespace or controls.
func ValidInboxMentionRef(raw string) bool {
	if raw == "" || len(raw) > maxInboxMentionRefBytes || !utf8.ValidString(raw) || strings.TrimSpace(raw) != raw {
		return false
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.IsSpace(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// HasInboxFormatControlRune reports whether s contains any Unicode format-control character (category Cf).
func HasInboxFormatControlRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			return true
		}
	}
	return false
}

// MentionPresentInText reports whether @name appears as a complete mention token in prose outside protected spans.
func MentionPresentInText(text, name string) bool {
	if text == "" || name == "" {
		return false
	}
	return len(FindProseMentionHits(text, []ProseMentionCandidate{{Name: name, Order: 0}})) > 0
}

// NormalizeReplyMentions validates and deduplicates explicit mention bindings submitted with a reply suggestion,
// enforcing the exact same validation, leading/trailing boundary, protected-span, and single-pass longest-first
// rules as the outbound send path so any accepted mention is guaranteed bindable.
func NormalizeReplyMentions(text string, raw []connectorwire.InboxMention) ([]connectorwire.InboxMention, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > MaxMentions {
		return nil, fmt.Errorf("mentions must contain at most %d entries", MaxMentions)
	}
	if RawAtTagRe.MatchString(text) {
		return nil, errors.New("use plain @name in text with mentions instead of raw <at> tags")
	}
	out := make([]connectorwire.InboxMention, 0, len(raw))
	byID := make(map[string]string, len(raw))
	byName := make(map[string]string, len(raw))
	for _, m := range raw {
		id := strings.TrimSpace(string(m.ID))
		if !ValidInboxMentionRef(id) {
			return nil, errors.New("each mention requires a valid non-empty id without whitespace or control characters")
		}
		name := m.Name
		if name == "" || strings.TrimSpace(name) != name || !utf8.ValidString(name) ||
			HasUnsafeDisplay(name, false) || HasInboxFormatControlRune(name) ||
			strings.ContainsAny(name, "@\r\n") || utf8.RuneCountInString(name) > MaxMentionNameRunes {
			return nil, fmt.Errorf("each mention name must be one clean trimmed non-empty line without @ (at most %d characters)", MaxMentionNameRunes)
		}
		dedupeKey := id
		if canon, _, isLark := NormalizeLarkCLIAtUserID(id); isLark {
			dedupeKey = canon
		}
		if prevName, exists := byID[dedupeKey]; exists {
			if prevName != name {
				return nil, errors.New("duplicate mention id has conflicting names")
			}
			continue
		}
		if prevID, exists := byName[name]; exists && prevID != dedupeKey {
			return nil, errors.New("two mentioned people cannot share the same name")
		}
		byID[dedupeKey] = name
		byName[name] = dedupeKey
		out = append(out, connectorwire.InboxMention{ID: connectorwire.MentionUserID(id), Name: name})
	}
	candidates := make([]ProseMentionCandidate, len(out))
	for i, m := range out {
		candidates[i] = ProseMentionCandidate{Name: m.Name, Order: i}
	}
	hits := FindProseMentionHits(text, candidates)
	matched := make(map[int]bool, len(hits))
	for _, h := range hits {
		matched[h.Order] = true
	}
	for i, m := range out {
		if !matched[i] {
			if strings.Contains(text, "@"+m.Name) {
				return nil, fmt.Errorf("mention %q must appear as a standalone @%s in prose (add a space before @ after letters, digits, or email characters, and keep it outside code, links, or URLs)", m.Name, m.Name)
			}
			return nil, fmt.Errorf("mention %q must appear as @%s in text", m.Name, m.Name)
		}
	}
	return out, nil
}

// ActiveReplyMentions retains only bound mentions whose complete @name token still appears in prose after user edits.
func ActiveReplyMentions(text string, mentions []connectorwire.InboxMention) []connectorwire.InboxMention {
	if len(mentions) == 0 || text == "" {
		return nil
	}
	candidates := make([]ProseMentionCandidate, 0, len(mentions))
	for i, m := range mentions {
		if m.ID != "" && m.Name != "" {
			candidates = append(candidates, ProseMentionCandidate{Name: m.Name, Order: i})
		}
	}
	hits := FindProseMentionHits(text, candidates)
	if len(hits) == 0 {
		return nil
	}
	survivedNames := make(map[string]bool, len(hits))
	for _, h := range hits {
		survivedNames[mentions[h.Order].Name] = true
	}
	out := make([]connectorwire.InboxMention, 0, len(mentions))
	for _, m := range mentions {
		if m.ID != "" && survivedNames[m.Name] {
			out = append(out, m)
		}
	}
	return out
}

// ValidatedInboxMention is one validated structured Inbox mention (unexported fields).
type ValidatedInboxMention struct {
	ref       string
	name      string
	larkCanon string
}

// ValidateInboxMentions strictly validates structured mentions, rejecting invalid tokens and conflicting mappings.
func ValidateInboxMentions(mentions []connectorwire.InboxMention) ([]ValidatedInboxMention, error) {
	if len(mentions) == 0 {
		return nil, nil
	}
	if len(mentions) > MaxMentions {
		return nil, ErrMentionBad
	}
	byRef := make(map[string]string, len(mentions))
	byName := make(map[string]string, len(mentions))
	out := make([]ValidatedInboxMention, 0, len(mentions))
	for _, m := range mentions {
		ref := string(m.ID)
		name := m.Name
		if !ValidInboxMentionRef(ref) {
			return nil, ErrMentionBad
		}
		if name == "" || strings.TrimSpace(name) != name || !utf8.ValidString(name) ||
			HasUnsafeDisplay(name, false) || HasInboxFormatControlRune(name) ||
			strings.Contains(name, "@") || utf8.RuneCountInString(name) > MaxMentionNameRunes {
			return nil, ErrMentionBad
		}
		canon, _, isLark := NormalizeLarkCLIAtUserID(ref)
		dedupeKey := ref
		if isLark {
			dedupeKey = canon
		}
		if prevName, exists := byRef[dedupeKey]; exists {
			if prevName != name {
				return nil, ErrMentionBad
			}
			continue
		}
		if prevRef, exists := byName[name]; exists && prevRef != dedupeKey {
			return nil, ErrMentionBad
		}
		byRef[dedupeKey] = name
		byName[name] = dedupeKey
		vm := ValidatedInboxMention{ref: ref, name: name}
		if isLark {
			vm.larkCanon = canon
		}
		out = append(out, vm)
	}
	return out, nil
}

// ScanInboxProseMentions performs a single-pass prose scan over rawText using FindProseMentionHits.
func ScanInboxProseMentions(rawText string, validated []ValidatedInboxMention, emitLarkXML bool) (string, []connectorwire.OutboundMention, error) {
	if len(validated) == 0 || !strings.ContainsRune(rawText, '@') {
		return rawText, nil, nil
	}
	candidates := make([]ProseMentionCandidate, len(validated))
	for i, c := range validated {
		candidates[i] = ProseMentionCandidate{Name: c.name, Order: i}
	}
	hits := FindProseMentionHits(rawText, candidates)
	if len(hits) == 0 {
		return rawText, nil, nil
	}
	tags := make(map[string]string, len(validated))
	if emitLarkXML {
		for _, c := range validated {
			if c.larkCanon == "" {
				continue
			}
			tag, err := FormatAtTag(c.larkCanon, c.name)
			if err != nil {
				return "", nil, err
			}
			tags[c.ref] = tag
		}
	}
	var (
		b       strings.Builder
		matched []connectorwire.OutboundMention
		seen    = map[string]struct{}{}
	)
	b.Grow(len(rawText))
	pos := 0
	for _, h := range hits {
		b.WriteString(rawText[pos:h.Start])
		c := validated[h.Order]
		if emitLarkXML {
			if tag, ok := tags[c.ref]; ok {
				b.WriteString(tag)
				if _, dup := seen[c.larkCanon]; !dup {
					seen[c.larkCanon] = struct{}{}
					matched = append(matched, connectorwire.OutboundMention{Ref: c.larkCanon, Name: c.name})
				}
			} else {
				b.WriteString(rawText[h.Start:h.End])
				if _, dup := seen[c.ref]; !dup {
					seen[c.ref] = struct{}{}
					matched = append(matched, connectorwire.OutboundMention{Ref: c.ref, Name: c.name})
				}
			}
		} else {
			b.WriteString(rawText[h.Start:h.End])
			if _, dup := seen[c.ref]; !dup {
				seen[c.ref] = struct{}{}
				matched = append(matched, connectorwire.OutboundMention{Ref: c.ref, Name: c.name})
			}
		}
		pos = h.End
	}
	b.WriteString(rawText[pos:])
	return b.String(), matched, nil
}

// InboxMentionsForPrepareDetail computes surviving prose-matched mentions and unmatched plain @Name labels.
func InboxMentionsForPrepareDetail(text string, mentions []connectorwire.InboxMention) (surviving []connectorwire.OutboundMention, unmatchedPlain []string) {
	if text == "" || len(mentions) == 0 || RawAtTagRe.MatchString(text) {
		return nil, nil
	}
	validated, err := ValidateInboxMentions(mentions)
	if err != nil || len(validated) == 0 {
		return nil, nil
	}
	_, surviving, err = ScanInboxProseMentions(text, validated, false)
	if err != nil {
		return nil, nil
	}
	matchedRef := make(map[string]bool, len(surviving))
	for _, m := range surviving {
		matchedRef[m.Ref] = true
	}
	seenUnmatched := make(map[string]struct{}, len(validated))
	for _, v := range validated {
		if matchedRef[v.ref] || !strings.Contains(text, "@"+v.name) {
			continue
		}
		name := SanitizeDisplay(v.name, MaxMentionNameRunes)
		if name == "" {
			continue
		}
		label := "@" + strings.TrimPrefix(name, "@")
		if _, dup := seenUnmatched[label]; dup {
			continue
		}
		seenUnmatched[label] = struct{}{}
		unmatchedPlain = append(unmatchedPlain, label)
	}
	return surviving, unmatchedPlain
}

// PrepareInboxOutboundPayload converts raw inbox reply text and structured InboxMention entries into wire text and surviving mentions.
func PrepareInboxOutboundPayload(rawText string, mentions []connectorwire.InboxMention, targetConnector string) (sendText, auditText string, wireMentions []connectorwire.OutboundMention, err error) {
	if !utf8.ValidString(rawText) {
		return "", "", nil, ErrEditedUTF8
	}
	if strings.TrimSpace(rawText) == "" {
		return "", "", nil, ErrEditedEmpty
	}
	if RawAtTagRe.MatchString(rawText) {
		return "", "", nil, ErrMentionBad
	}
	validated, err := ValidateInboxMentions(mentions)
	if err != nil {
		return "", "", nil, err
	}
	sendText, wireMentions, err = ScanInboxProseMentions(rawText, validated, targetConnector == "larkcli")
	if err != nil {
		return "", "", nil, err
	}
	auditText = sendText
	if strings.TrimSpace(sendText) == "" {
		return "", "", nil, ErrEditedEmpty
	}
	if len(sendText) > MaxMessageBytes {
		return "", "", nil, ErrEditedLimit
	}
	return sendText, auditText, wireMentions, nil
}
