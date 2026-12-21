package local

import (
	"fmt"
)

// KeepMoveCandidate returns the "name 2.ext"… candidate the move conflict
// policy uses when a destination name is already taken. The rule is pure: the
// caller supplies the stem/extension split and the 1-based attempt index. The
// node moveOne loop starts at 2 and stops below 1000.
func KeepMoveCandidate(stem, ext string, index int) string {
	return fmt.Sprintf("%s %d%s", stem, index, ext)
}

// KeepNameParts splits a destination name into the stem/extension pair the
// keep policy numbers. Directories keep their whole name as the stem (no
// extension suffix). It is the leaf form of the node splitName rule.
func KeepNameParts(name string, isDir bool) (stem, ext string) {
	if isDir {
		return name, ""
	}
	return copySplitName(name)
}

// NextKeepCandidate walks the candidate sequence for an existing name and
// returns the first candidate the occupied predicate rejects. It encodes the
// node moveOne/toTrash bounded loop (indices 2..999 for moves, 1..999 for
// trash) without touching the filesystem itself.
func NextKeepCandidate(name string, isDir bool, occupied func(string) bool, start, limit int) (string, bool) {
	stem, ext := KeepNameParts(name, isDir)
	for i := start; i < limit; i++ {
		candidate := KeepMoveCandidate(stem, ext, i)
		if !occupied(candidate) {
			return candidate, true
		}
	}
	return "", false
}

// SplitKeepName is the exported split used by node shells that already hold a
// name and need the same compound-extension-aware split.
func SplitKeepName(name string) (stem, ext string) { return copySplitName(name) }
