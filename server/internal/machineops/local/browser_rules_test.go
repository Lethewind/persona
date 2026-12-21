package local

// White-box migration of the pure path/name/conflict rules from the node root
// file browser/edit suite (W10-1d1, Refs #33387). These cases are the boundary
// tables that lived in internal/node/fileedit_test.go and the Windows
// validation block of machine_files_write_test.go; the orchestration cases that
// need the Node guard kernel stay in the node root as integration tests and
// exercise this engine through the BrowserHost adapter.

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/machineops/local/fileinfo"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
)

// TestIsSameOrSubdir is the exact table migrated verbatim from node
// fileedit_test.go (same test name and cases).
func TestIsSameOrSubdir(t *testing.T) {
	cases := []struct {
		dir, parent string
		sep         byte
		want        bool
	}{
		{"/a/b", "/a/b", '/', true},
		{"/a/b/c", "/a/b", '/', true},
		{"/a/b2", "/a/b", '/', false},
		{"/a", "/", '/', true},
		{`C:\Users\proj`, `C:\Users\proj`, '\\', true},
		{`C:\Users\proj\sub`, `C:\Users\proj`, '\\', true},
		{`C:\Users\proj2`, `C:\Users\proj`, '\\', false},
		{`C:\Users\proj`, `C:\`, '\\', true},
		{"/a", "", '/', false},
	}
	for _, tc := range cases {
		if got := machinefile.IsSameOrSubdir(tc.dir, tc.parent, tc.sep); got != tc.want {
			t.Errorf("IsSameOrSubdir(%q, %q, %q) = %v, want %v", tc.dir, tc.parent, tc.sep, got, tc.want)
		}
	}
}

// TestKeepMoveCandidatePins pins the "name 2.ext" numbering the move conflict
// policy and trash naming use.
func TestKeepMoveCandidatePins(t *testing.T) {
	if got := KeepMoveCandidate("report", ".txt", 2); got != "report 2.txt" {
		t.Fatalf("candidate = %q", got)
	}
	if got := KeepMoveCandidate("archive.tar", ".gz", 3); got != "archive.tar 3.gz" {
		t.Fatalf("candidate = %q", got)
	}
	// A directory keeps the whole name as the stem and no extension.
	stem, ext := KeepNameParts("proj", true)
	if stem != "proj" || ext != "" {
		t.Fatalf("dir parts = %q,%q", stem, ext)
	}
	// Compound extensions split the same way the node splitName rule does:
	// ".tar.gz" is one compound extension.
	stem, ext = KeepNameParts("bundle.tar.gz", false)
	if stem != "bundle" || ext != ".tar.gz" {
		t.Fatalf("compound parts = %q,%q", stem, ext)
	}
}

// TestNextKeepCandidateWalksOccupied mirrors the bounded keep loop: it returns
// the first candidate the occupied predicate rejects.
func TestNextKeepCandidateWalksOccupied(t *testing.T) {
	occupied := map[string]bool{"a 2.txt": true, "a 3.txt": true}
	got, ok := NextKeepCandidate("a.txt", false, func(c string) bool { return occupied[c] }, 2, 1000)
	if !ok || got != "a 4.txt" {
		t.Fatalf("next = %q,%v want a 4.txt,true", got, ok)
	}
	// An immediately free name is chosen.
	got, ok = NextKeepCandidate("b.txt", false, func(string) bool { return false }, 2, 1000)
	if !ok || got != "b 2.txt" {
		t.Fatalf("next = %q,%v want b 2.txt", got, ok)
	}
}

// TestEditCASMatchesTable is the migrated CAS boundary table.
func TestEditCASMatchesTable(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	later := base.Add(2 * time.Second)
	const sha = "ABCDEF0123456789"
	cases := []struct {
		name           string
		curMtime       time.Time
		expectedMtime  time.Time
		curSHA, expSHA string
		curRev, expRev string
		want           bool
	}{
		{"mtime and sha match", base, base, sha, sha, "r1", "r1", true},
		{"sha case insensitive", base, base, "abcdef0123456789", sha, "", "", true},
		{"mtime drift refused", later, base, sha, sha, "", "", false},
		{"sha drift refused", base, base, "ffffffffffffffff", sha, "", "", false},
		{"revision drift refused", base, base, sha, sha, "r2", "r1", false},
		{"empty expected revision ignored", base, base, sha, sha, "r2", "", true},
		{"expected sha trimmed", base, base, sha, "  " + sha + "  ", "", "", true},
	}
	for _, tc := range cases {
		got := editCASMatches(tc.curMtime, tc.curSHA, tc.curRev, tc.expectedMtime, tc.expSHA, tc.expRev)
		if got != tc.want {
			t.Errorf("%s: editCASMatches = %v want %v", tc.name, got, tc.want)
		}
	}
}

// TestUnixModeKeepsSpecialBits is migrated verbatim from node
// files_info_test.go; it pins setuid/setgid/sticky encoding through the shared
// fileinfo core the node unixMode shim forwards to.
func TestUnixModeKeepsSpecialBits(t *testing.T) {
	if m := fileinfo.UnixMode(os.ModeSetuid | os.ModeSticky | 0o755); m != 0o5755 {
		t.Fatalf("mode %o, want 5755", m)
	}
	if m := fileinfo.UnixMode(os.ModeSetgid | 0o640); m != 0o2640 {
		t.Fatalf("mode %o, want 2640", m)
	}
}

// TestMachineDriveRootsFromWindowsList is migrated verbatim from node
// machine_files_test.go; it pins the NUL-separated UTF-16 drive-list decode.
func TestMachineDriveRootsFromWindowsList(t *testing.T) {
	raw := []uint16{'c', ':', '\\', 0, 'D', ':', '/', 0, 'C', ':', 0, 0}
	got := machinefile.DriveRootsFromUTF16(raw)
	want := []string{`C:\`, `D:\`}
	if !slices.Equal(got, want) {
		t.Fatalf("drive roots = %v, want %v", got, want)
	}
	if got := machinefile.DriveRootsFromUTF16([]uint16{0}); got != nil {
		t.Fatalf("empty list = %v", got)
	}
}
