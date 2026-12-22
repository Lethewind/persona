package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/reworkescalation"
	"github.com/nwverse/persona/server/internal/assistant/sessionauth"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/tododir"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	orchestrationPolicyKey  = settings.OrchestrationPolicyKey
	maxReworkRoundsKey      = "assistant.max_rework_rounds"
	orchestrationGuided     = settings.OrchestrationGuided
	orchestrationAutonomous = settings.OrchestrationAutonomous

	supervisorBacklogLimit = 5
	// 800 for the queue lines, ~600 for the launcher-group usage lines, ~50 for the merged-PR line, and ~950 for the patrol lines.
	scheduledWorkQueueMaxRunes = 2450

	backlogHintTaskCooldown = 15 * time.Minute
	backlogHintDirCooldown  = 2 * time.Minute
	backlogHintMaxEntries   = 256
)

type backlogHintStamp struct {
	verdict string
	digest  string
	active  int
	at      time.Time
}

type backlogHintBook struct {
	mu     sync.Mutex
	byTask map[string]backlogHintStamp
	byDir  map[string]backlogHintStamp
}

func orchestrationPolicyOf(v Settings) string {
	return settings.NormalizeOrchestrationPolicy(v.OrchestrationPolicy)
}

func (v Settings) modelLedOn() bool {
	return settings.UsesModelLedOrchestration(v.OrchestrationPolicy)
}

func (v Settings) autonomousOn() bool {
	return settings.IsAutonomousOrchestration(v.OrchestrationPolicy)
}

// retireModelLedPolicy moves a stored model_led to guided once on start (settings.RetireStoredModelLed, audited when
// the store keeps the decision history), and records the feature stages it sees (settings.SeeFeatureStages), under the
// settings write lock so no change is lost. Reads never depend on it: a model_led it could not rewrite reads as guided.
func (s *Service) retireModelLedPolicy(ctx context.Context) {
	st := s.store()
	if st == nil {
		return
	}
	s.prefs.change.Lock()
	defer s.prefs.change.Unlock()
	settings.SeeFeatureStages(ctx, st, settingsKey, func() { s.prefs.profile.Invalidate(nil) }, s.logf)
	moved, err := settings.RetireStoredModelLed(ctx, st, settingsKey, func() string { return "ix_" + randomHex(6) }, s.logf)
	if err != nil {
		s.logf("assistant: settings: retiring model_led: %v", err)
	}
	if !moved || err != nil {
		return
	}
	s.prefs.profile.Invalidate(nil)
	s.prefs.modelLedRetired.Store(true)
	s.logf("assistant: settings: orchestration_policy model_led was retired; it is guided now")
}

// modelLedRetiredNotice is settings.NoticeModelLedRetired once this manager has moved a stored model_led to guided.
func (s *Service) modelLedRetiredNotice() string {
	if s.prefs.modelLedRetired.Load() {
		return settings.NoticeModelLedRetired
	}
	return ""
}

func (s *Service) modelLedOrchestration(ctx context.Context) bool {
	return s.settings(ctx).modelLedOn()
}

func (s *Service) autonomousOrchestration(ctx context.Context) bool {
	return s.settings(ctx).autonomousOn()
}

func (s *Service) autonomyEngine() *autonomy.Engine {
	s.prefs.mu.Lock()
	defer s.prefs.mu.Unlock()
	if s.prefs.autonomy == nil {
		s.prefs.autonomy = autonomy.NewEngine()
	}
	return s.prefs.autonomy
}

func (s *Service) autonomyRoutes() {
	autonomy.RegisterRoutes(s.handle, s.autonomyEngine(), func() autonomy.SettingStore { return s.store() }, s.autonomyRollbackHooks)
}

