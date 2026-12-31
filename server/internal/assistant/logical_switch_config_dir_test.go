//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"net/http"
	"testing"
)

func TestConversationSwitchPreparesClaudeInAssistantProfile(t *testing.T) {
	tests := []struct {
		name      string
		launcher  string
		engine    string
		configDir string
		want      any
	}{
		{name: "claude legacy profile", launcher: "claude", engine: "claude", configDir: models.AssistantConfigDirLegacy, want: models.AssistantConfigDirLegacy},
		{name: "claude runtime omits profile", launcher: "claude-runtime", engine: "claude|runtime:runtime-other", configDir: models.AssistantConfigDirLegacy},
		{name: "codex omits profile", launcher: "fallback", engine: "codex", configDir: models.AssistantConfigDirLegacy},
		{name: "antigravity omits profile", launcher: "agy", engine: "agy", configDir: models.AssistantConfigDirLegacy},
		{name: "claude default profile", launcher: "claude", engine: "claude"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newConversationSwitchTestRig(t)
			setModel(t, r.s, "assistant", ModelBinding{ConfigDir: tc.configDir})
			r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				return devicewire.SegmentTarget{Registered: true, Engine: tc.engine, SupervisionPolicy: true, Prepare: true}, nil
			})

			code, raw := conversationSwitchTestCall(t, r.s, http.MethodPost,
				"/api/v1/assistant/conversation-switches", "",
				`{"conversation_ids":["fresh-chat"],"launcher":"`+tc.launcher+`","model":"new-model"}`)
			started := conversationSwitchTestDecode(t, code, raw)
			report := conversationSwitchTestDrive(t, r.s, started.BatchID, map[string]string{"fresh-chat": "switched"})
			item := conversationSwitchTestItemFor(t, report, "fresh-chat")
			prepare := conversationSwitchTestPreparationFor(t, r, item)
			if got := prepare["config_dir"]; got != tc.want {
				t.Fatalf("prepare config_dir = %v, want %v; params=%+v", got, tc.want, prepare)
			}
		})
	}
}

func TestConversationSwitchRechecksBindingAfterTargetProbe(t *testing.T) {
	r, ctx := newConversationSwitchTestRig(t), t.Context()
	binding, err := r.s.models().ReadBinding(ctx, "assistant")
	if err != nil {
		t.Fatal(err)
	}
	r.f.answerNodeLoopback("assistant.segment.check", func(string, json.RawMessage) (any, error) {
		setModel(t, r.s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
		return devicewire.SegmentTarget{Registered: true, Engine: "claude", SupervisionPolicy: true, Prepare: true}, nil
	})
	p := convswitch.LogicalSwitchRequest{OperationID: "stale-binding", ExpectedEpoch: 1, MachineID: "server", Launcher: "claude", Model: "new-model"}
	if _, err := r.s.logicalHistory().BeginLogicalSwitchWithBinding(ctx, "server", "fresh-chat", p, &binding); !errors.Is(err, models.ErrModelConflict) {
		t.Fatalf("switch after binding change: %v", err)
	}
	if sw, err := r.d.ConversationSwitch(ctx, "server", "fresh-chat", p.OperationID); err != nil || sw != nil {
		t.Fatalf("unexpected switch record: %+v %v", sw, err)
	}
}

func TestConversationSwitchPreservesExplicitConfigDir(t *testing.T) {
	for _, tc := range []struct {
		name     string
		op       string
		binding  string
		launcher string
		engine   string
		request  string
		want     string
	}{
		{name: "explicit legacy beside default binding", op: "explicit-config-legacy", launcher: "claude", engine: "claude", request: models.AssistantConfigDirLegacy, want: models.AssistantConfigDirLegacy},
		{name: "explicit default beside legacy binding", op: "explicit-config-default", binding: models.AssistantConfigDirLegacy, launcher: "claude", engine: "claude", request: "default", want: "default"},
		{name: "runtime drops explicit profile", op: "explicit-config-runtime", launcher: "claude-runtime", engine: "claude|runtime:runtime-other", request: models.AssistantConfigDirLegacy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newConversationSwitchTestRig(t)
			setModel(t, r.s, "assistant", ModelBinding{ConfigDir: tc.binding})
			r.f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				return devicewire.SegmentTarget{Registered: true, Engine: tc.engine, SupervisionPolicy: true, Prepare: true}, nil
			})

			p := convswitch.LogicalSwitchRequest{
				OperationID: tc.op, ExpectedEpoch: 1, MachineID: "server",
				Launcher: tc.launcher, Model: "new-model", ConfigDir: tc.request,
			}
			if _, err := r.s.logicalHistory().Begin(t.Context(), "server", "fresh-chat", p); err != nil {
				t.Fatal(err)
			}
			sw, err := r.d.ConversationSwitch(t.Context(), "server", "fresh-chat", p.OperationID)
			if err != nil || sw == nil {
				t.Fatalf("stored switch: %+v %v", sw, err)
			}
			var stored convswitch.LogicalSwitchRequest
			if err := json.Unmarshal(sw.Request, &stored); err != nil {
				t.Fatal(err)
			}
			if stored.ConfigDir != tc.want {
				t.Fatalf("stored config_dir = %q, want %q", stored.ConfigDir, tc.want)
			}
		})
	}
}

