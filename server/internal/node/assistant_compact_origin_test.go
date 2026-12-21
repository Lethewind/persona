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

func TestAssistantCompactOriginRPCAndHistory(t *testing.T) {
	for _, origin := range []string{"auto", "", "manual", "future"} {
		t.Run("origin="+origin, func(t *testing.T) {
			n := assistantNode(t)
			const id = "11111111-2222-3333-4444-555555555555"
			path := filepath.Join(t.TempDir(), "history.jsonl")
			boundary := func(uuid string) string {
				return `{"type":"system","subtype":"compact_boundary","uuid":"` + uuid + `","compactMetadata":{"trigger":"manual","preTokens":180902}}` + "\n"
			}
			writeFile(t, path, boundary("before"))
			n.setPath(id, path)
			n.state.put(id, sessionState{Launcher: "claude"})
			n.processes.Register(id, "", &assistantProc{id: id, agent: "claude", stdin: &stdinBuf{}})
			if _, err := nodeCall(t, n, "assistant.compact", map[string]any{"session_id": id, "compact_origin": origin}); err != nil {
				t.Fatal(err)
			}
			appendBoundary := func(uuid string) {
				t.Helper()
				file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
				if err != nil {
					t.Fatal(err)
				}
				_, err = file.WriteString(boundary(uuid))
				if closeErr := file.Close(); err != nil || closeErr != nil {
					t.Fatalf("append: %v, close: %v", err, closeErr)
				}
			}
			appendBoundary("requested")
			// Completion must bind even when no viewer had the transcript open.
			n.compactionEnded(id, "")
			appendBoundary("later-manual")
			f, err := n.file(id)
			if err != nil {
				t.Fatal(err)
			}
			if err := n.refresh(id, f); err != nil {
				t.Fatal(err)
			}
			items, _, _ := f.Page(0, 100)
			check := func(got []proto.Item) {
				t.Helper()
				if len(got) != 3 {
					t.Fatalf("boundaries=%d", len(got))
				}
				for i, it := range got {
					want := "manual"
					if i == 1 && origin == "auto" {
						want = "auto"
					}
					if it.Compact == nil || it.Compact.Trigger != want || it.Compact.PreTokens != 180902 {
						t.Fatalf("boundary %d: %+v, want trigger %s", i, it.Compact, want)
					}
				}
			}
			check(n.echoed(id, f, items))
			if items[1].Compact.Trigger != "manual" {
				t.Fatal("display changed cached runtime evidence")
			}
			// Persisted node state must retain attribution across restart and stale process snapshots.
			n.state.put(id, sessionState{Launcher: "claude"})
			st, _ := n.state.get(id)
			raw, err := json.Marshal(st)
			if err != nil {
				t.Fatal(err)
			}
			// The hub decodes state.put through its database adapter before state.load.
			// A direct node-only round trip hides adapter fields lost during restart.
			var stored db.NodeSession
			if err := json.Unmarshal(raw, &stored); err != nil {
				t.Fatal(err)
			}
			raw, err = json.Marshal(stored)
			if err != nil {
				t.Fatal(err)
			}
			var restored sessionState
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			restarted := assistantNode(t)
			restarted.state.put(id, restored)
			reopened := transcript.NewFile(path)
			if _, err := reopened.Refresh(); err != nil {
				t.Fatal(err)
			}
			check(restarted.echoed(id, reopened, items))
			replacementPath := filepath.Join(t.TempDir(), "replacement.jsonl")
			writeFile(t, replacementPath, boundary("requested"))
			replacement := transcript.NewFile(replacementPath)
			if _, err := replacement.Refresh(); err != nil {
				t.Fatal(err)
			}
			replacementItems, _, _ := replacement.Page(0, 10)
			if got := restarted.echoed(id, replacement, replacementItems); got[0].Compact.Trigger != "manual" {
				t.Fatal("a replaced history inherited automatic attribution")
			}
			// A single-item historical read uses the same exact boundary binding.
			one := restarted.echoed(id, f, items[1:2])
			want := "manual"
			if origin == "auto" {
				want = "auto"
			}
			if one[0].Compact.Trigger != want {
				t.Fatalf("single item: %+v", one[0].Compact)
			}
		})
	}
}

func TestFailedAutomaticCompactDoesNotClaimLaterManualBoundary(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	n.state.put(id, sessionState{AutomaticCompacts: []automaticCompact{{AfterSeq: 1}}, Compaction: &proto.Compaction{State: proto.CompactionRunning}})
	n.compactionEnded(id, "interrupted")
	items := []proto.Item{{ID: "later", Seq: 2, Compact: &proto.Compact{Trigger: "manual"}}}
	if got := n.echoed(id, nil, items); got[0].Compact.Trigger != "manual" {
		t.Fatal("failed automatic request claimed manual command")
	}
	st, _ := n.state.get(id)
	if len(st.AutomaticCompacts) != 0 {
		t.Fatal("failed request retained pending attribution")
	}
}
