package ledger

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ReplyRules is the configuration one answer is judged by: the reply policy and what may be read.
type ReplyRules struct {
	policy     *assistantwire.InboxReplyPolicyConfig
	visibility *assistantwire.InboxVisibilityConfig
}

func NewReplyRules(policy *assistantwire.InboxReplyPolicyConfig, visibility *assistantwire.InboxVisibilityConfig) ReplyRules {
	return ReplyRules{policy: policy, visibility: visibility}
}

// Response is what the user answered to an item's suggestion, at the version the user saw.
type Response struct {
	version  int
	text     *string
	rules    ReplyRules
	full     bool
	known    bool
	prefixes []string
}

// NewResponse is an answer from one of the user's own devices.
func NewResponse(version int, text *string, rules ReplyRules) Response {
	return Response{version: version, text: text, rules: rules, full: true}
}

// AnswerOnly limits the answer to what a device like the watch may give: known says whether the words that ask an
// Agent could be read, and prefixes are those words.
func (r Response) AnswerOnly(known bool, prefixes []string) Response {
	r.full, r.known, r.prefixes = false, known, prefixes
	return r
}

// textFor is what the user answered with: their own words, else g's.
func (r Response) textFor(g *record.InboxSuggestion) string {
	if r.text != nil {
		if own := strings.TrimSpace(*r.text); own != "" {
			return own
		}
	}
	if g == nil {
		return ""
	}
	return g.Text
}

// confirmableLocked is the item and the suggestion a confirmation is about, or why it cannot be confirmed any more. The
// caller holds mu.
func (b *Book) confirmableLocked(id string, r Response) (*record.InboxItem, *record.InboxSuggestion, record.InboxItem, error) {
	it := b.items[id]
	if it == nil {
		return nil, nil, record.InboxItem{}, ErrNoItem
	}
	g := record.CurrentSuggestion(it)
	switch {
	case !it.Open():
		return nil, nil, record.InboxItem{}, record.ErrItemDone
	case g == nil || g.Version != r.version:
		return nil, nil, it.Listed(), record.ErrSuggestionStale
	case b.visibilityWithMembersExcludedLocked(it, r.rules.visibility):
		return nil, nil, it.Listed(), record.ErrCannotReply
	case !r.full && !record.AnswerOnlyMay(g, r.textFor(g), r.known, r.prefixes):
		return nil, nil, record.InboxItem{}, requestrole.ErrAnswerOnly
	}
	if !record.ReplySuggestionTargetChanged(it, g) {
		if err := record.LegacyReplyActionGate(it, g, r.rules.policy); err != nil {
			return nil, nil, it.Listed(), err
		}
	}
	return it, g, record.InboxItem{}, nil
}

// ReplyRequest is how the user wants the confirmed reply sent.
type ReplyRequest struct {
	clientID string
	changes  *[]assistantwire.DocChange
	sender   proto.SenderKey
	approved proto.SenderKey
}

// NewReplyRequest names the send clientID however often it is asked. changes are the document moves the user selected,
// nil when the client does not know them. sender is the chosen one, "" for the item's own; approved is the sender the
// owner approves the text for.
func NewReplyRequest(clientID string, changes *[]assistantwire.DocChange, sender, approved proto.SenderKey) ReplyRequest {
	return ReplyRequest{clientID: clientID, changes: changes, sender: sender, approved: approved}
}

// Confirmation is one confirmed reply until it is stored as sending. Each step below checks the item again and goes as
// far as it can under one hold: it ends asking for something only the caller can find out, or with the attempt stored.
// A step that fails says why, with the item as listed; nothing was sent then.
type Confirmation struct {
	b       *Book
	ref     Ref
	req     ReplyRequest
	answer  Response
	policy  record.ReplyPolicySpec
	it      *record.InboxItem
	g       *record.InboxSuggestion
	a       *record.InboxSuggestionAttempt
	id      string
	version int
	text    string
	target  string // what it answers, as the user saw it

	subject     *record.ReplyPolicySubject
	allowed     *record.InboxReplyPolicySnapshot
	destination *record.ReplyDestination
	mentions    []record.Mention
	transport   *record.ReplyTransport
	delivered   bool // the chosen sender put it out before; only the item's state is still to be settled
	chat        *record.TargetKey
	draftSeq    int64
	seqKnown    bool
	refused     bool
	fixed       bool
}

