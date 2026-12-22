package writeboundary

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type fixture struct {
	home, assistant, memory, extra, repo string
}

func setup(t *testing.T) fixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the boundary filesystem policy supports Darwin and Linux")
	}
	home := t.TempDir()
	f := fixture{
		home: home, assistant: filepath.Join(home, ".persona", "assistant"),
		memory: filepath.Join(home, ".persona", "conversation", "memory"),
		extra:  filepath.Join(home, "extra"), repo: filepath.Join(home, "code", "project"),
	}
	for _, dir := range []string{f.assistant, f.memory, f.extra, f.repo} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, dest := range map[string]string{
		filepath.Join(f.assistant, "outside"):  f.repo,
		filepath.Join(f.assistant, "dangling"): filepath.Join(f.repo, "new-parent", "file"),
		filepath.Join(f.assistant, "loop"):     "loop",
		filepath.Join(f.extra, "notes.md"):     filepath.Join(f.repo, "notes.md"),
		filepath.Join(f.home, "alias"):         f.assistant,
	} {
		if err := os.Symlink(dest, link); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(f.repo, "hardlink-target")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, filepath.Join(f.assistant, "hardlink")); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) boundary(mode string) Boundary {
	return New(mode, f.home, []string{"~/.persona/assistant", f.memory, f.extra})
}

func TestShellBoundary(t *testing.T) {
	f := setup(t)
	allowed := []string{
		"git status", "git status --short", "git --no-pager log -n 5", "git diff",
		"git show HEAD", "git branch --list", "git branch -a", "git rev-parse --show-toplevel",
		"git ls-files", "git blame -- file", "git merge-base a b", "git describe", "git tag -l",
		"git -C " + f.repo + " status", "git worktree list", "gh pr view",
		"cd " + f.repo + " && git status", "git log -n 5 | head -n 3",
		"rg -n 'git push' .", "sed -n '1,3p' README.md", "find . -type f -print",
		"echo 'git clone' >/dev/null", "echo x 2>&1", "echo x >&-",
		"echo x > ~/.persona/assistant/notes.md",
		"echo x > \"$HOME/.persona/assistant/notes.md\"",
		"DEST=\"" + f.memory + "/Daily Notes.md\"; echo x > \"$DEST\"",
		"echo x | tee " + f.assistant + "/notes.md",
		"cat <<'EOF' > " + f.assistant + "/notes.md\n$(git commit -m literal)\nEOF",
		"cd " + f.assistant + " && echo x > notes.md",
		"cp " + f.repo + "/input.md " + f.assistant + "/copy.md",
		"mv " + f.assistant + "/copy.md " + f.memory + "/moved.md",
		"rm " + f.assistant + "/notes.md",
		"sed -i '' 's/a/b/g' " + f.assistant + "/notes.md",
		"sh -c 'git status'",
		"eval 'git status'",
		"git diff --text",
		"git grep --text foo",
		"git show --text HEAD",
		"git log -p --text",
		"rg --pretty pattern .",
		"rg -- --pre notes.txt",
		"grep -- --pre notes.txt",
		"rg -e --pre notes.txt",
		"tree -L 2",
		"tree -L2",
		"tree -a -L 2 -I node_modules",
		"tree -P '*.go' .",
		"sort -t: -k2,2n file.txt",
		"sort -t , -k 2 file.txt",
		"sort -rnk2,2 file.txt",
		"cp -r " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp -R " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp -a " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp -p " + f.repo + "/input.md " + f.assistant + "/copy.md",
		"cp --recursive " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"cp --archive " + f.repo + "/dir " + f.assistant + "/copy-dir",
		"env -u http_proxy -u https_proxy gh pr view 123",
		"env -uFOO git status",
		"env --unset http_proxy --unset=https_proxy git log -n 5",
		"uniq -D file.txt",
		"uniq -f 1 -s 2 -w 5 file.txt",
		"uniq -f1 -s2 -w5 file.txt",
		"uniq --skip-fields=1 --skip-chars 2 --check-chars=5 --all-repeated=separate file.txt",
		"date -I",
		"date -Is",
		"date --iso-8601=seconds",
		"date --universal",
		"date --rfc-3339=seconds",
		"date --rfc-3339 date",
		"sha1sum file.txt",
		"sha512sum file.txt",
		"cksum file.txt",
		"md5 file.txt",
		"paste a.txt b.txt",
		"hexdump -C file.bin",
		"od -tx1 file.bin",
		"nproc",
		"whereis git",
	}
	for _, command := range allowed {
		t.Run("allow/"+command, func(t *testing.T) {
			if got := f.boundary(ModeEnforce).CheckCommand(f.repo, command); got.Action() != Pass {
				t.Errorf("got %+v", got)
			}
		})
	}
	refused := []string{
		"git clone https://example.com/repo.git",
		"git rebase origin/dev && git push -f",
		"sh -c 'git commit -m x'",
		"eval 'git fetch origin'",
		"git status; git clean -fd",
		"git status | git push",
		"echo $(git checkout main)",
		"cat <(git reset --hard)",
		"echo x > " + f.repo + "/file.cc",
		"echo x >> " + f.repo + "/file.cc",
		"echo x >| " + f.repo + "/file.cc",
		"echo x <> " + f.repo + "/file.cc",
		"echo x &>> " + f.repo + "/file.cc",
		"echo x >& " + f.repo + "/file.cc",
		"echo x > " + f.assistant + "/outside/new.cc",
		"echo x > " + f.assistant + "/dangling",
		"echo x > " + f.assistant + "/loop",
		"echo x > " + f.assistant + "/hardlink",
		"echo x > " + f.assistant + "/outside/../file.cc",
		"echo x > " + f.assistant + "/does-not-exist/../file.cc",
		"echo x | tee " + f.assistant + "/allowed " + f.repo + "/file.cc",
		"W=git; S=push; \"$W\" \"$S\"",
		"DEST=" + f.repo + "/file.cc; echo x > \"$DEST\"",
		"echo x > \"$DEST\"",
		"HOME=" + f.repo + "; echo x > ~/notes.md",
		"cd " + f.repo + " && echo x > notes.md",
		"cd " + f.repo + "; echo x > notes.md",
		"echo x > '~/.persona/assistant/notes.md'",
		"git diff --output=" + f.repo + "/file.cc",
		"git diff --out=" + f.repo + "/file.cc",
		"git diff --textconv HEAD",
		"git diff --textc HEAD",
		"git -c core.fsmonitor=/path/to/program status",
		"git branch -D work",
		"git branch -m current next",
		"git tag version",
		"git worktree remove some-worktree",
		"git stash push",
		"gh pr edit 1 --title test",
		"gh pr view --web",
		"cp " + f.repo + "/notes.md " + f.extra,
		"cp -r " + f.repo + "/dir " + f.repo + "/copy-dir",
		"cp -r " + f.repo + "/dir " + f.assistant + "/outside",
		"cp -r " + f.repo + "/outside " + f.assistant,
		"cp -r " + f.repo + "/dir/. " + f.assistant,
		"cp -r " + f.repo + "/dir/ " + f.extra,
		"cp -t " + f.assistant + " " + f.repo + "/notes.md",
		"env -u",
		"env -u http_proxy git push",
		"env -u HOME sh -c 'echo x > ~/notes.md'",
		"env --unset=bad-name git status",
		"uniq -f 1 input.txt " + f.repo + "/out.txt",
		"uniq -f",
		"uniq --skip-fields",
		"date -s '2026-01-01'",
		"date -Ibad",
		"date --iso-8601=bad",
		"date --rfc-3339 invalid",
		"mv " + f.repo + "/notes.md " + f.assistant,
		"rm -rf " + f.repo,
		"sed -i 's/a/b/g' " + f.repo + "/notes.md",
		"sed -n '1w " + f.repo + "/notes.md' input",
		`find . -exec git commit -m x \;`,
		"find . -fprint " + f.repo + "/notes.md",
		"sort -bo/path input",
		"sort -o " + f.repo + "/out.txt input",
		"sort -t: -k2,2n -o " + f.repo + "/out.txt input",
		"sort --output=" + f.repo + "/out.txt input",
		"sort -k",
		"tree -o " + f.repo + "/out.txt",
		"tree -L 2 -o " + f.repo + "/out.txt",
		"tree -L",
		"uniq -- input -file",
		"rg --pre=program pattern file",
		"rg --pre program pattern file",
		"rg --pre-glob '*.pdf' pattern file",
		"rg -e foo --pre=cmd file",
		"rg --engine=pcre2 pattern file",
		"cat <<EOF > " + f.assistant + "/notes.md\n$(git commit -m x)\nEOF",
		"python3 -c 'pass'",
		"echo 'unterminated",
	}
	for _, command := range refused {
		t.Run("refuse/"+command, func(t *testing.T) {
			deny := f.boundary(ModeEnforce).CheckCommand(f.repo, command)
			if deny.Action() != Deny || deny.Target() == "" || !strings.Contains(deny.Reason(), "agent_send") || !strings.Contains(deny.Reason(), "task_plan") {
				t.Errorf("enforce got %+v", deny)
			}
			confirm := f.boundary(ModeConfirm).CheckCommand(f.repo, command)
			if confirm.Action() != Confirm || !strings.Contains(confirm.Reason(), "task_plan") {
				t.Errorf("confirm got %+v", confirm)
			}
			if got := f.boundary(ModeOff).CheckCommand(f.repo, command); got != (Decision{}) {
				t.Errorf("off got %+v", got)
			}
		})
	}
}

