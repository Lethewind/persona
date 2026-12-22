package local

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

type linkedHomeHost struct {
	testHost
	home string
	real string
}

func (h linkedHomeHost) VisiblePath(p string) string {
	clean := filepath.Clean(p)
	if clean == h.real {
		return h.home
	}
	prefix := h.real + string(filepath.Separator)
	if strings.HasPrefix(clean, prefix) {
		return filepath.Join(h.home, strings.TrimPrefix(clean, prefix))
	}
	return p
}

func (linkedHomeHost) WorktreeOpened(context.Context, host.Host, *host.Created) {}
func (linkedHomeHost) PaneID(s string) string                                   { return s }

type fakeGeneratedWorktreeHost struct {
	host.Host
	t      *testing.T
	repo   string
	dest   string
	branch string
}

func (fakeGeneratedWorktreeHost) Kind() string { return host.Orca }

func (h fakeGeneratedWorktreeHost) CreateGeneratedWorktree(_ context.Context, _, _ string) (*host.Created, error) {
	workspaceGit(h.t, h.repo, "worktree", "add", "-b", h.branch, "--", h.dest)
	return &host.Created{SpaceID: "sp-1", SlotID: "sl-1", Path: h.dest, Branch: h.branch}, nil
}

func TestWorktreeCreateAutomaticRewritesLinkedHomeGitLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PortableWorktreeLinks leaves Git for Windows links unchanged")
	}
	realHome := resolved(t, t.TempDir())
	linkHome := filepath.Join(resolved(t, t.TempDir()), "home")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(linkHome, "proj")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, repoDir, "init", "-b", "main")
	workspaceGit(t, repoDir, "config", "user.name", "Example")
	workspaceGit(t, repoDir, "config", "user.email", "me@example.com")
	if err := os.WriteFile(filepath.Join(repoDir, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, repoDir, "add", ".")
	workspaceGit(t, repoDir, "commit", "-m", "Initial")

	repo, err := RepoAt(t.Context(), repoDir)
	if err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(linkHome, "trees", "generated")
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		t.Fatal(err)
	}

	n := &Service{
		state: new(State),
		home:  linkHome,
		dir:   filepath.Join(linkHome, ".persona"),
		host:  linkedHomeHost{home: linkHome, real: realHome},
	}
	h := fakeGeneratedWorktreeHost{t: t, repo: repoDir, dest: dest, branch: "feat/generated"}

	res, err := n.WorktreeCreateAutomatic(t.Context(), h, "ws-1", repo, "")
	if err != nil {
		t.Fatalf("WorktreeCreateAutomatic failed: %v", err)
	}
	if res.Path != dest {
		t.Fatalf("WorktreeCreateAutomatic path = %q, want %q", res.Path, dest)
	}

	dotGitBytes, err := os.ReadFile(filepath.Join(dest, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	forward := strings.TrimSpace(strings.TrimPrefix(string(dotGitBytes), "gitdir: "))
	backBytes, err := os.ReadFile(filepath.Join(forward, "gitdir"))
	if err != nil {
		t.Fatal(err)
	}
	back := strings.TrimSpace(string(backBytes))

	homePrefix := linkHome + string(filepath.Separator)
	realPrefix := realHome + string(filepath.Separator)
	for _, link := range []string{forward, back} {
		if !strings.HasPrefix(link, homePrefix) || strings.HasPrefix(link, realPrefix) {
			t.Errorf("worktree git link %q is not rewritten to linked home %q (resolved %q)", link, linkHome, realHome)
		}
	}
	if back != filepath.Join(dest, ".git") {
		t.Errorf("repository back-link = %q, want %q", back, filepath.Join(dest, ".git"))
	}
	workspaceGit(t, dest, "status", "--porcelain")
	if list := workspaceGit(t, repoDir, "worktree", "list", "--porcelain"); strings.Contains(list, "prunable") {
		t.Errorf("worktree reads as prunable:\n%s", list)
	}
}
