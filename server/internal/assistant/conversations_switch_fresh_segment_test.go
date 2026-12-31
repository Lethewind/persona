//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/conversation/cardbook/cardbooktest"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory/logicalhistorytest"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/ownconfig"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func freshSegmentSwitchToolCall(t *testing.T, s *Service, arguments string) convswitch.ConversationSwitchReport {
	t.Helper()
	text, err := s.runTool(outboundonce.WithOwnerConfirmed(context.Background()), "server", "main-chat", "conversations_switch", json.RawMessage(arguments))
	mustDo(t, err)
	var report convswitch.ConversationSwitchReport
	mustDo(t, json.Unmarshal([]byte(text), &report))
	if len(report.Items) != 1 {
		t.Fatalf("conversation switch items: %+v", report)
	}
	return report
}

func TestConversationSwitchRejectsClientAutomaticSectionMarker(t *testing.T) {
	s := newTestService(t, newFakeHub().withMachine())
	const body = `{"operation_id":"operation","expected_epoch":1,"source_machine_id":"box","machine_id":"box","launcher":"example","auto_fresh_segment":true}`
	for _, tc := range []struct{ lang, message string }{
		{"en", "Remove auto_fresh_segment from the request. Persona sets it when it starts a new section automatically."},
		{"zh-Hans", "请从请求中去掉 auto_fresh_segment 字段。Persona 自动开启新一段对话时会设置它。"},                 // i18n-ignore: expected localized HTTP response
		{"ja", "リクエストから auto_fresh_segment フィールドを除いてください。Persona が会話に新しい区切りを自動で作るときに設定します。"}, // i18n-ignore: expected localized HTTP response
	} {
		t.Run(tc.lang, func(t *testing.T) {
			r := appRequest(t, s, http.MethodPost, "/api/v1/assistant/conversations/chat/switch", body, tc.lang)
			if r.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400. Body: %s", r.Code, r.Body.String())
			}
			var response struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			mustDo(t, json.Unmarshal(r.Body.Bytes(), &response))
			if response.Code != "bad_request" || response.Error != tc.message {
				t.Fatalf("error = %+v, want bad_request with %q", response, tc.message)
			}
			t.Logf("HTTP %d, %s: %s", r.Code, response.Code, response.Error)
		})
	}
}

func newFreshAgyRig(t *testing.T, summary string) *conversationSwitchTestRig {
	t.Helper()
	r := newConversationSwitchTestRig(t)
	model := "test-model"
	r.f.mu.Lock()
	r.f.known["agy-chat"] = true
	r.f.sessions["server"] = append(r.f.sessions["server"], proto.Session{SessionID: "agy-chat", MachineID: "server", Assistant: true, Agent: "agy", Launcher: "gem-agy",
		Model: model, RequestedModel: &model, Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100,
	})
	r.f.mu.Unlock()
	putLaunchers(t, r.s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "gem-agy", Agent: "agy", BaseURL: "https://provider.example", Model: model,
		Models: []proto.ProviderModel{{ID: model}},
	}})
	r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
		return devicewire.SegmentTarget{Registered: true, Engine: "agy", SupervisionPolicy: true, Prepare: true}, nil
	})
	r.f.answerNode(DeviceAssistantHandoff, func(string, json.RawMessage) (any, error) {
		return map[string]any{"summary": summary}, nil
	})
	return r
}

