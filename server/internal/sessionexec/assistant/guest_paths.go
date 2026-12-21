package assistant

import (
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// GuestPathFold reports whether path comparisons must be case-folded (the
// macOS and Windows filesystems are case-insensitive).
func GuestPathFold() bool { return runtime.GOOS == "darwin" || runtime.GOOS == "windows" }

// FoldGuestPath canonicalizes a path for guest containment comparisons,
// lower-casing it on case-insensitive volumes.
func FoldGuestPath(p string) string {
	clean := filepath.Clean(identity.NodePath(p))
	if GuestPathFold() {
		return strings.ToLower(clean)
	}
	return clean
}

// PathEqualOrUnder reports whether candidate is target or nested inside it,
// with the same case folding as the guest path checks.
func PathEqualOrUnder(candidate, target string) bool {
	if candidate == "" || target == "" {
		return false
	}
	rel, err := filepath.Rel(FoldGuestPath(target), FoldGuestPath(candidate))
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// SplitGuestPath splits a canonical path into its components.
func SplitGuestPath(p string) []string { return strings.Split(p, string(filepath.Separator)) }

// AnyFoldPrefix reports whether any candidate path has one of roots as a prefix,
// comparing components case-insensitively.
func AnyFoldPrefix(cands, roots [][]string) bool {
	for _, r := range roots {
	cand:
		for _, c := range cands {
			if len(c) < len(r) {
				continue
			}
			for i, part := range r {
				if !strings.EqualFold(c[i], part) {
					continue cand
				}
			}
			return true
		}
	}
	return false
}

// PathResolver supplies the pass-dependent filesystem spellings and symlink
// resolution the guest path rules need. A nil resolver uses fresh lookups.
// The carrier is unexported with an exported alias to keep the library's
// exported-record count at zero.
type PathResolver = pathResolver

type pathResolver struct {
	// DiskCase spells a path with its on-disk component casing.
	DiskCase func(path string) string
	// RealPath resolves symlinks for an existing path ("" when unavailable).
	RealPath func(path string) string
}

// DefaultPathResolver uses fresh, pass-free filesystem lookups.
func DefaultPathResolver() PathResolver {
	return pathResolver{
		DiskCase: localpath.DiskCase,
		RealPath: func(p string) string { return realPathFresh(p) },
	}
}

// GuestPathCandidates returns the lexical, disk-cased and symlink-resolved
// spellings of p that containment checks must consider.
func GuestPathCandidates(p string, r PathResolver) []string {
	clean := filepath.Clean(identity.NodePath(p))
	out := []string{clean}
	add := func(s string) {
		if s != "" && !containsString(out, s) {
			out = append(out, s)
		}
	}
	if r.DiskCase != nil {
		add(r.DiskCase(clean))
	} else {
		add(localpath.DiskCase(clean))
	}
	real := ""
	if r.RealPath != nil {
		real = r.RealPath(clean)
	} else {
		real = realPathFresh(clean)
	}
	if resolved := real; resolved != "" {
		add(resolved)
		if r.DiskCase != nil {
			add(r.DiskCase(resolved))
		} else {
			add(localpath.DiskCase(resolved))
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// GuestRootSpellings returns the `<name>` directory of each state root as
// given and with symlinks resolved.
func GuestRootSpellings(dirs []string, name string, r PathResolver) []string {
	var out []string
	for _, rawRoot := range dirs {
		if rawRoot == "" {
			continue
		}
		root := filepath.Clean(identity.NodePath(filepath.Join(filepath.Clean(rawRoot), name)))
		out = append(out, root)
		if r.RealPath != nil {
			if resolved := r.RealPath(root); resolved != "" {
				out = append(out, resolved)
			}
		} else if resolved := realPathFresh(root); resolved != "" {
			out = append(out, resolved)
		}
	}
	return out
}

// MeetingRoomDir reports whether rel names one meeting room directory
// (guest-meeting/<uuid>) under a state directory spelling.
func MeetingRoomDir(rel string) bool {
	sub, ok := compat.StateSubpath(filepath.ToSlash(rel))
	if !ok {
		return false
	}
	parent, name := filepath.Split(sub)
	return strings.Trim(parent, "/") == "guest-meeting" && UUIDPattern.MatchString(name)
}

// ClaudeProjectName is the name Claude Code gives the projects folder of the
// conversations run in dir.
func ClaudeProjectName(dir string) string {
	var b strings.Builder
	for _, c := range filepath.Clean(dir) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// IsOwnerStateDirCaseFolded reports whether dir is an owner assistant/space/
// track state directory under a case-folded state root.
func IsOwnerStateDirCaseFolded(dir string) bool {
	if !GuestPathFold() {
		return false
	}
	base := strings.ToLower(filepath.Base(dir))
	parent := filepath.Dir(dir)
	parentBase := strings.ToLower(filepath.Base(parent))
	if (identity.IsManagerDirName(base, "assistant") || identity.IsManagerDirName(base, identity.SpaceHealth) ||
		identity.IsManagerDirName(base, "tracks")) && compat.IsStateDir(parentBase) {
		return true
	}
	if identity.ValidTrackSlug(base) && identity.IsManagerDirName(parentBase, "tracks") &&
		compat.IsStateDir(strings.ToLower(filepath.Base(filepath.Dir(parent)))) {
		return true
	}
	return false
}
