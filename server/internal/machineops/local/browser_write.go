package local

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// WriteEdit performs bounded UTF-8 text editing with strict mtime + SHA-256 CAS,
// sensitive-file confirmation and atomic same-directory temp-file rename
// preserving mode. It is the leaf equivalent of the node machineFileWrite
// orchestration; the host supplies guards and the post-write mtime nudge.
func (e *BrowserEngine) WriteEdit(req proto.MachineFileWriteRequest) (*proto.MachineFileWriteResponse, error) {
	if req.ExpectedMtime.IsZero() || strings.TrimSpace(req.ExpectedSHA256) == "" {
		return nil, fmt.Errorf("expected_mtime and expected_sha256 are required for CAS save")
	}

	res, err := e.resolvePath(req.Path, req.Root, browserPathOptions{})
	if err != nil {
		return nil, err
	}
	res.CanonicalPath = filepath.Clean(browserLongPath(res.CanonicalPath))
	if e.machineProtectedEntry(res.CanonicalPath) {
		return nil, browserBoundaryError("cannot modify protected directory or file path")
	}
	if res.Sensitive && !req.ConfirmSensitive {
		return nil, browserSensitiveConfirmError(res.SensitiveReason)
	}

	newBytes := []byte(req.Text)
	if err := machinefile.ValidateUTF8Text(res.DisplayPath, newBytes); err != nil {
		return nil, err
	}

	f, st, err := e.openSafeRegularFile(res)
	if err != nil {
		return nil, err
	}
	if st.Size() > proto.MachineFileEditMaxBytes {
		_ = f.Close()
		return nil, machinefile.TooLargeError(fmt.Sprintf("file exceeds maximum editable size (%d bytes)", proto.MachineFileEditMaxBytes))
	}
	curBytes, rerr := io.ReadAll(io.LimitReader(f, int64(proto.MachineFileEditMaxBytes)+1))
	_ = f.Close()
	if rerr != nil {
		return nil, rerr
	}
	if len(curBytes) > proto.MachineFileEditMaxBytes {
		return nil, machinefile.TooLargeError(fmt.Sprintf("file exceeds maximum editable size (%d bytes)", proto.MachineFileEditMaxBytes))
	}
	if bin, _ := machinefile.IsBinaryPreviewContent(res.DisplayPath, curBytes, false, false); bin {
		return nil, machinefile.BinaryError("binary files cannot be edited as text")
	}

	curSHA := machinefile.SHA256HexBytes(curBytes)
	curMtime := st.ModTime().UTC()
	if !editCASMatches(curMtime, curSHA, fileRevision(st), req.ExpectedMtime, req.ExpectedSHA256, req.ExpectedRevision) {
		return nil, browserChangedError(st, curSHA)
	}

	dir := filepath.Dir(res.CanonicalPath)
	tmp, err := os.CreateTemp(dir, ".persona-mfedit-*")
	if err != nil {
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(newBytes); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Chmod(st.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}

	if hook := e.host.WriteBeforeVerify(); hook != nil {
		hook()
	}

	// Re-verify target resolves to the exact same canonical path and inode
	// before atomic rename.
	rechecked, err := e.host.RealPath(browserAbsPath(res.DisplayPath))
	if err != nil {
		if e.host.IsPathGuardError(err) {
			return nil, browserBoundaryError(err.Error())
		}
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	rechecked = filepath.Clean(browserLongPath(rechecked))
	if res.RootPath != "" && !machinefile.WithinCanonicalRoot(rechecked, res.RootPath) {
		return nil, browserBoundaryError("path escapes the allowed root boundary")
	}
	if rechecked != res.CanonicalPath {
		return nil, browserBoundaryError("target path changed during save")
	}
	now, err := os.Lstat(rechecked)
	if err != nil {
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	if !now.Mode().IsRegular() || !sameFileRead(st, now) || !now.ModTime().UTC().Equal(curMtime) || now.Size() != st.Size() {
		return nil, browserChangedError(now, "")
	}

	if err := os.Rename(tmpPath, rechecked); err != nil {
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	committed = true
	e.host.PastRevision(rechecked, st)

	finalSt, err := os.Stat(rechecked)
	if err != nil {
		return nil, err
	}
	return &proto.MachineFileWriteResponse{
		Path:            res.DisplayPath,
		CanonicalPath:   res.CanonicalPath,
		Name:            filepath.Base(res.DisplayPath),
		Size:            finalSt.Size(),
		Mode:            finalSt.Mode().String(),
		Perm:            uint32(finalSt.Mode().Perm()),
		ModTime:         finalSt.ModTime().UTC(),
		Revision:        fileRevision(finalSt),
		SHA256:          machinefile.SHA256HexBytes(newBytes),
		Sensitive:       res.Sensitive,
		SensitiveReason: res.SensitiveReason,
	}, nil
}

// Create creates a new regular file or directory inside Dir, never overwriting
// an existing entry.
func (e *BrowserEngine) Create(req proto.MachineFileCreateRequest) (*proto.MachineFileCreateResponse, error) {
	kind := proto.MachineFileCreateKind(strings.TrimSpace(string(req.Kind)))
	if !kind.Valid() {
		return nil, fmt.Errorf("kind must be 'file' or 'dir'")
	}
	name, err := machinefile.ValidateEntryName(req.Name)
	if err != nil {
		return nil, err
	}
	dirRes, err := e.resolvePath(req.Dir, req.Root, browserPathOptions{})
	if err != nil {
		return nil, err
	}
	dirSt, err := os.Stat(dirRes.CanonicalPath)
	if err != nil {
		return nil, e.host.ExplainDenied(dirRes.DisplayPath, err)
	}
	if !dirSt.IsDir() {
		return nil, fmt.Errorf("parent path is not a directory")
	}

	targetDisplay := filepath.Join(dirRes.DisplayPath, name)
	targetRes, err := e.resolvePath(targetDisplay, req.Root, browserPathOptions{AllowMissingLeaf: true})
	if err != nil {
		return nil, err
	}
	targetRes.CanonicalPath = filepath.Clean(browserLongPath(targetRes.CanonicalPath))
	dirCanonical := filepath.Clean(browserLongPath(dirRes.CanonicalPath))
	sameParent := filepath.Dir(targetRes.CanonicalPath) == dirCanonical
	if runtime.GOOS == "windows" {
		sameParent = machinefile.Fold(filepath.Dir(targetRes.CanonicalPath)) == machinefile.Fold(dirCanonical)
	}
	if !sameParent {
		return nil, browserBoundaryError("target directory changed during creation")
	}
	if e.machineProtectedEntry(targetRes.CanonicalPath) {
		return nil, browserBoundaryError("cannot create protected directory or file path")
	}
	if targetRes.Sensitive && !req.ConfirmSensitive {
		return nil, browserSensitiveConfirmError(targetRes.SensitiveReason)
	}
	if _, err := os.Lstat(targetRes.CanonicalPath); err == nil {
		return nil, browserExistsError(name)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, e.host.ExplainDenied(targetRes.DisplayPath, err)
	}

	if kind == proto.MachineFileCreateKindDir {
		if err := os.Mkdir(targetRes.CanonicalPath, 0o755); err != nil {
			if errors.Is(err, fs.ErrExist) {
				return nil, browserExistsError(name)
			}
			return nil, e.host.ExplainDenied(targetRes.DisplayPath, err)
		}
		st, err := os.Lstat(targetRes.CanonicalPath)
		if err != nil {
			return nil, err
		}
		return &proto.MachineFileCreateResponse{
			Entry:         e.buildEntry(targetRes.DisplayPath, targetRes.CanonicalPath, targetRes.RootPath, st),
			CanonicalPath: targetRes.CanonicalPath,
		}, nil
	}

	data := []byte(req.Text)
	if err := machinefile.ValidateUTF8Text(targetRes.DisplayPath, data); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(dirRes.CanonicalPath, ".persona-mfnew-*")
	if err != nil {
		return nil, e.host.ExplainDenied(targetRes.DisplayPath, err)
	}
	tmpPath := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()
	if len(data) > 0 {
		if _, err := tmp.Write(data); err != nil {
			_ = tmp.Close()
			return nil, err
		}
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := e.host.RenameExclusive(tmpPath, targetRes.CanonicalPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, browserExistsError(name)
		}
		return nil, e.host.ExplainDenied(targetRes.DisplayPath, err)
	}
	committed = true

	st, err := os.Lstat(targetRes.CanonicalPath)
	if err != nil {
		return nil, err
	}
	return &proto.MachineFileCreateResponse{
		Entry:         e.buildEntry(targetRes.DisplayPath, targetRes.CanonicalPath, targetRes.RootPath, st),
		CanonicalPath: targetRes.CanonicalPath,
		Revision:      fileRevision(st),
		SHA256:        machinefile.SHA256HexBytes(data),
	}, nil
}

// Rename renames or moves an entry within allowed roots without silently
// overwriting an existing target.
func (e *BrowserEngine) Rename(req proto.MachineFileRenameRequest) (*proto.MachineFileRenameResponse, error) {
	srcRes, err := e.resolveEntryNoFollow(req.Path, req.Root)
	if err != nil {
		return nil, err
	}
	srcInfo, err := os.Lstat(srcRes.CanonicalLeaf)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, browserNotFoundError(srcRes.DisplayPath)
	}
	if err != nil {
		return nil, e.host.ExplainDenied(srcRes.DisplayPath, err)
	}

	destRes, err := e.resolveEntryNoFollow(req.DestPath, req.Root)
	if err != nil {
		return nil, err
	}
	destParentSt, err := os.Stat(destRes.ParentCanonical)
	if err != nil {
		return nil, e.host.ExplainDenied(destRes.ParentDisplay, err)
	}
	if !destParentSt.IsDir() {
		return nil, fmt.Errorf("destination parent is not a directory")
	}

	if (srcRes.Sensitive || destRes.Sensitive) && !req.ConfirmSensitive {
		reason := srcRes.SensitiveReason
		if reason == "" {
			reason = destRes.SensitiveReason
		}
		return nil, browserSensitiveConfirmError(reason)
	}

	if srcRes.CanonicalLeaf == destRes.CanonicalLeaf {
		return &proto.MachineFileRenameResponse{
			OldPath:       srcRes.DisplayPath,
			Path:          destRes.DisplayPath,
			CanonicalPath: destRes.CanonicalLeaf,
			Name:          destRes.Name,
			Entry:         e.buildEntry(destRes.DisplayPath, destRes.CanonicalLeaf, destRes.RootPath, srcInfo),
		}, nil
	}

	// Refuse moving a directory into itself or any descendant.
	if srcInfo.IsDir() && machinefile.WithinCanonicalRoot(destRes.CanonicalLeaf, srcRes.CanonicalLeaf) {
		return nil, browserBoundaryError("cannot move a directory into itself")
	}

	// Allow case-only rename of the exact same entry on case-insensitive
	// filesystems, without letting distinct hard links bypass overwrite guard.
	caseOnlySameEntry := false
	if srcRes.ParentCanonical == destRes.ParentCanonical &&
		srcRes.Name != destRes.Name &&
		strings.EqualFold(srcRes.Name, destRes.Name) {
		if dstSt, err := os.Lstat(destRes.CanonicalLeaf); err == nil && os.SameFile(dstSt, srcInfo) {
			caseOnlySameEntry = true
		}
	}
	if caseOnlySameEntry {
		if err := os.Rename(srcRes.CanonicalLeaf, destRes.CanonicalLeaf); err != nil {
			return nil, e.host.ExplainRename(srcRes.DisplayPath, e.host.ExplainDenied(destRes.DisplayPath, err))
		}
	} else {
		if err := e.host.RenameExclusive(srcRes.CanonicalLeaf, destRes.CanonicalLeaf); err != nil {
			if errors.Is(err, os.ErrExist) {
				return nil, browserExistsError(destRes.Name)
			}
			return nil, e.host.ExplainRename(srcRes.DisplayPath, e.host.ExplainDenied(destRes.DisplayPath, err))
		}
	}

	newInfo, err := os.Lstat(destRes.CanonicalLeaf)
	if err != nil {
		return nil, err
	}
	return &proto.MachineFileRenameResponse{
		OldPath:       srcRes.DisplayPath,
		Path:          destRes.DisplayPath,
		CanonicalPath: destRes.CanonicalLeaf,
		Name:          destRes.Name,
		Entry:         e.buildEntry(destRes.DisplayPath, destRes.CanonicalLeaf, destRes.RootPath, newInfo),
	}, nil
}

// Delete removes a single regular file, symlink (without following) or empty
// directory. Non-empty directories are refused; sensitive entries require
// ConfirmSensitive.
func (e *BrowserEngine) Delete(req proto.MachineFileDeleteRequest) (*proto.MachineFileDeleteResponse, error) {
	res, err := e.resolveEntryNoFollow(req.Path, req.Root)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(res.CanonicalLeaf)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, browserNotFoundError(res.DisplayPath)
	}
	if err != nil {
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}

	if res.Sensitive && !req.ConfirmSensitive {
		return nil, browserSensitiveConfirmError(res.SensitiveReason)
	}

	kind := proto.MachineFileDeleteKindFile
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		kind = proto.MachineFileDeleteKindSymlink
	case st.IsDir():
		kind = proto.MachineFileDeleteKindDir
		df, derr := os.Open(res.CanonicalLeaf)
		if derr != nil {
			return nil, e.host.ExplainDenied(res.DisplayPath, derr)
		}
		names, rerr := df.Readdirnames(1)
		_ = df.Close()
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, e.host.ExplainDenied(res.DisplayPath, rerr)
		}
		if len(names) > 0 {
			return nil, machinefile.NotEmptyError()
		}
	}

	if err := os.Remove(res.CanonicalLeaf); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, browserNotFoundError(res.DisplayPath)
		}
		if kind == proto.MachineFileDeleteKindDir {
			if ents, rerr := os.ReadDir(res.CanonicalLeaf); rerr == nil && len(ents) > 0 {
				return nil, machinefile.NotEmptyError()
			}
		}
		return nil, e.host.ExplainDenied(res.DisplayPath, err)
	}

	return &proto.MachineFileDeleteResponse{
		Path:          res.DisplayPath,
		CanonicalPath: res.CanonicalLeaf,
		Kind:          kind,
		Deleted:       true,
	}, nil
}
