//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These tests deliberately use only the existing service, database and fake-hub
// APIs. On the baseline the new collection route is absent, so they fail by
// behavior (404), not because a test references an implementation that does not
// compile yet.

func (r *conversationSwitchTestRig) postSwitch(t *testing.T, body string) convswitch.ConversationSwitchReport {
	t.Helper()
	code, raw := conversationSwitchTestCall(t, r.s, http.MethodPost, "/api/v1/assistant/conversation-switches", "", body)
	return conversationSwitchTestDecode(t, code, raw)
}

func conversationSwitchTestAllCalls(r *conversationSwitchTestRig) []DeviceCall {
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return slices.Clone(r.f.calls)
}

func conversationSwitchTestNodeOperation(call DeviceCall) bool {
	if strings.HasPrefix(call.Method, "assistant.segment.") {
		return true
	}
	switch call.Method {
	case DeviceSessionModes, DeviceSessionSend, DeviceSessionSwitch, DeviceAssistantSend,
		"session.close", "session.stop", "session.delete", "session.retire", "session.compact":
		return true
	default:
		return false
	}
}

func conversationSwitchTestOperationCallsFor(r *conversationSwitchTestRig, id string) []DeviceCall {
	var out []DeviceCall
	for _, call := range conversationSwitchTestAllCalls(r) {
		if conversationSwitchTestNodeOperation(call) && strings.Contains(string(call.Params), id) {
			out = append(out, call)
		}
	}
	return out
}

func conversationSwitchTestNoSyntheticMessage(t *testing.T, r *conversationSwitchTestRig) {
	t.Helper()
	for _, call := range conversationSwitchTestAllCalls(r) {
		if call.Method == DeviceAssistantSend || call.Method == DeviceSessionSend {
			t.Fatalf("synthetic message sent: %+v", call)
		}
	}
}

func TestConversationSwitchesPreviewQueueAndRestore(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	ctx := context.Background()
	forward := `{"conversation_ids":["fresh-chat","busy-chat"],"launcher":"fallback","model":"new-model","effort":"low","permission_mode":"plan"}`

	code, raw := conversationSwitchTestCall(t, r.s, http.MethodPost, "/api/v1/assistant/conversation-switches", "", `{"conversation_ids":["fresh-chat"],"launcher":"fallback","preview":true,"unknown":true}`)
	if code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", code, raw)
	}
	code, raw = conversationSwitchTestCall(t, r.s, http.MethodPost, "/api/v1/assistant/conversation-switches", "answer", forward)
	if code != http.StatusForbidden {
		t.Fatalf("read-only role: %d %s", code, raw)
	}

	code, raw = conversationSwitchTestCall(t, r.s, http.MethodPost, "/api/v1/assistant/conversation-switches", "", `{"restore_batch_id":"missing-batch","preview":true}`)
	if code != http.StatusNotFound {
		t.Fatalf("missing restore preview batch: %d %s", code, raw)
	}
	code, raw = conversationSwitchTestCall(t, r.s, http.MethodPost, "/api/v1/assistant/conversation-switches", "", `{"restore_batch_id":"missing-batch"}`)
	if code != http.StatusNotFound {
		t.Fatalf("missing restore execution batch: %d %s", code, raw)
	}

	preview := r.postSwitch(t, `{"conversation_ids":["fresh-chat","busy-chat"],"launcher":"fallback","model":"new-model","effort":"low","permission_mode":"plan","preview":true}`)
	if !preview.Preview || preview.BatchID != "" || conversationSwitchTestItemFor(t, preview, "fresh-chat").Outcome != "ready" || conversationSwitchTestItemFor(t, preview, "busy-chat").Outcome != "queued" {
		t.Fatalf("preview: %+v", preview)
	}
	var state json.RawMessage
	if found, err := r.d.Setting(ctx, "assistant.conversation_switches", &state); err != nil || found {
		t.Fatalf("preview persisted state: found=%v err=%v", found, err)
	}
	if c, err := r.d.LogicalConversation(ctx, "server", "fresh-chat"); err != nil || c != nil {
		t.Fatalf("preview started a logical conversation: %+v %v", c, err)
	}
	if calls := conversationSwitchTestOperationCallsFor(r, ""); len(calls) != 0 {
		t.Fatalf("preview reached a node: %+v", calls)
	}
	foundTool := false
	for _, tool := range r.s.Tools(ctx) {
		foundTool = foundTool || tool.Name == "conversations_switch"
	}
	if !foundTool {
		t.Fatal("conversations_switch is not an Assistant MCP tool")
	}

	started := r.postSwitch(t, forward)
	if started.BatchID == "" {
		t.Fatalf("execution has no batch id: %+v", started)
	}
	fresh := conversationSwitchTestItemFor(t, started, "fresh-chat")
	busy := conversationSwitchTestItemFor(t, started, "busy-chat")
	if fresh.Outcome != "switching" || busy.Outcome != "queued" || fresh.OperationID == "" || busy.OperationID == "" || fresh.OperationID == busy.OperationID {
		t.Fatalf("initial outcomes: %+v", started)
	}
	if fresh.Before.Launcher != "sub" || fresh.Before.Model != "old-model" || fresh.Before.Effort != "high" || fresh.Before.PermissionMode != "" || fresh.Target.PermissionMode != "plan" {
		t.Fatalf("exact before/target image: %+v", fresh)
	}
	if found, err := r.d.Setting(ctx, "assistant.conversation_switches", &state); err != nil || !found || len(state) == 0 {
		t.Fatalf("batch was not persisted first: found=%v err=%v", found, err)
	}
	if c, err := r.d.LogicalConversation(ctx, "server", "busy-chat"); err != nil || c != nil {
		t.Fatalf("busy conversation was adopted or interrupted: %+v %v", c, err)
	}
	if calls := conversationSwitchTestOperationCallsFor(r, "busy-chat"); len(calls) != 0 {
		t.Fatalf("busy conversation reached its node: %v", calls)
	}

	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched", "busy-chat": "queued"})
	conversationSwitchTestNoSyntheticMessage(t, r)

	restorePreview := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`","preview":true}`)
	if restorePreview.BatchID != "" || conversationSwitchTestItemFor(t, restorePreview, "fresh-chat").Target.Model != "old-model" || conversationSwitchTestItemFor(t, restorePreview, "busy-chat").Outcome != "refused" {
		t.Fatalf("restore preview: %+v", restorePreview)
	}

	r.setTurn(proto.StatusIdle)
	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched", "busy-chat": "switched"})
	restoring := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
	if restoring.BatchID == "" || restoring.RestoreOf != started.BatchID || restoring.BatchID == started.BatchID {
		t.Fatalf("restore batch: %+v", restoring)
	}
	restored := conversationSwitchTestDrive(t, r.s, restoring.BatchID, map[string]string{"fresh-chat": "switched", "busy-chat": "switched"})

	preparations := conversationSwitchTestPreparations(r)
	if len(preparations) != 4 {
		t.Fatalf("prepare calls: %+v", preparations)
	}
	for _, check := range []struct {
		report conversationSwitchTestReport
		id     string
	}{
		{started, "fresh-chat"}, {started, "busy-chat"},
		{restored, "fresh-chat"}, {restored, "busy-chat"},
	} {
		item := conversationSwitchTestItemFor(t, check.report, check.id)
		p := conversationSwitchTestPreparationFor(t, r, item)
		permission := item.Target.PermissionMode
		if permission == "" {
			permission = "default"
		}
		if p["launcher"] != item.Target.Launcher || p["model"] != item.Target.Model || p["effort"] != item.Target.Effort || p["permission_mode"] != permission {
			t.Errorf("prepare did not use %s's exact target: item=%+v prepare=%+v", check.id, item, p)
		}
	}
	conversationSwitchTestNoSyntheticMessage(t, r)
}

