package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/briefingadapt"
	"github.com/nwverse/persona/server/internal/assistant/conversationtopics/topicprogress"
	"github.com/nwverse/persona/server/internal/assistant/filetransfer"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/isolatedreview"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/overviewdigest"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/secondopinionadapt"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/webpublishadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// modulePorts wires the narrow core ports (modapi.Ports) this Service serves to loaded modules.
func (s *Service) modulePorts() modapi.Ports {
	return modapi.Ports{
		Tasks:           briefTaskPort{s: s},
		Todos:           briefTodoPort{s: s},
		Prompts:         briefPromptPort{},
		OwnerUtterances: ownerwords.NewPort(ownerWordsHost{s, s}, ownerWordsHost{s, s}), // with its triage, which the Task Workspace runs
	}
}

func (s *Service) newBriefing(resolve briefingadapt.Resolve) *briefingadapt.Runner {
	tasks := briefTaskPort{s: s, CardPort: overviewdigest.NewCardPort(s, func() overviewdigest.CardSettings { return s.store() }),
		BriefingPort: topicprogress.NewBriefingPort(s.schedule().TaskSpace, s.store, s.logf, conversationTopicJourneyReader(s), s.id, func(m string) string { return s.logicalHistory().LinkMachine(m) })}
	return briefingadapt.New(resolve, s.logf, tasks, briefTodoPort{s}, briefInboxPort{s}, briefLaterPort{s}, s.knowledge,
		s.schedule(), briefFeedPort{s}, briefDeliveryPort{s}, briefPromptPort{})
}

func toBriefBoardRows(rows []boardRow) []modapi.BriefBoardRow {
	out := make([]modapi.BriefBoardRow, len(rows))
	for i, r := range rows {
		out[i] = modapi.BriefBoardRow{Blocking: r.blocking, Waited: r.waited, ID: r.id, Summary: r.summary, From: r.from, Link: r.link, Nudged: r.nudged, Detail: r.detail, EvidenceLink: r.evidenceLink, Machine: r.machine, Session: r.session, Asked: r.asked}
	}
	return out
}

func fromBriefBoardRow(r modapi.BriefBoardRow) boardRow {
	return boardRow{blocking: r.Blocking, waited: r.Waited, id: r.ID, summary: r.Summary, from: r.From, link: r.Link, nudged: r.Nudged, machine: r.Machine, session: r.Session, asked: r.Asked}
}

// ---- TaskPort ----

type briefTaskPort struct {
	s *Service
	overviewdigest.CardPort
	topicprogress.BriefingPort
}

func (p briefTaskPort) BotLang(ctx context.Context) string          { return string(p.s.botLang(ctx)) }
func (p briefTaskPort) WebBase(ctx context.Context) string          { return p.s.webBase(ctx) }
func (p briefTaskPort) Location(ctx context.Context) *time.Location { return p.s.location(ctx) }
func (p briefTaskPort) FleetReady() bool                            { return p.s.fleetReady() }

func (p briefTaskPort) FeishuPushesOn(ctx context.Context) bool {
	st, err := p.s.chat().Status(ctx)
	ready := err == nil && st.Ready
	p.s.larkModule().WorkbenchOn(st.Features, ready)
	return ready && st.Features.Pushes
}

func (p briefTaskPort) BoardRows(ctx context.Context, lang, web string, now time.Time) []modapi.BriefBoardRow {
	return toBriefBoardRows(p.s.boardRows(ctx, i18n.Lang(lang), web, now))
}

func (p briefTaskPort) AskCopy(todoID, lang string) (modapi.BriefAsk, bool) {
	a, ok := p.s.askCopy(todoID)
	if !ok {
		return modapi.BriefAsk{}, false
	}
	l := i18n.Lang(lang)
	var delivery *TodoDelivery
	if t, ok := p.s.todoNow(todoID); ok {
		delivery = currentDelivery(t)
	}
	return modapi.BriefAsk{
		Links: append([]visualLink(nil), a.Links...), Changed: a.Changed, Conclusion: a.Conclusion,
		Outcome: a.Outcome, Recommend: a.Recommend, Verdict: clip(oneLine(verdictText(l, &a, delivery)), decisionSummaryMaxRunes),
		RecommendText: recommendText(l, &a), Decide: decideAsk(&a),
	}, true
}

func (p briefTaskPort) TodayFinished(ctx context.Context, since time.Time, loc *time.Location) []modapi.BriefDone {
	rows := p.s.todayFinished(ctx, "*", since, loc)
	out := make([]modapi.BriefDone, len(rows))
	for i, d := range rows {
		out[i] = modapi.BriefDone{ID: d.ID, Title: d.Title, At: d.At}
	}
	return out
}

