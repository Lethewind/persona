package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// seedStartupFixtureDir writes a clean synthetic store + ledger + overview + portrait directory.
func seedStartupFixtureDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.S.ActiveDays = []string{"2026-11-28", "2026-11-29", "2026-11-30"}
	st.S.Entries["e-garden-1"] = &entry.Entry{
		ID:        "e-garden-1",
		Facet:     entry.Interaction,
		Grain:     entry.Action,
		Text:      "Always label seed trays before moving them to the south shelf",
		Status:    entry.Stable,
		Origin:    entry.Seed,
		Tagged:    true,
		LedgerRef: "lr-garden-1",
		First:     "2026-11-20",
		Last:      "2026-11-30",
		Count:     3,
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/greenhouse-log",
			Day:    "2026-11-30",
			Who:    entry.WhoSelf,
			Quote:  "Always label seed trays before moving them to the south shelf",
		}},
	}
	st.S.Entries["e-garden-2"] = &entry.Entry{
		ID:     "e-garden-2",
		Facet:  entry.World,
		Grain:  entry.Action,
		Text:   "The rain barrel behind the potting shed holds two hundred liters",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Tagged: true,
		First:  "2026-11-25",
		Last:   "2026-11-30",
		Count:  2,
	}
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("st.Close: %v", err)
	}

	ls := ledger.NewState()
	ls.UpdatedAt = "2026-11-30"
	ls.Rules["lr-garden-1"] = &ledger.LedgerRule{
		ID:             "lr-garden-1",
		Kind:           ledger.KindRule,
		Scope:          "global",
		Text:           "Always label seed trays before moving them to the south shelf",
		CompactText:    "Label seed trays before moving to south shelf",
		Status:         ledger.StatusHard,
		Origin:         ledger.OriginUserAuthored,
		ConfirmedBy:    "user",
		HardReason:     ledger.HardUserConfirmed,
		EvidenceCount:  3,
		EvidenceIDs:    []string{"e-garden-1@chats/greenhouse-log@2026-11-30"},
		DistinctDays:   []string{"2026-11-28", "2026-11-29", "2026-11-30"},
		FirstSeen:      "2026-11-28",
		LastEvidenceAt: "2026-11-30",
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatalf("ledger.SaveState: %v", err)
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov-garden-1"] = &overview.Pattern{
			ID:           "ov-garden-1",
			Facet:        string(entry.Workflow),
			Kind:         overview.KindPrinciple,
			Lifecycle:    overview.Core,
			Text:         "Check soil moisture with a wooden dowel before watering seedlings",
			EvidenceIDs:  []string{"e-garden-1", "e-garden-2"},
			ScenesCount:  2,
			SourcesCount: 2,
			Created:      "2026-11-28",
			UpdatedAt:    "2026-11-30",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ovH.Update: %v", err)
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-11-30T10:00:00Z"
	pt.Day = "2026-11-30"
	pt.DataThrough = "2026-11-30"
	pt.BasisHash = "synthetic-garden-basis-v1"
	pt.BioOverview = "Synthetic botanical hobbyist tending seed trays and rain barrels."
	if sec, ok := pt.Section(entry.PortraitDimValuesBeliefs); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID:         "pt-garden-1",
			Dimension:  entry.PortraitDimValuesBeliefs,
			Text:       "Prefers rainwater over tap water for young ferns",
			Status:     entry.PortraitStatusConfirmed,
			SourceKind: portrait.SourceSelfStatement,
			Confidence: portrait.ConfidenceHigh,
			UpdatedAt:  "2026-11-30T10:00:00Z",
		})
	}
	pt.Normalize()
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatalf("portrait.Save: %v", err)
	}

	return dir
}

