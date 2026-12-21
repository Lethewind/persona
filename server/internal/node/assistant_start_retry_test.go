//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// shortStartRetries makes the retries of a launcher whose command is missing quick for a test.
func shortStartRetries(t *testing.T, delay time.Duration) {
	t.Helper()
	retries, wait := assistantStartRetries, assistantStartRetryDelay
	assistantStartRetries, assistantStartRetryDelay = 3, delay
	t.Cleanup(func() { assistantStartRetries, assistantStartRetryDelay = retries, wait })
}

// While Claude Code is being reinstalled by its auto-updater, claude is missing for a couple of seconds and a launcher
// started then exits with "command not found: claude" (#2581: a /agent in a group chat failed with "send to claude:
// write |1: file already closed"). The send starts it again and the message gets through once claude is back.
func TestAssistantSendRetriesWhileClaudeIsMissing(t *testing.T) {
	fakeClaudeHome(t, "read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	shortStartRetries(t, 300*time.Millisecond)
	claude := filepath.Join(os.Getenv("HOME"), "bin", "claude")
	moved := claude + ".installing"
	if err := os.Rename(claude, moved); err != nil {
		t.Fatal(err)
	}
	onlyTheFakesFolderOnPath(t, filepath.Dir(claude))
	back := make(chan error, 1)
	go func() {
		time.Sleep(500 * time.Millisecond) // npm writing the new install
		back <- os.Rename(moved, claude)
	}()
	n := codexTestNode(t)
	withFakeHub(t, n)
	id, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	if err := <-back; err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatalf("claude came back while the send retried, it still failed: %v", err)
	}
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || !p.alive() {
		t.Fatal("the process that started is not the conversation's")
	}
	n.stopAssistant(id)
}

// Still missing after the retries: the send fails with what the shell said, not with the closed pipe.
func TestAssistantSendSaysTheCommandIsMissing(t *testing.T) {
	fakeClaudeHome(t, "exit 0\n")
	shortStartRetries(t, 100*time.Millisecond)
	bin := filepath.Join(os.Getenv("HOME"), "bin")
	if err := os.Remove(filepath.Join(bin, "claude")); err != nil {
		t.Fatal(err)
	}
	onlyTheFakesFolderOnPath(t, bin)
	n := codexTestNode(t)
	withFakeHub(t, n)
	start := time.Now()
	_, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", "")
	if err == nil {
		t.Fatal("a launcher whose command is missing answered ok")
	}
	msg := err.Error()
	missing := strings.Contains(msg, "command not found: claude") || strings.Contains(msg, "claude: command not found")
	if !strings.Contains(msg, "没有启动起来") || !missing || strings.Contains(msg, "file already closed") {
		t.Fatalf("error: %q", msg)
	}
	// Coded, so the app is told Claude Code is missing on that machine (docs/assistant/onboarding.md 4.6); nothing was delivered.
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeClaudeMissing || re.Message != msg || !strings.Contains(string(re.Data), `"delivered":"none"`) {
		t.Fatalf("not coded claude_missing: %#v", err)
	}
	if elapsed := time.Since(start); elapsed < 3*100*time.Millisecond {
		t.Fatalf("gave up after %v, before its %d retries", elapsed, assistantStartRetries)
	}
	n.mu.Lock()
	left := n.processes.Count()
	n.mu.Unlock()
	if left != 0 {
		t.Fatal("a dead process is still kept")
	}
}

// A launcher that fails for another reason is not started again: it would fail the same way, only later.
func TestAssistantSendDoesNotRetryOtherStartFailures(t *testing.T) {
	fakeClaudeHome(t, "echo 'personad launch opus: no persona node' >&2\nexit 1\n")
	shortStartRetries(t, 2*time.Second)
	n := codexTestNode(t)
	withFakeHub(t, n)
	start := time.Now()
	if _, err := n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "", ""); err == nil {
		t.Fatal("a launcher that did not start answered ok")
	}
	if elapsed := time.Since(start); elapsed >= 2*time.Second {
		t.Fatalf("waited %v: a failure other than a missing command was retried", elapsed)
	}
}

// What a failed start was missing, by what the shell or personad launch printed.
func TestMissingFrom(t *testing.T) {
	for _, tc := range []struct {
		launcher string
		lines    []string
		notFound bool
		want     string
	}{
		{"claude", []string{"zsh:1: command not found: claude"}, true, proto.CodeClaudeMissing},
		{"cc_work", []string{"cc_work:1: command not found: claude"}, true, proto.CodeClaudeMissing}, // a ~/.zshrc function calling claude
		{"cc_gone", []string{"zsh:1: command not found: cc_gone"}, true, proto.CodeLauncherMissing},
		{"cc_gone", []string{"bash: line 1: cc_gone: command not found"}, true, proto.CodeLauncherMissing},
		{"claude", []string{"bash: claude: command not found"}, true, proto.CodeClaudeMissing},
		{"work", []string{"personad launch: claude not found in PATH or the usual install locations"}, false, proto.CodeClaudeMissing},
		{"claude", nil, true, proto.CodeClaudeMissing},
		{"cc_gone", nil, true, proto.CodeLauncherMissing},
		{"claude", []string{"Error: unknown option '--plugin-dir'"}, false, ""},
		// ~/.zshrc noise under zsh -ic says nothing about why the start failed
		{"cc_work", []string{"/home/u/.zshrc:12: command not found: compdef", "Error: unknown option '--plugin-dir'"}, false, ""},
		{"cc_work", []string{"/home/u/.zshrc:12: command not found: compdef", "zsh:1: command not found: nvm"}, true, ""},
		{"cc_gone", []string{"/home/u/.zshrc:12: command not found: compdef", "zsh:1: command not found: cc_gone"}, true, proto.CodeLauncherMissing},
		{"cc_work", []string{"/home/u/.zshrc:12: command not found: compdef", "cc_work:1: command not found: claude"}, true, proto.CodeClaudeMissing},
	} {
		if got := missingFrom(tc.launcher, tc.lines, tc.notFound); got != tc.want {
			t.Errorf("missingFrom(%s, %q, %v) = %q, want %q", tc.launcher, tc.lines, tc.notFound, got, tc.want)
		}
	}
}

// onlyTheFakesFolderOnPath leaves on PATH only the fake's folder and links to what the launcher and the fakes run (the
// shells, sleep, cat), and fails the test if a claude is still found while the fake is away, by Go or by the launcher's
// own shell. A claude in /usr/bin or /bin (a system-wide install, as on the test machine) or on macOS's login PATH
// (Homebrew's) would otherwise answer instead, and the test would run that real one, with the machine's own credentials
// (#6257, #23439). It fails rather than skips: a skip hid that the test never ran there.
func onlyTheFakesFolderOnPath(t *testing.T, bin string) {
	t.Helper()
	tools := t.TempDir()
	for _, name := range []string{"zsh", "bash", "sh", "sleep", "cat"} {
		if p, err := exec.LookPath(name); err == nil {
			if err := os.Symlink(p, filepath.Join(tools, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+tools)
	if p, err := exec.LookPath("claude"); err == nil {
		t.Fatalf("a claude is on the test's PATH (%s): this test must never run a real one", p)
	}
	if out, _ := loginShell(context.Background(), "command -v claude").Output(); len(strings.TrimSpace(string(out))) > 0 {
		t.Fatalf("the launcher's shell finds a claude (%s): this test must never run a real one", strings.TrimSpace(string(out)))
	}
}
