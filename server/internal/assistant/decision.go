package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Decisions the owner can answer (#3804, docs/assistant/todos.md "Decisions the owner can answer"). A supervised task
// reviewed needs_user reaches the owner only as a decision: it names why only they can decide (why_owner), what is to
// be decided in one sentence, the option recommended, two to four options with what each leads to, and what waiting
// costs; anything less is refused and the supervisor decides, sends the work back or closes it. The hub, not the
// model, adds where the task came from and where it stands. A decision that can be undone takes its recommendation
// after decisionDefaultAfter unless the review set its own deadline (decision_deadline.go); one that cannot, or that
// other people will see, is never taken and is raised again once a day. One older than decisionRecheckAfter goes back
// to its supervisor once to confirm its facts (recheck), and a needs_user task with nothing the owner can answer goes
// back once to be restated (undecidable). Besides its options every decision takes three fixed answers that say the
// owner cannot answer it; each goes to the supervisor as a signal (owner_cannot_answer) and is counted.

// Why only the owner can decide (task_review why_owner).
const (
	whyIrreversible  = cardburst.WhyIrreversible
	whyVisible       = cardburst.WhyVisible
	whyPriority      = cardburst.WhyPriority
	whyAcceptance    = cardburst.WhyAcceptance
	whyOnlyOwnerKnow = cardburst.WhyOnlyOwnerKnow
)

var whyOwners = cardburst.WhyOwners

// The fixed answers every decision takes besides its options: the owner cannot answer it as asked.
const (
	respondDecideYourself = "decide_yourself"
	respondNotAsked       = "not_what_i_asked"
	respondExplainFirst   = "explain_first"
)

var ownerResponses = []string{respondDecideYourself, respondNotAsked, respondExplainFirst}

// The supervision signals of a decision (supervise_signals.go).
const (
	sigRecheck      = "recheck"             // a decision waited over a day: confirm its facts and re-issue it, or close it
	sigUndecidable  = "undecidable"         // a needs_user task with nothing the owner can answer: restate it, or close it
	sigOwnerCannot  = "owner_cannot_answer" // the owner answered a decision with one of ownerResponses
	workOwnerCannot = "owner_cannot_answer" // the work event that counts it (agents_routes.go)
)

var (
	// decisionDefaultAfter: a decision that can be undone and has no deadline of its own takes its recommendation after
	// this long.
	decisionDefaultAfter = 24 * time.Hour
	// decisionRecheckAfter: a decision that waited this long goes back to its supervisor once before it can be shown again.
	decisionRecheckAfter = 24 * time.Hour
	// decisionSettle: how long after its review (or after its ask was taken) a needs_user task may be without an ask
	// before that counts as undecidable: the ask is being written, or the answer is on its way to the agent.
	decisionSettle = 10 * time.Minute
)

// DecisionOption is one option of a decision: its optional stable id, its
// localizable label, and what choosing it leads to.
type DecisionOption = assistantwire.TodoDecisionOption

func terminalResumeInstruction(label string, agents []TodoAgent) (bool, string) {
	return taskapp.TerminalResumeInstruction(label, func(name string) bool {
		return slices.ContainsFunc(agents, func(a TodoAgent) bool { return taskapp.TerminalSessionMatches(a.SessionID, name) })
	})
}

func terminalResumeLabel(label string, agents []TodoAgent) bool {
	manual, _ := terminalResumeInstruction(label, agents)
	return manual
}

// decisionTerminal returns a task-owned target. An archived/released binding is
// never used to redirect an owner's recovery action to another Agent.
func decisionTerminal(t Todo, label string, asked time.Time) *SessionRef {
	manual, name := terminalResumeInstruction(label, t.Agents)
	if !manual || name == "" {
		return nil
	}
	var match *SessionRef
	for _, a := range t.Agents {
		if !a.active() || a.LinkedAt.After(asked) || !taskapp.TerminalSessionMatches(a.SessionID, name) {
			continue
		}
		if match != nil {
			return nil
		}
		match = &SessionRef{MachineID: a.MachineID, SessionID: a.SessionID}
	}
	return match
}

// reviewDecision is what a needs_user review says of its decision, as checked (readDecisionSpec).
type reviewDecision struct {
	WhyOwner, Headline, Reason, EvidenceDetail, Recommend, CostOfWaiting, CostOfWaitingFull string
	Options                                                                                 []DecisionOption
	OptionLeadsFull                                                                         []string
	OptionFollowUps                                                                         []*compositeBotMessage
	VisualEvidence                                                                          *visualEvidence
}

// decisionSpec holds the raw fields of a needs_user decision before validation and splitting.
type decisionSpec struct {
	WhyOwner, Headline, Reason, EvidenceDetail, Recommend, CostOfWaiting string
	BriefMissing                                                         []string
	Options                                                              []DecisionOption
	OptionFollowUps                                                      []*compositeBotMessage
	VisualEvidence                                                       *visualEvidence
}

func decisionPushLevel(why string) string { return cardburst.DecisionPushLevel(why) }

// neverDefault: the decision is never taken by default (it cannot be undone, or other people will see it).
func neverDefault(why string) bool { return why == whyIrreversible || why == whyVisible }

// decisionElse is what a refused needs_user is told to do instead.
const decisionElse = "When nothing needs the user, don't use needs_user: decide it yourself and send the agent on (agent_send), " +
	"send the work back (rework), or close it (accepted or cancelled). A task that only waits for something or someone is no " +
	"decision either: park it (parked, with reason, waiting_on, evidence and until), and it comes back to you at that time."

// Shared rune caps for needs_user decision fields across validation (readDecisionSpec) and stored asks (askConclusion).
// Long rationale, verification metrics, and overflow details go into EvidenceDetail (collapsed on Feishu cards).
const (
	decisionReasonMaxRunes        = 2000
	decisionOptionLeadsToMaxRunes = 80
	decisionOptionFullMaxRunes    = 400
	decisionCostOfWaitingMaxRunes = 80
	decisionCostFullMaxRunes      = 400
	decisionSummaryMaxRunes       = 200
)

// readDecision checks a review's decision: every part there, the recommended option first among two to four. The
// error names everything missing at once, and what to do when nothing needs the owner.
func readDecision(why, reason, recommend, cost string, options []DecisionOption) (reviewDecision, error) {
	return readDecisionForPolicy(why, reason, recommend, cost, options, false)
}

func readDecisionForPolicy(why, reason, recommend, cost string, options []DecisionOption, modelLed bool) (reviewDecision, error) {
	return readDecisionSpec(decisionSpec{
		WhyOwner:      why,
		Reason:        reason,
		Recommend:     recommend,
		CostOfWaiting: cost,
		Options:       options,
	}, modelLed)
}

func readDecisionSpec(in decisionSpec, modelLed bool) (reviewDecision, error) {
	head, storedReason, costShort, costFull, evidenceDetail := permconfirm.NormalizeDecisionTexts(
		in.Headline, in.Reason, in.EvidenceDetail, in.CostOfWaiting,
		decisionHeadlineMaxRunes, decisionReasonMaxRunes, decisionCostOfWaitingMaxRunes, decisionCostFullMaxRunes,
		cleanDecisionText, oneLine, clip, clipWordSafe, splitDecisionText, appendDecisionDetail,
	)
	d := reviewDecision{
		WhyOwner:          strings.TrimSpace(in.WhyOwner),
		Headline:          head,
		Reason:            storedReason,
		Recommend:         clipWordSafe(oneLine(in.Recommend), 120),
		CostOfWaiting:     costShort,
		CostOfWaitingFull: costFull,
	}
	opts, leadsFull, followUps, err := permconfirm.NormalizeDecisionOptions(
		in.Options, in.OptionFollowUps, modelLed, decisionOptionLeadsToMaxRunes, decisionOptionFullMaxRunes,
		validateCompositeBotMessage, oneLine, clipWordSafe, splitDecisionText,
	)
	if err != nil {
		return reviewDecision{}, err
	}
	d.Options, d.OptionLeadsFull, d.OptionFollowUps = opts, leadsFull, followUps
	if in.VisualEvidence != nil {
		validVisual, err := validateVisualEvidence(in.VisualEvidence)
		if err != nil {
			return reviewDecision{}, fmt.Errorf("needs_user is refused: %w", err)
		}
		d.VisualEvidence = validVisual
	}
	d.EvidenceDetail = evidenceDetail
	moveToFront, rec, cost, err := permconfirm.ValidateDecisionSpec(d.Options, d.WhyOwner, d.Headline, d.Recommend, d.CostOfWaiting, in.BriefMissing, modelLed, whyOwners, decisionElse)
	if err != nil {
		return reviewDecision{}, err
	}
	d.Recommend, d.CostOfWaiting = rec, cost
	if moveToFront > 0 {
		n := len(d.Options)
		d.Options = slices.Insert(slices.Delete(slices.Clone(d.Options), moveToFront, moveToFront+1), 0, d.Options[moveToFront])
		if len(d.OptionLeadsFull) == n {
			d.OptionLeadsFull = slices.Insert(slices.Delete(slices.Clone(d.OptionLeadsFull), moveToFront, moveToFront+1), 0, d.OptionLeadsFull[moveToFront])
		}
		if len(d.OptionFollowUps) == n {
			d.OptionFollowUps = slices.Insert(slices.Delete(slices.Clone(d.OptionFollowUps), moveToFront, moveToFront+1), 0, d.OptionFollowUps[moveToFront])
		}
	}
	return d, nil
}

// askFrom is where a decision's task came from, as the hub knows it: the conversation that opened it (Main: the main
// conversation; Title its name: a direction leader's direction name, else the conversation's own title, "" when it
// has none), when, and the owner's message that led to it (the one its brief
// froze, else the first one they typed to the task). ByAssistant: the
// to-do records no message of the owner's, so it is told as started by the assistant, not guessed.
type askFrom = assistantwire.TodoDecisionOrigin

// decisionBackground is what the hub adds to task t's decision: where it came from, and where it stands (its latest
// agent's closeout when it wrote one, else its work line; "" when neither is known).
func (s *Service) decisionBackground(ctx context.Context, t Todo) (*askFrom, string) {
	from := &askFrom{Conversation: wireids.ConversationID(t.Origin), At: t.CreatedAt, ByAssistant: true}
	here := s.settings(ctx)
	leader := "" // a direction leader is known by its direction's name (the owner's, else its project's), not its chat's title
	if d := s.directionOf(t.Origin); d != nil {
		pn, ok := map[string]string(nil), false
		if d.Name == "" && d.Project != "" {
			pn, ok = s.projectNames(ctx, d.Project)
		}
		leader = strings.TrimSpace(nameOf(d, "", pn, ok))
	}
	if t.Origin != "" && t.Origin == here.Main {
		from.Main = true
	} else if leader != "" {
		from.Title = clip(oneLine(leader), 60)
	} else if t.Origin != "" {
		if c, ok := s.session(ctx, s.directionMachine(ctx, here, t.Origin), t.Origin); ok {
			if name := conversationName(c, ""); name != "" && strings.TrimSpace(c.Title) == name {
				from.Title = clip(oneLine(name), 60)
			}
		}
	}
	// The task's brief (task_brief.go) froze the owner's message that led to the work when it was handed out: that is
	// where it came from. A brief without one says who started it instead; only one that does not know (a brief
	// reconstructed for an older task) leaves it to the chat's own record below.
	if brief, ok := s.briefOfTodo(t.ID); ok {
		switch {
		case brief.Request != nil && strings.TrimSpace(brief.Request.Text) != "":
			from.Message, from.At, from.ByAssistant = clipWordSafe(oneLine(brief.Request.Text), 200), brief.Request.At, false
			return from, s.decisionStands(t)
		case brief.StartedBy != briefByUnknown && brief.StartedBy != briefByOwner && brief.StartedBy != "":
			from.StartedBy = brief.StartedBy
			return from, s.decisionStands(t)
		}
	}
	// The first thing the owner typed to this task: a routed item that is neither Persona's (from) nor an answer the hub
	// worded for them (relay). Items from before relays were marked cannot be told apart once the task was first
	// reviewed (a decision's answer is routed the same way), so only what came before its first review counts.
	var firstReview time.Time
	if v := t.Supervision; v != nil && len(v.Reviews) > 0 {
		firstReview = v.Reviews[0].At
	}
	if items, err := s.feedItems(ctx, t.Origin, t.CreatedAt.Add(-time.Minute)); err == nil && t.Origin != "" {
		for _, it := range items {
			var body struct {
				Text  string `json:"text"`
				From  string `json:"from"`
				Relay string `json:"relay"`
			}
			if it.Kind != feedRouted || it.Ref != t.ID || json.Unmarshal(it.Body, &body) != nil || body.From != "" || body.Relay != "" ||
				!firstReview.IsZero() && !it.At.Before(firstReview) {
				continue
			}
			if text := clipWordSafe(oneLine(body.Text), 200); text != "" {
				from.Message, from.ByAssistant = text, false
				break
			}
		}
	}
	return from, s.decisionStands(t)
}

// decisionStands is where task t stands: its latest agent's closeout when it wrote one, else its work line.
func (s *Service) decisionStands(t Todo) string {
	stands := ""
	if ag := lastAgent(t); ag.SessionID != "" {
		if e, ok := s.workEntry([2]string{ag.MachineID, ag.SessionID}); ok {
			stands = e.Work.Line
			if c := e.Work.Closeout; c != nil {
				stands = cmp.Or(strings.Join(c.Did, " "), c.Missing, c.Waiting, c.Verified, stands)
			}
		}
	}
	return clip(oneLine(stands), 200)
}

// outsideKind is the authenticated kind of an outside decision's caller as its card and its to-do say it: a script, an
// extension, else an app.
func outsideKind(a *acceptAsk) assistantwire.TodoDecisionOutsideKind {
	if k := assistantwire.TodoDecisionOutsideKind(a.OutsideKind); k.Valid() {
		return k
	}
	return assistantwire.TodoDecisionOutsideKindApp
}

// decisionOriginShort returns a concise source title + date reference without quoting brief.Request.Text.
// Full request context and stands live in backgroundText (inside the card's collapsible panel).
func decisionOriginShort(l i18n.Lang, loc *time.Location, a *acceptAsk) string {
	return permconfirm.DecisionOriginShort(l, loc, a.OutsideID, string(outsideKind(a)), a.OutsideSource, a.From, clipWordSafe)
}

// backgroundText is a decision's one line of background: where its task came from, when, and where it stands. "" for
// an ask that has none (not a decision, or one from before #3804).
func backgroundText(l i18n.Lang, loc *time.Location, a *acceptAsk) string {
	return permconfirm.DecisionBackgroundText(l, loc, a.OutsideID, string(outsideKind(a)), a.OutsideSource, a.OutsideBackground, a.Stands, a.From, briefByLeader, briefByRoutine, briefByHub)
}

// decisionLines are what a decision adds to its push and its card below the verdict and the recommendation: the
// background, each option with what it leads to, what waiting costs, and that it is never taken by default.
func decisionLines(l i18n.Lang, loc *time.Location, a *acceptAsk) []string {
	if !decideAsk(a) {
		return nil
	}
	var visual string
	if a.VisualEvidence.HasAny() {
		visual = formatVisualEvidencePlain(l, a.VisualEvidence)
	}
	nd := (neverDefault(a.WhyOwner) || optionFollowUpMessage(a, 0) != nil || a.OutsideID != "" && !a.DefaultAllowed) && a.Deadline.IsZero()
	return permconfirm.DecisionLines(l, backgroundText(l, loc, a), a.Options, a.CostOfWaiting, nd, func(i int) string {
		if fu := optionFollowUpMessage(a, i); fu != nil {
			return formatCompositeFollowUpPlainLine(l, fu)
		}
		return ""
	}, visual)
}

// ---- answering ----

// decisionTextDelivery distinguishes Agent delivery from a record awaiting supervisor follow-up.
type decisionTextDelivery string

const (
	decisionTextAgent    decisionTextDelivery = "agent"
	decisionTextRecorded decisionTextDelivery = "recorded_for_supervisor"
)

type ownerFindingDropContextKey struct{}

func withOwnerFindingDrop(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerFindingDropContextKey{}, true)
}