func TestStartupPublishPreservesPointersAndCoalescesSingleflight(t *testing.T) {
	for _, readOnly := range []bool{false, true} {
		name := "writable"
		if readOnly {
			name = "readonly"
		}
		t.Run(name, func(t *testing.T) {
			memsrc.ClearPagePoolCache()
			dir := seedStartupFixtureDir(t)

			a := newApp()
			a.readOnly = readOnly
			a.source = &kbsrc.Fixture{}
			// Hold the startup debounce timer until we explicitly overlap DrainPublish with p1.
			a.pubDebounce = 5 * time.Second

			var hookCalls atomic.Int32
			p1Entered := make(chan struct{})
			warmEntered := make(chan struct{})
			releaseP1 := make(chan struct{})
			a.onAfterClaimsSnapshot = func() {
				switch hookCalls.Add(1) {
				case 1:
					close(p1Entered)
					<-releaseP1
				case 2:
					close(warmEntered)
				}
			}

			in := &ext.Init{
				InitializeParams: wire.InitializeParams{
					Protocol:  ext.Protocol,
					Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
					Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
					Config:    json.RawMessage(`{"pause_background":true,"resident_bytes":4096}`),
				},
			}
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Fatalf("a.init: %v", err)
			}
			t.Cleanup(a.Close)

			led0 := a.ledgerSnapshot()
			ov0 := a.ov.Snapshot()
			pt0 := a.portraitLoadedSnapshot()
			if led0 == nil || ov0 == nil || pt0 == nil {
				t.Fatalf("expected non-nil initial snapshots: led=%v ov=%v pt=%v", led0 != nil, ov0 != nil, pt0 != nil)
			}

			// First RPC p1 starts before startup runPublishRefresh runs.
			p1ErrCh := make(chan error, 1)
			go func() {
				_, _, err := a.memoryPage(memsrc.Params{
					Contribution:  memorySourceID,
					Limit:         200,
					ResidentBytes: 4096,
				})
				p1ErrCh <- err
			}()

			select {
			case <-p1Entered:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for p1 to reach onAfterClaimsSnapshot")
			}

			// Trigger the startup publish refresh concurrently while p1 is in flight.
			drainDone := make(chan struct{})
			go func() {
				a.DrainPublish()
				close(drainDone)
			}()

			select {
			case <-warmEntered:
			case <-time.After(5 * time.Second):
				close(releaseP1)
				t.Fatal("timed out waiting for startup warmMemoryPoolForSnapshot to reach onAfterClaimsSnapshot")
			}
			// Release p1 so p1 and warmMemoryPoolForSnapshot hit extrasSF / poolViewSF concurrently.
			close(releaseP1)

			if err := <-p1ErrCh; err != nil {
				t.Fatalf("p1 memoryPage error: %v", err)
			}
			select {
			case <-drainDone:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for DrainPublish")
			}

			// Unchanged startup sidecar files must retain their exact immutable pointers.
			if got := a.ledgerSnapshot(); got != led0 {
				t.Fatalf("startup publish replaced unchanged *ledger.State pointer (%p -> %p)", led0, got)
			}
			if got := a.ov.Snapshot(); got != ov0 {
				t.Fatalf("startup publish replaced unchanged *overview.State pointer (%p -> %p)", ov0, got)
			}
			if got := a.portraitLoadedSnapshot(); got != pt0 {
				t.Fatalf("startup publish replaced unchanged *portrait.Portrait pointer (%p -> %p)", pt0, got)
			}

			// Singleflight must have coalesced p1 and warmMemoryPoolForSnapshot into exactly 1 extras build.
			a.memCacheMu.RLock()
			builds := a.memCache.memBuilds
			a.memCacheMu.RUnlock()
			if builds != 1 {
				t.Fatalf("memCache.memBuilds = %d, want 1 (startup double-build race occurred)", builds)
			}
		})
	}
}