func TestConversationSwitchesIsolatedHubDemo(t *testing.T) {
	r := newConversationSwitchTestRig(t)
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
	drive := func(id string) conversationSwitchTestReport {
		t.Helper()
		var report conversationSwitchTestReport
		waitFor(t, "isolated hub batch "+id, func() bool {
			r.s.logicalHistory().LogicalSweep(context.Background())
			code, raw := call(http.MethodGet, "/api/v1/assistant/conversation-switches/"+id, "")
			report = conversationSwitchTestDecode(t, code, raw)
			return conversationSwitchTestItemFor(t, report, "fresh-chat").Outcome == "switched"
		})
		return report
	}

	code, raw := call(http.MethodPost, "/api/v1/assistant/conversation-switches", `{"conversation_ids":["fresh-chat"],"launcher":"fallback","model":"new-model","effort":"low","preview":true}`)
	preview := conversationSwitchTestDecode(t, code, raw)
	t.Logf("isolated hub preview: %s", raw)
	if !preview.Preview || preview.BatchID != "" || conversationSwitchTestItemFor(t, preview, "fresh-chat").Outcome != "ready" {
		t.Fatalf("isolated preview: %+v", preview)
	}

	code, raw = call(http.MethodPost, "/api/v1/assistant/conversation-switches", `{"conversation_ids":["fresh-chat"],"launcher":"fallback","model":"new-model","effort":"low"}`)
	started := conversationSwitchTestDecode(t, code, raw)
	t.Logf("isolated hub switch requested: %s", raw)
	switched := drive(started.BatchID)
	encoded, _ := json.Marshal(switched)
	t.Logf("isolated hub switched: %s", encoded)

	code, raw = call(http.MethodPost, "/api/v1/assistant/conversation-switches", `{"restore_batch_id":"`+started.BatchID+`"}`)
	restoring := conversationSwitchTestDecode(t, code, raw)
	t.Logf("isolated hub restore requested: %s", raw)
	restored := drive(restoring.BatchID)
	encoded, _ = json.Marshal(restored)
	t.Logf("isolated hub restored: %s", encoded)

	preparations := conversationSwitchTestPreparations(r)
	if len(preparations) != 2 || preparations[0]["model"] != "new-model" || preparations[1]["model"] != "old-model" || preparations[1]["launcher"] != "sub" || preparations[1]["effort"] != "high" || preparations[1]["permission_mode"] != "default" {
		t.Fatalf("isolated hub did not restore the before-image: %+v", preparations)
	}
	conversationSwitchTestNoSyntheticMessage(t, r)
}

func TestConversationSwitchesSurviveRestart(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	started := r.postSwitch(t, `{"conversation_ids":["busy-chat"],"launcher":"fallback","model":"new-model"}`)
	operation := conversationSwitchTestItemFor(t, started, "busy-chat").OperationID
	if started.BatchID == "" || operation == "" || conversationSwitchTestItemFor(t, started, "busy-chat").Outcome != "queued" {
		t.Fatalf("queued batch: %+v", started)
	}

	restarted := withSettings(t, r.f, New(Options{Hub: r.f, Store: func() Store { return r.d }, Logf: testLogf(t)}))
	after := conversationSwitchTestStatus(t, restarted, started.BatchID)
	if conversationSwitchTestItemFor(t, after, "busy-chat").Outcome != "queued" || conversationSwitchTestItemFor(t, after, "busy-chat").OperationID != operation {
		t.Fatalf("restart lost the durable item: %+v", after)
	}
	r.setTurn(proto.StatusIdle)
	conversationSwitchTestDrive(t, restarted, started.BatchID, map[string]string{"busy-chat": "switched"})
	if got := len(conversationSwitchTestPreparations(r)); got != 1 {
		t.Fatalf("restart replayed preparation %d times", got)
	}
}

func TestConversationSwitchesRefuseIndependentChanges(t *testing.T) {
	t.Run("queued configuration", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		started := r.postSwitch(t, `{"conversation_ids":["busy-chat"],"launcher":"fallback","model":"new-model"}`)
		r.moveBusyIndependently()
		after := conversationSwitchTestStatus(t, r.s, started.BatchID)
		if item := conversationSwitchTestItemFor(t, after, "busy-chat"); item.Outcome != "refused" || item.Reason == "" {
			t.Fatalf("independently changed item: %+v", item)
		}
		if c, err := r.d.LogicalConversation(context.Background(), "server", "busy-chat"); err != nil || c != nil {
			t.Fatalf("independent configuration was overwritten: %+v %v", c, err)
		}
		if calls := conversationSwitchTestOperationCallsFor(r, "busy-chat"); len(calls) != 0 {
			t.Fatalf("refused item reached its node: %v", calls)
		}
	})

	t.Run("restore target fence", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		started := r.postSwitch(t, `{"conversation_ids":["fresh-chat"],"launcher":"fallback","model":"new-model"}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched"})

		// The batch projection can be saved just before the operation's accepted commit. An independent
		// operation may start only after that real commit, not merely after its batch says switched.
		waitFor(t, "the original operation to accept", func() bool {
			op, err := r.d.ConversationSwitch(context.Background(), "server", "fresh-chat",
				conversationSwitchTestItemFor(t, started, "fresh-chat").OperationID)
			return err == nil && op != nil && op.Phase == "accepted"
		})

		// This deliberately independent operation has no batch before-image. The
		// fixture's durable-before-prepare gate applies only to batch operations.
		r.mu.Lock()
		r.allowNonBatchPrepare = true
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.allowNonBatchPrepare = false
			r.mu.Unlock()
		}()
		code, raw := conversationSwitchTestCall(t, r.s, http.MethodPost, "/api/v1/assistant/conversations/fresh-chat/switch", "", `{"source_machine_id":"server","operation_id":"independent-operation","expected_epoch":2,"machine_id":"server","launcher":"other","model":"independent-model"}`)
		if code != http.StatusOK {
			t.Fatalf("independent single switch: %d %s", code, raw)
		}
		waitFor(t, "the independent switch to activate", func() bool {
			r.s.logicalHistory().LogicalSweep(context.Background())
			c, err := r.d.LogicalConversation(context.Background(), "server", "fresh-chat")
			return err == nil && c != nil && c.Switch != nil && c.Switch.OperationID == "independent-operation" && c.Switch.Phase == "active"
		})
		waitFor(t, "the independent switch to accept", func() bool {
			err := r.d.ResolveConversationSwitch(context.Background(), "server", "fresh-chat", "independent-operation", "accepted", "")
			if errors.Is(err, db.ErrConversationSwitchBusy) {
				return false // NOWAIT can overlap the sweep that just activated it.
			}
			if err != nil {
				t.Fatal(err)
			}
			return true
		})
		refused := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
		if item := conversationSwitchTestItemFor(t, refused, "fresh-chat"); item.Outcome != "refused" || item.Reason == "" || refused.BatchID != "" || refused.Preview {
			t.Fatalf("restore crossed its fence or mislabeled execution as preview: %+v", refused)
		}
		c, err := r.d.LogicalConversation(context.Background(), "server", "fresh-chat")
		active, ok := c.Active()
		if err != nil || !ok || c.Epoch != 3 || active.Launcher != "other" || active.Model != "independent-model" {
			t.Fatalf("restore overwrote the independent switch: %+v %v", c, err)
		}
	})

	t.Run("concurrent close_pending sweep does not block new switch", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		var closeAttempts atomic.Int64
		r.f.answerNode("session.close", func(string, json.RawMessage) (any, error) {
			closeAttempts.Add(1)
			return nil, errors.New("node temporarily offline")
		})
		started := r.postSwitch(t, `{"conversation_ids":["fresh-chat"],"launcher":"fallback","model":"new-model"}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched"})

		c, err := r.d.LogicalConversation(context.Background(), "server", "fresh-chat")
		if err != nil || c == nil || c.Switch != nil || len(c.Segments) < 1 || !c.Segments[0].ClosePending {
			t.Fatalf("expected retired segment with close_pending=true: %+v %v", c, err)
		}

		// Drive logicalSweep concurrently without settling so close_pending sweeps
		// repeatedly run advanceLogicalConversation -> drainLogicalInput while
		// POST .../switch calls BeginConversationSwitch (FOR UPDATE NOWAIT).
		r.mu.Lock()
		r.allowNonBatchPrepare = true
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.allowNonBatchPrepare = false
			r.mu.Unlock()
		}()
		sweepCtx, stopSweep := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for sweepCtx.Err() == nil {
				r.s.logicalHistory().LogicalSweep(sweepCtx)
			}
		}()
		defer func() {
			stopSweep()
			wg.Wait()
			conversationSwitchTestSettle(t, r.s)
		}()

		beforeAttempts := closeAttempts.Load()
		waitFor(t, "close_pending sweeps to run concurrently", func() bool {
			return closeAttempts.Load() > beforeAttempts+3
		})

		code, raw := conversationSwitchTestCall(t, r.s, http.MethodPost, "/api/v1/assistant/conversations/fresh-chat/switch", "", `{"source_machine_id":"server","operation_id":"independent-after-close-pending","expected_epoch":2,"machine_id":"server","launcher":"other","model":"independent-model"}`)
		if code != http.StatusOK {
			t.Fatalf("switch during concurrent close_pending sweep: %d %s", code, raw)
		}
	})
}

