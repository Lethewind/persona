// Package dispatchlimit owns the single wording and advertised value of the per-conversation
// dispatched-task concurrency cap. The counting of active tasks stays in the assistant root
// package (it reads the A2A store and the caller's custody); this package holds the pure rule
// so the refusal text cannot drift between entry points and so a2a_sessions can advertise the
// same cap the enforcement uses.
//
//persona:layer library
package dispatchlimit

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/loadadmit"
)

// DefaultLimit is the cap used when the deployment configuration does not set
// agents.dispatch.max_active. It matches DispatchConfig.Limit in assistantwire.
const DefaultLimit = 3

// Surface identifiers select which tool guidance the refusal names. They are plain strings
// (not a named primitive type) so the package stays a pure library rule.
const (
	// SurfaceA2A is the a2a_send / Space surface. Its callers read their tasks with a2a_get
	// and list their dispatched agents with agents_list; dispatch_read is not among their tools.
	SurfaceA2A = "a2a"
	// SurfaceDispatch is the dispatch_start surface, whose callers have dispatch_read.
	SurfaceDispatch = "dispatch"
)

// Message builds the capacity refusal for active tasks against the configured limit. The text
// is the same one enforcement returned before the surfaces were split; only the tool guidance
// after the limit differs.
func Message(active, limit int, surface string) string {
	switch surface {
	case SurfaceDispatch:
		return fmt.Sprintf("%d tasks you dispatched are still working (the limit is %d): read them with dispatch_read and wait for one to stop; nothing was started", active, limit)
	default:
		return fmt.Sprintf("%d tasks you dispatched are still working (the limit is %d): check them with a2a_get or agents_list and wait for one to stop; nothing was started", active, limit)
	}
}

// Advertised returns the cap value to publish in a2a_sessions: a non-positive configured value
// means the default applies.
func Advertised(configured int) int {
	if configured <= 0 {
		return DefaultLimit
	}
	return configured
}

// AdvertisedHeadroom resolves the per-conversation dispatch cap from the configured floor and the
// fleet's total new admission slots. The second result is the published basis: "configured" while
// the floor binds and "fleet_headroom" once spare capacity raises the cap.
func AdvertisedHeadroom(configured, fleetFreeSlots int) (int, string) {
	limit, basis := loadadmit.DispatchLimit(configured, fleetFreeSlots)
	return limit, basis
}

// BasisConfigured and BasisFleetHeadroom are the advertised dispatch_limit_basis values.
const (
	BasisConfigured    = loadadmit.BasisConfigured
	BasisFleetHeadroom = loadadmit.BasisFleetHeadroom
)

// A2AStatus maps an A2A task state and disconnect flag into the human status label shown by dispatch_read.
func A2AStatus(state string, disconnected, terminal bool) string {
	if disconnected && !terminal {
		return "computer offline"
	}
	switch state {
	case "submitted", "working":
		return "working"
	case "input_required":
		return "waiting for your input"
	case "auth_required":
		return "waiting for the user"
	case "completed":
		return "stopped"
	default:
		return state
	}
}

// A2AResult formats a dispatched A2A task summary with optional unconfirmed-start and latest status notes.
func A2AResult(taskID, state, firstDelivery, latestStatus, head string) string {
	if state == "submitted" && firstDelivery == "uncertain" {
		head += " The start or first message is awaiting confirmation."
	}
	if latestStatus != "" {
		head += "\n\n" + latestStatus
	}
	return fmt.Sprintf("%s\n\nA2A task %s.", head, taskID)
}
