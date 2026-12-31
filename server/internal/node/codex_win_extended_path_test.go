//go:build !node_shard || node_codex

package node

import (
	"context"
	"fmt"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

func TestCodexResolveRolloutPathStripsWinExtended(t *testing.T) {
	const plain = `C:\Users\dev\.codex\sessions\rollout-01961234-5678-7000-8000-000000000002.jsonl`
	for _, want := range []string{plain, plain + ".zst"} {
		pass := newListRound()
		pass.fs.statPath = func(p string) (os.FileInfo, error) {
			if p == want {
				return os.Stat(".")
			}
			return nil, os.ErrNotExist
		}
		if got, err := resolveCodexRolloutPath(`\\?\`+plain, pass.files()); err != nil || got != want {
			t.Fatalf("got %q, %v, want %q", got, err, want)
		}
	}
}

func TestCodexRegisterCanonicalHealsWinExtendedPath(t *testing.T) {
	const (
		thread   = "01961234-5678-7000-8000-000000000003"
		plain    = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-` + thread + `.jsonl`
		verbatim = `\\?\` + plain
	)

	n := remoteTestNode(t)
	home := n.codexHome()
	id := codexSourceID(home, thread, n.codexInventory().LegacyHome)
	// Check direct registration and healing a stale registry entry with or without a new path.
	for _, candidate := range []string{verbatim, plain, ""} {
		if candidate != verbatim {
			n.codices.mu.Lock()
			n.codices.threads[id] = codexSource{home: home, thread: thread, path: verbatim}
			n.codices.mu.Unlock()
		}
		if got := n.registerCanonicalCodex(home, thread, candidate); got == "" || got != id {
			t.Fatalf("register %q = %q, want %q", candidate, got, id)
		}
		if src, ok := n.codexSource(id); !ok || src.path != plain {
			t.Fatalf("register %q stored %q (ok=%v), want %q", candidate, src.path, ok, plain)
		}
	}
}

func TestCodexSessionScopeAndRealPathStripWinExtended(t *testing.T) {
	const (
		plain    = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-01961234-5678-7000-8000-000000000004.jsonl`
		verbatim = `\\?\` + plain
	)

	pass := newListRound()
	pass.fs.evalPath = func(p string) (string, error) {
		if p == plain || p == verbatim {
			// Simulate Windows EvalSymlinks preserving or returning a \\?\ prefix.
			return verbatim, nil
		}
		return "", os.ErrNotExist
	}

	if got := nodeassistant.ScopePathIn(verbatim, pass.files().evalSymlinks); got != plain {
		t.Fatalf("ScopePathIn(%q) = %q, want %q", verbatim, got, plain)
	}
	if got := realPathIn(verbatim, pass.files()); got != plain {
		t.Fatalf("realPathIn(%q) = %q, want %q", verbatim, got, plain)
	}
}

func TestCodexReadThreadsStripsWinExtendedPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix shell shim test; Windows covered by real sqlite/filesystem tests")
	}
	const (
		thread      = "01961234-5678-7000-8000-000000000006"
		plainPath   = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-` + thread + `.jsonl`
		verbPath    = `\\?\` + plainPath
		plainCwd    = `C:\Users\dev\.persona\assistant`
		verbCwd     = `\\?\` + plainCwd
		updatedAtMs = 1797271200000
	)

	binDir := t.TempDir()
	fakeSQLite := filepath.Join(binDir, "sqlite3")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '[{\"id\":%q,\"rolloutPath\":%q,\"title\":\"Assistant\",\"cwd\":%q,\"source\":\"vscode\",\"originator\":\"persona\",\"updatedAtMs\":%d}]'\n",
		thread, verbPath, verbCwd, updatedAtMs)
	if err := os.WriteFile(fakeSQLite, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir)

	dbPath := filepath.Join(t.TempDir(), "state_5.sqlite")
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	rows, err := readCodexThreads(context.Background(), dbPath, "1=1")
	if err != nil {
		t.Fatalf("readCodexThreads: %v", err)
	}
	row, ok := rows[thread]
	if !ok {
		t.Fatalf("thread %s missing from rows: %+v", thread, rows)
	}
	if row.RolloutPath != plainPath {
		t.Fatalf("RolloutPath = %q, want %q", row.RolloutPath, plainPath)
	}
	if row.Cwd != plainCwd {
		t.Fatalf("Cwd = %q, want %q", row.Cwd, plainCwd)
	}
}

func TestCodexRegisterAppThreadsHealsWinExtendedRegistryEntry(t *testing.T) {
	const (
		thread   = "01961234-5678-7000-8000-000000000007"
		plain    = `C:\Users\dev\.codex\sessions\2026\12\14\rollout-2026-12-14T10-00-00-` + thread + `.jsonl`
		verbatim = `\\?\` + plain
	)

	n := remoteTestNode(t)
	// Match the registry's home key on machines where /tmp is a symlink.
	home := canonicalCodexHome(n.codexHome(), n.home)
	id := codexSourceID(home, thread, n.codexInventory().LegacyHome)

	// Seed an un-normalized registry entry and a cached SQLite row still holding \\?\...
	n.codices.mu.Lock()
	n.codices.threads[id] = codexSource{home: home, thread: thread, path: verbatim}
	n.codices.mu.Unlock()

	seedCodexAppRows(home, map[string]appdb.Thread{thread: {ID: thread, RolloutPath: verbatim, Originator: "persona", Source: "vscode"}}, nil, nil)
	t.Cleanup(func() { appdb.StateRows.Invalidate(home) })

	tmp := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(tmp, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(tmp)
	if err != nil {
		t.Fatal(err)
	}
	pass := newListRound()
	pass.fs.statPath = func(p string) (os.FileInfo, error) {
		if p == plain {
			return info, nil
		}
		return nil, os.ErrNotExist
	}

	n.registerCodexAppThreads(home, pass.files())

	if src, ok := n.codexSource(id); !ok || src.path != plain {
		t.Fatalf("after registerCodexAppThreads, path = %q (ok=%v), want %q", src.path, ok, plain)
	}
}
