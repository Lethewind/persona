// Transcript hit matching for sessions.search: the pure item-text selection,
// redacted snippet construction and newest-first match accumulation. The node
// owns opening and refreshing transcript files; these functions decide which
// items count and how the hit/snippet is shaped. They depend only on the
// leaf-safe transcript/proto/searchtext packages (never internal/node).
//
//persona:layer application
package sessionexec

import (
	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// SearchItemText is the text of it that sessions.search indexes, and the role a
// hit on it reports. ok is false for an item the search never looks inside
// (thinking, images, an injected or delivered message) or, without
// includeTools, a tool call or its output. The text is never redacted here:
// SearchHitFor redacts before a snippet is built.
func SearchItemText(it proto.Item, includeTools bool) (text, role string, ok bool) {
	if text, ok := searchtext.IndexText(it); ok {
		return text, it.Role, true
	}
	if !includeTools {
		return "", "", false
	}
	switch it.Kind {
	case proto.KindToolUse:
		text := it.ToolName
		if args := proto.RedactArgs(it.ToolInput); args != "" {
			text += "\n" + args
		}
		if text == "" {
			return "", "", false
		}
		return text, "tool", true
	case proto.KindToolResult:
		if it.Text == "" {
			return "", "", false
		}
		return it.Text, "tool", true
	default:
		return "", "", false
	}
}

// SearchHitFor returns the redacted snippet and match ranges for words in text,
// or ok=false when there is no showable hit. It redacts whole text before
// cutting the snippet; a match whose words a redaction span swallowed is dropped.
func SearchHitFor(text string, words []string) (snippet string, ranges [][2]int, ok bool) {
	sanitized, err := transcript.SanitizeShareText(text)
	if err != nil {
		return "", nil, false
	}
	if !searchtext.Matches(sanitized, words) {
		return "", nil, false
	}
	snippet, ranges = searchtext.Snippet(sanitized, words)
	return snippet, ranges, true
}

// SearchItemsForHits matches words against items, the visible items read from f
// (newest first). A cut item (proto.Item.FullSize) is read whole with f.Full
// before matching/redaction and dropped with no hit if that fails. It returns at
// most max hits, how many further matching items it found beyond that, and the
// total byte length of the returned snippets.
func SearchItemsForHits(f *transcript.File, items []proto.Item, words []string, includeTools bool, max int) (hits []devicewire.SearchHit, more, totalBytes int) {
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		text, role, ok := SearchItemText(it, includeTools)
		if !ok {
			continue
		}
		if !searchtext.Matches(text, words) {
			continue
		}
		if it.FullSize > 0 {
			full, err := f.Full(it.ID)
			if err != nil {
				continue // the line changed since the page copy was read: no hit, never a stale one
			}
			text, role, ok = SearchItemText(full, includeTools)
			if !ok || !searchtext.Matches(text, words) {
				continue
			}
		}
		if len(hits) >= max {
			more++
			continue
		}
		snippet, ranges, ok := SearchHitFor(text, words)
		if !ok {
			continue
		}
		hits = append(hits, devicewire.SearchHit{ItemID: devicewire.SearchItemID(it.ID), Seq: it.Seq, Role: devicewire.SearchHitRole(role), TS: it.TS, Snippet: snippet, Ranges: ranges})
		totalBytes += len(snippet)
	}
	return hits, more, totalBytes
}
