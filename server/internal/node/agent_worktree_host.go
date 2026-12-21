package node

// A new agent in a Git worktree of its own (#6115, docs/integrations/terminal.md "A new agent in a worktree"): worktree.add makes one
// of the repository a folder is in, under the directory the computer already puts this repository's checkouts in (#2431,
// worktreesDir), on a branch of its own (persona/<the agent's name>), and opens nothing: the agent's start opens its
// workspace. worktree.status tells whether a folder is such a worktree and what removing it would lose; worktree.remove
// takes one of them away when the agent is closed and the user says so. Nothing is forced unless the user confirmed it
// (force): uncommitted changes, or a branch with commits the main checkout's branch lacks, are refusals first.

import (
	"context"
	"maps"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func (n *Node) worktreeAdd(ctx context.Context, kind, cwd, branch, nameHint string) (proto.WorktreeAdded, error) {
	var res proto.WorktreeAdded
	// On an engine runtime (Paseo) the runtime makes it, as a workspace of its own its start then finds
	// (runtimeworkspaces.go): a bare git worktree would be a folder it files under a project of its own.
	if rt, runtime, err := n.worktreeRuntime(ctx, kind); runtime {
		if err != nil {
			return res, refusal("worktree_failed", err.Error(), nil)
		}
		return n.runtimeWorktreeAdd(ctx, rt, cwd, branch, nameHint)
	}
	dir := proto.ExpandHome(strings.TrimSpace(cwd), n.home)
	if dir == "" || !filepath.IsAbs(dir) {
		return res, refusal("not_a_repository", "the folder is not in a Git repository", nil)
	}
	repo, err := localws.RepoAt(ctx, dir)
	if err != nil {
		return res, refusal("not_a_repository", "the folder is not in a Git repository", nil)
	}
	h, _ := n.hostOfKind(kind) // the host's checkouts directory; without one, herdr's
	branch = strings.TrimSpace(branch)
	// On Orca, Orca makes it, under the Orca worktree the folder is (hostorca_agentworktree.go).
	if o, ok := h.(*orcaHost); ok {
		if res, done, err := n.orcaAgentWorktreeAdd(ctx, o, repo, branch, nameHint); done {
			return res, err
		}
	}
	return n.localWorkspace().AddAgentWorktree(ctx, h, repo, branch, nameHint)
}

func (n *Node) worktreeStatus(ctx context.Context, kind, cwd string) (proto.WorktreeStatus, error) {
	rt, runtime, _ := n.worktreeRuntime(ctx, kind)
	return n.worktreeStatusOn(ctx, kind, cwd, rt, runtime)
}

// worktreeStatusOn is worktreeStatus where rt makes kind's worktrees (runtime: an engine runtime, nil when it cannot;
// not runtime: a terminal host, whose worktrees the node makes itself).
func (n *Node) worktreeStatusOn(ctx context.Context, kind, cwd string, rt *runtimeConn, runtime bool) (proto.WorktreeStatus, error) {
	var st proto.WorktreeStatus
	dir := proto.ExpandHome(strings.TrimSpace(cwd), n.home)
	if dir == "" || !filepath.IsAbs(dir) {
		return st, nil
	}
	repo, err := localws.RepoAt(ctx, dir) // its root is git's top level, in native form
	if err != nil {
		return st, nil
	}
	st.Path, st.Branch = repo.Root(), repo.Branch()
	var h host.Host
	if runtime {
		st.Checkouts = n.runtimeCheckoutsOf(ctx, rt, st.Path) // the runtime's folder ("" when it cannot say)
	} else {
		h, _ = n.hostOfKind(kind)
		st.Checkouts = n.localWorkspace().CheckoutsDir(h, repo.Name())
	}
	gitDir, err1 := localws.AbsGit(ctx, st.Path, "--git-dir")
	common, err2 := localws.AbsGit(ctx, st.Path, "--git-common-dir")
	if err1 != nil || err2 != nil || gitDir == common {
		return st, nil // the main checkout, not a linked worktree
	}
	st.Worktree = true
	// A runtime's worktree is its workspace too: Persona's to remove only when it is the folder of a worktree workspace
	// the runtime made, which worktree.remove then has the runtime archive (runtimeAgentWorktreeRemove); removing only
	// the checkout would leave the runtime a workspace in a folder that is gone.
	if runtime {
		_, st.Ours = rt.ownedWorktreeAt(st.Path)
	} else {
		st.Ours = within(realPath(st.Path), realPath(st.Checkouts))
		// On Orca: any linked worktree Orca made, wherever its workspace folder is (worktreeRemove has Orca remove it).
		if o, ok := h.(*orcaHost); ok && !st.Ours {
			st.Ours = o.agentWorktreeAt(ctx, st.Path) != nil
		}
	}
	localws.ReadStatus(ctx, &st, !runtime)
	return st, nil
}

// absGit is a rev-parse path option's answer as an absolute, clean path (git before 2.31 has no --path-format).
func (n *Node) worktreeRemove(ctx context.Context, kind, path string, deleteBranch, force bool) (proto.WorktreeRemoved, error) {
	var res proto.WorktreeRemoved
	p := proto.ExpandHome(strings.TrimSpace(path), n.home)
	if filepath.IsAbs(p) {
		if err := n.localWorkspace().GuardBackendDeletion(p); err != nil {
			return res, err
		}
	}
	rt, runtime, _ := n.worktreeRuntime(ctx, kind)
	// A reviewer's copy is a plain worktree in the node's own checkouts folder on every engine, and goes the way the node
	// made it (reviewsnapshot.go). An engine runtime made no workspace of it, so the runtime's way refused it as
	// not_our_worktree, which the manager reads as gone already: every copy stayed on the disk (#8135).
	if runtime && n.isReviewCopy(ctx, kind, p) {
		rt, runtime = nil, false
	}
	if runtime { // the checks and the runtime's archive, inside the hub's 150 s
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, runtimeRemoveDeadline)
		defer cancel()
	}
	st, err := n.worktreeStatusOn(ctx, kind, p, rt, runtime)
	if err != nil {
		return res, err
	}
	if !st.Worktree || !st.Ours || st.Root == "" || realPath(filepath.Clean(p)) != realPath(st.Path) {
		return res, refusal("not_our_worktree", "this folder is not a worktree Persona made", nil)
	}
	if n.agentRunsIn(st.Path) {
		return res, refusal("worktree_in_use", "an agent still runs in this worktree", nil)
	}
	if st.Dirty > 0 && !force {
		return res, refusal("worktree_dirty", "the worktree has uncommitted changes", map[string]any{"dirty": st.Dirty})
	}
	if deleteBranch && st.Unmerged > 0 && !force {
		return res, refusal("worktree_unmerged", "the branch has commits that are not on the main branch",
			map[string]any{"unmerged": st.Unmerged, "main_branch": st.MainBranch})
	}
	if runtime { // ours: a worktree workspace the runtime made
		return n.runtimeAgentWorktreeRemove(ctx, rt, st, deleteBranch, force)
	}
	// One of Orca's worktrees goes through Orca, which then drops it from its sidebar (hostorca_agentworktree.go). One
	// Orca holds as a project of its own (a folder project's, made with Git, #13363) goes the git way, and Orca then
	// forgets the project.
	var forget func()
	if h, _ := n.hostOfKind(kind); h != nil {
		if o, ok := h.(*orcaHost); ok {
			if w := o.agentWorktreeAt(ctx, st.Path); w != nil {
				if project := o.orcaProjectRootAt(ctx, w); project != "" {
					if len(w.ChildWorktreeIDs) > 0 {
						return res, refusal("worktree_failed", composerError(ctx, "children").Error(), nil)
					}
					forget = func() {
						if err := o.c.RepoRemove(ctx, project); err != nil {
							n.logf("worktree %s: removed, but Orca still lists its project: %v", st.Path, err)
						}
						_ = n.refreshHosts(ctx, o) // the worktree leaves the workspaces
					}
				} else if res, done, err := n.orcaAgentWorktreeRemove(ctx, o, w, deleteBranch, force); done {
					return res, err
				}
			}
		}
	}
	return n.localWorkspace().RemoveCheckout(ctx, st, deleteBranch, force, forget)
}

// agentRunsIn: a live agent's folder is dir or inside it.
func (n *Node) agentRunsIn(dir string) bool {
	_, _, ok := n.agentRunningIn(dir)
	return ok
}

// agentRunningIn returns a live agent's session id and directory when it runs in dir or inside it.
func (n *Node) agentRunningIn(dir string) (string, string, bool) {
	id, cwd, _ := n.workspaceAgent(dir)
	return id, cwd, cwd != ""
}

func (n *Node) workspaceAgent(dir string) (string, string, string) {
	d := realPath(filepath.Clean(dir))
	n.mu.Lock()
	agents := maps.Clone(n.agents)
	n.mu.Unlock()
	for id, a := range agents {
		if a.AgentStatus == proto.StatusOffline {
			continue
		}
		for _, cwd := range []string{a.Cwd, a.ForegroundCwd} {
			if cwd != "" && within(realPath(filepath.Clean(cwd)), d) {
				return id, cwd, firstOf(a.Name, a.Title)
			}
		}
	}
	return "", "", ""
}
