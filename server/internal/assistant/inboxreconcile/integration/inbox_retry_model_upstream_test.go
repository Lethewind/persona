package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type inboxModelTestHub struct {
	mu              sync.Mutex
	locale          string
	concurrency     int
	reuseWindowMin  int
	agentDisabled   bool
	sessions        map[string][]proto.Session
	sentParams      []map[string]any
	startParams     []map[string]any
	startErr        error
	startErrFn      func(map[string]any) error
	startCalls      int
	sessionGetCalls int
	nextID          int
}

func newInboxModelTestHub(sessions ...proto.Session) *inboxModelTestHub {
	return &inboxModelTestHub{
		locale:      "en",
		concurrency: 4,
		sessions:    map[string][]proto.Session{"server": slices.Clone(sessions)},
	}
}

func (h *inboxModelTestHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	loc := h.locale
	h.mu.Unlock()
	if loc == "" {
		loc = "en"
	}
	return assistant.Hello{
		Owner:     "Owner",
		Locale:    loc,
		Assistant: w.Placement{MachineID: "server", Machines: []string{"server"}},
	}, nil
}

func (h *inboxModelTestHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	switch call.Method {
	case w.InboxConfigMethod:
		h.mu.Lock()
		conc := h.concurrency
		reuse := h.reuseWindowMin
		disabled := h.agentDisabled
		h.mu.Unlock()
		if conc <= 0 {
			conc = 4
		}
		cfg := w.InboxConfig{
			Agent: w.InboxAgentConfig{
				Enabled:        !disabled,
				Concurrency:    conc,
				TimeoutMinutes: 15,
			},
		}
		if reuse > 0 {
			v := reuse
			cfg.Agent.SessionReuseWindowMinutes = &v
		}
		return json.Marshal(cfg)
	case w.PhoneTools:
		return json.RawMessage(`{"tools":[]}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *inboxModelTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices":  []assistant.Device{{ID: "server", Name: "Server", Online: true, ModelConfiguration: true}},
			"complete": true,
		})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
		h.sessionGetCalls++
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce:
		var raw map[string]any
		_ = json.Unmarshal(call.Params, &raw)
		h.sentParams = append(h.sentParams, raw)
		return json.RawMessage(`{"ok":true}`), nil
	case assistant.DeviceAssistantSend:
		var raw map[string]any
		_ = json.Unmarshal(call.Params, &raw)
		h.startCalls++
		h.startParams = append(h.startParams, raw)
		if h.startErrFn != nil {
			if err := h.startErrFn(raw); err != nil {
				return nil, err
			}
		} else if h.startErr != nil {
			return nil, h.startErr
		}
		h.nextID++
		sid, _ := raw["new_session_id"].(string)
		if sid == "" {
			sid = fmt.Sprintf("s-fresh-%d", h.nextID)
		}
		launcher, _ := raw["launcher"].(string)
		model, _ := raw["model"].(string)
		agent := launcher
		if agent == "" {
			agent = "claude"
		}
		sess := proto.Session{
			MachineID: call.Device,
			SessionID: sid,
			Assistant: true,
			Agent:     agent,
			Launcher:  launcher,
			Model:     model,
			Status:    proto.StatusWorking,
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		return json.Marshal(map[string]any{"session_id": sid})
	case "launchers.list":
		return json.Marshal(map[string]any{
			"launchers": []proto.Launcher{
				{Name: "claude", Agent: "claude", Assistant: true},
				{Name: "codex", Agent: "codex", Assistant: true},
				{Name: "agy", Agent: "agy", Source: proto.HostAgy, Assistant: true, BuiltinCompanion: true, InboxPolicy: true},
			},
		})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*inboxModelTestHub) Tell(string, any) error                                  { return nil }
func (*inboxModelTestHub) Broadcast(context.Context, assistant.Broadcast)          {}
func (*inboxModelTestHub) InboxChanged(context.Context, w.InboxChanged)            {}
func (*inboxModelTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*inboxModelTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*inboxModelTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func seedInboxAgentModelSetting(t *testing.T, st *failingReconcileStore, b w.ModelBinding) {
	t.Helper()
	if err := st.PutSetting(t.Context(), models.ModelRecordKey(models.PurposeAgent), models.ModelRecord{
		Revision: 1,
		Binding:  b,
	}); err != nil {
		t.Fatalf("PutSetting %s: %v", models.ModelRecordKey(models.PurposeAgent), err)
	}
}

func seedSessionModelPickSetting(t *testing.T, st *failingReconcileStore, sid string, pick models.ModelPick) {
	t.Helper()
	if err := st.PutSetting(t.Context(), models.ModelPicksKey, map[string]models.ModelPick{sid: pick}); err != nil {
		t.Fatalf("PutSetting model_picks: %v", err)
	}
}

func seedFailedInboxItem(t *testing.T, st *failingReconcileStore, id, sid string, now time.Time) {
	t.Helper()
	seedInboxItemJSON(t, st, map[string]any{
		"id":         id,
		"source":     "lark",
		"kind":       "dm",
		"title":      "Urgent matter",
		"sender":     "Alex",
		"summary":    "Investigate outage",
		"context":    "Please check the service error.",
		"recap":      "Already checked logs and narrowed down the failing route.",
		"tier":       assistant.TierAction,
		"last":       "m1",
		"updated_at": now,
		"arrived_at": now,
		"chain": []map[string]any{
			{"kind": "failed", "at": now.Add(-time.Minute), "text": "Failed", "detail": "Upstream model service has no eligible account available (503 no_account)"},
		},
		"handling": map[string]any{
			"owner":      "ai",
			"state":      assistant.HandlingFailed,
			"error":      "Upstream model service has no eligible account available (503 no_account)",
			"machine_id": "server",
			"session_id": sid,
			"since":      now.Add(-time.Minute),
		},
		"agent": map[string]any{
			"state":      assistant.AgentFailed,
			"machine_id": "server",
			"session_id": sid,
			"of":         "m1",
			"error":      "Upstream model service has no eligible account available (503 no_account)",
		},
	})
}

func postInboxRetry(t *testing.T, svc *assistant.Service, id string) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+id+"/retry", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/inbox/%s/retry: status=%d body=%s", id, rec.Code, rec.Body.String())
	}
}

func TestServiceInboxRetrySameEngineModelUpdateAndExplicitPick(t *testing.T) {
	t.Run("same_engine_updated_inbox_agent_model_and_effort", func(t *testing.T) {
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		oldModel := "claude-sonnet-4-5"
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-retry-same", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: oldModel,
			RequestedModel: &oldModel, Effort: "low", Status: proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		const itemID = "lark:f1:retry-same"
		seedFailedInboxItem(t, st, itemID, "s-retry-same", now)
		seedInboxAgentModelSetting(t, st, w.ModelBinding{
			Provider: "launcher.claude", Model: "claude-opus-4-6", Effort: "high", PermissionMode: proto.ModeBypass,
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		postInboxRetry(t, svc, itemID)

		waitUntil(t, 5*time.Second, "same-engine retry delivers session.send", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return len(hub.sentParams) == 1
		})

		hub.mu.Lock()
		sent := hub.sentParams[0]
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("same-engine update should reuse session, got %d starts", starts)
		}
		if sent["session_id"] != "s-retry-same" || sent["launcher"] != "claude" ||
			sent["model"] != "claude-opus-4-6" || sent["effort"] != "high" {
			t.Fatalf("session.send missing updated model params: %v", sent)
		}
		if fp, _ := sent["model_fingerprint"].(string); fp == "" {
			t.Fatalf("session.send missing model_fingerprint: %v", sent)
		}
		if _, hasPerm := sent["permission_mode"]; hasPerm {
			t.Fatalf("session.send must not inject permission_mode: %v", sent)
		}
	})

	t.Run("explicit_session_model_pick_overrides_updated_inbox_default", func(t *testing.T) {
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		oldModel := "claude-sonnet-4-5"
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-retry-pick", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: oldModel,
			RequestedModel: &oldModel, Status: proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		const itemID = "lark:f1:retry-pick"
		seedFailedInboxItem(t, st, itemID, "s-retry-pick", now)
		seedInboxAgentModelSetting(t, st, w.ModelBinding{
			Provider: "launcher.claude", Model: "claude-opus-4-6", Effort: "high",
		})
		seedSessionModelPickSetting(t, st, "s-retry-pick", models.ModelPick{
			MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", Effort: "low", At: now,
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		postInboxRetry(t, svc, itemID)

		waitUntil(t, 5*time.Second, "explicit model_pick retry delivers session.send", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return len(hub.sentParams) == 1
		})

		hub.mu.Lock()
		sent := hub.sentParams[0]
		hub.mu.Unlock()
		if sent["launcher"] != "claude" || sent["model"] != "claude-haiku-4-5" || sent["effort"] != "low" {
			t.Fatalf("explicit model_pick did not override inbox.agent default: %v", sent)
		}
	})

	t.Run("resume_on_new_messages_syncs_updated_same_engine_model", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		oldModel := "claude-sonnet-4-5"
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-resume-msg", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: oldModel,
			RequestedModel: &oldModel, Effort: "low", Status: proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		const itemID = "lark:f1:resume-msg"
		seedInboxItemJSON(t, st, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Follow-up",
			"context": "New counterpart message", "tier": assistant.TierAction, "last": "m2",
			"updated_at": now, "arrived_at": now,
			"handling": map[string]any{
				"owner": "ai", "state": assistant.HandlingLooking, "machine_id": "server", "session_id": "s-resume-msg", "since": now,
			},
			"agent": map[string]any{
				"state": assistant.AgentRunning, "machine_id": "server", "session_id": "s-resume-msg",
				"of": "m2", "wake": true, "started_at": now,
				"pending": []map[string]any{{"name": prompts.NoteNewMessages, "context": "New counterpart message"}},
			},
		})
		seedInboxAgentModelSetting(t, st, w.ModelBinding{
			Provider: "launcher.claude", Model: "claude-opus-4-6", Effort: "high",
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "resumed new-message delivery sends updated model", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return len(hub.sentParams) == 1
		})
		hub.mu.Lock()
		sent := hub.sentParams[0]
		hub.mu.Unlock()
		if sent["session_id"] != "s-resume-msg" || sent["launcher"] != "claude" ||
			sent["model"] != "claude-opus-4-6" || sent["effort"] != "high" {
			t.Fatalf("deliverNotes new-message send did not sync updated model: %v", sent)
		}
	})

	t.Run("unchanged_matching_model_and_unconfigured_stay_bare", func(t *testing.T) {
		for _, configured := range []bool{false, true} {
			name := "unconfigured"
			if configured {
				name = "matching_configured"
			}
			t.Run(name, func(t *testing.T) {
				now := time.Now().UTC()
				st := &failingReconcileStore{}
				curModel := "claude-sonnet-4-5"
				hub := newInboxModelTestHub(proto.Session{
					MachineID: "server", SessionID: "s-retry-bare", Assistant: true,
					Agent: "claude", Launcher: "claude", Model: curModel,
					RequestedModel: &curModel, Effort: "medium", Status: proto.StatusIdle,
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
				})
				const itemID = "lark:f1:retry-bare"
				seedFailedInboxItem(t, st, itemID, "s-retry-bare", now)
				if configured {
					seedInboxAgentModelSetting(t, st, w.ModelBinding{
						Provider: "launcher.claude", Model: curModel, Effort: "medium",
					})
				}

				svc := assistant.New(assistant.Options{
					Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
				})
				postInboxRetry(t, svc, itemID)

				waitUntil(t, 5*time.Second, "bare retry delivers session.send", func() bool {
					hub.mu.Lock()
					defer hub.mu.Unlock()
					return len(hub.sentParams) == 1
				})

				hub.mu.Lock()
				sent := hub.sentParams[0]
				hub.mu.Unlock()
				for _, k := range []string{"launcher", "model", "effort", "model_fingerprint"} {
					if _, exists := sent[k]; exists {
						t.Fatalf("expected bare session.send without %q, got %v", k, sent)
					}
				}
			})
		}
	})
}

func TestServiceInboxRetryCrossEngineSwitchDetachesAndStartsFresh(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider string
		launcher string
		model    string
	}{
		{"claude_to_codex", "launcher.codex", "codex", "gpt-5.4"},
		{"claude_to_agy", "launcher.agy", "agy", "gemini-4-neon-high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			st := &failingReconcileStore{}
			oldModel := "claude-sonnet-4-5"
			hub := newInboxModelTestHub(proto.Session{
				MachineID: "server", SessionID: "s-dead-claude", Assistant: true,
				Agent: "claude", Launcher: "claude", Model: oldModel,
				RequestedModel: &oldModel, Status: proto.StatusIdle,
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
			})
			// Concurrency=1 verifies detaching the old engine frees the concurrency slot immediately.
			hub.concurrency = 1
			const itemID = "lark:f1:cross-engine"
			seedFailedInboxItem(t, st, itemID, "s-dead-claude", now)
			seedInboxAgentModelSetting(t, st, w.ModelBinding{
				Provider: tc.provider, Model: tc.model,
			})

			svc := assistant.New(assistant.Options{
				Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
			})
			postInboxRetry(t, svc, itemID)

			waitUntil(t, 5*time.Second, "cross-engine retry starts fresh session on "+tc.launcher, func() bool {
				hub.mu.Lock()
				defer hub.mu.Unlock()
				return hub.startCalls == 1
			})

			hub.mu.Lock()
			sends := len(hub.sentParams)
			start := hub.startParams[0]
			hub.mu.Unlock()
			if sends != 0 {
				t.Fatalf("cross-engine retry must NOT call session.send on old claude session, got %d sends", sends)
			}
			if start["launcher"] != tc.launcher {
				t.Fatalf("fresh session launcher = %v, want %q (start=%v)", start["launcher"], tc.launcher, start)
			}
			startText, _ := start["text"].(string)
			if !strings.Contains(startText, "Already checked logs and narrowed down the failing route.") {
				t.Fatalf("fresh session prompt did not preserve Recap: %q", startText)
			}

			waitUntil(t, 5*time.Second, "stored item updated with new session and lost old session", func() bool {
				it := readStoredInboxItem(t, st, itemID)
				return it.Agent != nil && it.Agent.SessionID == "s-fresh-1" && slices.Contains(it.Agent.Lost, "s-dead-claude")
			})
			it := readStoredInboxItem(t, st, itemID)
			if it.Recap != "Already checked logs and narrowed down the failing route." {
				t.Fatalf("Recap lost after cross-engine detach: %q", it.Recap)
			}
			if len(it.Chain) < 2 {
				t.Fatalf("Chain entries lost after cross-engine detach: %+v", it.Chain)
			}
			if it.Handling == nil || it.Handling.SessionID != "s-fresh-1" {
				t.Fatalf("Handling session not bound to fresh session: %+v", it.Handling)
			}
		})
	}

	t.Run("non_wake_informational_notes_on_waiting_and_agent_do_not_detach_on_cross_engine", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			handling string
			noteName string
		}{
			{"note_sent_on_waiting", assistant.HandlingWaiting, prompts.NoteSent},
			{"note_agent_started_on_agent", assistant.HandlingAgent, prompts.NoteAgentStarted},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				now := time.Now().UTC()
				st := &failingReconcileStore{}
				hub := newInboxModelTestHub(proto.Session{
					MachineID: "server", SessionID: "s-keep-claude", Assistant: true,
					Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
					Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
				})
				itemID := "lark:f1:nonwake:" + tc.name
				seedInboxItemJSON(t, st, map[string]any{
					"id": itemID, "source": "lark", "kind": "dm", "title": "Waiting item",
					"context": "Original context", "tier": assistant.TierAction, "last": "m1",
					"updated_at": now, "arrived_at": now,
					"handling": map[string]any{
						"owner": "ai", "state": tc.handling, "machine_id": "server", "session_id": "s-keep-claude", "since": now,
					},
					"agent": map[string]any{
						"state": assistant.AgentRunning, "machine_id": "server", "session_id": "s-keep-claude",
						"of": "m1", "wake": false, "started_at": now,
						"pending": []map[string]any{{"name": tc.noteName, "text": "FYI notice"}},
					},
				})
				seedInboxAgentModelSetting(t, st, w.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4"})

				svc := assistant.New(assistant.Options{
					Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
				})
				triggerInboxPass(t, ctx, svc, 1)

				waitUntil(t, 5*time.Second, "non-wake informational note delivered bare", func() bool {
					hub.mu.Lock()
					defer hub.mu.Unlock()
					return len(hub.sentParams) == 1
				})
				hub.mu.Lock()
				sent := hub.sentParams[0]
				starts := hub.startCalls
				hub.mu.Unlock()
				if starts != 0 {
					t.Fatalf("non-wake note must not trigger fresh start, got %d", starts)
				}
				if sent["session_id"] != "s-keep-claude" {
					t.Fatalf("expected delivery to existing session, got %v", sent)
				}
				if _, hasLauncher := sent["launcher"]; hasLauncher {
					t.Fatalf("non-wake informational delivery should stay bare, got %v", sent)
				}
				it := readStoredInboxItem(t, st, itemID)
				if it.Agent == nil || it.Agent.SessionID != "s-keep-claude" || len(it.Agent.Lost) != 0 {
					t.Fatalf("non-wake note unexpectedly detached session: %+v", it.Agent)
				}
				if it.Handling == nil || it.Handling.State != tc.handling {
					t.Fatalf("non-wake note altered handling state to %+v, want %q", it.Handling, tc.handling)
				}
			})
		}
	})

	t.Run("handling_failed_item_not_resurrected_on_cross_engine_pending_note", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-failed-claude", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		const itemID = "lark:f1:failed-no-resurrect"
		seedInboxItemJSON(t, st, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Timed out",
			"context": "Original context", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now, "arrived_at": now,
			"handling": map[string]any{
				"owner": "ai", "state": assistant.HandlingFailed, "error": "Timed out without a suggestion",
				"machine_id": "server", "session_id": "s-failed-claude", "since": now,
			},
			"agent": map[string]any{
				"state": assistant.AgentFailed, "machine_id": "server", "session_id": "s-failed-claude",
				"of": "m1", "wake": false, "error": "Timed out without a suggestion",
				"pending": []map[string]any{{"name": prompts.NoteSent, "text": "Late notice"}},
			},
		})
		seedInboxAgentModelSetting(t, st, w.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4"})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "late note delivered without resurrecting failed item", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return len(hub.sentParams) == 1
		})
		hub.mu.Lock()
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("failed item must not be resurrected by cross-engine detach, got %d starts", starts)
		}
		it := readStoredInboxItem(t, st, itemID)
		if it.Handling == nil || it.Handling.State != assistant.HandlingFailed {
			t.Fatalf("failed handling state changed: %+v", it.Handling)
		}
	})
}

func TestServiceInboxTwinReuseEngineCompatibilityAndSameEngineSync(t *testing.T) {
	t.Run("skips_incompatible_closed_twin_session", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-closed-claude", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		hub.reuseWindowMin = 60
		seedInboxAgentModelSetting(t, st, w.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4"})

		// Closed previous item on the same chat with a Claude twin session.
		seedInboxItemJSON(t, st, map[string]any{
			"id": "lark:f-reuse:1", "source": "lark", "kind": "dm", "title": "Old matter",
			"context": "Old message", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now.Add(-5 * time.Minute), "arrived_at": now.Add(-5 * time.Minute),
			"done_at": now.Add(-2 * time.Minute), "done_by": "replied",
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse"},
			"agent": map[string]any{"state": assistant.AgentDrafted, "machine_id": "server", "session_id": "s-closed-claude"},
		})
		// New queued item on the same chat.
		seedInboxItemJSON(t, st, map[string]any{
			"id": "lark:f-reuse:2", "source": "lark", "kind": "dm", "title": "New matter",
			"context": "Follow up message", "tier": assistant.TierAction, "last": "m2",
			"updated_at": now, "arrived_at": now,
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse"},
			"agent": map[string]any{"state": assistant.AgentQueued, "of": "m2"},
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "fresh codex session starts instead of reusing closed claude session", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.startCalls == 1
		})
		hub.mu.Lock()
		sends := len(hub.sentParams)
		start := hub.startParams[0]
		hub.mu.Unlock()
		if sends != 0 {
			t.Fatalf("incompatible closed claude twin session was reused via session.send: %d", sends)
		}
		if start["launcher"] != "codex" {
			t.Fatalf("expected fresh codex start, got %v", start)
		}
	})

	t.Run("reuses_compatible_closed_twin_session_with_updated_same_engine_model", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		oldModel := "claude-sonnet-4-5"
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-closed-claude-ok", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: oldModel, RequestedModel: &oldModel,
			Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		hub.reuseWindowMin = 60
		seedInboxAgentModelSetting(t, st, w.ModelBinding{
			Provider: "launcher.claude", Model: "claude-opus-4-6", Effort: "high",
		})

		seedInboxItemJSON(t, st, map[string]any{
			"id": "lark:f-reuse2:1", "source": "lark", "kind": "dm", "title": "Old matter",
			"context": "Old message", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now.Add(-5 * time.Minute), "arrived_at": now.Add(-5 * time.Minute),
			"done_at": now.Add(-2 * time.Minute), "done_by": "replied",
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse2"},
			"agent": map[string]any{"state": assistant.AgentDrafted, "machine_id": "server", "session_id": "s-closed-claude-ok"},
		})
		seedInboxItemJSON(t, st, map[string]any{
			"id": "lark:f-reuse2:2", "source": "lark", "kind": "dm", "title": "New matter",
			"context": "Follow up message", "tier": assistant.TierAction, "last": "m2",
			"updated_at": now, "arrived_at": now,
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse2"},
			"agent": map[string]any{"state": assistant.AgentQueued, "of": "m2"},
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "compatible closed claude twin session reused with updated model", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return len(hub.sentParams) == 1
		})
		hub.mu.Lock()
		sent := hub.sentParams[0]
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("expected twin reuse without fresh start, got %d starts", starts)
		}
		if sent["session_id"] != "s-closed-claude-ok" || sent["launcher"] != "claude" ||
			sent["model"] != "claude-opus-4-6" || sent["effort"] != "high" {
			t.Fatalf("reused twin session.send did not synchronize updated model: %v", sent)
		}
	})

	t.Run("skips_closed_twin_session_with_explicit_model_pick", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-closed-picked", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-haiku-4-5",
			Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		hub.reuseWindowMin = 60
		seedInboxAgentModelSetting(t, st, w.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-4-6"})
		seedSessionModelPickSetting(t, st, "s-closed-picked", models.ModelPick{
			MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", At: now.Add(-4 * time.Minute),
		})
		seedInboxItemJSON(t, st, map[string]any{
			"id": "lark:f-reuse3:1", "source": "lark", "kind": "dm", "title": "Old picked",
			"context": "Old message", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now.Add(-5 * time.Minute), "arrived_at": now.Add(-5 * time.Minute),
			"done_at": now.Add(-2 * time.Minute), "done_by": "replied",
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse3"},
			"agent": map[string]any{"state": assistant.AgentDrafted, "machine_id": "server", "session_id": "s-closed-picked"},
		})
		seedInboxItemJSON(t, st, map[string]any{
			"id": "lark:f-reuse3:2", "source": "lark", "kind": "dm", "title": "New matter",
			"context": "Follow up message", "tier": assistant.TierAction, "last": "m2",
			"updated_at": now, "arrived_at": now,
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse3"},
			"agent": map[string]any{"state": assistant.AgentQueued, "of": "m2"},
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "fresh session starts instead of reusing explicitly picked twin session", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.startCalls == 1
		})
		hub.mu.Lock()
		sends := len(hub.sentParams)
		hub.mu.Unlock()
		if sends != 0 {
			t.Fatalf("closed twin session with explicit model_pick must not be reused, got %d sends", sends)
		}
	})
}

func TestServiceInboxUpstreamTurnAndStartFailuresSurfacedInAllLocales(t *testing.T) {
	locales := []struct {
		locale string
		lang   i18n.Lang
	}{
		{"en", i18n.En},
		{"zh-Hans", i18n.ZhHans},
		{"ja", i18n.Ja},
	}

	turnCases := []struct {
		name            string
		turnErr         string
		turnKind        string
		turnCode        string
		wantKey         string
		wantPurposeKind w.PurposeFailureKind
	}{
		{
			name:            "503_no_account",
			turnErr:         "API Error: 503 no_account",
			turnKind:        proto.TurnErrorTransient,
			wantKey:         "assistant-inbox_agent.upstream_no_account",
			wantPurposeKind: w.PurposeFailureUpstream,
		},
		{
			name:            "429_wrapped_no_eligible_upstream_account",
			turnErr:         "API Error: Request rejected (429): no eligible upstream account",
			turnKind:        proto.TurnErrorTransient,
			turnCode:        proto.TurnErrorRateLimited,
			wantKey:         "assistant-inbox_agent.upstream_no_account",
			wantPurposeKind: w.PurposeFailureUpstream,
		},
		{
			name:            "upstream_attempt_budget_exhausted",
			turnErr:         "upstream attempt budget is exhausted",
			turnKind:        proto.TurnErrorTransient,
			wantKey:         "assistant-inbox_agent.upstream_no_account",
			wantPurposeKind: w.PurposeFailureUpstream,
		},
		{
			name:            "529_overloaded_error",
			turnErr:         `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
			turnKind:        proto.TurnErrorTransient,
			wantKey:         "assistant-inbox_agent.upstream_overloaded",
			wantPurposeKind: w.PurposeFailureRateLimit,
		},
		{
			name:            "429_rate_limit",
			turnErr:         "API Error: 429 Too Many Requests",
			turnKind:        proto.TurnErrorTransient,
			turnCode:        proto.TurnErrorRateLimited,
			wantKey:         "assistant-inbox_agent.upstream_rate_limit",
			wantPurposeKind: w.PurposeFailureRateLimit,
		},
		{
			name:     "generic_interruption_unchanged",
			turnErr:  "the Antigravity CLI signed in again",
			turnKind: proto.TurnErrorStopped,
			wantKey:  "assistant-inbox_agent.turn_interrupted",
		},
	}

	for _, tc := range turnCases {
		for _, loc := range locales {
			t.Run(tc.name+"/"+loc.locale, func(t *testing.T) {
				ctx := t.Context()
				now := time.Now().UTC()
				st := &failingReconcileStore{}
				sess := proto.Session{
					MachineID:     "server",
					SessionID:     "s-up-" + tc.name,
					Assistant:     true,
					Agent:         "claude",
					Launcher:      "claude",
					Model:         "claude-sonnet-4-5",
					Status:        proto.StatusIdle,
					TurnError:     tc.turnErr,
					TurnErrorKind: tc.turnKind,
					TurnErrorCode: tc.turnCode,
					UpdatedAt:     now.Add(-2 * time.Minute),
					Capabilities:  &proto.SessionCapabilities{Read: true, Send: true},
				}
				hub := newInboxModelTestHub(sess)
				hub.locale = loc.locale
				itemID := "lark:f9:up:" + tc.name
				// TurnRetries=3 exhausts retries so sweep settles HandlingFailed immediately.
				seedLookingTurnItem(t, st, itemID, sess.SessionID, now.Add(-3*time.Minute), 3, nil)

				svc := assistant.New(assistant.Options{
					Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
				})
				triggerInboxPass(t, ctx, svc, 1)

				wantErr := i18n.T(loc.lang, tc.wantKey)
				waitUntil(t, 5*time.Second, "turn failure settles with localized upstream reason", func() bool {
					it := readStoredInboxItem(t, st, itemID)
					return it.Handling != nil && it.Handling.State == assistant.HandlingFailed
				})
				it := readStoredInboxItem(t, st, itemID)
				if it.Handling.Error != wantErr || it.Agent.Error != wantErr {
					t.Fatalf("got handling=%q agent=%q, want %q", it.Handling.Error, it.Agent.Error, wantErr)
				}

				// Verify health diagnostics recorded for upstream errors (and untouched for generic interrupt).
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
				req.Header.Set(assistant.RoleHeader, "full")
				svc.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					t.Fatalf("GET /api/v1/model-config/health: %d %s", rec.Code, rec.Body.String())
				}
				var healthResp w.PurposeHealthResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &healthResp); err != nil {
					t.Fatalf("decode health: %v", err)
				}
				if tc.wantPurposeKind == "" {
					if len(healthResp.Records) != 0 {
						t.Fatalf("generic interrupt should not record upstream purpose health: %+v", healthResp.Records)
					}
				} else {
					if len(healthResp.Records) != 1 || healthResp.Records[0].LastFailureKind != tc.wantPurposeKind {
						t.Fatalf("expected purpose health kind %q, got %+v", tc.wantPurposeKind, healthResp.Records)
					}
				}
			})
		}
	}

	// Verify start failure surfacing (requeueAgentStart after max attempts) + health diagnostics.
	startCases := []struct {
		name            string
		errText         string
		wantKey         string
		wantPurposeKind w.PurposeFailureKind
	}{
		{"start_503_no_account", "API Error: 503 no_account", "assistant-inbox_agent.upstream_no_account", w.PurposeFailureUpstream},
		{"start_529_overloaded", "API Error: 529 overloaded_error", "assistant-inbox_agent.upstream_overloaded", w.PurposeFailureRateLimit},
		{"start_429_rate_limit", "API Error: 429 rate_limit_error", "assistant-inbox_agent.upstream_rate_limit", w.PurposeFailureRateLimit},
	}
	for _, tc := range startCases {
		for _, loc := range locales {
			t.Run(tc.name+"/"+loc.locale, func(t *testing.T) {
				ctx := t.Context()
				now := time.Now().UTC()
				st := &failingReconcileStore{}
				hub := newInboxModelTestHub()
				hub.locale = loc.locale
				hub.startErr = errors.New(tc.errText)
				seedInboxAgentModelSetting(t, st, w.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-5"})
				itemID := "lark:f9:start:" + tc.name
				// Attempts=2 -> next attempt is #3 (max), so start failure settles AgentFailed immediately.
				seedInboxItemJSON(t, st, map[string]any{
					"id": itemID, "source": "lark", "kind": "dm", "title": "Start fail",
					"context": "Needs reply", "tier": assistant.TierAction, "last": "m1",
					"updated_at": now, "arrived_at": now,
					"agent": map[string]any{"state": assistant.AgentQueued, "of": "m1", "attempts": 2},
				})

				svc := assistant.New(assistant.Options{
					Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
				})
				triggerInboxPass(t, ctx, svc, 1)

				wantErr := i18n.T(loc.lang, tc.wantKey)
				waitUntil(t, 5*time.Second, "start failure settles AgentFailed with upstream reason", func() bool {
					it := readStoredInboxItem(t, st, itemID)
					return it.Handling != nil && it.Handling.State == assistant.HandlingFailed
				})
				it := readStoredInboxItem(t, st, itemID)
				if it.Handling.Error != wantErr || it.Agent.Error != wantErr {
					t.Fatalf("start failure got handling=%q agent=%q, want %q", it.Handling.Error, it.Agent.Error, wantErr)
				}

				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
				req.Header.Set(assistant.RoleHeader, "full")
				svc.ServeHTTP(rec, req)
				var healthResp w.PurposeHealthResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &healthResp); err != nil {
					t.Fatalf("decode health: %v", err)
				}
				if len(healthResp.Records) != 1 || healthResp.Records[0].LastFailureKind != tc.wantPurposeKind {
					t.Fatalf("expected start failure health kind %q, got %+v", tc.wantPurposeKind, healthResp.Records)
				}
			})
		}
	}

	// Verify linked sub-Agent stop surfaces clean localized upstream cause without leaking raw JSON/secrets.
	t.Run("linked_sub_agent_upstream_stop_sanitized", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		subSess := proto.Session{
			MachineID:     "server",
			SessionID:     "s-sub-agent",
			Status:        proto.StatusIdle,
			TurnError:     `API Error: 503 {"error":{"code":"no_account","message":"no eligible upstream account","token":"secret-xyz"}}`,
			TurnErrorKind: proto.TurnErrorTransient,
			UpdatedAt:     now.Add(-10 * time.Second),
		}
		procSess := proto.Session{
			MachineID: "server", SessionID: "s-proc", Assistant: true,
			Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		}
		hub := newInboxModelTestHub(subSess, procSess)
		const itemID = "lark:f9:sub-stop"
		linkAt := now.Add(-2 * time.Minute)
		seedInboxItemJSON(t, st, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Sub-agent test",
			"context": "Check PR", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now, "arrived_at": now,
			"chain": []map[string]any{
				{
					"kind": "agent", "at": linkAt, "turn_at": linkAt, "text": "Started Agent",
					"link": map[string]any{"type": "session", "machine_id": "server", "session_id": "s-sub-agent"},
				},
			},
			"handling": map[string]any{
				"owner": "ai", "state": assistant.HandlingAgent, "machine_id": "server", "session_id": "s-proc", "since": linkAt,
			},
			"agent": map[string]any{
				"state": assistant.AgentRunning, "machine_id": "server", "session_id": "s-proc",
				"of": "m1", "started_at": linkAt,
			},
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		wantDetail := i18n.T(i18n.En, "assistant-inbox_agent.upstream_no_account")
		waitUntil(t, 5*time.Second, "linked sub-agent stop recorded with sanitized upstream detail", func() bool {
			it := readStoredInboxItem(t, st, itemID)
			for _, e := range it.Chain {
				if e.Kind == "agent_stopped" {
					return true
				}
			}
			return false
		})
		it := readStoredInboxItem(t, st, itemID)
		var gotDetail string
		for _, e := range it.Chain {
			if e.Kind == "agent_stopped" {
				gotDetail = e.Detail
			}
		}
		if gotDetail != wantDetail {
			t.Fatalf("linked sub-agent stop detail = %q, want %q", gotDetail, wantDetail)
		}
		if strings.Contains(gotDetail, "secret-xyz") || strings.Contains(gotDetail, "{") {
			t.Fatalf("linked sub-agent stop leaked raw JSON or secret: %q", gotDetail)
		}
	})

	// Preserve existing SweepReasonKey and StartFailureDecision backwards compatibility.
	t.Run("sweep_and_start_helper_unit_checks", func(t *testing.T) {
		if got := inboxreconcile.SweepReasonKey(inboxreconcile.SweepRetryTurn()); got != "assistant-inbox_agent.turn_interrupted" {
			t.Fatalf("SweepReasonKey(RetryTurn) = %q", got)
		}
		if got := inboxreconcile.SweepFailureReasonKey(inboxreconcile.SweepRetryTurn(), proto.Session{TurnError: "API Error: 529 overloaded_error"}); got != "assistant-inbox_agent.upstream_overloaded" {
			t.Fatalf("SweepFailureReasonKey(529) = %q", got)
		}
		if _, key := inboxreconcile.StartFailureDecision(errors.New("API Error: 503 no_account"), 3, 3, []time.Duration{time.Minute}, time.Now(), true, nil); key != "assistant-inbox_agent.upstream_no_account" {
			t.Fatalf("StartFailureDecision(503 no_account) = %q", key)
		}
		// Definite local start refusals mentioning 429/529 must NEVER be misclassified as upstream errors.
		definiteErr := &rpc.Error{Code: proto.CodeLauncherMissing, Message: "launcher gw-429 missing at /tmp/529"}
		if retryAt, key := inboxreconcile.StartFailureDecision(definiteErr, 1, 3, []time.Duration{time.Minute}, time.Now(), true, nil); retryAt != nil || key != "assistant-inbox_agent.start_failed" {
			t.Fatalf("definite start error misclassified: retryAt=%v key=%q", retryAt, key)
		}
		// Keep prompts import used if needed in future expansions.
		_ = prompts.NoteInstructed
	})

	t.Run("definite_local_start_refusal_does_not_record_upstream_health", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newInboxModelTestHub()
		hub.startErr = &rpc.Error{Code: proto.CodeLauncherMissing, Message: "launcher missing (429): 529 overloaded"}
		seedInboxAgentModelSetting(t, st, w.ModelBinding{Provider: "launcher.claude", Model: "claude-sonnet-4-5"})
		const itemID = "lark:f9:start:definite-local"
		seedInboxItemJSON(t, st, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Definite start fail",
			"context": "Needs reply", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now, "arrived_at": now,
			"agent": map[string]any{"state": assistant.AgentQueued, "of": "m1"},
		})

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		wantErr := i18n.T(i18n.En, "assistant-inbox_agent.start_failed")
		waitUntil(t, 5*time.Second, "definite local start error settles as start_failed", func() bool {
			it := readStoredInboxItem(t, st, itemID)
			return it.Handling != nil && it.Handling.State == assistant.HandlingFailed
		})
		it := readStoredInboxItem(t, st, itemID)
		if it.Handling.Error != wantErr {
			t.Fatalf("definite start failure got %q, want %q", it.Handling.Error, wantErr)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
		req.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(rec, req)
		var healthResp w.PurposeHealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &healthResp); err != nil {
			t.Fatalf("decode health: %v", err)
		}
		if len(healthResp.Records) != 0 {
			t.Fatalf("definite local start refusal must not record upstream health: %+v", healthResp.Records)
		}
	})
}

