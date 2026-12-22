package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The streamed decode of state.json gives what json.Unmarshal gives: every field, the two large maps element by
// element (null elements and a null map included), unknown keys skipped, a key in another case matched, a repeated
// key decoded again.
func TestDecodeStateStreamMatchesUnmarshal(t *testing.T) {
	docs := []string{
		`{"version":4,"installed":"2026-11-01T00:00:00Z","rejections":[{"day":"2026-11-02","claim":"synthetic"}],
		  "entries":{"e-1":{"id":"e-1","facet":"judgement","grain":"action","status":"stable","text":"synthetic one","evidence":[{"src":"S1","ref":"chats/team-alpha","day":"2026-11-02","n":3}]},
		             "e-2":null,"e-3":{"id":"e-3","text":"synthetic three","evidence":null}},
		  "digests":{"chats/team-alpha@2026-11-02":{"chat":"chats/team-alpha","day":"2026-11-02","points":null,"items":["i-1"],"key":"k"}},
		  "unknown_field":{"nested":[1,2,{"x":null}]},"Active_Days":["2026-11-02"],"next_proposal":7,
		  "graph":null,"contacts":{"person:p1":{"person":"person:p1"}},"entries":{"e-4":{"id":"e-4","text":"synthetic four"}}}`,
		`{"entries":null,"digests":{}}`,
		`null`,
	}
	for i, doc := range docs {
		var want State
		if err := json.Unmarshal([]byte(doc), &want); err != nil {
			t.Fatalf("doc %d: unmarshal: %v", i, err)
		}
		var got State
		if err := decodeStateStream(bytes.NewReader([]byte(doc)), &got); err != nil {
			t.Fatalf("doc %d: stream: %v", i, err)
		}
		wb, _ := json.Marshal(&want)
		gb, _ := json.Marshal(&got)
		if !bytes.Equal(wb, gb) {
			t.Fatalf("doc %d:\n got %s\nwant %s", i, gb, wb)
		}
		if (want.Entries == nil) != (got.Entries == nil) || (want.Digests == nil) != (got.Digests == nil) {
			t.Fatalf("doc %d: nil maps differ", i)
		}
	}
	var bad State
	if err := decodeStateStream(bytes.NewReader([]byte(`{"entries":{"e-1":{"id":`)), &bad); err == nil {
		t.Fatal("a truncated document decoded")
	}
}

// TestStateResidualTriggersLoadSaveRoundtrip verifies legacy state compatibility:
// a state.json snapshot carrying a residual "triggers" key on entries loads cleanly through both
// decodeStateStream and Store.Open, preserves every other field with 0 loss on Store.Save, and drops "triggers".
func TestStateResidualTriggersLoadSaveRoundtrip(t *testing.T) {
	dir := t.TempDir()
	cleanDoc := `{"version":4,"installed":"2026-11-01T00:00:00Z","entries":{"j-res-1":{"id":"j-res-1","facet":"workflow","grain":"class","status":"stable","text":"Check tidal buoy battery voltage before departure","count":4,"first":"2026-10-10","last":"2026-11-20","tagged":true,"scopes":[{"kind":"project","name":"tidal-buoy"}],"evidence":[{"src":"S1","ref":"chats/buoy-1","day":"2026-11-20","quote":"check battery first","n":2}]}},"digests":{},"active_days":["2026-11-20"]}`
	legacyDoc := `{"version":4,"installed":"2026-11-01T00:00:00Z","entries":{"j-res-1":{"id":"j-res-1","facet":"workflow","grain":"class","status":"stable","text":"Check tidal buoy battery voltage before departure","count":4,"first":"2026-10-10","last":"2026-11-20","tagged":true,"scopes":[{"kind":"project","name":"tidal-buoy"}],"evidence":[{"src":"S1","ref":"chats/buoy-1","day":"2026-11-20","quote":"check battery first","n":2}],"triggers":{"v":1,"priority":800,"basis":"legacy-basis","source":"model","clauses":[{"all":["battery","departure"]}]}}},"digests":{},"active_days":["2026-11-20"]}`

	// 1. Stream decoder matches encoding/json and ignores residual "triggers" with 0 loss.
	var wantState, gotState State
	if err := json.Unmarshal([]byte(cleanDoc), &wantState); err != nil {
		t.Fatalf("unmarshal clean state: %v", err)
	}
	if err := decodeStateStream(bytes.NewReader([]byte(legacyDoc)), &gotState); err != nil {
		t.Fatalf("decodeStateStream on legacy doc with triggers failed: %v", err)
	}
	wb, _ := json.Marshal(&wantState)
	gb, _ := json.Marshal(&gotState)
	if !bytes.Equal(wb, gb) {
		t.Fatalf("stream decode roundtrip loss:\ngot:  %s\nwant: %s", gb, wb)
	}

	// 2. Full Store.Open + Store.Save + reopen roundtrip.
	stateFile := filepath.Join(dir, "state.json")
	if err := os.WriteFile(stateFile, []byte(legacyDoc), 0o600); err != nil {
		t.Fatalf("write legacy state.json: %v", err)
	}
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open(legacy state with triggers): %v", err)
	}
	if err := st.Save(); err != nil {
		t.Fatalf("Save after Open: %v", err)
	}
	savedRaw, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read saved state.json: %v", err)
	}
	if strings.Contains(string(savedRaw), `"triggers"`) {
		t.Fatalf("saved state.json must omit residual triggers key: %s", savedRaw)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("reopen saved state.json: %v", err)
	}
	e := reopened.S.Entries["j-res-1"]
	if e == nil || e.Text != "Check tidal buoy battery voltage before departure" || e.Count != 4 || !e.Tagged || len(e.Scopes) != 1 || e.Scopes[0].Name != "tidal-buoy" || len(e.Evidence) != 1 {
		t.Fatalf("reopened entry lost fields after roundtrip: %+v", e)
	}
}