func TestConversationSwitchFreshSegmentQueuesOnActiveMainAgy(t *testing.T) {
	const handoff = "Open to-do: todo-123; unresolved wait: the owner's decision; key file: docs/assistant/assistant.md."
	r := newFreshAgyRig(t, handoff)
	ctx := t.Context()
	row, _ := r.s.session(ctx, "server", "agy-chat")
	row.SessionID, row.Status, row.State = "main-chat", proto.StatusWorking, proto.StateWorking
	r.f.setSessions("server", row)
	const request = `{"conversation_ids":["main-chat"],"launcher":"gem-agy","model":"test-model","fresh_segment":true}`
	started := freshSegmentSwitchToolCall(t, r.s, request)
	if started.Items[0].Outcome != convswitch.Queued || started.BatchID == "" || !started.Items[0].FreshSegment || started.Items[0].OperationID == "" {
		t.Fatalf("fresh same-execution switch was not durably planned: %+v", started)
	}
	if duplicate := freshSegmentSwitchToolCall(t, r.s, request); duplicate.Items[0].Outcome != convswitch.Refused || duplicate.BatchID != "" {
		t.Fatalf("duplicate rotation: %+v", duplicate)
	}
	if calls := conversationSwitchTestOperationCallsFor(r, "main-chat"); len(calls) != 0 {
		t.Fatalf("queued rotation reached the node: %+v", calls)
	}
	row.Status, row.State = proto.StatusIdle, proto.StateIdle
	r.f.setSessions("server", row)
	r.s.convswitch().Wake()
	waitFor(t, "idle wake to start the saved operation", func() bool {
		op, err := r.d.ConversationSwitch(ctx, "server", "main-chat", started.Items[0].OperationID)
		return err == nil && op != nil
	})
	conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"main-chat": convswitch.Switched})
	settled := freshSegmentSwitchToolCall(t, r.s, `{"batch_id":"`+started.BatchID+`"}`)
	if settled.Items[0].SummarySource != proto.HandoffSummaryRuntime || settled.Items[0].SummaryFallback != "" {
		t.Fatalf("agy fresh switch did not report runtime summary provenance: %+v", settled.Items[0])
	}
	logical, err := r.d.LogicalConversation(ctx, "server", "main-chat")
	if err != nil || logical == nil || logical.Epoch != 2 || len(logical.Segments) != 2 || len(visibleSegments(logical)) != 2 {
		t.Fatalf("same-execution rotation did not retain two segments at epoch 2: %+v, %v", logical, err)
	}
	if active, ok := logical.Active(); !ok || active.ID == logical.Segments[0].ID || active.Launcher != "gem-agy" || active.Model != "test-model" || logical.Switch != nil {
		t.Fatalf("fresh target is not the active same-execution segment: %+v", logical)
	}
	preparations := conversationSwitchTestPreparations(r)
	if len(preparations) != 1 || preparations[0]["launcher"] != "gem-agy" || preparations[0]["model"] != "test-model" {
		t.Fatalf("fresh target preparations: %+v", preparations)
	}
	if _, exists := preparations[0]["text"]; exists {
		t.Fatalf("the prepared target was not empty: %+v", preparations[0])
	}
	conversationSwitchTestNoSyntheticMessage(t, r)

	to := func(id string) []map[string]any {
		r.f.mu.Lock()
		defer r.f.mu.Unlock()
		var out []map[string]any
		for _, p := range r.f.agentSent {
			if p["session_id"] == id {
				out = append(out, p)
			}
		}
		return out
	}
	send := func(text, id string) {
		t.Helper()
		mustDo(t, r.s.call(ctx, "server", DeviceSessionSend, map[string]any{"session_id": "main-chat", "text": text, "client_msg_id": id}, nil))
	}
	send("continue with the current request", "fresh-owner-1")
	waitFor(t, "the first input on the fresh agy segment", func() bool {
		r.s.logicalHistory().LogicalSweep(ctx)
		return len(to("prepared-chat-1")) == 1
	})
	first := to("prepared-chat-1")[0]
	firstText := fmt.Sprint(first["text"])
	if first["client_msg_id"] != "fresh-owner-1" || !strings.Contains(firstText, handoff) ||
		!strings.Contains(firstText, "continue with the current request") || strings.Count(firstText, "<persona-context") != 1 {
		t.Fatalf("the first fresh-segment input did not carry the handoff once: %+v", first)
	}
	send("the following input", "fresh-owner-2")
	waitFor(t, "the second input on the fresh agy segment", func() bool {
		r.s.logicalHistory().LogicalSweep(ctx)
		return len(to("prepared-chat-1")) == 2
	})
	secondText := fmt.Sprint(to("prepared-chat-1")[1]["text"])
	if strings.Contains(secondText, "<persona-context") || strings.Contains(secondText, handoff) {
		t.Fatalf("the handoff was injected more than once: %q", secondText)
	}
	if got := to("main-chat"); len(got) != 0 {
		t.Fatalf("input reached the retired source: %+v", got)
	}

	restoring := freshSegmentSwitchToolCall(t, r.s, `{"restore_batch_id":"`+started.BatchID+`"}`)
	if restoring.RestoreOf != started.BatchID || !restoring.Items[0].FreshSegment {
		t.Fatalf("restore lost the fresh-segment intent: %+v", restoring)
	}
	conversationSwitchTestDrive(t, r.s, restoring.BatchID, map[string]string{"main-chat": convswitch.Switched})
	logical, err = r.d.LogicalConversation(ctx, "server", "main-chat")
	if err != nil || logical == nil || logical.Epoch != 3 || len(logical.Segments) != 3 || len(visibleSegments(logical)) != 3 {
		t.Fatalf("same-execution restore did not create a third retained segment: %+v, %v", logical, err)
	}
	preparations = conversationSwitchTestPreparations(r)
	if len(preparations) != 2 || preparations[1]["launcher"] != "gem-agy" || preparations[1]["model"] != "test-model" {
		t.Fatalf("restore did not prepare the exact saved execution: %+v", preparations)
	}
}

