package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Hook matrix for folded calls (#23568): a PermissionRequest for a folded meta-call is
// unpacked to the real inner tool on the card; "Always" records a session ×
// original-name grant in node memory and NEVER an addRules rule for the meta
// tool; a repeat of the same inner name is allowed without a card; a different
// inner name still cards. Assistant sessions keep their existing hub AlwaysKeys
// path and never touch fold_grants.

const foldHookAgentSession = "aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa"
const foldHookAssistantSession = "bbbbbbbb-2222-4222-8222-bbbbbbbbbbbb"

func foldHookInput(t *testing.T, session, toolName string, toolInput json.RawMessage, attempt string) sockRequest {
	t.Helper()
	raw, err := json.Marshal(hookInput{
		HookEventName: "PermissionRequest", SessionID: wireids.SessionID(session), ToolName: toolName,
		ToolUseID: hookwire.ToolUseID("toolu_" + session[:4] + attempt), ToolInput: hookwire.Payload(toolInput),
	})
	if err != nil {
		t.Fatal(err)
	}
	return sockRequest{Input: raw, Attempt: attempt}
}

func runFoldHook(t *testing.T, n *Node, req sockRequest) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := n.handleHook(ctx, req)
	if err != nil {
		t.Fatalf("handleHook: %v", err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("decision not JSON: %s", raw)
	}
	return parsed
}

func hookDecisionBody(t *testing.T, out map[string]any) map[string]any {
	t.Helper()
	hso, ok := out["hookSpecificOutput"].(map[string]any)
	if !ok {
		t.Fatalf("missing hookSpecificOutput: %v", out)
	}
	d, ok := hso["decision"].(map[string]any)
	if !ok {
		t.Fatalf("missing decision: %v", hso)
	}
	return d
}

func decisionJSON(t *testing.T, out map[string]any) string {
	t.Helper()
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func foldEnvelope(t *testing.T, inner string, args any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"name": inner, "arguments": args})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The card carries the real inner tool as the qualified ToolName (so the hub's
// localized title and risk class resolve it) and the inner summary.
func TestFoldPermissionCardShowsOriginalTool(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	yes := true
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &yes} }
	fh.mu.Unlock()

	out := runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "todo_list", map[string]any{}), "a1"))
	d := hookDecisionBody(t, out)
	if d["behavior"] != "allow" || d["updatedInput"] != nil {
		t.Fatalf("ordinary fold allow = %v, want allow without updatedInput", d)
	}
	if strings.Contains(decisionJSON(t, out), "addRules") {
		t.Fatalf("one-shot allow must not add rules: %s", decisionJSON(t, out))
	}
	ixs := fh.interactions()
	if len(ixs) != 1 {
		t.Fatalf("cards = %d, want 1", len(ixs))
	}
	ix := ixs[0]
	if ix.ToolName != "mcp__persona__todo_list" {
		t.Fatalf("card ToolName = %q, want mcp__persona__todo_list", ix.ToolName)
	}
	if string(ix.ToolInput) != `{}` {
		t.Fatalf("card ToolInput = %s, want inner empty object", ix.ToolInput)
	}
	if ix.Summary != "todo_list" {
		t.Fatalf("card Summary = %q, want the original tool name", ix.Summary)
	}
}

// "Always" on a fold card grants only the inner name in node memory and emits
// zero addRules; the same inner name then auto-allows with no new card; a
// different inner name still cards and also gets its own scoped grant.
func TestFoldAlwaysGrantsInnerNameWithoutMetaRules(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: new(true), Always: true} }
	fh.mu.Unlock()

	// First call: mail_send via the canonical meta name, Always.
	out1 := runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool,
		foldEnvelope(t, "mail_send", map[string]any{"to": "a@example.com"}), "a1"))
	body1 := decisionJSON(t, out1)
	if !strings.Contains(body1, `"behavior":"allow"`) {
		t.Fatalf("first call not allowed: %s", body1)
	}
	if strings.Contains(body1, "addRules") || strings.Contains(body1, compat.FoldCallTool) {
		t.Fatalf("fold Always must not write a meta-tool addRules rule: %s", body1)
	}
	if !n.foldGrants.Allow(foldHookAgentSession, "mail_send") {
		t.Fatal("Always must record the session × original-name grant")
	}
	ixs := fh.interactions()
	if len(ixs) != 1 || ixs[0].ToolName != "mcp__persona__mail_send" {
		t.Fatalf("first card = %+v", ixs)
	}

	// Second call: same inner name, new attempt -> grant hit, no card, no ask.
	out2 := runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool,
		foldEnvelope(t, "mail_send", map[string]any{"to": "b@example.com"}), "a2"))
	body2 := decisionJSON(t, out2)
	if !strings.Contains(body2, `"behavior":"allow"`) || strings.Contains(body2, "addRules") {
		t.Fatalf("grant-hit decision wrong: %s", body2)
	}
	if len(fh.interactions()) != 1 {
		t.Fatal("the granted same-inner call must not create another card")
	}
	// Unmodified fold allow omits updatedInput so Claude Code runs the original envelope (#43204).
	if d2 := hookDecisionBody(t, out2); d2["updatedInput"] != nil {
		t.Fatalf("fold grant allow must omit redundant updatedInput, got %v", d2)
	}

	// Third call: a different inner name -> still a card; Always grants it too,
	// and the decision again contains no meta rule.
	out3 := runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "todo_list", map[string]any{}), "a3"))
	body3 := decisionJSON(t, out3)
	if strings.Contains(body3, "addRules") || strings.Contains(body3, compat.FoldCallTool) {
		t.Fatalf("different-inner fold card must still emit zero meta rules: %s", body3)
	}
	ixs = fh.interactions()
	if len(ixs) != 2 || ixs[1].ToolName != "mcp__persona__todo_list" {
		t.Fatalf("different inner name must still card with the real name: %+v", ixs)
	}
	if !n.foldGrants.Allow(foldHookAgentSession, "todo_list") {
		t.Fatal("the second Always must grant the distinct inner name")
	}
	if n.foldGrants.Len() != 1 || len(n.foldGrants.Names(foldHookAgentSession)) != 2 {
		t.Fatalf("grants must be two names under one session: %d sessions", n.foldGrants.Len())
	}

	// A fourth call for the now-granted todo_list is auto-allowed without a card.
	runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "todo_list", map[string]any{}), "a4"))
	if len(fh.interactions()) != 2 {
		t.Fatal("the second granted inner name must not card again")
	}
}

