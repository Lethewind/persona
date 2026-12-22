package compat

import (
	"strings"
)

// ContextBlock describes one top-level <persona-context> or legacy context block in text.
// Attrs is the raw slice between the tag name and '>' (empty or whitespace-only for a bare snapshot tag).
type ContextBlock struct {
	start   int
	openEnd int
	closeAt int
	end     int
	attrs   string
}

// Start returns the byte offset of the opening tag.
func (b ContextBlock) Start() int { return b.start }

// OpenEnd returns the byte offset immediately after the opening tag.
func (b ContextBlock) OpenEnd() int { return b.openEnd }

// CloseAt returns the byte offset of the closing tag.
func (b ContextBlock) CloseAt() int { return b.closeAt }

// End returns the byte offset immediately after the closing tag.
func (b ContextBlock) End() int { return b.end }

// Attrs returns the raw slice between the tag name and ">".
func (b ContextBlock) Attrs() string { return b.attrs }

type contextTagToken struct {
	start   int
	end     int
	isClose bool
	attrs   string
}

var contextTokenRe = lazy(`(?s)<` + ContextPattern() + `(?:\s+[^<>]*)?>|</` + ContextPattern() + `\s*>`)

// HasContextTag reports whether s could contain a context block tag.
func HasContextTag(s string) bool {
	return strings.Contains(s, "-context")
}

// FindContextBlocks returns all top-level context blocks in s in linear O(len(s)) time.
//
// Matching is depth-aware so a block whose body contains unescaped nested <persona-context>...</persona-context>
// pairs stays whole instead of truncating at the inner closing tag. When a historical/unescaped block contains an
// unclosed literal opening tag (2 opens, 1 close), depth never returns to 0; the matcher falls back to the leftmost
// closing tag achieving the minimum positive depth so the outer block closes cleanly without swallowing subsequent
// valid blocks or trailing user text.
func FindContextBlocks(s string) []ContextBlock {
	if !HasContextTag(s) {
		return nil
	}
	raw := contextTokenRe().FindAllStringIndex(s, -1)
	if len(raw) < 2 {
		return nil
	}
	tokens := make([]contextTagToken, 0, len(raw))
	hasClose := false
	for _, loc := range raw {
		tok := s[loc[0]:loc[1]]
		if strings.HasPrefix(tok, "</") {
			tokens = append(tokens, contextTagToken{start: loc[0], end: loc[1], isClose: true})
			hasClose = true
			continue
		}
		if strings.HasSuffix(tok, "/>") {
			continue
		}
		nameEnd := strings.IndexAny(tok[1:], " \t\r\n>") + 1
		attrs := tok[nameEnd : len(tok)-1]
		tokens = append(tokens, contextTagToken{start: loc[0], end: loc[1], attrs: attrs})
	}
	if !hasClose || len(tokens) < 2 {
		return nil
	}
	m := len(tokens)
	bal := make([]int, m+1)
	for i, tok := range tokens {
		if tok.isClose {
			bal[i+1] = bal[i] - 1
		} else {
			bal[i+1] = bal[i] + 1
		}
	}
	match := make([]int, m)
	nextAtBal := make(map[int]int, m)
	minVal := m + 1
	minIdx := -1
	for i := m - 1; i >= 0; i-- {
		if tokens[i].isClose {
			v := bal[i+1]
			nextAtBal[v] = i
			if v <= minVal {
				minVal = v
				minIdx = i
			}
			match[i] = -1
			continue
		}
		if j, ok := nextAtBal[bal[i]]; ok {
			match[i] = j
		} else {
			match[i] = minIdx
		}
	}
	var blocks []ContextBlock
	for i := 0; i < m; {
		if tokens[i].isClose || match[i] < 0 {
			i++
			continue
		}
		j := match[i]
		blocks = append(blocks, ContextBlock{
			start:   tokens[i].start,
			openEnd: tokens[i].end,
			closeAt: tokens[j].start,
			end:     tokens[j].end,
			attrs:   tokens[i].attrs,
		})
		i = j + 1
	}
	return blocks
}

// FindLeadingContextBlocks returns the contiguous context blocks at the start of s (separated only by whitespace)
// and the byte offset immediately after the last leading block.
func FindLeadingContextBlocks(s string) ([]ContextBlock, int) {
	blocks := FindContextBlocks(s)
	if len(blocks) == 0 {
		return nil, 0
	}
	pos := 0
	count := 0
	for _, b := range blocks {
		if strings.TrimSpace(s[pos:b.start]) != "" {
			break
		}
		count++
		pos = b.end
	}
	return blocks[:count], pos
}

// StripContextBlocks replaces every top-level context block in s with replacement.
// When trimTrailingSpace is true, ASCII whitespace immediately following each removed block is also consumed.
func StripContextBlocks(s, replacement string, trimTrailingSpace bool) string {
	blocks := FindContextBlocks(s)
	if len(blocks) == 0 {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	prev := 0
	for _, b := range blocks {
		if b.start < prev {
			continue
		}
		out.WriteString(s[prev:b.start])
		out.WriteString(replacement)
		end := b.end
		if trimTrailingSpace {
			for end < len(s) && isASCIISpace(s[end]) {
				end++
			}
		}
		prev = end
	}
	out.WriteString(s[prev:])
	return out.String()
}

func isASCIISpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}