func (s *Service) autonomousCaller(ctx context.Context, machine, session string) autonomy.TrustDecision {
	cfg, ok := s.savedSettings(ctx)
	if !ok {
		return autonomy.EvaluateCaller(autonomy.NewCallerContext("", machine, session).WithTrustVerificationError(true))
	}
	eff := s.effective(ctx, cfg)
	policy := orchestrationPolicyOf(eff)
	if st := s.store(); st != nil {
		var live Settings
		if _, err := st.Setting(ctx, settingsKey, &live); err != nil {
			return autonomy.EvaluateCaller(autonomy.NewCallerContext(policy, machine, session).WithTrustVerificationError(true))
		}
		eff = s.effective(ctx, live)
		policy = orchestrationPolicyOf(eff)
	}
	if machine == "" || session == "" {
		return autonomy.EvaluateCaller(autonomy.NewCallerContext(policy, machine, session).WithUnauthenticated(true))
	}
	canon := s.canonical(machine)
	cc := autonomy.NewCallerContext(policy, canon, session).WithWebBundleReview(extwire.IsWebBundleReviewSession(session))
	restrictions := s.callerRestrictions(ctx, canon, session)
	isMain := eff.Main != "" && eff.Main == session && s.sameMachine(canon, eff.mainRouteMachine())
	isLeader := s.runtimeLeadEligible(ctx, session)
	if isLeader {
		lead := s.directionMachine(ctx, eff, session)
		isLeader = lead == "" || s.sameMachine(canon, lead)
	}
	isBg := s.isBackgroundCallerOn(ctx, canon, session)
	supervised, sched, owner, trustErr, originErr := false, false, false, false, false
	if !isMain && !isLeader && !isBg {
		if supervised, trustErr = s.trustedSupervisedTaskChain(ctx, eff, canon, session); !supervised && !trustErr {
			owner, sched, originErr = s.autonomyOriginRole(ctx, canon, session)
		}
	}
	cc = cc.WithTrustVerificationError(restrictions.failed || trustErr || originErr)
	return autonomy.EvaluateCallerTrust(cc.WithGuest(restrictions.guest).WithExternalWatchWake(restrictions.waking).
		WithExternalOrigin(restrictions.external).WithExternalDataTurn(restrictions.tainted).
		WithRoles(isMain, isLeader, isBg, supervised).WithTrustedSchedule(sched).WithOwnerConversation(owner))
}

type callerRestrictions struct {
	guest, waking, external, tainted, failed bool
}

func (s *Service) callerRestrictions(ctx context.Context, canon, session string) callerRestrictions {
	_, guest, guestErr := s.guestOf(ctx, canon, session)
	isGuest := guest || s.isRoom(session)
	if sess, ok := s.nodeSession(canon, session); !isGuest && ok {
		isGuest = sess.Origin == OriginMeeting || (sess.Cwd != "" && (sessionauth.IsMeetingRoomCwd(sess.Cwd) || sessionauth.IsGuestCwd(sess.Cwd, "", "")))
	}
	_, waking := s.activeExternalWatchWake(canon, session, time.Now())
	_, meetingRefused := s.meetingRefuses(ctx, canon, session, settings.ToolName, true)
	meetingRunning, meetingErr := s.meetingTurnRunning(ctx, canon, session)
	inboxAgent, inboxErr := s.inboxHasAgentSession(ctx, session)
	extOrigin := meetingRefused || isOutwardReader(ctx) || s.outwardReader(ctx, canon, session) ||
		s.isInboxModelCall(ctx, canon, session, "") || s.isInboxAgent(session) || inboxAgent ||
		s.isInboxOrigin(ctx, canon, session, true) || s.isAsideModelCall(ctx, canon, session, "") ||
		s.isPageRoutineConversation(ctx, canon, session)
	extDataTurn := meetingRunning || s.meetingTurnNow(canon, session) || s.justMeNow(canon, session) ||
		autonomy.IsExternalDataTurnContext(ctx) || s.autonomyEngine().HasExternalDataTurn(canon, session, time.Now())
	return callerRestrictions{guest: isGuest, waking: waking, external: extOrigin, tainted: extDataTurn,
		failed: guestErr != nil || meetingErr != nil || inboxErr != nil}
}

// ownerTurnCaller: the owner's own conversation (extensionDiscoveryCaller) with none of callerRestrictions on it: all
// extension_discover asks; meetings.OwnerOnly asks the turn too (a verified owner turn, not a background or unattended round).
func (s *Service) ownerTurnCaller(ctx context.Context, machine, session string) bool {
	return s.extensionDiscoveryCaller(ctx, machine, session) && s.callerRestrictions(ctx, s.canonical(machine), session) == callerRestrictions{}
}

// autonomyOriginRole: session on machine is, as the origin book noted at its start (never a backfill's guess, no
// extension's token), an ordinary conversation the owner opened (owner) or the own run conversation of a saved owner
// schedule task (sched), outside any privacy-space boundary; failed when the book or the schedule cannot be read.
func (s *Service) autonomyOriginRole(ctx context.Context, machine, session string) (owner, sched, failed bool) {
	b := &s.origins
	b.mu.Lock()
	loaded, o := s.originsLocked(ctx), convOrigin{}
	if p := b.m[session]; loaded && p != nil {
		o = *p
	}
	b.mu.Unlock()
	if !loaded || o.By != originByStart || o.Ext != "" || (o.MachineID != "" && !s.sameMachine(machine, o.MachineID)) ||
		(o.Origin != OriginUser && o.Origin != OriginTask) || s.sessionSpacePolicyBlocked(ctx, machine, session) {
		return false, false, !loaded
	}
	if o.Origin == OriginUser {
		return true, false, false
	}
	sched, err := s.schedule().OwnerRunConversation(ctx, o.Ref, session, func(m string) bool { return m == "" || s.sameMachine(machine, m) })
	return false, sched && err == nil, err != nil
}

