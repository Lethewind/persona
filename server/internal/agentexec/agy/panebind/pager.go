package panebind

import (
	"sort"

	"github.com/nwverse/persona/server/internal/proto"
)

// Paging and tail-budget rules for AGY history pages. These are pure over the
// projected proto items; the node keeps the history projection, span wiring and
// tool-view attachment.

// Index is the first item with Seq >= seq.
func Index(items []proto.Item, seq int) int {
	return sort.Search(len(items), func(i int) bool { return items[i].Seq >= seq })
}

// After is the first item with Seq > seq.
func After(items []proto.Item, seq int) int {
	return sort.Search(len(items), func(i int) bool { return items[i].Seq > seq })
}

// UserInput reports whether an item is a user text/image input (image without
// a tool use id is a user-attached image).
func UserInput(it proto.Item) bool {
	return it.Role == "user" && (it.Kind == proto.KindText || (it.Kind == proto.KindImage && it.ToolUseID == ""))
}

// InlineBindMaxItems/Bytes bound the initial-bind inline snapshot.
const (
	InlineBindMaxItems  = 8
	InlineBindMaxBytes  = 32 << 10
	InitialTailMaxItems = 64
	InitialTailMaxBytes = 64 << 10
)

// TailWithinBudget reports whether items fit the initial tail size budget.
// itemSize is supplied by the node's transcript-light sizing so the leaf does
// not depend on the root helper.
func TailWithinBudget(items []proto.Item, maxItems, maxBytes int, itemSize func(proto.Item) int) bool {
	if len(items) == 0 || len(items) > maxItems {
		return false
	}
	total := 0
	for _, it := range items {
		total += itemSize(it)
		if total > maxBytes {
			return false
		}
	}
	return true
}

// LastTurnItems returns the items of the last user turn, or the tail within
// budget when that turn is too large.
func LastTurnItems(items []proto.Item, itemSize func(proto.Item) int) []proto.Item {
	if len(items) == 0 {
		return nil
	}
	start := -1
	for i := len(items) - 1; i >= 0; i-- {
		if UserInput(items[i]) {
			start = Index(items, items[i].Seq)
			break
		}
	}
	if start < 0 {
		start = Index(items, items[len(items)-1].Seq)
	}
	tail := items[start:]
	if TailWithinBudget(tail, InitialTailMaxItems, InitialTailMaxBytes, itemSize) {
		return tail
	}
	tipStart := Index(items, items[len(items)-1].Seq)
	return items[tipStart:]
}

// CanInlineInitialBind reports whether the first bind can carry the items
// inline within the item/byte budget.
func CanInlineInitialBind(items []proto.Item, itemSize func(proto.Item) int) bool {
	return TailWithinBudget(items, InlineBindMaxItems, InlineBindMaxBytes, itemSize)
}
