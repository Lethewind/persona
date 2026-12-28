package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/larkagentmodel"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/matter/truth"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/promisecheck"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/undeliveredbg"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const conversationSegmentsKey = convswitch.SegmentsKey

// logicalSwitchRequest is what a logical switch of a conversation begins from (convswitch.LogicalSwitchRequest): the
// root's name for it while the logical switch, the direction clear and their tests use it.
type logicalSwitchRequest = convswitch.LogicalSwitchRequest

type logicalInput struct {
	Method    string               `json:"method"`
	Params    map[string]any       `json:"params"`
	Transport *devicewire.NodeCall `json:"transport,omitempty"`
	Wake      *routedWake          `json:"card_wake,omitempty"`
}

// mainHandoff is a conversation's handoff as its node answers it (assistant.handoff), for a segment switch and a
// direction's replacement. What the main conversation left is mainchat's record of the same shape.
type mainHandoff struct {
	From              string                     `json:"from"`
	MachineID         string                     `json:"machine_id"`
	Until             time.Time                  `json:"until"`
	For               string                     `json:"for,omitempty"`
	FromEngine        string                     `json:"from_engine,omitempty"`
	NativeSessionID   string                     `json:"native_session_id,omitempty"`
	TranscriptPath    string                     `json:"transcript_path,omitempty"`
	FromLauncher      string                     `json:"from_launcher,omitempty"`
	FromModel         string                     `json:"from_model,omitempty"`
	Summary           string                     `json:"summary,omitempty"`
	SummarySource     proto.HandoffSummarySource `json:"summary_source,omitempty"`
	SummaryFallback   string                     `json:"summary_fallback,omitempty"`
	OpenTodos         string                     `json:"open_todos,omitempty"`
	WorkflowProtocols string                     `json:"workflow_protocols,omitempty"`
	Partial           bool                       `json:"partial,omitempty"`
	Recent            []struct {
		Role string `json:"role"`
		Text string `json:"text"`
	} `json:"recent,omitempty"`
	Older []prompts.EngineHandoffTranscript `json:"older,omitempty"`
	Pick  *models.ModelPick                 `json:"pick,omitempty"`
}

// segmentHandoff adds preparation metadata to the private first-input handoff, which is dropped on delivery.
type segmentHandoff struct {
	mainHandoff
	Clear               bool   `json:"clear,omitempty"`
	PreparedSupervision string `json:"prepared_supervision,omitempty"`
}

type segmentTarget struct {
	ResumeSession     string `json:"resume_session,omitempty"`
	Registered        bool   `json:"registered"`
	Engine            string `json:"engine"`
	SupervisionPolicy bool   `json:"supervision_policy"`
	Prepare           bool   `json:"prepare"`
}

// The node resolves a registered native/runtime execution path. An empty or
// unrecognized path cannot be made valid by guessing from a launcher name.
func knownSegmentTarget(target segmentTarget) bool {
	return target.Registered && target.Prepare && proto.AssistantEngineKind(target.Engine) != ""
}
func (s *Service) logicalTarget(ctx context.Context, machine, launcher string) (segmentTarget, error) {
	return s.checkLogicalTarget(ctx, machine, launcher, "")
}

// segmentEngine says which engine a launcher runs on machine.
func (s *Service) segmentEngine(ctx context.Context, machine string) func(string) (string, error) {
	return func(launcher string) (string, error) {
		target, err := s.logicalTarget(ctx, machine, launcher)
		return target.Engine, models.Asked(ctx, err)
	}
}

// followsDefault is whether conversation session on machine follows its model purpose's default, and that purpose.
func (s *Service) followsDefault(ctx context.Context, machine, session string) (follows bool, purpose string) {
	cfg, purposeMachine := s.settings(ctx), machine
	main := cfg.Main != "" && session == cfg.Main && s.sameConversationMachine(session, cfg.mainRouteMachine(), machine)
	if main {
		purposeMachine = cfg.mainRouteMachine()
	}
	return main || s.supervisionRoleOf(ctx, session).IsLeader() || s.isBackground(ctx, session) || s.isTaskConversation(ctx, machine, session) || s.startedByTask(session) || s.models().FollowsDefaults(ctx, machine, session), s.conversationModelPurpose(ctx, purposeMachine, session)
}

// logicalEngine is the execution identity the node resolves for launcher and whether it prepares a segment.
func (s *Service) logicalEngine(ctx context.Context, machine, launcher string) (string, bool, error) {
	target, err := s.logicalTarget(ctx, machine, launcher)
	if err != nil {
		return "", false, err
	}
	return target.Engine, target.Registered && target.Prepare, nil
}

func (s *Service) checkLogicalTarget(ctx context.Context, machine, launcher, resume string) (segmentTarget, error) {
	var target segmentTarget
	if err := s.models().LauncherScopeErr(ctx, machine, launcher); err != nil {
		return target, err
	}
	params := map[string]any{"launcher": launcher}
	if resume != "" {
		params["resume_session"] = resume
	}
	raw, err := s.logicalPhysical(switchProtocolPhysical(ctx, 0), machine, "assistant.segment.check", params)
	if err != nil {
		return target, err
	}
	if json.Unmarshal(raw, &target) != nil || !knownSegmentTarget(target) {
		return target, logicalRefusal(ctx, "unknown_engine")
	}
	return target, nil
}

// sessionEngineAgent is the agent a session row runs; the row-default rule
// lives in proto so the models base and turnresume share one interpretation.
func sessionEngineAgent(row proto.Session) string { return proto.SessionEngineAgent(row) }

func (s *Service) segmentsEnabled(ctx context.Context) bool {
	return s.convswitch().SegmentsEnabled(ctx)
}

// larkAgentModel is the existing Lark /agent conversation's model follower. It holds no state, so each use makes it,
// also for a Service a test builds as a literal.
func (s *Service) larkAgentModel() *larkagentmodel.Component {
	return assembly.NewLarkAgentModel(s, assembly.LarkAgentModelPorts{
		ConversationSwitchResolver: s.conversationSwitchResolver,
		Convswitch:                 s.convswitch,
		HistoryWake:                s.historyWake,
		LarkAgentConversation:      s.larkAgentConversation,
		LarkxChannelOrigin:         s.larkAgentChannelOrigin,
		LogicalChanged:             func() { s.logicalHistory().LogicalChanged() },
		LogicalEngine:              s.logicalEngine,
		LogicalSendModel: func(ctx context.Context, machine, session string, p map[string]any) (bool, error) {
			return s.resolveLogicalSendModel(ctx, machine, session, p, i18n.From(ctx), false, false)
		},
		Models:             s.models,
		SegmentsEnabled:    s.segmentsEnabled,
		SessionEngineAgent: sessionEngineAgent,
	})
}

// convswitch gets the conversation switch book on first use, including for a Service a test builds as a literal.
func (s *Service) convswitch() *convswitch.Component {
	if c := s.convswitchComponent.Load(); c != nil {
		return c
	}
	s.convswitchComponent.CompareAndSwap(nil, assembly.NewConvSwitch(s, s, s.physicalSameMachine, assembly.ConvSwitchPorts{
		AccessibleConversationOnMachine: func(ctx context.Context, machine, self, id string) (proto.Session, error) {
			return s.accessibleConversationOnMachine(ctx, machine, self, id)
		},
		AutoFresh: func() convswitch.RotationPolicy {
			return s.autoFresh()
		},
		ConversationSwitch: func() convswitch.ConversationSwitch {
			st, ok := s.store().(logicalhistory.LogicalSwitchStore)
			if !ok {
				return nil
			}
			return logicalSwitches{s: s, st: st}
		},
		ConfirmOutbound:           s.outboundGate().Confirm,
		ConversationSwitchBlocked: s.conversationSwitchBlocked,
		DirectionMachine:          s.directionMachineNow,
		HistoryWake:               s.historyWake,
		KnownSpace:                s.knownSpace,
		LimitFallbackStatus: func(ctx context.Context, item convswitch.ConversationSwitchItem, row proto.Session,
			fb convswitch.ConversationSwitchFallback) (valid, held bool) {
			machine, id := item.Machine, item.ConversationID
			valid = s.limitFallbackStillStopped(ctx, machine, id, row, fb) &&
				s.models().CheckLimitFallbackTarget(ctx, item.Target, time.Now()) == nil
			return valid, fb.FailedTurnAt.IsZero() &&
				(s.conversationSwitchBusy(machine, id, row) || s.meetingHooks().TurnNow(machine, id))
		},
		LimitRestoreNodeOffline: s.limitRestoreNodeOffline,
		LinkDown: func(err error) bool {
			linkErr := busError(err)
			return errors.Is(linkErr, apierr.ErrOffline) || errors.Is(linkErr, rpc.ErrClosed)
		},
		LogicalChanged: func() { s.logicalHistory().LogicalChanged() },
		MachineID: func(ctx context.Context) string {
			return s.settings(ctx).MachineID
		},
		Models:  func() convswitch.SwitchModels { return s.models() },
		Refusal: logicalRefusal,
	}, s.settleLimitFallbacks, s.settleMachineFallbacks, s.autoFresh().Settle))
	return s.convswitchComponent.Load()
}

func (s *Service) conversationSwitchBlocked(machine, id string, row proto.Session, fresh bool) (blocked, needsYou bool) {
	v := s.conversationExecutionView(machine, id, row, fresh)
	return v.SwitchBlocked(), v.NeedsYou()
}

func (s *Service) logicalSwitchRoutes() {
	s.logicalHistory().LogicalDeliveryRoutes()
	s.logicalHistory().DirectionClearRoutes()
	s.handle("GET /api/v1/assistant/conversations/{id}/segments", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, 403, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		ctx := r.Context()
		machine, id := r.URL.Query().Get("machine_id"), r.PathValue("id")
		st, ok := s.store().(logicalhistory.LogicalSwitchStore)
		if machine == "" || !ok {
			apierr.Call(w, logicalRefusal(ctx, "unavailable"))
			return
		}
		c, err := s.physicalLogicalConversation(ctx, st, machine, id)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		machine = s.logicalHistory().RootMachine(c, machine, id)
		if !s.models().KeepsPickOn(ctx, id, machine) {
			apierr.Call(w, logicalRefusal(ctx, "unavailable"))
			return
		}
		epoch := int64(1)
		var operation any
		if c != nil {
			if c.Deleted || c.MachineID != machine || c.SessionID != id {
				apierr.Call(w, logicalRefusal(ctx, "private_segment"))
				return
			}
			epoch = c.Epoch
			if c.Switch != nil {
				operation = convswitch.ActiveOperationView(c.Switch, s.logicalHistory().IdleSwitchTarget(ctx, c, s.convswitch()))
			}
		}
		role, err := s.logicalRoleRequired(ctx, machine, id)
		if err != nil {
			apierr.Call(w, err)
			return
		}
		physicalMachine := machine
		if c != nil {
			if active, ok := c.Active(); ok {
				physicalMachine = active.MachineID
			}
		}
		enabled := s.segmentsEnabled(ctx)
		view := map[string]any{"enabled": enabled, "reference_carry": enabled, "epoch": epoch, "switch": operation,
			"supervision_required": role, "blocked_input": s.logicalHistory().LogicalBlockedInput(ctx, st, c),
			"direction_clear": enabled && s.logicalHistory().DirectionClearEligible(ctx, id) && s.logicalHistory().SupportsDirectionClear(physicalMachine)}
		if row, known := s.session(ctx, machine, id); known {
			ev := s.conversationExecutionViewWith(ctx, machine, id, row, false, s.pendingInteractions(), c != nil && c.Switch != nil)
			view["execution_state"] = ev.State().String()
			if reason := ev.Reason(); reason != "" {
				view["execution_reason"] = reason
			}
		}
		if enabled && c != nil {
			if r.URL.Query().Get("agy_fallback_status") == "1" && s.convswitch().AgyFallbackHandoffPending(ctx, machine, id, epoch) {
				view["agy_fallback_handoff_pending"] = true
			}
			if err := s.autoFresh().AddSessionBoundariesNegotiated(ctx, c, view, r.URL.Query().Get("timeline_meta") == "1"); err != nil {
				apierr.Call(w, err)
				return
			}
		}
		apierr.WriteJSON(w, view)
	})
}