// ConfirmReply starts confirming the item's current suggestion as a reply. It returns nil without an error when that
// suggestion is no reply to send.
//
// Known-none retryable failures retain one current action; uncertain sends remain visible but cannot be reissued with
// a new caller UUID.
func (b *Book) ConfirmReply(ctx context.Context, id string, r Response, q ReplyRequest) (*Confirmation, record.InboxItem, error) {
	b.mu.Lock()
	it, g, out, err := b.confirmableLocked(id, r)
	if err != nil || g.Kind != record.SuggestReply || g.Handback {
		b.mu.Unlock()
		return nil, out, err
	}
	it.ForgetStoppedStart()
	c := &Confirmation{b: b, ref: b.ref(it), req: q, answer: r, policy: record.CompileReplyPolicy(r.rules.policy), it: it, g: g, id: id, version: g.Version}
	out, err = c.begin(ctx)
	return c, out, err
}

// The steps below start with mu held and return without it.

func (c *Confirmation) refuse(err error) (record.InboxItem, error) {
	out := c.it.Listed()
	c.b.mu.Unlock()
	return out, err
}

// fail refuses with an error that also is the attempt's outcome, when there is one (Refused).
func (c *Confirmation) fail(out record.InboxItem, err error) (record.InboxItem, error) {
	c.b.mu.Unlock()
	c.refused = c.a != nil
	return out, err
}

func (c *Confirmation) begin(ctx context.Context) (record.InboxItem, error) {
	it, g := c.it, c.g
	if g.ReplyPublicationFailed || g.ReplyPublicationPending {
		return c.refuse(ErrNotPersisted)
	}
	// The target check below reports a changed recipient after unresolved durable outcomes take precedence.
	moved := record.ReplySuggestionTargetChanged(it, g)
	if !moved {
		if err := record.ReplyPolicySendGate(it, g, c.answer.rules.policy); err != nil {
			return c.refuse(err)
		}
	}
	c.a = record.SuggestionAttempt(it, g.Version)
	if err := c.selectChanges(); err != nil {
		return c.refuse(err)
	}
	if c.a != nil && c.a.Unresolved() {
		return c.refuse(record.ErrReplyInDoubt())
	}
	if moved {
		err := record.ReplyTargetConflict(it, g)
		// A retained sent receipt takes precedence over the target of its old draft.
		if err == record.ErrReplyTargetChanged && c.a != nil && c.a.Status == record.SuggestionSent {
			return c.refuse(record.ErrSuggestionStale)
		}
		return c.fail(it.Listed(), err)
	}
	if it.Suggestion == nil {
		it.Suggestion = record.CopySuggestion(g)
		it.SuggestSeq = max(it.SuggestSeq, g.Version)
		c.g = it.Suggestion
		g = c.g
	}
	c.text = g.Text
	if c.a == nil {
		it.BindAction(g)
	} else {
		c.text = c.a.Text
	}
	if c.answer.text != nil {
		if own := strings.TrimSpace(*c.answer.text); own != "" || c.req.changes != nil {
			if c.text = own; c.a != nil && own != c.a.Text {
				return c.refuse(record.ErrSuggestionStale)
			}
		}
	}
	if it.InheritReplyUncertainty(g, c.text) != nil {
		return c.inDoubt(ctx)
	}
	if c.a != nil {
		if it.AttemptConflict(c.a) != nil || c.a.Status == record.SuggestionSent {
			return c.refuse(record.ErrSuggestionStale)
		}
		if err := c.a.Retry(); err != nil {
			return c.refuse(err)
		}
	}
	c.target = record.SuggestionReplyTarget(it)
	if !c.policy.AppliesTo(it) {
		return c.choose(ctx)
	}
	// The suggestion's own authorization has to be present, fresh for the live content and policy, and still a draft's.
	if record.VerifyReplyPolicySuggestion(it, g, c.a, c.policy) != nil {
		return c.veto(ctx, g.ReplyPolicy, c.policy.Revision())
	}
	subject := record.ReplyPolicySubjectOf(it)
	c.subject = &subject
	c.b.mu.Unlock()
	return record.InboxItem{}, nil
}

// selectChanges freezes the moves the client selected into both the current card and its first attempt. In particular,
// an omitted changes array of /reply is an explicit empty selection, not permission to execute the stored moves.
func (c *Confirmation) selectChanges() error {
	if c.req.changes == nil {
		return nil
	}
	selected := slices.Clone(*c.req.changes)
	if c.a == nil {
		c.g.Changes = selected
		return nil
	}
	var frozen []assistantwire.DocChange
	if c.a.Proposal != nil {
		frozen = c.a.Proposal.Changes
	}
	// The first confirmation's explicit selection is part of the physical action. A retry cannot add back a deselected
	// move (or drop one that may already have executed) under the same durable attempt.
	if !slices.Equal(selected, frozen) {
		return record.ErrSuggestionStale
	}
	return nil
}

