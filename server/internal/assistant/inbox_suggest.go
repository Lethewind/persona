package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/assistant/outboundcomposeadapt"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/outboundcompose"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- the suggestion tool (inbox_suggest; inbox_draft is its older name for a reply) ----

var errNotProcessing = i18n.ErrEnglish("inbox-errors.not_processing")

// errSuggestion is a suggestion the tool refuses, said so the model can hand in a better one.
type errSuggestion struct{ msg string }

func (e errSuggestion) Error() string { return e.msg }

var errStaleInboxTurn = errSuggestion{"this Inbox processing turn has been superseded or its processing_turn is missing; nothing was written; end this turn"}

// errReplyPolicyMoved: the turn stands, but its text was judged under a reply policy, or a decision by it, that is not the
// item's any more. Handing it in again has it judged again.
var errReplyPolicyMoved = replyPolicySuggestionErr(nil, record.ErrReplyPolicyStaleSnapshot)

var errSuggestFiled = errSuggestion{"this inbox item is already filed, so the suggestion was not submitted and the user cannot see it; end this turn"}
var errReportedFiled = errSuggestion{"this inbox item is already filed, so the reported step was not recorded; end this turn"}
var errTodoFromHandoff = errSuggestion{"a to-do is suggested by the conversation that processes the item, not one it was handed to"}

// suggest keeps the suggestion of the conversation sessionID on its event: the item's id, or a change the item does
// not offer (nothing kept then); errNotProcessing when no event's conversation runs there.
func (s *Service) suggest(ctx context.Context, sessionID string, in assist.SuggestIn) (string, *DocChange, error) {
	id, refused, _, _, err := s.suggestFrom(ctx, sessionID, in)
	return id, refused, err
}

// suggestFrom is suggest, also naming the conversation the event was handed to when the suggestion came from one
// (in.Item; nil for the event's processing conversation). titleIgnored says a source-named item kept its own title.
func (s *Service) suggestFrom(ctx context.Context, sessionID string, in assist.SuggestIn) (string, *DocChange, *SessionRef, bool, error) {
	id, refused, from, titleIgnored, _, _, err := s.suggestFromWithLink(ctx, sessionID, in)
	return id, refused, from, titleIgnored, err
}

// suggesting is one hand-in being judged: what the conversation wrote, the settings it is held to, and the item as it was
// last looked at. Models, settings and tasks are asked between two looks; the ledger takes the result only while the item
// still is as at the last one.
type suggesting struct {
	s        *Service
	session  string
	in       assist.SuggestIn
	cfg      assistantwire.InboxConfig
	policy   record.ReplyPolicySpec
	v        *ledger.Viewed
	it       *record.InboxItem      // a copy, as v saw it
	from     *SessionRef            // the conversation the item was handed to; nil for the one processing it
	written  bool                   // the composer was asked about the text
	judgedBy *assist.SuggestGrounds // once set, every later look at the item is held to them
}

// grounds captures the policy, instruction and document-read facts the hand-in is judged by.
func (x *suggesting) grounds() assist.SuggestGrounds {
	return assist.NewSuggestGrounds(x.it, x.in.Kind, x.in.Text, x.cfg, x.policy, len(x.in.Changes) > 0, x.written)
}

// hold holds the hand-in to cfg. Every publication observes the source-privacy boundary; actionable cards also need the
// reply policy.
func (x *suggesting) hold(cfg assistantwire.InboxConfig) {
	x.cfg, x.policy = cfg, record.ReplyPolicySpec{}
	if x.in.Kind == record.SuggestReply || x.in.Kind == SuggestAgent {
		x.policy = record.CompileReplyPolicy(cfg.ReplyPolicy)
	}
}

// look finds the item. waiting says a conversation is being started that may be this one, so the result is provisional.
func (x *suggesting) look(ctx context.Context) (v *ledger.Viewed, waiting bool, err error) {
	id, external := strings.TrimSpace(x.in.Item), strings.HasPrefix(x.in.ProcessingTurn, "external:")
	drafting := id != "" && x.session != "" && x.s.inbox.draftAgentStarting.Active(id) // before the look: it ends once the hand-off is on the item
	v, waiting, err = x.s.inbox.ViewFor(id, x.session, external)
	switch {
	case err != nil:
		return nil, waiting || drafting, errSuggestion{err.Error()}
	case v == nil:
		return nil, waiting, errNotProcessing
	case v.From() != nil:
		if it := v.Item(); external || it.ExternalReview != nil {
			if err := authorizeExternalReview(ctx, it, x.session, x.in, time.Now()); err != nil {
				return nil, false, err
			}
		}
	}
	return v, waiting, nil
}

func (x *suggesting) see(v *ledger.Viewed) { x.v, x.it, x.from = v, v.Item(), v.From() }

