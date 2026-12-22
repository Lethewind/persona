// todo_dedup.go is the structured todo/concern push reservation book. Owner-ask pushes ring once per
// reason or state while waiting on the owner: "todo:<id>:<reason>" (assistantwire.TodoPushKey) and
// "concern:<id>:<state>". Legacy keys ("todo:<id>@<round>") and unstructured keys are unaffected.
// Repeat pushes with the same structured key within the window are held regardless of push level
// (including P0). For concerns, moving to another state releases the earlier state; EventFleetResolved
// releases the to-do, concern, or tracked card. The book is concurrency-safe and takes the clock from
// the caller; it has no Hub, Store or I/O dependency.
package pushburst

import (
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DefaultTodoPushWindow is how long one structured key stays quiet after a push rang.
const DefaultTodoPushWindow = 12 * time.Hour

type todoPushEntry struct {
	at    time.Time
	token uint64
}

type todoPushCardEntry struct {
	key   string
	token uint64
}

// TodoPushReservation names one atomic structured-key reservation held while push grading runs.
// Fields stay unexported: the root Pusher only passes the value back to Settle.
type TodoPushReservation struct {
	canonical string
	kind      string
	id        string
	cardID    string
	token     uint64
}

// TodoPushBook tracks when each structured todo/concern push key last rang and linked card IDs.
// Its zero value is ready to use with the default window.
type TodoPushBook struct {
	mu    sync.Mutex
	next  uint64
	at    map[string]todoPushEntry
	cards map[string][]todoPushCardEntry
}

// StructuredPushKeyParts splits a structured todo/concern key into its kind, id and reason/state.
func StructuredPushKeyParts(key string) (kind, id, token string, ok bool) {
	if id, reason, matched := assistantwire.TodoPushKeyParts(key); matched {
		return "todo", id, reason, true
	}
	rest, found := strings.CutPrefix(strings.TrimSpace(key), "concern:")
	if !found || strings.Contains(rest, "@") {
		return "", "", "", false
	}
	id, state, found := strings.Cut(rest, ":")
	id, state = strings.TrimSpace(id), strings.TrimSpace(state)
	if !found || id == "" || state == "" {
		return "", "", "", false
	}
	return "concern", id, state, true
}

// ConcernOfResolvedCard returns the concern id a resolved card names, or "" for other cards.
func ConcernOfResolvedCard(cardID string) string {
	cardID = strings.TrimSpace(cardID)
	if rest, ok := strings.CutPrefix(cardID, "concern-ask:"); ok {
		return strings.TrimSpace(rest)
	}
	if rest, ok := strings.CutPrefix(cardID, "concern:"); ok {
		id, _, _ := strings.Cut(rest, ":")
		return strings.TrimSpace(id)
	}
	return ""
}

func deletePrefixedLocked(b *TodoPushBook, skip string, prefixes ...string) {
	has := func(s string) bool {
		for _, p := range prefixes {
			if strings.HasPrefix(s, p) {
				return true
			}
		}
		return false
	}
	for k := range b.at {
		if k != skip && has(k) {
			delete(b.at, k)
		}
	}
	for cid, entries := range b.cards {
		kept := entries[:0]
		for _, mapped := range entries {
			if mapped.key == skip || !has(mapped.key) {
				kept = append(kept, mapped)
			}
		}
		if len(kept) == 0 {
			delete(b.cards, cid)
		} else {
			b.cards[cid] = kept
		}
	}
}

func removeCardTokenLocked(b *TodoPushBook, cardID string, token uint64) {
	if cardID == "" {
		return
	}
	entries := b.cards[cardID]
	if len(entries) == 0 {
		return
	}
	kept := entries[:0]
	for _, mapped := range entries {
		if mapped.token != token {
			kept = append(kept, mapped)
		}
	}
	if len(kept) == 0 {
		delete(b.cards, cardID)
	} else {
		b.cards[cardID] = kept
	}
}

// Reserve reserves a structured key without a linked card.
func (b *TodoPushBook) Reserve(now time.Time, key string) (TodoPushReservation, bool) {
	return b.ReserveCard(now, key, "")
}

// ReserveCard reserves a structured todo/concern key before push grading runs so concurrent
// duplicates cannot slip through. Callers must invoke Settle once grading completes: only an allowed
// push retains the window lock (and clears earlier concern states); a held or dropped push releases
// this token without affecting prior states. A nil book or unstructured key succeeds without state.
func (b *TodoPushBook) ReserveCard(now time.Time, key, cardID string) (TodoPushReservation, bool) {
	if b == nil {
		return TodoPushReservation{}, true
	}
	kind, id, token, ok := StructuredPushKeyParts(key)
	if !ok {
		return TodoPushReservation{}, true
	}
	canonical := kind + ":" + id + ":" + token
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, entry := range b.at {
		if now.Sub(entry.at) >= DefaultTodoPushWindow {
			delete(b.at, k)
		}
	}
	for cid, entries := range b.cards {
		kept := entries[:0]
		for _, mapped := range entries {
			if entry, alive := b.at[mapped.key]; alive && entry.token == mapped.token {
				kept = append(kept, mapped)
			}
		}
		if len(kept) == 0 {
			delete(b.cards, cid)
		} else {
			b.cards[cid] = kept
		}
	}
	if entry, seen := b.at[canonical]; seen && now.Sub(entry.at) < DefaultTodoPushWindow {
		return TodoPushReservation{}, false
	}
	b.next++
	cid := strings.TrimSpace(cardID)
	res := TodoPushReservation{
		canonical: canonical,
		kind:      kind,
		id:        id,
		cardID:    cid,
		token:     b.next,
	}
	if b.at == nil {
		b.at = map[string]todoPushEntry{}
	}
	b.at[canonical] = todoPushEntry{at: now, token: res.token}
	if cid != "" {
		if b.cards == nil {
			b.cards = map[string][]todoPushCardEntry{}
		}
		b.cards[cid] = append(b.cards[cid], todoPushCardEntry{key: canonical, token: res.token})
	}
	return res, true
}

// Settle completes a reservation. An allowed push keeps the lock and releases the earlier states
// of the same concern; a denied push releases the reservation token. A stale token is ignored.
func (b *TodoPushBook) Settle(res TodoPushReservation, allowed bool) {
	if b == nil || res.token == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.at[res.canonical]
	if !ok || cur.token != res.token {
		removeCardTokenLocked(b, res.cardID, res.token)
		return
	}
	if allowed {
		if res.kind == "concern" {
			deletePrefixedLocked(b, res.canonical, "concern:"+res.id+":")
		}
		return
	}
	delete(b.at, res.canonical)
	removeCardTokenLocked(b, res.cardID, res.token)
}

// ResolveTodo releases every structured key for one to-do or concern id.
func (b *TodoPushBook) ResolveTodo(id string) {
	id = strings.TrimSpace(id)
	if b == nil || id == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	deletePrefixedLocked(b, "", "todo:"+id+":", "concern:"+id+":")
}

// ResolveCard releases the structured keys linked to a resolved card. The root Pusher first lets
// the burst limiter clear its own per-card counts; this method only owns the structured book.
func (b *TodoPushBook) ResolveCard(cardID string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cid := strings.TrimSpace(cardID)
	if cid == "" {
		return
	}
	entries, ok := b.cards[cid]
	if !ok {
		return
	}
	delete(b.cards, cid)
	for _, mapped := range entries {
		if kind, id, _, valid := StructuredPushKeyParts(mapped.key); valid {
			deletePrefixedLocked(b, "", kind+":"+id+":")
			continue
		}
		delete(b.at, mapped.key)
	}
}
