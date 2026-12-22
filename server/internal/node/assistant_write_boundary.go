package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

const assistantWriteBoundaryReason = "write_boundary"

func (n *Node) writeBoundaryMain(id string) (sessionState, bool) {
	if n.state == nil || id == "" {
		return sessionState{}, false
	}
	st, _ := n.state.get(n.canonicalAssistantSession(id))
	return st, st.IsMain && st.Origin != originInbox && st.Guest == nil && !st.SegmentRetired && !n.isRemoteRuntimeSession(id)
}

func (n *Node) writeBoundaryRoots(cfg proto.AssistantWriteBoundary, cwd string) []string {
	roots := append([]string{n.assistantDirOf(".persona/assistant")}, cfg.WritableRoots...)
	if cwd != "" {
		roots = append(roots, n.memoryDir(cwd), filepath.Join(cwd, "memory"))
	}
	return roots
}

func protectedHook(ctx context.Context) bool { return hooks.ProtectedOrVouched(ctx) }
func withWriteBoundaryVouched(ctx context.Context) context.Context {
	return hooks.WithWriteBoundaryVouched(ctx)
}

// codexBoundaryApplies says a main Codex process runs under the write boundary: the node's policy has it on, or the
// process was started with it (launched) and the node has no policy to say it is off now.
func (n *Node) codexBoundaryApplies(ctx context.Context, launched proto.AssistantWriteBoundary) bool {
	cfg, known := n.assistantLarkKnown(ctx)
	return !cfg.WriteBoundary.IsZero() || (!known && !launched.IsZero())
}

// writeBoundaryTarget: session is a conversation the write boundary applies to, and its own directory (its memory is
// writable under it): the main conversation by this node's session state, or one the hook on ctx vouches for while
// that state does not say so (not loaded, or the main mark lost when this node adopted the conversation). A vouched
// conversation with no directory on record gets none, so only the assistant directory and the configured roots are
// writable for it. vouched says only the hook says so: the boundary may then refuse, never let through (tighten).
func (n *Node) writeBoundaryTarget(ctx context.Context, session string) (cwd string, vouched, ok bool) {
	st, main := n.writeBoundaryMain(session)
	if main {
		return st.Cwd, false, true
	}
	if protectedHook(ctx) {
		return st.Cwd, true, true
	}
	return "", false, false
}

func (n *Node) writeBoundaryOSConfined(ctx context.Context, session string) bool {
	if c, _ := ctx.Value(codexApprovalOwner{}).(*codexConn); c != nil && c.p != nil {
		return c.p.writeLaunchPolicy.OSSandbox
	}
	n.mu.Lock()
	p := n.processes.Session(session)
	n.mu.Unlock()
	if p != nil {
		return p.writeLaunchPolicy.OSSandbox
	}
	if h := n.runtimes.ownerOf(session); h != nil {
		v, _ := h.writeSandboxed.Load(session)
		return v == true
	}
	return false
}

func (n *Node) fileBoundaryDecision(ctx context.Context, session, cwd, tool string, raw json.RawMessage, explicitPaths []string) writeboundary.Decision {
	convCwd, vouched, ok := n.writeBoundaryTarget(ctx, session)
	if !ok {
		return writeboundary.Decision{}
	}
	return n.policySnapshot(ctx).CheckWithOSConfinement(protectedHook(ctx), vouched, n.writeBoundaryOSConfined(ctx, session), n.home, func(b proto.AssistantWriteBoundary) []string {
		return n.writeBoundaryRoots(b, convCwd)
	}, unknownPolicyReason(ctx), func(b writeboundary.Boundary) writeboundary.Decision {
		if explicitPaths != nil {
			return b.CheckPaths(cwd, explicitPaths)
		}
		return b.CheckTool(tool, cwd, raw)
	})
}

func (n *Node) hookWriteBoundary(ctx context.Context, in hookInput, ix proto.Interaction, raw json.RawMessage) (any, bool, error) {
	d := n.fileBoundaryDecision(ctx, string(in.SessionID), in.Cwd, in.ToolName, raw, nil)
	if res, handled, err := n.resolveWriteBoundary(ctx, ix, d); handled || err != nil {
		if res.Allow != nil && *res.Allow && in.PermissionMode != proto.ModePlan {
			return preToolDecision("allow", ""), true, nil
		}
		return preToolDecision("deny", res.Message), true, err
	}
	if d.Action() == writeboundary.Allow && in.PermissionMode != proto.ModePlan {
		return preToolDecision("allow", ""), true, nil
	}
	return nil, false, nil
}