func TestAutoFreshCompactionFailedSessionsChanged(t *testing.T) {
	for _, sid := range []string{"main-chat", "lead-chat", "side-chat"} {
		t.Run(sid, func(t *testing.T) {
			r := newFreshAgyRig(t, "")
			ctx, now := t.Context(), time.Now().UTC()
			if r.s.autoFreshSegmentPolicy().Enabled() {
				t.Fatal("routine rotation must default to off")
			}
			row := proto.Session{MachineID: "server", SessionID: sid, Assistant: true, Agent: "agy", Launcher: "gem-agy", Model: "test-model", Status: proto.StatusIdle, State: proto.StateIdle, Rev: 100, UpdatedAt: now,
				Compaction: &proto.Compaction{StartedAt: now.Add(-time.Minute), FinishedAt: &now, State: proto.CompactionFailed, Error: "INVALID_ARGUMENT (code 400): Request contains an invalid argument."}}
			if sid == "main-chat" {
				running := row
				running.Compaction = &proto.Compaction{State: proto.CompactionRunning, StartedAt: row.Compaction.StartedAt}
				r.s.SessionsChanged(ctx, DeviceSessions{MachineID: "server", Sessions: []proto.Session{running}})
			}
			r.f.setSessions("server", row)
			update := DeviceSessions{MachineID: "server", Sessions: []proto.Session{row}}
			r.s.SessionsChanged(ctx, update)
			r.s.SessionsChanged(ctx, update)
			var batch convswitch.ConversationSwitchBatch
			waitFor(t, "automatic recovery batch", func() bool {
				state, _, err := r.s.convswitch().Load(ctx)
				if err != nil || len(state.Batches) != 1 {
					return false
				}
				batch = state.Batches[0]
				return true
			})
			if batch.AutoFresh == nil || batch.AutoFresh.Reason != "compact_failed_recovery" || len(batch.Items) != 1 || !batch.Items[0].FreshSegment {
				t.Fatalf("unexpected recovery: %+v", batch)
			}
			conversationSwitchTestDrive(t, r.s, batch.ID, map[string]string{sid: convswitch.Switched})
			receipt := freshSegmentSwitchToolCall(t, r.s, `{"batch_id":"`+batch.ID+`"}`).Items[0]
			if receipt.SummarySource != proto.HandoffSummaryNone || receipt.SummaryFallback == "" {
				t.Fatalf("expected a completed handoff even without a summary: %+v", receipt)
			}
			c, err := r.d.LogicalConversation(ctx, "server", sid)
			if err != nil || c == nil || c.Epoch != 2 || len(c.Segments) != 2 || c.SessionID != sid {
				t.Fatalf("conversation after recovery: %+v, %v", c, err)
			}
			if a, ok := c.Active(); !ok || a.MachineID != "server" || a.Launcher != "gem-agy" || a.Model != "test-model" {
				t.Fatalf("execution changed: %+v", a)
			}
			if sid == "lead-chat" && !r.s.supervisionRoleOf(ctx, sid).IsLeader() {
				t.Fatal("the direction lost its lead")
			}
			conversationSwitchTestNoSyntheticMessage(t, r)
		})
	}
}