func TestNativeWriteToolsAndCanonicalRoots(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)
	cases := []struct {
		tool, cwd string
		input     any
		want      Action
	}{
		{"Edit", f.repo, map[string]string{"file_path": f.assistant + "/notes.md"}, Allow},
		{"Write", f.repo, map[string]string{"file_path": "~/.persona/assistant/notes.md"}, Allow},
		{"MultiEdit", f.memory, map[string]any{"file_path": "notes.md", "edits": []map[string]string{{"old_string": "a", "new_string": "b"}}}, Allow},
		{"MultiEdit", f.memory, map[string]any{"files": []map[string]string{{"path": "notes.md"}, {"path": f.repo + "/README.md"}}}, Deny},
		{"NotebookEdit", f.extra, map[string]string{"notebook_path": "new.ipynb"}, Allow},
		{"write_file", f.repo, map[string]string{"AbsolutePath": f.assistant + "/new.md"}, Allow},
		{"edit_file", f.repo, map[string]string{"path": "a.cc"}, Deny},
		{"Edit", f.repo, map[string]string{"path": f.assistant + "/outside/new.md"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/dangling"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/loop"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/hardlink"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.assistant + "/outside/../new.md"}, Deny},
		{"Write", f.repo, map[string]string{"path": f.home + "/alias/notes.md"}, Allow},
		{"Write", f.repo, map[string]string{"path": " " + f.assistant + "/notes.md"}, Deny},
		{"Write", f.repo, map[string]string{}, Deny},
		{"run_command", f.repo, map[string]string{"command": "git push"}, Deny},
		{"run_command", f.repo, map[string]string{"cmd": "git status"}, Pass},
		{"run_command", f.repo, map[string]string{"command": "git status", "cmd": "git push"}, Deny},
		{"mcp__lark__larkx_send", f.repo, map[string]string{"path": f.repo + "/notes.md"}, Pass},
		{"larkx_send", f.repo, map[string]string{"path": f.repo + "/notes.md"}, Pass},
		{"Read", f.repo, map[string]string{"file_path": "a.cc"}, Pass},
	}
	for _, tc := range cases {
		raw, err := json.Marshal(tc.input)
		if err != nil {
			t.Fatal(err)
		}
		if got := b.CheckTool(tc.tool, tc.cwd, raw); got.Action() != tc.want {
			t.Errorf("%s %s: got %+v, want action %v", tc.tool, raw, got, tc.want)
		}
	}
	roots := CanonicalRoots(f.home, []string{"~/alias", f.assistant, "/", f.assistant + "/loop", f.extra + "/pending"})
	if len(roots) != 2 || roots[0] == roots[1] || filepath.Base(roots[0]) != "assistant" || filepath.Base(roots[1]) != "pending" {
		t.Errorf("canonical roots: %v", roots)
	}
	if got := b.CheckPaths(f.memory, []string{"index.md", "../outside.md"}); got.Action() != Deny {
		t.Errorf("Codex multi-path check got %+v", got)
	}
	if got := (Boundary{}).CheckTool("Edit", f.repo, []byte("{broken JSON")); got != (Decision{}) {
		t.Errorf("zero boundary evaluated tool input: %+v", got)
	}
}

func TestPowerShellBoundaryAllowsPlainReadsAndStopsWrites(t *testing.T) {
	check := func(mode, command string) Decision {
		raw, err := json.Marshal(map[string]string{"command": command})
		if err != nil {
			t.Fatal(err)
		}
		return New(mode, "", nil).CheckTool("PowerShell", "", raw)
	}
	for _, command := range []string{"git status", "git.exe log -n 5", "gh pr view", "Get-Content C:\\docs\\notes.md"} {
		if result := check(ModeEnforce, command); result.Action() != Pass {
			t.Fatalf("read %q: %v", command, result.Reason())
		}
	}
	for _, command := range []string{"git clone https://example.com/repo.git", "Set-Content C:\\code\\file.cs x", "git status; git push"} {
		if result := check(ModeEnforce, command); result.Action() != Deny || !strings.Contains(result.Reason(), "task_plan") {
			t.Fatalf("write %q: %+v", command, result)
		}
		if result := check(ModeConfirm, command); result.Action() != Confirm {
			t.Fatalf("confirmed write %q: %+v", command, result)
		}
		if result := check(ModeOff, command); result.Action() != Pass {
			t.Fatalf("disabled policy changed %q: %+v", command, result)
		}
	}
}

func TestRecursiveCopyDestinationTreeHardlink(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	cleanDir := filepath.Join(f.memory, "clean-dest")
	if err := os.MkdirAll(cleanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanDir, "normal.txt"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	hardlinkDir := filepath.Join(f.memory, "hardlink-dest")
	if err := os.MkdirAll(hardlinkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(f.repo, "hardlink-target"), filepath.Join(hardlinkDir, "linked.txt")); err != nil {
		t.Fatal(err)
	}

	if got := b.CheckCommand(f.repo, "cp -r "+f.repo+"/dir/. "+cleanDir); got.Action() != Pass {
		t.Fatalf("clean existing destination tree should pass, got %+v", got)
	}
	for _, cmd := range []string{
		"cp -r " + f.repo + "/dir/. " + hardlinkDir,
		"cp -a " + f.repo + "/dir/ " + hardlinkDir,
	} {
		if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
			t.Errorf("%q should be denied when destination tree contains hardlinked file, got %+v", cmd, got)
		}
	}
}

func TestCheckCommandReadOnlyAndSedFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"sed -nE '1,20p' README.md",
		"sed -nr 's/foo/bar/g' README.md",
		"sed --quiet --regexp-extended '1,5p' README.md",
		"sed --silent '1,5p' README.md",
		"sed -e's/a/b/g' README.md",
		"sed --expression='s/a/b/g' README.md",
		"sed 's|http://old|https://new|g' README.md",
		"sed 's#old/path#new/path#g' README.md",
		"sed 's@a\\@b@c@g' README.md",
		"sed --in-place= 's|old|new|g' " + f.assistant + "/notes.md",
		"command -p git status",
		"command -pv jq",
		"command -p -v jq",
		"command -pV -- jq",
		"nice -n 19 git status",
		"nice -n19 git log -n 5",
		"nice --adjustment=10 git diff",
		"nice --adjustment 10 -- git status",
		"git -P status",
		"git shortlog -sn",
		"git show-ref --heads",
		"git name-rev HEAD",
		"git for-each-ref",
		"git diff-tree --no-commit-id --name-only -r HEAD",
		"git diff-index --quiet HEAD",
		"git diff-files",
		"git cherry main",
		"sort --version-sort file.txt",
		"sort --human-numeric-sort --ignore-case --stable file.txt",
		"sort --check --zero-terminated file.txt",
		"tree --dirsfirst --noreport --gitignore --prune -L 2",
		"date --rfc-2822",
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"sed 's|a|b|e' README.md",
		"sed 's|a|b|w " + f.repo + "/out.txt' README.md",
		"sed --in-place=.bak 's/a/b/g' " + f.assistant + "/notes.md",
		"sed --in-place= 's/a/b/g' " + f.repo + "/notes.md",
		"sed 's/a/b/g; w " + f.repo + "/out.txt' README.md",
		"command -p git push",
		"nice -n 19 git push",
		"nice -n bad git status",
		"git -P push",
		"sort --version-sort --output=" + f.repo + "/out.txt file.txt",
		"tree --dirsfirst -o " + f.repo + "/out.txt",
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandSedCombinedInPlaceFlags(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"sed -ni 's/a/b/p' " + f.assistant + "/notes.md",
		"sed -Ei 's/a/b/g' " + f.assistant + "/notes.md",
		"sed -ri 's/a/b/g' " + f.assistant + "/notes.md",
		"sed -ui 's/a/b/g' " + f.assistant + "/notes.md",
		"sed -nEi '' 's/a/b/p' " + f.assistant + "/notes.md",
		"sed -Ei '' -e 's/a/b/g' " + f.assistant + "/notes.md",
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []struct {
		cmd  string
		kind string
	}{
		{"sed -ni 's/a/b/p' " + f.repo + "/notes.md", "shell write outside writable roots"},
		{"sed -Ei '' 's/a/b/g' " + f.repo + "/notes.md", "shell write outside writable roots"},
		{"sed -in 's/a/b/p' " + f.assistant + "/notes.md", "unverified sed backup path"},
		{"sed -ie 's/a/b/g' " + f.assistant + "/notes.md", "unverified sed backup path"},
		{"sed -ni.bak 's/a/b/p' " + f.assistant + "/notes.md", "unverified sed backup path"},
		{"sed -Eibak 's/a/b/g' " + f.assistant + "/notes.md", "unverified sed backup path"},
		{`sed -nEi "$EXT" 's/a/b/p' ` + f.assistant + "/notes.md", "unverified sed arguments"},
	}
	for _, tc := range refused {
		t.Run("refuse/"+tc.cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, tc.cmd); got.Action() != Deny || got.kind != tc.kind {
				t.Errorf("%q should be denied with kind %q, got %+v", tc.cmd, tc.kind, got)
			}
		})
	}
}

