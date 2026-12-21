package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func workspaceInput(line string) json.RawMessage {
	raw, _ := json.Marshal(map[string]string{"command": line})
	return raw
}
func TestWorkspaceOutput(t *testing.T) {
	cwd := t.TempDir()
	if err := os.WriteFile(filepath.Join(cwd, "report"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(cwd, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(cwd, "dangling")); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"cat a > out.json", "jq '.name' data.json > report", "wc -l a 2> errors"} {
		raw := workspaceInput(line)
		if !SafeWorkspaceWrite(raw, cwd) || Safe(raw, cwd) {
			t.Errorf("incorrect write classification for %s", line)
		}
	}
	for _, line := range []string{"cat a", "cat a >> out", "cat a > ../out", "cat a > .env", "cat a > .git/config", "cat a > .claude/settings", "cat a > auth.json", "cat alias/file > out", "cat a > alias/file", "cat a > dangling", "cat a > /etc/config", "cat a > $(pwd)", "cat $(id) > out", "cat a > x 2> y", "cat a > out; rm a", "rm a > out", "git push > out", "cat a > $out", "cat a &> out", "cat a 3> out", "cat .env > out", "cat a > out &", "(cat a) > out"} {
		if SafeWorkspaceWrite(workspaceInput(line), cwd) {
			t.Errorf("accepted %s", line)
		}
	}
}
func TestWorkspaceNativePaths(t *testing.T) {
	cwd := t.TempDir()
	for _, tool := range []string{"Edit", "Write", "MultiEdit", "NotebookEdit"} {
		key := "file_path"
		if tool == "NotebookEdit" {
			key = "notebook_path"
		}
		for _, path := range []string{"draft", filepath.Join(cwd, "notes")} {
			raw, _ := json.Marshal(map[string]string{key: path})
			if !WorkspaceTool(tool, raw, cwd) {
				t.Errorf("rejected %s %s", tool, path)
			}
		}
		for _, path := range []string{"", cwd, "../escape", "a/../out", ".git/config", ".env.local", ".claude/settings", "credentials.json", filepath.Join(t.TempDir(), "file")} {
			raw, _ := json.Marshal(map[string]string{key: path})
			if WorkspaceTool(tool, raw, cwd) {
				t.Errorf("accepted %s %s", tool, path)
			}
		}
	}
	if WorkspaceTool("Write", json.RawMessage(`{"file_path":"../bad","file_path":"a"}`), cwd) {
		t.Fatal("duplicate path")
	}
}
func TestWorkspaceReadResolvesLinks(t *testing.T) {
	cwd, outside := t.TempDir(), t.TempDir()
	for _, name := range []string{filepath.Join(cwd, "notes.txt"), filepath.Join(outside, "notes.txt")} {
		if err := os.WriteFile(name, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(cwd, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"inner": filepath.Join(cwd, "notes.txt"), "inner-dir": filepath.Join(cwd, "sub"), "outer": filepath.Join(outside, "notes.txt"), "outer-dir": outside, "system": "/etc/hosts"} {
		if err := os.Symlink(target, filepath.Join(cwd, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, line := range []string{"cat notes.txt", "cat inner", "ls inner-dir", "ls", "git status", "rg foo", "head -n 2 sub/missing", "for f in notes.txt; do cat $f; done"} {
		if raw := workspaceInput(line); !SafeCard(raw, cwd, true) || !WorkspaceRead(raw, cwd) {
			t.Errorf("rejected %s", line)
		}
	}
	// The card policy sees only names; these pass it and must fail where the links resolve.
	for _, line := range []string{"cat outer", "cat outer-dir/notes.txt", "ls outer-dir", "cat system", "wc -l notes.txt outer", "rg foo outer-dir", "for f in outer; do cat $f; done"} {
		raw := workspaceInput(line)
		if !SafeCard(raw, cwd, true) {
			t.Fatalf("%s is no card inspection", line)
		}
		if WorkspaceRead(raw, cwd) {
			t.Errorf("accepted %s", line)
		}
	}
}
func TestFixedReadLoop(t *testing.T) {
	cwd := t.TempDir()
	for _, line := range []string{`for f in a b; do cat "$f"; wc -l $f; done`, `for file in a.json b.json; do jq '.name' "${file}"; done`} {
		if !Safe(workspaceInput(line), cwd) || SafeCard(workspaceInput(line), cwd, false) || !SafeCard(workspaceInput(line), cwd, true) {
			t.Errorf("rejected %s", line)
		}
	}
	for _, line := range []string{`for f in a ../b; do cat $f; done`, `for f in --flag; do cat "$f"; done`, `for f in a; do cat $other; done`, `for f in a; do cat $f > out; done`, `for f in a; do (cat $f); done`, `for f in $(ls); do cat $f; done`, `for f in a; do $f; done`, `for f in a; do rm $f; done`, `for f in a; do jq "$f" data; done`, `for PATH in a; do cat "$PATH"; done`, `for f in .env .git/a .claude/b; do cat $f; done`} {
		if Safe(workspaceInput(line), cwd) {
			t.Errorf("accepted %s", line)
		}
	}
}

func TestManagedWorkspaceProofs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	state := filepath.Join(home, ".persona")
	for _, dir := range []string{".persona/tracks/alpha/work", ".persona/health/work/reports", "repo/.claude/worktrees/feature", ".persona/tracks/alpha/work/repo/.claude/worktrees/feature"} {
		t.Run(dir, func(t *testing.T) {
			cwd := filepath.Join(home, dir)
			if err := os.MkdirAll(cwd, 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a", "b"} {
				if err := os.WriteFile(filepath.Join(cwd, name), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			for _, name := range []string{"a", filepath.Join(cwd, "b")} {
				raw, _ := json.Marshal(map[string]string{"file_path": name})
				if !WorkspaceTool("Edit", raw, cwd) || !WorkspaceShape("Edit", raw, cwd) {
					t.Errorf("edit refused for %s", name)
				}
			}
			for _, line := range []string{"cat a > b", "jq -r '.name' a 1> result"} {
				raw := workspaceInput(line)
				if !SafeWorkspaceWrite(raw, cwd) || !WorkspaceShape("Bash", raw, cwd) || Safe(raw, cwd) {
					t.Errorf("invalid output decision for %s", line)
				}
			}
			for _, line := range []string{`for f in a b; do cat "$f"; done`, `for f in a b; do head -c 400 "$f"; jq -r '.name' "$f"; done`, `for f in a b; do grep -n name "$f"; rg -i name "$f"; done`} {
				raw := workspaceInput(line)
				if !Safe(raw, cwd) || !SafeForDispatch(raw, cwd, state) || !SafeCard(raw, cwd, true) {
					t.Errorf("loop refused for %s: %+v / %+v", line, Evaluate(raw, cwd, nil), EvaluateForDispatch(raw, cwd, nil, state))
				}
			}
			for _, name := range []string{"../SPACE.md", "SPACE.md", ".agents/rules", ".claude/settings.json", ".persona/data", ".codex/auth.json", "../../.claude/settings.json", ".git/config", "out:stream"} {
				if workspaceFile(name, cwd) {
					t.Errorf("protected path accepted: %s", name)
				}
			}
		})
	}
	for _, dir := range []string{".persona/assistant/tmp", ".persona/tracks/alpha", ".persona/health", ".persona/tracks/alpha/work/.claude", "repo/.claude/worktrees/feature/.codex", "repo/.claude/settings"} {
		cwd := filepath.Join(home, dir)
		if err := os.MkdirAll(cwd, 0700); err != nil {
			t.Fatal(err)
		}
		if workspaceFile("draft", cwd) {
			t.Errorf("accepted protected directory %s", dir)
		}
	}
}

func TestWorkspaceProofShape(t *testing.T) {
	for _, line := range []string{"rm file", "rm file > report", "cat a > ../out", "cat a > .env", "cat a > b; pwd", "cat a > b 2> c", "cat a > $(pwd)"} {
		if WorkspaceShape("Bash", workspaceInput(line), "project") {
			t.Errorf("accepted %s", line)
		}
	}
	for path, want := range map[string]bool{`C:\project\file.txt`: true, `C:\other\file.txt`: false, `C:\project\file.txt:secret`: false, `\\server\share\file`: false, `C:\project\..\file`: false} {
		raw, _ := json.Marshal(map[string]string{"file_path": path})
		if WorkspaceShape("Edit", raw, `C:\project`) != want {
			t.Errorf("unexpected result for %s", path)
		}
	}
}

func TestWorkspaceHardLink(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "source")
	if err := os.WriteFile(a, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !workspaceFile(a, root) {
		t.Fatal("ordinary file refused")
	}
	if err := os.Link(a, filepath.Join(root, "other")); err != nil {
		t.Fatal(err)
	}
	if workspaceFile(a, root) {
		t.Fatal("hard link accepted")
	}
}
