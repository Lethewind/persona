package local

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace/local/managedworkspace"
)

// "New worktree…" (docs/integrations/terminal.md "New worktree"): a Git worktree of a workspace's repository, opened as a workspace of
// the terminal host. The host does it when it can (herdr: `worktree create`, which groups the checkout under the
// repository's workspace); a host that cannot gets `git worktree add` and a plain new workspace. The hub lets only a
// full device call it. The request names a workspace the host lists, a branch and a path; the checkout is never forced
// (a branch checked out elsewhere, a path git refuses, a directory with something in it are all refusals) and nothing
// is deleted.

// MaxBranch bounds a branch name (git's own limit on a ref name is far above anything typed).
const MaxBranch = 255

// CanWorktree: the host can make worktrees: its own way, or the herdr/herdr-core fallback (git, then a new workspace).
func CanWorktree(h host.Host) bool {
	if w, ok := h.(host.Worktreer); ok && w.CanWorktree() {
		return true
	}
	_, launcher := h.(host.Launcher)
	return launcher && (h.Kind() == host.Herdr || h.Kind() == host.HerdrCore)
}

// WorktreeUnsupported: the engine of kind has no checkouts. The code survives the wire, where errors.Is does not, so
// the hub can tell "cannot" from a failure (an inferred task then runs in its own directory).
func WorktreeUnsupported(kind string) error {
	return host.Mark(&rpc.Error{Code: proto.CodeWorktreeUnsupported, Message: fmt.Sprintf("%v: %s cannot do this", host.ErrUnsupported, kind)},
		host.ErrUnsupported)
}

// Repo is the repository a workspace is in.
type Repo struct {
	root, name, branch string
	mainRoot           string // the main checkout when root is a linked worktree
}

// RequireCommit refuses a repository nobody has committed to: no ref names a commit (an unborn HEAD and nothing
// fetched), so a new worktree has no base (git: "invalid reference: main") and would hold none of the folder's files
// anyway. The code lets the hub run an inferred task in the folder itself instead (#5548). A repository with commits on
// some ref passes even when HEAD is an orphan branch, and a git that cannot answer is its own error, never "no commits".
func RequireCommit(ctx context.Context, repo Repo) error {
	out, err := Git(ctx, repo.root, "rev-list", "-n", "1", "--all")
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "" {
		return nil
	}
	return &rpc.Error{Code: proto.CodeWorktreeNoCommits,
		Message: i18n.T(i18n.From(ctx), "worktree-composer.no_commits", i18n.Args{"path": repo.root})}
}

// RepoAt is the repository dir is in: its root (native form: Git for Windows prints C:/…, #32967), the branch checked
// out there and its name (a linked worktree is named for its repository).
func RepoAt(ctx context.Context, dir string) (Repo, error) {
	var repo Repo
	root, err := Git(ctx, dir, "rev-parse", "--show-toplevel")
	if root = managedworkspace.GitPath(root); err != nil || root == "" {
		return repo, ComposerError(ctx, "not_git_workspace")
	}
	repo.root = root
	// "" on a detached HEAD
	if b, err := Git(ctx, repo.root, "branch", "--show-current"); err == nil {
		repo.branch = strings.TrimSpace(b)
	}
	repo.name = filepath.Base(repo.root)
	// Not --path-format=absolute: git before 2.31 echoes that option back as a line of output instead of failing
	// (#3442). --git-common-dir is relative to the directory it ran in unless it is absolute.
	if common, err := Git(ctx, repo.root, "rev-parse", "--git-common-dir"); err == nil && strings.TrimSpace(common) != "" {
		c := strings.TrimSpace(common)
		if !filepath.IsAbs(c) {
			c = filepath.Join(repo.root, c)
		}
		if c = filepath.Clean(c); filepath.Base(c) == ".git" {
			mainRoot := filepath.Dir(c)
			repo.name = filepath.Base(mainRoot) // a linked worktree is named for its repository
			if mainRoot != repo.root {
				repo.mainRoot = mainRoot
			}
		} else if c != repo.root {
			repo.name = strings.TrimSuffix(filepath.Base(c), ".git") // a bare repository
		}
	}
	return repo, nil
}

