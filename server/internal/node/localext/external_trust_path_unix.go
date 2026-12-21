//go:build !windows

package localext

import (
	"os"
	"path/filepath"
	"strings"
)

// TrustedPath resolves a configured adapter path under root and refuses any
// link or component outside the trusted boundary. root is the fixture root in
// tests (or "/" in production); when it is not "/" its canonical form is also
// accepted. The final registry file must not be a symlink; fixed programs and
// script paths may be links, but every link traversed must stay trusted.
//
// It is the platform-specific (Unix) implementation; the Windows build refuses
// configuration entirely in the node root.
func TrustedPath(name, root string, executable, finalLink bool) (string, error) {
	fail := func() (string, error) { return "", ExternalAdapterFailure("adapter_config_conflict") }
	if !filepath.IsAbs(name) || name != filepath.Clean(name) || len(name) > 4096 || strings.ContainsRune(name, '\x00') {
		return fail()
	}
	roots := []string{root}
	if root != "/" {
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			return fail()
		}
		roots = append(roots, canonical)
	}
	within := func(path string) bool {
		for _, base := range roots {
			rel, err := filepath.Rel(base, path)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return true
			}
		}
		return false
	}
	if !within(name) {
		return fail()
	}
	trusted := func(path string, info os.FileInfo, directory, executable bool) bool {
		// A fixture root replaces the host's ancestors, not the checks at or below itself.
		return !within(path) || TrustedInfo(info, directory, executable)
	}
	parts, current, links := strings.Split(strings.TrimPrefix(name, "/"), "/"), "/", 0
	info, err := os.Lstat(current)
	if err != nil || !trusted(current, info, true, false) {
		return fail()
	}
	for len(parts) > 0 {
		part := parts[0]
		parts = parts[1:]
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if err != nil {
			return fail()
		}
		last := len(parts) == 0
		if info.Mode()&os.ModeSymlink != 0 {
			links++
			if links > 40 || (last && !finalLink) || !TrustedOwner(info) {
				return fail()
			}
			target, err := os.Readlink(next)
			if err != nil {
				return fail()
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(current, target)
			}
			target = filepath.Clean(target)
			if within(next) && !within(target) {
				return fail()
			}
			parts = append(strings.Split(strings.TrimPrefix(target, "/"), "/"), parts...)
			current = "/"
			continue
		}
		if !trusted(next, info, !last, executable && last) {
			return fail()
		}
		current = next
	}
	if !within(current) {
		return fail()
	}
	return current, nil
}
