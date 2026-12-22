package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func readOrEmpty(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return b
}

// TestTxnFencesWritesAndAbortReloads: inside a transaction no save, event or Items release reaches the committed
// files; an abort drops what was staged and keeps every write fenced until the store is read again, and the read
// brings back exactly what the disk holds.
func TestTxnFencesWritesAndAbortReloads(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Lock()
	defer st.Unlock()
	st.S.Cursors["before"] = "1"
	st.S.Items["i-before"] = &Item{ID: "i-before", Class: Fact, Claim: "placeholder claim", Status: "candidate"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-12-01", false); err != nil {
		t.Fatal(err)
	}
	if err := st.AppendEvents(entry.Event{At: "2026-12-01T00:00:00Z", Kind: "placeholder", Entry: "e-placeholder"}); err != nil {
		t.Fatal(err)
	}
	statePath, eventsPath, itemsPath := filepath.Join(dir, "state.json"), filepath.Join(dir, "events.jsonl"), filepath.Join(dir, "items-v3.json")
	state0, events0, items0 := readOrEmpty(t, statePath), readOrEmpty(t, eventsPath), readOrEmpty(t, itemsPath)
	saves := st.StateSaveCount()

	st.BeginTxn()
	if !st.TxnActive() {
		t.Fatal("no transaction after BeginTxn")
	}
	st.BeginEventBatch()
	st.S.Cursors["during"] = "2"
	for i := 0; i < eventBatchFlushChunk+3; i++ {
		if err := st.AppendEvents(entry.Event{At: "2026-12-02T00:00:00Z", Kind: "placeholder", Entry: "e-placeholder"}); err != nil {
			t.Fatal(err)
		}
	}
	rel, err := st.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	st.S.Items["i-during"] = &Item{ID: "i-during", Class: Fact, Claim: "another placeholder", Status: "candidate"}
	rel()
	if _, ok, err := st.LookupItem("i-during"); err != nil || !ok {
		t.Fatalf("the staged Items are not read during the transaction: %v %v", ok, err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveReleasingLock(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveEpochsOnly(); err != nil {
		t.Fatal(err)
	}
	if err := st.EndEventBatch(); err != nil {
		t.Fatal(err)
	}
	if st.StateSaveCount() != saves || !bytes.Equal(readOrEmpty(t, statePath), state0) {
		t.Fatal("state.json written inside the transaction")
	}
	if !bytes.Equal(readOrEmpty(t, eventsPath), events0) || !bytes.Equal(readOrEmpty(t, itemsPath), items0) {
		t.Fatal("events.jsonl or items-v3.json written inside the transaction")
	}
	if st.TxnFencedWrites() == 0 {
		t.Fatal("no write counted as fenced")
	}

	st.AbortTxn()
	if !st.TxnPoisoned() || !st.TxnActive() {
		t.Fatal("an abort must leave the store poisoned and fenced")
	}
	if _, err := os.Stat(filepath.Join(dir, txnEventsName)); !os.IsNotExist(err) {
		t.Fatalf("staged events left after the abort: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, txnItemsName)); !os.IsNotExist(err) {
		t.Fatalf("staged Items left after the abort: %v", err)
	}
	if err := st.Save(); err != nil || st.StateSaveCount() != saves {
		t.Fatalf("a save went through on the poisoned store: %v", err)
	}
	if err := st.ReloadFromDiskLocked(); err != nil {
		t.Fatal(err)
	}
	if st.TxnPoisoned() || st.TxnActive() {
		t.Fatal("still fenced after the reload")
	}
	if st.S.Cursors["during"] != "" || st.S.Cursors["before"] != "1" {
		t.Fatalf("reloaded cursors = %v", st.S.Cursors)
	}
	if _, ok, _ := st.LookupItem("i-during"); ok {
		t.Fatal("an aborted transaction's Item is still found")
	}
	if !bytes.Equal(readOrEmpty(t, eventsPath), events0) {
		t.Fatal("events.jsonl changed by the abort")
	}
}

// TestTxnCommitPromotesStagedFiles: the commit writes state.json, promotes the staged Items before it and appends the
// staged events (in order, the buffered rest last) after it.
func TestTxnCommitPromotesStagedFiles(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Lock()
	defer st.Unlock()
	st.S.Items["i-before"] = &Item{ID: "i-before", Class: Fact, Claim: "placeholder claim", Status: "candidate"}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CompactState("2026-12-01", false); err != nil {
		t.Fatal(err)
	}
	st.BeginTxn()
	st.BeginEventBatch()
	n := eventBatchFlushChunk + 5
	for i := 0; i < n; i++ {
		if err := st.AppendEvents(entry.Event{At: "2026-12-02T00:00:00Z", Kind: "placeholder", Entry: "e-placeholder"}); err != nil {
			t.Fatal(err)
		}
	}
	rel, err := st.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	st.S.Items["i-during"] = &Item{ID: "i-during", Class: Fact, Claim: "another placeholder", Status: "candidate"}
	rel()
	st.S.Cursors["during"] = "2"
	saves := st.StateSaveCount()
	if err := st.CommitTxn(); err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.FinishTxnEvents(); err != nil {
		t.Fatal(err)
	}
	if err := st.EndEventBatch(); err != nil {
		t.Fatal(err)
	}
	if st.StateSaveCount() != saves+1 {
		t.Fatalf("state saves = %d, want one more than %d", st.StateSaveCount(), saves)
	}
	if _, err := os.Stat(filepath.Join(dir, txnEventsName)); !os.IsNotExist(err) {
		t.Fatalf("staged events left after the commit: %v", err)
	}
	evs, err := st.Events()
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != n {
		t.Fatalf("events after the commit = %d, want %d", len(evs), n)
	}
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	if re.S.Cursors["during"] != "2" {
		t.Fatal("the transaction's change was not committed")
	}
	if _, ok, err := re.LookupItem("i-during"); err != nil || !ok {
		t.Fatalf("the staged Item was not promoted: %v %v", ok, err)
	}
}

// TestTxnReloadFailureLeavesAStateNotNil: a read of the disk that fails after an abort leaves an empty state (never
// nil) and the store still poisoned and fenced; a later read that succeeds brings the committed state back.
func TestTxnReloadFailureLeavesAStateNotNil(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.Lock()
	defer st.Unlock()
	st.S.Cursors["before"] = "1"
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "state.json")
	good, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	st.BeginTxn()
	st.S.Cursors["during"] = "2"
	st.AbortTxn()
	if err := os.WriteFile(statePath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.ReloadFromDiskLocked(); err == nil {
		t.Fatal("a broken state.json read without an error")
	}
	if st.S == nil || st.S.Cursors == nil {
		t.Fatal("a failed reload left the state nil")
	}
	if !st.TxnPoisoned() || !st.TxnActive() {
		t.Fatal("a failed reload lifted the fence")
	}
	saves := st.StateSaveCount()
	if err := st.Save(); err != nil || st.StateSaveCount() != saves {
		t.Fatalf("the empty state was saved: %v", err)
	}
	if err := os.WriteFile(statePath, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.ReloadFromDiskLocked(); err != nil {
		t.Fatal(err)
	}
	if st.S.Cursors["before"] != "1" || st.S.Cursors["during"] != "" || st.TxnPoisoned() {
		t.Fatalf("after the second reload: cursors %v poisoned %v", st.S.Cursors, st.TxnPoisoned())
	}
}