func (s *Service) logicalRoleRequired(ctx context.Context, machine, id string) (bool, error) {
	policy, err := s.supervisionInstructions(ctx, machine, id)
	if err != nil {
		return false, err
	}
	cfg := s.settings(ctx)
	return policy != "" || s.supervisionRoleOf(ctx, id).IsLeader() || id == cfg.BackgroundSupervisor || id == cfg.Main && cfg.MainSupervisesOwnTasks != nil && *cfg.MainSupervisesOwnTasks, nil
}

func (s *Service) conversationExecutionViewWith(ctx context.Context, machine, id string, row proto.Session, fresh bool, pending []proto.Interaction, logicalSwitchPending bool) reconcile.ExecutionView {
	hasPending := slices.ContainsFunc(pending, func(ix proto.Interaction) bool { return ix.SessionID == id && s.sameMachine(ix.MachineID, machine) }) ||
		fresh && s.autoCompact().HasPendingInteraction(machine, id)
	b := &s.relays
	b.mu.Lock()
	loaded := b.loaded
	if !loaded && (s.store() != nil || b.st.Queue == nil) {
		loaded = s.relayLocked(ctx)
	}
	mq, known, draining, held := len(b.st.Queue[id]), loaded || b.st.Queue != nil, b.draining[id], supervisequeue.OnlyChangeHelps(b.holdsLocked(&b.st), id, b.st.Queue[id], b.sentByLocked(id), b.clock())
	b.mu.Unlock()
	rec, blocker := s.relays.patrol.Load().Status(id)
	return reconcile.DeriveConversationState(reconcile.NewConversationSignals(row, hasPending, mq, known, draining, logicalSwitchPending, false, rec, blocker).Held(held && !draining))
}
func (s *Service) conversationExecutionView(machine, id string, row proto.Session, fresh bool, logicalSwitchPending ...bool) reconcile.ExecutionView {
	return s.conversationExecutionViewWith(context.Background(), machine, id, row, fresh, s.pendingInteractions(), len(logicalSwitchPending) > 0 && logicalSwitchPending[0])
}
func (s *Service) conversationSwitchBusy(machine, id string, row proto.Session) bool {
	return s.conversationExecutionView(machine, id, row, false).BusyForSwitch()
}

type logicalPickStore interface {
	logicalhistory.LogicalConversationStore
	SetConversationPick(context.Context, string, string, int64, db.ConversationPick) error
}

func (s *Service) logicalExecutionMachine(ctx context.Context, machine, session string) string {
	return convswitch.ExecutionMachine(ctx, s.store(), s.rootMachine(machine, session), session)
}

func (s *Service) logicalPickConversation(ctx context.Context, machine, session string) (*db.LogicalConversation, error) {
	return convswitch.PickConversation(ctx, s.store(), s.rootMachine(machine, session), session)
}

func (s *Service) logicalUpdatePick(ctx context.Context, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	if st, ok := s.store().(logicalPickStore); ok || models.UnscopedReset(ctx) {
		return (logicalSwitches{s: s}).updateSegmentPick(ctx, st, session, change)
	}
	return false, nil
}

// logicalSwitches is the single-conversation switch owner behind convswitch.ConversationSwitch.
type logicalSwitches struct {
	s  *Service
	st logicalhistory.LogicalSwitchStore
}

func (l logicalSwitches) Inspect(ctx context.Context, k convswitch.OperationKey, row proto.Session) (convswitch.SwitchSnapshot, error) {
	m, id, _, _ := k.Address()
	root, c, err := l.s.logicalHistory().SwitchSource(ctx, l.st, m, id)
	if err != nil {
		return convswitch.SwitchSnapshot{}, err
	}
	// The root is on m's computer: the switch compares what it reads under the id it was asked for.
	if c != nil && root != m {
		asked := *c
		asked.MachineID, c = m, &asked
	}
	if l.s.sameConversationMachine(id, row.MachineID, m) {
		row.MachineID = m
	}
	snap, err := k.InspectPick(ctx, l.s.models(), row, c, models.ExecutionNow(m, row, c))
	if err != nil {
		return convswitch.SwitchSnapshot{}, err
	}
	return snap.WithVisitor(l.s.isConfirmedVisitor(ctx, m, id)), nil
}

func (l logicalSwitches) Begin(ctx context.Context, machine, id string, req convswitch.LogicalSwitchRequest) (convswitch.Receipt, error) {
	return l.beginWithBinding(ctx, machine, id, req, nil)
}

func (l logicalSwitches) Apply(ctx context.Context, q convswitch.ConditionalSwitch) (convswitch.Receipt, error) {
	m, id, _, _ := q.Operation().Address()
	row, err := q.SourceRow(l.s.session(ctx, m, id))
	if err != nil {
		return convswitch.Receipt{}, err
	}
	now, err := l.Inspect(ctx, q.Operation(), row)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	modelsNow := l.s.models()
	if err := q.Check(ctx, modelsNow, now); err != nil {
		return convswitch.Receipt{}, err
	}
	if q.Reset() {
		var dropped models.ModelPick
		var had bool
		err := l.updatePick(models.WithPickMachine(q.PickContext(ctx, ""), m), id, func(p models.ModelPick, has bool) (*models.ModelPick, bool) {
			dropped, had = p, has
			return nil, true
		})
		if err != nil {
			return convswitch.Receipt{}, err
		}
		modelsNow.DropConversationPin(ctx, id, dropped, had)
		return q.Operation().Accepted(""), nil
	}
	level := q.Level(modelsNow.ExecDecl(ctx))
	if level != models.SwitchHandoff {
		pickCtx := q.PickContext(ctx, level)
		pick, err := modelsNow.PlanModelPick(pickCtx, id, m, q.Pick(), l.s.lang(ctx), assistantwire.ModelPickSourceSwitch)
		if err == nil {
			err = l.updatePick(models.WithPickMachine(pickCtx, pick.MachineID), id, func(models.ModelPick, bool) (*models.ModelPick, bool) {
				return &pick, true
			})
		}
		if err == nil {
			l.s.logicalHistory().LogicalChanged()
			l.s.historyWake()
			return q.Operation().Accepted(level), nil
		}
		if !q.NeedsHandoff(level, err) {
			return convswitch.Receipt{}, err
		}
	}
	return l.Begin(ctx, m, id, q.Handoff())
}

// updatePick commits a switch directly without calling back through models.UpdateModelPick.
func (l logicalSwitches) updatePick(ctx context.Context, id string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) error {
	if st, ok := l.st.(logicalPickStore); ok {
		if handled, err := l.updateSegmentPick(ctx, st, id, change); handled {
			return err
		}
	}
	return l.s.models().CommitOriginalModelPick(ctx, id, change)
}

// updateSegmentPick writes switched segments and passes routed resets to the original pick book.
func (l logicalSwitches) updateSegmentPick(ctx context.Context, st logicalPickStore, session string, change func(models.ModelPick, bool) (*models.ModelPick, bool)) (bool, error) {
	c, machine, err := convswitch.PickRoot(ctx, st, l.s.logicalHistory().PhysicalDevices(), models.PickMachine(ctx), session, func() (string, bool, error) {
		return l.s.lookupConversationMachine(ctx, l.s.settings(ctx), session, 0)
	})
	if err != nil {
		return true, err
	}
	var a logwire.Segment
	if c != nil {
		a, _ = c.Active()
	}
	if a.Ordinal <= 1 {
		if machine != "" && models.UnscopedReset(ctx) {
			return true, l.s.models().CommitOriginalModelPick(models.WithPickMachine(ctx, machine), session, change)
		}
		return false, nil
	}
	route := c.Route(a.ID)
	old := models.ModelPick{MachineID: c.MachineID, Launcher: a.Launcher, Model: a.Model, Effort: a.Effort, Runtime: route.Runtime, Channel: route.Channel}
	next, changed := change(old, true)
	if !changed {
		return true, nil
	}
	picked := next != nil
	if next == nil {
		follows, purpose := l.s.followsDefault(ctx, c.MachineID, session)
		follows = follows || models.FollowDefaultsReset(ctx)
		r := l.s.models().ResetLogicalPick(ctx, purpose, follows, c.MachineID, a.MachineID, a.Launcher, a.Engine, route.Runtime, route.Channel, l.s.segmentEngine(ctx, a.MachineID))
		if models.RemovedLauncherPrune(ctx) && !follows && r.Launcher == a.Launcher {
			return true, nil
		}
		next = &r
	}
	if !l.s.sameConversationMachine(session, next.MachineID, c.MachineID) {
		return true, db.ErrConversationEpoch
	}
	if picked || next.Launcher != a.Launcher {
		target, err := l.s.logicalTarget(ctx, a.MachineID, next.Launcher)
		if err != nil {
			return true, err
		}
		if target.Engine != a.Engine || l.s.models().LeavesPrivateProfile(ctx, old, *next) {
			return true, logicalRefusal(ctx, "explicit_switch_required") // a handoff, never a pick every send refuses
		}
	}
	if err = st.SetConversationPick(ctx, c.MachineID, session, c.Epoch, db.ConversationPick{Switch: models.SwitchPick(ctx), Launcher: next.Launcher, Runtime: next.Runtime, Channel: next.Channel, Model: next.Model, Effort: next.Effort}); err != nil {
		return true, err
	}
	if picked {
		l.s.models().DropFollowMark(ctx, session)
	}
	l.s.logicalHistory().LogicalChanged()
	l.s.publish(ctx)
	l.s.resumeSetupRelays(ctx, "", session)
	return true, nil
}