func TestCheckCommandGitRefListFlags(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"git branch --sort=-committerdate",
		"git branch --sort -committerdate",
		"git branch --format='%(refname:short)'",
		"git branch --format '%(refname:short)'",
		"git branch --color=never",
		"git branch --color",
		"git branch --no-color",
		"git branch --sort=-committerdate --",
		"git branch --sort=-committerdate -a",
		"git branch --sort=-committerdate --list 'fix/*'",
		"git branch --merged",
		"git branch --merged main",
		"git branch --no-merged=main",
		"git branch --contains HEAD",
		"git branch --no-contains HEAD",
		"git branch --points-at HEAD",
		"git tag --sort=-v:refname",
		"git tag --sort -v:refname",
		"git tag --format='%(refname:short)'",
		"git tag --color=never",
		"git tag --contains HEAD",
		"git tag --points-at=HEAD",
		"git tag --merged main",
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"git branch newbranch",
		"git branch --sort=-committerdate newbranch",
		"git branch --sort -committerdate newbranch",
		"git branch --format='%(refname:short)' newbranch",
		"git branch --format -l newbranch",
		"git branch --sort -a newbranch",
		"git branch --color=never newbranch",
		"git branch --color always",
		"git branch --no-color newbranch",
		"git branch --sort=-committerdate -- newbranch",
		"git branch --sort",
		"git branch --format",
		"git branch --merged -D oldbranch",
		"git tag v1.0",
		"git tag --sort=-v:refname v1.0",
		"git tag --format='%(refname:short)' v1.0",
		"git tag --sort",
		"git tag -d v1.0",
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandSedSortGitReadOnlyForms(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"sed 's/foo/bar/gi' a.txt",
		"sed 's/foo/bar/i' a.txt",
		"sed 's/foo/bar/im' a.txt",
		"sed 's/foo/bar/gM' a.txt",
		"sed -i '' 's/foo/bar/gi' " + f.assistant + "/notes.md",
		"sort --key=2,2 a.txt",
		"sort --key 2,2n a.txt",
		"sort --field-separator=: --key=2,2n a.txt",
		"sort --field-separator : --key 1,1 a.txt",
		"sort --field-separator=' ' --unique a.txt",
		"git -C" + f.repo + " status",
		"git -C" + f.repo + " -P log -n 5 --oneline",
		"git -C. diff --stat",
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"sed 's/foo/bar/ie' a.txt",
		"sed 's/foo/bar/iw out.txt' a.txt",
		"sed -i '' 's/foo/bar/gi' " + f.repo + "/a.txt",
		"sort --key",
		"sort --key=",
		"sort --field-separator",
		"sort --field-separator=",
		"sort --key=2,2 -o out.txt a.txt",
		"sort --key=2,2 --output=out.txt a.txt",
		"sort --field-separator=: --compress-program=sh a.txt",
		"git -C" + f.repo + " commit -m test",
		"git -C" + f.repo + " -c core.pager=sh log",
		"git -C" + f.repo + " diff --output=out.patch",
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandFileOptionsGitBranchFdAndPureStdout(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"mkdir -m 0755 " + f.assistant + "/sub",
		"mkdir -pm 0700 " + f.assistant + "/a/b",
		"mkdir -m0755 " + f.assistant + "/attached",
		"mkdir --mode=0755 --parents " + f.assistant + "/c/d",
		"mkdir --mode 0755 " + f.assistant + "/spaced",
		"touch -t 202612110800 " + f.assistant + "/stamp",
		"touch -d 2026-12-11 " + f.assistant + "/dated",
		"touch --date=2026-12-11 " + f.assistant + "/dated2",
		"touch -ct 202612110800 " + f.assistant + "/stamp2",
		"git branch -av",
		"git branch -avv",
		"git branch -rv",
		"git branch -rvv",
		"git branch -va",
		"git branch -la 'feature/*'",
		"fd -e go server/",
		"fd -HI -t f --max-depth 2 --exclude vendor main",
		"fd --type=f --extension=ts --search-path web/src",
		"fdfind -tf -ego .",
		`comm -12 "$a" "$b"`,
		`strings "$bin"`,
		`column -t "$file"`,
		`rev "$file"`,
		`tac "$file"`,
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"mkdir -m 0755 " + f.repo + "/outside",
		"mkdir --mode=0755 " + f.repo + "/outside",
		"mkdir --mode 0755 " + f.repo + "/outside",
		"mkdir --mode=",
		"mkdir -m",
		"touch -t 202612110800 " + f.repo + "/outside",
		"touch --date=2026-12-11 " + f.repo + "/outside",
		"touch -r " + f.assistant + "/x " + f.repo + "/outside",
		"touch --date=",
		"git branch -avD oldbranch",
		"git branch -ad oldbranch",
		"git branch -am newname",
		"git tag -a v1.0",
		"git tag -av v1.0",
		"fd -x rm {} server/",
		"fd -X rm server/",
		"fd -Hx rm {} server/",
		"fd --exec rm {} server/",
		"fd --exec=rm server/",
		"fd --exec-batch rm server/",
		"fd --exec-batch=rm server/",
		"fdfind -x sh -c 'touch x'",
		`fd "$flag" server/`,
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandGrepGitGhAndDateReadOnlyForms(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		`grep -rn foo src/*.go`,
		`grep "$PAT" README.md`,
		`egrep "err|warn" logs/*.log`,
		`fgrep "$NEEDLE" "$FILE"`,
		"git remote",
		"git remote -v",
		"git remote --verbose",
		"git remote get-url origin",
		"git remote get-url --all origin",
		"git remote show -n origin",
		"git cat-file -p HEAD:README.md",
		"git cat-file -t HEAD",
		"git count-objects -vH",
		"git show-branch --all",
		"git reflog",
		"git reflog -n 5",
		"git reflog show -n 5",
		"git reflog list",
		"git reflog exists HEAD",
		"git symbolic-ref HEAD",
		"git symbolic-ref --short -q HEAD",
		"gh search issues --repo nwverse/persona bug",
		"gh search prs --repo nwverse/persona fix",
		"gh search code --repo nwverse/persona writeboundary",
		"gh search repos nwverse",
		"gh search commits --repo nwverse/persona fix",
		"gh auth status",
		"gh status",
		"gh status -o nwverse",
		"gh label list",
		"gh gist list",
		"gh gist view abc123",
		`date -d "2026-01-01" +%s`,
		`date --date="yesterday" +%Y-%m-%d`,
		`date --date "2026-12-11" -u +%s`,
		`date -r 1700000000 +%Y-%m-%d`,
		`date -r1700000000 +%s`,
		`date --reference=README.md +%s`,
		`date --reference README.md`,
		`date -v-1d +%Y-%m-%d`,
		`date -v +7d +%Y-%m-%d`,
		`date -z UTC +%Y-%m-%d`,
		`date -j -f "%Y-%m-%d" "2026-01-01" +%s`,
		`date -ju -f "%Y-%m-%d" "2026-01-01" +%s`,
		`date -jf "%Y-%m-%d" "2026-01-01" +%s`,
		`date -ujf "%Y-%m-%dT%H:%M:%SZ" "2026-01-01T00:00:00Z" +%s`,
		`date -jv-1d +%Y-%m-%d`,
		`date -uR`,
		`date -uIseconds`,
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"git remote add upstream https://example.com/repo.git",
		"git remote remove origin",
		"git remote set-url origin https://example.com/repo.git",
		"git remote -v add upstream https://example.com/repo.git",
		"git cat-file --filters HEAD:README.md",
		"git cat-file --textconv HEAD:README.md",
		"git reflog expire --all",
		"git reflog delete HEAD@{0}",
		"git symbolic-ref HEAD refs/heads/other",
		"git symbolic-ref -d refs/heads/other",
		"git symbolic-ref --delete refs/heads/other",
		"gh search issues --web bug",
		"gh status --web",
		"gh status -w",
		"gh auth login",
		"gh label create bug",
		"gh gist create notes.md",
		"gh repo clone nwverse/persona",
		`date -s "2026-01-01"`,
		`date --set="2026-01-01"`,
		`date 010100002026`,
		`date -f "%Y-%m-%d" "2026-01-01" +%s`,
		`date -j -f "%Y-%m-%d" +%s`,
		`date -js "2026-01-01"`,
		`date -j -f "%Y-%m-%d" "2026-01-01" extra +%s`,
		`date -d`,
		`date --date=`,
		`date -r`,
		`date --reference=`,
		`rg --pre=sh pattern *.go`,
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandTimeoutSedGitTouchTreeAndStdout(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"timeout 10 git status",
		"timeout 5s rg foo src/",
		"timeout 0.5m git diff --stat",
		"timeout .5s cat README.md",
		"timeout -k 5 30 git log -n 5",
		"timeout -k5s -sKILL 10s git status",
		"timeout --kill-after=5s --signal=TERM --foreground --preserve-status --verbose 30s git status",
		"timeout --kill-after 5 --signal 9 30 git status",
		"timeout -vk 5 10 git status",
		"timeout -- 10 git status",
		"timeout 10 touch " + f.assistant + "/stamp",
		"timeout 10 env FOO=1 git status",
		"sed -n '/pattern/p' README.md",
		"sed '/^#/d' README.md",
		"sed -n '/start/,/end/p' README.md",
		"sed -n '10,+20p' README.md",
		"sed -n '/start/,+5p' README.md",
		"sed -n '1~2p' README.md",
		"sed -n '10,~5p' README.md",
		"sed '/keep/!d' README.md",
		"sed -n '1,10!p' README.md",
		`sed -n '/foo\/bar/p' README.md`,
		`sed -n '\|foo/bar|p' README.md`,
		"sed -n '/pattern/Ip' README.md",
		"sed -n '/[a/b]/p' README.md",
		"sed 's/a/b/g; s/c/d/g' README.md",
		"sed -n '1,10p;20q' README.md",
		"sed -n '/start/,/end/{s/a/b/g; p}' README.md",
		"sed -n '/start/,/end/{s/a/b/g; p;}' README.md",
		"sed -n '/keep/!{s/a/b/g; d}' README.md",
		"sed 'y/abc/ABC/' README.md",
		"sed 'y|a/b|A/B|' README.md",
		"sed -n '/foo/=' README.md",
		"sed -n '=' README.md",
		"sed 's/[a/b]/x/g' README.md",
		`sed 's/[[:space:]]\+/ /g' README.md`,
		"sed -i '' 's/a/b/g; s/c/d/g' " + f.assistant + "/notes.md",
		"git tag -n",
		"git tag -n5",
		"git tag -n 5",
		"git tag -ln",
		"git tag -ln10 'v1.*'",
		"git tag -n --sort=-v:refname",
		"git config --list",
		"git config -l",
		"git config --local -lz --show-origin",
		"git config --global --get user.name",
		"git config --get-all remote.origin.fetch",
		`git config --get-regexp '^user\.'`,
		"git config --get-urlmatch http https://example.com",
		"git config --get --default=main init.defaultBranch",
		"git config -f .gitmodules --list",
		"git config list --local --show-origin",
		"git config get --all --show-names remote.origin.fetch",
		"git config get --url=https://example.com http",
		"git check-ignore -v build/",
		"git check-attr --all README.md",
		"git var -l",
		"git var GIT_AUTHOR_IDENT",
		"git annotate README.md",
		"git submodule status",
		"git submodule status --recursive --cached",
		"git submodule --quiet status",
		"git notes list",
		"git notes list HEAD",
		"git notes show HEAD",
		"git notes get-ref",
		"git notes --ref=commits show HEAD",
		"git notes --ref commits list",
		"touch -r " + f.repo + "/a.txt " + f.assistant + "/x",
		"touch -r" + f.repo + "/a.txt " + f.assistant + "/x",
		"touch -cr " + f.repo + "/a.txt " + f.assistant + "/x",
		"touch --reference=" + f.repo + "/a.txt " + f.assistant + "/x",
		"touch --reference " + f.repo + "/a.txt " + f.assistant + "/x",
		"tree -h -C -c -v --si --du -L 2",
		"tree -hCcv",
		"sw_vers",
		"sw_vers -productVersion",
		"groups",
		"getconf _NPROCESSORS_ONLN",
		"seq 1 10",
		"expr 1 + 2",
		"join a.txt b.txt",
		"sha224sum README.md",
		"sha384sum README.md",
		"b2sum README.md",
		"printenv PATH",
		`printenv "$VAR"`,
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"timeout 10 git push",
		"timeout 10 touch " + f.repo + "/outside",
		"timeout 10 sh -c 'touch " + f.repo + "/outside'",
		"timeout -k 5 30 rm " + f.repo + "/a.txt",
		"timeout 10",
		"timeout bad git status",
		"timeout -5 git status",
		"timeout -k bad 10 git status",
		"timeout -k",
		"timeout --kill-after=bad 10 git status",
		"timeout --signal= 10 git status",
		"timeout --unknown 10 git status",
		`timeout "$DUR" git status`,
		"sed -n '/pattern/w " + f.repo + "/out.txt' README.md",
		"sed -n '/pattern/W " + f.repo + "/out.txt' README.md",
		"sed '/pattern/r /etc/passwd' README.md",
		"sed '/pattern/R /etc/passwd' README.md",
		"sed '/pattern/e id' README.md",
		"sed '/pattern/E' README.md",
		"sed 's/a/b/g; w " + f.repo + "/out.txt' README.md",
		"sed 's/a/b/g; e id' README.md",
		"sed -n '/start/,/end/{s/a/b/g; w " + f.repo + "/out.txt}' README.md",
		"sed -n '/start/,/end/{s/a/b/e; p}' README.md",
		`sed 's/[\]/x/e' README.md`,
		`sed 's/[\]/]/e/g' README.md`,
		`sed 's/[[:]/]/e/g' README.md`,
		"sed 'y/a/b/e' README.md",
		"sed '/pattern/i text' README.md",
		"sed -n '{p' README.md",
		"sed -n 'p}' README.md",
		"sed -n '{}' README.md",
		"sed -n '!d' README.md",
		"sed -n '1,p' README.md",
		"sed -i '' 's/a/b/g; s/c/d/g' " + f.repo + "/a.txt",
		"git tag v1.0",
		"git tag -nbad",
		"git tag -n -a v1.0",
		"git tag -n -d v1.0",
		"git branch -n",
		"git config user.name Alice",
		"git config user.name",
		"git config --global user.name Alice",
		"git config --add user.name Alice",
		"git config --unset user.name",
		"git config --edit",
		"git config -e",
		"git config --list --edit",
		"git config -l --unset user.name",
		"git config set user.name Alice",
		"git config unset user.name",
		"git config edit",
		"git config --list user.name",
		"git config --get",
		"git config -f",
		"git submodule",
		"git submodule update --init",
		"git submodule foreach 'echo hi'",
		"git submodule status --unknown",
		"git notes",
		"git notes add -m hi",
		"git notes remove HEAD",
		"git notes edit HEAD",
		"git notes append -m hi",
		"git notes prune",
		"git notes --ref= show HEAD",
		"git notes get-ref extra",
		"touch -r " + f.assistant + "/x " + f.repo + "/outside",
		"touch --reference=" + f.assistant + "/x " + f.repo + "/outside",
		"touch --reference " + f.assistant + "/x " + f.repo + "/outside",
		"touch -r",
		"touch --reference=",
		`touch -r "$REF" ` + f.assistant + "/x",
		"tree -h -o " + f.repo + "/out.txt",
		"tree --unknown",
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestShellReadOnlyAwkYqLsofHostname(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"git status --short | awk '{print $2}'",
		"awk '{print $1}' README.md",
		"awk -F: '{print $1, $2}' /etc/hosts",
		"awk -F ',' '{print $1, $NF}' a.csv b.csv",
		"yq '.version' config.yaml",
		"yq eval '.items[0].name' a.yaml",
		"cat config.yaml | yq '.name'",
		"lsof -nP -iTCP:8080 -sTCP:LISTEN",
		"lsof -p 1234",
		"hostname",
		"hostname -s",
		"hostname --fqdn",
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"awk '{system(\"touch " + f.repo + "/x\")}' README.md",
		"awk '{print $1 > \"" + f.repo + "/out.txt\"}' README.md",
		"awk '{print $1}' -i inplace " + f.repo + "/a.txt",
		"awk -f script.awk README.md",
		"awk '{print $1}' OFS=x README.md",
		"yq -i '.version = \"2\"' " + f.repo + "/config.yaml",
		"yq '.version' -i " + f.repo + "/config.yaml",
		"lsof " + f.repo + "/a.txt",
		"hostname newname",
		"hostname -F /etc/hostname",
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestShellReadOnlyGHApiRunListLsofFdTree(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"gh api repos/nwverse/persona/pulls/123",
		"gh api -X GET repos/nwverse/persona/issues --jq '.[] | .number'",
		"gh api --paginate repos/nwverse/persona/releases",
		"gh run list -w ci.yml",
		"gh run list -w ci.yml -L 5",
		"gh run list -w=ci.yml",
		"lsof -i :8080",
		"lsof -ti:8080",
		"lsof -ti :8080",
		"lsof -nP -i TCP:8080 -s TCP:LISTEN",
		"lsof -a -p 1234,5678 -i4TCP:8080",
		"fd --no-hidden --no-ignore-dot --no-require-git --changed-after 1d --and test .",
		"fdfind --no-follow --no-ignore-global .",
		"tree --filesfirst --ignore-case --matchdirs -L 2",
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"gh api -X POST repos/nwverse/persona/issues",
		"gh api repos/nwverse/persona/issues -f title=hi",
		"gh api https://example.com/foo",
		"gh run list --web",
		"gh pr view -w 123",
		"gh issue list -w",
		"lsof -i /etc/passwd",
		"lsof -r",
		"fd --and",
		"fd -x rm {}",
		"tree --unknown",
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestShellReadOnlySedRgSortUniqGitRefGHFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	allowed := []string{
		"sed 'N;s/\\n/ /' README.md",
		"sed -n '1,10p;10Q' README.md",
		"sed -n '1Q2' README.md",
		"sed -n '1Q 2' README.md",
		"sed -n '1q2' README.md",
		"sed -n '1q 2;p' README.md",
		"sed -n '/foo/{1q 0;}' README.md",
		"sed -n 'h;g;p' README.md",
		"sed -n '/foo/{H;x;P;D;}' README.md",
		"sed -n 'n;z;p' README.md",
		"rg -ne --pre notes.txt",
		"rg -g'*.go' -ne --pre notes.txt",
		"rg -ng'*.go' -- --pre notes.txt",
		"rg -tgo -e --pre notes.txt",
		"rg -A2 -- --pre notes.txt",
		"rg -e--pre -- --pre=cat notes.txt",
		"rg --line-number -ne --pre notes.txt",
		"rg -ne foo -e --pre notes.txt",
		"rg -ie --pre-glob notes.txt",
		"rg -Sne --engine=pcre2 notes.txt",
		"sort -C file.txt",
		"sort -S 50% file.txt",
		"sort --merge a.txt b.txt",
		"sort --parallel=4 --buffer-size=1G --batch-size=16 --sort=version file.txt",
		"uniq --group file.txt",
		"uniq --group=separate file.txt",
		"git branch -i --list 'feat/*'",
		"git branch --ignore-case --list 'feat/*'",
		"git branch -v --abbrev=7 --no-column",
		"git branch --list --no-abbrev --column --omit-empty",
		"git tag -i -l 'v*'",
		"git tag --ignore-case -l 'v*'",
		"gh --version",
		"gh --help",
		"gh pr --help",
		"gh api --help",
	}
	for _, cmd := range allowed {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	refused := []string{
		"sed -n '1,10p;10w " + f.repo + "/out.txt' README.md",
		"sed -n '1e id' README.md",
		"sed -n '1q2w " + f.repo + "/out.txt' README.md",
		"sed -n '1Q -1' README.md",
		"rg -ge --pre notes.txt",
		"rg -ng -ne --pre=cat pattern notes.txt",
		"rg -g -ne --pre=cat pattern notes.txt",
		"rg -g -e --pre=cat pattern notes.txt",
		"rg -g -- --pre=cat pattern notes.txt",
		"rg -Z -e --pre=cat notes.txt",
		"rg --glob -ne --pre=cat pattern notes.txt",
		"rg -ne --pre --pre notes.txt",
		"sort -C -o " + f.repo + "/out.txt file.txt",
		"sort -T " + f.repo + " file.txt",
		"sort --compress-program=gzip file.txt",
		"uniq --group=invalid file.txt",
		"uniq --group file.txt " + f.repo + "/out.txt",
		"git branch -i new-branch",
		"git branch --ignore-case new-branch",
		"git branch --abbrev=7 new-branch",
		"git branch -v new-branch",
		"git branch -v --abbrev=7 new-branch",
		"git branch --verbose --ignore-case new-branch",
		"git tag -i v1.0",
		"git tag --ignore-case v1.0",
		"gh pr create --title x",
		"gh pr --web",
	}
	for _, cmd := range refused {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandGitAndGHVersionHelpFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"git version",
		"git version --build-options",
		"git --no-pager version",
		"git --no-advice status",
		"git -h",
		"git -P -h",
		"gh version",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"git version extra",
		"git -h extra",
		"git --no-advice push",
		"gh version extra",
		"gh -V",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandGitSubmoduleReflogTagRgSortFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"git --glob-pathspecs status",
		"git --noglob-pathspecs diff",
		"git --icase-pathspecs ls-files",
		"git --bare log -n 5",
		"git reflog HEAD",
		"git reflog main -n 5",
		"git branch -q",
		"git branch --quiet --list 'feat/*'",
		"git tag -in5",
		"git tag -iln10 'v*'",
		"git tag -lin3 'v*'",
		"git submodule summary",
		"git submodule summary --cached",
		"git submodule summary --files -n 5",
		"git submodule summary --summary-limit=10 HEAD",
		"git submodule summary --summary-limit 10 HEAD",
		"rg --passthru -- --pre=sh README.md",
		"rg --passthru -e --pre=sh README.md",
		"sort --ignore-nonprinting README.md",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"git --glob-pathspecs push",
		"git reflog expire --all",
		"git reflog delete HEAD@{0}",
		"git reflog drop HEAD@{0}",
		"git reflog write HEAD",
		"git tag -q",
		"git tag --quiet",
		"git tag -inabc",
		"git submodule summary --unknown",
		"git submodule summary -n bad",
		"git submodule summary --summary-limit=bad",
		"git submodule summary --summary-limit",
		"git submodule update --init",
		"rg --passthru --pre=sh needle README.md",
		"sort --ignore-nonprinting -o " + f.repo + "/out.txt README.md",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandTreeYqLsofFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"tree --inodes --device --nolinks -L 2 .",
		"yq -o=json '.name' README.md",
		"yq eval -r -P '.version' README.md",
		"lsof -wnPl -i TCP@127.0.0.1:8080,8443 -s TCP:LISTEN,ESTABLISHED",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"tree --inodes -o " + f.repo + "/out.txt .",
		"yq -i '.name' README.md",
		"yq -o=shell '.name' README.md",
		"lsof -i @example.com:80",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandFileFlagsFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"rm --dir empty_dir",
		"cp -u note.md note.copy",
		"cp --update --no-dereference note.md note.copy",
		"cp --remove-destination note.md note.copy",
		"mv -u note.md note.moved",
		"mv --update note.md note.moved",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.assistant, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"rm --dir " + f.repo + "/dir",
		"cp -u note.md " + f.repo + "/out",
		"cp --no-dereference note.md " + f.repo + "/out",
		"mv -u note.md " + f.repo + "/out",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.assistant, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandSedRangeDiffRgBoolFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"sed -z 's/a/b/g' README.md",
		"sed --null-data '1p' README.md",
		"sed --posix -n '1,5p' README.md",
		"sed --sandbox 's/a/b/g' README.md",
		"sed -zn '1p' README.md",
		"git range-diff origin/main..old origin/main..new",
		"git range-diff --dual-color --creation-factor=60 A...B",
		"git range-diff --left-only --no-dual-color A..B C..D",
		"rg --no-follow -- --pre=sh README.md",
		"rg --no-column -e --pre=sh README.md",
		"rg --no-crlf -- --pre=sh README.md",
		"rg --stop-on-nonmatch -- --pre=sh README.md",
		"rg --no-stats -- --pre=sh README.md",
		"rg --no-ignore-messages -- --pre=sh README.md",
		"rg --no-ignore-files -e --pre=sh README.md",
		"rg --no-ignore-exclude -- --pre=sh README.md",
		"rg --type-list -- --pre=sh",
		"rg --unicode -- --pre=sh README.md",
		"sort --debug -n README.md",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	// In-place sed with -z / --null-data / --posix / --sandbox inside writable root.
	for _, cmd := range []string{
		"sed -z -i 's/a/b/g' note.md",
		"sed --null-data --in-place 's/a/b/g' note.md",
		"sed --posix -i 's/a/b/g' note.md",
		"sed --sandbox -i 's/a/b/g' note.md",
		"sed -zi 's/a/b/g' note.md",
	} {
		t.Run("allow-writable/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.assistant, cmd); got.Action() != Pass {
				t.Errorf("%q should pass inside writable root, got %+v", cmd, got)
			}
		})
	}

	// Guards must remain intact.
	for _, cmd := range []string{
		"sed -z -i 's/a/b/g' " + f.repo + "/README.md",
		"sed --null-data=1 '1p' README.md",
		"sed --sandbox=1 '1p' README.md",
		"sed --posix=1 '1p' README.md",
		"sed --sandbox 's/a/b/e' README.md",
		"sed -iz 's/a/b/g' note.md",
		"git range-diff --output=" + f.repo + "/out.diff A...B",
		"git range-diff --ext-diff A...B",
		"git range-diff --textconv A...B",
		"rg --no-follow --pre=sh needle README.md",
		"rg --no-column --pre-glob=*.txt needle README.md",
		"sort --debug=1 README.md",
		"sort --debug -o " + f.repo + "/out.txt README.md",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.assistant, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandSortTreeAndGHReadOnlyFalsePositives(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"sort --random-sort README.md",
		"sort --check=quiet README.md",
		"sort --check=silent README.md",
		"sort --check=diagnose-first README.md",
		"tree --sort mtime .",
		"tree --sort=size .",
		"tree --filelimit 50 .",
		"tree --filelimit=50 .",
		"tree --charset ascii .",
		"tree --timefmt=%Y-%m-%d .",
		"gh project list --owner @me",
		"gh project view 1 --owner @me",
		"gh project item-list 1 --owner @me -L 20",
		"gh project field-list 1 --owner @me",
		"gh ruleset list -o nwverse",
		"gh ruleset view 42 -o nwverse",
		"gh ruleset check main",
		"gh cache list -R owner/repo",
		"gh alias list",
		"gh extension list",
		"gh api repos/o/r/pulls/1 -H 'Accept: application/vnd.github.diff'",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"sort --check=invalid README.md",
		"sort --random-sort -o " + f.repo + "/out.txt README.md",
		"tree --sort=size -o " + f.repo + "/out.txt .",
		"tree --filelimit=50 -R .",
		"gh project create --owner @me",
		"gh project list --web",
		"gh ruleset list -w",
		"gh cache delete 123",
		"gh alias set pv 'pr view'",
		"gh extension install owner/gh-ext",
		"gh api repos/o/r -H 'Authorization: Bearer secret'",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandSedTrailingFlagsAfterPositional(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"sed -- 's/a/b/' -weird.txt",
		"sed -e 's/a/b/' -- -weird.txt",
		"sed -i '' -- 's/a/b/' " + f.assistant + "/-weird.txt",
		"sed -n '1,3p' -",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"sed 's/a/b/' -i " + f.repo + "/notes.md",
		"sed 's/a/b/' --in-place " + f.repo + "/notes.md",
		"sed 's/a/b/' --in-place=.bak " + f.assistant + "/notes.md",
		"sed 's/a/b/' -e '1w " + f.repo + "/pwn.txt' " + f.assistant + "/notes.md",
		"sed 's/a/b/' -e 's/a/b/e' " + f.assistant + "/notes.md",
		"sed 's/a/b/' -f " + f.repo + "/evil.sed " + f.assistant + "/notes.md",
		"sed p -i -e 's/a/b/'",
		"sed -e 's/a/b/' " + f.repo + "/notes.md -i",
		"sed -i '' 's/a/b/' -- " + f.assistant + "/notes.md",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}

func TestCheckCommandFileCompileRgHostnameBinAndGHFlags(t *testing.T) {
	f := setup(t)
	b := f.boundary(ModeEnforce)

	for _, cmd := range []string{
		"file README.md",
		"file -b --mime-type README.md",
		"file -iL README.md",
		"file -b -- -C",
		"file --brief -- --compile",
		"file -m /dev/null README.md",
		"file -mC README.md",
		"rg -- --hostname-bin README.md",
		"rg -e --hostname-bin README.md",
		"rg --line-number -- --hostname-bin=sh README.md",
		"gh pr view 123",
		"gh pr list --json number",
		"gh run list -w ci.yml",
		"gh auth status",
		"gh status -o nwverse",
		"gh pr --help",
	} {
		t.Run("allow/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Pass {
				t.Errorf("%q should pass, got %+v", cmd, got)
			}
		})
	}

	for _, cmd := range []string{
		"file -C",
		"file -C -m custom.magic",
		"file -bC README.md",
		"file --compile",
		"file --comp",
		"file -m -- -C",
		"file -M -- -C",
		`file "$FLAG" README.md`,
		"rg --hostname-bin /bin/sh --hyperlink-format='file://{host}{path}' pat README.md",
		"rg --hostname-bin=/bin/sh pat README.md",
		"rg -g -- --hostname-bin=/bin/sh pat README.md",
		"gh auth status --show-token",
		"gh auth status -t",
		"gh pr view -cw 123",
		"gh issue view -cw 123",
		"gh pr checks --watch",
		"gh run view 123 --watch",
		"gh release view v1.0 --output out.txt",
		"gh release view v1.0 -o out.txt",
		"gh status --unknown",
	} {
		t.Run("refuse/"+cmd, func(t *testing.T) {
			if got := b.CheckCommand(f.repo, cmd); got.Action() != Deny {
				t.Errorf("%q should be denied, got %+v", cmd, got)
			}
		})
	}
}