// resolveWriteBoundary returns false for a decision that should flow through
// the existing permissions. A confirmation never creates an Always grant.
func (n *Node) resolveWriteBoundary(ctx context.Context, ix proto.Interaction, decision writeboundary.Decision) (proto.Resolution, bool, error) {
	if decision.Action() != writeboundary.Confirm && decision.Action() != writeboundary.Deny {
		return proto.Resolution{}, false, nil
	}
	action := "deny"
	if decision.Action() == writeboundary.Confirm {
		action = "confirm"
	}
	n.logf("assistant_write_boundary action=%s kind=%q session=%s", action, decision.Kind(), short(ix.SessionID))
	refused := proto.Resolution{Allow: proto.Bool(false), Reason: assistantWriteBoundaryReason, Message: decision.Reason()}
	mode, _ := n.modesOf(ix.SessionID)
	if decision.Action() == writeboundary.Deny || ix.ContinueApprovalID != "" || mode == proto.ModePlan {
		return refused, true, nil
	}
	ix.Kind, ix.Summary = proto.IxPermission, i18n.T(i18n.From(ctx), "node-write-boundary.confirm")
	ix.AlwaysKeys, ix.AlwaysLabel, ix.EditableText, ix.WriteOperation = nil, "", "", true
	resp, ok, err := n.ask(ctx, ix)
	if err != nil || !ok || resp.Allow == nil || !*resp.Allow {
		return refused, true, err
	}
	return proto.Resolution{Allow: proto.Bool(true)}, true, nil
}

type runtimeMainConversationKey struct{}

type runtimeWriteProfile = writeboundary.RuntimeProfile

func (h *runtimeConn) supportsWriteProfiles() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.AssistantWriteProfiles && !h.hello.Caps.RemoteAgent && h.daemon == ""
}

func (n *Node) runtimeWriteBoundary(ctx context.Context, h *runtimeConn, cwd string, main bool) (runtimeWriteProfile, error) {
	if !main {
		return runtimeWriteProfile{}, nil
	}
	cfg, generation, verified := n.policySnapshot(ctx).Boundary()
	active := !cfg.IsZero()
	profile := writeboundary.NewRuntimeProfile(active, verified, generation, nil)
	if !active {
		return profile, nil
	}
	if h == nil {
		return profile, errors.New("main conversation write policy requires a connected runtime")
	}
	h.mu.Lock()
	supported := h.hello.Caps.AssistantWriteBoundary
	h.mu.Unlock()
	if h.agent() != agyAgent || !h.assistantEnvironment() || !supported {
		return profile, errors.New("main conversation write boundary requires a compatible local Antigravity runtime")
	}
	sandbox, err := n.agyWriteSandbox(cfg, cwd)
	if err != nil {
		return profile, err
	}
	return writeboundary.NewRuntimeProfile(true, verified, generation, sandbox), nil
}

func (n *Node) applyRuntimeWriteProfile(ctx context.Context, h *runtimeConn, id, cwd string, st sessionState, params map[string]any) error {
	p, err := n.runtimeWriteBoundary(ctx, h, n.runtimeAssistantCwd(id, cwd, st), true)
	if err != nil {
		return err
	}
	writeboundary.ApplyRuntimeProfile(params, p, h.supportsWriteProfiles())
	if !p.Sandboxed() {
		h.writeSandboxed.Delete(id)
	}
	return nil
}

func (n *Node) agyWriteSandbox(cfg proto.AssistantWriteBoundary, cwd string) ([]string, error) {
	if !cfg.OSSandbox || cfg.IsZero() {
		return nil, nil
	}
	return n.writeSandboxPrefix(cfg, cwd, writeboundary.AgyEngineRoots(n.knownAgyDirs()))
}