func (l logicalSwitches) Observe(ctx context.Context, k convswitch.OperationKey) (convswitch.Receipt, error) {
	m, id, operation, _ := k.Address()
	m, err := l.s.logicalHistory().SwitchMachine(ctx, m, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	op, err := l.st.ConversationSwitch(ctx, m, id, operation)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if op == nil {
		return k.RecoverPick(ctx, l.s.models())
	}
	var blocked *db.ConversationInput
	if k.NeedsInput(op.Phase) {
		c, err := l.st.LogicalConversation(ctx, m, id)
		if err != nil {
			return convswitch.Receipt{}, err
		}
		blocked = l.s.logicalHistory().LogicalBlockedInput(ctx, l.st, c)
	}
	var handoff json.RawMessage
	if k.NeedsSummary() {
		handoff, _, _ = l.st.ConversationPreparation(ctx, m, id, operation)
	}
	return convswitch.HandoffReceipt(op, blocked, handoff), nil
}

func (l logicalSwitches) CancelBeforeActivation(ctx context.Context, k convswitch.OperationKey, reason string) (convswitch.Receipt, error) {
	m, id, operation, epoch := k.Address()
	m, err := l.s.logicalHistory().SwitchMachine(ctx, m, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	cancelled, err := l.st.CancelConversationSwitch(ctx, m, id, operation, epoch, reason)
	if errors.Is(err, db.ErrConversationSwitchBusy) {
		return convswitch.Receipt{}, nil
	}
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if !cancelled {
		op, err := l.st.ConversationSwitch(ctx, m, id, operation)
		if err != nil {
			l.s.logf("conversations_switch %s: cancel check: %v", operation, err)
			return convswitch.Receipt{}, nil
		}
		if op == nil || op.Phase != "rejected" || op.Error != reason {
			return k.CancelLost(), nil
		}
	}
	l.s.afterLogicalSwitchCancel(ctx, l.st, m, id)
	return k.Accepted(""), nil
}

// The store checks for real input under the same row lock that accepts the operation.
func (l logicalSwitches) AcceptIdle(ctx context.Context, k convswitch.OperationKey) (convswitch.Receipt, error) {
	m, id, operation, epoch := k.Address()
	m, err := l.s.logicalHistory().SwitchMachine(ctx, m, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	accepted, err := l.st.AcceptIdleConversationSwitch(ctx, m, id, operation, epoch)
	if err != nil || !accepted {
		return convswitch.Receipt{}, err
	}
	l.s.logicalHistory().LogicalChanged()
	return k.Accepted(models.SwitchHandoff), nil
}

func (s *Service) beginLogicalSwitch(ctx context.Context, machine, id string, p logicalSwitchRequest) (convswitch.Receipt, error) {
	return s.beginLogicalSwitchWithBinding(ctx, machine, id, p, nil)
}

func (s *Service) beginLogicalSwitchWithBinding(ctx context.Context, machine, id string, p logicalSwitchRequest, binding *models.BindingSnapshot) (convswitch.Receipt, error) {
	st, ok := s.store().(logicalhistory.LogicalSwitchStore)
	if !ok {
		return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
	}
	return (logicalSwitches{s: s, st: st}).beginWithBinding(ctx, machine, id, p, binding)
}

func (l logicalSwitches) beginWithBinding(ctx context.Context, machine, id string, p logicalSwitchRequest, binding *models.BindingSnapshot) (convswitch.Receipt, error) {
	s, st := l.s, l.st
	if !s.segmentsEnabled(ctx) {
		return convswitch.Receipt{}, logicalRefusal(ctx, "disabled")
	}
	if machine == "" || id == "" || p.OperationID == "" || len(p.OperationID) > 128 || p.ExpectedEpoch < 1 {
		return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
	}
	if p.Carry != assistantwire.SegmentCarryUnset && (!p.Carry.Valid() || !p.FreshSegment) {
		return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
	}
	machine, c, err := s.logicalHistory().SwitchSource(ctx, st, machine, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	old, err := st.ConversationSwitch(ctx, machine, id, p.OperationID)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if old != nil && p.Carry.Valid() {
		return p.ReplayNewSegment(old)
	}
	var row proto.Session
	var known bool
	fresh := p.NeedsFreshSegmentExecution()
	if fresh {
		if row, known = s.session(ctx, machine, id); !known && (c == nil || c.Epoch <= 1) {
			return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
		}
		p.ApplyFreshSegmentExecution(models.ExecutionNow(machine, row, c))
	}
	p, err = s.specSwitchRequest(ctx, p)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if p.MachineID == "" || p.Launcher == "" {
		return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
	}
	if old != nil {
		return p.Replay(old)
	}
	if !fresh {
		row, known = s.session(ctx, machine, id)
	}
	if !known && !p.AllowOfflineSource || known && (!row.Assistant || row.PaneID != "") {
		return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
	}
	if s.isConfirmedVisitor(ctx, machine, id) {
		return convswitch.Receipt{}, logicalRefusal(ctx, convswitch.ReasonVisitorSession)
	}
	if p.Carry.Valid() { // settled offline/placeholder sources may rotate (#35614); unknown stays fail-closed
		cfg := s.settings(ctx)
		_, guest, guestErr := s.guestOf(ctx, machine, id)
		if guestErr != nil || guest || id == cfg.Main || id == cfg.BackgroundSupervisor || row.Archived || row.IsDeleted() ||
			row.Status == proto.StatusUnknown {
			return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
		}
	}
	if !p.AllowOfflineSource && s.conversationSwitchBusy(machine, id, row) {
		return convswitch.Receipt{}, logicalRefusal(ctx, "busy")
	}
	target, err := s.logicalTarget(ctx, p.MachineID, p.Launcher)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if health, bad := convswitch.UnusableForSwitchStart(ctx, s.models(), p.MachineID, p.Launcher); bad {
		return convswitch.Receipt{}, convswitch.UnhealthyTargetRefusal(ctx, s.models(), p.MachineID, p.Launcher, health)
	}
	p.ConfigDir, err = s.models().SwitchConfigDir(ctx, target.Engine, p.ConfigDir)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	request, err := json.Marshal(p)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	role, err := s.logicalRoleRequired(ctx, machine, id)
	if err != nil {
		return convswitch.Receipt{}, err
	}
	if (role || p.AllowOfflineSource) && !target.SupervisionPolicy {
		return convswitch.Receipt{}, s.supervisionRuntimeRefusal(ctx, p.MachineID)
	}
	if p.AllowOfflineSource && !s.machineFallbackValid(ctx, machine, id, c, p) {
		return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
	}
	if c == nil {
		if p.ExpectedEpoch != 1 {
			return convswitch.Receipt{}, logicalRefusal(ctx, "unknown_engine")
		}
		c, err = s.adoptLogicalSwitchSource(ctx, st, machine, id, row, known, p.AllowOfflineSource)
		if err != nil {
			return convswitch.Receipt{}, err
		}
	}
	if c == nil || c.Deleted || c.MachineID != machine || c.SessionID != id {
		return convswitch.Receipt{}, logicalRefusal(ctx, "private_segment")
	}
	a, ok := c.Active()
	if !ok {
		return convswitch.Receipt{}, logicalRefusal(ctx, "unavailable")
	}
	if binding != nil {
		if err := s.models().CheckBinding(ctx, *binding); err != nil {
			return convswitch.Receipt{}, err
		}
	}
	op := db.ConversationSwitch{OperationID: p.OperationID, ExpectedEpoch: p.ExpectedEpoch, SourceSegment: a.ID, Request: request, ExpectedPickRevision: p.ExpectedPickRevision}
	if c.Switch != nil && p.ExpectedEpoch == c.Epoch && binding == nil && !p.AllowOfflineSource && !p.AutoFreshSegment &&
		s.logicalHistory().IdleSwitchTarget(ctx, c, s.convswitch()) {
		op.ReplaceIdleOperation = c.Switch.OperationID
	}
	if err = st.BeginConversationSwitch(ctx, machine, id, op); err != nil {
		if errors.Is(err, db.ErrConversationSwitchBusy) {
			return convswitch.Receipt{}, logicalRefusal(ctx, "busy")
		}
		return convswitch.Receipt{}, err
	}
	s.logicalHistory().LogicalChanged()
	s.historyWake()
	return convswitch.Started(p.OperationID, "preparing", c.Epoch), nil
}

func (s *Service) adoptLogicalSwitchSource(ctx context.Context, st logicalhistory.LogicalConversationStore, machine, id string, row proto.Session, known, offlineSource bool) (*db.LogicalConversation, error) {
	var err error
	var historyGen string
	var sourceEngine string
	if known && models.AssistantKind(sessionEngineAgent(row)) != "" {
		sourceEngine = proto.AssistantExecutionIdentity(sessionEngineAgent(row), row.SourceKind, row.SourceInstanceID, row.Launcher)
	}
	if !offlineSource {
		if models.AssistantKind(sessionEngineAgent(row)) == "" {
			return nil, logicalRefusal(ctx, "unknown_engine")
		}
		var page historyPage
		if err = s.logicalHistory().PhysicalCall(ctx, machine, DeviceSessionItems, map[string]any{"session_id": id, "limit": 1, "lazy_images": true}, &page); err != nil {
			return nil, err
		}
		historyGen = page.History
	} else {
		if hs, ok := s.store().(conversationHistoryStore); ok {
			if h, err := hs.ConversationHistory(ctx, machine, id); err == nil && h != nil {
				historyGen = h.History
			}
		}
		if !known {
			launcher := s.settings(ctx).Launcher
			agent := s.models().LauncherAgent(ctx, machine, launcher)
			if models.AssistantKind(agent) != "" {
				sourceEngine = proto.AssistantExecutionIdentity(agent, "", "", launcher)
			}
		}
	}
	if historyGen == "" {
		return nil, logicalRefusal(ctx, "missing_generation")
	}
	if sourceEngine == "" {
		return nil, logicalRefusal(ctx, "unknown_engine")
	}
	if known && !row.LogicalPlaceholder && s.isAssistantRow(row) {
		s.noteConversationSpaces(ctx, []db.ConversationSpace{{MachineID: machine, SessionID: id, Space: runSpace(row)}})
	}
	if err := st.AdoptConversationAliases(ctx, machine, id, randomHex(16), sourceEngine, historyGen, s.physicalAliases(machine)); err != nil {
		return nil, err
	}
	return st.LogicalConversation(ctx, machine, id)
}

// Keep room in the eight-connection pool for foreground traffic and node callbacks.
const logicalSweepAdvanceLimit = 4

// The loop is independent of the switch-enable setting: disabling new switches
// must not strand existing routing, queued messages or deferred closures.
func (s *Service) logicalSweep(ctx context.Context) {
	ctx = db.Background(ctx) // the manager's own work: the background pool (#18578)
	st, ok := s.store().(logicalhistory.LogicalSwitchStore)
	if !ok {
		return
	}
	rows, err := convswitch.SweepRows(ctx, st)
	if err != nil {
		return
	}
	candidates, err := st.ConversationPreparedCandidates(ctx)
	if err != nil {
		return
	}
	for _, candidate := range candidates {
		c, err := st.LogicalConversation(ctx, candidate.LogicalMachine, candidate.LogicalSession)
		if err != nil {
			continue
		}
		adopted := false
		if c != nil {
			for _, seg := range c.Segments {
				if seg.MachineID == candidate.MachineID && seg.SessionID == candidate.SessionID {
					adopted = true
					break
				}
			}
		}
		if adopted {
			_ = st.ConversationPreparedCandidateDone(ctx, candidate.MachineID, candidate.SessionID)
			continue
		}
		if c != nil && c.Switch != nil && c.Switch.OperationID == candidate.OperationID {
			continue
		}
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = s.logicalPhysical(switchProtocolPhysical(closeCtx, 0), candidate.MachineID, "session.close", map[string]any{"session_id": candidate.SessionID})
		cancel()
		if err == nil {
			_ = st.ConversationPreparedCandidateDone(ctx, candidate.MachineID, candidate.SessionID)
		}
	}
	// One read says which conversations have undelivered input, not an EXISTS for each of them (#22290). When it fails
	// none is advanced this sweep, as when every one of those reads failed.
	var pending map[[2]string]bool
	if len(rows) > 0 {
		if pending, err = st.ConversationsWithPendingInput(ctx); err != nil {
			rows = nil
		}
	}
	lh := s.logicalHistory()
	after := lh.SweepResumeKey()
	// Resume after the last admitted conversation so repeatedly failing switches
	// in the first rows cannot keep later conversations from getting a turn.
	start := slices.IndexFunc(rows, func(c db.LogicalConversation) bool {
		return c.MachineID == after[0] && c.SessionID == after[1]
	}) + 1
	for i := range rows {
		c := rows[(start+i)%len(rows)]
		key := [2]string{c.MachineID, c.SessionID}
		if !convswitch.NeedsSweep(c, pending[key]) {
			continue
		}
		capReached, busy := lh.BeginSweep(key, logicalSweepAdvanceLimit)
		if capReached {
			break
		}
		if busy {
			continue
		}
		go func(c db.LogicalConversation) {
			defer lh.EndSweep(key)
			run, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			if logicalhistory.ClearIntent(c.Switch) == nil && s.expireLogicalSwitch(run, st, &c, time.Now()) {
				next, err := st.LogicalConversation(run, c.MachineID, c.SessionID)
				if err != nil || next == nil || next.Switch != nil {
					return
				}
				c = *next
			}
			if err := s.advanceLogicalConversation(run, st, &c); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, db.ErrConversationEpoch) {
				s.logf("assistant: segment operation awaits reconciliation: %v", err)
				if op := c.Switch; op != nil {
					_ = st.NoteConversationSwitchError(ctx, c.MachineID, c.SessionID, op.OperationID, logicalSwitchErrorText(err))
				}
			}
		}(c)
	}
	closures, err := st.ConversationClosures(ctx)
	if err != nil {
		return
	}
	for _, key := range closures {
		closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err = s.logicalPhysical(switchProtocolPhysical(closeCtx, 0), key[0], "session.close", map[string]any{"session_id": key[1]})
		cancel()
		if err == nil {
			_ = st.ConversationClosureDone(ctx, key[0], key[1])
		}
	}
}

// logicalSwitchPrepareLimit bounds a switch that has not activated its target yet: past it, counted from the
// switch's start (conversation_switches.created_at, so kept across retries and restarts), the switch is rejected,
// its conversation goes back to its source and takes messages again (#15317), and the main conversation is told
// (logicalSwitchExpiredNotice). A healthy preparation takes seconds and its summary is bounded by
// logicalSummaryTimeout; thirty minutes, the earlier limit, let a stuck switch keep a conversation unreachable with
// nobody told. A variable so tests can shorten it.
var logicalSwitchPrepareLimit = 5 * time.Minute

func logicalSwitchErrorText(err error) string { return segmentrotate.SwitchErrorText(err) }

// logicalSourceMayBeRetired: c's active segment may carry the node's retirement mark, which a send must lift first.
// An activation retires its source before switching, so any switched conversation may; so may one whose prepared
// switch was cancelled after that retirement (its abandoned target is a second segment at the first epoch).
func logicalSourceMayBeRetired(c *db.LogicalConversation) bool {
	return c.Epoch > 1 || len(c.Segments) > 1
}

// expireLogicalSwitch rejects c's switch when it is still before activation (preparing, prepared, or an unconfirmed
// preparation) past logicalSwitchPrepareLimit, so the switch ends with a reason instead of retrying for good and
// a batch item waiting on it ends refused. An activated switch, its first-turn delivery and an ambiguous input
// delivery are never timed out. It reports whether it handled this pass: a cancel that could not take the lock is
// retried on the next sweep rather than racing a new attempt.
func (s *Service) expireLogicalSwitch(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation, now time.Time) bool {
	op := c.Switch
	if op == nil || op.ExpectedEpoch != c.Epoch || op.CreatedAt.IsZero() || now.Sub(op.CreatedAt) < logicalSwitchPrepareLimit {
		return false
	}
	if op.Phase != "preparing" && op.Phase != "prepared" && op.Phase != "in_doubt" {
		return false
	}
	reason := convswitch.ExpiredReason(op, logicalSwitchPrepareLimit)
	cancelled, err := st.CancelConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID, op.ExpectedEpoch, reason)
	if err != nil {
		s.logf("assistant: switch %s past its limit: cancel: %v", op.OperationID, err)
		return true
	}
	if !cancelled {
		return true
	}
	s.logf("assistant: switch %s of %s/%s ended: %s", op.OperationID, c.MachineID, short(c.SessionID), reason)
	s.followHandoffEnded(c, op, reason)
	s.afterLogicalSwitchCancel(ctx, st, c.MachineID, c.SessionID)
	if logicalhistory.ClearIntent(op) != nil {
		s.logicalHistory().ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	} else {
		s.logicalSwitchExpiredNotice(ctx, c, op)
	}
	s.logicalHistory().LogicalChanged()
	s.publishSoon()
	s.historyWake() // messages queued during the switch go to the source now
	return true
}

func (s *Service) logicalSwitchNoticeContext(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch) (title, target, source string, targets []string) {
	var p logicalSwitchRequest
	if clear := logicalhistory.ClearIntent(op); clear != nil {
		p = clear.Target
	} else {
		_ = json.Unmarshal(op.Request, &p)
	}
	l := s.lang(ctx)
	if row, ok := s.session(ctx, c.MachineID, c.SessionID); ok {
		title = strings.TrimSpace(row.Title)
	}
	if title == "" {
		titles, _ := s.conversationTitles()
		names := s.directionNames(ctx, s.settings(ctx), titles, true)
		title = cmp.Or(strings.TrimSpace(names[c.SessionID]), strings.TrimSpace(titles[c.SessionID].title), i18n.T(l, "assistant-conversation_segments.switch_expired_untitled"))
	}
	for _, seg := range c.Segments {
		if seg.ID == op.SourceSegment {
			source = seg.Launcher
			break
		}
	}
	if source == "" {
		if a, ok := c.Active(); ok {
			source = a.Launcher
		}
	}
	if main := s.settings(ctx).Main; main != "" {
		targets = append(targets, main)
	}
	if !slices.Contains(targets, c.SessionID) {
		targets = append(targets, c.SessionID)
	}
	return title, cmp.Or(p.Launcher, "?"), cmp.Or(source, "?"), targets
}

// logicalSwitchExpiredNotice tells the owner that c's switch ran out of time and was rolled back: in the main
// conversation, so a conversation that could not take messages is never left unnoticed, and in c itself when that
// is another conversation. Each notice is written once per operation, however often the sweep comes back.
func (s *Service) logicalSwitchExpiredNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch) {
	l := s.lang(ctx)
	title, target, source, targets := s.logicalSwitchNoticeContext(ctx, c, op)
	text := i18n.T(l, "assistant-conversation_segments.switch_expired_notice", i18n.Args{
		"title": title, "target": target, "source": source, "limit": logicalSwitchPrepareLimit.Round(time.Second).String()})
	for _, conversation := range targets {
		id := "switch-expired-" + op.OperationID + "-" + conversation
		if _, err := s.appendFeedOnce(ctx, id, conversation, feedNotice, "", noticeBody{Text: text}); err != nil {
			s.logf("assistant: switch %s past its limit: notice in %s: %v", op.OperationID, short(conversation), err)
		}
	}
}

// logicalSwitchRejectedNotice tells the owner that c's switch was deterministically rejected (for example,
// preparation refused/unavailable or first-turn delivery refused) and stayed on its source launcher: in the main
// conversation and in c itself when that is another conversation.
func (s *Service) logicalSwitchRejectedNotice(ctx context.Context, c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	if c == nil || op == nil || logicalhistory.ClearIntent(op) != nil {
		return
	}
	title, target, source, targets := s.logicalSwitchNoticeContext(ctx, c, op)
	text := convswitch.RejectedNoticeText(s.lang(ctx), title, target, source, reason, op.Error)
	key := convswitch.RejectionNoticeKey(c, op, reason)
	for _, conversation := range targets {
		id := "switch-rejected-" + key + "-" + conversation
		if _, err := s.appendFeedOnce(ctx, id, conversation, feedNotice, "", noticeBody{Text: text}); err != nil {
			s.logf("assistant: switch %s rejected: notice in %s: %v", op.OperationID, short(conversation), err)
		}
	}
}

func (s *Service) rejectLogicalSwitchPreparation(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation, op *db.ConversationSwitch, clear *logicalhistory.DirectionClearIntent, storedReason string, cause error, unclaimedOnly ...bool) error {
	if err := convswitch.RejectPreparation(ctx, st, c.MachineID, c.SessionID, op.OperationID, storedReason, len(unclaimedOnly) > 0 && unclaimedOnly[0]); err != nil {
		return err
	}
	if clear != nil {
		s.logicalHistory().ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
	} else {
		detail := convswitch.RejectionDetail(storedReason, cause)
		s.logicalSwitchRejectedNotice(ctx, c, op, detail)
		s.followHandoffEnded(c, op, detail)
	}
	s.logicalHistory().LogicalChanged()
	s.publishSoon()
	s.historyWake()
	return nil
}

// afterLogicalSwitchCancel rebinds a conversation whose switch was cancelled before activation: it stops following
// an abandoned target and lifts a retirement its source may already carry.
func (s *Service) afterLogicalSwitchCancel(ctx context.Context, st logicalhistory.LogicalSwitchStore, machine, id string) {
	if next, err := st.LogicalConversation(ctx, machine, id); err == nil && next != nil {
		rebind, cancel := context.WithTimeout(ctx, 5*time.Second)
		s.restoreLogicalSource(rebind, next, 3)
		s.logicalHistory().LogicalRebind(rebind, next)
		cancel()
	}
	s.logicalHistory().LogicalChanged()
	s.historyWake()
}

// restoreAfterCancelledRetire runs where a prepared switch's own retire of its source has returned but the switch
// did not activate. If the switch was cancelled meanwhile (its source still active), it lifts the retirement again:
// the cancel's own restore can run before that retire lands on the node, or meet the node busy with it, and nothing
// else lifts the mark at the first epoch until the next send.
func (s *Service) restoreAfterCancelledRetire(ctx context.Context, st logicalhistory.LogicalSwitchStore, machine, id, operation string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	op, err := st.ConversationSwitch(ctx, machine, id, operation)
	if err != nil || op == nil || op.Phase != "rejected" {
		return
	}
	c, err := st.LogicalConversation(ctx, machine, id)
	if err != nil || c == nil {
		return
	}
	if a, ok := c.Active(); !ok || a.ID != op.SourceSegment {
		return
	}
	s.restoreLogicalSource(ctx, c, 5)
	s.logicalHistory().LogicalRebind(ctx, c)
}

// restoreLogicalSource lifts the node's retirement mark from c's active segment, trying up to attempts times: the
// node refuses it while another call on that conversation holds its lock.
func (s *Service) restoreLogicalSource(ctx context.Context, c *db.LogicalConversation, attempts int) {
	a, ok := c.Active()
	if !ok || !logicalSourceMayBeRetired(c) {
		return
	}
	var err error
	for try := range attempts {
		if try > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
		if _, err = s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID}); err == nil {
			return
		}
	}
	s.logf("assistant: %s/%s keeps its retirement until its next send: %v", c.MachineID, short(c.SessionID), err)
}