func (p briefTaskPort) TodayFailures(ctx context.Context, since time.Time, loc *time.Location) ([]modapi.BriefFailure, int) {
	rows, total := p.s.todayFailures(ctx, "*", since, loc)
	out := make([]modapi.BriefFailure, len(rows))
	for i, x := range rows {
		out[i] = modapi.BriefFailure{
			Kind: string(x.Kind), ID: string(x.ID), Ref: x.Ref, Title: x.Title, At: x.At, Why: x.Why, Skipped: x.Skipped,
		}
	}
	return out, total
}

func (p briefTaskPort) NorthStar(ctx context.Context, now time.Time, loc *time.Location, lang string) modapi.BriefNorthStar {
	ns := p.s.northStar().BriefAt(ctx, now, loc)
	lines := ns.Lines(i18n.Lang(lang))
	b := ns.Body(lines)
	_, hasStore := p.s.store().(northstar.ReadoutStore)
	today := ns.Today
	attention := ns.Unknown || !ns.YesterdayOK || today.Interruptions.Total != 0 || ns.Yesterday.Interruptions.Total != 0 ||
		today.Interruptions.RepeatedItems != 0 || today.Interruptions.PendingAuthorization.Count != 0 ||
		len(today.Availability.Failures) != 0 || today.ProactiveSync != nil && today.ProactiveSync.Directions > 0
	return modapi.BriefNorthStar{
		Lines: b.Lines, Interruptions: b.Interruptions, InterruptionsYesterday: b.InterruptionsYesterday,
		Partial: b.Partial, Availability: b.Availability, AvailabilityYesterday: b.AvailabilityYesterday,
		Attempts: b.Attempts, OK: b.OK, HasStore: hasStore, Attention: attention,
	}
}

func (p briefTaskPort) Confirmations(ctx context.Context, now time.Time, loc *time.Location, lang string) modapi.BriefConfirmations {
	l := i18n.Lang(lang)
	c := p.s.briefConfirmationsAt(ctx, now, loc)
	sources := make([]modapi.BriefConfirmationCount, len(c.Sources))
	for i, row := range c.Sources {
		sources[i] = modapi.BriefConfirmationCount{
			MachineID: row.MachineID, SessionID: row.SessionID, TodoID: row.TodoID,
			Kind: row.Kind, SessionTitle: row.SessionTitle,
			UserNotified: row.UserNotified, AutoAuthorized: row.AutoAuthorized,
		}
	}
	lines := p.s.confirmationLines(l, c)
	if extra := p.s.selfCheckBriefLines(ctx, l, now, loc); len(extra) > 0 {
		lines = append(lines, extra...)
	}
	return modapi.BriefConfirmations{
		Unknown: c.Unknown, Since: c.Since, UserNotified: c.UserNotified, AutoAuthorized: c.AutoAuthorized,
		Sources: sources, Summary: c.summary(l), Lines: lines,
	}
}
func (p briefTaskPort) Leaders(ctx context.Context, now time.Time) []modapi.BriefLeader {
	return p.s.briefLeaders(ctx, now)
}
func (p briefTaskPort) Directions(ctx context.Context, now time.Time, lang, web string) ([]modapi.BriefDirection, []modapi.BriefDisabledRoutine) {
	return p.s.briefDirections(ctx, now, i18n.Lang(lang), web)
}
func (p briefTaskPort) Captures(ctx context.Context, lang string, since time.Time) []string {
	return p.s.quickCaptures().BriefLines(ctx, i18n.Lang(lang), since)
}
func (p briefTaskPort) TaskBriefDigest(ctx context.Context, now time.Time, loc *time.Location, markTold bool) (open, done []modapi.BriefTask) {
	open, done = p.s.briefDigest(ctx, now, p.s.briefDigestSince(ctx, now), loc)
	if markTold {
		p.s.briefDigestTold(ctx, now)
	}
	return open, done
}
func (p briefTaskPort) SetupFor(ctx context.Context, now time.Time, loc *time.Location, lang, web string) *modapi.BriefSetup {
	return toBriefSetup(p.s.setupFor(ctx, now, loc, i18n.Lang(lang), web))
}
func (p briefTaskPort) SetupTold(setup *modapi.BriefSetup, at time.Time) {
	p.s.setupTold(fromBriefSetup(setup), at)
}

func toBriefSetup(b *setupBlock) *modapi.BriefSetup {
	if b == nil {
		return nil
	}
	out := &modapi.BriefSetup{Week: b.Week}
	for _, sg := range b.Suggestions {
		out.Suggestions = append(out.Suggestions, modapi.BriefSetupSuggestion{ID: sg.ID, Setting: sg.Setting, Count: sg.Count, Minutes: sg.Minutes, Text: sg.Text, Link: sg.Link})
	}
	return out
}

