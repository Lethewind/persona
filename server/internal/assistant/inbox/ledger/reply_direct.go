package ledger

import (
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// DirectReply is one reply on its way out through the shared send path: the user's own words, a draft an old client
// showed as the user's, or a confirmed attempt, which its Confirmation settles.
type DirectReply struct {
	b         *Book
	it        *record.InboxItem
	ref       Ref
	source    record.InboxItem
	attempt   *record.InboxSuggestionAttempt
	mirror    int // the version of the model's draft an old client sends as its own words, 0 for none
	mirrored  string
	workbench bool
	expected  int
}

// BeginReply looks at the item a reply is for. c is the confirmed reply whose original attempt is used for identity;
// nil for a direct reply. A card's reply is refused once the item is filed. workbench is a card that names the draft's
// version, 0 when it knows none.
func (b *Book) BeginReply(id string, c *Confirmation, fromCard, workbench bool, expected int) (*DirectReply, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	switch {
	case it == nil:
		return nil, ErrNoItem
	case fromCard && !it.Open():
		return nil, record.ErrItemDone
	}
	var a *record.InboxSuggestionAttempt
	if c != nil {
		a = c.a
	}
	r := &DirectReply{b: b, it: it, ref: b.ref(it), attempt: a, workbench: workbench, expected: expected}
	if a == nil {
		if g := record.MirroredLegacyReply(it); g != nil {
			r.mirror, r.mirrored = g.Version, g.Text
		}
	}
	r.source = it.SourceCopy() // collection rewrites the source fields while the reply is out
	return r, nil
}

// Ref names the item, for what follows once the reply is out.
func (r *DirectReply) Ref() Ref { return r.ref }

// Source is where the reply goes, as it was when the reply began.
func (r *DirectReply) Source() record.InboxItem { return r.source }

// Judged reports whether the words are the model's, or may be: they need an authorization right before they go out.
func (r *DirectReply) Judged() bool { return r.attempt != nil || r.mirror != 0 || r.workbench }

// Words are the text that is judged and the suggestion version it belongs to; text is what the client sent.
func (r *DirectReply) Words(text string) (string, int) {
	if r.attempt != nil {
		return r.attempt.Text, r.attempt.Version
	}
	return text, r.mirror
}

// Allowed checks a judged reply against the configuration as it is right before the send. asked is what an edit was
// judged under, and before what was in force when the reply started to wait for its turn, nil when that is not known:
// two reads after the wait could agree on rules that had changed already and authorize the queued action. Only a change
// into or within the scope that authorized the reply rejects it; an inert disabled-config edit does not.
func (r *DirectReply) Allowed(before *ReplyRules, asked, now ReplyRules) (record.InboxItem, error) {
	b := r.b
	b.mu.Lock()
	defer b.mu.Unlock()
	live := b.items[r.it.ID]
	covers := func(rules ReplyRules) bool { return live != nil && record.ReplyPolicyApplies(rules.policy, live) }
	changedFrom := func(rules ReplyRules) bool { return !covers(rules) || !reflect.DeepEqual(rules.policy, now.policy) }
	out := record.InboxItem{}
	if live != nil {
		out = live.Listed()
	}
	if covers(now) && (changedFrom(asked) || before != nil && changedFrom(*before)) {
		return out, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration changed"}
	}
	if live != r.it {
		return out, record.ErrSuggestionStale
	}
	hidden := b.visibilityWithMembersExcludedLocked(live, now.visibility)
	if a := r.attempt; a != nil {
		if err := live.AttemptConflict(a); err != nil {
			return out, err
		}
		if hidden || record.ReplyPolicySendGate(live, a.Proposal, now.policy) != nil {
			return out, record.ErrSuggestionStale
		}
		if record.VerifyReplyPolicySendAttempt(live, a, record.CompileReplyPolicy(now.policy)) != nil {
			return out, record.ErrReplyPolicyBlocked
		}
		return out, nil
	}
	g := record.MirroredLegacyReply(live)
	if g == nil {
		// Explicit zero is a transient legacy draft. It remains sendable only while both schemas stayed out of scope.
		if !r.workbench || r.mirror != 0 || hidden || covers(now) || covers(asked) || before != nil && covers(*before) {
			return out, record.ErrSuggestionStale
		}
		return out, nil
	}
	if hidden || g.Version != r.mirror || g.Text != r.mirrored || r.workbench && r.expected != 0 && g.Version != r.expected ||
		record.ReplyPolicySendGate(live, g, now.policy) != nil {
		return out, record.ErrSuggestionStale
	}
	if record.VerifyReplyPolicySuggestion(live, g, record.SuggestionAttempt(live, g.Version), record.CompileReplyPolicy(now.policy)) != nil {
		return out, record.ErrReplyPolicyBlocked
	}
	return out, nil
}

// Open reports whether the item still is open: another reply of it may have been out, and filed it, while this one
// waited.
func (r *DirectReply) Open() bool {
	r.b.mu.Lock()
	defer r.b.mu.Unlock()
	return r.it.Open()
}

// DirectSent is what a direct reply that went out did to its item.
type DirectSent struct {
	item       record.InboxItem
	kept, wait bool
	tell       bool
}

func (s DirectSent) Item() record.InboxItem { return s.item }

// KeptOpen reports whether the item stays open.
func (s DirectSent) KeptOpen() bool { return s.kept }

// Waits reports whether it stays open for the other side's answer.
func (s DirectSent) Waits() bool { return s.wait }

// Tell reports whether the item's processing conversation has something to hear.
func (s DirectSent) Tell() bool { return s.tell }

// Sent records the user's own reply. It answers what the item held when it was sent: a move that came in meanwhile
// (collection runs while the reply is out) is not answered, so the item stays open with it instead of being filed
// unseen (#1828). An item filed meanwhile (read elsewhere) is filed as replied. file asks for filing; with follow an
// item with a processing conversation waits for the other side instead.
func (r *DirectReply) Sent(text string, file, follow bool, now time.Time, loc *time.Location) DirectSent {
	b, it := r.b, r.it
	b.mu.Lock()
	defer b.mu.Unlock()
	s := DirectSent{kept: it.Open() && (!file || it.Last != r.source.Last)}
	follow = follow && file
	if follow {
		it.ResetFollowChecks()
	}
	s.wait = follow && !s.kept && it.Open() && it.Agent != nil && it.Agent.SessionID != ""
	b.noteSentLocked(it, now)
	switch {
	case s.wait:
		s.kept, s.tell = true, true
		it.Suggestion = nil // the user's own reply supersedes a suggestion still waiting for confirmation
		it.Agent.SentOf = r.source.Last
		b.waitForOtherSideLocked(it, record.DefaultFollow(now), record.ViaUser, now, loc, true)
		it.Tell(record.OwnSentNote(text), false, now)
	case !s.kept:
		it.Done(now, "replied")
		s.tell = b.CloseHandling(it, "replied", now) // its conversation stops
	}
	s.item = it.Listed()
	return s
}

// Excluded is the item as listed when cfg keeps it, or an item merged into it, from being read.
func (b *Book) Excluded(id string, cfg *assistantwire.InboxVisibilityConfig) (record.InboxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.items[id]; it != nil && b.visibilityWithMembersExcludedLocked(it, cfg) {
		return it.Listed(), true
	}
	return record.InboxItem{}, false
}

// ReplyState reports whether the item was filed as replied and whether it is open, which tells a repeated send.
func (b *Book) ReplyState(r Ref) (replied, open bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.original(r)
	if it == nil {
		return false, false
	}
	return it.DoneBy == "replied", it.Open()
}

// GuardReply is g's verdict on the live item, with the item as listed.
func (b *Book) GuardReply(id string, g *inboxcontext.ReplyGuard, cfg *assistantwire.InboxVisibilityConfig, providers map[string]bool) (record.InboxItem, error) {
	return b.judge(id, func(it *record.InboxItem) error {
		return g.Check(record.ReplyGuardState(it), it != nil && (b.visibilityWithMembersExcludedLocked(it, cfg) ||
			g.Extension() && !b.visibilityAllowedLocked(it, cfg, providers)))
	})
}

// OldReply is what a reply sent as the user's own words may really be: an old client shows the model's draft that way.
type OldReply struct {
	listed   record.InboxItem
	g        *record.InboxSuggestion
	state    string // of g's attempt, "" for none
	attempt  string // its text
	doubt    bool
	sent     bool
	target   *record.InboxMailTarget
	sources  []string
	rejected []string
}

// OldReply looks for the draft behind text: one still shown, one whose attempt survived a restart, or one that was
// sent, or may have been, before. binds says whether the request may be answered with the receipt of a version.
func (b *Book) OldReply(id, text string, changes []assistantwire.DocChange, binds func(version int) bool) OldReply {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return OldReply{}
	}
	r := OldReply{sources: record.ReplyPolicySourceSet(it)}
	g := record.MirroredLegacyReply(it)
	if g == nil {
		if c := record.CurrentSuggestion(it); c != nil && c.Kind == record.SuggestReply && !c.Handback && record.SuggestionAttempt(it, c.Version) != nil {
			g = c
		}
	}
	r.doubt = it.SameReplyAttempt(text, changes, false) != nil
	if a := it.SameReplyAttempt(text, changes, true); a != nil && binds(a.Version) { // another version's receipt does not answer this request
		r.sent = true
		if actual := a.Actual(); actual != nil {
			r.target = actual.MailTarget
		}
	}
	if r.doubt || r.sent {
		r.listed = it.Listed()
	}
	if g == nil {
		r.rejected = slices.Clone(it.RejectedReplyDrafts)
		if it.RejectedReplyDraft != "" {
			r.rejected = append(r.rejected, it.RejectedReplyDraft)
		}
		return r
	}
	// The suggestion belongs to the live item. Its failure tombstone and version stay those of this one look, whatever a
	// concurrent publication changes later.
	snapshot := inboxread.Clone(*g)
	r.g = &snapshot
	if a := record.SuggestionAttempt(it, g.Version); a != nil {
		r.state, r.attempt = a.Status, a.Text
	}
	return r
}

