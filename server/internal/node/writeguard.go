package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/compat"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Where a client may change files (uploads into a folder, and later renames, moves, deletes; docs/protocol/protocol.md
// "Changing files"): inside the user's home only, once the read guard (pathguard.go) has followed every link, and never in
// the folders that run Persona and the Mac itself. Outside the home everything stays read-only.

// noWriteDirs are folders under the home that are never written to, whole: the hub's and the node's own state,
// the Mac's Library (preferences, keychains, app data), and the system trash folders that nothing here should
// relocate, replace, or edit by hand.
var noWriteDirs = []string{".persona", compat.StateDir, "Library", ".Trash", ".local/share/Trash"}

func errManagerReadOnly(path string) error {
	return &rpc.Error{Code: proto.CodeReadOnly, Message: fmt.Sprintf("%s is in a manager's folder, which is read-only from the phone", path)}
}

func errReadOnly(path string) error {
	return &rpc.Error{Code: proto.CodeReadOnly, Message: fmt.Sprintf("%s is read-only from the phone (only folders in the home are writable)", path)}
}

func isPersonaScratchRel(rel string) bool {
	for _, stateDir := range []string{".persona", strings.ToLower(compat.StateDir)} {
		scratch := stateDir + "/scratch"
		if rel == scratch || strings.HasPrefix(rel, scratch+"/") {
			return true
		}
	}
	return false
}

func isPersonaScratchRoot(rel string) bool {
	for _, stateDir := range []string{".persona", strings.ToLower(compat.StateDir)} {
		if rel == stateDir+"/scratch" {
			return true
		}
	}
	return false
}

func isDataDirScratch(p, dir string) bool {
	scratch := dir + "/scratch"
	return p == scratch || strings.HasPrefix(p, scratch+"/")
}

func isDataDirScratchRoot(p, dir string) bool {
	return p == dir+"/scratch"
}

// writable says whether real (absolute, clean, links already followed) is a place a client may change.
func (n *Node) writable(real string) error {
	if err := n.offLimitsResolved(real); err != nil {
		return err
	}
	// A manager's own folder wherever its --dir put it (#5877), whole, as the data folder: its extensions' programs,
	// its knowledge base and its configuration are the manager's to change. With --dir the home itself, the home stays
	// writable (as with PERSONA_HOME=~). Only real folders are looked into: real's last component may be a name to
	// write (an upload's) or a link, which is not followed.
	start := filepath.Dir(real)
	if st, err := os.Lstat(real); err == nil && st.IsDir() {
		start = real
	}
	for d := start; d != filepath.Dir(d); d = filepath.Dir(d) {
		if isManagerDir(d) && !isHome(fold(d), n.home) {
			return errManagerReadOnly(real)
		}
	}
	// Nor is a manager.json written by a client: one naming a hub and a token would make a folder a manager's, its
	// credentials refused and the folder read-only, with nothing the client could undo.
	if strings.HasPrefix(fold(filepath.Base(real)), "manager.json") {
		return errReadOnly(real)
	}
	if n.home == "" {
		return errReadOnly(real)
	}
	p := fold(real)
	rel, ok := homeRel(p, n.home)
	if !ok {
		if isHome(p, n.home) {
			return nil
		}
		return errReadOnly(real)
	}
	for _, d := range noWriteDirs {
		if d = strings.ToLower(d); rel == d || strings.HasPrefix(rel, d+"/") {
			if isPersonaScratchRel(rel) {
				continue
			}
			return errReadOnly(real)
		}
	}
	// The data folder wherever PERSONA_HOME puts it (its extensions, knowledge base, managers), as the read guard
	// finds it (#5694). With PERSONA_HOME=~ it is the home itself, which stays writable.
	for _, dir := range n.dataDirs() {
		if !isHome(dir, n.home) {
			if (p == dir || strings.HasPrefix(p, dir+"/")) && !isDataDirScratch(p, dir) {
				return errReadOnly(real)
			}
			if drel, ok := homeRel(dir, n.home); ok && (rel == drel || strings.HasPrefix(rel, drel+"/")) && !isDataDirScratch(rel, drel) {
				return errReadOnly(real)
			}
		}
	}
	return nil
}

// writableTree says whether real (absolute, clean, links already followed) may be relocated, trashed, or placed as a
// whole entry (file.rename, file.move, file.trash, file.restore, file.copy). Beyond writable(real), it refuses any
// path equal to or an ancestor of a protected secret/state directory or known agent config directory so relocating an
// ancestor cannot move secrets outside the guard and placing a directory or symlink there cannot plant protected files.
func (n *Node) writableTree(real string) error {
	if err := n.writable(real); err != nil {
		return err
	}
	if n.hasProtectedDescendant(real) {
		return errReadOnly(real)
	}
	return nil
}

func pathIsOrContains(dir, target string) bool {
	return target == dir || strings.HasPrefix(target, dir+"/")
}

