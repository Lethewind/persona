package extmgr

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Backup before an automatic upgrade (docs/extensions/extensions.md "Auto-upgrade", "Backup before an upgrade"): before
// the hub upgrades a market extension by itself it asks the installed program to get ready (upgrade.prepare, when its
// manifest says so), stops it and snapshots its data directory (Registry.BackupData, the newest three kept). When the
// new version then does not come up, or fails its upgrade.health, watchUpgrade stops it, puts the snapshot back and
// rolls the package back: the old version starts on the data it left. A snapshot that fails stops the upgrade only
// when either version's manifest says upgrade.backup "required"; otherwise the upgrade goes ahead without one.

const (
	// upgradePrepareWithin and upgradeHealthWithin bound the two calls to the extension's program.
	upgradePrepareWithin = 2 * time.Minute
	upgradeHealthWithin  = 30 * time.Second
)

// pendingBackup is the snapshot an automatic upgrade of one extension took, held until watchUpgrade knows whether the
// new version stays.
type pendingBackup struct {
	from, to string
	backup   string // the archive, "" when there was no data directory
	restore  bool   // an automatic rollback is about to commit
}

// restoreFailure is the last data-directory restore error for a storage key,
// recorded by the runtime reconciliation that performs the restore before the
// old program starts. watchUpgrade consumes it to make the rollback verdict
// honest.
type restoreFailure struct {
	to  string
	err error
}

// pendingBackups are the snapshots held for a rollback, by storage key.
type pendingBackups struct {
	mu       sync.Mutex
	m        map[string]pendingBackup
	failures map[string]restoreFailure
}

func (b *pendingBackups) hold(key string, p pendingBackup) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]pendingBackup{}
	}
	b.m[key] = p
}

// take hands back (and lets go of) the snapshot held for key's upgrade to version to.
func (b *pendingBackups) take(key, to string, restore bool) (pendingBackup, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.m[key]
	if !ok || p.to != to || p.restore != restore {
		return pendingBackup{}, false
	}
	delete(b.m, key)
	return p, true
}

func (b *pendingBackups) restoring(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.m[key].restore
}

func (b *pendingBackups) drop(key, to string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if to != "" {
		if p, ok := b.m[key]; !ok || p.to != to {
			return
		}
	}
	delete(b.m, key)
}

// recordRestoreFailure remembers a data-directory restore failure for key's
// rolled-back version so watchUpgrade can report the rollback as not fully
// successful and pause automatic attempts on the slot.
func (b *pendingBackups) recordRestoreFailure(key, to string, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.failures == nil {
		b.failures = map[string]restoreFailure{}
	}
	b.failures[key] = restoreFailure{to: to, err: err}
}

// takeRestoreFailure returns and clears a recorded restore failure for key/to.
func (b *pendingBackups) takeRestoreFailure(key, to string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	f, ok := b.failures[key]
	if !ok || f.to != to {
		return nil
	}
	delete(b.failures, key)
	return f.err
}

// clearRestoreFailure drops a stale restore failure for the version that was
// just restored successfully (or for an explicit retry).
func (b *pendingBackups) clearRestoreFailure(key, to string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if f, ok := b.failures[key]; ok && (to == "" || f.to == to) {
		delete(b.failures, key)
	}
}

// backupBeforeUpgrade gets extension p ready for its automatic upgrade to next (version to): upgrade.prepare when p
// declares it, then its program stopped and its data snapshot. On an error the upgrade must not go ahead, and p's
// program runs again. On success the program stays stopped (the upgrade starts the new one): the caller runs
// restartAfterUpgradeFailed when the upgrade fails after all.
func (ps *extensions) backupBeforeUpgrade(ctx context.Context, p *extension.Extension, next *extension.Manifest, to string) error {
	id, key, from := p.Record.ID, p.Record.StorageKey(), p.Record.Version
	hp := ps.runtimeAt(id)
	if p.Manifest.UpgradePrepare() {
		if hp == nil || hp.proc == nil {
			return i18n.Err("hub-extension_autoupgrade.prepare_failed", i18n.Args{"why": i18n.T(i18n.From(ctx), "hub-extension_autoupgrade.not_running")})
		}
		cctx, cancel := context.WithTimeout(ctx, upgradePrepareWithin)
		params := extwire.UpgradePrepareParams{From: from, To: to, DataDir: ps.reg.DataDir(id)}
		out, err := buswire.Call(cctx, hp.proc, extwire.UpgradePrepareMethod, params)
		cancel()
		if err == nil && out.Rejected() {
			err = errors.New(out.Detail)
		}
		if err != nil {
			ps.logf("plugin %s: upgrade.prepare for %s: %v (not upgraded)", id, to, err)
			return i18n.Err("hub-extension_autoupgrade.prepare_failed", i18n.Args{"why": err.Error()})
		}
	}
	unlock := ps.lockRuntime(id)
	if ps.runtimeAt(id) != hp || !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
		unlock()
		return extension.ErrSettingsMoved
	}
	if hp != nil {
		hp.stop() // nothing writes its data while it is copied
	}
	path, files, err := ps.reg.BackupData(id, from)
	unlock()
	if err != nil {
		if p.Manifest.BackupRequired() || next.BackupRequired() {
			ps.logf("plugin %s: backing up its data before %s: %v (not upgraded: it requires a backup)", id, to, err)
			ps.apply(ps.storageRuntimeContext(), id)
			return i18n.Err("hub-extension_autoupgrade.backup_failed", i18n.Args{"why": err.Error()})
		}
		ps.logf("plugin %s: backing up its data before %s: %v (upgraded without a backup)", id, to, err)
		return nil
	}
	if path != "" {
		ps.logf("plugin %s: its data (%d files) backed up to %s before upgrading to %s", id, files, path, to)
	}
	ps.upgradeBackups.hold(key, pendingBackup{from: from, to: to, backup: path})
	return nil
}

