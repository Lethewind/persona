package node

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/workspace/gitops"
	"github.com/nwverse/persona/server/internal/proto"
)

// End-to-end #26986: a live Claude pane whose shell started in the main checkout and whose transcript records a
// later Bash `cd` into a linked worktree must publish current_* on the listed row while the start git place keeps
// the grouping anchor.
func TestSessionListCurrentGitPlaceAfterCd(t *testing.T) {
	n, _, home := herdrNode(t)
	repo := filepath.Join(home, "work", "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	tree := filepath.Join(repo, ".worktrees", "feat")
	meta := filepath.Join(repo, ".git", "worktrees", "feat")
	writeGitFile(t, filepath.Join(tree, ".git"), "gitdir: "+meta+"\n")
	writeGitFile(t, filepath.Join(meta, "commondir"), "../..\n")
	writeGitFile(t, filepath.Join(meta, "HEAD"), "ref: refs/heads/me/feat\n")
	awaitGitPlace(t, gitops.GitPlaces, repo)
	awaitGitPlace(t, gitops.GitPlaces, tree)

	const id = "0d000000-0000-4000-8000-0000000000aa"
	writeDrift(t, home, id, repo, tree)

	n.agents[id] = host.Agent{Agent: "claude", Cwd: repo, AgentStatus: proto.StatusWorking}
	n.onAgentsList = map[string]bool{id: true}

	var row *proto.Session
	rows := n.sessionList(context.Background(), false)
	for i := range rows {
		if rows[i].SessionID == id {
			row = &rows[i]
			break
		}
	}
	if row == nil {
		t.Fatal("cd session was not listed")
	}
	cwd, wt, branch := row.CurrentGitPlace()
	if branch != "me/feat" {
		t.Fatalf("current branch = %q, want me/feat (current_cwd=%q)", branch, cwd)
	}
	if !sameOnDisk(wt, tree) { // git names worktrees by their path on disk
		t.Fatalf("current worktree = %q, want %q", wt, tree)
	}
	// The start placement / grouping anchor is unchanged.
	if row.Branch != "main" || !sameOnDisk(row.Worktree, repo) {
		t.Fatalf("start place drifted: branch=%q worktree=%q cwd=%q", row.Branch, row.Worktree, row.Cwd)
	}
}

// Without a transcript cd (the common case), no current_* hierarchy is emitted at all.
func TestSessionListNoCurrentPlaceWhenStillAtStart(t *testing.T) {
	n, _, home := herdrNode(t)
	repo := filepath.Join(home, "work", "app")
	writeGitFile(t, filepath.Join(repo, ".git", "HEAD"), "ref: refs/heads/main\n")
	awaitGitPlace(t, gitops.GitPlaces, repo)

	const id = "0d000000-0000-4000-8000-0000000000bb"
	writeDrift(t, home, id, repo, repo)

	n.agents[id] = host.Agent{Agent: "claude", Cwd: repo, AgentStatus: proto.StatusWorking}
	n.onAgentsList = map[string]bool{id: true}

	for _, s := range n.sessionList(context.Background(), false) {
		if s.SessionID != id {
			continue
		}
		if _, _, branch := s.CurrentGitPlace(); branch != "" {
			t.Fatalf("unexpected current place on start dir: %+v", s.Hierarchy)
		}
		return
	}
	t.Fatal("session not listed")
}
