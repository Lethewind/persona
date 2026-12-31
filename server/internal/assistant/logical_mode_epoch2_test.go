//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/settings/processpolicy"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// acceptedPair is logicalPair with its target segment active and the switch settled: epoch 2, ordinal 2.
func acceptedPair(t *testing.T, engine string) (*Service, *fakeHub, *db.DB) {
	t.Helper()
	s, f, d, _ := logicalPair(t, engine)
	c := activatePair(t, d)
	if c.Epoch < 2 {
		t.Fatalf("fixture epoch = %d, want >= 2", c.Epoch)
	}
	if err := d.ResolveConversationSwitch(t.Context(), "server", "side-chat", "operation", "accepted", ""); err != nil {
		t.Fatal(err)
	}
	return s, f, d
}

func logicalTurn(t *testing.T, s *Service, p map[string]any) map[string]any {
	t.Helper()
	if p == nil {
		p = map[string]any{"text": "continue"}
	}
	handled, err := s.resolveLogicalSendModel(t.Context(), "server", "side-chat", p, "", false, false)
	if err != nil || !handled {
		t.Fatalf("resolveLogicalSendModel: handled=%v err=%v", handled, err)
	}
	return p
}

// After a cross-engine switch (epoch >= 2) a send runs on the active segment's choice, checked and fingerprinted like a
// pick: without model_fingerprint a node ignores the effort it is sent (UseEffort) and keeps the one it recorded.
func TestLogicalSendAfterSwitchFingerprintsTheSegmentChoice(t *testing.T) {
	s, _, _ := acceptedPair(t, "codex")
	p := logicalTurn(t, s, nil)
	if p["launcher"] != "codex" || p["model"] != "target-model" || p["effort"] != "medium" {
		t.Fatalf("segment choice: %v", p)
	}
	if fp, _ := p["model_fingerprint"].(string); fp == "" {
		t.Fatalf("no model_fingerprint, the node would ignore the effort: %v", p)
	}
	if fp, _ := p["proc_fingerprint"].(string); fp == "" {
		t.Fatalf("no proc_fingerprint: %v", p)
	}
}

