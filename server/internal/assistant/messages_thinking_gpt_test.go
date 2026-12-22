package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/topics"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// memConversationTopicStore satisfies conversationTopicStore in memory so conversation-topic
// model-wire tests run without requiring a live Postgres instance.
type memConversationTopicStore struct {
	logicalConversationStore
	mu       sync.Mutex
	logical  *db.LogicalConversation
	snapshot *db.AssistantConversationTopicSnapshot
}

func (m *memConversationTopicStore) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.logical == nil {
		return nil, nil
	}
	copied := *m.logical
	return &copied, nil
}

func (m *memConversationTopicStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}

func (m *memConversationTopicStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}

func (m *memConversationTopicStore) AssistantConversationTopics(context.Context, db.AssistantConversationTopicKey) (*db.AssistantConversationTopicSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshot == nil {
		return nil, nil
	}
	copied := *m.snapshot
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), m.snapshot.Topics...)
	return &copied, nil
}

func (m *memConversationTopicStore) ApplyAssistantConversationTopicsAutomatic(_ context.Context, _ db.AssistantConversationTopicKey, expected int64, board db.AssistantConversationTopicBoardRow, topics []db.AssistantConversationTopicRow, _ ...string) (*db.AssistantConversationTopicSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.snapshot != nil && m.snapshot.Board.Version != expected {
		return nil, db.ErrAssistantConversationTopicVersion
	}
	board.Version = expected + 1
	m.snapshot = &db.AssistantConversationTopicSnapshot{
		Board:  board,
		Topics: append([]db.AssistantConversationTopicRow(nil), topics...),
	}
	copied := *m.snapshot
	copied.Topics = append([]db.AssistantConversationTopicRow(nil), m.snapshot.Topics...)
	return &copied, nil
}

