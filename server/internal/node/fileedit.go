package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/workspace"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Renaming, moving and deleting a machine's files from the Files browser (docs/protocol/protocol.md "Changing files", #315):
// only what the write guard allows (writeguard.go), never replacing anything unasked (renameExcl), and a delete is
// a move to the system's trash that file.restore undoes. The node forgets nothing it would need for that: a trash_id
// carries where the file went and where it came from, so a restarted node or hub still puts it back.

// editEntry is a file or folder to change. The folder it is in is resolved like a listing (links followed); the
// name itself is not, so a link is renamed, moved or trashed as the link.
type editEntry struct {
	shown string // the path as the app gave it, for the answers
	real  string // its folder's real path + its name
	info  os.FileInfo
}

func errNotFound(path string) error {
	return &rpc.Error{Code: proto.CodeNotFound, Message: fmt.Sprintf("%s is not there", path)}
}

func (n *Node) entry(path, cwd string) (editEntry, error) {
	shown, ok := nodekit.ExactPathTrimSlash(path)
	if !ok {
		return editEntry{}, errors.New("empty path")
	}
	abs := n.expandPath(shown, cwd)
	if abs == "" {
		return editEntry{}, errors.New("empty path")
	}
	abs = absPath(abs)
	parent, err := n.realPath(filepath.Dir(abs))
	if err != nil {
		return editEntry{}, explainDenied(shown, n.home, err)
	}
	real := filepath.Join(parent, filepath.Base(abs))
	if real == parent || isHome(fold(real), n.home) { // "/" or the home itself
		return editEntry{}, errReadOnly(shown)
	}
	if err := n.writable(real); err != nil {
		return editEntry{}, err
	}
	info, err := os.Lstat(real)
	if errors.Is(err, os.ErrNotExist) {
		return editEntry{}, errNotFound(shown)
	}
	if err != nil {
		return editEntry{}, explainDenied(shown, n.home, err)
	}
	if info.IsDir() {
		if err := n.writableTree(real); err != nil {
			return editEntry{}, err
		}
	}
	return editEntry{shown: shown, real: real, info: info}, nil
}

// checkName forwards to the workspace path-name guard (W8-1a, #33387).
func checkName(name string) error { return workspace.CheckName(name) }

// inFolder forwards to workspace.InFolder.
func inFolder(dir, name string) string { return workspace.InFolder(dir, name) }

func folderOf(shown string) string { return workspace.FolderOf(shown) }

// explainRename words the errors a rename across folders gives.
func explainRename(shown string, err error) error {
	if errors.Is(err, syscall.EXDEV) {
		return fmt.Errorf("%s is on another disk; moving between disks isn't supported", shown)
	}
	return err
}

func (n *Node) renameFile(path, cwd, name string) (map[string]any, error) {
	if err := checkName(name); err != nil {
		return nil, err
	}
	e, err := n.entry(path, cwd)
	if err != nil {
		return nil, err
	}
	shown := inFolder(folderOf(e.shown), name)
	to := filepath.Join(filepath.Dir(e.real), name)
	if to == e.real {
		return map[string]any{"path": shown}, nil
	}
	if err := n.writableTree(to); err != nil {
		return nil, err
	}
	if strings.EqualFold(filepath.Base(e.real), name) {
		if st, err := os.Lstat(to); err == nil && os.SameFile(st, e.info) {
			// Only the case changes, on a disk that ignores case: the same file under the other name.
			if err := os.Rename(e.real, to); err != nil {
				return nil, err
			}
			return map[string]any{"path": shown}, nil
		}
	}
	if err := renameExcl(e.real, to); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, errExists(name)
		}
		return nil, err
	}
	n.logger.Printf("renamed from the phone: %s", to)
	return map[string]any{"path": shown}, nil
}

// isSameOrSubdir reports whether dir is parent or a descendant of parent under separator sep.
func isSameOrSubdir(dir, parent string, sep byte) bool {
	return workspace.IsSameOrSubdir(dir, parent, sep)
}

// sameRealDir forwards to workspace.SameRealDir.
func sameRealDir(a, b string) bool { return workspace.SameRealDir(a, b) }

