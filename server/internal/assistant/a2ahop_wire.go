package assistant

// This file is the root-side bridge for the stateful A2A hop engine living in
// internal/assistant/a2ahop (issue #34788 Stage 2, A2A-1).
//
// The four former root files a2a.go, a2a_delivery.go, a2a_wake.go and
// a2a_inturn.go moved their stateful delivery/wake/in-turn core into a2ahop.
// Root keeps the durable relay book, the Service and its staying HTTP/tool
// adapters. The pieces below reconnect the two sides without moving the shared
// relay lock/CAS state out of the root package:
//
//   - historical root names are aliases of the a2ahop types, so every staying
//     caller and white-box test keeps its type identity;
//   - errA2A* variables share identity with the a2ahop sentinels;
//   - a2aHopDeps implements a2ahop.Deps over *Service, with the relay
//     book/hop bodies (which must stay single-writer with conversations.go);
//   - the remaining package-level pure helpers are thin delegators.

import (
	"context"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- Type bridges ---------------------------------------------------------
//
// These aliases make the moved engine types the same types the rest of the
// root package has always named. Because they are aliases, root must not
// declare methods on them; the moved methods live as exported a2ahop methods.

type (
	a2aRef          = a2ahop.Ref
	a2aEvent        = a2ahop.Event
	a2aTask         = a2ahop.Task
	a2aBody         = a2ahop.Body
	a2aLaunch       = a2ahop.Launch
	a2aCaller       = a2ahop.Caller
	a2aSendMeta     = a2ahop.SendMeta
	a2aSendOpts     = a2ahop.SendOpts
	a2aStore        = a2ahop.Store
	inTurnNote      = a2ahop.Note
	a2aWakeBook     = a2ahop.WakeBook
	wakeInTurnClaim = a2ahop.WakeInTurnClaim
	claimedWakeCard = a2ahop.ClaimedWakeCard
)

// ---- Error bridges (identity shared with the engine) ----------------------

var (
	errA2AUnavailable    = a2ahop.ErrA2AUnavailable
	errA2ANotFound       = a2ahop.ErrA2ANotFound
	errA2AConflict       = a2ahop.ErrA2AConflict
	errA2ACancel         = a2ahop.ErrA2ACancel
	errA2AInvalid        = a2ahop.ErrA2AInvalid
	errA2ADuplicate      = a2ahop.ErrA2ADuplicate
	errA2ATrackDir       = a2ahop.ErrA2ATrackDir
	errA2ALaunchDisabled = a2ahop.ErrA2ALaunchDisabled
)

// ---- Constant bridges -----------------------------------------------------
//
// The wire values are protocol-stable strings; redeclaring them here keeps the
// historical root names available to staying adapters and tests. The engine
// owns the same literals in its own package.

const (
	a2aSubmitted = "submitted"
	a2aWorking   = "working"
	a2aInput     = "input_required"
	a2aAuth      = "auth_required"
	a2aComplete  = "completed"
	a2aFailed    = "failed"
	a2aCanceled  = "canceled"

	a2aQueued    = relaypriority.A2AQueued
	a2aSending   = relaypriority.A2ASending
	a2aDelivered = relaypriority.A2ADelivered
	a2aUncertain = relaypriority.A2AUncertain
	a2aExpired   = "unconfirmed"
	a2aDiscarded = "discarded"

	a2aMaxText   = 12000
	a2aMaxEvents = 96

	a2aConfirmFor = 10 * time.Minute
)

const (
	a2aComputerOfflineWaitingReason  = relaypriority.ComputerOfflineWaitingReason
	a2aNonAssistantOfflineReason     = relaypriority.NonAssistantOfflineReason
	a2aAssistantStoppedWaitingReason = relaypriority.AssistantStoppedWaitingReason
	a2aSessionStoppedWaitingReason   = relaypriority.SessionStoppedWaitingReason
	a2aOwnerTurnWaitingReason        = relaypriority.OwnerTurnWaitingReason
	a2aWakingWaitingReason           = relaypriority.WakingWaitingReason
	a2aWakeCoalescedWaitingReason    = relaypriority.WakeCoalescedWaitingReason
	a2aTurnInterruptedWaitingReason  = relaypriority.TurnInterruptedWaitingReason
	a2aWakeModelWaitingReason        = relaypriority.WakeModelWaitingReason
)

// Wake timing windows are read-only after construction; the engine's own
// constants are the single source, and these names preserve root call sites.
const (
	a2aWakeCoalesceWindow = a2ahop.WakeCoalesceWindow
	a2aWakeRateWindow     = a2ahop.WakeRateWindow
	a2aWakeTargetMax      = a2ahop.WakeTargetMax
)

// ---- relayMsg <-> a2ahop.Conv projection ---------------------------------

// toHopConv projects a root relay message into the engine's neutral shape.
// Raw retains the original value so queue/deliver/restore calls preserve the
// unexported laterID and exact identity.
func toHopConv(m relayMsg) a2ahop.Conv {
	// A nil concrete pointer must stay a nil interface: assigning it straight
	// into an `any` projection field boxes a non-nil interface carrying a nil
	// pointer, which makes engine nil checks such as readyInTurn's Quote == nil
	// misclassify ordinary relays as quoted ones.
	var quote any
	if m.Quote != nil {
		quote = m.Quote
	}
	var chat any
	if m.Chat != nil {
		chat = m.Chat
	}
	return a2ahop.Conv{
		Raw:                  m,
		OnceID:               m.OnceID,
		TodoDeliveryID:       m.TodoDeliveryID,
		Signals:              m.Signals,
		From:                 m.From,
		FromTitle:            m.FromTitle,
		Tool:                 m.Tool,
		Text:                 m.Text,
		Hop:                  m.Hop,
		At:                   m.At,
		Withdrawn:            m.Withdrawn,
		DoubtedAt:            m.DoubtedAt,
		State:                m.State,
		ReportKind:           m.ReportKind,
		Key:                  m.Key,
		Title:                m.Title,
		Card:                 m.Card,
		CardCreatedAt:        m.CardCreatedAt,
		CardRouted:           m.CardRouted,
		CardRetried:          m.CardRetried,
		CardQuestion:         m.CardQuestion,
		CardAnswer:           m.CardAnswer,
		Internal:             m.Internal,
		Urgent:               m.Urgent,
		Interject:            m.Interject,
		InterruptAttempted:   m.InterruptAttempted,
		QueuedAt:             m.QueuedAt,
		Depth:                m.Depth,
		DecisionAt:           m.DecisionAt,
		Owner:                m.Owner,
		Private:              m.Private,
		Continuation:         m.Continuation,
		ContinuationDigest:   m.ContinuationDigest,
		ApprovalResultMarker: m.ApprovalResultMarker,
		Answer:               m.Answer,
		Due:                  m.Due,
		TriedAt:              m.TriedAt,
		Looks:                m.Looks,
		LookAfter:            m.LookAfter,
		ConfirmFails:         m.ConfirmFails,
		DeliveryQueued:       m.DeliveryQueued,
		Quote:                quote,
		Chat:                 chat,
		Handover:             m.Handover,
		Answers:              m.Answers,
		DeferredWake:         m.DeferredWake,
		NoWake:               m.NoWake,
		WakeAt:               m.WakeAt,
		LookBy:               m.LookBy,
		LookByTold:           m.LookByTold,
		Priority:             m.Priority,
		QueueAlerted:         m.QueueAlerted,
		FoldCount:            m.FoldCount, ContentTaint: m.ContentTaint,
	}
}

// fromHopConv recovers the root relay message, preferring the Raw identity
// retained by toHopConv. Convs constructed inside the engine without Raw are
// rebuilt field by field.
func fromHopConv(c a2ahop.Conv) relayMsg {
	switch r := c.Raw.(type) {
	case relayMsg:
		return r
	case *relayMsg:
		if r != nil {
			return *r
		}
	}
	return relayMsg{
		OnceID:               c.OnceID,
		TodoDeliveryID:       c.TodoDeliveryID,
		Signals:              c.Signals,
		From:                 c.From,
		FromTitle:            c.FromTitle,
		Tool:                 c.Tool,
		Text:                 c.Text,
		Hop:                  c.Hop,
		At:                   c.At,
		Withdrawn:            c.Withdrawn,
		DoubtedAt:            c.DoubtedAt,
		State:                c.State,
		ReportKind:           c.ReportKind,
		Key:                  c.Key,
		Title:                c.Title,
		Card:                 c.Card,
		CardCreatedAt:        c.CardCreatedAt,
		CardRouted:           c.CardRouted,
		CardRetried:          c.CardRetried,
		CardQuestion:         c.CardQuestion,
		CardAnswer:           c.CardAnswer,
		Internal:             c.Internal,
		Urgent:               c.Urgent,
		Interject:            c.Interject,
		InterruptAttempted:   c.InterruptAttempted,
		QueuedAt:             c.QueuedAt,
		Depth:                c.Depth,
		DecisionAt:           c.DecisionAt,
		Owner:                c.Owner,
		Private:              c.Private,
		Continuation:         c.Continuation,
		ContinuationDigest:   c.ContinuationDigest,
		ApprovalResultMarker: c.ApprovalResultMarker,
		Answer:               c.Answer,
		Due:                  c.Due,
		TriedAt:              c.TriedAt,
		Looks:                c.Looks,
		LookAfter:            c.LookAfter,
		ConfirmFails:         c.ConfirmFails,
		DeliveryQueued:       c.DeliveryQueued,
		Quote:                relayRequestFromAny(c.Quote),
		Chat:                 chatReplyFromAny(c.Chat),
		Handover:             c.Handover,
		Answers:              c.Answers,
		DeferredWake:         c.DeferredWake,
		NoWake:               c.NoWake,
		WakeAt:               c.WakeAt,
		LookBy:               c.LookBy,
		LookByTold:           c.LookByTold,
		Priority:             c.Priority,
		QueueAlerted:         c.QueueAlerted,
		FoldCount:            c.FoldCount, ContentTaint: c.ContentTaint,
	}
}

func relayRequestFromAny(v any) *relayRequest {
	if q, ok := v.(*relayRequest); ok {
		return q
	}
	return nil
}

func chatReplyFromAny(v any) *chatReply {
	if c, ok := v.(*chatReply); ok {
		return c
	}
	return nil
}

// ---- Deps adapter ---------------------------------------------------------

// a2aHopDeps implements a2ahop.Deps over the root Service. The platform base
// and session lookup are embedded as interfaces (never *Service, which would
// promote the whole Service method set and force the compiler to emit thousands
// of wrappers). All A2A-specific capabilities are explicit narrow forwards.
type a2aHopDeps struct {
	platform.Base
	platform.SessionLookup
	s *Service
}

func newA2AHopDeps(s *Service) a2ahop.Deps {
	return &a2aHopDeps{Base: s, SessionLookup: s, s: s}
}

func (d *a2aHopDeps) Settings(ctx context.Context) a2ahop.SettingsView {
	st := d.s.settings(ctx)
	return a2ahop.SettingsView{
		Main:                      st.Main,
		OrchestrationPolicy:       st.OrchestrationPolicy,
		RelayNoInterruptOwnerTurn: st.RelayNoInterruptOwnerTurn,
	}
}

func (d *a2aHopDeps) TrackPolicy(ctx context.Context, space string) a2ahop.TrackPolicyView {
	p := d.s.trackPolicy(ctx, space)
	return a2ahop.TrackPolicyView{ConfirmOutbound: p.ConfirmOutbound, DenyMainRead: p.DenyMainRead}
}

func (d *a2aHopDeps) SpaceTrack(ctx context.Context, slug string) (a2ahop.TrackInfo, bool) {
	te, ok := d.s.spaceTrack(ctx, slug)
	return a2ahop.TrackInfo{DirName: te.DirName, Config: te.Config}, ok
}

func (d *a2aHopDeps) ComputerState(machine string) a2ahop.ComputerStateView {
	return a2ahop.ComputerStateView{State: d.s.computerState(machine).state}
}

func (d *a2aHopDeps) WorkdirCatalog(ctx context.Context, dev a2ahop.Device) spaceprofileadapt.Catalog {
	return workdirCatalog(dev, d.s.tracks(ctx))
}

func (d *a2aHopDeps) AssistantConversation(ctx context.Context, id string) (proto.Session, error) {
	return d.s.assistantConversation(ctx, id)
}

func (d *a2aHopDeps) Models() *models.Component { return d.s.models() }

func (d *a2aHopDeps) MachineByName(ctx context.Context, id string) (a2ahop.Device, bool) {
	return d.s.machineByName(ctx, id)
}

func (d *a2aHopDeps) MachineKnown(ctx context.Context, machine string) bool {
	if d.s.devs != nil {
		return d.s.devs.Has(machine)
	}
	dev, ok := d.s.machineByName(ctx, machine)
	return ok && dev.ID == machine
}

func (d *a2aHopDeps) LogicalExecutionMachine(ctx context.Context, machine, session string) string {
	return d.s.logicalExecutionMachine(ctx, machine, session)
}

func (d *a2aHopDeps) FleetOn() bool { return d.s.fleetOn() }

func (d *a2aHopDeps) SessionNow(ctx context.Context, machine, session string) (proto.Session, bool, error) {
	return d.s.sessionNow(ctx, machine, session)
}

func (d *a2aHopDeps) LogicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return d.s.logicalPickConversation(ctx, machine, session)
}