func TestConversationSwitchHTTPStatusReadsSpaceBatch(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	state := map[string]any{"batches": []any{map[string]any{
		"id": "space-batch", "space": "another-space", "created_at": time.Now().UTC(),
		"items": []any{map[string]any{"machine": "server", "conversation_id": "fresh-chat", "outcome": "switched"}},
	}}}
	if err := r.d.PutSetting(context.Background(), "assistant.conversation_switches", state); err != nil {
		t.Fatal(err)
	}
	report := conversationSwitchTestStatus(t, r.s, "space-batch")
	if report.BatchID != "space-batch" || conversationSwitchTestItemFor(t, report, "fresh-chat").Outcome != "switched" {
		t.Fatalf("full-role HTTP status: %+v", report)
	}
	args := json.RawMessage(`{"batch_id":"space-batch"}`)
	if text, err := r.s.runTool(context.Background(), "server", "main-chat", "conversations_switch", args); err == nil {
		t.Fatalf("main-space MCP read another space's batch: %s", text)
	}
	args = json.RawMessage(`{"restore_batch_id":"space-batch","preview":true}`)
	if text, err := r.s.runTool(context.Background(), "server", "main-chat", "conversations_switch", args); err == nil {
		t.Fatalf("main-space MCP previewed another space's restore: %s", text)
	}
}

func TestConversationSwitchToolPreviewIsReadOnly(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	args := json.RawMessage(`{"conversation_ids":["fresh-chat"],"launcher":"fallback","preview":true}`)
	before := time.Now()
	text, err := r.s.runTool(context.Background(), "server", "main-chat", "conversations_switch", args)
	if err != nil || !strings.Contains(text, "Preview") || !strings.Contains(text, "fresh-chat") {
		t.Fatalf("tool preview: %q %v", text, err)
	}
	text, err = r.s.runTool(context.Background(), "server", "main-chat", "conversations_switch", json.RawMessage(`{"conversation_ids":["fresh-cha"],"launcher":"fallback","preview":true}`))
	if err != nil || !strings.Contains(text, `"conversation_id": "fresh-chat"`) {
		t.Fatalf("prefix did not resolve to the durable full ID: %q %v", text, err)
	}
	if text, err = r.s.runTool(context.Background(), "server", "main-chat", "conversations_switch", json.RawMessage(`{"conversation_ids":["fresh-cha","fresh-chat"],"launcher":"fallback","preview":true}`)); err == nil {
		t.Fatalf("two aliases resolved to one batch item twice: %s", text)
	}
	r.addOtherChat("")
	text, err = r.s.runTool(context.Background(), "server", "main-chat", "conversations_switch", json.RawMessage(`{"conversation_ids":["other-chat"],"machine_id":"other","launcher":"fallback","preview":true}`))
	if err != nil || !strings.Contains(text, `"machine": "other"`) || !strings.Contains(text, `"outcome": "ready"`) {
		t.Fatalf("selected machine was not used for space-scoped lookup: %q %v", text, err)
	}
	var state json.RawMessage
	if found, err := r.d.Setting(context.Background(), "assistant.conversation_switches", &state); err != nil || found {
		t.Fatalf("tool preview persisted state: found=%v err=%v", found, err)
	}
	for _, ix := range r.s.pendingInteractions() {
		if !ix.CreatedAt.Before(before) {
			t.Fatalf("tool preview created a confirmation: %+v", ix)
		}
	}
	if calls := conversationSwitchTestOperationCallsFor(r, ""); len(calls) != 0 {
		t.Fatalf("tool preview reached a node: %+v", calls)
	}
}

func TestConversationSwitchRestoreWithInheritedPermissionMode(t *testing.T) {
	setMode := func(r *conversationSwitchTestRig) {
		r.f.mu.Lock()
		for i := range r.f.sessions["server"] {
			if r.f.sessions["server"][i].SessionID == "fresh-chat" {
				r.f.sessions["server"][i].PermissionMode = "bypassPermissions"
			}
		}
		r.f.mu.Unlock()
	}
	t.Run("forward inherits non-default permission mode", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		setMode(r)

		started := r.postSwitch(t, `{"conversation_ids":["fresh-chat"],"launcher":"fallback"}`)
		item := conversationSwitchTestItemFor(t, started, "fresh-chat")
		if item.Before.PermissionMode != "bypassPermissions" || item.Target.PermissionMode != "bypassPermissions" {
			t.Fatalf("inherited permission mode not recorded: %+v", item)
		}
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched"})

		restoring := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
		if restoring.BatchID == "" || restoring.RestoreOf != started.BatchID {
			t.Fatalf("restore refused or missing batch id: %+v", restoring)
		}
		restored := conversationSwitchTestDrive(t, r.s, restoring.BatchID, map[string]string{"fresh-chat": "switched"})
		p := conversationSwitchTestPreparationFor(t, r, conversationSwitchTestItemFor(t, restored, "fresh-chat"))
		if p["launcher"] != "sub" || p["model"] != "old-model" || p["effort"] != "high" || p["permission_mode"] != "bypassPermissions" {
			t.Fatalf("restore preparation: %+v", p)
		}
	})

	t.Run("legacy batch with empty target permission mode restores and still fences real changes", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		ctx := context.Background()
		setMode(r)

		started := r.postSwitch(t, `{"conversation_ids":["fresh-chat"],"launcher":"fallback"}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched"})

		// Simulate a batch saved before Target.PermissionMode inherited Before.PermissionMode.
		state, _, err := r.s.convswitch().Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		state.Batches[0].Items[0].Target.PermissionMode = ""
		if err := r.d.PutSetting(ctx, convswitch.SwitchesKey, state); err != nil {
			t.Fatal(err)
		}

		preview := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`","preview":true}`)
		if got := conversationSwitchTestItemFor(t, preview, "fresh-chat"); got.Outcome != "ready" {
			t.Fatalf("legacy batch restore preview refused: %+v", got)
		}

		// A real independent permission-mode change on the new segment must still be refused.
		c, err := r.d.LogicalConversation(ctx, "server", "fresh-chat")
		if err != nil {
			t.Fatal(err)
		}
		active, ok := c.Active()
		if !ok {
			t.Fatalf("missing active segment: %+v", c)
		}
		plan := "plan"
		if err := r.d.SetConversationSegmentModes(ctx, "server", "fresh-chat", c.Epoch, active.ID, nil, nil, &plan); err != nil {
			t.Fatal(err)
		}
		refused := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`","preview":true}`)
		if got := conversationSwitchTestItemFor(t, refused, "fresh-chat"); got.Outcome != "refused" {
			t.Fatalf("independent permission mode change was not fenced: %+v", got)
		}
	})
}

