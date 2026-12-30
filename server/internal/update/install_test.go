package update

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestReplaceFileIgnoresSymlinkAtPredictableNewPath(t *testing.T) {
	t.Run("replaceFile", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim")
		if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, "target")
		trap := target + ".new"
		if err := os.Symlink(victim, trap); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			t.Fatal(err)
		}

		if err := replaceFile(target, 0o600, func(out *os.File) error {
			_, err := out.Write([]byte("updated"))
			return err
		}); err != nil {
			t.Fatalf("replaceFile: %v", err)
		}

		gotVictim, err := os.ReadFile(victim)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotVictim) != "keep" {
			t.Fatalf("victim overwritten: got %q, want %q", gotVictim, "keep")
		}

		gotTarget, err := os.ReadFile(target)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotTarget) != "updated" {
			t.Fatalf("target content = %q, want %q", gotTarget, "updated")
		}
		if runtime.GOOS != "windows" {
			st, err := os.Stat(target)
			if err != nil {
				t.Fatal(err)
			}
			if perm := st.Mode().Perm(); perm != 0o600 {
				t.Fatalf("target mode = %#o, want 0600", perm)
			}
		}

		if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(target)+".*.new")); err != nil || len(left) != 0 {
			t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
		}
		if err := os.Remove(trap); err != nil {
			t.Fatal(err)
		}
		noTemps(t, dir)
	})

	t.Run("Save", func(t *testing.T) {
		dir := t.TempDir()
		victim := filepath.Join(dir, "victim")
		if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		marker := PendingPath(dir)
		trap := marker + ".new"
		if err := os.Symlink(victim, trap); err != nil {
			if runtime.GOOS == "windows" {
				t.Skipf("symlink creation unavailable: %v", err)
			}
			t.Fatal(err)
		}

		if err := Save(marker, Pending{ToVersion: "v2", ToBuild: 42}); err != nil {
			t.Fatalf("Save: %v", err)
		}

		gotVictim, err := os.ReadFile(victim)
		if err != nil {
			t.Fatal(err)
		}
		if string(gotVictim) != "keep" {
			t.Fatalf("victim overwritten: got %q, want %q", gotVictim, "keep")
		}

		var p Pending
		if ok, err := Load(marker, &p); !ok || err != nil || p.ToVersion != "v2" || p.ToBuild != 42 {
			t.Fatalf("Load = (%v, %v, %+v)", ok, err, p)
		}
		if runtime.GOOS != "windows" {
			st, err := os.Stat(marker)
			if err != nil {
				t.Fatal(err)
			}
			if perm := st.Mode().Perm(); perm != 0o600 {
				t.Fatalf("marker mode = %#o, want 0600", perm)
			}
		}

		if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(marker)+".*.new")); err != nil || len(left) != 0 {
			t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
		}
		if err := os.Remove(trap); err != nil {
			t.Fatal(err)
		}
		noTemps(t, dir)
	})
}