func ownerFindingDropRequested(ctx context.Context) bool {
	allowed, _ := ctx.Value(ownerFindingDropContextKey{}).(bool)
	return allowed
}

var errFindingDropOwnerRequired = i18n.ErrEnglish("assistant-reports.finding_drop_owner_required")

// settleFindingDrop answers a current finding card under its action lock. Verify the entry point before touching
// the dismissal, the ledger or the card. Keep and other answers are also reserved for a verified owner.
func (s *Service) settleFindingDrop(ctx context.Context, t Todo, a *acceptAsk, choice, leadsTo string) (acceptResult, error) {
	if !ownerFindingDropRequested(ctx) {
		return acceptResult{}, errFindingDropOwnerRequired
	}
	completeDismissal, err := s.prepareDismissalForAnswer(ctx, t)
	if err != nil {
		return acceptResult{}, err
	}
	id := t.ID
	st := s.todoDB()
	if st == nil {
		return acceptResult{}, errNoDecisionStore
	}
	at := decisionNow()
	row := db.TodoDecisionRow{
		ID: "dec_" + randomHex(8), TodoID: id,
		Question: decisionText(cmp.Or(a.Reason, i18n.T(s.botLang(ctx), "assistant-reports.verdict_decide"))),
		Choice:   decisionText(choice), Reason: clip(oneLine(leadsTo), 600),
		Source: db.DecisionManual, CreatedAt: at,
	}
	if row.Choice == "Drop" {
		row.SourceMessage = findingOwnerDecisionPrefix + row.ID
		row.Reason = cmp.Or(row.Reason, "The owner chose Drop for this investigation finding.")
	}
	ok, err := s.insertDecision(ctx, st, row)
	if err != nil {
		return acceptResult{}, err
	}
	if !ok {
		return acceptResult{}, errors.New("the finding-drop decision was already recorded")
	}
	s.ownerDecided(id, row.ID, a.WhyOwner)
	s.decisionsChanged(ctx, id, at)
	if err := s.userDecided(ctx, id, a.AskedAt); err != nil {
		return acceptResult{}, err
	}
	s.deadlineAnswered(ctx, id, a.AskedAt)
	s.endAskWithTextDelivery(ctx, id, a.AskedAt, "", row.Choice, decisionTextRecorded)
	completeDismissal()
	finding, _ := findingDropID(a.Reason)
	l := s.botLang(ctx)
	s.signal(superviseSignal{
		Todo: id, Kind: sigIdle, Key: "finding-drop|" + a.AskedAt.UTC().Format(time.RFC3339Nano), Handoff: true,
		Detail: i18n.T(l, "assistant-reports.finding_drop_to_supervisor", i18n.Args{
			"finding": finding, "decision": row.ID, "option": clip(oneLine(choice), 120),
		}),
	})
	return acceptResult{taken: true, supervisorHandled: true}, nil
}

