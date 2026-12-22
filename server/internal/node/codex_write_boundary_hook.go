package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

const codexBoundaryMatcher = codexhooks.BoundaryMatcher

func (n *Node) codexBoundaryCommand(key string) string {
	return codexHookCommandLineFor(n.dir, n.bin, nodeclient.CodexBoundaryCommand) + " " + key
}

// Codex 0.177.4 only lists this as sessionFlags before thread creation with -c.
// Thread config arrives too late to attest its hash; config.toml reports source user.
func (n *Node) codexBoundaryArgs(key string) []string {
	quoted, _ := json.Marshal(n.codexBoundaryCommand(key))
	return []string{"-c", "hooks.PreToolUse=[{matcher=" +
		`"` + codexBoundaryMatcher + `",hooks=[{type="command",command=` + string(quoted) +
		`,onFailure="block",timeout=` + strconv.Itoa(nodeclient.CodexBoundaryTimeoutSeconds) + "}]}]"}
}

type codexBoundaryHook struct {
	Key, EventName, Matcher, HandlerType, Command, CurrentHash, TrustStatus, Source string
	Async, Enabled                                                                  bool
	TimeoutSec                                                                      int
}

// Native synchronous hooks can rewrite another hook's checked input. Scope the attestation to the built-in tool
// aliases and leave unrelated or asynchronous observation hooks alone.
func (h codexBoundaryHook) canRewriteBoundaryTool() bool {
	return codexhooks.CanRewriteBoundaryTool(h.Enabled, h.Async, h.EventName, h.TrustStatus, h.Matcher)
}

func (c *codexConn) boundaryHook(ctx context.Context, params map[string]any) (codexBoundaryHook, error) {
	var listed struct {
		Data []struct{ Hooks []codexBoundaryHook }
	}
	if err := c.call(ctx, "hooks/list", params, &listed); err != nil {
		return codexBoundaryHook{}, errors.New("Codex could not verify the main conversation write hook")
	}
	want := c.p.ownerOr(c.n).codexBoundaryCommand(c.key)
	var match codexBoundaryHook
	for _, entry := range listed.Data {
		for _, hook := range entry.Hooks {
			if hook.Command != want {
				if params["threadId"] != nil && hook.canRewriteBoundaryTool() {
					return codexBoundaryHook{}, errors.New("another active Codex hook can rewrite commands or patches in the main conversation")
				}
				continue
			}
			if match.Key != "" || hook.Key == "" || hook.Source != "sessionFlags" || hook.EventName != "preToolUse" ||
				hook.Matcher != codexBoundaryMatcher || hook.HandlerType != "command" || hook.Async || !hook.Enabled ||
				hook.TimeoutSec != nodeclient.CodexBoundaryTimeoutSeconds || !strings.HasPrefix(hook.CurrentHash, "sha256:") {
				return codexBoundaryHook{}, errors.New("Codex returned unexpected metadata for the main conversation write hook")
			}
			match = hook
		}
	}
	if match.Key == "" {
		return codexBoundaryHook{}, errors.New("Codex did not load the main conversation write hook; restart the local conversation after enabling it")
	}
	return match, nil
}

// A session-only config entry trusts the exact declaration returned by the native engine. It does not write to the
// user's config or trust other hooks.
func (c *codexConn) trustBoundaryHook(ctx context.Context, cwd string, config map[string]any) error {
	hook, err := c.boundaryHook(ctx, map[string]any{"cwds": []string{cwd}})
	if err != nil {
		return err
	}
	config["hooks.state"] = map[string]any{hook.Key: map[string]string{
		"trusted_hash": hook.CurrentHash,
	}}
	c.mu.Lock()
	c.boundaryHookHash = hook.CurrentHash
	c.mu.Unlock()
	return nil
}

