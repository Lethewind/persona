package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

var codexEffortLevels = codex.EffortLevels

// codexEffortThread is the app-server thread of a Codex session the phone drives through the protocol (sendCodex): a
// session an app-server lists (joined when the phone first writes to it) or a herdr pane already joined. Not a pane on
// the terminal route (its messages are typed), not a subagent (its parent drives it).
func (n *Node) codexEffortThread(id string) (*codexRemote, remoteThread, bool) {
	return n.codexEffortThreadCtx(context.Background(), id)
}

func (n *Node) codexEffortThreadCtx(ctx context.Context, id string) (*codexRemote, remoteThread, bool) {
	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil || t.parent != "" {
		return nil, remoteThread{}, false
	}
	if route, ok := sessionRouteFrom(ctx); !ok || route.Kind != proto.SessionRouteAppServer {
		if a, live := n.agent(id); live && a.Agent == "codex" && !t.joined {
			return nil, remoteThread{}, false
		}
	}
	return c, t, true
}

func effortsOf(m agentexec.CodexModelEfforts) codex.ModelEfforts {
	return codex.NewModelEfforts(m.Levels, m.Def, m.Tiers)
}

func (c *codexRemote) efforts(model string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if model == "" {
		return codexEffortLevels
	}
	return effortsOf(c.models[model]).Choices()
}

// loadModels reads model/list once per connection (hidden models too: a thread may run one) for the efforts each model
// takes. Best effort: without it every thread offers codexEffortLevels.
func (c *codexRemote) loadModels() {
	ctx, cancel := context.WithTimeout(c.ctx, 20*time.Second)
	defer cancel()
	models, err := readCodexModels(ctx, c.wire.Call)
	if err != nil {
		c.n.logf("codex %s: model/list: %v; threads offer every effort level", c.spec.ID, err)
		return
	}
	c.mu.Lock()
	c.models = models
	c.mu.Unlock()
	c.n.notifyCodex()
}

// Both external and Persona-owned app-servers advertise the same model metadata.
// The parsing and typed model/list payload live in agentexec/codex; this adapter
// maps the shared typed result onto the connection's unexported model record.
func readCodexModels(ctx context.Context, call func(context.Context, string, any, any) error) (map[string]agentexec.CodexModelEfforts, error) {
	parsed, err := codex.ReadModels(ctx, call)
	if err != nil {
		return nil, err
	}
	models := make(map[string]agentexec.CodexModelEfforts, len(parsed))
	for id, m := range parsed {
		models[id] = agentexec.CodexModelEfforts{Levels: m.Levels(), Def: m.Default(), Tiers: m.Tiers()}
	}
	return models, nil
}

// The configured value never includes a pick still waiting for a Persona turn.
func (n *Node) codexModelNow(id string, c *codexRemote, t remoteThread, rollout string) string {
	return firstNonEmpty(t.model, rollout)
}

func (n *Node) codexEffortNow(id string, c *codexRemote, t remoteThread, rollout string) string {
	if t.model == "" {
		return cmp.Or(t.effort, rollout)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return cmp.Or(t.effort, rollout, c.models[t.model].Def)
}

type codexPending = codex.Pending

func (n *Node) codexPendingRows(rows []proto.Session) {
	codex.ProjectPending(rows, func(id string) *codexPending {
		n.mu.Lock()
		pending := n.settings.CodexPending(id)
		n.mu.Unlock()
		if pending == nil {
			return nil
		}
		c, t, ok := n.codexEffortThread(id)
		if !ok {
			return nil
		}
		return n.pendingCodexSettings(id, c, t, pending)
	})
}

func (n *Node) pendingCodexSettings(id string, c *codexRemote, t remoteThread, snapshot *codexPending) *codexPending {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.settings.CodexFor(id, c.generation, t.id, snapshot)
}

// setCodexPending keeps (p) or drops (nil) the phone's choice waiting for a turn/start.
func (n *Node) setCodexPending(id string, p *codexPending) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.SetCodex(id, p)
}

func (n *Node) mergeCodexPending(id, conn, thread string, change codex.ModelChange) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.MergeCodex(id, conn, thread, change, time.Now().UTC())
}

// dropCodexPending drops a choice waiting on thread of connection conn (its app-server no longer has the thread
// loaded: the session ended there).
func (n *Node) dropCodexPending(id, conn, thread string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.settings.DropCodexIf(id, conn, thread)
}

// codexEffortRow fills in a Codex session's effort and the levels the phone may pick, when the phone drives it through
// its app-server; m is its rollout's meta (zero without one).
func (n *Node) codexEffortRow(id string, efforts *[]string, effort *string, m quickMeta) {
	// Readback is independent of control support: a terminal-only session still records its actual effort.
	*effort = m.effort
	c, t, ok := n.codexEffortThread(id)
	if !ok {
		return
	}
	model := n.codexModelNow(id, c, t, m.model)
	*efforts = c.efforts(model)
	if len(*efforts) > 0 {
		*effort = n.codexEffortNow(id, c, t, m.effort)
	} else {
		*effort = ""
	}
}

