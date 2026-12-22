package prompts

import "time"

// SnapshotRecentPlan is a plan in this conversation that was recently started or dismissed: read live so back-to-back
// assistant turns immediately know the owner clicked Start or Dismiss without waiting for a slow snapshot refresh.
type SnapshotRecentPlan struct {
	Supervisors []string  `json:"-"` // Used only for disclosure checks.
	ID          string    // the plan's id (plan_xxx)
	State       string    // "started" or "dismissed"
	Resolution  string    // e.g. "covered" for auto-reconciled dismissed plans
	OwnerAction bool      // true when the owner tapped Start
	At          time.Time // when the plan transitioned, in the user's zone
	Titles      []string  // its tasks' titles (at most three)
	Tasks       int       // how many tasks it has
	TodoIDs     []string  // todo IDs created or reused when started
	LaunchState string    // brief launch state for started plans: "starting", "working", "queued", "failed", "done"
}
