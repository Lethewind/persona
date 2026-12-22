package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func makeMainTruncatedHub(t *testing.T, decide func(step, userText string) (truncate bool, replyJSON string)) model.Hub {
	t.Helper()
	now := time.Date(2026, 6, 8, 12, 0, 0, 0, time.UTC)
	rt := &model.Route{
		Short: "synth-primary",
		Long:  "synth-primary",
		Stats: model.OpenStats(t.TempDir(), now),
		Now:   func() time.Time { return now },
	}
	return model.Hub{
		Route: rt,
		TestCall: func(_ context.Context, params, out any) error {
			b, _ := json.Marshal(params)
			var p struct {
				Label    string `json:"label"`
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
				Models []string `json:"models"`
			}
			_ = json.Unmarshal(b, &p)
			userText := ""
			if len(p.Messages) > 0 {
				userText = p.Messages[0].Content
			}
			truncate, replyJSON := decide(p.Label, userText)
			if truncate {
				data, _ := json.Marshal(wire.ModelInvalidOutput{
					Problem: "the reply has no JSON value (the reply was cut off at max_tokens)",
					Text:    "",
				})
				return &ext.Error{
					Code:    wire.ModelErrorCodeInvalidOutput,
					Message: "model.complete: the reply has no JSON value (the reply was cut off at max_tokens)",
					Data:    data,
				}
			}
			cand := "synth-primary"
			if len(p.Models) > 0 {
				cand = p.Models[0]
			}
			res := struct {
				wire.ModelCompleteResult
				Candidate string `json:"candidate,omitempty"`
			}{
				ModelCompleteResult: wire.ModelCompleteResult{
					Text:       replyJSON,
					JSON:       json.RawMessage(replyJSON),
					Model:      cand,
					StopReason: "end_turn",
				},
				Candidate: cand,
			}
			rb, _ := json.Marshal(res)
			return json.Unmarshal(rb, out)
		},
	}
}

func TestHardEvalAskTreatsUnreadableLikeRefusal(t *testing.T) {
	qs := make([]heAsked, heBatch+1)
	for i := range qs {
		qs[i] = heAsked{
			key:       fmt.Sprintf("orchard-q-%02d", i+1),
			situation: fmt.Sprintf("Orchard valve check #%d before dawn", i+1),
			a:         "Check drip gauge first",
			b:         "Open main line first",
		}
	}
	hub := makeMainTruncatedHub(t, func(_ string, userText string) (bool, string) {
		if strings.Contains(userText, "orchard-q-01") {
			return true, ""
		}
		return false, fmt.Sprintf(`{"answers":[{"id":"orchard-q-%02d","pick":"A"}]}`, heBatch+1)
	})
	picks, err := heAsk(context.Background(), hub, "synth orchard memory", qs)
	if err != nil {
		t.Fatalf("heAsk aborted on unreadable batch instead of skipping via SplitCauseOf: %v", err)
	}
	lastKey := fmt.Sprintf("orchard-q-%02d", heBatch+1)
	if picks[lastKey] != "A" {
		t.Fatalf("picks[%q] = %q, want %q (all=%v)", lastKey, picks[lastKey], "A", picks)
	}
}

func TestCollabBatchesTreatsUnreadableLikeRefusal(t *testing.T) {
	items := make([]int, collabBatch+2)
	for i := range items {
		items[i] = i + 1
	}
	var mu sync.Mutex
	var succeeded []int
	hub := makeMainTruncatedHub(t, func(_ string, userText string) (bool, string) {
		return strings.Contains(userText, "TRUNC_BATCH"), `{"ok":true}`
	})
	err := collabBatches(items, func(batch []int) error {
		tag := "OK_BATCH"
		if batch[0] == 1 {
			tag = "TRUNC_BATCH"
		}
		_, cerr := hub.Complete(context.Background(), model.Request{
			Step:   "collab_test",
			User:   tag,
			Schema: json.RawMessage(`{"type":"object"}`),
		})
		if cerr != nil {
			return cerr
		}
		mu.Lock()
		succeeded = append(succeeded, batch...)
		mu.Unlock()
		return nil
	})
	if err != nil {
		t.Fatalf("collabBatches aborted on unreadable batch instead of skipping via SplitCauseOf: %v", err)
	}
	if len(succeeded) != 2 {
		t.Fatalf("succeeded items = %v, want second batch of 2 items", succeeded)
	}
}

func TestAcceptJudgerAskStopsOnUnreadableViaSplitCause(t *testing.T) {
	items := make([]map[string]any, judgeBatch+2)
	for i := range items {
		items[i] = map[string]any{
			"id":   fmt.Sprintf("kiln-item-%02d", i+1),
			"text": fmt.Sprintf("Inspect kiln flue brick #%d before firing", i+1),
		}
	}
	calls := 0
	hub := makeMainTruncatedHub(t, func(_ string, _ string) (bool, string) {
		calls++
		return true, ""
	})
	j := &judger{m: hub}
	j.ask(context.Background(), "empty", "synth system", schemaEmpty, items, func(string, json.RawMessage) {
		t.Fatalf("unexpected decoded callback on unreadable batch")
	})
	if calls != 1 {
		t.Fatalf("judger.ask made %d calls, want 1 (must stop on unreadable batch via SplitCauseOf)", calls)
	}
	if len(j.errs) != 1 || j.errs[0] != "empty: the model returned an unreadable reply (stopped there, not resent)" {
		t.Fatalf("j.errs = %v, want single unreadable stop note", j.errs)
	}
}
