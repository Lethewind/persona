package modelpool

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// SetTerminalEffort runs under the input locks also used by the queued worker.
func (n TerminalEdits) SetTerminalEffort(ctx context.Context, id, pane, effort string, pending *bool, queuedModel bool) error {
	a, live := n.port.Agent(id)
	if live && a.Agent == "claude" && pending != nil {
		h, _, err := n.port.PaneHost(pane)
		if err != nil {
			return err
		}
		if err := n.port.RefreshHost(ctx, h); err != nil {
			return err
		}
		a, live = n.port.Agent(id)
		if !live || a.Agent != "claude" || a.PaneID != pane {
			return n.port.NoPaneForModes(id)
		}
		share := n.picks
		if q := n.switches.QueuedModel(id); q != nil && n.activeOn(q, id, pane) {
			if err := n.validateTerminalEffort(ctx, id, q.Model, effort); err != nil {
				return err
			}
			next := *q
			next.Effort, next.At = effort, time.Now().UTC()
			n.switches.QueueModel(id, &next)
			share.SetEffortChange(id, effortChange{})
			*pending = true
			return nil
		}
		if change := share.EffortChange(id); change.target != "" {
			if _, current := n.port.ModesOf(id); current == effort {
				share.SetEffortChange(id, effortChange{})
				return nil
			}
		}
		if err := n.validateTerminalEffort(ctx, id, "", effort); err != nil {
			return err
		}
		wait := !ModelAtRest(a.AgentStatus) || n.switches.UnderWay(id)
		if !wait {
			wait, err = n.terminalDialog(ctx, id, pane)
			if err != nil {
				return err
			}
		}
		if wait {
			pid, start := n.port.AgentProcess(id)
			share.SetEffortChange(id, effortChange{target: effort, pane: pane, pid: pid, start: start})
			*pending = true
			return nil
		}
		share.SetEffortChange(id, effortChange{})
	} else if live && a.AgentStatus == proto.StatusBlocked {
		if queuedModel {
			return n.busy() // a queued pick waits for the dialog to go
		}
		// Blocked is a dialog on the screen, not a turn: say so (a picker left open is closed, and the change goes on),
		// rather than call the agent working while sends to it are refused for the dialog.
		if closed, err := n.port.StrayPicker(ctx, pane); err != nil {
			return err
		} else if !closed {
			return n.port.PaneDialogRefusal(ctx, pane)
		}
	} else if live && a.AgentStatus == proto.StatusWorking {
		if queuedModel {
			return n.busy()
		}
		return fmt.Errorf("Agent 正在工作，这一轮结束后再改思考强度")
	}

	if n.port.AwaitingInput(id) {
		return n.busy()
	}
	if err := n.port.DriveEffort(ctx, id, pane, effort); err != nil {
		return err
	}
	share := n.picks
	if live && a.Agent == "claude" && a.PaneID == pane {
		share.confirmTerminalEffort(id, pane, effort)
		n.port.ConfirmModelEffort(id, effort)
	} else {
		n.port.NoteModes(id, "", effort)
		share.SetEffortChange(id, effortChange{})
	}
	return nil
}

// Held sends use the cached pane when present, and verify a disappearance before lifting the barrier.
func (n TerminalEdits) EffortPaneStillLive(ctx context.Context, id, pane string) bool {
	if a, ok := n.port.Agent(id); ok && a.Agent == "claude" && a.PaneID == pane {
		return true
	}
	h, _, err := n.port.PaneHost(pane)
	if err != nil {
		return false
	}
	if err := n.port.RefreshHost(ctx, h); err != nil {
		return true // the host could not confirm that the pane went away
	}
	a, live := n.port.Agent(id)
	return live && a.Agent == "claude" && a.PaneID == pane
}

func (n TerminalEdits) WakeEffortChange(s *proto.Session) {
	if s.PendingEffort != nil && !s.Starting && (s.PaneID == "" ||
		!s.EffortChangeFailed && ModelAtRest(s.Status)) {
		go n.TryEffortChange(s.SessionID)
	}
}

func (n TerminalEdits) TryEffortChange(id string) {
	unlock, ok := n.port.TryWrite(id)
	if !ok {
		return
	}
	defer unlock()
	unlockEffort, ok := n.picks.input.TryTake(id)
	if !ok {
		return
	}
	defer unlockEffort()
	ctx, cancel := context.WithTimeout(context.Background(), n.port.ProbeWait())
	defer cancel()
	n.ApplyTerminalEffort(ctx, id)
}