// errDecisionOption: the option named is none of the decision's.
var errDecisionOption = errors.New("option is not one of the decision's options")

// askRound is task id's decision still waiting when asked is its round ("" from a card of its own: the round now); nil
// when it is over or another round asks. errAcceptStore when the asks cannot be read.
func (s *Service) askRound(ctx context.Context, id, asked string) (*acceptAsk, error) {
	a, err := s.acceptAskLocked(id)
	if err != nil || a == nil {
		return nil, err
	}
	cp, ok := s.askCopy(id)
	if !ok || !decideAsk(&cp) || !cp.AcceptedAt.IsZero() {
		return nil, nil
	}
	if asked != "" {
		if at, err := time.Parse(timeKeyLayout, asked); err != nil || !cp.AskedAt.Equal(at) {
			return nil, nil
		}
	}
	t, ok := s.todoNow(id)
	if !ok || acceptAskEnded(&cp, t) || acceptAskStale(&cp, t) || !cp.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision) {
		return nil, nil
	}
	if err := s.checkDecisionID(ctx, id, cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

// checkDecisionID uses the durable FSM guard before a reply is sent. Outside requests have their own receipt ledger.
func (s *Service) checkDecisionID(ctx context.Context, id string, ask acceptAsk) error {
	store, ok := s.store().(interface {
		CheckTodoAsk(context.Context, string, string) error
	})
	if !ok || ask.OutsideID != "" {
		return nil
	}
	err := store.CheckTodoAsk(ctx, id, projection.DecisionAskID(ask.AskedAt))
	if errors.Is(err, db.ErrTodoStateConflict) {
		return errAskStale
	}
	return err
}

// chooseOption: the owner chose option label of task id's decision (asked: its round). The recommended one is taken as
// "OK" takes it; another is their own choice, kept in the to-do's decisions and sent to the task's Agent, which ends
// the decision. With no Agent that can receive it, the choice is still recorded and handed to the supervisor. A zero
// result means the round is over. errDecisionOption: no such option; another delivery error leaves the round retryable.
// A recurring check's decision (Check) goes to the supervisor, not the Agent, whichever option it is (checkDecided).
func (s *Service) chooseOption(ctx context.Context, id, asked, label string) (acceptResult, error) {
	s.reviewDismissals.actions.acquire(id)
	defer s.reviewDismissals.actions.release(id)
	return s.chooseOptionLocked(ctx, id, asked, label)
}

type ownerDecisionCardKey struct{}

func ownerDecisionProvenance(ctx context.Context, todo Todo, ask acceptAsk, option DecisionOption, row db.TodoDecisionRow) db.TodoDecisionRow {
	if ctx.Value(ownerDecisionCardKey{}) != true || ask.ByDefault {
		return row
	}
	agent := lastAgent(todo)
	row.Source = db.DecisionCard
	row.SourceMachine = agent.MachineID
	row.SourceSession = agent.SessionID
	row.SourceMessage = projection.DecisionAskID(ask.AskedAt)
	row.GrantsExecute = option.GrantsExecute && decideAsk(&ask) && ask.Check == "" && ask.OutsideID == "" &&
		ask.MachineID == agent.MachineID && ask.SessionID == agent.SessionID
	permconfirm.ApplyDecisionProvenance(ctx, &row)
	return row
}

// chooseOptionLocked is chooseOption for a caller that already holds the card's action lock (settleSupervisorChoice,
// which must keep it from its look at the waiting choice until the choice is recorded).
func (s *Service) chooseOptionLocked(ctx context.Context, id, asked, label string) (acceptResult, error) {
	a, err := s.askRound(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, err
	}
	label = strings.TrimSpace(label)
	i := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == label })
	asked = a.AskedAt.Format(timeKeyLayout)
	t, _ := s.todoNow(id)
	if ctx, err = s.checkExecutionMode(ctx, t, a, i); err != nil {
		return acceptResult{}, err
	}
	if a.OutsideID != "" {
		if i < 0 {
			return acceptResult{}, errDecisionOption
		}
		return s.answerOutside(ctx, id, asked, outsideAnswer{Option: label}, false)
	}
	if i >= 0 && terminalResumeLabel(label, t.Agents) {
		return acceptResult{}, i18n.Err("assistant-reports.manual_terminal_resume")
	}
	if _, findingDrop := findingDropID(a.Reason); findingDrop {
		if i < 0 {
			return acceptResult{}, errDecisionOption
		}
		return s.settleFindingDrop(ctx, t, a, label, fullOptionLeadsTo(a, i))
	}
	switch {
	case label == a.Recommend && label != "":
		return s.acceptTryAsDismissalLocked(ctx, id, "", a.AskedAt, false)
	case i < 0:
		return acceptResult{}, errDecisionOption
	}
	completeDismissal, err := s.prepareDismissalForAnswer(ctx, t)
	if err != nil {
		return acceptResult{}, err
	}
	l := s.botLang(ctx)
	s.deadlineAnswered(ctx, id, a.AskedAt) // their own answer: no default at its deadline, even if the send fails
	msg := decisionformat.RelayChosen(l, cmp.Or(a.Headline, a.Reason), label, a.WhyOwner, a.Options, a.OptionLeadsFull)
	if a.Check == "" && !supervisorDecisionSettlement(ctx) {
		at := decisionNow()
		row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: id,
			Question: cmp.Or(a.Reason, i18n.T(l, "assistant-reports.verdict_decide")), Choice: decisionText(label),
			Source: db.DecisionManual, SourceMachine: relayedDecisionRef(ctx).MachineID, SourceSession: relayedDecisionRef(ctx).SessionID,
			Reason: ownerChatDecisionProof(ctx).Reason, SourceMessage: ownerChatDecisionProof(ctx).SourceMessage, CreatedAt: at}
		result, decisionID, err := s.takeRecordedDecisionAnswer(ctx, id, t, a, row, msg, label)
		if err != nil {
			return acceptResult{}, err
		}
		s.issueCompositeOneShot(ctx, t, a, i, decisionID)
		completeDismissal()
		return result, nil
	}
	var sendErr error
	if a.Check == "" { // a recurring check's decision goes to the supervisor instead (checkDecided)
		if err := s.requireUnrecordedDecision(ctx, id, a.AskedAt); err != nil {
			return acceptResult{}, err
		}
		sendCtx := withTaskDecisionSend(ctx, a.AskedAt)
		if _, err := s.relayToTask(sendCtx, t.Origin, id, msg, label, func(cur Todo) bool {
			return cur.DoneAt == nil && !acceptAskStale(a, cur)
		}); err != nil {
			s.logf("task %s: decision to agent: %v", id, err)
			if !decisionWaitsForSupervisor(err) {
				return acceptResult{}, err
			}
			sendErr = err
		}
	}
	decisionID := projection.DecisionAskID(a.AskedAt)
	if st := s.todoDB(); st != nil {
		at, dec := decisionNow(), "dec_"+randomHex(8)
		row := db.TodoDecisionRow{ID: dec, TodoID: id,
			Question: cmp.Or(a.Reason, i18n.T(l, "assistant-reports.verdict_decide")), Choice: decisionText(label),
			Source: db.DecisionManual, SourceMachine: relayedDecisionRef(ctx).MachineID, SourceSession: relayedDecisionRef(ctx).SessionID,
			Reason: ownerChatDecisionProof(ctx).Reason, SourceMessage: ownerChatDecisionProof(ctx).SourceMessage, CreatedAt: at}
		if ok, err := s.insertDecision(ctx, st, ownerDecisionProvenance(ctx, t, *a, a.Options[i], row)); err != nil {
			s.logf("task %s: decision: %v", id, err)
		} else if ok {
			decisionID = dec
			s.ownerDecided(id, dec, a.WhyOwner)
			s.decisionsChanged(ctx, id, at)
		}
	}
	result := acceptSucceeded()
	switch {
	case a.Check != "":
		err = s.checkDecided(ctx, t, a, label, false)
	case sendErr != nil:
		result, err = s.decisionNotDelivered(ctx, id, a.AskedAt, label, sendErr)
	default:
		if err := s.userDecided(ctx, id, a.AskedAt); err != nil {
			return acceptResult{}, wordsSent{err}
		}
	}
	if err != nil {
		return acceptResult{}, err
	}
	s.issueCompositeOneShot(ctx, t, a, i, decisionID)
	s.endAsk(ctx, id, a.AskedAt, "", label)
	completeDismissal()
	return result, nil
}

