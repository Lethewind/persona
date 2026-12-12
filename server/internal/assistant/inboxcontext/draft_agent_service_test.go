package inboxcontext_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type draftAgentStartCall struct {
	Device string
	Params map[string]any
}

type draftAgentTestHub struct {
	mu           sync.Mutex
	hello        assistant.Hello
	cfg          w.InboxConfig
	devices      []w.Device
	launchers    map[string][]proto.Launcher
	starts       []draftAgentStartCall
	stops        []map[string]any
	replies      []map[string]any
	startErr     error
	nextSessNum  int
	onStart      func(device string, params map[string]any) (string, error)
	sessionsByID map[string]proto.Session
}

func newDraftAgentTestHub(owner, locale string, cfg w.InboxConfig, aiURL, keyFile string) *draftAgentTestHub {
	return &draftAgentTestHub{
		hello: assistant.Hello{
			Owner:     owner,
			Locale:    locale,
			Assistant: w.Placement{MachineID: "mac", Machines: []string{"mac", "mac-offline"}},
			KB:        &w.KBSettings{},
			Models:    w.HubModels{AI: aiwire.Config{BaseURL: aiURL, APIKeyFile: keyFile, Model: "synthetic-model"}},
		},
		cfg: cfg,
		devices: []w.Device{
			{ID: "mac", Name: "Mac Studio", Home: "/Users/alex", Online: true, Reachable: true, ClaudeVersion: "2.1.0"},
			{ID: "mac-offline", Name: "Offline Box", Home: "/Users/alex", Online: false, Reachable: false, ClaudeVersion: "2.1.0"},
		},
		launchers: map[string][]proto.Launcher{
			"mac": {
				{Name: "claude", Agent: "claude", Source: "builtin", Assistant: true, InboxPolicy: true},
				{Name: "codex", Agent: "codex", Source: "zshrc", Assistant: true, InboxPolicy: true},
				{Name: "agy", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true, InboxPolicy: true},
				{Name: "agy-unsafe", Agent: "agy", Source: "agy", Assistant: true, BuiltinCompanion: true, InboxPolicy: false},
				{Name: "cursor", Agent: "cursor", Source: "zshrc"},
				{Name: proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef", Source: proto.ExternalLauncherSource, External: &proto.ExternalLauncher{ID: "0123456789abcdef0123456789abcdef", Name: "External Bot"}},
			},
		},
		sessionsByID: map[string]proto.Session{},
	}
}

func (h *draftAgentTestHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello, nil
}

func (h *draftAgentTestHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case w.InboxConfigMethod:
		return json.Marshal(h.cfg)
	case w.InboxReply:
		var p map[string]any
		_ = json.Unmarshal(call.Params, &p)
		h.replies = append(h.replies, p)
		return json.Marshal(w.InboxSent{MessageRef: "msg_sent_1"})
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *draftAgentTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case w.DeviceDevicesList:
		h.mu.Lock()
		devs := append([]w.Device(nil), h.devices...)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"devices": devs})
	case w.DeviceLaunchersList:
		h.mu.Lock()
		list := append([]proto.Launcher(nil), h.launchers[call.Device]...)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"launchers": list})
	case w.DeviceSessionsList:
		h.mu.Lock()
		out := make([]proto.Session, 0, len(h.sessionsByID))
		for _, s := range h.sessionsByID {
			out = append(out, s)
		}
		h.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": out})
	case w.DeviceSessionGet:
		var p struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		s, ok := h.sessionsByID[p.SessionID]
		h.mu.Unlock()
		if !ok {
			return json.Marshal(map[string]any{"ok": false})
		}
		return json.Marshal(map[string]any{"ok": true, "session": s})
	case w.DeviceAssistantSend, w.DeviceSessionStart:
		var p map[string]any
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		onStart := h.onStart
		startErr := h.startErr
		h.mu.Unlock()
		var sid string
		if onStart != nil {
			var err error
			sid, err = onStart(call.Device, p)
			if err != nil {
				return nil, err
			}
		} else if startErr != nil {
			return nil, startErr
		}
		h.mu.Lock()
		if sid == "" {
			h.nextSessNum++
			sid = "draft-sess-" + string(rune('0'+h.nextSessNum))
		}
		launcher, _ := p["launcher"].(string)
		model, _ := p["model"].(string)
		h.starts = append(h.starts, draftAgentStartCall{Device: call.Device, Params: p})
		yes := true
		h.sessionsByID[sid] = proto.Session{
			MachineID: call.Device, SessionID: sid, Launcher: launcher, Model: model,
			Status: proto.StatusWorking, State: "working",
			Capabilities: &proto.SessionCapabilities{Close: &yes, Interrupt: true},
		}
		h.mu.Unlock()
		return json.Marshal(map[string]any{
			"session_id": sid,
			"launcher":   launcher,
			"model":      model,
		})
	case "session.stop", "session.interrupt", "session.close":
		var p map[string]any
		_ = json.Unmarshal(call.Params, &p)
		h.mu.Lock()
		h.stops = append(h.stops, p)
		h.mu.Unlock()
		return json.RawMessage(`{"ok":true}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *draftAgentTestHub) Tell(string, any) error                         { return nil }
func (h *draftAgentTestHub) Broadcast(context.Context, assistant.Broadcast) {}
func (h *draftAgentTestHub) InboxChanged(context.Context, w.InboxChanged)   {}
func (h *draftAgentTestHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (h *draftAgentTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{OK: true}, nil
}
func (h *draftAgentTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}

func newDraftAgentServiceHarness(t *testing.T, owner, locale string, cfg w.InboxConfig, classifierReply string, items ...*assistant.InboxItem) (*assistant.Service, *kb.Store, *draftServiceMemStore, *draftAgentTestHub) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		reply := classifierReply
		if reply == "" {
			reply = `{"category":"general","route":"auto"}`
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": reply}},
		})
	}))
	t.Cleanup(srv.Close)

	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	kbDir := t.TempDir()
	kbStore, err := kb.NewStore(kbDir)
	if err != nil {
		t.Fatal(err)
	}
	st := newDraftServiceMemStore()
	for _, it := range items {
		seedInboxItem(t, st, it)
	}
	hub := newDraftAgentTestHub(owner, locale, cfg, srv.URL, keyFile)
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		KB:      &knowledge.Options{Dir: kbDir},
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	// Configure default machine on assistant settings (items are already seeded so initial loadInbox sees them).
	setReq := httptest.NewRequest(http.MethodPut, "/api/v1/assistant", strings.NewReader(`{"machine_id":"mac","timezone":"Asia/Shanghai"}`))
	setReq.Header.Set(assistant.RoleHeader, "full")
	setRec := httptest.NewRecorder()
	svc.ServeHTTP(setRec, setReq)
	if setRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/assistant = %d: %s", setRec.Code, setRec.Body.String())
	}
	return svc, kbStore, st, hub
}

func callDraftAgentHTTP(svc *assistant.Service, role, itemID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+itemID+"/draft-agent", strings.NewReader(body))
	if role != "" {
		req.Header.Set(assistant.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	svc.ServeHTTP(rec, req)
	return rec
}

func sampleAgentInboxItem(now time.Time) *assistant.InboxItem {
	return &assistant.InboxItem{
		ID:        "chatconn:item_alpha",
		Source:    "chatconn",
		Kind:      assistant.KindDM,
		Title:     "Alice",
		Sender:    "Alice",
		Preview:   "Can we cut the Project Alpha release on Friday?",
		Context:   "Chat: Alice\n[12-12 09:00] Alice: Can we cut the Project Alpha release on Friday?",
		Last:      "m1",
		UpdatedAt: now,
		Tier:      assistant.TierAction,
		Connector: &assistant.InboxConnector{
			Thread:   "dm:chat_alpha",
			ReplyTo:  "Reply to Alice",
			CanReply: true,
			Tags:     []connector.Tag{{Key: connector.TagSender, Value: "user_alice", Name: "Alice"}},
		},
	}
}

func TestDraftAgentEndToEndSandboxSuggestAndConfirm(t *testing.T) {
	cfg := w.InboxConfig{
		Agent: w.InboxAgentConfig{
			Enabled: false, // Automatic AI twin is disabled; on-demand draft-agent must still work and stay alive.
		},
	}
	now := time.Now().UTC().Truncate(time.Minute)
	it := sampleAgentInboxItem(now)
	svc, kbStore, _, hub := newDraftAgentServiceHarness(t, "Alex", "en", cfg, "", it)

	chatID := kb.ChatID("chatconn", "chat_alpha")
	personID := kb.PersonID("chatconn", "user_alice")
	_ = kbStore.PutProject(&kb.Project{
		Slug: "project-alpha", Name: "Project Alpha", Status: "active",
		Tagging: kb.Tagging{Importance: "P0", Relevance: 90}, OneLine: "Friday release readiness", Updated: now.Add(-time.Hour),
	})
	_ = kbStore.PutSummary(kb.KindProject, "project-alpha", "# Project Alpha\nAll release checks pass; waiting on final sign-off.")
	_ = kbStore.PutPerson(&kb.Person{
		ID: personID, Source: "chatconn", SourceID: "user_alice", Name: "Alice",
		Note: "Engineering lead for Project Alpha", Projects: []string{"project-alpha"},
		Tagging: kb.Tagging{Importance: "P0", Relevance: 85},
	})
	chat := &kb.Chat{
		ID: chatID, Source: "chatconn", SourceID: "chat_alpha", Kind: "dm", Name: "Alice",
		People: []string{personID}, Projects: []string{"project-alpha"}, LastAt: now,
	}
	_ = kbStore.PutChat(chat)
	_ = kbStore.AppendMessages(chat, []kb.Line{
		{At: now.Add(-24 * time.Hour), Sender: "我", Text: "Looks good, let's ship Friday morning."},
	})

	// 1. Trigger on-demand Agent draft with explicit agy + model + effort.
	rec := callDraftAgentHTTP(svc, "full", it.ID, `{"instruction":"Confirm Friday morning release","launcher":"agy","model":"claude-sonnet-4-6","effort":"high"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST draft-agent = %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Item    assistant.InboxItem `json:"item"`
		Session struct {
			MachineID string `json:"machine_id"`
			SessionID string `json:"session_id"`
		} `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Session.MachineID != "mac" || resp.Session.SessionID == "" {
		t.Fatalf("unexpected session ref: %+v", resp.Session)
	}
	if resp.Item.Agent != nil {
		t.Fatalf("on-demand draft-agent must attach to Handoffs, not item.Agent: %+v", resp.Item.Agent)
	}
	if len(resp.Item.Handoffs) != 1 || resp.Item.Handoffs[0].SessionID != resp.Session.SessionID {
		t.Fatalf("expected Handoffs entry for %s, got %+v", resp.Session.SessionID, resp.Item.Handoffs)
	}

	// Verify captured start RPC parameters & enriched prompt in owner timezone.
	hub.mu.Lock()
	if len(hub.starts) != 1 {
		hub.mu.Unlock()
		t.Fatalf("starts = %d, want 1", len(hub.starts))
	}
	startParams := hub.starts[0].Params
	hub.mu.Unlock()
	if startParams["launcher"] != "agy" || startParams["model"] != "claude-sonnet-4-6" || startParams["effort"] != "high" {
		t.Fatalf("unexpected start params: launcher=%v model=%v effort=%v", startParams["launcher"], startParams["model"], startParams["effort"])
	}
	promptText, _ := startParams["text"].(string)
	for _, want := range []string{"Confirm Friday morning release", "Project Alpha", "Engineering lead for Project Alpha", "Looks good, let's ship Friday morning.", "inbox_suggest"} {
		if !strings.Contains(promptText, want) {
			t.Fatalf("prompt missing %q:\n%s", want, promptText)
		}
	}

	// 2. Verify OriginInbox sandbox: agent_start is refused for this drafting session.
	blocked := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "agent_start",
		Arguments: json.RawMessage(`{"machine_id":"mac","prompt":"run something"}`),
		MachineID: "mac",
		SessionID: resp.Session.SessionID,
	})
	if !blocked.IsError {
		t.Fatalf("expected OriginInbox sandbox to block agent_start, got %+v", blocked)
	}

	// 3. Even if inbox twin is toggled off / refreshed, handoff stays alive and inbox_suggest writes back WITHOUT auto-sending.
	if err := svc.InboxCollected(t.Context(), w.InboxRound{Round: w.RoundPoll}); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}
	suggestArgs, _ := json.Marshal(map[string]any{
		"item": it.ID,
		"kind": "reply",
		"text": "Yes, Friday morning works—all Project Alpha release checks are green.",
		"note": "Verified Project Alpha status from KB.",
	})
	sugRes := svc.Tool(t.Context(), assistant.ToolCall{
		Name:      "inbox_suggest",
		Arguments: suggestArgs,
		MachineID: "mac",
		SessionID: resp.Session.SessionID,
	})
	if sugRes.IsError {
		t.Fatalf("inbox_suggest failed: %+v", sugRes)
	}

	// Verify nothing was auto-sent.
	hub.mu.Lock()
	sentBeforeConfirm := len(hub.replies)
	hub.mu.Unlock()
	if sentBeforeConfirm != 0 {
		t.Fatalf("draft-agent suggestion must never auto-send; sent=%d", sentBeforeConfirm)
	}

	// 4. Owner confirms with edited text -> sends reply once.
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/inbox/"+it.ID, nil)
	getReq.Header.Set(assistant.RoleHeader, "full")
	getRec := httptest.NewRecorder()
	svc.ServeHTTP(getRec, getReq)
	var itemDetail struct {
		Suggestion *struct {
			Version int    `json:"version"`
			Kind    string `json:"kind"`
			Text    string `json:"text"`
		} `json:"suggestion"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &itemDetail); err != nil || itemDetail.Suggestion == nil {
		t.Fatalf("expected suggestion on item, got %d %s", getRec.Code, getRec.Body.String())
	}
	confirmBody, _ := json.Marshal(map[string]any{
		"version": itemDetail.Suggestion.Version,
		"action":  "confirm",
		"text":    "Yes, Friday 10:00 works—Project Alpha checks are green.",
	})
	confirmReq := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+it.ID+"/suggestion", strings.NewReader(string(confirmBody)))
	confirmReq.Header.Set(assistant.RoleHeader, "full")
	confirmRec := httptest.NewRecorder()
	svc.ServeHTTP(confirmRec, confirmReq)
	if confirmRec.Code != http.StatusOK {
		t.Fatalf("confirm suggestion = %d: %s", confirmRec.Code, confirmRec.Body.String())
	}
	hub.mu.Lock()
	sentAfterConfirm := len(hub.replies)
	hub.mu.Unlock()
	if sentAfterConfirm != 1 {
		t.Fatalf("expected 1 sent reply after owner confirm, got %d", sentAfterConfirm)
	}
}

