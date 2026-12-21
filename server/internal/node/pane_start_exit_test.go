package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

type exitFakeHost struct {
	*readinessFrames
	names []string
	argvs [][]string
}

func (h *exitFakeHost) PaneForeground(context.Context, host.PaneRef) ([]string, error) {
	return h.names, nil
}
func (h *exitFakeHost) PaneForegroundArgv(context.Context, host.PaneRef) ([][]string, error) {
	return h.argvs, nil
}

func newExitNode(t *testing.T, names []string, argvs [][]string) (*Node, *paneStartExit) {
	t.Helper()
	n, _ := testNode(t)
	frames := &readinessFrames{stateless: stateless{screenHost{bareHost: bareHost{kind: host.Orca}}}, frames: []string{"prompt\n"}}
	n.hosts = host.NewRegistry(&exitFakeHost{readinessFrames: frames, names: names, argvs: argvs})
	return n, &paneStartExit{file: filepath.Join(t.TempDir(), "agent-start-gone.sh")}
}
func TestPaneStartExitOwnWrapperIsNotAnExit(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"/usr/bin/zsh", "-ic", "builtin cd -- \"$1\"", "persona-codex-start", "/tmp/x", "--", "codex"}})
	p.since = time.Now().Add(-time.Hour)
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", ". ~/.persona/agent-start-1.sh"); err != nil {
		t.Fatalf("Persona's own start wrapper must not be judged an exited Codex: %v", err)
	}
}

func TestPaneStartExitScreenProgressRenews(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	ctx, pane := context.Background(), "orca:t1:l1"
	if err := p.check(ctx, n, pane, "Codex", "loading MCP…"); err != nil {
		t.Fatal(err)
	}
	p.since = time.Now().Add(-time.Hour)
	if err := p.check(ctx, n, pane, "Codex", "loading hooks…"); err != nil {
		t.Fatalf("a changed pane must renew the stall window, got %v", err)
	}
	if p.since.IsZero() || time.Since(p.since) > time.Second {
		t.Fatalf("progress did not restart the stall clock: since=%v", p.since)
	}
	p.since = time.Now().Add(-codexExitStallWait - time.Second)
	if err := p.check(ctx, n, pane, "Codex", "loading hooks…"); err == nil || !strings.Contains(err.Error(), "Codex exited during startup") {
		t.Fatalf("a static plain shell past the window must still fail fast, got %v", err)
	}
}
func TestPaneStartExitEngineWindows(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	p.since = time.Now().Add(-claudeGoneWait - time.Second)
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", "static"); err != nil {
		t.Fatalf("Codex should use its longer load-tolerant window: %v", err)
	}
	p2 := &paneStartExit{file: p.file, since: time.Now().Add(-claudeGoneWait - time.Second)}
	if err := p2.check(context.Background(), n, "orca:t1:l1", "Claude Code", "static"); err == nil || !strings.Contains(err.Error(), "Claude Code exited during startup") {
		t.Fatalf("Claude must keep its short gone window, got %v", err)
	}
}
func TestPaneStartExitExistingMarkerWaits(t *testing.T) {
	n, p := newExitNode(t, []string{"zsh"}, [][]string{{"-zsh"}})
	if err := os.WriteFile(p.file, []byte(". codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.since = time.Now().Add(-time.Hour)
	if err := p.check(context.Background(), n, "orca:t1:l1", "Codex", "static"); err != nil {
		t.Fatalf("an unconsumed marker must not be judged exited: %v", err)
	}
}

// On herdr-core, foreground argv comes from the core's report: idle shell past the engine window (Codex 45s, Claude 3s)
// is an exit; running a script/-c command, own wrapper, or missing argv stays non-exit.
func TestPaneStartExitHerdrCoreForegroundArgv(t *testing.T) {
	n, _, hc, _ := hcNode(t)
	marker := filepath.Join(t.TempDir(), "agent-start-gone.sh")
	for _, tc := range []struct {
		name, engine string
		elapsed      time.Duration
		fg           map[string]any
		wantExit     bool
	}{
		{"codex idle shell past 45s", "Codex", codexExitStallWait + time.Second, map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish"}, "cwd": "/tmp/project"}, true},
		{"codex idle shell before 45s", "Codex", claudeGoneWait + time.Second, map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish"}, "cwd": "/tmp/project"}, false},
		{"claude idle shell past 3s", "Claude Code", claudeGoneWait + time.Second, map[string]any{"pid": 4242, "name": "bash", "argv": []string{"/bin/bash", "-i"}, "cwd": "/tmp/project"}, true},
		{"codex custom script", "Codex", codexExitStallWait + time.Second, map[string]any{"pid": 4242, "name": "bash", "argv": []string{"bash", "/tmp/custom-launch.sh"}, "cwd": "/tmp/project"}, false},
		{"claude custom script", "Claude Code", claudeGoneWait + time.Second, map[string]any{"pid": 4242, "name": "bash", "argv": []string{"bash", "/tmp/custom-launch.sh"}, "cwd": "/tmp/project"}, false},
		{"codex shell -c", "Codex", codexExitStallWait + time.Second, map[string]any{"pid": 4242, "name": "sh", "argv": []string{"/bin/sh", "-c", "codex --model gpt-5"}, "cwd": "/tmp/project"}, false},
		{"claude shell -c", "Claude Code", claudeGoneWait + time.Second, map[string]any{"pid": 4242, "name": "sh", "argv": []string{"/bin/sh", "-c", "claude"}, "cwd": "/tmp/project"}, false},
		{"codex fish --command=", "Codex", codexExitStallWait + time.Second, map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish", "--command=codex"}, "cwd": "/tmp/project"}, false},
		{"claude fish --command", "Claude Code", claudeGoneWait + time.Second, map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish", "--command", "claude"}, "cwd": "/tmp/project"}, false},
		{"codex fish debug-output idle", "Codex", codexExitStallWait + time.Second, map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish", "--debug-output", "/tmp/fish.log", "-i"}, "cwd": "/tmp/project"}, true},
		{"claude fish debug-output idle", "Claude Code", claudeGoneWait + time.Second, map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish", "--debug-output", "/tmp/fish.log", "-i"}, "cwd": "/tmp/project"}, true},
		{"own wrapper", "Codex", time.Hour, map[string]any{"pid": 4242, "name": "fish", "argv": []string{"/usr/bin/fish", "-c", ". /home/u/.persona/agent-start-1.sh"}, "cwd": "/tmp/project"}, false},
		{"no argv", "Codex", time.Hour, map[string]any{"pid": 4242, "name": "fish", "cwd": "/tmp/project"}, false},
	} {
		term := hcTerminal("t1", "", "", 4242, "", "/tmp/project", "", "", "")
		term["foreground"] = tc.fg
		hc.setTerminals(term)
		err := (&paneStartExit{file: marker, since: time.Now().Add(-tc.elapsed)}).check(context.Background(), n, "herdr-core:t1", tc.engine, "static prompt")
		if tc.wantExit && (err == nil || !strings.Contains(err.Error(), tc.engine+" exited during startup")) {
			t.Fatalf("%s: want startup exit, got %v", tc.name, err)
		} else if !tc.wantExit && err != nil {
			t.Fatalf("%s: want nil, got %v", tc.name, err)
		}
	}
}