// restartAfterUpgradeFailed lets go of the snapshot taken for an upgrade of id that did not happen, and runs the
// installed version again (backupBeforeUpgrade stopped it).
func (ps *extensions) restartAfterUpgradeFailed(id string) {
	ps.upgradeBackups.drop(ps.reg.StorageKeyOf(id), "")
	ps.apply(ps.storageRuntimeContext(), id)
}

// upgradeHealth asks the new version's program whether it works (upgrade.health), "" when it does; why not otherwise.
func (ps *extensions) upgradeHealth(ctx context.Context, id string, hp *hubExtension) string {
	cctx, cancel := context.WithTimeout(ctx, upgradeHealthWithin)
	defer cancel()
	out, err := buswire.Call(cctx, hp.proc, extwire.UpgradeHealthMethod, buswire.None{})
	switch {
	case err != nil:
		return err.Error()
	case out.Rejected():
		if out.Detail == "" {
			return "upgrade.health: not ok"
		}
		return out.Detail
	}
	return ""
}

// rollBackUpgrade commits the rollback of the watched version. Its registry
// callback restores data before starting the previous runtime, once the
// package rollback has succeeded. The verdict distinguishes a committed
// rollback whose data restore failed from a failed rollback commit.
func (ps *extensions) rollBackUpgrade(ctx context.Context, p *extension.Extension, hp *hubExtension, backup *pendingBackup, why string) (int, string) {
	id, key, to := p.Record.ID, p.Record.StorageKey(), p.Record.Version
	ps.packageMu.Lock()
	defer ps.packageMu.Unlock()
	unlock := ps.lockRuntime(id)
	if ctx.Err() != nil || ps.runtimeAt(id) != hp || !sameExtensionRevision(ps.reg.SnapshotExact(id), p) {
		unlock()
		return watchSuperseded, ""
	}
	if backup != nil {
		held := *backup
		held.restore = true
		ps.upgradeBackups.hold(key, held)
	}
	unlock()
	ps.logf("plugin %s: version %s did not pass its startup checks (%s): rolling back", id, to, why)
	_, err := ps.reg.Rollback(ctx, id, "hub")
	ps.upgradeBackups.drop(key, to)
	if err != nil {
		ps.logf("plugin %s: rollback: %v", id, err)
		ps.apply(ps.storageRuntimeContext(), id)
		return watchRollbackFailed, err.Error()
	}
	// The rollback's change hook reconciles the old runtime. It restores the
	// snapshot before starting that program; retrieve the restore result here.
	if rerr := ps.upgradeBackups.takeRestoreFailure(key, to); rerr != nil {
		return watchRestoreFailed, rerr.Error()
	}
	return watchRolledBack, why
}

// restoreUpgradeBackup puts the snapshot back before the old program starts.
// It returns the error so the caller can keep the failure diagnostic instead
// of logging only and launching on the new version's data.
func (ps *extensions) restoreUpgradeBackup(id string, held pendingBackup) error {
	if err := ps.reg.RestoreData(id, held.backup); err != nil {
		ps.logf("plugin %s: putting back its data from before %s: %v (its data stays as %s left it)", id, held.to, err, held.to)
		ps.upgradeBackups.recordRestoreFailure(ps.reg.StorageKeyOf(id), held.to, err)
		return err
	}
	ps.upgradeBackups.clearRestoreFailure(ps.reg.StorageKeyOf(id), held.to)
	ps.logf("plugin %s: its data is back as %s left it", id, held.from)
	return nil
}
