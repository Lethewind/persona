package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func openCompactedTestStore(t *testing.T, dir string, now time.Time) *Store {
	t.Helper()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Now = func() time.Time { return now }
	st.Lock()
	st.S.Done["seed-done"] = &Done{
		Key: "seed-done", Step: "daily", Chat: "chats/meadow-seed", Day: "2026-11-28",
		At: now.UTC().Format(time.RFC3339), Raw: "seed-done.json", Prompt: "daily/22", Ruleset: "rules/5",
	}
	st.S.Items["i-seed"] = &Item{
		ID: "i-seed", Class: Fact, Claim: "Meadow lantern schedule starts at dusk",
		Status: "candidate", FirstSeen: "2026-11-28", LastSeen: "2026-11-28",
	}
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-11-30", false); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()
	if !st.HasDoneIndex() || !st.HasItemsSidecar() {
		t.Fatalf("expected tiered done+items sidecars, got done=%v items=%v", st.HasDoneIndex(), st.HasItemsSidecar())
	}
	return st
}

// TestSavePersistsStateBeforeDoneIndex verifies the persistence ordering invariant:
// items-v3.json and state.json are durably committed on disk strictly before any dirty
// Done records are appended to done-index.jsonl. A failure right before done-index flush
// leaves state.json ahead (safe for idempotent replay), never done-index.jsonl ahead.
func TestSavePersistsStateBeforeDoneIndex(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	st := openCompactedTestStore(t, dir, now)
	defer st.Close()

	st.Lock()
	relDone, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	relItems, err := st.AcquireItems()
	if err != nil {
		relDone()
		st.Unlock()
		t.Fatal(err)
	}

	const (
		newEntryID = "e-meadow-order-check"
		newItemID  = "i-meadow-order-check"
		newDoneKey = "done-meadow-order-check"
	)
	st.PutNewEntry(&entry.Entry{
		ID: newEntryID, Facet: entry.Workflow, Grain: entry.Action,
		Text: "Check lantern battery levels before dusk patrol", Status: entry.Candidate,
		First: "2026-11-30", Last: "2026-11-30", Count: 1,
	})
	st.MutateItems()[newItemID] = &Item{
		ID: newItemID, Class: Fact, Claim: "Lantern patrol uses spare batteries from cabin shelf",
		Status: "candidate", FirstSeen: "2026-11-30", LastSeen: "2026-11-30",
	}
	st.PutDone(&Done{
		Key: newDoneKey, Step: "daily", Chat: "chats/meadow-001", Day: "2026-11-30",
		At: now.UTC().Format(time.RFC3339), Raw: newDoneKey + ".json", Prompt: "daily/22", Ruleset: "rules/5",
	})

	hookCalled := false
	simErr := errors.New("simulated crash before done-index flush")
	st.BeforeDoneFlushHook = func() error {
		hookCalled = true
		stateRaw, rerr := os.ReadFile(filepath.Join(dir, "state.json"))
		if rerr != nil {
			t.Errorf("read state.json inside BeforeDoneFlushHook: %v", rerr)
		} else if !strings.Contains(string(stateRaw), newEntryID) {
			t.Errorf("state.json on disk missing %q when BeforeDoneFlushHook ran", newEntryID)
		}
		itemsRaw, ierr := os.ReadFile(filepath.Join(dir, ItemsSidecarFile))
		if ierr != nil {
			t.Errorf("read items-v3.json inside BeforeDoneFlushHook: %v", ierr)
		} else if !strings.Contains(string(itemsRaw), newItemID) {
			t.Errorf("items-v3.json on disk missing %q when BeforeDoneFlushHook ran", newItemID)
		}
		doneRaw, derr := os.ReadFile(filepath.Join(dir, "done-index.jsonl"))
		if derr != nil {
			t.Errorf("read done-index.jsonl inside BeforeDoneFlushHook: %v", derr)
		} else if strings.Contains(string(doneRaw), newDoneKey) {
			t.Errorf("done-index.jsonl already contains %q before done flush step", newDoneKey)
		}
		return simErr
	}

	saveErr := st.Save()
	st.BeforeDoneFlushHook = nil
	if !hookCalled {
		t.Fatal("BeforeDoneFlushHook was not called")
	}
	if !errors.Is(saveErr, simErr) {
		t.Fatalf("Save() err = %v, want %v", saveErr, simErr)
	}
	// Simulate an uncommitted error exit that discards dirty Done before releasing AcquireDone.
	st.DiscardDirtyDone()
	relItems()
	relDone()
	st.Unlock()

	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if re.S.Entries[newEntryID] == nil {
		t.Fatalf("reopened state.json missing entry %q", newEntryID)
	}
	if _, ok, err := re.LookupItem(newItemID); err != nil || !ok {
		t.Fatalf("reopened items-v3.json missing item %q (ok=%v err=%v)", newItemID, ok, err)
	}
	if ok, err := re.DoneHas(newDoneKey); err != nil || ok {
		t.Fatalf("reopened done-index.jsonl must NOT contain %q (ok=%v err=%v)", newDoneKey, ok, err)
	}
}

// TestDiscardDirtyDonePreventsPrematureDoneFlush verifies that discarding dirty Done keys
// before releasing AcquireDone prevents uncommitted keys from leaking into done-index.jsonl
// while preserving previously committed keys.
func TestDiscardDirtyDonePreventsPrematureDoneFlush(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	st := openCompactedTestStore(t, dir, now)
	defer st.Close()

	st.Lock()
	relDone, err := st.AcquireDone()
	if err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.PutDone(&Done{
		Key: "done-uncommitted-abort", Step: "daily", Chat: "chats/meadow-002", Day: "2026-11-30",
		At: now.UTC().Format(time.RFC3339), Raw: "done-uncommitted-abort.json",
	})
	if !st.HasDirtyDone() {
		t.Fatal("HasDirtyDone() = false after PutDone, want true")
	}
	st.DiscardDirtyDone()
	if st.HasDirtyDone() {
		t.Fatal("HasDirtyDone() = true after DiscardDirtyDone, want false")
	}
	relDone()
	st.Unlock()

	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if ok, err := re.DoneHas("done-uncommitted-abort"); err != nil || ok {
		t.Fatalf("uncommitted key leaked into done-index.jsonl: ok=%v err=%v", ok, err)
	}
	if ok, err := re.DoneHas("seed-done"); err != nil || !ok {
		t.Fatalf("committed seed-done key missing after discard: ok=%v err=%v", ok, err)
	}
}
