package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func TestDispatchReadScope(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	alias := filepath.Join(base, "alias")
	for _, dir := range []string{root, filepath.Join(base, "shared")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "source.go"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{alias: root, filepath.Join(root, "hidden"): filepath.Join(root, ".env"), filepath.Join(root, "loop"): "loop"} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	check := func(cwd, cmd string, dispatch, card bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := SafeForDispatch(raw, cwd); got != dispatch {
			t.Errorf("dispatch %q = %v", cmd, got)
		}
		if got := Safe(raw, cwd); got != card {
			t.Errorf("card %q = %v", cmd, got)
		}
	}
	check(root, "cat source.go", true, true)
	check(alias, "cat '"+root+"/source.go'", true, false)
	check(root, "cat '"+alias+"/source.go'", true, false)
	for _, cmd := range []string{
		"git -C DIR status",
		"git diff -- DIR/source.go",
		"stat DIR/source.go",
		"sort DIR/source.go",
		"diff DIR/source.go source.go",
		"stat DIR/missing",
	} {
		check(root, strings.ReplaceAll(cmd, "DIR", "'"+alias+"'"), true, false)
		check(alias, strings.ReplaceAll(cmd, "DIR", "'"+root+"'"), true, false)
	}
	check(root, "cat ../shared/missing", true, false)
	for _, cmd := range []string{
		"git --version",
		"git version",
		"git --help",
		"rg --help",
		"grep --version",
		"git status 2>&1 | head",
		"ls >/dev/null",
		"grep x source.go 2>/dev/null",
	} {
		check(root, cmd, true, true)
	}
	for _, cmd := range []string{"find . '(' -name '*.go' -o -name '*.md' ')'", "find . ! -name '*.env'", "find . 2>/dev/null"} {
		check(root, cmd, true, true)
	}
	for _, cmd := range []string{
		"git status --help",
		"git diff --help",
		"git branch --help",
		"git --help checkout",
		"git --exec-path",
		"git --exec-path=/tmp --version",
		"git -c core.pager='touch out' --version",
		"git -c core.fsmonitor='touch out' status",
		"find . ')'",
		"find . '(' -print",
		"find . -execdir touch out ';'",
		"find . -okdir touch out ';'",
		"find . -fprint0 out",
		"find . -fprintf out '%p'",
		"find -H .",
		"find . -name -exec",
		"rg --pre-glob '*.txt' pat .",
		"rg --hostname-bin evil pat .",
		"ls 2>out",
		"cat <.env",
		"ls >/dev/null.old",
		"ls >/dev/null\u00a0",
	} {
		check(root, cmd, false, false)
	}
	for _, dir := range []string{filepath.Join(base, "shared"), "../shared"} {
		for _, cmd := range []string{
			"ls -la 'DIR'",
			"grep -rn needle 'DIR'",
			"rg -n needle 'DIR'",
			"rg --files 'DIR'",
			"find 'DIR' -maxdepth 2 -type f -name '*.go' -print",
			"cat 'DIR/source.go' | head -n 2",
		} {
			check(root, strings.ReplaceAll(cmd, "DIR", dir), true, false)
		}
		check(root, "git -C '"+dir+"' status", true, false)
		check(root, "cat '"+dir+"/.env'", false, false)
	}
	for _, arg := range []string{"hidden", "loop", "../shared/.env"} {
		raw, _ := json.Marshal(map[string]string{"command": "cat " + arg})
		if SafeForDispatch(raw, root) {
			t.Errorf("allowed %q", arg)
		}
	}
}

func TestDispatchProtectedPaths(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	home := filepath.Join(base, "home")
	state := filepath.Join(base, "runtime", "custom")
	t.Setenv("HOME", home)
	for _, dir := range []string{root, home, state, filepath.Join(base, "keys", ".ssh")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ssh := filepath.Join(base, "keys", ".ssh")
	if err := os.WriteFile(filepath.Join(ssh, "config"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for name, dest := range map[string]string{"link": ssh, "hidden": filepath.Join(ssh, "config"), "device": "/dev/zero", "outside": home, "state": state} {
		if err := os.Symlink(dest, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	deny := func(cwd, cmd string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if SafeForDispatch(raw, cwd, state) {
			t.Errorf("allowed %q in %q", cmd, cwd)
		}
	}
	for _, cwd := range []string{"", "relative"} {
		deny(cwd, "cat '"+home+"/file'")
		deny(cwd, "git status")
	}
	for _, cmd := range []string{"find -print", "rg needle", "ls -R", "grep -r needle"} {
		deny(home, cmd)
	}
	for _, name := range []string{
		"link/config",
		"link/missing",
		"link/sub/missing",
		"hidden",
		"state/missing",
		"device",
		"~/.ssh/id_rsa",
		"~/.aws/credentials",
		".persona/hub.json",
		"/proc/self/environ",
		"/etc/passwd",
		"/private/etc/passwd",
		"/dev/zero",
		"/sys/kernel",
		"../home/.config/op/token",
		"../home/.bash_history",
		"../home/.zsh_history",
		"../home/Library/Keychains/login",
	} {
		deny(root, "cat "+name)
	}
	for _, cmd := range []string{
		"sort hidden",
		"uniq hidden",
		"cut -b 1 hidden",
		"nl hidden",
		"tac hidden",
		"rev hidden",
		"diff hidden hidden",
		"cmp hidden hidden",
		"paste hidden",
		"comm hidden hidden",
		"fold hidden",
		"fmt hidden",
		"expand hidden",
		"unexpand hidden",
		"stat hidden",
		"file hidden",
		"shasum hidden",
		"sha1sum hidden",
		"sha256sum hidden",
		"sha512sum hidden",
		"md5sum hidden",
		"git diff -- hidden",
		"git -C outside status",
		"stat outside/missing",
		"sort link/missing",
	} {
		deny(root, cmd)
	}
	deny(root, "ls ../keys -R")
	for _, dir := range []string{"/", "../home", "../keys", "../runtime", "../.."} {
		for _, cmd := range []string{
			"grep -rn '' ",
			"grep --recursive needle ",
			"grep -d recurse needle ",
			"grep --directories=recurse needle ",
			"rg -n needle ",
			"find ",
			"ls -laR ",
			"ls --recursive ",
			"ls --ignore -- -R ",
			"ls -I -- -R ",
		} {
			deny(root, cmd+dir)
		}
	}
	for _, file := range []string{
		"hub.json",
		"credentials.json",
		"auth.json",
		"secrets.json",
		"cert.pem",
		"private.key",
		"id_rsa.pub",
		".env",
		".aws/credentials",
		".persona/data",
		"safe.txt",
	} {
		dir := t.TempDir()
		target := filepath.Join(dir, "nested", file)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if file == "safe.txt" {
			if err := os.Symlink(ssh, target); err != nil {
				t.Fatal(err)
			}
		} else if err := os.WriteFile(target, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if file == "safe.txt" {
			deny(root, "cat '"+target+"/config'")
		}
		for _, cmd := range []string{"grep -rS needle ", "grep -rn needle ", "grep -d recurse needle ", "rg -n needle ", "find ", "ls -laR "} {
			deny(root, cmd+"'"+dir+"'")
		}
	}
}

func TestDispatchCustomSpaces(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(base, "plain")
	a, b := filepath.Join(base, "first", "a"), filepath.Join(base, "second", "b")
	for _, dir := range []string{plain, a, b} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "notes"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	identity.SetTrackDirs(base, map[string]string{a: "qa-first", b: "qa-second"})
	t.Cleanup(func() { identity.SetTrackDirs(base, nil) })
	check := func(cwd, cmd string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := SafeForDispatch(raw, cwd); got != want {
			t.Errorf("dispatch %q in %q = %v, want %v", cmd, cwd, got, want)
		}
	}
	for _, cmd := range []string{"cat notes", "ls .", "git status", "rg text .", "find .. -print"} {
		check(a, cmd, true)
	}
	check(base, "rg text .", false)
	check(plain, "cat ../first/a/notes", false)
	check(plain, "find ../first -print", false)
	for _, cwd := range []string{plain, a} {
		for _, cmd := range []string{"cat 'DIR/b/notes'", "rg text 'DIR/b'", "grep -r text 'DIR'", "find 'DIR' -print"} {
			check(cwd, strings.ReplaceAll(cmd, "DIR", filepath.Dir(b)), false)
		}
	}
	if err := os.WriteFile(filepath.Join(a, ".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b, filepath.Join(a, "other")); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"cat .env", "cat other/notes", "rg text other", "find other -print"} {
		check(a, cmd, false)
	}
	check(a, "cat notes", true)
}

func TestReadonlyPersonaToolCLI(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	shared := filepath.Join(base, "shared")
	for _, dir := range []string{root, shared} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "report.json"), []byte(`{"kind":"done","text":"ok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shared, "outside.json"), []byte(`{"kind":"done","text":"out"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "hidden.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(shared, "outside.json"), filepath.Join(root, "escape.json")); err != nil {
		t.Fatal(err)
	}

	check := func(cmd string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := SafeForDispatch(raw, root); got != want {
			t.Errorf("SafeForDispatch(%q) = %v, want %v", cmd, got, want)
		}
		if got := Safe(raw, root); got != want {
			t.Errorf("Safe(%q) = %v, want %v", cmd, got, want)
		}
	}

	for _, cmd := range []string{
		`personad tool report_to_supervisor '{"kind":"done","text":"Audit complete"}'`,
		`personad tool report_to_supervisor "{\"kind\":\"progress\",\"text\":\"Checking logs\"}"`,
		`personad tool report_to_supervisor -`,
		`echo '{"kind":"done","text":"Audit complete"}' | personad tool report_to_supervisor -`,
		`printf '%s' '{"kind":"done","text":"Audit complete"}' | personad tool report_to_supervisor -`,
		`personad tool report_to_supervisor --schema`,
		`personad tool --schema report_to_supervisor`,
		`personad tool report_to_supervisor --example`,
		`personad tool --example report_to_supervisor`,
		`personad tool report_to_supervisor`,
		`personad tool report_to_supervisor --json-file -`,
		`personad tool report_to_supervisor --json-file=-`,
		`personad tool report_to_supervisor --json-file report.json`,
		`personad tool report_to_supervisor --op-id 10000000-0000-4000-8000-000000000001 '{"kind":"done","text":"Audit complete"}'`,
		`personad tool report_to_supervisor --op-id 10000000-0000-4000-8000-000000000001 --json-file report.json`,
		`personad tool report_to_supervisor --op-id 10000000-0000-4000-8000-000000000001 -`,
		`personad tool report_to_supervisor --json-file=report.json`,
		`personad tool a2a_report '{"text":"summary"}'`,
		`personad tool a2a_get '{"id":"msg_1"}'`,
		`personad tool expand_event '{"id":"ev_1"}'`,
		`personad tool report_to_supervisor '{"kind":"done","text":"ok"}' 2>/dev/null`,
	} {
		check(cmd, true)
	}

	for _, cmd := range []string{
		`personad`,
		`personad node`,
		`personad manager`,
		`personad mcp`,
		`personad tool`,
		`personad tool task_plan '{"tasks":[]}'`,
		`personad tool agent_start '{"prompt":"edit"}'`,
		`personad tool agent_send '{"text":"edit"}'`,
		`personad tool todo_decision_add '{"choice":"approve"}'`,
		`personad tool mail_send '{"to":"a@example.com"}'`,
		`personad tool secret_store --from-file -`,
		`personad tool --cli telegram send hi`,
		`personad tool --schema task_plan`,
		`personad tool --example agent_start`,
		`/tmp/personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`./personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`PATH=/tmp personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`env personad tool report_to_supervisor '{"kind":"done","text":"ok"}'`,
		`personad tool report_to_supervisor "$(cat .env)"`,
		`personad tool report_to_supervisor "$PAYLOAD"`,
		`personad tool report_to_supervisor '{"kind":"done","text":"ok"}' > out.txt`,
		`personad tool report_to_supervisor - < /etc/passwd`,
		`personad tool report_to_supervisor '{"kind":"done","text":"ok"}' ; touch pwned`,
		`personad tool report_to_supervisor --json-file /etc/passwd`,
		`personad tool report_to_supervisor --json-file .env`,
		`personad tool report_to_supervisor --op-id 10000000-0000-4000-8000-000000000001 --json-file .env`,
		`personad tool report_to_supervisor --op-id 10000000-0000-4000-8000-000000000001 --json-file=../shared/outside.json`,
		`personad tool report_to_supervisor --op-id ../escape '{}'`,
		`personad tool a2a_report --op-id 10000000-0000-4000-8000-000000000001 '{}'`,
		`personad tool report_to_supervisor --json-file ../shared/outside.json`,
		`personad tool report_to_supervisor --json-file=~/.ssh/id_rsa`,
		`personad tool report_to_supervisor 'not-json'`,
		`personad tool report_to_supervisor '[]'`,
		`personad tool report_to_supervisor 'null'`,
		`personad tool report_to_supervisor --tag work '{"kind":"done"}'`,
		`personad tool report_to_supervisor '{"kind":"done"}' extra`,
		`personad tool report_to_supervisor --json-file`,
	} {
		check(cmd, false)
	}

	// Symlinks to credentials or outside workspace must fail SafeForDispatch even when named *.json inside workspace.
	for _, cmd := range []string{
		`personad tool report_to_supervisor --json-file hidden.json`,
		`personad tool report_to_supervisor --json-file escape.json`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if SafeForDispatch(raw, root) {
			t.Errorf("SafeForDispatch(%q) = true, want false for symlink escape", cmd)
		}
	}
}

func TestReadonlyFindFalsePositives(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	for _, dir := range []string{root, outside} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "ref.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "ext.txt"), []byte("ext\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, ".env"), filepath.Join(root, "env-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "ext.txt"), filepath.Join(root, "ext-link.txt")); err != nil {
		t.Fatal(err)
	}

	check := func(cmd string, want bool) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if got := Safe(raw, root); got != want {
			t.Errorf("Safe(%q) = %v, want %v", cmd, got, want)
		}
		if got := SafeForDispatch(raw, root); got != want {
			t.Errorf("SafeForDispatch(%q) = %v, want %v", cmd, got, want)
		}
	}

	for _, cmd := range []string{
		`find . -mtime -7 -type f`,
		`find . -mmin -30 -and -not -path '*/vendor/*'`,
		`find . -atime +30 -or -ctime -1`,
		`find . -amin -15 -cmin +5`,
		`find . -size +1M -size -100M`,
		`find . -size -10k -ls`,
		`find . -perm -0111 -type f`,
		`find . -perm /u+x -type f`,
		`find . -perm u=rw,go=r`,
		`find . -perm -o= -type f`,
		`find . -perm u=,go=`,
		`find . -perm =`,
		`find . -newermt '2026-01-01' -type f`,
		`find . -newermt '-1 hour' -type f`,
		`find . -newerat '-2 days' -newerct '-30 minutes' -newerBt '-1 day'`,
		`find . -newerat '2026-01-01' -newerct '2026-01-01'`,
		`find . -newer ref.txt -type f`,
		`find . -anewer ref.txt -cnewer ref.txt -samefile ref.txt`,
		`find . -wholename '*src*' -iwholename '*GO*'`,
		`find . -regex '.*\.go' -iregex '.*\.md'`,
		`find . -regextype posix-extended -regex '.*\.(go|ts)'`,
		`find . -lname '*.go' -ilname '*.md' -xtype f`,
		`find . -links +1 -inum 12345 -uid 0 -gid 0 -used -7`,
		`find . -user root -group wheel -fstype apfs`,
		`find . -maxdepth 2 -depth -xdev -mount -readable -writable -executable`,
		`find . -nogroup -or -nouser`,
		`find . -daystart -noleaf -nowarn -ignore_readdir_race -true -print -quit`,
		`find . -printf '%T+ %p\n'`,
		`find -P . -name '*.go'`,
		`find -E . -regex '.*\.(go|ts)'`,
		`find -O2 . -name '*.go'`,
		`find -P -maxdepth 1 -type f`,
	} {
		check(cmd, true)
	}

	for _, cmd := range []string{
		`find -L . -name '*.go'`,
		`find -H . -name '*.go'`,
		`find -O9 . -name '*.go'`,
		`find . -P -name '*.go'`,
		`find . -mtime -exec`,
		`find . -size -exec`,
		`find . -perm -exec`,
		`find . -perm -`,
		`find . -maxdepth -1`,
		`find . -newermt`,
		`find . -newermt ""`,
		`find . -newermt '-1 hour' -delete`,
		`find . -printf -exec`,
		`find . -newer .env`,
		`find . -newer ../.env`,
		`find . -samefile /etc/passwd`,
		`find . -anewer ~/.ssh/id_rsa`,
		`find . -fprintf out.txt '%p\n'`,
		`find . -fls out.txt`,
		`find . -files0-from list.txt`,
		`find . -mtime -7 -delete`,
		`find . -mtime -7 -exec rm {} ';'`,
	} {
		check(cmd, false)
	}

	for _, cmd := range []string{
		`find . -newer env-link.txt`,
		`find . -samefile env-link.txt`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		if SafeForDispatch(raw, root) {
			t.Errorf("SafeForDispatch(%q) = true, want false for credential symlink", cmd)
		}
	}
	sshDir := filepath.Join(root, ".ssh")
	if err := os.Mkdir(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rawImplicit, _ := json.Marshal(map[string]string{"command": `find -P -maxdepth 1 -type f`})
	if Safe(rawImplicit, sshDir) || SafeForDispatch(rawImplicit, sshDir) {
		t.Error("expected find -P without explicit path inside guarded .ssh dir to be blocked")
	}
}

func TestDispatchManagedScratchWorkspace(t *testing.T) {
	runCase := func(t *testing.T, stateName string, useSymlinkedHome bool) {
		t.Helper()
		base := t.TempDir()
		realHome := filepath.Join(base, "real-home")
		home := realHome
		if useSymlinkedHome {
			home = filepath.Join(base, "link-home")
			if err := os.MkdirAll(realHome, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(realHome, home); err != nil {
				t.Fatal(err)
			}
		} else {
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		t.Setenv("PERSONA_HOME", "")

		state := filepath.Join(home, stateName)
		realState := filepath.Join(realHome, stateName)
		scratchParent := filepath.Join(state, "scratch")
		scratchRoot := filepath.Join(scratchParent, "todo_alpha123")
		scratchSub := filepath.Join(scratchRoot, "sub")
		otherTodo := filepath.Join(scratchParent, "todo_other456")
		metaDir := filepath.Join(scratchParent, ".persona-managed")
		logsDir := filepath.Join(state, "logs")
		extDir := filepath.Join(state, "extensions", "demo")
		configDir := filepath.Join(state, "config")
		outsideDir := filepath.Join(base, "outside")
		nestedPersona := filepath.Join(scratchRoot, ".persona")
		nestedSSH := filepath.Join(scratchRoot, ".ssh")
		nestedClaude := filepath.Join(scratchRoot, ".claude")

		for _, dir := range []string{
			scratchSub, otherTodo, metaDir, logsDir, extDir, configDir, outsideDir,
			nestedPersona, nestedSSH, nestedClaude,
		} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		files := map[string]string{
			filepath.Join(scratchRoot, "note.txt"):         "hello scratch\n",
			filepath.Join(scratchSub, "data.txt"):          "needle in sub\n",
			filepath.Join(scratchRoot, ".env"):             "SECRET=1\n",
			filepath.Join(scratchRoot, "credentials.json"): "{}\n",
			filepath.Join(nestedPersona, "hub.json"):       "{}\n",
			filepath.Join(nestedSSH, "id_rsa"):             "key\n",
			filepath.Join(nestedClaude, "settings.json"):   "{}\n",
			filepath.Join(otherTodo, "other.txt"):          "other todo\n",
			filepath.Join(metaDir, "todo_alpha123.json"):   "{}\n",
			filepath.Join(state, "hub.json"):               "{}\n",
			filepath.Join(logsDir, "node.log"):             "log line\n",
			filepath.Join(extDir, "ext.json"):              "{}\n",
			filepath.Join(configDir, "app.json"):           "{}\n",
			filepath.Join(outsideDir, "outside.txt"):       "outside\n",
		}
		for p, content := range files {
			if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		// Symlinks inside scratch pointing inside, to state siblings, and outside state.
		links := map[string]string{
			filepath.Join(scratchRoot, "link_in.txt"):      filepath.Join(scratchRoot, "note.txt"),
			filepath.Join(scratchRoot, "link_logs"):        filepath.Join(logsDir, "node.log"),
			filepath.Join(scratchRoot, "link_ext"):         extDir,
			filepath.Join(scratchRoot, "link_other"):       filepath.Join(otherTodo, "other.txt"),
			filepath.Join(scratchRoot, "link_meta"):        filepath.Join(metaDir, "todo_alpha123.json"),
			filepath.Join(scratchRoot, "link_outside"):     filepath.Join(outsideDir, "outside.txt"),
			filepath.Join(scratchRoot, "link_outside_dir"): outsideDir,
			filepath.Join(scratchRoot, "link_env"):         filepath.Join(scratchRoot, ".env"),
			// Symlinks at the scratch entry level escaping to outside or state siblings.
			filepath.Join(scratchParent, "todo_sym_outside"): outsideDir,
			filepath.Join(scratchParent, "todo_sym_logs"):    logsDir,
			filepath.Join(scratchParent, "todo_sym_other"):   otherTodo,
		}
		for link, dest := range links {
			if err := os.Symlink(dest, link); err != nil {
				t.Fatal(err)
			}
		}

		eval := func(cwd, cmd string) Verdict {
			raw, _ := json.Marshal(map[string]string{"command": cmd})
			return EvaluateForDispatch(raw, cwd, nil, state)
		}

		// Read-only commands inside the assigned scratch root must be allowed.
		for _, cmd := range []string{
			"echo ok",
			"pwd",
			"ls",
			"ls -la",
			"ls -la sub",
			"cat note.txt",
			"cat sub/data.txt",
			"cat link_in.txt",
			"cat '" + filepath.Join(scratchRoot, "note.txt") + "'",
			"cat '" + filepath.Join(realState, "scratch", "todo_alpha123", "note.txt") + "'",
			"rg -n needle .",
			"grep -rn needle sub",
			"find . -maxdepth 2 -type f -print",
			"cd ./sub && pwd && cat data.txt",
			"cd ./sub && cd .. && ls",
		} {
			if v := eval(scratchRoot, cmd); !v.Allowed {
				t.Errorf("EvaluateForDispatch(%q, %q) = %+v, want allowed", cmd, scratchRoot, v)
			}
		}
		if stateName == ".persona" {
			rawEcho, _ := json.Marshal(map[string]string{"command": "echo ok"})
			if v := EvaluateForDispatch(rawEcho, scratchRoot, nil); !v.Allowed {
				t.Errorf("EvaluateForDispatch(default stateDirs) = %+v, want allowed", v)
			}
			rawLogs, _ := json.Marshal(map[string]string{"command": "cat ../../logs/node.log"})
			if v := EvaluateForDispatch(rawLogs, scratchRoot, nil); v.Allowed {
				t.Errorf("EvaluateForDispatch(default stateDirs, logs) = allowed, want denied")
			}
		} else {
			t.Setenv("PERSONA_HOME", state)
			rawEcho, _ := json.Marshal(map[string]string{"command": "echo ok"})
			if v := EvaluateForDispatch(rawEcho, scratchRoot, nil); !v.Allowed {
				t.Errorf("EvaluateForDispatch(PERSONA_HOME) = %+v, want allowed", v)
			}
			rawLogs, _ := json.Marshal(map[string]string{"command": "cat ../../logs/node.log"})
			if v := EvaluateForDispatch(rawLogs, scratchRoot, nil); v.Allowed {
				t.Errorf("EvaluateForDispatch(PERSONA_HOME, logs) = allowed, want denied")
			}
			t.Setenv("PERSONA_HOME", "")
		}

		// Subdirectory inside the assigned scratch root is also valid for read-only inspection.
		for _, cmd := range []string{"echo ok", "pwd", "ls", "cat data.txt"} {
			if v := eval(scratchSub, cmd); !v.Allowed {
				t.Errorf("EvaluateForDispatch(%q, %q) = %+v, want allowed", cmd, scratchSub, v)
			}
		}
		// Subdirectory cwd cannot traverse upward to sibling scratch or state paths.
		for _, cmd := range []string{"cat ../../todo_other456/other.txt", "ls ../../..", "cat ../../../logs/node.log"} {
			if v := eval(scratchSub, cmd); v.Allowed {
				t.Errorf("EvaluateForDispatch(%q, %q) = allowed, want denied", cmd, scratchSub)
			}
		}

		// Reading sibling state directories, sibling scratch entries, metadata, symlinks
		// escaping scratch, nested credentials, and any mutating commands must stay denied.
		deniedInScratch := []string{
			"cat ../todo_other456/other.txt",
			"ls ../todo_other456",
			"ls ..",
			"cat ../.persona-managed/todo_alpha123.json",
			"cat ../../hub.json",
			"cat ../../logs/node.log",
			"ls ../../logs",
			"cat ../../extensions/demo/ext.json",
			"ls ../../extensions",
			"cat ../../config/app.json",
			"cat '" + filepath.Join(logsDir, "node.log") + "'",
			"cat '" + filepath.Join(extDir, "ext.json") + "'",
			"cat '" + filepath.Join(otherTodo, "other.txt") + "'",
			"cat '" + filepath.Join(scratchRoot, "..", "todo_other456", "other.txt") + "'",
			"find .. -print",
			"rg needle ..",
			"ls -R ../..",
			"cd .. && ls",
			"cd ../todo_other456 && ls",
			"cd ../../logs && ls",
			// Symlink escapes from inside scratch (to state siblings or outside state dir).
			"cat link_logs",
			"ls link_ext",
			"cat link_other",
			"cat link_meta",
			"cat link_outside",
			"cat link_outside_dir/outside.txt",
			"cat '" + filepath.Join(scratchRoot, "link_outside") + "'",
			"cd ./link_outside_dir && ls",
			"cat link_env",
			// Nested credentials / state directories inside scratch remain protected.
			"cat .env",
			"cat credentials.json",
			"cat .persona/hub.json",
			"cat .ssh/id_rsa",
			"cat .claude/settings.json",
			// Mutating commands must remain denied.
			"touch out.txt",
			"echo hi > out.txt",
			"rm note.txt",
			"mkdir extra",
		}
		for _, cmd := range deniedInScratch {
			if v := eval(scratchRoot, cmd); v.Allowed {
				t.Errorf("EvaluateForDispatch(%q, %q) = allowed, want denied", cmd, scratchRoot)
			}
		}

		// Invalid or escaped scratch cwds must fail closed with deny_protected_path.
		badCwds := []string{
			state,
			scratchParent,
			metaDir,
			logsDir,
			extDir,
			scratchRoot + "/..",
			scratchRoot + "/../todo_other456",
			scratchRoot + "/../../logs",
			filepath.Join(scratchParent, "todo_sym_outside"),
			filepath.Join(scratchParent, "todo_sym_logs"),
			filepath.Join(scratchParent, "todo_sym_other"),
			filepath.Join(scratchRoot, "link_outside_dir"),
			nestedPersona,
			nestedSSH,
			nestedClaude,
		}
		for _, badCwd := range badCwds {
			v := eval(badCwd, "echo ok")
			if v.Allowed || v.Code != "deny_protected_path" {
				t.Errorf("EvaluateForDispatch(echo ok, %q) = %+v, want deny_protected_path", badCwd, v)
			}
		}

		// A symlinked scratch parent itself (<state>/scratch -> outside) must be rejected.
		altState := filepath.Join(base, "alt-"+stateName)
		if err := os.MkdirAll(altState, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideDir, filepath.Join(altState, "scratch")); err != nil {
			t.Fatal(err)
		}
		symScratchChild := filepath.Join(altState, "scratch", "todo_symroot")
		if err := os.MkdirAll(filepath.Join(outsideDir, "todo_symroot"), 0o700); err != nil {
			t.Fatal(err)
		}
		rawEcho, _ := json.Marshal(map[string]string{"command": "echo ok"})
		if v := EvaluateForDispatch(rawEcho, symScratchChild, nil, altState); v.Allowed || v.Code != "deny_protected_path" {
			t.Errorf("symlinked scratch parent cwd = %+v, want deny_protected_path", v)
		}
	}

	t.Run("default_dot_persona", func(t *testing.T) {
		runCase(t, ".persona", false)
	})
	t.Run("default_dot_persona_symlinked_home", func(t *testing.T) {
		runCase(t, ".persona", true)
	})
	t.Run("custom_state_dir", func(t *testing.T) {
		runCase(t, "custom-state", false)
	})

	// A rogue .persona/scratch/<id> directory outside the node's real stateDirs must not be exempted.
	t.Run("unregistered_dot_persona_rejected", func(t *testing.T) {
		base := t.TempDir()
		home := filepath.Join(base, "home")
		realState := filepath.Join(home, ".persona")
		rogueScratch := filepath.Join(base, "rogue", ".persona", "scratch", "todo_fake1")
		for _, dir := range []string{realState, rogueScratch} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("HOME", home)
		t.Setenv("PERSONA_HOME", "")
		raw, _ := json.Marshal(map[string]string{"command": "echo ok"})
		if v := EvaluateForDispatch(raw, rogueScratch, nil, realState); v.Allowed || v.Code != "deny_protected_path" {
			t.Errorf("rogue .persona scratch = %+v, want deny_protected_path", v)
		}
	})

	// Non-local Safe (card) checks also recognize valid <state>/scratch/<id> while rejecting scratch parent.
	t.Run("card_safe_scratch", func(t *testing.T) {
		rawCat, _ := json.Marshal(map[string]string{"command": "cat note.txt"})
		rawLs, _ := json.Marshal(map[string]string{"command": "ls"})
		rawEscape, _ := json.Marshal(map[string]string{"command": "cat ../other/note.txt"})
		if !Safe(rawCat, "/home/u/.persona/scratch/todo_card1") || !Safe(rawLs, "/home/u/.persona/scratch/todo_card1") {
			t.Error("expected Safe to allow read-only commands in managed scratch root")
		}
		if Safe(rawEscape, "/home/u/.persona/scratch/todo_card1") {
			t.Error("expected Safe to deny parent traversal out of managed scratch root")
		}
		for _, bad := range []string{
			"/home/u/.persona/scratch",
			"/home/u/.persona/scratch/.persona-managed",
			"/home/u/.persona/scratch/todo_card1/..",
			"/home/u/.persona/scratch/todo_card1/../todo_card2",
			"/home/u/.persona/scratch/todo_card1/.ssh",
		} {
			if Safe(rawCat, bad) || Safe(rawLs, bad) {
				t.Errorf("expected Safe to deny %q", bad)
			}
		}
	})
}