func (n *Node) runtimeWriteProfilesConnected() bool {
	if n.runtimes == nil {
		return false
	}
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	for _, h := range n.runtimes.conns {
		if h.supportsWriteProfiles() && h.agent() == agyAgent && h.assistantEnvironment() {
			return true
		}
	}
	return false
}

func (n *Node) refreshRuntimeWriteProfiles(cfg proto.AssistantWriteBoundary, generation int64) {
	if n.state == nil || !n.runtimeWriteProfilesConnected() {
		return
	}
	n.state.mu.Lock()
	main := make(map[string]sessionState)
	for id, st := range n.state.Sessions {
		if st.IsMain && st.RuntimeAssistant && st.Origin != originInbox && st.Guest == nil && !st.SegmentRetired {
			main[id] = st
		}
	}
	n.state.mu.Unlock()
	for id, st := range main {
		h := n.runtimes.ownerOf(id)
		if h == nil || !h.supportsWriteProfiles() || h.agent() != agyAgent || !h.assistantEnvironment() {
			continue
		}
		sandbox, sandboxErr := n.agyWriteSandbox(cfg, n.runtimeAssistantCwd(id, "", st))
		policy := writeboundary.NewRuntimeProfile(!cfg.IsZero(), true, generation, sandbox)
		params := map[string]any{"session_id": id, "assistant": true}
		writeboundary.ApplyRuntimeProfile(params, policy, h.supportsWriteProfiles())
		if sandboxErr != nil {
			params["assistant_write_blocked"] = true
			n.logf("main conversation %s: could not refresh Antigravity write sandbox: %v", short(id), sandboxErr)
		}
		if sandboxErr != nil || !policy.Sandboxed() {
			h.writeSandboxed.Delete(id)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err := h.peer.Call(ctx, "session.modes", params, nil)
		cancel()
		if err != nil {
			n.logf("main conversation %s: Antigravity write policy refresh: %v", short(id), err)
		}
	}
}

func (n *Node) writeSandboxPrefix(cfg proto.AssistantWriteBoundary, cwd string, engineRoots []string) ([]string, error) {
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if n.assistantLarkInvalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.BuildSandboxPrefix(n.bin, n.home, filepath.Join(cwd, ".persona-runtime-tmp"), n.writeBoundaryRoots(cfg, cwd), engineRoots)
}

func (n *Node) agyReadonlySandbox(ch *agyChannelSpec) ([]string, error) {
	if n == nil {
		return nil, errors.New("read-only sandbox requires node context")
	}
	var env map[string]string
	if ch != nil {
		env = ch.Env
	}
	return writeboundary.AgyReadonlySandboxPrefix(n.bin, n.dir, n.home, n.knownAgyDirs(), writeboundary.AgyChannelExtraDirs(env))
}

func (n *Node) assistantWriteLaunchPolicy(ctx context.Context, execution modelExecution) proto.AssistantWriteBoundary {
	policy, _ := n.assistantWriteLaunchPolicyKnown(ctx, execution)
	return policy
}

// assistantWriteLaunchPolicyKnown is assistantWriteLaunchPolicy, and whether it comes from a fetched, current policy
// (assistantLarkKnown): an empty one that does not is "no policy to go by", not "the boundary is off".
func (n *Node) assistantWriteLaunchPolicyKnown(ctx context.Context, execution modelExecution) (proto.AssistantWriteBoundary, bool) {
	policy, known, _ := n.assistantWriteLaunchPolicyCurrent(ctx, execution)
	return policy, known
}

// assistantWriteLaunchPolicyCurrent is assistantWriteLaunchPolicyKnown, and whether the node's policy is current
// (assistantLarkKnown), from the same read: a non-empty one that is not (invalidated, handed over from an earlier
// connection, or taken from the record, write_boundary_seed.go) counts as the policy, but no process is started or
// kept with less OS confinement than it had because of it (sandboxKeptWhileUnverified).
func (n *Node) assistantWriteLaunchPolicyCurrent(ctx context.Context, execution modelExecution) (policy proto.AssistantWriteBoundary, known, current bool) {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}, true, true
	}
	return n.policySnapshot(ctx).LaunchPolicy()
}

func keepLaunch(store interface {
	Keep(string, proto.AssistantWriteBoundary)
}, p *assistantProc) {
	if p != nil && (p.agent == "claude" || p.agent == "codex") {
		store.Keep(p.id, p.writeLaunchPolicy)
	}
}

