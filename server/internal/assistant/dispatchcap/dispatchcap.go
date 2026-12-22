// Package dispatchcap holds the small pure policy and receipt formatting shared by the five dispatch entries
// (task_plan, a2a_send, agent_start, dispatch_start, task_spawn) so the unified capability closure has one
// vocabulary for the resolved level and the mode the child actually starts at. It never touches the database,
// the node or the clock; the root wiring gathers the facts and calls these functions.
//
//persona:layer library
package dispatchcap

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

// EchoTask is Echo for a plan task's persisted resolved-launch snapshot and settled permission mode.
func EchoTask(resolved *assistantwire.ResolvedLaunchWire, permission string) string {
	capability, mode := "", permission
	if resolved != nil {
		capability = resolved.Capability
		// The resolved snapshot is what the launch will apply. In particular, capability=plan forces plan even when
		// the task's pre-settlement permission field still holds the configured writable default.
		if resolved.LegacyMode == "plan" || mode == "" && resolved.LegacyMode == "acceptEdits" {
			mode = resolved.LegacyMode
		}
	}
	return Echo(capability, mode)
}

// Echo renders the canonical capability level and the concrete node permission mode a dispatch receipt reports
// back to the calling conversation (X3/G20): the receipt must say what the child actually runs at, not only the
// entry's input. Empty values are omitted; when neither is known it returns "". The returned text is a compact
// suffix meant to be appended to an existing English receipt line, e.g. " [capability=readonly, permission_mode=plan]".
func Echo(capability, deliveredMode string) string {
	capability = DisplayCapability(capability, deliveredMode)
	parts := make([]string, 0, 2)
	if c := strings.TrimSpace(capability); c != "" {
		parts = append(parts, "capability="+c)
	}
	if m := strings.TrimSpace(deliveredMode); m != "" {
		parts = append(parts, "permission_mode="+m)
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, ", ") + "]"
}

// ExplicitModeNames are the fine-grained permission modes a caller may name explicitly. An explicit value from
// this set is the resolved authority and must not be absorbed into a launcher's allow-all default (X3).
var ExplicitModeNames = func() map[string]bool {
	names := map[string]bool{"dontAsk": true} // Legacy explicit input, never advertised as a standard mode.
	for _, mode := range proto.PermissionModes {
		names[mode] = true
	}
	return names
}()

// CallerNamedMode reports whether raw is a caller-explicit fine permission mode (trimmed, case-sensitive as the
// wire modes are). Empty or unknown text is not an explicit choice.
func CallerNamedMode(raw string) bool {
	return ExplicitModeNames[strings.TrimSpace(raw)]
}

// FailClosedReadonly is the policy the unified dispatch validation applies to a readonly intent on a runtime
// whose readonly enforcement is only prompt-level or absent: refuse the start with the resolver's
// readonly_unsupported alternatives instead of silently delivering a writable mode (G19). Strong-enforcing
// runtimes (Claude default-mode PermissionRequest + PreToolUse readonlyguard, Codex sandbox) never reach this decision.
func FailClosedReadonly(promptOnlyOrUnsupported bool) bool {
	return promptOnlyOrUnsupported
}

// NonTaskPlanReadonly is the X1/G4 custody-promotion origin gate: a custody-recorded resolved level of
// "readonly" promotes a dispatch from every entry except task_plan (a2a_send, agent_start, dispatch_start,
// task_spawn, retry) so its ExitPlanMode/permission cards are refused before creation exactly like a started
// plan's readonly task. task_plan-origin agents stay governed by the started-plan read-only check in the root
// sessionLevel, so a plan that moved away from started keeps its original card/report guards. level is the
// canonical level projected by capabilityadapt.ResolvedLevel from the resolved wire.
func NonTaskPlanReadonly(origin, level string) bool {
	return origin != "task_plan" && level == "readonly"
}

// LevelOf projects a resolved-launch wire's canonical level; the root injects capabilityadapt.ResolvedLevel so
// this library stays free of the capability adapter package.
type LevelOf func(capability, legacyMode string) string

// CustodyRowPromotesReadonly interprets one custody resolved-launch JSON row for the X1/G4 promotion.
func CustodyRowPromotesReadonly(origin string, resolvedLaunchJSON []byte, levelOf LevelOf) bool {
	if origin == "task_plan" || len(resolvedLaunchJSON) == 0 || levelOf == nil {
		return false
	}
	var w assistantwire.ResolvedLaunchWire
	if json.Unmarshal(resolvedLaunchJSON, &w) != nil {
		return false
	}
	return NonTaskPlanReadonly(origin, levelOf(w.Capability, w.LegacyMode))
}

