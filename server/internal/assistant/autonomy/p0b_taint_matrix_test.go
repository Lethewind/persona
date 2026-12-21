package autonomy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestP0B2DTaintMatrixAndStructuredChecks(t *testing.T) {
	noPrivacy := func() bool { return false }
	yesPrivacy := func() bool { return true }

	taintedMain := EvaluateCaller(
		NewCallerContext("autonomous", "box", "main-1").
			WithRoles(true, false, false, false).
			WithExternalDataTurn(true),
	)

	// 1. Tainted verified owner role allows low-risk internal / local-code actions and records origin_taint.
	if taintedMain.Allowed() {
		t.Fatal("tainted caller must keep Allowed() == false by default for high-risk paths")
	}
	if !taintedMain.AllowedForInternalLowRisk() || taintedMain.OriginTaint() == "" {
		t.Fatalf("expected tainted main caller to allow internal low-risk with origin_taint, got allowedLow=%v taint=%q",
			taintedMain.AllowedForInternalLowRisk(), taintedMain.OriginTaint())
	}

	localBash := proto.Interaction{
		Kind:      proto.IxPermission,
		SessionID: "main-1",
		ToolName:  "Bash",
		Summary:   "Run unit tests in local repo",
		ToolInput: json.RawMessage(`{"command":"go test ./..."}`),
	}
	if dec := EvaluateAgentCard(taintedMain, localBash, false, noPrivacy); !dec.Allowed() {
		t.Fatalf("tainted main should allow local code/test agent card, denied: %s", dec.Reason())
	}

	todoComplete := proto.Interaction{
		Kind:      proto.IxPermission,
		SessionID: "main-1",
		ToolName:  "todo_complete",
		Summary:   "Complete done item",
		ToolInput: json.RawMessage(`{"id":"todo_1"}`),
	}
	if dec := EvaluateTodoManage(taintedMain, todoComplete, "todo_1", noPrivacy, func(string) (bool, bool, bool) { return false, false, false }); !dec.Allowed() {
		t.Fatalf("tainted main should allow reversible todo_complete, denied: %s", dec.Reason())
	}

	// 2. Redlines under taint: outward send, money, irreversible delete, credentials, orchestration escalation, privacy space, and guest stay denied.
	outwardSend := proto.Interaction{
		Kind:          proto.IxPermission,
		SessionID:     "main-1",
		ToolName:      "message_send",
		OutwardWrite:  true,
		DecisionClass: proto.DecisionOutward,
		ToolInput:     json.RawMessage(`{"text":"hi"}`),
	}
	if dec := EvaluatePreparedCard(taintedMain, outwardSend, noPrivacy, nil); dec.Allowed() {
		t.Fatal("redline: tainted caller must NOT allow outward send")
	}
	todoDelete := proto.Interaction{
		Kind:      proto.IxPermission,
		SessionID: "main-1",
		ToolName:  "todo_delete",
		ToolInput: json.RawMessage(`{"id":"todo_1"}`),
	}
	if dec := EvaluateTodoManage(taintedMain, todoDelete, "todo_1", noPrivacy, func(string) (bool, bool, bool) { return false, false, false }); dec.Allowed() {
		t.Fatal("redline: tainted caller must NOT allow irreversible todo_delete")
	}
	if dec := EvaluateAgentCard(taintedMain, localBash, false, yesPrivacy); dec.Allowed() {
		t.Fatal("redline: privacy-space outbound must remain blocked")
	}
	guest := EvaluateCaller(NewCallerContext("autonomous", "box", "g1").WithGuest(true))
	if guest.Allowed() || guest.AllowedForInternalLowRisk() {
		t.Fatal("redline: guest must never be allowed even for low-risk actions")
	}

	// 3. Structured auth challenge replaces brittle HasAuthLink URL/prose substring scanning.
	docWithLoginURL := proto.Interaction{
		Kind:      proto.IxPermission,
		SessionID: "main-1",
		ToolName:  "doc_update",
		Summary:   "Document OAuth callback https://docs.example.com/login and sign in troubleshooting",
		ToolInput: json.RawMessage(`{"body":"See https://docs.example.com/oauth/authorize for reference"}`),
	}
	if HasAuthLink(docWithLoginURL) {
		t.Fatal("ordinary doc containing /login or oauth URL text must not trigger HasAuthLink")
	}
	realAuthChallenge := proto.Interaction{
		Kind:      proto.IxPermission,
		SessionID: "main-1",
		ToolName:  "ext_action",
		ToolInput: json.RawMessage(`{"owner_action":"login"}`),
	}
	if !HasAuthLink(realAuthChallenge) {
		t.Fatal("redline: structured owner_action=login must trigger HasAuthLink")
	}

	// 4. Benign tool names containing pin/key/token are no longer falsely flagged by credentialOrLockWrite,
	// while real credentials and physical locks remain strictly protected.
	for _, benign := range []string{"pin_message", "update_doc_key", "report_token_usage"} {
		if credentialOrLockWrite(benign) {
			t.Errorf("benign tool name %q must not trigger credentialOrLockWrite", benign)
		}
	}
	for _, redline := range []string{"set_password", "store_secret", "door_unlock", "alarm_disarm"} {
		if !credentialOrLockWrite(redline) {
			t.Errorf("redline tool name %q must remain blocked by credentialOrLockWrite", redline)
		}
	}
}
