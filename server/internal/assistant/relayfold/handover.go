// Hand-over records for quoted owner words passed between a direction's leads
// (#11699). The book owns its settings persistence and transition order; the
// assistant root keeps the relay queue and decides which conversations are
// leads. Wire fields stay exported on the unexported record behind Handover so
// the settings JSON and the root's existing test fixtures do not change shape.
//
//persona:layer library
package relayfold

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	HandoversKey         = "assistant.handovers"
	HandoverMemory       = 14 * 24 * time.Hour
	HandoversKept        = 64
	HandoverQueued       = "queued"
	HandoverDelivered    = "delivered"
	HandoverAnswered     = "answered"
	HandoverNotDelivered = "not_delivered"
	HandoverGone         = "gone"
)

// handoverMoves are the states a hand-over comes to each state from ("": a send not accepted yet). Nothing else moves
// it, so a state is never undone, and an answer needs a hand-over that went in.
var handoverMoves = map[string][]string{
	HandoverQueued:       {""},
	HandoverDelivered:    {"", HandoverQueued},
	HandoverAnswered:     {HandoverDelivered},
	HandoverNotDelivered: {HandoverQueued},
}

// handover is one hand-over of the owner's words.
type handover struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	ToTitle string `json:"to_title"`
	// Conversation and MessageID: where the owner wrote the words (the quote's; for a part of a message, that message).
	Conversation string    `json:"conversation"`
	MessageID    string    `json:"message_id"`
	State        string    `json:"state"`
	Code         string    `json:"code,omitempty"`
	At           time.Time `json:"at"`
	ChangedAt    time.Time `json:"changed_at"`
	AnswerAt     time.Time `json:"answer_at,omitzero"`
	ResentAt     time.Time `json:"resent_at,omitzero"`
}

// Handover is the persisted record. Its fields are the settings wire format.
type Handover = handover

// HandoverStore is the settings half of the assistant Store.
type HandoverStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// handoverBook holds the hand-overs. Mu is taken before the relay lock, never after it. M and Pending are exported
// only for the root's white-box tests, which age and inspect records directly; production goes through the methods.
type handoverBook struct {
	Mu      sync.Mutex
	Loaded  bool
	M       map[string]Handover
	Pending map[string]Handover
	// Replying: by hand-over, when a reply being sent now named it, in memory.
	Replying   map[string]time.Time
	replySeq   uint64
	replyClaim map[string]uint64

	deps atomic.Pointer[bookDeps]
}

// bookDeps is immutable after publication; store itself reads the Service's current store on every load.
type bookDeps struct {
	store func() HandoverStore
	logf  func(string, ...any)
}

// HandoverBook is the root service's value type; the alias keeps its name out of the exported-record ratchet.
type HandoverBook = handoverBook

// Bind supplies lazily-read settings and logging. The store function is called on every load, so test store swaps
// and manager store replacement take effect without rebinding.
func (b *HandoverBook) Bind(store func() HandoverStore, logf func(string, ...any)) {
	if b.deps.Load() == nil {
		b.deps.CompareAndSwap(nil, &bookDeps{store: store, logf: logf})
	}
}

func (b *HandoverBook) log(format string, args ...any) {
	d := b.deps.Load()
	if d != nil && d.logf != nil {
		d.logf(format, args...)
	}
}

func (b *HandoverBook) settings() HandoverStore {
	d := b.deps.Load()
	if d == nil || d.store == nil {
		return nil
	}
	return d.store()
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

func (b *HandoverBook) LoadLocked(ctx context.Context) bool {
	if b.Loaded {
		return true
	}
	m := map[string]Handover{}
	if st := b.settings(); st != nil {
		if _, err := st.Setting(ctx, HandoversKey, &m); err != nil {
			b.log("load hand-overs: %v", err)
			return false
		}
	}
	if m == nil {
		m = map[string]Handover{}
	}
	b.M, b.Loaded = m, true
	return true
}

// SaveLocked forgets entries older than HandoverMemory and, past HandoversKept, the oldest, then saves the rest.
func (b *HandoverBook) SaveLocked(now time.Time) {
	ids := make([]string, 0, len(b.M))
	for id, e := range b.M {
		if now.Sub(e.At) > HandoverMemory {
			delete(b.M, id)
			continue
		}
		ids = append(ids, id)
	}
	if len(ids) > HandoversKept {
		slices.SortFunc(ids, func(x, y string) int { return b.M[x].At.Compare(b.M[y].At) })
		for _, id := range ids[:len(ids)-HandoversKept] {
			delete(b.M, id)
		}
	}
	st := b.settings()
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, HandoversKey, b.M); err != nil {
		b.log("save hand-overs: %v", err)
	}
}