// find looks for the item, waiting for a start: a conversation that answers before its start returned (an agent runtime
// already running starts a turn at once) is on its item a moment later.
func (x *suggesting) find(ctx context.Context) error {
	v, waiting, err := x.look(ctx)
	waited := false
	for until := time.Now().Add(inboxDraftWait); waiting && time.Now().Before(until); {
		waited = true
		if hook := x.s.inbox.waitHook; hook != nil {
			hook()
		} else {
			time.Sleep(100 * time.Millisecond)
		}
		v, waiting, err = x.look(ctx)
	}
	if err != nil {
		return err
	}
	x.see(v)
	if !waited {
		return nil
	}
	return x.anew(ctx)
}

// anew reads the settings again, and the item after them. It goes between the last wait and a write: settings that change
// on their own move no item, so the ledger would not tell.
func (x *suggesting) anew(ctx context.Context) error {
	cfg, err := x.s.inboxConfigFresh(ctx)
	if err != nil {
		return record.ErrReplyPolicyDenied
	}
	x.hold(cfg)
	return x.same(ctx)
}

// recheck is anew with the checks a hand-in passed before.
func (x *suggesting) recheck(ctx context.Context, to suggestTarget) error {
	err := x.anew(ctx)
	if err == nil {
		return cmp.Or(x.check(), x.aimed(to))
	}
	if x.from != nil && !settingsMoved(err) {
		if it, ok := x.s.inbox.ItemCopy(x.it.ID); !ok || !it.Open() || it.ExternalReview == nil {
			return errStaleInboxTurn
		}
		return err
	}
	return x.lost(err)
}

// settingsMoved reports whether err is about the settings a hand-in is held to, not about its item.
func settingsMoved(err error) bool {
	return errors.Is(err, errReplyPolicyMoved) || errors.Is(err, record.ErrReplyPolicyDenied)
}

// same looks at the item again; it must still be this one, answered by this conversation. Every look goes through here, so
// this is where a change of what the hand-in is judged by is noticed, whichever wait it came in. What the hand-in itself
// writes meanwhile, its task link, is no part of the grounds. An item that is filed or has another turn is left to the
// caller, which has its own words for that.
func (x *suggesting) same(ctx context.Context) error {
	v, _, err := x.look(ctx)
	if err != nil {
		return err
	}
	if !v.SameParties(x.v) {
		return errNotProcessing
	}
	x.see(v)
	if x.judgedBy != nil && x.it.Open() && !x.superseded() {
		stale, policyMoved := x.judgedBy.Moved(x.grounds())
		if stale {
			return errStaleInboxTurn
		}
		if policyMoved {
			return errReplyPolicyMoved
		}
		return nil
	}
	return nil
}

// again looks at the item after something slow: it must still be open, and the turn still its own.
func (x *suggesting) again(ctx context.Context) error {
	if err := x.same(ctx); err != nil {
		return x.lost(err)
	}
	switch {
	case x.superseded():
		return errStaleInboxTurn
	case !x.it.Open():
		return errSuggestFiled
	}
	return nil
}

// lost is why the conversation answers the item no more, once it did: err only tells what a first look finds.
func (x *suggesting) lost(err error) error {
	it, ok := x.s.inbox.ItemCopy(x.it.ID)
	switch {
	case settingsMoved(err):
		return err
	case x.from == nil && ok && it.Agent != nil && it.Agent.SessionID == x.session:
		return errStaleInboxTurn // still its conversation: someone outside reviews the item now
	case x.from == nil || !ok:
		return errNotProcessing
	case !it.Open():
		return errSuggestFiled
	}
	return err
}

// superseded reports whether the turn is not the item's any more.
func (x *suggesting) superseded() bool {
	return assist.SuggestionSuperseded(x.in, x.it, x.from != nil)
}

// overtaken reports whether the turn is not the item's any more, or new messages wait that it has not read.
func (x *suggesting) overtaken() bool {
	return assist.SuggestionOvertaken(x.in, x.it, x.from != nil,
		record.ReplyPolicyApplies(x.cfg.ReplyPolicy, x.it) || x.policy.AppliesTo(x.it))
}

func (x *suggesting) check() error {
	err := assist.CheckSuggestionState(x.in, x.it, x.from != nil, x.v.Hidden(x.cfg.Visibility),
		record.ReplyPolicyApplies(x.cfg.ReplyPolicy, x.it) || x.policy.AppliesTo(x.it))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, assist.ErrSuggestionStaleTurn):
		return errStaleInboxTurn
	case errors.Is(err, assist.ErrSuggestionTodoFromHandoff):
		return errTodoFromHandoff
	case errors.Is(err, assist.ErrSuggestionFiled):
		return errSuggestFiled
	case errors.Is(err, assist.ErrSuggestionReportedFiled):
		return errReportedFiled
	case errors.Is(err, record.ErrCannotReply):
		return record.ErrCannotReply
	default:
		return errSuggestion{err.Error()}
	}
}

