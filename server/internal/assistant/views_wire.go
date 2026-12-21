package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/saved"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/undeliveredbg"
	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The root's half of the views' boundary (cards, pages and timelines; #23800): what the views ask of the rest of the
// assistant, answered here from the root's settings, fleet, task plans, schedule, conversation history and sends, so
// the views' own code reads none of the root's types.

// viewsComp is the Service's views component (internal/assistant/views; not views(): Service.views held the managed
// rulebooks' copies until they moved to internal/assistant/rulebooks). New makes it; a Service a test builds as a
// literal gets one at its first use, with the empty books the Service's own fields had before the move (#23800).
func (s *Service) viewsComp() *views.Component {
	if c := s.viewsComponent.Load(); c != nil {
		return c
	}
	s.viewsComponent.CompareAndSwap(nil, views.New(viewsHost{s, s, s, s}))
	return s.viewsComponent.Load()
}

// viewsHost is the views component's Host: the Service it forwards to, held in a field so that the compiler
// writes the adapter no wrapper for each of the Service's methods.
type viewsHost struct {
	platform.Base
	platform.Routes
	platform.SessionLookup
	s *Service
}

var _ views.Host = viewsHost{}

func (h viewsHost) AgentCallerSpace(ctx context.Context, machine string, self string) string {
	return h.s.agentCallerSpace(ctx, machine, self)
}

func (h viewsHost) ArmPageRoutine(ctx context.Context, id string, routineID string, now time.Time) {
	h.s.pageRoutine().Arm(ctx, id, routineID, now)
}

func (h viewsHost) AssistantID() string { return h.s.id }

func (h viewsHost) BroadcastFeedItem(ctx context.Context, conversation string, item FeedItem) {
	h.s.broadcastFeedItem(ctx, conversation, item)
}

func (h viewsHost) BusyTaskRun(ctx context.Context, id string, err error) (proto.Session, bool) {
	return h.s.pageRoutine().BusyRun(ctx, id, err)
}

func (h viewsHost) CanonicalMachine(machine string) string { return h.s.canonical(machine) }

func (h viewsHost) ConfirmOutboundOrErr(ctx context.Context, machine string, self string, targetMachine string, targetSession string, tool string, text string, summary string, args json.RawMessage, nothing string) error {
	return h.s.confirmOutboundOrErr(ctx, machine, self, targetMachine, targetSession, tool, text, summary, args, nothing)
}

func (h viewsHost) ConversationAvailable(ctx context.Context, machine string, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h viewsHost) ConversationEvent(ctx context.Context, conversation string, ev any) {
	h.s.conversationEvent(ctx, conversation, ev)
}

func (h viewsHost) ConversationSpace(ctx context.Context, id string) (string, bool) {
	return h.s.conversationSpace(ctx, id)
}

func (h viewsHost) DashboardsSetting(ctx context.Context) bool { return h.s.dashboardsSetting(ctx) }

func (h viewsHost) DenyMainRead(ctx context.Context, space string) bool {
	return h.s.denyMainRead(ctx, space)
}

func (h viewsHost) DetachPendingApprovalsOnOwnerMessage(machine string, session string) {
	h.s.detachPendingApprovalsOnOwnerMessage(machine, session)
}

func (h viewsHost) ExitRedacts(ctx context.Context, text string, sid string, space string) bool {
	return h.s.exitRedacts(ctx, text, sid, space)
}

func (h viewsHost) GuestOf(ctx context.Context, machine string, session string) ([]string, bool, error) {
	return h.s.guestOf(ctx, machine, session)
}

func (h viewsHost) HealthCardAction(w http.ResponseWriter, r *http.Request, st views.ViewActionStore, conversation string, key string, in wire.ViewActionInput) {
	h.s.healthCardAction(w, r, st, conversation, key, in)
}

func (h viewsHost) IsBackground(ctx context.Context, id string) bool {
	return h.s.isBackground(ctx, id)
}

func (h viewsHost) IsTimelineImportanceEligible(ctx context.Context, machine string, sid string) bool {
	return h.s.isTimelineImportanceEligible(ctx, machine, sid)
}

func (h viewsHost) LastTurnAPIError(ctx context.Context, machine string, sid string) string {
	return h.s.schedule().LastTurnAPIError(ctx, machine, sid)
}

func (h viewsHost) LoadHighlightItemMeta(ctx context.Context, machine string, session string, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	return h.s.loadHighlightItemMeta(ctx, machine, session, history, inputs, stars)
}

func (h viewsHost) MainChat(ctx context.Context) (string, string) { return h.s.mainChat(ctx) }

func (h viewsHost) OpenTaskPlansForSession(ctx context.Context, session string) []time.Time {
	return h.s.openTaskPlansForSession(ctx, session)
}

func (h viewsHost) OutwardReader(ctx context.Context, machine string, session string) bool {
	return h.s.outwardReader(ctx, machine, session)
}

func (h viewsHost) OwnerInterjects(id string, params map[string]any) { h.s.ownerInterjects(id, params) }

func (h viewsHost) OwnerWordsProgress() modapi.OwnerWordsProgressPort {
	return h.s.ownerWordsProgress()
}

func (h viewsHost) PageRoutineDeleted(ctx context.Context, id string, routineID string) {
	h.s.pageRoutine().Deleted(ctx, id, routineID)
}

func (h viewsHost) PageRoutineGrant(ctx context.Context, machine string, session string, id string, routinePage string, action string, pageID string, listing bool) (*db.AssistantPageRow, string, string, string, error) {
	return h.s.pageRoutineGrant(ctx, machine, session, id, routinePage, action, pageID, listing)
}

// PageRoutineAccessChanged is an optional views-host port used by owner pause/resume actions. Keeping it optional
// leaves lightweight views test hosts and other compositions unchanged.
func (h viewsHost) PageRoutineAccessChanged(ctx context.Context) { h.s.pageRoutineAccessChanged(ctx) }

func (h viewsHost) PageRoutineOf(ctx context.Context, machine string, session string) (string, string, bool, error) {
	return h.s.pageRoutine().Of(ctx, machine, session)
}

func (h viewsHost) PageRoutineRemoved(ctx context.Context, id string, routineID string) {
	h.s.pageRoutine().Removed(ctx, id, routineID)
}

func (h viewsHost) PageRoutineRestored(ctx context.Context, id string, routineID string) {
	h.s.pageRoutine().Restored(ctx, id, routineID)
}

func (h viewsHost) PageRoutineRule(ctx context.Context, id string, l i18n.Lang) string {
	return h.s.pageRoutine().Rule(ctx, id, l)
}

func (h viewsHost) PageRoutineTimes(ctx context.Context, id string) (time.Time, time.Time, time.Time, bool) {
	return h.s.pageRoutine().Times(ctx, id)
}

func (h viewsHost) PendingInteractionsForSession(machine string, session string) []proto.Interaction {
	return h.s.pendingInteractionsForSession(machine, session)
}

func (h viewsHost) PushPageAlert(ctx context.Context, n Notification) { h.s.pushPageAlert(ctx, n) }

func (h viewsHost) ReadTimelineImportanceItems(ctx context.Context, machine string, sid string, wantHistory string, wantTurns int, allowLiveFallback bool) (string, []proto.Item, bool) {
	return h.s.readTimelineImportanceItems(ctx, machine, sid, wantHistory, wantTurns, allowLiveFallback)
}

func (h viewsHost) RedactedNotice(ctx context.Context, l i18n.Lang, space string) (string, string) {
	return h.s.redactedNotice(ctx, l, space)
}

func (h viewsHost) RoutineConversation(ctx context.Context, machine string, session string) (bool, error) {
	return h.s.pageRoutine().RoutineConversation(ctx, machine, session)
}

func (h viewsHost) RunTaskNow(ctx context.Context, id string, now time.Time) (proto.Session, error) {
	return h.s.schedule().RunTaskNow(ctx, id, now)
}

func (h viewsHost) SameMachine(a string, b string) bool { return h.s.sameMachine(a, b) }

func (h viewsHost) SendModel(ctx context.Context, machine string, sid string, p map[string]any, lang i18n.Lang) error {
	return h.s.sendModel(ctx, machine, sid, p, lang)
}

func (h viewsHost) SendOnce(ctx context.Context, machine string, params map[string]any) error {
	return h.s.sendOnce(ctx, machine, params)
}

func (h viewsHost) ShowInSidebar(ctx context.Context, keys []string) error {
	return h.s.showInSidebar(ctx, keys)
}

func (h viewsHost) SupervisionHoldKey(ctx context.Context, self string) string {
	return h.s.supervisionHoldKey(ctx, self)
}

func (h viewsHost) TimelineHighlightsEnabled(ctx context.Context) bool {
	return h.s.timelineHighlightsEnabled(ctx)
}

func (h viewsHost) TimelineImportanceFingerprint(ctx context.Context) (string, error) {
	return h.s.timelineImportanceFingerprint(ctx)
}

func (h viewsHost) TimelineImportancePurposeModel() *ai.Client {
	return h.s.timelineImportancePurposeModel()
}

func (h viewsHost) UserSpoke(ctx context.Context, r SessionRef) { h.s.UserSpoke(ctx, r) }

func (h viewsHost) WaitTurnEndTracked(ctx context.Context, machine string, sid string, onReady func(), rebuilt bool, baselines ...scheduledrun.Baseline) (bool, bool) {
	return h.s.schedule().WaitTurnEndTracked(ctx, machine, sid, onReady, rebuilt, baselines...)
}

func (h viewsHost) ZoneName(ctx context.Context) string { return h.s.zoneName(ctx) }

// The root's rules the views apply as the rest of the assistant does (views/host.go).

func (h viewsHost) InfoTagFailure(err error) string { return infotag.Failure(err) }

func (h viewsHost) ModelPaused(err error) (paused, quota bool) { return modelPaused(err) }

func (h viewsHost) ViewActionRetryable(l i18n.Lang, err error) (bool, string) {
	return viewActionRetryable(l, err)
}

// viewErrors and ackViewErrors are the views' ViewErrors and AckViewErrors (views/view_errors.go): the view errors
// Context tells a conversation's next message, and their ack once it is delivered.
func (s *Service) viewErrors(ctx context.Context, p ContextParams) (string, []assistantwire.ViewErrorReceipt) {
	return s.viewsComp().ViewErrors(ctx, p)
}

func (s *Service) ackViewErrors(ctx context.Context, p ContextParams) {
	s.viewsComp().AckViewErrors(ctx, p)
}

// mainChat is the main conversation and the computer it is routed to, as the settings name them.
func (s *Service) mainChat(ctx context.Context) (machine, session string) {
	cfg := s.settings(ctx)
	return cfg.mainRouteMachine(), cfg.Main
}

// zoneName is the user's time zone by the settings' name ("" while it is not known).
func (s *Service) zoneName(ctx context.Context) string { return s.settings(ctx).Timezone }

// dashboardsSetting: the owner turned Dashboards on (Settings › Assistant, `dashboards`; off until then).
func (s *Service) dashboardsSetting(ctx context.Context) bool {
	on := s.settings(ctx).Dashboards
	return on != nil && *on
}

// denyMainRead: space's track keeps its conversations' pages from the main conversation (TrackPolicy.DenyMainRead).
func (s *Service) denyMainRead(ctx context.Context, space string) bool {
	return s.trackPolicy(ctx, space).DenyMainRead
}

// exitRedacts: text leaving conversation sid of space is redacted on the way out (exitPolicy's Redact).
func (s *Service) exitRedacts(ctx context.Context, text, sid, space string) bool {
	return s.exitPolicy(ctx, text, sid, space).Redact
}

// pushPageAlert pushes a watch page's alert, tagged as the card ledger's page_alert (views/pages_alert.go).
func (s *Service) pushPageAlert(ctx context.Context, n Notification) {
	s.push(withCard(ctx, cardPageAlert), n)
}

// ownerWordsProgress is the owner's-words progress card's port (ownerwords/progress), whose form a view action may be.
func (s *Service) ownerWordsProgress() modapi.OwnerWordsProgressPort {
	return s.moduleRuntime.Current().Kernel().OwnerWordsProgress()
}

// timelineImportancePurposeModel is the model the timeline's importance judge runs on (its purpose's).
func (s *Service) timelineImportancePurposeModel() *ai.Client {
	return s.models().PurposeModel(models.PurposeTimelineImportance)
}

// timelineImportanceFingerprint is the timeline importance purpose's model fingerprint (judgments are cached by it).
func (s *Service) timelineImportanceFingerprint(ctx context.Context) (string, error) {
	return s.models().ModelFingerprint(ctx, models.PurposeTimelineImportance)
}

// viewActionRetryable reports whether a failed view-action send was refused before anything was typed and should stay
// pending for retry, together with the localized waiting reason shown on the card.
func viewActionRetryable(lang i18n.Lang, err error) (bool, string) {
	if err == nil {
		return false, ""
	}
	if errors.Is(err, apierr.ErrOffline) || errors.Is(err, ErrNoDevice) {
		return true, i18n.T(lang, "assistant-view_actions.waiting_machine")
	}
	code, coded := relayErrCode(err)
	if !coded {
		return false, ""
	}
	switch code {
	case assistantwire.CodeConversationBusy, "adapter_busy":
		if undeliveredbg.ErrReason(err) == logicalSwitchingReason {
			return true, i18n.T(lang, "assistant-undelivered.switch_pending")
		}
		if blocker, tasks, count := undeliveredbg.ErrBackgroundTasks(err); blocker == proto.UndeliveredBlockerBackgroundTasks {
			return true, undeliveredbg.BackgroundTasksReason(lang, tasks, count, time.Now().UTC())
		}
		return true, i18n.T(lang, "assistant-undelivered.busy")
	case assistantwire.CodeConversationCompacting:
		return true, i18n.T(lang, "assistant-undelivered.compacting")
	case assistantwire.CodeUndeliveredAhead:
		return true, i18n.T(lang, "assistant-undelivered.behind")
	case CodeMachineOffline, assistantwire.CodeNoDevice, devicewire.CodeNodeReconnecting, "node_restarting", "runtime_away", "handover":
		return true, i18n.T(lang, "assistant-view_actions.waiting_machine")
	default:
		return false, ""
	}
}

// ---- the timeline's importance: its switch and what it reads of a conversation's history ----

const (
	timelineImportanceReadPages = 10
	timelineImportanceReadLimit = 200
)

func (s *Service) timelineHighlightsEnabled(ctx context.Context) bool {
	v, _ := s.settingsLastGood(ctx)
	return v.on(featurechannel.FeatureTimelineHighlights())
}

func (s *Service) isTimelineImportanceEligible(ctx context.Context, machine, sid string) bool {
	if machine == "" || sid == "" {
		return false
	}
	if sess, ok := s.decoratedSession(machine, sid); ok {
		return sess.Assistant && !sess.Starting
	}
	if sess, ok := s.session(ctx, machine, sid); ok {
		return sess.Assistant && !sess.Starting
	}
	if lst, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		if c, err := lst.LogicalConversation(ctx, machine, sid); err == nil && c != nil && !c.Deleted {
			return true
		}
	}
	return false
}