func (r *conversationSwitchTestRig) addOtherChat(effort string) {
	r.f.mu.Lock()
	r.f.known["other-chat"] = true
	r.f.sessions["other"] = []proto.Session{{SessionID: "other-chat", MachineID: "other", Assistant: true,
		Agent: "claude", Launcher: "sub", Model: "old-model", Effort: effort, Status: proto.StatusIdle, State: proto.StateIdle}}
	r.f.mu.Unlock()
}

func TestConversationSwitchRestoreUsesRecordedItemMachine(t *testing.T) {
	t.Run("HTTP restore preview and execution resolve on old.Machine", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		r.addOtherChat("high")

		started := r.postSwitch(t, `{"conversation_ids":["other-chat"],"machine_id":"other","launcher":"fallback","model":"new-model"}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"other-chat": "switched"})

		preview := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`","preview":true}`)
		if got := conversationSwitchTestItemFor(t, preview, "other-chat"); got.Outcome != "ready" || got.Machine != "other" {
			t.Fatalf("HTTP restore preview on non-default machine: %+v", got)
		}

		restoring := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
		if restoring.BatchID == "" || restoring.RestoreOf != started.BatchID {
			t.Fatalf("HTTP restore on non-default machine refused: %+v", restoring)
		}
		restored := conversationSwitchTestDrive(t, r.s, restoring.BatchID, map[string]string{"other-chat": "switched"})
		got := conversationSwitchTestItemFor(t, restored, "other-chat")
		if got.Machine != "other" || got.Target.Launcher != "sub" || got.Target.Model != "old-model" {
			t.Fatalf("HTTP restore item mismatch: %+v", got)
		}
	})

	t.Run("HTTP restore cancels unfinished switch on old.Machine", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		r.addOtherChat("high")
		conversationSwitchTestUnknownReceipt(r)

		started := r.postSwitch(t, `{"conversation_ids":["other-chat"],"machine_id":"other","launcher":"fallback","model":"new-model"}`)
		item := conversationSwitchTestItemFor(t, started, "other-chat")
		conversationSwitchTestWaitSwitch(t, r, item, "in_doubt", "fake receipt unavailable")
		conversationSwitchTestSettle(t, r.s)

		preview := conversationSwitchTestItemFor(t, r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`","preview":true}`), "other-chat")
		if preview.Outcome != "ready" || preview.Machine != "other" {
			t.Fatalf("unfinished restore preview on non-default machine: %+v", preview)
		}

		restoring := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
		got := conversationSwitchTestItemFor(t, restoring, "other-chat")
		if restoring.BatchID == "" || got.Outcome != "switched" || got.Machine != "other" || !strings.Contains(got.Reason, "cancelled") {
			t.Fatalf("unfinished restore cancel on non-default machine: %+v", restoring)
		}
	})

	t.Run("MCP restore preview and execution resolve on old.Machine", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		r.addOtherChat("high")

		// Execute a forward switch on machine "other" via HTTP (same space "") so it completes cleanly, then restore via MCP.
		started := r.postSwitch(t, `{"conversation_ids":["other-chat"],"machine_id":"other","launcher":"fallback","model":"new-model"}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"other-chat": "switched"})

		text, err := r.s.runTool(context.Background(), "server", "main-chat", "conversations_switch", json.RawMessage(`{"restore_batch_id":"`+started.BatchID+`","preview":true}`))
		if err != nil || !strings.Contains(text, `"machine": "other"`) || !strings.Contains(text, `"outcome": "ready"`) {
			t.Fatalf("MCP restore preview on non-default machine: %q %v", text, err)
		}

		execText, execErr := r.s.runTool(outboundonce.WithOwnerConfirmed(context.Background()), "server", "main-chat", "conversations_switch", json.RawMessage(`{"restore_batch_id":"`+started.BatchID+`"}`))
		if execErr != nil {
			t.Fatalf("MCP restore execution error: %v", execErr)
		}
		var report conversationSwitchTestReport
		if err := json.Unmarshal([]byte(execText), &report); err != nil {
			t.Fatalf("decode MCP restore report %q: %v", execText, err)
		}
		if report.BatchID == "" || report.RestoreOf != started.BatchID {
			t.Fatalf("MCP restore on non-default machine refused: %+v", report)
		}
		restored := conversationSwitchTestDrive(t, r.s, report.BatchID, map[string]string{"other-chat": "switched"})
		if got := conversationSwitchTestItemFor(t, restored, "other-chat"); got.Machine != "other" || got.Target.Launcher != "sub" {
			t.Fatalf("MCP restore item mismatch: %+v", got)
		}
	})
}

// These tests pin the way out of a batch switch that never activates its target (#15317): its retries are bounded
// from the switch's start, it ends refused with its real reason, and restore_batch_id can cancel it while its
// conversation is still on its saved settings.

func conversationSwitchTestLimit(t *testing.T, s *Service, limit time.Duration) {
	t.Helper()
	conversationSwitchTestSettle(t, s)
	old := logicalhistory.SwitchPrepareLimit
	logicalhistory.SwitchPrepareLimit = limit
	t.Cleanup(func() {
		conversationSwitchTestSettle(t, s)
		logicalhistory.SwitchPrepareLimit = old
	})
}

// conversationSwitchTestUnknownReceipt makes every preparation of the rig end without a receipt: the start is
// lost on the way back, and every later receipt check fails too.
func conversationSwitchTestUnknownReceipt(r *conversationSwitchTestRig) {
	r.f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
		return nil, errors.New("fake link reset before the reply")
	})
	r.f.answerNode("assistant.segment.receipt", func(string, json.RawMessage) (any, error) {
		return nil, errors.New("fake receipt unavailable")
	})
}

func conversationSwitchTestStart(t *testing.T, r *conversationSwitchTestRig) (conversationSwitchTestReport, conversationSwitchTestItem) {
	t.Helper()
	r.setTurn(proto.StatusIdle)
	started := r.postSwitch(t, `{"conversation_ids":["fresh-chat"],"launcher":"fallback","model":"new-model","effort":"low"}`)
	item := conversationSwitchTestItemFor(t, started, "fresh-chat")
	if item.Outcome != "switching" || item.OperationID == "" {
		t.Fatalf("switch did not start: %+v", started)
	}
	return started, item
}

// conversationSwitchTestWaitSwitch sweeps until fresh-chat's operation reaches phase with an error containing want.
func conversationSwitchTestWaitSwitch(t *testing.T, r *conversationSwitchTestRig, item conversationSwitchTestItem, phase, want string) *db.ConversationSwitch {
	t.Helper()
	var op *db.ConversationSwitch
	waitFor(t, "operation "+phase+" with "+want, func() bool {
		r.s.logicalHistory().LogicalSweep(context.Background())
		var err error
		op, err = r.d.ConversationSwitch(context.Background(), item.Machine, item.ConversationID, item.OperationID)
		return err == nil && op != nil && op.Phase == phase && strings.Contains(op.Error, want)
	})
	return op
}

func conversationSwitchTestOnSource(t *testing.T, r *conversationSwitchTestRig, item conversationSwitchTestItem, segments int) {
	t.Helper()
	c, err := r.d.LogicalConversation(context.Background(), item.Machine, item.ConversationID)
	if err != nil || c == nil {
		t.Fatalf("logical conversation: %+v %v", c, err)
	}
	a, ok := c.Active()
	if !ok || c.Epoch != item.ExpectedEpoch || c.Switch != nil || a.MachineID != "server" || a.SessionID != "fresh-chat" || len(c.Segments) != segments {
		t.Fatalf("the conversation left its source: %+v", c)
	}
}

func TestConversationSwitchReceiptRetriesAfterDisconnect(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
	}{
		{"offline", apierr.ErrOffline},
		{"request_not_sent", rpc.NotSent(rpc.ErrClosed)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newConversationSwitchTestRig(t)
			lostReply := errors.New("fake link reset after preparation")
			var receipt any // Both handlers access the receipt under the fake hub's lock.
			r.f.mu.Lock()
			prepare := r.f.nodes["assistant.segment.prepare"]
			r.f.mu.Unlock()
			r.f.answerNode("assistant.segment.prepare", func(machine string, raw json.RawMessage) (any, error) {
				var err error
				receipt, err = prepare(machine, raw)
				if err != nil {
					return nil, err
				}
				return nil, lostReply
			})
			r.f.answerNode("assistant.segment.receipt", func(string, json.RawMessage) (any, error) {
				return map[string]bool{"unknown": true}, nil
			})
			started, item := conversationSwitchTestStart(t, r)
			conversationSwitchTestWaitSwitch(t, r, item, "in_doubt", lostReply.Error())
			preparation := conversationSwitchTestPreparationFor(t, r, item)

			r.f.answerNode("assistant.segment.receipt", func(string, json.RawMessage) (any, error) { return nil, tt.err })
			var op *db.ConversationSwitch
			waitFor(t, "failed receipt check to be recorded", func() bool {
				r.s.logicalHistory().LogicalSweep(t.Context())
				var err error
				op, err = r.d.ConversationSwitch(t.Context(), item.Machine, item.ConversationID, item.OperationID)
				return err == nil && op != nil && (op.Phase == "rejected" || op.Error == tt.err.Error())
			})
			if op.Phase != "in_doubt" {
				t.Fatalf("receipt error %v left switch %q (%q), want in_doubt", tt.err, op.Phase, op.Error)
			}

			r.f.answerNode("assistant.segment.receipt", func(_ string, raw json.RawMessage) (any, error) {
				var params struct {
					OperationID string `json:"operation_id"`
				}
				if err := json.Unmarshal(raw, &params); err != nil {
					return nil, err
				}
				if params.OperationID != preparation["operation_id"] {
					return nil, errors.New("receipt queried a different preparation")
				}
				return receipt, nil
			})
			conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched"})
			conversationSwitchTestPreparationFor(t, r, item)
		})
	}
}

func TestConversationSwitchInitialPrepareOfflineIsRefused(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	r.f.answerNode("assistant.segment.prepare", func(string, json.RawMessage) (any, error) {
		return nil, apierr.ErrOffline
	})
	started, item := conversationSwitchTestStart(t, r)
	conversationSwitchTestWaitSwitch(t, r, item, "rejected", "preparation refused")
	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "refused"})
	conversationSwitchTestOnSource(t, r, item, 1)
}

// A preparation whose receipt stays unknown keeps retrying within the limit, keeping its latest error; past the limit,
// counted from the switch's start, it ends refused with that error and the conversation stays on its source.
func TestConversationSwitchUnknownReceiptEndsRefusedWithItsReason(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	conversationSwitchTestUnknownReceipt(r)
	started, item := conversationSwitchTestStart(t, r)

	op := conversationSwitchTestWaitSwitch(t, r, item, "in_doubt", "fake receipt unavailable")
	created := op.CreatedAt
	for range 3 {
		r.s.logicalHistory().LogicalSweep(context.Background())
		conversationSwitchTestSettle(t, r.s)
	}
	if report := conversationSwitchTestStatus(t, r.s, started.BatchID); conversationSwitchTestItemFor(t, report, "fresh-chat").Outcome != "switching" {
		t.Fatalf("ended before its limit: %+v", report)
	}
	if op, _ = r.d.ConversationSwitch(context.Background(), item.Machine, item.ConversationID, item.OperationID); !op.CreatedAt.Equal(created) {
		t.Fatalf("retries moved the switch's start: %v then %v", created, op.CreatedAt)
	}

	conversationSwitchTestLimit(t, r.s, time.Nanosecond)
	report := conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "refused"})
	got := conversationSwitchTestItemFor(t, report, "fresh-chat")
	if !strings.Contains(got.Reason, "could not be confirmed") || !strings.Contains(got.Reason, "last error") || !strings.Contains(got.Reason, "fake receipt unavailable") {
		t.Fatalf("refusal does not name its real cause: %q", got.Reason)
	}
	conversationSwitchTestOnSource(t, r, item, 1)
	conversationSwitchTestNoSyntheticMessage(t, r)
}

// conversationSwitchTestNotices counts the rolled-back switch notices in conversation's feed.
func conversationSwitchTestNotices(t *testing.T, r *conversationSwitchTestRig, conversation string) []string {
	t.Helper()
	items, err := r.s.feedItems(context.Background(), conversation, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		var body noticeBody
		if it.Kind == feedNotice && json.Unmarshal(it.Body, &body) == nil && strings.HasPrefix(it.ID, "switch-expired-") {
			out = append(out, body.Text)
		}
	}
	return out
}

// A switch stuck before activation past its limit is rolled back to its source launcher, which takes messages
// again, and the main conversation and the conversation itself are told once: a conversation that cannot take
// messages is never left unnoticed (the switch that stayed preparing for hours, 2026-11-28).
func TestConversationSwitchPastItsLimitRollsBackAndTellsTheMainConversation(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	setSettings(t, r.s, func(cfg *Settings) { cfg.Main = "main-chat" })
	conversationSwitchTestUnknownReceipt(r)
	started, item := conversationSwitchTestStart(t, r)
	conversationSwitchTestWaitSwitch(t, r, item, "in_doubt", "fake receipt unavailable")
	if got := conversationSwitchTestNotices(t, r, "main-chat"); len(got) != 0 {
		t.Fatalf("told before the limit: %q", got)
	}

	conversationSwitchTestLimit(t, r.s, time.Nanosecond)
	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "refused"})
	conversationSwitchTestOnSource(t, r, item, 1)
	for range 3 {
		r.s.logicalHistory().LogicalSweep(context.Background())
		conversationSwitchTestSettle(t, r.s)
	}
	for _, conversation := range []string{"main-chat", "fresh-chat"} {
		got := conversationSwitchTestNotices(t, r, conversation)
		if len(got) != 1 || !strings.Contains(got[0], "fallback") {
			t.Fatalf("%s must be told once that the switch was rolled back: %q", conversation, got)
		}
	}
	conversationSwitchTestNoSyntheticMessage(t, r)
}

// The default limit is minutes, not the half hour a stuck switch used to keep its conversation unreachable for.
func TestConversationSwitchPrepareLimitIsMinutes(t *testing.T) {
	if logicalhistory.SwitchPrepareLimit > 10*time.Minute || logicalhistory.SwitchPrepareLimit < time.Minute {
		t.Fatalf("prepare limit %s", logicalhistory.SwitchPrepareLimit)
	}
	if logicalhistory.SummaryTimeout > time.Minute || logicalhistory.SummaryTimeout*4 > logicalhistory.SwitchPrepareLimit {
		t.Fatalf("summary timeout %s must leave the switch room within its limit %s", logicalhistory.SummaryTimeout, logicalhistory.SwitchPrepareLimit)
	}
}

// A prepared target that cannot take over (its source cannot be retired) ends the same way: the target is abandoned
// and closed, and the source is told it is not retired.
func TestConversationSwitchPreparedTargetEndsAndIsClosed(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	r.f.answerNode("assistant.segment.retire", func(string, json.RawMessage) (any, error) {
		return nil, errors.New("fake retire failure")
	})
	started, item := conversationSwitchTestStart(t, r)
	conversationSwitchTestWaitSwitch(t, r, item, "prepared", "fake retire failure")

	conversationSwitchTestLimit(t, r.s, time.Nanosecond)
	report := conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "refused"})
	if reason := conversationSwitchTestItemFor(t, report, "fresh-chat").Reason; !strings.Contains(reason, "could not take over") || !strings.Contains(reason, "fake retire failure") {
		t.Fatalf("refusal does not name its real cause: %q", reason)
	}
	conversationSwitchTestOnSource(t, r, item, 2)
	waitFor(t, "the abandoned target to close", func() bool {
		r.s.logicalHistory().LogicalSweep(context.Background())
		for _, call := range conversationSwitchTestAllCalls(r) {
			if call.Method == "session.close" && strings.Contains(string(call.Params), "prepared-chat-1") {
				return true
			}
		}
		return false
	})
	restored := false
	for _, call := range conversationSwitchTestAllCalls(r) {
		restored = restored || call.Method == "assistant.segment.restore" && strings.Contains(string(call.Params), `"fresh-chat"`)
	}
	if !restored {
		t.Fatal("the source was not told it is not retired")
	}
}

// restore_batch_id cancels an item whose switch has not activated, back to its saved settings; the original item ends
// refused, and nothing is prepared again.
func TestConversationSwitchRestoreCancelsAnUnfinishedItem(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	conversationSwitchTestUnknownReceipt(r)
	started, item := conversationSwitchTestStart(t, r)
	conversationSwitchTestWaitSwitch(t, r, item, "in_doubt", "fake receipt unavailable")
	conversationSwitchTestSettle(t, r.s)

	preview := conversationSwitchTestItemFor(t, r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`","preview":true}`), "fresh-chat")
	if preview.Outcome != "ready" || preview.Target != item.Before {
		t.Fatalf("restore preview of an unfinished item: %+v", preview)
	}
	if op, _ := r.d.ConversationSwitch(context.Background(), item.Machine, item.ConversationID, item.OperationID); op.Phase != "in_doubt" {
		t.Fatalf("preview changed the switch: %+v", op)
	}

	restoring := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
	got := conversationSwitchTestItemFor(t, restoring, "fresh-chat")
	if restoring.BatchID == "" || restoring.RestoreOf != started.BatchID || got.Outcome != "switched" || got.Target != item.Before || !strings.Contains(got.Reason, "cancelled") {
		t.Fatalf("restore of an unfinished item: %+v", restoring)
	}
	original := conversationSwitchTestItemFor(t, conversationSwitchTestStatus(t, r.s, started.BatchID), "fresh-chat")
	if original.Outcome != "refused" || !strings.Contains(original.Reason, "cancelled by restore batch "+restoring.BatchID) {
		t.Fatalf("original item after the cancel: %+v", original)
	}
	conversationSwitchTestOnSource(t, r, item, 1)
	if again := conversationSwitchTestItemFor(t, conversationSwitchTestStatus(t, r.s, restoring.BatchID), "fresh-chat"); again.Outcome != "switched" {
		t.Fatalf("restore batch moved on: %+v", again)
	}
	if n := len(conversationSwitchTestPreparations(r)); n != 0 {
		t.Fatalf("restore prepared a conversation: %d", n)
	}
}

// An item whose switch activates while the restore waits for confirmation is not cancelled: the re-check after
// confirmation refuses it, and the switch finishes.
func TestConversationSwitchRestoreLeavesASwitchThatActivated(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	conversationSwitchTestUnknownReceipt(r)
	started, item := conversationSwitchTestStart(t, r)
	conversationSwitchTestWaitSwitch(t, r, item, "in_doubt", "fake receipt unavailable")
	conversationSwitchTestSettle(t, r.s)

	confirm := func(string) (bool, string, error) {
		// The receipt is found while the person is deciding, and the switch activates.
		r.f.answerNode("assistant.segment.receipt", func(_ string, raw json.RawMessage) (any, error) {
			model := "new-model"
			r.f.known["late-chat"] = true
			r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{SessionID: "late-chat", MachineID: "server", Assistant: true, Agent: "codex", Launcher: "fallback", Model: model, RequestedModel: &model, Effort: "low", Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100})
			return map[string]any{"session_id": "late-chat", "prepared": true}, nil
		})
		waitFor(t, "the switch to activate", func() bool {
			r.s.logicalHistory().LogicalSweep(context.Background())
			c, err := r.d.LogicalConversation(context.Background(), item.Machine, item.ConversationID)
			return err == nil && c != nil && c.Epoch == item.ExpectedEpoch+1
		})
		return true, "", nil
	}
	a := convswitch.ConversationsSwitchArgs{RestoreBatchID: started.BatchID}
	report, outcome, err := r.s.convswitch().ExecuteSwitches(context.Background(), a, "", r.s.conversationSwitchResolver("server"), confirm)
	if err != nil || outcome != "" {
		t.Fatalf("restore: %v %q", err, outcome)
	}
	if got := conversationSwitchTestItemFor(t, report, "fresh-chat"); got.Outcome != "refused" {
		t.Fatalf("an activated switch was cancelled: %+v", report)
	}
	conversationSwitchTestSettle(t, r.s)
	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched"})
	c, err := r.d.LogicalConversation(context.Background(), item.Machine, item.ConversationID)
	if a, ok := c.Active(); err != nil || !ok || a.SessionID != "late-chat" {
		t.Fatalf("the activated switch did not finish: %+v %v", c, err)
	}
}

