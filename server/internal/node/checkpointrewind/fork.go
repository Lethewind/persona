package checkpointrewind

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Checkpoint worktree forks (Labs: workspace_checkpoint_rewind): fork one finished turn's snapshot into a fresh
// managed Git worktree on an independent branch without touching the source checkout, HEAD, index or branch, and
// discard such a worktree safely and idempotently later.
const (
	// ForkBranchPrefix starts branches the node generates for checkpoint forks.
	ForkBranchPrefix = "persona/fork/"
	// ForkFolderPrefix starts the managed folder name of every checkpoint fork worktree.
	ForkFolderPrefix = "fork-"
	forkTimeout      = 2 * time.Minute
	forkCleanupWait  = 30 * time.Second
)

// ForkToWorktree creates a new managed worktree on branch (or a generated branch under ForkBranchPrefix) and
// materializes the turn's checkpoint snapshot there through a private index. The source working tree, HEAD, real
// index and branches are never written.
func ForkToWorktree(ctx context.Context, p Port, session string, turn int64, cwd, branch string) (assistantwire.CheckpointForkNodeResult, error) {
	var res assistantwire.CheckpointForkNodeResult
	if strings.TrimSpace(session) == "" || turn <= 0 {
		return res, errors.New("session and a positive turn are required")
	}
	if cwd == "" {
		cwd = p.SessionCwd(session)
	}
	if cwd == "" {
		return res, noFolder("the session has no known folder")
	}
	ctx, cancel := context.WithTimeout(ctx, forkTimeout)
	defer cancel()
	sourceRoot, _, commonDir, err := repository(ctx, p, cwd)
	if err != nil {
		return res, err
	}
	// Worktree bases are keyed by the repository's main worktree root so a source session running in a linked
	// worktree and a later discard resolve the same managed directory. Refs and the source HEAD still come from the
	// source checkout.
	mainRoot, err := mainWorktreeRoot(ctx, p.Git, sourceRoot)
	if err != nil {
		return res, fail("worktree_failed", "could not resolve the repository root: %v", err)
	}
	unlock := p.Lock(commonDir)
	defer unlock()
	refs, err := refsOf(ctx, p.Git, sourceRoot, session)
	if err != nil {
		return res, unreadable(err)
	}
	var target *ref
	for i := range refs {
		if refs[i].Turn == turn {
			target = &refs[i]
			break
		}
	}
	if target == nil {
		return res, fail("checkpoint_not_found", "no checkpoint for that turn")
	}
	hashOut, err := p.Git(ctx, sourceRoot, nil, "rev-parse", "--verify", "-q", target.Ref+"^{commit}")
	if err != nil {
		return res, fail("checkpoint_not_found", "the checkpoint's commit is not there")
	}
	hash := strings.TrimSpace(hashOut)
	if hash == "" || hash != target.Hash {
		return res, fail("checkpoint_not_found", "the checkpoint moved; reload and try again")
	}
	base := p.WorktreeBase(mainRoot)
	if base == "" || !filepath.IsAbs(base) {
		return res, fail("worktree_failed", "the managed worktrees directory is not configured")
	}
	if withinDir(mainRoot, base) || withinDir(sourceRoot, base) {
		return res, fail("worktree_failed", "the managed worktrees directory is inside the repository")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return res, fail("worktree_failed", "could not create the managed worktrees directory: %v", err)
	}
	branch = strings.TrimSpace(branch)
	generated := branch == ""
	if generated {
		branch = fmt.Sprintf("%s%s/%d-%s", ForkBranchPrefix, sessionComponent(session), turn, forkToken())
	} else if err := checkForkBranch(ctx, p.Git, mainRoot, branch); err != nil {
		return res, err
	}
	if exists, err := branchExists(ctx, p.Git, mainRoot, branch); err != nil {
		return res, err
	} else if exists {
		return res, fail("branch_exists", "the branch already exists")
	}
	// Start from the source repository's current HEAD so the candidate's uncommitted diff shows the checkpoint's
	// changes; an unborn HEAD falls back to the checkpoint commit itself.
	baseCommit := hash
	if headOut, err := p.Git(ctx, sourceRoot, nil, "rev-parse", "--verify", "-q", "HEAD^{commit}"); err == nil {
		if head := strings.TrimSpace(headOut); head != "" {
			baseCommit = head
		}
	}
	dest := ""
	for i := 0; i < 8 && dest == ""; i++ {
		candidate := filepath.Join(base, ForkFolderPrefix+forkToken())
		if _, err := os.Lstat(candidate); errors.Is(err, os.ErrNotExist) {
			dest = candidate
		}
	}
	if dest == "" {
		return res, fail("worktree_failed", "could not choose a free worktree path")
	}
	if _, err := p.Git(ctx, mainRoot, nil, "worktree", "add", "-b", branch, "--", dest, baseCommit); err != nil {
		return res, fail("worktree_failed", "%s", strings.TrimSpace(err.Error()))
	}
	cleanup := func(cause error) (assistantwire.CheckpointForkNodeResult, error) {
		cleanupCtx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), forkCleanupWait)
		defer ccancel()
		_, _ = p.Git(cleanupCtx, mainRoot, nil, "worktree", "remove", "--force", "--", dest)
		_, _ = p.Git(cleanupCtx, mainRoot, nil, "branch", "-D", branch)
		if _, statErr := os.Lstat(dest); statErr == nil {
			_ = os.RemoveAll(dest)
			_, _ = p.Git(cleanupCtx, mainRoot, nil, "worktree", "prune")
		}
		return res, cause
	}
	if err := materializeSnapshot(ctx, p.Git, dest, hash, baseCommit); err != nil {
		return cleanup(fail("worktree_failed", "could not materialize the checkpoint: %v", err))
	}
	return assistantwire.CheckpointForkNodeResult{Turn: turn, Ref: target.Ref, Hash: hash, Path: dest, Branch: branch, Root: mainRoot}, nil
}