func (r OldReply) Item() record.InboxItem { return r.listed }

// InDoubt reports whether this reply may have gone out before.
func (r OldReply) InDoubt() bool { return r.doubt }

// Sent reports whether it did, and the exact message it answered; nil when it named none. The response may have been
// lost after its draft was cleared: the durable receipt is the reply, and repeating the old request must not mint a
// fresh send.
func (r OldReply) Sent() (target *record.InboxMailTarget, sent bool) { return r.target, r.sent }

// Draft is the draft behind the reply; nil when there is none.
func (r OldReply) Draft() *record.InboxSuggestion { return r.g }

// Sources are the sources whose text the item holds.
func (r OldReply) Sources() []string { return r.sources }

// AnyRejected reports whether the user rejected drafts of the item.
func (r OldReply) AnyRejected() bool { return len(r.rejected) > 0 }

// Rejected reports whether text is a draft the user rejected.
func (r OldReply) Rejected(text string) bool {
	return slices.Contains(r.rejected, strings.TrimSpace(text))
}

// ReadBack reports whether a retry that names no version may only learn how text ended: it cannot retry a known-none
// failed attempt belonging to a versioned replacement card.
func (r OldReply) ReadBack(text string) bool {
	return r.state != "" && r.attempt == text && r.state != record.SuggestionFailed
}

