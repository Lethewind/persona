package node

import (
	"encoding/json"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// ownWorkspaceCall: a PermissionRequest of assistant conversation in.SessionID for a file in the directory it started
// in (assistantOriginCwd: never where the model's last `cd` left the hook), which it may make without a card. Not in
// plan mode (it writes nothing), nor for a guest's conversation or the Inbox's (what strangers sent keeps its
// confirmations).
func (n *Node) ownWorkspaceCall(in hookInput) bool {
	if in.PermissionMode == "plan" {
		return false
	}
	path := nodeassistant.WorkspaceToolPath(in.ToolName, json.RawMessage(in.ToolInput))
	isGuest, _, _, _, _ := n.guests(nil).Resolve(string(in.SessionID), in.Cwd)
	if path == "" || isGuest {
		return false
	}
	origin, cwd := n.assistantOriginCwd(string(in.SessionID))
	if cwd == "" { // no process here (an external start, a round's fork): where its record says it started
		cwd = n.assistantHome(string(in.SessionID), "")
	}
	return origin != originInbox && nodeassistant.InWorkspace(path, cwd)
}

// readOutsideCall: a PermissionRequest of assistant conversation in.SessionID to read outside its own directory that
// it may make without a card (nodeassistant.ReadOutsideAllowed). Not for a guest's conversation or the Inbox's (what
// strangers sent keeps its confirmations).
func (n *Node) readOutsideCall(in hookInput) bool {
	path := nodeassistant.WorkspaceToolPath(in.ToolName, json.RawMessage(in.ToolInput))
	isGuest, _, _, _, _ := n.guests(nil).Resolve(string(in.SessionID), in.Cwd)
	if path == "" || isGuest {
		return false
	}
	origin, cwd := n.assistantOriginCwd(string(in.SessionID))
	if cwd == "" {
		cwd = n.assistantHome(string(in.SessionID), "")
	}
	if origin == originInbox {
		return false
	}
	return nodeassistant.ReadOutsideAllowed(in.ToolName, path, cwd, n.home, n.workRoots.StateAndWorkDirs(n.home, n.dir))
}