// fits reports whether the item takes this kind of hand-in at all.
func (x *suggesting) fits() error {
	if err := assist.CheckSuggestionFits(x.in, x.it, x.from != nil); err != nil {
		return errSuggestion{err.Error()}
	}
	return nil
}

// compose has a reply written in the user's voice, when that is on. applied says the reply is the composed text now.
func (x *suggesting) compose(ctx context.Context, owner string) (res outboundcomposeadapt.FrozenPublishResult, applied bool, err error) {
	seq := x.it.SuggestSeq
	if record.LegacySuggestion(x.it) != nil {
		seq = max(seq, 1)
	}
	snap := x.s.snapshotInboxShadow(x.it, owner, x.from, seq+1, x.in.Text, "").WithMentions(x.in.Mentions)
	if !snap.Valid() {
		return res, false, nil
	}
	before := x.it
	x.written = true
	if got, ran := x.s.enforceComposeInboxReply(ctx, snap); ran {
		res = got
		if text := res.FinalText(); res.Composed() && strings.TrimSpace(text) != "" && text != x.in.Text {
			if mentions, ok := outboundvoice.ApplyComposedInboxMentions(text, x.in.Mentions); ok {
				x.in.Text, applied = text, true
				if len(x.in.Mentions) > 0 {
					x.in.Mentions = mentions
				}
			}
		}
	}
	if err := x.anew(ctx); err != nil {
		return res, applied, err
	}
	if x.overtaken() || x.it.SuggestSeq != before.SuggestSeq || x.it.Last != before.Last || x.it.Context != before.Context {
		return res, applied, errStaleInboxTurn
	}
	if !x.it.Open() {
		return res, applied, errSuggestFiled
	}
	if err := x.fits(); err != nil {
		return res, applied, err
	}
	if x.v.Hidden(x.cfg.Visibility) {
		return res, applied, record.ErrCannotReply
	}
	return res, applied, nil
}

// instructed is the user's instruction the text answers under a policy of the older kind. An unconsumed instruction is
// part of the generated replacement's authority, and reported progress in between does not consume it: the text is
// classified with the original conversation, and the whole item must still be the same after that.
func (x *suggesting) instructed(ctx context.Context) (string, error) {
	instruction, ask := record.ReplyInstructionForSuggestion(x.it, x.in.Text, x.cfg.ReplyPolicy)
	if instruction == nil || !ask {
		if instruction == nil {
			return "", nil
		}
		return instruction.ID, nil
	}
	policy, before := x.cfg.ReplyPolicy, x.v
	category, classifyErr := x.s.classifyReplyPolicyInput(ctx, policy, prompts.InboxReplyPolicyInput{
		Text: x.in.Text, Original: x.it.Context + "\n\nOwner draft instruction:\n" + instruction.Detail, Edit: true,
	})
	cfg, err := x.s.inboxConfigFresh(ctx)
	switch {
	case err != nil:
		return "", record.ErrReplyPolicyDenied
	case x.same(ctx) != nil || !x.v.SameState(before):
		return "", errStaleInboxTurn
	case x.v.Hidden(cfg.Visibility):
		return "", record.ErrCannotReply
	case !reflect.DeepEqual(policy, cfg.ReplyPolicy), classifyErr != nil, record.ReplyRoute(category, policy) != record.ReplyRouteOwnerDraft:
		return "", record.ErrReplyPolicyDenied
	}
	x.hold(cfg)
	return instruction.ID, nil
}

// judged is the policy's decision about the exact text. Every reply, Agent instruction and handback the policy covers
// needs one; an active rewrite adds its instruction to what is judged and never replaces the decision.
func (x *suggesting) judged(ctx context.Context) (snap *record.InboxReplyPolicySnapshot, instructionID string, err error) {
	instruction, review := record.ReplyInstructionForSuggestion(x.it, x.in.Text, x.policy)
	if instruction != nil {
		instructionID = instruction.ID
	}
	subject := record.ReplyPolicySubjectOf(x.it)
	asked := subject
	if review {
		asked = asked.WithInstruction(instruction)
	}
	policy := x.policy
	snap, gateErr := x.s.gateReplyPolicySuggestion(ctx, policy, asked, record.CloneReplyPolicySnapshot(x.it.ReplyPolicy), x.in.Text)
	cfg, err := x.s.inboxConfigFresh(ctx)
	if err != nil {
		return nil, "", record.ErrReplyPolicyBlocked
	}
	if gateErr != nil {
		return nil, "", replyPolicySuggestionErr(snap, gateErr)
	}
	x.hold(cfg)
	if it, ok := x.s.inbox.ItemCopy(x.it.ID); !ok || !it.Open() {
		return nil, "", errSuggestFiled
	}
	moved := x.again(ctx)
	switch {
	case moved == nil || errors.Is(moved, errReplyPolicyMoved):
	case x.from == nil && errors.Is(moved, errNotProcessing):
		return nil, "", errStaleInboxTurn
	default:
		return nil, "", moved
	}
	if x.v.Hidden(cfg.Visibility) {
		return nil, "", record.ErrCannotReply
	}
	version := record.ReplyPolicyContentVersion(x.it)
	if moved != nil || !x.policy.AppliesTo(x.it) || x.policy.Revision() != policy.Revision() || version != subject.ContentVersion() || x.policy.AllowsOwnerDraft(snap, version) != nil {
		return nil, "", replyPolicySuggestionErr(snap, record.ErrReplyPolicyStaleSnapshot)
	}
	return snap, instructionID, nil
}