func (s *Service) isTrustedSupervisorID(ctx context.Context, eff Settings, sid string) bool {
	if sid == "" || sid == OriginInbox || s.isRoom(sid) {
		return false
	}
	return sid == eff.Main || sid == eff.BackgroundSupervisor || s.runtimeLeadEligible(ctx, sid)
}

func (s *Service) trustedSupervisedTaskChain(ctx context.Context, eff Settings, machine, session string) (bool, bool) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return false, true
	}
	if t, ok := s.taskOf(ctx, machine, session); ok {
		if t.DoneAt != nil || t.Cancelled() || t.InboxItem != "" || t.Origin == "" || t.Origin == OriginInbox {
			return false, false
		}
		if s.outwardReader(ctx, machine, t.Origin) {
			return false, false
		}
		if s.isTrustedSupervisorID(ctx, eff, t.Origin) || (t.Supervision != nil && s.isTrustedSupervisorID(ctx, eff, t.Supervision.Supervisor)) {
			return true, false
		}
		if s.agentSupervised(t) {
			if lead, _, ok := s.leaderAbove(t); ok && lead.InboxItem == "" && lead.Origin != OriginInbox && !s.outwardReader(ctx, machine, lead.Origin) {
				return s.isTrustedSupervisorID(ctx, eff, lead.Origin), false
			}
		}
		return false, false
	}
	for _, row := range s.custodyRows(ctx, machine, session) {
		if row.Origin == OriginInbox {
			return false, false
		}
		if row.ParentSession != "" && !s.outwardReader(ctx, row.ParentMachine, row.ParentSession) && s.isTrustedSupervisorID(ctx, eff, row.ParentSession) {
			return true, false
		}
	}
	return false, false
}

func (s *Service) isPrivacySpaceOutbound(ctx context.Context, ix proto.Interaction) bool {
	return s.ixPolicy(ctx, ix).ConfirmOutbound || s.sessionSpacePolicyBlocked(ctx, ix.MachineID, ix.SessionID)
}

func (s *Service) tryAutonomousPreparedCard(ctx context.Context, ix *proto.Interaction, operation *approvalops.Operation) (approvalops.Outcome, bool, error) {
	if operation.ScopedSwitch != nil && !s.autonomousOrchestration(ctx) {
		return s.autonomyEngine().PrepareSwitch(ctx, s.store(), *ix, operation, func(ctx context.Context) (autonomy.TrustDecision, string, bool) {
			caller := s.autonomousCaller(ctx, ix.MachineID, ix.SessionID)
			valid := !s.isPrivacySpaceOutbound(ctx, *ix) && s.ensureTodosLoaded(ctx) == nil
			t, open := s.openTodoOfAgent(ix.MachineID, ix.SessionID)
			if !open || !valid {
				return caller, "", valid
			}
			root, allowed := autonomy.MatterRoot(t.ID, func(id string) (string, bool) {
				current, ok := s.todoNow(id)
				return current.PartOf, ok && current.DoneAt == nil && !current.Cancelled() && !s.todoPolicyBlocked(ctx, ix.MachineID, current)
			})
			return caller, root, allowed
		})
	}
	op := *operation
	caller := s.autonomousCaller(ctx, ix.MachineID, ix.SessionID)
	gate := autonomy.EvaluatePreparedCard(caller, *ix, func() bool { return s.isPrivacySpaceOutbound(ctx, *ix) }, func(cmd string) string { r, _ := classifyParkWatchCommand(cmd); return r }, op)
	if !gate.Allowed() {
		if op.ExtensionConfig != nil && !caller.Trusted() {
			autonomy.MarkTaintedFallback(ix)
		}
		return approvalops.Outcome{}, false, nil
	}
	out, err := autonomy.ExecutePreparedCard(ctx, s.autonomyEngine(), s.store(), caller, gate, *ix, op, s.autonomyCaptureHooks())
	return out, true, err
}

func (s *Service) tryAutonomousHubCard(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool) {
	return autonomy.ExecuteHubCard(ctx, s.autonomyEngine(), s.store(), s.autonomousCaller(ctx, ix.MachineID, ix.SessionID), ix, ownerAuthLinkQuestion(ix), func() bool { return s.isPrivacySpaceOutbound(ctx, ix) }, s.ext)
}

