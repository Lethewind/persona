package ledger

import (
	"context"
	"reflect"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The actions of a response.
const (
	RespondConfirm  = "confirm"
	RespondReject   = "reject"
	RespondInstruct = "instruct"
)

// releaseAgentLocked ends the wait for an item's processing conversation, in state and for reason; nil when nothing was
// waiting. off says the user switched the handling off, and a later switch on may resume it. The caller holds mu.
func (b *Book) releaseAgentLocked(it *record.InboxItem, state, reason string, now time.Time, off bool) *Write {
	active, pending := it.QuarantineReleaseState()
	if !active && !pending {
		return nil
	}
	w := BeginWrite(it)
	if active {
		if state == record.HandlingFailed {
			b.failHandlingLocked(it, reason, now)
		} else {
			it.SetHandling(state, "", now)
			b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainConcluded, At: now.UTC(), Text: reason})
		}
	}
	it.ReleaseAgent(off && active)
	b.Settle(w)
	return w
}

// ConfirmPreview is what a confirmation is about, before the rules are read again.
type ConfirmPreview struct {
	found, covered, reply, edited bool
	subject                       record.ReplyPolicySubject
}

// PreviewConfirm reads it for the suggestion at version. text is what the user confirmed it with. An answer that needs
// no judgement is refused right away, with the item as listed: a reply that may be out already, one that was never
// published, or a chosen sender that cannot send it.
func (b *Book) PreviewConfirm(id string, version int, text *string, sender proto.SenderKey, changes *[]assistantwire.DocChange) (ConfirmPreview, record.InboxItem, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return ConfirmPreview{}, record.InboxItem{}, nil
	}
	p, g := ConfirmPreview{found: true}, record.CurrentSuggestion(it)
	if g == nil || g.Version != version {
		return p, record.InboxItem{}, nil
	}
	p.reply = g.Kind == record.SuggestReply && !g.Handback
	p.covered = g.Kind == record.SuggestReply || g.Kind == record.SuggestAgent
	if p.reply {
		if a := record.SuggestionAttempt(it, version); a != nil && a.Unresolved() {
			return p, it.Listed(), record.ErrReplyInDoubt()
		}
		if g.ReplyPublicationFailed || g.ReplyPublicationPending {
			return p, it.Listed(), ErrNotPersisted
		}
	}
	if sender != "" {
		if _, ok := b.ReplyDestination(it); !ok || !p.reply || len(g.Changes) > 0 || changes != nil && len(*changes) > 0 {
			return p, it.Listed(), record.ErrInvalidSender
		}
	}
	if p.covered && text != nil {
		if own := strings.TrimSpace(*text); own != "" && own != g.Text {
			p.edited, p.subject = true, record.ReplyPolicySubjectOf(it).WithInstruction(it.LatestInstruction())
		}
	}
	return p, record.InboxItem{}, nil
}

// Found reports whether the inbox has the item.
func (p ConfirmPreview) Found() bool { return p.found }

// Covered reports whether a reply policy may have a say in it: it is a reply or work for an Agent.
func (p ConfirmPreview) Covered() bool { return p.covered }

// Reply reports whether it is a reply to send.
func (p ConfirmPreview) Reply() bool { return p.reply }

// Edited is what the user's own text has to be judged with; false when the text is the suggestion's.
func (p ConfirmPreview) Edited() (record.ReplyPolicySubject, bool) { return p.subject, p.edited }

// EditedReply is the conversation an edited reply or Agent instruction is judged with; false when there is nothing to
// judge: another version is current, the policy does not cover the item, or text is the suggestion's.
func (b *Book) EditedReply(id string, version int, text string, policy *assistantwire.InboxReplyPolicyConfig) (conversation string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return "", false
	}
	g := record.CurrentSuggestion(it)
	if g == nil || g.Kind != record.SuggestReply && g.Kind != record.SuggestAgent || g.Version != version || !record.ReplyPolicyApplies(policy, it) || text == g.Text {
		return "", false
	}
	return it.Context, true
}