// suggestTarget is where a suggested Agent or hand-off goes.
type suggestTarget struct {
	agent       inboxreconcile.ChainAgentTarget
	agentTitle  string
	tier        string
	cwdFallback bool
	handoff     inboxHandoffTarget
	todoID      string // the item's task, with the link this hand-in makes
}

func (x *suggesting) todoID() string {
	if x.it.Agent == nil {
		return ""
	}
	return x.it.Agent.TodoID
}

// aimed checks that the item still has what target found the target by.
func (x *suggesting) aimed(to suggestTarget) error {
	switch {
	case to.agent.SessionID() != "" && !x.it.LinksAgent(to.agent.MachineID(), to.agent.SessionID()):
		return errAgentUnlinked
	case to.handoff.Role == handoffRoleTask && x.todoID() != to.todoID:
		return errHandoffTaskChanged
	}
	return nil
}

var errAgentUnlinked = errSuggestion{"the linked Agent is no longer on this inbox item: omit session to start a new Agent"}
var errHandoffTaskChanged = errSuggestion{"the item's linked task changed while validating the handoff target: choose an eligible target or fall back to reply/agent"}

// target checks where a suggested Agent or hand-off goes, and the task a follow waits for.
func (x *suggesting) target(ctx context.Context, follow *InboxFollow) (to suggestTarget, err error) {
	s, in := x.s, &x.in
	to.tier = in.Tier
	switch {
	case in.Kind == SuggestAgent && in.Session != "":
		if to.agent, to.agentTitle, err = validateReusableInboxAgent(ctx, s, x.session, x.it.ChainAgents(), in.Machine, in.Session); err != nil {
			return to, err
		}
		if err = x.again(ctx); err == nil {
			err = x.aimed(to)
		}
	case in.Kind == SuggestAgent && (in.Tier != "" || strings.TrimSpace(in.Cwd) != "" || in.Readonly):
		in.Cwd, to.cwdFallback, to.tier, err = inboxreconcile.ResolveNewInboxAgentSuggestion(in.Cwd, in.Tier, in.Readonly,
			func() (string, bool, error) {
				return guardInboxAgentCwd(ctx, s, x.session, in.Machine, in.Cwd, "", true)
			},
			func() (string, error) {
				callerSpace := ""
				if x.session != "" && s.settings(ctx).Main != x.session {
					callerSpace, _ = s.selfSpace(ctx, x.session)
				}
				return s.models().PreflightInboxAgent(ctx, in.Machine, in.Tier, in.Model, in.Readonly, callerSpace, s.callerDirection(ctx, x.session))
			})
		if err != nil {
			return to, errSuggestion{err.Error()}
		}
		err = x.again(ctx)
	case in.Kind == SuggestHandoff:
		to.todoID = taskapp.ProspectiveTodoID(x.todoID(), in.TaskLink)
		if to.handoff, err = s.validateHandoffTarget(ctx, to.todoID, x.session, in.Machine, in.Session); err != nil {
			return to, err
		}
		if x.from != nil {
			return to, errNotProcessing
		}
		if err = x.again(ctx); err == nil && to.handoff.Role == handoffRoleTask && taskapp.ProspectiveTodoID(x.todoID(), in.TaskLink) != to.todoID {
			err = errHandoffTaskChanged
		}
	}
	if err != nil || follow == nil || follow.TargetKind != assistantwire.FollowTargetTask {
		return to, err
	}
	if err := s.validateFollowTaskTarget(ctx, x.it.ID, x.todoID(), string(follow.TaskID), in.TaskLink); err != nil {
		return to, err
	}
	return to, x.again(ctx)
}