func TestDiskFingerprintReloadSameSecondOverwriteAtomicRenameAndDelete(t *testing.T) {
	dir := seedStartupFixtureDir(t)

	a := newApp()
	a.source = &kbsrc.Fixture{}
	a.pubDebounce = 5 * time.Second
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Close)
	a.DrainPublish()

	// 1. Ledger: unchanged -> keep pointer; same-second in-place same-size write -> reload immediately;
	// atomic rename -> reload immediately; in-process Update -> clean fingerprint; delete -> empty state.
	ledPath := filepath.Join(dir, ledger.File)
	led0 := a.ledgerSnapshot()
	if a.reloadLedgerChanged() {
		t.Fatal("unchanged ledger-state.json reported changed")
	}
	if a.ledgerSnapshot() != led0 {
		t.Fatal("unchanged ledger-state.json replaced pointer")
	}

	origLedBytes, err := os.ReadFile(ledPath)
	if err != nil {
		t.Fatalf("read ledger-state.json: %v", err)
	}
	// Same-length, same-second in-place overwrite ("south" -> "north").
	sameSizeLed := bytes.Replace(origLedBytes, []byte("south shelf"), []byte("north shelf"), 1)
	if len(sameSizeLed) != len(origLedBytes) || bytes.Equal(sameSizeLed, origLedBytes) {
		t.Fatal("test setup error: expected same-size mutated ledger bytes")
	}
	if err := os.WriteFile(ledPath, sameSizeLed, 0o600); err != nil {
		t.Fatalf("overwrite ledger-state.json: %v", err)
	}
	if !a.reloadLedgerChanged() {
		t.Fatal("same-second same-size ledger-state.json overwrite was NOT detected")
	}
	led1 := a.ledgerSnapshot()
	if led1 == led0 {
		t.Fatal("ledger pointer did not advance after same-second overwrite")
	}
	if r := led1.Rules["lr-garden-1"]; r == nil || !bytes.Contains([]byte(r.Text), []byte("north shelf")) {
		t.Fatalf("reloaded ledger rule missing updated text: %+v", r)
	}
	if a.reloadLedgerChanged() {
		t.Fatal("ledger reported changed on second reload with no further edits")
	}

	// Same-second atomic rename overwrite.
	renameLed := bytes.Replace(sameSizeLed, []byte("north shelf"), []byte("cedar bench"), 1)
	tmpLed := filepath.Join(dir, "ledger-state.json.atomic")
	if err := os.WriteFile(tmpLed, renameLed, 0o600); err != nil {
		t.Fatalf("write tmp ledger: %v", err)
	}
	if err := os.Rename(tmpLed, ledPath); err != nil {
		t.Fatalf("rename tmp ledger: %v", err)
	}
	if !a.reloadLedgerChanged() {
		t.Fatal("same-second atomic rename of ledger-state.json was NOT detected")
	}
	led2 := a.ledgerSnapshot()
	if led2 == led1 || !bytes.Contains([]byte(led2.Rules["lr-garden-1"].Text), []byte("cedar bench")) {
		t.Fatalf("atomic rename reload missed new ledger text: %+v", led2.Rules["lr-garden-1"])
	}

	// In-process Update must record the written fingerprint so subsequent reload keeps pointer.
	if err := a.led.Update(func(s *ledger.State) (bool, error) {
		s.Rules["lr-garden-1"].CompactText = "Label trays before moving to potting bench"
		return true, nil
	}); err != nil {
		t.Fatalf("led.Update: %v", err)
	}
	ledAfterUpdate := a.ledgerSnapshot()
	if a.reloadLedgerChanged() {
		t.Fatal("reload right after in-process led.Update reported changed")
	}
	if a.ledgerSnapshot() != ledAfterUpdate {
		t.Fatal("reload right after in-process led.Update replaced pointer")
	}

	// Deletion must refresh cleanly to empty state.
	if err := os.Remove(ledPath); err != nil {
		t.Fatalf("remove ledger-state.json: %v", err)
	}
	if !a.reloadLedgerChanged() {
		t.Fatal("deleted ledger-state.json was NOT detected")
	}
	if len(a.ledgerSnapshot().Rules) != 0 {
		t.Fatalf("expected 0 rules after deleting ledger-state.json, got %d", len(a.ledgerSnapshot().Rules))
	}

	// 2. Overview: unchanged -> keep pointer; same-second same-size overwrite -> reload; atomic rename -> reload; delete -> empty.
	ovPath := filepath.Join(dir, overview.File)
	ov0 := a.ov.Snapshot()
	if a.reloadOverviewChanged() {
		t.Fatal("unchanged overview-state.json reported changed")
	}
	if a.ov.Snapshot() != ov0 {
		t.Fatal("unchanged overview-state.json replaced pointer")
	}

	origOvBytes, err := os.ReadFile(ovPath)
	if err != nil {
		t.Fatalf("read overview-state.json: %v", err)
	}
	sameSizeOv := bytes.Replace(origOvBytes, []byte("wooden dowel"), []byte("bamboo stick"), 1)
	if len(sameSizeOv) != len(origOvBytes) || bytes.Equal(sameSizeOv, origOvBytes) {
		t.Fatal("test setup error: expected same-size mutated overview bytes")
	}
	if err := os.WriteFile(ovPath, sameSizeOv, 0o600); err != nil {
		t.Fatalf("overwrite overview-state.json: %v", err)
	}
	if !a.reloadOverviewChanged() {
		t.Fatal("same-second same-size overview-state.json overwrite was NOT detected")
	}
	ov1 := a.ov.Snapshot()
	if ov1 == ov0 || ov1.Patterns["ov-garden-1"] == nil || !bytes.Contains([]byte(ov1.Patterns["ov-garden-1"].Text), []byte("bamboo stick")) {
		t.Fatalf("reloaded overview pattern missing updated text: %+v", ov1.Patterns["ov-garden-1"])
	}
	if a.reloadOverviewChanged() {
		t.Fatal("unchanged overview-state.json after reload reported changed")
	}
	if err := os.Remove(ovPath); err != nil {
		t.Fatalf("remove overview-state.json: %v", err)
	}
	if !a.reloadOverviewChanged() {
		t.Fatal("deleted overview-state.json was NOT detected")
	}
	if len(a.ov.Snapshot().Patterns) != 0 {
		t.Fatalf("expected 0 patterns after deleting overview-state.json, got %d", len(a.ov.Snapshot().Patterns))
	}

	// 3. Portrait: unchanged -> keep pointer; same-second same-size overwrite -> reload; delete -> nil.
	ptPath := filepath.Join(dir, portrait.FileName)
	pt0 := a.portraitLoadedSnapshot()
	if a.reloadPortraitFromDisk(dir) {
		t.Fatal("unchanged portrait.json reported changed")
	}
	if a.portraitLoadedSnapshot() != pt0 {
		t.Fatal("unchanged portrait.json replaced pointer")
	}

	origPtBytes, err := os.ReadFile(ptPath)
	if err != nil {
		t.Fatalf("read portrait.json: %v", err)
	}
	sameSizePt := bytes.Replace(origPtBytes, []byte("young ferns"), []byte("fresh herbs"), 1)
	if len(sameSizePt) != len(origPtBytes) || bytes.Equal(sameSizePt, origPtBytes) {
		t.Fatal("test setup error: expected same-size mutated portrait bytes")
	}
	if err := os.WriteFile(ptPath, sameSizePt, 0o600); err != nil {
		t.Fatalf("overwrite portrait.json: %v", err)
	}
	if !a.reloadPortraitFromDisk(dir) {
		t.Fatal("same-second same-size portrait.json overwrite was NOT detected")
	}
	pt1 := a.portraitLoadedSnapshot()
	if pt1 == nil || pt1 == pt0 {
		t.Fatal("portrait pointer did not refresh after same-second overwrite")
	}
	if cl, ok := pt1.FindClaim("pt-garden-1"); !ok || !bytes.Contains([]byte(cl.Text), []byte("fresh herbs")) {
		t.Fatalf("reloaded portrait claim missing updated text: %+v", cl)
	}
	if a.reloadPortraitFromDisk(dir) {
		t.Fatal("portrait reported changed on second reload with no further edits")
	}
	if err := os.Remove(ptPath); err != nil {
		t.Fatalf("remove portrait.json: %v", err)
	}
	if !a.reloadPortraitFromDisk(dir) {
		t.Fatal("deleted portrait.json was NOT detected")
	}
	if a.portraitLoadedSnapshot() != nil {
		t.Fatal("expected nil portrait snapshot after deleting portrait.json")
	}
}