// PhysicalDevices sources the logicalhistory component's device port. The
// #35687 logical-history convergence moved the former Service.physicalDevices
// accessor behind logicalHistory(); the engine only needs the dynamic value
// for the mcpWaitNotifier assertion and the in-turn Signal sink.
func (d *a2aHopDeps) PhysicalDevices() any { return d.s.logicalHistory().PhysicalDevices() }

func (d *a2aHopDeps) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	return d.s.guestOf(ctx, machine, session)
}

func (d *a2aHopDeps) SelfSpace(ctx context.Context, self string) (string, bool) {
	return d.s.selfSpace(ctx, self)
}

func (d *a2aHopDeps) NodeExecutable(ctx context.Context, machine string) string {
	return d.s.nodeExecutable(ctx, machine)
}

func (d *a2aHopDeps) IsA2ASubagent(ctx context.Context, ref a2ahop.Ref) bool {
	return d.s.isA2ASubagent(ctx, ref)
}

func (d *a2aHopDeps) ArchivedRow(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
	return d.s.archivedRow(ctx, machine, sid)
}

func (d *a2aHopDeps) DeletedConversation(ctx context.Context, machine, id string) (a2ahop.DeletedConvView, bool, error) {
	dc, ok, err := d.s.deletedConversation(ctx, machine, id)
	return a2ahop.DeletedConvView{Hidden: dc.Hidden}, ok, err
}

