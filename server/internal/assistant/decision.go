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

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardburst"
	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/briefs"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Decisions the owner can answer (#3804, docs/assistant/todos.md "Decisions the owner can answer"). A supervised task reviewed needs_user reaches the owner only as a decision: it names why only they can decide (why_owner), what is to be decided in one sentence, the option recommended, two to four options with what each leads to, and what waiting costs; anything less is refused and the supervisor decides, sends the work back or closes it. The hub, not the model, adds where the task came from and where it stands. A decision that can be undone takes its recommendation after decisionDefaultAfter unless the review set its own deadline (decision_deadline.go); one that cannot, or that other people will see, is never taken. One older than decisionRecheckAfter goes back to its supervisor once to confirm its facts (recheck), never before the owner was told of it (decision_wait.go), and a needs_user task with nothing the owner can answer goes back once to be restated (undecidable). Besides its options every decision takes three fixed answers that say the owner cannot answer it; each goes to the supervisor as a signal (owner_cannot_answer) and is counted.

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

func terminalResumeInstruction(label string, agents []TodoAgent) (bool, string) {
	return taskapp.TerminalResumeInstruction(label, func(name string) bool {
		return slices.ContainsFunc(agents, func(a TodoAgent) bool { return taskapp.TerminalSessionMatches(a.SessionID, name) })
	})
}
func terminalResumeLabel(label string, agents []TodoAgent) bool {
	manual, _ := terminalResumeInstruction(label, agents)
	return manual
}