// inDoubt stores that an older, uncertain send covers this one. The older proof was already persisted before its send.
// If this projection cannot be saved, loading and checking that proof still refuses a fresh-ID retry; no new outward
// action occurs here.
func (c *Confirmation) inDoubt(ctx context.Context) (record.InboxItem, error) {
	c.b.Touched(c.id)
	c.b.mu.Unlock()
	c.b.saveUndo(context.WithoutCancel(ctx), []*record.InboxItem{c.it}, nil)
	return c.Listed(), record.ErrReplyInDoubt()
}

// Subject is what the final text has to be judged with first, when the policy covers the item.
func (c *Confirmation) Subject() (record.ReplyPolicySubject, bool) {
	if c.subject == nil {
		return record.ReplyPolicySubject{}, false
	}
	return *c.subject, true
}

// Policy is the compiled policy the confirmation started under.
func (c *Confirmation) Policy() record.ReplyPolicySpec { return c.policy }

// Text is the final text.
func (c *Confirmation) Text() string { return c.text }

// Attempt is a detached copy of the attempt that is sent; the live one stays in the ledger and is used for identity.
func (c *Confirmation) Attempt() *record.InboxSuggestionAttempt {
	c.b.mu.Lock()
	defer c.b.mu.Unlock()
	return c.a.Detached()
}

// ID is the item's.
func (c *Confirmation) ID() string { return c.id }

// Ref names the item it is about, for what follows once the reply is settled.
func (c *Confirmation) Ref() Ref { return c.ref }

// Fixed reports whether the reply answers one exact message.
func (c *Confirmation) Fixed() bool { return c.fixed }

// Refused reports whether the last error is the attempt's outcome too, for Settle.
func (c *Confirmation) Refused() bool { return c.refused }

// Listed is the item as listed now.
func (c *Confirmation) Listed() record.InboxItem {
	out, _ := c.b.SnapshotItemListed(c.id)
	return out
}

// Authorize takes the decision about the final text (Subject) and the rules as they are now. judged is why there is no
// decision, and unread why the rules could not be read. Anything that changed since refuses the send for good; only
// unread rules may be tried again.
func (c *Confirmation) Authorize(ctx context.Context, s *record.InboxReplyPolicySnapshot, judged error, now ReplyRules, unread error) (record.InboxItem, error) {
	b, it, asked := c.b, c.it, c.subject.ContentVersion()
	c.subject = nil
	live := record.CompileReplyPolicy(now.policy)
	b.mu.Lock()
	if b.items[c.id] == it && it.Open() && b.visibilityWithMembersExcludedLocked(it, now.visibility) {
		return c.refuse(record.ErrCannotReply)
	}
	if out, moved, err := c.recheck(false); err != nil {
		if moved {
			return c.fail(out, err)
		}
		b.mu.Unlock()
		return out, err
	}
	revision := c.policy.Revision()
	if live.Enabled() {
		revision = live.Revision()
	}
	if unread != nil {
		out := c.recordRefusal(ctx, s, revision, assistantwire.CodeInboxSendFailed, true, "assistant-inbox_chain.failed_send")
		return out, &rpc.Error{Code: assistantwire.CodeInboxSendFailed, Message: "reply policy configuration unavailable"}
	}
	if judged != nil || !live.Enabled() || live.Revision() != c.policy.Revision() || record.ReplyPolicyContentVersion(it) != asked ||
		record.VerifyReplyPolicySuggestion(it, c.g, c.a, live) != nil || live.AllowsOwnerDraft(s, asked) != nil {
		return c.veto(ctx, s, revision)
	}
	c.allowed = s
	return c.choose(ctx)
}

// recheck finds the item, the suggestion and the attempt again after a wait. moved says that only what it answers
// changed. forbidChanges refuses a suggestion that moves documents. mu stays held.
func (c *Confirmation) recheck(forbidChanges bool) (out record.InboxItem, moved bool, err error) {
	it := c.it
	if c.b.items[c.id] != it {
		return record.InboxItem{}, false, ErrNoItem
	}
	if !it.Open() {
		return record.InboxItem{}, false, record.ErrItemDone
	}
	g := record.CurrentSuggestion(it)
	if g == nil || g.Version != c.version || g.Kind != record.SuggestReply || g.Handback || forbidChanges && len(g.Changes) > 0 {
		return it.Listed(), false, record.ErrSuggestionStale
	}
	c.g, c.a = g, record.SuggestionAttempt(it, c.version)
	if c.a != nil {
		switch {
		case c.a.Unresolved():
			return it.Listed(), false, record.ErrReplyInDoubt()
		case c.a.Status == record.SuggestionSent || c.text != c.a.Text:
			return it.Listed(), false, record.ErrSuggestionStale
		}
		if err := c.a.Retry(); err != nil {
			return it.Listed(), false, err
		}
	}
	if record.SuggestionReplyTarget(it) != c.target {
		return it.Listed(), true, record.ReplyTargetConflict(it, g)
	}
	return record.InboxItem{}, false, nil
}