func fromBriefSetup(b *modapi.BriefSetup) *setupBlock {
	if b == nil {
		return nil
	}
	out := &setupBlock{Week: b.Week}
	for _, sg := range b.Suggestions {
		out.Suggestions = append(out.Suggestions, setupSuggestion{ID: sg.ID, Setting: sg.Setting, Count: sg.Count, Minutes: sg.Minutes, Text: sg.Text, Link: sg.Link})
	}
	return out
}

// ---- TodoPort ----

type briefTodoPort struct{ s *Service }

func (p briefTodoPort) InventoryLoaded() bool             { return p.s.todosLoaded() }
func (p briefTodoPort) Personal() modapi.PersonalTodoPort { return personalTodoPort{s: p.s} }
func (p briefTodoPort) WorkspaceConfig() modapi.WorkspaceConfigPort {
	return workspaceConfigPort{s: p.s}
}

func (p briefTodoPort) OpenProgressTodos(ctx context.Context) []modapi.BriefTodoProgress {
	var out []modapi.BriefTodoProgress
	lists := machineSessions{}
	for _, t := range p.s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil }) {
		st := taskState(t, p.s.taskAgentsIn(ctx, t, lists))
		out = append(out, modapi.BriefTodoProgress{
			ID: t.ID, Title: t.Title, Stage: t.Stage, StageKind: t.StageKind,
			CreatedAt: t.CreatedAt, Active: st == "working" || st == "waiting", // under way either way (#3274)
		})
	}
	return out
}

func (p briefTodoPort) TodoTitle(id string) (string, bool) {
	t, ok := p.s.todoNow(id)
	if !ok {
		return "", false
	}
	return t.Title, true
}

func (p briefTodoPort) DeferredSupervision(ctx context.Context, at time.Time) []modapi.BriefDeferredSupervision {
	st, ok := p.s.store().(supervisionDecisionStore)
	if !ok {
		return nil
	}
	rows, err := st.DeferredSupervision(ctx, at.Add(-24*time.Hour), at)
	if err != nil {
		p.s.logf("briefing: could not read deferred supervision: %v", err)
		return nil
	}
	var out []modapi.BriefDeferredSupervision
	for _, row := range rows {
		out = append(out, modapi.BriefDeferredSupervision{ID: modapi.BriefSupervisionDecisionID(row.ID), TodoID: wireids.TodoID(row.TodoID), Title: row.Title, Reason: row.Reason})
	}
	return out
}

func (p briefTodoPort) SupervisionBriefed(ctx context.Context, ids []string, at time.Time) {
	if st, ok := p.s.store().(supervisionDecisionStore); ok {
		if err := st.SupervisionBriefed(ctx, ids, at); err != nil {
			p.s.logf("briefing: could not acknowledge deferred supervision: %v", err)
		}
	}
}

func (p briefTodoPort) StalePRFollowups(ctx context.Context, at time.Time, lang string) []modapi.BriefPRFollowup {
	fups := p.s.stalePRFollowups(ctx, at)
	if len(fups) == 0 {
		return nil
	}
	_ = p.s.ensureTodosLoaded(ctx)
	l := i18n.Lang(lang)
	out := make([]modapi.BriefPRFollowup, 0, len(fups))
	for _, fup := range fups {
		title := fup.TodoID
		if t, ok := p.s.todoNow(fup.TodoID); ok {
			title = t.Title
		}
		row := modapi.BriefPRFollowup{
			TodoID: fup.TodoID, Title: title, PRURL: fup.PRURL, State: fup.State,
			WatchStatus: fup.EffectiveWatchStatus(), WatchReason: fup.WatchReason,
			LastObservedAt: fup.LastObservedAt, WatchUpdatedAt: fup.WatchUpdatedAt,
		}
		if fup.IsUnwatched() {
			row.Note = prFollowupUnwatchedNote(l, fup)
		}
		out = append(out, row)
	}
	return out
}

// ---- Briefing inbox signals ----

type briefInboxPort struct{ s *Service }

func (p briefInboxPort) FollowingSignals(ctx context.Context) []modapi.BriefInboxSignal {
	return toBriefInboxSignals(p.s.followingInboxItems(ctx))
}

func toBriefInboxSignals(items []InboxItem) []modapi.BriefInboxSignal {
	return inboxread.BriefSignals(followingViews(items))
}

func (p briefInboxPort) SourceSyncFacts(ctx context.Context, now time.Time, lang string) []string {
	return p.s.sourceSyncFacts(ctx, now, i18n.Lang(lang), true)
}

// ---- Briefing deferred questions ----

type briefLaterPort struct{ s *Service }

func (p briefLaterPort) Rows(ctx context.Context, lang, web string, now time.Time, limit int) ([]modapi.BriefBoardRow, int) {
	rows, total := p.s.laterRows(ctx, i18n.Lang(lang), web, now, limit)
	return toBriefBoardRows(rows), total
}