// ReplyEvidence is what is known of an item right before a chosen sender answers it.
type ReplyEvidence struct {
	source  record.InboxItem
	hidden  bool
	machine string
	session string
	g       *record.InboxSuggestion
	drafts  []record.ModelDraft
	replied bool
	filed   bool
}

// ReplyEvidence reads it for the item the inbox has now; cfg says what may be read.
func (b *Book) ReplyEvidence(id string, cfg *assistantwire.InboxVisibilityConfig) (ReplyEvidence, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	switch {
	case it == nil:
		return ReplyEvidence{}, ErrNoItem
	case it.MergedInto != "":
		return ReplyEvidence{}, record.ErrItemDone
	}
	e := ReplyEvidence{source: it.SourceCopy(), hidden: b.visibilityWithMembersExcludedLocked(it, cfg),
		drafts: record.ModelDraftsOf(it), replied: it.DoneBy == "replied", filed: !it.Open()}
	if g := record.CurrentSuggestion(it); g != nil {
		snapshot := inboxread.Clone(*g)
		e.g = &snapshot
	}
	if it.Agent != nil {
		e.machine, e.session = it.Agent.MachineID, it.Agent.SessionID
	}
	return e, nil
}

func (e ReplyEvidence) Source() record.InboxItem { return e.source }

