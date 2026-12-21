package kb

import (
	"context"
	"slices"
	"time"
)

// BodylessKinds resolves the kinds a bodyless list may read. An empty kind means the default document and meeting
// stubs; events are available when named explicitly.
func BodylessKinds(kind string) ([]string, bool) {
	switch kind {
	case "":
		return []string{KindDoc, KindMeeting}, true
	case KindDoc, KindMeeting, KindEvent:
		return []string{kind}, true
	default:
		return nil, false
	}
}

// EntryTime chooses an entry's modification time for recent feeds when requested, falling back to updated.
func EntryTime(en Entry, byModified bool) time.Time {
	if byModified && !en.ModifiedAt.IsZero() {
		return en.ModifiedAt
	}
	return en.Updated
}

// EntryObservedAt returns the later of the event or update time and first discovery in the KB.
func EntryObservedAt(en Entry) time.Time {
	return observedAt(en.Updated, en.Seen)
}

func observedAt(updated, firstSeen time.Time) time.Time {
	if updated.After(firstSeen) {
		return updated
	}
	return firstSeen
}

// FilterObservedSince drops entries whose max(updated, seen) is before since. A zero since keeps every entry.
func FilterObservedSince(entries []Entry, since time.Time) []Entry {
	if since.IsZero() {
		return entries
	}
	return slices.DeleteFunc(slices.Clone(entries), func(en Entry) bool { return EntryObservedAt(en).Before(since) })
}

// BodylessEntriesPage returns one page of exact bodyless entries and the total before paging. It uses metadata only.
func (e *Engine) BodylessEntriesPage(ctx context.Context, kinds []string, excludeSource string, observedSince time.Time,
	hide func(sensitive bool, category string) bool, offset, limit int) ([]Entry, int, error) {
	found, err := e.bodylessItemsFiltered(ctx, kinds, excludeSource, -1, observedSince, hide)
	if err != nil {
		return nil, 0, err
	}
	total := len(found)
	start, end, _ := Page(total, max(0, offset), max(0, limit))
	out := make([]Entry, 0, end-start)
	for _, it := range found[start:end] {
		out = append(out, itemEntry(it.Kind, it))
	}
	return out, total, nil
}

// bodylessFilter narrows a bodyless-item read before its limit is applied. Hide receives the same effective
// sensitivity and category that kb.list derives from the item's own metadata, so callers never need a body read.
type bodylessFilter struct {
	observedSince time.Time
	hide          func(sensitive bool, category string) bool
}

// allows applies visibility first, then the observation-time floor. The memo is request-local and avoids resolving
// the same kind/id more than once when a caller evaluates linked evidence as well.
func (f bodylessFilter) allows(kind string, it *Item, memo *VisibilityMemo) bool {
	if f.hide != nil {
		en := itemEntry(kind, it)
		if memo.Hidden(kind, it.ID, func() bool { return f.hide(en.Sensitive, en.Category) }) {
			return false
		}
	}
	return f.observedSince.IsZero() || !observedAt(it.At, it.Seen).Before(f.observedSince)
}