// ---- Scoped reviews ----

type secondOpinionHost struct{ s *Service }

func (h secondOpinionHost) ReviewSettings() secondopinionadapt.Settings { return h.s.store() }
func (h secondOpinionHost) ResolveReviewPlan(ctx context.Context) (assistantwire.ModelBinding, ai.Config, string, error) {
	b, err := h.s.models().ResolveModel(ctx, models.PurposeReviewPlan)
	if err != nil || b.Provider == "" {
		return b, ai.Config{}, "", err
	}
	cfg, err := h.s.models().ApiConfig(ctx, b)
	return b, cfg, h.s.models().ModelBindingFingerprint(ctx, b), err
}
func (h secondOpinionHost) AIClient(cfg ai.Config) *ai.Client { return h.s.models().AiClient(cfg) }

// The space-local review's host (spacereview): the setting, an isolated space's own conversation, the owner's turn.
func (h secondOpinionHost) SpaceReviewOn(ctx context.Context) bool {
	return settings.BoolOn(h.s.settings(ctx).SpaceLocalReview)
}
func (h secondOpinionHost) IsolatedSpace(ctx context.Context, machine, session string) bool {
	space, ok := h.s.selfSpace(ctx, session)
	_, guest, err := h.s.guestOf(ctx, machine, session)
	p := h.s.trackPolicy(ctx, space)
	return ok && space != "" && err == nil && !guest && h.s.spaceMachineAllowed(ctx, h.s.settings(ctx), machine, session) && p.NoKBWrite && p.ConfirmOutbound
}
func (h secondOpinionHost) OwnerTurn(ctx context.Context, machine, session string) bool {
	return h.s.verifiedOwnerRequestTurn(ctx, machine, session)
}