// An effort set through the conversation's modes after the switch is what the next send runs, and changes only the turn
// key: the running process keeps its process key and switches live instead of restarting.
func TestLogicalEffortChangeAfterSwitchReachesTheNextSend(t *testing.T) {
	s, f, d := acceptedPair(t, "codex")
	ctx := t.Context()
	before := logicalTurn(t, s, nil)
	f.answerNode("session.modes", func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	if _, handled, err := s.logicalCall(ctx, "server", "session.modes", json.RawMessage(`{"session_id":"side-chat","effort":"high"}`)); err != nil || !handled {
		t.Fatalf("modes: handled=%v err=%v", handled, err)
	}
	c, err := d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := c.Active(); a.Effort != "high" || c.Epoch < 2 {
		t.Fatalf("segment after modes: epoch %d %+v", c.Epoch, a)
	}
	after := logicalTurn(t, s, nil)
	if after["effort"] != "high" || after["model"] != "target-model" {
		t.Fatalf("next send kept the old choice: %v", after)
	}
	if after["model_fingerprint"] == "" || after["model_fingerprint"] == before["model_fingerprint"] {
		t.Fatalf("turn fingerprint did not follow the effort: before %v after %v", before["model_fingerprint"], after["model_fingerprint"])
	}
	if after["proc_fingerprint"] != before["proc_fingerprint"] {
		t.Fatalf("an effort change restarted the process: before %v after %v", before["proc_fingerprint"], after["proc_fingerprint"])
	}
}

// A model and effort picked for the conversation after the switch (PUT …/model writes the active segment) run on the
// next send, fingerprinted; the epoch is unchanged and a later send keeps them.
func TestLogicalModelPickAfterSwitchReachesTheNextSend(t *testing.T) {
	s, _, d := acceptedPair(t, "codex")
	ctx := t.Context()
	before := logicalTurn(t, s, nil)
	c, err := d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetConversationPick(ctx, "server", "side-chat", c.Epoch, db.ConversationPick{Launcher: "codex", Model: "new-model", Effort: "low"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		after := logicalTurn(t, s, nil)
		if after["launcher"] != "codex" || after["model"] != "new-model" || after["effort"] != "low" {
			t.Fatalf("next send kept the old choice: %v", after)
		}
		if after["model_fingerprint"] == "" || after["model_fingerprint"] == before["model_fingerprint"] {
			t.Fatalf("turn fingerprint did not follow the pick: %v", after)
		}
	}
	next, err := d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	if next.Epoch != c.Epoch {
		t.Fatalf("a pick moved the epoch: %d -> %d", c.Epoch, next.Epoch)
	}
}

// A follow-up moves the conversation to a default of another agent, unless its task has a model or tier of its own.
func TestLogicalTaskFollowupWithItsOwnTierStays(t *testing.T) {
	for tier, moves := range map[string]bool{"": true, "deep": false} {
		s, f, d := acceptedPair(t, "codex")
		f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
			return devicewire.SegmentTarget{Registered: true, Engine: "claude", Prepare: true, SupervisionPolicy: true}, nil
		})
		setSettings(t, s, func(cfg *Settings) { cfg.Following.Follow(true) })
		setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude"})
		setTasks(s, schedule.Task{ID: "routine", Tier: tier, RunMachineID: "server", RunSessionID: "side-chat"})
		clearErr := d.SetConversationPick(t.Context(), "server", "side-chat", 2, db.ConversationPick{Launcher: "codex"})
		source := schedule.TaskMessageSource(schedule.Task{Repeat: schedule.RepeatOnce, SessionID: "side-chat"})
		err := s.sendModel(t.Context(), "server", "side-chat", map[string]any{"text": "report", "message_source": source}, s.lang(t.Context()))
		if c, _ := d.LogicalConversation(t.Context(), "server", "side-chat"); clearErr != nil || err != nil || (c.Switch != nil) != moves {
			t.Fatalf("tier %q: switch %+v (%v, %v), want one %v", tier, c.Switch, clearErr, err, moves)
		}
	}
}

// A model or effort the message itself carries wins over the segment's, and is fingerprinted too.
func TestLogicalSendAfterSwitchKeepsTheMessagesOwnChoice(t *testing.T) {
	s, _, _ := acceptedPair(t, "codex")
	p := logicalTurn(t, s, map[string]any{"text": "continue", "model": "message-model", "effort": "xhigh"})
	if p["model"] != "message-model" || p["effort"] != "xhigh" || p["model_fingerprint"] == "" {
		t.Fatalf("message choice: %v", p)
	}
}

// A binding its caller already fingerprinted (a Lark /agent purpose) is not finished again.
func TestLogicalSendAfterSwitchKeepsACallersFingerprint(t *testing.T) {
	s, _, _ := acceptedPair(t, "codex")
	p := logicalTurn(t, s, map[string]any{"text": "continue", "model": "target-model", "model_fingerprint": "kept", larkAgentInheritedModelKey: true})
	if p["model_fingerprint"] != "kept" {
		t.Fatalf("caller's fingerprint replaced: %v", p)
	}
}

// Before any switch (epoch 1) the conversation's ordinary pick path decides; logicalSendModel leaves the params alone.
func TestLogicalSendModelLeavesAnUnswitchedConversationAlone(t *testing.T) {
	s, _, _, c := logicalPair(t, "codex")
	if c.Epoch != 1 {
		t.Fatalf("fixture epoch = %d", c.Epoch)
	}
	p := map[string]any{"text": "continue"}
	handled, err := s.resolveLogicalSendModel(t.Context(), "server", "side-chat", p, "", false, false)
	if handled || err != nil || len(p) != 1 {
		t.Fatalf("epoch 1: handled=%v err=%v params=%v", handled, err, p)
	}
}