func (d *a2aHopDeps) ConversationAvailable(ctx context.Context, machine, id string) error {
	return d.s.conversationAvailable(ctx, machine, id)
}

func (d *a2aHopDeps) HiddenByDirectory(machine string, sess proto.Session) bool {
	return d.s.hiddenByDirectory(machine, sess)
}

func (d *a2aHopDeps) IsArchived(id string) bool { return d.s.isArchived(id) }

func (d *a2aHopDeps) IsBackground(ctx context.Context, id string) bool {
	return d.s.isBackground(ctx, id)
}

func (d *a2aHopDeps) ConversationModelPurpose(ctx context.Context, machine, sid string) string {
	return d.s.conversationModelPurpose(ctx, machine, sid)
}

func (d *a2aHopDeps) ProbeUnlistedSession(ctx context.Context, machine, id string, matchPrefix bool) a2ahop.SessionPresenceView {
	p := d.s.probeUnlistedSession(ctx, machine, id, matchPrefix)
	return a2ahop.SessionPresenceView{Listed: p.listed, Absent: p.absent}
}

func (d *a2aHopDeps) PendingInteractionsForSession(machine, session string) []proto.Interaction {
	return d.s.pendingInteractionsForSession(machine, session)
}

func (d *a2aHopDeps) MachinePending(ctx context.Context, machine string) bool {
	return d.s.machinePending(ctx, machine)
}