func TestFoldGrantRevokedForGuest(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: new(false)} }
	fh.mu.Unlock()
	n.foldGrants.Grant(foldHookAgentSession, "todo_list")
	recordtest.Put(n.state, foldHookAgentSession, recordtest.Row{GuestKind: "guest", Guest: []string{"todo_list"}})
	if guest, _, _, _, _ := n.guests(nil).Resolve(foldHookAgentSession, ""); !guest || n.isAssistantSession(foldHookAgentSession) {
		t.Fatal("expected a restricted Agent session")
	}
	req := foldHookInput(t, foldHookAgentSession, "mcp__persona__"+compat.FoldCallTool,
		foldEnvelope(t, "todo_list", map[string]any{}), "guest")
	if got := hookDecisionBody(t, runFoldHook(t, n, req)); got["behavior"] != "deny" {
		t.Fatalf("guest bypassed the permission decision: %v", got)
	}
	if n.foldGrants.Allow(foldHookAgentSession, "todo_list") {
		t.Fatal("guest retained a previous grant")
	}
}

// The historical persona_call alias under the legacy pre-rename namespace follows
// the same grant semantics and canonical card name.
func TestFoldHookLegacyAliasPersonaCall(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: new(true), Always: true} }
	fh.mu.Unlock()

	out := runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__"+compat.MCPServer+"__"+compat.FoldCallAlias,
		foldEnvelope(t, "todo_create", map[string]any{"title": "x"}), "b1"))
	body := decisionJSON(t, out)
	if strings.Contains(body, "addRules") {
		t.Fatalf("legacy alias fold Always must not addRules: %s", body)
	}
	if !n.foldGrants.Allow(foldHookAgentSession, "todo_create") {
		t.Fatal("persona_call Always must grant the inner name")
	}
	ixs := fh.interactions()
	if len(ixs) != 1 || ixs[0].ToolName != "mcp__"+compat.MCPServer+"__todo_create" {
		t.Fatalf("legacy alias card = %+v", ixs)
	}
}

// A malformed fold envelope (empty inner name) must still never produce an
// addRules rule for the meta tool on Always: the wildcard hole is closed even
// when the envelope cannot be unpacked.
func TestFoldHookMalformedEnvelopeNeverAddsMetaRule(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: new(true), Always: true} }
	fh.mu.Unlock()

	out := runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool,
		json.RawMessage(`{"name":"   ","arguments":{}}`), "c1"))
	body := decisionJSON(t, out)
	if strings.Contains(body, "addRules") {
		t.Fatalf("malformed fold Always must not write any rule: %s", body)
	}
	if n.foldGrants.Len() != 0 {
		t.Fatal("malformed envelope must not create a grant")
	}
	ixs := fh.interactions()
	if len(ixs) != 1 {
		t.Fatalf("malformed call still gets one card, got %d", len(ixs))
	}
	if ixs[0].ToolName != "mcp__persona__"+compat.FoldCallTool {
		t.Fatalf("malformed card keeps the meta name for fail-closed display: %q", ixs[0].ToolName)
	}
}

