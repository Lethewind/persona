package local

// A new agent in a Git worktree of its own (#6115, docs/integrations/terminal.md "A new agent in a worktree"): worktree.add makes one
// of the repository a folder is in, under the directory the computer already puts this repository's checkouts in (#2431,
// CheckoutsDir), on a branch of its own (persona/<the agent's name>), and opens nothing: the agent's start opens its
// workspace. worktree.status tells whether a folder is such a worktree and what removing it would lose; worktree.remove
// takes one of them away when the agent is closed and the user says so. Nothing is forced unless the user confirmed it
// (force): uncommitted changes, or a branch with commits the main checkout's branch lacks, are refusals first.

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/proto"
)

// agentBranchPrefix is the branch prefix of a new agent's worktree.
const agentBranchPrefix = "persona/"

// MaxSlug bounds the part of a branch taken from the agent's name.
const MaxSlug = 40

// AgentBranch is the branch a new agent's worktree gets from its name: persona/<slug>, "agent" when the name has no
// ASCII letters or digits.
func AgentBranch(nameHint string) string {
	slug := herdr.WorktreeSlug(nameHint)
	if len(slug) > MaxSlug {
		slug = strings.TrimRight(slug[:MaxSlug], "-")
	}
	if slug == "" {
		slug = "agent"
	}
	return agentBranchPrefix + slug
}

// worktreeAdd makes a worktree of the repository cwd is in, for a new agent. An empty branch is the agent's own
// (AgentBranch, made unique: -2, -3… while the branch or its folder is taken); a branch given is used as it is: an
// existing one checked out, a new one made from the repository's HEAD.
func (n *Service) AddAgentWorktree(ctx context.Context, h host.Host, repo Repo, branch, nameHint string) (proto.WorktreeAdded, error) {
	var res proto.WorktreeAdded
	var err error
	base := n.CheckoutsDir(h, repo.name)
	candidates := []string{branch}
	if branch == "" {
		own := AgentBranch(nameHint)
		candidates = []string{own}
		for i := 2; i <= 50; i++ {
			candidates = append(candidates, own+"-"+strconv.Itoa(i))
		}
	}
	for _, b := range candidates {
		dest := filepath.Join(base, herdr.WorktreeDirName(b))
		exists := BranchExists(ctx, repo.root, b)
		if len(candidates) > 1 && (exists || PathTaken(dest)) {
			continue // the agent's own name is taken: the next
		}
		if err := CheckBranch(ctx, repo.root, b); err != nil {
			return res, err
		}
		if dest, err = n.CheckoutPath(ctx, repo.root, dest); err != nil {
			return res, err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return res, err
		}
		args := []string{"worktree", "add", "-b", b, "--", dest}
		if exists {
			args = []string{"worktree", "add", "--", dest, b}
		}
		if err := n.AddWorktree(ctx, repo.root, dest, args...); err != nil {
			return res, worktreeRefusal("worktree_failed", GitFailure(err), refusalData{})
		}
		n.WorktreeLocalFiles(ctx, repo.root, dest)
		return proto.WorktreeAdded{Path: dest, Branch: b, Root: repo.root}, nil
	}
	return res, NoAgentBranch(ctx)
}

// NoAgentBranch is the refusal when the agent's own branch name and the next 49 are all taken.
func NoAgentBranch(ctx context.Context) error {
	return worktreeRefusal("worktree_failed", ComposerError(ctx, "agent_branch_exhausted").Error(), refusalData{})
}

func BranchExists(ctx context.Context, root, branch string) bool {
	_, err := Git(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
	return err == nil
}

// PathTaken: something is there (an empty directory is not something).
func PathTaken(p string) bool {
	entries, err := os.ReadDir(p)
	if err != nil {
		_, statErr := os.Stat(p)
		return statErr == nil // a file
	}
	return len(entries) > 0
}

func ReadStatus(ctx context.Context, st *proto.WorktreeStatus, ports bool) {
	// Named, so that status.showUntrackedFiles=no does not hide new files from the count an unforced removal relies on.
	if out, err := Git(ctx, st.Path, "status", "--porcelain", "--untracked-files=normal"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) != "" {
				st.Dirty++
			}
		}
	}
	// the main checkout: the first worktree git lists
	if out, err := Git(ctx, st.Path, "worktree", "list", "--porcelain"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			if p, ok := strings.CutPrefix(line, "worktree "); ok {
				st.Root = managedworkspace.GitPath(p)
				break
			}
		}
		// the ports its start tabs get for dev servers (worktree_ports.go); a runtime's tabs get no such environment
		if ports {
			if base, ok := worktreePortFor(parseWorktreeList(out), st.Path); ok {
				st.Port, st.PortRange = base, WorktreePortRange(base)
			}
		}
	}
	if st.Root != "" {
		if b, err := Git(ctx, st.Root, "branch", "--show-current"); err == nil {
			st.MainBranch = strings.TrimSpace(b)
		}
	}
	if st.Branch != "" {
		if st.MainBranch != "" {
			if st.Branch != st.MainBranch {
				if out, err := Git(ctx, st.Path, "rev-list", "--count", "refs/heads/"+st.MainBranch+"..refs/heads/"+st.Branch, "--"); err == nil {
					st.Unmerged, _ = strconv.Atoi(strings.TrimSpace(out))
				}
			}
		} else if st.Root != "" {
			// When the main checkout has a detached HEAD, git branch -d checks reachability against st.Root's HEAD;
			// count unmerged commits against that HEAD so worktreeRemove refuses before deleting the worktree folder.
			if out, err := Git(ctx, st.Root, "rev-list", "--count", "HEAD..refs/heads/"+st.Branch, "--"); err == nil {
				st.Unmerged, _ = strconv.Atoi(strings.TrimSpace(out))
			}
		}
	}
}
func AbsGit(ctx context.Context, dir, option string) (string, error) {
	out, err := Git(ctx, dir, "rev-parse", option)
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(out)
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return realPath(filepath.Clean(p)), nil
}

func (n *Service) RemoveCheckout(ctx context.Context, st proto.WorktreeStatus, deleteBranch, force bool, forget func()) (proto.WorktreeRemoved, error) {
	var res proto.WorktreeRemoved
	n.HarvestWorktreeTargetCache(ctx, st.Path)
	commonDir, _, _ := ResolveWorktreeGitInfo(ctx, st.Path)
	seeded := PrepareSeededWorktreeRemoval(st.Path)
	// Git's own check for changes reads the same setting.
	args := []string{"-c", "status.showUntrackedFiles=normal", "worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	runRemove := func() error {
		_, err := GitTimed(ctx, st.Root, time.Minute, append(args, "--", st.Path)...)
		return err
	}
	if err := runRemove(); err != nil {
		if !RemoveSeededPaths(seeded) {
			return res, worktreeRefusal("worktree_failed", GitFailure(err), refusalData{})
		}
		if retryErr := runRemove(); retryErr != nil {
			return res, worktreeRefusal("worktree_failed", GitFailure(retryErr), refusalData{})
		}
	}
	res.Removed = true
	n.PruneOrphanWorktreeCacheByCommon(ctx, commonDir)
	if forget != nil {
		forget()
	}
	if deleteBranch && st.Branch != "" {
		flag := "-d"
		if force {
			flag = "-D"
		}
		if _, err := Git(ctx, st.Root, "branch", flag, st.Branch); err != nil {
			return res, worktreeRefusal("worktree_failed", GitFailure(err), refusalData{Removed: true})
		}
		res.BranchDeleted = true
	}
	return res, nil
}