// CheckoutsDir is where the host puts the checkouts of a repository: `<its worktrees directory>/<repo>`.
func (n *Service) CheckoutsDir(h host.Host, repo string) string {
	base := filepath.Join(n.home, ".herdr", "worktrees")
	if w, ok := h.(host.Worktreer); ok {
		base = w.WorktreesDir(n.home)
	}
	return filepath.Join(base, repo)
}

// CheckBranch accepts a branch name git takes (new or existing), and nothing that git would read as an option or a
// revision expression.
func CheckBranch(ctx context.Context, root, branch string) error {
	if branch == "" {
		return ComposerError(ctx, "branch_required")
	}
	if len(branch) > MaxBranch || strings.HasPrefix(branch, "-") {
		return ComposerError(ctx, "branch_invalid")
	}
	if out, err := Git(ctx, root, "check-ref-format", "--branch", branch); err != nil || strings.TrimSpace(out) != branch {
		return ComposerError(ctx, "branch_invalid")
	}
	return nil
}

// CheckoutPath turns what was typed into the absolute path of the checkout, and refuses one that already holds
// something (an empty directory is fine: git fills it; anything else is CodeWorktreePathTaken, in the request's
// language) or lies inside the repository's own git directory.
func (n *Service) CheckoutPath(ctx context.Context, root, typed string) (string, error) {
	p := strings.TrimSpace(typed)
	if p == "" {
		return "", ComposerError(ctx, "path_required")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		p = filepath.Join(n.home, p[1:])
	}
	if !filepath.IsAbs(p) {
		return "", ComposerError(ctx, "path_not_absolute")
	}
	p = filepath.Clean(p)
	// Compared as real paths: git gives the root with its symlinks resolved (macOS's /var is /private/var), so a
	// path typed through a link would pass a check of the spelling alone (#2650).
	if Within(realPath(p), realPath(filepath.Join(root, ".git"))) {
		return "", ComposerError(ctx, "path_in_git")
	}
	switch fi, err := os.Stat(p); {
	case err == nil && !fi.IsDir():
		return "", ComposerError(ctx, "path_is_file")
	case err == nil:
		if entries, err := os.ReadDir(p); err != nil || len(entries) > 0 {
			return "", pathTakenError(ctx, p)
		}
	case !errors.Is(err, os.ErrNotExist):
		return "", ComposerError(ctx, "path_unreadable", i18n.Args{"reason": err.Error()})
	}
	return p, nil
}

// pathTakenError is CheckoutPath's refusal of a checkout path that holds something: coded, so the hub can say what to
// do next (the path's own checkout may be the task's to reuse), and never adopted here.
func pathTakenError(ctx context.Context, p string) error {
	data, _ := json.Marshal(map[string]string{"path": p})
	return &rpc.Error{Code: proto.CodeWorktreePathTaken, Data: data,
		Message: i18n.T(i18n.From(ctx), "worktree-composer.path_taken", i18n.Args{"path": p})}
}

