package kbsrc

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHubGetRecentCharsForRecordings(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	seen := map[string]*int{}

	toExt, fromHub := io.Pipe()
	fromExt, toHub := io.Pipe()
	got := make(chan *ext.Hub, 1)
	prog := ext.Program{ID: "enkeep-memory", Init: func(_ context.Context, _ *ext.Init, h *ext.Hub) (map[string]any, error) {
		got <- h
		return nil, nil
	}}
	go func() { _ = ext.Serve(ctx, toExt, toHub, prog) }()

	var wmu sync.Mutex
	send := func(fr frameT) {
		b, _ := json.Marshal(fr)
		wmu.Lock()
		defer wmu.Unlock()
		_, _ = fromHub.Write(append(b, '\n'))
	}
	go func() {
		sc := bufio.NewScanner(fromExt)
		sc.Buffer(make([]byte, 1<<16), 1<<24)
		for sc.Scan() {
			var fr frameT
			if json.Unmarshal(sc.Bytes(), &fr) != nil || fr.Method == "" {
				continue
			}
			out := frameT{ID: fr.ID}
			if fr.Method == "kb.get" {
				var p wire.KBGetParams
				_ = json.Unmarshal(fr.Params, &p)
				mu.Lock()
				seen[p.Kind+"/"+p.ID] = p.RecentChars
				mu.Unlock()
				res := map[string]any{
					"detail": map[string]any{
						"kind": p.Kind,
						"id":   p.ID,
						"meta": map[string]any{"id": p.ID},
					},
				}
				out.Result, _ = json.Marshal(res)
			} else {
				out.Error = &ext.Error{Code: "unknown_method", Message: fr.Method}
			}
			send(out)
		}
	}()
	send(frameT{ID: "h1", Method: "initialize", Params: json.RawMessage(`{"protocol":1}`)})
	var hub *ext.Hub
	select {
	case hub = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("extension did not initialize")
	}

	h := Hub{H: hub, Ext: "enkeep-memory"}
	for _, tc := range []struct {
		kind string
		id   string
		want int
	}{
		{"recordings", "rec-001", RecordingRecentChars},
		{"chats", "chat-001", 0},
		{"docs", "doc-001", 0},
		{"meetings", "mtg-001", 0},
		{"events", "evt-001", 0},
		{"people", "person-001", 0},
	} {
		if _, err := h.Get(ctx, tc.kind, tc.id); err != nil {
			t.Fatalf("Get(%s/%s): %v", tc.kind, tc.id, err)
		}
		mu.Lock()
		rc := seen[tc.kind+"/"+tc.id]
		mu.Unlock()
		if rc == nil || *rc != tc.want {
			t.Errorf("%s/%s: recent_chars = %v, want %d", tc.kind, tc.id, rc, tc.want)
		}
	}
}

func TestDecodeMetaSingleFileAndRecordingFields(t *testing.T) {
	docMeta := json.RawMessage(`{
		"id": "doc-001",
		"title": "Architecture Spec",
		"url": "https://docs.example/spec",
		"where": "chat-team-1",
		"at": "2026-11-28T09:30:00Z",
		"note": "Review notes",
		"content": "Detailed section content",
		"signals": ["authored", "mentions"],
		"projects": ["project-apollo"]
	}`)
	dm := DecodeMeta(wire.KBDetail{Kind: "docs", ID: "doc-001", Meta: docMeta})
	if dm.Name != "Architecture Spec" || dm.Title != "Architecture Spec" || dm.URL != "https://docs.example/spec" ||
		dm.Where != "chat-team-1" || dm.Note != "Review notes" || dm.Content != "Detailed section content" ||
		len(dm.Signals) != 2 || len(dm.Projects) != 1 || dm.At.IsZero() {
		t.Fatalf("decoded doc meta mismatch: %+v", dm)
	}

	recMeta := json.RawMessage(`{
		"id": "rec-001",
		"title": "Weekly Sync",
		"started_at": "2026-07-16T10:00:00Z",
		"updated": "2026-11-30T10:10:10Z",
		"revision": 3,
		"minutes_version": 2,
		"source_rev": "3|2|sum-abc|2026-11-30T10:10:10Z",
		"attendees": ["person-a", "person-b"]
	}`)
	rm := DecodeMeta(wire.KBDetail{Kind: "recordings", ID: "rec-001", Meta: recMeta})
	if rm.Name != "Weekly Sync" || rm.Revision != 3 || rm.MinutesVersion != 2 ||
		rm.SourceRev != "3|2|sum-abc|2026-11-30T10:10:10Z" || rm.StartedAt.Format("2006-01-02") != "2026-07-16" ||
		len(rm.Attendees) != 2 {
		t.Fatalf("decoded recording meta mismatch: %+v", rm)
	}
}

func TestDecodeMetaProjectDirs(t *testing.T) {
	projMeta := json.RawMessage(`{
		"id": "orchard-alpha",
		"name": "Orchard Alpha",
		"aliases": ["North Orchard"],
		"dirs": ["node-north:/work/orchard-wt", "/work/shared-shed"]
	}`)
	pm := DecodeMeta(wire.KBDetail{Kind: "projects", ID: "orchard-alpha", Meta: projMeta})
	wantDirs := []string{"node-north:/work/orchard-wt", "/work/shared-shed"}
	if pm.ID != "orchard-alpha" || pm.Name != "Orchard Alpha" || len(pm.Dirs) != len(wantDirs) ||
		pm.Dirs[0] != wantDirs[0] || pm.Dirs[1] != wantDirs[1] {
		t.Fatalf("decoded project dirs mismatch: %+v", pm)
	}
}