// PolicyCovers reports whether the compiled policy covers the item.
func (b *Book) PolicyCovers(id string, policy record.ReplyPolicySpec) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return policy.AppliesTo(b.items[id])
}

// RulesMoved reports whether the policy that covers the item now is not the one a judgement was made under. The item,
// as listed, comes with record.ErrCannotReply when now keeps it from being read.
func (b *Book) RulesMoved(id string, judged, now ReplyRules) (moved bool, out record.InboxItem, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return false, out, nil
	}
	if b.visibilityWithMembersExcludedLocked(it, now.visibility) {
		return false, it.Listed(), record.ErrCannotReply
	}
	return record.ReplyPolicyApplies(now.policy, it) && (!record.ReplyPolicyApplies(judged.policy, it) || !reflect.DeepEqual(judged.policy, now.policy)), out, nil
}

// AgentRefused reports whether the policy refuses what the suggestion at version hands to an Agent or back to its
// conversation.
func (b *Book) AgentRefused(id string, version int, policy *assistantwire.InboxReplyPolicyConfig) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	g := record.CurrentSuggestion(it)
	return it != nil && g != nil && g.Version == version && (g.Kind == record.SuggestAgent || g.Kind == record.SuggestReply && g.Handback) &&
		record.AgentActionRefused(it, g, policy)
}

// Answered is what the user's answer to a suggestion did. The suggestion is taken: a second answer to it (another
// device, a retry) is stale.
type Answered struct {
	it       *record.InboxItem
	ref      Ref
	g        *record.InboxSuggestion
	text     string
	title    string
	execute  bool
	tell     bool
	archived bool
	to       *assistantwire.SessionRef
	note     *record.InboxNote
	asked    *string
}

// Ref names the item, for what follows.
func (a *Answered) Ref() Ref { return a.ref }

// Suggestion is a detached copy of the one that was answered; nil for an instruction without one.
func (a *Answered) Suggestion() *record.InboxSuggestion {
	if a.g == nil {
		return nil
	}
	g := inboxread.Clone(*a.g)
	return &g
}

// Text is what the user answered with, and whether it is not the suggestion's.
func (a *Answered) Text() (text string, edited bool) { return a.text, a.g != nil && a.text != a.g.Text }

// Execute reports whether the confirmed suggestion is still to be carried out. Everything else is stored.
func (a *Answered) Execute() bool { return a.execute }

// Tell reports whether the item's processing conversation has something to hear.
func (a *Answered) Tell() bool { return a.tell }

// Archived reports whether a conclusion of the item's own conversation filed it.
func (a *Answered) Archived() bool { return a.archived }

// Handed is the conversation outside the item's own that made the suggestion, what it is told, and the item's title.
func (a *Answered) Handed() (to *assistantwire.SessionRef, note *record.InboxNote, title string) {
	return a.to, a.note, a.title
}

// Note is the suggestion's note when an outside check of the item asked for it; nil otherwise.
func (a *Answered) Note() *string { return a.asked }