// veto records a definitive, known-none refusal by the policy.
func (c *Confirmation) veto(ctx context.Context, s *record.InboxReplyPolicySnapshot, revision string) (record.InboxItem, error) {
	return c.recordRefusal(ctx, s, revision, assistantwire.CodeInboxReplyPolicyBlocked, false, "assistant-inbox.reply_policy_blocked"), record.ErrReplyPolicyBlocked
}

// recordRefusal stores the attempt as known not sent, with the decision s it was refused under.
func (c *Confirmation) recordRefusal(ctx context.Context, s *record.InboxReplyPolicySnapshot, revision, code string, retryable bool, reasonKey string) record.InboxItem {
	b, it, now := c.b, c.it, c.b.core.Now().UTC()
	if c.a == nil {
		c.a = it.NewReplyAttempt(c.g, c.text, c.req.clientID)
	}
	v := record.InboxReplyPolicySnapshot{ContentVersion: record.ReplyPolicyContentVersion(it), PolicyRevision: revision}
	if s != nil {
		v.Category, v.Route, v.Reviewed = s.Category, s.Route, s.Reviewed
	}
	c.a.Authorize(&v)
	c.a.Status, c.a.Retryable, c.a.Code, c.a.RetryAfter, c.a.At = record.SuggestionFailed, retryable, code, 0, now
	c.a.SenderEnded()
	it.HideReplyDraft()
	it.SettleReplyAliases(c.a, b.isCurrent(it))
	b.replyFailedLocked(it, c.a, reasonKey, now)
	b.Touched(it.ID)
	out := it.Listed()
	b.mu.Unlock()
	b.saveUndo(context.WithoutCancel(ctx), []*record.InboxItem{it}, nil)
	return out
}

// choose asks for the chosen sender's text, when the user chose one.
func (c *Confirmation) choose(ctx context.Context) (record.InboxItem, error) {
	if c.req.sender == "" {
		return c.look(ctx)
	}
	to, ok := c.b.ReplyDestination(c.it)
	if !ok || !record.PlainReply(c.it, c.g) {
		return c.refuse(record.ErrInvalidSender)
	}
	c.mentions = record.ActiveMentions(c.text, c.g.Mentions)
	if c.a != nil && (c.a.MentionsSet || len(c.a.Mentions) > 0) {
		c.mentions = slices.Clone(c.a.Mentions)
	}
	c.destination = &to
	c.b.mu.Unlock()
	return record.InboxItem{}, nil
}

// Destination is where a chosen sender would send it; false when none was chosen.
func (c *Confirmation) Destination() (record.ReplyDestination, bool) {
	if c.destination == nil {
		return record.ReplyDestination{}, false
	}
	return *c.destination, true
}

// Mentions are the people the text for a chosen sender names.
func (c *Confirmation) Mentions() []record.Mention { return c.mentions }

// ClientID names the send.
func (c *Confirmation) ClientID() string {
	if c.a != nil {
		return c.a.ClientID
	}
	return c.req.clientID
}

// SendAs takes the text the chosen sender puts out; nil when the hub has it as delivered already.
func (c *Confirmation) SendAs(ctx context.Context, t *record.ReplyTransport) (record.InboxItem, error) {
	c.b.mu.Lock()
	if out, moved, err := c.recheck(true); err != nil {
		if moved && record.FixedReplyTarget(c.it, c.g) {
			err = record.ErrSuggestionStale
		}
		c.b.mu.Unlock()
		return out, err
	}
	if !c.sameDestination() {
		return c.refuse(record.ErrSuggestionStale)
	}
	if c.it.InheritReplyUncertainty(c.g, c.text) != nil {
		return c.inDoubt(ctx)
	}
	c.transport, c.delivered = t, t == nil
	return c.look(ctx)
}

func (c *Confirmation) sameDestination() bool {
	to, ok := c.b.ReplyDestination(c.it)
	return ok && to == *c.destination
}

