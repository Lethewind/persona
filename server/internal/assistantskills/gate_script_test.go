package assistantskills

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestGateScriptSearchOrderAndSpaceFallback(t *testing.T) {
	cwd := t.TempDir()
	mainCwd := t.TempDir()
	userDir := t.TempDir()
	script := filepath.FromSlash("example/scripts/run.sh")

	write := func(root string) string {
		t.Helper()
		path := filepath.Join(root, script)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return real
	}

	if got := GateScript(cwd, mainCwd, userDir, script); got != "" {
		t.Fatalf("missing script = %q, want empty", got)
	}
	wantUser := write(userDir)
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantUser {
		t.Fatalf("user script = %q, want %q", got, wantUser)
	}
	wantMain := write(filepath.Join(mainCwd, ".claude", "skills"))
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantUser {
		t.Fatalf("main fallback changed precedence: got %q, want %q", got, wantUser)
	}
	wantRuntime := write(filepath.Join(cwd, ".agents", "skills"))
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantRuntime {
		t.Fatalf("runtime script = %q, want %q", got, wantRuntime)
	}
	if err := os.RemoveAll(userDir); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(cwd, ".agents")); err != nil {
		t.Fatal(err)
	}
	if got := GateScript(cwd, mainCwd, userDir, script); got != wantMain {
		t.Fatalf("main assistant fallback = %q, want %q", got, wantMain)
	}
	if got := GateScript(cwd, mainCwd, userDir, "../outside.sh"); got != "" {
		t.Fatalf("escaping script = %q, want empty", got)
	}
	if got := GateScript(cwd, mainCwd, userDir, "/absolute.sh"); got != "" {
		t.Fatalf("absolute script = %q, want empty", got)
	}
}

func linkGateSkill(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" && os.IsPermission(err) {
			t.Skip("creating symlinks requires permission")
		}
		t.Fatal(err)
	}
}

func TestGateScriptRejectsEscapingLinks(t *testing.T) {
	for _, view := range []string{".agents", ".claude"} {
		for _, link := range []string{"", "example", "example/run.sh"} {
			t.Run(view+"/"+link, func(t *testing.T) {
				cwd, outside := t.TempDir(), t.TempDir()
				writeFile(t, filepath.Join(outside, "example", "run.sh"), "#!/bin/sh\n")
				linkGateSkill(t, filepath.Join(outside, link), filepath.Join(cwd, view, "skills", link))
				if got := GateScript(cwd, "", "", "example/run.sh"); got != "" {
					t.Fatalf("resolved outside the skill roots: %q", got)
				}
			})
		}
	}
}

func TestGateScriptFollowsTrustedSkillLinks(t *testing.T) {
	cwd, user := t.TempDir(), t.TempDir()
	target := filepath.Join(user, "example", "run.sh")
	writeFile(t, target, "#!/bin/sh\n")
	want, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	// Different names make a failed link lookup distinguishable from fallback.
	linkGateSkill(t, filepath.Dir(target), filepath.Join(cwd, ".claude", "skills", "linked"))
	linkGateSkill(t, filepath.FromSlash("../../.claude/skills/linked"), filepath.Join(cwd, ".agents", "skills", "runtime"))
	for _, script := range []string{"linked/run.sh", "runtime/run.sh"} {
		if got := GateScript(cwd, "", user, script); got != want {
			t.Errorf("%s resolved to %q, want %q", script, got, want)
		}
	}
}

func TestGateScriptRejectsNonRegularFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket fixture")
	}
	root := t.TempDir()
	socket, err := net.Listen("unix", filepath.Join(root, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer socket.Close()
	for _, script := range []string{".", "s"} {
		if got := GateScript("", "", root, script); got != "" {
			t.Errorf("accepted non-regular script %q", got)
		}
	}
}