// decisionTerminal returns a task-owned target. An archived/released binding is never used to redirect an owner's recovery action to another Agent.
func decisionTerminal(t Todo, label string, asked time.Time) *SessionRef {
	manual, name := terminalResumeInstruction(label, t.Agents)
	if !manual || name == "" {
		return nil
	}
	var match *SessionRef
	for _, a := range t.Agents {
		if !a.Active() || a.LinkedAt.After(asked) || !taskapp.TerminalSessionMatches(a.SessionID, name) {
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
	Depth                                                                                   string
	WhyOwner, Headline, Reason, EvidenceDetail, Recommend, CostOfWaiting, CostOfWaitingFull string
	Options                                                                                 []DecisionOption
	OptionLeadsFull                                                                         []string
	OptionFollowUps                                                                         []*assistantwire.CompositeBotMessage
	VisualEvidence                                                                          *acceptance.VisualEvidence
}

// decisionSpec holds the raw fields of a needs_user decision before validation and splitting.
type decisionSpec struct {
	WhyOwner, Headline, Reason, EvidenceDetail, Recommend, CostOfWaiting string
	BriefMissing                                                         []string
	Options                                                              []DecisionOption
	OptionFollowUps                                                      []*assistantwire.CompositeBotMessage
	VisualEvidence                                                       *acceptance.VisualEvidence
}

func decisionPushLevel(why string) string { return cardburst.DecisionPushLevel(why) }

// grantsByPress: nor is a recommendation that only the owner's press can grant.
func grantsByPress(options []DecisionOption, recommend string) bool {
	return permconfirm.GrantsByPress(options, recommend)
}

// decisionElse is what a refused needs_user is told to do instead.
const decisionElse = "When nothing needs the user, don't use needs_user: decide it yourself and send the agent on (agent_send), " +
	"send the work back (rework), or close it (accepted or cancelled). A task that only waits for something or someone is no " +
	"decision either: park it (parked, with reason, waiting_on, evidence and until), and it comes back to you at that time."

// Shared rune caps for needs_user decision fields across validation (readDecisionSpec) and stored asks (askConclusion). Long rationale, verification metrics, and overflow details go into EvidenceDetail (collapsed on Feishu cards).
const (
	decisionReasonMaxRunes        = 2000
	decisionOptionLeadsToMaxRunes = 80
	decisionOptionFullMaxRunes    = 400
	decisionCostOfWaitingMaxRunes = 80
	decisionCostFullMaxRunes      = 400
	decisionSummaryMaxRunes       = 200
)

// readDecision checks a review's decision: every part there, the recommended option first among two to four. The error names everything missing at once, and what to do when nothing needs the owner.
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
		approvaldurable.ValidateCompositeBotMessage, oneLine, clipWordSafe, splitDecisionText,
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

// decisionBackground is what the hub adds to task t's decision: where it came from, and where it stands (its latest agent's closeout when it wrote one, else its work line; "" when neither is known).
func (s *Service) decisionBackground(ctx context.Context, t Todo) (*assistantwire.TodoDecisionOrigin, string) {
	from := &assistantwire.TodoDecisionOrigin{Conversation: wireids.ConversationID(t.Origin), At: t.CreatedAt, ByAssistant: true}
	here := s.settings(ctx)
	leader := "" // a direction leader is known by its direction's name (the owner's, else its project's), not its chat's title
	if d := s.directions().Of(t.Origin); d != nil {
		pn, ok := map[string]string(nil), false
		if d.Name == "" && d.Project != "" {
			pn, ok = s.projectNames(ctx, d.Project)
		}
		leader = strings.TrimSpace(d.ShownName("", pn, ok))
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
	if brief, ok := s.tbriefs.OfTodo(s, t.ID); ok {
		switch {
		case brief.Request != nil && strings.TrimSpace(brief.Request.Text) != "":
			from.Message, from.At, from.ByAssistant = clipWordSafe(oneLine(brief.Request.Text), 200), brief.Request.At, false
			return from, s.decisionStands(t)
		case brief.StartedBy != briefs.ByUnknown && brief.StartedBy != briefs.ByOwner && brief.StartedBy != "":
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

// outsideKind is the authenticated kind of an outside decision's caller as its card and its to-do say it: a script, an extension, else an app.
func outsideKind(a *acceptance.Ask) assistantwire.TodoDecisionOutsideKind {
	if k := assistantwire.TodoDecisionOutsideKind(a.OutsideKind); k.Valid() {
		return k
	}
	return assistantwire.TodoDecisionOutsideKindApp
}

// decisionOriginShort returns a concise source title + date reference without quoting brief.Request.Text. Full request context and stands live in backgroundText (inside the card's collapsible panel).
func decisionOriginShort(l i18n.Lang, loc *time.Location, a *acceptance.Ask) string {
	return permconfirm.DecisionOriginShort(l, loc, a.OutsideID, string(outsideKind(a)), a.OutsideSource, a.From, clipWordSafe)
}

// backgroundText is a decision's one line of background: where its task came from, when, and where it stands. "" for an ask that has none (not a decision, or one from before #3804).
func backgroundText(l i18n.Lang, loc *time.Location, a *acceptance.Ask) string {
	return permconfirm.DecisionBackgroundText(l, loc, a.OutsideID, string(outsideKind(a)), a.OutsideSource, a.OutsideBackground, a.Stands, a.From, briefs.ByLeader, briefs.ByRoutine, briefs.ByHub)
}

// decisionLines are what a decision adds to its push and its card below the verdict and the recommendation: the background, each option with what it leads to, what waiting costs, and that it is never taken by default.
func decisionLines(l i18n.Lang, loc *time.Location, a *acceptance.Ask, waits bool) []string {
	if !a.IsDecision() {
		return nil
	}
	var visual string
	if a.VisualEvidence.HasAny() {
		visual = formatVisualEvidencePlain(l, a.VisualEvidence)
	}
	return permconfirm.DecisionLines(l, backgroundText(l, loc, a), a.Options, a.CostOfWaiting, a.NeverTaken(waits, optionFollowUpMessage(a, 0) != nil), func(i int) string {
		if o := a.Options[i]; len(o.DropsFindings) > 0 {
			return decisionformat.FindingDropNotice(l, i, o)
		}
		if fu := optionFollowUpMessage(a, i); fu != nil {
			return approvaldurable.FormatCompositeFollowUpPlainLine(l, fu)
		}
		return ""
	}, visual)
}

// ---- answering ----

type ownerFindingDropContextKey struct{}

func withOwnerFindingDrop(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownerFindingDropContextKey{}, true)
}

func ownerFindingDropRequested(ctx context.Context) bool {
	allowed, _ := ctx.Value(ownerFindingDropContextKey{}).(bool)
	return allowed
}

var (
	errFindingDropOwnerRequired  = i18n.ErrEnglish("assistant-reports.finding_drop_owner_required")
	errFindingDropTextCannotDrop = i18n.ErrEnglish("assistant-reports.finding_drop_text_cannot_drop")
)

func findingDropTextMatchesDropOption(a *acceptance.Ask, text string) bool {
	answer := taskapp.OptionAnswerText(text)
	if answer == "" {
		return false
	}
	return slices.ContainsFunc(a.Options, func(o DecisionOption) bool {
		return len(o.DropsFindings) > 0 && strings.EqualFold(answer, taskapp.OptionAnswerText(o.Label))
	})
}

// settleFindingDrop answers a current finding card under its action lock. Verify the entry point before touching the dismissal, the ledger or the card. Keep and other answers are also reserved for a verified owner. When freeText is true on a structured finding-drop card, the owner's custom reply is recorded for the supervisor and never authorizes dropping findings. Only an option that drops findings needs them unchanged in the current report: any other answer settles the card however old its report is.
func (s *Service) settleFindingDrop(ctx context.Context, t Todo, a *acceptance.Ask, choice, leadsTo string, freeText bool) (acceptResult, error) {
	if !ownerFindingDropRequested(ctx) || a.ByDefault {
		return acceptResult{}, errFindingDropOwnerRequired
	}
	var drops []string
	structured := hasFindingDropOption(a.Options)
	if structured && !freeText {
		index := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == choice })
		if index < 0 {
			return acceptResult{}, errDecisionOption
		}
		if drops = a.Options[index].DropsFindings; len(drops) > 0 {
			if err := validateFindingDropOptions(t, a.Options[index:index+1], a.AskedAt); err != nil {
				return acceptResult{}, err
			}
		}
	}
	completeDismissal, err := s.dismissals.Answering(ctx, t.ID, currentDecisionReview(t))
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
	grantedDrop := len(drops) > 0 || !structured && row.Choice == "Drop"
	if grantedDrop {
		row.DropsFindings = slices.Clone(drops)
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
	s.accept.AnsweredElsewhere(ctx, id, a.AskedAt)
	if err := s.endAsk(ctx, id, a.AskedAt, "", row.Choice, acceptance.TextRecorded, nil); err != nil {
		return acceptResult{}, err
	}
	completeDismissal()
	s.signal(superviseSignal{
		Todo: id, Kind: sigIdle, Key: "finding-drop|" + a.AskedAt.UTC().Format(time.RFC3339Nano), Handoff: true,
		Detail: taskapp.FindingNotice(s.botLang(ctx), a.Reason, a.Options, row, grantedDrop),
	})
	return acceptResult{taken: true, supervisorHandled: true}, nil
}

// errDecisionOption: the option named is none of the decision's.
var errDecisionOption = errors.New("option is not one of the decision's options")

// askRound is task id's decision still waiting when asked is its round ("" from a card of its own: the round now); nil when it is over or another round asks. acceptance.ErrStore when the asks cannot be read.
func (s *Service) askRound(ctx context.Context, id, asked string) (*acceptance.Ask, error) {
	cp, readable, ok := s.accept.Read(id)
	if !readable {
		return nil, acceptance.ErrStore
	}
	if !ok || !cp.IsDecision() || !cp.AcceptedAt.IsZero() {
		return nil, nil
	}
	if asked != "" {
		if at, err := time.Parse(timeKeyLayout, asked); err != nil || !cp.AskedAt.Equal(at) {
			return nil, nil
		}
	}
	t, ok := s.todoNow(id)
	if !ok || cp.Ended(taskFacts(t), "") || cp.Stale(taskFacts(t)) || !cp.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision) {
		return nil, nil
	}
	if err := s.checkDecisionID(ctx, id, cp); err != nil {
		return nil, err
	}
	return &cp, nil
}

// checkDecisionID uses the durable FSM guard before a reply is sent. Outside requests have their own receipt ledger.
func (s *Service) checkDecisionID(ctx context.Context, id string, ask acceptance.Ask) error {
	store, ok := s.store().(interface {
		CheckTodoAsk(context.Context, string, string) error
	})
	if !ok || ask.OutsideID != "" {
		return nil
	}
	err := store.CheckTodoAsk(ctx, id, projection.DecisionAskID(ask.AskedAt))
	if errors.Is(err, db.ErrTodoStateConflict) {
		return acceptance.ErrRoundOver
	}
	return err
}

// chooseOption: the owner chose option label of task id's decision (asked: its round). The recommended one is taken as "OK" takes it; another is their own choice, kept in the to-do's decisions and sent to the task's Agent, which ends the decision. With no Agent that can receive it, the choice is still recorded and handed to the supervisor. A zero result means the round is over. errDecisionOption: no such option; another delivery error leaves the round retryable. A recurring check's decision (Check) goes to the supervisor, not the Agent, whichever option it is (checkDecided).
func (s *Service) chooseOption(ctx context.Context, id, asked, label string) (acceptResult, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return acceptResult{}, err
	}
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	return s.chooseOptionLocked(ctx, id, asked, label)
}

type ownerDecisionCardKey struct{}

func ownerDecisionProvenance(ctx context.Context, todo Todo, ask acceptance.Ask, option DecisionOption, row db.TodoDecisionRow) db.TodoDecisionRow {
	if ctx.Value(ownerDecisionCardKey{}) != true || ask.ByDefault {
		return row
	}
	agent := lastAgent(todo)
	row.Source = db.DecisionCard
	row.SourceMachine = agent.MachineID
	row.SourceSession = agent.SessionID
	row.SourceMessage = projection.DecisionAskID(ask.AskedAt)
	row.GrantsExecute = option.GrantsExecute && ask.IsDecision() && ask.Check == "" && ask.OutsideID == "" &&
		ask.MachineID == agent.MachineID && ask.SessionID == agent.SessionID
	permconfirm.ApplyDecisionProvenance(ctx, &row)
	return row
}

// chooseOptionLocked is chooseOption for a caller that already holds the card's action lock (settleSupervisorChoice, which must keep it from its look at the waiting choice until the choice is recorded).
func (s *Service) chooseOptionLocked(ctx context.Context, id, asked, label string) (acceptResult, error) {
	a, err := s.askRound(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, err
	}
	label = strings.TrimSpace(label)
	if decisionformat.ConfirmInAppOnly(ctx) && decisionformat.ChoiceNeedsInAppConfirm(label, a.Recommend, a.Options) {
		return acceptResult{}, decisionformat.ErrConfirmInApp
	}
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
		return s.answerOutside(ctx, id, asked, assistantwire.OutsideDecisionAnswer{Option: label}, false)
	}
	if i >= 0 && terminalResumeLabel(label, t.Agents) {
		return acceptResult{}, i18n.Err("assistant-reports.manual_terminal_resume")
	}
	if a.IsFindingDrop() {
		if i < 0 {
			return acceptResult{}, errDecisionOption
		}
		return s.settleFindingDrop(ctx, t, a, label, fullOptionLeadsTo(a, i), false)
	}
	settlement, relay := ctx.Value(supervisorDecisionSettlementKey{}).(supervisorSettle)
	switch {
	case label == a.Recommend && label != "" && (!relay || a.Check != ""):
		return s.acceptTryAsDismissalLocked(ctx, id, "", a.AskedAt, false)
	case i < 0:
		return acceptResult{}, errDecisionOption
	}
	completeDismissal, err := s.dismissals.Answering(ctx, t.ID, currentDecisionReview(t))
	if err != nil {
		return acceptResult{}, err
	}
	l := s.botLang(ctx)
	s.accept.AnsweredElsewhere(ctx, id, a.AskedAt) // their own answer: no default at its deadline, even if the send fails
	msg := decisionformat.RelayChosen(l, cmp.Or(a.Headline, a.Reason), label, a.WhyOwner, a.Options, a.OptionLeadsFull)
	row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: id,
		Question: cmp.Or(a.Reason, i18n.T(l, "assistant-reports.verdict_decide")), Choice: decisionText(label),
		Source: db.DecisionManual, SourceMachine: relayedDecisionRef(ctx).MachineID, SourceSession: relayedDecisionRef(ctx).SessionID,
		Reason: ownerChatDecisionProof(ctx).Reason, SourceMessage: ownerChatDecisionProof(ctx).SourceMessage}
	if a.Check == "" {
		var result acceptResult
		decisionID := row.ID
		if relay {
			if label == a.Recommend {
				msg = decisionformat.RelayRecommended(l, cmp.Or(a.Headline, a.Reason), label, a.WhyOwner, a.Options, a.OptionLeadsFull, false)
			}
			row.CreatedAt = settlement.at.UTC()
			row = ownerDecisionProvenance(ctx, t, *a, a.Options[i], row)
			result, err = s.observeDecision(ctx, t, a, row, label, msg, true)
		} else {
			result, decisionID, err = s.takeRecordedDecisionAnswer(ctx, id, t, a, row, msg, label)
		}
		if err != nil {
			return acceptResult{}, err
		}
		s.issueCompositeOneShot(ctx, t, a, i, decisionID)
		completeDismissal()
		return result, nil
	}
	decisionID := projection.DecisionAskID(a.AskedAt)
	if st := s.todoDB(); st != nil {
		row.CreatedAt = decisionNow()
		if ok, err := s.insertDecision(ctx, st, ownerDecisionProvenance(ctx, t, *a, a.Options[i], row)); err != nil {
			s.logf("task %s: decision: %v", id, err)
		} else if ok {
			decisionID = row.ID
			s.ownerDecided(id, row.ID, a.WhyOwner)
			s.decisionsChanged(ctx, id, row.CreatedAt)
		}
	}
	if err := s.checkDecided(ctx, t, a, label, false); err != nil {
		return acceptResult{}, err
	}
	if err := s.endAsk(ctx, id, a.AskedAt, "", label, "", nil); err != nil {
		return acceptResult{}, err
	}
	s.issueCompositeOneShot(ctx, t, a, i, decisionID)
	completeDismissal()
	return acceptSucceeded(), nil
}

