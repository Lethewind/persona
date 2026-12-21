package machinefile

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
)

// CheckEntryName refuses what cannot be one file's name in a folder. It is the
// standalone canonical form of the node workspace name check, preserving the
// same plain error message.
func CheckEntryName(name string) error {
	if strings.TrimSpace(name) == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("%q can't be a file's name", name)
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(name, `\:`) || strings.TrimRight(name, ". ") != name || IsWindowsReservedName(name) {
			return fmt.Errorf("%q can't be a file's name", name)
		}
	}
	return nil
}

// InFolder joins a display path and an entry name the way the app spells paths
// ("~/a/b" + "c" = "~/a/c").
func InFolder(dir, name string) string {
	switch {
	case dir == "":
		return name
	case strings.HasSuffix(dir, "/"):
		return dir + name
	}
	return dir + "/" + name
}

// FolderOf returns the parent directory of shown as the app spells paths.
func FolderOf(shown string) string {
	i := strings.LastIndex(shown, "/")
	switch {
	case i < 0:
		return ""
	case i == 0:
		return "/"
	}
	return shown[:i]
}

// IsSameOrSubdir reports whether dir is parent or a descendant of parent for a
// lexical separator comparison.
func IsSameOrSubdir(dir, parent string, sep byte) bool {
	if parent == "" {
		return false
	}
	if dir == parent {
		return true
	}
	if parent[len(parent)-1] == sep {
		return strings.HasPrefix(dir, parent)
	}
	return strings.HasPrefix(dir, parent+string(sep))
}

// SameRealDir reports whether two existing directory paths refer to the same
// directory (case mismatches, Windows long paths, mount/symlink aliases).
func SameRealDir(a, b string) bool {
	if a == b {
		return true
	}
	ai, err := os.Stat(localpath.LongPath(a))
	if err != nil {
		return false
	}
	bi, err := os.Stat(localpath.LongPath(b))
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

// DirIsSameOrSubdir combines lexical containment with an ancestor walk using
// os.SameFile so case/mount aliases cannot bypass self-move/self-copy guards.
func DirIsSameOrSubdir(dir, parent string, parentInfo os.FileInfo) bool {
	if IsSameOrSubdir(dir, parent, filepath.Separator) {
		return true
	}
	if parentInfo == nil || dir == "" {
		return false
	}
	for cur := filepath.Clean(dir); ; {
		if st, err := os.Stat(localpath.LongPath(cur)); err == nil && os.SameFile(parentInfo, st) {
			return true
		}
		next := filepath.Dir(cur)
		if next == cur {
			return false
		}
		cur = next
	}
}