// Serialize picks with the next turn/start on this connection, not with
// approvals. Re-read after waiting: another pick may have changed the model.
func (n *Node) setCodexSettings(ctx context.Context, id string, c *codexRemote, t remoteThread, model, mode, effort string) (queued bool, err error) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	if model == "" && mode == "" && effort == "" {
		return false, nil
	}
	if err := n.awaitStateLoaded(ctx); err != nil {
		return false, err
	}
	release, err := c.settings.Enter(ctx, t.id)
	if err != nil {
		return false, err
	}
	defer release()
	owner, live, ok := n.codexEffortThreadCtx(ctx, id)
	if !ok || owner != c || live.id != t.id {
		return false, nodeassistant.CodexPermissionUnavailable(ctx)
	}
	t = live
	if err := n.switching().Refusal(id); err != nil {
		return false, err
	}
	meta := n.metaOf(id)
	curModel := n.codexModelNow(id, c, t, meta.model)
	curEffort := n.codexEffortNow(id, c, t, meta.effort)
	change, err := codex.PlanChange(model, effort, curModel, curEffort, n.pendingCodexSettings(id, c, t, nil), func(target string) codex.ModelEfforts {
		return effortsOf(c.startEffortModels(ctx)[target])
	})
	if err != nil {
		return false, err
	}
	what := "思考强度"
	if model != "" {
		what = "模型"
	}
	call, cancel := context.WithTimeout(ctx, nodeassistant.CodexEffortTimeout)
	defer cancel()
	if mode != "" {
		if err := n.changeCodexPermission(call, id, c, t, mode, change); err != nil {
			return false, err
		}
		if model != "" {
			n.noteModel(id, model, curModel)
		}
		return false, nil
	}
	err = c.wire.Call(call, "thread/settings/update", change.Params(t.id), nil)
	var re *nodekit.CodexError
	isCodex := errors.As(err, &re)
	switch {
	case err == nil:
		n.setCodexPending(id, nil)
		confirmedModel, confirmedEffort, ok := change.Confirm(call, c.wire.Call, t.id)
		if !ok {
			n.notifyCodex()
			return false, nodeassistant.CodexSettingsUnknown(ctx)
		}
		c.noteThreadSettings(t.id, confirmedModel, confirmedEffort, true)
		if model != "" {
			n.noteModel(id, model, curModel)
		}
	case isCodex && re.Code == -32601:
		c.mu.Lock()
		c.settingsUnsupported = true
		c.unmanaged = false
		c.mu.Unlock()
		// An app-server without the method: the phone's next turn/start on this thread carries the choice.
		n.logf("codex %s: thread/settings/update: %v; settings go with the next message from the phone", id, err)
		n.mergeCodexPending(id, c.generation, t.id, change)
		queued = true
	default:
		// Not set: an earlier choice still waiting is dropped too, so no later turn/start carries what the phone was
		// just told did not take. What the thread runs with stays what the session shows (its next read).
		n.logf("codex %s: thread/settings/update: %v", id, err)
		n.setCodexPending(id, nil)
		n.notifyCodex()
		switch {
		case isCodex && re.Code == -32602:
			return false, refusal("codex_refused", "Codex 没有接受这个"+what+"："+re.Message, nil)
		case isCodex:
			return false, refusal("codex_refused", what+"没有改成：Codex 回复「"+re.Message+"」", nil)
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			return false, fmt.Errorf("%s可能没有改成：Codex app-server 没有及时回应，会话里显示的是它现在的设置", what)
		default:
			return false, fmt.Errorf("%s没有改成：和这个会话的 Codex app-server 断开了，稍后再试", what)
		}
	}
	n.notifyCodex()
	return queued, nil
}

// metaOf is a session's transcript (rollout) meta, zero without one.
func (n *Node) metaOf(id string) quickMeta {
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			return n.meta(p, st)
		}
	}
	return quickMeta{}
}

// codexTurnSettingsTaken: a turn/start carried the pending model and/or effort; the thread runs with them from now on.
func (n *Node) codexTurnSettingsTaken(id string, c *codexRemote, thread, model, effort string) {
	clearEffort := false
	n.mu.Lock()
	clearEffort = n.settings.TakeCodex(id, c.generation, thread, model, effort)
	n.mu.Unlock()
	if !clearEffort && model != "" && effort == "" && len(c.efforts(model)) == 0 {
		clearEffort = true
	}
	c.noteThreadSettings(thread, model, effort, effort != "" || clearEffort)
}

// noteThreadSettings records a thread's configured model and/or effort as this connection last learned them.
func (c *codexRemote) noteThreadSettings(thread, model, effort string, setEffort bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[thread]
	if !ok {
		return
	}
	if codex.Record(&t.model, &t.effort, model, effort, setEffort) {
		t.revision++
		c.threads[thread] = t
	}
}