type timelineLiveItemsParams struct {
	Session    wireids.SessionID `json:"session_id"`
	Turns      int               `json:"turns"`
	LazyImages bool              `json:"lazy_images"`
}

type timelineLiveItemsReply struct {
	History string       `json:"history"`
	Items   []proto.Item `json:"items"`
}

func (s *Service) readTimelineImportanceItems(ctx context.Context, machine, sid, wantHistory string, wantTurns int, allowLiveFallback bool) (string, []proto.Item, bool) {
	if lst, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		if c, err := lst.LogicalConversation(ctx, machine, sid); err == nil && c != nil && !c.Deleted && len(logicalhistory.VisibleSegments(c)) > 0 {
			if wantHistory != "" && c.History != wantHistory {
				return "", nil, false
			}
			items, ok := s.readLogicalTailItems(ctx, lst, c, wantTurns)
			if ok && len(items) > 0 {
				return c.History, items, true
			}
		}
	}
	if st := s.historyDB(ctx); st != nil {
		if h, err := st.ConversationHistory(ctx, machine, sid); err == nil && h != nil && h.History != "" && h.TailSeq != nil && *h.TailSeq > 0 {
			if wantHistory != "" && h.History != wantHistory {
				return "", nil, false
			}
			items, ok := readPhysicalTailItems(ctx, st, h.MachineID, h.SessionID, h.History, *h.TailSeq, wantTurns)
			if ok && len(items) > 0 {
				return h.History, items, true
			}
		}
	}
	if !allowLiveFallback {
		return "", nil, false
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var res timelineLiveItemsReply
	if err := s.call(cctx, machine, DeviceSessionItems, timelineLiveItemsParams{
		Session:    wireids.SessionID(sid),
		Turns:      max(wantTurns, 3),
		LazyImages: true,
	}, &res); err != nil {
		return "", nil, false
	}
	if res.History == "" || (wantHistory != "" && res.History != wantHistory) {
		return "", nil, false
	}
	return res.History, res.Items, len(res.Items) > 0
}