// routeDecisionAnswer is an explicitly addressed chat answer, not an inference from arbitrary conversation text.
// The original round fences stale tabs. A recurring check's answer is recorded for the supervisor and returns no routed item.
func (s *Service) routeDecisionAnswer(ctx context.Context, conversation, id, asked, text string) (FeedItem, assistantwire.TodoAskAnswered, error) {
	var out assistantwire.TodoAskAnswered // what came of the answer: delivered and its delivery_ref (#25289)
	s.reviewDismissals.actions.acquire(id)
	defer s.reviewDismissals.actions.release(id)
	st := s.todoDB()
	if st == nil {
		return FeedItem{}, out, errAcceptStore
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return FeedItem{}, out, err
	}
	t, ok := s.todoNow(id)
	if !ok || t.Origin != conversation {
		return FeedItem{}, out, i18n.Err("assistant-tasks.route_no_task")
	}
	var item FeedItem
	var result acceptResult
	b, err := s.blockedDecisionAnswer(ctx, id, asked)
	switch {
	case err != nil:
		return FeedItem{}, out, err
	case b != nil: // a blocked round takes only its recorded answer, sent again (#25534)
		result, _, err = s.replayDecisionAnswer(ctx, id, asked, decisionText(text))
		if a, _ := s.storedDecisionAnswer(ctx, id, asked); err == nil && a != nil && a.Answer.FeedItemID != "" {
			if it, _ := s.feedItem(ctx, a.Answer.FeedItemID); it != nil {
				item = *it
			}
		}
	default:
		item, result, err = s.answerDecisionTextLocked(withOwnerDecisionAnswer(ctx), st, t, asked, text, false)
	}
	if err == nil {
		err = result.answered(&out, ownAsk{todo: id, round: asked})
	}
	if errors.Is(err, errAskStale) {
		err = i18n.Err("assistant-feishu_cards.already_handled")
	}
	return item, out, err
}