func (n TerminalEdits) ApplyTerminalEffort(ctx context.Context, id string) {
	share := n.picks
	change := share.EffortChange(id)
	if change.target == "" || n.switches.InFlight(id) {
		return
	}
	h, _, err := n.port.PaneHost(change.pane)
	if err != nil {
		share.SetEffortChange(id, effortChange{})
		n.port.NotifyEffortChange()
		return
	}
	if err := n.port.RefreshHost(ctx, h); err != nil {
		return // a failed refresh is not evidence that the turn ended
	}
	a, live := n.port.Agent(id)
	switch {
	case !live || a.PaneID != change.pane || a.Agent != "claude" || !n.sameTerminalProcess(id, change.pid, change.start):
		share.SetEffortChange(id, effortChange{})
		n.port.NotifyEffortChange()
		return
	case change.failed || !ModelAtRest(a.AgentStatus) || n.port.AwaitingInput(id) || n.port.AgentsListRefusal(id) != nil:
		return
	default:
		err = n.port.CheckEffortPane(ctx, change.pane)
		if err == nil {
			err = n.validateTerminalEffort(ctx, id, "", change.target)
		}
		if err == nil {
			err = n.SetTerminalEffort(ctx, id, change.pane, change.target, nil, true)
		}
		if editErrorCode(err) == screen.DialogOpen || editErrorCode(err) == "agent_busy" {
			return
		}
	}
	if err != nil {
		n.port.Logf("session %s: queued effort change failed: %v", id, err)
		change.failed = true
		share.SetEffortChange(id, change)
	}
	n.port.NotifyEffortChange()
}

// The target model (not the one still running) determines the permitted levels.
// A CLI without a catalog is checked against the picker it actually opens.
func (n TerminalEdits) validateTerminalEffort(ctx context.Context, id, model, effort string) error {
	if effort == "" {
		return nil
	}
	unsupported := func(runtime string, levels []string) error {
		return n.port.Refuse("bad_request", i18n.T(i18n.From(ctx), "assistant-execution.refusal_effort_unsupported", i18n.Args{
			"runtime": runtime, "effort": effort, "supported": strings.Join(levels, ", "),
		}), nil)
	}
	if pid, _ := n.port.AgentProcess(id); pid > 0 {
		const key = "CLAUDE_CODE_EFFORT_LEVEL"
		if forced := n.port.ProcessEffort(pid); forced != "" && forced != effort {
			if !slices.Contains(proto.EffortLevels, forced) {
				return unsupported(key, nil)
			}
			return unsupported(key, []string{forced})
		}
	}
	var launcher string
	if model == "" {
		launcher, model = n.port.CurrentModel(id)
	} else {
		launcher = n.port.Launcher(id)
	}
	launcher = cmp.Or(launcher, "claude")
	trim := func(id string) string { return strings.TrimSuffix(id, "[1m]") }
	model = trim(n.port.ModelArg(launcher, model))
	missing := func(levels []string) bool {
		return effort != EffortAuto && len(levels) != 0 && !slices.Contains(levels, effort)
	}
	if l, ok := n.port.ManagedLauncher(launcher); ok {
		model = cmp.Or(model, trim(l.Model))
		for _, m := range l.Models {
			if trim(m.ID) == model && (m.NoEffort || missing(m.Efforts)) {
				return unsupported(model, m.Efforts)
			}
		}
	}
	// Claude Code 2.1.347 lists and acknowledges xhigh on Sonnet 4.6 but
	// actually sends high. Neither an empty catalog nor that acknowledgement
	// establishes support. Check the resolved id as well as literal picks.
	checkCLI := func(id string) error {
		if effort == EffortAuto {
			return nil
		}
		switch trim(id) {
		case "claude-sonnet-4-6", "claude-opus-4-6":
			if effort == "xhigh" {
				return unsupported(model, []string{"low", "medium", "high", "max"})
			}
		case "claude-opus-4-5":
			if effort == "xhigh" || effort == "max" {
				return unsupported(model, []string{"low", "medium", "high"})
			}
		case "claude-haiku-4-5":
			return unsupported(model, nil)
		}
		return nil
	}
	if err := checkCLI(model); err != nil {
		return err
	}
	// Never launch a catalog probe while holding the terminal input lock.
	if catalog, ok := n.port.CachedModels(launcher); ok && model != "" {
		for _, m := range catalog.Models {
			if trim(m.ID) != model && trim(m.Resolved) != model {
				continue
			}
			if err := checkCLI(m.Resolved); err != nil {
				return err
			}
			if missing(m.Efforts) {
				return unsupported(model, m.Efforts)
			}
		}
	}
	return nil
}

// EffortBarrier protects sends that opted into waiting for a confirmed effort.
func (n TerminalEdits) EffortBarrier(ctx context.Context, id string) error {
	change := n.picks.EffortChange(id)
	if change.target == "" {
		return nil
	}
	if n.EffortPaneStillLive(ctx, id, change.pane) {
		return n.port.Refuse(proto.CodeEffortChangePending, i18n.T(i18n.Default, "rpc-errors.effort_change_pending"), rawJSON(struct {
			Effort string `json:"effort"`
		}{change.target}))
	}
	n.picks.SetEffortChange(id, effortChange{})
	n.port.NotifySoon()
	return nil
}
