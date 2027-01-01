//go:build !windows

package devices

import (
	"bytes"
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeSSHWithStdin puts an ssh on PATH that runs the given stdin script (gzip stream on stdin). It returns the stub
// directory and the output path the script should write.
func fakeSSHWithStdin(t *testing.T, script string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	stub := "#!/bin/sh\n" + script + "\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// The paced stream still carries the exact gzipped binary: the remote gunzip yields every source byte.
func TestSSHInstallPacedStreamPreservesBytes(t *testing.T) {
	withPaceTuning(t, 512<<10, 512<<10, 512<<10, 64<<10, 1<<62)
	dir := t.TempDir()
	out := filepath.Join(dir, "received")
	payload := make([]byte, 256<<10)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "personad")
	if err := os.WriteFile(bin, payload, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSSHWithStdin(t, "gzip -dc > "+shellQuote(out))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	beforeSession, err := sshInstallOnce(ctx, "box.example", "/home/box/.persona/bin/personad", bin, false)
	if err != nil {
		t.Fatalf("sshInstallOnce: %v", err)
	}
	if beforeSession {
		t.Fatal("a successful install is not beforeSession")
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("remote bytes differ: got %d want %d", len(got), len(payload))
	}
}

// The ssh stream is actually shaped: a fixed ceiling is a lower bound on the transfer time, while an unpaced stream
// finishes far sooner. The assertion only bounds time from below, so a loaded CI cannot make it flaky.
func TestSSHInstallPacedStreamIsThrottled(t *testing.T) {
	const rate = 2 << 20 // 2 MiB/s: unpaced, the whole file takes a small part of the second this gives it
	const size = 2 << 20 // incompressible, so the wire size tracks the file
	withPaceTuning(t, rate, rate, rate, 32<<10, 1<<62)
	dir := t.TempDir()
	out := filepath.Join(dir, "received")
	payload := make([]byte, size)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "personad")
	if err := os.WriteFile(bin, payload, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSSHWithStdin(t, "gzip -dc > "+shellQuote(out))

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := sshInstallOnce(ctx, "box.example", "/home/box/.persona/bin/personad", bin, false); err != nil {
		t.Fatalf("sshInstallOnce: %v", err)
	}
	elapsed := time.Since(start)
	// The bucket releases at most rate bytes/s after a 32 KiB burst; allow half that as scheduling slack.
	want := time.Duration((float64(size) - 32<<10) / float64(rate) * 0.5 * float64(time.Second))
	if elapsed < want {
		t.Fatalf("paced transfer took %s, want at least %s at %d B/s", elapsed, want, rate)
	}
	got, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("remote bytes mismatch: %v", err)
	}
}

// Cancelling the install while the stream is paced stops ssh and returns instead of leaking the gzip/pipe goroutines.
func TestSSHInstallCancelConvergesUnderPacing(t *testing.T) {
	withPaceTuning(t, 256<<10, 256<<10, 256<<10, 32<<10, 1<<62)
	dir := t.TempDir()
	payload := make([]byte, 16<<20)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "personad")
	if err := os.WriteFile(bin, payload, 0o755); err != nil {
		t.Fatal(err)
	}
	// Drain stdin fast; the pacer keeps the hub side slow, so the transfer is still running when canceled.
	fakeSSHWithStdin(t, "cat > /dev/null")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := sshInstallOnce(ctx, "box.example", "/home/box/.persona/bin/personad", bin, false)
		done <- err
	}()
	timer := time.AfterFunc(300*time.Millisecond, cancel)
	defer timer.Stop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled install returned nil error")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("sshInstallOnce did not converge after cancel")
	}
}

// A real ssh deploy completes through the pacer and installs the build with its version check and atomic replace.
func TestSSHInstallPacedRedeployInstallsBuild(t *testing.T) {
	withPaceTuning(t, 1<<20, 8<<20, 256<<10, 64<<10, 128<<10)
	r := newSSHRig(t, false, false)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	if err := r.d.Redeploy(ctx, "box"); err != nil {
		t.Fatalf("Redeploy under pacing: %v", err)
	}
	if v := r.installed(t); v != "hub-build" {
		t.Fatalf("installed version = %q, want hub-build", v)
	}
}
