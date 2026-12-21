//go:build !windows

package netdiag

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/osproc"
)

func TestAgyPaneProxyStartScript(t *testing.T) {
	const proxy = "http://proxy.example.test:8080"
	system := SystemProxy{HTTP: proxy, HTTPS: proxy, Exceptions: []string{"example.test"}}
	// Node-only environment values must never be serialized in a pane script.
	t.Setenv("HTTP_PROXY", "http://node-only.example.test:8080")
	dir := t.TempDir()
	const program = "HERDR_AGENT=agy agy --mode plan"
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(`#!/bin/sh
printf '%s\n' "$*" "$HTTP_PROXY" "$https_proxy" "$NO_PROXY" "$no_proxy" "$HERDR_AGENT"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"sh", "bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			sh, err := exec.LookPath(shell)
			if err != nil {
				t.Skip(err)
			}
			prepare := func(line string) string { return "PERSONA_AGENT=1 " + line }
			line := PaneProxyCommand("agy", program, system, prepare)
			if got := PaneProxyCommand("agy", program, SystemProxy{}, prepare); got != prepare(program) {
				t.Fatalf("changed a launch with no system proxy: %s", got)
			}
			if strings.Contains(line, "node-only") {
				t.Fatal("node proxy in a terminal start script")
			}
			for _, tc := range []struct{ setup, want string }{
				{"", "--mode plan\n" + proxy + "\n" + proxy + "\nupper,lower," + LoopbackNoProxy + ",example.test\nupper,lower," + LoopbackNoProxy + ",example.test\nagy"},
				{"export https_proxy=explicit", "--mode plan\n\nexplicit\nupper\nlower\nagy"},
				{"export ALL_PROXY=''", "--mode plan\n\n\nupper\nlower\nagy"},
				{"agy() { printf 'wrapper %s %s\\n' \"$*\" \"${HTTP_PROXY-unset}\"; }", "wrapper --mode plan unset"},
			} {
				path := filepath.Join(dir, "start.sh")
				if err := os.WriteFile(path, []byte(line+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				script := tc.setup + "\n. " + osproc.ShellQuote(path) + "\nprintf 'after=%s\\n' \"${HTTP_PROXY-unset}\""
				cmd := exec.Command(sh, "-c", script)
				cmd.Env = []string{"HOME=" + dir, "PATH=" + dir + ":/usr/bin:/bin", "NO_PROXY=upper", "no_proxy=lower"}
				if out, err := cmd.CombinedOutput(); err != nil || string(out) != tc.want+"\nafter=unset\n" {
					t.Errorf("%s: %v, got %q, want %q followed by clean shell", tc.setup, err, out, tc.want)
				}
			}
		})
	}
}
