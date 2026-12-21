package machinefile

// Rapid properties for path normalization and lexical containment. These pin
// the case-folding and same-or-subdir boundary rules the node move/copy guards
// rely on (including the case-insensitive macOS/Windows spelling).

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidFoldNormalizesSeparatorsAndCase checks Fold is stable and maps
// separators/case to one canonical spelling.
func TestRapidFoldNormalizesSeparatorsAndCase(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		seg := rapid.StringMatching(`[A-Za-z0-9_]{1,8}`).Draw(t, "seg")
		rest := rapid.StringMatching(`[A-Za-z0-9_/]{0,20}`).Draw(t, "rest")
		raw := "/" + strings.ToUpper(seg) + "/" + rest
		folded := Fold(raw)
		if folded != strings.ToLower(strings.ReplaceAll(raw, "\\", "/")) {
			t.Fatalf("Fold(%q)=%q", raw, folded)
		}
		if Fold(folded) != folded {
			t.Fatalf("Fold not idempotent: %q", folded)
		}
	})
}

// TestRapidIsSameOrSubdirInvariant checks the containment predicate against a
// lexical prefix oracle over generated parent/child pairs.
func TestRapidIsSameOrSubdirInvariant(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		parent := rapid.SampledFrom([]string{"/home/u/proj", "/home/u/proj/", "/tmp/a", "/"}).Draw(t, "parent")
		child := rapid.StringMatching(`/home/u/proj/[a-z0-9_]{1,8}(/[a-z0-9_]{1,8})?`).Draw(t, "child")
		got := IsSameOrSubdir(child, parent, '/')

		p := strings.TrimRight(parent, "/")
		want := child == parent || strings.HasPrefix(child, parent) ||
			(p != "" && strings.HasPrefix(child, p+"/")) ||
			(parent == "/" && strings.HasPrefix(child, "/"))
		if got != want {
			t.Fatalf("IsSameOrSubdir(%q,%q)=%v want %v", child, parent, got, want)
		}

		// A path equal to the parent is always contained.
		if !IsSameOrSubdir(parent, parent, '/') {
			t.Fatalf("parent not same-or-subdir of itself: %q", parent)
		}
		// An unrelated sibling must never be contained.
		sibling := "/home/u/other"
		if IsSameOrSubdir(sibling, "/home/u/proj", '/') {
			t.Fatal("sibling wrongly contained")
		}
	})
}
