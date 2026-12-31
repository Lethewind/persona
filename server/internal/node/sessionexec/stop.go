package sessionexec

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResolveStop only permits supervisor recovery after a verified retirement.
func ResolveStop(cause proto.StopCause, retire, closeTerminal, automatic bool) (proto.StopCause, error) {
	if automatic {
		if !retire || !cause.AllowsSupervisorResume() {
			return proto.StopUnknown, errors.New("an automatic stop needs retire and an automatic stop cause")
		}
		if closeTerminal && cause != proto.StopTaskCompleted && cause != proto.StopIdle {
			return proto.StopUnknown, errors.New("automatic terminal close requires a completed task or idle stop")
		}
	}
	if retire && cause.AllowsSupervisorResume() || !retire && cause == proto.StopTimeout {
		return cause, nil
	}
	return proto.StopUser, nil
}

// StopPaneCheckOutcome classifies a post-saveStopCause live pane re-verification.
type StopPaneCheckOutcome struct {
	v int
}

var (
	StopPaneConfirmed = StopPaneCheckOutcome{v: 0}
	StopPaneGone      = StopPaneCheckOutcome{v: 1}
	StopPaneChanged   = StopPaneCheckOutcome{v: 2}
)

// ClassifyStopPaneRecheck evaluates whether session id still owns expectedPane after a blocking
// stop-provenance readback:
//   - stillRunning && curPane == expectedPane: safe to send Ctrl+C to expectedPane.
//   - stillRunning && curPane != expectedPane: session moved to another pane; refuse without touching old pane.
//   - !stillRunning && (paneHasAgent || (paneOwner != "" && paneOwner != id)): old pane was taken over; refuse without touching old pane.
//   - !stillRunning && no other live occupant: session exited; stop is already done without touching old pane.
func ClassifyStopPaneRecheck(id, expectedPane string, stillRunning bool, curPane string, paneHasAgent bool, paneOwner string) StopPaneCheckOutcome {
	if stillRunning {
		if curPane == expectedPane {
			return StopPaneConfirmed
		}
		return StopPaneChanged
	}
	if paneHasAgent || (paneOwner != "" && paneOwner != id) {
		return StopPaneChanged
	}
	return StopPaneGone
}

// RecheckStopPane strictly refreshes expectedPane's host after a blocking stop-provenance readback
// and verifies session id still owns expectedPane before any terminal key is sent.
func RecheckStopPane(
	ctx context.Context,
	id, expectedPane string,
	refresh func(context.Context, string) error,
	currentAgent func(string) (pane string, ok bool),
	paneOccupant func(string) (hasAgent bool, owner string),
	absentVerdict func() error,
	changedErr func() error,
) (proceed bool, err error) {
	if err := refresh(ctx, expectedPane); err != nil {
		return false, err
	}
	curPane, still := currentAgent(id)
	hasAgent, owner := paneOccupant(expectedPane)
	switch ClassifyStopPaneRecheck(id, expectedPane, still, curPane, hasAgent, owner) {
	case StopPaneConfirmed:
		return true, nil
	case StopPaneChanged:
		return false, changedErr()
	default:
		if lerr := absentVerdict(); lerr != nil {
			return false, lerr
		}
		return false, nil
	}
}

// ConfirmPaneGone verifies after a pane_not_found reply that neither id is running elsewhere
// nor the old pane is present in the refreshed layout.
func ConfirmPaneGone(
	ctx context.Context,
	id, pane string,
	refresh func(context.Context, string) error,
	agentRunning func(string) bool,
	paneInLayout func(string) bool,
	changedErr func() error,
) error {
	if err := refresh(ctx, pane); err != nil {
		return err
	}
	if agentRunning(id) || paneInLayout(pane) {
		return changedErr()
	}
	return nil
}