// dirIsSameOrSubdir forwards to workspace.DirIsSameOrSubdir.
func dirIsSameOrSubdir(dir, parent string, parentInfo os.FileInfo) bool {
	return workspace.DirIsSameOrSubdir(dir, parent, parentInfo)
}

// moveFiles moves paths into dir. Without a conflict policy a taken name refuses the whole move before anything
// moves; keep puts it beside as "name 2.ext"; replace moves the one that was there to the trash first (nothing is
// deleted for good) and never replaces a folder.
func (n *Node) moveFiles(paths []string, cwd, dir, conflict string) (map[string]any, error) {
	switch conflict {
	case "", proto.UploadConflictReplace, proto.UploadConflictKeep:
	default:
		return nil, fmt.Errorf("unknown conflict %q", conflict)
	}
	if len(paths) == 0 {
		return nil, errors.New("no paths")
	}
	_, realDir, err := n.writableDir(dir, cwd)
	if err != nil {
		return nil, err
	}
	shownDir := nodekit.TrimTrailingSlashKeepSpace(dir)
	entries := make([]editEntry, 0, len(paths))
	names := map[string]bool{}
	for _, p := range paths {
		e, err := n.entry(p, cwd)
		if err != nil {
			return nil, err
		}
		if e.info.IsDir() && dirIsSameOrSubdir(realDir, e.real, e.info) {
			return nil, fmt.Errorf("%s can't be moved into itself", e.shown)
		}
		name := filepath.Base(e.real)
		if !sameRealDir(filepath.Dir(e.real), realDir) {
			if err := n.writableTree(filepath.Join(realDir, name)); err != nil {
				return nil, err
			}
			if names[fold(name)] && conflict != proto.UploadConflictKeep {
				return nil, errExists(name)
			}
			names[fold(name)] = true
			if _, err := os.Lstat(filepath.Join(realDir, name)); err == nil && conflict == "" {
				return nil, errExists(name)
			}
		}
		entries = append(entries, e)
	}
	moved := make([]map[string]string, 0, len(entries))
	for _, e := range entries {
		name := filepath.Base(e.real)
		if sameRealDir(filepath.Dir(e.real), realDir) { // already there
			moved = append(moved, map[string]string{"from": e.shown, "to": inFolder(shownDir, name)})
			continue
		}
		final, err := n.moveOne(e, realDir, name, conflict)
		if err != nil {
			return nil, explainRename(e.shown, err)
		}
		moved = append(moved, map[string]string{"from": e.shown, "to": inFolder(shownDir, final)})
	}
	n.logger.Printf("moved from the phone: %d into %s", len(moved), realDir)
	return map[string]any{"moved": moved}, nil
}

// moveOne moves e into realDir as name, or what the conflict policy makes of a taken name; it returns the name used.
func (n *Node) moveOne(e editEntry, realDir, name, conflict string) (string, error) {
	to := filepath.Join(realDir, name)
	if err := n.writableTree(to); err != nil {
		return "", err
	}
	var replaced string // the trash id of the destination a replace moved aside
	if conflict == proto.UploadConflictReplace {
		if st, err := os.Lstat(to); err == nil {
			if st.IsDir() || e.info.IsDir() || (sameRealDir(filepath.Dir(e.real), realDir) && os.SameFile(st, e.info)) {
				return "", errExists(name)
			}
			if replaced, err = n.toTrash(to, to); err != nil {
				return "", err
			}
		}
	}
	err := renameExcl(e.real, to)
	if err != nil && replaced != "" {
		// Nothing took the destination's place (the source went away, another file system): it goes back (#1968).
		if _, rerr := n.restoreFiles([]string{replaced}); rerr != nil {
			return "", fmt.Errorf("%w; %s is in the trash and could not be put back: %v", err, name, rerr)
		}
	}
	if conflict != proto.UploadConflictKeep || !errors.Is(err, os.ErrExist) {
		if errors.Is(err, os.ErrExist) {
			return "", errExists(name)
		}
		return name, err
	}
	stem, ext := splitName(name)
	if e.info.IsDir() {
		stem, ext = name, ""
	}
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s %d%s", stem, i, ext)
		dst := filepath.Join(realDir, candidate)
		if n.writableTree(dst) != nil {
			continue
		}
		if err := renameExcl(e.real, dst); !errors.Is(err, os.ErrExist) {
			return candidate, err
		}
	}
	return "", errExists(name)
}