// answerDecisionText is the owner's own words answering task id's decision (asked: its round) from the asks route
// (todo_asks_routes.go), which names no conversation. A recurring check's answer goes to the supervisor. Other words
// go where the hub's relays to the task go. If no Agent can receive them, the answer is recorded and handed to the
// supervisor (result.undelivered). A zero result means the round is over.
func (s *Service) answerDecisionText(ctx context.Context, id, asked, text string) (acceptResult, error) {
	s.reviewDismissals.actions.acquire(id)
	defer s.reviewDismissals.actions.release(id)
	return s.answerDecisionTextFromAppLocked(ctx, id, asked, text)
}

func (s *Service) answerDecisionTextFromAppLocked(ctx context.Context, id, asked, text string) (acceptResult, error) {
	if a, err := s.askRound(ctx, id, asked); err != nil {
		return acceptResult{}, err
	} else if a != nil && a.OutsideID != "" {
		return s.answerOutside(ctx, id, asked, outsideAnswer{Text: decisionText(text)}, false)
	}
	st := s.todoDB()
	if st == nil {
		return acceptResult{}, errAcceptStore
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return acceptResult{}, err
	}
	t, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, nil
	}
	_, result, err := s.answerDecisionTextLocked(withOwnerDecisionAnswer(ctx), st, t, asked, text, true)
	return result, err
}

// unquoteOption removes one pair of quotation marks around a whole answer. Internal punctuation, including
// an identifier's separators or the quotes around a terminal button's name, belongs to the option.
var unquoteOption = taskapp.UnquoteOption

func (a *acceptAsk) manualTerminalAnswer(text string, agents []TodoAgent) bool {
	if !decideAsk(a) || a.OutsideID != "" {
		return false
	}
	answer := taskapp.OptionAnswerText(text)
	matches := func(label string) bool {
		return strings.EqualFold(answer, taskapp.OptionAnswerText(label)) && terminalResumeLabel(label, agents)
	}
	return matches(a.Recommend) || slices.ContainsFunc(a.Options, func(o DecisionOption) bool { return matches(o.Label) })
}