func (s *Service) readLogicalTailItems(ctx context.Context, st logicalhistory.LogicalConversationStore, c *db.LogicalConversation, wantTurns int) ([]proto.Item, bool) {
	var chunks [][]proto.Item
	var before *int
	turnsSeen := 0
	for pageIdx := 0; pageIdx < timelineImportanceReadPages; pageIdx++ {
		page, err := s.logicalHistory().Page(ctx, st, c, historyParams{
			SessionID:  c.SessionID,
			Before:     before,
			Limit:      timelineImportanceReadLimit,
			LazyImages: true,
		})
		if err != nil || len(page.Items) == 0 {
			break
		}
		chunks = append(chunks, page.Items)
		turnsSeen += countGenuineUserTurns(page.Items)
		if page.HasMore == nil || !*page.HasMore || turnsSeen >= wantTurns {
			break
		}
		firstSeq := page.Items[0].Seq
		if firstSeq <= 1 || (before != nil && firstSeq >= *before) {
			break
		}
		next := firstSeq
		before = &next
	}
	if len(chunks) == 0 {
		return nil, false
	}
	slices.Reverse(chunks)
	total := 0
	for _, ch := range chunks {
		total += len(ch)
	}
	all := make([]proto.Item, 0, total)
	for _, ch := range chunks {
		all = append(all, ch...)
	}
	return all, true
}

