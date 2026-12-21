package codexdiscovery

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// waitSWR polls cond with a ticker until it passes or the deadline elapses. It
// uses no time.Sleep (the sleep ratchet and the low-memory budget).
func waitSWR(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

// fakeCodexScript writes a codex shell script that echoes the given version and
// returns its path. The tests run the real runner against it.
func fakeCodexScript(t *testing.T, version string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell script as codex")
	}
	bin := t.TempDir()
	path := filepath.Join(bin, "codex")
	if version != "" {
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho 'codex-cli "+version+"'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	return path
}

// A codex whose --version fails is not run again on every start, and is again
// once VersionSWRRetry has passed.
func TestCodexVersionFailureKeptBriefly(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	runs := filepath.Join(t.TempDir(), "runs")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho run >> '"+runs+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	probe := NewCodexProbe(func(string) (string, error) { return exe, nil })
	for range 3 {
		if _, v := probe.Lookup(context.Background()); v != "" {
			t.Fatalf("version %q", v)
		}
	}
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "run") != 1 {
		t.Fatalf("ran codex --version %d times", strings.Count(string(b), "run"))
	}
	probe.Versions().SetUntil(time.Now().Add(-time.Second))
	probe.Lookup(context.Background())
	if b, _ := os.ReadFile(runs); strings.Count(string(b), "run") != 2 {
		t.Fatal("not asked again after VersionSWRRetry")
	}
}

// A codex behind a shim is the same file before and after an upgrade: its
// version is read again after VersionSWRTTL, in the background, the version
// read before given meanwhile, so a slow shim holds no start.
func TestCodexVersionReadAgainBehindAShim(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	dir := t.TempDir()
	said, slow := filepath.Join(dir, "version"), filepath.Join(dir, "slow")
	if err := os.WriteFile(said, []byte("codex-cli 0.160.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nif [ -e '"+slow+"' ]; then /bin/sleep 1; fi\n/bin/cat '"+said+"'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	probe := NewCodexProbe(func(string) (string, error) { return exe, nil })
	if _, v := probe.Lookup(context.Background()); v != "0.160.0" {
		t.Fatalf("version %q", v)
	}
	if err := os.WriteFile(said, []byte("codex-cli 0.167.0\n"), 0o644); err != nil { // upgraded behind the shim; the shim is unchanged
		t.Fatal(err)
	}
	if err := os.WriteFile(slow, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, v := probe.Lookup(context.Background()); v != "0.160.0" {
		t.Fatalf("read again at once: %q", v)
	}
	kept := time.Until(probe.Versions().Until())
	probe.Versions().SetUntil(time.Now().Add(-time.Second)) // as if VersionSWRTTL had passed
	if kept <= 0 || kept > VersionSWRTTL {
		t.Fatalf("the version is kept %s, want at most %s", kept, VersionSWRTTL)
	}
	start := time.Now()
	if _, v := probe.Lookup(context.Background()); v != "0.160.0" || time.Since(start) > 500*time.Millisecond {
		t.Fatalf("past VersionSWRTTL: %q after %s, want the one read before at once", v, time.Since(start))
	}
	waitSWR(t, 10*time.Second, "the version read again", func() bool {
		_, v := probe.Lookup(context.Background())
		return v == "0.167.0"
	})
}

// A run its caller gave up on says nothing of codex: it is not kept as a failure.
func TestCodexVersionCallerGivingUpKeepsNothing(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	probe := NewCodexProbe(func(string) (string, error) { return exe, nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if v := probe.VersionAt(ctx, exe); v != "" {
		t.Fatalf("version %q", v)
	}
	if v := probe.VersionAt(context.Background(), exe); v != "0.167.0" {
		t.Fatalf("after a caller gave up: %q", v)
	}
}

// A codex --version whose child keeps stdout open does not hold the answer past
// the timeout.
func TestCodexVersionDoesNotWaitOnAChildsOutput(t *testing.T) {
	exe := fakeCodexScript(t, "0.167.0")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n/bin/sleep 8 &\n/bin/sleep 8\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	swr := NewVersionSWR(WithSWRWindows(VersionSWRTTL, VersionSWRRetry, 200*time.Millisecond))
	start := time.Now()
	if v := swr.Version(context.Background(), exe); v != "" {
		t.Fatalf("version %q", v)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("waited %s", took)
	}
}

// No codex found is kept for VersionSWRRetry: agentExecutable may run a login
// shell for it.
func TestCodexMissingKeptBriefly(t *testing.T) {
	bin := t.TempDir() // an empty PATH dir: no codex
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	var mu sync.Mutex
	path := ""
	probe := NewCodexProbe(func(string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if path == "" {
			return "", os.ErrNotExist
		}
		return path, nil
	})
	if exe, v := probe.Lookup(context.Background()); exe != "" || v != "" {
		t.Fatalf("no codex: %q %q", exe, v)
	}
	dir := t.TempDir()
	newExe := filepath.Join(dir, "codex")
	if err := os.WriteFile(newExe, []byte("#!/bin/sh\necho 'codex-cli 0.167.0'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(newExe, 0o755); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	path = newExe
	mu.Unlock()
	if _, v := probe.Lookup(context.Background()); v != "" {
		t.Fatalf("looked again at once: %q", v)
	}
	probe.Missing().Expire()
	if _, v := probe.Lookup(context.Background()); v != "0.167.0" {
		t.Fatalf("after VersionSWRRetry: %q", v)
	}
}
