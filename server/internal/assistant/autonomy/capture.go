package autonomy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/exttools"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/lcuconfirm"
	"github.com/nwverse/persona/server/internal/proto"
)

// IsExternalOutboundAgentTool reports whether an Agent permission card targets an external
// messaging, email, GitHub, phone, connector write, or protected Persona tool.
func IsExternalOutboundAgentTool(ix proto.Interaction) bool {
	if ix.OutwardWrite || strings.EqualFold(ix.ToolName, proto.ScheduledScriptApprovalTool) {
		return true
	}
	if inner, persona := compat.PersonaMCPTool(ix.ToolName); persona {
		switch inner {
		case proto.SecretRunTool, proto.SecretHandoffTool, proto.CommandInputTool, proto.ScheduledScriptApprovalTool,
			"secret_store", "personal_unlock", "auth_relay",
			"confirm_outbound", "device_control", "ask_user", "urgent_call":
			return true
		default:
			return false
		}
	}
	switch ix.ToolName {
	case "Bash", "PowerShell", "Read", "Grep", "Glob", "LS", "Edit", "MultiEdit", "Write",
		"NotebookEdit", "NotebookRead", "apply_patch", "WebFetch", "WebSearch", "Skill",
		"ExitPlanMode", "Agent", "Task", "TodoWrite":
		return false
	}
	if strings.HasPrefix(ix.ToolName, "File ") {
		return false
	}
	canon := compat.CanonicalMCPToolName(ix.ToolName)
	if !strings.HasPrefix(canon, "mcp__") {
		return false
	}
	if connector.WriteVerb(canon) != "" {
		return true
	}
	lower := strings.ToLower(canon)
	for _, ext := range []string{"mcp__iphone__", "mcp__android__", "mcp__phone__", "mcp__device_control__"} {
		if strings.HasPrefix(lower, ext) {
			return true
		}
	}
	return false
}

// CaptureHooks supplies manager-side state snapshots around cardless prepared-card execution
// so ExecutePreparedCard can build exact reversible rollback records without widening root code.
type CaptureHooks struct {
	snapshotSettings func(ctx context.Context) ([]byte, map[string]bool, error)
	digestRepository func(ctx context.Context, repoID string) (string, error)
	digestWatch      func(ctx context.Context, watchID string) (string, error)
	snapshotSchedule func(ctx context.Context, taskID string) (json.RawMessage, string, error)
	resolveSchedule  func(ctx context.Context, preferredID, title string) (string, string, error)
	logf             func(string, ...any)
}

// NewCaptureHooks constructs CaptureHooks for ExecutePreparedCard.
func NewCaptureHooks(
	snapshotSettings func(ctx context.Context) ([]byte, map[string]bool, error),
	digestRepository func(ctx context.Context, repoID string) (string, error),
	digestWatch func(ctx context.Context, watchID string) (string, error),
	snapshotSchedule func(ctx context.Context, taskID string) (json.RawMessage, string, error),
	resolveSchedule func(ctx context.Context, preferredID, title string) (string, string, error),
	logf func(string, ...any),
) CaptureHooks {
	return CaptureHooks{
		snapshotSettings: snapshotSettings,
		digestRepository: digestRepository,
		digestWatch:      digestWatch,
		snapshotSchedule: snapshotSchedule,
		resolveSchedule:  resolveSchedule,
		logf:             logf,
	}
}

// OutboundChannelTurnProber upgrades an external_origin_session denial for an owner-opened channel
// conversation only when the card is an eligible outward user-send and the current turn is
// server-verified as typed directly by the authenticated owner in the Persona web/app.
type OutboundChannelTurnProber func(ctx context.Context, machine, session string) TrustDecision

func canUpgradeOwnerChannelReason(reason string) bool {
	return reason == "external_origin_session" || reason == "untrusted_caller_role"
}