func readPhysicalTailItems(ctx context.Context, st conversationHistoryStore, machine, sid, history string, tailSeq, wantTurns int) ([]proto.Item, bool) {
	var chunks [][]proto.Item
	through := tailSeq
	turnsSeen := 0
	for pageIdx := 0; pageIdx < timelineImportanceReadPages && through > 0; pageIdx++ {
		rows, err := st.ConversationItems(ctx, machine, sid, history, 0, through, timelineImportanceReadLimit, true)
		if err != nil || len(rows) == 0 {
			break
		}
		chunk := make([]proto.Item, 0, len(rows))
		for _, row := range rows {
			chunk = append(chunk, row.Item)
		}
		chunks = append(chunks, chunk)
		turnsSeen += countGenuineUserTurns(chunk)
		firstSeq := chunk[0].Seq
		if len(rows) < timelineImportanceReadLimit || firstSeq <= 1 || turnsSeen >= wantTurns {
			break
		}
		through = firstSeq - 1
	}
	if len(chunks) == 0 {
		return nil, false
	}
	slices.Reverse(chunks)
	total := 0
	for _, ch := range chunks {
		total += len(ch)
	}
	all := make([]proto.Item, 0, total)
	for _, ch := range chunks {
		all = append(all, ch...)
	}
	return all, true
}

