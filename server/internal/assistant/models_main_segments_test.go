//go:build !assistant_shard || assistant_models

package assistant

import (
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings/processpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"strings"
	"testing"
)

func TestMainOverrideDoesNotRebindAnExplicitLogicalSegment(t *testing.T) {
	s, _, d, _ := logicalPair(t, "codex")
	setSettings(t, s, func(cfg *Settings) {
		cfg.Main = "side-chat"
		cfg.MainMachineID = "server"
		cfg.Leaders = []string{"side-chat"}
	})
	shared := ModelBinding{Provider: "launcher.claude", Model: "shared-default", Effort: "low"}
	setModel(t, s, "assistant", shared)
	setModel(t, s, models.PurposeMain, ModelBinding{Provider: "launcher.claude", Model: "main-default", Effort: "high"})
	c := activatePair(t, d)
	params := map[string]any{}
	if err := s.sendModel(t.Context(), "server", "side-chat", params, s.lang(t.Context())); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "codex" || params["model"] != "target-model" || params["effort"] != "medium" {
		t.Fatalf("main setting replaced explicit segment choice: %v", params)
	}
	after, err := d.LogicalConversation(t.Context(), "server", "side-chat")
	if err != nil || after.Epoch != c.Epoch || after.SessionID != c.SessionID {
		t.Fatalf("main settings changed logical identity: %+v %v", after, err)
	}
	if cfg := s.settings(t.Context()); cfg.Main != "side-chat" || len(cfg.Leaders) != 1 || cfg.Leaders[0] != "side-chat" {
		t.Fatalf("main settings changed role: %+v", cfg)
	}
	if got, err := s.models().ResolveModel(t.Context(), "assistant"); err != nil || got != shared {
		t.Fatalf("main settings changed side defaults: %+v %v", got, err)
	}
}

func TestMainDefaultWaitsForExplicitSwitchBeforeCrossingExecutionPaths(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, model string
	}{
		{"another engine", "cx", "gpt-5"},
		{"same engine in another runtime", "hosted-claude", "opus"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := pickFixture(t)
			f.setSessions("server", proto.Session{SessionID: "main", Agent: "claude", Assistant: true, Launcher: "gw"})
			f.mu.Lock()
			f.launcherList = append(f.launcherList, proto.Launcher{Name: "hosted-claude", Source: "runtime-other", Agent: "claude", Assistant: true})
			f.mu.Unlock()
			f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				return devicewire.SegmentTarget{Registered: true, Prepare: true, Engine: "claude|runtime:runtime-other"}, nil
			})
			setModel(t, s, models.PurposeMain, ModelBinding{Provider: "launcher." + tc.launcher, Model: tc.model})
			p := map[string]any{}
			err := s.sendModel(t.Context(), "server", "main", p, s.lang(t.Context()))
			var refusal *rpc.Error
			if !errors.As(err, &refusal) || refusal.Code == assistantwire.CodeLauncherOtherKind || !strings.Contains(string(refusal.Data), `"delivered":"none"`) {
				t.Fatalf("default implicitly changed execution: %v %v", p, err)
			}
			if _, kept := s.models().ModelPickOf(t.Context(), "server", "main"); kept || s.settings(t.Context()).Main != "main" {
				t.Fatal("a default save changed conversation ownership or its explicit choice")
			}
		})
	}
}

