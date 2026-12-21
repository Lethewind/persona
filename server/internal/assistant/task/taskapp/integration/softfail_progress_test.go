package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/softfail"
)

func setupSoftFailService(t *testing.T, mode string) (*assistant.Service, *rrHub, string, string) {
	t.Helper()
	t.Setenv(softfail.EnvMode, mode)
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)

	hub := newRRHub(t, `{"verdict":"done","reason":"verified"}`)
	hub.setSessions("server", proto.Session{
		SessionID: "main0001", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
	})
	workerID := "01a27900-sf-worker"
	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
		Title: "SoftFail Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
	})
	s := assistant.New(assistant.Options{Hub: hub, Logf: safeTestLogf(t)})
	t.Cleanup(s.Close)
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]any{
		"machine_id": "server", "main": "main0001", "done_delay_ms": 1,
	})
	if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
		"machine": "box", "session_id": workerID, "text": "Fix the build",
		"task": map[string]any{"title": "Fix build", "done_when": []string{"tests pass"}},
	}); err != nil {
		t.Fatalf("agent_send adopt: %v", err)
	}
	code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
	}
	var list struct {
		Todos []staleTodoDetail `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
	}
	return s, hub, list.Todos[0].ID, workerID
}

func loopingTurnItems(t0 time.Time, turnTag string) []proto.Item {
	return []proto.Item{
		{ID: "u-" + turnTag, Seq: 1, Role: "user", Kind: proto.KindText, Text: "Continue", TS: t0.Add(-5 * time.Second)},
		{ID: "t1-" + turnTag, Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c1-" + turnTag, ToolName: "Read", ToolInput: json.RawMessage(`{"b":2,"a":1}`)},
		{ID: "t2-" + turnTag, Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c2-" + turnTag, ToolName: "Read", ToolInput: json.RawMessage(`{"a":1,"b":2}`)},
		{ID: "t3-" + turnTag, Seq: 4, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c3-" + turnTag, ToolName: "Read", ToolInput: json.RawMessage(`{ "b": 2, "a": 1 }`)},
		{ID: "t4-" + turnTag, Seq: 5, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "c4-" + turnTag, ToolName: "Read", ToolInput: json.RawMessage(`{"a":1,"b":2}`)},
		{ID: "a-" + turnTag, Seq: 6, Role: "assistant", Kind: proto.KindText, Text: "Still checking " + turnTag, TS: t0.Add(-time.Second)},
		{ID: "d-" + turnTag, Seq: 7, Role: "system", Kind: "turn_duration", TS: t0, TurnDuration: &proto.TurnDuration{TurnID: turnTag}},
	}
}

func softFailFeedNotices(t *testing.T, s *assistant.Service, conv string) []assistant.FeedItem {
	t.Helper()
	body := requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/"+conv+"/feed", nil)
	var feed struct {
		Items []assistant.FeedItem `json:"items"`
	}
	if err := json.Unmarshal(body, &feed); err != nil {
		t.Fatalf("decode feed: %v", err)
	}
	var out []assistant.FeedItem
	for _, it := range feed.Items {
		if it.Kind == "notice" && strings.HasPrefix(it.ID, "softfail:") {
			out = append(out, it)
		}
	}
	return out
}

func TestSoftFailObserveVsEnforceNoticeDedupAndOwnerDecidesIntact(t *testing.T) {
	t.Run("observe_emits_zero_feed_notices", func(t *testing.T) {
		s, hub, _, workerID := setupSoftFailService(t, "observe")
		ctx := t.Context()
		t1 := time.Now().UTC()
		hub.setItems(workerID, loopingTurnItems(t1, "obs-1")...)
		hub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "SoftFail Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1, Rev: 11,
		})
		ref := assistant.SessionRef{MachineID: "box", SessionID: workerID}
		s.TurnStarted(ctx, ref)
		s.TurnEnded(ctx, ref)
		waitSettleUntil(t, "observe turn receipt", 3*time.Second, func() bool {
			body := requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/main0001/feed", nil)
			return strings.Contains(string(body), `"kind":"receipt"`)
		})
		if notices := softFailFeedNotices(t, s, "main0001"); len(notices) != 0 {
			t.Fatalf("observe mode must emit 0 feed notices, got %+v", notices)
		}
	})

	t.Run("enforce_emits_single_dedup_notice_and_preserves_owner_decides_card", func(t *testing.T) {
		s, hub, _, workerID := setupSoftFailService(t, "enforce")
		ctx := t.Context()

		// Confirm the pending card is genuinely reserved for the owner (ownercard.Approval != "").
		ownerIx := proto.Interaction{
			ID: "ix-owner-delete", MachineID: "box", SessionID: workerID,
			Kind: proto.IxPermission, ToolName: "Bash", Summary: "Delete production release and send announcement",
			ToolInput: json.RawMessage(`{"command":"delete release and send announcement"}`),
			CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(time.Hour),
		}
		if why := ownercard.Approval(ownerIx); why == "" {
			t.Fatalf("test fixture must trigger ownercard.Approval: %+v", ownerIx)
		}
		cardCtx, cardCancel := context.WithCancel(ctx)
		cardRes := make(chan proto.Resolution, 1)
		cardDone := make(chan struct{})
		t.Cleanup(func() {
			cardCancel()
			<-cardDone
		})
		rawIx, _ := json.Marshal(map[string]any{"interaction": ownerIx})
		go func() {
			defer close(cardDone)
			if resAny, _, err := s.NodeRequest(cardCtx, "box", "interaction.create", rawIx); err == nil && resAny != nil {
				if b, merr := json.Marshal(resAny); merr == nil {
					var r proto.Resolution
					if json.Unmarshal(b, &r) == nil {
						cardRes <- r
					}
				}
			}
		}()

		// Turn 1: 4 identical canonical tool calls -> enforce emits exactly ONE softfail feedNotice.
		t1 := time.Now().UTC()
		hub.setItems(workerID, loopingTurnItems(t1, "enf-1")...)
		hub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "SoftFail Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1, Rev: 12,
		})
		ref := assistant.SessionRef{MachineID: "box", SessionID: workerID}
		s.TurnStarted(ctx, ref)
		s.TurnEnded(ctx, ref)
		waitSettleUntil(t, "enforce single feedNotice", 3*time.Second, func() bool {
			return len(softFailFeedNotices(t, s, "main0001")) == 1
		})

		// Turn 2 in same stall episode: must remain deduplicated (still 1 notice, never 2).
		t2 := t1.Add(2 * time.Second)
		hub.setItems(workerID, loopingTurnItems(t2, "enf-2")...)
		hub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "SoftFail Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 13,
		})
		s.TurnStarted(ctx, ref)
		s.TurnEnded(ctx, ref)
		waitSettleUntil(t, "second receipt settled", 3*time.Second, func() bool {
			body := requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/main0001/feed", nil)
			return strings.Contains(string(body), "Still checking enf-2")
		})
		if notices := softFailFeedNotices(t, s, "main0001"); len(notices) != 1 {
			t.Fatalf("enforce mode must emit at most 1 deduplicated feedNotice per stall episode, got %d: %+v", len(notices), notices)
		}

		// Pending ownerDecides card must NEVER be auto-denied!
		select {
		case res := <-cardRes:
			t.Fatalf("enforce softfail auto-resolved ownerDecides card: %+v", res)
		default:
		}
	})

	t.Run("human_followup_clears_enforce_suppression_and_starts_fresh_episode", func(t *testing.T) {
		s, hub, todoID, workerID := setupSoftFailService(t, "enforce")
		ctx := t.Context()
		ref := assistant.SessionRef{MachineID: "box", SessionID: workerID}

		t1 := time.Now().UTC()
		hub.setItems(workerID, loopingTurnItems(t1, "hf-1")...)
		hub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "SoftFail Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1, Rev: 21,
		})
		s.TurnStarted(ctx, ref)
		s.TurnEnded(ctx, ref)
		waitSettleUntil(t, "first stall notice", 3*time.Second, func() bool {
			return len(softFailFeedNotices(t, s, "main0001")) == 1
		})

		// Human sends a follow-up message to the task agent -> clears softfail suppression & resets episode state.
		if code, body := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/assistant/conversations/main0001/route", map[string]any{
			"todo_id": todoID, "text": "Try checking the integration test logs instead.",
		}); code != http.StatusOK {
			t.Fatalf("POST route human follow-up = %d: %s", code, body)
		}

		// A fresh stall after human follow-up must trigger a new episode (distinct feed notice ID).
		t2 := t1.Add(3 * time.Second)
		hub.setItems(workerID, loopingTurnItems(t2, "hf-2")...)
		hub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "SoftFail Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t2, Rev: 22,
		})
		s.TurnStarted(ctx, ref)
		s.TurnEnded(ctx, ref)
		waitSettleUntil(t, "second episode notice after human reset", 3*time.Second, func() bool {
			return len(softFailFeedNotices(t, s, "main0001")) == 2
		})
	})

	t.Run("readonly_worker_exempt_from_zero_progress", func(t *testing.T) {
		s, hub, _, workerID := setupSoftFailService(t, "enforce")
		ctx := t.Context()
		ref := assistant.SessionRef{MachineID: "box", SessionID: workerID}
		base := time.Now().UTC()
		for i := range 5 {
			ti := base.Add(time.Duration(i+1) * 2 * time.Second)
			tag := "ro-" + string(rune('a'+i))
			hub.setItems(workerID,
				proto.Item{ID: "u-" + tag, Seq: 1, Role: "user", Kind: proto.KindText, Text: "Inspect " + tag, TS: ti.Add(-time.Second)},
				proto.Item{ID: "a-" + tag, Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Notes " + tag, TS: ti},
				proto.Item{ID: "d-" + tag, Seq: 3, Role: "system", Kind: "turn_duration", TS: ti, TurnDuration: &proto.TurnDuration{TurnID: tag}},
			)
			hub.setSessions("box", proto.Session{
				SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Readonly Worker", PermissionMode: "readonly",
				Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: ti, Rev: int64(30 + i),
			})
			s.TurnStarted(ctx, ref)
			s.TurnEnded(ctx, ref)
			waitSettleUntil(t, "readonly turn "+tag, 3*time.Second, func() bool {
				body := requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/main0001/feed", nil)
				return strings.Contains(string(body), "Notes "+tag)
			})
		}
		if notices := softFailFeedNotices(t, s, "main0001"); len(notices) != 0 {
			t.Fatalf("readonly worker must remain exempt from SignalZeroProgress, got %+v", notices)
		}
	})

	t.Run("leader_session_exempt_from_zero_progress", func(t *testing.T) {
		t.Setenv(softfail.EnvMode, "enforce")
		restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
		t.Cleanup(restore)

		workerID := "01a27900-sf-leader"
		st := newLarkGrantStore()
		if err := st.PutSetting(t.Context(), "assistant", map[string]any{
			"machine_id": "server", "main": "main0001", "leaders": []string{workerID}, "done_delay_ms": 1,
		}); err != nil {
			t.Fatal(err)
		}
		hub := newRRHub(t, `{"verdict":"done","reason":"verified"}`)
		hub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		now := time.Now().UTC()
		hub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "Leader Session", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
		})
		s := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }, Logf: safeTestLogf(t)})
		t.Cleanup(s.Close)
		if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
			"machine": "box", "session_id": workerID, "text": "Coordinate milestone",
			"task": map[string]any{"title": "Coordinate milestone", "done_when": []string{"plan ready"}},
		}); err != nil {
			t.Fatalf("agent_send adopt: %v", err)
		}
		ctx := t.Context()
		ref := assistant.SessionRef{MachineID: "box", SessionID: workerID}
		base := time.Now().UTC()
		for i := range 5 {
			ti := base.Add(time.Duration(i+1) * 2 * time.Second)
			tag := "ld-" + string(rune('a'+i))
			hub.setItems(workerID,
				proto.Item{ID: "u-" + tag, Seq: 1, Role: "user", Kind: proto.KindText, Text: "Coordinate " + tag, TS: ti.Add(-time.Second)},
				proto.Item{ID: "a-" + tag, Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Plan " + tag, TS: ti},
				proto.Item{ID: "d-" + tag, Seq: 3, Role: "system", Kind: "turn_duration", TS: ti, TurnDuration: &proto.TurnDuration{TurnID: tag}},
			)
			hub.setSessions("box", proto.Session{
				SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Leader Session", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: ti, Rev: int64(50 + i),
			})
			s.TurnStarted(ctx, ref)
			s.TurnEnded(ctx, ref)
			waitSettleUntil(t, "leader turn "+tag, 3*time.Second, func() bool {
				st.mu.Lock()
				defer st.mu.Unlock()
				for _, row := range st.feed {
					if strings.Contains(string(row.Body), "Plan "+tag) {
						return true
					}
				}
				return false
			})
		}
		st.mu.Lock()
		var softFailNotices []string
		for _, row := range st.feed {
			if row.Kind == "notice" && strings.HasPrefix(row.ID, "softfail:") {
				softFailNotices = append(softFailNotices, row.ID)
			}
		}
		st.mu.Unlock()
		if len(softFailNotices) != 0 {
			t.Fatalf("leader session must remain exempt from SignalZeroProgress, got %+v", softFailNotices)
		}
	})

	t.Run("closed_while_read_skips_observe_softfail_on_interrupted_turn", func(t *testing.T) {
		t.Setenv(softfail.EnvMode, "enforce")
		restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
		t.Cleanup(restore)

		baseHub := newRRHub(t, `{"verdict":"done","reason":"verified"}`)
		baseHub.setSessions("server", proto.Session{
			SessionID: "main0001", MachineID: "server", Assistant: true,
			Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/home/u/.persona/assistant",
		})
		workerID := "01a27900-sf-closed-read"
		now := time.Now().UTC()
		baseHub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "ClosedWhileRead Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: now, Rev: 10,
		})
		var closeOnce sync.Once
		var onRead func()
		hub := &closeOnReadHub{rrHub: baseHub, onRead: func() {
			closeOnce.Do(func() {
				if onRead != nil {
					onRead()
				}
			})
		}}
		s := assistant.New(assistant.Options{Hub: hub, Logf: safeTestLogf(t)})
		t.Cleanup(s.Close)
		requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]any{
			"machine_id": "server", "main": "main0001", "done_delay_ms": 1,
		})
		if _, err := runToolOn(t, s, "server", "main0001", "agent_send", map[string]any{
			"machine": "box", "session_id": workerID, "text": "Fix the build",
			"task": map[string]any{"title": "Fix build", "done_when": []string{"tests pass"}},
		}); err != nil {
			t.Fatalf("agent_send adopt: %v", err)
		}
		code, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /api/v1/todos = %d: %s", code, body)
		}
		var list struct {
			Todos []staleTodoDetail `json:"todos"`
		}
		if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
			t.Fatalf("expected 1 todo, got %d (%s)", len(list.Todos), body)
		}
		todoID := list.Todos[0].ID

		// Close the todo while settle reads session.items for an interrupted protocol-error turn.
		// Follow-up B1: closedWhileRead must guard observeTaskSoftFail so no softfail notice is emitted.
		onRead = func() {
			c, b := resumeHTTPJSON(t, s, http.MethodPatch, "/api/v1/todos/"+todoID, map[string]any{"done": true})
			if c != http.StatusOK {
				t.Errorf("PATCH todo done during read = %d: %s", c, b)
			}
		}
		t1 := now.Add(2 * time.Second)
		// Use loopingTurnItems (4 consecutive identical tool calls) which fires SignalToolLoop immediately
		// on turn 1 in enforce mode — guaranteeing this test FAILS if observeTaskSoftFail runs before closedWhileRead.
		baseHub.setItems(workerID, loopingTurnItems(t1, "cwr-loop")...)
		baseHub.setSessions("box", proto.Session{
			SessionID: workerID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
			Title: "ClosedWhileRead Worker", Status: proto.StatusIdle, State: proto.StateIdle, Cwd: "/code/app",
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
			TurnError:    "invalid_request_error: context_length_exceeded", TurnErrorCode: "invalid_request_error",
			UpdatedAt: t1, Rev: 11,
		})
		ref := assistant.SessionRef{MachineID: "box", SessionID: workerID}
		s.TurnStarted(t.Context(), ref)
		s.TurnEnded(t.Context(), ref)
		waitSettleUntil(t, "interrupted receipt written", 3*time.Second, func() bool {
			body := requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/assistant/conversations/main0001/feed", nil)
			return strings.Contains(string(body), `"state":"interrupted"`)
		})
		if notices := softFailFeedNotices(t, s, "main0001"); len(notices) != 0 {
			t.Fatalf("closedWhileRead interrupted turn must not trigger observeTaskSoftFail notices, got %+v", notices)
		}
	})
}

type closeOnReadHub struct {
	*rrHub
	onRead func()
}

func (h *closeOnReadHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionItems && h.onRead != nil {
		h.onRead()
	}
	return h.rrHub.DeviceCall(ctx, p)
}
