package local

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
	"github.com/nwverse/persona/server/internal/proto"
)

// browserLeafResolution is the no-follow resolution of a rename/delete target.
type browserLeafResolution struct {
	DisplayPath     string
	ParentDisplay   string
	ParentCanonical string
	CanonicalLeaf   string
	Name            string
	RootPath        string
	Sensitive       bool
	SensitiveReason string
}

// resolveEntryNoFollow resolves an entry's parent canonically (enforcing
// symlink/off-limits/root guards) without following the final leaf itself, so
// rename/delete act on a symlink itself rather than its target.
func (e *BrowserEngine) resolveEntryNoFollow(asked, boundaryRoot string) (*browserLeafResolution, error) {
	var realRoot, expandedRoot string
	if strings.TrimSpace(boundaryRoot) != "" {
		var err error
		expandedRoot, err = e.expandPath(boundaryRoot, "")
		if err != nil {
			return nil, err
		}
		realRoot, err = e.resolveCanonicalBoundary(boundaryRoot)
		if err != nil {
			return nil, err
		}
	}

	display, err := e.expandPath(asked, expandedRoot)
	if err != nil {
		return nil, err
	}
	absDisplay := browserAbsPath(display)
	parentDisplay := filepath.Dir(absDisplay)
	if parentDisplay == absDisplay {
		return nil, browserBoundaryError("cannot modify or delete filesystem root")
	}
	leafName, err := machinefile.ValidateEntryName(filepath.Base(absDisplay))
	if err != nil {
		return nil, err
	}

	parentReal, err := e.host.RealPath(parentDisplay)
	if err != nil {
		if e.host.IsPathGuardError(err) {
			return nil, browserBoundaryError(err.Error())
		}
		return nil, e.host.ExplainDenied(display, err)
	}
	parentReal = filepath.Clean(browserLongPath(parentReal))
	canonicalLeaf := filepath.Clean(browserLongPath(filepath.Join(parentReal, leafName)))

	if realRoot != "" && !machinefile.WithinCanonicalRoot(canonicalLeaf, realRoot) {
		return nil, browserBoundaryError("path escapes the allowed root boundary")
	}
	if err := e.host.OffLimitsResolved(canonicalLeaf); err != nil {
		return nil, browserBoundaryError(err.Error())
	}
	if e.machineProtectedEntry(canonicalLeaf) {
		return nil, browserBoundaryError("cannot modify or delete protected directory or file path")
	}
	if canonicalLeaf == parentReal || (e.host.Home() != "" && e.host.IsHome(machinefile.Fold(canonicalLeaf))) {
		return nil, browserBoundaryError("cannot modify or delete protected root directory")
	}
	if realRoot != "" && machinefile.Fold(canonicalLeaf) == machinefile.Fold(realRoot) {
		return nil, browserBoundaryError("cannot modify or delete the root boundary directory itself")
	}

	sensitive, reason := machinefile.ClassifySensitivePath(display, canonicalLeaf)
	return &browserLeafResolution{
		DisplayPath:     display,
		ParentDisplay:   parentDisplay,
		ParentCanonical: parentReal,
		CanonicalLeaf:   canonicalLeaf,
		Name:            leafName,
		RootPath:        realRoot,
		Sensitive:       sensitive,
		SensitiveReason: reason,
	}, nil
}

// buildEntry projects a resolved filesystem entry onto the wire entry shape,
// including symlink target classification and sensitivity labels.
func (e *BrowserEngine) buildEntry(displayPath, canonicalPath, rootPath string, info os.FileInfo) proto.MachineFileEntry {
	name := filepath.Base(displayPath)
	isSymlink := info.Mode()&fs.ModeSymlink != 0
	item := proto.MachineFileEntry{
		Name:    name,
		Path:    displayPath,
		Size:    info.Size(),
		Mode:    info.Mode().String(),
		Perm:    uint32(info.Mode().Perm()),
		ModTime: info.ModTime().UTC(),
		Symlink: isSymlink,
	}
	switch {
	case isSymlink:
		item.Kind = proto.MachineFileEntryKindSymlink
		if target, err := os.Readlink(canonicalPath); err == nil {
			item.LinkTarget = target
		}
		if resolvedTarget, tst, err := e.host.StatSafe(canonicalPath); err == nil {
			if rootPath != "" && !machinefile.WithinCanonicalRoot(resolvedTarget, rootPath) {
				item.TargetKind = proto.MachineFileTargetKindOther
			} else if tst.IsDir() {
				item.TargetKind = proto.MachineFileTargetKindDir
			} else if tst.Mode().IsRegular() {
				item.TargetKind = proto.MachineFileTargetKindFile
				item.Size = tst.Size()
			} else {
				item.TargetKind = proto.MachineFileTargetKindOther
			}
		} else if errors.Is(err, fs.ErrNotExist) || e.host.IsLinkLoopError(err) {
			item.LinkBroken = true
		}
	case info.IsDir():
		item.Kind = proto.MachineFileEntryKindDir
	case info.Mode().IsRegular():
		item.Kind = proto.MachineFileEntryKindFile
	default:
		item.Kind = proto.MachineFileEntryKindOther
	}

	sensitive, reason := machinefile.ClassifySensitivePath(displayPath, canonicalPath)
	if !sensitive && e.host.OffLimitsResolved(canonicalPath) != nil {
		sensitive = true
		reason = "protected"
	}
	item.Sensitive = sensitive
	item.SensitiveReason = reason
	if item.Kind == proto.MachineFileEntryKindFile || (item.Symlink && item.TargetKind == proto.MachineFileTargetKindFile) {
		item.Binary = machinefile.IsBinaryExtension(name)
	}
	return item
}

// ensureDirParent reports the generic parent-not-directory error.
func parentNotDirectory() error { return fmt.Errorf("parent path is not a directory") }
