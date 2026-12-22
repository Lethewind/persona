package store

import (
	"errors"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestStoreInFlightSavesAndSplitSwapping verifies that every store write critical section
// increments InFlightSaves (and SplitSwapping during MigrateToSplit's atomic swap) and
// returns cleanly to zero with no leaks on success or error.
func TestStoreInFlightSavesAndSplitSwapping(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("initial InFlightSaves = %d, want 0", got)
	}
	if st.SplitSwapping() {
		t.Fatal("initial SplitSwapping = true, want false")
	}

	// 1. saveStateFileLocked via Save() observed from BeforeStateWriteHook.
	var sawDuringSave int32
	st.BeforeStateWriteHook = func() error {
		sawDuringSave = st.InFlightSaves()
		return nil
	}
	st.Lock()
	st.S.Entries["e-save"] = &entry.Entry{
		ID:     "e-save",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "rule",
		Text:   "Synthetic save rule",
		Status: entry.Stable,
		First:  "2026-12-01",
		Last:   "2026-12-01",
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("Save: %v", err)
	}
	st.Unlock()
	st.BeforeStateWriteHook = nil
	if sawDuringSave <= 0 {
		t.Fatalf("InFlightSaves inside BeforeStateWriteHook = %d, want > 0", sawDuringSave)
	}
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after Save = %d, want 0", got)
	}

	// 2. PrepareDetachedSave + SaveSnapshot.Write + SaveReleasingLock.
	var sawDuringDetached int32
	st.SaveWriteHook = func() {
		sawDuringDetached = st.InFlightSaves()
	}
	st.Lock()
	if err := st.SaveReleasingLock(); err != nil {
		st.Unlock()
		t.Fatalf("SaveReleasingLock: %v", err)
	}
	st.Unlock()
	st.SaveWriteHook = nil
	if sawDuringDetached <= 0 {
		t.Fatalf("InFlightSaves inside SaveWriteHook = %d, want > 0", sawDuringDetached)
	}
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after SaveReleasingLock = %d, want 0", got)
	}

	// 3. StageHistoryEntries returns cleanly to zero.
	st.Lock()
	err = st.StageHistoryEntries([]*entry.Entry{{
		ID:     "e-hist-1",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "rule",
		Text:   "Synthetic staged history rule",
		Status: entry.Candidate,
		First:  "2025-05-01",
		Last:   "2025-05-01",
	}})
	st.Unlock()
	if err != nil {
		t.Fatalf("StageHistoryEntries: %v", err)
	}
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after StageHistoryEntries = %d, want 0", got)
	}

	// 4. CommitTxn returns cleanly to zero.
	st.Lock()
	st.BeginTxn()
	if err := st.CommitTxn(); err != nil {
		st.Unlock()
		t.Fatalf("CommitTxn: %v", err)
	}
	st.Unlock()
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after CommitTxn = %d, want 0", got)
	}

	// 5. MigrateToSplit observes SplitSwapping==true && InFlightSaves>0 inside the atomic swap
	// on both rollback and commit paths, and returns both cleanly to zero afterwards.
	errInjectedSwap := errors.New("injected swap failure")
	var (
		sawSwapOnAbort     bool
		sawInFlightOnAbort int32
	)
	if _, err := st.MigrateToSplit(SplitMigrateOptions{
		InsideSwapHook: func() error {
			sawSwapOnAbort = st.SplitSwapping()
			sawInFlightOnAbort = st.InFlightSaves()
			return errInjectedSwap
		},
	}); !errors.Is(err, errInjectedSwap) {
		t.Fatalf("MigrateToSplit(abort) err = %v, want %v", err, errInjectedSwap)
	}
	if !sawSwapOnAbort || sawInFlightOnAbort <= 0 {
		t.Fatalf("inside swap abort: SplitSwapping=%v InFlightSaves=%d, want true and >0", sawSwapOnAbort, sawInFlightOnAbort)
	}
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after aborted MigrateToSplit = %d, want 0", got)
	}
	if st.SplitSwapping() {
		t.Fatal("SplitSwapping after aborted MigrateToSplit = true, want false")
	}

	var (
		sawSwapOnCommit     bool
		sawInFlightOnCommit int32
	)
	if _, err := st.MigrateToSplit(SplitMigrateOptions{
		InsideSwapHook: func() error {
			sawSwapOnCommit = st.SplitSwapping()
			sawInFlightOnCommit = st.InFlightSaves()
			return nil
		},
	}); err != nil {
		t.Fatalf("MigrateToSplit: %v", err)
	}
	if !sawSwapOnCommit || sawInFlightOnCommit <= 0 {
		t.Fatalf("inside swap commit: SplitSwapping=%v InFlightSaves=%d, want true and >0", sawSwapOnCommit, sawInFlightOnCommit)
	}
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after MigrateToSplit = %d, want 0", got)
	}
	if st.SplitSwapping() {
		t.Fatal("SplitSwapping after MigrateToSplit = true, want false")
	}
	if cached, actual := st.CachedStateFileBytes(), st.StateFileBytes(); cached <= 0 || cached != actual {
		t.Fatalf("CachedStateFileBytes after MigrateToSplit = %d, actual = %d, want >0 and equal", cached, actual)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen after MigrateToSplit: %v", err)
	}
	if cached, actual := reopened.CachedStateFileBytes(), reopened.StateFileBytes(); cached <= 0 || cached != actual {
		reopened.Close()
		t.Fatalf("reopened CachedStateFileBytes = %d, actual = %d, want >0 and equal", cached, actual)
	}
	reopened.Close()

	// 6. Cold-tier retierLocked observed via ColdRetierHook.
	t.Setenv("ENKEEP_COLD_TIER", "force")
	var sawDuringRetier int32
	st.ColdRetierHook = func() {
		sawDuringRetier = st.InFlightSaves()
	}
	st.Lock()
	rel, cerr := st.AcquireCold()
	if cerr != nil {
		st.Unlock()
		t.Fatalf("AcquireCold: %v", cerr)
	}
	rel()
	st.Unlock()
	st.ColdRetierHook = nil
	if sawDuringRetier <= 0 {
		t.Fatalf("InFlightSaves inside ColdRetierHook = %d, want > 0", sawDuringRetier)
	}
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after retierLocked = %d, want 0", got)
	}

	// 7. BeginInFlightSave release is idempotent.
	done := st.BeginInFlightSave()
	if got := st.InFlightSaves(); got != 1 {
		t.Fatalf("InFlightSaves after BeginInFlightSave = %d, want 1", got)
	}
	done()
	done()
	if got := st.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after idempotent release = %d, want 0", got)
	}
}
