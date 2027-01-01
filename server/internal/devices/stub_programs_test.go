package devices

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/update/updatetest"
)

// Each updatetest build starts the go tool, and nearly every deploy or package test needs one, often per case. The
// same program for the same platform is the same bytes, so a test binary builds each once and hands every caller a
// copy of its own, which it may change or move as before.
var stubPrograms = struct {
	sync.Mutex
	base  string // where the builds are kept, chosen before a test can move TMPDIR into its own directory
	dir   string
	built map[stubKey]*stubBuild
}{base: os.TempDir(), built: map[stubKey]*stubBuild{}}

type stubKey struct{ kind, name, goos, goarch, text string }

type stubBuild struct {
	once sync.Once
	path string
}

func stubProgram(t *testing.T, key stubKey, build func() string) string {
	t.Helper()
	stubPrograms.Lock()
	if stubPrograms.dir == "" {
		dir, err := os.MkdirTemp(stubPrograms.base, "persona-stubs-")
		if err != nil {
			stubPrograms.Unlock()
			t.Fatal(err)
		}
		stubPrograms.dir = dir
	}
	dir := stubPrograms.dir
	b := stubPrograms.built[key]
	if b == nil {
		b = &stubBuild{}
		stubPrograms.built[key] = b
	}
	stubPrograms.Unlock()
	b.once.Do(func() {
		out := build()
		kept, err := os.MkdirTemp(dir, "")
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(kept, key.name)
		copyFile(t, out, path)
		b.path = path
	})
	if b.path == "" { // the build ended the test that asked first: this one says why itself
		return build()
	}
	own := filepath.Join(t.TempDir(), key.name)
	copyFile(t, b.path, own)
	return own
}

func removeStubPrograms() {
	stubPrograms.Lock()
	defer stubPrograms.Unlock()
	if stubPrograms.dir != "" {
		_ = os.RemoveAll(stubPrograms.dir)
	}
}

// The updatetest builders of the same names, each program built once per test binary.

func builtProgram(t *testing.T, name, goos, goarch string) string {
	t.Helper()
	return stubProgram(t, stubKey{"plain", name, goos, goarch, ""}, func() string { return updatetest.Program(t, name, goos, goarch) })
}

func builtVersionedProgram(t *testing.T, name, goos, goarch, version string) string {
	t.Helper()
	return stubProgram(t, stubKey{"versioned", name, goos, goarch, version}, func() string {
		return updatetest.VersionedProgram(t, name, goos, goarch, version)
	})
}

func builtCoreProgram(t *testing.T, name, goos, goarch, version string) string {
	t.Helper()
	return stubProgram(t, stubKey{"core", name, goos, goarch, version}, func() string {
		return updatetest.CoreProgram(t, name, goos, goarch, version)
	})
}
