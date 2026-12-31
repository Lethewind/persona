package assistant

// Service-facing bridge for the stateful A2A engine in internal/assistant/a2ahop. It keeps the historical root type
// names, error identities, constants and pure forwarders for the staying HTTP/tool/dispatch adapters and white-box
// tests, projects relay messages to and from the engine's neutral Conv, and supplies the typed function ports behind
// kernel/assembly's Deps adapter. The relay-book and hop closures stay in the root because they mutate the shared
// relayBook under the same lock as conversations.go; no lock crosses into the assembly package.

import (
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/a2ahop"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/spaceprofile/spaceprofileadapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"time"
)

func (s *Service) a2aConfig(ctx context.Context) assistantwire.A2AConfig {
	return s.a2aHop.A2AConfig(ctx)
}
func (s *Service) a2aStore() (a2aStore, error) { return s.a2aHop.A2AStore() }
func (s *Service) a2aMachineAllowed(ctx context.Context, cfg assistantwire.A2AConfig, machine string) bool {
	return s.a2aHop.A2AMachineAllowed(ctx, cfg, machine)
}
func (s *Service) dispatchRetry(ctx context.Context, from a2aRef, messageID string) bool {
	return s.a2aHop.DispatchRetry(ctx, from, messageID)
}
func (s *Service) a2aAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	return s.a2aHop.A2AAllowed(ctx, cfg, ref)
}
func (s *Service) a2aEndpointAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef, allowSubagent bool) bool {
	return s.a2aHop.A2AEndpointAllowed(ctx, cfg, ref, allowSubagent)
}
func (s *Service) a2aToolAllowed(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) bool {
	return s.a2aHop.A2AToolAllowed(ctx, cfg, ref)
}
func (s *Service) a2aSessionRow(ctx context.Context, ref a2aRef) (proto.Session, bool) {
	return s.a2aHop.A2ASessionRow(ctx, ref)
}
func (s *Service) a2aDecorated(row proto.Session) proto.Session { return s.a2aHop.A2ADecorated(row) }
func (s *Service) a2aSpaceOf(ctx context.Context, ref a2aRef) string {
	return s.a2aHop.A2ASpaceOf(ctx, ref)
}
func (s *Service) a2aTargetHiddenByPrivacy(ctx context.Context, from a2aRef, to a2aRef) bool {
	return s.a2aHop.A2ATargetHiddenByPrivacy(ctx, from, to)
}
func (s *Service) a2aSession(ctx context.Context, cfg assistantwire.A2AConfig, ref a2aRef) (proto.Session, error) {
	return s.a2aHop.A2ASession(ctx, cfg, ref)
}
func (s *Service) a2aSessionsOn(ctx context.Context, machine string) []proto.Session {
	return s.a2aHop.A2ASessionsOn(ctx, machine)
}
func (s *Service) a2aSave(ctx context.Context, st a2aStore, t *a2aTask) error {
	return s.a2aHop.A2ASave(ctx, st, t)
}
func (s *Service) a2aStart(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, to a2aRef, id string, contextID string, text string, wake bool, launch *a2aLaunch, sendOpts ...a2aSendOpts) (*a2aTask, error) {
	return s.a2aHop.A2AStart(ctx, st, cfg, c, to, id, contextID, text, wake, launch, sendOpts...)
}
func (s *Service) a2aGet(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, id string) (*a2aTask, error) {
	return s.a2aHop.A2AGet(ctx, st, cfg, c, id)
}
func (s *Service) a2aTaskVisible(ctx context.Context, cfg assistantwire.A2AConfig, c a2aCaller, t *a2aTask) bool {
	return s.a2aHop.A2ATaskVisible(ctx, cfg, c, t)
}
func (s *Service) a2aMutate(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, id string, change func(*a2aTask) (bool, error)) (*a2aTask, error) {
	return s.a2aHop.A2AMutate(ctx, st, cfg, c, id, change)
}
func (s *Service) a2aContinueTask(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, c a2aCaller, taskID, id, text string, opts a2ahop.ContinueOpts) (*a2aTask, error) {
	return s.a2aHop.A2AContinueTask(ctx, st, cfg, c, taskID, id, text, opts)
}
func (s *Service) DispatchCollabTurn(ctx context.Context, req collabwire.TurnDispatchRequest, live func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
	return s.a2aHop.DispatchCollabTurn(ctx, req, live)
}
func (s *Service) a2aLoop(ctx context.Context) { s.a2aHop.A2ALoop(ctx) }
func (s *Service) a2aSignal()                  { s.a2aHop.A2ASignal() }
func (s *Service) a2aRecipientIdle(ctx context.Context, ref a2aRef) {
	s.a2aHop.A2ARecipientIdle(ctx, ref)
}
func (s *Service) a2aProcess(ctx context.Context, st a2aStore, cfg assistantwire.A2AConfig, t *a2aTask) error {
	return s.a2aHop.A2AProcess(ctx, st, cfg, t)
}
func (s *Service) budgetA2AReceipt(ctx context.Context, t *a2aTask, e *a2aEvent, to a2aRef, from a2aRef) (string, error) {
	return s.a2aHop.BudgetA2AReceipt(ctx, t, e, to, from)
}
func (s *Service) a2aLaunchExecutable(ctx context.Context, dev Device, params map[string]any) string {
	return s.a2aHop.A2ALaunchExecutable(ctx, dev, params)
}
func (s *Service) a2aLaunch(ctx context.Context, st a2aStore, t *a2aTask) error {
	return s.a2aHop.A2ALaunch(ctx, st, t)
}
func (s *Service) a2aLaunched(ctx context.Context, st a2aStore, t *a2aTask, session proto.Session, failed bool, why string) error {
	return s.a2aHop.A2ALaunched(ctx, st, t, session, failed, why)
}
func (s *Service) a2aReceipt(ctx context.Context, st a2aStore, id string, seq int, receipt string, reasons ...string) error {
	return s.a2aHop.A2AReceipt(ctx, st, id, seq, receipt, reasons...)
}
func (s *Service) a2aTargetMachineOffline(ctx context.Context, to a2aRef) bool {
	return s.a2aHop.A2ATargetMachineOffline(ctx, to)
}
func (s *Service) a2aPlanDelivery(ctx context.Context, t *a2aTask, sess proto.Session, now time.Time) (string, bool, error) {
	return s.a2aHop.A2APlanDelivery(ctx, t, sess, now)
}
func (s *Service) a2aOwnerTurnActive(sessionID string, now time.Time) bool {
	return s.a2aHop.A2AOwnerTurnActive(sessionID, now)
}
func (s *Service) a2aCheckHop(ctx context.Context, from a2aRef, to a2aRef) (int, bool, error) {
	return s.a2aHop.A2ACheckHop(ctx, from, to)
}
func (s *Service) a2aHoldInTurn(ctx context.Context, t *a2aTask, i int, to a2aRef, from a2aRef, sess proto.Session) {
	s.a2aHop.A2AHoldInTurn(ctx, t, i, to, from, sess)
}
func (s *Service) signalInTurn(ctx context.Context, machine string, id string) {
	s.a2aHop.SignalInTurn(ctx, machine, id)
}
func (s *Service) pullInTurn(ctx context.Context, machine string, q assistantwire.InTurnQuery) (assistantwire.InTurnReply, error) {
	return s.a2aHop.PullInTurn(ctx, machine, q)
}
func (s *Service) a2aAttachInTurn(ctx context.Context, session string, res proto.ToolResult, machine ...string) proto.ToolResult {
	return s.a2aHop.A2AAttachInTurn(ctx, session, res, machine...)
}
func (s *Service) inTurnBlock(ctx context.Context, session string, includeConv bool, maxBytes int) string {
	return s.a2aHop.InTurnBlock(ctx, session, includeConv, maxBytes)
}
func (s *Service) takeInTurnForWake(ctx context.Context, st a2aStore, session string) (string, wakeInTurnClaim) {
	return s.a2aHop.TakeInTurnForWake(ctx, st, session)
}