// materializeSnapshot writes checkpointHash's tree into dest through a private index, and removes files of
// baseCommit's tree that the checkpoint no longer has. dest's real index and HEAD are left as worktree add made them,
// and the source checkout is never addressed.
func materializeSnapshot(ctx context.Context, git gitFunc, dest, checkpointHash, baseCommit string) error {
	gitDirOut, err := git(ctx, dest, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	gitDir := strings.TrimSpace(gitDirOut)
	idx, err := os.CreateTemp(gitDir, "persona-checkpoint-fork-index-")
	if err != nil {
		return err
	}
	indexPath := idx.Name()
	_ = idx.Close()
	_ = os.Remove(indexPath)
	env := []string{"GIT_INDEX_FILE=" + indexPath}
	defer func() { _ = os.Remove(indexPath); _ = os.Remove(indexPath + ".lock") }()
	if _, err := git(ctx, dest, env, "read-tree", checkpointHash); err != nil {
		return err
	}
	treeOut, err := git(ctx, dest, env, "ls-tree", "-r", "-z", "--name-only", checkpointHash)
	if err != nil {
		return err
	}
	inTree := map[string]bool{}
	for _, name := range splitNul(treeOut) {
		inTree[name] = true
	}
	baseOut, err := git(ctx, dest, nil, "ls-tree", "-r", "-z", "--name-only", baseCommit)
	if err != nil {
		return err
	}
	for _, name := range splitNul(baseOut) {
		if inTree[name] {
			continue
		}
		full := filepath.Join(dest, filepath.FromSlash(name))
		if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", name, err)
		}
		removeEmptyParents(dest, filepath.Dir(full))
	}
	if _, err := git(ctx, dest, env, "checkout-index", "-f", "-q", "-a"); err != nil {
		return err
	}
	return nil
}

