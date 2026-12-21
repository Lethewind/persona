package capabilityadapt

import (
	"github.com/nwverse/persona/server/internal/assistant/capability"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// The verdicts and reasons a Record names, and the levels it reads and writes.
const (
	verdictAllow           = "allow"
	verdictDeny            = "deny"
	verdictDefer           = "defer"
	reasonReadonlyWrite    = "readonly_write"
	reasonReadonlyPlanExit = "readonly_plan_exit"
	levelReadonly          = "readonly"
	levelWorkspace         = "workspace"
	levelFull              = "full"
)

// The card kinds a Rule reads (proto.Interaction's kinds).
const (
	kindPermission = "permission"
	kindPlan       = "plan"
)

// Record is a level or a verdict as plain data. Level is "readonly", "workspace" or "full", empty when no level could
// be told. Verdict is "allow", "deny" or "defer"; a denial's Reason is "readonly_write" or "readonly_plan_exit".
type Record struct {
	Level   string
	Verdict string
	Reason  string
}

// Level is the level of a session, from what started it (section 3.2.1's entry translation): a read-only task is
// readonly; plan, default, acceptEdits and auto are workspace (a plan-mode session cannot write until its plan is
// approved, and that approval is a card its route decides); bypassPermissions is full. Any other mode tells no level.
func Level(readonly bool, permissionMode string) Record {
	switch {
	case readonly:
		return Record{Level: levelReadonly}
	case permissionMode == "plan", permissionMode == "default", permissionMode == "acceptEdits", permissionMode == "auto":
		return Record{Level: levelWorkspace}
	case permissionMode == "bypassPermissions":
		return Record{Level: levelFull}
	}
	return Record{}
}

// ResolvedLevel is the single capability truth a dispatch persisted on its custody record (the launch resolver's
// canonical Capability, "readonly", "workspace" or "full"). A snapshot without a parseable canonical capability (a
// legacy record) falls back to the session's legacy permission mode through Level, so older custody rows and
// owner-started sessions keep the derivation they had.
func ResolvedLevel(capabilityRaw, legacyMode string) Record {
	if _, f := outcome.Unpack(capability.ParseLevel(capabilityRaw)); f == nil {
		return Record{Level: capabilityRaw}
	}
	return Level(false, legacyMode)
}

// Rule is capability.Decide for a card of kind and tool that a session at level raised, as a Record. persona says tool
// is one of Persona's own MCP tools, named by its identity without the MCP prefix; otherwise it is the agent's own tool
// (Bash, Read, WebFetch...). A report counts only from Persona's tools and a built-in tool only when it is not one, so
// a tool of another server that borrows a name decides nothing. safeCommand says a read-only check found the card's
// command safe; it is read for Bash only. A level that does not parse decides nothing: the card is deferred to its
// route.
func Rule(level, kind, tool string, persona, safeCommand bool) Record {
	return VerifiedRule(level, kind, tool, persona, safeCommand, false)
}

// VerifiedRule also considers a native write verified by the executing node.
func VerifiedRule(level, kind, tool string, persona, safeCommand, verified bool) Record {
	return ScopedRule(level, kind, tool, persona, safeCommand, verified, false)
}

// ScopedRule treats only an authenticated Persona permission request with a live read grant as inspection.
func ScopedRule(level, kind, tool string, persona, safeCommand, verified, delegated bool) Record {
	l, f := outcome.Unpack(capability.ParseLevel(level))
	if f != nil {
		return Record{Verdict: verdictDefer}
	}
	var w verdictRecord
	ix := interaction(kind, tool, persona, safeCommand)
	if delegated && persona && kind == kindPermission {
		ix = capability.InteractionInspect()
	}
	if verified && ix == capability.InteractionWrite() {
		ix = capability.InteractionWorkspaceWrite()
	}
	capability.Decide(l, ix).Accept(&w)
	w.record.Level = level
	return w.record
}

// interaction is what a card of kind and tool asks to do.
func interaction(kind, tool string, persona, safeCommand bool) capability.Interaction {
	if kind == kindPlan {
		if tool == "ExitPlanMode" && !persona {
			return capability.InteractionLeavePlan()
		}
		return capability.InteractionOther()
	}
	if kind != kindPermission {
		return capability.InteractionOther()
	}
	if persona {
		switch tool {
		case "persona_tools_search", "todo_decisions", "todo_repositories_get":
			return capability.InteractionInspect()
		case "report_to_supervisor", "a2a_report", "a2a_get", "a2a_read", "a2a_sessions", "expand_event":
			return capability.InteractionReport()
		}
		return capability.InteractionOther()
	}
	switch tool {
	case "Read", "Grep", "Glob", "LS":
		return capability.InteractionInspect()
	case "WebFetch", "WebSearch":
		return capability.InteractionNetRead()
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return capability.InteractionWrite()
	case "Bash":
		if safeCommand {
			return capability.InteractionInspect()
		}
		return capability.InteractionWrite()
	}
	return capability.InteractionOther()
}

// verdictRecord writes the verdict it is told as a Record.
type verdictRecord struct{ record Record }

func (w *verdictRecord) VisitAllow() { w.record.Verdict = verdictAllow }
func (w *verdictRecord) VisitDefer() { w.record.Verdict = verdictDefer }
func (w *verdictRecord) VisitDeny(reason capability.Reason) {
	w.record.Verdict = verdictDeny
	reason.Accept(w)
}
func (w *verdictRecord) VisitReadonlyWrite()    { w.record.Reason = reasonReadonlyWrite }
func (w *verdictRecord) VisitReadonlyPlanExit() { w.record.Reason = reasonReadonlyPlanExit }