type pickReadFailStore struct {
	*failingReconcileStore
	pickMu      sync.Mutex
	pickReadErr error
	pickReads   int
}

func (s *pickReadFailStore) setPickReadErr(err error) {
	s.pickMu.Lock()
	s.pickReadErr = err
	s.pickMu.Unlock()
}

func (s *pickReadFailStore) pickReadCount() int {
	s.pickMu.Lock()
	defer s.pickMu.Unlock()
	return s.pickReads
}

func (s *pickReadFailStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == models.ModelPicksKey {
		s.pickMu.Lock()
		s.pickReads++
		err := s.pickReadErr
		s.pickMu.Unlock()
		if err != nil {
			return false, err
		}
	}
	return s.failingReconcileStore.Setting(ctx, key, out)
}

func disarmInboxModelDeliveryWake(t *testing.T, hub *inboxModelTestHub, svc *assistant.Service) {
	t.Helper()
	t.Cleanup(func() {
		hub.mu.Lock()
		hub.agentDisabled = true
		hub.mu.Unlock()
		_ = svc.InboxCollected(context.Background(), w.InboxRound{Epoch: "ep-cleanup", Seq: 9999, Round: w.RoundFull})
	})
}

func inboxAgentPurposeHealthRecords(t *testing.T, svc *assistant.Service) []w.PurposeModelHealth {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/model-config/health: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp w.PurposeHealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode purpose health response: %v", err)
	}
	return resp.Records
}

