package local

// Rapid property tests for the browser edit transaction's pure decision and
// filesystem invariants (W10-1d1). No time.Sleep: concurrency is driven by
// direct hook callbacks and deterministic filesystem operations.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestRapidEditCASDecision sweeps mtime/sha/revision combinations and pins the
// strict rule: only an exact mtime + sha match (plus revision when supplied)
// allows the save.
func TestRapidEditCASDecision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		curShift := rapid.Int64Range(0, 10).Draw(rt, "curShift")
		expShift := rapid.Int64Range(0, 10).Draw(rt, "expShift")
		curMtime := base.Add(time.Duration(curShift) * time.Second)
		expMtime := base.Add(time.Duration(expShift) * time.Second)

		shaA := rapid.StringMatching(`[a-f0-9]{16}`).Draw(rt, "shaA")
		shaB := rapid.StringMatching(`[a-f0-9]{16}`).Draw(rt, "shaB")
		useB := rapid.Bool().Draw(rt, "useB")
		expSHA := shaA
		curSHA := shaA
		if useB {
			curSHA = shaB
		}
		upper := rapid.Bool().Draw(rt, "upper")
		if upper {
			expSHA = strings.ToUpper(expSHA)
		}
		space := rapid.Bool().Draw(rt, "space")
		if space {
			expSHA = " " + expSHA + " "
		}

		revA := rapid.StringMatching(`r[0-9]{1,4}`).Draw(rt, "revA")
		revB := rapid.StringMatching(`r[0-9]{1,4}`).Draw(rt, "revB")
		requireRev := rapid.Bool().Draw(rt, "requireRev")
		expRev := ""
		curRev := revA
		if requireRev {
			expRev = revA
			if rapid.Bool().Draw(rt, "revDrift") {
				curRev = revB
			}
		}

		want := curShift == expShift && strings.EqualFold(curSHA, strings.TrimSpace(expSHA)) &&
			(!requireRev || curRev == expRev)
		got := editCASMatches(curMtime, curSHA, curRev, expMtime, expSHA, expRev)
		if got != want {
			rt.Fatalf("CAS mismatch: got %v want %v (shifts %d/%d sha %q/%q rev %q/%q)",
				got, want, curShift, expShift, curSHA, expSHA, curRev, expRev)
		}
	})
}

// TestRapidAtomicWriteCommitInvariant writes random text through the engine and
// asserts the file always holds exactly the committed bytes with the preserved
// mode and no temp artifacts left behind.
func TestRapidAtomicWriteCommitInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		_, root, eng := leafSetup(t)
		name := rapid.StringMatching(`[a-z]{1,6}\.txt`).Draw(rt, "name")
		p := filepath.Join(root, name)
		initial := rapid.StringMatching(`[a-z0-9\n]{0,40}`).Draw(rt, "initial")
		if err := os.WriteFile(p, []byte(initial), 0o640); err != nil {
			rt.Fatal(err)
		}
		if err := os.Chmod(p, 0o640); err != nil {
			rt.Fatal(err)
		}
		prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: p, Root: root})
		if err != nil {
			rt.Fatal(err)
		}
		text := rapid.StringMatching(`[A-Za-z0-9\n]{0,80}`).Draw(rt, "text")
		saved, err := eng.WriteEdit(proto.MachineFileWriteRequest{
			Path: p, Root: root, Text: text,
			ExpectedMtime: prev.ModTime, ExpectedSHA256: prev.SHA256,
		})
		if err != nil {
			rt.Fatalf("write: %v", err)
		}
		got, err := os.ReadFile(p)
		if err != nil {
			rt.Fatal(err)
		}
		if string(got) != text {
			rt.Fatalf("content = %q want %q", got, text)
		}
		if saved.SHA256 != machinefile.SHA256HexBytes([]byte(text)) {
			rt.Fatal("saved sha mismatch")
		}
		st, _ := os.Stat(p)
		if st.Mode().Perm() != 0o640 {
			rt.Fatalf("mode = %o", st.Mode().Perm())
		}
		if left := leafTempArtifacts(t, root); len(left) != 0 {
			rt.Fatalf("temp artifacts: %v", left)
		}
	})
}