// Respond takes the user's answer to the item's suggestion. An instruction at version 0 is also accepted when no
// suggestion is current. on says whether items are handled by conversations at all; invalid is why the fields given for
// a to-do cannot be used.
func (b *Book) Respond(ctx context.Context, id, action string, r Response, on bool, invalid error) (*Answered, record.InboxItem, error) {
	b.mu.Lock()
	it, g, out, err := b.answerableLocked(id, action, r)
	if err == nil && invalid != nil && action == RespondConfirm && g.Kind == record.SuggestTodo && !g.Handback {
		err = invalid
	}
	if err != nil {
		b.mu.Unlock()
		return nil, out, err
	}
	now := b.core.Now()
	if action == RespondReject && it.Promised() && g.Kind == record.SuggestTodo {
		w := BeginWrite(it)
		it.Suggestion = nil
		b.File(it, now, "dismissed")
		b.Settle(w)
		b.mu.Unlock()
		if b.SaveWrites(ctx, []*Write{w}, "the dismissed promise")[id] {
			return nil, record.InboxItem{}, ErrNotPersisted
		}
		return &Answered{it: it, ref: w.ref, g: g}, b.SnapshotListedOf(it), nil
	}
	a := &Answered{it: it, ref: b.ref(it), g: g, text: r.textFor(g)}
	w := BeginWrite(it)
	it.ResetFollowChecks()
	guarded := false
	if g != nil && g.Conversation != nil && (g.Kind == record.SuggestReply || g.Kind == record.SuggestAgent || g.Kind == record.SuggestConclusion) {
		// Older external to-do cards also carry a conversation: the kind decides.
		b.answerHandedLocked(a, action, r, now)
	} else {
		b.answerOwnLocked(a, action, r, now)
		// A confirmed suggestion is done with; only an answer its conversation has to go on with needs one.
		goesOn := !a.execute && !a.archived
		if goesOn && !on {
			b.releaseAgentLocked(it, record.HandlingFailed, i18n.T(b.UserLang(), "assistant-inbox_agent.disabled"), now, false)
		}
		if guarded = goesOn && (!on || w.underReview()); guarded {
			b.Settle(w)
		}
		a.tell = on && len(it.Agent.Pending) > 0
	}
	if it.ExternalAsked != "" && g != nil && g.SourceOf == it.ExternalAsked {
		a.asked = &g.Note
	}
	b.mu.Unlock()
	switch {
	case a.execute:
		return a, record.InboxItem{}, nil
	case !guarded:
		b.saveUndo(ctx, []*record.InboxItem{it}, nil)
	case b.SaveWrites(ctx, []*Write{w}, "its suggestion response")[id]:
		return nil, record.InboxItem{}, ErrNotPersisted
	}
	return a, b.SnapshotListedOf(it), nil
}

// answerableLocked is the item and the suggestion an answer is about, or why it cannot be given any more. The caller
// holds mu.
func (b *Book) answerableLocked(id, action string, r Response) (*record.InboxItem, *record.InboxSuggestion, record.InboxItem, error) {
	if action == RespondConfirm {
		it, g, out, err := b.confirmableLocked(id, r)
		if err == nil && g.Kind == record.SuggestReply && !g.Handback {
			return nil, nil, it.Listed(), record.ErrSuggestionStale // a reply to send is confirmed by ConfirmReply
		}
		return it, g, out, err
	}
	it := b.items[id]
	if it == nil {
		return nil, nil, record.InboxItem{}, ErrNoItem
	}
	g := record.CurrentSuggestion(it)
	switch {
	case !it.Open():
		return nil, nil, record.InboxItem{}, record.ErrItemDone
	case g == nil && (r.version != 0 || action != RespondInstruct), g != nil && g.Version != r.version:
		return nil, nil, it.Listed(), record.ErrSuggestionStale
	case action != RespondReject && b.visibilityWithMembersExcludedLocked(it, r.rules.visibility):
		return nil, nil, it.Listed(), record.ErrCannotReply
	case !r.full:
		return nil, nil, record.InboxItem{}, requestrole.ErrAnswerOnly
	}
	return it, g, record.InboxItem{}, nil
}