// conversationSwitchTestHold sits between the service and the rig's fake hub. It can hold one node method until
// released, without holding the fake's lock, and it keeps fresh-chat's retirement mark the way the node does: a
// restore is refused as busy while a retire holds the conversation's lock.
type conversationSwitchTestHold struct {
	inner   Hub
	method  string
	entered chan struct{}
	release chan struct{}

	mu       sync.Mutex
	retiring bool
	retired  bool
}

func conversationSwitchTestHoldOn(r *conversationSwitchTestRig, method string) *conversationSwitchTestHold {
	h := &conversationSwitchTestHold{inner: r.s.hub, method: method, entered: make(chan struct{}), release: make(chan struct{})}
	r.s.hub = &hubOver{Hub: r.s.hub, deviceCall: h.call}
	return h
}

func (h *conversationSwitchTestHold) call(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	fresh := strings.Contains(string(p.Params), `"fresh-chat"`)
	switch {
	case p.Method == "assistant.segment.retire" && fresh:
		h.mu.Lock()
		h.retiring = true
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			h.retiring, h.retired = false, true
			h.mu.Unlock()
		}()
	case p.Method == "assistant.segment.restore" && fresh:
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.retiring {
			return nil, errors.New("fake conversation busy")
		}
		h.retired = false
	}
	if p.Method == h.method {
		select {
		case <-h.entered:
		default:
			close(h.entered)
			<-h.release
		}
	}
	return h.inner.DeviceCall(ctx, p)
}