// answerDecisionTextLocked records the owner's text and ends the round under t's action lock. For a recurring check
// it signals the supervisor. For an ordinary decision it relays to the Agent, using the routed item as the record's
// source. If undeliverable is true, words no Agent can take are recorded for the supervisor. A zero result means
// the round is over.
func (s *Service) answerDecisionTextLocked(ctx context.Context, st todoStore, t Todo, asked, text string, undeliverable bool) (FeedItem, acceptResult, error) {
	id := t.ID
	a, err := s.askRound(ctx, id, asked)
	if err != nil || a == nil {
		return FeedItem{}, acceptResult{}, err
	}
	if a.OutsideID != "" {
		result, err := s.answerOutside(ctx, id, asked, outsideAnswer{Text: decisionText(text)}, false)
		return FeedItem{}, result, err
	}
	if a.manualTerminalAnswer(text, t.Agents) {
		return FeedItem{}, acceptResult{}, i18n.Err("assistant-reports.manual_terminal_resume")
	}
	if _, findingDrop := findingDropID(a.Reason); findingDrop {
		choice := decisionText(text)
		leadsTo := ""
		if option := slices.IndexFunc(a.Options, func(option DecisionOption) bool { return option.Label == choice }); option >= 0 {
			leadsTo = fullOptionLeadsTo(a, option)
		}
		result, err := s.settleFindingDrop(ctx, t, a, choice, leadsTo)
		return FeedItem{}, result, err
	}
	completeDismissal, err := s.prepareDismissalForAnswer(ctx, t)
	if err != nil {
		return FeedItem{}, acceptResult{}, err
	}
	s.deadlineAnswered(ctx, id, a.AskedAt)
	var item FeedItem
	var sendErr error
	at := decisionNow()
	ref, proof := relayedDecisionRef(ctx), ownerChatDecisionProof(ctx) // task_decided's words name their source (#33302)
	row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: id,
		Question: cmp.Or(a.Reason, i18n.T(s.botLang(ctx), "assistant-reports.verdict_decide")), Choice: decisionText(text),
		Reason: proof.Reason, Source: db.DecisionManual, SourceMachine: ref.MachineID, SourceSession: ref.SessionID,
		SourceMessage: cmp.Or(proof.SourceMessage, item.ID), CreatedAt: at}
	if a.Check == "" {
		result, _, err := s.takeRecordedDecisionAnswer(ctx, id, t, a, row, text, "")
		if err != nil {
			return FeedItem{}, acceptResult{}, err
		}
		completeDismissal()
		if answered, _ := s.storedDecisionAnswer(ctx, id, a.AskedAt.Format(timeKeyLayout)); answered != nil && answered.Answer != nil {
			item.ID = answered.Answer.FeedItemID
		}
		return item, result, nil
	}
	if _, err := s.insertDecision(ctx, st, row); err != nil {
		if a.Check == "" && sendErr == nil { // The Agent already has the words.
			err = wordsSent{err}
		}
		return FeedItem{}, acceptResult{}, err
	}
	completeDismissal()
	s.decisionsChanged(ctx, id, at)
	result := acceptSucceeded()
	delivery := decisionTextAgent
	switch {
	case a.Check != "":
		delivery = decisionTextRecorded
		if err := s.checkDecided(ctx, t, a, row.Choice, false); err != nil {
			return FeedItem{}, acceptResult{}, err
		}
	case sendErr != nil:
		delivery = decisionTextRecorded
		result, err = s.decisionNotDelivered(ctx, id, a.AskedAt, text, sendErr)
		if err != nil {
			return FeedItem{}, acceptResult{}, err
		}
	default:
		if err := s.userDecided(ctx, id, a.AskedAt); err != nil {
			return FeedItem{}, acceptResult{}, wordsSent{err}
		}
	}
	s.endAskWithTextDelivery(ctx, id, a.AskedAt, "", row.Choice, delivery)
	return item, result, nil
}

// endAsk marks task id's decision asked at as answered (response: the fixed answer it got, or chosen: the option
// taken that was not the recommended one), and redraws its cards.
func (s *Service) endAsk(ctx context.Context, id string, asked time.Time, response, chosen string) {
	s.endAskWithTextDelivery(ctx, id, asked, response, chosen, "")
}

// endAskWithTextDelivery persists the observed free-text outcome with the answer before redrawing any cards.
func (s *Service) endAskWithTextDelivery(ctx context.Context, id string, asked time.Time, response, chosen string, delivery decisionTextDelivery) {
	b := &s.accept
	b.mu.Lock()
	a := b.asks[id]
	if a == nil || !a.AskedAt.Equal(asked) {
		b.mu.Unlock()
		return
	}
	a.AcceptedAt, a.Response, a.Chosen, a.TextDelivery = time.Now().UTC(), response, chosen, delivery
	// Only option/fixed-answer callers use endAsk; explicit text always supplies its delivery outcome.
	a.OptionTaken = delivery == "" && response == "" && chosen != ""
	s.saveAcceptLocked(ctx)
	cp := *a
	b.mu.Unlock()
	s.askChanged(ctx)
	s.todoPushOver(id) // answered: its next push may ring
	s.updateAskCards(ctx, id, cp)
}

