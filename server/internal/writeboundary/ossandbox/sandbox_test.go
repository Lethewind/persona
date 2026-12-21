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
