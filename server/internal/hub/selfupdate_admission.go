package hub

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Update admission and the Edge start/switch/rollback fences now live in hub/updateprogram/admission.go. The root
// keeps the *updater state transitions (the locked status snapshot and broadcasts) and the lowercase names the
// hub_edge call sites and tests use.

var errUpgradeRecovery = updateprogram.ErrUpgradeRecovery

func (client requestClient) incompatibility(minAppBuild, minClientProtocol int) (string, error) {
	return updateprogram.ClientIncompatibility(minAppBuild, minClientProtocol, updateprogram.BuildInfo{
		Platform: client.Platform, Build: client.Build,
		ClientProtocol: client.ClientProtocol, MinHubProtocol: client.MinHubProtocol,
	})
}

func installState(dir string) installupgrade.InstallState { return updateprogram.InstallState(dir) }

func matchesAttempt(status installupgrade.InstallStatus, p update.Pending) bool {
	return updateprogram.MatchesAttempt(status, p)
}

func loadAdoption(dir string) (update.Pending, bool) { return updateprogram.LoadAdoption(dir) }

func committedHubCandidate(dir string, status installupgrade.InstallStatus) (update.Pending, bool) {
	return updateprogram.CommittedHubCandidate(dir, status)
}

func matchesCutoverCandidate(status installupgrade.InstallStatus, p update.Pending) bool {
	return updateprogram.MatchesCutoverCandidate(status, p)
}

func unfinishedInstall(dir string) string { return updateprogram.UnfinishedInstall(dir) }

func admitEdgeStart(dir, binary string, build int64) (controlled bool, err error) {
	return updateprogram.AdmitEdgeStart(dir, binary, build)
}

func admitEdgeSwitch(ctx context.Context, dir string, m hubedge.Msg) error {
	return updateprogram.AdmitEdgeSwitch(ctx, dir, m)
}

func claimEdgeRollback(dir string, build int64, controlled bool) error {
	return updateprogram.ClaimEdgeRollback(dir, build, controlled)
}

// AdmitDirectSwitch protects an operator using a new CLI against an Edge started by an older build.
func AdmitDirectSwitch(ctx context.Context, binary string, allowClientIncompat bool) error {
	return updateprogram.AdmitDirectSwitch(ctx, binary, allowClientIncompat)
}

// admitUpdate is shared by scheduled, HTTP and final switch admission. Recovery details on disk are private. Only
// the phase and opaque IDs go into the update status.
func (u *updater) admitUpdate() error {
	status, err := installState(u.dir).Inspect()
	u.mu.Lock()
	old := u.upgradeStatus
	blocked := err != nil || status.Phase() != installupgrade.NoAttempt()
	var changed bool
	if blocked {
		attempt := &proto.HubUpgradeAttempt{Phase: proto.HubUpgradePhaseRecoveryBlocked, ID: proto.HubUpgradeAttemptID(status.AttemptID().String())}
		candidate := proto.HubUpgradeCandidateID(status.CandidateID().String())
		inFlight := err == nil && old != nil && old.Attempt != nil && old.Attempt.ID == attempt.ID &&
			((u.running && (status.Phase() == installupgrade.Prepared() || status.Phase() == installupgrade.Quiesced())) ||
				(old.Attempt.Phase == proto.HubUpgradePhaseConfirming && status.Phase() == installupgrade.Committed()))
		if inFlight {
			u.mu.Unlock()
			return errUpdateBusy
		}
		changed = old == nil || old.Attempt == nil || old.Attempt.Phase != attempt.Phase || old.Attempt.ID != attempt.ID || old.CandidateID != candidate
		if changed {
			u.setUpgradeStatusLocked(candidate, nil, attempt)
		}
	} else if old != nil && old.Attempt != nil && old.Attempt.Phase == proto.HubUpgradePhaseRecoveryBlocked {
		u.setUpgradeStatusLocked("", nil, nil)
		changed = true
	}
	u.mu.Unlock()
	if changed {
		u.broadcastStatus()
	}
	if blocked {
		return errUpgradeRecovery
	}
	return nil
}

func (u *updater) confirmControlled(p update.Pending) (func() error, error) {
	store := installState(u.dir)
	status, err := store.Inspect()
	if err != nil {
		return nil, err
	}
	if p.ControlledAttempt == "" && status.Phase() == installupgrade.NoAttempt() {
		return nil, nil
	}
	if status.Phase() != installupgrade.Committed() || !matchesCutoverCandidate(status, p) || p.ToBuild != u.h.build.Number {
		return nil, installupgrade.ErrInstallState
	}
	return func() error { return store.Resolve(status.AttemptID()) }, nil
}

func (u *updater) restorePrograms(p update.Pending) error {
	err := installState(u.dir).RollbackPrograms(p.ControlledAttempt, func() error { return update.RestoreAll(p) })
	if errors.Is(err, installupgrade.ErrInstallState) {
		if p.ControlledReady {
			u.clearControlledProgress()
		}
		_ = u.admitUpdate()
	}
	return err
}