// link links the item to its task, first of all: the rest of the hand-in is about the linked item. done says that there is
// nothing else to keep.
func (x *suggesting) link(ctx context.Context, follow *InboxFollow, to suggestTarget) (res *assistantwire.TwinTaskLinkResult, done bool, err error) {
	in, id := x.in, x.it.ID
	linked, err := taskapp.ApplyTwinTaskLink(ctx, x.s, assistantwire.ExternalInboxItemID(id), *in.TaskLink)
	if err != nil {
		return nil, true, errSuggestion{err.Error()}
	}
	if follow != nil && follow.TargetKind == assistantwire.FollowTargetTask {
		if t, ok := x.s.todoNow(string(follow.TaskID)); !ok || t.DoneAt != nil || t.Cancelled() {
			return &linked, true, errSuggestion{fmt.Sprintf("follow.task_id %q became terminal before follow could be saved", follow.TaskID)}
		}
	}
	more := inboxreconcile.SuggestHasWrite(in.Kind, in.Follow != nil, in.Reported != nil, in.Recap, in.Title, in.Summary, len(in.Related))
	switch err := x.same(ctx); {
	case err != nil && !more:
		return &linked, true, nil
	case errors.Is(err, errStaleInboxTurn), errors.Is(err, errReplyPolicyMoved):
		return &linked, true, err
	case err != nil:
		return &linked, true, errNotProcessing
	case in.ProcessingTurn != x.it.Agent.ProcessingTurn && more:
		return &linked, true, errStaleInboxTurn
	case in.ProcessingTurn != x.it.Agent.ProcessingTurn:
		return &linked, true, nil
	case (in.Kind != "" || in.Follow != nil || in.Reported != nil) && !x.it.Open():
		return &linked, true, errSuggestFiled
	case in.Kind == SuggestHandoff && to.handoff.Role == handoffRoleTask && x.it.Agent.TodoID != to.todoID:
		return &linked, true, errHandoffTaskChanged
	}
	return &linked, !more, nil
}

// afterLink is err for a hand-in whose task link is made: the link stays, and only the rest was refused.
func afterLink(linked *assistantwire.TwinTaskLinkResult, err error) error {
	if linked == nil || err == nil {
		return err
	}
	ends := errors.Is(err, errStaleInboxTurn) || errors.Is(err, errSuggestFiled) || errors.Is(err, errReportedFiled) ||
		errors.Is(err, errNotProcessing) || errors.Is(err, record.ErrCannotReply)
	return taskapp.NewLinkedRefusal(linked, err, !ends)
}

// composedSuggestion is the reply as the composer wrote it.
type composedSuggestion struct {
	mode    outboundcompose.Mode
	res     *outboundcomposeadapt.FrozenPublishResult
	applied bool
}

// card makes the suggestion of what was handed in, with the marks of the checks of its text. It writes the downgrade of a
// reply that says what the item does not into in.
func (x *suggesting) card(ctx context.Context, in *assist.SuggestIn, to suggestTarget, c composedSuggestion) *record.InboxSuggestion {
	s, it, lang := x.s, x.it, x.s.inbox.UserLang()
	links := inboxcontext.ResolveSuggestionLinks(in.Links, in.Artifacts, in.Text, in.Note)
	if in.Kind == record.SuggestReply && !in.Handback {
		if dg, hText, hNote, hLinks, cov, reason, n := cardpolicy.EvaluateInboxReplyGrounding(lang, it.Connector, it.Title, it.Preview, it.Context, in.Text, assist.OwnerReplyInstruction(it, x.from), nil); dg {
			s.logf("inbox: grounding_downgrade item=%s coverage=%s reason=%s ungrounded=%d", it.ID, cov, reason, n)
			in.Handback, in.Text, in.Note, in.Mentions, links = true, hText, hNote, nil, hLinks
		}
	}
	g := &record.InboxSuggestion{Kind: in.Kind, Text: in.Text, Note: clip(strings.TrimSpace(in.Note), 600), Handback: in.Handback, Due: in.Due,
		Mentions: slices.Clone(in.Mentions), Changes: in.Changes, Links: links, Cwd: strings.TrimSpace(in.Cwd)}
	if x.from != nil { // the card a reply is written with: the suggesting conversation's prompt's, the twin's first message's
		g.ToneCard = s.tonecards().Spoken(x.from.SessionID)
	} else if it.Agent != nil {
		g.ToneCard = s.tonecards().SpokenOr(it.Agent.SessionID, it.Agent.ToneCard)
	}
	switch in.Kind {
	case record.SuggestReply:
		if in.Handback {
			break
		}
		g.LintReport, g.TelemetryLintReport = outboundvoice.LintInboxReplyReports(outboundVoiceGateMode(s, ctx), g.Text, it.Context, "")
		if c.mode == outboundcompose.ModeEnforce && c.res.PendingActionID() != "" {
			missingDec, dialectRes := c.res.EffectiveAnnotations(c.applied)
			g.LintReport, g.Note = outboundvoice.AttachComposeInboxAnnotations(lang, g.LintReport, g.Note, c.applied, g.Text, c.res.BaselineText(), missingDec, dialectRes)
			g.ComposeAnnotated = c.applied || missingDec || dialectRes
		}
	case SuggestAgent:
		if to.agent.SessionID() != "" {
			g.MachineID, g.SessionID, g.TargetTitle, g.Cwd = to.agent.MachineID(), to.agent.SessionID(), to.agentTitle, ""
			break
		}
		if m, ok := s.machineByName(ctx, in.Machine); ok {
			g.MachineID = m.ID
		}
		g.Tier, g.Model, g.Readonly = to.tier, in.Model, in.Readonly
	case SuggestHandoff:
		g.MachineID, g.SessionID, g.TargetTitle = to.handoff.MachineID, to.handoff.SessionID, to.handoff.Title
	}
	return g
}