// trashID is what file.restore needs to put a trashed file back: its name in the trash, the real path it had and
// the path as the app knew it. Restoring checks the place again like any write, so a made-up id can do nothing a
// move could not.
// verifyTrashDirs refuses symlinked or non-directory trash components below the trash base so a remote
// client cannot redirect file.trash, file.restore, or machine.storage.purge into a protected directory
// by symlinking ~/.Trash, ~/.local/share/Trash/files, or an XDG_DATA_HOME path.
func (n *Node) verifyTrashDirs() error {
	if n.home == "" || runtime.GOOS == "windows" {
		return nil
	}
	var chains [][]string
	switch runtime.GOOS {
	case "darwin":
		chains = [][]string{{n.home, ".Trash"}}
	case "linux":
		if rawBase := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(rawBase) {
			base := filepath.Clean(rawBase)
			// If XDG_DATA_HOME lies inside n.home (or its symlink-resolved path), verify every component
			// from home down to base so setting XDG_DATA_HOME="$HOME/.local/share" or "$HOME/xdg/data"
			// cannot skip intermediate symlink checks.
			if prefix, relComps, ok := homeSubChain(base, n.home); ok {
				chains = [][]string{
					append(append([]string{prefix}, relComps...), "Trash", "files"),
					append(append([]string{prefix}, relComps...), "Trash", "info"),
				}
			} else {
				// External XDG_DATA_HOME: verify base itself is not a symlink/non-dir and not off-limits.
				if st, err := os.Lstat(base); err == nil {
					if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
						return errReadOnly(base)
					}
				} else if !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				if resolvedBase, err := n.realPath(absPath(base)); err == nil {
					if err := n.offLimitsResolved(resolvedBase); err != nil {
						return errReadOnly(base)
					}
				} else if !errors.Is(err, fs.ErrNotExist) {
					return errReadOnly(base)
				}
				chains = [][]string{
					{base, "Trash", "files"},
					{base, "Trash", "info"},
				}
			}
		} else {
			chains = [][]string{
				{n.home, ".local", "share", "Trash", "files"},
				{n.home, ".local", "share", "Trash", "info"},
			}
		}
	default:
		return nil
	}
	for _, chain := range chains {
		cur := chain[0]
		for _, comp := range chain[1:] {
			cur = filepath.Join(cur, comp)
			st, err := os.Lstat(cur)
			if errors.Is(err, fs.ErrNotExist) {
				break
			}
			if err != nil {
				return err
			}
			if st.Mode()&fs.ModeSymlink != 0 || !st.IsDir() {
				return errReadOnly(cur)
			}
		}
	}
	return nil
}

// homeSubChain checks whether clean absolute path target is strictly inside home (as written or
// after following home's own symlinks) and returns the matching home prefix and relative components.
func homeSubChain(target, home string) (string, []string, bool) {
	if home == "" {
		return "", nil, false
	}
	candidates := []string{filepath.Clean(home)}
	if rh := realHome(home); rh != "" {
		candidates = append(candidates, rh)
	}
	for _, h := range candidates {
		rel, err := filepath.Rel(h, target)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		return h, localpath.SplitPath(rel), true
	}
	return "", nil, false
}

// trashDirs is where this system's trash keeps files, and (freedesktop) the .trashinfo of each: macOS ~/.Trash,
// Linux $XDG_DATA_HOME/Trash or ~/.local/share/Trash. Windows has a Recycle Bin on each drive instead, which toTrash
// and restoreOne find for each item (trash_windows.go), so none here.
func (n *Node) trashDirs() (files, info string, err error) {
	if n.home == "" {
		return "", "", errors.New("no home folder")
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(n.home, ".Trash"), "", nil
	case "linux":
		base := os.Getenv("XDG_DATA_HOME")
		if !filepath.IsAbs(base) {
			base = filepath.Join(n.home, ".local", "share")
		}
		return filepath.Join(base, "Trash", "files"), filepath.Join(base, "Trash", "info"), nil
	case "windows":
		return "", "", nil
	}
	return "", "", fmt.Errorf("there is no trash to move files to on %s", runtime.GOOS)
}

