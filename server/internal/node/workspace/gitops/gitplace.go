package gitops

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// gitPlace is where a working directory sits in git: the repository's main checkout (root), the working tree it is in
// (worktree: root itself, or a linked worktree's folder) and the branch checked out there ("" when detached). The apps
// list machine → project (root) → worktree (labelled branch) → sessions with it (#1805).
type gitPlace struct{ root, worktree, branch string }

// Place is the exported view of a gitPlace. It has only unexported fields, so it is not an app-exported-record; build
// it with NewPlace and read it through Root/Worktree/Branch. The node boundary and the few cross-cutting node tests
// use this seam; the place logic itself stays here.
type Place = gitPlace

// NewPlace builds a Place from its three coordinates.
func NewPlace(root, worktree, branch string) Place {
	return gitPlace{root: root, worktree: worktree, branch: branch}
}

// Root is the repository's main-checkout root.
func (p gitPlace) Root() string { return p.root }

// Worktree is the working tree (the root itself or a linked worktree's folder).
func (p gitPlace) Worktree() string { return p.worktree }

// Branch is the checked-out branch ("" when detached).
func (p gitPlace) Branch() string { return p.branch }

// EqualPlace reports whether two places name the same coordinates.
func (p gitPlace) EqualPlace(q gitPlace) bool { return p == q }

// FillGitPlace records a session's project/worktree/branch from its working directory.
func FillGitPlace(s *proto.Session) { fillGitPlace(s) }

// FillCurrentGitPlace records where the agent works now.
func FillCurrentGitPlace(s *proto.Session, currentCwd string) { fillCurrentGitPlace(s, currentCwd) }

// ReadGitPlace finds the Git place of an absolute directory without running git.
func ReadGitPlace(cwd string) Place { return readGitPlace(cwd) }

// FillGitPlaceFromPeek fills a quiet row from the caches' last completed answers only.
func FillGitPlaceFromPeek(s *proto.Session) {
	fillGitPlaceFrom(s, (*gitPlaceCache).peek)
}

// fillGitPlace sets s's RepoRoot (unless its host already named it: Paseo, a Codex project), Worktree and Branch from
// its working directory. Both paths are physical directories (physicalGitPlace), whichever way s names its own, and
// so is the root a host named: a host that writes it through a link would have its main checkout a linked worktree
// of itself (physicalDirs). The assistant's own conversations are not in a project.
func fillGitPlace(s *proto.Session) {
	fillGitPlaceFrom(s, (*gitPlaceCache).lookup)
}

// fillGitPlaceFrom is fillGitPlace reading the caches through get: lookup (refresh in the background) or peek (only
// what is already cached, no new read; personal_folders.go).
func fillGitPlaceFrom(s *proto.Session, get func(*gitPlaceCache, string) gitPlace) {
	if s.Cwd == "" || s.Assistant {
		return
	}
	if filepath.IsAbs(s.RepoRoot) {
		if real := get(physicalDirs, s.RepoRoot).root; real != "" {
			s.RepoRoot = real
		}
	}
	p := get(gitPlaces, s.Cwd)
	if p.worktree == "" {
		return
	}
	if s.RepoRoot == "" {
		s.RepoRoot = p.root
	}
	if s.Worktree == "" {
		s.Worktree = p.worktree
	}
	if s.Branch == "" {
		s.Branch = p.branch
	}
}

// fillCurrentGitPlace records where the agent works NOW (#26986), separately from fillGitPlace's start placement: a
// session whose agent ran `cd` into a linked worktree must show that worktree's branch on the composer line and open
// the Git panel there, while RepoRoot/Worktree/Branch and Cwd keep the #2368 start anchor the sidebar groups by.
// currentCwd is already the best observed current directory (transcript's latest cwd, then the pane/agent foreground
// cwd); empty or equal to the start cwd means there is nothing new to say, so no sparse hierarchy is allocated. The
// git lookup goes through the same bounded, cached read fillGitPlace uses.
func fillCurrentGitPlace(s *proto.Session, currentCwd string) {
	if s == nil || s.Assistant || currentCwd == "" || !filepath.IsAbs(currentCwd) {
		return
	}
	cwd := filepath.Clean(currentCwd)
	startCwd := filepath.Clean(s.Cwd)
	if cwd == startCwd || samePhysicalDir(cwd, startCwd) {
		return
	}
	p := gitPlaces.lookup(cwd)
	if p.worktree == "" {
		return
	}
	// A separate clone/repository is not a linked worktree of the start repo: its git root differs from the start
	// RepoRoot, and publishing it as current_worktree would make clients label it a worktree under the start project.
	// Cross-repository navigation is out of scope for the linked-worktree fix, so leave the start place in that case.
	if s.RepoRoot != "" && p.root != s.RepoRoot {
		return
	}
	// Only a move to a different git working tree (the reported `cd` into a linked worktree) needs new wire fields:
	// an ordinary cd into a subfolder of the same tree leaves branch/worktree correct and must not allocate a sparse
	// hierarchy or grow every row's payload. Compare physical roots, as fillGitPlace stores them.
	if p.worktree == s.Worktree && p.branch == s.Branch {
		return
	}
	s.SetCurrentGitPlace(realPath(cwd), p.worktree, p.branch)
}

