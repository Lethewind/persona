package extmgr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// autoHandoffHub builds a test Manager with the store-backed registry and the
// standard fixture built-in registered with the automatic handoff policy.
// marketHub already started the manager against an empty standard set; the
// helper replaces the registry with one carrying the fixture and starts its
// runtime. Load always runs. With persist true (the default) the helper makes
// the first owner switch so the fixture has a real finalized row; false keeps
// the fresh memory-only slot.
func autoHandoffHub(t *testing.T, auto bool, persist ...bool) (*Manager, string, *extension.Registry, *extensionStore) {
	t.Helper()
	h, phone, _ := marketHub(t)
	// The standard fixture declares storage keys; its program requires the
	// same in-memory storage adapter the lifecycle tests use.
	initial, err := json.Marshal(storage.NewState())
	if err != nil {
		t.Fatal(err)
	}
	mem := &storageMemory{data: initial}
	store := &standardStore{&marketTestStore{newExtensionStore()}, mem}
	h.store = store
	h.opts.Store = store
	storeBase := store.marketTestStore.extensionStore
	h.SyncModules(moduleswitch.Set{}) // the fixture module is not the harness's default-off set
	reg := extension.NewRegistry(h.extensions.root, h.store.(extension.Store), nil, h.build.Number)
	reg.PlanGuard = h.guardExtensionPlan
	reg.OnChange = h.extensions.changed
	h.extensions.mu.Lock()
	h.extensions.reg = reg
	h.extensions.mu.Unlock()
	desc := standardFixture()
	desc.AutoHandoff = auto
	if err := h.addStandardBuiltin(reg, desc); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := reg.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if len(persist) == 0 || persist[0] {
		// A fresh standard built-in writes no default row; an owner switch is the first valid modification.
		if err := reg.SetEnabled(ctx, standardID, false, "test"); err != nil {
			t.Fatal(err)
		}
		if err := reg.SetEnabled(ctx, standardID, true, "test"); err != nil {
			t.Fatal(err)
		}
	}
	h.startExtensions(ctx)
	return h, phone, reg, storeBase
}

// settingsForTest reads the persisted upgrade settings through the same load
// path the loop uses.
func (u *extensionUpgrades) settingsForTest(ctx context.Context) (extensionUpgradeSettings, error) {
	if err := u.load(ctx); err != nil {
		return extensionUpgradeSettings{}, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.settings.clone(), nil
}

// publishFixtureMarket stages dir as the official signed market and returns
// its market id and the resolved record/entry.
func publishFixtureMarket(t *testing.T, h *Manager, phone, dir string) (string, extension.MarketRecord, *extension.MarketEntry) {
	t.Helper()
	mid := stageOfficialVoice(t, h, phone, dir)
	rec, entry, err := h.marketEntry(mid, standardID)
	if err != nil {
		t.Fatal(err)
	}
	return mid, rec, entry
}

// fixtureMarketDir writes a publishable official package of version v whose
// program re-enters this test binary as the run-fixture built-in program.
func fixtureMarketDir(t *testing.T, v string) string {
	t.Helper()
	dir := t.TempDir()
	manifest := strings.ReplaceAll(string(standardFixture().Manifest), "1.0.0", v)
	manifest = strings.ReplaceAll(manifest, `"on_call"`, `"on_startup"`)
	if err := os.WriteFile(filepath.Join(dir, extension.ManifestFile), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellQuote(selfExecutable()) + " run-fixture " + v + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "fixture"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// ---- Group 1: zero silent install ----

func TestAutoHandoffZeroSilentInstall(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name     string
		auto     bool
		persist  bool
		setup    func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore)
		eligible bool
	}{
		{name: "opt out", auto: false, persist: true, eligible: false},
		{name: "fresh memory-only registration has no persisted row", auto: true, persist: false, eligible: false,
			setup: func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore) {
				store.mu.Lock()
				delete(store.rows, standardID)
				store.mu.Unlock()
			}},
		{name: "disabled row", auto: true, persist: true,
			setup: func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore) {
				if err := reg.SetEnabled(ctx, standardID, false, "test"); err != nil {
					t.Fatal(err)
				}
			}, eligible: false},
		{name: "uninstalled shell", auto: true, persist: true,
			setup: func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore) {
				// An uninstalled shell persists InstalledAt with UpdatedAt zero.
				store.mu.Lock()
				row := store.rows[standardID]
				row.UpdatedAt = time.Time{}
				store.rows[standardID] = row
				store.mu.Unlock()
			}, eligible: false},
		{name: "module switch off", auto: true, persist: true,
			setup: func(t *testing.T, h *Manager, reg *extension.Registry, store *extensionStore) {
				// HoldModule is keyed by the extension/module identity the
				// eligibility predicate reads; production standard extensions
				// use the same id for both.
				reg.HoldModule(standardID, true)
			}, eligible: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, phone, reg, store := autoHandoffHub(t, tc.auto, tc.persist)
			if tc.setup != nil {
				tc.setup(t, h, reg, store)
			}
			if tc.name != "module switch off" {
				if p := reg.SnapshotExact(standardID); p != nil {
					if got := h.autoHandoffEligible(p); got != tc.eligible {
						t.Fatalf("eligibility = %v, want %v", got, tc.eligible)
					}
				}
			}
			dir := fixtureMarketDir(t, "9.9.9")
			publishFixtureMarket(t, h, phone, dir)
			u := h.extensionUpgrades()
			u.upgrade(ctx)
			if got := reg.SnapshotExact(standardID); got != nil && got.Record.Source == extension.SourceInstalled {
				t.Fatalf("automatic loop created a market install from an ineligible slot: %+v", got.Record)
			}
			if rows := store.rows[standardID]; rows.Source == extension.SourceInstalled {
				t.Fatalf("persisted row became market-installed: %+v", rows)
			}
		})
	}
}

