package codexapptest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func WriteFinishedRollout(t *testing.T, codexHome, threadID, cwd string, age time.Duration, extraLines ...string) string {
	t.Helper()
	at := time.Now().Add(-age).UTC()
	dir := filepath.Join(codexHome, "sessions", at.Format("2006"), at.Format("01"), at.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	meta, _ := json.Marshal(map[string]any{
		"timestamp": at.Add(-2 * time.Minute).Format(time.RFC3339Nano),
		"type":      "session_meta",
		"payload": map[string]any{
			"id":            threadID,
			"cwd":           cwd,
			"originator":    "Codex Desktop",
			"source":        "vscode",
			"thread_source": "user",
		},
	})
	userMsg, _ := json.Marshal(map[string]any{
		"timestamp": at.Add(-90 * time.Second).Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload": map[string]any{
			"type": "item_completed",
			"item": map[string]any{
				"type":    "UserMessage",
				"id":      "u1",
				"content": []any{map[string]any{"type": "text", "text": "Open a draft MR for the sync fix."}},
			},
		},
	})
	assistantMsg, _ := json.Marshal(map[string]any{
		"timestamp": at.Add(-30 * time.Second).Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload": map[string]any{
			"type": "item_completed",
			"item": map[string]any{
				"type":    "AgentMessage",
				"id":      "a1",
				"phase":   "final_answer",
				"content": []any{map[string]any{"type": "text", "text": "Draft MR is ready for follow-up."}},
			},
		},
	})
	lines := []string{
		string(meta),
		`{"timestamp":"` + at.Add(-95*time.Second).Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"task_started"}}`,
		string(userMsg),
		string(assistantMsg),
	}
	if len(extraLines) == 0 {
		lines = append(lines, `{"timestamp":"`+at.Format(time.RFC3339Nano)+`","type":"event_msg","payload":{"type":"task_complete"}}`)
	} else {
		lines = append(lines, extraLines...)
	}
	path := filepath.Join(dir, "rollout-"+at.Format("2006-01-02T15-04-05")+"-"+threadID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

// WriteArchiveRollout writes thread's rollout in today's directory of home and returns its path.
func WriteArchiveRollout(t *testing.T, home, thread string) string {
	t.Helper()
	now := time.Now()
	dir := filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-"+now.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
	line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + thread + `","cwd":"` + filepath.ToSlash(home) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// MoveRollout plays Codex's archive (to archived_sessions) or unarchive (back to its day directory).
func MoveRollout(t *testing.T, home, from string, archive bool) {
	t.Helper()
	var to string
	if archive {
		to = filepath.Join(home, "archived_sessions", filepath.Base(from))
	} else {
		now := time.Now()
		to = filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"), filepath.Base(from))
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		t.Error(err)
		return
	}
	if err := os.Rename(from, to); err != nil {
		t.Error(err)
	}
}

// CheckArchivePaths exercises cold and warm archive directories with independent
// list passes. Existing day directories should never require a symlink walk.
func CheckArchivePaths(t *testing.T, home string, newProbe func(func(string) (string, error)) func(string) bool) {
	t.Helper()
	days := []string{filepath.Join(home, "sessions", "2026", "09", "01"), filepath.Join(home, "sessions", "2026", "09", "02")}
	for _, d := range days {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	archive := filepath.Join(home, "archived_sessions")
	for _, exists := range []bool{false, true} {
		if exists {
			if err := os.MkdirAll(archive, 0700); err != nil {
				t.Fatal(err)
			}
		}
		evalCalls := 0
		archived := newProbe(func(path string) (string, error) {
			evalCalls++
			return filepath.EvalSymlinks(path)
		})
		for _, day := range days {
			if archived(filepath.Join(day, "rollout.jsonl")) {
				t.Fatalf("active day %q classified as archived", day)
			}
		}
		if exists {
			if !archived(filepath.Join(archive, "rollout.jsonl")) {
				t.Fatal("direct archive missed")
			}
			if runtime.GOOS != "windows" {
				alias := filepath.Join(t.TempDir(), "codex-alias")
				linkedDay := filepath.Join(home, "sessions", "2026", "09", "03")
				if err := os.Symlink(home, alias); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(archive, linkedDay); err != nil {
					t.Fatal(err)
				}
				for _, dir := range []string{filepath.Join(alias, "archived_sessions"), linkedDay} {
					if !archived(filepath.Join(dir, "rollout.jsonl")) {
						t.Fatalf("archive through %q missed", dir)
					}
				}
			}
		}
		if evalCalls != 0 {
			t.Fatalf("archive present=%v: %d unnecessary symlink walks", exists, evalCalls)
		}
	}
}