// samePhysicalDir reports whether two absolute paths name the same directory after symlink resolution, best effort. The
// cheap lexical equality is checked by the caller first; this catches macOS /var vs /private/var spellings. The name
// is distinct from the samePath helper in the Windows herdrlive tagged tests so `go test -tags herdrlive` links.
func samePhysicalDir(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

// readGitPlace finds the .git nearest above cwd and reads it the way git does, without running git (this runs for every
// listed session): a .git folder is a main checkout; a .git file points at a linked worktree's (or a submodule's) git
// dir, whose commondir, when it has one, is the main checkout's .git. Paths are as cwd and git's files write them
// (no symlink resolution: physicalGitPlace does that).
func readGitPlace(cwd string) gitPlace {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return gitPlace{}
	}
	for dir := filepath.Clean(cwd); ; {
		dotGit := filepath.Join(dir, ".git")
		if st, err := os.Stat(dotGit); err == nil {
			switch {
			case st.IsDir():
				return gitPlace{root: dir, worktree: dir, branch: headBranch(dotGit)}
			case st.Mode().IsRegular():
				gitDir := PointedGitDir(dotGit, dir)
				if gitDir == "" {
					return gitPlace{}
				}
				root := dir
				if common := CommonDir(gitDir); common != "" {
					root = mainCheckout(common)
				}
				return gitPlace{root: root, worktree: dir, branch: headBranch(gitDir)}
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return gitPlace{}
		}
		dir = parent
	}
}

// physicalGitPlace is the Git place of the physical directory cwd is (symbolic links resolved, realPath), with the
// project and the working tree named by their physical directories too. The records the sessions of one repository
// come from do not agree on how to write a directory that is reached through a link (a home on another mount, macOS's
// /tmp): Claude Code records the physical one, Codex the one it was started in, and a host that names the project
// (Paseo, a Codex project) what git says, the physical one again. Read as written, one repository became two
// projects, and a host's main checkout a linked worktree of itself (#4492). The directory is resolved before the
// walk up, as git resolves the one it runs in: a link into a repository (~/.config/nvim → ~/dotfiles/nvim) is in that
// repository, and a link that leads out of one is not in it. The project and the working tree are resolved after
// it, because a linked worktree's .git file still writes its git dir the way `git worktree add` was run. A session's
// own cwd stays as its record has it; workspace_cwd is its physical directory.
func physicalGitPlace(cwd string) gitPlace {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return gitPlace{}
	}
	p := readGitPlace(realPath(filepath.Clean(cwd)))
	if p.worktree == "" {
		return p
	}
	main := p.worktree == p.root
	p.root = realPath(p.root)
	if main {
		p.worktree = p.root
	} else {
		p.worktree = realPath(p.worktree)
	}
	return p
}

// PointedGitDir reads a .git file ("gitdir: <path>", relative to the folder it is in).
func PointedGitDir(file, dir string) string {
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	path, ok := strings.CutPrefix(strings.TrimSpace(line), "gitdir:")
	if path = strings.TrimSpace(path); !ok || path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return filepath.Clean(path)
}

// CommonDir is a linked worktree's shared git dir (its "commondir" file, relative to gitDir); "" for a submodule or a
// main checkout, which have none.
func CommonDir(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return ""
	}
	path := strings.TrimSpace(string(b))
	if path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(gitDir, path)
	}
	return filepath.Clean(path)
}

// mainCheckout is the working tree a linked worktree's shared git dir belongs to: the folder holding a ".git" dir, a
// submodule's checkout (git keeps a submodule's git dir under the parent's .git/modules and names its checkout in
// core.worktree), else the bare repository itself, which has no checkout of its own.
func mainCheckout(common string) string {
	if filepath.Base(common) == ".git" {
		return filepath.Dir(common)
	}
	if tree := coreWorktree(common); tree != "" {
		return tree
	}
	return common
}

// coreWorktree is core.worktree from a git dir's config, relative to that git dir; "" when unset or unreadable.
func coreWorktree(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "config"))
	if err != nil {
		return ""
	}
	core := false
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			core = strings.EqualFold(strings.TrimSpace(strings.Trim(line, "[]")), "core")
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !core || !ok || !strings.EqualFold(strings.TrimSpace(key), "worktree") {
			continue
		}
		path := strings.Trim(strings.TrimSpace(value), `"`)
		if path == "" {
			return ""
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(gitDir, path)
		}
		return filepath.Clean(path)
	}
	return ""
}

// headBranch is the branch HEAD names ("ref: refs/heads/<branch>"); "" when detached or unreadable.
func headBranch(gitDir string) string {
	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	ref, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "ref:")
	if !ok {
		return ""
	}
	branch, _ := strings.CutPrefix(strings.TrimSpace(ref), "refs/heads/")
	return branch
}
