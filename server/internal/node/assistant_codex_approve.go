package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/shellcmd"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// serve registers a request before the reader advances, then answers it independently of the next frames.
func (c *codexConn) serve(m codexMessage) {
	ctx, cancel := context.WithCancel(context.Background())
	key := string(m.ID)
	c.mu.Lock()
	if c.refuseAsks {
		// The process was atomically detached for a role-change restart: this ask
		// arrived too late to be answered, so refuse it outright rather than
		// registering a phone question that the stopping process would abandon.
		c.mu.Unlock()
		c.replyError(m.ID, -32000, "codex app-server is stopping")
		cancel()
		return
	}
	c.asks[key] = cancel
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.asks, key)
			c.mu.Unlock()
			cancel()
		}()
		result, err := c.decide(ctx, m.Method, m.Params)
		if err != nil {
			c.replyError(m.ID, -32601, err.Error())
			return
		}
		c.reply(m.ID, result)
	}()
}

// detachAssistantForRestart checks the process, its work and any required inventory revision at removal.
func (n *Node) detachAssistantForRestart(p *assistantProc, tasksRevision *uint64, recovering bool) (detached bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	defer func() { n.retireAuthority(detached, p, true) }() // replacement: retire session only, keep the chain for the successor rebind (#33387 P1); runs after p unlock, while n is held (#33387)
	p.mu.Lock()
	defer p.mu.Unlock()
	if n.processes.Session(p.id) != p || p.compacting || p.manual || p.releaseCompaction || slices.ContainsFunc(p.written, p.holdsLocked) ||
		tasksRevision != nil && (p.tasksRevision != *tasksRevision || !p.tasksEmptyLocked()) {
		return false
	}
	c := p.cx
	if c != nil {
		c.mu.Lock()
		defer c.mu.Unlock()
		if len(c.asks) > 0 || p.reading.Load() > 0 || !recovering && (c.turnID != "" || p.busy) {
			return false
		}
		c.refuseAsks = true
	}
	p.invalidateUpdateTasksLocked()
	n.takeAssistantLocked(p.id)
	return true
}

// codexRequest is the union of the request params the node reads.
type codexRequest struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	ItemID     string `json:"itemId"`
	ApprovalID string `json:"approvalId"`
	Kind       string `json:"kind"`
	Reason     string `json:"reason"`
	Command    string `json:"command"`
	Cwd        string `json:"cwd"`
	GrantRoot  string `json:"grantRoot"`
	ServerName string `json:"serverName"`
	Message    string `json:"message"`
	Mode       string `json:"mode"`
	Meta       struct {
		Kind       string         `json:"codex_approval_kind"`
		ToolParams map[string]any `json:"tool_params"`
	} `json:"_meta"`
	Questions []struct {
		ID       string `json:"id"`
		Header   string `json:"header"`
		Question string `json:"question"`
		Options  []struct {
			Label       string `json:"label"`
			Description string `json:"description"`
		} `json:"options"`
	} `json:"questions"`
	Permissions json.RawMessage `json:"permissions"`
}

