package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/steerrest"
	"github.com/nwverse/persona/server/internal/proto"
)

// steerBlocked covers local asks that have not reached the hub yet, and the
// manager's pending cards that a runtime's working row may not show.
func (n *Node) steerBlocked(id string) bool {
	if n.hasPendingInteraction(id) || n.waitsForInput(id) || n.books().Switches().Unrecorded(id) != nil {
		return true
	}
	if n.state != nil {
		st, _ := n.state.Get(id)
		if st.PendingSwitch() != nil || st.Compaction().Running() {
			return true
		}
	}
	return n.runtimes != nil && n.runtimes.compacting(id)
}

// One interrupt, then wait for positive evidence of settlement. Only the
// caller sends the message, through its ordinary send and receipt path.
func interruptForSteer(ctx context.Context, interrupt func(context.Context) (bool, error), settled func(context.Context) bool) error {
	ok, err := steerrest.WaitInterrupt(ctx, interrupt, settled)
	if err != nil {
		return refusal("steer_interrupt_failed", i18n.T(i18n.From(ctx), "rpc-errors.steer_interrupt_failed"), nil)
	}
	if !ok {
		return refusal("steer_timeout", i18n.T(i18n.From(ctx), "rpc-errors.steer_timeout"), nil)
	}
	return nil
}

// steerRuntime returns whether the send should carry native steer. A runtime
// with no native steer must acknowledge an interrupt or publish a settled row.
func (n *Node) steerRuntime(ctx context.Context, h *runtimeConn, id string, assistant bool) (bool, error) {
	row, _ := h.row(id)
	if row.BlocksSteer() || n.steerBlocked(id) {
		return false, nil
	}
	agy := h.traits().companionSteer
	if row.Status != proto.StatusWorking {
		// The Assistant companion owns the active prompt. Its row may still
		// describe the previous reply when it receives the follow-up.
		return assistant && agy, nil
	}
	h.mu.Lock()
	caps := h.hello.Caps
	h.mu.Unlock()
	if agy || caps.Steer {
		return true, nil
	}
	if !caps.Interrupt {
		return false, refusal("steer_interrupt_failed", i18n.T(i18n.From(ctx), "rpc-errors.steer_interrupt_failed"), nil)
	}
	return false, interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		outcome, err := n.interruptRuntimeTurn(ctx, h, id, false, "steer", "steer_interrupt")
		return outcome == agentexec.InterruptSettled, err
	}, func(context.Context) bool {
		current, ok := h.row(id)
		return ok && steerrest.AtRest(current.Status)
	})
}

// Until Claude writes text or uses a tool, leave the current prompt running
// and let the follow-up take its ordinary queue path. Stop remains explicit.
func canSteerClaude(n *Node, id string) bool {
	f, err := n.file(id)
	return err == nil && n.refresh(id, f) == nil && f.ClaudeTurnHasProgress()
}

// steerPane runs under the send's input lock. Recheck the box after Escape. A host that takes no keys (botmux) queues it.
func (n *Node) steerPane(ctx context.Context, id, pane, kind string) error {
	owner := n.cli(kind)
	a, live := n.agent(id)
	if !live || !n.typesInto(pane) || a.AgentStatus != proto.StatusWorking || n.steerBlocked(id) || n.pluginCompactionLive(id, time.Now()) != nil || !owner.steerGate(id) {
		return nil
	}
	if err := owner.steerBeforeEscape(ctx, id, pane, sendOpts{readBox: true}); err != nil {
		return err
	}
	err := interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		n.logf("session %s: sending Esc source=steer at_ms=%d", id, time.Now().UnixMilli())
		return false, n.sendKeys(ctx, pane, "esc")
	}, func(ctx context.Context) bool {
		cur, err := n.paneAgent(ctx, pane)
		return err == nil && cur != nil && steerrest.AtRest(n.liveStatusIn(id, *cur, time.Now(), nil))
	})
	if err != nil {
		return err
	}
	return n.checkPaneFor(ctx, pane, kind, sendOpts{readBox: true, lockedSession: id})
}

func (n *Node) steerOutside(ctx context.Context, id string) error {
	c, ok := n.outsideClaude(id)
	if !ok || c.Status != "busy" || n.steerBlocked(id) || !canSteerClaude(n, id) {
		return nil
	}
	return interruptForSteer(ctx, func(ctx context.Context) (bool, error) {
		if pane := outsidePane(c); pane != "" {
			if err := n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true}); err != nil {
				return false, err
			}
			if !canSteerClaude(n, id) {
				return true, nil // a new prompt may have arrived during the screen read
			}
			n.logf("session %s: sending Esc source=steer_outside at_ms=%d", id, time.Now().UnixMilli())
			return false, n.sendKeys(ctx, pane, "esc")
		}
		_, err := n.interruptOutside(ctx, id)
		return false, err
	}, func(context.Context) bool {
		cur, ok := n.outsideClaude(id)
		return ok && claude.MapBgStatus(cur.Status) == proto.StatusIdle
	})
}
