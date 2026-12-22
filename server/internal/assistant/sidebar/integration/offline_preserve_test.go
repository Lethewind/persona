package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type preserveHub struct {
	*hub
	tellMu sync.Mutex
	told   map[string][]proto.Session
}

func (h *preserveHub) Tell(event string, payload any) error {
	if event == assistantwire.EventFleetSessions {
		raw, err := json.Marshal(payload)
		if err == nil {
			var fs assistantwire.FleetSessions
			if json.Unmarshal(raw, &fs) == nil {
				h.tellMu.Lock()
				if h.told == nil {
					h.told = map[string][]proto.Session{}
				}
				h.told[string(fs.MachineID)] = fs.Sessions
				h.tellMu.Unlock()
			}
		}
	}
	return h.hub.Tell(event, payload)
}

func (h *preserveHub) published(machine string) []proto.Session {
	h.tellMu.Lock()
	defer h.tellMu.Unlock()
	return h.told[machine]
}

type preserveStore struct {
	*platformtest.MemStore
	mu       sync.Mutex
	spaces   map[string]string
	spaceErr error
	outside  map[string]db.OutsideDirection
	regs     map[string][]db.SpaceConversation
	history  map[[2]string]*db.ConversationHistory
}

func (s *preserveStore) NoteConversationSpaces(_ context.Context, rows []db.ConversationSpace) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spaces == nil {
		s.spaces = map[string]string{}
	}
	for _, r := range rows {
		if cur, ok := s.spaces[r.SessionID]; !ok || cur == "" {
			s.spaces[r.SessionID] = r.Space
		}
	}
	return nil
}

func (s *preserveStore) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.spaceErr != nil {
		return nil, s.spaceErr
	}
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if sp, ok := s.spaces[id]; ok {
			out[id] = sp
		}
	}
	return out, nil
}

func (s *preserveStore) OutsideDirections(context.Context) (map[string]db.OutsideDirection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outside, nil
}

func (s *preserveStore) CreateOutsideDirection(context.Context, string, db.OutsideDirection, map[string]any) error {
	return nil
}

func (s *preserveStore) SpaceConversations(context.Context) ([]db.SpaceConversation, error) {
	return nil, nil
}

func (s *preserveStore) ConversationRegistrations(_ context.Context, id string) ([]db.SpaceConversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.regs[id], nil
}

func (s *preserveStore) ConversationHistory(_ context.Context, machine, id string) (*db.ConversationHistory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.history[[2]string{machine, id}], nil
}

type assistantSnapshotResponse struct {
	Conversations []proto.Session        `json:"conversations"`
	Sidebar       *assistantwire.Sidebar `json:"sidebar"`
}

func getAssistantSnapshot(t *testing.T, svc *assistant.Service, path string) assistantSnapshotResponse {
	t.Helper()
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d body=%s", path, rec.Code, rec.Body.String())
	}
	var out assistantSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v (%s)", path, err, rec.Body.String())
	}
	return out
}

func indexBySessionID(t *testing.T, label string, rows []proto.Session) map[string]proto.Session {
	t.Helper()
	byID := make(map[string]proto.Session, len(rows))
	for _, r := range rows {
		if _, dup := byID[r.SessionID]; dup {
			t.Fatalf("%s contains duplicate session_id %q: %+v", label, r.SessionID, rows)
		}
		byID[r.SessionID] = r
	}
	return byID
}