// evalExistingPrefix resolves symlinks in the longest existing prefix of path and rejoins the remaining tail so paths
// under a symlinked root (e.g. /var -> /private/var on macOS) match even before the target directory exists on disk.
func evalExistingPrefix(path string) string {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return ""
	}
	var tail []string
	cur := path
	for {
		if real, err := localpath.EvalPathLinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return real
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func (n *Node) protectedTargetUnder(p, rel string, hasRel bool, target string) bool {
	tf := fold(target)
	if isHome(tf, n.home) {
		return false
	}
	if pathIsOrContains(p, tf) {
		return true
	}
	if hasRel {
		if trel, ok := homeRel(tf, n.home); ok && pathIsOrContains(rel, trel) {
			return true
		}
	}
	if resolved := evalExistingPrefix(target); resolved != "" {
		rf := fold(resolved)
		if !isHome(rf, n.home) && pathIsOrContains(p, rf) {
			return true
		}
	}
	return false
}

func (n *Node) hasProtectedDescendant(real string) bool {
	p := fold(filepath.Clean(real))
	if isHome(p, n.home) {
		return true
	}
	var rel string
	var hasRel bool
	if n.home != "" {
		rel, hasRel = homeRel(p, n.home)
		if hasRel {
			for _, d := range secretDirs {
				if pathIsOrContains(rel, strings.ToLower(d)) {
					return true
				}
			}
			for _, f := range secretFiles {
				if pathIsOrContains(rel, strings.ToLower(f)) {
					return true
				}
			}
			for _, d := range noWriteDirs {
				if pathIsOrContains(rel, strings.ToLower(d)) {
					return true
				}
			}
			if isPersonaScratchRoot(rel) {
				return true
			}
		}
	}
	for _, dir := range n.dataDirs() {
		if !isHome(dir, n.home) {
			if pathIsOrContains(p, dir) || isDataDirScratchRoot(p, dir) {
				return true
			}
			if hasRel {
				if drel, ok := homeRel(dir, n.home); ok && (pathIsOrContains(rel, drel) || isDataDirScratchRoot(rel, drel)) {
					return true
				}
			}
		}
	}
	claude, codex := n.knownAgentDirs()
	for _, list := range [][]string{claude, codex, n.knownAgyDirs()} {
		for _, c := range list {
			if n.protectedTargetUnder(p, rel, hasRel, c) {
				return true
			}
		}
	}
	return false
}

// isHome: the folded path p is the home itself, as written or with its links followed.
func isHome(p, home string) bool {
	if home == "" {
		return false
	}
	home = filepath.Clean(home)
	if p == fold(home) {
		return true
	}
	real, err := localpath.EvalPathLinks(home)
	return err == nil && p == fold(real)
}

func realHome(home string) string { return localpath.RealHome(home) }

// writableDir resolves a folder to write into like a listing does (~/, relative to cwd) and checks it is an
// existing directory a client may change. shown is the path as the app knows it, real the one behind its links.
func (n *Node) writableDir(path, cwd string) (shown, real string, err error) {
	if strings.TrimSpace(path) == "" {
		return "", "", errors.New("empty path")
	}
	shown, real, err = n.resolveDir(path, cwd)
	if err != nil {
		return "", "", err
	}
	if err := n.writable(real); err != nil {
		return "", "", err
	}
	st, err := os.Stat(real)
	if err != nil {
		return "", "", explainDenied(shown, n.home, err)
	}
	if !st.IsDir() {
		return "", "", fmt.Errorf("%s is not a folder", shown)
	}
	return shown, real, nil
}

// errExists: a file of that name is already in the folder; the app asks to replace it or keep both.
func errExists(name string) error {
	data, _ := json.Marshal(map[string]any{"name": name})
	return &rpc.Error{Code: proto.CodeExists, Message: fmt.Sprintf("%s already exists", name), Data: data}
}

// The exclusive-rename foundation (platform renameat2 / RenameatxNp /
// MoveFileEx plus the link-and-remove fallback) converged into
// node/workspace in W8-1a (#33387). The node root keeps these thin lowercase
// shims so the file/edit/memory call sites and their white-box tests are
// unchanged; the sentinel is the same value, so errors.Is still matches.

// errNoReplaceRename is workspace.ErrNoReplaceRename.
var errNoReplaceRename = workspace.ErrNoReplaceRename

// renameFreeCheckedHook, when set (by tests), runs in renameIfFree between the check and the move.
var renameFreeCheckedHook func()

func renameIfFree(from, to string) error {
	workspace.SetRenameFreeCheckedHook(renameFreeCheckedHook)
	return workspace.RenameIfFree(from, to)
}

func renameExcl(from, to string) error { return workspace.RenameExclusive(from, to) }

func renameNoReplace(from, to string) error { return workspace.RenameNoReplace(from, to) }

func rootRenameNoReplace(root *os.Root, from, to string) error {
	return workspace.RootRenameNoReplace(root, from, to)
}