func TestConversationSwitchFreshSegmentRefusesPendingInteraction(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	row, _ := r.s.session(t.Context(), "server", "busy-chat")
	row.PendingInteractions = 1
	r.f.setSessions("server", row)
	const target = `"conversation_ids":["busy-chat"],"launcher":"sub","model":"old-model","effort":"medium"`
	report := freshSegmentSwitchToolCall(t, r.s, `{`+target+`,"fresh_segment":true}`)
	item := report.Items[0]
	if report.BatchID != "" || item.Outcome != convswitch.Refused || item.Code != convswitch.ReasonNeedsYou || item.OperationID != "" {
		t.Fatalf("pending interaction allowed a fresh segment: %+v", report)
	}
	if logical, err := r.d.LogicalConversation(t.Context(), "server", "busy-chat"); err != nil || logical != nil {
		t.Fatalf("refused fresh segment changed the conversation: %+v, %v", logical, err)
	}
	if calls := conversationSwitchTestOperationCallsFor(r, "busy-chat"); len(calls) != 0 {
		t.Fatalf("refused fresh segment reached the node: %+v", calls)
	}
	ordinary := freshSegmentSwitchToolCall(t, r.s, `{`+target+`}`)
	if ordinary.BatchID == "" || ordinary.Items[0].Outcome != convswitch.Queued || ordinary.Items[0].FreshSegment {
		t.Fatalf("ordinary busy switch no longer queues: %+v", ordinary)
	}
	// Both blocked checks compare physical machine ids; an empty card id and empty machine do not match each other.
	r.s.devs = &aliasDevs{fleetDevs: newFleetDevs(), alias: map[string]string{"connected": "server"}}
	for _, tc := range []struct {
		card, machine string
		want          bool
	}{{"connected", "server", true}, {"", "", false}} {
		pendCard(r.s, cardbooktest.Card{Ix: proto.Interaction{ID: "ix_alias", SessionID: "busy-chat", MachineID: tc.card}})
		ordinaryBlocked := r.s.logicalHistory().ConversationExecutionView(tc.machine, "busy-chat", proto.Session{}, false).SwitchBlocked()
		hostBlocked, _ := r.s.conversationSwitchBlocked(tc.machine, "busy-chat", proto.Session{}, false)
		if ordinaryBlocked != tc.want || hostBlocked != tc.want {
			t.Fatalf("blocked with card %q and machine %q: ordinary=%v host=%v, want %v", tc.card, tc.machine, ordinaryBlocked, hostBlocked, tc.want)
		}
	}
}

func TestHandoffSummaryDisablesThinking(t *testing.T) {
	f := newFakeHub()
	s := newTestService(t, f)
	f.setHello(logicalhistorytest.SummaryModel(t, true))
	call, err := logicalhistory.HandoffSummaryCall("en", "Continue the draft")
	mustDo(t, err)
	result, err := s.models().RunModelCall(t.Context(), "kb", "conversation handoff", "conversation handoff", call)
	mustDo(t, err)
	if result.Text != "Continue the draft" {
		t.Fatalf("handoff summary = %q, stop reason = %q", result.Text, result.StopReason)
	}
}