func TestOfflineRuntimePreservesDirectionsAndPinsAndMergesOnRecovery(t *testing.T) {
	ctx := t.Context()
	baseTime := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	st := &preserveStore{
		MemStore: &platformtest.MemStore{},
		spaces: map[string]string{
			"agy-dir-1":   "",
			"agy-dir-2":   "",
			"agy-pin-1":   "",
			"agy-pin-2":   "",
			"pin-private": "health",
		},
		outside: map[string]db.OutsideDirection{
			"dir-external": {MachineID: "box", SessionID: "outside-agent"},
		},
		regs: map[string][]db.SpaceConversation{
			"agy-pin-1": {{
				MachineID: "box", SessionID: "agy-pin-1", Space: "",
				Title: "Pinned Investigation", Activity: baseTime.Add(20 * time.Minute), Revision: 19,
			}},
		},
		history: map[[2]string]*db.ConversationHistory{
			{"box", "agy-dir-1"}: {MachineID: "box", SessionID: "agy-dir-1", Revision: 44},
		},
	}

	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":      "box",
		"main":            "main",
		"main_machine_id": "box",
		"leaders": []string{
			"claude-dir-online",
			"agy-dir-1",
			"agy-dir-2",
			"dir-external",
			"agy-dir-archived",
			"agy-dir-deleted",
		},
		"pinned_conversations": []map[string]string{
			{"conversation_id": "agy-pin-1", "machine_id": "box"},
			{"conversation_id": "agy-pin-2", "machine_id": "box"},
			{"conversation_id": "agy-pin-live-del", "machine_id": "box"},
			{"conversation_id": "agy-pin-archived", "machine_id": "box"},
			{"conversation_id": "agy-pin-deleted", "machine_id": "box"},
			{"conversation_id": "agy-pin-hidden-seg", "machine_id": "box"},
			{"conversation_id": "pin-private", "machine_id": "box"},
		},
		"pinned_directions_migrated": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.directions", map[string]any{
		"claude-dir-online": map[string]any{"machine_id": "box", "name": "Claude Direction", "by": "user", "at": baseTime},
		"agy-dir-1":         map[string]any{"machine_id": "box", "name": "Kernel Direction", "by": "user", "at": baseTime},
		"agy-dir-2":         map[string]any{"machine_id": "box", "by": "user", "at": baseTime.Add(5 * time.Minute)},
		"dir-external":      map[string]any{"machine_id": "box", "name": "External Direction", "by": "user", "at": baseTime},
		"agy-dir-archived":  map[string]any{"machine_id": "box", "name": "Archived Direction", "by": "user", "at": baseTime},
		"agy-dir-deleted":   map[string]any{"machine_id": "box", "name": "Deleted Direction", "by": "user", "at": baseTime},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.titles", map[string]any{
		"agy-dir-1": map[string]any{"machine_id": "box", "title": "1216 | design | kernel", "by": "auto", "started": baseTime},
		"agy-dir-2": map[string]any{"machine_id": "box", "title": "1216 | design | extensions", "by": "user", "started": baseTime.Add(10 * time.Minute)},
		"agy-pin-2": map[string]any{"machine_id": "box", "title": "1216 | fix | second pin", "by": "user", "started": baseTime.Add(15 * time.Minute)},
	}); err != nil {
		t.Fatal(err)
	}
	st.SetRaw("assistant.archived", []byte(`{
		"agy-dir-archived":{"machine_id":"box","by":"user","at":"2026-12-16T08:00:00Z"},
		"agy-pin-archived":{"machine_id":"box","by":"user","at":"2026-12-16T08:00:00Z"}
	}`))
	st.SetRaw(db.ConversationDeletionsKey, []byte(`{
		"[\"box\",\"agy-dir-deleted\"]":{"machine_id":"box","session_id":"agy-dir-deleted","at":"2026-12-16T08:00:00Z"},
		"[\"box\",\"agy-pin-deleted\"]":{"machine_id":"box","session_id":"agy-pin-deleted","at":"2026-12-16T08:00:00Z"},
		"[\"box\",\"agy-pin-hidden-seg\"]":{"hidden_segment":true,"machine_id":"box","session_id":"agy-pin-hidden-seg","at":"2026-12-16T08:00:00Z"}
	}`))

	asstRow := func(id, agent, status, title string) proto.Session {
		return proto.Session{
			MachineID: "box",
			SessionID: id,
			Cwd:       "/home/me/.persona/assistant",
			Assistant: true,
			Agent:     agent,
			Status:    status,
			Title:     title,
			UpdatedAt: baseTime.Add(time.Hour),
		}
	}

	// Start with agy-pin-live-del live briefly so we can delete it through the real HTTP route and prove
	// that a live-deleted pin stays gone both while the runtime is offline and after it recovers.
	inv := &inventory{
		Devices: devices.New(devices.Options{}),
		rows: map[string][]proto.Session{
			"box": {
				asstRow("main", "claude", proto.StatusIdle, "Persona"),
				asstRow("claude-dir-online", "claude", proto.StatusWorking, "Claude Direction"),
				asstRow("agy-pin-1", "agy", proto.StatusIdle, "Pinned Investigation"),
				asstRow("agy-pin-live-del", "agy", proto.StatusIdle, "Deleted Before Outage"),
			},
		},
	}
	h := &preserveHub{
		hub: &hub{devices: []assistantwire.Device{{ID: "box", Home: "/home/me", Online: true, Reachable: true}}},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     h,
		Devices: inv,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	t.Cleanup(svc.Close)

	delReq := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/api/v1/assistant/conversations/agy-pin-live-del", strings.NewReader(`{"machine_id":"box"}`))
	delRec := httptest.NewRecorder()
	svc.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete live pin before outage: %d %s", delRec.Code, delRec.Body.String())
	}

	// Host machine stays online, while its agy runtime goes offline so only Claude sessions report.
	inv.mu.Lock()
	inv.rows["box"] = []proto.Session{
		asstRow("main", "claude", proto.StatusIdle, "Persona"),
		asstRow("claude-dir-online", "claude", proto.StatusWorking, "Claude Direction"),
	}
	inv.mu.Unlock()

	publish := func(machine string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"machine_id": machine})
		if !svc.FleetEvent(ctx, assistantwire.EventFleetSessionsResync, raw) {
			t.Fatal("fleet resync event not handled")
		}
	}

	// 1. While agy runtime is down: GET /api/v1/assistant preserves all 4 unarchived, non-deleted agy
	//    directions and pins with offline status/state and persisted metadata.
	snap := getAssistantSnapshot(t, svc, "/api/v1/assistant")
	byID := indexBySessionID(t, "offline snapshot", snap.Conversations)
	for _, id := range []string{"main", "claude-dir-online", "agy-dir-1", "agy-dir-2", "agy-pin-1", "agy-pin-2"} {
		if _, ok := byID[id]; !ok {
			t.Fatalf("missing expected conversation %q in offline snapshot: %+v", id, snap.Conversations)
		}
	}
	for _, excluded := range []string{"dir-external", "agy-dir-archived", "agy-dir-deleted", "agy-pin-archived", "agy-pin-deleted", "agy-pin-hidden-seg", "agy-pin-live-del", "pin-private"} {
		if _, ok := byID[excluded]; ok {
			t.Fatalf("excluded conversation %q must not appear in offline snapshot: %+v", excluded, byID[excluded])
		}
	}
	if snap.Sidebar == nil || snap.Sidebar.UnarchivedChatCount != 6 {
		t.Fatalf("sidebar unarchived count = %+v, want 6", snap.Sidebar)
	}
	for _, tc := range []struct {
		id    string
		title string
		rev   int64
	}{
		{"agy-dir-1", "Kernel Direction", 44},
		{"agy-dir-2", "extensions", 0},
		{"agy-pin-1", "Pinned Investigation", 19},
		{"agy-pin-2", "1216 | fix | second pin", 0},
	} {
		row := byID[tc.id]
		if !row.Assistant || row.MachineID != "box" || row.Status != proto.StatusOffline || row.State != proto.StateOffline {
			t.Fatalf("%s offline state mismatch: %+v", tc.id, row)
		}
		if row.Title != tc.title {
			t.Fatalf("%s title = %q, want %q", tc.id, row.Title, tc.title)
		}
		if tc.rev > 0 && row.Rev != tc.rev {
			t.Fatalf("%s rev = %d, want %d", tc.id, row.Rev, tc.rev)
		}
	}
	if byID["claude-dir-online"].Status != proto.StatusWorking {
		t.Fatalf("online direction status changed unexpectedly: %+v", byID["claude-dir-online"])
	}

	// Verify conversations_list tool also sees the preserved offline directions and pins.
	toolRes := svc.Tool(ctx, assistant.ToolCall{
		Name:      "conversations_list",
		MachineID: "box",
		SessionID: "main",
		Arguments: json.RawMessage(`{}`),
	})
	toolOutBytes, _ := json.Marshal(toolRes)
	toolOut := string(toolOutBytes)
	if toolRes.IsError {
		t.Fatalf("conversations_list failed: %s", toolOut)
	}
	for _, id := range []string{"agy-dir-1", "agy-dir-2", "agy-pin-1", "agy-pin-2"} {
		if !strings.Contains(toolOut, id) {
			t.Fatalf("conversations_list omitted offline conversation %q:\n%s", id, toolOut)
		}
	}
	for _, excluded := range []string{"agy-dir-archived", "agy-dir-deleted", "agy-pin-archived", "agy-pin-deleted", "agy-pin-hidden-seg", "agy-pin-live-del", "pin-private"} {
		if strings.Contains(toolOut, excluded) {
			t.Fatalf("conversations_list leaked excluded conversation %q:\n%s", excluded, toolOut)
		}
	}

	// Verify GET /api/v1/assistant?archived=1 does not resurrect deleted or un-listed archived pins/directions.
	withArch := getAssistantSnapshot(t, svc, "/api/v1/assistant?archived=1")
	archByID := indexBySessionID(t, "offline archived snapshot", withArch.Conversations)
	for _, excluded := range []string{"agy-dir-archived", "agy-dir-deleted", "agy-pin-archived", "agy-pin-deleted", "agy-pin-live-del", "dir-external", "pin-private"} {
		if _, ok := archByID[excluded]; ok {
			t.Fatalf("archived/deleted/external %q must not be resurrected under archived=1", excluded)
		}
	}

	// 2. Fleet list publication (fleet.sessions) also preserves the 4 offline rows without reading nodes.
	h.mu.Lock()
	h.reads = 0
	h.mu.Unlock()
	publish("box")
	h.mu.Lock()
	reads := h.reads
	h.mu.Unlock()
	if reads != 0 {
		t.Fatalf("fleet list publication triggered %d hub/node reads, want 0", reads)
	}
	pubByID := indexBySessionID(t, "offline fleet.sessions", h.published("box"))
	for _, id := range []string{"agy-dir-1", "agy-dir-2", "agy-pin-1", "agy-pin-2"} {
		row, ok := pubByID[id]
		if !ok || !row.Assistant || row.Status != proto.StatusOffline || row.State != proto.StateOffline {
			t.Fatalf("fleet.sessions missing offline row for %q: ok=%v row=%+v", id, ok, row)
		}
	}
	for _, excluded := range []string{"agy-dir-archived", "agy-pin-archived", "dir-external", "pin-private"} {
		if _, ok := pubByID[excluded]; ok {
			t.Fatalf("fleet.sessions leaked excluded row %q: %+v", excluded, pubByID[excluded])
		}
	}

	// 3. Archiving an offline pin immediately stops preserving it.
	archReq := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/assistant/conversations/agy-pin-2/archive", nil)
	archRec := httptest.NewRecorder()
	svc.ServeHTTP(archRec, archReq)
	if archRec.Code != http.StatusOK {
		t.Fatalf("archive offline pin: %d %s", archRec.Code, archRec.Body.String())
	}
	afterArch := indexBySessionID(t, "after archiving agy-pin-2", getAssistantSnapshot(t, svc, "/api/v1/assistant").Conversations)
	if _, ok := afterArch["agy-pin-2"]; ok {
		t.Fatalf("archived offline pin agy-pin-2 was resurrected: %+v", afterArch["agy-pin-2"])
	}

	// 4. Runtime recovery: agy comes back and re-reports its live sessions (plus stale archived/deleted rows).
	inv.mu.Lock()
	inv.rows["box"] = []proto.Session{
		asstRow("main", "claude", proto.StatusIdle, "Persona"),
		asstRow("claude-dir-online", "claude", proto.StatusIdle, "Claude Direction"),
		asstRow("agy-dir-1", "agy", proto.StatusWorking, "Live Kernel Direction"),
		asstRow("agy-dir-2", "agy", proto.StatusIdle, "Live Extensions Direction"),
		asstRow("agy-pin-1", "agy", proto.StatusIdle, "Live Pinned Investigation"),
		asstRow("agy-pin-2", "agy", proto.StatusIdle, "Stale Archived Pin"),
		asstRow("agy-pin-live-del", "agy", proto.StatusIdle, "Stale Deleted Pin"),
	}
	inv.mu.Unlock()
	publish("box")

	recoveredSnap := getAssistantSnapshot(t, svc, "/api/v1/assistant")
	recByID := indexBySessionID(t, "recovered snapshot", recoveredSnap.Conversations)
	if len(recByID) != 5 {
		t.Fatalf("recovered snapshot has %d rows, want 5 (main, claude-dir-online, agy-dir-1, agy-dir-2, agy-pin-1): %+v", len(recByID), recoveredSnap.Conversations)
	}
	if recByID["agy-dir-1"].Status != proto.StatusWorking || recByID["agy-dir-1"].Agent != "agy" {
		t.Fatalf("agy-dir-1 did not transition seamlessly to live row: %+v", recByID["agy-dir-1"])
	}
	if recByID["agy-dir-2"].Status != proto.StatusIdle || recByID["agy-dir-2"].Agent != "agy" {
		t.Fatalf("agy-dir-2 did not transition seamlessly to live row: %+v", recByID["agy-dir-2"])
	}
	if recByID["agy-pin-1"].Status != proto.StatusIdle || recByID["agy-pin-1"].Agent != "agy" {
		t.Fatalf("agy-pin-1 did not transition seamlessly to live row: %+v", recByID["agy-pin-1"])
	}
	if _, ok := recByID["agy-pin-live-del"]; ok {
		t.Fatalf("deleted agy-pin-live-del reappeared after recovery")
	}
	if _, ok := recByID["agy-pin-2"]; ok {
		t.Fatalf("archived agy-pin-2 reappeared after recovery")
	}

	pubRecByID := indexBySessionID(t, "recovered fleet.sessions", h.published("box"))
	if pubRecByID["agy-dir-1"].Status != proto.StatusWorking || pubRecByID["agy-dir-2"].Status != proto.StatusIdle || pubRecByID["agy-pin-1"].Status != proto.StatusIdle {
		t.Fatalf("fleet.sessions did not seamlessly merge recovered live rows: dir1=%+v dir2=%+v pin1=%+v", pubRecByID["agy-dir-1"], pubRecByID["agy-dir-2"], pubRecByID["agy-pin-1"])
	}
}