// sealLogicalSource tells the node of a segment an activation retired that the conversation moved on to epoch: from
// then on it refuses a restore or a send from an earlier epoch (its MinSegmentEpoch), such as one a manager paused
// past its lease's TTL sends late. Best effort: a node from before treats it as the retire it already applied, and
// an unreachable node keeps the retirement mark, which refuses sends anyway.
func (s *Service) sealLogicalSource(ctx context.Context, source logwire.Segment, epoch int64) {
	sealCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	_, _ = s.logicalPhysical(switchProtocolPhysical(sealCtx, epoch), source.MachineID, "assistant.segment.retire", map[string]any{"session_id": source.SessionID, "superseded_at_epoch": epoch})
}

func (s *Service) advanceLogicalConversation(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation) error {
	if logicalhistory.ClearIntent(c.Switch) != nil {
		return s.logicalHistory().AdvanceDirectionClear(ctx, st, c, c.Switch.OperationID)
	}
	return s.advanceLogicalSwitch(ctx, st, c, nil)
}

func (s *Service) advanceLogicalSwitch(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation, clear *logicalhistory.DirectionClearIntent) error {
	unresolved, unresolvedErr := st.ConversationUnresolvedInput(ctx, c.MachineID, c.SessionID)
	if unresolvedErr != nil {
		return unresolvedErr
	}
	// A pre-upgrade switch may already be preparing with a source delivery in
	// doubt. Coordinate that input before preparation/activation can block drain.
	if unresolved != nil {
		if active, ok := c.Active(); ok {
			return s.logicalHistory().ReconcileLogicalInput(ctx, st, c, active, *unresolved)
		}
		return nil
	}
	for _, seg := range c.Segments {
		if seg.ClosePending {
			closeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			_, err := s.logicalPhysical(switchProtocolPhysical(closeCtx, 0), seg.MachineID, "session.close", map[string]any{"session_id": seg.SessionID})
			cancel()
			if err == nil {
				_ = st.ConversationSegmentClosed(ctx, seg.ID)
			}
		}
	}
	op := c.Switch
	var p logicalSwitchRequest
	if op != nil && c.Epoch == op.ExpectedEpoch {
		if clear != nil {
			p = clear.Target
		} else if err := json.Unmarshal(op.Request, &p); err != nil {
			return err
		}
	}
	if op != nil && (op.Phase == "preparing" || op.Phase == "in_doubt" && c.Epoch == op.ExpectedEpoch) {
		if p.PermissionMode == "" {
			source, _ := s.session(ctx, c.MachineID, c.SessionID)
			p.PermissionMode = cmp.Or(source.PermissionMode, "default")
		}
		handoff, claimed, err := st.ConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID)
		if err != nil {
			return err
		}
		expire := func() bool { return s.expireLogicalSwitch(ctx, st, c, time.Now()) }
		rejectUnhealthy := func(cause error, unclaimed bool) error {
			return s.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "target unhealthy", cause, unclaimed)
		}
		if clear == nil && !claimed && p.MachineID != "" && p.Launcher != "" {
			nextHandoff, nowClaimed, done, gateErr := convswitch.PrepareHealthBeforeHandoff(ctx, st, s.models(), c, op, p.MachineID, p.Launcher, logicalSwitchPrepareLimit, expire, rejectUnhealthy)
			if done || gateErr != nil {
				return gateErr
			}
			if nowClaimed {
				handoff, claimed = nextHandoff, true
			}
		}
		if clear != nil && len(handoff) == 0 {
			if err := s.logicalHistory().PrepareDirectionClear(ctx, st, c, clear); err != nil {
				return err
			}
			current, err := st.ConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID)
			if err != nil || current == nil || current.Phase == "rejected" {
				return err
			}
		} else if len(handoff) == 0 && p.Carry == assistantwire.SegmentCarryNone {
			// Keep the visible segment history, but never forward even a pending zero-turn handoff.
			if err = st.PutConversationHandoff(ctx, c.MachineID, c.SessionID, op.OperationID, json.RawMessage(logicalhistory.DirectionClearHandoff)); err != nil {
				return err
			}
		} else if len(handoff) == 0 {
			// Resolve once for both forwarding and creation. The original carry still controls explicit rotation.
			carry := p.Carry
			if carry == assistantwire.SegmentCarryUnset && settings.BoolOn(s.settings(ctx).SwitchReferenceHandoff) {
				carry = assistantwire.SegmentCarryReference
			}
			summaryTarget := s.convswitch().SummaryTarget(ctx, c.MachineID, c.SessionID, op.OperationID)
			if source, ok := c.Active(); ok && carry != assistantwire.SegmentCarryReference && s.logicalHistory().IsZeroTurnPreparedSegment(ctx, c, source) {
				prev, err := st.ConversationPendingHandoff(ctx, c.MachineID, c.SessionID, source.ID)
				if err != nil && c.ClearFloorSeq != nil {
					return err
				}
				if len(prev) > 0 {
					handoff, err = segmentrotate.ForwardHandoff(prev, source.MachineID, p.MachineID)
					if err != nil {
						return err
					}
				}
			}
			if len(handoff) == 0 {
				h, err := s.logicalSwitchHandoff(ctx, st, c, p.MachineID, carry)
				if err != nil {
					return err
				}
				h.OpenTodos = s.segmentTodos(ctx, c.SessionID, c.MachineID, h.Summary)
				if s.settings(ctx).workGuideOn() {
					h.WorkflowProtocols = segmentrotate.FormatWorkflowProtocols([]string{segmentrotate.DefaultWorkGuideProtocolSummary(string(s.lang(ctx)))})
				}
				handoff, err = json.Marshal(boundLogicalHandoff(h))
				if err != nil {
					return err
				}
			}
			if err = st.PutConversationHandoff(ctx, c.MachineID, c.SessionID, op.OperationID, handoff); err != nil {
				return err
			}
			if source, fallback := convswitch.SummaryMeta(handoff); source != "" || fallback != "" {
				s.convswitch().RecordSummary(ctx, summaryTarget, source, fallback)
			}
		}
		method := "assistant.segment.receipt"
		instructions := make(map[string]any)
		// notes: the preparation's move of a leader's notes block (direction_notes.go, #31715). The target is a new
		// process, so its policy takes the direction's notes as a send that finds the leader idle would, not the block
		// the source was last given; the first input keeps that policy (applyPreparedLeadPolicy). The move counts once
		// the node has the prepared policy or may have it, and is put back when the preparation never went.
		var notes *notesCarry
		defer func() { s.notesSendOutcome(ctx, notes, false) }()
		if !claimed {
			pctx := ctx
			var carry *notesCarry
			leader := s.supervisionRoleOf(ctx, c.SessionID).IsLeader()
			if leader {
				pctx, carry = withNotesCarry(ctx)
			}
			policyErr := s.putSupervisionInstructions(pctx, c.MachineID, c.SessionID, instructions)
			var preparedPolicy string
			if leader {
				preparedPolicy, _ = instructions["supervision_instructions"].(string)
			}
			var won bool
			won, err = st.ClaimConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID, preparedPolicy)
			if err == nil && won && policyErr == nil {
				notes = carry
			} else {
				s.notesSendOutcome(ctx, carry, false)
			}
			if err != nil {
				return err
			}
			if won {
				if policyErr != nil {
					_ = s.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "preparation unavailable", policyErr)
					return policyErr
				}
				method = "assistant.segment.prepare"
			}
		}
		params := map[string]any{"operation_id": logicalNodeOperation(c, op.OperationID), "launcher": p.Launcher, "model": p.Model, "effort": p.Effort, "permission_mode": p.PermissionMode}
		s.withSwitchExec(ctx, params, p)
		if err := s.fingerprintSegmentTurn(ctx, params); err != nil {
			s.logf("[%s] %s: prepared segment's model: %v", c.MachineID, short(c.SessionID), err)
		}
		if method == "assistant.segment.prepare" {
			row, _ := s.session(ctx, c.MachineID, c.SessionID)
			params["title"] = row.Title
			params["origin"], params["origin_known"] = s.managerOriginDecision(ctx, c.MachineID, c.SessionID, "", false)
			maps.Copy(params, instructions)
			s.putSegmentProcessPolicies(ctx, c, params, clear != nil || p.Carry == assistantwire.SegmentCarryNone)
			if p.ConfigDir != "" {
				params["config_dir"] = p.ConfigDir
			}
			if seat, _ := s.activeSupervisor(ctx, c.SessionID); seat.IsSpace() {
				row.Space = seat.Space
			}
			cwd, _, err := s.prepareSpaceOnce(ctx, p.MachineID, row.Space, false, p.Carry.Valid())
			if errors.Is(err, errSegmentSkillsMissing) {
				// The node requested the missing files. Fetch them before the new process discovers skills.
				cwd, _, err = s.prepareSpaceOnce(ctx, p.MachineID, row.Space, false, true)
			}
			if err != nil {
				_ = s.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, "preparation unavailable", err)
				return err
			}
			params["cwd"] = cwd
		}
		// The durable claim allows one start. A saved positive receipt survives
		// manager and node restarts. The node prepares an empty, private session
		// and may call back into the hub, so release the DB connection before the RPC.
		targetSession, err := st.ConversationPreparedSession(ctx, c.MachineID, c.SessionID, op.OperationID, p.MachineID, c.Epoch)
		if err != nil {
			return err
		}
		if targetSession == "" {
			if p.AllowOfflineSource && method == "assistant.segment.prepare" && !s.machineFallbackReady(ctx, c, p) {
				return s.cancelMachineFallback(ctx, st, c)
			}
			callCtx, cancelCall := ctx, func() {}
			if clear == nil && method == "assistant.segment.prepare" {
				var done bool
				var gateErr error
				if callCtx, cancelCall, done, gateErr = convswitch.PrepareHealthBeforeRPC(ctx, s.models(), op, p.MachineID, p.Launcher, logicalSwitchPrepareLimit, expire, rejectUnhealthy); done || gateErr != nil {
					return gateErr
				}
			}
			raw, err := s.logicalPhysical(switchProtocolPhysical(callCtx, c.Epoch), p.MachineID, method, params)
			cancelCall()
			// A failed receipt lookup leaves the earlier prepare unconfirmed. Only
			// a definite failure of the initial prepare can reject it here.
			if err != nil && method == "assistant.segment.prepare" && logicalNotTaken(err) {
				if p.MachineFallback != nil {
					s.models().NoteAssistantSignInRefusal(ctx, p.MachineID, p.Launcher, params, busError(err))
				}
				reason, refusal := "preparation refused", (*rpc.Error)(nil)
				if clear != nil && errors.As(busError(err), &refusal) && refusal.Code == proto.TurnErrorNotLoggedIn {
					reason = logicalhistory.ClearNotLoggedIn // a Clear keeps the node's reason for its receipt (directionClearReceipt)
				}
				return s.rejectLogicalSwitchPreparation(ctx, st, c, op, clear, reason, err)
			}
			s.notesSendOutcome(ctx, notes, true) // the node runs the prepared policy, or may (in doubt)
			notes = nil
			if err != nil {
				_ = st.ResolveConversationPreparation(ctx, c.MachineID, c.SessionID, op.OperationID, "in_doubt", "preparation receipt pending")
				return err
			}
			var reply struct {
				SessionID string `json:"session_id"`
				Prepared  bool   `json:"prepared"`
			}
			if json.Unmarshal(raw, &reply) != nil || !reply.Prepared || reply.SessionID == "" {
				return nil
			}
			targetSession = reply.SessionID
			// Keep the positive receipt even if cancellation or deletion won during the
			// RPC. Mapping checks authority again, and the sweep closes an orphan.
			save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err = st.RecordConversationPreparedCandidate(save, db.ConversationPreparedCandidate{
				MachineID: p.MachineID, SessionID: targetSession,
				LogicalMachine: c.MachineID, LogicalSession: c.SessionID, OperationID: op.OperationID,
			})
			cancel()
			if err != nil {
				return err
			}
		}
		source, ok := c.Active()
		if !ok {
			return logicalRefusal(ctx, "unavailable")
		}
		target, err := s.logicalTarget(ctx, p.MachineID, p.Launcher)
		if p.AllowOfflineSource && (err != nil || !target.SupervisionPolicy || !s.machineFallbackValid(ctx, c.MachineID, c.SessionID, c, p)) {
			return s.cancelMachineFallback(ctx, st, c)
		}
		if err != nil {
			return err
		}
		// Record a provisional bound for preparation. A clear measures the final end after retirement.
		var tailSeq int
		if p.AllowOfflineSource {
			tailSeq = p.MachineFallback.TailSeq
		} else if tailSeq, err = s.logicalSwitchTail(ctx, c, source); err != nil {
			return err
		}
		var prepared logwire.Segment
		prepared.ID = randomHex(16)
		prepared.MachineID = p.MachineID
		prepared.SessionID = targetSession
		prepared.Engine = target.Engine
		prepared.Launcher = p.Launcher
		prepared.Model = p.Model
		prepared.Effort = p.Effort
		if p.FollowsDefault {
			prepared.Model, prepared.Effort = "", "" // it follows the defaults, with no model of its own (follow_handoff.go)
		}
		prepared.PermissionMode = p.PermissionMode
		if err = st.PrepareConversationSegment(ctx, c.MachineID, c.SessionID, op.OperationID, prepared, db.SegmentRoute{Runtime: p.Runtime, Channel: p.Channel}, tailSeq); err != nil {
			return err
		}
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil || c == nil || c.Switch == nil || c.Switch.OperationID != op.OperationID {
			return err
		}
		op = c.Switch
	}
	if op != nil && op.Phase == "prepared" {
		// Card creation/approval is fenced by this durable unfinished operation.
		for _, ix := range s.pendingInteractions() {
			if ix.MachineID == c.MachineID && ix.SessionID == c.SessionID {
				if clear != nil {
					return s.logicalHistory().RejectDirectionClear(ctx, st, c, logicalhistory.ClearInteractionPending)
				}
				return logicalRefusal(ctx, "busy")
			}
		}
		if source, ok := c.Active(); ok {
			_, err := s.logicalPhysical(switchProtocolPhysical(ctx, c.Epoch), source.MachineID, "assistant.segment.retire", map[string]any{"session_id": source.SessionID, "operation_id": op.OperationID})
			if err != nil && (clear != nil || !errors.Is(err, apierr.ErrOffline) && !errors.Is(busError(err), apierr.ErrOffline) && !errors.Is(busError(err), rpc.ErrClosed)) {
				if clear != nil && logicalNotTaken(err) {
					code := assistantwire.CodeConversationBusy
					if s.logicalHistory().ClearHasInteraction(c.MachineID, c.SessionID, source.MachineID, source.SessionID) {
						code = logicalhistory.ClearInteractionPending
					}
					return s.logicalHistory().RejectDirectionClear(ctx, st, c, code)
				}
				// The retire may still have landed on the node.
				s.restoreAfterCancelledRetire(ctx, st, c.MachineID, c.SessionID, op.OperationID)
				return err
			}
		}
		if p.AllowOfflineSource && !s.machineFallbackReady(ctx, c, p) {
			return s.cancelMachineFallback(ctx, st, c)
		}
		var activationErr error
		if clear == nil {
			activationErr = st.ActivateConversationSegment(ctx, c.MachineID, c.SessionID, op.OperationID, c.Epoch)
		} else {
			activationErr = s.logicalHistory().ActivateDirectionClear(ctx, st, c)
		}
		if activationErr != nil {
			if errors.Is(activationErr, db.ErrConversationEpoch) {
				s.restoreAfterCancelledRetire(ctx, st, c.MachineID, c.SessionID, op.OperationID)
			}
			return activationErr
		}
		if p.Carry.Valid() {
			// Standing memory is pinned by public identity, which survives the rotation.
			s.live.standing.Reset(c.MachineID, c.SessionID)
		}
		if isMainSession(s.settings(ctx), c.MachineID, c.SessionID) {
			s.retireOpenPlans(ctx, c.SessionID)
		}
		s.resumeSetupRelays(ctx, "", c.SessionID) // what waited there for another launcher goes in
		retiredEpoch := c.Epoch
		source, hadSource := c.Active()
		var err error
		c, err = st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return err
		}
		if hadSource && c != nil {
			s.sealLogicalSource(ctx, source, retiredEpoch+1)
		}
		s.logicalHistory().LogicalRebind(ctx, c)
		if clear != nil && c != nil {
			defer s.logicalHistory().ResumeDirectionClearDeliveries(c.MachineID, c.SessionID)
			s.logicalHistory().ClearSignedOutNotice(ctx, c, op.OperationID, clear)
		}
		if c != nil && s.supervises(ctx, c.SessionID) {
			s.syncAgyIdleCompactionToNodes(ctx)
		}
	}
	if c == nil {
		return nil
	}
	if c.Switch == nil {
		if active, ok := c.Active(); ok && s.logicalHistory().IsVanishedZeroTurnSegment(ctx, c, active) {
			if pending, err := st.ConversationInputPending(ctx, c.MachineID, c.SessionID); err == nil && pending {
				if _, err := s.beginZeroTurnRecoverySwitch(ctx, st, c, active); err != nil {
					return err
				}
				s.historyWake()
				return nil
			}
		}
	}
	return s.drainLogicalInput(ctx, st, c)
}

