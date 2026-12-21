package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/node/secgate"
)

func planThenOf(mode, then string) string { return secgate.PlanThenOf(mode, then, permissionModes) }
func planThenFlags(mode, then string) string {
	return secgate.PlanThenFlags(mode, then, permissionModes)
}
func (n *Node) isDispatchReadonly(id string) bool {
	if n.state == nil {
		return false
	}
	st, ok := n.state.get(id)
	return ok && st.DispatchReadonly
}
func (n *Node) planThen(id string) string {
	if st, ok := n.state.get(id); ok {
		return st.PlanThen
	}
	return ""
}
func (n *Node) exitPlanThen(id string) string {
	if st, ok := n.state.get(id); ok {
		return secgate.ExitPlanThen(st.DispatchReadonly, st.PlanThen, st.AppMode)
	}
	return ""
}
func preserveOrClearPlanThen(st *sessionState, fallbackPrev, newMode string) bool {
	if st == nil {
		return false
	}
	next, changed := secgate.PreserveOrClearPlanThen(st.AppMode, st.PlanThen, fallbackPrev, newMode, st.DispatchReadonly)
	if changed {
		st.PlanThen = next
	}
	return changed
}
func (n *Node) preserveSessionPlanThen(id, prevMode, newMode string) {
	if n.state == nil || newMode == "" {
		return
	}
	n.state.update(id, func(st *sessionState) bool { return preserveOrClearPlanThen(st, prevMode, newMode) })
}

// How long, and how often, the node looks at the terminal while a plan waits to be decided. Long: a plan approved in
// the terminal with "manually approve" is followed at once by a permission dialog, which hides the footer until it is
// answered.
var (
	planThenWatch = 10 * time.Minute
	planThenEvery = 3 * time.Second
)

// planThenSet bounds pressing the session over to its mode (tuiSetMode: a read and a key per step of the cycle).
const planThenSet = 20 * time.Second

// terminalDecided marks an ask whose question the terminal's own dialog answered: its card is withdrawn as dismissed
// (decided on the computer), where a hook that merely went away is cancelled.
type terminalDecided = hooks.TerminalDecision

type terminalDecidedKey = hooks.TerminalKey

type planWatchPort struct{ updateDeps }

func (p planWatchPort) ReadPane(ctx context.Context, pane string) (string, error) {
	return p.n.readPane(ctx, pane, "visible", 60)
}

// planAfterTerminal watches the TUI footer while a plan card is open: when the terminal decides the plan it calls
// decidedHere once and moves the session to the recorded PlanThen mode if the terminal picked another.
func (n *Node) planAfterTerminal(id string, decidedHere func()) (stop func()) {
	return modelpool.WatchPlanAfterTerminal(planThenWatch, planThenEvery, planThenSet, id, short(id), n.planThen(id), decidedHere, planWatchPort{updateDeps{n}})
}