// The queue a switch delivers through runs the segment's choice with the same fingerprints as a direct send, so the
// first input after the switch neither ignores the effort nor restarts the process the switch prepared.
func TestLogicalQueuedInputAfterSwitchCarriesTheDirectSendsFingerprints(t *testing.T) {
	s, f, d, _ := logicalPair(t, "codex")
	ctx := t.Context()
	c := activatePair(t, d)
	payload, _ := json.Marshal(logicalInput{Method: DeviceAssistantSend, Params: map[string]any{"text": "continue", "client_msg_id": "queued", "model_fingerprint": "source-fingerprint"}})
	if err := d.EnqueueConversationInput(ctx, c.MachineID, c.SessionID, "queued", c.Epoch, payload); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
		_ = json.Unmarshal(raw, &got)
		return map[string]bool{"ok": true}, nil
	})
	if err := s.logicalHistory().DrainLogicalInput(ctx, d, c); err != nil {
		t.Fatal(err)
	}
	direct := logicalTurn(t, s, nil)
	if got["model"] != "target-model" || got["effort"] != "medium" {
		t.Fatalf("queued choice: %v", got)
	}
	if fp, _ := got["model_fingerprint"].(string); fp == "" || fp == "source-fingerprint" || got["model_fingerprint"] != direct["model_fingerprint"] || got["proc_fingerprint"] != direct["proc_fingerprint"] {
		t.Fatalf("queued fingerprints %v/%v, direct %v/%v", got["model_fingerprint"], got["proc_fingerprint"], direct["model_fingerprint"], direct["proc_fingerprint"])
	}
}

// The process a switch prepares is started with the fingerprints the first send after it carries, so that send runs in
// it instead of restarting it (a Codex thread with no turn yet would otherwise start again under another id).
func TestLogicalPreparedSegmentAndNextSendShareFingerprints(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	setSettings(t, r.s, func(cfg *Settings) {
		on := true
		cfg.Leaders = []string{"fresh-chat"}
		cfg.Process.Turn(processpolicy.InterjectKey, on)
		cfg.Process.Turn(processpolicy.InteractiveKey, on)
	})
	hub := httptest.NewServer(r.s)
	defer hub.Close()
	call := func(method, path, body string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, hub.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := hub.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, raw
	}
	code, raw := call(http.MethodPost, "/api/v1/assistant/conversation-switches", `{"conversation_ids":["fresh-chat"],"launcher":"fallback","model":"new-model","effort":"low"}`)
	started := conversationSwitchTestDecode(t, code, raw)
	waitFor(t, "switched", func() bool {
		r.s.logicalHistory().LogicalSweep(context.Background())
		code, raw := call(http.MethodGet, "/api/v1/assistant/conversation-switches/"+started.BatchID, "")
		return conversationSwitchTestItemFor(t, conversationSwitchTestDecode(t, code, raw), "fresh-chat").Outcome == "switched"
	})
	preparations := conversationSwitchTestPreparations(r)
	if len(preparations) != 1 {
		t.Fatalf("preparations: %+v", preparations)
	}
	prepared := preparations[0]
	if prepared["model_fingerprint"] == nil || prepared["proc_fingerprint"] == nil {
		t.Fatalf("prepared without fingerprints: %+v", prepared)
	}
	c, err := r.d.LogicalConversation(t.Context(), "server", "fresh-chat")
	if err != nil || c == nil || c.Epoch < 2 {
		t.Fatalf("switched conversation: %+v %v", c, err)
	}
	p := map[string]any{"text": "continue"}
	if err := r.s.sendModel(t.Context(), "server", "fresh-chat", p, r.s.lang(t.Context())); err != nil {
		t.Fatal(err)
	}
	if p["model"] != "new-model" || p["effort"] != "low" || p["model_fingerprint"] != prepared["model_fingerprint"] || p["proc_fingerprint"] != prepared["proc_fingerprint"] {
		t.Fatalf("first send %v differs from the preparation %v", p, prepared)
	}
	for _, key := range []string{"claude_interactive", "follows_setting"} {
		if prepared[key] != true || p[key] != true {
			t.Errorf("%s: preparation=%v first send=%v, want true in both", key, prepared[key], p[key])
		}
	}
	if _, set := prepared["interject_background"]; set || p["interject_background"] != true {
		t.Errorf("interject_background: preparation=%v first send=%v, want the preference on the send only", prepared["interject_background"], p["interject_background"])
	}
}