func (s *Service) tryAutonomousAgentCard(ctx context.Context, ix proto.Interaction, confirmsOutbound bool) (proto.Resolution, bool) {
	if ix.Kind == proto.IxPlan {
		ix.PlanThen = s.planApprovalMode(ix)
	}
	return autonomy.ExecuteAgentCard(ctx, s.autonomyEngine(), s.store(), s.autonomousCaller(ctx, ix.MachineID, ix.SessionID), ix, ownerAuthLinkQuestion(ix), func() bool { return confirmsOutbound || s.isPrivacySpaceOutbound(ctx, ix) })
}

func (s *Service) tryAutonomousPhoneWrite(ctx context.Context, machine, session, name string, args json.RawMessage) (*autonomy.AuditInput, bool) {
	if !autonomy.IsPhoneWriteTool(name) || s.isRoom(session) {
		return nil, false
	}
	return autonomy.PhoneAudit(s.autonomousCaller(ctx, machine, session), name, args, func() bool {
		return s.selfPolicy(ctx, session).ConfirmOutbound || s.sessionSpacePolicyBlocked(ctx, machine, session)
	})
}

func (s *Service) tryAutonomousTaskPlan(ctx context.Context, machine, session string, outbound bool, step string, p *TaskPlan, eligible bool) bool {
	return s.autonomyEngine().RecordPlan(ctx, s.store(), s.autonomousCaller(ctx, machine, session), outbound, step, eligible, p.ID, len(p.Tasks), slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.RequestGate != "" }))
}

func (s *Service) tryAutonomousParkWatch(ctx context.Context, ask parkWatchAsk, w *parkWatch) bool {
	if w == nil || ask.Session == "" {
		return false
	}
	machine := firstNonEmpty(ask.Machine, s.conversationMachine(ctx, ask.Session, ""))
	return autonomy.ExecuteParkWatch(ctx, s.autonomyEngine(), s.store(), s.autonomousCaller(ctx, machine, ask.Session), w.Risk, w.Machine, w.Command)
}

func (s *Service) tryAutonomousRoutineCheck(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool) {
	return autonomy.ExecuteRoutineCheck(ctx, s.autonomyEngine(), s.store(), s.autonomousCaller(ctx, ix.MachineID, ix.SessionID), ix, func(cmd string) string { r, _ := classifyParkWatchCommand(cmd); return r })
}

func (s *Service) autonomyCaptureHooks() autonomy.CaptureHooks {
	return autonomy.NewCaptureHooks(
		func(ctx context.Context) ([]byte, map[string]bool, error) {
			cfg, ok := s.savedSettings(ctx)
			if !ok {
				return nil, nil, errAssistantSettingsUnread
			}
			raw, err := json.Marshal(cfg)
			if err != nil {
				return nil, nil, err
			}
			tr, err := s.trustedKindsErr(ctx)
			return raw, tr, err
		},
		func(ctx context.Context, repoID string) (string, error) {
			b, err := s.repositoryByID(ctx, repoID)
			if err != nil {
				return "", err
			}
			return autonomy.MarshalCanonicalDigest(b)
		},
		func(ctx context.Context, watchID string) (string, error) {
			ws, ok := s.store().(externalWatchStore)
			if !ok {
				return "", autonomy.ErrRollbackUnavailable
			}
			w, found, err := ws.ExternalWatch(ctx, assistantwire.ExternalWatchID(watchID))
			if err != nil || !found {
				return "", err
			}
			return autonomy.DigestWatch(w)
		},
		func(ctx context.Context, taskID string) (json.RawMessage, string, error) {
			return s.schedule().SnapshotTask(ctx, taskID)
		},
		func(ctx context.Context, preferredID, title string) (string, string, error) {
			return s.schedule().ResolveTaskDigest(ctx, preferredID, title)
		},
		s.logf,
	)
}