func TestConversationSwitchSummarySourceAndFallbackReceipt(t *testing.T) {
	t.Run("live runtime summary bypasses stale empty persisted summary", func(t *testing.T) {
		const checkpointSummary = "Live agy CHECKPOINT summary"
		r := newFreshAgyRig(t, checkpointSummary)
		logicalhistorytest.SeedHandoff(t, r.d, "")
		started := freshSegmentSwitchToolCall(t, r.s, `{"conversation_ids":["agy-chat"],"launcher":"gem-agy","model":"test-model","fresh_segment":true}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"agy-chat": convswitch.Switched})
		status := freshSegmentSwitchToolCall(t, r.s, `{"batch_id":"`+started.BatchID+`"}`)
		if status.Items[0].SummarySource != proto.HandoffSummaryRuntime || status.Items[0].SummaryFallback != "" {
			t.Fatalf("expected runtime summary without fallback, got %+v", status.Items[0])
		}
		rawHandoff := logicalhistorytest.PendingHandoff(t, r.d)
		var saved mainHandoff
		if err := json.Unmarshal(rawHandoff, &saved); err != nil || saved.Summary != checkpointSummary || saved.SummarySource != proto.HandoffSummaryRuntime {
			t.Fatalf("saved handoff did not keep live checkpoint summary: %+v (err=%v)", saved, err)
		}
	})

	t.Run("fallback degradation exposes summary_source and summary_fallback on batch receipt", func(t *testing.T) {
		// An empty runtime summary forces synthesis, which returns no summary in this fixture.
		r := newFreshAgyRig(t, "")
		logicalSummaryTestTimeout(t, 50*time.Millisecond)
		started := freshSegmentSwitchToolCall(t, r.s, `{"conversation_ids":["agy-chat"],"launcher":"gem-agy","model":"test-model","fresh_segment":true}`)
		conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"agy-chat": convswitch.Switched})
		status := freshSegmentSwitchToolCall(t, r.s, `{"batch_id":"`+started.BatchID+`"}`)
		if status.Items[0].SummarySource != proto.HandoffSummaryNone || strings.TrimSpace(status.Items[0].SummaryFallback) == "" {
			t.Fatalf("expected non-silent fallback receipt metadata, got %+v", status.Items[0])
		}
	})

	t.Run("in-place switch omits summary_source and summary_fallback for backward compatibility", func(t *testing.T) {
		r := newConversationSwitchTestRig(t)
		r.setTurn(proto.StatusIdle)
		text, err := r.s.runTool(outboundonce.WithOwnerConfirmed(context.Background()), "server", "main-chat", "conversations_switch", json.RawMessage(`{"conversation_ids":["fresh-chat"],"launcher":"sub","model":"old-model","effort":"high"}`))
		mustDo(t, err)
		if strings.Contains(text, `"summary_source"`) || strings.Contains(text, `"summary_fallback"`) {
			t.Fatalf("in-place switch must omit handoff summary fields: %s", text)
		}
	})
}

func TestAutoFreshSegmentManagerConfigAndBoundedRender(t *testing.T) {
	file, ctx, now := filepath.Join(t.TempDir(), "manager.json"), context.Background(), time.Now().UTC()
	mustDo(t, os.WriteFile(file, []byte(`{"assistant":{"auto_fresh_segment":{"enabled":true,"idle_minutes":20,"min_compactions":2,"session_ids":["lead-a","lead-b"],"exclude_session_ids":["lead-b"]}}}`), 0o600))
	s := newTestService(t, newFakeHub().withMachine())
	if s.autoFreshSegmentPolicy().Enabled() {
		t.Fatal("default manager config must leave auto_fresh_segment disabled")
	}
	s.repositoryConfig = file
	p := s.autoFreshSegmentPolicy()
	if targets := s.autoFresh().Targets(ctx, p); !p.Enabled() || p.IdleMinutes() != 20 || p.MinCompactions() != 2 || p.MaxItems() != segmentrotate.DefaultMaxItems || len(targets) != 1 || targets[0].Session() != "lead-a" {
		t.Fatalf("unexpected auto_fresh_segment policy/targets: %+v %+v", p, targets)
	}
	mustDo(t, os.WriteFile(file, []byte(`{"assistant":{"auto_fresh_segment":{"enabled":true,"min_compactions":0,"max_items":0}}}`), 0o600))
	if _, err := ownconfig.Read(file, maxSupervisionBatchMinutes); err == nil || s.autoFreshSegmentPolicy().Enabled() {
		t.Fatal("invalid manager.json must be rejected and fail closed")
	}
	s.todos.mu.Lock()
	s.todos.loaded, s.todos.todos = true, map[string]*Todo{"todo_open": {ID: "todo_open", Title: "Ship PR", Origin: "lead-a", Phase: assistantwire.TaskPhaseWaiting, WaitState: &assistantwire.TaskWaitState{Reason: "review"}, UpdatedAt: now}, "todo_done": {ID: "todo_done", Title: "Old", Origin: "lead-a", DoneAt: &now, UpdatedAt: now}, "todo_other": {ID: "todo_other", Title: "Other", DirectionID: "lead-b", UpdatedAt: now}}
	s.todos.mu.Unlock()
	ptrs := s.segmentTodos(ctx, "lead-a", s.settings(ctx).MachineID, "")
	rendered := logicalhistory.RenderHandoffJSON("en", mustJSON(mainHandoff{Summary: `<persona-context kind="compaction-recovery" title="Compaction recovery" checkpoint="cp-1">old</persona-context>` + strings.Repeat("多字节🚀", 4000), OpenTodos: ptrs}), "keep user text")
	if prefix := strings.TrimSuffix(rendered, "keep user text"); len(ptrs) == 0 || len(ptrs) > segmentrotate.OpenTodosMaxBytes || !strings.Contains(ptrs, "todo_open") || !strings.Contains(ptrs, "blocker: review") || strings.Contains(ptrs, "todo_done") || strings.Contains(ptrs, "todo_other") || s.segmentTodos(ctx, "lead-empty", s.settings(ctx).MachineID, "") != "" || !utf8.ValidString(rendered) || !strings.HasSuffix(rendered, "\nkeep user text") || len(prefix) > segmentrotate.BlockMaxBytes || strings.Count(prefix, "<persona-context") != 1 || strings.Contains(prefix, "Compaction recovery") || !strings.Contains(prefix, "todo_open") {
		t.Fatalf("handoff/open-todos invariant violated: ptrs=%q bytes=%d tags=%d", ptrs, len(prefix), strings.Count(prefix, "<persona-context"))
	}
}

func TestAutoFreshInputWinsAtActivation(t *testing.T) {
	r := newFreshAgyRig(t, "")
	ctx, now := t.Context(), time.Now()
	const sid = "main-chat"
	row := proto.Session{MachineID: "server", SessionID: sid, Assistant: true, Agent: "agy", Launcher: "gem-agy", Model: "test-model", Status: proto.StatusIdle, State: proto.StateIdle, ContextTokens: 100, Rev: 100, UpdatedAt: now.Add(-time.Hour)}
	r.f.setSessions("server", row)
	sw := r.s.convswitch()
	policy := segmentrotate.NewPolicy(true, 10, 0, 0, 60, 30, true, false).WithTaskBoundary(0, 50)
	sw.Rotations().SetOverridePolicy(&policy)
	if sw.Rotations().Sweep(ctx, r.s.autoFresh(), now) != 1 {
		t.Fatal("expected one automatic rotation")
	}
	r.f.beforeNodeCall("assistant.segment.retire", func(ctx context.Context, _ DeviceCall) error {
		r.f.beforeNodeCall("assistant.segment.retire", nil)
		return r.d.EnqueueConversationInput(ctx, "server", sid, "owner", 1, json.RawMessage(`{"method":"assistant.send","params":{"session_id":"main-chat","text":"new input","client_msg_id":"owner"}}`))
	})
	source, err := r.d.LogicalConversation(ctx, "server", sid)
	mustDo(t, err)
	if err := r.s.logicalHistory().AdvanceLogicalConversation(ctx, r.d, source); !errors.Is(err, db.ErrConversationEpoch) {
		t.Fatalf("input did not cancel activation: %v", err)
	}
	state, err := sw.Refresh(ctx)
	mustDo(t, err)
	c, err := r.d.LogicalConversation(ctx, "server", sid)
	mustDo(t, err)
	pending, err := r.d.ConversationInputPending(ctx, "server", sid)
	if err != nil || !pending || c.Epoch != 1 || c.Switch != nil || state.Batches[0].Items[0].Outcome != convswitch.Refused {
		t.Fatalf("expected input on original segment, pending=%v epoch=%d batch=%+v err=%v", pending, c.Epoch, state.Batches, err)
	}
}

func TestReferenceCarry(t *testing.T) {
	for _, source := range []proto.HandoffSummarySource{proto.HandoffSummaryPersisted, proto.HandoffSummaryRuntime, proto.HandoffSummaryNone} {
		t.Run(string(source), func(t *testing.T) {
			r := newFreshAgyRig(t, "")
			setSettings(t, r.s, func(v *Settings) { v.Carry.Turn(true) })
			r.f.setHello(logicalhistorytest.SummaryModel(t, false))
			r.f.answerNode(DeviceAssistantHandoff, logicalhistorytest.ReferenceSource(t, r.d, source))
			todo, err := r.s.createTodo(t.Context(), "Review the draft", "", "agy-chat", "")
			mustDo(t, err)
			started := freshSegmentSwitchToolCall(t, r.s, `{"conversation_ids":["agy-chat"],"launcher":"gem-agy","model":"test-model","fresh_segment":true}`)
			conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"agy-chat": convswitch.Switched})
			var h mainHandoff
			mustDo(t, json.Unmarshal(logicalhistorytest.PendingHandoff(t, r.d), &h))
			if h.Summary != "" || h.SummarySource != proto.HandoffSummaryNone || h.SummaryFallback != "" ||
				!strings.Contains(h.OpenTodos, todo.ID) || h.WorkflowProtocols == "" ||
				h.NativeSessionID != "previous" || h.TranscriptPath != "/previous.jsonl" ||
				h.FromLauncher != "gem-agy" || h.FromModel != "test-model" ||
				len(h.Recent) != 2 || h.Recent[0].Text != "question" || h.Recent[1].Text != "answer" {
				t.Fatalf("unexpected reference handoff: %+v", h)
			}
		})
	}
}