// The moved engine types stay identical to the names the root's adapters, tests and frozen task call sites have
// always used. They are aliases, so root declares no methods on them.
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
)

var (
	errA2AUnavailable = a2ahop.ErrA2AUnavailable
	errA2ANotFound    = a2ahop.ErrA2ANotFound
	errA2AConflict    = a2ahop.ErrA2AConflict
	errA2ACancel      = a2ahop.ErrA2ACancel
	errA2AInvalid     = a2ahop.ErrA2AInvalid
	errA2ADuplicate   = a2ahop.ErrA2ADuplicate
	errA2ATrackDir    = a2ahop.ErrA2ATrackDir
)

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

	a2aConfirmFor = 10 * time.Minute
)

const (
	a2aAssistantStoppedWaitingReason = relaypriority.AssistantStoppedWaitingReason
	a2aWakeCoalescedWaitingReason    = relaypriority.WakeCoalescedWaitingReason
	a2aTurnInterruptedWaitingReason  = relaypriority.TurnInterruptedWaitingReason
)

// Wake timing windows are read-only after construction; the engine's own
// constants are the single source, and these names preserve root call sites.
const (
	a2aWakeCoalesceWindow = a2ahop.WakeCoalesceWindow
	a2aWakeRateWindow     = a2ahop.WakeRateWindow
	a2aWakeTargetMax      = a2ahop.WakeTargetMax
)