func TestPublishRefreshConcurrentNoRace(t *testing.T) {
	dir := seedStartupFixtureDir(t)
	a := newApp()
	a.source = &kbsrc.Fixture{}
	a.pubDebounce = 5 * time.Millisecond
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Close)
	a.DrainPublish()

	snap, err := a.snapshotState()
	if err != nil {
		t.Fatalf("snapshotState: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _, _ = a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 50, ResidentBytes: 4096})
				_ = a.reloadLedgerChanged()
				_ = a.reloadOverviewChanged()
				_ = a.reloadPortraitFromDisk(dir)
				a.overviewRefresh(snap)
				a.portraitRefreshLight(snap)
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			_ = a.led.Update(func(s *ledger.State) (bool, error) {
				if r := s.Rules["lr-garden-1"]; r != nil {
					r.EvidenceCount++
				}
				return true, nil
			})
		}
	}()
	wg.Wait()
	a.DrainPublish()
}

func TestDiskFingerprintCreateAndTruncate(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.S.Entries["e-init-1"] = &entry.Entry{
		ID:     "e-init-1",
		Facet:  entry.World,
		Grain:  entry.Action,
		Text:   "Greenhouse gutter barrel holds rainwater",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Last:   "2026-11-30",
	}
	if err := st.Save(); err != nil {
		t.Fatalf("st.Save: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("st.Close: %v", err)
	}

	// Open read-only with all three sidecar files absent (Exists == false).
	a := newApp()
	a.readOnly = true
	a.source = &kbsrc.Fixture{}
	a.pubDebounce = 5 * time.Second
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Close)
	a.DrainPublish()

	if a.reloadLedgerChanged() || a.reloadOverviewChanged() || a.reloadPortraitFromDisk(dir) {
		t.Fatal("missing sidecars must report unchanged before creation")
	}

	// 1. Exists: false -> true creation for all three sidecars.
	ls := ledger.NewState()
	ls.UpdatedAt = "2026-11-30"
	ls.Rules["lr-created-1"] = &ledger.LedgerRule{
		ID: "lr-created-1", Kind: ledger.KindRule, Scope: "global",
		Text: "Keep garden clippers dry after rain", Status: ledger.StatusActive,
	}
	if err := ledger.SaveState(dir, ls); err != nil {
		t.Fatalf("ledger.SaveState: %v", err)
	}
	if !a.reloadLedgerChanged() {
		t.Fatal("ledger creation (false->true) was NOT detected")
	}
	if a.ledgerSnapshot().Rules["lr-created-1"] == nil {
		t.Fatal("created ledger rule missing after reload")
	}

	ovH, err := overview.Open(dir)
	if err != nil {
		t.Fatalf("overview.Open: %v", err)
	}
	if err := ovH.Update(func(s *overview.State) (bool, error) {
		s.Patterns["ov-created-1"] = &overview.Pattern{
			ID: "ov-created-1", Facet: string(entry.Workflow), Kind: overview.KindPrinciple,
			Lifecycle: overview.Core, Text: "Rinse clay saucers before winter storage",
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ovH.Update: %v", err)
	}
	if !a.reloadOverviewChanged() {
		t.Fatal("overview creation (false->true) was NOT detected")
	}
	if a.ov.Snapshot().Patterns["ov-created-1"] == nil {
		t.Fatal("created overview pattern missing after reload")
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-11-30T10:00:00Z"
	pt.BioOverview = "Created synthetic garden bio."
	pt.Normalize()
	if err := portrait.Save(dir, pt); err != nil {
		t.Fatalf("portrait.Save: %v", err)
	}
	if !a.reloadPortraitFromDisk(dir) {
		t.Fatal("portrait creation (false->true) was NOT detected")
	}
	if got := a.portraitLoadedSnapshot(); got == nil || got.BioOverview != pt.BioOverview {
		t.Fatalf("created portrait missing after reload: %+v", got)
	}

	// 2. Truncation detection: zero-byte truncation for ledger/overview, empty JSON truncation for portrait.
	if err := os.WriteFile(filepath.Join(dir, ledger.File), nil, 0o600); err != nil {
		t.Fatalf("truncate ledger: %v", err)
	}
	if !a.reloadLedgerChanged() {
		t.Fatal("zero-byte ledger truncation was NOT detected")
	}
	if len(a.ledgerSnapshot().Rules) != 0 {
		t.Fatalf("expected 0 rules after ledger truncation, got %d", len(a.ledgerSnapshot().Rules))
	}

	if err := os.WriteFile(filepath.Join(dir, overview.File), nil, 0o600); err != nil {
		t.Fatalf("truncate overview: %v", err)
	}
	if !a.reloadOverviewChanged() {
		t.Fatal("zero-byte overview truncation was NOT detected")
	}
	if len(a.ov.Snapshot().Patterns) != 0 {
		t.Fatalf("expected 0 patterns after overview truncation, got %d", len(a.ov.Snapshot().Patterns))
	}

	if err := os.WriteFile(filepath.Join(dir, portrait.FileName), []byte("{}"), 0o600); err != nil {
		t.Fatalf("truncate portrait: %v", err)
	}
	if !a.reloadPortraitFromDisk(dir) {
		t.Fatal("portrait truncation to {} was NOT detected")
	}
	if got := a.portraitLoadedSnapshot(); got == nil || got.BioOverview != "" {
		t.Fatalf("expected empty bio after portrait truncation, got %+v", got)
	}
}

func TestPortraitConcurrentSaveAndReloadNoLostUpdate(t *testing.T) {
	dir := seedStartupFixtureDir(t)
	a := newApp()
	a.source = &kbsrc.Fixture{}
	a.pubDebounce = 5 * time.Second
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Close)
	a.DrainPublish()

	extractStep := func(pt *portrait.Portrait) int {
		if pt == nil {
			return -1
		}
		if !strings.HasPrefix(pt.BioOverview, "step-") {
			return 0
		}
		n, err := strconv.Atoi(strings.TrimPrefix(pt.BioOverview, "step-"))
		if err != nil {
			return 0
		}
		return n
	}

	const totalSteps = 25
	stop := make(chan struct{})
	errCh := make(chan error, 8)
	var wg sync.WaitGroup

	// Concurrent disk reloaders and lock-free snapshot readers must never revert portraitSnap
	// backward to an older disk revision while writes are in flight.
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			maxSeen := 0
			for {
				select {
				case <-stop:
					return
				default:
				}
				_ = a.reloadPortraitFromDisk(dir)
				s := extractStep(a.portraitLoadedSnapshot())
				if s < maxSeen {
					errCh <- fmt.Errorf("portrait snapshot regressed from step %d to %d", maxSeen, s)
					return
				}
				if s > maxSeen {
					maxSeen = s
				}
			}
		}()
	}

	// Sequential writer alternating saveAndSetPortrait and mutatePortraitLocked.
	for step := 1; step <= totalSteps; step++ {
		label := fmt.Sprintf("step-%03d", step)
		if step%2 == 1 {
			pt := portrait.New("en")
			pt.GeneratedAt = "2026-11-30T10:00:00Z"
			pt.Day = "2026-11-30"
			pt.DataThrough = "2026-11-30"
			pt.BasisHash = "synthetic-garden-basis-v1"
			pt.BioOverview = label
			pt.Normalize()
			if err := a.saveAndSetPortrait(dir, pt, false); err != nil {
				close(stop)
				wg.Wait()
				t.Fatalf("saveAndSetPortrait(%s): %v", label, err)
			}
		} else {
			a.c.St.Lock()
			err := a.mutatePortraitLocked(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
				pt.BioOverview = label
				return true, nil
			})
			a.c.St.Unlock()
			if err != nil {
				close(stop)
				wg.Wait()
				t.Fatalf("mutatePortraitLocked(%s): %v", label, err)
			}
		}
	}

	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	wantFinal := fmt.Sprintf("step-%03d", totalSteps)
	if got := a.portraitLoadedSnapshot(); got == nil || got.BioOverview != wantFinal {
		t.Fatalf("final portraitSnap = %+v, want BioOverview=%q", got, wantFinal)
	}
	if a.reloadPortraitFromDisk(dir) {
		t.Fatal("reloadPortraitFromDisk right after synchronized write reported spurious change")
	}
	if got := a.portraitLoadedSnapshot(); got == nil || got.BioOverview != wantFinal {
		t.Fatalf("portraitSnap after reload = %+v, want BioOverview=%q", got, wantFinal)
	}
}

