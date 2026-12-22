package transcript

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	bmxCwd = "/tmp/bmxproj"
	sidA   = "0d000000-0000-4000-8000-00000000000a"
	sidB   = "0d000000-0000-4000-8000-00000000000b"
	sidE   = "0d000000-0000-4000-8000-00000000000e"
)

// BotmuxIDsIn reads only the head of a rollout once and finds the botmux session ids, including escaped JSON.
func TestBotmuxIDsInReadsTheHeadOnce(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".codex")
	p := bmxRollout(t, root, bmxThreadA, bmxCwd, sidA, time.Now())
	if got := BotmuxIDsIn(p); !slices.Equal(got, []string{sidA}) {
		t.Fatalf("ids %v", got)
	}
	tail := `{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"<session_id>` + sidB + `</session_id>"}]}}}` + "\n"
	fh, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(tail); err != nil {
		t.Fatal(err)
	}
	if err := fh.Close(); err != nil {
		t.Fatal(err)
	}
	if got := BotmuxIDsIn(p); !slices.Equal(got, []string{sidA}) {
		t.Fatalf("after a later prompt: %v", got)
	}
	big := bmxRollout(t, filepath.Join(t.TempDir(), ".codex"), bmxThreadB, bmxCwd, "", time.Now(),
		`{"type":"event_msg","payload":{"text":"`+strings.Repeat("y", botmuxHeadMax)+`"}}`, strings.TrimSpace(tail))
	if got := BotmuxIDsIn(big); len(got) != 0 {
		t.Fatalf("an id past the head: %v", got)
	}
	escaped := bmxRollout(t, filepath.Join(t.TempDir(), ".codex"), bmxThreadE, bmxCwd, "", time.Now(),
		`{"type":"event_msg","payload":{"text":"<session_id>`+sidE+`</session_id>"}}`)
	if got := BotmuxIDsIn(escaped); !slices.Equal(got, []string{sidE}) {
		t.Fatalf("escaped: %v", got)
	}
}

const (
	bmxThreadA = "0c000000-0000-4000-8000-00000000000a"
	bmxThreadB = "0c000000-0000-4000-8000-00000000000b"
	bmxThreadE = "0c000000-0000-4000-8000-00000000000e"
)

// bmxRollout writes a Codex/Traex rollout whose first prompt opens with botmux's session id.
func bmxRollout(t *testing.T, root, thread, cwd, botmuxID string, written time.Time, events ...string) string {
	t.Helper()
	day := time.Now()
	dir := filepath.Join(root, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	prompt := "hello"
	if botmuxID != "" {
		prompt = "<session_id>" + botmuxID + "</session_id>\n<user_message>do it</user_message>"
	}
	p, _ := json.Marshal(prompt)
	lines := []string{
		`{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + thread + `","cwd":"` + cwd + `","instructions":"` + strings.Repeat("x", 30<<10) + `"}}`,
		`{"timestamp":"2026-01-01T00:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"u1","content":[{"type":"text","text":` + string(p) + `}]}}}`,
	}
	lines = append(lines, events...)
	path := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+thread+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
	return path
}
