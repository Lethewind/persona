package machinefile

// Rapid property checks for the machine-file edit CAS decision and the
// canonical path predicates. These pin the optimistic-concurrency and
// boundary invariants the node write path relies on.

import (
	"runtime"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidEditCASDecision covers the replacement gate: force always wins,
// matching revision or matching hash wins, and a drifted revision with a
// different hash is refused.
func TestRapidEditCASDecision(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		revA := rapid.StringMatching(`r[0-9]{1,6}`).Draw(t, "revA")
		revB := rapid.StringMatching(`r[0-9]{1,6}`).Draw(t, "revB")
		shaA := rapid.StringMatching(`[a-f0-9]{8}`).Draw(t, "shaA")
		shaB := rapid.StringMatching(`[a-f0-9]{8}`).Draw(t, "shaB")
		force := rapid.Bool().Draw(t, "force")

		in := EditCASInput{
			Force:           force,
			OpenedRevision:  revA,
			CurrentRevision: revB,
			OpenedSHA:       shaA,
			CurrentSHA:      shaB,
		}
		allowed := EditCASAllowed(in)
		switch {
		case force:
			if !allowed {
				t.Fatal("force must allow the save")
			}
		case revA == revB:
			if !allowed {
				t.Fatal("matching revision must allow the save")
			}
		case shaA == shaB:
			if !allowed {
				t.Fatal("matching hash must allow a touched-but-unchanged save")
			}
		default:
			if allowed {
				t.Fatalf("drifted revision %q->%q and hash %q->%q must refuse", revA, revB, shaA, shaB)
			}
		}

		same := EditCASInput{OpenedRevision: revA, CurrentRevision: revA, OpenedSHA: shaA, CurrentSHA: shaA}
		if !EditCASAllowed(same) {
			t.Fatal("identical version must be allowed")
		}
	})
}

// TestRapidEntryNameBoundary verifies the name predicate accepts safe names
// and rejects separators/traversal/control characters for every generated
// payload.
func TestRapidEntryNameBoundary(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		safe := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._ -]{0,20}`).Draw(t, "safe")
		if strings.ContainsAny(safe, `/\x00`) || safe == "." || safe == ".." || strings.TrimSpace(safe) == "" {
			return
		}
		if err := CheckEntryName(safe); err != nil {
			t.Fatalf("safe name %q rejected: %v", safe, err)
		}

		for _, bad := range []string{"../x", "a/b", "..", ".", "a\x00b", ""} {
			if err := CheckEntryName(bad); err == nil {
				t.Fatalf("bad name %q accepted", bad)
			}
		}
		// Backslash is a separator only on Windows; the predicate mirrors the
		// node workspace check and rejects it there.
		if runtime.GOOS == "windows" {
			if err := CheckEntryName(`a\b`); err == nil {
				t.Fatal("backslash name accepted on windows")
			}
		}
	})
}

// TestRapidInFolderSuffix checks the display-path join always ends in the name
// and a non-root directory is recovered by FolderOf.
func TestRapidInFolderSuffix(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir := rapid.SampledFrom([]string{"~/proj", "~/proj/", "/home/u/docs"}).Draw(t, "dir")
		name := rapid.StringMatching(`[A-Za-z0-9_-]{1,10}`).Draw(t, "name")
		joined := InFolder(dir, name)
		if !strings.HasSuffix(joined, name) {
			t.Fatalf("InFolder(%q,%q)=%q does not end in name", dir, name, joined)
		}
		if got := FolderOf(joined); got != strings.TrimSuffix(dir, "/") {
			t.Fatalf("FolderOf(%q)=%q, want %q", joined, got, strings.TrimSuffix(dir, "/"))
		}
	})
}