// A genuinely eligible enabled row is accepted by the predicate.
func TestAutoHandoffEligiblePersistedRow(t *testing.T) {
	h, _, _, _ := autoHandoffHub(t, true)
	p := h.extensions.reg.SnapshotExact(standardID)
	if !h.autoHandoffEligible(p) {
		t.Fatalf("persisted enabled finalized row should be eligible: %+v", p.Record)
	}
}

// ---- Group 3: version semantics ----

func TestAutoHandoffFirstHandoffSkipsVersionOrdering(t *testing.T) {
	h, phone, reg, _ := autoHandoffHub(t, true)
	dir := fixtureMarketDir(t, "0.9.0")
	mid, _, _ := publishFixtureMarket(t, h, phone, dir)
	u := h.extensionUpgrades()
	p := reg.SnapshotExact(standardID)
	up, _, _, ok := u.candidateIn(p, "en")
	if !ok {
		t.Fatal("lower/equal market release must still be a first-handoff candidate")
	}
	if up.To != "0.9.0" || up.State != upgradeAvailable {
		t.Fatalf("candidate = %+v (mid %s)", up, mid)
	}

	// After cutover the same row follows ordinary SemVer ordering: 0.9.0 is not newer.
	row := p.Record
	row.Source = extension.SourceInstalled
	row.BuiltinPredecessor = true
	row.Origin = "market:" + mid + "/" + standardID
	row.Version = "2.0.0"
	row.MarketKey = "key"
	cut := &extension.Extension{Record: row, Full: p.Full, Manifest: p.Manifest}
	if _, _, _, ok := u.candidateIn(cut, "en"); ok {
		t.Fatal("post-cutover downgrade must not be a candidate")
	}
}

// ---- Groups 2/3 end-to-end: real subprocess handoff, skip and retry ----

