package nodeclient

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"time"
)

const (
	CodexBoundaryKind           = "codex.write-boundary"
	CodexBoundaryCommand        = "codex-write-boundary-hook"
	CodexBoundaryTimeoutSeconds = 180
	CodexBoundaryBudget         = (CodexBoundaryTimeoutSeconds - 5) * time.Second
	CodexBoundaryUnavailable    = "Persona could not verify this tool call. Delegate the work through Persona."
)

type CodexBoundaryReply struct {
	decision codexBoundaryReplyJSON
}

type codexBoundaryReplyJSON struct {
	Known  bool   `json:"known"`
	Allow  bool   `json:"allow"`
	Reason string `json:"reason,omitempty"`
}

func NewCodexBoundaryReply(allow bool, reason string) CodexBoundaryReply {
	return CodexBoundaryReply{decision: codexBoundaryReplyJSON{Known: true, Allow: allow, Reason: reason}}
}

func (r CodexBoundaryReply) Allowed() bool  { return r.decision.Known && r.decision.Allow }
func (r CodexBoundaryReply) Known() bool    { return r.decision.Known }
func (r CodexBoundaryReply) Reason() string { return r.decision.Reason }

func (r CodexBoundaryReply) MarshalJSON() ([]byte, error) { return json.Marshal(r.decision) }
func (r *CodexBoundaryReply) UnmarshalJSON(body []byte) error {
	return json.Unmarshal(body, &r.decision)
}

type codexBoundaryReport struct {
	Session string          `json:"session_id"`
	Cwd     string          `json:"cwd"`
	Event   string          `json:"hook_event_name"`
	Tool    string          `json:"tool_name"`
	ToolUse string          `json:"tool_use_id"`
	Turn    string          `json:"turn_id"`
	Input   json.RawMessage `json:"tool_input"`
}

// RunCodexBoundary emits a valid blocking PreToolUse reply even if Persona is unavailable. A plain runtime error or
// a timed-out hook would be advisory in Codex. Keep our own deadline shorter than the advertised hook timeout.
func RunCodexBoundary(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) {
	var reply CodexBoundaryReply
	defer func() {
		if reply.Allowed() {
			_, _ = io.WriteString(stdout, "{}\n")
			return
		}
		reason := reply.Reason()
		if reason == "" {
			reason = CodexBoundaryUnavailable
		}
		_ = json.NewEncoder(stdout).Encode(map[string]any{"hookSpecificOutput": map[string]string{
			"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason,
		}})
	}()
	if len(args) != 3 || args[0] != HomeFlag || args[1] == "" || args[2] == "" || os.Setenv("PERSONA_HOME", args[1]) != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, CodexBoundaryBudget)
	defer cancel()
	read := make(chan codexBoundaryReport, 1)
	go func() {
		defer close(read)
		var message codexBoundaryReport
		if json.NewDecoder(io.LimitReader(stdin, 4<<20)).Decode(&message) == nil {
			read <- message
		}
	}()
	var input codexBoundaryReport
	select {
	case input = <-read:
	case <-ctx.Done():
		return
	}
	if input.Event != "PreToolUse" || input.Session == "" || input.ToolUse == "" {
		return
	}
	if personadRPCToolInputBlocked(input.Tool, input.Input) {
		reply = NewCodexBoundaryReply(false, personadRPCDenyReason(ctx))
		return
	}
	body, err := json.Marshal(struct {
		Session, Cwd, Tool, ToolUse, Turn string
		Input                             json.RawMessage
	}{input.Session, input.Cwd, input.Tool, input.ToolUse, input.Turn, input.Input})
	if err != nil {
		return
	}
	bytes, err := DialInterruptible(ctx, Request{Kind: CodexBoundaryKind, SessionID: args[2], Input: body})
	var response CodexBoundaryReply
	if err == nil && json.Unmarshal(bytes, &response) == nil {
		reply = response
	}
}