// Within: p is dir or lies under it (both clean).
func Within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// worktreeCreate makes the checkout and, unless a grouped task requests checkout only, opens it as a workspace of the host.
func (n *Service) WorktreeCreate(ctx context.Context, h host.Host, workspace string, repo Repo, branch, path, parentWorkspace string, openWorkspace *bool) (proto.WorktreeCreateResult, error) {
	var res proto.WorktreeCreateResult
	var err error
	if err = RequireCommit(ctx, repo); err != nil {
		return res, err
	}
	if err := CheckBranch(ctx, repo.root, branch); err != nil {
		return res, err
	}
	dest, err := n.CheckoutPath(ctx, repo.root, path)
	if err != nil {
		return res, err
	}
	var created *host.Created
	checkoutOnly := openWorkspace != nil && !*openWorkspace
	parent := parentWorkspace
	if parent == "" {
		parent = workspace
	}
	if checkoutOnly {
		if h.Kind() != host.Herdr && h.Kind() != host.Orca {
			return res, errors.New("open_workspace=false requires classic herdr or Orca")
		}
		// Older herdr versions have no checkout-only RPC. Use the node's existing Git fallback for every
		// source workspace, then open the Agent's tab in the task workspace instead of opening a new one.
		created, err = n.worktreeByGit(ctx, h, repo, branch, dest, false)
	} else if parent != workspace {
		w, ok := h.(interface {
			CreateWorktreeUnder(context.Context, string, string, string, string) (*host.Created, error)
		})
		if !ok {
			return res, errors.New("This terminal host cannot choose a different parent workspace")
		}
		created, err = w.CreateWorktreeUnder(ctx, workspace, branch, dest, parent)
	} else if w, ok := h.(host.Worktreer); ok && w.CanWorktree() {
		if main, ok := h.(interface {
			CreateWorktreeFromMain(context.Context, string, string, string, string, string) (*host.Created, error)
		}); ok && repo.mainRoot != "" {
			base := ""
			if !BranchExists(ctx, repo.root, branch) {
				var baseErr error
				base, baseErr = Git(ctx, repo.root, "rev-parse", "HEAD")
				if baseErr != nil {
					return res, baseErr
				}
				base = strings.TrimSpace(base)
			}
			created, err = main.CreateWorktreeFromMain(ctx, workspace, repo.mainRoot, base, branch, dest)
		} else if workspace != "" {
			created, err = w.CreateWorktree(ctx, workspace, branch, dest)
		} else if fromCwd, ok := h.(interface {
			CreateWorktreeFromCwd(context.Context, string, string, string) (*host.Created, error)
		}); ok {
			// No workspace holds the repository (none open, or one whose tabs are in different folders): herdr still
			// makes it from the repository's own folder, so the workspace carries its repository and sits under it in
			// the sidebar. worktreeByGit's plain workspace carried neither, only the repository's name as its label.
			created, err = fromCwd.CreateWorktreeFromCwd(ctx, repo.root, branch, dest)
		} else {
			created, err = n.worktreeByGit(ctx, h, repo, branch, dest)
		}
	} else {
		created, err = n.worktreeByGit(ctx, h, repo, branch, dest)
	}
	if err != nil {
		return res, errors.New(GitFailure(err)) // the dialog says "Couldn't create the worktree" before it
	}
	// A host that ran git on this computer wrote the links under the home's real path; nothing to do when the host's
	// git (herdr's, in its own environment) or worktreeByGit already wrote the home's spelling (worktree_links.go).
	n.PortableWorktreeLinks(cmp.Or(created.Path, dest))
	n.WorktreeLocalFiles(ctx, repo.root, cmp.Or(created.Path, dest))
	if !checkoutOnly {
		n.host.WorktreeOpened(ctx, h, created) // an Agent's worktree: its first shell is Persona's (finished_close.go)
		// the new workspace is in the layout the terminal page lists
	}
	res = proto.WorktreeCreateResult{WorkspaceID: proto.PaneWorkspaceID(created.SpaceID), TabID: proto.PaneTabID(created.SlotID), Path: dest, Branch: branch}
	if h.Kind() == host.Orca && !checkoutOnly {
		res.ParentWorkspaceID = proto.PaneWorkspaceID(parent)
	}
	if created.Path != "" {
		res.Path = created.Path
	}
	if created.Branch != "" {
		res.Branch = created.Branch
	}
	if created.Pane.ID != "" {
		res.Pane = created.Pane.String()
		res.Terminal = n.host.PaneID(res.Pane)
	}
	return res, nil
}

// worktreeCreateAutomatic delegates name, branch prefix, collision handling and checkout location to the owning host.
// Explicit names continue through worktreeCreate and retain all its branch/path checks.
func (n *Service) WorktreeCreateAutomatic(ctx context.Context, h host.Host, workspace string, repo Repo, parent string) (proto.WorktreeCreateResult, error) {
	var res proto.WorktreeCreateResult
	var err error
	w, ok := h.(interface {
		CreateGeneratedWorktree(context.Context, string, string) (*host.Created, error)
	})
	if parent == "" {
		parent = workspace
	}
	if !ok || workspace == "" {
		// Hosts without their own generator use unique names through the existing checked creation path.
		for range 8 {
			var seed [8]byte
			if _, err := rand.Read(seed[:]); err != nil {
				return res, err
			}
			branch := agentBranchPrefix + "worktree-" + hex.EncodeToString(seed[:])
			path := filepath.Join(n.CheckoutsDir(h, repo.name), strings.ReplaceAll(branch, "/", "-"))
			if BranchExists(ctx, repo.root, branch) || PathTaken(path) {
				continue
			}
			return n.WorktreeCreate(ctx, h, workspace, repo, branch, path, parent, nil)
		}
		return res, errors.New("Could not find an unused worktree name")
	}
	if err = RequireCommit(ctx, repo); err != nil { // the loop above checks through worktreeCreate
		return res, err
	}
	created, err := w.CreateGeneratedWorktree(ctx, workspace, parent)
	if err != nil {
		return res, errors.New(GitFailure(err))
	}
	if created.Path != "" {
		n.PortableWorktreeLinks(created.Path)
	}
	n.WorktreeLocalFiles(ctx, repo.root, created.Path)
	n.host.WorktreeOpened(ctx, h, created)

	res = proto.WorktreeCreateResult{WorkspaceID: proto.PaneWorkspaceID(created.SpaceID), TabID: proto.PaneTabID(created.SlotID), Path: created.Path,
		Branch: created.Branch, ParentWorkspaceID: proto.PaneWorkspaceID(parent)}
	if created.Pane.ID != "" {
		res.Pane = created.Pane.String()
		res.Terminal = n.host.PaneID(res.Pane)
	}
	return res, nil
}