func (h *conversationSwitchTestHold) retirement() (retiring, retired bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.retiring, h.retired
}

// A restore that cancels a prepared switch while that switch's retire of its source is still on the node: the
// cancel's own restore meets the node busy, the retire then lands, and the source must still end up not retired.
func TestConversationSwitchCancelDuringRetireLeavesTheSourceUsable(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	hold := conversationSwitchTestHoldOn(r, "assistant.segment.retire")
	started, item := conversationSwitchTestStart(t, r)
	go r.s.logicalHistory().LogicalSweep(context.Background())
	select {
	case <-hold.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the switch never retired its source")
	}

	restoring := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
	if got := conversationSwitchTestItemFor(t, restoring, "fresh-chat"); got.Outcome != "switched" || !strings.Contains(got.Reason, "cancelled") {
		t.Fatalf("restore during the retire: %+v", restoring)
	}
	close(hold.release)
	waitFor(t, "the source to be usable after the late retire", func() bool {
		retiring, retired := hold.retirement()
		return !retiring && !retired
	})
	conversationSwitchTestSettle(t, r.s)
	if _, retired := hold.retirement(); retired {
		t.Fatal("the late retire left the source retired")
	}
	conversationSwitchTestOnSource(t, r, item, 2)
}

// The restore batch with its cancel is saved before the cancel runs, so a crash on either side of the cancel ends
// the same way after a restart: the cancel is done once, the restore item is switched and the original refused.
func TestConversationSwitchRestoreCancelSurvivesACrash(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	conversationSwitchTestUnknownReceipt(r)
	started, item := conversationSwitchTestStart(t, r)
	conversationSwitchTestWaitSwitch(t, r, item, "in_doubt", "fake receipt unavailable")
	conversationSwitchTestSettle(t, r.s)

	// A concurrent action holds the epoch lock, so the saved cancel cannot run yet.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	lock, err := pgx.Connect(ctx, os.Getenv("PERSONA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close(context.Background())
	tx, err := lock.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `SELECT epoch FROM logical_conversations WHERE machine_id=$1 AND session_id=$2 FOR SHARE`, item.Machine, item.ConversationID); err != nil {
		t.Fatal(err)
	}
	restoring := r.postSwitch(t, `{"restore_batch_id":"`+started.BatchID+`"}`)
	if got := conversationSwitchTestItemFor(t, restoring, "fresh-chat"); restoring.BatchID == "" || got.Outcome != "queued" || got.OperationID != item.OperationID {
		t.Fatalf("the cancel was not saved before it ran: %+v", restoring)
	}
	if op, _ := r.d.ConversationSwitch(context.Background(), item.Machine, item.ConversationID, item.OperationID); op.Phase != "in_doubt" {
		t.Fatalf("cancelled under the lock: %+v", op)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	restarted := withSettings(t, r.f, New(Options{Hub: r.f, Store: func() Store { return r.d }, Logf: testLogf(t)}))
	conversationSwitchTestDrive(t, restarted, restoring.BatchID, map[string]string{"fresh-chat": "switched"})
	reason := "cancelled by restore batch " + restoring.BatchID
	if op, _ := r.d.ConversationSwitch(context.Background(), item.Machine, item.ConversationID, item.OperationID); op.Phase != "rejected" || !strings.Contains(op.Error, reason) {
		t.Fatalf("restart did not finish the saved cancel: %+v", op)
	}
	conversationSwitchTestDrive(t, restarted, started.BatchID, map[string]string{"fresh-chat": "refused"})

	// After the cancel: the save of its outcome is lost. The next run finds the cancel done by this batch.
	var state convswitch.ConversationSwitchState
	if _, err := r.d.Setting(context.Background(), convswitch.SwitchesKey, &state); err != nil {
		t.Fatal(err)
	}
	for bi := range state.Batches {
		if state.Batches[bi].ID == restoring.BatchID {
			state.Batches[bi].Items[0].Outcome, state.Batches[bi].Items[0].Reason = convswitch.Queued, ""
		}
	}
	if err := r.d.PutSetting(context.Background(), convswitch.SwitchesKey, state); err != nil {
		t.Fatal(err)
	}
	again := withSettings(t, r.f, New(Options{Hub: r.f, Store: func() Store { return r.d }, Logf: testLogf(t)}))
	got := conversationSwitchTestItemFor(t, conversationSwitchTestDrive(t, again, restoring.BatchID, map[string]string{"fresh-chat": "switched"}), "fresh-chat")
	if !strings.Contains(got.Reason, "cancelled") {
		t.Fatalf("a cancel done before the crash was not recognised: %+v", got)
	}
	conversationSwitchTestOnSource(t, r, item, 1)
	if n := len(conversationSwitchTestPreparations(r)); n != 0 {
		t.Fatalf("restore prepared a conversation: %d", n)
	}
}