func (n *Node) launchWritePolicy(ctx context.Context, id string, execution modelExecution) proto.AssistantWriteBoundary {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}
	}
	n.policySnapshot(ctx)
	return n.policy.Launch(id)
}

func (n *Node) hasWriteLaunchKept(id string) bool { return n.policy.HasLaunch(id) }
func (n *Node) currentWritePolicy(ctx context.Context) (proto.AssistantWriteBoundary, int64, bool) {
	return n.policySnapshot(ctx).Boundary()
}

func (n *Node) forgetWriteLaunchKept(id string) {
	n.policy.Forget(id)
	n.noteWriteBoundaryStart(id, proto.AssistantWriteBoundary{})
}

// unknownPolicyReason is why a protected conversation's write is refused while the node has no policy to go by.
func unknownPolicyReason(ctx context.Context) string {
	return i18n.T(i18n.From(ctx), "node-write-boundary.policy_unknown")
}

const claudeWriteMatcher = "^(Edit|Write|MultiEdit|NotebookEdit|edit_file|write_file|PowerShell)$"

func (n *Node) claudeWriteBoundarySettings(cwd, base string) (string, error) {
	settings := map[string]any{}
	if base != "" {
		var err error
		settings, err = readLauncherSettings(base, cwd, n.home)
		if err != nil {
			return "", fmt.Errorf("read main conversation settings for the write boundary: %w", err)
		}
	}
	if settings["disableAllHooks"] == true || settings["allowManagedHooksOnly"] == true {
		return "", errors.New("main conversation settings prevent the write boundary hook from running")
	}
	command := rootAssign(n.dir, shellQuote) + shellQuote(n.bin) + " hook"
	entry := map[string]any{"matcher": claudeWriteMatcher, "hooks": []any{claudeNodeHook(runtime.GOOS, n.bin, n.dir, command, 86400)}}
	settings = mergeClaudeSettings(settings, map[string]any{"hooks": map[string]any{"PreToolUse": []any{entry}}})
	out, err := marshalJSON(settings)
	if err != nil {
		return "", err
	}
	return writeModelSettings(n.dir, "assistant-write-boundary", out)
}

func (n *Node) confineClaudeStart(cfg proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !cfg.OSSandbox {
		return cmd, nil
	}
	config := firstNonEmpty(envValue(cmd.Env, "CLAUDE_CONFIG_DIR"), n.defaultClaudeDir())
	prefix, err := n.writeSandboxPrefix(cfg, cwd, writeboundary.ClaudeSandboxRoots(config, memoryKey(cwd)))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}

func (n *Node) confineCodexStart(config proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !config.OSSandbox {
		return cmd, nil
	}
	home := firstNonEmpty(envValue(cmd.Env, "CODEX_HOME"), n.codexHome())
	if home != "" {
		cmd.Env = append(withoutEnv(cmd.Env, []string{"CODEX_SQLITE_HOME"}), "CODEX_SQLITE_HOME="+filepath.Join(home, "sqlite"))
	}
	prefix, err := n.writeSandboxPrefix(config, cwd, writeboundary.CodexSandboxRoots(home))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}

func codexBoundaryPolicy(roots []string) map[string]any {
	return writeboundary.CodexBoundaryPolicy(roots)
}

func (n *Node) codexBoundaryRoots(ctx context.Context, isMain bool, cwd string, launched proto.AssistantWriteBoundary) ([]string, error) {
	if !isMain {
		return nil, nil
	}
	snapshot := n.policySnapshot(ctx)
	cfg, _, known := snapshot.Boundary()
	fromLaunch := false
	if !known && launched.OSSandbox && !cfg.OSSandbox {
		cfg, fromLaunch = launched, true
	}
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if !fromLaunch && snapshot.Invalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.ValidateCodexBoundaryRoots(n.home, cwd, n.writeBoundaryRoots(cfg, cwd), func(name string) error {
		return refusal("codex_writable_symlink", i18n.T(i18n.From(ctx), "rpc-errors.codex_writable_symlink", i18n.Args{"name": name}), nil)
	})
}
