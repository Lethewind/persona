package taskworkspace

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// CanReplaceCleanContinuation reports whether an inspected workspace head old
// with Node observation observed is eligible for guarded clean continuation
// replacement. A stale launch_* lease whose Node Launch receipt is already nil
// is eligible so ReleaseStoppedUses can reclaim it before replacement; any
// non-launch use keeps the workspace pinned.
func CanReplaceCleanContinuation(old, observed *Record) bool {
	if old == nil || observed == nil {
		return false
	}
	if old.State != "ready" && old.State != "cancelled" {
		return false
	}
	if observed.State != old.State || observed.Error != nil || old.Cleanup != nil || observed.Cleanup != nil {
		return false
	}
	if observed.Launch != nil {
		if len(old.Uses) == 0 {
			return false
		}
	} else if slices.ContainsFunc(old.Uses, func(use string) bool { return !strings.HasPrefix(use, "launch_") }) {
		return false
	}
	for _, repo := range observed.Repositories {
		if repo.State != "ready" || repo.Dirty || repo.Removed || repo.Error != nil {
			return false
		}
	}
	return true
}

// OnlyLaunchUses allows a closed task to fence a reconciliation attempt.
// The Node still has to verify each actual session under its receipt lock.
func (r Record) OnlyLaunchUses() bool {
	for _, use := range r.Uses {
		if !strings.HasPrefix(use, "launch_") || use == "launch_" || !workspacenaming.ValidOperationID(use) {
			return false
		}
	}
	return r.Launch == nil || slices.Contains(r.Uses, r.Launch.UseID)
}

// ReleaseStoppedUses inspects and releases stopped, superseded, or unstarted
// launch_* leases on r while preserving active leases and failing closed when
// observations are unavailable or a concurrent start is in flight. When r.Uses
// mixes active and stale launch_* entries, stale entries are reclaimed without
// disturbing active leases and the first blocking error is returned.
func ReleaseStoppedUses(
	ctx context.Context,
	r *Record,
	keep string,
	noConcurrentStart bool,
	inspect func(context.Context) (*Record, error),
	release func(context.Context, string) error,
	formatOwner func(use, launchID string, err error) error,
) error {
	var firstErr error
	for _, use := range r.Uses {
		if use == keep || !strings.HasPrefix(use, "launch_") {
			continue
		}
		if !noConcurrentStart {
			return Failure("worktree_in_use", "release", r.OperationID, "", r.Plan.RootPath)
		}
		// Only release a positively identified stopped session, or a stale lease with no in-flight start.
		obs, err := inspect(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		// A checkout's Git drift says nothing about its launch. Release still
		// requires the Node to prove that the exact launch is stopped.
		if obs == nil || obs.Error != nil && obs.Error.Code != "workspace_drift" || obs.OperationID != r.OperationID ||
			obs.NodeOperationID != r.OperationID || obs.WorkspaceID != r.WorkspaceID || obs.InputDigest != r.InputDigest || obs.Plan.Digest != r.Plan.Digest {
			if firstErr == nil {
				firstErr = Failure("operation_unknown", "release", r.OperationID, "", r.Plan.RootPath)
			}
			continue
		}
		// A confirmed cancellation, a Node receipt with no Launch and no in-flight start,
		// or a Node receipt owned by a different launch use cannot dispatch this use.
		unstarted := obs.Launch == nil
		superseded := obs.Launch != nil && obs.Launch.UseID != use
		launchID := ""
		if obs.Launch != nil {
			launchID = obs.Launch.SessionID
			if launchID == "" {
				launchID = obs.Launch.ExpectedSessionID
			}
		}
		if !unstarted && !superseded && (obs.Launch == nil || obs.Launch.UseID != use || launchID == "") {
			if firstErr == nil {
				firstErr = FailureReason("worktree_in_use", "release", r.OperationID, "", r.Plan.RootPath,
					fmt.Errorf("workspace %s still has active launch use %s", r.Plan.RootPath, use))
			}
			continue
		}
		if err = release(ctx, use); err != nil {
			if firstErr == nil {
				ownerID := ""
				if obs.Launch != nil && obs.Launch.UseID == use {
					ownerID = launchID
				}
				firstErr = formatOwner(use, ownerID, err)
			}
		}
	}
	return firstErr
}
