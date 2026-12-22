package larkgate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestOpenAPIIMHTTPWriteRequiresConfirmationWithoutLark keeps the OpenAPI IM
// write boundary in core. It runs in every build tag matrix, including builds
// that exclude the lark module entirely.
func TestOpenAPIIMHTTPWriteRequiresConfirmationWithoutLark(t *testing.T) {
	calls := []LarkCall{
		{Gate: 0, Method: "POST", Path: "/open-apis/im/v1/messages", Body: `{}`},
		{Gate: 0, Method: "POST", Path: "/im/v1/messages", Body: `{}`},
		{Gate: 0, Method: "POST", Path: "/im/messages", Body: `{}`},
		{Gate: 0, Method: "POST", Path: "/open-apis/im/v1/batch_messages", Body: `{}`},
		{Gate: 0, Method: "PATCH", Path: "/open-apis/im/v1/threads", Body: `{}`},
	}
	assertCoreIMWriteBoundary := func(t *testing.T) {
		t.Helper()
		for _, c := range calls {
			what, boundary := ClassifyGateAction(c.Method, c.Path)
			if what != "发消息" || boundary != larkgateport.BoundaryOutbound {
				t.Fatalf("%s %s classification = (%q, %d), want outbound message boundary", c.Method, c.Path, what, boundary)
			}
			if LarkBypassSafe(c) {
				t.Fatalf("LarkBypassSafe(%s %s) = true, want false", c.Method, c.Path)
			}
		}
	}

	t.Run("current build", func(t *testing.T) {
		w10d2WireModuleGate()
		if LarkGateRules() == nil {
			t.Log("lark module is excluded by build tags")
		}
		assertCoreIMWriteBoundary(t)
	})

	t.Run("lark switched off at runtime", func(t *testing.T) {
		prev := ModuleSet
		t.Cleanup(func() { ModuleSet = prev })
		ModuleSet = func() moduleswitch.Set { return moduleswitch.Off("lark") }
		if got := LarkGateRules(); got != nil {
			t.Fatalf("LarkGateRules() = %v with lark switched off, want nil", got)
		}
		assertCoreIMWriteBoundary(t)
	})
}

// TestLarkGateDisabledDegradesCleanly verifies that with the lark module
// switched off (or omitted by build tags), generic proto.CommandGate rules and
// boundaries keep working while lark-cli calls fail closed.
func TestLarkGateDisabledDegradesCleanly(t *testing.T) {
	prev := ModuleSet
	t.Cleanup(func() { ModuleSet = prev })
	ModuleSet = func() moduleswitch.Set { return moduleswitch.Off("lark") }

	if got := LarkGateRules(); got != nil {
		t.Fatalf("LarkGateRules() = %v with lark switched off, want nil", got)
	}

	cfg := olCfg()
	readCall := LarkCall{Gate: 0, Method: "GET", Path: "/health"}
	if got := LarkDecision(cfg, readCall); got != "allow" {
		t.Fatalf("generic GET decision = %q, want allow", got)
	}
	if !LarkRead(readCall) || !LarkBypassSafe(readCall) || LarkCallOutwardWrite(cfg.Gates, readCall) {
		t.Fatalf("generic GET read/bypass/outward unexpected")
	}
	ordinaryWrite := LarkCall{Gate: 0, Method: "POST", Path: "/notes", Body: `{}`}
	if got := LarkDecision(cfg, ordinaryWrite); got != "confirm" || !LarkBypassSafe(ordinaryWrite) {
		t.Fatalf("generic ordinary write decision=%q bypassSafe=%v", got, LarkBypassSafe(ordinaryWrite))
	}
	sendCall := LarkCall{Gate: 0, Method: "POST", Path: "/conversations/7123/messages", Body: `{"text":"hi"}`}
	if LarkBypassSafe(sendCall) || !LarkCallOutwardWrite(cfg.Gates, sendCall) {
		t.Fatalf("generic outbound write must stay behind confirmation")
	}
	delCall := LarkCall{Gate: 0, Method: "DELETE", Path: "/files/1"}
	if LarkBypassSafe(delCall) || !LarkCallOutwardWrite(cfg.Gates, delCall) {
		t.Fatalf("generic delete must stay behind confirmation")
	}
	if got := CallTitle(cfg.Gates, sendCall); got != "示例" {
		t.Fatalf("generic CallTitle = %q, want 示例", got)
	}
	if s := LarkSummary(cfg.Gates, []LarkCall{sendCall}); !strings.Contains(s, "以你的身份在示例上发消息") {
		t.Fatalf("generic summary = %q", s)
	}

	cliRead := LarkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/docs/+fetch", Risk: "read", Args: []string{"docs", "+fetch"}}
	if got := LarkDecision(proto.AssistantLark{}, cliRead); got != "confirm" {
		t.Fatalf("cli read decision with lark off = %q, want confirm", got)
	}
	if LarkRead(cliRead) || LarkBypassSafe(cliRead) {
		t.Fatalf("cli read must fail closed with lark off")
	}
	cliBotSend := LarkCall{Gate: -1, CLI: true, Method: "CLI", Path: "/im/+messages-send", Risk: "write", Args: []string{"im", "+messages-send", "--as", "bot"}}
	if LarkBypassSafe(cliBotSend) || !LarkCallOutwardWrite(cfg.Gates, cliBotSend) {
		t.Fatalf("cli --as bot send must fail closed with lark off")
	}
	cliAPI := LarkCall{Gate: -1, Method: "POST", Path: "/open-apis/im/v1/messages", Args: []string{"api", "POST", "/open-apis/im/v1/messages"}}
	if LarkBypassSafe(cliAPI) {
		t.Fatalf("cli api POST must fail closed with lark off")
	}
	if got := CallTitle(nil, cliBotSend); got != "" {
		t.Fatalf("cli CallTitle with lark off = %q, want empty", got)
	}
	if s := LarkSummary(nil, []LarkCall{cliBotSend}); strings.Contains(s, "飞书") || !strings.Contains(s, "lark-cli") {
		t.Fatalf("cli summary with lark off = %q", s)
	}
}