// logicalSwitchTail asks for a proven physical end. A reserved empty session can lack a transcript.
func (s *Service) logicalSwitchTail(ctx context.Context, c *db.LogicalConversation, source logwire.Segment) (int, error) {
	var tail historyPage
	var tailSeq int
	err := s.logicalHistory().PhysicalCall(ctx, source.MachineID, DeviceSessionItems, map[string]any{"session_id": source.SessionID, "limit": 1, "lazy_images": true}, &tail)
	if err == nil && tail.ToSeq != nil && !tail.MoreAfter {
		tailSeq = *tail.ToSeq
	} else if s.isZeroTurnEmptyTail(ctx, c, source, tail, err) {
		tailSeq = 0
	} else if err != nil {
		return 0, err
	} else {
		return 0, logicalRefusal(ctx, "missing_generation")
	}
	return tailSeq, nil
}

func (s *Service) isZeroTurnEmptyTail(ctx context.Context, c *db.LogicalConversation, source logwire.Segment, tail historyPage, err error) bool {
	emptyPage := err == nil && (tail.ToSeq == nil || *tail.ToSeq == 0) && len(tail.Items) == 0
	missingTranscript := err != nil && logicalhistory.IsMissingTranscriptErr(err)
	return (emptyPage || missingTranscript) && s.logicalHistory().IsZeroTurnPreparedSegment(ctx, c, source)
}

