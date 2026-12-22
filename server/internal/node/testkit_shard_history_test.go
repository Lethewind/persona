package node

import (
	"encoding/json"
	"fmt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Universal history helpers for every node compile shard. Mechanically split from the former
// monolithic testkit_node_shard_test.go (Refs #33387); helpers only, no Test/Benchmark/Fuzz/Example.

func mustHistoryJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// historyRuntime answers sessions.history from rows the way the SDK's rt.history does (window by active_at, else
// updated_at; newest first, ties by id), with an offset cursor of its own.
func historyRuntime(rows []map[string]any) func(method string, params json.RawMessage) (any, error) {
	at := func(r map[string]any) time.Time {
		for _, k := range []string{"active_at", "updated_at"} {
			if s, ok := r[k].(string); ok {
				t, _ := time.Parse(time.RFC3339Nano, s)
				return t
			}
		}
		return time.Time{}
	}
	sorted := append([]map[string]any(nil), rows...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := at(sorted[i]).UnixMilli(), at(sorted[j]).UnixMilli()
		if a != b {
			return a > b
		}
		return sorted[i]["session_id"].(string) < sorted[j]["session_id"].(string)
	})
	return func(method string, params json.RawMessage) (any, error) {
		if method != "sessions.history" {
			return map[string]any{"ok": true, "items": []any{}}, nil
		}
		var p struct {
			Since, Until, Cursor string
			Limit                int
		}
		_ = json.Unmarshal(params, &p)
		since, _ := time.Parse(time.RFC3339Nano, p.Since)
		until, _ := time.Parse(time.RFC3339Nano, p.Until)
		var in []map[string]any
		for _, r := range sorted {
			if t := at(r).UnixMilli(); t >= since.UnixMilli() && t < until.UnixMilli() {
				in = append(in, r)
			}
		}
		from, _ := strconv.Atoi(p.Cursor)
		to := min(len(in), from+p.Limit)
		next := ""
		if to < len(in) {
			next = strconv.Itoa(to)
		}
		return map[string]any{"rows": in[from:to], "next_cursor": next, "complete": true}, nil
	}
}

func historyCall(t *testing.T, n *Node, params map[string]any) historywire.Answer {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.history", params)
	if err != nil {
		t.Fatal(err)
	}
	var ans historywire.Answer
	if err := json.Unmarshal(raw, &ans); err != nil {
		t.Fatal(err)
	}
	return ans
}

func listedSessions(t *testing.T, n *Node) []proto.Session {
	t.Helper()
	raw, err := nodeCall(t, n, "sessions.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Sessions []proto.Session `json:"sessions"`
	}
	_ = json.Unmarshal(raw, &out)
	return out.Sessions
}

// writeHistoryTranscript writes a Claude transcript last active at `at` (its lines' times and its file time).
func writeHistoryTranscript(t *testing.T, dir, id, prompt string, at time.Time) {
	t.Helper()
	ts := at.UTC().Format(time.RFC3339Nano)
	body := fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":%q,"cwd":"/src/app","message":{"role":"user","content":[{"type":"text","text":%q}]}}`+"\n"+
		`{"type":"assistant","uuid":"a1","timestamp":%q,"message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`+"\n", ts, prompt, ts)
	p := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(p, []byte(body+strings.Repeat(" ", 4096)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// writeThread writes Codex thread id's rollout in ~/.codex: its session_meta in cwd, and first as its first message
// when not empty.
func writeThread(t *testing.T, home, id, cwd, first string) {
	t.Helper()
	day := time.Now()
	dir := mkdir(t, filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	meta, _ := json.Marshal(map[string]any{"timestamp": now, "type": "session_meta", "payload": map[string]any{"id": id, "cwd": cwd,
		"originator": "codex-tui", "source": "cli"}})
	lines := string(meta) + "\n"
	if first != "" {
		user, _ := json.Marshal(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed",
			"item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": first}}}}})
		lines += string(user) + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-11-12T10-00-00-"+id+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	clearRolloutCache(filepath.Join(home, ".codex")) // a look before the file is cached for 5 s (writeWaitRollout)
}

// switchedThread is the Codex thread a switch to Codex starts.
const switchedThread = "01a19a00-0000-7000-8000-000000005054"