func (s *Service) suggestFromWithLink(ctx context.Context, sessionID string, in assist.SuggestIn) (string, *DocChange, *SessionRef, bool, bool, *assistantwire.TwinTaskLinkResult, error) {
	refuse := func(id string, linked *assistantwire.TwinTaskLinkResult, err error) (string, *DocChange, *SessionRef, bool, bool, *assistantwire.TwinTaskLinkResult, error) {
		return id, nil, nil, false, false, linked, afterLink(linked, err)
	}
	suggested := time.Now()
	if err := in.Check(); err != nil {
		return refuse("", nil, errSuggestion{err.Error()})
	}
	var follow *InboxFollow
	var loc *time.Location
	if in.Follow != nil {
		var err error
		if follow, err = parseSuggestFollow(in.Follow, time.Now()); err != nil {
			return refuse("", nil, err)
		}
	}
	if in.Follow != nil || in.Kind == SuggestAgent {
		loc = s.location(ctx)
	}
	if s.inboxReady(ctx) != nil {
		return refuse("", nil, errInboxUnavailable)
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return refuse("", nil, record.ErrReplyPolicyDenied)
	}
	x := &suggesting{s: s, session: sessionID, in: in}
	x.hold(cfg)
	owner, mode := s.hello(ctx).Owner, outboundComposeMode(s, ctx)
	var draftSeq int64
	var draftSeqKnown bool
	if in.Kind == record.SuggestReply {
		var seqErr error
		draftSeq, seqErr = s.approvalDurable().CurrentGlobalSeq(ctx)
		draftSeqKnown = seqErr == nil
	}
	if err := x.find(ctx); err != nil {
		return refuse("", nil, err)
	}
	first, generation := x.v, x.it.ExternalReviewGen
	if err := x.check(); err != nil {
		return refuse("", nil, err)
	}
	if in.TaskLink != nil {
		if !s.inboxOriginAllowsTaskLink(ctx, sessionID, x.it.ID) {
			return refuse("", nil, errSuggestion{"task_link is only allowed in the item's own OriginInbox conversation"})
		}
		err := x.again(ctx)
		switch {
		case (err == nil || errors.Is(err, errSuggestFiled)) && x.overtaken():
			err = errStaleInboxTurn
		case err == nil && !x.it.TaskLinkEligible():
			err = errSuggestion{"this inbox item is not eligible for task links"}
		}
		if err != nil {
			return refuse("", nil, err)
		}
	}
	var composed outboundcomposeadapt.FrozenPublishResult
	composeApplied := false
	defer func() { s.outboundComposers().RecordFrozenRenderAborted(&composed) }()
	if mode == outboundcompose.ModeEnforce && in.Kind == record.SuggestReply && !in.Handback && len(in.Changes) == 0 && x.it.Open() {
		if composed, composeApplied, err = x.compose(ctx, owner); err != nil {
			return refuse("", nil, err)
		}
	}
	instructionID, authorizes := "", in.Kind == record.SuggestReply || in.Kind == SuggestAgent
	if inboxsend.IsLegacyReplyPolicyConfig(x.cfg.ReplyPolicy) {
		if authorizes && record.ReplyPolicyApplies(x.cfg.ReplyPolicy, x.it) {
			if instructionID, err = x.instructed(ctx); err != nil {
				return refuse(x.it.ID, nil, err)
			}
		}
		if err := record.ReplyPolicySuggestionGate(x.it, in.Kind, x.cfg.ReplyPolicy); err != nil {
			return refuse(x.it.ID, nil, err)
		}
	}
	for _, ch := range in.Changes {
		if x.it.Doc == nil || !docOffers(*x.it.Doc, ch) {
			return x.it.ID, &ch, nil, false, false, nil, nil
		}
	}
	grounds := x.grounds()
	x.judgedBy = &grounds
	var decision *record.InboxReplyPolicySnapshot
	if x.policy.AppliesTo(x.it) && authorizes && x.it.Open() {
		var id string
		if decision, id, err = x.judged(ctx); err != nil {
			return refuse("", nil, err)
		}
		instructionID = cmp.Or(id, instructionID)
	}
	to, err := x.target(ctx, follow)
	if err != nil {
		return refuse("", nil, err)
	}
	var linkRes *assistantwire.TwinTaskLinkResult
	if in.TaskLink != nil {
		if err = x.anew(ctx); err != nil {
			err = x.lost(err)
		} else {
			err = x.check() // not where it goes: that is about the item as linked
		}
		if err != nil {
			return refuse("", nil, err)
		}
		var done bool
		if linkRes, done, err = x.link(ctx, follow, to); err != nil || done {
			return refuse(x.it.ID, linkRes, err)
		}
	}
	for {
		if x.overtaken() {
			return refuse(x.it.ID, linkRes, errStaleInboxTurn)
		}
		if !x.v.SameReview(first) || x.from != nil && (!x.it.Open() || x.v.Filing() || x.it.ExternalReviewGen != generation) {
			return refuse("", linkRes, errStaleInboxTurn)
		}
		review := x.it.ExternalReview != nil
		if !review && x.it.ExternallyRouted() && (x.it.Urgent || x.it.OwnerOK()) && in.Kind == SuggestConclusion {
			return refuse("", linkRes, errSuggestion{"leave the item open for the owner's follow-up"})
		}
		out := x.in // the check of the text may turn a reply into a handback
		titleIgnored := strings.TrimSpace(out.Title) != "" && !x.it.TakesTitle()
		answer := ledger.NewProposal(out.ProcessingTurn, out.Recap, out.Title, out.Summary, out.Related)
		if out.Reported != nil {
			answer = answer.WithReport(out.Reported.Text, out.Reported.By)
		}
		if out.Kind == "" && out.Follow == nil && (out.TaskLink == nil || strings.TrimSpace(out.Recap) != "" || out.Reported != nil) {
			answer = answer.WithoutOffer()
		}
		if out.Kind != "" && x.it.Open() {
			x.it.Describe(out.Recap, out.Title, out.Summary) // the title its text is checked against
			g := x.card(ctx, &out, to, composedSuggestion{mode: mode, res: &composed, applied: composeApplied})
			g.ReplyInstruction, g.DraftSeq, g.DraftSeqKnown = instructionID, draftSeq, draftSeqKnown
			shown := x.v
			if err := x.recheck(ctx, to); err != nil {
				return refuse("", linkRes, err)
			}
			if !x.v.SameState(shown) || !x.v.SameReview(shown) {
				continue
			}
			answer = answer.WithSuggestion(g, out.Outcome, inboxreconcile.SuggestionChainText(s.inbox.UserLang(), out.Kind, out.Handback, to.handoff.Main, to.handoff.Title, g.SessionID, g.TargetTitle),
				ledger.NewReplyRules(x.cfg.ReplyPolicy, x.cfg.Visibility), decision).WithAutoStart(x.cfg.Agent, loc)
		}
		if follow != nil {
			answer = answer.WithFollow(follow, loc)
		}
		if review {
			answer = answer.WithReview(out.Note, s.inbox.sourceName(x.it.Source), inboxTriageRev)
		}
		done, err := x.v.Take(ctx, answer, suggested)
		if errors.Is(err, ledger.ErrViewMoved) {
			if err := x.recheck(ctx, to); err != nil {
				return refuse("", linkRes, err)
			}
			continue
		}
		if err == nil {
			s.outboundComposers().RecordFrozenRendered(&composed, out.Text)
			err = s.suggestionTaken(ctx, x, done, out, owner, mode, !review)
		} else {
			err = afterLink(linkRes, err)
		}
		return x.it.ID, nil, x.from, titleIgnored, to.cwdFallback, linkRes, err
	}
}