func (d *a2aHopDeps) JustMeNow(machine, session string) bool {
	return d.s.justMeNow(machine, session)
}

func (d *a2aHopDeps) IsAssistantRow(c proto.Session) bool { return d.s.isAssistantRow(c) }

func (d *a2aHopDeps) IsAside(ctx context.Context, id string) bool { return d.s.isAside(ctx, id) }

func (d *a2aHopDeps) OutwardReader(ctx context.Context, machine, session string) bool {
	return d.s.outwardReader(ctx, machine, session)
}

func (d *a2aHopDeps) AssistantCaller(ctx context.Context, machine, session string) bool {
	return d.s.assistantCaller(ctx, machine, session)
}

func (d *a2aHopDeps) ListedAssistant(machine, session string) bool {
	return d.s.listedAssistant(machine, session)
}

func (d *a2aHopDeps) IsShadowedAssistant(ctx context.Context, machine, sid string) bool {
	return d.s.isShadowedAssistant(d.s.settings(ctx), machine, sid)
}

func (d *a2aHopDeps) SessionSpacePolicyBlocked(ctx context.Context, hintMachine, sid string) bool {
	return d.s.sessionSpacePolicyBlocked(ctx, hintMachine, sid)
}

func (d *a2aHopDeps) QuoteWords(ctx context.Context, quote any) any {
	var qr *relayRequest
	if q, ok := quote.(*relayRequest); ok {
		qr = q
	}
	return d.s.quoteWords(ctx, qr)
}

