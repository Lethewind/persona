package herdr

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestHerdrServerEnvIsClean(t *testing.T) {
	environ := []string{"HOME=/Users/me", "USER=me", "LOGNAME=me", "TMPDIR=/tmp/me/", "LANG=zh_CN.UTF-8",
		"XDG_CONFIG_HOME=/Users/me/.config", "HERDR_SOCKET_PATH=/Users/me/.config/herdr/herdr.sock",
		"HERDR_CONFIG_PATH=/Users/me/herdr.toml", "ANTHROPIC_API_KEY=sk-test", "ANTHROPIC_BASE_URL=https://gateway.example.com", "ANTHROPIC_MODEL=m",
		"CLAUDE_CONFIG_DIR=/Users/me/.claude-work", "HTTPS_PROXY=http://proxy.example.com:8080", "http_proxy=http://p",
		"ALL_PROXY=socks5://p", "NO_PROXY=localhost", "PATH=/Users/me/.persona/bin:/usr/bin", "HERDR_PANE_ID=w1:p1",
		"HERDR_ENV=1", "TERM_PROGRAM=herdr", "SHELL=/bin/bash", "NODE_OPTIONS=--x"}
	got := ServerEnv(environ, "/bin/zsh", nil)
	want := []string{"HOME=/Users/me", "USER=me", "LOGNAME=me", "TMPDIR=/tmp/me/", "LANG=zh_CN.UTF-8",
		"XDG_CONFIG_HOME=/Users/me/.config", "HERDR_SOCKET_PATH=/Users/me/.config/herdr/herdr.sock",
		"HERDR_CONFIG_PATH=/Users/me/herdr.toml", "SHELL=/bin/zsh", "TERM=xterm-256color", "PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	if !slices.Equal(got, want) {
		t.Fatalf("env\n got %q\nwant %q", got, want)
	}
	argv := ServerArgv("/bin/zsh", "/opt/homebrew/bin/herdr", got, osproc.ShellQuote)
	if argv[0] != "/usr/bin/env" || argv[1] != "-i" || !slices.Equal(argv[2:len(got)+2], got) ||
		!slices.Equal(argv[len(got)+2:], []string{"/bin/zsh", "-l", "-c", "exec /opt/homebrew/bin/herdr server"}) {
		t.Fatalf("argv %q", argv)
	}
	if a := ServerArgv("/bin/zsh", "/Users/me/my tools/herdr", nil, osproc.ShellQuote); a[len(a)-1] != "exec '/Users/me/my tools/herdr' server" {
		t.Fatalf("quoted %q", a[len(a)-1])
	}
}

func TestHerdrServerEnvKeepsTheDataDirectory(t *testing.T) {
	custom := filepath.Join(t.TempDir(), "data")
	for _, name := range []string{"PERSONA_HOME", "JARVIS_HOME"} { // the second is the older name the node still reads
		t.Run(name, func(t *testing.T) {
			environ := []string{"HOME=/Users/me", name + "=" + custom, "ANTHROPIC_API_KEY=sk-test"}
			got := ServerEnv(environ, "/bin/sh", nil)
			if !slices.Contains(got, name+"="+custom) {
				t.Fatalf("%s is not in the server's environment: %q", name, got)
			}
			if slices.Contains(got, "ANTHROPIC_API_KEY=sk-test") {
				t.Fatalf("the clean environment let a secret through: %q", got)
			}
			if runtime.GOOS == "windows" {
				return
			}
			// What a pane's shell sees, started the way the node starts the server.
			argv := append([]string{"-i"}, got...)
			out, err := exec.Command("/usr/bin/env", append(argv, "/bin/sh", "-c", "printf %s \"$"+name+"\"")...).Output()
			if err != nil || string(out) != custom {
				t.Fatalf("a process in the clean environment sees %s=%q (%v), want %q", name, out, err, custom)
			}
		})
	}
}

func TestLockHerdrDirExcludes(t *testing.T) {
	dir := t.TempDir()
	unlock, err := LockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan struct{})
	go func() {
		u, err := LockDir(dir)
		if err == nil {
			u()
		}
		close(got)
	}()
	select {
	case <-got:
		t.Fatal("a second holder got the lock")
	case <-time.After(100 * time.Millisecond):
	}
	unlock()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("the lock was not released")
	}
}