func (h secondOpinionHost) Fleet() isolatedreview.Fleet {
	return secondopinionadapt.ReviewFleet(h.s.devs, h.s.trustSrc)
}
func (h secondOpinionHost) Location(ctx context.Context) *time.Location { return h.s.location(ctx) }
func (h secondOpinionHost) Lang(ctx context.Context) i18n.Lang          { return h.s.lang(ctx) }
func (h secondOpinionHost) Now() time.Time                              { return time.Now() }
func (h secondOpinionHost) RecordWorkEvent(ctx context.Context, e db.WorkEvent) {
	h.s.rememberWorkEvent(e)
	if st, ok := h.s.store().(workStore); ok {
		h.s.writeWorkEvent(ctx, st, e)
	}
}
func (h secondOpinionHost) LoadPlan(ctx context.Context, id assistantwire.PlanID, scope *secondopinionadapt.ReviewScope) (assistantwire.SecondOpinionPlanInput, bool, error) {
	p, err := h.s.loadPlan(ctx, string(id))
	if err != nil || p == nil || scope != nil && (p.State != planOpen || !scope.Owns(p.Conversation)) {
		return assistantwire.SecondOpinionPlanInput{}, false, nil
	}
	return h.s.secondOpinionPlanInput(p), true, nil
}
func (h secondOpinionHost) LoadDecision(ctx context.Context, id wireids.TodoID, scope *secondopinionadapt.ReviewScope) (assistantwire.SecondOpinionDecisionInput, bool, error) {
	if err := h.s.ensureTodosLoaded(ctx); err != nil && scope != nil {
		return assistantwire.SecondOpinionDecisionInput{}, false, err
	}
	t, ok := h.s.todoNow(string(id))
	if !ok || scope != nil && (!taskOpen(t) || !scope.AllowsDecision(t.Origin, func(machine, session string) bool {
		_, guest, err := h.s.guestOf(ctx, machine, session)
		return err == nil && !guest && h.s.canonical(machine) != "" && h.s.todoHasDeliveryAgent(t, machine, session)
	})) {
		return assistantwire.SecondOpinionDecisionInput{}, false, nil
	}
	return h.s.secondOpinionDecisionInput(ctx, t), true, nil
}
func (h secondOpinionHost) SessionWorktree(ctx context.Context, machine wireids.MachineID, session wireids.SessionID) (assistantwire.SecondOpinionSessionWorktree, bool) {
	canon := h.s.canonical(string(machine))
	if canon == "" || session == "" {
		return assistantwire.SecondOpinionSessionWorktree{}, false
	}
	if c, ok := h.s.session(ctx, canon, string(session)); ok && c.Cwd != "" {
		return assistantwire.SecondOpinionSessionWorktree{MachineID: wireids.MachineID(canon), Cwd: c.Cwd}, true
	}
	if t, ok := h.s.taskOfAny(ctx, canon, string(session)); ok {
		for _, a := range t.Agents {
			if a.SessionID == string(session) && a.Cwd != "" && (a.MachineID == "" || h.s.canonical(a.MachineID) == canon) {
				return assistantwire.SecondOpinionSessionWorktree{MachineID: wireids.MachineID(canon), Cwd: a.Cwd}, true
			}
		}
	}
	return assistantwire.SecondOpinionSessionWorktree{}, false
}
func (h secondOpinionHost) GitIdentity(ctx context.Context, machine wireids.MachineID, cwd string) (proto.RepositoryIdentity, error) {
	var out proto.RepositoryIdentity
	err := h.s.call(ctx, string(machine), proto.MethodGitStatus, proto.GitIdentityParams{Cwd: cwd, IdentityOnly: true}, &out)
	return out, err
}
func (h secondOpinionHost) ReadTrackedFiles(ctx context.Context, machine wireids.MachineID, params proto.WorktreeReadTrackedParams) (proto.WorktreeReadTrackedResult, error) {
	var out proto.WorktreeReadTrackedResult
	err := h.s.call(ctx, string(machine), proto.MethodWorktreeReadTracked, params, &out)
	return out, err
}
func (s *Service) secondOpinionPlanInput(p *TaskPlan) assistantwire.SecondOpinionPlanInput {
	in := assistantwire.SecondOpinionPlanInput{PlanID: assistantwire.PlanID(p.ID), Tasks: make([]assistantwire.SecondOpinionPlanTaskInput, len(p.Tasks))}
	for i, t := range p.Tasks {
		if in.DirectionID == "" {
			in.DirectionID = assistantwire.SecondOpinionDirectionID(cmp.Or(t.DirectionID, t.Supervisor))
		}
		if in.UserGoal == "" && t.Brief != nil && t.Brief.Request != nil {
			in.UserGoal = t.Brief.Request.Text
		}
		item := assistantwire.SecondOpinionPlanTaskInput{
			Title: t.Title, Prompt: t.Prompt, Context: t.Context, Machine: t.Machine, Cwd: t.Cwd, Repo: t.Repo,
			Launcher: t.Launcher, Model: t.Model, Effort: t.Effort, Permission: t.Permission, Readonly: t.Readonly,
			Goal: t.Goal, DoneWhen: strings.Join(t.DoneWhen, "; "), Supervisor: t.Supervisor,
		}
		if t.WriteScope != nil {
			item.WritePrefixes, item.ChangedFiles = t.WriteScope.WritePrefixes, t.WriteScope.ChangedFiles
		}
		if t.Workspace != nil {
			item.WorkspaceHint = cmp.Or(t.Workspace.Branch, t.Workspace.Mode)
		}
		in.Tasks[i] = item
	}
	if d := s.directionOf(string(in.DirectionID)); d != nil {
		in.DirectionName, in.DirectionGoal = d.Name, d.Notes
	}
	return in
}
func (s *Service) secondOpinionDecisionInput(ctx context.Context, t Todo) assistantwire.SecondOpinionDecisionInput {
	in := assistantwire.SecondOpinionDecisionInput{TodoID: wireids.TodoID(t.ID), Title: t.Title, Notes: t.Notes}
	if dirID, d, ok := s.directionForTodo(ctx, t); ok {
		in.DirectionID = assistantwire.SecondOpinionDirectionID(dirID)
		if d != nil {
			in.DirectionName, in.DirectionGoal = d.Name, d.Notes
		}
	}
	if a, ok := s.todoAsksInZone(ctx, s.location(ctx), map[string]bool{t.ID: true})[t.ID]; ok {
		in.AskedAt, in.Question, in.Headline, in.Detail = a.AskedAt, a.Question, a.Headline, a.Detail
		in.Verdict, in.Summary, in.Recommend, in.WhyOwner = a.Verdict, a.Summary, a.Recommend, a.WhyOwner
		in.CostOfWaiting, in.Risk, in.Stands, in.Background, in.FollowUpPreview = a.CostOfWaiting, a.Risk, a.Stands, a.Background, a.FollowUpPreview
		for _, o := range a.Options {
			in.Options = append(in.Options, assistantwire.SecondOpinionDecisionOptionInput{Label: o.Label, LeadsTo: o.LeadsTo})
		}
	}
	if t.Supervision != nil {
		for _, r := range t.Supervision.Reviews {
			in.Reviews = append(in.Reviews, assistantwire.SecondOpinionDecisionReviewInput{Verdict: r.Verdict, Note: r.Note, Reason: r.Reason, At: r.At})
		}
	}
	return in
}
func (s *Service) recordSecondOpinionPlanOutcome(ctx context.Context, p *TaskPlan, action assistantwire.SecondOpinionAction) {
	if port := s.sessionReviews.scoped; port != nil && p != nil {
		port.RecordPlanOutcome(ctx, assistantwire.PlanID(p.ID), action, secondopinionadapt.PlanContentHash(s.secondOpinionPlanInput(p)))
	}
}
func (s *Service) secondOpinionDecisionSnapshot(ctx context.Context, todoID string) (string, string) {
	if t, found := s.todoNow(todoID); found {
		in := s.secondOpinionDecisionInput(ctx, t)
		return secondopinionadapt.DecisionContentHash(in), in.Recommend
	}
	return "", ""
}
func (s *Service) recordSecondOpinionDecisionOutcome(ctx context.Context, todoID string, action assistantwire.SecondOpinionAction, preHash string) {
	if port := s.sessionReviews.scoped; port != nil && todoID != "" {
		port.RecordDecisionOutcome(ctx, wireids.TodoID(todoID), action, preHash)
	}
}

