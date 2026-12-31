//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantLauncherProbeFailureClosesStart(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	for _, tc := range []struct{ name, rc, cause, listed string }{
		{"exit", "function probe_failure { return 23; }", "exit status 23", ""},
		{"exit 127", "function probe_failure { return 127; }", "exit status 127", ""},
		{"timeout", "function probe_failure { sleep 30; }", "context deadline exceeded", ""},
		{"unseen", "function probe_failure { return 0; }", "", ""}, // the manager has not sent its launchers yet: this may be one
		{"undefined", "", "", "listed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := cliTest(t)
			n := f.n
			n.home = os.Getenv("HOME")
			if tc.listed == "listed" {
				setManagedEntries(n, map[string]proto.ManagedLauncher{"listed": {}})
			}
			old := launcherProbeTimeout
			if tc.name == "timeout" {
				launcherProbeTimeout = 100 * time.Millisecond
			}
			t.Cleanup(func() { launcherProbeTimeout = old })
			writeFile(t, filepath.Join(n.home, ".zshrc"), tc.rc+"\n")
			settleFile(t, filepath.Join(n.home, ".zshrc"))
			refused := func(err error, start bool) { // start: a start's step, whose timeout sent nothing and may go again (#34479)
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), "probe did not answer") || !strings.Contains(err.Error(), "probe_failure") || !strings.Contains(err.Error(), tc.cause) {
					t.Fatalf("probe failure lost its launcher or cause: %v", err)
				}
				if again := strings.Contains(refusalJSON(err), `"delivered":"none","retryable":true`); start && (again != (tc.name == "timeout" || tc.name == "unseen") || tc.name == "timeout" && refusalCode(err) != "deadline") {
					t.Fatalf("a start's refusal says retryable=%v: %v (%s)", again, err, refusalJSON(err))
				}
			}
			for _, resume := range []bool{false, true} {
				for _, asked := range []string{"", "default", "legacy", t.TempDir()} {
					got, err := n.selectProfile(t.Context(), "", "probe_failure", asked, resume)
					refused(err, true)
					if got != "" {
						t.Fatalf("failed probe selected %q", got)
					}
				}
			}
			authGot, _, err := n.authProfile(t.Context(), "probe_failure", "", "")
			if refused(err, true); authGot != "" {
				t.Fatalf("auth selected %q", authGot)
			}
			checkGot, err := n.checkProfile(t.Context(), "probe_failure", "", "")
			if refused(err, true); checkGot != "" {
				t.Fatalf("check selected %q", checkGot)
			}
			agent, err := n.assistantAgent(t.Context(), "probe_failure")
			if refused(err, true); agent != "" {
				t.Fatalf("failed probe resolved to %q", agent)
			}
			refused(n.codexFunctionLauncher(t.Context(), "probe_failure", true), false)
			_, err = nodeCall(t, n, "assistant.send", map[string]any{"launcher": "probe_failure", "cwd": filepath.Join(n.dir, "assistant"), "text": "hello", "model_fingerprint": "probe-test"})
			refused(err, true)
			_, err = n.spawnClaude("probe-refused", filepath.Join(n.dir, "assistant"), "probe_failure", false, false, cliExec())
			refused(err, false)
			if f.file("cli-argv") != "" || f.file("stdin.jsonl") != "" {
				t.Fatal("failed probe started a conversation or delivered input")
			}
		})
	}
}

func TestAssistantLauncherProbeCallerStopsWaiting(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	for _, timeout := range []bool{false, true} {
		name := "canceled"
		if timeout {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			f := cliTest(t)
			n := f.n
			n.home = os.Getenv("HOME")
			ready, release := filepath.Join(n.home, "ready"), filepath.Join(n.home, "release")
			profile := t.TempDir()
			writeFile(t, filepath.Join(n.home, ".zshrc"), "function probe_failure { touch "+shellQuote(ready)+"; while [ ! -f "+shellQuote(release)+" ]; do sleep 0.01; done; CLAUDE_CONFIG_DIR="+shellQuote(profile)+" command claude \"$@\"; }\n")
			settleFile(t, filepath.Join(n.home, ".zshrc"))
			ctx, cancel := context.WithCancel(t.Context())
			want := context.Canceled
			if timeout {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
				want = context.DeadlineExceeded
			}
			defer cancel()
			done := make(chan error, 1)
			go func() {
				got, err := n.selectProfile(ctx, "", "probe_failure", "", false)
				if got != "" {
					err = errors.New("failed probe selected a profile")
				}
				done <- err
			}()
			cliWait(t, "launcher probe entered", func() bool { return fileExists(ready) })
			if !timeout {
				cancel()
			}
			err := <-done
			if !errors.Is(err, want) || !strings.Contains(err.Error(), "probe did not answer") {
				t.Errorf("caller failure = %v, want %v", err, want)
			}
			writeFile(t, release, "release\n")
			got, err := n.selectProfile(t.Context(), "", "probe_failure", "", false)
			if err != nil || got != profile {
				t.Fatalf("probe did not recover: %q, %v", got, err)
			}
			if f.file("cli-argv") != "" {
				t.Fatal("profile selection started an agent")
			}
		})
	}
}

