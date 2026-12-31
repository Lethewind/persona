package sessioncache

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// A row records once whether compat.ProjectJSON changes it, and the whole list goes to older apps unprojected when no
// row would change: the list's own members are never projected, so that is exactly when projecting the list changes
// nothing. One row of each kind ProjectJSON renames, and rows that only look like them.
func TestWholeListProjectedByRows(t *testing.T) {
	plain := `{"session_id":"s0","started_by_persona":true,"title":"persona-visor","last_text":"see persona://x"}`
	for _, tc := range []struct {
		name, row string
		projects  bool
	}{
		{"persona- in a name it renames", `{"session_id":"s1","persona_id":"persona-blob"}`, true},
		{"tool_name", `{"session_id":"s1","interaction":{"tool_name":"ask_persona"}}`, false},
		{"look", `{"session_id":"s1","look":"persona-visor"}`, true},
		{"a look's id", `{"session_id":"s1","subagents":[{"id":"persona-pixel","type":"look"}]}`, true},
		{"persona:// link", `{"session_id":"s1","work":{"link":{"url":"persona://pair?code=1"}}}`, true},
		{"context tag in text", `{"session_id":"s1","text":"<persona-context id=\"a\">x</persona-context>"}`, true},
		{"target_kind", `{"session_id":"s1","target_kind":"persona"}`, false},
		{"persona- in other text", `{"session_id":"s1","text":"persona-tool","tool_name":"Bash"}`, false},
		{"a look's name elsewhere", `{"session_id":"s1","subagents":[{"id":"persona-pixel","type":"agent"}]}`, false},
		{"no persona at all", `{"session_id":"s1","title":"build"}`, false},
	} {
		list := []SentRow{{ID: "s0", Raw: json.RawMessage(plain)}, {ID: "s1", Raw: json.RawMessage(tc.row)}}
		for i := range list {
			list[i].AsIs = !compat.Projects(list[i].Raw)
		}
		for _, machine := range []string{"box", "persona-box"} {
			full := SessionsMessage(machine, list)
			projected := compat.ProjectJSON(full, false)
			if changed := !bytes.Equal(projected, full); changed != !AllAsIs(list) || changed != tc.projects {
				t.Errorf("%s on %s: the list projected %v, its rows %v, want %v\n%s", tc.name, machine, changed, !AllAsIs(list), tc.projects, projected)
			}
		}
	}
}

// The session list as a delta app follows it (#1073): the machine's sessions change at random (added, changed,
// ended, Codex history sessions coming and going) and the app applies the connection snapshot and then every delta
// the hub makes for it. After each one the app's list is the hub's record of it (have), and, Codex history aside, the
// machine's list itself: snapshot + deltas equals the full list.
func TestSessionDeltasConvergeToTheList(t *testing.T) {
	for seed := int64(1); seed <= 60; seed++ {
		rng := rand.New(rand.NewSource(seed))
		var list []proto.Session
		next := 0
		mutate := func() {
			switch r := rng.Intn(100); {
			case r < 30 || len(list) == 0:
				next++
				s := proto.Session{MachineID: "m1", SessionID: fmt.Sprintf("s%d", next), Title: fmt.Sprintf("Task %d", next), Status: "working"}
				if rng.Intn(4) == 0 {
					s.SourceKind = "codex_history"
				}
				list = append(list, s)
			case r < 70:
				i := rng.Intn(len(list))
				list[i].Status = []string{"working", "blocked", "done", "idle"}[rng.Intn(4)]
				list[i].Rev = int64(rng.Intn(1000))
			case r < 85:
				i := rng.Intn(len(list))
				list = append(list[:i:i], list[i+1:]...)
			default: // a live session ends and is known from its rollout only
				i := rng.Intn(len(list))
				list[i].SourceKind = "codex_history"
			}
		}
		for range rng.Intn(5) {
			mutate()
		}
		// the snapshot on connecting (snapshotSessions)
		shown := ForDelta(EncodeSessions(list), nil)
		have := map[string][]byte{}
		app := map[string]string{}
		for _, s := range shown {
			have[s.ID] = s.Raw
			app[s.ID] = string(s.Raw)
		}
		for step := range 200 {
			mutate()
			var b []byte
			b, have = Delta("m1", EncodeSessions(list), have)
			if b != nil {
				var d struct {
					Type   string            `json:"type"`
					Upsert []json.RawMessage `json:"upsert"`
					Remove []string          `json:"remove"`
				}
				if err := json.Unmarshal(b, &d); err != nil || d.Type != "sessions_delta" {
					t.Fatalf("seed %d step %d: %s %v", seed, step, b, err)
				}
				for _, raw := range d.Upsert {
					var s proto.Session
					_ = json.Unmarshal(raw, &s)
					app[s.SessionID] = string(raw)
				}
				for _, id := range d.Remove {
					delete(app, id)
				}
			}
			if len(app) != len(have) {
				t.Fatalf("seed %d step %d: the app has %d sessions, the hub's record of it %d", seed, step, len(app), len(have))
			}
			for id, raw := range have {
				if app[id] != string(raw) {
					t.Fatalf("seed %d step %d: session %s differs from the hub's record", seed, step, id)
				}
			}
			for _, s := range EncodeSessions(list) {
				if got, ok := app[s.ID]; (ok || !s.History) && got != string(s.Raw) {
					t.Fatalf("seed %d step %d: session %s is %q on the app, %q on the machine", seed, step, s.ID, got, s.Raw)
				}
			}
		}
	}
}

func TestHubSessionContextBreakdownPreservedInPush(t *testing.T) {
	now := time.Date(2026, 11, 21, 14, 0, 0, 0, time.UTC)
	bd := &proto.ContextBreakdown{
		Source:               proto.ContextBreakdownEstimated,
		SystemAndRules:       proto.Int(18000),
		Conversation:         proto.Int(4000),
		ToolOutputs:          proto.Int(3000),
		Free:                 proto.Int(175000),
		AutoCompactThreshold: proto.Int(167000),
	}
	s := proto.Session{
		MachineID:     "m1",
		SessionID:     "s1",
		Title:         "Session with breakdown",
		Cwd:           "/work",
		Status:        proto.StatusIdle,
		State:         proto.StateIdle,
		ContextTokens: 25000,
		ContextWindow: 200000,
		UpdatedAt:     now,
	}
	s.SetContextBreakdown(bd)

	// Full push encoding via EncodeSessions -> appendSession.
	encoded := EncodeSessions([]proto.Session{s})
	if len(encoded) != 1 {
		t.Fatalf("expected 1 encoded session, got %d", len(encoded))
	}
	for _, want := range []string{
		`"context_breakdown":{`,
		`"source":"estimated"`,
		`"system_and_rules":18000`,
		`"conversation":4000`,
		`"tool_outputs":3000`,
		`"free":175000`,
		`"auto_compact_threshold":167000`,
	} {
		if !strings.Contains(string(encoded[0].Raw), want) {
			t.Fatalf("encoded push row missing %s: %s", want, encoded[0].Raw)
		}
	}
	if strings.Contains(string(encoded[0].Raw), `"tools_and_mcp"`) {
		t.Fatalf("unavailable tools_and_mcp must stay omitted: %s", encoded[0].Raw)
	}
}
