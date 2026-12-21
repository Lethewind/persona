package managedworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type reclaimStore interface {
	ReclaimCandidates(context.Context, string, taskworkspace.ReclaimWindow) ([]taskworkspace.ReclaimCandidate, error)
	ClaimWorkspaceReclaim(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.ReclaimWindow) (*taskworkspace.Record, []taskworkspace.MergeProof, error)
	SaveWorkspaceReclaim(context.Context, taskworkspace.ReclaimCandidate, taskworkspace.Record) error
	TakeWorkspaceMergeProbes(context.Context, taskworkspace.ReclaimCandidate) ([]string, error)
}

// ReclaimWake coalesces task, PR and policy changes while a pass is running.
type ReclaimWake struct {
	once sync.Once
	wake chan struct{}
}

func (w *ReclaimWake) channel() chan struct{} {
	w.once.Do(func() { w.wake = make(chan struct{}, 1) })
	return w.wake
}

func (w *ReclaimWake) Notify() {
	select {
	case w.channel() <- struct{}{}:
	default:
	}
}

func (c Component) RunReclaim(ctx context.Context, wake *ReclaimWake, first time.Duration) {
	if _, ok := c.host.Store().(reclaimStore); ok {
		if _, err := c.retentionSetting(ctx, time.Now()); err != nil {
			c.host.Logf("workspace cleanup retention: %v", err)
		}
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake.channel():
		case <-timer.C:
		}
		c.ReclaimClosed(ctx, time.Now())
		timer.Reset(time.Hour)
	}
}

func (c Component) retentionSetting(ctx context.Context, now time.Time) (taskworkspace.RetentionSetting, error) {
	return readRetentionSetting(ctx, c.host.Store(), now)
}

func readRetentionSetting(ctx context.Context, st platform.Store, now time.Time) (taskworkspace.RetentionSetting, error) {
	var saved taskworkspace.RetentionSetting
	if st == nil {
		return saved, errors.New("workspace cleanup needs the Manager store")
	}
	if ok, err := st.Setting(ctx, taskworkspace.RetentionSettingKey, &saved); ok || err != nil || now.IsZero() {
		return saved, err
	}
	updater, ok := st.(interface {
		UpdateSetting(context.Context, string, func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error)
	})
	if !ok {
		return saved, errors.New("workspace cleanup cannot save its activation time")
	}
	raw, err := updater.UpdateSetting(ctx, taskworkspace.RetentionSettingKey, func(previous json.RawMessage) (json.RawMessage, error) {
		if previous != nil {
			return nil, nil
		}
		return json.Marshal(taskworkspace.RetentionSetting{Since: now.UTC()})
	})
	if err != nil {
		return saved, err
	}
	err = json.Unmarshal(raw, &saved)
	return saved, err
}

func (c Component) effectiveRetention(ctx context.Context, saved taskworkspace.RetentionSetting) taskworkspace.Retention {
	if saved.Override != "" {
		return saved.Override
	}
	return taskworkspace.RetentionFromLegacy(c.host.Hello(ctx).Assistant.ClosedWorktreeTTLHours)
}

func (c Component) Retention(ctx context.Context) taskworkspace.Retention {
	if c.host.Store() == nil {
		return c.effectiveRetention(ctx, taskworkspace.RetentionSetting{})
	}
	saved, err := c.retentionSetting(ctx, time.Time{})
	if err != nil {
		return ""
	}
	return c.effectiveRetention(ctx, saved)
}

// RetentionEdit prepares the retention row on the same store as the profile that will commit it.
// Unlike a reclaim pass it never writes the activation time separately.
func (c Component) RetentionEdit(ctx context.Context, st platform.Store, value taskworkspace.Retention, now time.Time) (taskworkspace.RetentionSetting, error) {
	saved, err := readRetentionSetting(ctx, st, time.Time{})
	if err != nil {
		return saved, err
	}
	if _, enabled := c.effectiveRetention(ctx, saved).Grace(); saved.Since.IsZero() || !enabled {
		saved.Since = now.UTC()
	}
	saved.Override = value
	return saved, nil
}