func (s *Service) beginZeroTurnRecoverySwitch(ctx context.Context, st logicalhistory.LogicalConversationStore, c *db.LogicalConversation, active logwire.Segment, wrote ...*bool) (*db.LogicalConversation, error) {
	launcher := active.Launcher
	if launcher == "" {
		launcher = proto.AssistantEngineKind(active.Engine)
	}
	if active.MachineID == "" || launcher == "" {
		return nil, logicalRefusal(ctx, "unavailable")
	}
	target, err := s.logicalTarget(ctx, active.MachineID, launcher)
	if err != nil {
		return nil, err
	}
	role, err := s.logicalRoleRequired(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return nil, err
	}
	if role && !target.SupervisionPolicy {
		return nil, s.supervisionRuntimeRefusal(ctx, active.MachineID)
	}
	configDir, err := s.models().SwitchConfigDir(ctx, target.Engine, "")
	if err != nil {
		return nil, err
	}
	p := logicalSwitchRequest{
		OperationID:    "zero-turn-recover-" + randomHex(12),
		ExpectedEpoch:  c.Epoch,
		MachineID:      active.MachineID,
		Launcher:       launcher,
		Model:          active.Model,
		Effort:         active.Effort,
		PermissionMode: active.PermissionMode,
		ConfigDir:      configDir,
	}
	request, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	beginErr := st.BeginConversationSwitch(ctx, c.MachineID, c.SessionID, db.ConversationSwitch{
		OperationID: p.OperationID, ExpectedEpoch: c.Epoch, SourceSegment: active.ID, Request: request,
	})
	if beginErr != nil && !errors.Is(beginErr, db.ErrConversationSwitchBusy) && !errors.Is(beginErr, db.ErrConversationEpoch) {
		if len(wrote) > 0 && wrote[0] != nil {
			*wrote[0] = true
		}
		return nil, beginErr
	}
	if beginErr == nil && len(wrote) > 0 && wrote[0] != nil {
		*wrote[0] = true
	}
	s.logicalHistory().LogicalChanged()
	next, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return nil, err
	}
	if next == nil || next.Deleted {
		return nil, db.ErrConversationDeleted
	}
	return next, nil
}