func (c *codexConn) attestBoundaryHook(ctx context.Context, thread string) error {
	hook, err := c.boundaryHook(ctx, map[string]any{"threadId": thread})
	if err != nil {
		return err
	}
	c.mu.Lock()
	hash := c.boundaryHookHash
	c.mu.Unlock()
	if hash == "" {
		// An existing app-server runner can survive a node restart. Compare the same
		// native process-level declaration before relying on a resumed thread.
		startup, err := c.boundaryHook(ctx, map[string]any{"cwds": []string{c.p.cwd}})
		if err != nil {
			return err
		}
		hash = startup.CurrentHash
	}
	if hook.CurrentHash != hash || (hook.TrustStatus != "trusted" && hook.TrustStatus != "managed") {
		return errors.New("Codex did not attest the main conversation write hook as trusted")
	}
	return nil
}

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
	if p == nil || p.agent != "codex" || p.cx == nil {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	c := p.cx
	p.mu.Lock()
	id, launchDir, model, origin := p.id, p.cwd, p.model, p.origin
	p.mu.Unlock()
	c.mu.Lock()
	thread, activeTurn, closed := c.threadID, c.turnID, c.closed || c.refuseAsks
	c.mu.Unlock()
	var in codexBoundaryInput
	if closed || json.Unmarshal(req.Input, &in) != nil || thread == "" || in.Session != thread ||
		!filepath.IsAbs(in.Cwd) || in.ToolUse == "" || in.Turn == "" || (activeTurn != "" && in.Turn != activeTurn) ||
		!model.IsMain || origin == originInbox {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	// The process's own boundary (immutable) says it was started with it: a hook is registered only then. Allowed outright
	// only when the node's policy is known to have the boundary off; while it has none to go by, and while its state
	// does not mark the conversation main, the process's word keeps it checked as the main conversation's.
	launched := p.writeLaunchPolicy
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
		ctx = withWriteBoundaryVouched(ctx)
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
		if now, nowGeneration, current := n.currentWritePolicy(ctx); current && nowGeneration == generation && now.Equal(cfg.WriteBoundary) {
			c.rememberBoundaryApproval(in.ToolUse, in.Turn, in.Cwd, command, paths, cfg.WriteBoundary, generation)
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
		paths := codexBoundaryPatchPaths(input.Command)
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

// Only Codex patch headers can name a write target. Diff body lines carry a context/add/delete prefix, and a move has
// a second path. An unrecognized envelope has no verified targets and is checked as such.
func codexBoundaryPatchPaths(patch string) []string {
	return codexhooks.PatchPaths(patch)
}

type codexBoundaryApproval struct {
	turn, cwd, command string
	paths              []string

	// policy and generation are the boundary the hook decided under (currentWritePolicy): the approval stands only
	// while the node's policy is still it, at that generation.
	policy     proto.AssistantWriteBoundary
	generation int64
}

func (c *codexConn) rememberBoundaryApproval(use, turn, cwd, command string, paths []string, policy proto.AssistantWriteBoundary, generation int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.boundaryApprovals) >= 64 || c.boundaryApprovals == nil {
		c.boundaryApprovals = make(map[string]codexBoundaryApproval)
	}
	targets := slices.Clone(paths)
	slices.Sort(targets)
	c.boundaryApprovals[use] = codexBoundaryApproval{turn, cwd, command, targets, policy, generation}
}

func (c *codexConn) hasBoundaryApprovals() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.boundaryApprovals) > 0
}

// takeBoundaryApproval takes what the hook approved for use, if it matches and policy and generation, the node's
// current boundary policy (currentWritePolicy), are still the ones it was approved under.
func (c *codexConn) takeBoundaryApproval(use, turn, cwd, command string, paths []string, policy proto.AssistantWriteBoundary, generation int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	got, ok := c.boundaryApprovals[use]
	delete(c.boundaryApprovals, use)
	targets := slices.Clone(paths)
	slices.Sort(targets)
	return ok && got.turn == turn && got.cwd == cwd && got.command == command && slices.Equal(got.paths, targets) &&
		got.policy.Equal(policy) && got.generation == generation
}
