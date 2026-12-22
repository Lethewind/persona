package hub

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/operations/backup"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

var hubCutoverRegistry, hubCutoverPolicy = installupgrade.HubMigrationRegistry, installupgrade.PublishedHubPolicy
var hubCutoverCompatibility = db.CurrentCompatibility

var publishedManagerPredecessor func() int64 // optional handover fixture
var managerPredecessor = sync.OnceValues(func() (int64, error) {
	return installupgrade.ManagerPredecessor(installupgrade.PublishedHubPolicy())
})

// The Hub restarts its child or service-bound Manager during a controlled switch. Its authenticated
// hello comes after the Manager opens its stores, even when it has no Nodes to reconnect.
func (h *Hub) builtinManagerReady(version string) bool {
	if !h.cfg.Assistant.StartsBuiltin() && !h.cfg.Assistant.ServiceBound() {
		return true
	}
	h.bus.mu.Lock()
	defer h.bus.mu.Unlock()
	c := h.bus.current[busAssistant]
	return c != nil && c.presence.Version == version
}

func (u *updater) loadStartupConfig() (*Config, error) {
	if u.controlledBoot != nil {
		return runningHubConfig()
	}
	return LoadConfig()
}

func (u *updater) prepareControlled(p *update.Pending, plan installupgrade.CutoverPlan) error {
	state := installState(u.dir)
	candidate := installupgrade.NewCandidateID()
	previous := []string{p.Prev}
	for _, program := range p.Programs {
		if program.Prev != "" {
			previous = append(previous, program.Prev)
		}
	}
	intent, err := installupgrade.NewSwitchIntent(candidate, state.BackupPath(candidate, time.Now()), plan.Parts(), previous)
	if err != nil {
		return err
	}
	intent = intent.WithCutover(plan, p.ToBuild)
	id, err := state.BeginCutover(intent, func(id installupgrade.AttemptID) error {
		p.ControlledAttempt = id.String()
		if p.Development != nil {
			path := update.DevelopmentAdoptionPath(u.dir)
			if err := update.Save(path, p); err != nil {
				return err
			}
			if err := secretkey.SyncDir(filepath.Dir(path)); err != nil {
				return err
			}
		}
		if err := update.Save(update.PendingPath(u.dir), p); err != nil {
			return err
		}
		return secretkey.SyncDir(u.dir)
	})
	if err != nil {
		if p.ControlledAttempt != "" {
			status, inspectErr := state.Inspect()
			if inspectErr == nil && status.Phase() == installupgrade.NoAttempt() {
				u.clearFailedControlled()
				update.ClearDevelopmentAdoption(u.dir, *p)
			}
			return errors.Join(err, inspectErr)
		}
		return err
	}
	u.controlledProgress(candidate, id, proto.HubUpgradePhaseBackingUp, new(0))
	return nil
}

func (u *updater) switchControlled(p update.Pending) error {
	// The initiating HTTP handler may still hold a writer turn. The installer has its own lifetime, including
	// after the Edge releases the old slot and closes that HTTP connection.
	ctx := context.Background()
	u.cutoverShutdown.Store(&p)
	if u.h.slot != nil {
		err := u.h.slot.SwitchControlled(ctx, p.RunPath(), p.ToBuild, !u.forceRequested())
		if err != nil {
			u.cutoverShutdown.Store(nil)
		}
		return err
	}
	if u.requestCutoverStop == nil {
		u.cutoverShutdown.Store(nil)
		return errors.New("controlled update needs a running Hub to stop")
	}
	if err := u.startWatch(p.Prev, update.PendingPath(u.dir)); err != nil {
		u.cutoverShutdown.Store(nil)
		return err
	}
	if !u.forceRequested() && u.h.verifyIdleRoster(true) != nil {
		u.cutoverShutdown.Store(nil)
		return errUpdateBusy
	}
	u.requestCutoverStop()
	return nil
}

// finishControlledShutdown runs after the previous Hub's last DB writes and pool close. The standby can
// read its configuration beforehand, but the durable writer acknowledgement is required before any dump.
func (u *updater) finishControlledShutdown(p update.Pending, stopped error) error {
	id, err := installupgrade.ParseAttemptID(p.ControlledAttempt)
	if err == nil {
		err = stopped
	}
	if err == nil {
		err = installState(u.dir).MarkQuiesced(id)
	}
	if u.h.slot != nil {
		return err // the Edge waits for process exit before activating the candidate
	}
	if err == nil {
		err = u.exec(p.RunPath())
		if err == nil {
			return nil
		}
	}
	return errors.Join(err, u.rollback(p, su(u.h.userLang(), "reason_went_back")))
}