func (s *Service) drainLogicalInput(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation) (retErr error) {
	a, ok := c.Active()
	if !ok {
		return nil
	}
	unresolved, err := st.ConversationUnresolvedInput(ctx, c.MachineID, c.SessionID)
	if err != nil {
		return err
	}
	if unresolved != nil {
		return s.logicalHistory().ReconcileLogicalInput(ctx, st, c, a, *unresolved)
	}
	if c.Switch != nil && c.Switch.Phase != "active" {
		return nil
	}
	pending, err := st.ConversationInputPending(ctx, c.MachineID, c.SessionID)
	if err != nil || !pending {
		return err
	}
	vanishedActiveTarget := c.Switch != nil && c.Switch.Phase == "active" && s.logicalHistory().IsVanishedZeroTurnSegment(ctx, c, a)
	delivery, ok := st.(logicalhistory.LogicalDeliveryStore)
	if !ok {
		return logicalRefusal(ctx, "unavailable")
	}
	input, err := st.ClaimConversationInput(ctx, c.MachineID, c.SessionID, c.Epoch)
	if err != nil || input == nil {
		return err
	}
	defer s.publishSoon() // its row's undelivered bubble moves on: awaiting its receipt, then gone or expired
	// Until the input call is attempted, local validation/restore failures prove
	// no message was sent. Do not strand that input as an ambiguous crash claim.
	dispatched := false
	defer func() {
		if retErr == nil || dispatched {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		operation := ""
		if c.Switch != nil {
			operation = c.Switch.OperationID
		}
		if err := delivery.RequeueClaimedConversationInput(cleanup, c.MachineID, c.SessionID, c.Epoch, *input, operation); err != nil {
			retErr = errors.Join(retErr, err)
			return
		}
		if c.Switch != nil {
			if next, err := st.LogicalConversation(cleanup, c.MachineID, c.SessionID); err == nil {
				s.logicalHistory().LogicalRebind(cleanup, next)
			}
		}
		s.historyWake()
	}()
	var queued logicalInput
	if err = json.Unmarshal(input.Payload, &queued); err != nil {
		return err
	}
	if queued.Transport != nil {
		ctx = context.WithValue(ctx, logicalTransportKey{}, *queued.Transport)
	}
	if queued.Method == DeviceAssistantSend && queued.Wake == nil {
		queued.Wake, err = s.queuedRoutedWake(ctx, c.SessionID, queued.Params)
		if err != nil {
			return err
		}
	}
	if queued.Wake != nil {
		ctx = context.WithValue(ctx, routedWakeKey{}, *queued.Wake)
	}
	handoff, err := convswitch.InputHandoff(ctx, st, c, a.ID)
	if err != nil {
		return err
	}
	var h segmentHandoff
	hasHandoff := c.Switch != nil || len(handoff) > 0
	if hasHandoff {
		if err = json.Unmarshal(handoff, &h); err != nil {
			return err
		}
	}
	notesTaken := false
	pctx := ctx
	if h.PreparedSupervision == "" || !s.supervisionRoleOf(ctx, c.SessionID).IsLeader() {
		var carry *notesCarry
		pctx, carry = withNotesCarry(ctx)
		defer func() { s.notesSendOutcome(ctx, carry, notesTaken) }()
	}
	if err = s.putSupervisionInstructions(pctx, c.MachineID, c.SessionID, queued.Params); err != nil {
		return err
	}
	if a.Ordinal > 1 {
		route := c.Route(a.ID)
		pick := models.ModelPick{Launcher: a.Launcher, Runtime: route.Runtime, Channel: route.Channel, Model: a.Model, Effort: a.Effort}
		follows, purpose := s.followsDefault(ctx, c.MachineID, c.SessionID)
		follows = follows && !s.schedule().KeepsFollowupModel(ctx, c.MachineID, c.SessionID, queued.Params)
		if s.models().QueuedSegmentSend(ctx, purpose, c.MachineID, c.SessionID, a.MachineID, pick, a.Engine, a.PermissionMode, follows, queued.Params, s.segmentEngine(ctx, a.MachineID)) {
			s.withSwitchExec(ctx, queued.Params, logicalSwitchRequest{Runtime: route.Runtime, Channel: route.Channel, Model: a.Model, Effort: a.Effort})
			// Fingerprinted like the preparation and a direct send.
			if err := s.fingerprintSegmentTurn(ctx, queued.Params); err != nil {
				s.logf("[%s] %s: queued input's segment model: %v", c.MachineID, short(c.SessionID), err)
			}
		}
		s.putSegmentProcessPolicies(ctx, c, queued.Params, h.Clear)
		// The active segment's mode is inherited state, not the queued caller's explicit choice. A Claude segment uses
		// the current default; non-Claude and external segments keep their legacy generic mode without a resume default.
		delete(queued.Params, assistantwire.PermissionModeExplicitParam)
		defaultMode, _ := queued.Params[assistantwire.DefaultPermissionModeParam].(string)
		useDefault := defaultMode != "" && !proto.IsExternalLauncher(a.Launcher) && s.startPermissionModeSupported(ctx, a.MachineID, a.Launcher, defaultMode)
		if useDefault && a.Launcher != "" && a.Launcher != "claude" {
			agent := s.models().LauncherAgent(models.WithUnhidden(ctx, a.Launcher), a.MachineID, a.Launcher)
			useDefault = agent == "" || agent == "claude"
		}
		if useDefault && a.Ordinal != c.ClearFloorOrdinal {
			delete(queued.Params, "permission_mode")
		} else {
			delete(queued.Params, assistantwire.DefaultPermissionModeParam)
		}
	}
	preparedApplied := false
	if hasHandoff {
		preparedApplied = h.applyPreparedLeadPolicy(queued.Params, s.supervisionRoleOf(ctx, c.SessionID).IsLeader())
		if !h.Clear {
			text, _ := queued.Params["text"].(string)
			queued.Params["text"] = renderLogicalHandoff(string(s.lang(ctx)), h.mainHandoff, text)
		}
	}
	// Claim -> lease -> RPC -> settle (#18578): the input_drain lease fences activation and the input's expiry while
	// it goes, and no transaction is open during the node call.
	var sendErr error
	lease, current, err := s.logicalHistory().AcquireLogicalLease(ctx, st, c.MachineID, c.SessionID, c.Epoch, db.LeaseInputDrain, queued.Method, input.ClientMsgID, false)
	if err != nil {
		return err
	}
	err = func() error {
		defer lease.Release()
		active, ok := current.Active()
		if !ok || active.ID != a.ID {
			return db.ErrConversationEpoch
		}
		valid, err := delivery.ConversationInputClaimCurrent(lease.LeaseCtx(), c.MachineID, c.SessionID, c.Epoch, *input)
		if err != nil {
			return err
		}
		if !valid {
			return db.ErrConversationEpoch
		}
		if err := s.checkRoutedWake(lease.LeaseCtx(), queued.Method); err != nil {
			// Withdrawal is independent of the activated target's ability to receive input.
			dispatched, sendErr = true, err
			return nil
		}
		if vanishedActiveTarget && current.Switch != nil && current.Switch.Phase == "active" && s.logicalHistory().PhysicalSegmentMissing(lease.LeaseCtx(), active) {
			return logicalRefusal(ctx, "unavailable")
		}
		if logicalSourceMayBeRetired(current) {
			if _, err := s.logicalPhysical(leasedPhysical(lease), a.MachineID, "assistant.segment.restore", map[string]any{"session_id": a.SessionID}); err != nil {
				return err
			}
		}
		if active.Ordinal > 1 {
			marker, ok := s.store().(logicalhistory.LogicalSegmentInputStore)
			if !ok {
				return logicalRefusal(ctx, "unavailable")
			}
			if err := marker.MarkConversationSegmentDispatched(lease.LeaseCtx(), c.MachineID, c.SessionID, active.ID); err != nil {
				return err
			}
		}
		dispatched = true
		_, sendErr = s.logicalPhysical(leasedPhysical(lease), a.MachineID, queued.Method, cloneLogicalParams(queued.Params, a))
		if !preparedApplied && (sendErr == nil || (!errors.Is(sendErr, errStandalonePermissionStale) && !logicalNotTaken(sendErr))) {
			notesTaken = true
		}
		return nil
	}()
	if err != nil {
		return err
	}
	outcome := "accepted"
	if sendErr != nil {
		outcome = "in_doubt"
		if errors.Is(sendErr, errStandalonePermissionStale) || logicalNotTaken(sendErr) {
			outcome = "rejected"
		}
	}
	operation := ""
	if c.Switch != nil && !errors.Is(sendErr, errStandalonePermissionStale) {
		operation = c.Switch.OperationID
	}
	startupRefused := outcome == "rejected" && logicalStartupRefused(sendErr)
	if startupRefused {
		outcome = db.ConversationDeliveryStartupRefused
	}
	if err = delivery.ResolveClaimedConversationDelivery(ctx, c.MachineID, c.SessionID, c.Epoch, *input, operation, outcome); err != nil {
		return err
	}
	if c.Switch != nil {
		next, err := st.LogicalConversation(ctx, c.MachineID, c.SessionID)
		if err != nil {
			return err
		}
		s.logicalHistory().LogicalRebind(ctx, next)
		if operation != "" && (outcome == "rejected" || startupRefused) && logicalhistory.ClearIntent(c.Switch) == nil {
			detail := "first turn refused"
			if sendErr != nil {
				if text := strings.TrimSpace(logicalSwitchErrorText(sendErr)); text != "" {
					detail = text
				}
			}
			s.logicalSwitchRejectedNotice(ctx, cmp.Or(next, c), c.Switch, detail)
			s.logicalHistory().LogicalChanged()
		}
	}
	s.historyWake()
	if startupRefused || outcome == "rejected" {
		s.logicalHistory().LogicalInputFailed(ctx, st, c.MachineID, c.SessionID, input.ClientMsgID)
	}
	if startupRefused {
		s.logf("assistant: queued input %s of %s/%s refused before startup completed", short(input.ClientMsgID), c.MachineID, short(c.SessionID))
		return nil
	}
	return sendErr
}

// logicalStartupRefused requires both a startup refusal code and explicit non-delivery.
func logicalStartupRefused(err error) bool {
	code, _ := relayErrCode(err)
	return convswitch.StartupRefused(nodeDelivered(err), code, undeliveredbg.ErrReason(err))
}

// Prepare, direct sends and queued sends share the public conversation's process
// settings. Resolve them after routing so queue identity never includes a refresh.
func (s *Service) putSegmentProcessPolicies(ctx context.Context, c *db.LogicalConversation, p map[string]any, clear bool) {
	cfg := s.settings(ctx)
	main := c.SessionID == cfg.Main && c.MachineID == cfg.mainRouteMachine()
	leader := s.supervisionRoleOf(ctx, c.SessionID).IsLeader()
	p["is_main"] = main
	// A queued source has crossed JSON. Preserve explicit task and routine
	// attribution in either representation, but reconstruct an empty source.
	source, _ := p["model_source"].(modelhttp.Source)
	if raw, ok := p["model_source"].(map[string]any); ok {
		source.Role, _ = raw["role"].(string)
	}
	if strings.TrimSpace(source.Role) == "" {
		p["model_source"] = s.conversationModelSource(ctx, c.MachineID, c.SessionID)
	}
	settings.PutSessionProcessPolicies(cfg.ClaudeInteractive != nil && *cfg.ClaudeInteractive, settings.SubmitConfirmOn(cfg.TUISubmitConfirm), leader || s.isBackground(ctx, c.SessionID), p)
	putMainCompactWindow(ctx, s, cfg, c.MachineID, c.SessionID, p, leader || clear || s.compactRole(ctx, cfg, c.MachineID, c.SessionID) != "")
	s.putCacheKeepalive(ctx, c.MachineID, c.SessionID, main, p)
}

// Keep the prepared lead's policy for the first input. The current manager role still controls eligibility.
func (handoff segmentHandoff) applyPreparedLeadPolicy(params map[string]any, leader bool) bool {
	if policy, _ := params["supervision_instructions"].(string); policy != "" && handoff.PreparedSupervision != "" && leader {
		params["supervision_instructions"] = handoff.PreparedSupervision
		return true
	}
	return false
}

func renderLogicalHandoff(language string, h mainHandoff, text string) string {
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	return segmentrotate.RenderSegment(prompts.SegmentHandoff{
		Language: language, FromLauncher: h.FromLauncher, FromModel: h.FromModel,
		Previous: prompts.EngineHandoffTranscript{Engine: h.FromEngine, Session: h.NativeSessionID, Path: h.TranscriptPath},
		Older:    h.Older,
		Summary:  h.Summary, Recent: turns, OpenTodos: h.OpenTodos, WorkflowProtocols: h.WorkflowProtocols, Partial: h.Partial, Text: text,
	})
}

// appendTrailingToolTurns appends bounded text-only completed tool outputs from the tail of items
// so a fresh segment preserves finished work without repeating completed actions.
func appendTrailingToolTurns(h *mainHandoff, items []proto.Item) {
	tail, partial := segmentrotate.TrailingCompletedToolTurns(items)
	h.Partial = h.Partial || partial
	for _, t := range tail {
		h.Recent = append(h.Recent, struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}{t.Role, t.Text})
	}
}

