package hooks

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/hooks/readonlyguard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

type readonlyResponse struct {
	Decision   readonlyHookDecision `json:"hookSpecificOutput"`
	Continue   *bool                `json:"continue,omitempty"`
	StopReason string               `json:"stopReason,omitempty"`
}

type readonlyHookDecision struct {
	Event    string `json:"hookEventName"`
	Decision string `json:"permissionDecision"`
	Reason   string `json:"permissionDecisionReason"`
}

// ReadonlyDecision denies a tool before execution and queues at most one
// supervisor notice for each stop key in the session.
func (h *Turns) ReadonlyDecision(ctx context.Context, in hookwire.Input, verdict readonlycmd.Verdict, report func(context.Context, string, json.RawMessage)) (*readonlyResponse, bool) {
	if verdict.Allowed {
		return nil, false
	}
	lang := i18n.From(ctx)
	key := "node-dispatch-readonly." + verdict.Code
	if verdict.Code == "write_denied" && in.ToolName == "PowerShell" {
		key = "node-dispatch-readonly.powershell_denied"
	}
	if verdict.Code == "deny_shell_syntax" && verdict.Subject == "ol" {
		key = "node-dispatch-readonly.deny_scripted_ol_read"
	}
	reason := i18n.T(lang, key, i18n.Args{"subject": verdict.Subject})
	reply := &readonlyResponse{Decision: readonlyHookDecision{Event: "PreToolUse", Decision: "deny", Reason: reason}}
	sid, agent, use := string(in.SessionID), string(in.AgentID), string(in.ToolUseID)
	messages := readonlyguard.ReadToolMessages(in.TranscriptPath, sid, agent, use)
	if stop, alert := h.readonlyDenied(sid, agent, use, messages, readonlyguard.RefusalKey(in.ToolName, verdict, json.RawMessage(in.ToolInput)), time.Now()); stop || alert {
		if stop {
			reply.Continue = new(false)
			reply.StopReason = i18n.T(lang, "node-dispatch-readonly.retry_stopped")
		}
		if alert {
			go func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				args, _ := json.Marshal(assistantwire.NewReadonlyStopDetails(in.ToolName, verdict.Code))
				report(ctx, sid, args)
			}()
		}
	}
	return reply, true
}
