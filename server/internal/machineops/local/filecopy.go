package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Copying files and folders from the phone (#5830, docs/protocol/protocol.md "Changing files"): into a folder the home
// takes (writeguard.go), named as moveFiles names a move (a taken name refuses the whole copy before anything is copied,
// keep makes "name 2.ext", replace puts the one there in the trash first and never replaces a folder). Folders are copied
// whole, links as links (never followed), permissions kept; what the read guard refuses (keys, credentials) is left out.
// Duplicate is a copy into the same folder with keep.

func (e *CopyEngine) CopyFiles(ctx context.Context, paths []string, cwd, dir, conflict string, report Progress) (*CopyResult, error) {
	switch conflict {
	case "", proto.UploadConflictReplace, proto.UploadConflictKeep:
	default:
		return nil, fmt.Errorf("unknown conflict %q", conflict)
	}
	if len(paths) == 0 {
		return nil, errors.New("no paths")
	}
	_, realDir, err := e.host.WritableDir(dir, cwd)
	if err != nil {
		return nil, err
	}
	shownDir := trimTrailingSlashKeepSpace(dir)
	type source struct {
		shown, real string
		info        os.FileInfo
	}
	sources := make([]source, 0, len(paths))
	names := map[string]bool{}
	for _, p := range paths {
		real, err := e.host.ReadEntry(p, cwd)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(localpath.LongPath(real))
		if err != nil {
			return nil, err
		}
		if !info.IsDir() && info.Mode()&fs.ModeSymlink == 0 && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s can't be copied", filepath.Base(real))
		}
		if info.IsDir() && machinefile.DirIsSameOrSubdir(realDir, real, info) {
			return nil, fmt.Errorf("%s can't be copied into itself", p)
		}
		name := filepath.Base(real)
		if err := e.host.WritableTree(filepath.Join(realDir, name)); err != nil {
			return nil, err
		}
		if names[machinefile.Fold(name)] && conflict != proto.UploadConflictKeep {
			return nil, copyExistsError(name)
		}
		names[machinefile.Fold(name)] = true
		if _, err := os.Lstat(filepath.Join(realDir, name)); err == nil && conflict == "" {
			return nil, copyExistsError(name)
		}
		sources = append(sources, source{shown: p, real: real, info: info})
	}
	// Everything counted first: a copy too big is refused before a byte is written.
	files, total := 0, int64(0)
	for _, s := range sources {
		err := filepath.WalkDir(s.real, func(path string, d fs.DirEntry, err error) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				if d != nil && d.IsDir() && path != s.real {
					return filepath.SkipDir
				}
				return err
			}
			if e.host.OffLimitsResolved(path) != nil {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if files++; files > CopyMaxFiles {
				return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d files to copy", CopyMaxFiles)}
			}
			if d.Type().IsRegular() {
				if info, err := d.Info(); err == nil {
					if total += info.Size(); total > CopyMaxBytes {
						return &rpc.Error{Code: proto.CodeTooLarge, Message: fmt.Sprintf("more than %d GB to copy", CopyMaxBytes>>30)}
					}
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	report.Totals(files, total)
	copied := make([]CopyEntry, 0, len(sources))
	for _, s := range sources {
		final, err := e.copyOne(ctx, s.real, s.info, realDir, conflict, report)
		if err != nil {
			return nil, err
		}
		copied = append(copied, CopyEntry{From: s.shown, To: machinefile.InFolder(shownDir, final)})
	}
	if lg := e.host.Logger(); lg != nil {
		lg.Printf("copied from the phone: %d into %s", len(copied), realDir)
	}
	return &CopyResult{Copied: copied}, nil
}

// copyOne copies real into dir under its name, or as conflict says when the name is taken; the name it got.
func (e *CopyEngine) copyOne(ctx context.Context, real string, info os.FileInfo, dir, conflict string, report Progress) (string, error) {
	baseName := filepath.Base(real)
	name := baseName
	to := filepath.Join(dir, name)
	if err := e.host.WritableTree(to); err != nil {
		return "", err
	}
	dirInfo, err := os.Lstat(localpath.LongPath(dir))
	if err != nil {
		return "", err
	}
	dstParent, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer dstParent.Close()
	if dstParentSt, err := dstParent.Stat("."); err != nil || !dstParentSt.IsDir() || !os.SameFile(dirInfo, dstParentSt) {
		if err != nil {
			return "", err
		}
		return "", errFileChangedLeaf
	}
	stem, ext := copySplitName(baseName)
	if info.IsDir() {
		stem, ext = baseName, ""
	}
	nextKeepIndex := 2
	pickKeep := func() (string, string, error) {
		for ; nextKeepIndex < 1000; nextKeepIndex++ {
			candidate := fmt.Sprintf("%s %d%s", stem, nextKeepIndex, ext)
			dst := filepath.Join(dir, candidate)
			if _, err := dstParent.Lstat(candidate); errors.Is(err, fs.ErrNotExist) && e.host.WritableTree(dst) == nil {
				nextKeepIndex++
				return candidate, dst, nil
			}
		}
		return "", "", copyExistsError(baseName)
	}
	var replaced string // the trash id of an existing destination, put back if this copy fails
	if st, err := dstParent.Lstat(name); err == nil {
		switch conflict {
		case proto.UploadConflictReplace:
			if st.IsDir() || info.IsDir() || to == real || (machinefile.SameRealDir(filepath.Dir(real), dir) && os.SameFile(st, info)) {
				return "", copyExistsError(name)
			}
			replaced, err = e.host.ToTrash(to, to)
			if err != nil {
				return "", err
			}
		case proto.UploadConflictKeep:
			var perr error
			name, to, perr = pickKeep()
			if perr != nil {
				return "", perr
			}
		default:
			return "", copyExistsError(name)
		}
	}
	for {
		if hook := e.host.BeforeTree(); hook != nil {
			hook()
		}
		createdInfo, collided, err := e.copyTreeIntoRoot(ctx, real, dstParent, name, to, report)
		if err == nil {
			if createdInfo == nil {
				// Top-level non-regular source (FIFO/device/socket): never strand a trashed destination or claim copy succeeded.
				if replaced != "" {
					if rerr := e.host.RestoreFiles([]string{replaced}); rerr != nil {
						return "", copyReplaceRestoreError(name, replaced, fmt.Errorf("%s can't be copied", baseName), rerr, false)
					}
				}
				return "", fmt.Errorf("%s can't be copied", baseName)
			}
			return name, nil
		}
		if createdInfo != nil {
			removeTreeForceInRoot(dstParent, name, createdInfo) // only remove the exact inode this copy created
		}
		if collided && conflict == proto.UploadConflictKeep {
			var perr error
			name, to, perr = pickKeep()
			if perr != nil {
				return "", perr
			}
			continue
		}
		if replaced != "" {
			// A failed or cancelled replace must not lose the file that was already there (#6113).
			if rerr := e.host.RestoreFiles([]string{replaced}); rerr != nil {
				return "", copyReplaceRestoreError(name, replaced, err, rerr, collided)
			}
		}
		if collided {
			return "", copyExistsError(name)
		}
		return "", err
	}
}

// isCopyExistCollisionInRoot reports whether a destination-creation failure (Symlink, Mkdir, or O_CREATE|O_EXCL OpenFile)
// was caused by an entry already existing at name inside parent (including EISDIR / Windows access errors on existing dirs).
func isCopyExistCollisionInRoot(err error, parent *os.Root, name string) bool {
	if errors.Is(err, fs.ErrExist) {
		return true
	}
	if _, lerr := parent.Lstat(name); lerr == nil {
		return true
	}
	return false
}

// copyReplaceRestoreData is the typed error detail; its JSON shape is identical
// to the historical map payload.
type copyReplaceRestoreData struct {
	Name    string            `json:"name"`
	Trashed []copyTrashedItem `json:"trashed"`
}

type copyTrashedItem struct {
	Path    string `json:"path"`
	TrashID string `json:"trash_id"`
}

func copyReplaceRestoreError(name, trashID string, cause, restoreErr error, collided bool) error {
	data, _ := json.Marshal(copyReplaceRestoreData{
		Name:    name,
		Trashed: []copyTrashedItem{{Path: name, TrashID: trashID}},
	})
	if collided {
		return &rpc.Error{
			Code:    proto.CodeExists,
			Message: fmt.Sprintf("%s already exists; the previous %s is in the trash and could not be put back: %v", name, name, restoreErr),
			Data:    data,
		}
	}
	return &rpc.Error{
		Message: fmt.Sprintf("%v; %s is in the trash and could not be put back: %v", cause, name, restoreErr),
		Data:    data,
	}
}

// removeTreeForceInRoot removes a partially created copy tree inside a pinned os.Root only if name still
// matches expected's inode, relaxing read-only directory modes through verified directory roots first so
// copied 0555 subdirectories do not leak on rollback or follow symlinks.
func removeTreeForceInRoot(parent *os.Root, name string, expected os.FileInfo) {
	cur, err := parent.Lstat(name)
	if err != nil || !os.SameFile(expected, cur) {
		return
	}
	if parent.RemoveAll(name) == nil {
		return
	}
	relaxTreeModesInRoot(parent, name, expected)
	if cur, err := parent.Lstat(name); err == nil && os.SameFile(expected, cur) {
		_ = parent.RemoveAll(name)
	}
}

func relaxTreeModesInRoot(parent *os.Root, name string, expected os.FileInfo) {
	info, err := parent.Lstat(name)
	if err != nil || !info.IsDir() {
		return
	}
	if expected != nil && !os.SameFile(expected, info) {
		return
	}
	top, err := parent.OpenRoot(name)
	if err != nil {
		return
	}
	defer top.Close()
	if st, err := top.Stat("."); err != nil || !st.IsDir() || !os.SameFile(info, st) {
		return
	}
	queue := []string{"."}
	for len(queue) > 0 {
		rel := queue[0]
		queue = queue[1:]
		if rel != "." {
			st, err := top.Lstat(rel)
			if err != nil || !st.IsDir() {
				continue
			}
		}
		_ = top.Chmod(rel, 0o700)
		dirF, err := openNoBlockInRootFile(top, rel)
		if err != nil {
			continue
		}
		ents, err := dirF.ReadDir(-1)
		_ = dirF.Close()
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() {
				childRel := e.Name()
				if rel != "." {
					childRel = filepath.Join(rel, e.Name())
				}
				queue = append(queue, childRel)
			}
		}
	}
}

// copyTreeIntoRoot copies from to the free name dstName inside the pinned dstParent root: a file with its permissions,
// a folder whole via pinned os.Root handles, a link as a link. createdInfo is non-nil iff this call created dstName
// with verified identity, and collided reports whether one of the destination-creation calls failed because dstName already exists.
func (e *CopyEngine) copyTreeIntoRoot(ctx context.Context, from string, dstParent *os.Root, dstName, to string, report Progress) (createdInfo os.FileInfo, collided bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	info, err := os.Lstat(localpath.LongPath(from))
	if err != nil {
		return nil, false, err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(from)
		if err != nil {
			return nil, false, err
		}
		if err := dstParent.Symlink(target, dstName); err != nil {
			return nil, isCopyExistCollisionInRoot(err, dstParent, dstName), err
		}
		report.FileDone()
		if ci, lerr := dstParent.Lstat(dstName); lerr == nil {
			return ci, false, nil
		}
		return info, false, nil
	case info.IsDir():
		// Pin the source directory via os.Root and verify inode identity against Lstat so a mid-copy symlink swap
		// cannot redirect child opens into a guarded directory.
		srcRoot, err := os.OpenRoot(from)
		if err != nil {
			return nil, false, err
		}
		defer srcRoot.Close()
		srcSt, statErr := srcRoot.Stat(".")
		if statErr != nil || !srcSt.IsDir() || !os.SameFile(info, srcSt) {
			if statErr != nil {
				return nil, false, statErr
			}
			return nil, false, errFileChangedLeaf
		}
		if err := dstParent.Mkdir(dstName, info.Mode().Perm()|0o700); err != nil {
			return nil, isCopyExistCollisionInRoot(err, dstParent, dstName), err
		}
		dstRoot, err := dstParent.OpenRoot(dstName)
		if err != nil {
			return nil, false, err
		}
		defer dstRoot.Close()
		dstLstat, lerr := dstParent.Lstat(dstName)
		if lerr != nil {
			return nil, false, lerr
		}
		dstSt, serr := dstRoot.Stat(".")
		if serr != nil || !dstLstat.IsDir() || !os.SameFile(dstLstat, dstSt) {
			if serr != nil {
				return nil, false, serr
			}
			return nil, false, errFileChangedLeaf
		}
		if err := e.copyDirRoot(ctx, srcRoot, from, dstRoot, to, report); err != nil {
			return dstSt, false, err
		}
		if err := dstRoot.Chmod(".", info.Mode().Perm()); err != nil {
			return dstSt, false, err
		}
		report.FileDone()
		return dstSt, false, nil
	case info.Mode().IsRegular():
		// Open without blocking or following symlinks so a FIFO or symlink TOCTOU swap cannot hang or read secrets.
		src, err := openNoBlockFile(from)
		if err != nil {
			return nil, false, err
		}
		defer src.Close()
		fst, err := src.Stat()
		if err != nil {
			return nil, false, err
		}
		if !fst.Mode().IsRegular() || !os.SameFile(info, fst) {
			return nil, false, errFileChangedLeaf
		}
		dst, err := dstParent.OpenFile(dstName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o600)
		if err != nil {
			return nil, isCopyExistCollisionInRoot(err, dstParent, dstName), err
		}
		dstInfo, _ := dst.Stat()
		if _, err := copyProgressContents(ctx, dst, src, report); err != nil {
			_ = dst.Close()
			return dstInfo, false, err
		}
		if err := dst.Chmod(info.Mode().Perm()); err != nil {
			_ = dst.Close()
			return dstInfo, false, err
		}
		if err := dst.Close(); err != nil {
			return dstInfo, false, err
		}
		report.FileDone()
		if dstInfo != nil {
			return dstInfo, false, nil
		}
		return info, false, nil
	}
	report.FileDone()
	return nil, false, nil // sockets, devices, pipes: left out
}

type copyDirFrame struct {
	rel     string
	srcFull string
	dstFull string
	perm    fs.FileMode
	ents    []string
	loaded  bool
	next    int
}

// copyDirRoot iteratively traverses srcRoot into dstRoot using only the two top-level pinned os.Root handles
// (O(1) directory file descriptors regardless of nesting depth), preserving sorted order and post-order chmod.
func (e *CopyEngine) copyDirRoot(ctx context.Context, srcRoot *os.Root, srcFull string, dstRoot *os.Root, dstFull string, report Progress) error {
	stack := []copyDirFrame{{rel: ".", srcFull: srcFull, dstFull: dstFull}}
	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		top := &stack[len(stack)-1]
		if !top.loaded {
			dirF, err := openNoBlockInRootFile(srcRoot, top.rel)
			if err != nil {
				return err
			}
			ents, err := dirF.ReadDir(-1)
			_ = dirF.Close()
			if err != nil {
				return err
			}
			slices.SortFunc(ents, func(a, b fs.DirEntry) int {
				return strings.Compare(a.Name(), b.Name())
			})
			top.ents = make([]string, len(ents))
			for i, e := range ents {
				top.ents[i] = e.Name()
			}
			top.loaded = true
		}
		if top.next >= len(top.ents) {
			done := *top
			stack = stack[:len(stack)-1]
			if done.rel != "." {
				if st, err := dstRoot.Lstat(done.rel); err != nil {
					return err
				} else if !st.IsDir() {
					return errFileChangedLeaf
				}
				if err := dstRoot.Chmod(done.rel, done.perm); err != nil {
					return err
				}
				report.FileDone()
			}
			continue
		}
		name := top.ents[top.next]
		top.next++
		childRel := name
		if top.rel != "." {
			childRel = filepath.Join(top.rel, name)
		}
		srcPath := filepath.Join(top.srcFull, name)
		if e.host.OffLimitsResolved(srcPath) != nil {
			continue
		}
		dstPath := filepath.Join(top.dstFull, name)
		if err := e.host.WritableTree(dstPath); err != nil {
			return err
		}
		info, err := srcRoot.Lstat(childRel)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			target, err := srcRoot.Readlink(childRel)
			if err != nil {
				return err
			}
			if err := dstRoot.Symlink(target, childRel); err != nil {
				return err
			}
			report.FileDone()
		case info.IsDir():
			childDirF, err := openNoBlockInRootFile(srcRoot, childRel)
			if err != nil {
				return err
			}
			fst, serr := childDirF.Stat()
			_ = childDirF.Close()
			if serr != nil || !fst.IsDir() || !os.SameFile(info, fst) {
				if serr != nil {
					return serr
				}
				return errFileChangedLeaf
			}
			if err := dstRoot.Mkdir(childRel, info.Mode().Perm()|0o700); err != nil {
				return err
			}
			stack = append(stack, copyDirFrame{
				rel:     childRel,
				srcFull: srcPath,
				dstFull: dstPath,
				perm:    info.Mode().Perm(),
			})
		case info.Mode().IsRegular():
			if err := copyRegularFileInRoot(ctx, srcRoot, dstRoot, childRel, info, report); err != nil {
				return err
			}
		default:
			report.FileDone() // sockets, devices, pipes: left out
		}
	}
	return nil
}

func copyRegularFileInRoot(ctx context.Context, srcRoot, dstRoot *os.Root, rel string, info os.FileInfo, report Progress) error {
	src, err := openNoBlockInRootFile(srcRoot, rel)
	if err != nil {
		return err
	}
	defer src.Close()
	fst, err := src.Stat()
	if err != nil {
		return err
	}
	if !fst.Mode().IsRegular() || !os.SameFile(info, fst) {
		return errFileChangedLeaf
	}
	dst, err := dstRoot.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm()|0o600)
	if err != nil {
		return err
	}
	if _, err := copyProgressContents(ctx, dst, src, report); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Chmod(info.Mode().Perm()); err != nil {
		_ = dst.Close()
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	report.FileDone()
	return nil
}