func TestServiceInboxModelPickReadOutageFailsClosedAndRecovers(t *testing.T) {
	t.Run("retry_outage_keeps_session_attached_and_recovers_with_explicit_pick", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			binding w.ModelBinding
		}{
			{
				name:    "cross_engine_default",
				binding: w.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4"},
			},
			{
				name:    "same_engine_default",
				binding: w.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-4-6", Effort: "high"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				now := time.Now().UTC()
				baseStore := &failingReconcileStore{}
				st := &pickReadFailStore{failingReconcileStore: baseStore}
				oldModel := "claude-sonnet-4-5"
				sid := "s-pick-outage-" + tc.name
				itemID := "lark:f1:pick-outage:" + tc.name
				hub := newInboxModelTestHub(proto.Session{
					MachineID: "server", SessionID: sid, Assistant: true,
					Agent: "claude", Launcher: "claude", Model: oldModel,
					RequestedModel: &oldModel, Status: proto.StatusIdle,
					Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
				})
				seedFailedInboxItem(t, baseStore, itemID, sid, now)
				seedInboxAgentModelSetting(t, baseStore, tc.binding)
				seedSessionModelPickSetting(t, baseStore, sid, models.ModelPick{
					MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", Effort: "low", At: now,
				})
				st.setPickReadErr(errors.New("model_picks store temporarily unavailable"))

				var logMu sync.Mutex
				var logs []string
				logf := safeTestLogf(t)
				svc := assistant.New(assistant.Options{
					Hub:     hub,
					Store:   func() assistant.Store { return st },
					Modules: []modapi.Module{},
					Logf: func(format string, args ...any) {
						msg := fmt.Sprintf(format, args...)
						logMu.Lock()
						logs = append(logs, msg)
						logMu.Unlock()
						logf("%s", msg)
					},
				})
				disarmInboxModelDeliveryWake(t, hub, svc)

				postInboxRetry(t, svc, itemID)

				waitUntil(t, 5*time.Second, "delivery fails closed on unreadable model_picks", func() bool {
					if st.pickReadCount() < 1 {
						return false
					}
					logMu.Lock()
					defer logMu.Unlock()
					for _, line := range logs {
						if strings.Contains(line, "inbox: tell the conversation of "+itemID) && strings.Contains(line, "(gone: false)") {
							return true
						}
					}
					return false
				})

				hub.mu.Lock()
				earlySends := len(hub.sentParams)
				earlyStarts := hub.startCalls
				earlyGets := hub.sessionGetCalls
				hub.mu.Unlock()
				if earlySends != 0 {
					t.Fatalf("pick-read outage silently delivered %d sends instead of failing closed", earlySends)
				}
				if earlyStarts != 0 {
					t.Fatalf("pick-read outage detached session and started %d fresh sessions", earlyStarts)
				}
				if earlyGets != 0 {
					t.Fatalf("pick-read outage unexpectedly probed session.get %d times", earlyGets)
				}
				it := readStoredInboxItem(t, baseStore, itemID)
				if it.Agent == nil || it.Agent.SessionID != sid || len(it.Agent.Lost) != 0 {
					t.Fatalf("pick-read outage detached or modified session binding: %+v", it.Agent)
				}
				if it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
					t.Fatalf("pick-read outage settled handling out of Looking: %+v", it.Handling)
				}
				if recs := inboxAgentPurposeHealthRecords(t, svc); len(recs) != 0 {
					t.Fatalf("pick-read outage misclassified as upstream health failure: %+v", recs)
				}

				// Recover pick store: automatic deliveryWake retry must deliver with the explicit model_pick.
				st.setPickReadErr(nil)
				waitUntil(t, 9*time.Second, "recovered retry delivers with explicit model_pick", func() bool {
					hub.mu.Lock()
					defer hub.mu.Unlock()
					return len(hub.sentParams) == 1
				})

				hub.mu.Lock()
				sent := hub.sentParams[0]
				finalStarts := hub.startCalls
				hub.mu.Unlock()
				if finalStarts != 0 {
					t.Fatalf("recovered retry should stay on original session, got %d starts", finalStarts)
				}
				if sent["session_id"] != sid || sent["launcher"] != "claude" ||
					sent["model"] != "claude-haiku-4-5" || sent["effort"] != "low" {
					t.Fatalf("recovered delivery did not honor explicit model_pick: %v", sent)
				}
				if recs := inboxAgentPurposeHealthRecords(t, svc); len(recs) != 0 {
					t.Fatalf("pick-read recovery recorded unexpected upstream health failure: %+v", recs)
				}
			})
		}
	})

	t.Run("resume_outage_with_cache_miss_never_detaches", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		baseStore := &failingReconcileStore{}
		st := &pickReadFailStore{failingReconcileStore: baseStore}
		// Omit s-resume-miss from hub sessions so a spurious DeviceSessionGet probe would return ok=false.
		hub := newInboxModelTestHub()
		const (
			itemID = "lark:f1:resume-pick-outage"
			sid    = "s-resume-miss"
		)
		seedInboxItemJSON(t, baseStore, map[string]any{
			"id": itemID, "source": "lark", "kind": "dm", "title": "Resume outage",
			"context": "Follow up message", "tier": assistant.TierAction, "last": "m2",
			"updated_at": now, "arrived_at": now,
			"handling": map[string]any{
				"owner": "ai", "state": assistant.HandlingLooking, "machine_id": "server", "session_id": sid, "since": now,
			},
			"agent": map[string]any{
				"state": assistant.AgentRunning, "machine_id": "server", "session_id": sid,
				"of": "m2", "wake": true, "started_at": now,
				"pending": []map[string]any{{"name": prompts.NoteNewMessages, "context": "Follow up message"}},
			},
		})
		seedInboxAgentModelSetting(t, baseStore, w.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4"})
		st.setPickReadErr(errors.New("model_picks store temporarily unavailable"))

		var logMu sync.Mutex
		var logs []string
		logf := safeTestLogf(t)
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf: func(format string, args ...any) {
				msg := fmt.Sprintf(format, args...)
				logMu.Lock()
				logs = append(logs, msg)
				logMu.Unlock()
				logf("%s", msg)
			},
		})
		disarmInboxModelDeliveryWake(t, hub, svc)

		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "resume delivery fails closed without probing missing cache", func() bool {
			logMu.Lock()
			defer logMu.Unlock()
			for _, line := range logs {
				if strings.Contains(line, "inbox: tell the conversation of "+itemID) && strings.Contains(line, "(gone: false)") {
					return true
				}
			}
			return false
		})

		hub.mu.Lock()
		sends, starts, gets := len(hub.sentParams), hub.startCalls, hub.sessionGetCalls
		hub.mu.Unlock()
		if sends != 0 || starts != 0 || gets != 0 {
			t.Fatalf("cache-miss pick outage caused sends=%d starts=%d gets=%d, want 0/0/0", sends, starts, gets)
		}
		it := readStoredInboxItem(t, baseStore, itemID)
		if it.Agent == nil || it.Agent.SessionID != sid || len(it.Agent.Lost) != 0 {
			t.Fatalf("cache-miss pick outage detached session: %+v", it.Agent)
		}
		if it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
			t.Fatalf("cache-miss pick outage altered handling state: %+v", it.Handling)
		}
		if recs := inboxAgentPurposeHealthRecords(t, svc); len(recs) != 0 {
			t.Fatalf("cache-miss pick outage misclassified as upstream health failure: %+v", recs)
		}
	})

	t.Run("closed_twin_reuse_skips_candidate_when_pick_store_unreadable", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		baseStore := &failingReconcileStore{}
		st := &pickReadFailStore{failingReconcileStore: baseStore}
		hub := newInboxModelTestHub(proto.Session{
			MachineID: "server", SessionID: "s-closed-outage", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-haiku-4-5",
			Status: proto.StatusIdle, Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		hub.reuseWindowMin = 60
		seedInboxAgentModelSetting(t, baseStore, w.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-4-6"})
		seedSessionModelPickSetting(t, baseStore, "s-closed-outage", models.ModelPick{
			MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", At: now.Add(-4 * time.Minute),
		})
		seedInboxItemJSON(t, baseStore, map[string]any{
			"id": "lark:f-reuse-outage:1", "source": "lark", "kind": "dm", "title": "Old picked",
			"context": "Old message", "tier": assistant.TierAction, "last": "m1",
			"updated_at": now.Add(-5 * time.Minute), "arrived_at": now.Add(-5 * time.Minute),
			"done_at": now.Add(-2 * time.Minute), "done_by": "replied",
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse-outage"},
			"agent": map[string]any{"state": assistant.AgentDrafted, "machine_id": "server", "session_id": "s-closed-outage"},
		})
		seedInboxItemJSON(t, baseStore, map[string]any{
			"id": "lark:f-reuse-outage:2", "source": "lark", "kind": "dm", "title": "New matter",
			"context": "Follow up message", "tier": assistant.TierAction, "last": "m2",
			"updated_at": now, "arrived_at": now,
			"lark":  map[string]any{"account_id": 1, "feed_id": "f-reuse-outage"},
			"agent": map[string]any{"state": assistant.AgentQueued, "of": "m2"},
		})
		st.setPickReadErr(errors.New("model_picks store temporarily unavailable"))

		svc := assistant.New(assistant.Options{
			Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeTestLogf(t),
		})
		disarmInboxModelDeliveryWake(t, hub, svc)
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "fresh session starts instead of reusing closed twin during pick outage", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.startCalls == 1
		})

		hub.mu.Lock()
		sends := len(hub.sentParams)
		start := hub.startParams[0]
		hub.mu.Unlock()
		if sends != 0 {
			t.Fatalf("closed twin session was reused during pick-store outage: %d sends", sends)
		}
		if start["launcher"] != "claude" || start["model"] != "claude-opus-4-6" {
			t.Fatalf("fresh session did not use inbox.agent default: %v", start)
		}
		prev := readStoredInboxItem(t, baseStore, "lark:f-reuse-outage:1")
		if prev.Agent == nil || prev.Agent.SessionID != "s-closed-outage" {
			t.Fatalf("closed predecessor session ownership was mutated during pick outage: %+v", prev.Agent)
		}
	})

	t.Run("delivery_and_start_helpers_classify_unreadable_pick_as_transient_non_gone", func(t *testing.T) {
		unreadable := i18n.Err("assistant-model_pick.err_unreadable")
		otherKind := &rpc.Error{Code: w.CodeLauncherOtherKind, Message: "explicit conversation model pick requires a new session"}
		otherKindMsg := i18n.Err("assistant-start.launcher_other_kind")

		for _, err := range []error{unreadable, otherKind, otherKindMsg} {
			if inboxreconcile.SessionSendGone(err) {
				t.Fatalf("SessionSendGone(%v) = true, want false", err)
			}
			if inboxreconcile.ShouldProbeSessionAfterSendError(err) {
				t.Fatalf("ShouldProbeSessionAfterSendError(%v) = true, want false", err)
			}
			probed := false
			if inboxreconcile.SessionSendErrorGone(err, func() bool { return false }, func() (proto.Session, bool, bool) {
				probed = true
				return proto.Session{}, false, true
			}) {
				t.Fatalf("SessionSendErrorGone(%v) = true, want false", err)
			}
			if probed {
				t.Fatalf("SessionSendErrorGone(%v) unexpectedly invoked probe callback", err)
			}
		}
		if inboxreconcile.DefiniteStartError(unreadable) {
			t.Fatalf("DefiniteStartError(err_unreadable) = true, want false")
		}
		retryAt, errKey := inboxreconcile.StartFailureDecision(unreadable, 1, 3, []time.Duration{time.Minute}, time.Now(), true, nil)
		if retryAt == nil || errKey != "" {
			t.Fatalf("StartFailureDecision(err_unreadable, 1/3) = (%v, %q), want retryable backoff", retryAt, errKey)
		}
		if _, exhaustedKey := inboxreconcile.StartFailureDecision(unreadable, 3, 3, []time.Duration{time.Minute}, time.Now(), true, nil); exhaustedKey != "assistant-inbox_agent.start_gave_up" {
			t.Fatalf("StartFailureDecision(err_unreadable, 3/3) key = %q, want start_gave_up (transient non-upstream)", exhaustedKey)
		}
	})
}