// ReclaimClosed is the only automatic sweep. Path-only worktrees have no
// Manager operation to claim. Older Managers can still use worktree.reclaim.
func (c Component) ReclaimClosed(ctx context.Context, now time.Time) {
	st, ok := c.host.Store().(reclaimStore)
	if !ok {
		return
	}
	saved, err := c.retentionSetting(ctx, now)
	if err != nil {
		c.host.Logf("workspace cleanup retention: %v", err)
		return
	}
	window := taskworkspace.ReclaimWindow{Setting: saved}
	if grace, enabled := c.effectiveRetention(ctx, saved).Grace(); enabled {
		window.Cutoff = now.Add(-grace)
	}
	candidates, err := st.ReclaimCandidates(ctx, c.host.ManagerIdentity(), window)
	if err != nil {
		c.host.Logf("closed workspace lookup: %v", err)
		return
	}
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return
		}
		if err := c.reclaimClosed(ctx, st, candidate, window, now); err != nil {
			r, _ := candidate.Snapshot()
			c.host.Logf("closed workspace %s retained: %v", r.OperationID, err)
		}
	}
}

func (c Component) reclaimClosed(ctx context.Context, st reclaimStore, candidate taskworkspace.ReclaimCandidate, window taskworkspace.ReclaimWindow, now time.Time) error {
	r, closedAt := candidate.Snapshot()
	if r.ReclaimClaim != nil && r.ReclaimClaim.Attempt < 0 {
		if now.Sub(r.ReclaimClaim.StartedAt) < 2*time.Minute || !c.storageNodeReachable(ctx, r.Plan.Source.MachineID) {
			return nil
		}
		_, err := c.finishSelectedStorage(ctx, st, candidate, nil, true)
		return err
	}
	abort := !window.Includes(closedAt)
	if abort && r.ReclaimClaim == nil {
		return nil
	}
	source := r.Plan.Source
	problem := func(code string) *taskworkspace.Problem {
		return taskworkspace.Failure(code, taskworkspace.ReclaimMethod, r.OperationID, "", r.Plan.RootPath)
	}
	skip := func(p *taskworkspace.Problem) error {
		return st.SaveWorkspaceReclaim(ctx, candidate, taskworkspace.Record{Error: p})
	}
	if device, ok := c.host.Device(ctx, source.MachineID); !ok || !device.Reachable {
		return skip(problem("node_unavailable"))
	}
	capability, err := c.Capabilities(ctx, source.MachineID, r.OperationID, r.Plan.RootPath)
	if err != nil || !capability.SafeReclaim || capability.Capability != taskworkspace.Capability {
		if err != nil {
			return skip(err.(*taskworkspace.Problem))
		}
		return skip(problem("unsupported"))
	}
	if r.ReclaimClaim == nil {
		if !r.OnlyLaunchUses() || c.host.TaskStartOnWay(source.TodoID) {
			return skip(problem("worktree_in_use"))
		}
		// Establish that the operation has a physical receipt before fencing
		// reopening. The actual safety checks happen during the removal RPC.
		seen, err := c.call(ctx, "inspect", r.Request())
		if err != nil {
			return skip(err.(*taskworkspace.Problem))
		}
		if seen.NodeOperationID != r.OperationID || seen.WorkspaceID != r.WorkspaceID || seen.InputDigest != r.InputDigest || seen.Plan.Digest != r.Plan.Digest {
			return skip(problem("identity_mismatch"))
		}
		if reader, ok := c.host.(interface {
			ObserveWorkspaceMerge(context.Context, string, string)
		}); ok {
			urls, err := st.TakeWorkspaceMergeProbes(ctx, candidate)
			if err != nil {
				return err
			}
			for _, url := range urls {
				reader.ObserveWorkspaceMerge(ctx, source.TodoID, url)
			}
		}
	}
	var merges []taskworkspace.MergeProof
	if !abort {
		if c.host.TaskStartOnWay(source.TodoID) {
			return skip(problem("worktree_in_use"))
		}
		claimed, evidence, err := st.ClaimWorkspaceReclaim(ctx, candidate, window)
		if err != nil {
			return err
		}
		r, merges = *claimed, evidence
		candidate = taskworkspace.NewReclaimCandidate(r, closedAt)
	}
	if r.ReclaimClaim == nil {
		return nil
	}
	req := r.Request()
	req.Reclaim = &taskworkspace.ReclaimRequest{Attempt: r.ReclaimClaim.Attempt, Abort: abort, Merges: merges, ReconcileLaunches: !abort}
	result, err := c.call(ctx, taskworkspace.ReclaimMethod, req)
	if err != nil {
		result.Error = err.(*taskworkspace.Problem)
	} else if result.ReclaimAttempt != req.Reclaim.Attempt && result.Error == nil {
		result.Error = problem("operation_unknown")
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return st.SaveWorkspaceReclaim(saveCtx, candidate, result)
}
