package inboxview_test

import (
	"context"
	"encoding/json"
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
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestConnectorChatIDAndConnectorKBChat(t *testing.T) {
	cases := []struct {
		name    string
		source  string
		thread  string
		tags    []connector.Tag
		subChat string
		isSub   bool
		want    string
	}{
		{
			name:   "dm thread resolves connector chat",
			source: "chatconn",
			thread: "dm:chat_1001",
			want:   kb.ChatID("chatconn", "chat_1001"),
		},
		{
			name:   "TagChat takes precedence over thread",
			source: "chatconn",
			thread: "group:chat_old:topic_1",
			tags:   []connector.Tag{{Key: connector.TagChat, Value: "chat_2001", Name: "Engineering"}},
			want:   kb.ChatID("chatconn", "chat_2001"),
		},
		{
			name:   "group thread prefix resolves chat id",
			source: "chatconn",
			thread: "group:chat_2002:topic_3001",
			want:   kb.ChatID("chatconn", "chat_2002"),
		},
		{
			name:   "source chat prefix resolves chat id",
			source: "larkcli",
			thread: "larkcli:chat:oc_chat_3001",
			want:   kb.ChatID("larkcli", "oc_chat_3001"),
		},
		{
			name:   "non-messaging connector thread returns empty",
			source: "github",
			thread: "org/repo#42",
			want:   "",
		},
		{
			name:   "unrecognized bare thread returns empty",
			source: "example",
			thread: "x",
			want:   "",
		},
		{
			name:   "malformed dm thread with extra colon returns empty",
			source: "chatconn",
			thread: "dm:a:b",
			want:   "",
		},
		{
			name:   "malformed group thread without topic separator returns empty",
			source: "chatconn",
			thread: "group:onlychat",
			want:   "",
		},
		{
			name:    "subscription uses declared archive chat when present",
			source:  "sub_news",
			thread:  "sub:sub_news:t1",
			subChat: "tabc",
			isSub:   true,
			want:    kb.ChatID("sub_news", "tabc"),
		},
		{
			name:    "subscription with archive off returns empty even if thread looks like dm",
			source:  "sub_news",
			thread:  "dm:chat_9999",
			subChat: "",
			isSub:   true,
			want:    "",
		},
		{
			name:   "empty source returns empty",
			source: "",
			thread: "dm:chat_1001",
			want:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := inboxview.ConnectorKBChat(tc.source, tc.thread, tc.tags, tc.subChat, tc.isSub)
			if got != tc.want {
				t.Fatalf("ConnectorKBChat() = %q, want %q", got, tc.want)
			}
		})
	}
}

type draftTestHub struct {
	testHub
	hello assistant.Hello
}

func (h draftTestHub) Hello(context.Context) (assistant.Hello, error) { return h.hello, nil }

func TestDraftReplyUses4096MaxTokensAndResolvesConnectorChat(t *testing.T) {
	var mu sync.Mutex
	var maxTokensSeen []int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(rw, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		maxTokensSeen = append(maxTokensSeen, body.MaxTokens)
		mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(rw).Encode(map[string]any{
			"content": []map[string]any{{"type": "text", "text": "Sounds good, I will send the notes over this afternoon."}},
		})
	}))
	t.Cleanup(llmSrv.Close)

	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := draftTestHub{
		hello: assistant.Hello{
			Owner:  "Alex",
			Locale: "en",
			Models: w.HubModels{AI: aiwire.Config{BaseURL: llmSrv.URL, APIKeyFile: keyFile, Model: "synthetic-model"}},
		},
	}
	svc := assistant.New(assistant.Options{Hub: hub, Modules: []modapi.Module{}})

	now := time.Now().UTC().Truncate(time.Second)
	round := w.InboxRound{
		Round: "poll",
		Sources: []w.InboxSource{{
			ID:        "chatconn",
			Name:      "Chat",
			Extension: true,
			Counts:    true,
			Things: []connector.InboxThing{{
				Thread:   "dm:chat_1001",
				Kind:     "dm",
				Title:    "Jordan",
				Sender:   "Jordan",
				Preview:  "Could you share the design notes?",
				Context:  "Jordan: Could you share the design notes?",
				Last:     "m1",
				At:       now,
				CanReply: true,
				Tier:     connector.TierAction,
			}},
		}},
	}
	if err := svc.InboxCollected(t.Context(), round); err != nil {
		t.Fatalf("InboxCollected: %v", err)
	}

	var list struct {
		Items []assistant.InboxItem `json:"items"`
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/inbox?sources=all", nil)
	res := httptest.NewRecorder()
	svc.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/inbox = %d: %s", res.Code, res.Body.String())
	}
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("expected 1 inbox item, got %d: %s", len(list.Items), res.Body.String())
	}

	draftReq := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+list.Items[0].ID+"/draft", strings.NewReader(`{"instruction":"Keep it concise"}`))
	draftRes := httptest.NewRecorder()
	svc.ServeHTTP(draftRes, draftReq)
	if draftRes.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/inbox/{id}/draft = %d: %s", draftRes.Code, draftRes.Body.String())
	}

	mu.Lock()
	seen := append([]int(nil), maxTokensSeen...)
	mu.Unlock()
	if len(seen) == 0 {
		t.Fatal("expected draft request to call the model")
	}
	if got := seen[len(seen)-1]; got != 4096 {
		t.Fatalf("draft max_tokens = %d, want 4096 (all calls: %v)", got, seen)
	}
}