func (u *updater) finishPreCutoverRollback(p update.Pending) error {
	if err := u.restorePrograms(p); err != nil {
		return err
	}
	u.markRolledBack(p, su(u.h.userLang(), "reason_went_back"))
	update.ClearDevelopmentAdoption(u.dir, p)
	return nil
}

func (u *updater) failedControlledStart(p update.Pending, cause error) error {
	state, err := installState(u.dir).Inspect()
	if err == nil && matchesAttempt(state, p) && (state.Phase() == installupgrade.Prepared() || state.Phase() == installupgrade.Quiesced()) {
		return errors.Join(cause, u.rollback(p, su(u.h.userLang(), "reason_went_back")))
	}
	return errors.Join(installupgrade.ErrInstallState, cause, err)
}

func (u *updater) executeControlled(ctx context.Context, p update.Pending) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, hubedge.ControlledActivateWait-installupgrade.CutoverStartupReserve)
	defer cancel()
	state := installState(u.dir).InLanguage(u.h.userLang())
	status, err := state.Inspect()
	if err != nil {
		return nil, err
	}
	if !matchesAttempt(status, p) || status.Phase() != installupgrade.Quiesced() {
		return nil, errors.New("previous Hub did not confirm that its database writers stopped")
	}
	if u.h.cfg.Assistant.ServiceBound() {
		stopCtx, stop := context.WithTimeout(ctx, developmentQuiesceWait)
		err := state.WaitBuiltinStopped(stopCtx)
		stop()
		if err != nil {
			return nil, fmt.Errorf("stop the built-in manager before backing up: %w", err)
		}
	}
	cfg := u.h.cfg
	builtin := cfg.Assistant.StartsBuiltin() || cfg.Assistant.ServiceBound() || slices.Contains(status.Intent().Cutover().Parts(), "manager")
	archive, err := backup.NewHubControlledBackup(cfg.dir, p.FromVersion, p.ToVersion, builtin, u.h.userLang())
	if err != nil {
		return nil, err
	}
	parts := []string{db.HubMigrationTrack().String()}
	if builtin {
		parts = append(parts, db.ManagerMigrationTrack().String())
	}
	var targets []backup.Target
	for _, part := range parts {
		target, err := controlledDatabaseTarget(cfg, part)
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	// There are no HTTP listeners during the stopped backup. Replay the safe progress after loading the old
	// Hub's event log, so clients that were disconnected can see the completed backup and the new phase.
	var progress []int
	programs := append([]update.Swapped{{Target: p.Target, Prev: p.Prev}}, p.Programs...)
	err = state.ExecuteCutover(ctx, status.AttemptID(), hubCutoverRegistry(), hubCutoverPolicy, hubCutoverCompatibility, targets, archive, programs, func(percent int) {
		progress = append(progress, percent)
	}, nil, u.h.logf)
	if err != nil {
		return nil, err
	}
	candidate, attempt := status.CandidateID(), status.AttemptID()
	return func() {
		for _, percent := range progress {
			u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseBackingUp, &percent)
		}
		u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseSwitching, nil)
		u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseMayCommit, nil)
		u.controlledProgress(candidate, attempt, proto.HubUpgradePhaseConfirming, nil)
	}, nil
}

func (u *updater) controlledProgress(candidate installupgrade.CandidateID, id installupgrade.AttemptID, phase proto.HubUpgradePhase, percent *int) {
	u.mu.Lock()
	var checks []proto.HubUpgradeCheck
	if u.upgradeStatus != nil {
		checks = u.upgradeStatus.Checks
	}
	u.setUpgradeStatusLocked(proto.HubUpgradeCandidateID(candidate.String()), checks,
		&proto.HubUpgradeAttempt{ID: proto.HubUpgradeAttemptID(id.String()), Phase: phase, Percent: percent})
	u.mu.Unlock()
	u.broadcastStatus()
}

func (u *updater) clearControlledProgress() {
	u.mu.Lock()
	u.setUpgradeStatusLocked("", nil, nil)
	u.mu.Unlock()
}

func (u *updater) clearFailedControlled() {
	if err := os.Remove(update.PendingPath(u.dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		u.h.logf("update: remove pending controlled marker: %v", err)
	} else if err := secretkey.SyncDir(u.dir); err != nil {
		u.h.logf("update: sync removal of the controlled marker: %v", err)
	}
	u.clearControlledProgress()
}