func (d *a2aHopDeps) RelayText(m a2ahop.Conv, words any) string {
	w, _ := words.(quoteWords)
	return relayText(fromHopConv(m), w)
}

func (d *a2aHopDeps) CardShownInTurnWithPrev(to, id string, at time.Time, forWake bool) (time.Time, time.Time, bool) {
	return d.s.cardShownInTurnWithPrev(to, id, at, forWake)
}

func (d *a2aHopDeps) CommitCardShownInTurnWake(to, id string, at time.Time) {
	d.s.commitCardShownInTurnWake(to, id, at)
}

func (d *a2aHopDeps) UndoCardShownInTurn(to, id string, at, prevSince, prevInTurn time.Time) bool {
	return d.s.undoCardShownInTurn(to, id, at, prevSince, prevInTurn)
}

func (d *a2aHopDeps) BudgetSystemEvent(ctx context.Context, machine, session string, event a2ahop.SystemEventView) (string, error) {
	return d.s.budgetSystemEvent(ctx, machine, session, systemEvent{
		budget:       event.Budget,
		key:          event.Key,
		title:        event.Title,
		source:       event.Source,
		status:       event.Status,
		link:         event.Link,
		payload:      event.Payload,
		excerpt:      event.Excerpt,
		excerptBytes: event.ExcerptBytes,
	})
}

func (d *a2aHopDeps) PublishSessions(machine string) { d.s.publishSessions(machine) }

func (d *a2aHopDeps) PutConversationCategories(ctx context.Context, machine, sid string, params map[string]any) {
	d.s.putConversationCategories(ctx, machine, sid, params)
}

func (d *a2aHopDeps) DismissAgentSendReplyTarget(self string, ref a2ahop.SessionRef, at time.Time) {
	d.s.dismissAgentSendReplyTarget(self, ref, at)
}

func (d *a2aHopDeps) NotifyMCPChanges() { d.s.mcpChanges.Notify() }

func (d *a2aHopDeps) CredentialRevoked(ctx context.Context, id string) (bool, error) {
	return d.s.hub.CredentialRevoked(ctx, id)
}

func (d *a2aHopDeps) ManagerID() string { return d.s.id }

