package ossandbox

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSeatbeltAppliesToProcessAndChild(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS Seatbelt")
	}
	exerciseWriteSandbox(t, func(roots []string) ([]string, error) { return Prefix("", roots) })
}

// TestSeatbeltAcceptsSpelledRoot exercises Prefix with a root reached through an ancestor symbolic
// link and carrying a name outside plain ASCII (including a variation selector that strconv.Quote
// would rewrite as \uXXXX). The write must land and a write beside it must still be refused.
func TestSeatbeltAcceptsSpelledRoot(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("requires macOS Seatbelt")
	}
	base := t.TempDir()
	realParent, outside := filepath.Join(base, "real"), filepath.Join(base, "outside")
	realAllowed := filepath.Join(realParent, "可写-❤️-root")
	for _, dir := range []string{realAllowed, outside} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "linked")
	if err := os.Symlink(realParent, link); err != nil {
		t.Fatal(err)
	}
	allowed := filepath.Join(link, "可写-❤️-root")
	prefix, err := Prefix("", []string{allowed})
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(prefix[0], append(prefix[1:], "/bin/sh", "-c", `printf 'notes' >"$1/notes.md" && ! printf 'unexpected' >"$2/new.txt"`, "sandbox-test", allowed, outside)...).CombinedOutput()
	if err != nil {
		t.Fatalf("sandbox process: %v\n%s", err, out)
	}
	if got, err := os.ReadFile(filepath.Join(allowed, "notes.md")); err != nil || string(got) != "notes" {
		t.Fatalf("write through the spelled root failed: %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(outside, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("write outside the writable root succeeded: %v", err)
	}
}

func exerciseWriteSandbox(t *testing.T, prefixFor func([]string) ([]string, error)) {
	t.Helper()
	allowed, repo := t.TempDir(), t.TempDir()
	allowed, err := filepath.EvalSymlinks(allowed)
	if err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(repo, "unchanged.txt")
	if err := os.WriteFile(entry, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(repo, filepath.Join(allowed, "linked")); err != nil {
		t.Fatal(err)
	}
	prefix, err := prefixFor([]string{allowed})
	if err != nil {
		t.Fatal(err)
	}
	args := append(prefix[1:], "/bin/sh", "-c", `
		cat "$2" >/dev/null &&
		printf 'notes' >"$1/notes.md" &&
		! /bin/sh -c 'printf "unexpected" >"$1"' child "$2" &&
		! printf 'unexpected' >"$1/linked/new.txt"
	`, "sandbox-test", allowed, entry)
	if out, err := exec.Command(prefix[0], args...).CombinedOutput(); err != nil {
		t.Fatalf("sandbox process: %v\n%s", err, out)
	}
	if got, err := os.ReadFile(entry); err != nil || string(got) != "original" {
		t.Fatalf("repository content changed: %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(allowed, "notes.md")); err != nil || string(got) != "notes" {
		t.Fatalf("allowlisted write: %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(repo, "new.txt")); !os.IsNotExist(err) {
		t.Fatalf("symbolic link redirected a sandbox write: %v", err)
	}
}

func TestSetSupportedForTestIgnoredOutsideTests(t *testing.T) {
	realSupported := supportedOS()

	restoreNoop := setSupportedForTest(false, func() bool { return !realSupported })
	defer restoreNoop()
	if got := Supported(); got != realSupported {
		t.Fatalf("setSupportedForTest(false, ...) mutated Supported() = %v, want %v", got, realSupported)
	}

	restoreTest := SetSupportedForTest(func() bool { return !realSupported })
	defer restoreTest()
	if got := Supported(); got != !realSupported {
		t.Fatalf("Supported() under test override = %v, want %v", got, !realSupported)
	}
	if got := supported(false); got != realSupported {
		t.Fatalf("supported(false) read override = %v, want %v", got, realSupported)
	}
}

func TestSetSupportedForTestNestedRestore(t *testing.T) {
	realSupported := supportedOS()

	restoreOuter := SetSupportedForTest(func() bool { return true })
	if !Supported() {
		t.Fatal("outer override expected Supported() = true")
	}

	restoreInner := SetSupportedForTest(func() bool { return false })
	if Supported() {
		t.Fatal("inner override expected Supported() = false")
	}

	restoreInner()
	if !Supported() {
		t.Fatal("after inner restore expected outer Supported() = true")
	}
	// Repeating inner restore must be idempotent and not disturb outer or later overrides.
	restoreInner()
	if !Supported() {
		t.Fatal("repeated inner restore clobbered outer Supported() = true")
	}

	restoreOuter()
	if got := Supported(); got != realSupported {
		t.Fatalf("after outer restore Supported() = %v, want %v", got, realSupported)
	}
}