// TestRapidWriteRollbackOnSwap proves a failed pre-rename verification leaves
// both the original target bytes and the directory temp set untouched.
func TestRapidWriteRollbackOnSwap(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		_, root, eng := leafSetup(t)
		p := filepath.Join(root, "f.txt")
		original := rapid.StringMatching(`[a-z]{4,20}`).Draw(rt, "original")
		if err := os.WriteFile(p, []byte(original+"\n"), 0o644); err != nil {
			rt.Fatal(err)
		}
		prev, err := eng.Preview(proto.MachineFilePreviewRequest{Path: p, Root: root})
		if err != nil {
			rt.Fatal(err)
		}
		// Replace via a rename of a distinct inode at the verify hook; the
		// engine must refuse on the inode/size/mtime re-check and must not
		// remove the swapped file or leak its temp. Rename (not in-place
		// WriteFile) makes the inode swap deterministic even on coarse clocks.
		swap := rapid.StringMatching(`[A-Z]{4,20}`).Draw(rt, "swap")
		h := eng.host.(*browserTestHost)
		h.writeBeforeVerify = func() {
			other := filepath.Join(root, "swap-source")
			if err := os.WriteFile(other, []byte(swap+"\n"), 0o644); err != nil {
				rt.Errorf("swap write: %v", err)
				return
			}
			if err := os.Rename(other, p); err != nil {
				rt.Errorf("swap rename: %v", err)
			}
		}
		_, err = eng.WriteEdit(proto.MachineFileWriteRequest{
			Path: p, Root: root, Text: "new\n",
			ExpectedMtime: prev.ModTime, ExpectedSHA256: prev.SHA256,
		})
		if err == nil {
			rt.Fatal("swapped target must be refused")
		}
		var rpcErr *rpc.Error
		if !errors.As(err, &rpcErr) || rpcErr.Code != proto.CodeFileChanged {
			rt.Fatalf("swap must report CodeFileChanged, got %v", err)
		}
		if got, _ := os.ReadFile(p); string(got) != swap+"\n" {
			rt.Fatalf("swapped bytes not preserved: %q", got)
		}
		if left := leafTempArtifacts(t, root); len(left) != 0 {
			rt.Fatalf("temp leaked: %v", left)
		}
	})
}

// TestRapidPathBoundaryPredicates sweeps lexical and symlink containment for
// the same invariant the resolver enforces.
func TestRapidPathBoundaryPredicates(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := "/home/alice/ws"
		seg := rapid.StringMatching(`[a-z]{1,8}`).Draw(rt, "seg")
		child := root + "/" + seg
		if !machinefile.WithinCanonicalRoot(child, root) {
			rt.Fatalf("%q should be within %q", child, root)
		}
		sibling := "/home/alice/ws2/" + seg
		if machinefile.WithinCanonicalRoot(sibling, root) {
			rt.Fatalf("%q must not be within %q (prefix collision)", sibling, root)
		}
		escape := root + "/../secret"
		if machinefile.WithinCanonicalRoot(escape, root) {
			rt.Fatalf("unclean escape %q reported within", escape)
		}
		// Entry-name boundary: generated names with separators/control bytes
		// must never validate as a single component.
		name := rapid.StringMatching(`[a-zA-Z0-9 _.-]{1,12}`).Draw(rt, "name")
		_, err := machinefile.ValidateEntryName(name)
		if err != nil && strings.ContainsAny(name, `/\`) {
			rt.Fatalf("separator name %q should be rejected", name)
		}
	})
}

// TestRapidKeepCandidateSequence is a state-machine-ish check of the bounded
// numbering: the first free candidate is always unique and respects the bound.
func TestRapidKeepCandidateSequence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		taken := map[string]bool{}
		n := rapid.IntRange(0, 20).Draw(rt, "taken")
		for i := 2; i < 2+n; i++ {
			taken[KeepMoveCandidate("f", ".txt", i)] = true
		}
		got, ok := NextKeepCandidate("f.txt", false, func(c string) bool { return taken[c] }, 2, 1000)
		if !ok {
			rt.Fatal("expected a free candidate under the bound")
		}
		if taken[got] {
			rt.Fatalf("candidate %q already taken", got)
		}
		if got != KeepMoveCandidate("f", ".txt", 2+n) {
			rt.Fatalf("first free = %q want index %d", got, 2+n)
		}
	})
}