// answerHandedLocked answers a suggestion of a conversation the item was handed to: that one is told, not the item's own.
func (b *Book) answerHandedLocked(a *Answered, action string, r Response, now time.Time) {
	it, g, l := a.it, a.g, b.UserLang()
	to := *g.Conversation
	a.to, a.title = &to, record.ClipTitle(it.Title)
	text, edited := a.Text()
	it.Suggestion = nil
	if action == RespondConfirm {
		it.ReplyInstruction = nil
	}
	note := func(n record.InboxNote) { a.note = &n }
	switch {
	case action == RespondReject:
		it.ReplyInstruction = nil
		b.ChainAdd(it, record.RejectedEntry(l, g.Text, now))
		note(record.RejectedNote(g.Text))
	case action == RespondInstruct:
		// The owner is asking this recipient to revise the suggestion. Keep its current receipt.
		if it.ExternalReview != nil {
			it.InvalidateExternalReview()
		}
		note(record.InstructedNote(b.instructLocked(it, r, now)))
	case g.Handback:
		b.ChainAdd(it, record.ConfirmedEntry(l, text, edited, now))
		note(record.HandbackNote(text, edited))
	case g.Kind == record.SuggestConclusion:
		b.ChainAdd(it, record.ConfirmedEntry(l, text, false, now))
		b.File(it, now, "user")
		a.tell = b.CloseHandling(it, "user", now) // a processing conversation still on it stops
	default:
		b.ChainAdd(it, record.ConfirmedEntry(l, text, edited, now))
		a.execute = true
	}
}

// answerOwnLocked answers a suggestion of the item's own conversation, which goes on with it unless it is carried out.
func (b *Book) answerOwnLocked(a *Answered, action string, r Response, now time.Time) {
	it, g, l := a.it, a.g, b.UserLang()
	text, edited := a.Text()
	if action == RespondInstruct {
		it.InvalidateExternalReview()
	}
	if it.Agent == nil { // an old draft's item, or a first instruction: its conversation's bookkeeping starts here
		it.Agent = &record.InboxAgent{State: record.AgentSkipped}
	}
	if g != nil && g.OnDemand && action != RespondConfirm {
		it.RememberRejectedDraft(g.Text)
	}
	it.Suggestion = nil
	it.Agent.ClearTurnRetry(true)
	if action != RespondInstruct {
		it.ReplyInstruction = nil
		it.ForgetStoppedStart()
	}
	if it.Agent.State == record.AgentDrafted {
		it.Agent.State = record.AgentSkipped
	}
	goOn := func(n record.InboxNote) {
		it.FlushWakes(now)
		it.Tell(n, true, now)
		it.SetHandling(record.HandlingLooking, "", now)
	}
	switch {
	case action == RespondReject:
		it.Reject(g)
		b.ChainAdd(it, record.RejectedEntry(l, g.Text, now))
		goOn(record.RejectedNote(g.Text))
	case action == RespondInstruct:
		goOn(record.InstructedNote(b.instructLocked(it, r, now)))
	case g.Handback: // the conversation does it
		b.ChainAdd(it, record.ConfirmedEntry(l, text, edited, now))
		goOn(record.HandbackNote(text, edited))
	case g.Kind == record.SuggestConclusion:
		b.ChainAdd(it, record.ConfirmedEntry(l, text, false, now))
		record.ClearClosedAgent(it.Agent)
		it.SetHandling(record.HandlingDone, "", now)
		b.File(it, now, "user")
		a.archived = true
	case g.Kind == record.SuggestHandoff:
		b.Relist(it.ID)
		a.execute = true
	default:
		b.ChainAdd(it, record.ConfirmedEntry(l, text, edited, now))
		a.execute = true
	}
}

// instructLocked keeps the user's words as the instruction the next draft follows.
func (b *Book) instructLocked(it *record.InboxItem, r Response, now time.Time) string {
	words := ""
	if r.text != nil {
		words = strings.TrimSpace(*r.text)
	}
	b.ChainAdd(it, record.InstructedEntry(b.UserLang(), words, now))
	e := it.Chain[len(it.Chain)-1]
	it.ReplyInstruction = &e
	return words
}

// GiveBack puts a confirmed suggestion back that could not be carried out, so the same card can be tried again. A new
// suggestion or any explicit filing has priority.
func (b *Book) GiveBack(r Ref, g *record.InboxSuggestion) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.original(r)
	if it != nil && b.items[it.ID] == it && it.Open() && it.Suggestion == nil && it.SuggestSeq == g.Version {
		it.Suggestion = inboxread.Clone(g)
	}
}