func TestAutoHandoffFullCyclePersistenceAndRetry(t *testing.T) {
	ctx := t.Context()
	h, phone, reg, _ := autoHandoffHub(t, true)
	h.startExtensions(ctx)
	// The fixture is activation_events=on_call, so its process exists in the
	// stopped state until a call holds it; the market successor is rewritten to
	// on_startup and comes up running.
	waitLong(t, "builtin fixture runtime created", func() bool {
		hp := h.extensions.get(standardID)
		return hp != nil && hp.proc != nil
	})

	dir := fixtureMarketDir(t, "2.0.0")
	mid, _, _ := publishFixtureMarket(t, h, phone, dir)
	u := h.extensionUpgrades()
	u.upgrade(ctx)

	waitLong(t, "market handoff committed", func() bool {
		p := reg.SnapshotExact(standardID)
		return p != nil && p.Record.Source == extension.SourceInstalled && p.Record.Version == "2.0.0"
	})
	waitLong(t, "market package running and note upgraded", func() bool {
		p := reg.SnapshotExact(standardID)
		return p != nil && h.extensions.view(ctx, p).Status == "running"
	})
	if cur := reg.SnapshotExact(standardID); !cur.Record.BuiltinPredecessor || cur.Record.StorageKey() != standardID ||
		cur.Record.InstalledAt.IsZero() || !cur.Record.Enabled {
		t.Fatalf("handoff identity/state wrong: %+v", cur.Record)
	}
	waitLong(t, "upgraded note persisted", func() bool {
		s, err := u.settingsForTest(ctx)
		return err == nil && s.Last[standardID].Kind == "upgraded"
	})

	// An automatic rollback performs the registry rollback (back to the
	// compiled built-in) and then records the verdict; the withdrawn version
	// is skipped, and the skip survives a fresh settings load.
	key := reg.SnapshotExact(standardID).Record.StorageKey()
	if _, err := reg.Rollback(ctx, standardID, "hub"); err != nil {
		t.Fatalf("rollback after handoff: %v", err)
	}
	u.watched(ctx, standardID, "2.0.0", "2.0.0", watchRolledBack, "startup failed")
	s, err := u.settingsForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Skipped[key] != "2.0.0" || s.SkippedBy[key] != "" {
		t.Fatalf("skip not persisted: %+v", s.Skipped)
	}
	u2 := h.extensionUpgrades()
	u2.loaded = false
	if err := u2.load(ctx); err != nil {
		t.Fatal(err)
	}
	up, _, _, ok := u2.candidateIn(reg.SnapshotExact(standardID), "en")
	if !ok || up.State != upgradeSkipped || up.To != "2.0.0" {
		t.Fatalf("skipped version must persist across reload: %+v ok=%v", up, ok)
	}

	// The user's own rollback records the distinct reason.
	u.rolledBackByUser(ctx, standardID, "2.0.0")
	u3 := h.extensionUpgrades()
	u3.loaded = false
	_ = u3.load(ctx)
	up, _, _, _ = u3.candidateIn(reg.SnapshotExact(standardID), "en")
	if up.SkippedBy != skippedByUser {
		t.Fatalf("user rollback reason missing: %+v", up)
	}

	// A successful official market refresh clears a SourceBuiltin slot's
	// failed marker even though the built-in row has no market origin.
	u.mu.Lock()
	if u.failed == nil {
		u.failed = map[string]string{}
	}
	u.failed[key] = "2.0.0"
	u.mu.Unlock()
	ms := h.marketsState()
	ms.mu.Lock()
	if st := ms.byID[mid]; st != nil {
		st.rec.FetchedAt = nil
	}
	ms.mu.Unlock()
	u.readMarkets(ctx)
	u.mu.Lock()
	_, stillFailed := u.failed[key]
	u.mu.Unlock()
	if stillFailed {
		t.Fatal("a fresh official market refresh did not clear the builtin slot's failed marker")
	}
}

// ---- Group 4: honest rollback/restore accounting ----

func TestWatchUpgradeManualNilProcessDoesNotRollBack(t *testing.T) {
	h, _, reg, _ := autoHandoffHub(t, true)
	id := standardID
	p := reg.SnapshotExact(id)
	ps := h.extensions
	hp := &hubExtension{id: id, status: host.StateError, err: "bwrap unavailable"}
	ps.mu.Lock()
	ps.byID[id] = hp
	ps.mu.Unlock()
	verdict, _ := ps.watchUpgrade(t.Context(), p, hp, nil, false)
	if verdict != watchConfirmed {
		t.Fatalf("manual owner handoff must keep the row, verdict=%v", verdict)
	}
}