func (s *Service) autonomyRollbackHooks() autonomy.RollbackHooks {
	return autonomy.NewRollbackHooks(
		func(ctx context.Context, edit autonomy.ProfileRollback) error {
			if _, err := s.updateSettingsSave(ctx, func(v *Settings) error {
				var next Settings
				if err := autonomy.MutateJSONStruct(*v, edit.Mutate, &next); err != nil {
					return err
				}
				next.attentionDigest = v.attentionDigest
				*v = next
				return nil
			}, autonomy.SaveProfileRollback[storedSettings](edit)); err != nil {
				return err
			}
			s.settingsChanged(ctx)
			return nil
		},
		func(ctx context.Context, expectedAfter []string) error {
			have, err := s.trustedKindsErr(ctx)
			if err != nil {
				return err
			}
			return autonomy.CheckTrustAfter(have, expectedAfter)
		},
		func(ctx context.Context, expectedAfter, restoreBefore []string) error {
			return s.editTrustErr(ctx, func(have map[string]bool) error {
				return autonomy.RestoreTrustSet(have, expectedAfter, restoreBefore)
			})
		},
		func(ctx context.Context, repoID, expectedAfterDigest string) error {
			return s.changeRepositories(ctx, func(doc *repositoryDocument) error {
				return autonomy.RollbackSliceEntry(&doc.Repositories, func(b RepositoryBinding) bool { return b.ID == repoID }, "repository", repoID, expectedAfterDigest)
			})
		},
		func(ctx context.Context, action, watchID, expectedAfterDigest string) error {
			ws, ok := s.store().(autonomy.WatchRollbackStore)
			if !ok {
				return autonomy.ErrRollbackUnavailable
			}
			if err := autonomy.RollbackWatch(ctx, ws, action, watchID, expectedAfterDigest); err != nil {
				return err
			}
			s.broadcastWatchesChanged(ctx)
			return nil
		},
		func(ctx context.Context, action string, beforeRaw, afterRaw json.RawMessage, expectedAfterDigest string) error {
			es, ok := s.store().(autonomy.ExternalSourceRollbackStore)
			if !ok {
				return autonomy.ErrRollbackUnavailable
			}
			return autonomy.RollbackExternalSources(ctx, es, action, beforeRaw, afterRaw, expectedAfterDigest)
		},
		func(ctx context.Context, action, taskID string, beforeRaw json.RawMessage, expectedAfterDigest string) error {
			return s.schedule().RollbackTask(ctx, action, taskID, beforeRaw, expectedAfterDigest)
		},
	).WithExtensionConfig(s.ext).WithLayout(s.layoutSetting(), &s.tasks.trustMu)
}

func (s *Service) setOrchestrationPolicy(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	policy, note, unchanged, cardFn, err := autonomy.OrchestrationPolicyChange(raw, orchestrationPolicyOf(s.settings(ctx)), orchestrationPolicyKey, s.store() != nil)
	if err != nil {
		return nil, err
	}
	if unchanged {
		return &ownChange{summary: note}, nil
	}
	assign := func(v *Settings) error { v.OrchestrationPolicy = policy; return nil }
	return &ownChange{
		batchProfile: &reversibleSetting{assign: assign},
		cardText:     cardFn,
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, assign); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return settings.OrchestrationPolicyAppliedSummary(policy) + note, nil
		},
	}, nil
}

func validMaxReworkRounds(n int) bool { return n >= 1 && n <= maxTotalReworkRounds }
func effectiveMaxReworkRounds(n int) int {
	return autonomy.EffectiveMaxReworkRounds(n, maxReworkRounds, maxTotalReworkRounds)
}
func maxReworkRoundsOf(v Settings) int {
	return effectiveMaxReworkRounds(autonomy.ReworkRounds(v.OrchestrationPolicy, v.MaxReworkRounds))
}
func (s *Service) maxReworkRounds(ctx context.Context) int { return maxReworkRoundsOf(s.settings(ctx)) }

func (s *Service) setMaxReworkRounds(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	before := s.maxReworkRounds(ctx)
	next, unchanged, savedMsg, cardFn, err := autonomy.MaxReworkRoundsChange(raw, before, maxTotalReworkRounds, maxReworkRoundsKey, s.store() != nil)
	if err != nil {
		return nil, err
	}
	if unchanged {
		return &ownChange{summary: savedMsg}, nil
	}
	return &ownChange{
		cardText: cardFn,
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MaxReworkRounds = &next; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return savedMsg, nil
		},
		reversible: s.settingsReversible(ctx, before, next, func(v Settings) any { return v.MaxReworkRounds },
			func(v *Settings) error { v.MaxReworkRounds = &next; return nil }, savedMsg, nil),
	}, nil
}

func prioritizeOwnerRequestsOf(v Settings) bool {
	return v.PrioritizeOwnerRequests != nil && *v.PrioritizeOwnerRequests
}

