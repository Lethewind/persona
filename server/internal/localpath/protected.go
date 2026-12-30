package localpath

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
)

// A home's protected folders and files (its credentials) are refused by file identity as well as by name: a walk that
// reaches one by any path that names the same file (another spelling of a name, a hard link to a file) is refused,
// which a name check alone cannot promise.

// protectedTTL is how long the identities looked up for a home are reused; one made meanwhile is still refused by name.
const protectedTTL = 5 * time.Second

type protectedLook struct {
	at         time.Time
	known      []os.FileInfo
	paths      []string // protected paths, both at their home location and with links followed
	unresolved bool
}

var (
	protectedMu    sync.Mutex
	protectedHomes = map[string]protectedLook{}
)

func lookProtected(home string, rels []string) protectedLook {
	key := home + "\x00" + strings.Join(rels, "\x00")
	protectedMu.Lock()
	defer protectedMu.Unlock()
	if l, ok := protectedHomes[key]; ok && time.Since(l.at) < protectedTTL {
		return l
	}
	l := protectedLook{at: time.Now()}
	if _, err := os.Stat(home); err != nil {
		l.unresolved = true
	} else {
		for _, rel := range rels {
			p := filepath.Join(home, filepath.FromSlash(rel))
			lst, lerr := os.Lstat(p)
			if lerr == nil {
				l.known = append(l.known, lst)
				l.paths = append(l.paths, p)
			}
			if st, err := os.Stat(p); err == nil {
				if lerr != nil || !os.SameFile(lst, st) {
					l.known = append(l.known, st)
				}
				if real, err := filepath.EvalSymlinks(p); err == nil && (lerr != nil || real != p) {
					l.paths = append(l.paths, real)
				}
			}
		}
	}
	protectedHomes[key] = l
	return l
}

// IsProtected reports whether st, a folder or file reached while following a path, is one of rels (relative to home,
// slash-separated) by file identity.
func IsProtected(st os.FileInfo, home string, rels []string) bool {
	if home == "" || st == nil {
		return false
	}
	return slices.ContainsFunc(lookProtected(home, rels).known, func(k os.FileInfo) bool { return os.SameFile(k, st) })
}

// HomeUnresolved reports whether home is set but cannot be looked at, so no path can be told to lie in it.
func HomeUnresolved(home string, rels []string) bool {
	return home != "" && lookProtected(home, rels).unresolved
}

// NamedAnywhere reports whether p (folded with identity.FoldName, slash-separated) is, ends in or passes through one of rels at
// any depth: the strictest reading of rels, for when their home cannot be resolved.
func NamedAnywhere(p string, rels []string) bool {
	for _, rel := range rels {
		r := identity.FoldName(rel)
		if p == r || strings.HasSuffix(p, "/"+r) || strings.Contains(p, "/"+r+"/") {
			return true
		}
	}
	return false
}

func isProtectedStep(p, home string, rels []string) bool {
	if st, err := os.Lstat(p); err == nil {
		if IsProtected(st, home, rels) {
			return true
		}
		if st.Mode()&os.ModeSymlink != 0 {
			if target, err := os.Stat(p); err == nil && IsProtected(target, home, rels) {
				return true
			}
		}
	}
	return false
}

// ProtectedOnTheWay reports whether path (links followed) or a folder it lies in is one of rels by file identity.
func ProtectedOnTheWay(path, home string, rels []string) bool {
	if home == "" || path == "" {
		return false
	}
	// Walk uncollapsed raw prefixes first so dangling symlinks followed by ".." cannot be folded away by filepath.Clean.
	raw := StripWinExtendedPath(path)
	if vol := filepath.VolumeName(raw); len(raw) > len(vol)+1 {
		raw = trimTrailingSeps(raw, len(vol)+1)
	}
	for q := raw; ; {
		if isProtectedStep(q, home, rels) {
			return true
		}
		parent, _, ok := splitRawPathTail(q)
		if !ok {
			break
		}
		q = parent
	}
	// Resolve symlinks (preserving symlinks before "..") and walk the physical path upward.
	resolved := ResolveExisting(path, EvalPathLinks)
	for p := filepath.Clean(resolved); ; p = filepath.Dir(p) {
		if isProtectedStep(p, home, rels) {
			return true
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

// ContainsProtected reports whether dir is, by file identity, one of rels or a folder one of them lies in: reading the
// whole of dir reads it too.
func ContainsProtected(dir, home string, rels []string) bool {
	st, err := os.Stat(dir)
	if home == "" || err != nil {
		return false
	}
	for _, p := range lookProtected(home, rels).paths {
		for q := p; ; q = filepath.Dir(q) {
			if qs, err := os.Stat(q); err == nil && os.SameFile(qs, st) {
				return true
			}
			if filepath.Dir(q) == q {
				break
			}
		}
	}
	return false
}
