package models

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func strPtr(s string) *string { return &s }

func newInboxModelTestComponent(t *testing.T) (*Component, *serviceHost) {
	t.Helper()
	f := newFakeHub().withMachine()
	return newServiceOnM8(t, f, &platformtest.MemStore{}), f
}

func TestPrepareInboxSessionSendModelSyncAndDivergence(t *testing.T) {
	ctx := t.Context()

	t.Run("unconfigured_binding_leaves_send_bare", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-bare", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			RequestedModel: strPtr("claude-sonnet-4-5"),
		})
		params := map[string]any{"session_id": "s-bare", "text": "ping"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-bare", params)
		if err != nil || cross {
			t.Fatalf("cross=%v err=%v, want false nil", cross, err)
		}
		for _, k := range []string{"launcher", "model", "effort", "model_fingerprint", "permission_mode"} {
			if _, exists := params[k]; exists {
				t.Fatalf("unconfigured binding unexpectedly injected %q into params: %v", k, params)
			}
		}
	})

	t.Run("matching_configured_binding_leaves_send_bare", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
			Provider: "launcher.claude", Model: "claude-sonnet-4-5", Effort: "medium",
		})
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-match", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			RequestedModel: strPtr("claude-sonnet-4-5"), Effort: "medium",
		})
		params := map[string]any{"session_id": "s-match", "text": "ping"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-match", params)
		if err != nil || cross {
			t.Fatalf("cross=%v err=%v, want false nil", cross, err)
		}
		if _, exists := params["launcher"]; exists {
			t.Fatalf("matching binding should leave params bare, got %v", params)
		}
	})

	t.Run("same_engine_updated_model_and_effort_propagates_without_permission_mode", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
			Provider: "launcher.claude", Model: "claude-opus-4-6", Effort: "high", PermissionMode: proto.ModeBypass,
		})
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-update", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			RequestedModel: strPtr("claude-sonnet-4-5"), Effort: "low",
		})
		params := map[string]any{"session_id": "s-update", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-update", params)
		if err != nil || cross {
			t.Fatalf("cross=%v err=%v, want false nil", cross, err)
		}
		if params["launcher"] != "claude" || params["model"] != "claude-opus-4-6" || params["effort"] != "high" {
			t.Fatalf("expected updated launcher/model/effort, got %v", params)
		}
		if fp, _ := params["model_fingerprint"].(string); fp == "" {
			t.Fatalf("expected non-empty model_fingerprint, got %v", params)
		}
		if _, exists := params["permission_mode"]; exists {
			t.Fatalf("permission_mode must not be injected into session.send: %v", params)
		}
		if _, exists := params["launch"]; exists {
			t.Fatalf("launch must not be injected into session.send: %v", params)
		}
	})

	t.Run("same_engine_reset_to_launcher_default_model_carries_fingerprint", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{Provider: "launcher.claude"})
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-reset", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
			RequestedModel: strPtr("claude-opus-4-6"),
		})
		params := map[string]any{"session_id": "s-reset", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-reset", params)
		if err != nil || cross {
			t.Fatalf("cross=%v err=%v, want false nil", cross, err)
		}
		if params["launcher"] != "claude" {
			t.Fatalf("expected launcher=claude, got %v", params)
		}
		if _, hasModel := params["model"]; hasModel {
			t.Fatalf("expected empty model override for launcher default, got %v", params)
		}
		if fp, _ := params["model_fingerprint"].(string); fp == "" {
			t.Fatalf("expected model_fingerprint so node resets runner to launcher default, got %v", params)
		}
	})

	t.Run("explicit_model_pick_overrides_updated_inbox_default", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
			Provider: "launcher.codex", Model: "gpt-5.4",
		})
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-picked", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			RequestedModel: strPtr("claude-sonnet-4-5"),
		})
		if err := s.SetModelPick(ctx, "s-picked", &ModelPick{
			MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", Effort: "low", At: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("SetModelPick: %v", err)
		}
		params := map[string]any{"session_id": "s-picked", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-picked", params)
		if err != nil || cross {
			t.Fatalf("explicit same-engine pick must override cross-engine inbox default: cross=%v err=%v", cross, err)
		}
		if params["launcher"] != "claude" || params["model"] != "claude-haiku-4-5" || params["effort"] != "low" {
			t.Fatalf("expected explicit model_pick in params, got %v", params)
		}
		// Twin reuse must skip closed sessions carrying an explicit model_pick.
		if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", proto.Session{
			MachineID: "server", SessionID: "s-picked", Agent: "claude", Launcher: "claude",
		}); compatErr != nil || compat {
			t.Fatalf("twin reuse must skip closed session with explicit model_pick: compat=%v err=%v", compat, compatErr)
		}
	})

	t.Run("explicit_cross_engine_model_pick_returns_refusal_instead_of_silent_detach", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-picked-cross", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
		})
		if err := s.SetModelPick(ctx, "s-picked-cross", &ModelPick{
			MachineID: "server", Launcher: "codex", Model: "gpt-5.4", At: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("SetModelPick: %v", err)
		}
		params := map[string]any{"session_id": "s-picked-cross", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-picked-cross", params)
		if cross {
			t.Fatalf("explicit cross-engine pick must NOT silently detach onto inbox default")
		}
		if err == nil {
			t.Fatalf("expected explicit refusal error for cross-engine model_pick")
		}
		var other *LauncherOtherKind
		var re *rpc.Error
		if !errors.As(err, &other) && (!errors.As(err, &re) || re.Code != assistantwire.CodeLauncherOtherKind) {
			t.Fatalf("expected launcher_other_kind refusal, got %T: %v", err, err)
		}
	})

	t.Run("unset_effort_and_agy_folded_effort_stay_bare_zero_drift", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
			Provider: "launcher.claude", Model: "claude-sonnet-4-5",
		})
		for _, runtimeDefault := range []string{"auto", "medium"} {
			f.setSessions("server", proto.Session{
				MachineID: "server", SessionID: "s-eff-" + runtimeDefault, Assistant: true,
				Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
				RequestedModel: strPtr("claude-sonnet-4-5"), Effort: runtimeDefault,
			})
			params := map[string]any{"session_id": "s-eff-" + runtimeDefault, "text": "ping"}
			cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-eff-"+runtimeDefault, params)
			if err != nil || cross {
				t.Fatalf("effort=%q: cross=%v err=%v", runtimeDefault, cross, err)
			}
			if _, exists := params["launcher"]; exists {
				t.Fatalf("unset binding effort with runtime default %q should stay bare, got %v", runtimeDefault, params)
			}
		}

		// AGY folded effort: binding (gemini-4-neon, high) folds to gemini-4-neon-high; session
		// reporting model=gemini-4-neon-high + effort=high already matches and stays bare.
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
			Provider: "launcher.agy", Model: "gemini-4-neon", Effort: "high",
		})
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-agy-fold", Assistant: true,
			Agent: "agy", Launcher: "agy", Model: "gemini-4-neon-high",
			RequestedModel: strPtr("gemini-4-neon-high"), Effort: "high",
		})
		params := map[string]any{"session_id": "s-agy-fold", "text": "ping"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-agy-fold", params)
		if err != nil || cross {
			t.Fatalf("agy folded: cross=%v err=%v", cross, err)
		}
		if _, exists := params["launcher"]; exists {
			t.Fatalf("matching AGY folded variant should stay bare, got %v", params)
		}
	})

	t.Run("orchestrator_binding_triggers_sync", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		orchModel := "gemini-orchestrator-neon"
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
			Provider:     "launcher.agy",
			Model:        orchModel,
			Orchestrator: proto.OrchestratorConfig{Planner: "gemini-4-neon-high", Executor: "gemini-4-neon-low"},
		})
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-orch", Assistant: true,
			Agent: "agy", Launcher: "agy", Model: orchModel, RequestedModel: &orchModel,
		})
		params := map[string]any{"session_id": "s-orch", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-orch", params)
		if err != nil || cross {
			t.Fatalf("orchestrator sync: cross=%v err=%v", cross, err)
		}
		if params["orchestrator"] == nil || params["model_fingerprint"] == "" {
			t.Fatalf("expected orchestrator and model_fingerprint in params, got %v", params)
		}
	})

	t.Run("managed_private_profile_and_runtime_boundary_require_fresh_session", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		// Managed Claude launcher -> native claude leaves managed private profile.
		putLaunchers(t, s, StoredLauncher{
			ManagedLauncher: proto.ManagedLauncher{Name: "gw-priv", Agent: "claude", BaseURL: "https://gw.example/v1", APIKey: "example-key"},
		})
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{Provider: "launcher.claude"})
		privSess := proto.Session{
			MachineID: "server", SessionID: "s-priv", Assistant: true,
			Agent: "claude", Launcher: "gw-priv", Model: "claude-sonnet-4-5",
		}
		f.setSessions("server", privSess)
		params := map[string]any{"session_id": "s-priv", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-priv", params)
		if err != nil || !cross {
			t.Fatalf("leaving managed private profile must require fresh session: cross=%v err=%v", cross, err)
		}
		if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", privSess); compatErr != nil || compat {
			t.Fatalf("twin reuse must reject session leaving managed private profile: compat=%v err=%v", compat, compatErr)
		}

		// Runtime-sourced session switching to another launcher requires fresh session.
		rtSess := proto.Session{
			MachineID: "server", SessionID: "s-rt", Assistant: true,
			SourceKind: proto.SourceRuntime, Agent: "claude", Launcher: "claude-rt",
		}
		f.setSessions("server", rtSess)
		params = map[string]any{"session_id": "s-rt", "text": "retry"}
		cross, err = s.PrepareInboxSessionSend(ctx, "server", "s-rt", params)
		if err != nil || !cross {
			t.Fatalf("runtime-to-native launcher switch must require fresh session: cross=%v err=%v", cross, err)
		}
		if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", rtSess); compatErr != nil || compat {
			t.Fatalf("twin reuse must reject runtime session switching launchers: compat=%v err=%v", compat, compatErr)
		}
	})

	t.Run("multi_machine_pool_uses_session_machine", func(t *testing.T) {
		s, f := newInboxModelTestComponent(t)
		f.setSessions("box-b", proto.Session{
			MachineID: "box-b", SessionID: "s-pool", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			RequestedModel: strPtr("claude-sonnet-4-5"),
		})
		var gotMachine string
		s.SetPoolPort(stubInboxPoolPort{
			resolve: func(_ context.Context, poolID, machine string) (proto.ExecutionPoolResolveResult, error) {
				gotMachine = machine
				return proto.ExecutionPoolResolveResult{
					PoolID:   proto.ExecutionPoolID(poolID),
					Kind:     proto.ExecutionPoolNode,
					Machine:  machine,
					Launcher: "claude",
					Spec:     proto.ExecutionSpec{Model: "claude-opus-4-6"},
					Verdict:  proto.CombinationVerdict{Level: proto.CombinationAllowed, WireModel: "claude-opus-4-6"},
				}, nil
			},
		})
		poolID := proto.ExecutionPoolID("pool-inbox")
		if err := s.WriteModelRecord(ctx, "agent.new", modelRecordOf(t, s, "agent.new").Revision, assistantwire.ModelBinding{}, nil, false, &poolID); err != nil {
			t.Fatalf("WriteModelRecord pool: %v", err)
		}
		params := map[string]any{"session_id": "s-pool", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "box-b", "s-pool", params)
		if err != nil || cross {
			t.Fatalf("multi-machine pool: cross=%v err=%v", cross, err)
		}
		if gotMachine != "box-b" {
			t.Fatalf("pool resolved on machine %q, want %q", gotMachine, "box-b")
		}
		if params["model"] != "claude-opus-4-6" {
			t.Fatalf("expected pool-resolved model claude-opus-4-6, got %v", params)
		}
	})

	t.Run("cross_engine_binding_signals_detach_and_blocks_twin_reuse", func(t *testing.T) {
		for _, target := range []string{"codex", "agy"} {
			t.Run("claude_to_"+target, func(t *testing.T) {
				s, f := newInboxModelTestComponent(t)
				setModel(t, s, PurposeAgent, assistantwire.ModelBinding{Provider: "launcher." + target})
				sess := proto.Session{
					MachineID: "server", SessionID: "s-old-claude", Assistant: true,
					Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
				}
				f.setSessions("server", sess)
				params := map[string]any{"session_id": "s-old-claude", "text": "retry"}
				cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-old-claude", params)
				if err != nil || !cross {
					t.Fatalf("expected crossEngine=true, got cross=%v err=%v", cross, err)
				}
				if _, exists := params["launcher"]; exists {
					t.Fatalf("crossEngine detection must leave params untouched, got %v", params)
				}
				if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", sess); compatErr != nil || compat {
					t.Fatalf("expected closed claude twin session to be incompatible with %s: compat=%v err=%v", target, compat, compatErr)
				}
				compatSess := proto.Session{
					MachineID: "server", SessionID: "s-matching", Assistant: true,
					Agent: target, Launcher: target,
				}
				if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", compatSess); compatErr != nil || !compat {
					t.Fatalf("expected %s twin session to be compatible with %s: compat=%v err=%v", target, target, compat, compatErr)
				}
			})
		}
	})

	t.Run("model_picks_store_read_failure_fails_closed_for_send_and_twin_reuse", func(t *testing.T) {
		wantErr := i18n.Err("assistant-model_pick.err_unreadable").Error()

		for _, tc := range []struct {
			name       string
			binding    assistantwire.ModelBinding
			seedPick   *ModelPick
			wantCross  bool
			wantModel  string
			wantCompat bool
		}{
			{
				name:    "cross_engine_default_with_explicit_pick",
				binding: assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4"},
				seedPick: &ModelPick{
					MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", Effort: "low", At: time.Now().UTC(),
				},
				wantCross:  false,
				wantModel:  "claude-haiku-4-5",
				wantCompat: false,
			},
			{
				name:       "same_engine_default_without_pick",
				binding:    assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus-4-6", Effort: "high"},
				seedPick:   nil,
				wantCross:  false,
				wantModel:  "claude-opus-4-6",
				wantCompat: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &inboxPickErrStore{MemStore: &platformtest.MemStore{}}
				if tc.seedPick != nil {
					if err := st.PutSetting(ctx, ModelPicksKey, map[string]ModelPick{"s-fail-store": *tc.seedPick}); err != nil {
						t.Fatalf("PutSetting model_picks: %v", err)
					}
				}
				f := newFakeHub().withMachine()
				s := newServiceOnM8(t, f, st)
				setModel(t, s, PurposeAgent, tc.binding)
				sess := proto.Session{
					MachineID: "server", SessionID: "s-fail-store", Assistant: true,
					Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
					RequestedModel: strPtr("claude-sonnet-4-5"),
				}
				f.setSessions("server", sess)

				// Inject store read failure on ModelPicksKey: both PrepareInboxSessionSend and
				// InboxSessionEngineCompatible must fail closed without applying inbox.agent or detaching.
				st.setPickReadErr(errors.New("db temporarily unavailable"))
				params := map[string]any{"session_id": "s-fail-store", "text": "retry"}
				cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-fail-store", params)
				if err == nil || err.Error() != wantErr {
					t.Fatalf("PrepareInboxSessionSend err = %v, want %q", err, wantErr)
				}
				if cross {
					t.Fatalf("PrepareInboxSessionSend on unreadable pick must not signal crossEngine detach")
				}
				for _, k := range []string{"launcher", "model", "effort", "exec", "model_fingerprint", "proc_fingerprint"} {
					if _, exists := params[k]; exists {
						t.Fatalf("unreadable pick must not mutate params[%q]: %v", k, params)
					}
				}
				compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", sess)
				if compatErr == nil || compatErr.Error() != wantErr || compat {
					t.Fatalf("InboxSessionEngineCompatible = (%v, %v), want (false, %q)", compat, compatErr, wantErr)
				}

				// Once store recovers, PrepareInboxSessionSend and InboxSessionEngineCompatible resume normally.
				st.setPickReadErr(nil)
				params = map[string]any{"session_id": "s-fail-store", "text": "retry"}
				cross, err = s.PrepareInboxSessionSend(ctx, "server", "s-fail-store", params)
				if err != nil || cross != tc.wantCross {
					t.Fatalf("recovered PrepareInboxSessionSend = (%v, %v), want (%v, nil)", cross, err, tc.wantCross)
				}
				if gotModel, _ := params["model"].(string); gotModel != tc.wantModel {
					t.Fatalf("recovered params[model] = %q, want %q (params=%v)", gotModel, tc.wantModel, params)
				}
				compat, compatErr = s.InboxSessionEngineCompatible(ctx, "server", sess)
				if compatErr != nil || compat != tc.wantCompat {
					t.Fatalf("recovered InboxSessionEngineCompatible = (%v, %v), want (%v, nil)", compat, compatErr, tc.wantCompat)
				}
			})
		}
	})

	t.Run("logical_pick_lookup_failure_fails_closed_even_when_pick_book_loaded", func(t *testing.T) {
		wantErr := i18n.Err("assistant-model_pick.err_unreadable").Error()
		s, f := newInboxModelTestComponent(t)
		setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
			Provider: "launcher.codex", Model: "gpt-5.4",
		})
		sess := proto.Session{
			MachineID: "server", SessionID: "s-logical-err", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			RequestedModel: strPtr("claude-sonnet-4-5"),
		}
		f.setSessions("server", sess)
		if err := s.SetModelPick(ctx, "s-logical-err", &ModelPick{
			MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", Effort: "low", At: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("SetModelPick: %v", err)
		}
		// Wrap host so LogicalPickConversation fails even though modelPicks book is already loaded in memory.
		errHost := &inboxPickErrHost{Host: s.host, logicalErr: errors.New("logical lookup unavailable")}
		s.host = errHost

		params := map[string]any{"session_id": "s-logical-err", "text": "retry"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-logical-err", params)
		if err == nil || err.Error() != wantErr {
			t.Fatalf("PrepareInboxSessionSend logical err = %v, want %q", err, wantErr)
		}
		if cross {
			t.Fatalf("logical lookup failure must not report crossEngine=true")
		}
		if gotModel, _ := params["model"].(string); gotModel != "" {
			t.Fatalf("logical lookup failure must not apply default model, got %q", gotModel)
		}
		if _, exists := params["launcher"]; exists {
			t.Fatalf("logical lookup failure must leave params untouched, got %v", params)
		}

		compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", sess)
		if compatErr == nil || compatErr.Error() != wantErr || compat {
			t.Fatalf("InboxSessionEngineCompatible logical err = (%v, %v), want (false, %q)", compat, compatErr, wantErr)
		}

		// Recovery honors the persisted explicit pick.
		errHost.logicalErr = nil
		params = map[string]any{"session_id": "s-logical-err", "text": "retry"}
		cross, err = s.PrepareInboxSessionSend(ctx, "server", "s-logical-err", params)
		if err != nil || cross {
			t.Fatalf("recovered PrepareInboxSessionSend = (%v, %v), want (false, nil)", cross, err)
		}
		if params["launcher"] != "claude" || params["model"] != "claude-haiku-4-5" || params["effort"] != "low" {
			t.Fatalf("recovered params did not apply explicit pick: %v", params)
		}
	})

	t.Run("fallbacks_only_without_primary_override_triggers_send_and_twin_failover", func(t *testing.T) {
		t.Run("inbox_agent_cross_engine_backup", func(t *testing.T) {
			s, f, nowPtr, clockMu := newLauncherBackupTestHub(t)
			if res := modelRequest(s, http.MethodPut, PurposeAgent, `{"revision":0,"fallbacks":[{"provider":"launcher.codex","model":"gpt-5.4"}]}`); res.Code != http.StatusOK {
				t.Fatalf("PUT inbox.agent fallbacks-only: %d %s", res.Code, res.Body.String())
			}
			rec, err := s.ModelRecord(ctx, PurposeAgent)
			if err != nil {
				t.Fatalf("ModelRecord: %v", err)
			}
			if rec.Binding != (assistantwire.ModelBinding{}) || len(rec.FallbackList()) != 1 {
				t.Fatalf("expected empty primary binding with 1 fallback, got %+v", rec)
			}
			sess := proto.Session{
				MachineID: "server", SessionID: "s-fb-only-cross", Assistant: true,
				Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			}
			f.setSessions("server", sess)

			// While default primary (claude) is healthy, existing claude session stays bare and twin stays compatible.
			params := map[string]any{"session_id": sess.SessionID, "text": "ping"}
			cross, err := s.PrepareInboxSessionSend(ctx, "server", sess.SessionID, params)
			if err != nil || cross {
				t.Fatalf("healthy primary: cross=%v err=%v, want false nil", cross, err)
			}
			if _, exists := params["launcher"]; exists {
				t.Fatalf("healthy primary should keep params bare, got %v", params)
			}
			if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", sess); compatErr != nil || !compat {
				t.Fatalf("healthy primary closed claude twin: compat=%v err=%v, want true nil", compat, compatErr)
			}

			// Trip default primary (claude, empty model) with 503 no_account -> failover to cross-engine codex backup.
			clockMu.Lock()
			t0 := *nowPtr
			clockMu.Unlock()
			s.RecordInboxStartUpstreamFailure(ctx, "server", "item-fb:1", errors.New("API Error: 503 no_account"), t0)

			params = map[string]any{"session_id": sess.SessionID, "text": "retry"}
			cross, err = s.PrepareInboxSessionSend(ctx, "server", sess.SessionID, params)
			if err != nil || !cross {
				t.Fatalf("primary cooling down with cross-engine backup: cross=%v err=%v, want true nil", cross, err)
			}
			if _, exists := params["launcher"]; exists {
				t.Fatalf("cross-engine detach must leave params untouched, got %v", params)
			}
			if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", sess); compatErr != nil || compat {
				t.Fatalf("primary cooling down must reject closed claude twin: compat=%v err=%v, want false nil", compat, compatErr)
			}
			codexTwin := proto.Session{MachineID: "server", SessionID: "s-fb-codex-twin", Assistant: true, Agent: "codex", Launcher: "codex"}
			if compat, compatErr := s.InboxSessionEngineCompatible(ctx, "server", codexTwin); compatErr != nil || !compat {
				t.Fatalf("primary cooling down must accept closed codex backup twin: compat=%v err=%v, want true nil", compat, compatErr)
			}
		})

		t.Run("parent_agent_new_same_launcher_backup_and_pick_precedence", func(t *testing.T) {
			s, f, nowPtr, clockMu := newLauncherBackupTestHub(t)
			if res := modelRequest(s, http.MethodPut, "agent.new", `{"revision":0,"fallbacks":[{"provider":"launcher.claude","model":"claude-sonnet-4-5"}]}`); res.Code != http.StatusOK {
				t.Fatalf("PUT agent.new fallbacks-only: %d %s", res.Code, res.Body.String())
			}
			rec, err := s.ModelRecord(ctx, "agent.new")
			if err != nil {
				t.Fatalf("ModelRecord(agent.new): %v", err)
			}
			if rec.Binding != (assistantwire.ModelBinding{}) || len(rec.FallbackList()) != 1 {
				t.Fatalf("expected empty primary binding with 1 fallback on agent.new, got %+v", rec)
			}
			sess := proto.Session{
				MachineID: "server", SessionID: "s-fb-only-same", Assistant: true,
				Agent: "claude", Launcher: "claude", Model: "claude-opus-4-6",
			}
			f.setSessions("server", sess)

			clockMu.Lock()
			t0 := *nowPtr
			clockMu.Unlock()
			// Single-model 503 on claude-opus-4-6 trips default primary (claude, model="") while keeping
			// same-launcher backup (claude, claude-sonnet-4-5) isolated and healthy.
			failedSess := sess
			failedSess.TurnError = "API Error: 503 no_account"
			failedSess.UpdatedAt = t0
			s.RecordInboxSessionUpstreamFailure(ctx, "server", failedSess, t0)

			params := map[string]any{"session_id": sess.SessionID, "text": "retry"}
			cross, err := s.PrepareInboxSessionSend(ctx, "server", sess.SessionID, params)
			if err != nil || cross {
				t.Fatalf("same-launcher backup failover: cross=%v err=%v, want false nil", cross, err)
			}
			if params["launcher"] != "claude" || params["model"] != "claude-sonnet-4-5" {
				t.Fatalf("expected inherited same-launcher backup in params, got %v", params)
			}
			if fp, _ := params["model_fingerprint"].(string); fp == "" {
				t.Fatalf("expected model_fingerprint for same-launcher backup switch, got %v", params)
			}

			// Explicit per-session model_pick still overrides inherited failover backup.
			if err := s.SetModelPick(ctx, sess.SessionID, &ModelPick{
				MachineID: "server", Launcher: "claude", Model: "claude-haiku-4-5", Effort: "low", At: t0,
			}); err != nil {
				t.Fatalf("SetModelPick: %v", err)
			}
			params = map[string]any{"session_id": sess.SessionID, "text": "retry-picked"}
			cross, err = s.PrepareInboxSessionSend(ctx, "server", sess.SessionID, params)
			if err != nil || cross {
				t.Fatalf("explicit pick during backup failover: cross=%v err=%v, want false nil", cross, err)
			}
			if params["launcher"] != "claude" || params["model"] != "claude-haiku-4-5" || params["effort"] != "low" {
				t.Fatalf("explicit pick must win over backup failover, got %v", params)
			}
		})
	})
}

