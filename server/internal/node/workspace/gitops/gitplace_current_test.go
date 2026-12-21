package gitops

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// #26986: a session that starts in the main checkout but whose agent has since cd'd into a linked worktree must
// carry the current place separately: the start fields stay the grouping anchor, the current_* fields drive the
// composer branch line and the Git panel.
func TestFillCurrentGitPlaceFollowsCwdIntoLinkedWorktree(t *testing.T) {
	base := physicalTempDir(t)
	writeGitFile(t, filepath.Join(base, ".git"), "") // stop discovery at the fixture boundary
	repo := filepath.Join(base, "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	awaitGitPlace(t, gitPlaces, repo)

	tree := filepath.Join(repo, ".worktrees", "feat")
	meta := filepath.Join(repo, ".git", "worktrees", "feat")
	writeGitFile(t, filepath.Join(tree, ".git"), "gitdir: "+meta+"\n")
	writeGitFile(t, filepath.Join(meta, "commondir"), "../..\n")
	writeGitFile(t, filepath.Join(meta, "HEAD"), "ref: refs/heads/me/feat\n")
	awaitGitPlace(t, gitPlaces, tree)

	s := proto.Session{Cwd: repo, Worktree: repo, Branch: "main", RepoRoot: repo}
	fillCurrentGitPlace(&s, tree)

	cwd, wt, branch := s.CurrentGitPlace()
	if branch != "me/feat" {
		t.Fatalf("current branch = %q, want me/feat", branch)
	}
	if wt != tree {
		t.Fatalf("current worktree = %q, want %q", wt, tree)
	}
	if cwd != tree {
		t.Fatalf("current cwd = %q, want %q", cwd, tree)
	}
	// The start placement is untouched.
	if s.Worktree != repo || s.Branch != "main" || s.Cwd != repo || s.RepoRoot != repo {
		t.Fatalf("start placement drifted: %+v", s)
	}
}

// When the observed current directory is the start directory (same spelling or a symlink alias), no sparse hierarchy
// is allocated: ordinary rows must not grow wire metadata.
func TestFillCurrentGitPlaceNoopAtStart(t *testing.T) {
	repo := filepath.Join(physicalTempDir(t), "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	awaitGitPlace(t, gitPlaces, repo)

	s := proto.Session{Cwd: repo}
	fillCurrentGitPlace(&s, repo+"/")
	if s.Hierarchy != nil {
		t.Fatalf("same cwd allocated hierarchy: %+v", s.Hierarchy)
	}

	// A symlink alias of the start directory is the same place.
	if link := filepath.Join(filepath.Dir(repo), "app-link"); os.Symlink(repo, link) == nil {
		defer os.Remove(link)
		fillCurrentGitPlace(&s, link)
		if s.Hierarchy != nil {
			t.Fatalf("symlink-equal cwd allocated hierarchy: %+v", s.Hierarchy)
		}
	}
}

// A current directory that is not inside any git repository is not published: the panel falls back to the start cwd.
func TestFillCurrentGitPlaceNonRepo(t *testing.T) {
	plain := filepath.Join(physicalTempDir(t), "notes")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	s := proto.Session{Cwd: filepath.Join(physicalTempDir(t), "repo")}
	fillCurrentGitPlace(&s, plain)
	if _, _, branch := s.CurrentGitPlace(); branch != "" {
		t.Fatalf("non-repo current place published: %q", branch)
	}
}

// A cd into a subfolder of the SAME worktree changes cwd but not branch/worktree: no current fields are emitted,
// otherwise ordinary navigation would allocate sparse metadata and grow every row.
func TestFillCurrentGitPlaceSameTreeSubfolderNoop(t *testing.T) {
	base := physicalTempDir(t)
	writeGitFile(t, filepath.Join(base, ".git"), "")
	repo := filepath.Join(base, "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	if err := os.MkdirAll(filepath.Join(repo, "web", "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	awaitGitPlace(t, gitPlaces, repo)

	s := proto.Session{Cwd: repo, Worktree: repo, Branch: "main", RepoRoot: repo}
	fillCurrentGitPlace(&s, filepath.Join(repo, "web", "src"))
	if s.Hierarchy != nil {
		t.Fatalf("same-tree subfolder allocated current place: %+v", s.Hierarchy)
	}
}

// A separate clone of a different repository must not be published as a current worktree of the start repo (ARK P3):
// its git root differs from the start RepoRoot, so the cross-repository navigation is left to the start place.
func TestFillCurrentGitPlaceSeparateCloneNotAWorktree(t *testing.T) {
	base := physicalTempDir(t)
	writeGitFile(t, filepath.Join(base, ".git"), "")
	repo := filepath.Join(base, "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	awaitGitPlace(t, gitPlaces, repo)
	other := filepath.Join(base, "other-clone")
	writeGitFile(t, filepath.Join(other, ".git", "HEAD"), "ref: refs/heads/dev\n")
	awaitGitPlace(t, gitPlaces, other)

	s := proto.Session{Cwd: repo, RepoRoot: repo, Worktree: repo, Branch: "main"}
	fillCurrentGitPlace(&s, other)
	if _, _, branch := s.CurrentGitPlace(); branch != "" {
		t.Fatalf("separate repository published as current worktree: %+v", s.Hierarchy)
	}
}

// Assistant rows and empty/relative observations are ignored.
func TestFillCurrentGitPlaceGuards(t *testing.T) {
	repo := filepath.Join(physicalTempDir(t), "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	awaitGitPlace(t, gitPlaces, repo)

	assistant := proto.Session{Cwd: repo, Assistant: true}
	fillCurrentGitPlace(&assistant, repo)
	if assistant.Hierarchy != nil {
		t.Fatal("assistant row got a current git place")
	}
	rel := proto.Session{Cwd: repo}
	fillCurrentGitPlace(&rel, "rel/path")
	if rel.Hierarchy != nil {
		t.Fatal("relative current cwd accepted")
	}
	var nilS *proto.Session
	fillCurrentGitPlace(nilS, repo) // must not panic
}