func TestReplaceFileResetsPermissions(t *testing.T) {
	t.Run("binary_0755", func(t *testing.T) {
		dir := t.TempDir()
		bin := filepath.Join(dir, "personad")
		stale := bin + ".new"
		if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stale, 0o644); err != nil {
			t.Fatal(err)
		}

		if err := replaceFile(bin, 0o755, func(out *os.File) error {
			_, err := out.Write([]byte("binary"))
			return err
		}); err != nil {
			t.Fatalf("replaceFile: %v", err)
		}

		if got, err := os.ReadFile(bin); err != nil || string(got) != "binary" {
			t.Fatalf("bin = %q, %v", got, err)
		}
		if runtime.GOOS != "windows" {
			st, err := os.Stat(bin)
			if err != nil {
				t.Fatal(err)
			}
			if perm := st.Mode().Perm(); perm != 0o755 {
				t.Fatalf("bin mode = %#o, want 0755", perm)
			}
		}
		if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(bin)+".*.new")); err != nil || len(left) != 0 {
			t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
		}
	})

	t.Run("save_0600", func(t *testing.T) {
		dir := t.TempDir()
		marker := PendingPath(dir)
		stale := marker + ".new"
		if err := os.WriteFile(stale, []byte("stale"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(stale, 0o644); err != nil {
			t.Fatal(err)
		}

		if err := Save(marker, Pending{ToVersion: "v3"}); err != nil {
			t.Fatalf("Save: %v", err)
		}

		var p Pending
		if ok, err := Load(marker, &p); !ok || err != nil || p.ToVersion != "v3" {
			t.Fatalf("Load = (%v, %v, %+v)", ok, err, p)
		}
		if runtime.GOOS != "windows" {
			st, err := os.Stat(marker)
			if err != nil {
				t.Fatal(err)
			}
			if perm := st.Mode().Perm(); perm != 0o600 {
				t.Fatalf("marker mode = %#o, want 0600", perm)
			}
		}
		if left, err := filepath.Glob(filepath.Join(dir, filepath.Base(marker)+".*.new")); err != nil || len(left) != 0 {
			t.Fatalf("staging temp files left behind: %v (err=%v)", left, err)
		}
	})
}

func TestReplaceFileConcurrentNoCorruptionOrTempLeak(t *testing.T) {
	const workers = 16
	const iters = 4

	t.Run("Save", func(t *testing.T) {
		dir := t.TempDir()
		path := PendingPath(dir)
		pad := strings.Repeat("a", 256)

		start := make(chan struct{})
		errs := make(chan error, workers*iters)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				for j := range iters {
					p := Pending{
						ToVersion: fmt.Sprintf("v-%02d-%02d", id, j),
						ToBuild:   int64(id*100 + j),
						Run:       pad,
					}
					if err := Save(path, p); err != nil {
						errs <- fmt.Errorf("worker %d iter %d Save: %w", id, j, err)
						return
					}
					var got Pending
					ok, err := Load(path, &got)
					if err != nil {
						errs <- fmt.Errorf("worker %d iter %d Load: %w", id, j, err)
						return
					}
					if !ok || got.Run != pad || got.ToVersion != fmt.Sprintf("v-%02d-%02d", got.ToBuild/100, got.ToBuild%100) {
						errs <- fmt.Errorf("worker %d iter %d corrupt payload: ok=%v got=%+v", id, j, ok, got)
						return
					}
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}

		var final Pending
		ok, err := Load(path, &final)
		if !ok || err != nil || final.Run != pad || final.ToVersion != fmt.Sprintf("v-%02d-%02d", final.ToBuild/100, final.ToBuild%100) {
			t.Fatalf("final Load = (%v, %v, %+v)", ok, err, final)
		}
		if runtime.GOOS != "windows" {
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if perm := st.Mode().Perm(); perm != 0o600 {
				t.Fatalf("final mode = %#o, want 0600", perm)
			}
		}
		noTemps(t, dir)
	})

	t.Run("replaceFile", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "personad")

		expected := make([][]byte, workers)
		for i := range workers {
			expected[i] = []byte(fmt.Sprintf("bin-%02d:%s\n", i, strings.Repeat(fmt.Sprintf("%02x", i), 512)))
		}
		isValid := func(b []byte) bool {
			for _, want := range expected {
				if bytes.Equal(b, want) {
					return true
				}
			}
			return false
		}

		start := make(chan struct{})
		errs := make(chan error, workers*iters)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				<-start
				for j := range iters {
					if err := replaceFile(path, 0o755, func(out *os.File) error {
						_, err := out.Write(expected[id])
						return err
					}); err != nil {
						errs <- fmt.Errorf("worker %d iter %d replaceFile: %w", id, j, err)
						return
					}
					got, err := os.ReadFile(path)
					if err != nil {
						errs <- fmt.Errorf("worker %d iter %d ReadFile: %w", id, j, err)
						return
					}
					if !isValid(got) {
						errs <- fmt.Errorf("worker %d iter %d corrupt read (%d bytes)", id, j, len(got))
						return
					}
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}

		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !isValid(got) {
			t.Fatalf("final file corrupt (%d bytes)", len(got))
		}
		if runtime.GOOS != "windows" {
			st, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if perm := st.Mode().Perm(); perm != 0o755 {
				t.Fatalf("final mode = %#o, want 0755", perm)
			}
		}
		noTemps(t, dir)
	})
}