// ownerCannotAnswer: the owner answered task id's decision (asked: its round) with one of ownerResponses instead of an
// option. Nothing is taken, whatever the decision recommends. The task's supervisor hears it once as a signal carrying
// the answer and the decision, and it is counted (a work event, summed per supervisor in the work statistics):
//
//   - decide_yourself: the supervisor decides and records its assumption. A decision that cannot be undone, or that
//     others will see, still waits for the owner (the task stays needs_user): the supervisor restates it as a yes/no.
//   - not_what_i_asked: the task's agent gets no automatic follow-up (followUpsHeld) until the supervisor reviews the
//     task again or sends its agent on.
//   - explain_first: the decision stays as it is, no longer taken by default; the supervisor re-issues it with the
//     background.
//
// False: the round is over, or response is none of them.
func (s *Service) ownerCannotAnswer(ctx context.Context, id, asked, response string) (bool, error) {
	s.reviewDismissals.actions.acquire(id)
	defer s.reviewDismissals.actions.release(id)
	if !slices.Contains(ownerResponses, response) {
		return false, nil
	}
	a, err := s.askRound(ctx, id, asked)
	if err != nil || a == nil {
		return false, err
	}
	if a.OutsideID != "" {
		result, err := s.answerOutside(ctx, id, asked, outsideAnswer{Response: response}, false)
		return result.taken, err
	}
	if _, findingDrop := findingDropID(a.Reason); findingDrop && !ownerFindingDropRequested(ctx) {
		return false, errFindingDropOwnerRequired
	}
	t, _ := s.todoNow(id)
	completeDismissal, err := s.prepareDismissalForAnswer(ctx, t)
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	stays := response == respondExplainFirst || response == respondDecideYourself && neverDefault(a.WhyOwner)
	v, _, err := s.updateSupervisionGuarded(ctx, id, nil, func(v *Supervision) bool {
		if n := len(v.Reviews); n > 0 && v.Reviews[n-1].Verdict == reviewNeedsUser {
			r := &v.Reviews[n-1]
			r.OwnerResponse, r.OwnerResponseAt = response, now
			r.RestateAt = now // told with this signal: not also as undecidable
			if r.ParkDelay != nil && r.ParkDelay.ConsumedAt == nil && response != respondExplainFirst {
				// explain_first keeps this round open for a later option; the other fixed answers end it.
				r.ParkDelay.Choice = response
				r.ParkDelay.ConsumedAt = &now
				r.ParkDelay.DidPark = false // a fixed answer is not explicit consent to postpone
			}
		}
		if !stays && v.State == reviewNeedsUser {
			v.State = ""
			if v.Round > 0 {
				v.State = reviewRework
			}
		}
		return true
	}, db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(a.AskedAt)})
	if errors.Is(err, db.ErrTodoStateConflict) {
		return false, errAskStale
	}
	if err != nil {
		return false, fmt.Errorf("%w: %w", errAcceptStore, err)
	}
	completeDismissal()
	if response == respondExplainFirst {
		s.deadlineAnswered(ctx, id, a.AskedAt) // they asked for more first: its default is not taken meanwhile
		b := &s.accept
		b.mu.Lock()
		if cur := b.asks[id]; cur != nil && cur.AskedAt.Equal(a.AskedAt) {
			cur.Response = response
			s.saveAcceptLocked(ctx)
		}
		b.mu.Unlock()
		s.askChanged(ctx)
	} else {
		s.endAsk(ctx, id, a.AskedAt, response, "")
	}
	ag := lastAgent(t)
	s.workEvent(ag.MachineID, ag.SessionID, workOwnerCannot, map[string]any{"todo": id, "response": response,
		"supervisor": v.Supervisor, "why_owner": a.WhyOwner})
	s.logf("task %s: the owner answered its decision %q: told its supervisor", id, response)
	s.signal(superviseSignal{Todo: id, Kind: sigOwnerCannot, Key: response + "@" + a.AskedAt.UTC().Format(time.RFC3339Nano),
		Detail: response, Decision: s.signalDecision(ctx, a)})
	return true, nil
}

// signalDecision is ask a as a signal carries it.
func (s *Service) signalDecision(ctx context.Context, a *acceptAsk) *prompts.SuperviseDecision {
	d := &prompts.SuperviseDecision{WhyOwner: a.WhyOwner, Question: decisionFullQuestion(a), Recommend: a.Recommend, Cost: fullCostOfWaiting(a),
		NeverDefault: neverDefault(a.WhyOwner), Background: backgroundText(s.botLang(ctx), s.location(ctx), a)}
	for i, o := range a.Options {
		d.Options = append(d.Options, prompts.SuperviseOption{Label: o.Label, LeadsTo: fullOptionLeadsTo(a, i)})
	}
	return d
}

// followUpsHeld: the owner said the open task this session works for is not what they asked (not_what_i_asked), and
// its supervisor has not looked at it since: the hub sends its agent nothing on its own (workGuard).
func (s *Service) followUpsHeld(machine, session string) bool {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t := s.todos.todos[s.todos.activeBySession[[2]string{machine, session}]]
	return t != nil && ownerHeld(t.Supervision)
}

// releaseHold ends the hold "This isn't what I asked for" put on task id's agent, when its supervisor sent the agent
// on without reviewing the task again.
func (s *Service) releaseHold(ctx context.Context, id string) {
	if _, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		n := len(v.Reviews)
		if n == 0 || v.Reviews[n-1].OwnerResponse != respondNotAsked || v.Reviews[n-1].HoldReleased {
			return false
		}
		v.Reviews[n-1].HoldReleased = true
		return true
	}); err != nil {
		s.logf("task %s: supervision: %v", id, err)
	}
}

// ownerHeld: ledger v's latest review was answered not_what_i_asked and nothing released it since.
func ownerHeld(v *Supervision) bool {
	if v == nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return r.OwnerResponse == respondNotAsked && !r.HoldReleased
}

// ownerDecisionReturned says the latest needs_user review is back with its supervisor, so neither its ask nor the bare
// review may still look like a live owner decision. Fixed responses deliberately keep their existing visibility rules.
func ownerDecisionReturned(v *Supervision) bool {
	if v == nil || v.State != reviewNeedsUser || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return r.Verdict == reviewNeedsUser && (!r.RecheckAt.IsZero() || !r.RestateAt.IsZero() && r.OwnerResponse == "")
}

// agedTaskDecision is shared by the read-only digest and the recheck sweep.
// Only the sweep requires a recommendation and excludes park extensions.
func agedTaskDecision(a *acceptAsk, now time.Time) bool {
	return a != nil && a.OutsideID == "" && decideAsk(a) && a.AgentReply == nil && now.Sub(a.AskedAt) >= decisionRecheckAfter
}

// decisionRecheckDue says a complete decision is old enough that it must not be pushed again before its supervisor
// confirms the facts. The sweep persists the hand-back; owner projections also honor an already-persisted marker.
func decisionRecheckDue(a *acceptAsk, now time.Time) bool {
	return agedTaskDecision(a, now) && a.Recommend != "" && a.Check != parkDelayCheck
}

// ---- old and unanswerable decisions ----