func TestRuntimeMainAppliesOwnBindingWithoutChangingOtherRuntimeChats(t *testing.T) {
	for _, tc := range []struct {
		name, session, target string
		own, refused          bool
	}{
		{"legacy main", "main", "hosted-one", false, false},
		{"own main model", "main", "hosted-one", true, false},
		{"side stays on its runtime", "side", "hosted-one", true, false},
		{"main cannot resume natively", "main", "claude", true, true},
		{"main cannot resume another runtime", "main", "hosted-two", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := pickFixture(t)
			f.mu.Lock()
			f.launcherList = append(f.launcherList,
				proto.Launcher{Name: "hosted-one", Source: "runtime-one", Agent: "claude", Assistant: true},
				proto.Launcher{Name: "hosted-two", Source: "runtime-two", Agent: "claude", Assistant: true})
			f.mu.Unlock()
			f.setSessions("server", proto.Session{SessionID: tc.session, Assistant: true, Agent: "claude", Launcher: "hosted-one", SourceKind: proto.SourceRuntime, SourceInstanceID: "runtime-one"})
			f.answerNode("assistant.segment.check", func(string, json.RawMessage) (any, error) {
				identity := "claude"
				if tc.target == "hosted-two" {
					identity += "|runtime:runtime-two"
				}
				return devicewire.SegmentTarget{Registered: true, Prepare: true, Engine: identity}, nil
			})
			if tc.own {
				setModel(t, s, models.PurposeMain, ModelBinding{Provider: "launcher." + tc.target, Model: "main-model", Effort: "high"})
			}
			p := map[string]any{}
			err := s.sendModel(t.Context(), "server", tc.session, p, s.lang(t.Context()))
			if tc.refused {
				var refusal *rpc.Error
				if !errors.As(err, &refusal) || !strings.Contains(string(refusal.Data), `"delivered":"none"`) {
					t.Fatalf("runtime default changed execution: %v %v", p, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.own && tc.session == "main" {
				if p["launcher"] != "hosted-one" || p["model"] != "main-model" || p["effort"] != "high" {
					t.Fatalf("runtime main ignored own binding: %v", p)
				}
			} else if p["launcher"] != nil || p["model"] != nil || p["effort"] != nil {
				t.Fatalf("runtime inheritance changed: %v", p)
			}
		})
	}
}

func TestSendParamsSegmentedSessionPolicies(t *testing.T) {
	on, off := true, false
	for _, tc := range []struct {
		name        string
		preferences *bool
		optOut      bool
		role        string
		want        map[string]any
	}{
		{name: "default_off", want: map[string]any{"follows_setting": false}},
		{name: "disabled", preferences: &off, want: map[string]any{"follows_setting": false}},
		{name: "main", role: "main", preferences: &on, want: map[string]any{
			"interject_background": true, "claude_interactive": true, "follows_setting": false,
		}},
		{name: "explicit_opt_out", preferences: &on, optOut: true, want: map[string]any{
			"interject_background": false, "claude_interactive": false, "follows_setting": false,
		}},
		{name: "leader", role: "leader", preferences: &on, want: map[string]any{
			"interject_background": true, "claude_interactive": true, "follows_setting": true,
		}},
		{name: "background_supervisor", role: "background", preferences: &on, want: map[string]any{
			"interject_background": true, "claude_interactive": true, "follows_setting": true,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			active := reloadSegment("two", 2, "physical", "codex", "codex", "active")
			active.Model = "segment-model"
			s, f, _ := newMemLogicalFixture(t, active)
			f.setSessions("server",
				proto.Session{SessionID: "main", Assistant: true, Agent: "claude", Launcher: "claude"},
				proto.Session{SessionID: "physical", Assistant: true, Agent: "codex", Launcher: "codex"})
			setSettings(t, s, func(cfg *Settings) {
				cfg.Main, cfg.MainMachineID = "another-chat", "server"
				if tc.preferences != nil {
					cfg.Process.Turn(processpolicy.InterjectKey, *tc.preferences)
					cfg.Process.Turn(processpolicy.InteractiveKey, *tc.preferences)
				}
				switch tc.role {
				case "main":
					cfg.Main = "main"
				case "leader":
					cfg.Leaders = []string{"main"}
				case "background":
					cfg.BackgroundSupervisor, cfg.BackgroundSupervisorMachineID = "main", "server"
				}
			})
			p := map[string]any{"session_id": "main", "text": "Continue", "client_msg_id": "follow-up"}
			if tc.optOut {
				p["interject_background"], p["claude_interactive"] = false, false
			}
			ctx := t.Context()
			params, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "main", Params: p})
			if err != nil {
				t.Fatal(err)
			}
			if params["launcher"] != "codex" || params["model"] != "segment-model" || params["is_main"] != (tc.role == "main") {
				t.Fatalf("send did not retain the active segment and conversation role: %v", params)
			}
			assertSendSessionPolicies(t, params, tc.want)

			f.answerNode("assistant.segment.restore", func(string, json.RawMessage) (any, error) {
				return map[string]bool{"ok": true}, nil
			})
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			_, handled, err := s.logicalCall(ctx, "server", DeviceSessionSend, raw)
			if err != nil || !handled {
				t.Fatalf("dispatch to the active segment: handled=%v err=%v", handled, err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.agentSent) != 1 || f.agentSent[0]["session_id"] != "physical" {
				t.Fatalf("expected one physical send: %v", f.agentSent)
			}
			assertSendSessionPolicies(t, f.agentSent[0], tc.want)
		})
	}
}

func TestSendModelSegmentedSessionPolicyError(t *testing.T) {
	s, _, _ := newMemLogicalFixture(t, reloadSegment("two", 2, "physical", "claude", "claude", "active"))
	setSettings(t, s, func(cfg *Settings) {
		on := true
		cfg.Main, cfg.Leaders = "another-chat", []string{"main"}
		cfg.Process.Turn(processpolicy.InterjectKey, on)
		cfg.Process.Turn(processpolicy.InteractiveKey, on)
	})
	ctx := t.Context()
	params := map[string]any{"model": "invalid model", "interject_background": false}
	if err := s.sendModel(ctx, "server", "main", params, s.lang(ctx)); err == nil {
		t.Fatal("accepted an invalid model in the active segment")
	}
	assertSendSessionPolicies(t, params, map[string]any{"interject_background": false})
}

func TestSendModelLarkAgentSessionPolicies(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := t.Context()
	f.setSessions("server", proto.Session{SessionID: "lark-chat", Assistant: true, Agent: "claude", Launcher: "claude"})
	s.originSet(ctx, "server", "lark-chat", conversationhistory.OriginChannel, "larkx", "larkx")
	setModel(t, s, models.PurposeLarkAgent, ModelBinding{Provider: "launcher.claude", Model: "lark-model"})
	setSettings(t, s, func(cfg *Settings) {
		on := true
		cfg.Leaders = []string{"lark-chat"}
		cfg.Process.Turn(processpolicy.InterjectKey, on)
		cfg.Process.Turn(processpolicy.InteractiveKey, on)
	})
	params := map[string]any{}
	if err := s.sendModel(ctx, "server", "lark-chat", params, s.lang(ctx)); err != nil {
		t.Fatal(err)
	}
	if params["launcher"] != "claude" || params["model"] != "lark-model" {
		t.Fatalf("same-engine Lark binding was not applied: %v", params)
	}
	assertSendSessionPolicies(t, params, map[string]any{
		"interject_background": true, "claude_interactive": true, "follows_setting": true,
	})

	params = map[string]any{"claude_interactive": false, "orchestrator": "invalid"}
	var invalidOptions *json.UnmarshalTypeError
	if err := s.sendModel(ctx, "server", "lark-chat", params, s.lang(ctx)); !errors.As(err, &invalidOptions) || params["launcher"] != "claude" {
		t.Fatalf("same-engine Lark override should select Claude and refuse invalid options: %v, %v", params, err)
	}
	assertSendSessionPolicies(t, params, map[string]any{"claude_interactive": false})
}

func TestPageTapSegmentedSessionDoesNotInterject(t *testing.T) {
	s, _, _ := newMemLogicalFixture(t, reloadSegment("two", 2, "physical", "claude", "claude", "active"))
	setSettings(t, s, func(cfg *Settings) {
		on := true
		cfg.Process.Turn(processpolicy.InterjectKey, on)
	})
	params, err := s.viewsComp().PageTapParams(t.Context(), "server", "main", &db.AssistantPageActionRow{
		MessageID: "tap", Text: "Continue",
	})
	if err != nil || params["interject_background"] != false {
		t.Fatalf("page tap must wait for the current turn: %v, %v", params, err)
	}
}

func assertSendSessionPolicies(t *testing.T, params, want map[string]any) {
	t.Helper()
	for _, key := range []string{"interject_background", "claude_interactive", "follows_setting"} {
		got, present := params[key]
		value, set := want[key]
		if present != set || got != value {
			t.Errorf("%s = %v (present=%v), want %v (present=%v)", key, got, present, value, set)
		}
	}
}