func TestRecordInboxStartUpstreamFailureBackupChainAttribution(t *testing.T) {
	ctx := t.Context()

	t.Run("attributes_backup_start_failures_and_advances_chain", func(t *testing.T) {
		s, _, nowPtr, clockMu := newLauncherBackupTestHub(t)
		saveBody := `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[` +
			`{"provider":"launcher.codex","model":"gpt-5.4"},` +
			`{"provider":"launcher.claude-b","model":"claude-sonnet-4-5"}]}`
		if res := modelRequest(s, http.MethodPut, PurposeAgent, saveBody); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}

		clockMu.Lock()
		t0 := *nowPtr
		clockMu.Unlock()

		// 1. Primary is initially selected and fails start with 503 no_account.
		ln, mdl := s.peekInboxStartTarget(ctx, "server")
		if ln != "claude" || mdl != "claude-opus-4-6" {
			t.Fatalf("initial peekInboxStartTarget = (%q, %q), want (claude, claude-opus-4-6)", ln, mdl)
		}
		s.RecordInboxStartUpstreamFailureFor(ctx, "server", "item:1", ln, mdl, errors.New("API Error: 503 no_account"), t0)

		primarySnap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.claude", "claude-opus-4-6")
		if primarySnap == nil || primarySnap.TotalFailures != 1 || primarySnap.State != assistantwire.PurposeCircuitOpen {
			t.Fatalf("expected primary circuit open with 1 failure, got %+v", primarySnap)
		}

		// 2. Next attempt targets Backup 1 (codex/gpt-5.4), which fails start with 529 overloaded.
		ln, mdl = s.peekInboxStartTarget(ctx, "server")
		if ln != "codex" || mdl != "gpt-5.4" {
			t.Fatalf("after primary cooldown peekInboxStartTarget = (%q, %q), want (codex, gpt-5.4)", ln, mdl)
		}
		clockMu.Lock()
		*nowPtr = t0.Add(time.Second)
		t1 := *nowPtr
		clockMu.Unlock()
		s.RecordInboxStartUpstreamFailureFor(ctx, "server", "item:2", ln, mdl, errors.New("API Error: 529 overloaded_error"), t1)

		primaryAfterB1 := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.claude", "claude-opus-4-6")
		if primaryAfterB1 == nil || primaryAfterB1.TotalFailures != 1 {
			t.Fatalf("backup 1 start failure must NOT misattribute to primary, got %+v", primaryAfterB1)
		}
		b1Snap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4")
		if b1Snap == nil || b1Snap.TotalFailures != 1 || b1Snap.State != assistantwire.PurposeCircuitOpen || b1Snap.LastFailureKind != assistantwire.PurposeFailureRateLimit {
			t.Fatalf("expected backup 1 circuit open with 1 rate_limit failure, got %+v", b1Snap)
		}
		if _, cooling := s.ModelCapacityCooldown(ctx, "server", "codex", "", "gpt-5.4", t1); !cooling {
			t.Fatalf("expected active model capacity cooldown on backup 1 codex/gpt-5.4")
		}

		// 3. Next attempt advances cleanly to Backup 2 (claude-b/claude-sonnet-4-5).
		ln, mdl = s.peekInboxStartTarget(ctx, "server")
		if ln != "claude-b" || mdl != "claude-sonnet-4-5" {
			t.Fatalf("after backup 1 cooldown peekInboxStartTarget = (%q, %q), want (claude-b, claude-sonnet-4-5)", ln, mdl)
		}
		params := map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(ctx, PurposeAgent, params, false); err != nil {
			t.Fatalf("ApplyModelBinding(backup 2): %v", err)
		}
		if params["launcher"] != "claude-b" || params["model"] != "claude-sonnet-4-5" {
			t.Fatalf("ApplyModelBinding did not advance to backup 2: %v", params)
		}

		// 4. Empty-launcher RecordInboxStartUpstreamFailure also attributes to the active fallback target (Backup 2).
		clockMu.Lock()
		*nowPtr = t0.Add(2 * time.Second)
		t2 := *nowPtr
		clockMu.Unlock()
		s.RecordInboxStartUpstreamFailure(ctx, "server", "item:3", errors.New("API Error: 503 no_account"), t2)

		b2Snap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.claude-b", "claude-sonnet-4-5")
		if b2Snap == nil || b2Snap.TotalFailures != 1 || b2Snap.State != assistantwire.PurposeCircuitOpen {
			t.Fatalf("empty-launcher start failure should attribute to backup 2 claude-b/claude-sonnet-4-5, got %+v", b2Snap)
		}
		if got := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.claude", "claude-opus-4-6"); got == nil || got.TotalFailures != 1 {
			t.Fatalf("backup 2 start failure incremented primary failures: %+v", got)
		}
	})

	t.Run("empty_launcher_start_failure_during_half_open_probe_attributes_to_probing_primary", func(t *testing.T) {
		s, _, nowPtr, clockMu := newLauncherBackupTestHub(t)
		saveBody := `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[` +
			`{"provider":"launcher.codex","model":"gpt-5.4"}]}`
		if res := modelRequest(s, http.MethodPut, PurposeAgent, saveBody); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}

		clockMu.Lock()
		t0 := *nowPtr
		clockMu.Unlock()
		s.RecordInboxStartUpstreamFailureFor(ctx, "server", "item:p0", "claude", "claude-opus-4-6", errors.New("API Error: 503 no_account"), t0)

		// Advance past 30s cooldown and claim the single half-open probe on primary.
		clockMu.Lock()
		*nowPtr = t0.Add(31 * time.Second)
		tProbe := *nowPtr
		clockMu.Unlock()
		params := map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(ctx, PurposeAgent, params, false); err != nil {
			t.Fatalf("ApplyModelBinding(probe): %v", err)
		}
		if params["launcher"] != "claude" || params["model"] != "claude-opus-4-6" {
			t.Fatalf("expected half-open probe on primary claude, got %v", params)
		}
		// While probing, read-only peek steers concurrent traffic to backup 1...
		if peekLn, peekMdl := s.peekInboxStartTarget(ctx, "server"); peekLn != "codex" || peekMdl != "gpt-5.4" {
			t.Fatalf("while probing, peekInboxStartTarget = (%q, %q), want (codex, gpt-5.4)", peekLn, peekMdl)
		}
		// ...yet a start failure reported via empty-launcher RecordInboxStartUpstreamFailure attributes to the active primary probe.
		s.RecordInboxStartUpstreamFailure(ctx, "server", "item:probe", errors.New("API Error: 503 no_account"), tProbe)

		pSnap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.claude", "claude-opus-4-6")
		if pSnap == nil || pSnap.TotalFailures != 2 || pSnap.State != assistantwire.PurposeCircuitOpen {
			t.Fatalf("expected probing primary to re-open with TotalFailures=2, got %+v", pSnap)
		}
		if !pSnap.OpenUntil.Equal(tProbe.Add(60 * time.Second)) {
			t.Fatalf("expected doubled 60s backoff on failed half-open probe, got OpenUntil=%v want=%v", pSnap.OpenUntil, tProbe.Add(60*time.Second))
		}
		if b1Snap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4"); b1Snap != nil {
			t.Fatalf("probing primary failure must not poison healthy backup 1, got %+v", b1Snap)
		}
	})

	t.Run("half_open_probe_race_attributes_to_backup_without_killing_primary_probe", func(t *testing.T) {
		s, f, nowPtr, clockMu := newLauncherBackupTestHub(t)
		saveBody := `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[` +
			`{"provider":"launcher.codex","model":"gpt-5.4"}]}`
		if res := modelRequest(s, http.MethodPut, PurposeAgent, saveBody); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		f.setSessions("server", proto.Session{
			MachineID: "server", SessionID: "s-race-send", Assistant: true,
			Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
			RequestedModel: strPtr("claude-sonnet-4-5"),
		})

		clockMu.Lock()
		t0 := *nowPtr
		clockMu.Unlock()
		s.RecordInboxStartUpstreamFailureFor(ctx, "server", "race:0", "claude", "claude-opus-4-6", errors.New("API Error: 503 no_account"), t0)

		// Advance past cooldown so primary is due for half-open probing.
		clockMu.Lock()
		*nowPtr = t0.Add(31 * time.Second)
		tProbe := *nowPtr
		clockMu.Unlock()

		// Fresh start begins before concurrent send steals the single primary half-open probe.
		startCtx, attempt := s.BeginInboxStart(ctx, "server")

		sendParams := map[string]any{"session_id": "s-race-send", "text": "ping"}
		cross, err := s.PrepareInboxSessionSend(ctx, "server", "s-race-send", sendParams)
		if err != nil || cross || sendParams["launcher"] != "claude" || sendParams["model"] != "claude-opus-4-6" {
			t.Fatalf("concurrent PrepareInboxSessionSend did not claim primary probe: cross=%v err=%v params=%v", cross, err, sendParams)
		}

		// Now the fresh start runs ApplyModelBinding: primary is already probing, so it falls over to Backup 1.
		startParams := map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(startCtx, PurposeAgent, startParams, false); err != nil {
			t.Fatalf("ApplyModelBinding during active primary probe: %v", err)
		}
		if startParams["launcher"] != "codex" || startParams["model"] != "gpt-5.4" {
			t.Fatalf("expected start to route to Backup 1 codex/gpt-5.4, got %v", startParams)
		}

		// Backup 1 fails with 529 overloaded: FinishInboxStartFailure must attribute strictly to Backup 1
		// and leave the concurrent caller's active primary half-open probe intact.
		s.FinishInboxStartFailure(ctx, "server", "race:1", attempt, false, errors.New("API Error: 529 overloaded_error"), tProbe)

		b1Snap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4")
		if b1Snap == nil || b1Snap.TotalFailures != 1 || b1Snap.State != assistantwire.PurposeCircuitOpen {
			t.Fatalf("expected Backup 1 codex/gpt-5.4 to open with 1 failure, got %+v", b1Snap)
		}
		if _, cooling := s.ModelCapacityCooldown(ctx, "server", "codex", "", "gpt-5.4", tProbe); !cooling {
			t.Fatalf("expected active model capacity cooldown on Backup 1 codex/gpt-5.4")
		}
		pKey := PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}
		pSnap := s.PurposeHealthState().PurposeSnapshot(pKey.Purpose, pKey.Provider, pKey.Model)
		if pSnap == nil || pSnap.State != assistantwire.PurposeCircuitHalfOpen || !entryProbing(s.PurposeHealthState(), pKey) || pSnap.TotalFailures != 1 {
			t.Fatalf("Backup 1 failure must NOT abort primary's active half-open probe or double backoff: %+v probing=%v", pSnap, entryProbing(s.PurposeHealthState(), pKey))
		}
	})

	t.Run("cooldown_expires_across_prepare_attributes_to_primary_not_backup", func(t *testing.T) {
		s, _, nowPtr, clockMu := newLauncherBackupTestHub(t)
		saveBody := `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[` +
			`{"provider":"launcher.codex","model":"gpt-5.4"}]}`
		if res := modelRequest(s, http.MethodPut, PurposeAgent, saveBody); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}

		clockMu.Lock()
		t0 := *nowPtr
		clockMu.Unlock()
		s.RecordInboxStartUpstreamFailureFor(ctx, "server", "prep:0", "claude", "claude-opus-4-6", errors.New("API Error: 503 no_account"), t0)

		// BeginInboxStart occurs at T+29s while primary is still cooling down (a pre-start peek would see codex).
		clockMu.Lock()
		*nowPtr = t0.Add(29 * time.Second)
		clockMu.Unlock()
		startCtx, attempt := s.BeginInboxStart(ctx, "server")

		// Simulated prepareSpace RPC spans the cooldown boundary: clock is T+31s when ApplyModelBinding runs.
		clockMu.Lock()
		*nowPtr = t0.Add(31 * time.Second)
		tAfterPrep := *nowPtr
		clockMu.Unlock()

		startParams := map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(startCtx, PurposeAgent, startParams, false); err != nil {
			t.Fatalf("ApplyModelBinding after cooldown expiry: %v", err)
		}
		if startParams["launcher"] != "claude" || startParams["model"] != "claude-opus-4-6" {
			t.Fatalf("expected primary half-open probe after cooldown expiry, got %v", startParams)
		}

		// Primary probe fails with 503 no_account: must double primary backoff and keep healthy Backup 1 untouched.
		s.FinishInboxStartFailure(ctx, "server", "prep:1", attempt, false, errors.New("API Error: 503 no_account"), tAfterPrep)

		pKey := PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}
		pSnap := s.PurposeHealthState().PurposeSnapshot(pKey.Purpose, pKey.Provider, pKey.Model)
		if pSnap == nil || pSnap.State != assistantwire.PurposeCircuitOpen || entryProbing(s.PurposeHealthState(), pKey) || pSnap.TotalFailures != 2 {
			t.Fatalf("expected primary re-opened with TotalFailures=2 and Probing=false, got %+v probing=%v", pSnap, entryProbing(s.PurposeHealthState(), pKey))
		}
		if !pSnap.OpenUntil.Equal(tAfterPrep.Add(60 * time.Second)) {
			t.Fatalf("expected doubled 60s backoff on failed primary probe, got OpenUntil=%v want=%v", pSnap.OpenUntil, tAfterPrep.Add(60*time.Second))
		}
		if b1Snap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4"); b1Snap != nil {
			t.Fatalf("healthy Backup 1 must have 0 failures when primary probe failed, got %+v", b1Snap)
		}
	})

	t.Run("non_upstream_definite_pre_selection_and_override_release_probe_cleanly", func(t *testing.T) {
		s, _, nowPtr, clockMu := newLauncherBackupTestHub(t)
		saveBody := `{"revision":0,"provider":"launcher.claude","model":"claude-opus-4-6","fallbacks":[` +
			`{"provider":"launcher.codex","model":"gpt-5.4"}]}`
		if res := modelRequest(s, http.MethodPut, PurposeAgent, saveBody); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent: %d %s", res.Code, res.Body.String())
		}
		pKey := PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}

		clockMu.Lock()
		t0 := *nowPtr
		clockMu.Unlock()

		// 1. Pre-selection failure (e.g. prepareSpace error before ApplyModelBinding) must not attribute to any model.
		_, preAttempt := s.BeginInboxStart(ctx, "server")
		s.FinishInboxStartFailure(ctx, "server", "pre:1", preAttempt, false, errors.New("API Error: 503 no_account"), t0)
		if snap := s.PurposeHealthState().PurposeSnapshot(pKey.Purpose, pKey.Provider, pKey.Model); snap != nil {
			t.Fatalf("pre-selection failure must not record primary failure, got %+v", snap)
		}
		if snap := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4"); snap != nil {
			t.Fatalf("pre-selection failure must not record backup failure, got %+v", snap)
		}

		// 2. Non-upstream error (context.Canceled) after acquiring half-open probe immediately releases probe lease.
		s.RecordInboxStartUpstreamFailureFor(ctx, "server", "rel:0", "claude", "claude-opus-4-6", errors.New("API Error: 503 no_account"), t0)
		clockMu.Lock()
		*nowPtr = t0.Add(31 * time.Second)
		tProbe := *nowPtr
		clockMu.Unlock()

		cancelCtx, cancelAttempt := s.BeginInboxStart(ctx, "server")
		params := map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(cancelCtx, PurposeAgent, params, false); err != nil {
			t.Fatalf("ApplyModelBinding(cancel): %v", err)
		}
		if params["launcher"] != "claude" {
			t.Fatalf("expected primary probe, got %v", params)
		}
		s.FinishInboxStartFailure(ctx, "server", "rel:cancel", cancelAttempt, false, context.Canceled, tProbe)
		if snap := s.PurposeHealthState().PurposeSnapshot(pKey.Purpose, pKey.Provider, pKey.Model); snap == nil || entryProbing(s.PurposeHealthState(), pKey) || snap.TotalFailures != 1 {
			t.Fatalf("context.Canceled must release probe immediately without incrementing failures: %+v probing=%v", snap, entryProbing(s.PurposeHealthState(), pKey))
		}

		// 3. Definite local refusal (even with text matching 503) immediately releases probe without recording failure.
		defCtx, defAttempt := s.BeginInboxStart(ctx, "server")
		params = map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(defCtx, PurposeAgent, params, false); err != nil {
			t.Fatalf("ApplyModelBinding(definite): %v", err)
		}
		if params["launcher"] != "claude" {
			t.Fatalf("released probe must be immediately re-acquirable by next start, got %v", params)
		}
		s.FinishInboxStartFailure(ctx, "server", "rel:definite", defAttempt, true, errors.New("launcher missing: 503 no_account"), tProbe)
		if snap := s.PurposeHealthState().PurposeSnapshot(pKey.Purpose, pKey.Provider, pKey.Model); snap == nil || entryProbing(s.PurposeHealthState(), pKey) || snap.TotalFailures != 1 {
			t.Fatalf("definite refusal must release probe immediately without recording failure: %+v probing=%v", snap, entryProbing(s.PurposeHealthState(), pKey))
		}

		// 4. Secondary launcher substitution (e.g. FinishMainChatModel) releases old probe and attributes failure to substitute.
		subCtx, subAttempt := s.BeginInboxStart(ctx, "server")
		params = map[string]any{"machine_id": "server"}
		if err := s.ApplyModelBinding(subCtx, PurposeAgent, params, false); err != nil {
			t.Fatalf("ApplyModelBinding(sub-initial): %v", err)
		}
		if !entryProbing(s.PurposeHealthState(), pKey) {
			t.Fatalf("expected primary probe active before substitution")
		}
		subParams := map[string]any{"machine_id": "server", "launcher": "codex", "model": "gpt-5.4"}
		if err := s.ApplyModel(subCtx, PurposeAgent, subParams); err != nil {
			t.Fatalf("ApplyModel(substitute): %v", err)
		}
		if entryProbing(s.PurposeHealthState(), pKey) {
			t.Fatalf("secondary ApplyModel substitution must release prior primary probe immediately")
		}
		s.FinishInboxStartFailure(ctx, "server", "rel:sub", subAttempt, false, errors.New("API Error: 529 overloaded_error"), tProbe)
		if b1 := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4"); b1 == nil || b1.TotalFailures != 1 {
			t.Fatalf("substituted start failure should attribute to codex/gpt-5.4, got %+v", b1)
		}

		// 5. Multi-machine BeginInboxStart carries WithPoolMachine so ApplyModelBinding respects target machine inventory.
		sBox, _, boxNow, boxMu := newLauncherBackupTestHub(t)
		if res := modelRequest(sBox, http.MethodPut, PurposeAgent, saveBody); res.Code != http.StatusOK {
			t.Fatalf("PUT inbox.agent (box-b): %d %s", res.Code, res.Body.String())
		}
		boxCtx, boxAttempt := sBox.BeginInboxStart(ctx, "box-b")
		boxParams := map[string]any{} // no machine_id in params; relies on BeginInboxStart's WithPoolMachine
		if err := sBox.ApplyModelBinding(boxCtx, PurposeAgent, boxParams, false); err != nil {
			t.Fatalf("ApplyModelBinding(box-b): %v", err)
		}
		if boxParams["launcher"] != "codex" || boxParams["model"] != "gpt-5.4" {
			t.Fatalf("BeginInboxStart(box-b) must route around unavailable claude to codex/gpt-5.4, got %v", boxParams)
		}
		boxMu.Lock()
		tBox := *boxNow
		boxMu.Unlock()
		sBox.FinishInboxStartFailure(ctx, "box-b", "box:1", boxAttempt, false, errors.New("API Error: 529 overloaded_error"), tBox)
		if b1 := sBox.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4"); b1 == nil || b1.TotalFailures != 1 {
			t.Fatalf("box-b start failure should attribute to codex/gpt-5.4, got %+v", b1)
		}
		if pSnap := sBox.PurposeHealthState().PurposeSnapshot(pKey.Purpose, pKey.Provider, pKey.Model); pSnap == nil || pSnap.TotalFailures != 0 || pSnap.State != assistantwire.PurposeCircuitClosed || pSnap.FallbackRoutes != 1 {
			t.Fatalf("box-b start failure must keep unavailable primary closed with 0 failures and 1 fallback route, got %+v", pSnap)
		}
	})
}

