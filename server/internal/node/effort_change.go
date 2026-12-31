package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func (n *Node) terminalModesRow(s *proto.Session, m quickMeta) {
	confirmed, at := n.books().Picks().ProjectEffort(s)
	s.PermissionMode, s.Effort = n.currentModesWithEffort(s.SessionID, m, confirmed, at)
}
func (p terminalEditPort) ModelArg(launcher, model string) string {
	return p.n.claudeModelArg(launcher, model)
}
func (p terminalEditPort) ManagedLauncher(launcher string) (proto.ManagedLauncher, bool) {
	return p.n.managed.Launcher(launcher)
}
func (p terminalEditPort) CachedModels(launcher string) (proto.LauncherModels, bool) {
	return p.n.cachedLauncherModels(launcher, "claude")
}
func (p terminalEditPort) ProcessEffort(pid int) string {
	return managedLauncherProcessEnv(pid)[assistantEffortEnv]
}
func (p terminalEditPort) CheckEffortPane(ctx context.Context, pane string) error {
	return p.n.checkPaneFor(ctx, pane, "claude", sendOpts{readBox: true, boxByCaller: true})
}
func (p terminalEditPort) StrayPicker(ctx context.Context, pane string) (bool, error) {
	return modelpool.CloseStrayPicker(ctx, effortKeys{p.n}, pane)
}
func (p terminalEditPort) ConfirmModelEffort(id, effort string) {
	n := p.n
	if n.state != nil {
		n.state.ConfirmModelEffort(id, effort)
	}
	if serving := n.books().Switches().Serving(); serving != nil && serving != (switchConnection{n}) {
		serving.NotifySessionsSoon()
	}
}

func (p terminalEditPort) NotifyEffortChange() {
	n := p.n
	if serving := n.books().Switches().Serving(); serving != nil {
		serving.NotifySessionsSoon()
	} else {
		n.notifySessionsSoon()
	}
}

// The terminal's mode controls can look blocked to herdr while the node drives them.
func (n *Node) driveModes(id string) func() {
	n.mu.Lock()
	n.settings.BeginDrive(id)
	n.mu.Unlock()
	return func() {
		n.mu.Lock()
		n.settings.EndDrive(id)
		n.mu.Unlock()
	}
}

func (p terminalEditPort) DriveEffort(ctx context.Context, id, pane, effort string) error {
	n := p.n
	defer n.driveModes(id)()
	return n.tuiSetEffort(ctx, pane, effort)
}

// paneDialogRefusal is the dialog_open refusal for a change pane's agent is blocked from: the dialog's first line when
// the screen shows one, the bare refusal when it cannot be read. Nothing was pressed.
func (p terminalEditPort) PaneDialogRefusal(ctx context.Context, pane string) error {
	n := p.n
	if s, err := n.readPane(ctx, pane, "visible", 60); err == nil && screen.DialogHead(screen.Plain(s)) != "" {
		return dialogRefusal(screen.Plain(s))
	}
	return refusal(screen.DialogOpen, dialogMessage, map[string]any{"delivered": "none"})
}
