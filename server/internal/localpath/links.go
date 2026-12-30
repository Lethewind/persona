package localpath

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

var (
	ErrOffLimits    = errors.New("this path holds secrets and is not readable remotely")
	ErrTooManyLinks = errors.New("too many links")
)

const MaxLinks = 40

// ReadPathLink resolves a symlink (and on Windows Go 1.23+, an NTFS directory junction reported as
// fs.ModeIrregular without fs.ModeSymlink). Non-surrogate reparse points (OneDrive/AppExecLink) return
// fs.ErrNotExist from os.Readlink; all other Readlink errors fail closed.
func ReadPathLink(next string, st os.FileInfo, isLeaf bool) (target string, isLink bool, err error) {
	if st.Mode()&fs.ModeSymlink != 0 {
		raw, err := os.Readlink(next)
		if err != nil {
			return "", false, err
		}
		if runtime.GOOS == "windows" {
			norm, ok := NormalizeWinLinkTarget(raw)
			if !ok {
				return "", false, ErrOffLimits
			}
			return norm, true, nil
		}
		return raw, true, nil
	}
	if runtime.GOOS == "windows" && st.Mode()&fs.ModeIrregular != 0 {
		raw, rerr := os.Readlink(next)
		if rerr != nil {
			if errors.Is(rerr, fs.ErrNotExist) && (st.IsDir() || isLeaf) {
				return "", false, nil
			}
			return "", false, rerr
		}
		norm, ok := NormalizeWinLinkTarget(raw)
		// NTFS junctions are always absolute; reject unmapped Volume GUIDs, raw \Device\... paths, or relative targets.
		if !ok || !isWinAbsPath(norm) {
			return "", false, ErrOffLimits
		}
		return norm, true, nil
	}
	return "", false, nil
}

// EvalPathLinks resolves symlinks and (on Windows) NTFS directory junctions in an existing path,
// matching Node.realPath so homeRel, isHome, evalExistingPrefix, and RealHome stay consistent on Go 1.23+.
func EvalPathLinks(path string) (string, error) {
	if runtime.GOOS != "windows" {
		return filepath.EvalSymlinks(path)
	}
	if !filepath.IsAbs(path) {
		var err error
		if path, err = filepath.Abs(path); err != nil {
			return "", err
		}
	}
	norm, ok := NormalizeWinLinkTarget(path)
	if !ok {
		return "", ErrOffLimits
	}
	path = LongPath(norm)
	vol := filepath.VolumeName(path)
	done := vol + string(filepath.Separator)
	pending := SplitPath(path[len(vol):])
	links := 0
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			done = filepath.Dir(done)
			continue
		}
		next := filepath.Join(done, c)
		if strings.Contains(c, "~") {
			next = LongPath(next)
		}
		st, err := os.Lstat(next)
		if err != nil {
			return "", err
		}
		target, isLink, err := ReadPathLink(next, st, len(pending) == 0)
		if err != nil {
			return "", err
		}
		if !isLink {
			done = next
			continue
		}
		if links++; links > MaxLinks {
			return "", fmt.Errorf("%w: %s", ErrTooManyLinks, path)
		}
		if filepath.IsAbs(target) {
			v := filepath.VolumeName(target)
			done, target = v+string(filepath.Separator), target[len(v):]
		} else if IsWinDriveRooted(target) {
			done = filepath.VolumeName(done) + string(filepath.Separator)
		}
		pending = append(SplitPath(target), pending...)
	}
	return done, nil
}

func IsWinDriveLetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func IsWinDriveRooted(p string) bool {
	if len(p) == 0 || (p[0] != '\\' && p[0] != '/') {
		return false
	}
	return len(p) == 1 || (p[1] != '\\' && p[1] != '/')
}