// DiscardWorktree verifies path is a managed checkpoint fork worktree, removes it and deletes its temporary branch.
// It refuses the main checkout, non-worktrees and folders outside the managed fork directory, and is idempotent:
// repeating a completed discard reports AlreadyGone.
func DiscardWorktree(ctx context.Context, p Port, path, branch, root string) (assistantwire.CheckpointDiscardNodeResult, error) {
	var res assistantwire.CheckpointDiscardNodeResult
	path = strings.TrimSpace(path)
	branch = strings.TrimSpace(branch)
	root = strings.TrimSpace(root)
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return res, fail("invalid_worktree", "a clean absolute worktree path is required")
	}
	ctx, cancel := context.WithTimeout(ctx, forkTimeout)
	defer cancel()
	if _, err := os.Lstat(path); err == nil {
		return discardExistingFork(ctx, p, path, branch, root)
	} else if !errors.Is(err, os.ErrNotExist) {
		return res, fail("worktree_failed", "could not inspect the worktree: %v", err)
	}
	// The folder is already gone: still validate the managed location and clean a leftover fork branch.
	if root == "" {
		return res, fail("invalid_root", "the repository root is required")
	}
	top, common, err := repoTop(ctx, p.Git, root)
	if err != nil {
		return res, fail("worktree_failed", "could not inspect the repository: %v", err)
	}
	mainRoot, err := mainWorktreeRoot(ctx, p.Git, top)
	if err != nil {
		return res, fail("worktree_failed", "could not resolve the repository root: %v", err)
	}
	base := p.WorktreeBase(mainRoot)
	if base == "" || !filepath.IsAbs(base) || !withinDir(base, path) || !strings.HasPrefix(filepath.Base(path), ForkFolderPrefix) {
		return res, fail("not_fork_worktree", "this folder is not a managed checkpoint fork worktree")
	}
	if branch != "" {
		exists, err := forkBranchExists(ctx, p.Git, mainRoot, branch)
		if err != nil {
			return res, err
		}
		if !exists {
			return assistantwire.CheckpointDiscardNodeResult{Path: path, Branch: branch, AlreadyGone: true}, nil
		}
		if !strings.HasPrefix(branch, ForkBranchPrefix) {
			return res, fail("not_fork_worktree", "this branch is not a checkpoint fork branch")
		}
		inUse, err := branchCheckedOut(ctx, p.Git, common, branch)
		if err != nil {
			return res, err
		}
		if inUse {
			return res, fail("branch_in_use", "the fork branch is checked out in another worktree")
		}
		if _, err := p.Git(ctx, mainRoot, nil, "branch", "-D", branch); err != nil {
			return res, fail("worktree_failed", "%s", strings.TrimSpace(err.Error()))
		}
		res = assistantwire.CheckpointDiscardNodeResult{Path: path, Branch: branch, AlreadyGone: true, BranchDeleted: true}
		return res, nil
	}
	return assistantwire.CheckpointDiscardNodeResult{Path: path, AlreadyGone: true}, nil
}

func discardExistingFork(ctx context.Context, p Port, path, branch, root string) (assistantwire.CheckpointDiscardNodeResult, error) {
	var res assistantwire.CheckpointDiscardNodeResult
	st, err := os.Lstat(path)
	if err != nil {
		return res, fail("worktree_failed", "could not inspect the worktree: %v", err)
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return res, fail("not_fork_worktree", "this folder is not a managed checkpoint fork worktree")
	}
	topOut, err := p.Git(ctx, path, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return res, fail("not_fork_worktree", "this folder is not a Git worktree")
	}
	top := strings.TrimSpace(topOut)
	if top == "" || !samePath(top, path) {
		return res, fail("not_fork_worktree", "this folder is not the top of a Git worktree")
	}
	gitDirOut, err := p.Git(ctx, path, nil, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return res, fail("worktree_failed", "could not inspect the worktree: %v", err)
	}
	commonOut, err := p.Git(ctx, path, nil, "rev-parse", "--git-common-dir")
	if err != nil {
		return res, fail("worktree_failed", "could not inspect the worktree: %v", err)
	}
	gitDir := strings.TrimSpace(gitDirOut)
	common := strings.TrimSpace(commonOut)
	if !filepath.IsAbs(common) {
		common = filepath.Join(path, common)
	}
	common = filepath.Clean(common)
	if samePath(gitDir, common) {
		return res, fail("not_fork_worktree", "the main worktree is never discarded")
	}
	currentOut, err := p.Git(ctx, path, nil, "branch", "--show-current")
	if err != nil {
		return res, fail("worktree_failed", "could not read the worktree branch: %v", err)
	}
	current := strings.TrimSpace(currentOut)
	if branch != "" && current != branch {
		return res, fail("branch_mismatch", "the worktree is on another branch")
	}
	if branch == "" && !strings.HasPrefix(current, ForkBranchPrefix) {
		return res, fail("not_fork_worktree", "this worktree is not on a checkpoint fork branch")
	}
	if !strings.HasPrefix(filepath.Base(path), ForkFolderPrefix) {
		return res, fail("not_fork_worktree", "this folder is not a managed checkpoint fork worktree")
	}
	listing, err := worktreeListing(ctx, p.Git, path)
	if err != nil || len(listing) == 0 {
		return res, fail("worktree_failed", "could not inspect the repository's worktrees")
	}
	mainRoot := listing[0]
	if root != "" {
		_, recordCommon, err := repoTop(ctx, p.Git, root)
		if err != nil || !samePath(recordCommon, common) {
			return res, fail("not_fork_worktree", "the repository root does not match the worktree")
		}
	}
	if samePath(path, mainRoot) {
		return res, fail("not_fork_worktree", "the main worktree is never discarded")
	}
	base := p.WorktreeBase(mainRoot)
	if base == "" || !filepath.IsAbs(base) || !withinDir(base, path) {
		return res, fail("not_fork_worktree", "this folder is not a managed checkpoint fork worktree")
	}
	if _, err := p.Git(ctx, mainRoot, nil, "worktree", "remove", "--force", "--", path); err != nil {
		return res, fail("worktree_failed", "%s", strings.TrimSpace(err.Error()))
	}
	res = assistantwire.CheckpointDiscardNodeResult{Path: path, Branch: current, Removed: true}
	// Delete the fork branch when one is named (or it carries the generated fork prefix), never a branch still in use.
	delBranch := cmpOr(branch, current)
	if delBranch != "" && (delBranch == current || strings.HasPrefix(delBranch, ForkBranchPrefix)) {
		exists, err := forkBranchExists(ctx, p.Git, mainRoot, delBranch)
		if err == nil && exists {
			inUse, useErr := branchCheckedOut(ctx, p.Git, common, delBranch)
			if useErr == nil && !inUse {
				if _, err := p.Git(ctx, mainRoot, nil, "branch", "-D", delBranch); err == nil {
					res.BranchDeleted = true
				}
			}
		}
		res.Branch = delBranch
	}
	return res, nil
}

