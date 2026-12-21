package taskworkspace

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

type Retention = assistantwire.WorkspaceRetention
type RetentionSetting = assistantwire.WorkspaceRetentionSetting
type ReclaimWindow = assistantwire.WorkspaceReclaimWindow
type MergeProof = repositorywire.WorkspaceMergeProof
type ReclaimClaim = repositorywire.WorkspaceReclaimClaim
type ReclaimRequest = repositorywire.WorkspaceReclaimRequest

const (
	RetentionOff          = assistantwire.WorkspaceRetentionOff
	RetentionImmediate    = assistantwire.WorkspaceRetentionImmediate
	RetentionSettingKey   = assistantwire.WorkspaceRetentionSettingKey
	MaxRetentionHours     = assistantwire.MaxWorkspaceRetentionHours
	ReclaimMethod         = "reclaim"
	ReclaimPreviewMethod  = "reclaim-preview"
	ReclaimSelectedMethod = "reclaim-selected"
)

func RetentionFromLegacy(hours *int) Retention {
	return assistantwire.WorkspaceRetentionFromLegacy(hours)
}

// ReclaimCandidate is a workspace revision tied to one completion.
type ReclaimCandidate struct {
	record   Record
	closedAt time.Time
}

func NewReclaimCandidate(record Record, closedAt time.Time) ReclaimCandidate {
	return ReclaimCandidate{record: record, closedAt: closedAt}
}

func (c ReclaimCandidate) Snapshot() (Record, time.Time) { return c.record, c.closedAt }

// StorageTask is the Manager's view of a receipt's workspace and task.
type StorageTask struct {
	record      *Record
	title       string
	closedAt    time.Time
	reopenEpoch int64
	merges      []MergeProof
}

func NewStorageTask(r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) StorageTask {
	return StorageTask{r, title, closedAt, reopenEpoch, merges}
}

func (s StorageTask) Snapshot() (r *Record, title string, closedAt time.Time, reopenEpoch int64, merges []MergeProof) {
	return s.record, s.title, s.closedAt, s.reopenEpoch, s.merges
}

// ClaimAttempt gives both claim modes their positive Node attempt number.
func ClaimAttempt(r Record) int64 {
	return max(r.ReclaimClaim.Attempt, -r.ReclaimClaim.Attempt)
}

// reclaimFailures belongs to one completion. Reopening and closing the task
// starts a new retry budget without changing the workspace lifecycle state.
type reclaimFailures struct {
	ClosedAt   time.Time `json:"closed_at"`
	Count      int       `json:"count"`
	DeadLetter bool      `json:"dead_letter,omitempty"`
}

const reclaimFailureLimit = 8

func (r Record) ReclaimPaused(closed time.Time) bool {
	f := r.ReclaimFailures
	return r.ReclaimClaim == nil && f != nil && f.ClosedAt.Equal(closed) && f.DeadLetter
}

// Keep the latest confirmed selection after settling its claim. The existing
// cleanup receipt records cumulative progress across separate selections.
type selectionReceipt struct {
	Attempt   int64                           `json:"attempt"`
	ClosedAt  time.Time                       `json:"closed_at"`
	StartedAt time.Time                       `json:"started_at"`
	Targets   []repositorywire.StorageTarget  `json:"targets"`
	Results   []repositorywire.StorageRemoval `json:"results,omitempty"`
}

// ApplyReclaimReply records skips for diagnosis. Only an acknowledged claim
// can release the fence and consume the automatic retry budget.
func (r *Record) ApplyReclaimReply(closed time.Time, reply Record) {
	r.ReclaimError = reply.Error
	if r.ReclaimClaim != nil && reply.ReclaimAttempt == ClaimAttempt(*r) &&
		reply.OperationID == r.OperationID && reply.NodeOperationID == r.OperationID && reply.WorkspaceID == r.WorkspaceID &&
		reply.InputDigest == r.InputDigest && reply.Plan.Digest == r.Plan.Digest {
		selected := r.ReclaimClaim.Attempt < 0
		r.State = string(r.ReclaimClaim.PriorState)
		if reply.Cleanup != nil {
			if err := ValidateCleanup(reply); err != nil {
				r.ReclaimError = Failure("result_mismatch", "reclaim", r.OperationID, "", r.Plan.RootPath)
			} else {
				r.Repositories, r.Cleanup = reply.Repositories, reply.Cleanup
				r.State = "cancelled"
				if reply.State == "removed" && reply.Cleanup.Removed {
					r.State = "removed"
				}
			}
		}
		if selected {
			r.LastSelection = &selectionReceipt{
				Attempt: reply.ReclaimAttempt, ClosedAt: closed, StartedAt: r.ReclaimClaim.StartedAt,
				Targets: r.ReclaimClaim.Selected, Results: reply.StorageRemovals,
			}
		}
		if reply.ReconciledAttempt == reply.ReclaimAttempt && reply.ReclaimAttempt > 0 &&
			reply.Launch == nil && len(reply.Uses) == 0 && r.OnlyLaunchUses() && ValidateCleanup(reply) == nil {
			r.Uses, r.Launch = []string{}, nil
			r.ReconciledAttempt = reply.ReclaimAttempt
		}
		r.NodeOperationID, r.ReclaimClaim = reply.NodeOperationID, nil
		r.Revision++
		if !selected || r.ReclaimError == nil {
			r.trackReclaimResult(closed)
		}
	}
}

// trackReclaimResult runs only for a matching Node acknowledgement. A
// temporary refusal or an unknown code must never disable future sweeps.
func (r *Record) trackReclaimResult(closed time.Time) {
	if r.ReclaimClaim != nil {
		return
	}
	if r.ReclaimError == nil || r.ReclaimError.Code == "reclaim_cancelled" {
		r.ReclaimFailures = nil
		return
	}
	switch r.ReclaimError.Code {
	case "worktree_dirty", "worktree_ignored_files", "worktree_index_unverified",
		"worktree_unmerged", "upstream_unverified", "workspace_drift",
		"identity_mismatch", "git_layout_mismatch", "cleanup_retained":
	case "inspection_failed":
		if r.ReclaimError.Reason == "timeout" || r.ReclaimError.Reason == "cancelled" {
			return
		}
	case "worktree_locked":
		if r.ReclaimError.Reason != "locked" {
			return
		}
	default:
		return
	}
	f := r.ReclaimFailures
	if f == nil || !f.ClosedAt.Equal(closed) {
		f = &reclaimFailures{ClosedAt: closed}
	}
	f.Count++
	f.DeadLetter = f.Count >= reclaimFailureLimit
	r.ReclaimFailures = f
}
