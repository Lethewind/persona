package local

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/machineops/local/machinefile"
)

// browserPathOptions controls canonical path and symlink boundary resolution.
// AllowMissingLeaf lets Phase 2 write operations reuse the same canonical
// ancestor + boundary validation for a leaf that does not exist yet.
type browserPathOptions struct {
	AllowMissingLeaf bool
}

// browserPathResolution is the validated result of resolving an operator path.
type browserPathResolution struct {
	Input           string
	DisplayPath     string
	CanonicalPath   string
	RootPath        string
	Symlink         bool
	LinkTarget      string
	Sensitive       bool
	SensitiveReason string
}

// expandBrowserPath expands ~ / ~/ against the host home and optionally anchors
// a relative path to boundaryRoot.
func (e *BrowserEngine) expandPath(raw, boundaryRoot string) (string, error) {
	p, err := machinefile.ValidateRawPath(raw)
	if err != nil {
		return "", err
	}
	home := e.host.Home()
	switch {
	case p == "~":
		if home == "" {
			return "", fmt.Errorf("home directory is unavailable")
		}
		p = home
	case strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`):
		if home == "" {
			return "", fmt.Errorf("home directory is unavailable")
		}
		p = filepath.Join(home, p[2:])
	case !filepath.IsAbs(p):
		if strings.TrimSpace(boundaryRoot) == "" {
			return "", browserBoundaryError("path must be absolute or start with ~/")
		}
		p = filepath.Join(boundaryRoot, p)
	}
	return filepath.Clean(p), nil
}

// resolveCanonicalBoundary validates an optional root boundary directory and
// returns its canonical path.
func (e *BrowserEngine) resolveCanonicalBoundary(boundaryRoot string) (string, error) {
	expanded, err := e.expandPath(boundaryRoot, "")
	if err != nil {
		return "", err
	}
	realRoot, err := e.host.RealPath(browserAbsPath(expanded))
	if err != nil {
		if e.host.IsPathGuardError(err) {
			return "", browserBoundaryError(err.Error())
		}
		return "", e.host.ExplainDenied(expanded, err)
	}
	st, err := os.Stat(realRoot)
	if err != nil {
		return "", e.host.ExplainDenied(expanded, err)
	}
	if !st.IsDir() {
		return "", browserBoundaryError("root boundary must be a directory")
	}
	return filepath.Clean(realRoot), nil
}

// resolvePath performs canonical path and symlink-boundary validation.
func (e *BrowserEngine) resolvePath(asked, boundaryRoot string, opts browserPathOptions) (*browserPathResolution, error) {
	var realRoot string
	var expandedRoot string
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
	canonical, err := e.host.RealPath(absDisplay)
	if err != nil {
		switch {
		case e.host.IsPathGuardError(err):
			return nil, browserBoundaryError(err.Error())
		case opts.AllowMissingLeaf && errors.Is(err, fs.ErrNotExist):
			canonical, err = e.resolveMissingLeaf(absDisplay)
			if err != nil {
				if e.host.IsPathGuardError(err) {
					return nil, browserBoundaryError(err.Error())
				}
				return nil, e.host.ExplainDenied(display, err)
			}
		default:
			return nil, e.host.ExplainDenied(display, err)
		}
	}
	canonical = filepath.Clean(canonical)

	if realRoot != "" && !machinefile.WithinCanonicalRoot(canonical, realRoot) {
		return nil, browserBoundaryError("path escapes the allowed root boundary")
	}

	res := &browserPathResolution{
		Input:         asked,
		DisplayPath:   display,
		CanonicalPath: canonical,
		RootPath:      realRoot,
	}

	// Inspect whether the leaf itself is a symlink without re-traversing
	// off-limits paths.
	parent := filepath.Dir(absDisplay)
	if parent != absDisplay {
		if realParent, perr := e.host.RealPath(parent); perr == nil {
			leaf := filepath.Join(realParent, filepath.Base(absDisplay))
			if lst, lerr := os.Lstat(leaf); lerr == nil && lst.Mode()&fs.ModeSymlink != 0 {
				res.Symlink = true
				if target, rerr := os.Readlink(leaf); rerr == nil {
					res.LinkTarget = target
				}
			}
		}
	}
	if !res.Symlink && machinefile.Fold(canonical) != machinefile.Fold(absDisplay) {
		res.Symlink = true
	}

	res.Sensitive, res.SensitiveReason = machinefile.ClassifySensitivePath(display, canonical)
	return res, nil
}

// resolveMissingLeaf resolves the deepest existing ancestor through RealPath and
// validates the missing relative suffix against off-limits rules so writes
// cannot escape via ancestor symlinks.
func (e *BrowserEngine) resolveMissingLeaf(absDisplay string) (string, error) {
	cur := filepath.Clean(absDisplay)
	var tail []string
	for {
		realCur, err := e.host.RealPath(cur)
		if err == nil {
			slices.Reverse(tail)
			joined := filepath.Clean(filepath.Join(append([]string{realCur}, tail...)...))
			if !machinefile.WithinCanonicalRoot(joined, realCur) {
				return "", browserBoundaryError("path traversal outside resolved ancestor")
			}
			if err := e.host.OffLimitsResolved(joined); err != nil {
				return "", err
			}
			return joined, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", err
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// openSafeRegularFile opens a resolved regular file and verifies against
// TOCTOU swaps.
func (e *BrowserEngine) openSafeRegularFile(res *browserPathResolution) (*os.File, os.FileInfo, error) {
	before, err := os.Stat(res.CanonicalPath)
	if err != nil {
		return nil, nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	if before.IsDir() {
		return nil, nil, fmt.Errorf("path is a directory, not a regular file")
	}
	if !before.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("only regular files can be read")
	}
	f, err := os.Open(res.CanonicalPath)
	if err != nil {
		return nil, nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("only regular files can be read")
	}
	if !sameFileRead(before, st) {
		f.Close()
		return nil, nil, browserFileChangedMarker
	}
	// Re-verify the original display path still resolves to the exact same
	// canonical file.
	rechecked, err := e.host.RealPath(browserAbsPath(res.DisplayPath))
	if err != nil {
		f.Close()
		if e.host.IsPathGuardError(err) {
			return nil, nil, browserBoundaryError(err.Error())
		}
		return nil, nil, e.host.ExplainDenied(res.DisplayPath, err)
	}
	if res.RootPath != "" && !machinefile.WithinCanonicalRoot(rechecked, res.RootPath) {
		f.Close()
		return nil, nil, browserBoundaryError("path escapes the allowed root boundary")
	}
	after, err := os.Stat(rechecked)
	if err != nil || !sameFileRead(st, after) {
		f.Close()
		return nil, nil, browserFileChangedMarker
	}
	return f, st, nil
}

// machineProtectedEntry reports whether canonical is a protected secret,
// state/agent-config/manager ancestor whose relocation, deletion, modification
// or planting would expose secrets or weaponize a protected directory.
func (e *BrowserEngine) machineProtectedEntry(canonical string) bool {
	check := func(p string) bool {
		p = browserLongPath(p)
		if strings.HasPrefix(machinefile.Fold(filepath.Base(p)), "manager.json") {
			return true
		}
		if e.host.OffLimitsResolved(p) != nil {
			return true
		}
		if e.host.HasProtectedDescendant(p) {
			return true
		}
		if slices.ContainsFunc(e.host.InDataDirs(machinefile.Fold(p)), machinefile.DataSecretAncestor) {
			return true
		}
		if e.host.IsManagerDir(p) && !e.host.IsHome(machinefile.Fold(p)) {
			return true
		}
		if e.host.SecretBehind(p) {
			return true
		}
		return false
	}
	if check(canonical) {
		return true
	}
	if runtime.GOOS == "windows" {
		base := filepath.Base(canonical)
		if trimmed := strings.TrimRight(base, ". "); trimmed != "" && trimmed != "." && trimmed != ".." && trimmed != base {
			if check(filepath.Join(filepath.Dir(canonical), trimmed)) {
				return true
			}
		}
	}
	return false
}