func TestStartupPublishClearedByUpdateConfigInDebounceWindow(t *testing.T) {
	dir := seedStartupFixtureDir(t)
	a := newApp()
	a.source = &kbsrc.Fixture{}
	a.pubDebounce = 5 * time.Second
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true,"claims_read":"off","standing_auto_promote":"shadow"}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Close)

	a.pubMu.Lock()
	hadStartup := a.pubStartupState != nil
	a.pubMu.Unlock()
	if !hadStartup {
		t.Fatal("expected fresh writable startup to arm pubStartupState")
	}

	ovBefore := a.ov.Snapshot()
	ptBefore := a.portraitLoadedSnapshot()

	// Config change within the startup debounce window must clear pubStartupState and force
	// the queued startup publish to execute overviewRefreshCore and portraitRefreshLightCore.
	if err := a.UpdateConfig(json.RawMessage(`{"pause_background":true,"claims_read":"on","standing_auto_promote":"active"}`)); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	a.pubMu.Lock()
	stillStartup := a.pubStartupState != nil
	a.pubMu.Unlock()
	if stillStartup {
		t.Fatal("UpdateConfig failed to clear pubStartupState")
	}

	a.DrainPublish()

	ovAfter := a.ov.Snapshot()
	a.ovRefreshMu.Lock()
	ovValid := a.ovRefreshValid
	ovClaims := a.ovRefreshKey.claimsRead
	a.ovRefreshMu.Unlock()
	if ovAfter == ovBefore && (!ovValid || ovClaims != "on") {
		t.Fatalf("expected non-startup overviewRefreshCore under updated config, got sameOv=%t valid=%t claimsRead=%q",
			ovAfter == ovBefore, ovValid, ovClaims)
	}

	ptAfter := a.portraitLoadedSnapshot()
	if ptAfter == nil || ptAfter == ptBefore || ptAfter.BasisHash == "synthetic-garden-basis-v1" {
		t.Fatalf("expected non-startup portraitRefreshLightCore to rebuild portrait under updated config, got %+v", ptAfter)
	}
}