func (d *a2aHopDeps) AdoptedTaskEntry(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff {
	return d.s.adoptedTaskEntry(ctx, machine, c)
}

func (d *a2aHopDeps) StartResolved(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody a2ahop.CustodyMeta) (proto.Session, error) {
	return d.s.startResolved(ctx, r, params, launchCustodyMeta{
		ParentKind:    custody.ParentKind,
		ParentMachine: custody.ParentMachine,
		ParentSession: custody.ParentSession,
		Origin:        custody.Origin,
		A2ATaskID:     custody.A2ATaskID,
		TodoID:        custody.TodoID,
	})
}

func (d *a2aHopDeps) PrepareSpace(ctx context.Context, machine, space string) (string, error) {
	return d.s.prepareSpace(ctx, machine, space)
}

func (d *a2aHopDeps) AgentWorkdirBlocked(ctx context.Context, m a2ahop.Device, cwd string) bool {
	return d.s.agentWorkdirBlocked(ctx, m, cwd)
}

func (d *a2aHopDeps) CallerCwd(ctx context.Context, machine, session string) string {
	return d.s.callerCwd(ctx, machine, session)
}

func (d *a2aHopDeps) CallerCapabilityCeiling(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string) {
	return d.s.callerCapabilityCeiling(ctx, machine, sessionID, assistantEntry...)
}

func (d *a2aHopDeps) CheckDispatchCapacity(ctx context.Context, from a2ahop.Ref, now time.Time, surface string) error {
	return d.s.checkDispatchCapacity(ctx, from, now, surface)
}
func (d *a2aHopDeps) AdmitA2ALaunchBudget(ctx context.Context, from a2ahop.Ref, taskID string) error {
	return budgetRuntime(d.s).ReserveDispatch(ctx, from.Machine, from.Session, taskID)
}
func (d *a2aHopDeps) AdmitA2AStopLoss(ctx context.Context, from, to a2ahop.Ref, launcher, model string) error {
	var callerTodo string
	if from.Session != "" {
		if t, ok := d.s.taskOf(ctx, from.Machine, from.Session); ok {
			callerTodo = t.ID
		}
	}
	if err := checkStopLossStart(d.s, ctx, callerTodo, to.Machine, launcher, model); err != nil {
		return err
	}
	if to.Session != "" {
		if t, ok := d.s.taskOf(ctx, to.Machine, to.Session); ok && t.ID != "" && t.ID != callerTodo {
			return checkStopLossStart(d.s, ctx, t.ID, to.Machine, launcher, model)
		}
	}
	return nil
}
func (d *a2aHopDeps) PropagateA2ATaint(ctx context.Context, from a2ahop.Ref, extra *proto.ContentTaint, text string, sessionScoped bool) *proto.ContentTaint {
	return d.s.autonomyEngine().PropagateTaint(ctx, d.s.canonical(from.Machine), from.Session, extra, text, nil, "", sessionScoped, time.Now())
}
func (d *a2aHopDeps) RecordSessionContentTaint(machine, session string, ct *proto.ContentTaint) {
	d.s.autonomyEngine().SetSessionContentTaint(d.s.canonical(machine), session, ct, time.Now())
}

func (d *a2aHopDeps) DispatchAdmitLock()   { d.s.dispatch.admit.Lock() }
func (d *a2aHopDeps) DispatchAdmitUnlock() { d.s.dispatch.admit.Unlock() }

func (d *a2aHopDeps) AgentStartListTimeout() time.Duration { return agentStartListTimeout }

func (d *a2aHopDeps) StartResultUnknown(err error) bool { return startResultUnknown(err) }
func (d *a2aHopDeps) SendUnknown(err error) bool        { return sendUnknown(err) }

func (d *a2aHopDeps) RecordA2ASubagent(t *a2ahop.Task) { d.s.recordA2ASubagent(t) }
func (d *a2aHopDeps) ForgetA2ASubagent(taskID string)  { d.s.forgetA2ASubagent(taskID) }

func (d *a2aHopDeps) A2ACanSendMessage(ctx context.Context, from, to a2ahop.Ref, text string) error {
	return d.s.a2aCanSendMessage(ctx, from, to, text)
}

// ---- Relay book / queue port ---------------------------------------------
//
// The hop and owner-turn bodies stay here because they mutate the root
// relayBook under its own lock alongside conversations.go. They are the exact
// bodies previously in a2a_wake.go, with the verify callback crossing into the
// engine's neutral Hop shape.

func (d *a2aHopDeps) OwnerTurnActive(sessionID string, now time.Time) bool {
	s := d.s
	if sessionID == "" {
		return false
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	turn, ok := b.ownerTurns[sessionID]
	if !ok {
		return false
	}
	limits := b.timings()
	limit := turn.at.Add(limits.start)
	if turn.working {
		limit = turn.at.Add(limits.maxTurn)
	}
	if now.Before(limit) {
		return true
	}
	delete(b.ownerTurns, sessionID)
	return false
}

func (d *a2aHopDeps) CheckHop(ctx context.Context, from, to a2ahop.Ref, now time.Time, fromMain bool, maxHops int, verify a2ahop.HopVerifier) (int, bool, error) {
	s := d.s
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return 0, false, nil
	}
	hop, answer := b.hopLocked(from.Session, to.Session, now)
	if hop > maxHops && !fromMain {
		hp := b.st.Hops[from.Session]
		lastReset := b.external.Last(from.Session, now, relayHopMemory)
		b.mu.Unlock() // transcript and sender reads never run under the relay lock
		itemID, short, proven := verify(a2ahop.Hop{
			Hop: hp.Hop, At: hp.At, LastDeliveryID: hp.LastDeliveryID, From: hp.From,
		}, lastReset)
		resetAt := time.Now().UTC()
		b.mu.Lock()
		cur, exists := b.st.Hops[from.Session]
		if proven {
			// A delivery or another send may have changed the hop while we read; never clear a newer round.
			proven = s.relayLocked(ctx) && exists && cur.Hop == hp.Hop && cur.From == hp.From &&
				cur.LastDeliveryID == hp.LastDeliveryID && cur.At.Equal(hp.At) &&
				b.external.Claim(from.Session, lastReset, itemID, short, resetAt)
		}
		if !proven {
			return 0, false, fmt.Errorf(
				"%w: this would be hop %d from the user's own message (at most %d). Tell the user what you have instead",
				errA2AUnavailable, hop, maxHops,
			)
		}
		delete(b.st.Hops, from.Session)
		b.roundsFrom[from.Session] = resetAt
		s.saveRelayBestEffortLocked()
		hop, answer = 1, false
	} else if hop > maxHops {
		hop = maxHops
	}
	if n := b.a2aTurnsLocked(from.Session, to.Session, now); n > 2*relayRoundsMax {
		return 0, false, fmt.Errorf(
			"%w: these two sessions have gone back and forth more than %d times in the last %d minutes (no word from the user in between). Stop the exchange and tell the user where it stands",
			errA2AUnavailable, relayRoundsMax, int(relayRoundWindow.Minutes()),
		)
	}
	return hop, answer, nil
}

func (d *a2aHopDeps) ConsumeHopAnswer(ctx context.Context, fromSession string) {
	s := d.s
	if fromSession == "" {
		return
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return
	}
	if hp, ok := b.st.Hops[fromSession]; ok && hp.From != "" {
		hp.From = ""
		b.st.Hops[fromSession] = hp
		s.saveRelayBestEffortLocked()
	}
}

func (d *a2aHopDeps) RecordDeliveredHop(ctx context.Context, t *a2ahop.Task, e a2ahop.Event) {
	s := d.s
	if t == nil || t.Launch != nil || t.SourceSession == "" || t.TargetSession == "" || t.Hop <= 0 {
		return
	}
	fromSession, toSession := t.SourceSession, t.TargetSession
	isAnswer := t.HopAnswer
	if e.Kind != "message" {
		fromSession, toSession = t.TargetSession, t.SourceSession
		isAnswer = true
	}
	now := time.Now().UTC()
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return
	}
	if b.a2aSent == nil {
		b.a2aSent = map[[2]string][]time.Time{}
	}
	for k, ts := range b.a2aSent {
		kept := ts[:0]
		for _, at := range ts {
			if now.Sub(at) < relaySentKeep() {
				kept = append(kept, at)
			}
		}
		if len(kept) == 0 {
			delete(b.a2aSent, k)
		} else {
			b.a2aSent[k] = kept
		}
	}
	key := [2]string{fromSession, toSession}
	b.a2aSent[key] = append(b.a2aSent[key], now)

	hp := relayHop{Hop: t.Hop, At: now, From: fromSession, LastDeliveryID: a2ahop.DeliveryID(t.ID, e.Seq)}
	if isAnswer {
		hp.From = ""
		if old, ok := b.st.Hops[toSession]; ok && now.Sub(old.At) <= relayHopMemory {
			hp.From = old.From
		}
	}
	b.st.Hops[toSession] = hp
	s.saveRelayBestEffortLocked()
}