func TestZeroTurnRecoveryCarriesClaudeProfile(t *testing.T) {
	rig := setupZeroTurnPlaceholderRig(t, 6, "not_found", false)
	ctx := t.Context()
	setModel(t, rig.s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
	conv, err := rig.d.LogicalConversation(ctx, "server", "side-chat")
	if err != nil {
		t.Fatal(err)
	}
	active, ok := conv.Active()
	if !ok {
		t.Fatal("no active segment")
	}
	active.Engine, active.Launcher = "claude", "claude"
	next, err := rig.s.logicalHistory().BeginZeroTurnRecoverySwitch(ctx, rig.d, conv, active)
	if err != nil {
		t.Fatal(err)
	}
	if next.Switch == nil {
		t.Fatal("zero-turn recovery did not begin a switch")
	}
	var request convswitch.LogicalSwitchRequest
	if err := json.Unmarshal(next.Switch.Request, &request); err != nil {
		t.Fatal(err)
	}
	if request.ConfigDir != models.AssistantConfigDirLegacy {
		t.Fatalf("recovery config_dir = %q, want %q", request.ConfigDir, models.AssistantConfigDirLegacy)
	}
}

func TestConversationSwitchReplayUsesStoredClaudeProfile(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	ctx := t.Context()
	setModel(t, r.s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
	p := convswitch.LogicalSwitchRequest{
		OperationID:   "replay-config-dir",
		ExpectedEpoch: 1,
		MachineID:     "server",
		Launcher:      "claude",
		Model:         "new-model",
	}
	if _, err := r.s.logicalHistory().Begin(ctx, "server", "fresh-chat", p); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.logicalHistory().Begin(ctx, "server", "fresh-chat", p); err != nil {
		t.Fatalf("replay with empty client config_dir: %v", err)
	}
	sw, err := r.d.ConversationSwitch(ctx, "server", "fresh-chat", p.OperationID)
	if err != nil || sw == nil {
		t.Fatalf("stored switch: %+v %v", sw, err)
	}
	var stored convswitch.LogicalSwitchRequest
	if err := json.Unmarshal(sw.Request, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.ConfigDir != models.AssistantConfigDirLegacy {
		t.Fatalf("stored config_dir = %q, want %q", stored.ConfigDir, models.AssistantConfigDirLegacy)
	}
}

func TestConversationSwitchReplayKeepsClaudeProfileWithoutASecondPrepare(t *testing.T) {
	r := newConversationSwitchTestRig(t)
	setModel(t, r.s, "assistant", ModelBinding{ConfigDir: models.AssistantConfigDirLegacy})
	r.f.answerNode("assistant.segment.check", func(_ string, raw json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		return devicewire.SegmentTarget{Registered: true, Engine: "claude", SupervisionPolicy: true, Prepare: true}, nil
	})

	code, raw := conversationSwitchTestCall(t, r.s, http.MethodPost,
		"/api/v1/assistant/conversation-switches", "",
		`{"conversation_ids":["busy-chat"],"launcher":"claude","model":"new-model"}`)
	started := conversationSwitchTestDecode(t, code, raw)
	if item := conversationSwitchTestItemFor(t, started, "busy-chat"); item.Outcome != "queued" {
		t.Fatalf("busy conversation was not queued: %+v", item)
	}

	restarted := withSettings(t, r.f, New(Options{Hub: r.f, Store: func() Store { return r.d }, Logf: testLogf(t)}))
	r.setTurn(proto.StatusIdle)
	report := conversationSwitchTestDrive(t, restarted, started.BatchID, map[string]string{"busy-chat": "switched"})
	item := conversationSwitchTestItemFor(t, report, "busy-chat")
	prepare := conversationSwitchTestPreparationFor(t, r, item)
	if prepare["config_dir"] != models.AssistantConfigDirLegacy {
		t.Fatalf("replayed prepare config_dir = %v; params=%+v", prepare["config_dir"], prepare)
	}
	if got := len(conversationSwitchTestPreparations(r)); got != 1 {
		t.Fatalf("replayed preparation count = %d, want 1", got)
	}
}