func TestWritableStartupReconcilesStaleSidecarsAndConfigMismatch(t *testing.T) {
	t.Run("stale_overview_older_than_state", func(t *testing.T) {
		dir := seedStartupFixtureDir(t)

		// Remove backing entries from state.json so ov-garden-1 should be retired on startup refresh.
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		delete(st.S.Entries, "e-garden-1")
		delete(st.S.Entries, "e-garden-2")
		if err := st.Save(); err != nil {
			t.Fatalf("st.Save: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("st.Close: %v", err)
		}

		// Explicitly backdate overview-state.json and portrait.json behind state.json.
		staleTime := time.Now().Add(-15 * time.Second)
		for _, name := range []string{overview.File, portrait.FileName} {
			if err := os.Chtimes(filepath.Join(dir, name), staleTime, staleTime); err != nil {
				t.Fatalf("Chtimes %s: %v", name, err)
			}
		}

		a := newApp()
		a.source = &kbsrc.Fixture{}
		a.pubDebounce = 5 * time.Second
		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Protocol:  ext.Protocol,
				Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
				Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
				Config:    json.RawMessage(`{"pause_background":true}`),
			},
		}
		if _, err := a.init(context.Background(), in, nil); err != nil {
			t.Fatalf("a.init: %v", err)
		}
		t.Cleanup(a.Close)

		a.pubMu.Lock()
		armedStartup := a.pubStartupState != nil
		a.pubMu.Unlock()
		if armedStartup {
			t.Fatal("stale sidecars older than state.json must NOT arm pubStartupState in writable mode")
		}

		a.DrainPublish()
		p := a.ov.Snapshot().Patterns["ov-garden-1"]
		if p != nil && p.Used() {
			t.Fatalf("expected stale ov-garden-1 to be withdrawn/retired on writable startup, got lifecycle=%q", p.Lifecycle)
		}
	})

	t.Run("mismatched_preserve_guardrail_origin", func(t *testing.T) {
		dir := seedStartupFixtureDir(t)

		// Persist portrait.json with PreserveGuardrailOrigin=true while starting with applicability_merge="off".
		pt, err := portrait.LoadExisting(dir)
		if err != nil || pt == nil {
			t.Fatalf("portrait.LoadExisting: pt=%v err=%v", pt, err)
		}
		pt.PreserveGuardrailOrigin = true
		if sec, ok := pt.Section(entry.PortraitDimGuardrails); ok {
			sec.Claims = append(sec.Claims, portrait.PortraitClaim{
				ID:          "pt-guardrail-1",
				Dimension:   entry.PortraitDimGuardrails,
				Text:        "Do not confuse autumn leaf rust with root rot",
				Status:      entry.PortraitStatusConfirmed,
				SourceKind:  portrait.SourceSelfStatement,
				OriginSpace: "private",
				UpdatedAt:   "2026-11-30T10:00:00Z",
			})
		}
		pt.Normalize()
		if err := portrait.Save(dir, pt); err != nil {
			t.Fatalf("portrait.Save: %v", err)
		}

		a := newApp()
		a.source = &kbsrc.Fixture{}
		a.pubDebounce = 5 * time.Second
		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Protocol:  ext.Protocol,
				Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
				Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
				Config:    json.RawMessage(`{"pause_background":true,"applicability_merge":"off"}`),
			},
		}
		if _, err := a.init(context.Background(), in, nil); err != nil {
			t.Fatalf("a.init: %v", err)
		}
		t.Cleanup(a.Close)

		a.pubMu.Lock()
		armedStartup := a.pubStartupState != nil
		a.pubMu.Unlock()
		if armedStartup {
			t.Fatal("mismatched PreserveGuardrailOrigin must NOT arm pubStartupState in writable mode")
		}

		a.DrainPublish()
		got := a.portraitLoadedSnapshot()
		if got == nil {
			t.Fatal("expected refreshed portrait snapshot after writable startup reconciliation")
		}
		if got.PreserveGuardrailOrigin {
			t.Fatal("expected writable startup refresh to reconcile PreserveGuardrailOrigin=false under applicability_merge=off")
		}
	})
}