func TestOfflineMachineAndHubProxyPreserveDirectionsAndPins(t *testing.T) {
	ctx := t.Context()
	st := &preserveStore{MemStore: &platformtest.MemStore{}}
	if err := st.PutSetting(ctx, "assistant", map[string]any{
		"machine_id":                 "box",
		"main":                       "main",
		"leaders":                    []string{"remote-dir", "unrecorded-dir"},
		"pinned_conversations":       []map[string]string{{"conversation_id": "remote-pin", "machine_id": "offline-host"}},
		"pinned_directions_migrated": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.directions", map[string]any{
		"remote-dir": map[string]any{"machine_id": "offline-host", "name": "Offline Host Direction", "by": "user"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, "assistant.titles", map[string]any{
		"remote-pin": map[string]any{"machine_id": "offline-host", "title": "Offline Host Pin", "by": "user"},
	}); err != nil {
		t.Fatal(err)
	}

	// Non-fleet (hub-proxy) service where offline-host is not even listed in devices.
	h := &hub{
		devices: []assistantwire.Device{{ID: "box", Home: "/home/me", Online: true, Reachable: true}},
		rows:    []proto.Session{{MachineID: "box", SessionID: "main", Assistant: true, Status: proto.StatusIdle}},
	}
	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     h,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	t.Cleanup(svc.Close)

	snap := getAssistantSnapshot(t, svc, "/api/v1/assistant")
	byID := indexBySessionID(t, "offline-host hub-proxy", snap.Conversations)
	for _, tc := range []struct{ id, title string }{
		{"remote-dir", "Offline Host Direction"},
		{"remote-pin", "Offline Host Pin"},
	} {
		row, ok := byID[tc.id]
		if !ok || row.MachineID != "offline-host" || row.Status != proto.StatusOffline || row.State != proto.StateOffline || row.Title != tc.title {
			t.Fatalf("%s mismatch on offline machine: ok=%v row=%+v", tc.id, ok, row)
		}
	}
	if row, ok := byID["unrecorded-dir"]; !ok || row.Status != proto.StatusOffline || row.State != proto.StateOffline {
		t.Fatalf("active direction without a persisted record was not preserved: ok=%v row=%+v", ok, row)
	}

	// Space-store error fails closed instead of risking cross-space leakage.
	st.mu.Lock()
	st.spaceErr = errors.New("space store unavailable")
	st.mu.Unlock()
	closedSvc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     h,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	t.Cleanup(closedSvc.Close)
	closed := getAssistantSnapshot(t, closedSvc, "/api/v1/assistant")
	closedByID := indexBySessionID(t, "fail-closed space error", closed.Conversations)
	if _, ok := closedByID["remote-dir"]; ok {
		t.Fatalf("remote-dir leaked when space store failed")
	}
	if _, ok := closedByID["remote-pin"]; ok {
		t.Fatalf("remote-pin leaked when space store failed")
	}
}