// For starts a hand-over of the quoted owner words from to's conversation. It becomes an entry only once the send is
// accepted; the returned forget drops it when the send was refused before that.
func (b *HandoverBook) For(from, to, toTitle, conversation, messageID string) (string, func()) {
	now := time.Now().UTC()
	e := Handover{ID: "handover_" + randomID(8), From: from, To: to, ToTitle: toTitle,
		Conversation: conversation, MessageID: messageID, At: now, ChangedAt: now}
	b.Mu.Lock()
	if b.Pending == nil {
		b.Pending = map[string]Handover{}
	}
	b.Pending[e.ID] = e
	b.Mu.Unlock()
	return e.ID, func() {
		b.Mu.Lock()
		delete(b.Pending, e.ID)
		b.Mu.Unlock()
	}
}

func randomID(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

// Change runs change on id under the lock and saves when it changed something. A pending hand-over is offered with
// state ""; one past HandoverMemory is not offered.
func (b *HandoverBook) Change(id string, change func(e *Handover, now time.Time) bool) bool {
	if id == "" {
		return false
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if !b.LoadLocked(context.Background()) {
		return false
	}
	now := time.Now().UTC()
	if !b.ChangeLocked(id, now, change) {
		return false
	}
	b.SaveLocked(now)
	return true
}

// ChangeLocked is Change's step without the save; Mu is held and the book loaded.
func (b *HandoverBook) ChangeLocked(id string, now time.Time, change func(e *Handover, now time.Time) bool) bool {
	e, ok := b.M[id]
	if !ok {
		if e, ok = b.Pending[id]; !ok {
			return false
		}
	}
	if now.Sub(e.At) > HandoverMemory || !change(&e, now) {
		return false
	}
	b.M[id] = e
	delete(b.Pending, id)
	return true
}

// Move moves e to state (code: why it was not delivered) when the transition table allows it, and logs the change.
func (b *HandoverBook) Move(e *Handover, state, code string, now time.Time) bool {
	if !slices.Contains(handoverMoves[state], e.State) {
		return false
	}
	e.State, e.Code, e.ChangedAt = state, code, now
	what := state
	if code != "" {
		what += " (" + code + ")"
	}
	b.log("hand-over %s from %s to %s: %s", e.ID, shortID(e.From), shortID(e.To), what)
	return true
}

// Set moves id to state when its transition and check allow it, then saves. A pending one becomes an entry here.
func (b *HandoverBook) Set(id, state, code string, check func(Handover) bool) bool {
	return b.Change(id, func(e *Handover, now time.Time) bool {
		return (check == nil || check(*e)) && b.Move(e, state, code, now)
	})
}

// WentIn records that msg's hand-over went into to, and that the answer it carries answered another hand-over.
func (b *HandoverBook) WentIn(to, from, id, answers string, at time.Time) {
	b.Change(id, func(e *Handover, now time.Time) bool {
		if e.From != from || e.To != to || !b.Move(e, HandoverDelivered, "", now) {
			return false
		}
		if !e.AnswerAt.IsZero() {
			b.Move(e, HandoverAnswered, "", now)
		}
		return true
	})
	b.Change(answers, func(e *Handover, now time.Time) bool {
		if e.From != to || e.To != from {
			return false
		}
		if !ClaimHolds(*e, at) {
			b.log("hand-over %s from %s to %s: an answer named before it was sent again does not count",
				e.ID, shortID(e.From), shortID(e.To))
			return false
		}
		if e.State == HandoverQueued && e.AnswerAt.IsZero() {
			e.AnswerAt = now
			b.log("hand-over %s from %s to %s: an answer went in while it is in doubt",
				e.ID, shortID(e.From), shortID(e.To))
			return true
		}
		return b.Move(e, HandoverAnswered, "", now)
	})
}

// Retried forgets answers named before another try: an earlier answer went elsewhere.
func (b *HandoverBook) Retried(id string) {
	b.Change(id, func(e *Handover, now time.Time) bool {
		if e.State != HandoverQueued {
			return false
		}
		e.AnswerAt, e.ResentAt = time.Time{}, now
		b.log("hand-over %s from %s to %s: sent again; an answer named before does not count",
			e.ID, shortID(e.From), shortID(e.To))
		return true
	})
}

// Ended marks id as not delivered for good with code.
func (b *HandoverBook) Ended(id, code string) {
	b.Set(id, HandoverNotDelivered, code, nil)
}

// MovedLocked repoints queued hand-overs to another receiver, or ends them when to is empty. The caller holds Mu,
// taken before the relay lock, so the hand-overs change before the queue that moves them is saved.
func (b *HandoverBook) MovedLocked(ids []string, to, title string) {
	if len(ids) == 0 || !b.LoadLocked(context.Background()) {
		return
	}
	now := time.Now().UTC()
	changed := false
	for _, id := range ids {
		changed = b.ChangeLocked(id, now, func(e *Handover, now time.Time) bool {
			queued := false
			if e.State == "" { // its message is in the queue, its queued not written yet (queueRelay)
				queued = b.Move(e, HandoverQueued, "", now)
			}
			if to == "" {
				return b.Move(e, HandoverNotDelivered, HandoverGone, now) || queued
			}
			if e.State != HandoverQueued {
				return queued
			}
			b.log("hand-over %s from %s: its message moved from %s to %s",
				e.ID, shortID(e.From), shortID(e.To), shortID(to))
			e.To, e.ToTitle, e.ChangedAt = to, title, now
			e.AnswerAt, e.ResentAt = time.Time{}, now
			return true
		}) || changed
	}
	if changed {
		b.SaveLocked(now)
	}
}

type handoverMarks func(asker, replier string) (answered map[string][]time.Time, inDoubt map[string]bool)

// openToAnswerLocked selects the oldest eligible hand-over, preferring delivered requests to those in doubt.
// The caller holds Mu through selection and any subsequent claim.
func (b *HandoverBook) openToAnswerLocked(from, to string, marks handoverMarks) string {
	if !b.LoadLocked(context.Background()) {
		return ""
	}
	now := time.Now().UTC()
	var open []Handover
	for _, e := range b.M {
		if e.From == to && e.To == from && !ClaimHolds(e, b.Replying[e.ID]) && now.Sub(e.At) <= HandoverMemory &&
			(e.State == HandoverDelivered || e.State == HandoverQueued && e.AnswerAt.IsZero()) {
			open = append(open, e)
		}
	}
	if len(open) == 0 {
		return ""
	}
	var answered map[string][]time.Time
	var inDoubt map[string]bool
	if marks != nil {
		answered, inDoubt = marks(to, from)
	}
	slices.SortFunc(open, func(x, y Handover) int {
		if xd, yd := x.State == HandoverDelivered, y.State == HandoverDelivered; xd != yd {
			if xd {
				return -1
			}
			return 1
		}
		return cmp.Or(x.At.Compare(y.At), strings.Compare(x.ID, y.ID))
	})
	for _, e := range open {
		claimed := slices.ContainsFunc(answered[e.ID], func(at time.Time) bool { return ClaimHolds(e, at) })
		if claimed || e.State == HandoverQueued && !inDoubt[e.ID] {
			continue
		}
		return e.ID
	}
	return ""
}

// HasOpen reports whether a reply from this sender to this recipient could answer a hand-over without claiming it.
func (b *HandoverBook) HasOpen(from, to string, marks handoverMarks) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	return b.openToAnswerLocked(from, to, marks) != ""
}

// ToAnswer claims the hand-over a reply would answer and returns its ID and a release for the claim.
func (b *HandoverBook) ToAnswer(from, to string, marks handoverMarks) (string, func()) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	id := b.openToAnswerLocked(from, to, marks)
	if id == "" {
		return "", func() {}
	}
	if b.Replying == nil {
		b.Replying = map[string]time.Time{}
	}
	if b.replyClaim == nil {
		b.replyClaim = map[string]uint64{}
	}
	b.replySeq++
	claim := b.replySeq
	b.Replying[id] = time.Now().UTC()
	b.replyClaim[id] = claim
	return id, func() {
		b.Mu.Lock()
		if b.replyClaim[id] == claim {
			delete(b.Replying, id)
			delete(b.replyClaim, id)
		}
		b.Mu.Unlock()
	}
}

