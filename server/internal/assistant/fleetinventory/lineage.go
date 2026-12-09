package fleetinventory

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// ParseSpawnFrom parses a node SpawnFrom marker ("<todo>@<parent-machine>/<parent-session>").
// It returns ok=false when any segment is missing or malformed.
func ParseSpawnFrom(raw string) (todoID, parentMachine, parentSession string, ok bool) {
	todoID, parent, hasAt := strings.Cut(strings.TrimSpace(raw), "@")
	if !hasAt {
		return "", "", "", false
	}
	todoID = strings.TrimSpace(todoID)
	parentMachine, parentSession, hasSlash := strings.Cut(strings.TrimSpace(parent), "/")
	if !hasSlash {
		return "", "", "", false
	}
	parentMachine = strings.TrimSpace(parentMachine)
	parentSession = strings.TrimSpace(parentSession)
	if todoID == "" || parentMachine == "" || parentSession == "" || strings.Contains(parentSession, "/") {
		return "", "", "", false
	}
	return todoID, parentMachine, parentSession, true
}

// BackfillSpawnParent derives ParentSessionID (and cross-machine ParentMachineID) from
// SpawnFrom ("<todo>@<parent-machine>/<parent-session>") when the row has no parent pointer yet
// and the parsed parent is not self-referential. Existing parent pointers (including blocked-child
// AskingParentSessionID) are never overwritten.
func BackfillSpawnParent(machine string, row *proto.Session, sameMachine func(a, b string) bool, canonical func(string) string) {
	if row == nil || row.SpawnFrom == "" || row.ParentSessionID != "" || row.AskingParentSessionID() != "" {
		return
	}
	_, parentMachine, parentSession, ok := ParseSpawnFrom(row.SpawnFrom)
	if !ok {
		return
	}
	curMachine := cmp.Or(machine, row.MachineID)
	same := func(a, b string) bool { return a != "" && a == b }
	if sameMachine != nil {
		same = sameMachine
	}
	sameHost := same(curMachine, parentMachine)
	if parentSession == row.SessionID && (sameHost || curMachine == "") {
		return
	}
	row.ParentSessionID = parentSession
	if !sameHost && row.ParentMachineID() == "" {
		if canonical != nil {
			if canon := strings.TrimSpace(canonical(parentMachine)); canon != "" {
				parentMachine = canon
			}
		}
		if !same(curMachine, parentMachine) {
			row.SetParentMachineID(parentMachine)
		}
	}
}

// BackfillSpawnParents runs BackfillSpawnParent across every row in list.
func BackfillSpawnParents(machine string, list []proto.Session, sameMachine func(a, b string) bool, canonical func(string) string) {
	for i := range list {
		BackfillSpawnParent(machine, &list[i], sameMachine, canonical)
	}
}

// RestoreAsideParent restores ParentAgentID from OriginRef for side chats made before nodes persisted SideOf.
func RestoreAsideParent(row *proto.Session) {
	if row != nil && row.Assistant && row.Origin == "aside" && row.OriginRef != "" && row.OriginRef != row.SessionID && row.ParentAgentID() == "" {
		row.SetParentAgentID(row.OriginRef)
	}
}

// NormalizeAssistantSubagent marks internal assistant subagents so they stay out of both assistant
// conversation lists and top-level Agents lists, Live Activity, auto-naming, and finished-turn pushes.
// It handles both backfilled OriginSubagent ledger entries (even when IsAssistantSession already cleared
// row.Assistant) and un-restarted older companions that emit agent_introduced=true without is_subagent
// inside an assistant directory.
func NormalizeAssistantSubagent(row *proto.Session, assistantDir, manager string, originSubagent bool) {
	if row == nil {
		return
	}
	if originSubagent {
		row.IsSubagent, row.Origin = true, ""
		row.SetAgentIntroduced(true)
		return
	}
	if !row.Assistant && !row.IsSubagent && row.PaneID == "" &&
		row.AgentIntroduced() && !row.StartedByPersona &&
		(row.Cwd == assistantDir || identity.IsAssistantDirOf(row.Cwd, manager)) {
		row.IsSubagent = true
	}
}
