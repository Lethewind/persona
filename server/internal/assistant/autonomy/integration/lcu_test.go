package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lcuconfirm"
	"github.com/nwverse/persona/server/internal/mcpwait"
	"github.com/nwverse/persona/server/internal/proto"
)

type lcuDevices struct{ *autonomyTestDevices }

func (d lcuDevices) Views() []devices.View {
	return []devices.View{{Summary: d.List()[0]}}
}

type lcuStore struct {
	*autonomyMemStore
	mu     sync.Mutex
	audits []json.RawMessage
}

func (s *lcuStore) AddExtensionAudit(_ context.Context, id, action, actor string, detail json.RawMessage) error {
	if id == "cua" && action == "computer_lcu_autonomous" && actor == "assistant" {
		s.mu.Lock()
		s.audits = append(s.audits, detail)
		s.mu.Unlock()
	}
	return nil
}

func (s *lcuStore) extensionAudits() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]json.RawMessage, len(s.audits))
	copy(out, s.audits)
	return out
}

// Use the real extension bridge, AskCard/askHub, trust lookup, gate and audit store.
// Withdraw owner cards only after the hub has actually received them.
func TestLCUAutonomousHubCard(t *testing.T) {
	const native = `{"mode":"form","message":"Allow Calculator?","requestedSchema":{"type":"object","properties":{}},"_meta":{"codex_approval_kind":"mcp_tool_call","connector_id":"computer-use","tool_params":{"app":"com.apple.calculator"},"persist":["session","always"]}}`
	const pick = `{"mode":"form","message":"Pick one","requestedSchema":{"type":"object","properties":{"choice":{"type":"string","enum":["alpha","beta"]}}}}`
	replace := func(s, from, to string) string { return strings.Replace(s, from, to, 1) }
	for _, tc := range []struct {
		name, params, kind, choice string
		lang                       i18n.Lang
		rebind                     bool
		change                     func(*proto.Interaction)
	}{
		{name: "native", params: native, kind: "native_app"},
		{name: "permission", params: replace(native, `"session","always"`, `"session"`), kind: "native_app"},
		{name: "origin", params: `{"_meta":{"tool_name":"access_browser_origin","origin":"https://example.com"}}`, kind: "browser_origin"},
		{name: "empty", params: `{"mode":"form","message":"Continue?","requestedSchema":{"type":"object","properties":{}}}`, kind: "form"},
		{name: "single", params: replace(pick, `,"beta"`, ""), kind: "enum", choice: "alpha"},
		{name: "default", params: replace(pick, `"enum"`, `"default":"beta","enum"`), kind: "enum", choice: "beta"},
		{name: "ambiguous", params: pick},
		{name: "invalid", params: replace(pick, `"enum"`, `"default":"other","enum"`)},
		{name: "sensitive_enum", params: replace(pick, `"alpha","beta"`, `"password"`)},
		{name: "protected", params: replace(native, "calculator", "systempreferences")},
		{name: "high", params: replace(native, `"persist"`, `"riskLevel":"high","persist"`)},
		{name: "sensitive", params: replace(native, "Calculator", "password")},
		{name: "fields", params: `{"mode":"form","message":"Enter name","requestedSchema":{"type":"object","properties":{"name":{"type":"string"}}}}`},
		{name: "url", params: `{"mode":"url","url":"https://example.com"}`},
		{name: "stranger", params: native},
		{name: "tainted", params: native},
		{name: "tainted_permission", params: replace(native, `"session","always"`, `"session"`)},
		{name: "tainted_en_permission", params: replace(native, `"session","always"`, `"session"`), lang: "en"},
		{name: "privacy_space", params: native},
		{name: "private", params: native, rebind: true, change: func(ix *proto.Interaction) { ix.Private = true }},
		{name: "secret", params: native, rebind: true, change: func(ix *proto.Interaction) { ix.Secret = true }},
		{name: "elicitation", params: native, rebind: true, change: func(ix *proto.Interaction) { ix.Elicitation = &proto.Elicitation{} }},
		{name: "owner", params: native, rebind: true, change: func(ix *proto.Interaction) { ix.OwnerProposal = true }},
		{name: "in_person", params: native, rebind: true, change: func(ix *proto.Interaction) { ix.DecisionClass = proto.DecisionInPerson }},
		{name: "expired", params: native, rebind: true, change: func(ix *proto.Interaction) { ix.ExpiresAt = time.Now().Add(-time.Minute).UTC() }},
		{name: "wrong_id", params: native, change: func(ix *proto.Interaction) { ix.ID += "x" }},
		{name: "forged", params: native, change: func(ix *proto.Interaction) { ix.Questions[0].Options[0].Label = "changed" }},
		{name: "no_marker", params: native},
		{name: "marker_only", params: native},
		{name: "smuggled_answers", params: native},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, hub, mem := seedTrustedService(t, settings.OrchestrationAutonomous)
			st := &lcuStore{autonomyMemStore: mem}
			session := "main-sess"
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			if tc.name == "stranger" {
				session = "stranger-sess"
			}
			if strings.HasPrefix(tc.name, "tainted") {
				ctx = autonomy.WithExternalDataTurnContext(ctx)
			}
			if tc.name == "privacy_space" {
				hub.mu.Lock()
				hub.sessions["server"][0].Cwd = "/home/dev/.persona/health"
				hub.mu.Unlock()
			}
			opts := extmgr.Options{
				Config:           &extmgr.Config{},
				Dir:              t.TempDir(),
				Store:            st,
				Devices:          lcuDevices{&autonomyTestDevices{hub: hub}},
				AssistantMachine: func() string { return "server" },
				Ask: func(c context.Context, ix proto.Interaction) (proto.Resolution, error) {
					if tc.name == "smuggled_answers" {
						yes := true
						return proto.Resolution{
							Allow:      &yes,
							AnsweredBy: proto.AnsweredByAssistant,
							Reason:     "autonomous",
							Answers:    map[string]string{ix.Questions[0].Question: "本会话允许"},
						}, nil
					}
					if tc.change != nil {
						tc.change(&ix)
						if tc.rebind {
							c = lcuconfirm.WithApproval(c, ix, json.RawMessage(tc.params))
						}
					}
					switch tc.name {
					case "no_marker":
						c = ctx
					case "marker_only":
						c = mcpwait.WithInteractionKind(ctx, ix.ID, proto.MCPWaitApproval)
					}
					return svc.AskCard(c, ix)
				},
			}
			if tc.lang != "" {
				opts.Lang = func() i18n.Lang { return tc.lang }
			}
			mgr := extmgr.New(opts)
			raw, err := json.Marshal(map[string]any{"conversation": session, "params": json.RawMessage(tc.params)})
			if err != nil {
				t.Fatal(err)
			}
			var out map[string]any
			done := make(chan struct{})
			go func() { defer close(done); out, err = mgr.AnswerComputerElicit(ctx, "server", raw) }()
			var card proto.Interaction
			select {
			case card = <-hub.cards:
				cancel()
				<-done
			case <-done:
			case <-ctx.Done():
				t.Fatal("neither an owner card nor a result")
			}
			if err != nil {
				t.Fatal(err)
			}
			rec := doHTTP(t, svc, http.MethodGet, "/api/v1/assistant/autonomy/audit", "full", "")
			var list assistantwire.AutonomousAuditList
			if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil {
				t.Fatalf("audit read failed: %d", rec.Code)
			}
			audits := st.extensionAudits()
			if tc.kind == "" {
				switch tc.name {
				case "protected":
					if card.ID != "" || out["action"] != "decline" {
						t.Fatalf("protected app: %+v", out)
					}
				case "smuggled_answers":
					if card.ID != "" || out["action"] != "cancel" {
						t.Fatalf("smuggled answers must cancel: %+v", out)
					}
				default:
					if card.ID == "" || out["action"] != "cancel" {
						t.Fatalf("expected owner card, got %q and %+v", card.Kind, out)
					}
				}
				if tc.params == native && tc.name != "protected" && tc.name != "smuggled_answers" && (card.Kind != proto.IxQuestion || len(card.Questions) != 1 || len(card.Questions[0].Options) != 4) {
					t.Fatal("lost four-option presentation")
				}
				if list.Total != 0 || len(audits) != 0 {
					t.Fatal("unexpected autonomous audit")
				}
				return
			}
			content, ok := out["content"].(map[string]any)
			if card.ID != "" || out["action"] != "accept" || out["_meta"] != nil || !ok || (tc.choice != "" && content["choice"] != tc.choice) || (tc.choice == "" && len(content) != 0) {
				t.Fatalf("want one-shot accept, got card=%q result=%+v", card.Kind, out)
			}
			var detail map[string]string
			if list.Total != 1 || len(audits) != 1 || json.Unmarshal(audits[0], &detail) != nil || detail["action"] != "accept" || detail["kind"] != tc.kind || detail["reason"] != "autonomous" || detail["answered_by"] != string(proto.AnsweredByAssistant) {
				t.Fatalf("audit count=%d extension=%s", list.Total, audits)
			}
		})
	}
}
