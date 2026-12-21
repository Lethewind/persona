//go:build !node_shard || node_extgate

package node

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	localws "github.com/nwverse/persona/server/internal/taskworkspace/local"
)

func TestWorktreeReadTrackedSecurityAndBounds(t *testing.T) {
	f := newPullFixture(t)
	ctx := t.Context()

	// Create tracked text files, a nested tracked file, a large file, a binary file, and secret/untracked/symlink traps.
	writeFile := func(rel string, data []byte) {
		t.Helper()
		full := filepath.Join(f.local, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("docs/plan.md", []byte("# Plan\nStep 1\n"))
	writeFile("src/main.go", []byte("package main\nfunc main() {}\n"))
	writeFile("big1.txt", []byte(strings.Repeat("a", 70<<10)))
	writeFile("big2.txt", []byte(strings.Repeat("b", 70<<10)))
	writeFile("big3.txt", []byte(strings.Repeat("c", 70<<10)))
	writeFile("big4.txt", []byte(strings.Repeat("d", 70<<10)))
	writeFile("bin.dat", []byte{'A', 'B', 0x00, 'C'})
	writeFile("id_rsa", []byte("PRIVATE KEY"))
	writeFile("untracked.txt", []byte("not tracked"))
	writeFile(".gitignore", []byte("ignored.txt\n"))
	writeFile("ignored.txt", []byte("secret ignored"))

	runPullGit(t, f.local, "add", "docs/plan.md", "src/main.go", "big1.txt", "big2.txt", "big3.txt", "big4.txt", "bin.dat", "id_rsa", ".gitignore")
	runPullGit(t, f.local, "commit", "-m", "fixture files")

	// Intra-repo symlink (tracked!) and external symlink.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("src/main.go", filepath.Join(f.local, "intra-link.go")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(f.local, "ext-link.txt")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("src", filepath.Join(f.local, "dir-link")); err != nil {
			t.Fatal(err)
		}
		runPullGit(t, f.local, "add", "intra-link.go", "ext-link.txt", "dir-link")
		runPullGit(t, f.local, "commit", "-m", "symlinks")
	}

	call := func(params proto.WorktreeReadTrackedParams) (proto.WorktreeReadTrackedResult, error) {
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		out, err := f.node.handle(ctx, proto.MethodWorktreeReadTracked, raw)
		if err != nil {
			return proto.WorktreeReadTrackedResult{}, err
		}
		res, ok := out.(proto.WorktreeReadTrackedResult)
		if !ok {
			t.Fatalf("unexpected response type %T", out)
		}
		return res, nil
	}

	t.Run("reads tracked files with exact sha256 and identity", func(t *testing.T) {
		res, err := call(proto.WorktreeReadTrackedParams{
			Cwd:   f.local,
			Paths: []string{"docs/plan.md", "src/main.go"},
		})
		if err != nil {
			t.Fatalf("read tracked failed: %v", err)
		}
		if res.Root != realPath(f.local) || res.Origin == "" || len(res.Files) != 2 {
			t.Fatalf("unexpected result: %+v", res)
		}
		wantSum := sha256.Sum256([]byte("# Plan\nStep 1\n"))
		if res.Files[0].Path != "docs/plan.md" ||
			res.Files[0].Content != "# Plan\nStep 1\n" ||
			res.Files[0].SHA256 != hex.EncodeToString(wantSum[:]) ||
			res.Files[0].BytesRead != len("# Plan\nStep 1\n") ||
			res.Files[0].Truncated {
			t.Fatalf("unexpected file[0]: %+v", res.Files[0])
		}
	})

	t.Run("refuses non-worktree directory", func(t *testing.T) {
		if _, err := call(proto.WorktreeReadTrackedParams{Cwd: t.TempDir(), Paths: []string{"a.txt"}}); err == nil {
			t.Fatal("expected error for non-git directory")
		}
	})

	t.Run("refuses untracked ignored dotgit traversal option injection and secret files", func(t *testing.T) {
		for _, bad := range []string{
			"untracked.txt",
			"ignored.txt",
			"missing.txt",
			".git/config",
			"../outside.txt",
			"docs/../src/main.go",
			"/etc/passwd",
			":(glob)*",
			"--all",
			"-n",
			"src",
			"id_rsa",
		} {
			if _, err := call(proto.WorktreeReadTrackedParams{Cwd: f.local, Paths: []string{bad}}); err == nil {
				t.Errorf("expected refusal for path %q", bad)
			}
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("refuses intra-repo external and parent-directory symlinks", func(t *testing.T) {
			for _, sym := range []string{"intra-link.go", "ext-link.txt", "dir-link/main.go"} {
				if _, err := call(proto.WorktreeReadTrackedParams{Cwd: f.local, Paths: []string{sym}}); err == nil {
					t.Errorf("expected symlink refusal for %q", sym)
				}
			}
		})
	}

	t.Run("refuses binary files containing NUL bytes", func(t *testing.T) {
		if _, err := call(proto.WorktreeReadTrackedParams{Cwd: f.local, Paths: []string{"bin.dat"}}); err == nil {
			t.Fatal("expected binary file refusal")
		}
	})

	t.Run("refuses more than 8 files", func(t *testing.T) {
		paths := make([]string, 9)
		for i := range paths {
			paths[i] = fmt.Sprintf("f%d.txt", i)
		}
		if _, err := call(proto.WorktreeReadTrackedParams{Cwd: f.local, Paths: paths}); err == nil {
			t.Fatal("expected >8 files refusal")
		}
	})

	t.Run("enforces 64 KiB single file and 192 KiB total caps", func(t *testing.T) {
		res, err := call(proto.WorktreeReadTrackedParams{
			Cwd:   f.local,
			Paths: []string{"big1.txt", "big2.txt", "big3.txt", "big4.txt"},
		})
		if err != nil {
			t.Fatalf("bounded read failed: %v", err)
		}
		if len(res.Files) != 4 {
			t.Fatalf("files = %d, want 4", len(res.Files))
		}
		total := 0
		for i, file := range res.Files {
			if file.BytesRead > 64<<10 {
				t.Errorf("file[%d] BytesRead = %d > 64KiB", i, file.BytesRead)
			}
			if !file.Truncated {
				t.Errorf("file[%d] expected Truncated=true", i)
			}
			total += file.BytesRead
		}
		if total != 192<<10 {
			t.Fatalf("total BytesRead = %d, want 192KiB", total)
		}
		if res.Files[3].BytesRead != 0 || !res.Files[3].Truncated {
			t.Fatalf("4th file after 192KiB cap = %+v, want 0 bytes truncated", res.Files[3])
		}
	})

	t.Run("rejects file identity swap between Lstat and Open via os.SameFile", func(t *testing.T) {
		root, err := os.OpenRoot(f.local)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		leafA, err := localws.VerifyNoSymlinkSegments(root, "docs/plan.md")
		if err != nil {
			t.Fatalf("verifyNoSymlinkSegments: %v", err)
		}
		if _, err := localws.ReadBoundedTrackedFile(root, "big1.txt", "big1.txt", 1024, leafA); err == nil || !strings.Contains(err.Error(), "file identity changed") {
			t.Fatalf("expected os.SameFile identity mismatch error, got %v", err)
		}
	})

	_ = context.Background()
}
