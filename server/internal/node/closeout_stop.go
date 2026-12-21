package node

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/closeout"
)

// closeoutStop holds an agent's stop once when its turn did work and either its last reply has no closeout
// (docs/assistant/agent-work.md "Closeout") or produced/updated files carry pending-approval markers missing from the
// closeout (#32651). Never twice in a row (stop_hook_active), never for an assistant conversation or a subagent, and
// never when the reply or the turn cannot be read.
func (n *Node) closeoutStop(parent context.Context, req sockRequest, in hookInput) any {
	if req.ReportOnly || in.HookEventName != "Stop" || in.AgentID != "" || in.StopHookActive || n.peer == nil {
		return nil
	}
	reply := in.LastAssistantMessage
	if trimmed := strings.TrimSpace(reply); trimmed == "" || strings.HasPrefix(trimmed, "API Error") || n.isAssistantSession(string(in.SessionID)) {
		return nil
	}
	worked, hasCloseout, pendingFiles := closeout.PendingApprovalPaths(reply, in.TranscriptPath, in.Cwd)
	if !worked || hasCloseout && len(pendingFiles) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	result, err := buswire.Call(ctx, n.peer, assistantwire.CloseoutCheckMethod, assistantwire.CloseoutCheckRequest{
		SessionID:            string(in.SessionID),
		PendingApprovalFiles: pendingFiles,
	})
	if err != nil || result.Reason == "" {
		return nil
	}
	return map[string]any{"decision": "block", "reason": result.Reason}
}

func turnWorked(path string) bool { return closeout.TurnWorked(path) }
