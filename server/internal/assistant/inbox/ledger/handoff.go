package ledger

import (
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// HandoffsMax is how many hand-offs an item keeps, the latest.
const HandoffsMax = 5

// Handoff is one hand-off of an item to a conversation, between the look at the item and the record of it. The message
// goes out in between, without any lock of the book.
type Handoff struct {
	b          *Book
	it         *record.InboxItem
	ref        Ref
	op         string
	listed     record.InboxItem
	to         assistantwire.SessionRef
	known      bool
	reused     bool
	title      string
	source     string
	generation uint64
	link       record.TaskLink
}

// HandoffTerms are what the item must still be for a hand-off: version is what the user saw, and generation the count
// of outside reviews it had, both optional. reuse asks for a conversation that is still working on the same message.
type HandoffTerms struct {
	version    string
	generation *uint64
	reuse      bool
}

func NewHandoffTerms(version string, generation *uint64, reuse bool) HandoffTerms {
	return HandoffTerms{version: version, generation: generation, reuse: reuse}
}

// BeginHandoff looks at the object r names before the hand-off op.
func (b *Book) BeginHandoff(r Ref, op string, terms HandoffTerms) (*Handoff, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.original(r)
	if it == nil || b.items[it.ID] != it {
		return nil, ErrNoItem
	}
	if terms.version != "" && terms.version != record.VersionOf(it) ||
		terms.generation != nil && (it.ExternalReview != nil || *terms.generation != it.ExternalReviewGen) {
		return nil, record.ErrSuggestionStale
	}
	h := b.handoffLocked(it, op)
	if terms.reuse {
		if to, ok := it.PendingConversation(); ok {
			h.to, h.reused, h.listed = to, true, it.Listed()
			return h, nil
		}
	}
	h.knownLocked()
	return h, nil
}

// RecordingHandoff looks at the item of a hand-off that happened elsewhere: only its record is to be kept. generation is
// the count of outside reviews the item had when the hand-off was asked for, nil when nobody kept it: one that waited
// while a review began has no say in the item any more.
func (b *Book) RecordingHandoff(id, op string, generation *uint64) (*Handoff, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return nil, ErrNoItem
	}
	h := b.handoffLocked(it, op)
	h.generation = inboxreconcile.HandoffGeneration(it.ExternalReviewGen, generation)
	h.knownLocked()
	return h, nil
}

// handoffLocked captures the authority of a hand-off before anything is sent.
func (b *Book) handoffLocked(it *record.InboxItem, op string) *Handoff {
	return &Handoff{b: b, it: it, ref: b.ref(it), op: op, title: textfmt.Clip(textfmt.OneLine(it.Title), 80), source: record.SuggestionReplyTarget(it), generation: it.ExternalReviewGen, link: it.TaskLink()}
}

func (h *Handoff) knownLocked() {
	if was := inboxreconcile.HandoffByOp(h.it.Handoffs, h.op); was != nil {
		h.to, h.known, h.listed = assistantwire.SessionRef{MachineID: was.MachineID, SessionID: was.SessionID}, true, h.it.Listed()
	}
}

// Ref names the item for the save and what follows.
func (h *Handoff) Ref() Ref { return h.ref }

// Known is the conversation this very hand-off went to before, with the item as listed.
func (h *Handoff) Known() (to assistantwire.SessionRef, listed record.InboxItem, known bool) {
	return h.to, h.listed, h.known
}

// Reused is the conversation that still works on the same message, with the item as listed.
func (h *Handoff) Reused() (to assistantwire.SessionRef, listed record.InboxItem, reused bool) {
	return h.to, h.listed, h.reused
}

// Title names the item to the conversation.
func (h *Handoff) Title() string { return h.title }

// Generation is the item's count of outside reviews when the hand-off was asked for.
func (h *Handoff) Generation() uint64 { return h.generation }

// Sent records the hand-off that went out. text says so on the item's history. reuse marks it as one a later hand-off
// of the same message may go on with.
func (h *Handoff) Sent(to assistantwire.SessionRef, text string, reuse bool, now time.Time) record.InboxItem {
	b, it := h.b, h.it
	b.mu.Lock()
	defer b.mu.Unlock()
	b.noteHandoffLocked(it, to, h.op, text, h.generation, now)
	if reuse {
		if was := inboxreconcile.HandoffByOp(it.Handoffs, h.op); was != nil {
			g := record.CurrentSuggestion(it)
			was.PendingSuggestion, was.SourceOf = g == nil || g.SourceOf != h.source, h.source
		}
	}
	return it.Listed()
}

