package ossandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSeatbeltProfileKeepsOrdinaryRunes checks that roots which are not plain ASCII still reach the
// profile as the bytes that name them. strconv.Quote rewrote control and other non-printable runes
// into \x or \u escapes.
func TestSeatbeltProfileKeepsOrdinaryRunes(t *testing.T) {
	roots := []string{"/Users/u/中文目录", "/tmp/emoji-😀-❤️-👨‍💻", `/tmp/a"b`, `/tmp/a\b`}
	profile := seatbeltProfile(roots)
	for _, root := range roots {
		want := "(allow file-write* (subpath " + seatbeltString(root) + "))"
		if !strings.Contains(profile, want) {
			t.Errorf("profile does not carry %q as is: want %q\n%s", root, want, profile)
		}
	}
	if strings.ContainsAny(profile, "\x1b") || strings.Contains(profile, `\u`) || strings.Contains(profile, `\x`) {
		t.Errorf("profile contains an escape or control byte the profile reader may not accept:\n%s", profile)
	}
	if got, want := strings.Count(profile, "(allow file-write*"), len(roots); got != want {
		t.Errorf("profile has %d writable root rules, want %d", got, want)
	}
	if got, want := balancedParens(profile), 0; got != want {
		t.Errorf("profile parentheses are unbalanced: %d", got)
	}
}

func TestSeatbeltProfileEscapesOnlyQuoteAndBackslash(t *testing.T) {
	for in, want := range map[string]string{
		`/a`:              `"/a"`,
		`/a"b`:            `"/a\"b"`,
		`/a\b`:            `"/a\\b"`,
		`/a\"b`:           `"/a\\\"b"`,
		`/a)b`:            `"/a)b"`,
		`/a b`:            `"/a b"`,
		`/a;b;c`:          `"/a;b;c"`,
		"/a\nb":           `"/a` + "\n" + `b"`,
		"/中文":             `"/中文"`,
		"/a\uFE0F\u200Db": `"/a` + "\uFE0F\u200D" + `b"`,
		"/tmp\xff":        `"/tmp` + "\uFFFD" + `"`,
	} {
		if got := seatbeltString(in); got != want {
			t.Errorf("seatbeltString(%q) = %q, want %q", in, got, want)
		}
	}
}

// balancedParens returns the depth left over after walking the quoted strings of profile.
func balancedParens(profile string) int {
	depth, inString := 0, false
	for i := 0; i < len(profile); i++ {
		switch c := profile[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '(':
			depth++
		case c == ')':
			depth--
		}
	}
	if inString {
		return -1
	}
	return depth
}

// TestSeatbeltProfileSpellsRootThroughAncestorLink checks that a root reached through a symbolic
// link in an ancestor is allowed under both its given and its resolved name.
func TestSeatbeltProfileSpellsRootThroughAncestorLink(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "root")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(parent, link); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	given := filepath.Join(link, "root")
	profile := seatbeltProfile([]string{given})
	for _, spelling := range []string{given, root} {
		if want := "(allow file-write* (subpath " + seatbeltString(spelling) + "))"; !strings.Contains(profile, want) {
			t.Errorf("profile does not allow %q: want %q\n%s", spelling, want, profile)
		}
	}
	if got := strings.Count(profile, "(allow file-write*"); got != 2 {
		t.Errorf("profile has %d writable root rules, want 2\n%s", got, profile)
	}
	// Passing both the linked and resolved spellings must not emit duplicate rules.
	if dedup := seatbeltProfile([]string{given, root}); strings.Count(dedup, "(allow file-write*") != 2 {
		t.Errorf("profile with duplicate spellings has %d rules, want 2\n%s", strings.Count(dedup, "(allow file-write*"), dedup)
	}
}

// TestSeatbeltProfileDoesNotWidenLinkOrMissingRoot checks that a root which is itself a link
// (with or without a trailing separator or dot segment), which ends in "..", or which does not
// exist, is spelled only as given. A link in the last component must not turn into permission
// for its target, and a parent climb must never emit the volume root.
func TestSeatbeltProfileDoesNotWidenLinkOrMissingRoot(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create a symbolic link: %v", err)
	}
	for _, root := range []string{
		link,
		link + string(filepath.Separator),
		link + string(filepath.Separator) + ".",
		target + string(filepath.Separator) + "..",
		"/tmp/..",
		filepath.Join(base, "missing", "root"),
	} {
		profile := seatbeltProfile([]string{root})
		if got := strings.Count(profile, "(allow file-write*"); got != 1 {
			t.Errorf("root %q produced %d writable root rules, want 1\n%s", root, got, profile)
		}
		if strings.HasPrefix(root, link) && strings.Contains(profile, seatbeltString(target)) {
			t.Errorf("a link root %q allowed its target %q:\n%s", root, target, profile)
		}
		if strings.Contains(profile, `(subpath "/")`) {
			t.Errorf("root %q allowed volume root:\n%s", root, profile)
		}
	}
}
