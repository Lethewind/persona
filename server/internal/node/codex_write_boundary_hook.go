package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (n *Node) codexBoundaryCommand(key string) string {
	return codexhooks.CommandLineFor(n.dir, n.bin, nodeclient.CodexBoundaryCommand) + " " + key
}

// Codex 0.177.4 only lists this as sessionFlags before thread creation with -c.
// Thread config arrives too late to attest its hash; config.toml reports source user.
type codexBoundaryInput struct {
	Session, Cwd, Tool, ToolUse, Turn string
	Input                             json.RawMessage
}

func (n *Node) handleCodexBoundaryHook(ctx context.Context, req sockRequest) nodeclient.CodexBoundaryReply {
	reject := func(reason string) nodeclient.CodexBoundaryReply {
		return nodeclient.NewCodexBoundaryReply(false, reason)
	}
	n.mu.Lock()
	p := n.processes.Provisional(req.SessionID)
	n.mu.Unlock()
	c := p.NativeCodex()
	if c == nil {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	id, launchDir, model, origin := p.StartedAs()
	thread, activeTurn, open := c.Usable()
	var in codexBoundaryInput
	if !open || json.Unmarshal(req.Input, &in) != nil || thread == "" || in.Session != thread ||
		!filepath.IsAbs(in.Cwd) || in.ToolUse == "" || in.Turn == "" || (activeTurn != "" && in.Turn != activeTurn) ||
		!model.IsMain || origin == originInbox {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	// The process's own boundary (immutable) says it was started with it: a hook is registered only then. Allowed outright
	// only when the node's policy is known to have the boundary off; while it has none to go by, and while its state
	// does not mark the conversation main, the process's word keeps it checked as the main conversation's.
	launched := p.StartedWith().WritePolicy
	snap := n.policySnapshot(ctx)
	cfg := snap.Config()
	_, generation, known := snap.Boundary()
	if cfg.WriteBoundary.IsZero() && (known || launched.IsZero()) {
		return nodeclient.NewCodexBoundaryReply(true, "")
	}
	if _, main := n.writeBoundaryMain(id); !main && launched.IsZero() {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	ctx = context.WithValue(ctx, codexApprovalOwner{}, c)
	if !launched.IsZero() {
		ctx = hooks.WithWriteBoundaryVouched(ctx)
	}
	now := time.Now()
	ix := proto.Interaction{ID: codexInteractionID(id, "pre-tool", in.ToolUse, "", ""), SessionID: id,
		Cwd: identity.CardCwd(launchDir, in.Cwd), ExecutionCwd: in.Cwd, ToolUseID: in.ToolUse,
		ToolName: in.Tool, ToolInput: in.Input, CreatedAt: now, ExpiresAt: now.Add(nodeclient.CodexBoundaryBudget),
		SessionTitle: n.assistantTitle(id, launchDir)}
	var input struct{ Command string }
	if json.Unmarshal(in.Input, &input) != nil {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	// remember keeps what this call allowed for the approval Codex may ask for next, under the policy it was decided
	// under: only when the node's policy is still the one read above, at the same generation (the check may have
	// refreshed it, even back to the same value); otherwise that approval is checked afresh.
	remember := func(command string, paths []string) {
		if now, nowGeneration, current := n.policySnapshot(ctx).Boundary(); current && nowGeneration == generation && now.Equal(cfg.WriteBoundary) {
			c.RememberBoundaryApproval(in.ToolUse, in.Turn, in.Cwd, command, paths, cfg.WriteBoundary, generation)
		}
	}
	switch in.Tool {
	case "Bash":
		decision, reason, err := n.larkCheck(ctx, id, in.Cwd, input.Command, ix)
		if err != nil {
			return reject(nodeclient.CodexBoundaryUnavailable)
		}
		if decision == "deny" {
			return reject(reason)
		}
		if decision == "allow" {
			remember(unwrapShell(input.Command), nil)
		}
	case "apply_patch":
		paths := codexhooks.PatchPaths(input.Command)
		d := n.fileBoundaryDecision(ctx, id, in.Cwd, in.Tool, in.Input, paths)
		if res, handled, err := n.resolveWriteBoundary(ctx, ix, d); handled || err != nil {
			if err != nil || res.Allow == nil || !*res.Allow {
				return reject(res.Message)
			}
			remember("", paths)
		}
	default:
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	return nodeclient.NewCodexBoundaryReply(true, "")
}