// routeDecisionAnswer is an explicitly addressed chat answer, not an inference from arbitrary conversation text. The original round fences stale tabs. A recurring check's answer is recorded for the supervisor and returns no routed item.
func (s *Service) routeDecisionAnswer(ctx context.Context, conversation, id, asked, text string) (assistantwire.FeedItem, assistantwire.TodoAskAnswered, error) {
	var out assistantwire.TodoAskAnswered // what came of the answer: delivered and its delivery_ref (#25289)
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	st := s.todoDB()
	if st == nil {
		return assistantwire.FeedItem{}, out, acceptance.ErrStore
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.FeedItem{}, out, err
	}
	t, ok := s.todoNow(id)
	if !ok || t.Origin != conversation {
		return assistantwire.FeedItem{}, out, i18n.Err("assistant-tasks.route_no_task")
	}
	var item assistantwire.FeedItem
	var result acceptResult
	b, err := s.blockedDecisionAnswer(ctx, id, asked)
	switch {
	case err != nil:
		return assistantwire.FeedItem{}, out, err
	case b != nil: // a blocked round takes only its recorded answer, sent again (#25534)
		storedImgs, _, _ := taskapp.DecisionReplyImagesFromContext(ctx)
		result, _, err = s.replayDecisionAnswer(ctx, id, asked, taskapp.DecisionReplyChoice(text, len(storedImgs), decisionTextMax, s.botLang(ctx)), text)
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
	if errors.Is(err, acceptance.ErrRoundOver) {
		err = i18n.Err("assistant-feishu_cards.already_handled")
	}
	return item, out, err
}

// answerDecisionText is the owner's own words answering task id's decision (asked: its round) from the asks route (todo_asks_routes.go), which names no conversation. A recurring check's answer goes to the supervisor. Other words go where the hub's relays to the task go. If no Agent can receive them, the answer is recorded and handed to the supervisor (result.undelivered). A zero result means the round is over.
func (s *Service) answerDecisionText(ctx context.Context, id, asked, text string) (acceptResult, error) {
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	return s.answerDecisionTextFromAppLocked(ctx, id, asked, text)
}

func (s *Service) answerDecisionTextFromAppLocked(ctx context.Context, id, asked, text string) (acceptResult, error) {
	if a, err := s.askRound(ctx, id, asked); err != nil {
		return acceptResult{}, err
	} else if a != nil && a.OutsideID != "" {
		if imgs, _, _ := taskapp.DecisionReplyImagesFromContext(ctx); len(imgs) > 0 {
			return acceptResult{}, errDecisionOption
		}
		return s.answerOutside(ctx, id, asked, assistantwire.OutsideDecisionAnswer{Text: decisionText(text)}, false)
	}
	st := s.todoDB()
	if st == nil {
		return acceptResult{}, acceptance.ErrStore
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

// unquoteOption removes one pair of quotation marks around a whole answer. Internal punctuation, including an identifier's separators or the quotes around a terminal button's name, belongs to the option.
var unquoteOption = taskapp.UnquoteOption

func manualTerminalAnswer(a *acceptance.Ask, text string, agents []TodoAgent) bool {
	if !a.IsDecision() || a.OutsideID != "" {
		return false
	}
	answer := taskapp.OptionAnswerText(text)
	matches := func(label string) bool {
		return strings.EqualFold(answer, taskapp.OptionAnswerText(label)) && terminalResumeLabel(label, agents)
	}
	return matches(a.Recommend) || slices.ContainsFunc(a.Options, func(o DecisionOption) bool { return matches(o.Label) })
}

// answerDecisionTextLocked records the owner's text and ends the round under t's action lock. For a recurring check it signals the supervisor. For an ordinary decision it relays to the Agent, using the routed item as the record's source. If undeliverable is true, words no Agent can take are recorded for the supervisor. A zero result means the round is over.
func (s *Service) answerDecisionTextLocked(ctx context.Context, st todoStore, t Todo, asked, text string, undeliverable bool) (assistantwire.FeedItem, acceptResult, error) {
	id := t.ID
	a, err := s.askRound(ctx, id, asked)
	if err != nil || a == nil {
		return assistantwire.FeedItem{}, acceptResult{}, err
	}
	storedImgs, _, _ := taskapp.DecisionReplyImagesFromContext(ctx)
	if a.OutsideID != "" {
		if len(storedImgs) > 0 {
			return assistantwire.FeedItem{}, acceptResult{}, errDecisionOption
		}
		result, err := s.answerOutside(ctx, id, asked, assistantwire.OutsideDecisionAnswer{Text: decisionText(text)}, false)
		return assistantwire.FeedItem{}, result, err
	}
	if manualTerminalAnswer(a, text, t.Agents) {
		return assistantwire.FeedItem{}, acceptResult{}, i18n.Err("assistant-reports.manual_terminal_resume")
	}
	if a.IsFindingDrop() {
		if !ownerFindingDropRequested(ctx) || a.ByDefault {
			return assistantwire.FeedItem{}, acceptResult{}, errFindingDropOwnerRequired
		}
		if len(storedImgs) > 0 {
			return assistantwire.FeedItem{}, acceptResult{}, errDecisionOption
		}
		if hasFindingDropOption(a.Options) && findingDropTextMatchesDropOption(a, text) {
			return assistantwire.FeedItem{}, acceptResult{}, errFindingDropTextCannotDrop
		}
		choice := decisionText(text)
		leadsTo := ""
		if option := slices.IndexFunc(a.Options, func(option DecisionOption) bool { return option.Label == choice }); option >= 0 {
			leadsTo = fullOptionLeadsTo(a, option)
		}
		result, err := s.settleFindingDrop(ctx, t, a, choice, leadsTo, true)
		return assistantwire.FeedItem{}, result, err
	}
	completeDismissal, err := s.dismissals.Answering(ctx, t.ID, currentDecisionReview(t))
	if err != nil {
		return assistantwire.FeedItem{}, acceptResult{}, err
	}
	s.accept.AnsweredElsewhere(ctx, id, a.AskedAt)
	at := decisionNow()
	ref, proof := relayedDecisionRef(ctx), ownerChatDecisionProof(ctx)
	row := db.TodoDecisionRow{ID: "dec_" + randomHex(8), TodoID: id,
		Question: cmp.Or(a.Reason, i18n.T(s.botLang(ctx), "assistant-reports.verdict_decide")),
		Choice:   taskapp.DecisionReplyChoice(text, len(storedImgs), decisionTextMax, s.botLang(ctx)),
		Reason:   proof.Reason, Source: db.DecisionManual, SourceMachine: ref.MachineID, SourceSession: ref.SessionID,
		SourceMessage: proof.SourceMessage, CreatedAt: at}
	if a.Check == "" {
		result, _, err := s.takeRecordedDecisionAnswer(ctx, id, t, a, row, text, "")
		if err != nil {
			return assistantwire.FeedItem{}, acceptResult{}, err
		}
		completeDismissal()
		var item assistantwire.FeedItem
		if answered, _ := s.storedDecisionAnswer(ctx, id, a.AskedAt.Format(timeKeyLayout)); answered != nil && answered.Answer != nil {
			item.ID = answered.Answer.FeedItemID
		}
		return item, result, nil
	}
	if _, err := s.insertDecision(ctx, st, row); err != nil {
		return assistantwire.FeedItem{}, acceptResult{}, err
	}
	if err := s.tasks.replyImages.Save(ctx, s.store(), id, taskapp.DecisionReplyAskKey(a.AskedAt), storedImgs); err != nil {
		return assistantwire.FeedItem{}, acceptResult{}, acceptance.ErrStore
	}
	completeDismissal()
	s.decisionsChanged(ctx, id, at)
	if err := s.checkDecided(ctx, t, a, row.Choice, false); err != nil {
		return assistantwire.FeedItem{}, acceptResult{}, err
	}
	if err := s.endAsk(ctx, id, a.AskedAt, "", row.Choice, acceptance.TextRecorded, nil); err != nil {
		return assistantwire.FeedItem{}, acceptResult{}, err
	}
	return assistantwire.FeedItem{}, acceptSucceeded(), nil
}

// endAsk ends task id's decision asked at with the owner's answer and does what follows an answer.
func (s *Service) endAsk(ctx context.Context, id string, asked time.Time, response, chosen string, delivery string, delivered *agentdelivery.DecisionAnswerReceipt) error {
	ended, err := s.accept.EndAnswered(ctx, id, asked, response, chosen, delivery, delivered)
	if err != nil {
		return err
	}
	s.askChanged(ctx)
	s.todoPushOver(id)
	s.updateAskCards(ctx, id, ended)
	s.releaseTemporaryLink(ctx, id, ended.Answer, s.decisionWriter(ctx, id, ended.AskedAt))
	return nil
}

// ownerCannotAnswer: the owner answered task id's decision (asked: its round) with one of ownerResponses instead of an option. Nothing is taken, whatever the decision recommends. The task's supervisor hears it once as a signal carrying the answer and the decision, and it is counted (a work event, summed per supervisor in the work statistics):   - decide_yourself: the supervisor decides and records its assumption. A decision that cannot be undone, or that     others will see, still waits for the owner (the task stays needs_user): the supervisor restates it as a yes/no.   - not_what_i_asked: the task's agent gets no automatic follow-up (followUpsHeld) until the supervisor reviews the     task again or sends its agent on.   - explain_first: the decision stays as it is, no longer taken by default; the supervisor re-issues it with the     background. False: the round is over, or response is none of them.
func (s *Service) ownerCannotAnswer(ctx context.Context, id, asked, response string) (bool, error) {
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	if !slices.Contains(ownerResponses, response) {
		return false, nil
	}
	a, err := s.askRound(ctx, id, asked)
	if err != nil || a == nil {
		return false, err
	}
	if a.OutsideID != "" {
		result, err := s.answerOutside(ctx, id, asked, assistantwire.OutsideDecisionAnswer{Response: response}, false)
		return result.taken, err
	}
	if a.IsFindingDrop() && !ownerFindingDropRequested(ctx) {
		return false, errFindingDropOwnerRequired
	}
	t, _ := s.todoNow(id)
	completeDismissal, err := s.dismissals.Answering(ctx, t.ID, currentDecisionReview(t))
	if err != nil {
		return false, err
	}
	now := time.Now().UTC()
	stays := response == respondExplainFirst || response == respondDecideYourself && acceptance.NeverDefault(a.WhyOwner)
	v, _, err := s.updateSupervisionGuarded(ctx, id, nil, func(v *Supervision) bool {
		if n := len(v.Reviews); n > 0 && v.Reviews[n-1].Verdict == todobook.ReviewNeedsUser {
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
		if !stays && v.State == todobook.ReviewNeedsUser {
			v.State = ""
			if v.Round > 0 {
				v.State = todobook.ReviewRework
			}
		}
		return true
	}, db.TodoSupervisionGuard{AnswerAskID: projection.DecisionAskID(a.AskedAt)})
	if errors.Is(err, db.ErrTodoStateConflict) {
		return false, acceptance.ErrRoundOver
	}
	if err != nil {
		return false, fmt.Errorf("%w: %w", acceptance.ErrStore, err)
	}
	completeDismissal()
	if response == respondExplainFirst {
		s.accept.AnsweredElsewhere(ctx, id, a.AskedAt) // they asked for more first: its default is not taken meanwhile
		s.accept.Explain(ctx, id, a.AskedAt, response)
		s.askChanged(ctx)
	} else if err := s.endAsk(ctx, id, a.AskedAt, response, "", acceptance.TextRecorded, nil); err != nil {
		return false, err
	}
	releaseExecuteWakeTodo(s, id)
	ag := lastAgent(t)
	s.workEvent(ag.MachineID, ag.SessionID, workOwnerCannot, map[string]any{"todo": id, "response": response,
		"supervisor": v.Supervisor, "why_owner": a.WhyOwner})
	s.logf("task %s: the owner answered its decision %q: told its supervisor", id, response)
	s.signal(superviseSignal{Todo: id, Kind: sigOwnerCannot, Key: response + "@" + a.AskedAt.UTC().Format(time.RFC3339Nano),
		Detail: response, Decision: s.signalDecision(ctx, a)})
	return true, nil
}

// signalDecision is ask a as a signal carries it.
func (s *Service) signalDecision(ctx context.Context, a *acceptance.Ask) *prompts.SuperviseDecision {
	d := &prompts.SuperviseDecision{WhyOwner: a.WhyOwner, Question: decisionFullQuestion(a), Recommend: a.Recommend, Cost: fullCostOfWaiting(a),
		NeverDefault: acceptance.NeverDefault(a.WhyOwner), Background: backgroundText(s.botLang(ctx), s.location(ctx), a)}
	for i, o := range a.Options {
		d.Options = append(d.Options, prompts.SuperviseOption{Label: o.Label, LeadsTo: fullOptionLeadsTo(a, i)})
	}
	return d
}

// followUpsHeld reports whether the open task bound to this session is held after an owner rejection.
func (b *todoBook) followUpsHeld(machine, session string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	t := b.todos[b.activeBySession[[2]string{machine, session}]]
	var v *Supervision
	if t != nil {
		v = t.Supervision
	}
	return todobook.OwnerHeld(v)
}

// releaseHold ends the hold "This isn't what I asked for" put on task id's agent, when its supervisor sent the agent on without reviewing the task again.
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

// ownerDecisionReturned says the latest needs_user review is back with its supervisor, so neither its ask nor the bare review may still look like a live owner decision. Fixed responses deliberately keep their existing visibility rules.
func ownerDecisionReturned(v *Supervision) bool {
	return v.OwnerDecisionReturned()
}

// agedTaskDecision is shared by the read-only digest and the recheck sweep. Only the sweep requires a recommendation and excludes park extensions.
func agedTaskDecision(a *acceptance.Ask, now time.Time) bool {
	return a != nil && a.OutsideID == "" && a.IsDecision() && a.AgentReply == nil && now.Sub(a.AskedAt) >= decisionRecheckAfter
}

// decisionRecheckDue says a complete decision is old enough that it must not be pushed again before its supervisor confirms the facts, once: one raised again since (RaisedAt) stays the owner's. The sweep persists the hand-back; owner projections also honor an already-persisted marker.
func decisionRecheckDue(a *acceptance.Ask, now time.Time) bool {
	return agedTaskDecision(a, now) && a.Recommend != "" && a.Check != parkDelayCheck && a.RaisedAt.IsZero()
}

// decisionGoesBack: a goes back to its supervisor at now: it is due, the owner had time to answer it (WithOwner), and its supervisor hears of it. Under /stop signal would drop it (#3308): the owner keeps the decision until they speak.
func (s *Service) decisionGoesBack(ctx context.Context, t *Todo, a *acceptance.Ask, now time.Time) bool {
	return decisionRecheckDue(a, now) && !a.Unpushed && !directionwake.WithOwner(a.WaitFacts(), a.PushedAt, now) && !s.reporterStopped(ctx, t.Origin)
}

// ---- old and unanswerable decisions ----

// markDecisionRecheck records the owner-facing hand-back at at on the same review round, or takes it back (at zero). A newer review that has not yet replaced its ask cannot be marked by an older sweep. The ask write follows; if that write fails, the projection fails closed (hidden) and the next sweep retries it before any signal or push goes out.
func (s *Service) markDecisionRecheck(ctx context.Context, id string, asked, at time.Time) bool {
	eligible, guard := true, db.TodoSupervisionGuard{}
	if !at.IsZero() {
		guard.AnswerAskID = projection.DecisionAskID(asked)
	}
	_, _, err := s.updateSupervisionGuarded(ctx, id, nil, func(v *Supervision) bool {
		n := len(v.Reviews)
		if v.State != todobook.ReviewNeedsUser || n == 0 {
			eligible = false
			return false
		}
		r := &v.Reviews[n-1]
		a, ok := s.accept.Ask(id)
		if r.Verdict != todobook.ReviewNeedsUser || !ok || !a.AskedAt.Equal(asked) || r.At.After(asked) {
			eligible = false
			return false
		}
		changed := r.RecheckAt.IsZero() != at.IsZero()
		if changed {
			r.RecheckAt = at
		}
		return changed
	}, guard)
	if err != nil {
		s.logf("task %s: decision: recheck review: %v", id, err)
		return false
	}
	return eligible
}

// sweepDecisionAges returns decisions older than decisionRecheckAfter to their supervisor once, one that waited for a briefing not before the owner was told of it and had time to answer (WithOwner). Until a fresh review re-issues one, its old facts leave every owner queue and cannot be answered, defaulted or pushed again; one its supervisor leaves there comes back to the owner as it was (RaiseAgain), without a default, and is pushed by sweepWaitingDecisions. A persisted recheck from an older release gets the matching review marker without another signal.
func (s *Service) sweepDecisionAges(now time.Time, unread ...string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, w := range s.acceptanceRounds(ctx, true) {
		a := w.ask
		if !a.IsDecision() || a.AgentReply != nil {
			continue
		}
		t, _ := s.todoNow(w.todo)
		if a.StoryRefresh && a.AcceptedAt.IsZero() && !a.RaisedAt.IsZero() && a.RecheckAt.IsZero() {
			s.updateRaisedAskCards(ctx, w.todo, a)
			continue
		}
		at := now.UTC()
		switch {
		case s.raiseAgain(ctx, t, a.RecheckAt, now):
			at = time.Time{}
		case !a.RecheckAt.IsZero():
			s.markDecisionRecheck(ctx, w.todo, a.AskedAt, a.RecheckAt)
			continue
		case slices.Contains(unread, w.todo) || !s.decisionGoesBack(ctx, &t, &a, now):
			continue
		}
		turn := s.accept.BeginTurn(w.todo)
		if !s.markDecisionRecheck(ctx, w.todo, a.AskedAt, at) {
			turn.End()
			continue
		}
		raised, ok, err := s.accept.Recheck(ctx, w.todo, &a, at, now)
		if err != nil {
			s.logf("task %s: decision: save: %v", w.todo, err)
		}
		if !ok {
			turn.End()
			continue
		}
		turn.End()
		s.askChanged(ctx)
		if at.IsZero() {
			s.updateRaisedAskCards(ctx, w.todo, raised) // its card no longer promises a default
			s.logf("task %s: its decision was with its supervisor for %s and was not raised again: back in Needs you", w.todo, schedule.HumanDuration(now.Sub(a.RecheckAt)))
			continue
		}
		s.todoPushOver(w.todo)
		s.logf("task %s: its decision waited %s: back to its supervisor to confirm it", w.todo, schedule.HumanDuration(now.Sub(a.AskedAt)))
		d := s.signalDecision(ctx, &a)
		d.NeverDefault = d.NeverDefault || s.directionDecisionWaits(ctx, a.WhyOwner) // not on a fixed answer: "You decide" still decides one
		s.signal(superviseSignal{Todo: w.todo, Kind: sigRecheck, Key: "recheck@" + a.AskedAt.UTC().Format(time.RFC3339Nano), Minutes: int(now.Sub(a.AskedAt).Minutes()), Decision: d})
	}
}

// updateRaisedAskCards refreshes and saves a raised round before redrawing it, serialized with answers and replacements.
func (s *Service) updateRaisedAskCards(ctx context.Context, id string, raised acceptance.Ask) {
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	t, ok := s.todoNow(id)
	if !ok {
		return
	}
	raised.Story = s.decisionStoryNoticeFor(ctx, t, &raised)
	current, ok, err := s.accept.RefreshStory(ctx, id, &raised, taskFacts(t))
	if err != nil {
		s.logf("task %s: acceptance story redraw: %v", id, err)
	}
	if !ok || s.updateAskCards(ctx, id, current) != nil {
		return // the durable refresh marker stays set for the next sweep
	}
	if err := s.accept.StoryRedrawn(ctx, id, &current, taskFacts(t)); err != nil {
		s.logf("task %s: acceptance story redraw confirmation: %v", id, err)
	}
}

// raiseAgain is directionwake.RaiseAgain for task t, whose Agents are asked only once the first day is over; not while the owner put the task off.
func (s *Service) raiseAgain(ctx context.Context, t Todo, returnedAt, now time.Time) bool {
	if !directionwake.RaiseAgain(returnedAt, time.Time{}, false, now) || directionwake.PutOff(t.SomedayUntil, now) {
		return false
	}
	e, _, _ := s.tasks.turns.Lookup(ctx, t.ID)
	if s.devs != nil { // a computer that is off runs nothing
		t.Agents = slices.DeleteFunc(slices.Clone(t.Agents), func(a TodoAgent) bool { d, _ := s.devs.Summary(a.MachineID); return !d.Online })
	}
	agents, known := s.taskAgentsReached(ctx, t) // not known, as right after a restart: one of them may be working
	working := !known || slices.ContainsFunc(agents, func(c proto.Session) bool { return c.State == proto.StateWorking || c.Starting })
	return directionwake.RaiseAgain(returnedAt, cmp.Or(e.RecoveredEndAt, e.At), working, now)
}

// undecidableSignal: supervised task t waits for the owner (needs_user) with nothing they can answer — no decision of its is up, or the one up recommends nothing — and its supervisor was not told yet: the signal that hands it back, once (kept on its latest review, so a restart does not tell it again).
func (s *Service) undecidableSignal(ctx context.Context, t Todo, now time.Time) (superviseSignal, bool) {
	v := t.Supervision
	if v == nil || t.DoneAt != nil || v.StateOf(t) != todobook.ReviewNeedsUser || len(v.Reviews) == 0 {
		return superviseSignal{}, false
	}
	r := v.Reviews[len(v.Reviews)-1]
	legacy := v.LegacyOwnerPriorityReview() != nil
	if !r.RestateAt.IsZero() || !legacy && now.Sub(r.At) < decisionSettle {
		return superviseSignal{}, false
	}
	a, ok := s.accept.Ask(t.ID)
	if !legacy && ok && a.IsDecision() && !a.Stale(taskFacts(t)) {
		if a.AcceptedAt.IsZero() && a.Recommend != "" || !a.AcceptedAt.IsZero() && now.Sub(a.AcceptedAt) < decisionSettle {
			return superviseSignal{}, false // answerable, or its answer is on its way to the agent
		}
	}
	if s.reporterStopped(ctx, t.Origin) {
		return superviseSignal{}, false // signal would drop it under /stop (#3308): keep it untold until the user speaks
	}
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		n := len(v.Reviews)
		if v.State != todobook.ReviewNeedsUser || n == 0 || !v.Reviews[n-1].At.Equal(r.At) || !v.Reviews[n-1].RestateAt.IsZero() {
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