func (n *Node) trashFiles(paths []string, cwd string) (map[string]any, error) {
	if len(paths) == 0 {
		return nil, errors.New("no paths")
	}
	entries := make([]editEntry, 0, len(paths))
	for _, p := range paths {
		e, err := n.entry(p, cwd)
		if err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	trashed := make([]map[string]string, 0, len(entries))
	for _, e := range entries {
		id, err := n.toTrash(e.real, e.shown)
		if err != nil {
			if errors.Is(err, syscall.ENAMETOOLONG) {
				err = fmt.Errorf("%s has a name too long for the trash", e.shown)
			}
			return nil, n.undoTrash(trashed, explainRename(e.shown, err))
		}
		trashed = append(trashed, map[string]string{"path": e.shown, "trash_id": id})
	}
	n.logger.Printf("moved to the trash from the phone: %d", len(trashed))
	return map[string]any{"trashed": trashed}, nil
}

// undoTrash puts back what a batch already moved when a later one could not go (#3123), so a failed trash changes
// nothing. What can't go back is named, and its trash ids are the error's data, as file.trash gives them, for Undo.
func (n *Node) undoTrash(trashed []map[string]string, cause error) error {
	if len(trashed) == 0 {
		return cause
	}
	files, info, err := n.trashDirs()
	if err != nil {
		return cause // can't happen: the same call just gave toTrash these
	}
	var left []map[string]string
	var names []string
	for _, x := range trashed {
		t, err := decodeTrashID(x["trash_id"])
		if err == nil {
			err = n.restoreOne(files, info, t)
		}
		if err != nil {
			left = append(left, x)
			names = append(names, x["path"])
		}
	}
	n.logger.Printf("put back from the trash after a failed trash: %d of %d", len(trashed)-len(left), len(trashed))
	if len(left) == 0 {
		return cause
	}
	are := "is"
	if len(names) > 1 {
		are = "are"
	}
	data, _ := json.Marshal(map[string]any{"trashed": left})
	return &rpc.Error{Message: fmt.Sprintf("%v; %s %s still in the trash", cause, strings.Join(names, ", "), are), Data: data}
}

// toTrash moves real into the trash under its own name, or "name 2.ext"… when the trash has one; on Linux the
// .trashinfo is written first (it reserves the name, as the freedesktop spec says). On Windows the Recycle Bin names it.
func (n *Node) toTrash(real, shown string) (string, error) {
	if runtime.GOOS == "windows" {
		return toRecycleBin(real, shown)
	}
	files, info, err := n.trashDirs()
	if err != nil {
		return "", err
	}
	if err := n.verifyTrashDirs(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(files, 0o700); err != nil {
		return "", err
	}
	if info != "" {
		if err := os.MkdirAll(info, 0o700); err != nil {
			return "", err
		}
	}
	name := filepath.Base(real)
	stem, ext := splitName(name)
	if st, err := os.Lstat(real); err == nil && st.IsDir() {
		stem, ext = name, ""
	}
	for i := 1; i < 1000; i++ {
		candidate := name
		if i > 1 {
			candidate = fmt.Sprintf("%s %d%s", stem, i, ext)
		}
		var infoFile string
		if info != "" {
			infoFile = filepath.Join(info, candidate+".trashinfo")
			f, err := os.OpenFile(infoFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if errors.Is(err, os.ErrExist) {
				continue
			}
			if err != nil {
				return "", err
			}
			_, err = fmt.Fprintf(f, "[Trash Info]\nPath=%s\nDeletionDate=%s\n", (&url.URL{Path: real}).EscapedPath(),
				time.Now().Format("2006-01-02T15:04:05"))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				_ = os.Remove(infoFile)
				return "", err
			}
		}
		err := renameExcl(real, filepath.Join(files, candidate))
		if err != nil && infoFile != "" {
			_ = os.Remove(infoFile)
		}
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return trashID{Name: candidate, Real: real, Shown: shown}.encode(), nil
	}
	return "", fmt.Errorf("the trash already has too many called %s", name)
}

// restoreFiles puts trashed files back where they were (Undo). A name taken there meanwhile refuses that one.
func (n *Node) restoreFiles(ids []string) (map[string]any, error) {
	if len(ids) == 0 {
		return nil, errors.New("no trash_ids")
	}
	files, info, err := n.trashDirs()
	if err != nil {
		return nil, err
	}
	restored := make([]map[string]string, 0, len(ids))
	for _, s := range ids {
		t, err := decodeTrashID(s)
		if err != nil {
			return nil, err
		}
		if err := n.restoreOne(files, info, t); err != nil {
			return nil, err
		}
		restored = append(restored, map[string]string{"path": t.Shown})
	}
	n.logger.Printf("put back from the trash from the phone: %d", len(restored))
	return map[string]any{"restored": restored}, nil
}

// restoreOne puts t back from the trash folder files (and drops its .trashinfo from info), checking the place again.
// On Windows t is in the Recycle Bin of its drive, with its $I file beside it.
func (n *Node) restoreOne(files, info string, t trashID) error {
	leaf := filepath.Base(t.Real)
	if filepath.Dir(t.Real) == t.Real || checkName(leaf) != nil {
		return fmt.Errorf("bad trash_id")
	}
	if runtime.GOOS == "windows" && isWindowsReservedName(leaf) {
		return fmt.Errorf("bad trash_id")
	}
	// Resolve the parent directory directly without expandPath/TrimSpace so legitimate directories
	// ending in whitespace (e.g. "~/proj ") are restored to their exact original parent.
	parent := filepath.Dir(t.Real)
	realDir, err := n.realPath(absPath(parent))
	if err != nil {
		return explainDenied(parent, n.home, err)
	}
	realDir = longPath(realDir)
	if err := n.writable(realDir); err != nil {
		return err
	}
	if st, err := os.Stat(realDir); err != nil {
		return explainDenied(realDir, n.home, err)
	} else if !st.IsDir() {
		return fmt.Errorf("%s is not a folder", filepath.Dir(t.Shown))
	}
	target := longPath(filepath.Join(realDir, leaf))
	if target == realDir || isHome(fold(target), n.home) {
		return errReadOnly(t.Shown)
	}
	if err := n.writableTree(target); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		if trimmed := strings.TrimRight(leaf, ". "); trimmed != leaf {
			if trimmed == "" || trimmed == "." || trimmed == ".." || isWindowsReservedName(trimmed) {
				return fmt.Errorf("bad trash_id")
			}
			if err := n.writableTree(longPath(filepath.Join(realDir, trimmed))); err != nil {
				return err
			}
		}
	}
	if err := n.verifyTrashDirs(); err != nil {
		return err
	}
	from, infoFile := filepath.Join(files, t.Name), ""
	if info != "" {
		infoFile = filepath.Join(info, t.Name+".trashinfo")
	}
	if runtime.GOOS == "windows" {
		if from, infoFile, err = recycledAt(target, t.Name); err != nil {
			return errNotFound(t.Shown)
		}
	}
	if _, err := os.Lstat(from); err != nil {
		return errNotFound(t.Shown)
	}
	if err := renameExcl(from, target); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errExists(leaf)
		}
		return explainRename(t.Shown, err)
	}
	if infoFile != "" {
		_ = os.Remove(infoFile)
	}
	return nil
}

func (n *Node) fileEditCall(method string, params json.RawMessage) (any, error) {
	var p struct {
		Path     string   `json:"path"`
		Paths    []string `json:"paths"`
		Cwd      string   `json:"cwd"`
		Name     string   `json:"name"`
		Dir      string   `json:"dir"`
		Conflict string   `json:"conflict"`
		TrashIDs []string `json:"trash_ids"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("bad params: %w", err)
	}
	switch method {
	case methodFileRename:
		return n.renameFile(p.Path, p.Cwd, p.Name)
	case methodFileMove:
		return n.moveFiles(p.Paths, p.Cwd, p.Dir, p.Conflict)
	case methodFileTrash:
		return n.trashFiles(p.Paths, p.Cwd)
	case methodFileRestore:
		return n.restoreFiles(p.TrashIDs)
	}
	return nil, fmt.Errorf("unknown method %s", method)
}
