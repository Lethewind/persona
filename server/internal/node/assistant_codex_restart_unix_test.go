//go:build (linux || darwin) && (!node_shard || node_assistant)

package node

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func lockingCodexAssistant(t *testing.T) (*Node, string, string) {
	t.Helper()
	n, trace := offlineCodexProcessTest(t, testThread)
	n.configureCodex(proto.CodexConfig{})
	t.Setenv("CODEX_HOME", n.legacyCodexHome())
	t.Setenv("PERSONA_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", t.TempDir())
	t.Setenv("PERSONA_FAKE_CODEX_WRITER_LOCK", filepath.Join(trace, "writer.lock"))
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellQuote(exe) + " -test.run='^TestFakeCodexLockingAppServer$'\n"
	// offlineCodexProcessTest puts the executable under the shell's fixture HOME.
	writeScript(t, filepath.Join(os.Getenv("HOME"), "bin", "codex"), script, 0o700)
	cwd := prepareCategoriesDir(t, n, ".persona/assistant", []string{})
	return n, trace, cwd
}

func TestFakeCodexLockingAppServer(t *testing.T) {
	path := os.Getenv("PERSONA_FAKE_CODEX_WRITER_LOCK")
	if path == "" {
		return
	}
	lock, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, syscall.SIGTERM)
	defer signal.Stop(stopping)
	serveFakeCodexAppServer(t, func() *codexError {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal(err)
		}
		attempts, err := os.OpenFile(path+".conflicts", os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = attempts.WriteString("conflict\n")
		_ = attempts.Close()
		return &codexError{Code: -32600, Message: "thread already has an active writer"}
	})
	if hold := os.Getenv("PERSONA_FAKE_CODEX_HOLD_EXIT"); hold != "" {
		// The runner closes stdin before signaling. Keep the writer after EOF until told to exit.
		select {
		case <-stopping:
			if err := os.WriteFile(hold+".stopping", nil, 0o600); err != nil {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("the fixture was not signaled to stop")
		}
		waitFor(t, "permission to release the test writer", func() bool {
			_, err := os.Stat(hold)
			return err == nil
		})
	}
	os.Exit(0)
}

func TestPreparedCodexSessionSendReusesWriter(t *testing.T) {
	n, trace, cwd := lockingCodexAssistant(t)
	id := prepareClearSegment(t, n, "codex", cwd, "gpt-5")
	n.mu.Lock()
	prepared := n.processes.Session(id)
	n.mu.Unlock()
	if prepared == nil || !prepared.alive() {
		t.Fatal("preparation did not leave a live writer")
	}
	_, err := nodeCall(t, n, "session.send", map[string]any{
		"session_id": id, "launcher": "codex", "segment_epoch": 2, "text": "First real input.",
		"model": "gpt-5", "model_source": map[string]string{"role": "main", "session": "public-chat"},
		"claude_interactive": true, "cache_keepalive": map[string]any{"enabled": true, "interval_minutes": 5, "max_requests": 2},
		"supervision_instructions": "Follow this direction's policy.",
	})
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	current := n.processes.Session(id)
	n.mu.Unlock()
	if current != prepared || !prepared.alive() {
		t.Fatal("the first input replaced the prepared writer")
	}
	if _, err := os.Stat(filepath.Join(trace, "thread-resume")); !os.IsNotExist(err) {
		t.Fatalf("unexpected thread resume: %v", err)
	}
	if turn, err := os.ReadFile(filepath.Join(trace, "turn-start")); err != nil || !strings.Contains(string(turn), "First real input.") {
		t.Fatalf("missing first turn: %s, %v", turn, err)
	}
}

