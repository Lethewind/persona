package node

import (
	"context"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A start may name the host it opens in (session.start's host, #2576): one of the machine's enabled hosts, instead of
// its default host. Carried in the start's context, like an adopted pane (panes_actions.go).

type startHostKey struct{}

// withStartHost has the start in ctx open in host kind ("" : the default host).
func withStartHost(ctx context.Context, kind string) context.Context {
	if kind == "" {
		return ctx
	}
	return context.WithValue(ctx, startHostKey{}, kind)
}

// startKind is the host a start in ctx opens in: the one it named, else the machine's default host.
func (n *Node) startKind(ctx context.Context) string {
	if k, _ := ctx.Value(startHostKey{}).(string); k != "" {
		return k
	}
	return n.defaultKind()
}

// withResumeHost prefers an explicit host, then the saved pane's enabled host. Keep a missing
// driver's kind even outside the selected set so the start refuses it instead of using the default.
func (n *Node) withResumeHost(ctx context.Context, id string) context.Context {
	if k, _ := ctx.Value(startHostKey{}).(string); k != "" {
		return ctx
	}
	if h, _, known := n.runtimes.belongs(id); h != nil || known {
		return ctx // Runtime ownership wins over a terminal pane remembered before a takeover.
	}
	if kind := n.recordedTerminalHost(id); kind != "" {
		if n.hostEnabled(kind) || (proto.IsEngineHost(kind) && engineDrivers.checkAvailable(kind) != nil) {
			return withStartHost(ctx, kind)
		}
	}
	return ctx
}

// checkStartHost refuses a start naming a host the machine does not enable, or one that cannot start sessions; nothing
// is started. "" is the default host, always fine here (the empty set is refused later). Antigravity companion
// starts are handled by the runtime before this check. The hub may retry its own writable selection on the default
// host after agy_companion_offline (#13447).
func (n *Node) checkStartHost(kind string) error {
	if kind == "" {
		return nil
	}
	if kind == proto.HostAgy {
		if !n.agyRuntimeConnected() {
			return refusal(proto.CodeAgyCompanionOffline, i18n.T(i18n.Default, "rpc-errors."+proto.CodeAgyCompanionOffline), nil)
		}
		const reason = "agy_companion_launcher_unsupported"
		return refusal(proto.CodeLauncherIncompatible, i18n.T(i18n.Default, "rpc-errors.agy_companion_launcher_unsupported"),
			map[string]any{"reason": reason})
	}
	if !proto.IsEngineHost(kind) {
		return fmt.Errorf("unknown host %q", kind)
	}
	name := proto.EngineNames[kind]
	if !n.hostEnabled(kind) { // the hub words it by its engine and reason (apierr's engineMissingKeys, #17057)
		return refusal(engineMissing, i18n.T(i18n.Default, "rpc-errors.engine_not_enabled", i18n.Args{"engine": name}),
			map[string]any{"engine": kind, "reason": engineNotEnabled})
	}
	if proto.RuntimeEngine(kind) {
		return nil // its runtime starts sessions (runtimecontrol.go)
	}
	if _, ok := n.hosts.Get(kind).(host.Launcher); !ok {
		return cannotStartRefusal(kind)
	}
	return nil
}

// launcherFor is the host of kind as a Launcher. One that cannot start sessions gets checkStartHost's refusal, so a
// start on the machine's default host does not show "unsupported: <kind> cannot do this".
func (n *Node) launcherFor(kind string) (host.Launcher, error) {
	launch, err := hostCapFor[host.Launcher](n, kind)
	if errors.Is(err, host.ErrUnsupported) {
		return nil, cannotStartRefusal(kind)
	}
	return launch, err
}

// cannotStartRefusal refuses a start in host kind, which cannot start sessions; nothing is sent.
func cannotStartRefusal(kind string) error {
	return refusal(engineMissing, fmt.Sprintf("%s 不支持从手机新开会话，这次没有发送。", proto.EngineNames[kind]), nil)
}

// hostCapFor is the host of kind as capability C (hostCap for a start that named its host).
func hostCapFor[C any](n *Node, kind string) (C, error) {
	var none C
	if kind == "" {
		return none, noEngineRefusal()
	}
	h := n.hosts.Get(kind)
	if h == nil {
		return none, fmt.Errorf("no %s host on this machine", kind)
	}
	c, ok := h.(C)
	if !ok {
		return none, unsupported(h)
	}
	return c, nil
}

// recordedTerminalHost keeps Resume on the original host after a verified
// reclaim. A newer pane always wins.
func (n *Node) recordedTerminalHost(id string) string {
	st, _ := n.state.get(id)
	pane := st.Pane
	if pane == "" {
		n.mu.Lock()
		pane = n.lastPanes[id]
		n.mu.Unlock()
	}
	if pane != "" {
		return host.ParsePane(pane).Kind
	}
	if st.ReclaimedHerdr {
		return host.Herdr
	}
	return ""
}