// a2aTurnsLocked counts A2A round trips under the relay lock. It stays here
// next to the other root relay-book helpers.
func (b *relayBook) a2aTurnsLocked(from, to string, now time.Time) int {
	return relaypriority.CountDirectionTurns(from, to, now, relayRoundWindow, b.roundsFrom, b.sent, b.a2aSent)
}

func (d *a2aHopDeps) TakeQueued(conversation string, durable, reserve bool, drop func(a2ahop.Conv) bool) []a2ahop.Conv {
	msgs := d.s.takeQueued(conversation, durable, reserve, func(m relayMsg) bool {
		return drop(toHopConv(m))
	})
	out := make([]a2ahop.Conv, len(msgs))
	for i, m := range msgs {
		out[i] = toHopConv(m)
	}
	return out
}

func (d *a2aHopDeps) RestoreQueued(conversation string, msgs []a2ahop.Conv) bool {
	root := make([]relayMsg, len(msgs))
	for i, c := range msgs {
		root[i] = fromHopConv(c)
	}
	return d.s.restoreQueued(conversation, root)
}

func (d *a2aHopDeps) QueuedFor(id string) int { return d.s.queuedFor(id) }

func (d *a2aHopDeps) RelayDelivered(ctx context.Context, to string, m a2ahop.Conv) {
	d.s.relayDelivered(ctx, to, fromHopConv(m))
}