func TestOverviewRefreshShadowCorrectionsLogAndPortraitRecallTier1Key(t *testing.T) {
	dir := seedStartupFixtureDir(t)
	a := newApp()
	a.source = &kbsrc.Fixture{}
	a.pubDebounce = 5 * time.Second
	in := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Protocol:  ext.Protocol,
			Hub:       wire.HubInfo{Role: wire.HubRoleMember, Locale: "en", Timezone: "UTC"},
			Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: dir},
			Config:    json.RawMessage(`{"pause_background":true,"claims_read":"shadow"}`),
		},
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatalf("a.init: %v", err)
	}
	t.Cleanup(a.Close)
	a.DrainPublish()

	snap, err := a.snapshotState()
	if err != nil {
		t.Fatalf("snapshotState: %v", err)
	}

	// 1. overviewRefreshCore under claims_read="shadow" must stat applicability-corrections.jsonl
	//    so appending a new correction invalidates a cached ovRefreshKey.
	// Warm to steady state (up to two passes in case pass 1 updates fixture counts).
	a.overviewRefresh(snap)
	a.overviewRefresh(snap)
	a.ovRefreshMu.Lock()
	ovValidBefore := a.ovRefreshValid
	kBefore := a.ovRefreshKey
	a.ovRefreshMu.Unlock()
	if !ovValidBefore || kBefore.corrSize != 0 || kBefore.corrMod != 0 {
		t.Fatalf("expected cached zero corrections stat before file exists, got valid=%t size=%d mod=%d",
			ovValidBefore, kBefore.corrSize, kBefore.corrMod)
	}

	corrPath := filepath.Join(dir, store.ApplicabilityCorrectionsFile)
	if err := os.WriteFile(corrPath, []byte(`{"entry_id":"e-garden-1","at":"2026-12-01T00:00:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatalf("write corrections log: %v", err)
	}
	a.overviewRefresh(snap)
	a.ovRefreshMu.Lock()
	ovValidAfter := a.ovRefreshValid
	kAfter := a.ovRefreshKey
	a.ovRefreshMu.Unlock()
	if !ovValidAfter {
		// If the new correction log entry mutated overview-state.json, a steady-state follow-up records the key.
		a.overviewRefresh(snap)
		a.ovRefreshMu.Lock()
		ovValidAfter = a.ovRefreshValid
		kAfter = a.ovRefreshKey
		a.ovRefreshMu.Unlock()
	}
	if !ovValidAfter || kAfter.corrSize == 0 || kAfter.corrMod == 0 {
		t.Fatalf("overviewRefresh under claims_read=shadow failed to reflect corrections log stat: valid=%t key=%+v", ovValidAfter, kAfter)
	}

	// 2. portraitLightRefreshKey must include ledger.RecallTier1Enabled().
	t.Setenv(ledger.RecallTier1Env, "0")
	// First call rebuilds the synthetic fixture; second call reaches steady-state and caches portraitRefKey.
	a.portraitRefreshLight(snap)
	a.portraitRefreshLight(snap)
	a.portraitMu.RLock()
	ptKeyOff := a.portraitRefKey
	ptOKOff := a.portraitRefOK
	a.portraitMu.RUnlock()
	if !ptOKOff || ptKeyOff.recallTier1 {
		t.Fatalf("expected recallTier1=false in portraitRefKey, got ok=%t key=%+v", ptOKOff, ptKeyOff)
	}

	t.Setenv(ledger.RecallTier1Env, "1")
	a.portraitRefreshLight(snap)
	a.portraitMu.RLock()
	ptKeyOn := a.portraitRefKey
	ptOKOn := a.portraitRefOK
	a.portraitMu.RUnlock()
	if !ptOKOn {
		a.portraitRefreshLight(snap)
		a.portraitMu.RLock()
		ptKeyOn = a.portraitRefKey
		ptOKOn = a.portraitRefOK
		a.portraitMu.RUnlock()
	}
	if !ptOKOn || !ptKeyOn.recallTier1 {
		t.Fatalf("expected recallTier1=true in portraitRefKey after env toggle, got ok=%t key=%+v", ptOKOn, ptKeyOn)
	}
}