// noteHandoffLocked keeps the hand-off on the item, and says so once a conversation. The caller holds mu.
func (b *Book) noteHandoffLocked(it *record.InboxItem, to assistantwire.SessionRef, op, text string, generation uint64, now time.Time) {
	b.linkHandoffLocked(it, to, op, record.InboxChainEntry{Kind: record.ChainHandling, Text: text}, generation, now)
}

func (b *Book) linkHandoffLocked(it *record.InboxItem, to assistantwire.SessionRef, op string, e record.InboxChainEntry, generation uint64, now time.Time) {
	it.Handoffs = inboxreconcile.AppendHandoff(it.Handoffs, assistantwire.InboxHandoff{MachineID: to.MachineID, SessionID: to.SessionID, At: now.UTC(), Op: op, ReviewGeneration: generation}, HandoffsMax)
	if slices.ContainsFunc(it.Chain, func(o record.InboxChainEntry) bool {
		return o.Kind == e.Kind && o.Link != nil && o.Link.SessionID == to.SessionID
	}) {
		return
	}
	e.At, e.Link = now.UTC(), &record.InboxChainLink{Type: record.LinkSession, MachineID: to.MachineID, SessionID: to.SessionID}
	b.ChainAdd(it, e)
}

// Link is what a to-do the item is handed to would be linked by, as the item was when the hand-off began.
func (h *Handoff) Link() record.TaskLink { return h.link }

// HandoffTask is the to-do whose conversation the item was handed to; done says the item needs no follow-up.
type HandoffTask struct {
	id, title string
	done      bool
}

func NewHandoffTask(id, title string, done bool) HandoffTask {
	return HandoffTask{id: id, title: title, done: done}
}

func (h *Handoff) linkTaskLocked(t HandoffTask, now time.Time) {
	if t.id != "" && h.b.items[h.it.ID] == h.it && h.it.LinksToTask() {
		h.it.FollowTask(t.id, t.title, now, t.done)
		h.b.Relist(h.it.ID)
	}
}

// Confirmed records a hand-off the user confirmed as the item's suggestion, with text, and the to-do it links to.
func (h *Handoff) Confirmed(to assistantwire.SessionRef, text string, edited bool, chain string, task HandoffTask, now time.Time) record.InboxItem {
	b, it := h.b, h.it
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ChainAdd(it, record.ConfirmedEntry(b.UserLang(), text, edited, now))
	b.noteHandoffLocked(it, to, h.op, chain, h.generation, now)
	h.linkTaskLocked(task, now)
	return it.Listed()
}

// NotTaken gives the suggestion back when the conversation certainly did not take it and nothing else happened to the
// item: the same card can be tried again.
func (h *Handoff) NotTaken(g *record.InboxSuggestion) record.InboxItem {
	b, it := h.b, h.it
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.items[it.ID] == it && it.Open() && it.Suggestion == nil && it.SuggestSeq == g.Version &&
		it.ReplyInstruction == nil && (it.Handling == nil || it.Handling.State != record.HandlingLooking) {
		it.Suggestion = inboxread.Clone(g)
		b.normalizeHandoff(it)
		b.Relist(it.ID)
	}
	return it.Listed()
}

// Failed puts the item back to the user. confirmed keeps on its history what the user confirmed.
func (h *Handoff) Failed(text string, edited, confirmed bool, now time.Time) record.InboxItem {
	b, it := h.b, h.it
	b.mu.Lock()
	defer b.mu.Unlock()
	if confirmed {
		b.ChainAdd(it, record.ConfirmedEntry(b.UserLang(), text, edited, now))
	}
	b.failHandlingLocked(it, i18n.T(b.UserLang(), "assistant-inbox_chain.failed_handoff"), now)
	return it.Listed()
}

// Recorded keeps a hand-off that happened elsewhere, unless the item went to an outside review since. generation is
// the count of reviews the caller saw, nil when it saw none; durable asks for exactly that one.
func (h *Handoff) Recorded(to assistantwire.SessionRef, toAgent bool, text string, task HandoffTask, generation *uint64, durable bool, now time.Time) (record.InboxItem, error) {
	b, it := h.b, h.it
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.items[it.ID] != it {
		return record.InboxItem{}, ErrNoItem
	}
	if it.CheckingRoute() || it.ExternalReview != nil || h.generation != it.ExternalReviewGen || !inboxreconcile.HandoffGenerationAllowed(it.ExternalReviewGen, generation, durable) {
		return record.InboxItem{}, ErrHandoffStale
	}
	e := record.InboxChainEntry{Kind: record.ChainHandling, Text: text, Via: record.ViaUser}
	if toAgent {
		e.Kind = record.ChainAgent
	}
	b.linkHandoffLocked(it, to, h.op, e, h.generation, now)
	h.linkTaskLocked(task, now)
	return it.Listed(), nil
}

