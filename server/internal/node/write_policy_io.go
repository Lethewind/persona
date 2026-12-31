package node

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// writes binds the current connection's policy pull to the existing owners.
func (n *Node) writes() nodeassistant.Writes {
	if n == nil {
		return nodeassistant.Writes{}
	}
	return nodeassistant.NewWrites(n.bin, n.dir, n.home, n.memoryOwner().Dir, &n.policy, n.policySnapshot)
}

func (n *Node) writeBoundaryMain(id string) (record.View, bool) {
	if n.state == nil || id == "" {
		return record.View{}, false
	}
	st, _ := n.state.Get(n.canonicalAssistantSession(id))
	return st, nodeassistant.MainWriteSession(st, id, n.isRemoteRuntimeSession)
}

// writeBoundaryConfinementKey is what the process or runtime that runs session is confined to.
func (n *Node) writeBoundaryConfinementKey(ctx context.Context, session, convCwd string) string {
	var p *nodeassistant.Process
	if c, _ := ctx.Value(codexApprovalOwner{}).(*nodeassistant.CodexConn); c != nil {
		p = c.Process()
	}
	if p == nil {
		p = n.localSessionProc(session)
	}
	if p != nil {
		return n.writes().ProcessKey(p, convCwd)
	}
	if h := n.runtimes.ownerOf(session); h != nil {
		return h.writes.Key(session)
	}
	return ""
}

// fileBoundaryDecision holds the main conversation to the boundary, and one that only a protected hook vouches for.
func (n *Node) fileBoundaryDecision(ctx context.Context, session, cwd, tool string, raw json.RawMessage, explicitPaths []string) writeboundary.Decision {
	st, main := n.writeBoundaryMain(session)
	return n.writes().Check(ctx, main, st.Cwd(), cwd, tool, raw, explicitPaths, func() string {
		return n.writeBoundaryConfinementKey(ctx, session, st.Cwd())
	})
}

// hookWriteBoundary is zero when the write boundary has no say. A card that could not be asked is a refusal with the error.
func (n *Node) hookWriteBoundary(ctx context.Context, in hookInput, ix proto.Interaction, raw json.RawMessage) (hooks.Decision, error) {
	d := n.fileBoundaryDecision(ctx, string(in.SessionID), in.Cwd, in.ToolName, raw, nil)
	res, handled, err := n.resolveWriteBoundary(ctx, ix, d)
	return nodeassistant.HookWriteDecision(in.PermissionMode, d, res, handled, err)
}

func (n *Node) resolveWriteBoundary(ctx context.Context, ix proto.Interaction, d writeboundary.Decision) (proto.Resolution, bool, error) {
	action := nodeassistant.WriteAction(d)
	if action == "" {
		return proto.Resolution{}, false, nil
	}
	n.logf("assistant_write_boundary action=%s kind=%q session=%s", action, d.Kind(), short(ix.SessionID))
	mode, _ := n.modesOf(ix.SessionID)
	return nodeassistant.ResolveWrite(ctx, ix, d, mode, n.ask)
}

func (h *runtimeConn) writeSupport() nodeassistant.WriteSupport {
	if h == nil {
		return nodeassistant.WriteSupport{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.hello.Caps
	return nodeassistant.ObserveWrites(cmp.Or(h.hello.Agent, h.hello.Runtime), h.daemon, c.RemoteAgent, c.Assistant && c.AssistantEnvironment, c.AssistantWriteBoundary, c.AssistantWriteProfiles, h.ready)
}

func (n *Node) applyRuntimeWriteProfile(ctx context.Context, h *runtimeConn, id, cwd string, st record.View, params map[string]any) error {
	p, err := n.writes().Runtime(ctx, h.writeSupport(), n.runtimeAssistantCwd(id, cwd, st), true, n.knownAgyDirs)
	if err != nil {
		return err
	}
	h.writes.Apply(params, id, p, h.writeSupport())
	return nil
}

func (n *Node) syncRuntimeWriteSandboxed(h *runtimeConn, pids map[string]int, reported map[string]bool, profiles map[string]string) {
	if h == nil {
		return
	}
	var snapshot execpolicy.Snapshot
	if n != nil {
		snapshot = n.policy.Snapshot()
	}
	h.writes.Sync(h.writeSupport(), snapshot, pids, reported, profiles, runtimeSessionID)
}

func (n *Node) runtimeWriteProfilesConnected() bool {
	if n.runtimes == nil {
		return false
	}
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	for _, h := range n.runtimes.conns {
		if h.writeSupport().CanRefresh() {
			return true
		}
	}
	return false
}

func (n *Node) refreshRuntimeWriteProfiles(cfg proto.AssistantWriteBoundary, generation int64) {
	if n.state == nil || !n.runtimeWriteProfilesConnected() {
		return
	}
	for id, stored := range n.state.MainRuntimeCwds() {
		h := n.runtimes.ownerOf(id)
		if !h.writeSupport().CanRefresh() {
			continue
		}
		cwd := n.runtimeAssistantCwd(id, stored, record.View{})
		params, sandboxErr := n.writes().Refresh(&h.writes, h.writeSupport(), cfg, generation, id, cwd, n.knownAgyDirs)
		if sandboxErr != nil {
			n.logf("main conversation %s: could not refresh Antigravity write sandbox: %v", short(id), sandboxErr)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.peer.Call(ctx, "session.modes", params, nil); err != nil {
			n.logf("main conversation %s: Antigravity write policy refresh: %v", short(id), err)
		}
		cancel()
	}
}

func (n *Node) claudeWriteBoundarySettings(cwd, base string) (string, error) {
	settings := map[string]any{}
	if base != "" {
		var err error
		if settings, err = readLauncherSettings(base, cwd, n.home); err != nil {
			return "", fmt.Errorf("read main conversation settings for the write boundary: %w", err)
		}
	}
	out, err := n.writes().ClaudeHook(settings, mergeClaudeSettings)
	if err != nil {
		return "", err
	}
	return writeModelSettings(n.dir, "assistant-write-boundary", out)
}