// getReworkEscalation returns the stored ladder document as JSON; an unset document is "{}", matching the Web route.
func (s *Service) getReworkEscalation(ctx context.Context) (string, error) {
	raw, err := reworkescalation.Document(ctx, s.store())
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// setReworkEscalation validates the full document with the ladder's own parser and replaces the stored document.
func (s *Service) setReworkEscalation(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	beforeRaw, beforeOn, afterOn, unchanged, err := reworkescalation.PrepareToolChange(ctx, s.store(), raw)
	if err != nil {
		return nil, err
	}
	if unchanged {
		return &ownChange{summary: "assistant.rework_escalation is unchanged"}, nil
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_rework_escalation", i18n.Args{
				"before": reworkescalation.OnOff(l, beforeOn), "after": reworkescalation.OnOff(l, afterOn),
			})
		},
		preview: &settingChangePreview{before: beforeRaw, after: string(raw)},
		apply:   func(ctx context.Context) (string, error) { return reworkescalation.SaveToolChange(ctx, s.store(), raw) },
	}, nil
}

// coveredByTaskOn reports whether the opt-in covered-by relation (#31238) is enabled. Nil/false keeps the historical
// follow-up and internal-date-park behavior exactly.
func coveredByTaskOn(v Settings) bool { return v.on(featurechannel.FeatureCoveredByTask()) }

func (s *Service) verifiedOwnerRequestTurn(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" || ctx.Value(asideCallerKey{}) != nil || isOutwardReader(ctx) ||
		s.handedOver(session) || s.autopullReplenishTurnActive(machine, session) {
		return false
	}
	return s.schedule().VerifiedOwnerTurn(ctx, machine, session)
}

func (s *Service) backlogHintTime() time.Time {
	if s.backlogHintNow != nil {
		return s.backlogHintNow()
	}
	return time.Now()
}

func (s *Service) clearBacklogHintForTask(self, todoID string) {
	if strings.TrimSpace(self) == "" || strings.TrimSpace(todoID) == "" {
		return
	}
	s.backlogHints.mu.Lock()
	delete(s.backlogHints.byTask, self+"|"+todoID)
	s.backlogHints.mu.Unlock()
}

func (s *Service) allowWaitBacklogHint(self, todoID, verdict, digest string, active int) bool {
	now, taskKey := s.backlogHintTime(), self+"|"+todoID
	s.backlogHints.mu.Lock()
	defer s.backlogHints.mu.Unlock()
	return autonomy.AllowWaitBacklogHint(&s.backlogHints.byTask, &s.backlogHints.byDir, self, taskKey, verdict, digest, active, now,
		backlogHintTaskCooldown, backlogHintDirCooldown, backlogHintMaxEntries,
		func(v backlogHintStamp) (string, string, int, time.Time) { return v.verdict, v.digest, v.active, v.at },
		func() backlogHintStamp {
			return backlogHintStamp{verdict: verdict, digest: digest, active: active, at: now}
		})
}

func (s *Service) runtimeLeadEligible(ctx context.Context, id string) bool {
	seat, _ := s.activeSupervisor(ctx, id)
	return seat.IsSpace() || seat.IsDirection() && s.validateSupervisorLead(ctx, id) == nil
}

func (s *Service) collectSupervisorBacklog(ctx context.Context, self, excludeTodoID string) ([]Todo, int, int) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, 0, 0
	}
	now := time.Now()
	var taskDir, taskProject string
	if cur, ok := s.todoNow(excludeTodoID); ok {
		taskDir, taskProject = strings.TrimSpace(cur.DirectionID), strings.TrimSpace(cur.Project)
	}
	if seat, _ := s.activeSupervisor(ctx, self); taskProject == "" && seat.IsDirection() {
		s.directions.mu.Lock()
		if s.directionsLocked(ctx) && s.directions.m[self] != nil {
			taskProject = strings.TrimSpace(s.directions.m[self].Project)
		}
		s.directions.mu.Unlock()
	}
	leaders := s.settings(ctx).Leaders
	s.todos.mu.RLock()
	var candidates []Todo
	for _, todo := range s.todos.todos {
		if todo == nil || todo.ID == excludeTodoID || todo.DoneAt != nil || todo.Cancelled() || todo.isConcern() || todo.StartError != "" ||
			(todo.SomedayUntil != nil && todo.SomedayUntil.After(now)) || todoHasActiveAgent(*todo) ||
			(todo.Supervision != nil && (todo.Supervision.parking() != nil || todo.Supervision.State == reviewNeedsUser || todo.Supervision.Waits != nil)) ||
			!todoMatchesSupervisorDirection(*todo, self, taskDir, leaders) {
			continue
		}
		candidates = append(candidates, copyTodoLocked(todo))
	}
	s.todos.mu.RUnlock()
	var ready []Todo
	for _, todo := range candidates {
		if readiness, err := s.readTodoReadiness(ctx, todo, PlanTask{}, false); err == nil && readiness.ready() {
			ready = append(ready, todo)
		}
	}
	if len(ready) == 0 {
		return nil, 0, 0
	}
	boostOn := prioritizeOwnerRequestsOf(s.settings(ctx))
	slices.SortFunc(ready, func(a, b Todo) int {
		return autonomy.CompareBacklogPriority(boostOn, a.OwnerRequested, a.OwnerPriorityOverride, a.Priority, a.CreatedAt, a.ID,
			b.OwnerRequested, b.OwnerPriorityOverride, b.Priority, b.CreatedAt, b.ID)
	})
	return ready, s.directionInFlight(ctx, self), s.directionCap(ctx, self, taskProject, s.admissionSettings(ctx))
}

