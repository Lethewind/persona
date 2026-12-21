package steerrest

import (
	"github.com/nwverse/persona/server/internal/agentexec/agy/turnfsm"
	"github.com/nwverse/persona/server/internal/proto"
)

// AgyStopAllow reports whether stop_background may be forwarded for one
// Antigravity session row. It is the Node-side adapter over the pure turnfsm
// StopGate: this leaf owns only the proto -> typed-evidence mapping; the
// fail-closed decision matrix lives in internal/agentexec/agy/turnfsm.
//
// turnActive is n.runtimes.agyTurnActive for the connection: an in-flight or
// unsettled driving call. It is deliberately conservative (the settle window
// still counts), so a positive value fails closed.
func AgyStopAllow(row proto.Session, turnActive bool) bool {
	return decideAgyStop(row, turnActive).Allowed()
}

// decideAgyStop returns the typed kernel decision for one row.
func decideAgyStop(row proto.Session, turnActive bool) turnfsm.StopDecision {
	return turnfsm.DecideStopBackground(agyStopEvidence(row, turnActive))
}

// agyStopEvidence maps one pushed Antigravity session row plus the registry's
// foreground-driving predicate into the kernel's strongly typed evidence.
func agyStopEvidence(row proto.Session, turnActive bool) turnfsm.StopEvidence {
	return turnfsm.NewStopEvidence(
		agyStopStatus(row.Status),
		row.PendingInteractions > 0,
		turnActive,
		agyBackgroundHeld(row),
	)
}

// agyBackgroundHeld reports whether the Working state is held by background
// work rather than a live foreground step (#32423).
//
// BackgroundWorking/BackgroundWaiting are Hub-side projections
// (fleet_sessions.go): the Node registry stores the companion's raw
// runtime.sessions row, where those flags are never populated for a Working
// session (setAgyBackgroundWait only edits Done/Idle rows). The raw row does
// carry the live Background task list, which is exactly the blocking evidence
// the Hub derives BackgroundWorking from (todoruntime.BackgroundRunning ->
// Session.BlockingBackground). Counting it here makes the allow cell reachable
// on the real registry row instead of only on hand-built projection rows.
func agyBackgroundHeld(row proto.Session) bool {
	return row.BackgroundWorking || row.BackgroundWaiting || row.BlockingBackgroundCount() > 0
}

func agyStopStatus(s string) turnfsm.StopStatus {
	switch s {
	case proto.StatusWorking:
		return turnfsm.StopStatusWorking
	case proto.StatusBlocked:
		return turnfsm.StopStatusBlocked
	case proto.StatusDone:
		return turnfsm.StopStatusDone
	case proto.StatusIdle:
		return turnfsm.StopStatusIdle
	default:
		return turnfsm.StopStatusOther
	}
}