// look asks which messages went out to the item's chat since the draft was written, when they could replace it.
func (c *Confirmation) look(ctx context.Context) (record.InboxItem, error) {
	if c.replaceable() && !c.delivered {
		if chat := c.b.TargetKey(c.it); chat.Valid() {
			c.chat, c.draftSeq, c.seqKnown = &chat, c.g.DraftSeq, c.g.DraftSeqKnown
			c.b.mu.Unlock()
			return record.InboxItem{}, nil
		}
	}
	return c.reserve(ctx)
}

// replaceable reports whether it still is the model's own draft, which a message that went out may have answered for.
func (c *Confirmation) replaceable() bool {
	return record.PlainReply(c.it, c.g) && !c.it.EditedReply(c.g, c.a, c.text) && record.ReplaceableReplyDraft(c.it, c.g)
}

// Chat is the chat to look in for messages since the draft's place in it; false when there is no need.
func (c *Confirmation) Chat() (chat record.TargetKey, since int64, ok bool) {
	if c.chat == nil {
		return record.TargetKey{}, 0, false
	}
	return *c.chat, c.draftSeq, true
}

// SentSince takes the messages found in the chat. One that answered the item drops the draft instead of sending it.
func (c *Confirmation) SentSince(ctx context.Context, f record.SendFacts) (record.InboxItem, error) {
	b, it := c.b, c.it
	b.mu.Lock()
	if out, moved, err := c.recheck(c.transport != nil); err != nil {
		if moved {
			return c.fail(out, err)
		}
		b.mu.Unlock()
		return out, err
	}
	if c.transport != nil && !c.sameDestination() {
		return c.refuse(record.ErrSuggestionStale)
	}
	if it.InheritReplyUncertainty(c.g, c.text) != nil {
		return c.inDoubt(ctx)
	}
	if c.g.DraftSeq != c.draftSeq || c.g.DraftSeqKnown != c.seqKnown {
		return c.refuse(record.ErrSuggestionStale)
	}
	if !f.Empty() && c.replaceable() {
		if chat := b.TargetKey(it); chat.Valid() && chat.ChatOnly() == c.chat.ChatOnly() {
			alone := f.Direct(it) && b.countLocked(func(o *record.InboxItem) bool { return f.Reach(it, o) }) == 1
			if d, answered := f.Answer(it, c.g, false, alone); answered {
				w := BeginWrite(it)
				it.SettleSent(d, b.core.Now().UTC())
				b.Settle(w)
				b.mu.Unlock()
				b.SaveWrites(context.WithoutCancel(ctx), []*Write{w}, "send fact confirm settlement")
				return c.Listed(), record.ErrSuggestionStale
			}
		}
	}
	return c.reserve(ctx)
}

func (b *Book) countLocked(is func(*record.InboxItem) bool) int {
	n := 0
	for _, it := range b.items {
		if is(it) {
			n++
		}
	}
	return n
}

// reserve stores the attempt as sending, bound to what the owner approved.
func (c *Confirmation) reserve(ctx context.Context) (record.InboxItem, error) {
	b, it := c.b, c.it
	if c.a == nil {
		c.a = it.NewReplyAttempt(c.g, c.text, c.req.clientID)
	}
	if c.allowed != nil {
		c.a.Authorize(c.allowed)
	}
	c.a.Approve(c.req.approved, c.transport)
	c.a.Status, c.a.Retryable, c.a.Code, c.a.RetryAfter, c.a.At = record.SuggestionSending, false, "", 0, b.core.Now().UTC()
	c.a.SenderStarted()
	it.HideReplyDraft()
	c.fixed = record.FixedReplyTarget(it, c.g)
	b.Touched(it.ID)
	b.mu.Unlock()
	return b.reserveReply(ctx, it, c.a)
}

// StillAllowed checks the stored attempt once more before it is sent: the save may have waited behind another write.
// Neither display-cache policy nor a snapshot from before the save is sufficient.
func (c *Confirmation) StillAllowed(now ReplyRules) error {
	b, it := c.b, c.it
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.attemptConflictLocked(it, c.a); err != nil {
		return err
	}
	if record.ReplyPolicySendGate(it, c.g, now.policy) != nil || b.visibilityWithMembersExcludedLocked(it, now.visibility) {
		return record.ErrSuggestionStale
	}
	if record.VerifyReplyPolicySendAttempt(it, c.a, record.CompileReplyPolicy(now.policy)) != nil {
		return record.ErrReplyPolicyBlocked
	}
	return nil
}

// attemptConflictLocked is why a may not go on for the live item. The caller holds mu.
func (b *Book) attemptConflictLocked(it *record.InboxItem, a *record.InboxSuggestionAttempt) error {
	if !b.isCurrent(it) {
		return record.ErrSuggestionStale
	}
	return it.AttemptConflict(a)
}