// Assistant sessions keep the earlier behavior: the hub gets the existing
// outer-name AlwaysKey, the hook returns no session addRules, and the node
// fold-grant table is not used (the assistant's whole persona server is already
// allowed by --allowedTools and hub AlwaysKeys govern revocation).
func TestFoldHookAssistantSessionUnchanged(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	n.mu.Lock()
	n.processes.Register(foldHookAssistantSession, "", testProc(agentexec.ProcessStart{ID: foldHookAssistantSession, Agent: "claude"}))
	n.mu.Unlock()
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution {
		yes := true
		return proto.Resolution{Allow: &yes, Always: true}
	}
	fh.mu.Unlock()

	out := runFoldHook(t, n, foldHookInput(t, foldHookAssistantSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "mail_send", map[string]any{}), "d1"))
	body := decisionJSON(t, out)
	if strings.Contains(body, "addRules") || strings.Contains(body, "updatedPermissions") {
		t.Fatalf("assistant fold card must keep the no-addRules path: %s", body)
	}
	if n.foldGrants.Len() != 0 {
		t.Fatal("assistant sessions must not use the node fold-grant table")
	}
	ixs := fh.interactions()
	if len(ixs) != 1 {
		t.Fatalf("cards = %d, want 1", len(ixs))
	}
	wantKey := "tool:mcp__persona__" + compat.FoldCallTool
	if len(ixs[0].AlwaysKeys) != 1 || ixs[0].AlwaysKeys[0] != wantKey {
		t.Fatalf("assistant AlwaysKeys = %v, want [%s] (existing outer-key behavior)", ixs[0].AlwaysKeys, wantKey)
	}
}

// A plain (non-fold) Agent tool keeps the historical addRules "Always" path.
func TestFoldHookPlainAgentToolStillAddsRules(t *testing.T) {
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution {
		yes := true
		return proto.Resolution{Allow: &yes, Always: true}
	}
	fh.mu.Unlock()

	out := runFoldHook(t, n, foldHookInput(t, foldHookAgentSession,
		"mcp__computer__click", json.RawMessage(`{"x":1}`), "e1"))
	body := decisionJSON(t, out)
	if !strings.Contains(body, `"type":"addRules"`) || !strings.Contains(body, `"toolName":"mcp__computer__click"`) {
		t.Fatalf("plain Agent tool must keep its addRules rule: %s", body)
	}
	if n.foldGrants.Len() != 0 {
		t.Fatal("plain tools must not touch fold grants")
	}
}

func TestFoldGrantsPersistAcrossNodeRestartAndBlockSensitiveTools(t *testing.T) {
	dir := t.TempDir()
	grantsPath := filepath.Join(dir, foldGrantsFile)

	n1 := codexTestNode(t)
	n1.dir = dir
	if err := n1.foldGrants.BindFile(grantsPath); err != nil {
		t.Fatalf("BindFile n1: %v", err)
	}
	fh1 := withFakeHub(t, n1)
	fh1.mu.Lock()
	fh1.answer = func(proto.Interaction) proto.Resolution {
		yes := true
		return proto.Resolution{Allow: &yes, Always: true}
	}
	fh1.mu.Unlock()

	// Grant safe inner tool and attempt to Always-grant a blocked sensitive tool.
	runFoldHook(t, n1, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "todo_list", map[string]any{}), "p1"))
	runFoldHook(t, n1, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "secret_run", map[string]any{}), "p2"))
	if _, err := os.Stat(grantsPath); err != nil {
		t.Fatalf("expected persisted %s: %v", grantsPath, err)
	}
	if n1.foldGrants.Allow(foldHookAgentSession, "secret_run") {
		t.Fatal("secret_run must never be stored in foldGrants")
	}

	// Simulate node restart binding the same fold-grants.json file.
	n2 := codexTestNode(t)
	n2.dir = dir
	if err := n2.foldGrants.BindFile(grantsPath); err != nil {
		t.Fatalf("BindFile n2: %v", err)
	}
	fh2 := withFakeHub(t, n2)
	fh2.mu.Lock()
	fh2.answer = func(proto.Interaction) proto.Resolution {
		yes := true
		return proto.Resolution{Allow: &yes}
	}
	fh2.mu.Unlock()

	// todo_list is auto-allowed across restart with zero cards.
	runFoldHook(t, n2, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "todo_list", map[string]any{}), "p3"))
	if len(fh2.interactions()) != 0 {
		t.Fatalf("persisted todo_list asked for a card after restart: %d", len(fh2.interactions()))
	}
	// secret_run still requires a card after restart.
	runFoldHook(t, n2, foldHookInput(t, foldHookAgentSession,
		"mcp__persona__"+compat.FoldCallTool, foldEnvelope(t, "secret_run", map[string]any{}), "p4"))
	if len(fh2.interactions()) != 1 {
		t.Fatalf("secret_run must still card after restart, got %d cards", len(fh2.interactions()))
	}

	// ClearSession drops persisted grant so a third node asks again.
	n2.foldGrants.ClearSession(foldHookAgentSession)
	n3 := codexTestNode(t)
	n3.dir = dir
	if err := n3.foldGrants.BindFile(grantsPath); err != nil {
		t.Fatalf("BindFile n3: %v", err)
	}
	if n3.foldGrants.Allow(foldHookAgentSession, "todo_list") {
		t.Fatal("cleared session grant came back after restart")
	}
}
