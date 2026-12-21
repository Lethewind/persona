package turnread

import (
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
)

func sameTranscriptEntry(prev, cur proto.Item) bool {
	if cur.Seq > 0 && prev.Seq == cur.Seq {
		return true
	}
	if p, _, ok := strings.Cut(cur.ID, "#"); ok && p != "" {
		if q, _, ok2 := strings.Cut(prev.ID, "#"); ok2 && q == p {
			return true
		}
	}
	return false
}

// SplitLastTurn splits items at the last turn's prompt (the last user message not queued, as the node counts turns),
// preserving the complete transcript entry (same positive Seq or base ID prefix, including across intervening
// tool_result blocks) so mixed owner+automated entries cannot lose their owner provenance (B01, R9-01).
func SplitLastTurn(items []proto.Item) (earlier, last []proto.Item) {
	for i := len(items) - 1; i > 0; i-- {
		if it := items[i]; it.Role == "user" && it.Kind == proto.KindText && !it.Queued && strings.TrimSpace(it.Text) != "" {
			anchor := it
			for i > 0 && sameTranscriptEntry(items[i-1], anchor) {
				i--
			}
			return items[:i], items[i:]
		}
	}
	return nil, items
}
