//go:build linux || darwin

package managedworkspace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReclaimGeneratedFilesRequireIgnoredRecords(t *testing.T) {
	wt, common := reclaimRepo(t)
	write := func(name, text string) string {
		t.Helper()
		p := filepath.Join(wt, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	check := func(want string) {
		t.Helper()
		if code, reason := CheckReclaim(t.Context(), wt, common); code != want {
			t.Fatalf("got %q (%s), want %q", code, reason, want)
		}
	}
	commit := func() {
		t.Helper()
		runGitReclaimTest(t, wt, "add", ".")
		runGitReclaimTest(t, wt, "-c", "user.name=Example", "-c", "user.email=me@example.com", "commit", "-m", "Track build inputs")
	}
	write(".gitignore", "/web/dist/\n__pycache__/\n.pytest_cache/\nnode_modules/\n.env\n")
	write("web/package.json", "{}")
	commit()
	for _, file := range []string{"web/dist/assets/app.js", "web/dist/style.css", "pkg/__pycache__/code.cpython-313.pyc",
		".pytest_cache/v/cache/nodeids", ".pytest_cache/.gitignore", ".pytest_cache/CACHEDIR.TAG"} {
		write(file, "")
	}
	check("")
	write("web/node_modules/tool/package.json", "{}")
	write("web/node_modules/tool/index.js", "")
	check("worktree_ignored_files")
	write("web/package-lock.json", "{}")
	commit()
	check("")
	bin := filepath.Join(wt, "web/node_modules/.bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../tool/index.js", filepath.Join(bin, "tool")); err != nil {
		t.Fatal(err)
	}
	check("")
	outside := filepath.Join(bin, "outside")
	if err := os.Symlink("../../package.json", outside); err != nil {
		t.Fatal(err)
	}
	check("worktree_ignored_files")
	if err := os.Remove(outside); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"web/dist/notes.txt", "web/dist/.env", "pkg/__pycache__/source.py", ".pytest_cache/notes",
		"web/dist/.ENV.js", "web/node_modules/tool/.ENV", "web/node_modules/tool/.Env.local",
		"web/node_modules/tool/.NPMRC", "web/node_modules/notes", "web/node_modules/tool/.env", "web/node_modules/unknown/source", ".env"} {
		p := write(name, "keep")
		check("worktree_ignored_files")
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(wt, "web/dist/link.js")
	if err := os.Symlink("../package.json", link); err != nil {
		t.Fatal(err)
	}
	check("worktree_ignored_files")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	p := write("dist/app.js", "untracked")
	check("worktree_dirty")
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	write("web/package.json", "changed")
	check("worktree_dirty")
	runGitReclaimTest(t, wt, "add", "web/package.json")
	check("worktree_dirty")
	runGitReclaimTest(t, wt, "restore", "--staged", "--worktree", "web/package.json")
	runGitReclaimTest(t, wt, "update-index", "--assume-unchanged", "web/package.json")
	write("web/package.json", "hidden")
	check("worktree_index_unverified")
}

func TestGeneratedPathsRefuseAliasesAndNestedStores(t *testing.T) {
	wt, _ := reclaimRepo(t)
	for _, rel := range []string{"../dist/app.js", "/dist/app.js", "dist/", "dist/../app.js", "dist/.git/index.js", "dist//app.js"} {
		if make(dependencyRoots).generated(wt, rel) {
			t.Fatalf("accepted %q", rel)
		}
	}
}

func TestReclaimIgnoredDirectoryBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, dir, want string
	}{
		{"linked output", "web/dist/sub", "worktree_ignored_files"},
		{"linked dependency", "web/node_modules/pkg", "worktree_ignored_files"},
		{"nested output repository", "web/dist/nested", "worktree_ignored_files"},
		{"nested dependency repository", "web/node_modules/nested", "worktree_ignored_files"},
		{"mixed output", "web/dist", "worktree_dirty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wt, common := reclaimRepo(t)
			write := func(name, text string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(filepath.Join(wt, ".gitignore"), "/web/dist/*\n!/web/dist/keep.txt\n/web/node_modules/\n")
			write(filepath.Join(wt, "web", "package.json"), "{}")
			write(filepath.Join(wt, "web", "package-lock.json"), "{}")
			runGitReclaimTest(t, wt, "add", ".")
			runGitReclaimTest(t, wt, "-c", "user.name=Example", "-c", "user.email=me@example.com", "commit", "-m", "Track ignore rules")
			write(filepath.Join(wt, "web", "dist", "app.js"), "bundle")
			if code, reason := CheckReclaim(t.Context(), wt, common); code != "" {
				t.Fatalf("clean control: %s %s", code, reason)
			}
			dir := filepath.Join(wt, tc.dir)
			switch tc.name {
			case "linked output", "linked dependency":
				outside := t.TempDir()
				write(filepath.Join(outside, "package.json"), "{}")
				write(filepath.Join(outside, "app.js"), "keep")
				if err := os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, dir); err != nil {
					t.Fatal(err)
				}
			case "mixed output":
				write(filepath.Join(dir, "keep.txt"), "keep")
			default:
				runGitReclaimTest(t, wt, "init", "-b", "main", dir)
				write(filepath.Join(dir, "app.js"), "keep")
				if tc.dir == "web/node_modules/nested" {
					write(filepath.Join(dir, "package.json"), "{}")
				}
			}
			if code, reason := CheckReclaim(t.Context(), wt, common); code != tc.want {
				t.Fatalf("got %q (%s), want %q", code, reason, tc.want)
			}
		})
	}
}
