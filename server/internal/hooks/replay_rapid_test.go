package hooks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

// TestRapidReplayDedupOrder models the replay pass against an independent
// oracle: the first occurrence of each spool id wins (a stale first occurrence
// suppresses later duplicates), fresh first occurrences are handed over in
// file order, and entries past SpoolMaxAge are dropped. No time.Sleep.
func TestRapidReplayDedupOrder(tt *testing.T) {
	rapid.Check(tt, func(t *rapid.T) {
		sp := OpenSpool(filepath.Join(tt.TempDir(), SpoolFile))
		type item struct {
			id    string
			fresh bool
			first bool
		}
		var items []item
		firstSeen := map[string]bool{}
		n := rapid.IntRange(1, 40).Draw(t, "entries")
		now := time.Now()
		for i := 0; i < n; i++ {
			id := rapid.SampledFrom([]string{"a", "b", "c", "d"}).Draw(t, "id")
			// Stay clear of the strict SpoolMaxAge boundary: 0..23 h fresh,
			// 25..26 h stale.
			fresh := rapid.Bool().Draw(t, "fresh")
			var age time.Duration
			if fresh {
				age = time.Duration(rapid.IntRange(0, 23).Draw(t, "ageH")) * time.Hour
			} else {
				age = time.Duration(rapid.IntRange(25, 26).Draw(t, "ageH")) * time.Hour
			}
			at := now.Add(-age)
			in := hookwire.Input{SessionID: "00000000-0000-4000-8000-000000000001", HookEventName: "UserPromptSubmit"}
			raw, _ := json.Marshal(in)
			req := nodeclient.Request{Kind: "hook", Input: raw}
			if _, err := sp.Add(NewEntry(id, at, "hook", req)); err != nil {
				t.Fatal(err)
			}
			first := !firstSeen[id]
			if first {
				firstSeen[id] = true
			}
			items = append(items, item{id: id, fresh: fresh, first: first})
		}

		var wantOrder []string
		for _, it := range items {
			if it.first && it.fresh {
				wantOrder = append(wantOrder, it.id)
			}
		}

		var sent []string
		r := Replay{
			ahead:     &ReplayAhead{},
			questions: &Questions{},
			ownPane:   func(s string) string { return s },
			observe:   func(nodeclient.Request, hookwire.Input, time.Time) (string, bool) { return "", true },
			send: func(e event) error {
				sent = append(sent, e.SpoolID)
				return nil
			},
			logf: func(string, ...any) {},
		}
		ready := make(chan struct{})
		close(ready)
		replayed := make(chan struct{})
		r.Run(context.Background(), sp, replayed, ready, nil)
		<-replayed

		if len(sent) != len(wantOrder) {
			t.Fatalf("sent %v want %v", sent, wantOrder)
		}
		for i, id := range wantOrder {
			if sent[i] != id {
				t.Fatalf("order at %d: got %v want %v (full sent %v)", i, sent[i], wantOrder, sent)
			}
		}
		if left := sp.Load(); len(left) != 0 {
			t.Fatalf("spool not drained: %d entries left", len(left))
		}
	})
}

// TestRapidReplayAheadState models the ahead-book state machine: Note records
// a live hook's valid session/pane until finish freezes the book; Behind and
// PaneTaken answer the recorded sets.
func TestRapidReplayAheadState(tt *testing.T) {
	rapid.Check(tt, func(t *rapid.T) {
		a := &ReplayAhead{}
		sids := []string{
			"00000000-0000-4000-8000-000000000001",
			"00000000-0000-4000-8000-000000000002",
		}
		wantSessions := map[string]bool{}
		wantPanes := map[string]bool{}
		finished := false
		for step := 0; step < rapid.IntRange(1, 60).Draw(t, "steps"); step++ {
			sid := rapid.SampledFrom(sids).Draw(t, "sid")
			pane := rapid.SampledFrom([]string{"p1", "p2", ""}).Draw(t, "pane")
			switch rapid.IntRange(0, 2).Draw(t, "op") {
			case 0:
				in := hookwire.Input{SessionID: wireids.SessionID(sid)}
				raw, _ := json.Marshal(in)
				req := nodeclient.Request{Input: raw, Pane: pane}
				a.Note(req)
				if !finished {
					wantSessions[sid] = true
					if pane != "" {
						wantPanes[pane] = true
					}
				}
			case 1:
				in := hookwire.Input{SessionID: wireids.SessionID(sid)}
				raw, _ := json.Marshal(in)
				e := spoolEntry{Request: nodeclient.Request{Input: raw}}
				if got := a.Behind(e); got != wantSessions[sid] {
					t.Fatalf("Behind(%s)=%v want %v (finished=%v)", sid, got, wantSessions[sid], finished)
				}
				if pane != "" {
					if got := a.PaneTaken(pane); got != wantPanes[pane] {
						t.Fatalf("PaneTaken(%s)=%v want %v", pane, got, wantPanes[pane])
					}
				}
			default:
				if !finished {
					a.finish()
					finished = true
					wantSessions, wantPanes = map[string]bool{}, map[string]bool{}
				}
			}
		}
	})
}
