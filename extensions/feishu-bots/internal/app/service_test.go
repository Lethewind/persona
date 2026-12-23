package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/proactive"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
)

func TestEndToEndNonMainIsolationPromptShadowAndConfirm(t *testing.T) {
	var mu sync.Mutex
	var startedPayloads []map[string]any
	var sentFeishu []map[string]any
	var repliesFeishu []map[string]any

	// Fake Persona Hub HTTP server: verifies main=false, captures prompts, returns canned answers.
	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			startedPayloads = append(startedPayloads, body)
			idx := len(startedPayloads)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"machine_id": "devbox",
				"session_id": "sess-" + string(rune('0'+idx)),
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			mu.Lock()
			idx := len(startedPayloads)
			mu.Unlock()
			replyText := "Root cause verified: Redis timeout on shard 3"
			if idx == 3 {
				replyText = "NO_REPLY"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{
					{"role": "assistant", "kind": "text", "text": replyText},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeHub.Close()

	// Fake Feishu Open Platform server.
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages") && strings.HasSuffix(r.URL.Path, "/reply"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			repliesFeishu = append(repliesFeishu, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_reply_1"}})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages") && strings.Contains(r.URL.Path, "/reactions"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"reaction_id": "rx_1"}})
		case strings.HasPrefix(r.URL.Path, "/open-apis/im/v1/messages"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			sentFeishu = append(sentFeishu, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"message_id": "om_dm_1"}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := store.NewKeyRing("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetKeyRing(kr); err != nil {
		t.Fatal(err)
	}
	botCfg, err := st.UpsertBot(store.BotConfig{
		ID:           "sre-bot",
		Name:         "SRE Bot",
		Enabled:      true,
		AppID:        "cli_sre",
		AppSecret:    "sec_sre",
		Domain:       "feishu",
		OwnerOpenID:  "ou_owner",
		SystemPrompt: "CUSTOM_SRE_PROMPT_MARKER",
		RouteMode:    store.RoutePerThread,
		PermitMode:   store.PermitAskOwner,
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := New("0.1.0", nil)
	svc.store = st
	svc.hub = hub.New(fakeHub.URL, "hub-token")

	client := feishu.NewClient(botCfg.AppID, botCfg.AppSecret, "feishu").WithBaseURL(fakeFeishu.URL)
	runner := &botRunner{cfg: botCfg, client: client, chatCache: map[string]cachedChat{}}

	// 1. L1 shadow research runs silently (zero Feishu posts) and caches brief.
	chat := feishu.ChatInfo{ChatID: "oc_oncall", Name: "Oncall Group", ChatMode: "group"}
	svc.runProactiveTurn(botCfg, runner, chat, "om_src_1", "", "", "prod 502 error timeout", proactive.MatchResult{
		Rule:    store.TriggerRule{ID: "r-shadow", Mode: store.ModeShadow},
		Mode:    store.ModeShadow,
		Matched: true,
	}, func(bool) {})

	mu.Lock()
	if len(repliesFeishu) != 0 || len(sentFeishu) != 0 {
		t.Fatalf("L1 shadow must not post to Feishu, got replies=%d sent=%d", len(repliesFeishu), len(sentFeishu))
	}
	if len(startedPayloads) != 1 || startedPayloads[0]["main"] != false {
		t.Fatalf("conversation must run with main=false: %+v", startedPayloads)
	}
	if p, _ := startedPayloads[0]["prompt"].(string); !strings.Contains(p, "CUSTOM_SRE_PROMPT_MARKER") {
		t.Fatalf("bot dedicated system prompt missing: %s", p)
	}
	mu.Unlock()

	// 2. Owner @-mention recalls cached L1 shadow brief and posts reply card.
	var ev feishu.MessageEvent
	ev.Sender.SenderID.OpenID = "ou_owner"
	ev.Sender.SenderType = "user"
	ev.Message.MessageID = "om_at_1"
	ev.Message.ChatID = "oc_oncall"
	ev.Message.ChatType = "group"
	ev.Message.ParentID = "om_src_1"
	svc.runInteractiveTurn(botCfg, runner, ev, "帮我看下怎么回事")

	mu.Lock()
	if len(startedPayloads) != 2 {
		t.Fatalf("expected 2nd conversation start, got %d", len(startedPayloads))
	}
	p2, _ := startedPayloads[1]["prompt"].(string)
	if !strings.Contains(p2, "<shadow-triage-cache>") || !strings.Contains(p2, "Redis timeout on shard 3") {
		t.Fatalf("expected L1 shadow brief to be recalled into @mention prompt, got: %s", p2)
	}
	if len(repliesFeishu) != 1 {
		t.Fatalf("expected 1 reply card to group, got %d", len(repliesFeishu))
	}
	mu.Unlock()

	// 3. L2.5 triage returning NO_REPLY leaves zero trace in Feishu.
	svc.runProactiveTurn(botCfg, runner, chat, "om_noise", "", "", "just chatting", proactive.MatchResult{
		Rule:    store.TriggerRule{ID: "r-triage", Mode: store.ModeTriage},
		Mode:    store.ModeTriage,
		Matched: true,
	}, func(bool) {})

	mu.Lock()
	if len(repliesFeishu) != 1 {
		t.Fatalf("NO_REPLY triage must not post to Feishu, replies=%d", len(repliesFeishu))
	}
	mu.Unlock()

	// 4. L2 confirm sends DM card to owner, and clicking confirm_send posts to original group.
	svc.runProactiveTurn(botCfg, runner, chat, "om_err_2", "", "", "500 error on checkout", proactive.MatchResult{
		Rule:    store.TriggerRule{ID: "r-confirm", Mode: store.ModeConfirm},
		Mode:    store.ModeConfirm,
		Matched: true,
	}, func(bool) {})

	mu.Lock()
	if len(sentFeishu) != 1 {
		t.Fatalf("L2 confirm must send 1 DM card to owner, got %d", len(sentFeishu))
	}
	cardContent, _ := sentFeishu[0]["content"].(string)
	mu.Unlock()

	if !strings.Contains(cardContent, "confirm_send") {
		t.Fatalf("expected confirm_send button in DM card: %s", cardContent)
	}

	// Verify store confirm claiming works cleanly.
	cf, err := st.SaveConfirm(store.PendingConfirm{
		BotID:           botCfg.ID,
		ChatID:          chat.ChatID,
		SourceMessageID: "om_err_2",
		Draft:           "Verified fix deployed.",
	})
	if err != nil {
		t.Fatal(err)
	}
	var actionEv feishu.CardActionEvent
	actionEv.Operator.OpenID = "ou_owner"
	actionEv.Action.Value = map[string]string{"action": "confirm_send", "id": cf.ID}
	svc.handleCardAction(context.Background(), runner, actionEv)
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	if len(repliesFeishu) != 2 {
		t.Fatalf("expected approved L2 confirm to post reply to original group, replies=%d", len(repliesFeishu))
	}
	mu.Unlock()
}

func TestMeetingActivityEventDispatchEndToEnd(t *testing.T) {
	var mu sync.Mutex
	var meetingReplies []map[string]any

	fakeHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/assistant/conversations":
			_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "mt-s1"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/info"):
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "done"})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/items"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"items": []map[string]any{{"role": "assistant", "kind": "text", "text": "Read-only meeting answer."}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer fakeHub.Close()

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]string{"meeting_id": "mt_push_1"}})
		case "/open-apis/vc/v1/bots/message":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			meetingReplies = append(meetingReplies, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	botCfg, err := st.UpsertBot(store.BotConfig{
		ID:      "mt-bot",
		Name:    "MeetingBot",
		Enabled: true,
		AppID:   "cli_mt",
		Domain:  "feishu",
		Meeting: store.MeetingConfig{
			QAEnabled:     true,
			WakeKeywords:  []string{"小助"},
			QACooldownSec: 10,
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	svc := New("0.1.0", nil)
	svc.store = st
	svc.hub = hub.New(fakeHub.URL, "hub-tok")
	svc.meeting = meeting.NewManager(st, svc.hub, nil)

	client := feishu.NewClient("cli_mt", "sec_mt", "feishu").WithBaseURL(fakeFeishu.URL)
	runner := &botRunner{
		cfg:       botCfg,
		client:    client,
		info:      feishu.BotInfo{OpenID: "ou_mt_bot", AppName: "MeetingBot"},
		chatCache: map[string]cachedChat{},
	}

	if _, err := svc.meeting.JoinByNumber(context.Background(), botCfg, client, "555666777", "", "Push Event Meeting"); err != nil {
		t.Fatalf("JoinByNumber failed: %v", err)
	}

	payload := []byte(`{
		"schema": "2.0",
		"header": {"event_id": "hdr_act_1", "event_type": "vc.bot.meeting_activity_v1", "app_id": "cli_mt"},
		"event": {
			"meeting_id": "mt_push_1",
			"activity_event_type": "chat_message",
			"sender_name": "Alice",
			"sender_open_id": "ou_alice",
			"text": "小助，现在进度如何？"
		}
	}`)
	if _, err := svc.onFeishuPayload(context.Background(), runner, payload); err != nil {
		t.Fatalf("onFeishuPayload failed: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(meetingReplies)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	mu.Lock()
	if len(meetingReplies) != 1 || meetingReplies[0]["content"] != "Read-only meeting answer." {
		t.Fatalf("expected 1 meeting chat reply from push dispatch, got %+v", meetingReplies)
	}
	mu.Unlock()

	_ = svc.meeting.Leave(context.Background(), "mt-bot", "mt_push_1")
	time.Sleep(50 * time.Millisecond)
}