func (m *memConversationTopicStore) ApplyAssistantConversationTopicUserAdd(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

func (m *memConversationTopicStore) ApplyAssistantConversationTopicUserPatch(context.Context, db.AssistantConversationTopicKey, int64, db.AssistantConversationTopicRow) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

func (m *memConversationTopicStore) MarkAssistantConversationTopicsStale(context.Context, db.AssistantConversationTopicKey, int64, time.Time) (*db.AssistantConversationTopicSnapshot, error) {
	return nil, nil
}

// TestGPTMessagesDisableThinkingSucceedsForAgentTitleAndConversationTopics verifies that when kb
// uses a non-Claude model through an Anthropic-compatible Messages gateway:
//   - with declared low..max efforts and a gateway rejecting thinking.disabled, both fall back to (cached) low;
//   - without catalog efforts when the gateway rejects thinking.disabled with HTTP 400, agent.title strips thinking
//     and retries once, caches the rejection for 1h, and conversation topics omits thinking with zero 400 round-trip;
//   - without catalog efforts when the gateway accepts thinking.disabled, both calls send thinking.type=disabled.
func TestGPTMessagesDisableThinkingSucceedsForAgentTitleAndConversationTopics(t *testing.T) {
	const unsupportedNone = `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported value: 'none' is not supported with the 'gpt-6-astra' model. Supported values are: 'low', 'medium', 'high', 'xhigh', and 'max'."}}`

	for _, tc := range []struct {
		name              string
		model             string
		models            []proto.ProviderModel
		rejectThinking    bool
		wantRequests      int
		wantFirstThinking bool
		wantLaterThinking bool
		wantEffortSent    string // expected output_config.effort, or "" if omitted
	}{
		{
			name:              "with catalog efforts tries thinking.disabled, then the lowest supported effort once rejected",
			model:             "gpt-6-astra",
			models:            []proto.ProviderModel{{ID: "gpt-6-astra", Efforts: []string{"low", "medium", "high", "xhigh", "max"}}},
			rejectThinking:    true,
			wantRequests:      3, // attempt 1 (thinking.disabled -> 400), retry (low -> 200), call 2 (cached -> low -> 200)
			wantFirstThinking: true,
			wantEffortSent:    "low",
		},
		{
			name:              "without catalog efforts retries rejected thinking.disabled and caches for 1h",
			model:             "gpt-6-astra",
			models:            nil,
			rejectThinking:    true,
			wantRequests:      3, // attempt 1 (thinking.disabled -> 400), retry (stripped -> 200), call 2 (cached -> 200)
			wantFirstThinking: true,
		},
		{
			name:              "without catalog efforts sends thinking.disabled when gateway accepts it",
			model:             "custom/fast-model",
			models:            nil,
			rejectThinking:    false,
			wantRequests:      2,
			wantFirstThinking: true,
			wantLaterThinking: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu     sync.Mutex
				bodies []map[string]any
			)
			replyText := "Fix Login Crash"
			gateway := httptest.NewServer(noCatalog(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				mu.Lock()
				bodies = append(bodies, body)
				text := replyText
				mu.Unlock()
				if tc.rejectThinking && body["thinking"] != nil {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = fmt.Fprint(w, unsupportedNone)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"content":     []any{map[string]any{"type": "text", "text": text}},
					"stop_reason": "end_turn",
				})
			}))
			defer gateway.Close()

			s, mux := launcherTestService(t)
			saved, _ := json.Marshal(map[string]any{
				"name":     "compat-gw",
				"kind":     "api",
				"api":      "messages",
				"base_url": gateway.URL,
				"model":    tc.model,
				"api_key":  fakeKey,
				"models":   tc.models,
			})
			if code, raw := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(saved)); code != http.StatusOK {
				t.Fatalf("create provider: %d %s", code, raw)
			}
			if r := modelRequest(s, http.MethodPatch, "kb", fmt.Sprintf(`{"revision":0,"provider":"launcher.compat-gw","model":%q}`, tc.model)); r.Code != http.StatusOK {
				t.Fatalf("bind kb: %d %s", r.Code, r.Body.String())
			}

			// 1. agent.title inherits kb and passes DisableThinking: true.
			if gotTitle := s.tabNameWithTimeout(context.Background(), "fix the login crash on startup", 5*time.Second); gotTitle != "Fix Login Crash" {
				t.Fatalf("agent.title = %q, want Fix Login Crash", gotTitle)
			}

			// 2. conversation topics uses kb directly and passes DisableThinking: true + BoundOutput: true.
			mu.Lock()
			replyText = `{"goal":"Ship release","topics":[{"id":"t1","title":"Pick release date","status":"needs_action","source_item_id":"m1"}]}`
			mu.Unlock()

			fh := s.hub.(*fakeHub)
			rt := &historyRuntime{
				history: "h1",
				items:   []proto.Item{{ID: "item-1", Seq: 1, TS: time.Now().UTC(), Role: "user", Kind: proto.KindText, Text: "Pick the release date"}},
			}
			fh.answerNode(DeviceSessionItems, rt.page)
			var logical db.LogicalConversation
			if err := json.Unmarshal([]byte(`{"machine_id":"server","session_id":"side-chat","history":"h1","epoch":1,"projection_version":1,"segments":[{"id":"seg-1","ordinal":1,"machine_id":"server","session_id":"side-chat","engine":"claude","source_history":"h1","state":"active"}]}`), &logical); err != nil {
				t.Fatal(err)
			}
			topicStore := &memConversationTopicStore{logical: &logical}
			resolved := topics.ConversationTopicResolved{
				Key: db.AssistantConversationTopicKey{
					MachineID:             "server",
					LogicalConversationID: "conv-gpt-1",
				},
				Logical: &logical,
				Store:   topicStore,
			}
			if err := s.topics().Organize(context.Background(), resolved); err != nil {
				t.Fatalf("organizeConversationTopics: %v", err)
			}
			snap, err := topicStore.AssistantConversationTopics(context.Background(), resolved.Key)
			if err != nil || snap == nil || snap.Board.Freshness != "fresh" || snap.Board.Goal != "Ship release" || len(snap.Topics) != 1 {
				t.Fatalf("conversation topics board = %+v, err=%v; want fresh board with 1 topic", snap, err)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != tc.wantRequests {
				t.Fatalf("gateway requests = %d, want %d: %v", len(bodies), tc.wantRequests, bodies)
			}
			for i, b := range bodies {
				wantThinking := i == 0 && tc.wantFirstThinking || i > 0 && tc.wantLaterThinking
				if wantThinking {
					th, _ := b["thinking"].(map[string]any)
					if th == nil || th["type"] != "disabled" {
						t.Fatalf("request %d thinking = %v, want type=disabled", i+1, b["thinking"])
					}
				} else if _, hasThinking := b["thinking"]; hasThinking {
					t.Fatalf("request %d unexpectedly sent thinking: %v", i+1, b)
				}
				oc, _ := b["output_config"].(map[string]any)
				if tc.wantEffortSent == "" || wantThinking {
					if oc != nil {
						t.Fatalf("request %d unexpectedly sent output_config: %v", i+1, b)
					}
				} else if oc == nil || oc["effort"] != tc.wantEffortSent {
					t.Fatalf("request %d output_config = %v, want effort=%q", i+1, oc, tc.wantEffortSent)
				}
			}
		})
	}
}