// suggestionTaken goes on with a stored hand-in: it may be sent or started at once, and the conversations it concerns see
// its card.
func (s *Service) suggestionTaken(ctx context.Context, x *suggesting, done *ledger.Proposed, in assist.SuggestIn, owner string, mode outboundcompose.Mode, cards bool) error {
	it, g, id := done.Item(), done.Offered(), x.it.ID
	if g != nil && g.Kind == record.SuggestReply && !g.Handback && mode == outboundcompose.ModeShadow {
		if snap := s.snapshotInboxShadow(it, owner, x.from, g.Version, g.Text, "").WithMentions(g.Mentions); snap.Valid() {
			s.shadowComposeInboxReply(ctx, snap)
		}
	}
	if sent, err := s.autoSendSuggestion(ctx, id, done.Version()); sent || err != nil {
		return err
	}
	if trigger, ready := done.Ready(); ready {
		notifyAutoAgentReady(ctx, s, id, done.Version(), trigger)
	}
	if now := time.Now(); g != nil && g.AutoStartAt != nil {
		if g.AutoStartAt.After(now) {
			syncInboxAutoStartWake(s, x.cfg.Agent, now)
		} else {
			go checkInboxAutoAgents(context.WithoutCancel(ctx), s, now)
		}
	}
	if g != nil && g.Kind == record.SuggestReply && x.from == nil {
		if card := messageCardOf(it); card != nil {
			s.messageCard(ctx, id, *card)
		}
	}
	if cards {
		if card := assist.HandoffCardOf(it, g, in.Outcome); card != nil {
			s.postHandoffCard(ctx, *x.from, id, *card)
		}
	}
	if done.Stops() {
		s.tellSoon(ctx, done.Ref())
	}
	return nil
}