func TestCodexAssistantRestartWaitsForWriter(t *testing.T) {
	n, trace, cwd := lockingCodexAssistant(t)
	release := filepath.Join(trace, "release")
	t.Setenv("PERSONA_FAKE_CODEX_HOLD_EXIT", release)
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	ctx := t.Context()
	id, err := n.assistantSend(ctx, "", cwd, "codex", "first turn", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(trace, "writer.lock")); err != nil {
		t.Fatalf("app-server did not open the test writer: %v", err)
	}
	n.mu.Lock()
	old := n.processes.Session(id)
	n.mu.Unlock()
	waitFor(t, "Codex first turn to finish", func() bool {
		old.mu.Lock()
		defer old.mu.Unlock()
		return !old.workingLocked()
	})
	if err := os.Remove(filepath.Join(trace, "initialize")); err != nil {
		t.Fatal(err)
	}

	categories := []string{"finance"}
	n.setSessionCategories(id, &categories, false)
	restarted := make(chan error, 1)
	go func() {
		_, err := n.assistantSend(ctx, id, cwd, "codex", "turn after configuration change", nil, "", "")
		restarted <- err
	}()
	waitFor(t, "retiring app-server to hold its writer after SIGTERM", func() bool {
		_, err := os.Stat(release + ".stopping")
		return err == nil
	})
	select {
	case err := <-restarted:
		t.Fatalf("restart finished while the retiring process still held the writer: %v", err)
	case <-time.After(750 * time.Millisecond):
	}
	if _, err := os.Stat(filepath.Join(trace, "initialize")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement initialized before the retiring process exited: %v", err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-restarted:
		if err != nil {
			t.Fatalf("restart after writer release: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("restart did not finish after writer release")
	}
	n.mu.Lock()
	next := n.processes.Session(id)
	n.mu.Unlock()
	if next == nil || next.runner.conv == old.runner.conv {
		t.Fatal("configuration change did not start a new runner with a distinct process name")
	}
	if _, err := os.Stat(filepath.Join(trace, "writer.lock.conflicts")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("replacement contended for the writer: %v", err)
	}
	requireOfflineCodexFrame(t, trace, "thread-resume", map[string]string{"threadId": testThread})
}

func TestCodexAssistantExternalWriterIsRefused(t *testing.T) {
	for _, method := range []string{"assistant.send", "session.send"} {
		t.Run(method, func(t *testing.T) { testCodexAssistantExternalWriterIsRefused(t, method) })
	}
}

func testCodexAssistantExternalWriterIsRefused(t *testing.T, method string) {
	t.Helper()
	n, trace, cwd := lockingCodexAssistant(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	id, err := n.assistantSend(ctx, "", cwd, "codex", "first turn", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	old := n.processes.Session(id)
	n.mu.Unlock()
	n.stopAssistant(id)
	select {
	case <-old.exitDone:
	case <-ctx.Done():
		t.Fatal("the original app-server did not exit")
	}
	clearOfflineCodexTrace(t, trace)
	lock, err := os.OpenFile(filepath.Join(trace, "writer.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	params := map[string]any{"session_id": id, "client_msg_id": "writer-refused", "launcher": "codex", "origin_known": true, "text": "An undelivered turn"}
	if method == "session.send" {
		params["owner_input"] = true
		params["images"] = []proto.Image{{Mime: "image/png", Data: "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jB9sAAAAASUVORK5CYII="}}
	}
	start := time.Now()
	_, err = requestCtx(t, ctx, n, method, params)
	elapsed := time.Since(start)
	if elapsed >= 5*time.Second {
		t.Fatalf("external writer refusal took %v", elapsed)
	}
	code, data := slotBusyData(t, err)
	if code != "codex_writer_busy" || data["delivered"] != "none" {
		t.Fatalf("external writer refusal = %q %v", code, data)
	}
	conflicts, err := os.ReadFile(filepath.Join(trace, "writer.lock.conflicts"))
	if err != nil {
		t.Fatal(err)
	}
	if attempts := strings.Count(string(conflicts), "conflict\n"); attempts < 2 || attempts > 4 {
		t.Fatalf("external writer saw %d attempts, want bounded retry", attempts)
	}
	if _, err := os.Stat(filepath.Join(trace, "turn-start")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a turn reached the app-server after thread resume was refused: %v", err)
	}
	t.Logf("external writer refused before any turn after %s", elapsed.Round(time.Millisecond))
}