// ---- Briefing feed writes ----

type briefFeedPort struct{ s *Service }

func (p briefFeedPort) AppendOnce(ctx context.Context, id, session, kind, ref string, body any) error {
	_, err := p.s.appendFeedOnce(ctx, id, session, kind, ref, body)
	return err
}

// ---- Briefing delivery ----

type briefDeliveryPort struct{ s *Service }

func (p briefDeliveryPort) ResolveFallbackTarget(ctx context.Context, task modapi.BriefTaskInfo, run modapi.BriefScheduleRun) (string, modapi.BriefDevice, bool) {
	session := cmp.Or(run.SessionID, task.SessionID, task.RunSessionID, p.s.settings(ctx).Main)
	machine := cmp.Or(run.MachineID, task.MachineID, p.s.settingsMachineID(ctx))
	device, ok := p.s.device(ctx, machine)
	if !ok {
		return "", modapi.BriefDevice{}, false
	}
	return session, modapi.BriefDevice{ID: device.ID, Name: device.Name}, true
}

func (p briefDeliveryPort) PostMirror(ctx context.Context, to assistantwire.LarkMirror, lang string, cards []*assistantwire.BotCard, fallbacks []string, key string, sent func()) {
	drawings := make([]*botcard.Card, len(cards))
	for i, card := range cards {
		drawings[i] = (*botcard.Card)(card)
	}
	p.s.larkModule().MirrorPost(ctx, to, i18n.Lang(lang), drawings, fallbacks, key, sent)
}

func (p briefDeliveryPort) SendFallback(ctx context.Context, req modapi.BriefFallbackSend) {
	s := p.s
	r := s.retainedBriefingRunner()
	receipt := briefingadapt.FallbackKey(req.Run.RefID, req.Run.Due)
	l := i18n.Lang(req.Facts.Lang)
	openLabel, openURL := s.openLink(ctx, req.Device.ID, req.Run.SessionID)
	cards, plain, shown := s.scheduleCards(req.Facts, req.Label, "", req.Header, openLabel, openURL)
	st, err := s.chat().Status(ctx)
	ready := err == nil && st.Ready
	s.larkModule().WorkbenchOn(st.Features, ready)
	_, delivery := s.schedule().TaskDeliveryForConversation(ctx, req.Device.ID, req.Run.SessionID)
	if ready && (schedule.IsFeishuDelivery(delivery) || st.Features.Pushes && !req.Task.HasDelivery) {
		// The fallback has no assistant answer of its own. Track the failed turn that is actually last, so a transient
		// Feishu failure can retry, but a newer answer still makes this old occurrence too late to post.
		_, answer, turn, _ := s.channelLastTurnOf(ctx, req.Device.ID, req.Run.SessionID)
		to := s.larkMirror(req.Device.ID, req.Run.SessionID, req.Label, false, answer, turn, delivery)
		if r != nil {
			r.PostMirror(ctx, to, string(l), cards, "f"+req.ID, receipt, func() { s.briefAsked(req.Facts, shown) })
		}
	}

	// deliver preserves this stable notification ID (push/pushResult would replace it with a random one).
	s.noteAsked(req.Run.SessionID)
	space, spaceKnown := s.schedule().TaskSpace(ctx, req.Run.RefID)
	entry := notificationEntry{
		id:         "ntf_brief_fallback_" + req.ID,
		kind:       assistantwire.NotificationKindRoutinePush,
		source:     cardBriefFallback,
		title:      req.Label,
		body:       plain,
		at:         time.Now(),
		machineID:  req.Device.ID,
		sessionID:  req.Run.SessionID,
		taskID:     req.Run.RefID,
		taskTitle:  req.Label,
		runID:      req.Run.ID,
		runStatus:  assistantwire.NotificationRunStatusFailed,
		space:      space,
		spaceKnown: spaceKnown,
	}
	// Recorded with what the hub answered: a push it refused or never got told nobody (see deliverCardThen).
	s.deliverCardThen(cardBriefFallback, Notification{
		ID:        entry.id,
		Kind:      assistantwire.NotifyDone,
		DeviceID:  req.Device.ID,
		Subtitle:  req.Device.Name,
		SessionID: req.Run.SessionID,
		Title:     req.Label,
		Body:      plain, ScheduledBriefing: true, // the briefing itself: not silenced as a P2 finished turn
	}, r.ObservePush(receipt, func(ctx context.Context, res NotifyResult, err error) {
		entry.held, entry.heldReason = res.Held, res.Reason
		if err != nil {
			entry.deliveryFailed, entry.deliveryReason = true, err.Error()
		}
		s.recordNotification(ctx, entry)
	}))
	s.briefListed(req.Facts)
}