// LinkPromotesReadonly interprets an in-memory subagent link's resolved launch for the X1/G4 promotion.
func LinkPromotesReadonly(origin string, resolved *assistantwire.ResolvedLaunchWire, levelOf LevelOf) bool {
	if resolved == nil || levelOf == nil {
		return false
	}
	return NonTaskPlanReadonly(origin, levelOf(resolved.Capability, resolved.LegacyMode))
}

// ExplicitCallerPermission reports whether a task carries a non-blank caller-named permission pointer (X3/G20): the
// caller named a mode, so the settlement must not absorb it into an allow-all default. Read-only tasks leave the
// pointer empty and keep the readonly ceiling settlement.
func ExplicitCallerPermission(p *string) bool {
	return p != nil && strings.TrimSpace(*p) != ""
}

// EchoLaunchPermission renders the capability/mode suffix for an agent-start receipt. The tool params carry the
// permission mode the start applied to the node; when it is absent or not a string the resolved legacy mode is used.
func EchoLaunchPermission(params map[string]any, capability, resolvedLegacyMode string) string {
	mode, _ := params["permission_mode"].(string)
	return Echo(capability, cmp.Or(mode, resolvedLegacyMode))
}

// NativeClaims excludes external, folded, gated and outward-facing calls.
func NativeClaims(ix proto.Interaction) (loop, write, read bool) {
	if ix.Kind != proto.IxPermission || ix.OutwardWrite || ix.GatedCommand != nil || ix.Agent != "" || ix.MCPServerName != "" || ix.MCPConfigSource != "" {
		return false, false, false
	}
	bash := ix.ToolName == "Bash"
	return ix.LoopPathsVerified && bash, ix.WorkspaceWriteVerified, ix.ReadPathsVerified && bash
}

// BashInspection settles a native Bash permission request for the session level. ask leaves it to a person at every
// level: the request names no command, or it is unconfirmed, an inspection to the card policy that its computer did
// not prove (loopProven covers fixed loop operands, readProven every path it names); its card says so. Otherwise
// inspection says it only reads in its workspace, and anything else is a write.
func BashInspection(ix proto.Interaction, loopProven, readProven bool) (inspection, ask, unconfirmed bool) {
	if bashCommand(ix.ToolInput) == "" {
		return false, true, false
	}
	inspection = !ix.OutwardWrite && ix.GatedCommand == nil && readonlycmd.SafeCard(ix.ToolInput, ix.Cwd, loopProven)
	return inspection && readProven, inspection && !readProven, inspection && !readProven
}

// bashCommand is a Bash permission's command text, trimmed; empty when it has none.
func bashCommand(raw json.RawMessage) string {
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	return strings.TrimSpace(in.Command)
}

// TaskWorkspaceMode binds a named workspace or full grant before launcher defaults
// are applied, including when a queued task is placed again. A named full is Allow all on every runtime (the launch
// already refused it above the caller's ceiling): left to the defaults, a runtime without Allow all by default (Codex)
// would settle the hub's default mode instead of the capability asked.
func TaskWorkspaceMode(request string, r assistantwire.ResolvedLaunchWire, caller *string, readonly bool) string {
	if readonly || IsPlanCapability(request) || ExplicitCallerPermission(caller) {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(request), "full") && r.Capability != "readonly" {
		return proto.ModeBypass
	}
	named := strings.EqualFold(strings.TrimSpace(request), "workspace")
	// Configured modes already flow through TaskDefault. They must not
	// replace a mode retained from a previous attempt on the same runtime.
	if !named {
		return ""
	}
	if r.LegacyMode == "plan" || r.Capability == "readonly" {
		return "plan"
	}
	if r.Runtime == "claude" || r.Runtime == "agy" { // both take accept-edits explicitly (agy: --mode accept-edits)
		return "acceptEdits"
	}
	switch r.LegacyMode {
	case "default", "auto", "acceptEdits":
		return r.LegacyMode
	}
	return "default"
}

// TaskLauncher supplies the permission features of the selected launcher.
type TaskLauncher interface {
	AllowAll() bool
	AllowAllOver(string) bool
	SupportsPermissionMode(string) bool
}

// TaskDefault applies only after explicit grants have been settled. A
// read-only dispatch retains its independent execution constraint.
func TaskDefault(fit TaskLauncher, readonly bool, current, configured string, allowFull func() bool) string {
	switch {
	case readonly:
		if fit.AllowAll() {
			return proto.ModeBypass
		}
	case configured != "" && fit.SupportsPermissionMode(configured):
		return cmp.Or(current, configured)
	case fit.AllowAllOver(current) && (allowFull == nil || allowFull()):
		return proto.ModeBypass
	}
	return current
}