// ClaimHolds reports whether a reply at at still answers e: one before e was sent again or moved does not.
func ClaimHolds(e Handover, at time.Time) bool {
	return !at.IsZero() && !at.Before(e.ResentAt)
}

// Entry returns id as currently kept.
func (b *HandoverBook) Entry(id string) (Handover, bool) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if !b.LoadLocked(context.Background()) {
		return Handover{}, false
	}
	e, ok := b.M[id]
	return e, ok
}

// Kept reports that id is pending or inside the retention window.
func (b *HandoverBook) Kept(id string) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if _, ok := b.Pending[id]; ok {
		return true
	}
	if !b.LoadLocked(context.Background()) {
		return false
	}
	e, ok := b.M[id]
	return ok && time.Since(e.At) <= HandoverMemory
}

// HandedWords reports whether the quoted message messageID from conversation was delivered into lead.
func (b *HandoverBook) HandedWords(lead, conversation, messageID string) bool {
	if messageID == "" {
		return false
	}
	msg, _, _ := strings.Cut(messageID, "#")
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if !b.LoadLocked(context.Background()) {
		return false
	}
	for _, e := range b.M {
		id, _, _ := strings.Cut(e.MessageID, "#")
		if e.To == lead && id == msg && e.Conversation == conversation &&
			(e.State == HandoverDelivered || e.State == HandoverAnswered) {
			return true
		}
	}
	return false
}