func (p briefDeliveryPort) MarkListed(f *modapi.BriefSnapshot) { p.s.briefListed(f) }

// ---- PromptPort ----

type briefPromptPort struct{}

func (briefPromptPort) ToolPrompt(name string) (string, modapi.ToolSchema) {
	tool := prompts.Tool(name)
	return tool.Description, modapi.ToolSchema(tool.InputSchema)
}
func (briefPromptPort) RenderBriefFacts(b modapi.BriefFacts) string {
	return prompts.RenderBriefFacts(b)
}
func (briefPromptPort) RenderNorthStarFacts(lines []string) string {
	return prompts.RenderNorthStarFacts(lines)
}
func (briefPromptPort) BriefDayRunes(day *modapi.BriefDay) int { return prompts.BriefDayRunes(day) }
func (briefPromptPort) StripContext(text string) string        { return stripContext(text) }
func (briefPromptPort) BoardRowMarkdown(lang string, n int, row modapi.BriefBoardRow) string {
	return boardRowMarkdown(i18n.Lang(lang), n, fromBriefBoardRow(row))
}
func (briefPromptPort) OpenStageBar(lang, stage string) string {
	return stageBar(i18n.Lang(lang), stage, false)
}
func (briefPromptPort) BoardRowPlain(lang string, n int, row modapi.BriefBoardRow) string {
	l := i18n.Lang(lang)
	return fmt.Sprintf("%d. %s · %s · %s", n, row.Summary, i18n.T(l, "assistant-feishu_cards.board_waited", i18n.Args{"wait": boardWait(l, row.Waited)}), row.From)
}
func (briefPromptPort) Translate(lang, key string, args map[string]any) string {
	if args == nil {
		return i18n.T(i18n.Lang(lang), key)
	}
	return i18n.T(i18n.Lang(lang), key, i18n.Args(args))
}

type webPublishHost struct{ viewsHost }

func (h webPublishHost) ExecutionMachine(ctx context.Context, machine, session string, assistant bool) string {
	return h.s.fileTransferCallerMachine(ctx, machine, session, assistant)
}

func (h webPublishHost) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	if machine != "" {
		return h.viewsHost.Session(ctx, machine, id)
	}
	for _, dev := range h.s.devices(ctx) {
		if id != "" {
			if sess, ok := h.viewsHost.Session(ctx, dev.ID, id); ok {
				return sess, true
			}
		}
	}
	return proto.Session{}, false
}

func (h webPublishHost) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	if machine != "" || session == "" {
		return h.viewsHost.GuestOf(ctx, machine, session)
	}
	// An empty machine names a session globally; the resident book keys guests by session id alone.
	return h.s.meetingSession().GuestTools(ctx, session)
}

func (h webPublishHost) ConversationOrigin(ctx context.Context, machine, session string) (string, string, string, string, bool, error) {
	origin, ref, ext, originMachine, found, err := h.s.conversationOriginOf(ctx, machine, session)
	return originMachine, origin, ref, ext, found, err
}
func (h webPublishHost) IsReporter(ctx context.Context, session string) (bool, error) {
	return h.s.isReporterChecked(ctx, session)
}
func (h webPublishHost) ExternalAgentOrigin(ctx context.Context, machine, session string) (string, string, bool, error) {
	return h.s.externalAgentOriginOf(ctx, h.s.canonical(strings.TrimSpace(machine)), session)
}
func (h webPublishHost) InboxSessionLinked(ctx context.Context, machine, session string, assistant bool) (bool, error) {
	return h.s.inboxSessionLinked(ctx, machine, session, assistant)
}