func (s *Service) handoffOpenTodos(ctx context.Context, sid string) string {
	return s.segmentTodos(ctx, sid, s.settings(ctx).MachineID, "")
}

func (s *Service) segmentTodos(ctx context.Context, sid, machine, summary string) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lang := string(s.lang(ctx))
	receipts := ""
	if s.promiseCheckEligible(ctx, machine, sid) {
		receipts = promisecheck.Recovery(ctx, s.store(), machine, sid, lang)
	}
	if sid == "" || s.ensureTodosLoaded(ctx) != nil {
		return receipts
	}
	var todos []Todo
	hidden := s.privateSeats(ctx, sid)
	if hidden == nil {
		return receipts
	}
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		sup := ""
		if t.Supervision != nil {
			sup = t.Supervision.Supervisor
		}
		if !hidden[sup] && !hidden[t.Origin] && !hidden[t.DirectionID] && !hidden[t.ConversationID] && truth.InScope(sid, sup, t.Origin, t.DirectionID, t.ConversationID) {
			todos = append(todos, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	waits := truth.Read(ctx, waitHost{s, todos, machine, sid, nil, hidden, nil})
	waits.AuditSummary(summary, s.logf)
	var ptrs []segmentrotate.OpenTodoPointer
	for _, t := range todos {
		if t.DoneAt != nil || t.CancelledAt != nil {
			continue
		}
		phase := string(t.Phase)
		if phase == "" && t.Supervision != nil {
			phase = t.Supervision.State
		}
		item := truth.NewHandoff(t.ID, t.Title, phase, t.Stage, t.UpdatedAt, t.CreatedAt)
		item.Wait(cmp.Or(t.WaitingOn, t.WaitingKind), "")
		if v := t.Supervision; v != nil && v.Parked != nil {
			item.Wait(v.Parked.WaitingOn, v.Parked.Reason)
		}
		item.Runtime(t.WaitState)
		ptrs = append(ptrs, truth.Pointer(waits, item, segmentrotate.NewOpenTodoPointer))
	}
	return segmentrotate.FormatRecoveryPointers(lang, ptrs, receipts)
}

func (h *mainHandoff) setPreviousSession(a logwire.Segment, target string, source mainHandoff) {
	ref := logicalhistory.HandoffReference(a, target, source.NativeSessionID, source.TranscriptPath)
	h.FromEngine, h.NativeSessionID, h.TranscriptPath = ref.Engine, ref.Session, ref.Path
}

func (s *Service) logicalSwitchHandoff(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation, target string, carry assistantwire.SegmentCarry) (mainHandoff, error) {
	var h mainHandoff
	reference := carry == assistantwire.SegmentCarryReference
	params := json.RawMessage(`{"skip_background":true}`)
	if reference {
		params = json.RawMessage(`{"skip_background":true,"reference_only":true}`)
	}
	raw, err := s.logicalHistory().Call(ctx, st, c, DeviceAssistantHandoff, params)
	if err != nil && !reference {
		// When the active source machine is offline and Postgres has no covered page yet,
		// degrade to a partial handoff carrying any persisted summary instead of blocking failover.
		if a, ok := c.Active(); ok && (errors.Is(busError(err), apierr.ErrOffline) || errors.Is(busError(err), rpc.ErrClosed) || s.machinePhysicallyOffline(ctx, a.MachineID)) {
			h.setPreviousSession(a, target, mainHandoff{})
			h.Older = s.logicalHistory().OlderReferences(ctx, c, a, "")
			h.Partial = true
			h.SummarySource = proto.HandoffSummaryNone
			h.SummaryFallback = "source machine offline"
			if history, ok := s.store().(conversationHistoryStore); ok {
				if source, herr := history.ConversationHistory(ctx, a.MachineID, a.SessionID); herr == nil && source != nil && source.SummaryKnown {
					h.Summary = segmentrotate.SanitizeText(source.Summary)
					if h.Summary != "" {
						h.SummarySource = proto.HandoffSummaryPersisted
					}
				}
			}
			return boundLogicalHandoff(h), nil
		}
		return mainHandoff{}, err
	}
	if err == nil {
		err = json.Unmarshal(raw, &h)
	}
	if err != nil {
		if !reference {
			return h, err
		}
		h = mainHandoff{Partial: true}
	}
	row, _ := s.session(ctx, c.MachineID, c.SessionID)
	h.FromLauncher, h.FromModel = logicalhistory.HandoffExecution(row, c, nil)
	previousSummary := segmentrotate.SanitizeText(h.Summary)
	if len(previousSummary) > segmentrotate.SummaryMaxBytes {
		previousSummary = segmentrotate.ClipSummaryUTF8Bytes(previousSummary, segmentrotate.SummaryMaxBytes)
		h.Partial = true
	}
	h.Summary = ""
	addTailTools := func() {
		if limit := logicalhistory.EarlyHandoffTailLimit(row, c); limit > 0 {
			if tailPage, err := s.logicalHistory().Page(ctx, st, c, historyParams{Limit: limit, LazyImages: true}); err == nil {
				if segmentrotate.NeedsTrailingToolHandoff(row) {
					appendTrailingToolTurns(&h, tailPage.Items)
				}
				h.FromLauncher, h.FromModel = logicalhistory.HandoffExecution(row, c, tailPage.Items)
			}
		}
	}
	if a, ok := c.Active(); ok {
		if history, ok := s.store().(conversationHistoryStore); ok && !reference {
			source, err := history.ConversationHistory(ctx, a.MachineID, a.SessionID)
			if err != nil {
				return h, err
			}
			if source != nil && source.SummaryKnown {
				if clean := segmentrotate.SanitizeText(source.Summary); clean != "" {
					h.Summary = clean
					h.SummarySource = proto.HandoffSummaryPersisted
				}
			}
		}

		var source mainHandoff
		if err := s.logicalHistory().ReadHandoffSource(ctx, a, target, reference || h.Summary != "", &source); err != nil {
			source = mainHandoff{}
		}
		h.setPreviousSession(a, target, source)
		h.Older = s.logicalHistory().OlderReferences(ctx, c, a, target)
		if !reference && h.Summary == "" {
			h.Summary = segmentrotate.SanitizeText(source.Summary)
			if h.Summary != "" {
				h.SummarySource = proto.HandoffSummaryRuntime
			}
		}
		if h.Summary != "" {
			addTailTools()
			return boundLogicalHandoff(h), nil
		}
	}
	// Reference carry never reads checkpoints or waits for synthesis.
	if reference || len(h.Recent) == 0 {
		addTailTools()
		h.SummarySource = proto.HandoffSummaryNone
		return boundLogicalHandoff(h), nil
	}
	page, err := s.logicalHistory().HandoffPage(ctx, st, c, historyParams{Limit: 500, LazyImages: true})
	if err != nil {
		return h, err
	}
	appendTrailingToolTurns(&h, page.Items)
	h.FromLauncher, h.FromModel = logicalhistory.HandoffExecution(row, c, page.Items)
	summaryTurns, summaryPartial := segmentrotate.SummaryTurns(page.Items, 120000)
	h.Partial = h.Partial || summaryPartial || page.Partial || (page.HasMore != nil && *page.HasMore)
	payload := map[string]any{"previous_summary": previousSummary, "history": summaryTurns}
	if h.FromLauncher != "" || h.FromModel != "" {
		payload["previous_execution"] = map[string]string{"launcher": h.FromLauncher, "model": h.FromModel}
	}
	input, _ := json.Marshal(payload)
	call, err := handoffSummaryCall(s.hello(ctx).Locale, string(input))
	if err != nil {
		return h, err
	}
	draft := prompts.SegmentHandoff{Partial: h.Partial}
	source, fallback, err := segmentrotate.Summarize(ctx, &draft, logicalSummaryTimeout, previousSummary, func(ctx context.Context) (assistantwire.ModelCompleteResult, error) {
		return s.models().RunModelCall(ctx, "kb", "conversation handoff", "conversation handoff", call)
	})
	if err != nil {
		return h, err
	}
	h.Summary, h.SummarySource, h.SummaryFallback, h.Partial = draft.Summary, source, fallback, draft.Partial
	if fallback != "" {
		s.logf("assistant: conversation handoff for %s/%s continues without a new summary: %s", c.MachineID, short(c.SessionID), fallback)
	}
	return boundLogicalHandoff(h), nil
}

func handoffSummaryCall(locale, input string) (models.CheckedCall, error) {
	// Keep the default output budget for providers that cannot turn thinking off.
	call, err := models.CheckModelCall(assistantwire.ModelCompleteParams{
		System:   prompts.RenderSegmentSummary(answerLanguage(locale)),
		Messages: []assistantwire.ModelMessage{{Role: "user", Content: input}},
	})
	return call.WithoutThinking(), err
}

func boundLogicalHandoff(h mainHandoff, keepSourcePartial ...bool) mainHandoff {
	turns := make([]prompts.HandoffTurn, 0, len(h.Recent))
	for _, t := range h.Recent {
		turns = append(turns, prompts.HandoffTurn{Role: t.Role, Text: t.Text})
	}
	var outRecent []prompts.HandoffTurn
	h.FromLauncher, h.FromModel, h.Summary, outRecent, h.Partial = segmentrotate.BoundHandoff(h.FromLauncher, h.FromModel, h.Summary, turns, h.Partial, keepSourcePartial...)
	h.OpenTodos = segmentrotate.BoundOpenTodos(h.OpenTodos)
	h.WorkflowProtocols = segmentrotate.BoundWorkflowProtocols(h.WorkflowProtocols)
	if len(outRecent) == 0 {
		h.Recent = nil
	} else {
		h.Recent = make([]struct {
			Role string `json:"role"`
			Text string `json:"text"`
		}, len(outRecent))
		for i, t := range outRecent {
			h.Recent[i].Role, h.Recent[i].Text = t.Role, t.Text
		}
	}
	return h
}

// logicalSummaryTimeout bounds the one attempt a switch makes at a new handoff summary. The summary is a nicety: a
// switch never waits on the knowledge-processing model past it, while giving large histories enough room to finish.
// A variable so tests can shorten it.
var logicalSummaryTimeout = 60 * time.Second

// Node receipts are scoped by logical identity as well as the public operation ID.
func logicalNodeOperation(c *db.LogicalConversation, operation string) string {
	return logicalhistory.LogicalNodeOperation(c, operation)
}

// specSwitchRequest is p with its spec and alias (projectSpec) on its target computer: a switch that names a runtime
// or a channel runs that spec, one that names only a launcher the spec it stands for. A switch to a launcher no
// declaration stands for (an external adapter, a computer's own) is p as it is.
func (s *Service) specSwitchRequest(ctx context.Context, p logicalSwitchRequest) (logicalSwitchRequest, error) {
	launcher, spec, err := s.models().ProjectSwitchSpec(ctx, p.MachineID, p.Launcher, proto.ExecutionSpec{Runtime: p.Runtime, Channel: p.Channel, Model: p.Model, Effort: p.Effort})
	if err != nil {
		return p, &rpc.Error{Code: CodeBadRequest, Message: err.Error(), Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	p.Launcher, p.Runtime, p.Channel, p.Model, p.Effort = launcher, spec.Runtime, spec.Channel, spec.Model, spec.Effort
	return p, nil
}

func (s *Service) withSwitchExec(ctx context.Context, params map[string]any, p logicalSwitchRequest) {
	p.ApplyExecution(s.models().ExecDecl(ctx), params)
}
