package managedworkspace

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReclaimFcntlLocks(t *testing.T) {
	wt, common := reclaimRepo(t)
	for _, cmd := range []int{unix.F_SETLK, unix.F_OFD_SETLK} {
		f, err := os.Create(filepath.Join(common, "example.lock"))
		if err != nil {
			t.Fatal(err)
		}
		lock := unix.Flock_t{Type: unix.F_WRLCK, Start: 17, Len: 1}
		if err := unix.FcntlFlock(f.Fd(), cmd, &lock); err != nil {
			t.Fatal(err)
		}
		code, reason := CheckReclaim(t.Context(), wt, common)
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if code != "worktree_locked" || reason != "example.lock" {
			t.Fatalf("fcntl %d: %q %q", cmd, code, reason)
		}
		if got := ReclaimProblem(t.Context(), wt, common); got != "" {
			t.Fatal(got)
		}
	}
}
