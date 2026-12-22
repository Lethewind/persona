package store

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestStateV043CompatibilityAndDirtyRecordingsPersistence(t *testing.T) {
	legacyStateJSON := `{
		"version": 2,
		"installed": "2026-10-01T00:00:00Z",
		"done": {},
		"items": {},
		"rejections": [],
		"digests": {},
		"triage": {},
		"proposals": [],
		"applied": [],
		"runs": [],
		"usage": [],
		"graph": {},
		"funnel": {},
		"samples": {},
		"next_proposal": 1,
		"next_applied": 1,
		"entries": {
			"i-0123456789": {
				"id": "i-0123456789",
				"facet": "interaction",
				"grain": "class",
				"text": "先擦净果篮再装苹果",
				"impact": {"moment": "every_turn", "action": "wipe baskets before packing"},
				"evidence": [{"source": "S1", "ref": "chats/persona-main", "day": "2026-11-28", "who": "self", "role": "user", "quote": "先擦果篮"}],
				"first": "2026-11-28",
				"last": "2026-11-28",
				"count": 2,
				"status": "stable",
				"origin": "behavior",
				"updated": "2026-11-28T10:00:00Z"
			}
		},
		"contacts": {
			"person:p1": {
				"person": "person:p1",
				"name": "Kappa",
				"ties": {"dm": 4},
				"score": 12,
				"first": "2026-11-01",
				"last": "2026-11-28"
			}
		},
		"cursors": {
			"S11/rec-001": "1|1|sum-a"
		}
	}`

	// Direct unmarshal without Open must stay backward compatible and keep nil zero value safe.
	var rawState State
	if err := json.Unmarshal([]byte(legacyStateJSON), &rawState); err != nil {
		t.Fatalf("direct unmarshal legacy 0.4.3 State: %v", err)
	}
	if rawState.DirtyRecordings != nil {
		t.Errorf("expected nil DirtyRecordings on direct legacy unmarshal, got %v", rawState.DirtyRecordings)
	}
	if len(rawState.Entries) != 1 || len(rawState.Contacts) != 1 || rawState.Cursors["S11/rec-001"] != "1|1|sum-a" {
		t.Fatalf("unexpected decoded legacy State: entries=%d contacts=%d cursors=%v", len(rawState.Entries), len(rawState.Contacts), rawState.Cursors)
	}
	if got := entry.ClockOf(rawState.Entries["i-0123456789"]); got != entry.ClockGuardrail {
		t.Errorf("legacy interaction entry ClockOf = %q, want %q", got, entry.ClockGuardrail)
	}

	// Open from disk must initialize DirtyRecordings cleanly and omit it on Save when empty.
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	if err := os.WriteFile(statePath, []byte(legacyStateJSON), 0o600); err != nil {
		t.Fatalf("write legacy state.json: %v", err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open legacy state.json: %v", err)
	}
	if st.S.DirtyRecordings == nil || len(st.S.DirtyRecordings) != 0 {
		t.Fatalf("expected initialized empty DirtyRecordings, got %#v", st.S.DirtyRecordings)
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save empty DirtyRecordings: %v", err)
	}
	savedEmpty, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read saved state.json: %v", err)
	}
	if strings.Contains(string(savedEmpty), "\"dirty_recordings\"") {
		t.Errorf("empty DirtyRecordings must be omitted from JSON: %s", savedEmpty)
	}

	// DirtyRecordings must persist across Save and subsequent Open (restart safety).
	st.S.DirtyRecordings["rec-001"] = "2026-11-30T10:15:00Z|kb.changed"
	st.S.DirtyRecordings["rec-002"] = "2026-11-30T10:16:00Z|minutes_updated"
	if err := st.Save(); err != nil {
		t.Fatalf("Save populated DirtyRecordings: %v", err)
	}

	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen state.json: %v", err)
	}
	if got := reopened.S.DirtyRecordings["rec-001"]; got != "2026-11-30T10:15:00Z|kb.changed" {
		t.Errorf("rec-001 dirty marker = %q", got)
	}
	if got := reopened.S.DirtyRecordings["rec-002"]; got != "2026-11-30T10:16:00Z|minutes_updated" {
		t.Errorf("rec-002 dirty marker = %q", got)
	}
}

func TestSeenSessionV05DiagnosticsPersistenceAndCompat(t *testing.T) {
	legacyJSON := `{"title":"work","agent":"claude","last":"2026-11-28","updated":"2026-11-28T10:00:00Z"}`
	var legacy SeenSession
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatalf("unmarshal legacy SeenSession: %v", err)
	}
	if legacy.HasReadIssue() || legacy.SessionClass != "" || legacy.ReadErr != "" || legacy.Truncated {
		t.Fatalf("legacy SeenSession unexpected fields: %+v", legacy)
	}
	b, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	for _, omitted := range []string{"session_class", "read_err", "read_err_at", "items_read", "truncated", "empty_reason"} {
		if strings.Contains(string(b), `"`+omitted+`"`) {
			t.Errorf("zero v0.5 field %q should be omitted from JSON: %s", omitted, b)
		}
	}

	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.SeenSessions = map[string]*SeenSession{
		"m1/s-err": {
			Title:        "failed-session",
			Agent:        "codex",
			Last:         "2026-11-29",
			SessionClass: entry.SessionCodingAgent,
			ReadErr:      "hub 504: timeout",
			ReadErrAt:    "2026-11-29T12:00:00Z",
		},
		"m1/s-trunc": {
			Title:        "long-session",
			Agent:        "dsh",
			Last:         "2026-11-29",
			First:        "2026-03-14",
			SessionClass: entry.SessionDirectHuman,
			ItemsRead:    943,
			Truncated:    true,
		},
		"m1/s-empty": {
			Title:       "archived-empty",
			Last:        "2026-11-29",
			EmptyReason: "archived_empty",
		},
	}
	st.S.DirtyRecordings["rec-keep"] = "2026-11-30T10:00:00Z"
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s := reopened.S.SeenSessions["m1/s-err"]; s == nil || !s.HasReadIssue() || s.ReadErr != "hub 504: timeout" || s.SessionClass != entry.SessionCodingAgent {
		t.Fatalf("reopened s-err: %+v", s)
	}
	if s := reopened.S.SeenSessions["m1/s-trunc"]; s == nil || !s.HasReadIssue() || !s.Truncated || s.ItemsRead != 943 || s.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("reopened s-trunc: %+v", s)
	}
	if s := reopened.S.SeenSessions["m1/s-empty"]; s == nil || !s.HasReadIssue() || s.EmptyReason != "archived_empty" {
		t.Fatalf("reopened s-empty: %+v", s)
	}
	if reopened.S.DirtyRecordings["rec-keep"] != "2026-11-30T10:00:00Z" {
		t.Fatalf("DirtyRecordings lost after SeenSession update: %v", reopened.S.DirtyRecordings)
	}
}