// Hidden reports whether the item may not be read.
func (e ReplyEvidence) Hidden() bool { return e.hidden }

// Conversation is the one that processes it.
func (e ReplyEvidence) Conversation() (machine, session string) { return e.machine, e.session }

// Suggestion is its current one; nil when it has none.
func (e ReplyEvidence) Suggestion() *record.InboxSuggestion { return e.g }

// Drafts are the model's texts the reply may be made from.
func (e ReplyEvidence) Drafts() []record.ModelDraft { return e.drafts }

// State reports whether it was filed as replied, and whether it is open.
func (e ReplyEvidence) State() (replied, open bool) { return e.replied, !e.filed }

// ModelDrafts are the model's texts a reply to the item may be made from.
func (b *Book) ModelDrafts(id string) []record.ModelDraft {
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.items[id]; it != nil {
		return record.ModelDraftsOf(it)
	}
	return nil
}

// SendToExact sends a reply that must answer one exact message. No collection round runs meanwhile, so the message the
// item stands for cannot change between the check and the send. uid and version are what the client expects, each nil
// when it does not say.
func (b *Book) SendToExact(id string, uid *uint32, version *string, send func() error) error {
	b.running.Lock()
	defer b.running.Unlock()
	b.mu.Lock()
	it := b.items[id]
	exact := it != nil && it.ExactTarget(uid, version)
	b.mu.Unlock()
	switch {
	case it == nil:
		return ErrNoItem
	case !exact:
		return record.ErrMailReplyTargetChanged
	}
	return send()
}

// Filed reports whether the inbox has the item and it was filed.
func (b *Book) Filed(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	return it != nil && !it.Open()
}

// LastMessage is what the item's newest message is called; "" for an item the inbox does not have.
func (b *Book) LastMessage(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if it := b.items[id]; it != nil {
		return it.Last
	}
	return ""
}

// ReplyChoice is what an item's senders are listed for.
type ReplyChoice struct {
	to       record.ReplyDestination
	ok       bool
	text     string
	mentions []record.Mention
}

// ReplyChoice reads it for an item, or for the one it was merged into; false when the inbox does not have the item.
// version names the suggestion that is about to be confirmed, nil for a reply of the user's own.
func (b *Book) ReplyChoice(id string, version *int, cfg *assistantwire.InboxVisibilityConfig) (c ReplyChoice, found bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return c, false
	}
	if it.MergedInto != "" {
		it = b.items[it.MergedInto]
	}
	if it == nil || !it.Open() || b.visibilityWithMembersExcludedLocked(it, cfg) {
		return c, true
	}
	if version != nil {
		g := record.CurrentSuggestion(it)
		if g == nil || g.Version != *version || g.Kind != record.SuggestReply || g.Handback || len(g.Changes) > 0 {
			return c, true
		}
		c.text, c.mentions = g.Text, slices.Clone(g.Mentions)
	}
	c.to, c.ok = b.ReplyDestination(it)
	return c, true
}

// Destination is where a chosen sender would send it; false when none can.
func (c ReplyChoice) Destination() (record.ReplyDestination, bool) { return c.to, c.ok }

// Text is the suggestion's, with the people it names.
func (c ReplyChoice) Text() (string, []record.Mention) { return c.text, c.mentions }

// ReadableCopies are copies of those of the items that cfg allows to read, in ids' order.
func (b *Book) ReadableCopies(ids []string, cfg *assistantwire.InboxVisibilityConfig, providers map[string]bool) []record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []record.InboxItem
	for _, id := range ids {
		if it := b.items[id]; b.visibilityAllowedLocked(it, cfg, providers) {
			out = append(out, it.SourceCopy())
		}
	}
	return out
}
