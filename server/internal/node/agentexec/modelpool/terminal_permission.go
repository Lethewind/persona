package modelpool

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func (n TerminalEdits) DropPermission(id, mode string) bool {
	pick := n.picks.Permission(id)
	if pick.mode == "" {
		return false
	}
	n.picks.setPermission(id, terminalPermission{})
	if !pick.failed {
		reason := proto.ModeRestartReasonReplaced
		if current, _ := n.port.ModesOf(id); current == mode {
			reason = proto.ModeRestartReasonCancelled
		}
		n.port.ReportModeRestart(id, pick.mode, proto.ModeRestartDropped, reason)
	}
	n.port.NotifySoon()
	return true
}

// A screen can already be asking a question before either the host status or
// a hook catches up. Inspect it before even probing a plain-text input box.
func (n TerminalEdits) terminalDialog(ctx context.Context, id, pane string) (bool, error) {
	if n.port.AwaitingInput(id) {
		return true, nil
	}
	text, err := n.port.ReadPane(ctx, pane, "visible", 60)
	if err != nil {
		if n.port.PaneGone(err) {
			return false, n.port.NoPaneForModes(id)
		}
		return false, err
	}
	// The phrase-only predicate also matches a working session whose transcript
	// merely quotes the trust wording. A live shift+tab must not be refused on
	// that: require the rendered grant choice with a locatable cursor (the same
	// evidence TrustKeys uses to answer the dialog) before calling this a real
	// trust prompt. Startup dialog matching keeps the broader TrustDialogShown
	// predicate in the start-dialog table, where a half-drawn frame is polled.
	if claude.TrustKeys(text) != nil {
		return false, n.port.DialogRefusal(text) // startup, not an existing Agent awaiting approval
	}
	return n.port.AwaitingInput(id) || screen.Choosing(text) || screen.ParseDialog(text) != nil, nil
}

// DeferTerminalMode runs after the original authorization, bypass and stopped
// session checks, under both input locks. Shift+Tab can change the footer even
// during a turn, but must never reach a question or a permission request.
func (n TerminalEdits) DeferTerminalMode(ctx context.Context, id, pane, mode string, cancelled bool) (string, error) {
	a, live := n.port.Agent(id)
	if !live || !n.port.ModelQueuePane(id, pane, a.Agent) {
		return "", nil
	}
	if a.PaneID != pane {
		return "", n.port.NoPaneForModes(id)
	}
	if err := n.port.AgentsListRefusal(id); err != nil {
		return "", err
	}
	if n.DropPermission(id, mode) || cancelled {
		if current, _ := n.port.ModesOf(id); current == mode {
			return "now", nil
		}
	}
	if a.AgentStatus != proto.StatusBlocked {
		if held, err := n.terminalDialog(ctx, id, pane); err != nil || !held {
			return "", err
		}
	}
	pid, start := n.port.AgentProcess(id)
	if mode == proto.ModeBypass && pid <= 0 {
		return "", n.port.ProcessUnknownError()
	}
	n.picks.setPermission(id, terminalPermission{mode: mode, pane: pane, pid: pid, start: start, at: time.Now()})
	return "queued", nil
}

// A message must not run with the previous permissions after a requested
// reduction failed or could not be confirmed. The caller retains its draft.
func (n TerminalEdits) PermissionBarrier(ctx context.Context, id string) error {
	pick := n.picks.Permission(id)
	if pick.mode == "" || pick.mode == proto.ModeBypass {
		return nil
	}
	if !pick.failed && n.port.AwaitingInput(id) {
		return n.port.RefuseI18n(ctx, screen.DialogOpen, "rpc-errors.dialog_open", nil)
	}
	return n.port.RefuseI18n(ctx, proto.CodeModesTUIFailed, "rpc-errors.modes_tui_failed", rawJSON(struct {
		Retryable bool `json:"retryable"`
	}{!pick.failed}))
}

func (n TerminalEdits) ProjectPermission(s *proto.Session) {
	id := s.SessionID
	pick := n.picks.Permission(id)
	if pick.mode == "" {
		return
	}
	s.SetPendingPermission(pick.mode, pick.failed)
	if s.Starting {
		return
	}
	if pick.failed {
		if s.PaneID == pick.pane && s.Status != proto.StatusOffline && n.sameTerminalProcess(id, pick.pid, pick.start) {
			return
		}
	} else if s.Status == proto.StatusBlocked && time.Since(pick.at) <= switchflow.RestartMaxAge {
		return
	}
	unlock, ok := n.port.TryWrite(id)
	if !ok {
		return
	}
	go func() {
		defer unlock()
		ctx, cancel := context.WithTimeout(context.Background(), n.port.ProbeWait())
		defer cancel()
		defer n.picks.input.Take(id)()
		n.applyTerminalPermission(ctx, id)
	}()
}

// applyTerminalPermission is called under Writes and modesInput, including
// before the first message after approval. Always look up the latest pick.
func (n TerminalEdits) applyTerminalPermission(ctx context.Context, id string) {
	share := n.picks
	pick := share.Permission(id)
	if pick.mode == "" || n.switches.UnderWay(id) {
		return
	}
	if pick.failed {
		if !n.sameTerminalProcess(id, pick.pid, pick.start) || !n.EffortPaneStillLive(ctx, id, pick.pane) {
			share.setPermission(id, terminalPermission{})
			n.port.NotifySoon()
		}
		return
	}
	settle := func(outcome, reason string) {
		if outcome == proto.ModeRestartFailed {
			pick.failed = true
			share.setPermission(id, pick)
		} else {
			share.setPermission(id, terminalPermission{})
		}
		n.port.ReportModeRestart(id, pick.mode, outcome, reason)
		n.port.NotifySoon()
	}
	if time.Since(pick.at) > switchflow.RestartMaxAge {
		settle(proto.ModeRestartDropped, proto.ModeRestartReasonExpired)
		return
	}
	a, err := n.RefreshAgent(ctx, id, pick.pane)
	if err == ErrQueuedModelGone || pick.pid > 0 && !n.port.ProcessAlive(pick.pid, pick.start) {
		settle(proto.ModeRestartDropped, proto.ModeRestartReasonProcessExited)
		return
	}
	if err != nil || a.AgentStatus == proto.StatusBlocked || n.port.AwaitingInput(id) || n.port.AgentsListRefusal(id) != nil {
		return
	}
	if pid, start := n.port.AgentProcess(id); pick.pid > 0 && (pick.pid != pid || pick.start != "" && start != "" && pick.start != start) {
		settle(proto.ModeRestartDropped, proto.ModeRestartReasonProcessReplaced)
		return
	}
	guest := n.port.IsGuest(id)
	if guest || n.port.IsDispatchReadonly(id) || !n.port.ModelQueuePane(id, a.PaneID, a.Agent) || pick.mode == proto.ModeBypass && n.port.NeedsRestart(id, pick.mode) {
		settle(proto.ModeRestartFailed, "")
		return
	}
	prev, _ := n.port.ModesOf(id)
	defer n.port.DriveModes(id)()
	changed, err := n.port.TuiSetMode(ctx, id, pick.pane, pick.mode)
	if err != nil {
		if !changed && editErrorCode(err) == screen.DialogOpen {
			return
		}
		n.port.Logf("session %s: queued permission change failed: %v", id, err)
		settle(proto.ModeRestartFailed, "")
		return
	}
	n.port.PreservePlanThen(id, prev, pick.mode)
	n.port.NoteModes(id, pick.mode, "")
	n.port.FollowResumeMode(id, pick.mode)
	settle(proto.ModeRestartDone, "")
}