// checkForkBranch accepts a branch name git takes (new or existing), and refuses anything git would read as an option
// or a revision expression.
func checkForkBranch(ctx context.Context, git gitFunc, root, branch string) error {
	if branch == "" || len(branch) > 255 || strings.HasPrefix(branch, "-") {
		return fail("invalid_branch", "the branch name is not valid")
	}
	if out, err := git(ctx, root, nil, "check-ref-format", "--branch", branch); err != nil || strings.TrimSpace(out) != branch {
		return fail("invalid_branch", "the branch name is not valid")
	}
	return nil
}

func branchExists(ctx context.Context, git gitFunc, root, branch string) (bool, error) {
	ref := "refs/heads/" + branch
	if _, err := git(ctx, root, nil, "show-ref", "--verify", "--quiet", ref); err == nil {
		return true, nil
	}
	// A missing ref makes show-ref exit non-zero, and a Port may surface that as a plain error; probe explicitly so a
	// missing branch is not confused with an unusable repository.
	out, err := git(ctx, root, nil, "for-each-ref", "--format=%(refname)", ref)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) != "", nil
}

func forkBranchExists(ctx context.Context, git gitFunc, root, branch string) (bool, error) {
	return branchExists(ctx, git, root, branch)
}

func branchCheckedOut(ctx context.Context, git gitFunc, commonDir, branch string) (bool, error) {
	out, err := git(ctx, commonDir, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return false, err
	}
	ref := "branch refs/heads/" + branch
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == ref {
			return true, nil
		}
	}
	return false, nil
}

// mainWorktreeRoot returns the repository's main worktree root (the first `git worktree list` entry), which is the
// stable identity for managed fork directories across main and linked source worktrees.
func mainWorktreeRoot(ctx context.Context, git gitFunc, dir string) (string, error) {
	roots, err := worktreeListing(ctx, git, dir)
	if err != nil {
		return "", err
	}
	if len(roots) == 0 || roots[0] == "" {
		return "", errors.New("repository has no worktree")
	}
	return roots[0], nil
}

func worktreeListing(ctx context.Context, git gitFunc, dir string) ([]string, error) {
	out, err := git(ctx, dir, nil, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, line := range strings.Split(out, "\n") {
		if p, ok := strings.CutPrefix(strings.TrimSpace(line), "worktree "); ok && p != "" {
			roots = append(roots, filepath.Clean(filepath.FromSlash(p)))
		}
	}
	return roots, nil
}

func repoTop(ctx context.Context, git gitFunc, dir string) (string, string, error) {
	topOut, err := git(ctx, dir, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", err
	}
	top := strings.TrimSpace(topOut)
	if top == "" {
		return "", "", errors.New("not a Git repository")
	}
	commonOut, err := git(ctx, top, nil, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	common := strings.TrimSpace(commonOut)
	if !filepath.IsAbs(common) {
		common = filepath.Join(top, common)
	}
	return top, filepath.Clean(common), nil
}

func forkToken() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

func samePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func withinDir(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	// Compare resolved paths too, so a symlinked managed directory cannot point outside itself.
	if rb, err := filepath.EvalSymlinks(filepath.Clean(base)); err == nil {
		if rt, err := filepath.EvalSymlinks(filepath.Clean(target)); err == nil {
			rr, err := filepath.Rel(rb, rt)
			return err == nil && rr != "." && rr != ".." && !strings.HasPrefix(rr, ".."+string(filepath.Separator)) && !filepath.IsAbs(rr)
		}
	}
	return true
}

func cmpOr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