// worktreeByGit is the way for a host that makes no worktrees itself: git adds the checkout (an existing local branch
// as it is, else a new branch from the repository's HEAD; no --force), then the host opens a workspace in it unless
// this is a herdr task checkout. When the workspace cannot be opened the checkout stays, and the error says so.
func (n *Service) worktreeByGit(ctx context.Context, h host.Host, repo Repo, branch, dest string, open ...bool) (*host.Created, error) {
	l, ok := h.(host.Launcher)
	if !ok {
		return nil, n.host.Unsupported(h)
	}
	args := []string{"worktree", "add", "-b", branch, "--", dest}
	if _, err := Git(ctx, repo.root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		args = []string{"worktree", "add", "--", dest, branch}
	}
	if err := n.AddWorktree(ctx, repo.root, dest, args...); err != nil {
		return nil, err
	}
	if len(open) > 0 && !open[0] {
		return &host.Created{Path: dest, Branch: branch}, nil
	}
	c, err := l.CreateSpace(ctx, dest, repo.name)
	if err != nil {
		return nil, fmt.Errorf("检出已创建，但没能打开工作区：%w", err)
	}
	return c, nil
}

// GitFailure is the line git gave as the reason ("fatal: …"), after an earlier line that names the cause when there
// is one (gitCause), else the error as it is; one short line for a toast.
func GitFailure(err error) string {
	msg := err.Error()
	lines := strings.Split(msg, "\n")
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "fatal: "); ok {
			if cause := gitCause(lines[:i]); cause != "" && !strings.Contains(rest, cause) {
				return ClipGitOutput(cause + "; " + rest)
			}
			return ClipGitOutput(rest)
		}
	}
	return ClipGitOutput(msg)
}

// gitCause is what lines (git's output before its fatal line) say of why git stopped: a program the shell could not
// run (bash and zsh say "command not found", dash "not found"), else the last "error: …" line; "" for neither. A filter
// git-lfs installs fails as "git-lfs filter-process: git-lfs: command not found", and what git says after it ("the
// remote end hung up unexpectedly", "a.bin: smudge filter lfs failed") does not name git-lfs (#10127).
func gitCause(lines []string) string {
	cause := ""
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "command not found") || strings.HasSuffix(line, ": not found") {
			return line
		}
		if rest, ok := strings.CutPrefix(line, "error: "); ok {
			cause = rest
		}
	}
	return cause
}

// clip keeps the end of long output (where git says why it stopped).
func ClipGitOutput(s string) string {
	if len(s) <= MaxGitOutput {
		return s
	}
	s = s[len(s)-MaxGitOutput:]
	for !utf8.ValidString(s) && len(s) > 0 {
		s = s[1:]
	}
	return "…" + s
}

const MaxGitOutput = 2 << 10

func ComposerError(ctx context.Context, key string, args ...i18n.Args) error {
	return errors.New(i18n.T(i18n.From(ctx), "worktree-composer."+key, args...))
}

func RepoRoot(dir string) Repo  { return Repo{root: dir} }
func (r Repo) Root() string     { return r.root }
func (r Repo) Name() string     { return r.name }
func (r Repo) MainRoot() string { return r.mainRoot }
func (r Repo) Branch() string   { return r.branch }
