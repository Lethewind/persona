package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func noPartTemps(t *testing.T, dir string) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(dir, "*.part"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > 0 {
		t.Fatalf("staging .part files left behind: %v", left)
	}
}

func TestFetchFileAndUnpackIgnoreSymlinkAtPredictablePartPath(t *testing.T) {
	payload := bytes.Repeat([]byte("verified binary payload\n"), 64)
	f, gz := fileFor("personad-linux-amd64.gz", payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(gz)
	}))
	defer srv.Close()

	t.Run("fetchFile", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim")
		if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(dir, f.Name)
		trap := dest + ".part"
		if err := os.Symlink(victim, trap); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			t.Fatal(err)
		}

		if err := fetchFile(context.Background(), srv.Client(), srv.URL+"/"+f.Name, dest, f); err != nil {
			t.Fatalf("fetchFile: %v", err)
		}

		gotVictim, err := os.ReadFile(victim)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotVictim) != "keep" {
			t.Fatalf("victim overwritten: got %q, want %q", gotVictim, "keep")
		}

		gotDest, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotDest, gz) {
			t.Fatalf("dest bytes mismatch: got %d bytes, want %d", len(gotDest), len(gz))
		}
		if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(dest)+".*.part")); err != nil || len(left) != 0 {
			t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
		}
		if err := os.Remove(trap); err != nil {
			t.Fatal(err)
		}
		noPartTemps(t, dir)
	})

	t.Run("unpack", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim")
		if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		gzPath := filepath.Join(dir, f.Name)
		if err := os.WriteFile(gzPath, gz, 0o600); err != nil {
			t.Fatal(err)
		}
		dest := filepath.Join(dir, "personad")
		trap := dest + ".part"
		if err := os.Symlink(victim, trap); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			t.Fatal(err)
		}

		if err := unpack(gzPath, dest, f.BinarySHA256); err != nil {
			t.Fatalf("unpack: %v", err)
		}

		gotVictim, err := os.ReadFile(victim)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotVictim) != "keep" {
			t.Fatalf("victim overwritten: got %q, want %q", gotVictim, "keep")
		}

		gotDest, err := os.ReadFile(dest)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(gotDest, payload) {
			t.Fatalf("unpacked bytes mismatch: got %d bytes, want %d", len(gotDest), len(payload))
		}
		if runtime.GOOS != "windows" {
			st, err := os.Stat(dest)
			if err != nil {
				t.Fatal(err)
			}
			if perm := st.Mode().Perm(); perm != 0o755 {
				t.Fatalf("unpacked mode = %#o, want 0755", perm)
			}
		}
		if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(dest)+".*.part")); err != nil || len(left) != 0 {
			t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
		}
		if err := os.Remove(trap); err != nil {
			t.Fatal(err)
		}
		noPartTemps(t, dir)
	})
}

func TestUnpackEnforces0755Permissions(t *testing.T) {
	payload := []byte("executable binary payload")
	f, gz := fileFor("personad-linux-amd64.gz", payload)

	dir := t.TempDir()
	gzPath := filepath.Join(dir, f.Name)
	if err := os.WriteFile(gzPath, gz, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "personad")
	stale := dest + ".part"
	if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stale, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := unpack(gzPath, dest, f.BinarySHA256); err != nil {
		t.Fatalf("unpack: %v", err)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("unpacked content = %q, want %q", got, payload)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(dest)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o755 {
			t.Fatalf("dest mode = %#o, want 0755", perm)
		}
	}
	if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(dest)+".*.part")); err != nil || len(left) != 0 {
		t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
	}
}

func TestFetchFileConcurrentSameTarget(t *testing.T) {
	const workers = 12
	payload := bytes.Repeat([]byte("concurrent-fetch-payload-"), 256)
	f, gz := fileFor("dest.gz", payload)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(gz)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "dest.gz")

	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			if err := fetchFile(context.Background(), srv.Client(), srv.URL+"/dest.gz", dest, f); err != nil {
				errs <- fmt.Errorf("worker %d fetchFile: %w", id, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(got)
	if hex.EncodeToString(sum[:]) != f.SHA256 || !bytes.Equal(got, gz) {
		t.Fatalf("dest.gz SHA-256 = %x, want %s (len %d vs %d)", sum, f.SHA256, len(got), len(gz))
	}
	noPartTemps(t, dir)
}

func TestUnpackConcurrentSameTarget(t *testing.T) {
	const workers = 12
	payload := bytes.Repeat([]byte("concurrent-unpack-binary-"), 256)
	f, gz := fileFor("personad.gz", payload)

	dir := t.TempDir()
	gzPath := filepath.Join(dir, "personad.gz")
	if err := os.WriteFile(gzPath, gz, 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "dest")

	start := make(chan struct{})
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			if err := unpack(gzPath, dest, f.BinarySHA256); err != nil {
				errs <- fmt.Errorf("worker %d unpack: %w", id, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}

	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(got)
	if hex.EncodeToString(sum[:]) != f.BinarySHA256 || !bytes.Equal(got, payload) {
		t.Fatalf("dest SHA-256 = %x, want %s (len %d vs %d)", sum, f.BinarySHA256, len(got), len(payload))
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(dest)
		if err != nil {
			t.Fatal(err)
		}
		if perm := st.Mode().Perm(); perm != 0o755 {
			t.Fatalf("dest mode = %#o, want 0755", perm)
		}
	}
	noPartTemps(t, dir)
}