func countGenuineUserTurns(items []proto.Item) int {
	positions := transcript.UserInputPositionsWithHighlights(items, true, nil, nil)
	n := 0
	for _, p := range positions {
		if p.Origin == "" {
			n++
		}
	}
	return n
}

// ---- the timeline's highlights: the fleet's pending cards, the open task plans and the history's item metadata ----

func (s *Service) pendingInteractionsForSession(machine, session string) []proto.Interaction {
	s.fleet.mu.Lock()
	raw := make([]proto.Interaction, 0, len(s.fleet.interactions))
	for _, p := range s.fleet.interactions {
		if p == nil || p.claimed || p.graceEnded || p.expired || p.route != nil {
			continue
		}
		ix := p.displayInteraction()
		if ix.MachineID != machine || ix.SessionID != session {
			continue
		}
		raw = append(raw, ix)
	}
	s.fleet.mu.Unlock()

	reviewCards, _ := s.sessionReviewInteractions(context.Background())
	reviewCurrent := make(map[string]bool, len(reviewCards))
	for _, ix := range reviewCards {
		reviewCurrent[ix.ID] = true
	}

	seen := make(map[string]bool, len(raw)+len(reviewCards))
	var out []proto.Interaction
	add := func(ix proto.Interaction) {
		if seen[ix.ID] {
			return
		}
		seen[ix.ID] = true
		if ix.MachineID != machine || ix.SessionID != session {
			return
		}
		if ix.FoldedUnder != "" || ix.FoldedSide != "" || ix.MirrorOf != "" {
			return
		}
		if ix.Delegating || isInternalAskUser(ix) || s.interactionEndedFor(ix) {
			return
		}
		if enriched := s.withTask(ix); enriched.FoldedUnder != "" || enriched.FoldedSide != "" {
			return
		}
		switch ix.Kind {
		case proto.IxQuestion, proto.IxPlan, proto.IxPermission, proto.IxScreen, proto.IxElicitation:
			out = append(out, ix)
		}
	}
	for _, ix := range raw {
		if ix.ToolName == sessionReviewTool && !reviewCurrent[ix.ID] {
			continue
		}
		add(ix)
	}
	for _, ix := range reviewCards {
		add(ix)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func isInternalAskUser(ix proto.Interaction) bool {
	if ix.ToolName != "ask_user" || len(ix.ToolInput) == 0 {
		return false
	}
	var rights struct {
		DecisionScope string `json:"decision_scope"`
	}
	return json.Unmarshal(ix.ToolInput, &rights) == nil && rights.DecisionScope == "internal"
}

type highlightItemMetaStore interface {
	ConversationItemMeta(ctx context.Context, machine, session, history string, ids []string) (map[string]db.ConversationItemSummary, error)
}

func (s *Service) openTaskPlansForSession(ctx context.Context, session string) []time.Time {
	plans, _ := s.conversationPlans(ctx, session)
	out := make([]time.Time, 0, len(plans))
	for _, p := range plans {
		if s.planAwaitsOwnerStart(ctx, p) {
			out = append(out, p.CreatedAt)
		}
	}
	return out
}

// openPlanIDsForSession projects the owner-start-waiting plan ids for the background fold's active set, so a
// task_plan receipt naming one stays protected. The machine argument matches the history callback shape.
func (s *Service) openPlanIDsForSession(ctx context.Context, _ string, session string) []string {
	plans, _ := s.conversationPlans(ctx, session)
	out := make([]string, 0, len(plans))
	for _, p := range plans {
		if p != nil && p.ID != "" && s.planAwaitsOwnerStart(ctx, p) {
			out = append(out, p.ID)
		}
	}
	return out
}

// planAwaitsOwnerStart reports whether a task plan is genuinely waiting for the owner to tap Start
// rather than already started, automatically released/admitting, worker-scoped, dismissed, or covered.
func (s *Service) planAwaitsOwnerStart(ctx context.Context, p *TaskPlan) bool {
	if p == nil || p.State != planOpen {
		return false
	}
	if len(p.Tasks) == 0 {
		return true
	}
	var active []PlanTask
	for _, task := range p.Tasks {
		if task.Skipped || task.CoveredBy != nil {
			continue
		}
		if task.TodoID != "" || task.OwnerStarted || task.automaticStartFailed || task.Parent != "" {
			return false
		}
		active = append(active, task)
	}
	if len(active) == 0 {
		return false
	}
	orchestrates := s.supervisionRoleOf(ctx, p.Conversation).IsLeader() || (s.isMain(ctx, p.Conversation) && !s.mainPlansWait)
	if !orchestrates {
		return true
	}
	if s.selfPolicy(ctx, p.Conversation).ConfirmOutbound {
		return true
	}
	// In a supervisor conversation (Main or a direction lead), a plan only waits for the owner when at
	// least one active task carries an owner gate (outbound confirmation, owner step, request gate,
	// owner-gated continuation, sensitive memory handoff, or a legacy row lacking ConfirmOutbound).
	for _, task := range active {
		if task.ConfirmOutbound == nil || *task.ConfirmOutbound || len(task.MemoryTopic) > 0 ||
			task.RequestGate != "" || task.continuationNeedsOwner(true) {
			return true
		}
	}
	return planOwnerStep(active) != ""
}

func (s *Service) loadHighlightItemMeta(ctx context.Context, machine, session, history string, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	st := s.historyDB(ctx)
	if st == nil {
		return nil
	}
	// Resolve logical conversations across their visible segments if present.
	if lst, ok := s.store().(logicalhistory.LogicalConversationStore); ok {
		if c, err := lst.LogicalConversation(ctx, machine, session); err == nil && c != nil && len(logicalhistory.VisibleSegments(c)) > 0 {
			return s.loadLogicalHighlightItemMeta(ctx, st, c, inputs, stars)
		}
	}
	return loadPhysicalHighlightItemMeta(ctx, st, machine, session, history, collectMetaIDs(inputs, stars))
}

func (s *Service) loadLogicalHighlightItemMeta(ctx context.Context, st conversationHistoryStore, c *db.LogicalConversation, inputs []proto.UserInputPosition, stars []saved.Star) map[string]db.ConversationItemSummary {
	ids := collectMetaIDs(inputs, stars)
	if len(ids) == 0 {
		return nil
	}
	out := map[string]db.ConversationItemSummary{}
	for _, seg := range logicalhistory.HistorySegments(c, false) {
		var segIDs []string
		rawToPublic := map[string]string{}
		for _, id := range ids {
			if itemID, ok := seg.SourceItemID(id); ok {
				segIDs = append(segIDs, itemID)
				rawToPublic[itemID] = id
			}
		}
		if len(segIDs) == 0 {
			continue
		}
		found := loadPhysicalHighlightItemMeta(ctx, st, seg.MachineID, seg.SessionID, "", segIDs)
		for rawID, summary := range found {
			pubSeq, err := logread.Seq(seg, summary.Seq)
			if err != nil {
				continue
			}
			summary.Seq = pubSeq
			out[rawToPublic[rawID]] = summary
		}
	}
	return out
}

func loadPhysicalHighlightItemMeta(ctx context.Context, st conversationHistoryStore, machine, session, history string, ids []string) map[string]db.ConversationItemSummary {
	if len(ids) == 0 {
		return nil
	}
	if history == "" {
		h, err := st.ConversationHistory(ctx, machine, session)
		if err != nil || h == nil || h.History == "" {
			return nil
		}
		history = h.History
	}
	if ms, ok := st.(highlightItemMetaStore); ok {
		if m, err := ms.ConversationItemMeta(ctx, machine, session, history, ids); err == nil {
			return m
		}
	}
	// Fallback for lightweight in-memory stores in unit tests.
	out := make(map[string]db.ConversationItemSummary, len(ids))
	for _, id := range ids {
		row, err := st.ConversationItem(ctx, machine, session, history, id)
		if err == nil && row != nil {
			out[id] = db.ConversationItemSummary{
				Seq:               row.Item.Seq,
				TS:                row.Item.TS,
				SourceFingerprint: row.Item.SourceFingerprint,
			}
		}
	}
	return out
}

func collectMetaIDs(inputs []proto.UserInputPosition, stars []saved.Star) []string {
	seen := make(map[string]bool, len(inputs)+len(stars))
	out := make([]string, 0, len(inputs)+len(stars))
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, pos := range inputs {
		add(pos.ID)
	}
	for _, star := range stars {
		add(star.Item)
	}
	return out
}