func (s *Service) inboxOriginAllowsTaskLink(ctx context.Context, sessionID, itemID string) bool {
	o, _ := s.origins().Of(ctx, sessionID)
	return o.Is(conversationhistory.OriginInbox) && (o.Ref() == "" || o.Ref() == itemID)
}

// inboxDraft keeps the reply drafted in conversation sessionID (inbox_draft, the older name): suggest with kind reply.
func (s *Service) inboxDraft(ctx context.Context, sessionID, text, note string, proposed []DocChange, processingTurn string) (string, *DocChange, error) {
	id, refused, err := s.suggest(ctx, sessionID, assist.SuggestIn{Kind: record.SuggestReply, Text: text, Note: note, Changes: proposed, ProcessingTurn: processingTurn})
	var se errSuggestion
	if err != nil && !errors.Is(err, ledger.ErrNotPersisted) && !errors.Is(err, errSuggestFiled) && !errors.Is(err, errStaleInboxTurn) && !errors.As(err, &se) {
		return "", nil, nil
	}
	return id, refused, err
}

func (s *Service) toolInboxSuggest(ctx context.Context, self string, args json.RawMessage) (string, error) {
	var in assist.SuggestIn
	if err := json.Unmarshal(args, &in); err != nil {
		return "", fmt.Errorf("arguments: %v", err)
	}
	_, refused, from, titleIgnored, cwdFallback, linkRes, err := s.suggestFromWithLink(ctx, self, in)
	if err != nil {
		return "", err
	}
	if refused != nil {
		return "", fmt.Errorf("change %+v is not one the item lists (ref, field and one of its values)", *refused)
	}
	return inboxreconcile.AppendCwdFallbackNotice(taskapp.FormatInboxSuggestReply(linkRes, in.Kind != "", in.Follow != nil,
		strings.TrimSpace(in.Recap) != "", in.Reported != nil, from != nil, titleIgnored), cwdFallback), nil
}

func validateReusableInboxAgent(ctx context.Context, s *Service, selfSid string, chainAgents []inboxreconcile.ChainAgentTarget, rawMachine, rawSession string) (inboxreconcile.ChainAgentTarget, string, error) {
	target, title, err := inboxreconcile.ResolveReusableAgentTarget(chainAgents, rawMachine, rawSession, selfSid,
		func(raw string) string { m, _ := s.deviceByMachine(s.devices(ctx), raw); return m.ID },
		s.sameMachine,
		func(m, sid string) bool { return inboxSessionDeleted(ctx, s, m, sid) },
		func(m, sid string) (proto.Session, bool, bool) { return s.inboxAgentSession(ctx, m, sid) },
		stoppedAgent, ownTitle)
	if err != nil {
		return inboxreconcile.ChainAgentTarget{}, "", errSuggestion{err.Error()}
	}
	return target, title, nil
}

func guardInboxAgentCwd(ctx context.Context, s *Service, sessionID, machine, rawCwd, fallbackCwd string, allowReject bool) (string, bool, error) {
	if strings.TrimSpace(rawCwd) == "" {
		return "", false, nil
	}
	target, hasTarget := s.machineByName(ctx, cmp.Or(machine, s.settings(ctx).MachineID))
	callerSpace, _ := s.selfSpace(ctx, sessionID)
	cat := workdirCatalog(target, s.tracks(ctx))
	judge := func(p string) (bool, bool) {
		v := cat.JudgeWorkdir(identity.NodePath(p))
		return v == spaceprofile.WorkdirVerdictRejectAssistant(), v.Rejected() && v != spaceprofile.WorkdirVerdictRejectAssistant()
	}
	spaceAt := identity.SpaceAt
	if hasTarget {
		spaceAt = func(p string) string { return s.spaceSlugAt(ctx, target, p) }
	}
	return inboxreconcile.GuardInboxAgentCwd(rawCwd, target.Home, target.HomeReal, callerSpace, fallbackCwd, allowReject, judge, identity.IsMainAssistantDir, spaceAt)
}

func (s *Service) observeInboxTiming(machine, session string, items []proto.Item) {
	s.inbox.timings.Observe(machine, session, items, s.logf)
}