// decide works out the answer to one app-server request.
func (c *codexConn) decide(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	n, p := c.p.ownerOr(c.n), c.p
	ctx = context.WithValue(ctx, codexApprovalOwner{}, c)
	if !p.writeLaunchPolicy.IsZero() {
		ctx = withWriteBoundaryVouched(ctx) // started with the write boundary: checked as the main conversation's
	}
	var r codexRequest
	_ = json.Unmarshal(raw, &r)
	mode, _ := n.modesOf(p.id)
	cwd := firstNonEmpty(r.Cwd, p.cwd) // where the request runs: what the gate and the memory checks go by
	// The card is the conversation's: placed in its directory, where it started, not a subfolder the request runs in
	// (identity.CardCwd, #2368).
	ix := proto.Interaction{
		ID: codexInteractionID(p.id, method, r.ItemID, r.ApprovalID, r.ServerName), SessionID: p.id, Cwd: identity.CardCwd(p.cwd, cwd),
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(), ToolUseID: r.ItemID,
		SessionTitle: n.assistantTitle(p.id, firstNonEmpty(p.cwd, r.Cwd)),
	}
	switch method {
	case "item/commandExecution/requestApproval":
		command := r.Command
		if c.hasBoundaryApprovals() && !codexModeIsReadOnly(mode) {
			if policy, generation, known := n.currentWritePolicy(ctx); known && c.takeBoundaryApproval(r.ItemID, r.TurnID, cwd, unwrapShell(command), nil, policy, generation) {
				return map[string]any{"decision": "accept"}, nil
			}
		}
		ix.ToolName = "Bash"
		ix.ToolInput, _ = json.Marshal(map[string]any{"command": command})
		decision, reason, err := n.larkCheck(ctx, p.id, cwd, command, ix)
		if err != nil {
			return map[string]any{"decision": "cancel"}, nil
		}
		switch decision {
		case "allow":
			return map[string]any{"decision": "accept"}, nil
		case "deny":
			c.tellModel(reason)
			return map[string]any{"decision": "decline"}, nil
		}
		command = unwrapShell(command) // display and ordinary permission keys only, after the shared gate
		if mode == proto.ModeBypass || readsOnlyMemory(command, cwd, c.memDir) {
			return map[string]any{"decision": "accept"}, nil // Claude reads its auto-memory unasked too
		}
		ix.Kind, ix.Summary = proto.IxPermission, withReason(command, r.Reason)
		ix.AlwaysKeys = []string{"codex-command:" + command} // keep the legacy command scope
		// The hub remembers Always; accepting once keeps the next request revocable.
		return c.askPhone(ctx, ix, "accept", "accept", "decline"), nil

	case "item/fileChange/requestApproval":
		c.mu.Lock()
		paths := append([]string{}, c.files[r.ItemID]...)
		c.mu.Unlock()
		if p.origin == originInbox || n.assistantOrigin(p.id) == originInbox {
			if n.codexPathsTouchSharedMemory(paths, r.GrantRoot, cwd, p.cwd) {
				c.tellModel(inboxMemoryWriteRefusal)
				return map[string]any{"decision": "decline"}, nil
			}
		}
		ix.ToolName = "Edit"
		targets := paths
		if r.GrantRoot != "" {
			targets = append(targets, r.GrantRoot)
		}
		ix.ToolInput, _ = json.Marshal(map[string]any{"paths": targets})
		if r.GrantRoot == "" && !codexModeIsReadOnly(mode) && c.hasBoundaryApprovals() {
			if policy, generation, known := n.currentWritePolicy(ctx); known && c.takeBoundaryApproval(r.ItemID, r.TurnID, cwd, "", targets, policy, generation) {
				return map[string]any{"decision": "accept"}, nil
			}
		}
		boundary := n.fileBoundaryDecision(ctx, p.id, cwd, ix.ToolName, ix.ToolInput, targets)
		if res, handled, _ := n.resolveWriteBoundary(ctx, ix, boundary); handled {
			if res.Allow != nil && *res.Allow && !codexModeIsReadOnly(mode) {
				return map[string]any{"decision": "accept"}, nil
			}
			c.tellModel(res.Message)
			return map[string]any{"decision": "decline"}, nil
		}
		if boundary.Action() == writeboundary.Allow && !codexModeIsReadOnly(mode) && r.GrantRoot == "" {
			return map[string]any{"decision": "accept"}, nil
		}
		// Writing its memory is unasked, like Claude's auto-memory (not in read-only/plan mode, which writes nothing).
		if mode == proto.ModeBypass || mode == "acceptEdits" || (!codexModeIsReadOnly(mode) && r.GrantRoot == "" && allUnder(paths, cwd, c.memDir)) {
			return map[string]any{"decision": "accept"}, nil
		}
		ix.ToolName = "Edit"
		file := firstNonEmpty(append(paths, r.GrantRoot)...)
		ix.ToolInput, _ = json.Marshal(map[string]any{"file_path": file})
		ix.Kind, ix.Summary = proto.IxPermission, withReason(strings.Join(paths, "\n"), r.Reason)
		if ix.Summary == "" {
			ix.Summary = "修改文件"
		}
		for _, p := range paths {
			ix.AlwaysKeys = append(ix.AlwaysKeys, "codex-edit:"+p)
		}
		if r.GrantRoot != "" {
			ix.AlwaysKeys = append(ix.AlwaysKeys, "codex-root:"+r.GrantRoot)
		}
		return c.askPhone(ctx, ix, "accept", "accept", "decline"), nil

	case "mcpServer/elicitation/request":
		if r.Meta.Kind != "mcp_tool_call" {
			return map[string]any{"action": "decline", "content": nil, "_meta": nil}, nil // forms: nobody to fill them in
		}
		accept := map[string]any{"action": "accept", "content": map[string]any{}, "_meta": nil}
		if compat.IsMCPServer(r.ServerName) || mode == proto.ModeBypass {
			return accept, nil
		}
		ix.ToolName = "mcp__" + r.ServerName
		ix.ToolInput, _ = json.Marshal(r.Meta.ToolParams)
		ix.Kind, ix.Summary = proto.IxPermission, r.Message
		res, ok, err := n.ask(ctx, ix)
		if err != nil || !ok || res.Allow == nil || !*res.Allow {
			if ok && res.Message != "" {
				c.tellModel(res.Message)
			}
			return map[string]any{"action": "decline", "content": nil, "_meta": nil}, nil
		}
		return accept, nil

	case "item/permissions/requestApproval":
		deny := map[string]any{"permissions": map[string]any{}, "scope": "turn"}
		if _, main := n.writeBoundaryMain(p.id); (main || !p.writeLaunchPolicy.IsZero()) && n.codexBoundaryApplies(ctx, p.writeLaunchPolicy) {
			return deny, nil
		}
		var granted map[string]any
		_ = json.Unmarshal(r.Permissions, &granted)
		for k, v := range granted {
			if v == nil {
				delete(granted, k)
			}
		}
		if granted == nil {
			granted = map[string]any{}
		}
		if mode != proto.ModeBypass {
			ix.ToolName = "权限"
			ix.ToolInput = r.Permissions
			b, _ := json.Marshal(granted)
			ix.Kind, ix.Summary = proto.IxPermission, withReason("Codex 要更多权限："+string(b), r.Reason)
			ix.AlwaysKeys = []string{"codex-permissions:" + string(b)}
			res, ok, err := n.ask(ctx, ix)
			if err != nil || !ok || res.Allow == nil || !*res.Allow {
				return deny, nil
			}
			// The hub remembers Always; a runtime session grant would bypass a later revocation.
		}
		return map[string]any{"permissions": granted, "scope": "turn"}, nil

	case "item/tool/requestUserInput":
		ix.Kind, ix.ToolName, ix.CanCancel = proto.IxQuestion, "request_user_input", true
		for _, q := range r.Questions {
			qq := proto.Question{Question: q.Question, Header: q.Header}
			for _, o := range q.Options {
				qq.Options = append(qq.Options, proto.QuestionOption{Label: o.Label, Description: o.Description})
			}
			ix.Questions = append(ix.Questions, qq)
		}
		answers := map[string]any{}
		res, ok, err := n.ask(ctx, ix)
		if err == nil && ok && !res.Cancel {
			for _, q := range r.Questions {
				if a, ok := res.Answers[q.Question]; ok {
					answers[q.ID] = map[string]any{"answers": []string{a}}
				}
			}
		}
		return map[string]any{"answers": answers}, nil
	}
	return nil, fmt.Errorf("persona does not handle %s", method)
}