// toHopConv projects a root relay message into the engine's neutral shape.
// Raw retains the original value so queue/deliver/restore calls preserve the
// non-persisted LaterID and exact identity.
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

// a2aTurnsLocked counts A2A round trips under the relay lock. It stays here
// next to the other root relay-book helpers.
func (b *relayBook) a2aTurnsLocked(from, to string, now time.Time) int {
	return relaypriority.CountDirectionTurns(from, to, now, relayRoundWindow, b.roundsFrom, b.sent, b.a2aSent)
}

// holdConversationInTurn is the root call shape used by the staying relay
// fan-out; it converts the root relay message into the engine projection.
func (s *Service) holdConversationInTurn(ctx context.Context, machine, to string, msg relayMsg) {
	s.a2aHop.HoldConversationInTurn(ctx, machine, to, toHopConv(msg))
}

// readyInTurn reports whether a queued conversation relay is eligible to be
// claimed now. It remains a root method because root relay callers and tests
// name it on the local relayMsg type.
func (m relayMsg) readyInTurn(now time.Time) bool {
	return m.Tool == "conversation_send" && m.Quote == nil && !m.Due.After(now) && m.TriedAt.IsZero() &&
		!m.DeliveryQueued && !m.NoWake && !m.DeferredWake && !m.Withdrawn && m.DoubtedAt.IsZero()
}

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

func a2aAppendOnce(t *a2aTask, ev a2aEvent) (bool, error) { return a2ahop.AppendOnce(t, ev) }

func a2aReturn(t *a2aTask, ev a2aEvent) a2aEvent { return a2ahop.Return(t, ev) }

func a2aContinue(t *a2aTask, id, text string) (bool, error) { return a2ahop.Continue(t, id, text) }

func a2aReport(t *a2aTask, sender a2aRef, id, state, text string) (bool, error) {
	return a2ahop.Report(t, sender, id, state, text)
}

func a2aCancel(t *a2aTask) (bool, error) { return a2ahop.Cancel(t) }

func a2aCancelReleased(t *a2aTask) (bool, error) { return a2ahop.CancelReleased(t) }

func validateA2ALaunchTarget(s *Service, ctx context.Context, cfg assistantwire.A2AConfig, caller, to a2aRef, contextID string, launch *a2aLaunch) (Device, error) {
	return a2ahop.ValidateLaunchTarget(s.a2aHop, ctx, cfg, caller, to, contextID, launch)
}