// markDecisionRecheck records the owner-facing hand-back on the same review round. A newer review that has not yet
// replaced its ask cannot be marked by an older sweep. The ask write follows; if that write fails, the projection fails
// closed (hidden) and the next sweep retries it before any signal goes out.
func (s *Service) markDecisionRecheck(ctx context.Context, id string, asked, at time.Time) bool {
	eligible := true
	_, _, err := s.updateSupervisionGuarded(ctx, id, nil, func(v *Supervision) bool {
		n := len(v.Reviews)
		if v.State != reviewNeedsUser || n == 0 {
			eligible = false
			return false
		}
		r := &v.Reviews[n-1]
		a, ok := s.askCopy(id)
		if r.Verdict != reviewNeedsUser || !ok || !a.AskedAt.Equal(asked) || r.At.After(asked) {
			eligible = false
			return false
		}
		if r.RecheckAt.IsZero() {
			r.RecheckAt = at
			return true
		}
		return false
	}, db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(asked)})
	if err != nil {
		s.logf("task %s: decision: recheck review: %v", id, err)
		return false
	}
	return eligible
}

// sweepDecisionAges returns decisions older than decisionRecheckAfter to their supervisor once. Until a fresh review
// re-issues one, its old facts leave every owner queue and cannot be answered, defaulted or pushed again. A persisted
// recheck from an older release gets the matching review marker without another signal.
func (s *Service) sweepDecisionAges(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, w := range s.acceptanceRounds(ctx, true) {
		a := w.ask
		if !decideAsk(&a) || a.AgentReply != nil {
			continue
		}
		if !a.RecheckAt.IsZero() {
			s.markDecisionRecheck(ctx, w.todo, a.AskedAt, a.RecheckAt)
			continue
		}
		if !decisionRecheckDue(&a, now) {
			continue
		}
		if t, ok := s.todoNow(w.todo); ok && s.reporterStopped(ctx, t.Origin) {
			continue // signal would drop it under /stop (#3308): the owner keeps the decision until they speak
		}
		if !s.markDecisionRecheck(ctx, w.todo, a.AskedAt, now.UTC()) {
			continue
		}
		b := &s.accept
		b.mu.Lock()
		cur := b.asks[w.todo]
		if cur == nil || !cur.AskedAt.Equal(a.AskedAt) || !cur.AcceptedAt.IsZero() || cur.AgentReply != nil || !cur.RecheckAt.IsZero() {
			b.mu.Unlock()
			continue
		}
		prev := *cur
		cur.RecheckAt = now.UTC()
		if err := s.saveAcceptErrLocked(ctx); err != nil {
			*cur = prev
			b.mu.Unlock()
			s.logf("task %s: decision: save: %v", w.todo, err)
			continue
		}
		b.mu.Unlock()
		s.askChanged(ctx)
		s.todoPushOver(w.todo)
		s.logf("task %s: its decision waited %s: back to its supervisor to confirm it", w.todo, schedule.HumanDuration(now.Sub(a.AskedAt)))
		s.signal(superviseSignal{Todo: w.todo, Kind: sigRecheck, Key: "recheck@" + a.AskedAt.UTC().Format(time.RFC3339Nano),
			Minutes: int(now.Sub(a.AskedAt).Minutes()), Decision: s.signalDecision(ctx, &a)})
	}
}

// undecidableSignal: supervised task t waits for the owner (needs_user) with nothing they can answer — no decision of
// its is up, or the one up recommends nothing — and its supervisor was not told yet: the signal that hands it back, once
// (kept on its latest review, so a restart does not tell it again).
func (s *Service) undecidableSignal(ctx context.Context, t Todo, now time.Time) (superviseSignal, bool) {
	v := t.Supervision
	if v == nil || t.DoneAt != nil || v.state(t) != reviewNeedsUser || len(v.Reviews) == 0 {
		return superviseSignal{}, false
	}
	r := v.Reviews[len(v.Reviews)-1]
	legacy := v.legacyOwnerPriorityReview() != nil
	if !r.RestateAt.IsZero() || !legacy && now.Sub(r.At) < decisionSettle {
		return superviseSignal{}, false
	}
	a, ok := s.askCopy(t.ID)
	if !legacy && ok && decideAsk(&a) && !acceptAskStale(&a, t) {
		if a.AcceptedAt.IsZero() && a.Recommend != "" || !a.AcceptedAt.IsZero() && now.Sub(a.AcceptedAt) < decisionSettle {
			return superviseSignal{}, false // answerable, or its answer is on its way to the agent
		}
	}
	if s.reporterStopped(ctx, t.Origin) {
		return superviseSignal{}, false // signal would drop it under /stop (#3308): keep it untold until the user speaks
	}
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		n := len(v.Reviews)
		if v.State != reviewNeedsUser || n == 0 || !v.Reviews[n-1].At.Equal(r.At) || !v.Reviews[n-1].RestateAt.IsZero() {
			return false
		}
		if current, ok := s.todoNow(t.ID); !ok || current.DoneAt != nil {
			return false
		}
		v.Reviews[n-1].RestateAt = now.UTC()
		return true
	})
	if err != nil {
		s.logf("task %s: undecidable: %v", t.ID, err)
		return superviseSignal{}, false
	}
	if !changed {
		return superviseSignal{}, false
	}
	s.logf("task %s: waits for the owner with nothing they can answer: back to its supervisor to restate it", t.ID)
	return superviseSignal{Todo: t.ID, Kind: sigUndecidable, Key: "undecidable@" + r.At.UTC().Format(time.RFC3339Nano),
		Minutes: int(now.Sub(r.At).Minutes()), Detail: clip(oneLine(cmp.Or(r.Reason, r.Note)), 300)}, true
}

// ---- counting ----

// ownerCannotStats sums the owner_cannot_answer events by the supervisor conversation that asked, then by answer.
func ownerCannotStats(events []db.WorkEvent) map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, e := range events {
		if e.Kind != workOwnerCannot {
			continue
		}
		sup, _ := e.Detail["supervisor"].(string)
		resp, _ := e.Detail["response"].(string)
		if out[sup] == nil {
			out[sup] = map[string]int{}
		}
		out[sup][resp]++
	}
	return out
}

// decisionLine is a decision as a line quotes it: the question and what was chosen.
func decisionLine(d db.TodoDecisionRow) string {
	q, c := clip(oneLine(d.Question), 40), clip(oneLine(d.Choice), 60)
	switch {
	case q == "":
		return c
	case c == "":
		return q
	}
	return q + " → " + c
}