func TestServiceInboxStartBackupChainFailoverProgression(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := &failingReconcileStore{}
	hub := newInboxModelTestHub()
	hub.startErrFn = func(raw map[string]any) error {
		switch raw["launcher"] {
		case "claude":
			return errors.New("API Error: 503 no_account")
		case "codex":
			return errors.New("API Error: 529 overloaded_error")
		default:
			return nil
		}
	}
	fallbacks := []w.PurposeFallbackBinding{
		{Provider: "launcher.codex", Model: "gpt-5.4"},
		{Provider: "launcher.agy", Model: "gemini-4-neon-high"},
	}
	if err := st.PutSetting(ctx, models.ModelRecordKey(models.PurposeAgent), models.ModelRecord{
		Revision:  1,
		Binding:   w.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-4-6"},
		Fallbacks: &fallbacks,
	}); err != nil {
		t.Fatalf("PutSetting inbox.agent: %v", err)
	}

	for i, id := range []string{"lark:f-fb:1", "lark:f-fb:2", "lark:f-fb:3"} {
		at := now.Add(time.Duration(i-2) * time.Second)
		seedInboxItemJSON(t, st, map[string]any{
			"id": id, "source": "lark", "kind": "dm", "title": "Failover " + id,
			"context": "Needs reply", "tier": assistant.TierAction, "last": "m1",
			"updated_at": at, "arrived_at": at,
			"agent": map[string]any{"state": assistant.AgentQueued, "of": "m1", "attempts": 2},
		})
	}

	svc := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return st }, Modules: []modapi.Module{}, Logf: safeTestLogf(t),
	})
	disarmInboxModelDeliveryWake(t, hub, svc)

	// One pass dispatches all 3 queued items sequentially through startInboxAgentAuthorized:
	//  1. Primary (claude/claude-opus-4-6) fails 503 no_account -> enters cooldown.
	//  2. Backup 1 (codex/gpt-5.4) fails 529 overloaded -> attributes to Backup 1, NOT Primary.
	//  3. Backup 2 (agy/gemini-4-neon-high) succeeds.
	triggerInboxPass(t, ctx, svc, 1)

	waitUntil(t, 5*time.Second, "all 3 sequential start attempts finish with backup 2 succeeding", func() bool {
		hub.mu.Lock()
		calls := hub.startCalls
		hub.mu.Unlock()
		if calls < 3 {
			return false
		}
		var failedCount, runningCount int
		for _, id := range []string{"lark:f-fb:1", "lark:f-fb:2", "lark:f-fb:3"} {
			it := readStoredInboxItem(t, st, id)
			if it.Handling != nil && it.Handling.State == assistant.HandlingFailed {
				failedCount++
			}
			if it.Agent != nil && it.Agent.State == assistant.AgentRunning && it.Agent.SessionID != "" {
				runningCount++
			}
		}
		return failedCount == 2 && runningCount == 1
	})

	hub.mu.Lock()
	starts := slices.Clone(hub.startParams)
	hub.mu.Unlock()
	if len(starts) != 3 {
		t.Fatalf("expected 3 start attempts, got %d: %v", len(starts), starts)
	}
	wantChain := []struct{ launcher, model string }{
		{"claude", "claude-opus-4-6"},
		{"codex", "gpt-5.4"},
		{"agy", "gemini-4-neon-high"},
	}
	for i, want := range wantChain {
		if starts[i]["launcher"] != want.launcher || starts[i]["model"] != want.model {
			t.Fatalf("attempt %d started (%v, %v), want (%q, %q)", i+1, starts[i]["launcher"], starts[i]["model"], want.launcher, want.model)
		}
	}

	recs := inboxAgentPurposeHealthRecords(t, svc)
	byTarget := map[string]w.PurposeModelHealth{}
	for _, r := range recs {
		byTarget[r.Provider+"/"+r.Model] = r
	}
	if r, ok := byTarget["launcher.claude/claude-opus-4-6"]; !ok || r.TotalFailures != 1 || r.LastFailureKind != w.PurposeFailureUpstream {
		t.Fatalf("expected primary claude/claude-opus-4-6 with 1 upstream failure, got %+v (all=%+v)", r, recs)
	}
	if r, ok := byTarget["launcher.codex/gpt-5.4"]; !ok || r.TotalFailures != 1 || r.LastFailureKind != w.PurposeFailureRateLimit {
		t.Fatalf("expected backup 1 codex/gpt-5.4 with 1 rate_limit failure, got %+v (all=%+v)", r, recs)
	}
	if r, ok := byTarget["launcher.agy/gemini-4-neon-high"]; ok && r.TotalFailures > 0 {
		t.Fatalf("healthy backup 2 agy/gemini-4-neon-high must have 0 failures, got %+v", r)
	}
}
