package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func newMockLegacyReplyPolicyModel(t *testing.T, category string, calls *atomic.Int32) w.HubModels {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		resJSON, _ := json.Marshal(map[string]string{"category": category})
		payload, _ := json.Marshal(map[string]any{
			"content": []map[string]any{{"type": "text", "text": string(resJSON)}},
		})
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write(payload)
	}))
	t.Cleanup(srv.Close)
	keyFile := filepath.Join(t.TempDir(), "api.key")
	if err := os.WriteFile(keyFile, []byte("synthetic-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	return w.HubModels{
		AI: aiwire.Config{BaseURL: srv.URL, APIKeyFile: keyFile, Model: "synthetic-model"},
	}
}

// TestLegacyReplyPolicyEscalationFilterHoldsInboxLock exercises concurrent
// handPass legacy reply-policy escalation filtering against note delivery
// (Attempt.Commit on it.timing) and concurrent inbox updates.
func TestLegacyReplyPolicyEscalationFilterHoldsInboxLock(t *testing.T) {
	now := time.Now().UTC()
	st := &failingReconcileStore{items: map[string][]byte{}}

	const itemCount = 16
	ids := make([]string, itemCount)
	sessions := make([]proto.Session, itemCount)
	for i := range itemCount {
		id := fmt.Sprintf("lark:F1:%d", 100+i)
		sid := fmt.Sprintf("s-legacy-race-%d", i)
		ids[i] = id
		sessions[i] = proto.Session{
			MachineID:    "server",
			SessionID:    sid,
			Assistant:    true,
			Status:       proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		}
		seedInboxItemJSON(t, st, map[string]any{
			"id":         id,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"account":    "feishu",
			"title":      fmt.Sprintf("Peer %d", i),
			"sender":     fmt.Sprintf("Peer %d", i),
			"preview":    "initial preview",
			"count":      1,
			"last":       "100",
			"triaged_at": "100",
			"triaged_by": "model",
			"tier":       assistant.TierAction,
			"summary":    "Needs update",
			"context":    fmt.Sprintf("Peer %d: initial message", i),
			"started_at": now.Add(-time.Minute),
			"updated_at": now.Add(-time.Minute),
			"connector": map[string]any{
				"thread":    fmt.Sprintf("chat-%d", i),
				"can_reply": true,
			},
			"handling": map[string]any{
				"owner":      assistant.HandlingAgent,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": sid,
				"since":      now.Add(-time.Minute),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "server",
				"session_id": sid,
				"of":         "100",
				"started_at": now.Add(-time.Minute),
			},
		})
	}

	hub := newReopenGroupTestHub(w.InboxConfig{
		Agent: w.InboxAgentConfig{
			Enabled:        true,
			Concurrency:    4,
			TimeoutMinutes: 15,
		},
		ReplyPolicy: &w.InboxReplyPolicyConfig{
			Enabled:     true,
			Revision:    "test-v1",
			Sources:     []string{"lark"},
			UnknownMode: "owner_only",
			Routes: map[string]string{
				"ordinary_coordination": "owner_draft",
				"unknown":               "owner_only",
			},
		},
	}, sessions...)
	var classifyCalls atomic.Int32
	hub.helloModels = newMockLegacyReplyPolicyModel(t, "ordinary_coordination", &classifyCalls)

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Prime the book and wait for the initial legacy classification pass.
	triggerInboxPass(t, ctx, svc, 1)
	waitUntil(t, 5*time.Second, "initial legacy policy classification", func() bool {
		return classifyCalls.Load() >= itemCount
	})

	var instructOK atomic.Int64
	var wg sync.WaitGroup
	// Concurrently issue owner instructions so actOnSuggestion enqueues notes
	// and calls tellSoon -> deliverNotes -> Attempt.Commit on it.timing while
	// handPass filters escalated writes.
	for i, id := range ids {
		wg.Add(1)
		go func(idx int, itemID string) {
			defer wg.Done()
			for n := 0; ctx.Err() == nil; n++ {
				body := fmt.Sprintf(`{"version":0,"action":"instruct","text":"check item %d round %d"}`, idx, n)
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+itemID+"/suggestion", strings.NewReader(body))
				req.Header.Set(assistant.RoleHeader, "full")
				svc.ServeHTTP(rec, req)
				if rec.Code == http.StatusOK {
					instructOK.Add(1)
				}
			}
		}(i, id)
	}

	for round := 2; round <= 12; round++ {
		beforeClassify := classifyCalls.Load()
		things := make([]connector.InboxThing, itemCount)
		ts := time.Now().UTC()
		for i, id := range ids {
			things[i] = connector.InboxThing{
				ID:       id,
				Thread:   fmt.Sprintf("chat-%d", i),
				Kind:     assistant.KindDM,
				Title:    fmt.Sprintf("Peer %d", i),
				Sender:   fmt.Sprintf("Peer %d", i),
				Preview:  fmt.Sprintf("preview round %d", round),
				Context:  fmt.Sprintf("Peer %d: follow-up message %d", i, round),
				At:       ts,
				Last:     fmt.Sprintf("msg-%d", round),
				Tier:     connector.TierAction,
				CanReply: true,
			}
		}
		if err := svc.InboxCollected(ctx, w.InboxRound{
			Epoch: "ep-legacy-race",
			Seq:   uint64(round),
			Round: w.RoundFull,
			Sources: []w.InboxSource{{
				ID:     "lark",
				Name:   "Example Chat",
				Things: things,
			}},
		}); err != nil {
			t.Fatalf("InboxCollected(round=%d): %v", round, err)
		}
		waitUntil(t, 5*time.Second, fmt.Sprintf("round %d legacy classification", round), func() bool {
			return classifyCalls.Load() >= beforeClassify+itemCount
		})
	}

	waitUntil(t, 5*time.Second, "note deliveries while filtering legacy policy", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.sendCalls >= itemCount
	})
	cancel()
	wg.Wait()
	if instructOK.Load() == 0 {
		t.Fatal("expected at least one successful owner instruction")
	}
}
