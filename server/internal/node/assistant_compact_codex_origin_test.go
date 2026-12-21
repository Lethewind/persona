//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestCodexAutomaticCompactOriginSurvivesReload(t *testing.T) {
	for _, tc := range []struct {
		name, origin string
		failed       bool
	}{
		{"automatic", "auto", false},
		{"manual", "manual", false},
		{"older_request", "", false},
		{"unknown_origin", "future", false},
		{"failed_automatic", "auto", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			const id = "11111111-2222-3333-4444-555555555555"
			path := filepath.Join(t.TempDir(), "rollout.jsonl")
			boundary := func(name string) string {
				return `{"timestamp":"2026-01-01T00:00:04Z","type":"compacted","payload":{"message":""}}` + "\n" +
					`{"timestamp":"2026-01-01T00:00:04Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"ContextCompaction","id":"` + name + `"}}}` + "\n"
			}
			writeFile(t, path, `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"`+id+`","cwd":"/example"}}`+"\n"+boundary("before"))
			n.setPath(id, path)
			n.state.put(id, sessionState{Launcher: "codex"})
			appendLine := func(s string) {
				t.Helper()
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = f.WriteString(s)
				closeErr := f.Close()
				if err != nil || closeErr != nil {
					t.Fatalf("append=%v close=%v", err, closeErr)
				}
			}
			if tc.origin == "auto" {
				n.beginAutomaticCompact(id)
			}
			// The same words in a user message must not consume the pending automatic binding.
			text, _ := json.Marshal(transcript.CompactedNotice)
			appendLine(`{"timestamp":"2026-01-01T00:00:03Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"quoted","content":[{"type":"text","text":` + string(text) + `}]}}}` + "\n")
			if tc.failed {
				n.compactionEnded(id, "interrupted")
			}
			appendLine(boundary("requested"))
			if !tc.failed {
				n.compactionEnded(id, "")
			}
			appendLine(boundary("later-manual"))
			f, err := n.file(id)
			if err != nil {
				t.Fatal(err)
			}
			if err = n.refresh(id, f); err != nil {
				t.Fatal(err)
			}
			items, _, _ := f.Page(0, 100)
			if len(items) != 4 {
				t.Fatalf("parsed items=%d, want 4", len(items))
			}
			for _, it := range items {
				if it.Compact != nil {
					t.Fatal("fixture must exercise untyped native Codex notices")
				}
			}
			check := func(got []proto.Item) {
				t.Helper()
				for i, it := range got {
					wantAuto := i == 2 && tc.origin == "auto" && !tc.failed
					if wantAuto {
						if it.Compact == nil || it.Compact.Trigger != "auto" {
							t.Fatalf("Codex automatic boundary has no automatic origin: %+v", it.Compact)
						}
					} else if it.Compact != nil {
						t.Fatalf("unattributed boundary/user message %d gained origin: %+v", i, it.Compact)
					}
				}
			}
			check(n.echoed(id, f, items))
			for _, it := range items {
				if it.Compact != nil {
					t.Fatal("projection mutated the native transcript cache")
				}
			}
			state, _ := n.state.get(id)
			if tc.origin == "auto" && !tc.failed {
				if len(state.AutomaticCompacts) != 1 || state.AutomaticCompacts[0].Boundary != items[2].ID {
					t.Fatalf("lost exact binding: %+v", state.AutomaticCompacts)
				}
			} else if len(state.AutomaticCompacts) != 0 {
				t.Fatalf("unexpected automatic provenance: %+v", state.AutomaticCompacts)
			}
			// Include the real database JSON adapter in the restart boundary.
			raw, _ := json.Marshal(state)
			var stored db.NodeSession
			if err = json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			raw, _ = json.Marshal(stored)
			var restored sessionState
			if err = json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			restarted := assistantNode(t)
			restarted.state.put(id, restored)
			reopened := transcript.NewFile(path)
			if _, err = reopened.Refresh(); err != nil {
				t.Fatal(err)
			}
			check(restarted.echoed(id, reopened, items))
			one := restarted.echoed(id, reopened, items[2:3])
			if tc.origin == "auto" && !tc.failed && (one[0].Compact == nil || one[0].Compact.Trigger != "auto") {
				t.Fatal("single-item history read lost automatic origin")
			}
			replacementPath := filepath.Join(t.TempDir(), "replacement.jsonl")
			writeFile(t, replacementPath, `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"`+id+`","cwd":"/example"}}`+"\n"+boundary("requested"))
			replacement := transcript.NewFile(replacementPath)
			if _, err = replacement.Refresh(); err != nil {
				t.Fatal(err)
			}
			other, _, _ := replacement.Page(0, 10)
			for _, it := range restarted.echoed(id, replacement, other) {
				if it.Compact != nil {
					t.Fatal("a replacement rollout inherited automatic attribution")
				}
			}
		})
	}
}