func TestConversationSwitchBatchLeavesPoolAvailable(t *testing.T) {
	const batchSize, poolSize, parallelism = 13, 8, 4
	release := make(chan struct{})
	var waiting, peak atomic.Int32
	r := newConversationSwitchTestRigWithHub(t, func(inner Hub) Hub {
		return &hubOver{Hub: inner, deviceCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
			if call.Method == "assistant.segment.prepare" {
				n := waiting.Add(1)
				defer waiting.Add(-1)
				for prev := peak.Load(); prev < n && !peak.CompareAndSwap(prev, n); prev = peak.Load() {
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-release:
				}
			}
			// The rig's prepare handler reads the batch through the same pool, like a node callback to the hub.
			return inner.DeviceCall(ctx, call)
		}}
	})
	var chats []string
	for i := range batchSize {
		chats = append(chats, fmt.Sprintf("idle-chat-%02d", i))
	}
	r.f.mu.Lock()
	for _, chat := range chats {
		r.f.known[chat] = true
		r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{
			MachineID: "server", SessionID: chat, Assistant: true, Agent: "claude",
			Launcher: "sub", Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100,
		})
	}
	r.f.mu.Unlock()
	body, err := json.Marshal(map[string]any{"conversation_ids": chats, "launcher": "fallback", "model": "new-model"})
	if err != nil {
		t.Fatal(err)
	}
	batch := r.postSwitch(t, string(body))
	if len(batch.Items) != batchSize {
		t.Fatalf("expected %d items, got %+v", batchSize, batch)
	}
	outcomes := make(map[string]string, batchSize)
	for _, item := range batch.Items {
		if item.Outcome != "switching" {
			t.Fatalf("idle chat did not start switching: %+v", item)
		}
		outcomes[item.ConversationID] = "switched"
	}

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	// Observe pool saturation independently so the diagnostic still works when the application's pool is out of slots.
	observer, err := pgx.Connect(ctx, os.Getenv("PERSONA_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close(context.Background())
	swept := make(chan struct{})
	go func() {
		defer close(swept)
		r.s.logicalHistory().LogicalSweep(ctx)
	}()
	defer func() {
		cancel()
		<-swept
		conversationSwitchTestSettle(t, r.s)
	}()
	var held int
	waitFor(t, "a wave of blocked preparations or pool saturation", func() bool {
		if err := observer.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE pid=ANY($1) AND state='idle in transaction'`, r.d.BackendPIDs()).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held == poolSize || waiting.Load() >= parallelism && held == 0
	})
	probe, stopProbe := context.WithTimeout(ctx, time.Second)
	defer stopProbe()
	var saved json.RawMessage
	if found, err := r.d.Setting(probe, "assistant.conversation_switches", &saved); err != nil || !found {
		t.Fatalf("settings read during a %d-item switch with MaxConns=%d and %d idle transactions: found=%t, err=%v", batchSize, poolSize, held, found, err)
	}
	if held != 0 {
		t.Fatalf("%d transactions held while node preparation was paused", held)
	}
	close(release)
	<-swept
	conversationSwitchTestDrive(t, r.s, batch.BatchID, outcomes)
	if got := peak.Load(); got != parallelism {
		t.Fatalf("peak concurrent preparations = %d, want %d", got, parallelism)
	}
	if got := len(conversationSwitchTestPreparations(r)); got != batchSize {
		t.Fatalf("started %d preparations for %d switches", got, batchSize)
	}
}

func TestConversationSwitchCancelWhileWaitingForPreparation(t *testing.T) {
	for _, method := range []string{"assistant.segment.prepare", "assistant.segment.receipt"} {
		t.Run(method, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			r := newConversationSwitchTestRigWithHub(t, func(inner Hub) Hub {
				return &hubOver{Hub: inner, deviceCall: func(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
					if call.Method != method {
						return inner.DeviceCall(ctx, call)
					}
					close(entered)
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-release:
						return json.RawMessage(`{"session_id":"late-candidate","prepared":true}`), nil
					}
				}}
			})
			_, item := conversationSwitchTestStart(t, r)
			if method == "assistant.segment.receipt" {
				if err := r.d.PutConversationHandoff(ctx, item.Machine, item.ConversationID, item.OperationID, json.RawMessage(`{"summary":"saved handoff"}`)); err != nil {
					t.Fatal(err)
				}
				if won, err := r.d.ClaimConversationPreparation(ctx, item.Machine, item.ConversationID, item.OperationID, ""); err != nil || !won {
					t.Fatalf("preparation claim: won=%t, err=%v", won, err)
				}
			}
			r.s.logicalHistory().LogicalSweep(ctx)
			defer func() {
				cancel()
				conversationSwitchTestSettle(t, r.s)
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatalf("never reached %s: %v", method, ctx.Err())
			}
			cancelled, err := r.d.CancelConversationSwitch(ctx, item.Machine, item.ConversationID, item.OperationID, item.ExpectedEpoch, "cancel while preparing")
			if err != nil || !cancelled {
				t.Fatalf("cancel while the node waited: cancelled=%t, err=%v", cancelled, err)
			}
			close(release)
			conversationSwitchTestSettle(t, r.s)
			conversationSwitchTestOnSource(t, r, item, 1)
			candidates, err := r.d.ConversationPreparedCandidates(ctx)
			if err != nil || len(candidates) != 1 || candidates[0].SessionID != "late-candidate" || candidates[0].OperationID != item.OperationID {
				t.Fatalf("late preparation was not retained for cleanup: %+v, %v", candidates, err)
			}
			r.s.logicalHistory().LogicalSweep(ctx)
			candidates, err = r.d.ConversationPreparedCandidates(ctx)
			if err != nil || len(candidates) != 0 {
				t.Fatalf("abandoned candidate was not cleaned up: %+v, %v", candidates, err)
			}
			for _, call := range conversationSwitchTestAllCalls(r) {
				if call.Method == "session.close" && string(call.Params) == `{"session_id":"late-candidate"}` {
					return
				}
			}
			t.Fatal("late candidate was not closed")
		})
	}
}

func TestConversationSwitchAgyResumeOrHandoff(t *testing.T) {
	for _, tc := range []struct{ loaded, chat bool }{{true, false}, {false, false}, {false, true}} {
		loaded := tc.loaded
		t.Run(fmt.Sprintf("loaded=%t/chat=%t", loaded, tc.chat), func(t *testing.T) {
			r := newConversationSwitchTestRig(t)
			launchers := agyWrapperLaunchers("path")
			r.f.mu.Lock()
			r.f.launcherList = launchers
			r.f.mu.Unlock()
			putRcLaunchers(t, r.s, map[string][]proto.Launcher{"server": launchers})
			r.f.setSessions("server", proto.Session{SessionID: "fresh-chat", MachineID: "server", Assistant: true, Agent: "agy", Launcher: "agy", SourceKind: proto.SourceRuntime, SourceInstanceID: "agy", Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100})
			var checked atomic.Bool
			r.f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
				var p map[string]any
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				result := devicewire.SegmentTarget{Registered: true, Prepare: true, Engine: "agy|runtime:agy", SupervisionPolicy: true}
				if p["resume_session"] == "fresh-chat" && p["launcher"] == "agy-wrapper" {
					checked.Store(true)
					if loaded {
						result.ResumeSession = "fresh-chat"
					}
				}
				return result, nil
			})
			if tc.chat {
				alias, ok := r.s.models().ExecDeclFor(t.Context(), "assistant").Alias("agy-wrapper")
				if !ok {
					t.Fatal("missing wrapper")
				}
				result, err := r.s.convswitch().ChatSwitch(t.Context(), assistantwire.ChatModelSwitchReq{Target: botTarget{Kind: targetPersona, MachineID: "server", SessionID: "fresh-chat"}, MessageID: "agy-change", Patch: assistantwire.ChatModelPatch{Runtime: "agy", Channel: alias.Spec.Channel}})
				if err != nil || result.Outcome != assistantwire.ChatSwitching || !checked.Load() {
					t.Fatalf("resume escalation: %+v %v checked=%t", result, err, checked.Load())
				}
				return
			}
			started := r.postSwitch(t, `{"conversation_ids":["fresh-chat"],"launcher":"agy-wrapper"}`)
			conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": convswitch.Switched})
			state, _, err := r.s.convswitch().Load(t.Context())
			if err != nil || len(state.Batches) != 1 || len(state.Batches[0].Items) != 1 {
				t.Fatalf("batch: %+v, %v", state, err)
			}
			item := state.Batches[0].Items[0]
			level, prepares, epoch := proto.SwitchResume, 0, int64(1)
			if !loaded {
				level, prepares, epoch = proto.SwitchHandoff, 1, 2
			} else if item.SummarySource != "" || item.SummaryFallback != "" {
				t.Fatal("a successful resume must not build a handoff summary")
			}
			if !checked.Load() || item.Level != level || item.EpochAfter() != epoch || len(conversationSwitchTestPreparations(r)) != prepares {
				t.Fatalf("checked=%t, item=%+v, prepares=%d", checked.Load(), item, len(conversationSwitchTestPreparations(r)))
			}
			conversationSwitchTestNoSyntheticMessage(t, r)
		})
	}
}