func (d *a2aHopDeps) QueueFind(id string, pred func(a2ahop.Conv) bool) (a2ahop.Conv, bool) {
	b := &d.s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, m := range b.st.Queue[id] {
		c := toHopConv(m)
		if pred(c) {
			return c, true
		}
	}
	return a2ahop.Conv{}, false
}

// ---- Custom converting Service entry points ------------------------------

// holdConversationInTurn is the root call shape used by the staying relay
// fan-out; it converts the root relay message into the engine projection.
func (s *Service) holdConversationInTurn(ctx context.Context, machine, to string, msg relayMsg) {
	s.a2aHop.HoldConversationInTurn(ctx, machine, to, toHopConv(msg))
}

// deliverInTurn delivers a batch of root relay messages the engine claimed.
func (s *Service) deliverInTurn(ctx context.Context, id string, msgs []relayMsg) {
	convs := make([]a2ahop.Conv, len(msgs))
	for i, m := range msgs {
		convs[i] = toHopConv(m)
	}
	s.a2aHop.DeliverInTurn(ctx, id, convs)
}

// readyInTurn reports whether a queued conversation relay is eligible to be
// claimed now. It remains a root method because root relay callers and tests
// name it on the local relayMsg type.
func (m relayMsg) readyInTurn(now time.Time) bool {
	return m.Tool == "conversation_send" && m.Quote == nil && !m.Due.After(now) && m.TriedAt.IsZero() &&
		!m.DeliveryQueued && !m.NoWake && !m.DeferredWake && !m.Withdrawn && m.DoubtedAt.IsZero()
}

// ---- Package-level pure helper delegators ---------------------------------
//
// Historical lowercase names stay available to the staying HTTP/tool/dispatch
// adapters and white-box tests; each forwards to the exported engine function.

func decodeA2A(row *db.A2ARow, err error) (*a2aTask, error) {
	return a2ahop.DecodeA2A(row, err)
}

func a2aEarlierDeliveryPending(t *a2aTask, i int) bool {
	return a2ahop.EarlierDeliveryPending(t, i)
}

func a2aDeliveryMethod(method string) bool { return a2ahop.DeliveryMethod(method) }

func a2aDeliveryID(task string, seq int) string { return a2ahop.DeliveryID(task, seq) }

func a2aMessageSource(from a2aRef) *proto.MessageSource { return a2ahop.MessageSource(from) }

func a2aPrompt(t *a2aTask, e *a2aEvent, from a2aRef, language, executable string) string {
	return a2ahop.Prompt(t, e, from, language, executable)
}

func a2aNoDelivery(err error) bool { return a2ahop.NoDelivery(err) }

func a2aIdle(sess proto.Session) bool { return a2ahop.Idle(sess) }

func a2aEventIndex(t *a2aTask, seq int) int { return a2ahop.EventIndex(t, seq) }

func a2aResumeAllowed(sess proto.Session, allowSubagent bool) bool {
	return a2ahop.ResumeAllowed(sess, allowSubagent)
}

func a2aCheckRetry(t *a2aTask, err error, to a2aRef, contextID, text string, wake bool, launch *a2aLaunch, sendOpts ...a2aSendOpts) (*a2aTask, error) {
	return a2ahop.CheckRetry(t, err, to, contextID, text, wake, launch, sendOpts...)
}

func a2aAppendOnce(t *a2aTask, ev a2aEvent) (bool, error) { return a2ahop.AppendOnce(t, ev) }

func a2aReturn(t *a2aTask, ev a2aEvent) a2aEvent { return a2ahop.Return(t, ev) }

func a2aContinue(t *a2aTask, id, text string) (bool, error) { return a2ahop.Continue(t, id, text) }

func a2aCancel(t *a2aTask) (bool, error) { return a2ahop.Cancel(t) }

func a2aCancelReleased(t *a2aTask) (bool, error) { return a2ahop.CancelReleased(t) }

func validateA2ALaunchTarget(s *Service, ctx context.Context, cfg assistantwire.A2AConfig, caller, to a2aRef, contextID string, launch *a2aLaunch) (Device, error) {
	return a2ahop.ValidateLaunchTarget(s.a2aHop, ctx, cfg, caller, to, contextID, launch)
}