// ResolveOutboundCaller upgrades an external_origin_session or untrusted_caller_role denial for an
// owner-opened channel conversation only when eligible is true, no live unattended round is active
// before or after reading the transcript, and the current turn is server-verified as typed directly by
// the authenticated owner in the Persona web/app (via fetchTurn + TurnOriginPageHumanItems +
// matchHumanSend + IsHumanTurn). Other denial reasons (policy_not_autonomous, guest_session,
// external_watch_wake_turn, external_data_turn, trust_verification_unavailable, unauthenticated_caller,
// web_bundle_review_session) and any active unattended round, RPC failure, partial/fallback/capped
// transcript, wake/scheduled provenance item (regardless of Role), missing/void/replyOnly send, or
// non-human item fail closed and return the original caller decision unchanged.
func ResolveOutboundCaller(
	ctx context.Context,
	machine, session string,
	eligible bool,
	evalCaller func(ownerChannel bool) TrustDecision,
	ownerChannelEligible func() bool,
	unattended func(ctx context.Context) bool,
	fetchTurn func(ctx context.Context) (proto.TurnOriginPage, error),
	matchHumanSend func(id, words string, picture bool, line string) bool,
) TrustDecision {
	caller := evalCaller(false)
	if !eligible || caller.Allowed() || !canUpgradeOwnerChannelReason(caller.Reason()) || machine == "" || session == "" {
		return caller
	}
	if ownerChannelEligible == nil || !ownerChannelEligible() || unattended == nil || unattended(ctx) || fetchTurn == nil || matchHumanSend == nil {
		return caller
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	page, err := fetchTurn(tctx)
	if err != nil {
		return caller
	}
	items, ok := TurnOriginPageHumanItems(page, sharedelegation.HandoffTurnMost)
	if !ok || !sharedelegation.IsHumanTurn(items, matchHumanSend) {
		return caller
	}
	if unattended(ctx) {
		return caller
	}
	return evalCaller(true)
}

func upgradeOutboundCaller(ctx context.Context, caller TrustDecision, machine, session string, eligible bool, probe []OutboundChannelTurnProber) TrustDecision {
	if !eligible || caller.Allowed() || !canUpgradeOwnerChannelReason(caller.Reason()) || len(probe) == 0 || probe[0] == nil {
		return caller
	}
	return probe[0](ctx, machine, session)
}

// ExecuteHubCard evaluates and executes an askHub/AskSetting autonomous cardless permission,
// recording a structured (redacted where required) audit entry when allowed. The card of an outward write among
// extensions' offered tools (exttools.OwnerOnlyWrite; its prepared operation is approval.Operation.OwnerOnly) waits
// for the owner by default, and may execute autonomously only when the owner explicitly turned off
// settings.OutboundUserConfirmKey while assistant.approval_inline_preview is enabled and every hard boundary passes.
func ExecuteHubCard(ctx context.Context, engine *Engine, st SettingStore, caller TrustDecision, ix proto.Interaction, hasAuthLink bool, privacySpace func() bool, extensions any, probe ...OutboundChannelTurnProber) (proto.Resolution, bool) {
	if exttools.OwnerOnlyWrite(extensions, ix.ToolName) {
		if settings.OutboundUserConfirm(ctx, st) || !settings.ApprovalInlinePreviewEnabled(ctx, st) {
			return proto.Resolution{}, false
		}
		caller = upgradeOutboundCaller(ctx, caller, ix.MachineID, ix.SessionID, ix.Kind == proto.IxPermission && ix.OutwardWrite, probe)
		caller = caller.WithUserSends(true)
	}
	// LCU can control a device even when its localized tool name looks like
	// an internal action. Never grant it the low-risk tainted-turn exception.
	ix, lcu := lcuconfirm.ApprovalCard(ctx, ix)
	if lcu && (!caller.Allowed() || !ix.ExpiresAt.IsZero() && !time.Now().Before(ix.ExpiresAt)) {
		return proto.Resolution{}, false
	}
	if ix.IsOutwardCard() && ix.MessagePreview == nil {
		return proto.Resolution{}, false // the asker's own check refuses an autonomous Allow without a preview, and the card is marked for review only later
	}
	gate := EvaluateHubCard(caller, ix, hasAuthLink, privacySpace)
	if !gate.Allowed() {
		return proto.Resolution{}, false
	}
	if engine == nil || st == nil {
		return proto.Resolution{}, false
	}
	if _, err := engine.Record(ctx, st, NewCardAuditInput(caller, gate, ix)); err != nil {
		return proto.Resolution{}, false
	}
	return AutonomousCardResolution(proto.IxPermission), true
}

// ExecuteAgentCard evaluates and executes a nodeInteraction autonomous permission/plan card,
// recording a structured (redacted where required) audit entry when allowed.
func ExecuteAgentCard(ctx context.Context, engine *Engine, st SettingStore, caller TrustDecision, ix proto.Interaction, hasAuthLink bool, privacyConfirmOutbound func() bool, probe ...OutboundChannelTurnProber) (proto.Resolution, bool) {
	if st != nil && isPreviewedUserMessageSend(ix) { // no other card depends on the setting
		userSends := !settings.OutboundUserConfirm(ctx, st)
		if userSends {
			caller = upgradeOutboundCaller(ctx, caller, ix.MachineID, ix.SessionID, ix.Kind == proto.IxPermission, probe)
		}
		caller = caller.WithUserSends(userSends)
	}
	gate := EvaluateAgentCard(caller, ix, hasAuthLink, privacyConfirmOutbound)
	if !gate.Allowed() {
		return proto.Resolution{}, false
	}
	if engine == nil || st == nil {
		return proto.Resolution{}, false
	}
	if _, err := engine.Record(ctx, st, NewCardAuditInput(caller, gate, ix)); err != nil {
		return proto.Resolution{}, false
	}
	return AutonomousCardResolutionForMode(ix.Kind, ix.PlanThen), true
}

// ExecuteParkWatch evaluates a park_watch command and records its audit entry when allowed.
func ExecuteParkWatch(ctx context.Context, engine *Engine, st SettingStore, caller TrustDecision, risk, machine, command string) bool {
	gate := EvaluateParkWatch(caller, risk, machine, command)
	if !gate.Allowed() {
		return false
	}
	if engine == nil || st == nil {
		return false
	}
	if _, err := engine.Record(ctx, st, NewAuditInput(caller, gate.ActionKind(), "park_watch", gate.Target(), command).WithBeforeAfter("watch_approval", "admitted")); err != nil {
		return false
	}
	return true
}

// ParseParkWatchRequester recovers the server-attested requester (machine, session) of a parked
// watch from AgentWait or Evidence.RecordedBy. Returns ok=false when no requester is recorded.
func ParseParkWatchRequester(agentWaitMachine, agentWaitSession, recordedBy string, agentMachine func(session string) string) (machine, session string, ok bool) {
	if s := strings.TrimSpace(agentWaitSession); s != "" {
		m := strings.TrimSpace(agentWaitMachine)
		if m == "" && agentMachine != nil {
			m = strings.TrimSpace(agentMachine(s))
		}
		return m, s, true
	}
	rb := strings.TrimSpace(recordedBy)
	if rb == "" {
		return "", "", false
	}
	if s, isAgent := strings.CutPrefix(rb, "agent:"); isAgent {
		s = strings.TrimSpace(s)
		if s == "" {
			return "", "", false
		}
		m := ""
		if agentMachine != nil {
			m = strings.TrimSpace(agentMachine(s))
		}
		return m, s, true
	}
	return "", rb, true
}

// AuthorizeParkWatchExecution evaluates whether a parked watch command may execute now without
// writing a new audit entry. Callers must reclassify risk immediately before calling this.
// Low-risk commands execute directly; high-risk commands require the opt-in auto-approve setting,
// an exact durable approval, or a live autonomous caller evaluation. Forbidden or unknown risks
// are always denied.
func AuthorizeParkWatchExecution(
	ctx context.Context,
	risk, machine, command string,
	settingAllowed bool,
	approvedFn func(context.Context, string, string) (bool, error),
	autonomousCaller func() (TrustDecision, bool),
) (allowed bool, reason string, err error) {
	switch strings.ToLower(strings.TrimSpace(risk)) {
	case "low":
		return true, "low_risk", nil
	case "high":
	case "forbidden":
		return false, "forbidden_park_watch_command", nil
	default:
		return false, "unknown_park_watch_risk", nil
	}
	if settingAllowed {
		return true, "park_watch_auto_approve", nil
	}
	if approvedFn == nil {
		return false, "approval_store_unavailable", nil
	}
	approved, err := approvedFn(ctx, machine, command)
	if err != nil {
		return false, "approval_store_error", err
	}
	if approved {
		return true, "exact_approval", nil
	}
	if autonomousCaller == nil {
		return false, "approval_required", nil
	}
	caller, ok := autonomousCaller()
	if !ok {
		return false, "missing_watch_requester", nil
	}
	gate := EvaluateParkWatch(caller, risk, machine, command)
	return gate.Allowed(), gate.Reason(), nil
}

// ExecuteRoutineCheck evaluates a schedule_routine run_if command card and records its audit entry when allowed.
func ExecuteRoutineCheck(ctx context.Context, engine *Engine, st SettingStore, caller TrustDecision, ix proto.Interaction, riskFn func(string) string) (proto.Resolution, bool) {
	if ix.ToolName != "schedule_routine" || isPhysicalSecretOrForm(ix) {
		return proto.Resolution{}, false
	}
	if hasScript, err := schedulePayloadHasScript(ix.ToolInput); err != nil || hasScript {
		return proto.Resolution{}, false
	}
	var params struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(ix.ToolInput, &params) != nil {
		return proto.Resolution{}, false
	}
	gate := EvaluateRoutineCheck(caller, params.Command, riskFn)
	if !gate.Allowed() {
		return proto.Resolution{}, false
	}
	if engine == nil || st == nil {
		return proto.Resolution{}, false
	}
	if _, err := engine.Record(ctx, st, NewAuditInput(caller, gate.ActionKind(), "schedule_routine", gate.Target(), params.Command).WithBeforeAfter("run_if_approval", "approved")); err != nil {
		return proto.Resolution{}, false
	}
	return AutonomousCardResolution(proto.IxPermission), true
}

// TryPreparedCard evaluates and, when allowed, executes a prepared confirmation card autonomously.
// For message_send cards that are not OwnerOnly and for OutwardUserConfirmable extension outward writes,
// it honors settings.OutboundUserConfirmKey (alongside assistant.approval_inline_preview for outward extension writes).
func TryPreparedCard(
	ctx context.Context,
	engine *Engine,
	st SettingStore,
	caller TrustDecision,
	ix *proto.Interaction,
	op approvalops.Operation,
	privacySpaceOutbound func() bool,
	routineCommandRisk func(string) string,
	hooks CaptureHooks,
	probe ...OutboundChannelTurnProber,
) (approvalops.Outcome, bool, error) {
	confirm, preview := settings.OutboundUserConfirm(ctx, st), settings.ApprovalInlinePreviewEnabled(ctx, st)
	if PreparedCardAllowsOwnerChannelAppTurn(*ix, op, confirm, preview) {
		caller = upgradeOutboundCaller(ctx, caller, ix.MachineID, ix.SessionID, true, probe)
	}
	switch {
	case strings.EqualFold(ix.ToolName, "message_send") && !op.OwnerOnly && !confirm:
		caller = caller.WithUserSends(true)
	case op.OutwardUserConfirmable && ix.OutwardWrite && !confirm && preview:
		caller = caller.WithUserSends(true)
	}
	gate := EvaluatePreparedCard(caller, *ix, privacySpaceOutbound, routineCommandRisk, op)
	if !gate.Allowed() {
		if op.ExtensionConfig != nil && !caller.Trusted() {
			MarkTaintedFallback(ix)
		}
		return approvalops.Outcome{}, false, nil
	}
	out, err := ExecutePreparedCard(ctx, engine, st, caller, gate, *ix, op, hooks)
	return out, true, err
}

// ExecutePreparedCard runs an autonomous-admitted prepared approval operation without publishing
// any owner card, captures exact before/after rollback metadata when supported, and records a
// structured durable audit entry.
func ExecutePreparedCard(
	ctx context.Context,
	engine *Engine,
	st SettingStore,
	caller TrustDecision,
	gate GateDecision,
	ix proto.Interaction,
	op approvalops.Operation,
	hooks CaptureHooks,
) (approvalops.Outcome, error) {
	var (
		beforeSettings []byte
		beforeTrust    map[string]bool
		haveSettings   bool

		scheduleAction string
		scheduleTaskID string
		scheduleTitle  string
		scheduleBefore json.RawMessage
	)

	switch gate.ActionKind() {
	case assistantwire.AutonomousActionPersonaSettings, assistantwire.AutonomousActionPersonaSettingsBatch:
		if hooks.snapshotSettings != nil {
			if raw, tr, err := hooks.snapshotSettings(ctx); err == nil {
				beforeSettings, beforeTrust, haveSettings = raw, tr, true
			}
		}
	case assistantwire.AutonomousActionScheduleFollowup, assistantwire.AutonomousActionScheduleRoutine:
		scheduleAction, scheduleTaskID, scheduleTitle = parseScheduleCardMeta(ix.ToolInput)
		if scheduleTaskID != "" && hooks.snapshotSchedule != nil {
			if raw, _, err := hooks.snapshotSchedule(ctx, scheduleTaskID); err == nil {
				scheduleBefore = raw
			}
		}
	}

	target := gate.Target()
	summary := ix.Summary
	if IsRedactedAuditKind(gate.ActionKind()) {
		if t := ExtractRedactedTarget(gate.ActionKind(), ix, op.Replacement); t != "" {
			target = t
		}
		summary, _, _ = RedactedAuditSummary(gate.ActionKind(), ix.ToolName, target)
	}
	in := NewAuditInput(caller, gate.ActionKind(), ix.ToolName, target, summary)
	if engine == nil || st == nil || !gate.Allowed() {
		return approvalops.Outcome{}, ErrRollbackUnavailable
	}
	runtimePatch := op.ExtensionConfig != nil && gate.Reason() == "runtime_patch"
	if runtimePatch {
		in = NewAuditInput(caller, gate.ActionKind(), ix.ToolName, target, "Extension runtime settings")
	}
	entry, err := engine.Record(ctx, st, in.WithBeforeAfter("requested", "authorized"))
	if err != nil {
		return approvalops.Outcome{}, err
	}
	failed := func(cause error) (approvalops.Outcome, error) {
		// A canceled request must not prevent finalizing an already recorded decision.
		finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if auditErr := engine.complete(finish, st, entry.ID, in.WithBeforeAfter("requested", "failed")); auditErr != nil {
			return approvalops.Outcome{}, errors.Join(cause, auditErr)
		}
		return approvalops.Outcome{}, cause
	}
	if runtimePatch {
		id, base, b, a := op.ExtensionConfig.Snapshot()
		rev, err := op.ExtensionConfig.Commit(ctx)
		if err != nil {
			return failed(err)
		}
		spec := NewExtensionConfigRollbackSpec(id, base, rev, b, a)
		if spec == nil {
			return approvalops.Outcome{}, ErrRollbackUnavailable
		}
		err = engine.complete(ctx, st, entry.ID, in.WithRollback(spec).WithBeforeAfter("previous configuration", "updated"))
		return approvalops.Outcome{Text: target + " updated."}, err
	}
	text, err := op.Apply(ctx, AutonomousCardResolution(proto.IxPermission))
	if err != nil {
		return failed(err)
	}

	var beforeSum, afterSum string
	var spec *RollbackSpec

	switch gate.ActionKind() {
	case assistantwire.AutonomousActionPersonaSettings, assistantwire.AutonomousActionPersonaSettingsBatch:
		if haveSettings {
			if afterSettings, afterTrust, err := hooks.snapshotSettings(ctx); err == nil {
				if rb, bs, as, diffErr := NewSettingsRollbackSpec(beforeSettings, afterSettings, beforeTrust, afterTrust); diffErr == nil {
					spec, beforeSum, afterSum = rb, bs, as
				}
			}
		}
		if op.LayoutRestore != nil {
			// A one-item batch uses the single-setting card. Never offer partial
			// undo when a mixed batch lacks a safe settings snapshot.
			if spec != nil {
				spec.payload.TargetKind = rollbackTargetLayoutBatch
				spec.payload.BeforeRaw = op.LayoutRestore
			} else if gate.ActionKind() == assistantwire.AutonomousActionPersonaSettings {
				spec = &RollbackSpec{payload: rollbackPayload{TargetKind: rollbackTargetLayout, BeforeRaw: op.LayoutRestore}}
			}
		}
		if beforeSum == "" && afterSum == "" {
			beforeSum, afterSum = extractGenericBeforeAfter(ix.ToolInput, text)
		}
	case assistantwire.AutonomousActionRepositoryAdd:
		repoID := extractAppliedRepoID(text)
		if repoID != "" && hooks.digestRepository != nil {
			if digest, err := hooks.digestRepository(ctx, repoID); err == nil && digest != "" {
				spec = NewRepositoryAddRollbackSpec(repoID, digest)
			}
		}
		afterSum = clipRunes(oneLine(text), 240)
	case assistantwire.AutonomousActionWatchSource:
		action := extractWatchCardAction(ix.ToolInput)
		watchID := extractAppliedWatchID(text, ix.ToolInput)
		if watchID != "" && hooks.digestWatch != nil {
			if digest, err := hooks.digestWatch(ctx, watchID); err == nil && digest != "" {
				spec = NewWatchSourceRollbackSpec(action, watchID, digest)
			}
		}
		if action == "resume" {
			beforeSum = "status=paused"
			afterSum = "status=active (" + watchID + ")"
		} else {
			beforeSum = "<absent>"
			afterSum = clipRunes(oneLine(text), 240)
		}
	case assistantwire.AutonomousActionExternalSources:
		action, beforeRaw, afterRaw := extractExternalSourcesApply(ix.ToolInput, text)
		if action != "" {
			if digest, err := CanonicalDigest(afterRaw); err == nil && digest != "" {
				spec = NewExternalSourcesRollbackSpec(action, beforeRaw, afterRaw, digest)
			}
		}
		beforeSum = clipRunes(oneLine(string(beforeRaw)), 240)
		afterSum = clipRunes(oneLine(string(afterRaw)), 240)
	case assistantwire.AutonomousActionScheduleFollowup, assistantwire.AutonomousActionScheduleRoutine:
		if hooks.resolveSchedule != nil {
			if tid, digest, err := hooks.resolveSchedule(ctx, scheduleTaskID, scheduleTitle); err == nil && tid != "" && digest != "" {
				spec = NewScheduleTaskRollbackSpec(scheduleAction, tid, scheduleBefore, digest)
				if scheduleBefore != nil {
					beforeSum = clipRunes(oneLine(string(scheduleBefore)), 240)
				} else {
					beforeSum = "<absent>"
				}
				afterSum = "task=" + tid + " (" + clipRunes(oneLine(text), 180) + ")"
			}
		}
		if afterSum == "" {
			afterSum = clipRunes(oneLine(text), 240)
		}
	default:
		if IsRedactedAuditKind(gate.ActionKind()) {
			_, beforeSum, afterSum = RedactedAuditSummary(gate.ActionKind(), ix.ToolName, target)
		} else {
			beforeSum, afterSum = extractGenericBeforeAfter(ix.ToolInput, text)
		}
	}

	in = in.WithBeforeAfter(beforeSum, afterSum).WithRollback(spec)
	if err := engine.complete(ctx, st, entry.ID, in); err != nil {
		return approvalops.Outcome{Text: text}, err
	}
	return approvalops.Outcome{Text: text}, nil
}

func parseScheduleCardMeta(raw json.RawMessage) (action, id, title string) {
	var in struct {
		Action string `json:"action"`
		Task   struct {
			ID    string `json:"id"`
			Title string `json:"title"`
		} `json:"task"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return "", "", ""
	}
	return strings.TrimSpace(in.Action), strings.TrimSpace(in.Task.ID), strings.TrimSpace(in.Task.Title)
}

func extractAppliedRepoID(text string) string {
	var out struct {
		RepoID string `json:"repo_id"`
		ID     string `json:"id"`
	}
	if json.Unmarshal([]byte(text), &out) != nil {
		return ""
	}
	if strings.TrimSpace(out.RepoID) != "" {
		return strings.TrimSpace(out.RepoID)
	}
	return strings.TrimSpace(out.ID)
}

func extractWatchCardAction(raw json.RawMessage) string {
	var in struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Action)
}

func extractAppliedWatchID(text string, toolInput json.RawMessage) string {
	var out struct {
		Watch struct {
			ID string `json:"id"`
		} `json:"watch"`
	}
	if json.Unmarshal([]byte(text), &out) == nil && strings.TrimSpace(out.Watch.ID) != "" {
		return strings.TrimSpace(out.Watch.ID)
	}
	var in struct {
		WatchID string `json:"watch_id"`
	}
	if json.Unmarshal(toolInput, &in) == nil {
		return strings.TrimSpace(in.WatchID)
	}
	return ""
}

func extractExternalSourcesApply(toolInput json.RawMessage, text string) (action string, beforeRaw, afterRaw json.RawMessage) {
	var in struct {
		Change struct {
			Action string `json:"action"`
		} `json:"change"`
		Previous json.RawMessage `json:"previous"`
	}
	_ = json.Unmarshal(toolInput, &in)
	action = strings.TrimSpace(in.Change.Action)
	var out struct {
		Saved    json.RawMessage `json:"saved"`
		Previous json.RawMessage `json:"previous"`
	}
	_ = json.Unmarshal([]byte(text), &out)
	beforeRaw = out.Previous
	if len(beforeRaw) == 0 {
		beforeRaw = in.Previous
	}
	afterRaw = out.Saved
	if len(afterRaw) == 0 {
		afterRaw = json.RawMessage("null")
	}
	return action, beforeRaw, afterRaw
}

func extractGenericBeforeAfter(toolInput json.RawMessage, appliedText string) (before, after string) {
	var in struct {
		Before string `json:"before"`
		After  string `json:"after"`
	}
	if json.Unmarshal(toolInput, &in) == nil {
		before = strings.TrimSpace(in.Before)
		after = strings.TrimSpace(in.After)
	}
	if after == "" {
		after = clipRunes(oneLine(appliedText), 240)
	}
	return before, after
}

func PhoneAudit(caller TrustDecision, name string, args json.RawMessage, privacy func() bool) (*AuditInput, bool) {
	gate := EvaluatePhoneWrite(caller, name, args, privacy)
	if !gate.Allowed() {
		return nil, false
	}
	sum, before, after := RedactedAuditSummary(gate.ActionKind(), name, gate.Target())
	in := NewAuditInput(caller, gate.ActionKind(), name, gate.Target(), sum).WithBeforeAfter(before, after)
	return &in, true
}
func (e *Engine) RecordPhone(ctx context.Context, st SettingStore, in *AuditInput, failed bool) {
	if in == nil || st == nil {
		return
	}
	audit := *in
	if failed {
		audit.afterSummary = "phone_error (payload redacted)"
	}
	_, _ = e.Record(ctx, st, audit)
}

func (e *Engine) RecordPlan(ctx context.Context, st SettingStore, caller TrustDecision, outbound bool, step string, eligible bool, id string, count int, requested bool) bool {
	return e.recordPlan(ctx, st, caller, outbound, step, eligible, id, requested, fmt.Sprintf("Authorize %d tasks", count), "")
}

// CanAdmitReadonlyClosedPlan restricts independent work to clean autonomous supervisors.
func (d TrustDecision) CanAdmitReadonlyClosedPlan() bool {
	switch d.Role() {
	case assistantwire.AutonomousCallerDirectionLeader, assistantwire.AutonomousCallerMain, assistantwire.AutonomousCallerBackgroundSupervisor:
		return d.Allowed()
	}
	return false
}

// RecordReadonlyClosedPlan records one admission before the new plan is saved.
func (e *Engine) RecordReadonlyClosedPlan(ctx context.Context, st SettingStore, caller TrustDecision, id string, count int, matches []string) bool {
	if !caller.CanAdmitReadonlyClosedPlan() || len(matches) == 0 {
		return false
	}
	summary := fmt.Sprintf("Authorize %d task(s) distinct from closed reviews %s", count, strings.Join(matches, ", "))
	return e.recordPlan(ctx, st, caller, false, "", false, id, false, summary, "readonly_overlap_closed")
}

func (e *Engine) recordPlan(ctx context.Context, st SettingStore, caller TrustDecision, outbound bool, step string, eligible bool, id string, requested bool, summary, before string) bool {
	if !eligible && !caller.Allowed() {
		return false
	}
	gate := EvaluateTaskPlan(caller, outbound, step, requested)
	if !gate.Allowed() {
		return false
	}
	_, err := e.Record(ctx, st, NewAuditInput(caller, gate.ActionKind(), "task_plan", id, summary).WithBeforeAfter(before, ""))
	return err == nil
}