// newA2AHopPorts answers every A2A-specific question the engine asks. The platform base and session lookup are
// passed separately to assembly.NewA2AHop; the root never hands the assembly adapter *Service itself, which would
// promote its whole method set.
func newA2AHopPorts(s *Service) assembly.A2AHopPorts {
	return assembly.A2AHopPorts{
		Settings: func(ctx context.Context) a2ahop.SettingsView {
			st := s.settings(ctx)
			return a2ahop.SettingsView{
				Main:                      st.Main,
				RelayMaxHops:              st.relayHopLimit(),
				RelayNoInterruptOwnerTurn: st.RelayNoInterruptOwnerTurn,
			}
		},
		TrackPolicy: func(ctx context.Context, space string) a2ahop.TrackPolicyView {
			p := s.trackPolicy(ctx, space)
			return a2ahop.TrackPolicyView{ConfirmOutbound: p.ConfirmsOutbound(), DenyMainRead: p.DeniesMainRead()}
		},
		SpaceTrack: func(ctx context.Context, slug string) (a2ahop.TrackInfo, bool) {
			te, ok := s.spaceTrack(ctx, slug)
			return a2ahop.TrackInfo{DirName: te.DirName, Config: te.Config}, ok
		},
		ComputerState: func(machine string) a2ahop.ComputerStateView {
			return a2ahop.ComputerStateView{State: s.computerState(machine).state}
		},
		WorkdirCatalog: func(ctx context.Context, dev a2ahop.Device) spaceprofileadapt.Catalog {
			return workdirCatalog(dev, s.tracks(ctx))
		},
		AssistantConversation: func(ctx context.Context, id string) (proto.Session, error) {
			return s.assistantConversation(ctx, id)
		},
		Models: func() *models.Component { return s.models() },
		MachineByName: func(ctx context.Context, id string) (a2ahop.Device, bool) {
			return s.machineByName(ctx, id)
		},
		MachineKnown: func(ctx context.Context, machine string) bool {
			if s.devs != nil {
				return s.devs.Has(machine)
			}
			dev, ok := s.machineByName(ctx, machine)
			return ok && dev.ID == machine
		},
		LogicalExecutionMachine: s.logicalExecutionMachine,
		FleetOn:                 func() bool { return s.fleetOn() },
		SessionNow:              s.sessionNow,
		LogicalPickConversation: func(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
			return s.logicalHistory().LogicalPickConversation(ctx, machine, session)
		},
		// The engine probes this dynamic value for its device notifier and in-turn Signal sink. The logical-history
		// convergence moved the old physicalDevices accessor behind logicalHistory().
		PhysicalDevices: func() any { return s.logicalHistory().PhysicalDevices() },
		GuestOf: func(ctx context.Context, machine, session string) ([]string, bool, error) {
			return s.guestOf(ctx, machine, session)
		},
		SelfSpace: func(ctx context.Context, self string) (string, bool) {
			return s.selfSpace(ctx, self)
		},
		NodeExecutable: func(ctx context.Context, machine string) string {
			return s.nodeExecutable(ctx, machine)
		},
		IsA2ASubagent: func(ctx context.Context, ref a2ahop.Ref) bool {
			return s.isA2ASubagent(ctx, ref)
		},
		ArchivedRow: func(ctx context.Context, machine, sid string) (proto.Session, bool, error) {
			return s.archivedRow(ctx, machine, sid)
		},
		DeletedConversation: func(ctx context.Context, machine, id string) (a2ahop.DeletedConvView, bool, error) {
			dc, ok, err := s.deletedConversation(ctx, machine, id)
			return a2ahop.DeletedConvView{Hidden: dc.Hidden}, ok, err
		},
		ConversationAvailable: func(ctx context.Context, machine, id string) error {
			return s.conversationAvailable(ctx, machine, id)
		},
		HiddenByDirectory: func(machine string, sess proto.Session) bool {
			return s.hiddenByDirectory(machine, sess)
		},
		IsArchived: func(id string) bool { return s.archive().Has(id) },
		IsBackground: func(ctx context.Context, id string) bool {
			return s.isBackground(ctx, id)
		},
		ConversationModelPurpose: func(ctx context.Context, machine, sid string) string {
			return s.conversationModelPurpose(ctx, machine, sid)
		},
		ProbeUnlistedSession: func(ctx context.Context, machine, id string, matchPrefix bool) a2ahop.SessionPresenceView {
			p := s.probeUnlistedSession(ctx, machine, id, matchPrefix)
			return a2ahop.SessionPresenceView{Listed: p.listed, Absent: p.absent}
		},
		ReceiptRoute: func(machine, session string) a2ahop.ReceiptRouteView {
			return a2ahop.ResolveReceiptRoute(machine, session, s.logicalHistory().ReceiptRoute, s.nodeSession, s.sessionHiddenByHubDeletion)
		},
		PendingInteractionsForSession: func(machine, session string) []proto.Interaction {
			return s.pendingInteractionsForSession(machine, session)
		},
		MachinePending: func(ctx context.Context, machine string) bool {
			return s.machinePending(ctx, machine)
		},
		JustMeNow: func(machine, session string) bool {
			return s.meetingHooks().JustMeNow(machine, session)
		},
		IsAssistantRow: func(c proto.Session) bool { return s.isAssistantRow(c) },
		IsAside:        func(ctx context.Context, id string) bool { return s.isAside(ctx, id) },
		OutwardReader: func(ctx context.Context, machine, session string) bool {
			return s.outwardReader(ctx, machine, session)
		},
		AssistantCaller: func(ctx context.Context, machine, session string) bool {
			return s.assistantCaller(ctx, machine, session)
		},
		ListedAssistant: func(machine, session string) bool {
			return s.listedAssistant(machine, session)
		},
		IsShadowedAssistant: func(ctx context.Context, machine, sid string) bool {
			return s.isShadowedAssistant(s.settings(ctx), machine, sid)
		},
		SessionSpacePolicyBlocked: func(ctx context.Context, hintMachine, sid string) bool {
			return s.sessionSpacePolicyBlocked(ctx, hintMachine, sid)
		},
		QuoteWords: func(ctx context.Context, quote any) any {
			var qr *relayRequest
			if q, ok := quote.(*relayRequest); ok {
				qr = q
			}
			return s.quoteWords(ctx, qr)
		},
		RelayText: func(m a2ahop.Conv, words any) string {
			w, _ := words.(quoteWords)
			return relayText(fromHopConv(m), w)
		},
		CardShownInTurnWithPrev: func(to, id string, at time.Time, forWake bool) (time.Time, time.Time, bool) {
			return s.fleet.cards.ShowInTurn(to, id, at, time.Now(), forWake)
		},
		CommitCardShownInTurnWake: func(to, id string, at time.Time) {
			s.fleet.cards.KeepShown(to, id, at)
		},
		UndoCardShownInTurn: func(to, id string, at, prevSince, prevInTurn time.Time) bool {
			return s.fleet.cards.UndoShown(to, id, at, prevSince, prevInTurn, time.Now())
		},
		RelayCanExpandEvent: func(ctx context.Context, machine, session string) bool {
			return s.relayCanExpandEvent(ctx, machine, session)
		},
		BudgetSystemEvent: func(ctx context.Context, machine, session string, event a2ahop.SystemEventView) (string, error) {
			return s.budgetSystemEvent(ctx, machine, session, systemEvent{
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
		},
		PublishSessions: func(machine string) { s.publishSessions(machine) },
		PutConversationCategories: func(ctx context.Context, machine, sid string, params map[string]any) {
			s.putConversationCategories(ctx, machine, sid, params)
		},
		DismissAgentSendReplyTarget: func(self string, ref a2ahop.SessionRef, at time.Time) {
			s.dismissAgentSendReplyTarget(self, ref, at)
		},
		NotifyMCPChanges: func() { s.mcpChanges.Notify() },
		CredentialRevoked: func(ctx context.Context, id string) (bool, error) {
			return s.hub.CredentialRevoked(ctx, id)
		},
		ManagerID: func() string { return s.id },
		AdoptedTaskEntry: func(ctx context.Context, machine string, c proto.Session) prompts.TaskHandoff {
			return s.adoptedTaskEntry(ctx, machine, c)
		},
		StartResolved: func(ctx context.Context, r assistantwire.ResolvedLaunchWire, params map[string]any, custody a2ahop.CustodyMeta) (proto.Session, error) {
			return s.startResolved(ctx, r, params, launchCustodyMeta{
				ParentKind:    custody.ParentKind,
				ParentMachine: custody.ParentMachine,
				ParentSession: custody.ParentSession,
				Origin:        custody.Origin,
				A2ATaskID:     custody.A2ATaskID,
				TodoID:        custody.TodoID,
			})
		},
		PrepareSpace: func(ctx context.Context, machine, space string) (string, error) {
			return s.prepareSpace(ctx, machine, space)
		},
		AgentWorkdirBlocked: func(ctx context.Context, m a2ahop.Device, cwd string) bool {
			return s.agentWorkdirBlocked(ctx, m, cwd)
		},
		CallerCwd: func(ctx context.Context, machine, session string) string {
			return s.callerCwd(ctx, machine, session)
		},
		CallerCapabilityCeiling: func(ctx context.Context, machine, sessionID string, assistantEntry ...bool) (string, string) {
			return s.callerCapabilityCeiling(ctx, machine, sessionID, assistantEntry...)
		},
		CheckDispatchCapacity: func(ctx context.Context, from a2ahop.Ref, now time.Time, surface string) error {
			return s.checkDispatchCapacity(ctx, from, now, surface)
		},
		AdmitA2ALaunchBudget: func(ctx context.Context, from a2ahop.Ref, taskID string) error {
			return budgetRuntime(s).ReserveDispatch(ctx, from.Machine, from.Session, taskID)
		},
		AdmitA2AStopLoss: func(ctx context.Context, from, to a2ahop.Ref, launcher, model string) error {
			var callerTodo string
			if from.Session != "" {
				if t, ok := s.taskOf(ctx, from.Machine, from.Session); ok {
					callerTodo = t.ID
				}
			}
			if err := checkStopLossStart(s, ctx, callerTodo, to.Machine, launcher, model); err != nil {
				return err
			}
			if to.Session != "" {
				if t, ok := s.taskOf(ctx, to.Machine, to.Session); ok && t.ID != "" && t.ID != callerTodo {
					return checkStopLossStart(s, ctx, t.ID, to.Machine, launcher, model)
				}
			}
			return nil
		},
		PropagateA2ATaint: func(ctx context.Context, from a2ahop.Ref, extra *proto.ContentTaint, text string, sessionScoped bool) *proto.ContentTaint {
			return s.autonomyEngine().PropagateTaint(ctx, s.canonical(from.Machine), from.Session, extra, text, nil, "", sessionScoped, time.Now())
		},
		RecordSessionContentTaint: func(machine, session string, ct *proto.ContentTaint) {
			s.autonomyEngine().SetSessionContentTaint(s.canonical(machine), session, ct, time.Now())
		},
		AgentStartListTimeout: func() time.Duration { return agentStartListTimeout },
		StartResultUnknown:    func(err error) bool { return startResultUnknown(err) },
		SendUnknown:           func(err error) bool { return sendUnknown(err) },
		RecordA2ASubagent:     func(t *a2ahop.Task) { s.recordA2ASubagent(t) },
		ForgetA2ASubagent:     func(taskID string) { s.forgetA2ASubagent(taskID) },
		A2ACanSendMessage: func(ctx context.Context, from, to a2ahop.Ref, text string) error {
			return s.a2aCanSendMessage(ctx, from, to, text)
		},
		RefusalStops: s.refusalStops,
		OwnerTurnActive: func(sessionID string, now time.Time) bool {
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
		},
		CheckHop: func(ctx context.Context, from, to a2ahop.Ref, now time.Time, fromMain bool, maxHops int, verify a2ahop.HopVerifier) (int, bool, error) {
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
		},
		ConsumeHopAnswer: func(ctx context.Context, fromSession string) {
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
		},
		RecordDeliveredHop: func(ctx context.Context, t *a2ahop.Task, e a2ahop.Event) {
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
		},
		TakeQueued: func(conversation string, durable, reserve bool, drop func(a2ahop.Conv) bool) []a2ahop.Conv {
			take := s.delivery().Take
			if reserve {
				take = s.delivery().Look
			} else if durable {
				take = s.delivery().TakeSaved
			}
			msgs := take(context.Background(), conversation, func(m relayMsg) bool {
				return drop(toHopConv(m))
			})
			out := make([]a2ahop.Conv, len(msgs))
			for i, m := range msgs {
				out[i] = toHopConv(m)
			}
			return out
		},
		RestoreQueued: func(conversation string, msgs []a2ahop.Conv) bool {
			root := make([]relayMsg, len(msgs))
			for i, c := range msgs {
				root[i] = fromHopConv(c)
			}
			return conversation != "" && s.delivery().PutBack(context.Background(), conversation, root, func(a, b relayMsg) bool {
				return a.CardRouted == b.CardRouted && a.Card == b.Card && a.At.Equal(b.At)
			})
		},
		QueuedFor: func(id string) int { return s.queuedFor(id) },
		RelayDelivered: func(ctx context.Context, to string, m a2ahop.Conv) {
			s.relayDeliveredWithLater(ctx, to, fromHopConv(m), false)
		},
		QueueFind: func(id string, pred func(a2ahop.Conv) bool) (a2ahop.Conv, bool) {
			b := &s.relays
			b.mu.Lock()
			defer b.mu.Unlock()
			for _, m := range b.st.Queue.Of(id) {
				c := toHopConv(m)
				if pred(c) {
					return c, true
				}
			}
			return a2ahop.Conv{}, false
		},
	}
}
