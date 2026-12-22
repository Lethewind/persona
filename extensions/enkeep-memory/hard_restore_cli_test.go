package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
)

func writeOverviewStateFixture(t *testing.T, path string, st *overview.State) {
	t.Helper()
	b, err := json.MarshalIndent(st, "", " ")
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("write state: %v", err)
	}
}

func readOverviewStateFixture(t *testing.T, path string) *overview.State {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	var st overview.State
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("unmarshal state: %v", err)
	}
	return &st
}

// Tests hard-restore candidate recovery (both Withdrawn != "" and Withdrawn == ""),
// idempotency, strict ov:<10hex> format validation, -export-ids -expect assertion, and -rollback.
func TestHardRestoreCLI_RecoveryIdempotencyExportAndRollback(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, overview.File)

	st := &overview.State{
		Version: 1,
		Patterns: map[string]*overview.Pattern{
			// Branch A: Candidate with Withdrawn == core_stable
			"ov:0000000001": {
				ID: "ov:0000000001", Facet: "interaction", Kind: overview.KindContract,
				Lifecycle: overview.Candidate, Withdrawn: overview.Core,
				Hard: false, Rooted: false, Text: "Water the garden herbs at dawn",
			},
			// Branch B1: Candidate with Withdrawn == "" and no Exception -> Core
			"ov:0000000002": {
				ID: "ov:0000000002", Facet: "interaction", Kind: overview.KindContract,
				Lifecycle: overview.Candidate, Withdrawn: "",
				Hard: false, Rooted: false, Text: "Return library books before Friday",
			},
			// Branch B2: Candidate with Withdrawn == "" and Exception != "" -> Scoped
			"ov:0000000003": {
				ID: "ov:0000000003", Facet: "interaction", Kind: overview.KindContract,
				Lifecycle: overview.Candidate, Withdrawn: "", Exception: "except during winter",
				Hard: false, Rooted: false, Text: "Open the greenhouse vents at noon",
			},
			// Already user_confirmed hard: must not be downgraded to legacy_grandfathered
			"ov:0000000004": {
				ID: "ov:0000000004", Facet: "interaction", Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: true, HardSource: overview.HardSourceUserConfirmed, Rooted: true,
				Text: "Label all kitchen jars",
			},
		},
	}
	writeOverviewStateFixture(t, stateFile, st)
	origBytes, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read orig: %v", err)
	}

	// Bad IDs file must fail immediately.
	badIDs := filepath.Join(dir, "bad-ids.txt")
	if err := os.WriteFile(badIDs, []byte("ov:pattern:0000000001\n"), 0o600); err != nil {
		t.Fatalf("write bad ids: %v", err)
	}
	var buf bytes.Buffer
	if err := hardRestoreCmdWithWriter([]string{"-state", dir, "-ids", badIDs, "-dry-run"}, &buf); err == nil {
		t.Fatalf("expected error for invalid ov:pattern:... ID format")
	}

	// Valid IDs file with comments and blank lines.
	idsFile := filepath.Join(dir, "ids.txt")
	idsContent := "# synthetic hard contract IDs\n\nov:0000000001\nov:0000000002\nov:0000000003\nov:0000000004\n"
	if err := os.WriteFile(idsFile, []byte(idsContent), 0o600); err != nil {
		t.Fatalf("write ids: %v", err)
	}

	// First -apply.
	buf.Reset()
	backupFile := filepath.Join(dir, "backup.json")
	if err := hardRestoreCmdWithWriter([]string{"-state", dir, "-ids", idsFile, "-apply", "-backup", backupFile}, &buf); err != nil {
		t.Fatalf("first -apply failed: %v", err)
	}
	var sum1 hardRestoreSummary
	if err := json.Unmarshal(buf.Bytes(), &sum1); err != nil {
		t.Fatalf("parse summary1: %v", err)
	}
	if sum1.Mode != "apply" || sum1.WouldChange != 3 {
		t.Fatalf("unexpected summary1: %+v", sum1)
	}
	if len(sum1.RestoreCandidateIDs) != 1 || sum1.RestoreCandidateIDs[0] != "ov:0000000001" {
		t.Fatalf("expected restore_candidate_ids=[ov:0000000001], got %v", sum1.RestoreCandidateIDs)
	}
	if len(sum1.RestoreCandidateForcedIDs) != 2 {
		t.Fatalf("expected 2 restore_candidate_forced_ids, got %v", sum1.RestoreCandidateForcedIDs)
	}
	if len(sum1.AlreadyHardIDs) != 1 || sum1.AlreadyHardIDs[0] != "ov:0000000004" {
		t.Fatalf("expected already_hard_ids=[ov:0000000004], got %v", sum1.AlreadyHardIDs)
	}

	after := readOverviewStateFixture(t, stateFile)
	p1 := after.Patterns["ov:0000000001"]
	if p1.Lifecycle != overview.Core || p1.Withdrawn != "" || !p1.Hard || p1.HardSource != overview.HardSourceLegacyGrandfathered || !p1.Rooted {
		t.Fatalf("branch A restore mismatch: %+v", p1)
	}
	p2 := after.Patterns["ov:0000000002"]
	if p2.Lifecycle != overview.Core || !p2.Hard || p2.HardSource != overview.HardSourceLegacyGrandfathered || !p2.Rooted {
		t.Fatalf("branch B1 restore mismatch: %+v", p2)
	}
	p3 := after.Patterns["ov:0000000003"]
	if p3.Lifecycle != overview.Scoped || !p3.Hard || p3.HardSource != overview.HardSourceLegacyGrandfathered || !p3.Rooted {
		t.Fatalf("branch B2 restore mismatch: %+v", p3)
	}
	p4 := after.Patterns["ov:0000000004"]
	if p4.HardSource != overview.HardSourceUserConfirmed {
		t.Fatalf("must not downgrade user_confirmed HardSource, got %q", p4.HardSource)
	}

	// Second -apply must be idempotent (would_change == 0, SHA unchanged).
	buf.Reset()
	if err := hardRestoreCmdWithWriter([]string{"-state", dir, "-ids", idsFile, "-apply"}, &buf); err != nil {
		t.Fatalf("second -apply failed: %v", err)
	}
	var sum2 hardRestoreSummary
	if err := json.Unmarshal(buf.Bytes(), &sum2); err != nil {
		t.Fatalf("parse summary2: %v", err)
	}
	if sum2.WouldChange != 0 || sum2.SHA256Before != sum2.SHA256After {
		t.Fatalf("second -apply not idempotent: %+v", sum2)
	}

	// -rollback restores original bytes.
	buf.Reset()
	if err := hardRestoreCmdWithWriter([]string{"-state", dir, "-rollback", "-backup", backupFile}, &buf); err != nil {
		t.Fatalf("-rollback failed: %v", err)
	}
	rolledBytes, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read rolled back: %v", err)
	}
	if !bytes.Equal(origBytes, rolledBytes) {
		t.Fatalf("rollback did not restore original state bytes")
	}

	// -export-ids -expect 4 fails on 3, succeeds on 4.
	exportSrc := filepath.Join(dir, "cold-backup.json")
	exportOut := filepath.Join(dir, "exported.txt")
	expSt := &overview.State{Version: 1, Patterns: map[string]*overview.Pattern{}}
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("ov:%010x", i)
		expSt.Patterns[id] = &overview.Pattern{
			ID: id, Facet: "interaction", Kind: overview.KindContract, Lifecycle: overview.Core, Hard: true,
		}
	}
	writeOverviewStateFixture(t, exportSrc, expSt)
	buf.Reset()
	if err := hardRestoreCmdWithWriter([]string{"-export-ids", "-from", exportSrc, "-out", exportOut, "-expect", "4"}, &buf); err == nil {
		t.Fatalf("expected -export-ids -expect 4 to fail when only 3 contracts exist")
	}
	id4 := fmt.Sprintf("ov:%010x", 4)
	expSt.Patterns[id4] = &overview.Pattern{
		ID: id4, Facet: "interaction", Kind: overview.KindContract, Lifecycle: overview.Scoped, Hard: true,
	}
	writeOverviewStateFixture(t, exportSrc, expSt)
	buf.Reset()
	if err := hardRestoreCmdWithWriter([]string{"-export-ids", "-from", exportSrc, "-out", exportOut, "-expect", "4"}, &buf); err != nil {
		t.Fatalf("expected -export-ids -expect 4 to succeed with 4 contracts: %v", err)
	}
	exported, err := parseHardRestoreIDsFile(exportOut)
	if err != nil || len(exported) != 4 {
		t.Fatalf("expected 4 valid exported IDs, got len=%d err=%v", len(exported), err)
	}

	// Empty IDs file and empty {} rollback backup must be rejected.
	emptyIDs := filepath.Join(dir, "empty-ids.txt")
	if err := os.WriteFile(emptyIDs, []byte("# comments only\n\n"), 0o600); err != nil {
		t.Fatalf("write empty ids: %v", err)
	}
	if err := hardRestoreCmdWithWriter([]string{"-state", dir, "-ids", emptyIDs, "-dry-run"}, &buf); err == nil {
		t.Fatalf("expected empty ids file to fail")
	}
	emptyBackup := filepath.Join(dir, "empty-backup.json")
	if err := os.WriteFile(emptyBackup, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("write empty backup: %v", err)
	}
	if err := hardRestoreCmdWithWriter([]string{"-state", dir, "-rollback", "-backup", emptyBackup}, &buf); err == nil {
		t.Fatalf("expected empty {} rollback backup to be rejected")
	}
}