// The unattended path must never report a missing/failed instance as success:
// with no committable installed row the rollback commit fails and the verdict
// is watchRollbackFailed, which watched() turns into a persistent slot block.
func TestWatchUpgradeAutomaticNilProcessRollbackFailureIsHonest(t *testing.T) {
	h, _, reg, _ := autoHandoffHub(t, true)
	id := standardID
	p := reg.SnapshotExact(id)
	ps := h.extensions
	hp := &hubExtension{id: id, status: host.StateError, err: "instance failed"}
	ps.mu.Lock()
	ps.byID[id] = hp
	ps.mu.Unlock()
	verdict, why := ps.watchUpgrade(t.Context(), p, hp, nil, true)
	if verdict != watchRollbackFailed {
		t.Fatalf("automatic instance failure verdict = %v, want watchRollbackFailed (why=%q)", verdict, why)
	}
	u := h.extensionUpgrades()
	u.watched(t.Context(), id, "1.0.0", "2.0.0", verdict, why)
	s, err := u.settingsForTest(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	key := reg.SnapshotExact(id).Record.StorageKey()
	if s.Blocked[key] != blockedRollbackFailed {
		t.Fatalf("rollback failure must block the slot, got %+v", s.Blocked)
	}
}

func TestRestoreUpgradeBackupFailureIsRecorded(t *testing.T) {
	h, _, _, _ := autoHandoffHub(t, true)
	ps := h.extensions
	key := ps.reg.StorageKeyOf(standardID)
	held := pendingBackup{from: "1.0.0", to: "2.0.0", backup: filepath.Join(ps.reg.BackupDir(standardID), "missing.tar.gz")}
	if err := ps.restoreUpgradeBackup(standardID, held); err == nil {
		t.Fatal("expected restore failure for a missing archive")
	}
	if err := ps.upgradeBackups.takeRestoreFailure(key, "2.0.0"); err == nil {
		t.Fatal("restore failure was not recorded for watchUpgrade")
	}
}

func TestWatchedBlockPersistsAndPrecedesAvailability(t *testing.T) {
	ctx := t.Context()
	h, phone, reg, _ := autoHandoffHub(t, true)
	u := h.extensionUpgrades()
	key := reg.SnapshotExact(standardID).Record.StorageKey()
	u.watched(ctx, standardID, "1.0.0", "2.0.0", watchRollbackFailed, "commit lost")
	s, err := u.settingsForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Blocked[key] != blockedRollbackFailed {
		t.Fatalf("slot not blocked: %+v", s.Blocked)
	}
	dir := fixtureMarketDir(t, "3.0.0")
	publishFixtureMarket(t, h, phone, dir)
	up, _, _, ok := u.candidateIn(reg.SnapshotExact(standardID), "en")
	if !ok || up.State != upgradeFailed {
		t.Fatalf("blocked slot must not become available: %+v ok=%v", up, ok)
	}
	u.clearBlock(ctx, key)
	s2, _ := u.settingsForTest(ctx)
	if s2.Blocked[key] != "" {
		t.Fatal("manual action must clear the block")
	}
}

// A manual (owner-triggered) upgrade whose watch confirms success must clear a
// persistent Blocked marker left by an earlier rollback/restore failure, just as
// the automatic confirmed path and an explicit rollback do. Otherwise the stale
// block keeps suppressing later automatic upgrades.
func TestWatchedManualConfirmedClearsBlocked(t *testing.T) {
	ctx := t.Context()
	h, _, reg, _ := autoHandoffHub(t, true)
	u := h.extensionUpgrades()
	id := standardID
	key := reg.SnapshotExact(id).Record.StorageKey()
	to := reg.SnapshotExact(id).Record.Version
	if err := u.change(ctx, func(s *extensionUpgradeSettings) {
		if s.Blocked == nil {
			s.Blocked = map[string]string{}
		}
		s.Blocked[key] = blockedRollbackFailed
	}); err != nil {
		t.Fatal(err)
	}

	// Manual retry: no inflight marker, and the committed row is already at to.
	u.watched(ctx, id, "1.0.0", to, watchConfirmed, "")
	s, err := u.settingsForTest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Blocked[key] != "" {
		t.Fatalf("manual confirmed upgrade must clear Blocked, got %+v", s.Blocked)
	}
}