func TestDraftAgentGuardsValidationAndPolicies(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)

	t.Run("role, item state, tier, launcher, effort, and machine validation", func(t *testing.T) {
		it := sampleAgentInboxItem(now)
		svc, _, st, hub := newDraftAgentServiceHarness(t, "Alex", "en", w.InboxConfig{}, "", it)

		// Configure a model profile with a "core" tier so tier picking is exercised.
		if err := st.PutSetting(t.Context(), models.ModelProfilesKey, models.ModelProfiles{
			Revision: 1,
			Profiles: []models.ModelProfile{{
				ID: "p1", Name: "Default",
				Tiers: map[string]models.ModelTier{
					"core": {Launcher: "codex", Model: "gpt-5.4", Effort: "medium"},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(t.Context(), models.ModelProfileStateKey, models.ModelProfileState{Active: "p1"}); err != nil {
			t.Fatal(err)
		}

		// answer_only role -> 403
		if rec := callDraftAgentHTTP(svc, "answer_only", it.ID, `{}`); rec.Code != http.StatusForbidden {
			t.Fatalf("answer_only status = %d, want 403", rec.Code)
		}
		// missing item -> 404
		if rec := callDraftAgentHTTP(svc, "full", "missing-id", `{}`); rec.Code != http.StatusNotFound {
			t.Fatalf("missing item status = %d, want 404", rec.Code)
		}
		// invalid effort -> 400
		if rec := callDraftAgentHTTP(svc, "full", it.ID, `{"effort":"invalid"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid effort status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		// unknown tier -> 400
		if rec := callDraftAgentHTTP(svc, "full", it.ID, `{"tier":"nonexistent"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("unknown tier status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		// non-headless / non-inbox / external launchers -> 400
		extLauncher := proto.ExternalLauncherPrefix + "0123456789abcdef0123456789abcdef"
		for _, badLauncher := range []string{"cursor", "agy-unsafe", extLauncher} {
			if rec := callDraftAgentHTTP(svc, "full", it.ID, `{"launcher":"`+badLauncher+`"}`); rec.Code != http.StatusBadRequest {
				t.Fatalf("launcher %q status = %d, want 400: %s", badLauncher, rec.Code, rec.Body.String())
			}
		}
		// missing launcher on machine -> 409 launcher_missing
		if rec := callDraftAgentHTTP(svc, "full", it.ID, `{"launcher":"missing-launcher"}`); rec.Code != http.StatusConflict {
			t.Fatalf("missing launcher status = %d, want 409: %s", rec.Code, rec.Body.String())
		}
		// unknown explicit machine_id -> 400
		if rec := callDraftAgentHTTP(svc, "full", it.ID, `{"machine_id":"ghost-box"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("unknown machine status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		// valid tier pick via extension role -> 200 and resolves codex / gpt-5.4 / medium
		rec := callDraftAgentHTTP(svc, "extension", it.ID, `{"tier":"core"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("tier pick via extension role = %d: %s", rec.Code, rec.Body.String())
		}
		hub.mu.Lock()
		lastStart := hub.starts[len(hub.starts)-1].Params
		hub.mu.Unlock()
		if lastStart["launcher"] != "codex" || lastStart["model"] != "gpt-5.4" || lastStart["effort"] != "medium" {
			t.Fatalf("tier start params = %v", lastStart)
		}

		// Offline machine -> 503
		if rec := callDraftAgentHTTP(svc, "full", it.ID, `{"machine_id":"mac-offline"}`); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("offline machine status = %d, want 503: %s", rec.Code, rec.Body.String())
		}

		// Done item -> 409 inbox_item_done
		doneReq := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+it.ID+"/done", strings.NewReader(`{"done":true}`))
		doneReq.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(httptest.NewRecorder(), doneReq)
		rec = callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "inbox_item_done") {
			t.Fatalf("done item = %d %s, want 409 inbox_item_done", rec.Code, rec.Body.String())
		}
	})

	t.Run("visibility exclusion blocks draft-agent and starts nothing", func(t *testing.T) {
		cfg := w.InboxConfig{
			Visibility: &w.InboxVisibilityConfig{
				Sources:     []string{"chatconn"},
				Chats:       []string{"dm:chat_alpha"},
				DirectChats: true,
			},
		}
		it := sampleAgentInboxItem(now)
		svc, _, _, hub := newDraftAgentServiceHarness(t, "Alex", "en", cfg, "", it)

		rec := callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("visibility excluded status = %d, want 403: %s", rec.Code, rec.Body.String())
		}
		hub.mu.Lock()
		starts := len(hub.starts)
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("expected 0 starts for visibility-excluded item, got %d", starts)
		}
	})

	t.Run("source_only ReadProfile omits KB context, owner style, and KnowledgeDir", func(t *testing.T) {
		cfg := w.InboxConfig{
			Agent: w.InboxAgentConfig{ReadProfile: "source_only"},
		}
		it := sampleAgentInboxItem(now)
		svc, kbStore, _, hub := newDraftAgentServiceHarness(t, "Alex", "en", cfg, "", it)
		_ = kbStore.PutProject(&kb.Project{
			Slug: "secret-proj", Name: "Secret Project", Status: "active",
			Tagging: kb.Tagging{Importance: "P0", Relevance: 90}, OneLine: "Confidential roadmap", Updated: now,
		})

		rec := callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("source_only draft-agent = %d: %s", rec.Code, rec.Body.String())
		}
		hub.mu.Lock()
		promptText, _ := hub.starts[0].Params["text"].(string)
		hub.mu.Unlock()
		if strings.Contains(promptText, "Secret Project") || strings.Contains(promptText, "kb_search") {
			t.Fatalf("source_only prompt leaked KB context or kb_search:\n%s", promptText)
		}
	})
}

func TestDraftAgentConcurrencyRollbackOrphanAndFastSuggest(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)

	t.Run("concurrent double-click returns 409 and start failure rolls back cleanly", func(t *testing.T) {
		it := sampleAgentInboxItem(now)
		svc, _, _, hub := newDraftAgentServiceHarness(t, "Alex", "en", w.InboxConfig{}, "", it)

		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		hub.mu.Lock()
		hub.onStart = func(string, map[string]any) (string, error) {
			once.Do(func() { close(started) })
			<-release
			return "", errors.New("temporary launcher failure")
		}
		hub.mu.Unlock()

		firstDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			firstDone <- callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		}()
		select {
		case <-started:
		case early := <-firstDone:
			t.Fatalf("first request returned early before start: %d %s", early.Code, early.Body.String())
		}

		// Second concurrent request while first is in flight -> 409 draft_agent_in_progress.
		second := callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		if second.Code != http.StatusConflict || !strings.Contains(second.Body.String(), "draft_agent_in_progress") {
			t.Fatalf("concurrent second click = %d %s, want 409 draft_agent_in_progress", second.Code, second.Body.String())
		}

		// Let first fail; tracker must release so a retry succeeds.
		close(release)
		first := <-firstDone
		if first.Code == http.StatusOK {
			t.Fatalf("expected failure on first start, got 200")
		}

		hub.mu.Lock()
		hub.onStart = nil
		hub.mu.Unlock()
		retry := callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		if retry.Code != http.StatusOK {
			t.Fatalf("retry after rollback = %d: %s", retry.Code, retry.Body.String())
		}
	})

	t.Run("item closed while Start in flight triggers orphan hard-brake and returns 409", func(t *testing.T) {
		it := sampleAgentInboxItem(now)
		svc, _, _, hub := newDraftAgentServiceHarness(t, "Alex", "en", w.InboxConfig{}, "", it)

		started := make(chan struct{})
		release := make(chan struct{})
		stopSeen := make(chan struct{}, 1)
		hub.mu.Lock()
		hub.onStart = func(string, map[string]any) (string, error) {
			close(started)
			<-release
			return "orphan-sess-1", nil
		}
		hub.mu.Unlock()

		resCh := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			resCh <- callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		}()
		select {
		case <-started:
		case early := <-resCh:
			t.Fatalf("start returned early: %d %s", early.Code, early.Body.String())
		}

		// Close item while Start is still in flight.
		doneReq := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+it.ID+"/done", strings.NewReader(`{"done":true}`))
		doneReq.Header.Set(assistant.RoleHeader, "full")
		svc.ServeHTTP(httptest.NewRecorder(), doneReq)

		close(release)
		rec := <-resCh
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "inbox_item_done") {
			t.Fatalf("closed during start = %d %s, want 409 inbox_item_done", rec.Code, rec.Body.String())
		}

		// Verify no handoff was recorded on the closed item.
		getReq := httptest.NewRequest(http.MethodGet, "/api/v1/inbox/"+it.ID, nil)
		getReq.Header.Set(assistant.RoleHeader, "full")
		getRec := httptest.NewRecorder()
		svc.ServeHTTP(getRec, getReq)
		var detail assistant.InboxItem
		_ = json.Unmarshal(getRec.Body.Bytes(), &detail)
		if len(detail.Handoffs) != 0 {
			t.Fatalf("closed item must not record orphaned handoff, got %+v", detail.Handoffs)
		}

		// Wait boundedly for async orphan hard-brake stop call via ticker/timer.
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			hub.mu.Lock()
			stopped := len(hub.stops) > 0
			hub.mu.Unlock()
			if stopped {
				select {
				case stopSeen <- struct{}{}:
				default:
				}
				break
			}
			select {
			case <-deadline.C:
				t.Fatal("expected orphan hard-brake stop/interrupt RPC for orphan-sess-1")
			case <-tick.C:
			}
		}
		<-stopSeen
	})

	t.Run("fast agent calling inbox_suggest while start is committing succeeds without race", func(t *testing.T) {
		it := sampleAgentInboxItem(now)
		svc, _, _, hub := newDraftAgentServiceHarness(t, "Alex", "en", w.InboxConfig{}, "", it)

		started := make(chan struct{})
		release := make(chan struct{})
		hub.mu.Lock()
		hub.onStart = func(string, map[string]any) (string, error) {
			close(started)
			<-release
			return "fast-sess-1", nil
		}
		hub.mu.Unlock()

		httpDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			httpDone <- callDraftAgentHTTP(svc, "full", it.ID, `{}`)
		}()
		select {
		case <-started:
		case early := <-httpDone:
			t.Fatalf("start returned early: %d %s", early.Code, early.Body.String())
		}

		// Fast agent invokes inbox_suggest before session.start has returned and committed Handoffs.
		suggestDone := make(chan proto.ToolResult, 1)
		go func() {
			args, _ := json.Marshal(map[string]any{
				"item": it.ID,
				"kind": "reply",
				"text": "Fast draft reply ready for review.",
			})
			suggestDone <- svc.Tool(t.Context(), assistant.ToolCall{
				Name:      "inbox_suggest",
				Arguments: args,
				MachineID: "mac",
				SessionID: "fast-sess-1",
			})
		}()

		// Release session.start so Handoffs commits and unblocks inbox_suggest.
		close(release)
		rec := <-httpDone
		if rec.Code != http.StatusOK {
			t.Fatalf("draft-agent start = %d: %s", rec.Code, rec.Body.String())
		}
		res := <-suggestDone
		if res.IsError {
			t.Fatalf("fast inbox_suggest failed: %+v", res)
		}
	})
}
