//go:build !node_shard || node_codex

package node

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodexSharedDaemonSurvivesWorktreeCleanup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix control socket fixture")
	}
	n := remoteTestNode(t)
	home := realPath(n.codexHome())
	control := mkdir(t, filepath.Join(home, "app-server-control"))
	socket := filepath.Join(control, "app-server-control.sock")
	cwdA := mkdir(t, filepath.Join(n.home, "task A"))
	cwdB := mkdir(t, filepath.Join(n.home, "task B"))
	rcBin := mkdir(t, filepath.Join(n.home, "rc-bin"))
	writeExecutable(t, filepath.Join(rcBin, "op"), "#!/bin/sh\nexit 1\n")
	t.Setenv("HOME", n.home)
	t.Setenv("SHELL", "bash")
	t.Setenv("CODEX_HOME", home+"/.")
	t.Setenv("HTTPS_PROXY", "http://proxy.example.com:8080")
	writeFile(t, filepath.Join(n.home, ".bashrc"), `
pwd -P > "$HOME/rc-cwd"
if [ . -ef "$HOME" ]; then
  export CODEX_HOME="$HOME/rc-codex-home"
fi
cd "$HOME/rc-bin" || exit
export PATH="$HOME/rc-bin:/usr/bin:/bin"
export HTTP_PROXY=http://rc-proxy.example.com:8080
export OP_BIOMETRIC_UNLOCK_ENABLED=true OP_CONFIG_DIR="$HOME"
`)

	// Publish the fixture's listening socket only when the fake daemon launcher runs.
	listener := listenCodexControlSocket(t, filepath.Join(home, "fixture.sock"))
	exe := writeExecutable(t, filepath.Join(n.home, "node_modules", "@openai", "codex", "bin", "codex.js"), `#!/bin/sh
set -eu
[ "$*" = "app-server daemon start" ] || exit 2
pwd -P >> "$CODEX_HOME/daemon-cwd"
printf '%s\n' "$CODEX_HOME" "$HTTP_PROXY" "$HTTPS_PROXY" "$HERDR_ENV" "$TERM_PROGRAM" \
  "$OP_BIOMETRIC_UNLOCK_ENABLED" "$OP_CONFIG_DIR" "$PATH" "$(command -v op)" > "$CODEX_HOME/daemon-env"
mv "$CODEX_HOME/fixture.sock" "$CODEX_HOME/app-server-control/app-server-control.sock"
`)
	cli := filepath.Join(n.home, "codex")
	if err := os.Symlink(exe, cli); err != nil {
		t.Fatal(err)
	}
	daemonCwd := filepath.Join(home, "daemon-cwd")
	fixture := &remoteFixture{home: home}
	fixture.response = func(method string, p map[string]any) (any, bool) {
		if method != "thread/start" {
			return nil, false
		}
		dir, err := os.ReadFile(daemonCwd)
		if err != nil || !dirExists(strings.TrimSuffix(string(dir), "\n")) {
			return &codexError{Code: -32603, Message: "provider auth cwd must resolve"}, true
		}
		id := remoteRaw
		if p["cwd"] == cwdB {
			id = remoteOther
		}
		return map[string]any{"thread": map[string]any{"id": id}}, true
	}
	server := &http.Server{Handler: http.HandlerFunc(fixture.serve)}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })

	start := func(ctx context.Context, cwd string) (*codexPreparedThread, error) {
		return n.prepareCodexEffort(ctx, &herdrHost{}, []string{cli}, cwd, modelExecution{})
	}
	type startResult struct {
		thread *codexPreparedThread
		err    error
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	first := make(chan startResult, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		thread, err := start(ctx, cwdA)
		first <- startResult{thread, err}
	}()
	defer func() { cancel(); <-done }()
	waitFor(t, "daemon launcher to publish the control socket", func() bool {
		_, err := os.Stat(socket)
		return err == nil
	})
	remote := connectFixtureEndpoint(t, n, home, "local", "unix://"+socket)
	a := <-first
	if a.err != nil || a.thread == nil || a.thread.raw != remoteRaw {
		t.Fatalf("task A thread: %v, %v", a.thread, a.err)
	}
	for _, path := range []string{filepath.Join(n.home, "rc-cwd"), daemonCwd} {
		dir, err := os.ReadFile(path)
		if err != nil || !sameDir(strings.TrimSuffix(string(dir), "\n"), n.home) {
			t.Errorf("%s = %q (%v), want the node home", filepath.Base(path), dir, err)
		}
	}
	env, err := os.ReadFile(filepath.Join(home, "daemon-env"))
	wantEnv := []string{home, "http://rc-proxy.example.com:8080", "http://proxy.example.com:8080",
		"1", "herdr", "false", opGuardConfigDir(n.dir),
		opGuardBinDir(n.dir) + ":" + rcBin + ":/usr/bin:/bin", opGuardShimPath(n.dir)}
	if err != nil || string(env) != strings.Join(wantEnv, "\n")+"\n" {
		t.Errorf("daemon environment = %q (%v), want %q", env, err, wantEnv)
	}

	if err := os.Remove(cwdA); err != nil {
		t.Fatal(err)
	}
	b, err := start(ctx, cwdB)
	if err != nil || b == nil || b.raw != remoteOther || a.thread.server != remote || b.server != remote {
		t.Errorf("task B must start on the same daemon after removing task A: %v, %v", b, err)
	}
	starts := fixture.sent("thread/start")
	if len(starts) != 2 || starts[0]["cwd"] != cwdA || starts[1]["cwd"] != cwdB {
		t.Errorf("thread/start parameters = %v, want each task's own cwd", starts)
	}
}