func TestLauncherProbeFailureIsNotCached(t *testing.T) {
	t.Setenv("SHELL", "/bin/zsh")
	f := cliTest(t)
	n := f.n
	n.home = os.Getenv("HOME")
	gate := filepath.Join(n.home, "probe-fails")
	writeFile(t, gate, "fail\n")
	writeFile(t, filepath.Join(n.home, ".zshrc"), "function probe_failure { if [ -f "+shellQuote(gate)+" ]; then return 23; fi; command claude \"$@\"; }\n")
	settleFile(t, filepath.Join(n.home, ".zshrc"))
	if agent, err := n.launcherModelCheck(t.Context(), "probe_failure", "test-model"); agent != "" || err == nil || !strings.Contains(err.Error(), "probe did not answer") {
		t.Fatalf("model probe failure: %q, %v", agent, err)
	}
	first, _ := n.launcherProbeCached(t.Context(), "probe_failure")
	if first.Error == "" || first.Agent != "" {
		t.Fatalf("failed discovery = %+v", first)
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	if agent, err := n.launcherModelCheck(t.Context(), "probe_failure", "test-model"); agent != "claude" || err != nil {
		t.Fatalf("model probe failure was cached: %q, %v", agent, err)
	}
	second, _ := n.launcherProbeCached(t.Context(), "probe_failure")
	if second.Error != "" || second.Agent != "claude" {
		t.Fatalf("failure was cached: %+v", second)
	}
	got, err := n.selectProfile(t.Context(), "", "probe_failure", "", false)
	want := filepath.Join(n.dir, "profiles", "probe_failure")
	if err != nil || got != want {
		t.Fatalf("successful probe with no profile: %q, %v; want %q", got, err, want)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := n.selectProfile(canceled, "", "probe_failure", "", false); got != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller reused cached profile: %q, %v", got, err)
	}
	if agent, err := n.assistantAgent(canceled, "probe_failure"); agent != "" || err == nil {
		t.Fatalf("canceled caller reused cached agent: %q, %v", agent, err)
	}
	id := sendFirst(t, f, map[string]any{"launcher": "probe_failure", "cwd": filepath.Join(n.dir, "assistant"), "text": "hello", "model_fingerprint": "probe-test"})
	if st, _ := recordtest.Get(n.state, id); st.ConfigDir != want {
		t.Fatalf("successful empty profile started in %q, want %q", st.ConfigDir, want)
	}
}

func TestLauncherProbeMissingCommandAndShellFailures(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell exit status contract")
	}
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skip("no " + shell)
			}
			bin := t.TempDir()
			if err := os.Symlink(path, filepath.Join(bin, shell)); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			t.Setenv("SHELL", path)
			shellLaunchers(t, "probe_missing")
			for _, tc := range []struct {
				name, rc string
				status   int
			}{
				{"undefined", "", 0},
				{"unobserved", "function probe_missing { return 0; }", 0},
				{"startup exit", "exit 127", 127},
				{"launcher exit", "function probe_missing { return 127; }", 127},
				{"missing child", "function probe_missing { probe_missing_child; }", 127},
				{"other failure", "function probe_missing { return 23; }", 23},
			} {
				t.Run(tc.name, func(t *testing.T) {
					home := t.TempDir()
					t.Setenv("HOME", home)
					t.Setenv("ZDOTDIR", home)
					for _, rc := range []string{".bashrc", ".zshrc"} {
						writeFile(t, filepath.Join(home, rc), tc.rc+"\n")
					}
					n := &Node{home: home}
					_, err := n.launcherProbe(t.Context(), "probe_missing")
					if tc.status == 0 {
						if !errors.Is(err, usagequota.ErrProbeUnseen) {
							t.Fatalf("completed probe = %v, want usagequota.ErrProbeUnseen", err)
						}
						return
					}
					var exit *exec.ExitError
					if errors.Is(err, usagequota.ErrProbeUnseen) || !errors.As(err, &exit) || exit.ExitCode() != tc.status {
						t.Fatalf("failed probe = %v, want exit status %d", err, tc.status)
					}
				})
			}
		})
	}
}

func TestAssistantResumeLauncherProbeFailurePreservesSelection(t *testing.T) {
	n := kindTestNode(t)
	cachedAssistantProbe(t, "broken", proto.LauncherDetail{Error: "probe failed"})
	got, switched, err := n.assistantResumeLauncher(t.Context(), claudeConversation, "broken", recordtest.View(t, claudeConversation, recordtest.Row{Launcher: "claude"}))
	if got != "" || switched || err == nil || !strings.Contains(err.Error(), "probe did not answer") {
		t.Fatalf("failed probe changed launcher: %q, %v, %v", got, switched, err)
	}
}