// Tests enkeep-memory.serve.lock LOCK_SH allowing multiple service instances,
// blocking hard-restore -apply and -rollback (LOCK_EX), and allowing hard-restore
// after unlock even when the empty lock file remains on disk.
func TestServeLockSharedExclusiveMutualExclusion(t *testing.T) {
	dir := t.TempDir()
	stateFile := filepath.Join(dir, overview.File)
	backupFile := filepath.Join(dir, "backup.json")
	idsFile := filepath.Join(dir, "ids.txt")

	st := &overview.State{
		Version: 1,
		Patterns: map[string]*overview.Pattern{
			"ov:0000000001": {
				ID: "ov:0000000001", Facet: "interaction", Kind: overview.KindContract,
				Lifecycle: overview.Core, Hard: false, Rooted: false, Text: "Keep pantry tidy",
			},
		},
	}
	writeOverviewStateFixture(t, stateFile, st)
	writeOverviewStateFixture(t, backupFile, st)
	if err := os.WriteFile(idsFile, []byte("ov:0000000001\n"), 0o600); err != nil {
		t.Fatalf("write ids: %v", err)
	}

	// 1) Acquire first LOCK_SH and second LOCK_SH (multiple service instances coexist).
	lock1, err := acquireServeSharedLock(dir)
	if err != nil {
		t.Fatalf("first LOCK_SH failed: %v", err)
	}
	lock2, err := acquireServeSharedLock(dir)
	if err != nil {
		releaseServeLock(lock1)
		t.Fatalf("second LOCK_SH must succeed alongside first LOCK_SH: %v", err)
	}

	// 2) hard-restore -apply and -rollback must both be rejected while LOCK_SH is held.
	var buf bytes.Buffer
	err = hardRestoreCmdWithWriter([]string{"-state", dir, "-ids", idsFile, "-apply"}, &buf)
	if err == nil || !strings.Contains(err.Error(), "service is running or draining") {
		releaseServeLock(lock2)
		releaseServeLock(lock1)
		t.Fatalf("expected -apply to be rejected under LOCK_SH, got: %v", err)
	}
	err = hardRestoreCmdWithWriter([]string{"-state", dir, "-rollback", "-backup", backupFile}, &buf)
	if err == nil || !strings.Contains(err.Error(), "service is running or draining") {
		releaseServeLock(lock2)
		releaseServeLock(lock1)
		t.Fatalf("expected -rollback to be rejected under LOCK_SH, got: %v", err)
	}

	// 3) Release both shared locks, leaving the empty lock file on disk.
	releaseServeLock(lock2)
	releaseServeLock(lock1)
	if _, statErr := os.Stat(filepath.Join(dir, serveLockFile)); statErr != nil {
		t.Fatalf("expected leftover lock file to remain on disk: %v", statErr)
	}

	// hard-restore -apply must succeed now (checks flock only, not file existence).
	buf.Reset()
	if err := hardRestoreCmdWithWriter([]string{"-state", dir, "-ids", idsFile, "-apply"}, &buf); err != nil {
		t.Fatalf("expected -apply to succeed after LOCK_SH release: %v", err)
	}
}