func isWinAbsPath(p string) bool {
	slashed := strings.ReplaceAll(p, `\`, `/`)
	if len(slashed) >= 3 && IsWinDriveLetter(slashed[0]) && slashed[1] == ':' && slashed[2] == '/' {
		return true
	}
	if strings.HasPrefix(slashed, "//") {
		rest := slashed[2:]
		host, after, ok := strings.Cut(rest, "/")
		share, _, _ := strings.Cut(after, "/")
		return ok && host != "" && host != "?" && host != "." && share != ""
	}
	return false
}

// NormalizeWinLinkTarget strips Windows verbatim and NT object prefixes (\\?\, \\.\, \??\, and
// forward/mixed-slash equivalents) that callers or os.Readlink produce for NTFS junctions and
// symlinks. Targets that do not resolve to a concrete drive-rooted or UNC host/share path (such as
// \??\Volume{GUID}\..., \\?\UNC\?\C:\..., or drive-relative C:foo) fail closed (ok = false).
func NormalizeWinLinkTarget(target string) (string, bool) {
	slashed := strings.ReplaceAll(target, `\`, `/`)
	for _, pref := range []string{"//?/unc/", "//./unc/", "/??/unc/"} {
		if len(slashed) >= len(pref) && strings.EqualFold(slashed[:len(pref)], pref) {
			rest := slashed[len(pref):]
			host, after, ok := strings.Cut(rest, "/")
			share, _, _ := strings.Cut(after, "/")
			if !ok || host == "" || share == "" || strings.HasPrefix(host, "?") || strings.HasPrefix(host, ".") {
				return "", false
			}
			return `\\` + strings.ReplaceAll(rest, "/", `\`), true
		}
	}
	for _, pref := range []string{"//?/", "//./", "/??/"} {
		if strings.HasPrefix(slashed, pref) {
			rest := slashed[len(pref):]
			if len(rest) == 2 && IsWinDriveLetter(rest[0]) && rest[1] == ':' {
				return rest + `\`, true
			}
			if len(rest) >= 3 && IsWinDriveLetter(rest[0]) && rest[1] == ':' && rest[2] == '/' {
				return strings.ReplaceAll(rest, "/", `\`), true
			}
			return "", false
		}
	}
	if slashed == "//?" || slashed == "//." || slashed == "/??" {
		return "", false
	}
	// Reject unprefixed drive-relative targets ("C:", "C:foo") which cannot be anchored cleanly.
	if len(slashed) >= 2 && IsWinDriveLetter(slashed[0]) && slashed[1] == ':' && (len(slashed) < 3 || slashed[2] != '/') {
		return "", false
	}
	return target, true
}

// StripWinExtendedPath removes Windows extended-length verbatim prefixes
// (\\?\C:\... -> C:\... and \\?\UNC\host\share\... -> \\host\share\..., plus forward-slash equivalents)
// while leaving non-DOS verbatim paths (such as \\?\Volume{GUID}\..., \\?\C:, \\?\C:rel, or \\?\UNC\?\...)
// and Unix paths untouched.
func StripWinExtendedPath(p string) string {
	if len(p) < 6 {
		return p
	}
	forward := false
	var rest string
	switch {
	case strings.HasPrefix(p, `\\?\`):
		rest = p[4:]
	case strings.HasPrefix(p, `//?/`):
		forward = true
		rest = p[4:]
	default:
		return p
	}
	if len(rest) >= 4 && (strings.EqualFold(rest[:4], `unc\`) || strings.EqualFold(rest[:4], `unc/`)) {
		unc := rest[4:]
		slashed := strings.ReplaceAll(unc, `\`, `/`)
		host, after, ok := strings.Cut(slashed, "/")
		share, _, _ := strings.Cut(after, "/")
		if !ok || host == "" || share == "" || share == "." || share == ".." ||
			strings.HasPrefix(host, "?") || strings.HasPrefix(host, ".") {
			return p
		}
		if forward {
			return `//` + unc
		}
		return `\\` + strings.ReplaceAll(unc, "/", `\`)
	}
	if len(rest) >= 3 && IsWinDriveLetter(rest[0]) && rest[1] == ':' && (rest[2] == '\\' || rest[2] == '/') {
		return rest
	}
	return p
}

func SplitPath(p string) []string {
	return strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == filepath.Separator })
}

// RealHome is home with its links followed when that is another path, for node.info's home_real; "" when it is the
// same path, is not absolute, or cannot be resolved.
func RealHome(home string) string {
	if home == "" || !filepath.IsAbs(home) {
		return ""
	}
	real, err := EvalPathLinks(home)
	if err != nil || real == filepath.Clean(home) {
		return ""
	}
	return real
}

// Within reports whether dir is root or under it. Both paths are cleaned before comparing;
// Windows comparisons are case-insensitive, and roots ending in a separator ("/", "C:\") are handled directly.
func Within(dir, root string) bool {
	dir = StripWinExtendedPath(dir)
	root = StripWinExtendedPath(root)
	if dir == "" || root == "" {
		return false
	}
	dir = filepath.Clean(dir)
	root = filepath.Clean(root)
	if runtime.GOOS == "windows" {
		dir, root = strings.ToLower(dir), strings.ToLower(root)
	}
	if dir == root {
		return true
	}
	sep := string(filepath.Separator)
	if strings.HasSuffix(root, sep) {
		return strings.HasPrefix(dir, root)
	}
	return strings.HasPrefix(dir, root+sep)
}

func IsInsideOrEqual(sub, base string) bool {
	sub = StripWinExtendedPath(sub)
	base = StripWinExtendedPath(base)
	if sub == "" || base == "" {
		return false
	}
	if sub == base {
		return true
	}
	rel, err := filepath.Rel(base, sub)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func isPathSep(b byte) bool {
	return b == '/' || b == filepath.Separator
}

func trimTrailingSeps(q string, minLen int) string {
	for len(q) > minLen && isPathSep(q[len(q)-1]) {
		q = q[:len(q)-1]
	}
	return q
}

// splitRawPathTail peels the final raw component from q without calling filepath.Clean,
// preserving symlinks before ".." until evaluated.
func splitRawPathTail(q string) (parent, leaf string, ok bool) {
	vol := filepath.VolumeName(q)
	q = trimTrailingSeps(q, len(vol)+1)
	if len(q) <= len(vol) || (len(q) == len(vol)+1 && isPathSep(q[len(vol)])) || q[len(vol):] == "." {
		return "", "", false
	}
	idx := -1
	for i := len(q) - 1; i >= len(vol); i-- {
		if isPathSep(q[i]) {
			idx = i
			break
		}
	}
	if idx == -1 {
		return vol + ".", q[len(vol):], true
	}
	if idx == len(vol) {
		return q[:idx+1], q[idx+1:], true
	}
	parent = trimTrailingSeps(q[:idx], len(vol)+1)
	return parent, q[idx+1:], true
}

// ResolveExisting resolves the longest existing ancestor and preserves its missing suffix.
func ResolveExisting(p string, eval func(string) (string, error)) string {
	p = StripWinExtendedPath(p)
	var leaves []string
	for q := p; ; {
		if real, err := eval(q); err == nil {
			parts := make([]string, 0, 1+len(leaves))
			parts = append(parts, real)
			for i := len(leaves) - 1; i >= 0; i-- {
				parts = append(parts, leaves[i])
			}
			return StripWinExtendedPath(filepath.Join(parts...))
		}
		parent, leaf, ok := splitRawPathTail(q)
		if !ok {
			return p
		}
		leaves = append(leaves, leaf)
		q = parent
	}
}