func (h webPublishHost) AgentTodoLinks(ctx context.Context, machine, session, cwd string) ([]webpublishadapt.TodoOriginInfo, error) {
	if session == "" {
		return nil, nil
	}
	if err := h.s.ensureTodosLoaded(ctx); err != nil {
		return nil, err
	}
	type matchedTodo struct {
		todo       Todo
		activeLink bool
	}
	matched := map[string]matchedTodo{}
	h.s.todos.mu.RLock()
	for _, t := range h.s.todos.todos {
		if t == nil {
			continue
		}
		for _, a := range t.Agents {
			if a.SessionID != session || (machine != "" && a.MachineID != "" && !h.s.sameMachine(a.MachineID, machine)) {
				continue
			}
			if active := a.ReleasedAt == nil && a.DismissedAt == nil; !matched[t.ID].activeLink || matched[t.ID].todo.ID == "" {
				matched[t.ID] = matchedTodo{todo: *t, activeLink: active}
			}
		}
	}
	h.s.todos.mu.RUnlock()
	if cwd != "" && machine != "" {
		if td, ok := h.s.dedicatedTaskWorkspaceTodo(ctx, machine, cwd); ok && matched[td.ID].todo.ID == "" {
			matched[td.ID] = matchedTodo{todo: td, activeLink: td.DoneAt == nil}
		}
	}
	out := make([]webpublishadapt.TodoOriginInfo, 0, len(matched))
	for _, m := range matched {
		t, sup, planConv := m.todo, "", ""
		if t.Supervision != nil {
			sup = t.Supervision.Supervisor
		}
		if t.PlanID != "" {
			plan, err := h.s.loadPlan(ctx, t.PlanID)
			if err != nil && !errors.Is(err, errPlanNotFound) {
				return nil, err
			}
			if plan != nil {
				planConv = plan.Conversation
			}
		}
		out = append(out, webpublishadapt.NewTodoOriginInfo(t.ID, t.Title, t.DoneAt == nil && t.CancelledAt == nil, m.activeLink, t.UpdatedAt, t.InboxItem, t.Origin, t.ConversationID, sup, planConv))
	}
	return out, nil
}

func (h webPublishHost) AgentParentSession(ctx context.Context, machine, session string) (string, string, string, bool, error) {
	if machine == "" || session == "" {
		return "", "", "", false, nil
	}
	canon := cmp.Or(h.s.canonical(machine), machine)
	if st := h.s.custodyStore(); st != nil {
		if row, err := st.Custody(ctx, canon, session); err != nil {
			return "", "", "", false, err
		} else if row != nil && row.ParentSession != "" {
			return row.ParentMachine, row.ParentSession, row.Origin, true, nil
		}
	}
	h.s.ensureLegacySubagentsLoaded(ctx)
	f := &h.s.fleet
	if h.s.store() != nil {
		if st, err := h.s.a2aStore(); err == nil {
			f.subagentsMu.RLock()
			_, checked := f.subagentsChecked[canon][session]
			f.subagentsMu.RUnlock()
			if !checked {
				rows, err := st.A2ALaunchesForTargets(ctx, canon, []string{session})
				if err != nil {
					return "", "", "", false, err
				}
				h.s.applyLoadedA2ALaunches(canon, []string{session}, rows)
			}
		}
	}
	f.subagentsMu.RLock()
	link, ok := f.subagents[[2]string{canon, session}]
	if !ok && machine != canon {
		link, ok = f.subagents[[2]string{machine, session}]
	}
	f.subagentsMu.RUnlock()
	return link.ParentMachine, link.ParentSession, link.Origin, ok && link.ParentSession != "", nil
}

func (h webPublishHost) RoutineConversation(ctx context.Context, machine, session string) (bool, error) {
	if machine != "" || session == "" {
		return h.viewsHost.RoutineConversation(ctx, machine, session)
	}
	tasks, runs, _, err := h.s.schedule().PeekSchedule(ctx)
	if err != nil {
		return false, err
	}
	for _, t := range tasks {
		if t.RunSessionID == session || (t.SessionID == "" && t.LastSessionID == session) {
			return true, nil
		}
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Conversation != "source" && runs[i].SessionID == session {
			return true, nil
		}
	}
	_, isTask, _ := h.s.originTaskRefChecked(ctx, "", session)
	return isTask, nil
}

func (h webPublishHost) ReadViewHTML(ctx context.Context, machine, session, viewID string, version int64) (string, string, error) {
	return h.s.viewsComp().ReadViewHTML(ctx, machine, session, viewID, version)
}
func (h webPublishHost) PhysicalDevices() filetransfer.Physical {
	return h.s.logicalHistory().PhysicalDevices()
}
func (h webPublishHost) MachineTrust(ctx context.Context, id string) error {
	return h.s.machineTrust(ctx, id)
}
func (h webPublishHost) HubClient() webpublishadapt.HubClient {
	return webpublishadapt.BusHubClientFrom(h.s.hub)
}
func (h webPublishHost) AskQuestion(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	return h.s.ask(ctx, ix)
}
func (h webPublishHost) DismissQuestion(ctx context.Context, interactionID string) {
	raw, _ := json.Marshal(proto.Resolution{Dismiss: true})
	_, _ = h.s.Action(ctx, Action{Op: "answer", InteractionID: interactionID, Answer: raw})
}
func (h webPublishHost) Now() time.Time { return time.Now() }