func entryProbing(b *PurposeHealthBook, k PurposeHealthKey) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	e := b.Entries[k]
	return e != nil && e.Probing
}

func TestRecordInboxUpstreamFailureHealthDiagnostics(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()

	if got := ClassifyLauncherError("API Error: 503 no_account"); got != ErrKindUpstream {
		t.Fatalf("ClassifyLauncherError(503 no_account) = %q, want %q", got, ErrKindUpstream)
	}

	s, f := launcherHealthHubL2(t)
	setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
		Provider: "launcher.claude", Model: "claude-sonnet-4-5",
	})

	// 1. 503 no_account (and 429-wrapped no eligible upstream account) -> launcher health ErrKindUpstream + purpose health upstream.
	sessNoAccount := proto.Session{
		MachineID: "server", SessionID: "s-noacc", Assistant: true,
		Agent: "claude", Launcher: "claude", Model: "claude-sonnet-4-5",
		TurnError: `API Error: Request rejected (429): no eligible upstream account {"secret":"sk-leak-123"}`,
		UpdatedAt: now.Add(-10 * time.Second),
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sessNoAccount, now)
	// Repeated sweep observation of the exact same turn must deduplicate.
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sessNoAccount, now)

	lh, ok := s.LauncherHealth(ctx, "server", "claude")
	if !ok || lh.State != HealthFailing || lh.Kind != ErrKindUpstream {
		t.Fatalf("expected launcher health failing/upstream, got ok=%v rec=%+v", ok, lh)
	}
	if lh.Fails != 1 {
		t.Fatalf("duplicate sweep observation incremented launcher Fails to %d, want 1", lh.Fails)
	}
	if lh.RepairNow() {
		t.Fatalf("no_account upstream outage must never trigger auto repair")
	}
	if strings.Contains(lh.Error, "sk-leak-123") || !strings.Contains(lh.Error, "503 no_account") {
		t.Fatalf("launcher health error should be sanitized with no_account cause, got %q", lh.Error)
	}

	// Verify GET /api/v1/model-config/health?purpose=inbox.agent reports the recorded failure once.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/model-config/health?purpose=inbox.agent", nil)
	req.Header.Set("X-Persona-Role", "full")
	f.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/model-config/health: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var healthResp assistantwire.PurposeHealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &healthResp); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if len(healthResp.Records) != 1 {
		t.Fatalf("expected 1 purpose health record, got %+v", healthResp.Records)
	}
	r0 := healthResp.Records[0]
	if r0.Purpose != PurposeAgent || r0.Provider != "launcher.claude" || r0.Model != "claude-sonnet-4-5" ||
		r0.TotalFailures != 1 || r0.LastFailureKind != assistantwire.PurposeFailureUpstream ||
		!strings.Contains(r0.LastFailure, "503 no_account") || strings.Contains(r0.LastFailure, "sk-leak-123") {
		t.Fatalf("unexpected purpose health record for no_account: %+v", r0)
	}

	// Stale turnAt must NOT overwrite a newer HealthOK record.
	s.RecordHealth(ctx, "server", "claude", HealthResult{Ok: true, Agent: "claude", Model: "claude-sonnet-4-5", Source: HealthSourceCheck, At: now})
	staleNoAcc := sessNoAccount
	staleNoAcc.SessionID = "s-noacc-stale"
	staleNoAcc.UpdatedAt = now.Add(-30 * time.Second)
	s.RecordInboxSessionUpstreamFailure(ctx, "server", staleNoAcc, now)
	if lhAfter, ok := s.LauncherHealth(ctx, "server", "claude"); !ok || lhAfter.State != HealthOK {
		t.Fatalf("stale turnAt overwrote newer HealthOK: ok=%v rec=%+v", ok, lhAfter)
	}

	// Verify GET /api/v1/model-config/purposes/inbox.agent surfaces circuit telemetry for launcher purpose.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/model-config/purposes/inbox.agent", nil)
	f.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/model-config/purposes/inbox.agent: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var detail struct {
		Purpose ModelPurpose `json:"purpose"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode purpose detail: %v", err)
	}
	if detail.Purpose.Circuit == nil || detail.Purpose.Circuit.LastFailureKind != assistantwire.PurposeFailureUpstream {
		t.Fatalf("expected inbox.agent purpose detail to surface circuit diagnostic, got %+v", detail.Purpose.Circuit)
	}

	// 2. 529 overloaded -> records model capacity cooldown + purpose health rate_limit without poisoning healthy launcher.
	s.RecordHealth(ctx, "server", "codex", HealthResult{Ok: true, Agent: "codex", Model: "gpt-5.4", Source: HealthSourceCheck})
	sessOverloaded := proto.Session{
		MachineID: "server", SessionID: "s-529", Assistant: true,
		Agent: "codex", Launcher: "codex", Model: "gpt-5.4",
		TurnError: `API Error: 529 {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`,
		UpdatedAt: now.Add(-5 * time.Second),
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sessOverloaded, now)
	if lhCodex, ok := s.LauncherHealth(ctx, "server", "codex"); !ok || lhCodex.State != HealthOK {
		t.Fatalf("529 overloaded must not poison healthy launcher: ok=%v rec=%+v", ok, lhCodex)
	}
	if _, cooling := s.ModelCapacityCooldown(ctx, "server", "codex", "", "gpt-5.4", now); !cooling {
		t.Fatalf("expected active model capacity cooldown for 529 overloaded")
	}
	snap529 := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "gpt-5.4")
	if snap529 == nil || snap529.LastFailureKind != assistantwire.PurposeFailureRateLimit || !strings.Contains(snap529.LastFailure, "529 overloaded") {
		t.Fatalf("unexpected purpose health snapshot for 529 overloaded: %+v", snap529)
	}

	// 3. 429 rate limit -> records channel pace + purpose health rate_limit without poisoning healthy launcher.
	s.RecordHealth(ctx, "server", "agy", HealthResult{Ok: true, Agent: "agy", Model: "gemini-4-neon-high", Source: HealthSourceCheck})
	sess429 := proto.Session{
		MachineID: "server", SessionID: "s-429", Assistant: true,
		Agent: "agy", Launcher: "agy", Model: "gemini-4-neon-high",
		TurnError: `API Error: 429 {"type":"error","error":{"type":"rate_limit_error","message":"Too Many Requests"}}`,
		UpdatedAt: now.Add(-3 * time.Second),
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", sess429, now)
	if lhAgy, ok := s.LauncherHealth(ctx, "server", "agy"); !ok || lhAgy.State != HealthOK {
		t.Fatalf("transient 429 must not poison healthy launcher: ok=%v rec=%+v", ok, lhAgy)
	}
	if paces := s.ChannelPaceSnapshot(now); len(paces) == 0 {
		t.Fatalf("expected channel pace snapshot to record 429 rate limit")
	}
	snap429 := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.agy", "gemini-4-neon-high")
	if snap429 == nil || snap429.LastFailureKind != assistantwire.PurposeFailureRateLimit || !strings.Contains(snap429.LastFailure, "429 rate_limit") {
		t.Fatalf("unexpected purpose health snapshot for 429 rate limit: %+v", snap429)
	}

	// 4. Start failure (no session yet) resolves inbox.agent binding and records upstream diagnostics.
	setModel(t, s, PurposeAgent, assistantwire.ModelBinding{
		Provider: "launcher.claude", Model: "claude-opus-4-6",
	})
	s.RecordInboxStartUpstreamFailure(ctx, "server", "item-1:turn-1", errors.New("API Error: 503 no_account"), now)
	snapStart := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.claude", "claude-opus-4-6")
	if snapStart == nil || snapStart.LastFailureKind != assistantwire.PurposeFailureUpstream || snapStart.TotalFailures != 1 {
		t.Fatalf("unexpected start failure purpose health snapshot: %+v", snapStart)
	}

	// 5. UpdatedAt.IsZero() must deduplicate so repeated sweeps do not escalate cooldown/ratePace.
	zero529 := proto.Session{
		MachineID: "server", SessionID: "s-529-zero", Assistant: true,
		Agent: "codex", Launcher: "codex", Model: "gpt-5.4-mini",
		TurnError: "API Error: 529 overloaded_error",
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", zero529, now)
	until1, cool1 := s.ModelCapacityCooldown(ctx, "server", "codex", "", "gpt-5.4-mini", now)
	s.RecordInboxSessionUpstreamFailure(ctx, "server", zero529, now.Add(time.Second))
	until2, cool2 := s.ModelCapacityCooldown(ctx, "server", "codex", "", "gpt-5.4-mini", now.Add(time.Second))
	if !cool1 || !cool2 || !until1.Equal(until2) {
		t.Fatalf("zero UpdatedAt escalated capacity cooldown: first=(%v,%v) second=(%v,%v)", until1, cool1, until2, cool2)
	}

	// 6. Session with empty Launcher + Agent="claude" must NOT misattribute to newly switched codex binding.
	setModel(t, s, PurposeAgent, assistantwire.ModelBinding{Provider: "launcher.codex", Model: "gpt-5.4"})
	oldClaudeNoLauncher := proto.Session{
		MachineID: "server", SessionID: "s-claude-noln", Assistant: true,
		Agent: "claude", Model: "claude-haiku-4-5",
		TurnError: "API Error: 503 no_account",
		UpdatedAt: now.Add(2 * time.Second),
	}
	s.RecordInboxSessionUpstreamFailure(ctx, "server", oldClaudeNoLauncher, now.Add(2*time.Second))
	if snapWrong := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.codex", "claude-haiku-4-5"); snapWrong != nil {
		t.Fatalf("claude session with empty Launcher misattributed to codex: %+v", snapWrong)
	}
	if snapRight := s.PurposeHealthState().PurposeSnapshot(PurposeAgent, "launcher.claude", "claude-haiku-4-5"); snapRight == nil {
		t.Fatalf("expected claude session with empty Launcher to attribute to launcher.claude")
	}

	// 7. LauncherPurposeSnapshot with empty model prefers newer named-model failure over older empty-model start failure.
	var nilBook *PurposeHealthBook
	if nilBook.RecordObservedFailure(PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude"}, assistantwire.PurposeFailureUpstream, "x", "", now, nil) {
		t.Fatalf("nil PurposeHealthBook should return false")
	}
	if nilBook.LauncherPurposeSnapshot(PurposeAgent, "launcher.claude", "") != nil {
		t.Fatalf("nil PurposeHealthBook snapshot should be nil")
	}
	book := &PurposeHealthBook{}
	book.RecordObservedFailure(PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: ""}, assistantwire.PurposeFailureRateLimit, "old start 429", "", now.Add(-time.Minute), nil)
	book.RecordObservedFailure(PurposeHealthKey{Purpose: PurposeAgent, Provider: "launcher.claude", Model: "claude-opus-4-6"}, assistantwire.PurposeFailureUpstream, "new session 503", "", now, nil)
	best := book.LauncherPurposeSnapshot(PurposeAgent, "launcher.claude", "")
	if best == nil || best.Model != "claude-opus-4-6" || best.LastFailureKind != assistantwire.PurposeFailureUpstream {
		t.Fatalf("older empty-model entry shadowed newer named-model entry: %+v", best)
	}
}

type stubInboxPoolPort struct {
	resolve func(ctx context.Context, poolID, machine string) (proto.ExecutionPoolResolveResult, error)
}

func (stubInboxPoolPort) LookupNodePool(_ context.Context, idOrAlias string) (proto.ExecutionPoolID, error) {
	return proto.ExecutionPoolID(idOrAlias), nil
}

func (p stubInboxPoolPort) ResolvePurposePool(ctx context.Context, poolID, machine string) (proto.ExecutionPoolResolveResult, error) {
	return p.resolve(ctx, poolID, machine)
}

type inboxPickErrStore struct {
	*platformtest.MemStore
	mu          sync.Mutex
	pickReadErr error
}

func (s *inboxPickErrStore) setPickReadErr(err error) {
	s.mu.Lock()
	s.pickReadErr = err
	s.mu.Unlock()
}

func (s *inboxPickErrStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == ModelPicksKey {
		s.mu.Lock()
		err := s.pickReadErr
		s.mu.Unlock()
		if err != nil {
			return false, err
		}
	}
	return s.MemStore.Setting(ctx, key, out)
}

type inboxPickErrHost struct {
	Host
	logicalErr error
}

func (h *inboxPickErrHost) LogicalPickConversation(ctx context.Context, machine, sid string) (*db.LogicalConversation, error) {
	if h.logicalErr != nil {
		return nil, h.logicalErr
	}
	return h.Host.LogicalPickConversation(ctx, machine, sid)
}