// ErrHandoffStale: the item went to an outside review while it was handed over.
var ErrHandoffStale = errors.New("the item is under review")

// failHandlingLocked puts the item back to the user without a suggestion, for reason. The caller holds mu.
func (b *Book) failHandlingLocked(it *record.InboxItem, reason string, now time.Time) {
	it.Suggestion = nil
	if it.Agent != nil {
		it.Agent.Wake, it.Agent.TurnRetries = false, 0
		it.Agent.InterruptedByDisable = false // a later genuine failure supersedes an off-transition interruption
	}
	it.DropWakes()
	it.SetHandling(record.HandlingFailed, reason, now)
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainFailed, At: now.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain.failed"), Detail: reason})
}

// ReviewGeneration is the item's count of outside reviews; false for one the inbox does not have.
func (b *Book) ReviewGeneration(id string) (uint64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.items[id]; it != nil {
		return it.ExternalReviewGen, true
	}
	return 0, false
}

// HandoffStart is what a hand-off begins with: the item, and what a promise of the user's in it needs checked first.
type HandoffStart struct {
	ref     Ref
	promise *record.OwnerPromise
	source  string
	message string
}

// HandoffStart finds it; an item that holds a promise cannot be handed over once it was filed.
func (b *Book) HandoffStart(id string) (HandoffStart, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return HandoffStart{}, ErrNoItem
	}
	if it.Promised() && !it.Open() {
		return HandoffStart{}, record.ErrSuggestionStale
	}
	s := HandoffStart{ref: b.ref(it), source: it.Source, message: it.Last}
	if it.Promised() {
		promise := inboxread.Clone(*it.Connector.OwnerPromise)
		s.promise = &promise
	}
	return s, nil
}

// Promise is the promise of the user's it holds; nil for none.
func (s HandoffStart) Promise() *record.OwnerPromise { return s.promise }

// Ref names the item the start was taken for.
func (s HandoffStart) Ref() Ref { return s.ref }

// Source is where the item came from.
func (s HandoffStart) Source() string { return s.source }

// Message is what the item's newest message was called.
func (s HandoffStart) Message() string { return s.message }

// HandoffTarget names the item the inbox has under id now; false when it has none. It makes no open, promise, merge or
// review judgement.
func (b *Book) HandoffTarget(id string) (Ref, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	return b.ref(it), it != nil
}

// QueuedHandoffRefusal is why a queued hand-off of the object r names to the conversation to may not go out now; nil
// when it may. generation and version are what the client saw.
func (b *Book) QueuedHandoffRefusal(r Ref, to *assistantwire.SessionRef, generation *uint64, version string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.original(r)
	if it == nil {
		return ErrNoItem
	}
	switch {
	case to != nil && it.Agent != nil && to.SessionID == it.Agent.SessionID && to.MachineID != "" && it.Agent.MachineID != "" &&
		b.sameMachine(to.MachineID, it.Agent.MachineID): // unlike a read, no machine names no conversation here
		return record.ErrCannotReply
	case it.ExternalReview != nil || !inboxreconcile.ReviewGenerationMatches(it.ExternalReviewGen, generation):
		return ErrHandoffStale
	case b.items[it.ID] != it || it.MergedInto != "" || version != "" && version != record.VersionOf(it):
		return record.ErrSuggestionStale
	}
	return nil
}

// AgentStarted says on the item's history that an Agent started for it; false when the item is filed or gone.
func (b *Book) AgentStarted(id, machine, session, title string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil || !it.Open() {
		return false
	}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainAgent, At: now.UTC(), Text: i18n.T(b.UserLang(), "assistant-inbox_chain.agent", i18n.Args{"title": title}),
		Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: machine, SessionID: session}})
	return true
}

// AddToHistory puts e, when there is one, on the object r names and returns its listed copy.
func (b *Book) AddToHistory(r Ref, e *record.InboxChainEntry) record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.original(r)
	if it == nil {
		return record.InboxItem{}
	}
	if e != nil {
		b.ChainAdd(it, *e)
	}
	return it.Listed()
}
