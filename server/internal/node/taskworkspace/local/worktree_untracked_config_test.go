package local

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// status.showUntrackedFiles=no hides new files from a plain `git status` and from the check `git worktree remove` makes.
// They are still work that an unforced removal must not delete.
func TestUnforcedRemovalKeepsUntrackedFilesTheConfigHides(t *testing.T) {
	n := testService(&Service{home: workspaceTemp(t)})
	repo := workspaceRemote(t, "main")
	workspaceGit(t, repo, "config", "status.showUntrackedFiles", "no")
	dest := filepath.Join(workspaceTemp(t), "checkout")
	workspaceGit(t, repo, "worktree", "add", "-b", "feat/new", "--", dest)
	work := filepath.Join(dest, "new_work.go")
	if err := os.WriteFile(work, []byte("package work\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	st := proto.WorktreeStatus{Path: dest, Branch: "feat/new"}
	ReadStatus(t.Context(), &st, false)
	if st.Dirty != 1 {
		t.Errorf("dirty = %d, want 1: the caller refuses an unforced removal by this count", st.Dirty)
	}
	if _, err := n.RemoveCheckout(t.Context(), st, false, false, nil); err == nil {
		t.Error("an unforced removal went through")
	}
	if _, err := os.Stat(work); err != nil {
		t.Fatalf("the new file is gone: %v", err)
	}
	if res, err := n.RemoveCheckout(t.Context(), st, false, true, nil); err != nil || !res.Removed {
		t.Fatalf("forced removal: %+v, %v", res, err)
	}
}