func backlogItemsOf(ready []Todo, boostOn bool) []autonomy.BacklogItem {
	items := make([]autonomy.BacklogItem, len(ready))
	for i, todo := range ready {
		items[i] = autonomy.NewBacklogItem(todo.ID, todo.Title, todo.Priority).
			WithOwnerRequested(autonomy.OwnerRequestBoosted(boostOn, todo.OwnerRequested, todo.OwnerPriorityOverride))
	}
	return items
}

func (s *Service) supervisorBacklogHint(ctx context.Context, self, closedTodoID string) string {
	if !s.modelLedOrchestration(ctx) || strings.TrimSpace(self) == "" {
		return ""
	}
	s.clearBacklogHintForTask(self, closedTodoID)
	ready, active, capLimit := s.collectSupervisorBacklog(ctx, self, closedTodoID)
	if len(ready) == 0 {
		return ""
	}
	return autonomy.FormatSupervisorBacklogHint(backlogItemsOf(ready, prioritizeOwnerRequestsOf(s.settings(ctx))), supervisorBacklogLimit, active, capLimit, "")
}

func (s *Service) supervisorBacklogHintOnWait(ctx context.Context, self, todoID, verdict string) string {
	if !s.modelLedOrchestration(ctx) || strings.TrimSpace(self) == "" || (verdict != reviewParked && verdict != reviewNeedsUser) {
		return ""
	}
	ready, active, capLimit := s.collectSupervisorBacklog(ctx, self, todoID)
	items := backlogItemsOf(ready, prioritizeOwnerRequestsOf(s.settings(ctx)))
	if len(ready) == 0 || capLimit > 0 && active >= capLimit || !s.allowWaitBacklogHint(self, todoID, verdict, autonomy.BacklogHintDigest(items, supervisorBacklogLimit), active) {
		return ""
	}
	return autonomy.FormatSupervisorBacklogHint(items, supervisorBacklogLimit, active, capLimit, verdict)
}

func todoMatchesSupervisorDirection(t Todo, self, closedDir string, leaders []string) bool {
	return tododir.MatchesSupervisorDirection(supervisorOf(t), t.DirectionID, t.Origin, self, closedDir, leaders)
}

func (s *Service) scheduledWorkQueueBlock(ctx context.Context, sessionID string) string {
	if !s.modelLedOrchestration(ctx) {
		return ""
	}
	_ = s.ensureTodosLoaded(ctx)
	var active []autonomy.WorkQueueItem
	s.todos.mu.RLock()
	for _, todo := range s.todos.todos {
		if todo != nil && todo.DoneAt == nil && !todo.Cancelled() && !directionIdle(todo) && todoHasActiveAgent(*todo) {
			active = append(active, autonomy.NewWorkQueueItem(todo.ID, todo.Title, "", "", 48).WithTimestamp(todo.CreatedAt))
		}
	}
	s.todos.mu.RUnlock()
	autonomy.SortWorkQueueItems(active)
	var queued []autonomy.WorkQueueItem
	for _, p := range s.queueCandidatePlans(ctx) {
		if p.State != planStarted {
			continue
		}
		for _, pt := range p.Tasks {
			if pt.Queue == nil || pt.Queue.Key != workspaceQueueKey {
				continue
			}
			machine, path := pt.Machine, pt.Cwd
			if pt.Queue.Workspace != nil {
				machine, path = firstNonEmpty(pt.Queue.Workspace.Machine, machine), firstNonEmpty(pt.Queue.Workspace.Path, path)
			}
			queued = append(queued, autonomy.NewWorkQueueItem(pt.TodoID, pt.Title, machine, path, 44).WithTimestamp(pt.Queue.QueuedAt))
		}
	}
	autonomy.SortWorkQueueItems(queued)
	var resLines []string
	if defs, err := s.resourceDefinitions(ctx); err == nil {
		for _, d := range defs {
			snap := s.resourceMirror(ctx, d.ID)
			var running, slots, waiting int
			if snap.Queue != nil {
				running, slots, waiting = len(snap.Queue.Running), snap.Queue.Slots, len(snap.Queue.Waiting)
			}
			resLines = append(resLines, autonomy.FormatResourceLine(d.ID, d.Capacity, running, slots, waiting, snap.Queue != nil, snap.Unknown))
		}
	}
	now := time.Now()
	prefix := []string{fmt.Sprintf("PRs merged in the past hour: %d", s.mergedPRsSince(now.Add(-time.Hour), now))}
	prefix = append(prefix, s.launcherGroupUsageLines(ctx, now)...)
	prefix = append(prefix, s.patrolWorkQueueLines(ctx, now)...)
	return autonomy.FormatScheduledWorkQueueWithPrefix(prefix, active, queued, resLines, scheduledWorkQueueMaxRunes)
}