// askPhone asks about a command / file change and maps the answer to Codex's decision names.
func (c *codexConn) askPhone(ctx context.Context, ix proto.Interaction, accept, always, decline string) map[string]any {
	res, ok, err := c.askResumable(ctx, ix)
	if err != nil || !ok || res.Allow == nil {
		return map[string]any{"decision": "cancel"}
	}
	if !*res.Allow {
		if res.Message != "" {
			c.tellModel(res.Message)
		}
		return map[string]any{"decision": decline}
	}
	if res.Always {
		return map[string]any{"decision": always}
	}
	return map[string]any{"decision": accept}
}

// tellModel passes why something was refused (the user's words on the phone, the gate's reason) into the running
// turn: Codex's "decline" carries no message, unlike a Claude hook's deny.
func (c *codexConn) tellModel(reason string) {
	if strings.TrimSpace(reason) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		c.mu.Lock()
		thread, turn := c.threadID, c.turnID
		c.mu.Unlock()
		if turn == "" {
			return
		}
		input := []map[string]any{{"type": "text", "text": prompts.RenderRefused(reason), "text_elements": []any{}}}
		if err := c.call(ctx, "turn/steer", map[string]any{"threadId": thread, "input": input, "expectedTurnId": turn}, nil); err != nil {
			c.p.ownerOr(c.n).logger.Printf("assistant codex %s: pass the refusal on: %v", short(thread), err)
		}
	}()
}

func withReason(s, reason string) string {
	if reason = strings.TrimSpace(reason); reason != "" && s != "" {
		return s + "\n\n" + reason
	}
	return firstNonEmpty(s, reason)
}

// unwrapShell shortens command text for display. Approval classification uses the original command.
func unwrapShell(cmd string) string {
	segs, ok := shellcmd.Split(cmd)
	if !ok || len(segs) != 1 {
		return cmd
	}
	w := segs[0].Words
	if len(w) == 3 && (w[1] == "-c" || w[1] == "-lc") {
		switch filepath.Base(w[0]) {
		case "sh", "bash", "zsh":
			return w[2]
		}
	}
	return cmd
}

// codexInteractionID is stable for one request (a retried request finds its card again).
func codexInteractionID(session, method, item, approval, server string) string {
	sum := sha256.Sum256([]byte(session + "\x00" + method + "\x00" + item + "\x00" + approval + "\x00" + server))
	return "ix_" + hex.EncodeToString(sum[:])[:16]
}

func (n *Node) assistantTitle(id, cwd string) string {
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			if t := n.meta(p, st).title; t != "" {
				return t
			}
		}
	}
	return filepath.Base(cwd)
}