func TestCodexSharedDaemonTakeoverAndRecovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX daemon launcher fixture")
	}
	for _, action := range []string{"start", "restart"} {
		t.Run(action, func(t *testing.T) {
			n, home := danglingCodexNode(t)
			t.Chdir(t.TempDir())
			bin := t.TempDir()
			log := filepath.Join(bin, "daemon-launch")
			exe := writeExecutable(t, filepath.Join(bin, "codex"), "#!/bin/sh\n"+
				"printf '%s\\n' \"$(pwd -P)\" \"$CODEX_HOME\" \"$*\" > "+shellQuote(log)+"\nexit 1\n")
			t.Setenv("PATH", bin)
			if codexAppCLIOnDisk() != exe {
				t.Fatal("daemon fixture must be the selected Codex executable")
			}
			if action == "start" {
				if _, err := n.sharedTakeoverCodex(t.Context(), codexSource{home: home}); refusalCode(err) != "codex_takeover_shared_unavailable" {
					t.Fatalf("takeover error = %v, want the fixture's launch failure", err)
				}
			} else if err := n.restartCodexDaemon(t.Context(), home); err == nil {
				t.Fatal("recovery must report the fixture's launch failure")
			}
			got, err := os.ReadFile(log)
			want := realPath(n.home) + "\n" + home + "\napp-server daemon " + action + "\n"
			if err != nil || string(got) != want {
				t.Fatalf("daemon launch = %q (%v), want %q", got, err, want)
			}
		})
	}
}

func TestCodexSharedDaemonDirectoryFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX daemon launcher fixture")
	}
	for _, tc := range []struct {
		name        string
		noNodeDir   bool
		invalidHome bool
		missingHome bool
	}{
		{name: "absent Codex home", missingHome: true},
		{name: "no stable directory", noNodeDir: true},
		{name: "empty Codex home", invalidHome: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n, root := testNode(t)
			t.Setenv("HOME", root)
			t.Setenv("SHELL", "bash")
			home := filepath.Join(root, ".codex")
			if !tc.missingHome {
				mkdir(t, home)
			}
			n.home = ""
			if tc.noNodeDir {
				n.dir = filepath.Join(root, "missing-node-dir")
			}
			if tc.invalidHome {
				home = ""
			}
			t.Chdir(mkdir(t, filepath.Join(root, "task")))
			log := filepath.Join(root, "daemon-cwd")
			exe := writeExecutable(t, filepath.Join(root, "codex"), "#!/bin/sh\npwd -P > "+shellQuote(log)+"\nexit 1\n")
			n.codices = newCodexRegistry()
			if remote := n.startEffortRemote(t.Context(), home, "", exe, nil); remote != nil {
				t.Fatal("a failed launch must allow the terminal fallback")
			}
			dir, err := os.ReadFile(log)
			if tc.noNodeDir || tc.invalidHome {
				if !os.IsNotExist(err) {
					t.Fatalf("daemon launched without a usable home or stable directory: %q (%v)", dir, err)
				}
			} else if err != nil || !sameDir(strings.TrimSuffix(string(dir), "\n"), n.dir) {
				t.Fatalf("daemon cwd = %q (%v), want node state directory", dir, err)
			}
		})
	}
}