func (s *Service) launcherGroupUsageLines(ctx context.Context, now time.Time) []string {
	store, ok := s.store().(interface {
		UsageDirSpans(context.Context, []time.Time, bool, []string) ([]db.UsageDirSpan, error)
	})
	if !ok {
		return nil
	}
	admGroups := s.admissionSettings(ctx).LauncherGroups
	groups := make([]autonomy.LauncherUsageGroup, len(admGroups))
	for i, g := range admGroups {
		groups[i] = autonomy.NewLauncherUsageGroup(g.Name, g.Launchers)
	}
	return autonomy.FetchLauncherGroupUsage(ctx, now, groups, func(rctx context.Context, bounds []time.Time, detail bool, dirs []string) ([]autonomy.LauncherUsageRow, error) {
		spans, err := store.UsageDirSpans(rctx, bounds, detail, dirs)
		if err != nil {
			return nil, err
		}
		out := make([]autonomy.LauncherUsageRow, len(spans))
		for i, sp := range spans {
			out[i] = autonomy.NewLauncherUsageRow(sp.Launcher, sp.Model, sp.Input, sp.CacheWrite, sp.CacheRead, sp.Output)
		}
		return out, nil
	})
}

func (s *Service) patrolWorkQueueLines(ctx context.Context, now time.Time) []string {
	cfg := s.settings(ctx)
	_, names := s.currentLeaders(ctx, cfg)
	type target struct {
		ok   bool
		name string
	}
	targets := map[string]target{}
	var todos []Todo
	s.todos.mu.RLock()
	for _, todo := range s.todos.todos {
		if todo != nil && todo.DoneAt == nil && !todo.Cancelled() && !todo.isConcern() && !isAskTodo(todo.ID) &&
			strings.TrimSpace(todo.MergedInto) == "" && effectiveTodoItemType(*todo, false) != db.ItemTypePersonal {
			todos = append(todos, *todo)
		}
	}
	s.todos.mu.RUnlock()
	candidates := make([]autonomy.PatrolCandidate, 0, len(todos))
	for _, t := range todos {
		ownerless := t.StartError == "" && (t.SomedayUntil == nil || !t.SomedayUntil.After(now)) && !todoHeld(t, cfg)
		halfMoved, dirName := false, ""
		if dir, sup := t.DirectionID, supervisorOf(t); dir != "" && dir != cfg.Main && slices.Contains(cfg.Leaders, dir) && sup != "" && sup != dir && !todoHasActiveAgent(t) {
			to, seen := targets[dir]
			if !seen {
				d, known, loaded := s.directionSnapshot(ctx, dir)
				to = target{ok: loaded && !(known && (d.Outside != nil || d.EndedAt != nil)), name: cmp.Or(strings.TrimSpace(names[dir]), strings.TrimSpace(d.Name), short(dir))}
				targets[dir] = to
			}
			halfMoved, dirName = to.ok, to.name
		}
		waiting := strings.TrimSpace(t.WaitingKind) != "" || strings.TrimSpace(t.WaitingOn) != ""
		candidates = append(candidates, autonomy.NewPatrolCandidate(t.ID, t.Title, dirName, ownerless, halfMoved, waiting, t.CreatedAt, cmp.Or(t.UpdatedAt, t.CreatedAt)))
	}
	oldest := map[string]time.Time{}
	status := s.autopullStatusWithOldestReady(ctx, now, oldest)
	return autonomy.BuildPatrolLines(candidates, status, oldest, s.autopull.StatusSnapshot().FirstSweepAt(), now)
}
