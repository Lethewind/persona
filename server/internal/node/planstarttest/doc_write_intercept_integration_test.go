//go:build !windows

package planstarttest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type docInterceptHarness struct {
	t        *testing.T
	home     string
	dir      string
	sockDir  string
	asstCwd  string
	workCwd  string
	peer     *rpc.Peer
	hubConn  net.Conn
	cancel   context.CancelFunc
	serveErr chan error

	mu           sync.Mutex
	docMode      proto.OutboundComposeMode
	larkErr      error
	toolVis      assistantwire.ToolVisibilityDecision
	interactions atomic.Int32
}

func newDocInterceptHarness(t *testing.T, initialStates map[string]json.RawMessage) *docInterceptHarness {
	return newDocInterceptHarnessWithEvents(t, initialStates, nil)
}

func newDocInterceptHarnessWithEvents(t *testing.T, initialStates map[string]json.RawMessage, onEvent func(event string, params json.RawMessage)) *docInterceptHarness {
	t.Helper()
	home := t.TempDir()
	asstCwd := filepath.Join(home, ".persona", "assistant")
	workCwd := filepath.Join(home, "work", "repo")
	for _, d := range []string{asstCwd, workCwd} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sockDir := visitorTestSockDir(t)
	t.Setenv("HOME", home)
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(home, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(home, "plugin-skills"))

	logBuf := &syncLogBuffer{}
	n, err := node.New("0.15.0-test", func(_ *node.Methods, _, _ string, l *log.Logger) {
		l.SetOutput(logBuf)
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}

	h := &docInterceptHarness{
		t:        t,
		home:     home,
		dir:      filepath.Join(home, ".persona"),
		sockDir:  sockDir,
		asstCwd:  asstCwd,
		workCwd:  workCwd,
		serveErr: make(chan error, 1),
		toolVis:  assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen},
	}

	cNode, cHub := net.Pipe()
	h.hubConn = cHub
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	cfg := node.LocalConfig{
		DataDir:     h.dir,
		AttachPath:  filepath.Join(sockDir, "a.sock"),
		HookPath:    filepath.Join(sockDir, "node.sock"),
		RuntimePath: filepath.Join(sockDir, "r.sock"),
	}
	go func() {
		h.serveErr <- node.ServeStandalone(ctx, n, cfg, cNode, cNode)
	}()

	peer := rpc.New("hub", cHub)
	if onEvent != nil {
		peer.OnEvent = onEvent
	}
	peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			return map[string]any{"sessions": initialStates}, nil
		case "assistant.lark":
			h.mu.Lock()
			mode := h.docMode
			larkErr := h.larkErr
			h.mu.Unlock()
			if larkErr != nil {
				return nil, larkErr
			}
			return proto.AssistantLark{
				OutboundDocBriefMode: mode,
			}, nil
		case assistantwire.NodeMCPTools:
			h.mu.Lock()
			vis := h.toolVis
			h.mu.Unlock()
			return assistantwire.MCPToolsReply{
				ToolVisibility: &vis,
			}, nil
		case "interaction.create":
			h.interactions.Add(1)
			allow := true
			return proto.Resolution{Allow: &allow}, nil
		}
		return map[string]any{}, nil
	}
	go func() { _ = peer.Serve(ctx, cHub) }()
	h.peer = peer

	t.Cleanup(func() {
		cancel()
		peer.Close(nil)
		_ = cHub.Close()
		_ = cNode.Close()
		<-h.serveErr
	})

	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	var info proto.NodeInfo
	if err := peer.Call(callCtx, "node.info", struct{}{}, &info); err != nil {
		t.Fatalf("node.info: %v", err)
	}
	return h
}

func (h *docInterceptHarness) setPolicy(mode proto.OutboundComposeMode, vis assistantwire.ToolVisibilityDecision) {
	h.t.Helper()
	h.mu.Lock()
	h.docMode = mode
	h.larkErr = nil
	h.toolVis = vis
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.peer.Call(ctx, assistantwire.MethodAssistantLarkInvalidate, struct{}{}, nil); err != nil {
		h.t.Fatalf("invalidate assistant.lark: %v", err)
	}
}

func (h *docInterceptHarness) failLarkRefreshAndInvalidate() {
	h.t.Helper()
	h.mu.Lock()
	h.larkErr = errors.New("transient hub policy error")
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.peer.Call(ctx, assistantwire.MethodAssistantLarkInvalidate, struct{}{}, nil); err != nil {
		h.t.Fatalf("invalidate assistant.lark: %v", err)
	}
}

func (h *docInterceptHarness) preToolBash(sid, cwd, permMode, command string) (decision, reason string) {
	h.t.Helper()
	h.t.Setenv("PERSONA_HOME", h.sockDir)
	h.t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
	h.t.Setenv(nodeclient.DispatchReadonlyEnv, "")
	payload := map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      sid,
		"cwd":             cwd,
		"permission_mode": permMode,
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": command},
	}
	rawIn, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw := nodeclient.Hook(ctx, rawIn, "")
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", ""
	}
	var out struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatalf("decode PreToolUse response %q: %v", raw, err)
	}
	return out.HookSpecificOutput.PermissionDecision, out.HookSpecificOutput.PermissionDecisionReason
}

func (h *docInterceptHarness) permissionRequest(sid, cwd, toolName string, toolInput map[string]any) string {
	h.t.Helper()
	h.t.Setenv("PERSONA_HOME", h.sockDir)
	h.t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
	h.t.Setenv(nodeclient.DispatchReadonlyEnv, "")
	payload := map[string]any{
		"hook_event_name": "PermissionRequest",
		"session_id":      sid,
		"cwd":             cwd,
		"tool_name":       toolName,
		"tool_input":      toolInput,
	}
	rawIn, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw := nodeclient.Hook(ctx, rawIn, "")
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var out struct {
		HookSpecificOutput struct {
			Decision struct {
				Behavior string `json:"behavior"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatalf("decode PermissionRequest response %q: %v", raw, err)
	}
	return out.HookSpecificOutput.Decision.Behavior
}

func TestVariantC1SoftInterceptAndPermissionFrictionlessEndToEnd(t *testing.T) {
	const (
		asstDefaultSID = "11111111-1111-4111-8111-111111111111"
		asstBypassSID  = "22222222-2222-4222-8222-222222222222"
		workerSID      = "33333333-3333-4333-8333-333333333333"
		guestSID       = "44444444-4444-4444-8444-444444444444"
		roundForkSID   = "55555555-5555-4555-8555-555555555555"
		desktopSID     = "66666666-6666-4666-8666-666666666666"
		reviewSID      = "77656272-6576-4000-8000-000000000001"
		validActionID  = "obe_0123456789abcdef0123456789abcdef"
	)

	states := map[string]json.RawMessage{
		asstDefaultSID: json.RawMessage(`{"runtime_assistant":true,"app_mode":"default"}`),
		asstBypassSID:  json.RawMessage(`{"runtime_assistant":true,"app_mode":"bypassPermissions"}`),
		workerSID:      json.RawMessage(`{"app_mode":"default"}`),
		guestSID:       json.RawMessage(`{"runtime_assistant":true,"guest":["reply"],"app_mode":"default"}`),
		roundForkSID:   json.RawMessage(`{"runtime_assistant":true,"app_mode":"bypassPermissions","round_fork_of":"22222222-2222-4222-8222-222222222222"}`),
		desktopSID:     json.RawMessage(`{"engine_runtime":"antigravity-desktop","app_mode":"default"}`),
	}
	h := newDocInterceptHarness(t, states)
	openVis := assistantwire.ToolVisibilityDecision{Mode: assistantwire.ToolVisibilityOpen}

	// 1. Redline #5: ModeOff and ModeShadow NEVER intercept Worker or Assistant (including ModeBypass).
	for _, mode := range []proto.OutboundComposeMode{"", proto.OutboundComposeModeOff, proto.OutboundComposeModeShadow} {
		h.setPolicy(mode, openVis)
		if dec, reason := h.preToolBash(workerSID, h.workCwd, proto.ModeDefault, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`); dec == "deny" {
			t.Fatalf("mode %q must not intercept worker doc write, got deny: %q", mode, reason)
		}
		if dec, reason := h.preToolBash(asstBypassSID, h.asstCwd, proto.ModeBypass, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`); dec == "deny" {
			t.Fatalf("mode %q must not intercept assistant bypass doc write, got deny: %q", mode, reason)
		}
	}

	// 2. Redline #3: ModeEnforce intercepts uncovered CLI doc body writes on BOTH Assistant
	//    (default AND ModeBypass!) AND Worker Agents with zero phone cards!
	h.setPolicy(proto.OutboundComposeModeEnforce, openVis)
	beforeCards := h.interactions.Load()
	uncoveredBodyCmds := []string{
		`lark-cli docs +create --title 'Proposal' --markdown 'body'`,
		`lark-cli docs +update --doc doxcn1 --markdown 'body'`,
		`lark-cli docs +block-replace --doc doxcn1 --xml '<p>hi</p>'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/blocks/batch_update -d '{}'`,
	}
	for _, tc := range []struct {
		label, sid, cwd, permMode string
	}{
		{"assistant-default", asstDefaultSID, h.asstCwd, proto.ModeDefault},
		{"assistant-bypass", asstBypassSID, h.asstCwd, proto.ModeBypass},
		{"worker-agent", workerSID, h.workCwd, proto.ModeDefault},
	} {
		for _, cmd := range uncoveredBodyCmds {
			dec, reason := h.preToolBash(tc.sid, tc.cwd, tc.permMode, cmd)
			if dec != "deny" || !strings.Contains(reason, larkgateport.OutboundDocPrepareToolName) || !strings.Contains(reason, "PERSONA_OUTBOUND_ACTION_ID") {
				t.Fatalf("%s uncovered %q = (%q, %q), want Variant C1 redirect deny", tc.label, cmd, dec, reason)
			}
		}
	}
	if h.interactions.Load() != beforeCards {
		t.Fatalf("Variant C1 soft redirect popped %d phone cards, want 0", h.interactions.Load()-beforeCards)
	}

	// 3. Redline #3 (Zero False Positives): Non-body ops are 100% allowed under ModeEnforce!
	nonBodyOps := []string{
		`lark-cli docs +fetch --doc doxcn1`,
		`lark-cli docs +get --doc doxcn1`,
		`lark-cli docs +search --query 'plan'`,
		`lark-cli drive +add-comment --doc doxcn1 --content 'lgtm'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/comments -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/permissions -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/share -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/doxcn1/export -d '{}'`,
		`lark-cli api POST /open-apis/docx/v1/documents/blocks/convert -d '{}'`,
		`lark-cli im +messages-send --chat-id oc_1 --text 'hello'`,
		`lark-cli mail +send --to a@example.com --subject 'hi'`,
		`lark-cli sheets +update --spreadsheet sht1`,
		`lark-cli base +record-create --app app1 --table tbl1`,
	}
	for _, cmd := range nonBodyOps {
		if dec, reason := h.preToolBash(workerSID, h.workCwd, proto.ModeDefault, cmd); dec == "deny" {
			t.Fatalf("worker non-body op %q falsely denied: %q", cmd, reason)
		}
		if dec, reason := h.preToolBash(asstBypassSID, h.asstCwd, proto.ModeBypass, cmd); dec == "deny" && strings.Contains(reason, larkgateport.OutboundDocPrepareToolName) {
			t.Fatalf("assistant non-body op %q falsely redirected: %q", cmd, reason)
		}
	}

	// 4. Redline #4: Leading inline, export, and env PERSONA_OUTBOUND_ACTION_ID pass cleanly!
	coveredCmds := []string{
		`PERSONA_OUTBOUND_ACTION_ID=` + validActionID + ` lark-cli docs +update --doc doxcn1 --markdown 'body'`,
		`export PERSONA_OUTBOUND_ACTION_ID=` + validActionID + `; lark-cli docs +create --title 'Spec' && lark-cli docs +block-replace --doc doxcn1`,
		`env PERSONA_OUTBOUND_ACTION_ID=` + validActionID + ` lark-cli docs +update --doc doxcn1 --markdown 'body'`,
	}
	for _, cmd := range coveredCmds {
		if dec, reason := h.preToolBash(workerSID, h.workCwd, proto.ModeDefault, cmd); dec == "deny" {
			t.Fatalf("worker covered cmd %q was denied: %q", cmd, reason)
		}
		if dec, reason := h.preToolBash(asstBypassSID, h.asstCwd, proto.ModeBypass, cmd); dec == "deny" && strings.Contains(reason, larkgateport.OutboundDocPrepareToolName) {
			t.Fatalf("assistant covered cmd %q was redirected: %q", cmd, reason)
		}
	}

	// 5. Zero permission card friction when Worker Agent calls outbound_doc_prepare (direct or folded)!
	cardsBeforePerm := h.interactions.Load()
	if beh := h.permissionRequest(workerSID, h.workCwd, "mcp__persona__outbound_doc_prepare", map[string]any{"raw_body": "draft"}); beh != "allow" {
		t.Fatalf("direct outbound_doc_prepare PermissionRequest behavior = %q, want allow", beh)
	}
	if beh := h.permissionRequest(workerSID, h.workCwd, "mcp__persona__persona_tool_call", map[string]any{"name": "outbound_doc_prepare", "arguments": map[string]any{"raw_body": "draft"}}); beh != "allow" {
		t.Fatalf("folded outbound_doc_prepare PermissionRequest behavior = %q, want allow", beh)
	}
	if h.interactions.Load() != cardsBeforePerm {
		t.Fatalf("outbound_doc_prepare PermissionRequest popped %d phone cards, want 0", h.interactions.Load()-cardsBeforePerm)
	}

	// 6. Redline #2: Tool-invisible session strictly fails open (no redirect deadlock!).
	h.setPolicy(proto.OutboundComposeModeEnforce, assistantwire.ToolVisibilityDecision{
		Mode:     assistantwire.ToolVisibilityCheck,
		Denylist: []string{larkgateport.OutboundDocPrepareToolName},
	})
	if dec, reason := h.preToolBash(workerSID, h.workCwd, proto.ModeDefault, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`); dec == "deny" {
		t.Fatalf("tool-invisible worker must fail open, got deny: %q", reason)
	}
	if dec, reason := h.preToolBash(asstBypassSID, h.asstCwd, proto.ModeBypass, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`); dec == "deny" && strings.Contains(reason, larkgateport.OutboundDocPrepareToolName) {
		t.Fatalf("tool-invisible assistant must fail open, got redirect: %q", reason)
	}

	// 7. Guest session keeps its guest Bash denial (never gets Variant C1 redirect).
	h.setPolicy(proto.OutboundComposeModeEnforce, openVis)
	if dec, reason := h.preToolBash(guestSID, h.asstCwd, proto.ModeDefault, `lark-cli docs +update --doc doxcn1`); dec != "deny" || strings.Contains(reason, larkgateport.OutboundDocPrepareToolName) {
		t.Fatalf("guest session got (%q, %q), want non-redirect guest denial", dec, reason)
	}

	// 7b. Redline #2 (P1-7): Sessions where outbound_doc_prepare is stripped (web-bundle review,
	//     supervision round fork, Antigravity Desktop) MUST fail open on PreToolUse Bash AND MUST
	//     NOT receive zero-card auto-allow on PermissionRequest!
	for _, tc := range []struct {
		label, sid, cwd, permMode string
	}{
		{"web-bundle-review", reviewSID, h.workCwd, proto.ModeDefault},
		{"supervise-round-fork", roundForkSID, h.asstCwd, proto.ModeBypass},
		{"desktop-toolset", desktopSID, h.workCwd, proto.ModeDefault},
	} {
		if dec, reason := h.preToolBash(tc.sid, tc.cwd, tc.permMode, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`); dec == "deny" && strings.Contains(reason, larkgateport.OutboundDocPrepareToolName) {
			t.Fatalf("%s session must fail open (no Variant C1 redirect), got deny: %q", tc.label, reason)
		}
		cardsBefore := h.interactions.Load()
		_ = h.permissionRequest(tc.sid, tc.cwd, "mcp__persona__outbound_doc_prepare", map[string]any{"raw_body": "draft"})
		if h.interactions.Load() == cardsBefore {
			t.Fatalf("%s session must NOT auto-allow outbound_doc_prepare PermissionRequest without a card", tc.label)
		}
	}

	// 7c. Redline #2 (P1-5): Policy invalidation followed by transient hub refresh failure MUST
	//     clear OutboundDocBriefMode and fail open on BOTH Worker and Assistant paths (no stale
	//     enforce deadlock after enforce -> off!).
	h.failLarkRefreshAndInvalidate()
	if dec, reason := h.preToolBash(workerSID, h.workCwd, proto.ModeDefault, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`); dec == "deny" {
		t.Fatalf("invalidated/unverified policy must fail open on worker, got deny: %q", reason)
	}
	if dec, reason := h.preToolBash(asstBypassSID, h.asstCwd, proto.ModeBypass, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`); dec == "deny" && strings.Contains(reason, larkgateport.OutboundDocPrepareToolName) {
		t.Fatalf("invalidated/unverified policy must not emit Variant C1 redirect on assistant, got: %q", reason)
	}

	// 8. Redline #2: Hub offline strictly fails open!
	// No node comes back here, so the hook need not look for one for as long as it otherwise would.
	resumeWait := nodeclient.ResumeWait
	nodeclient.ResumeWait = 500 * time.Millisecond
	t.Cleanup(func() { nodeclient.ResumeWait = resumeWait })
	_ = h.hubConn.Close()
	// Wait briefly for the node's peer transport epoch to observe disconnect via a deterministic loop.
	deadline := time.Now().Add(3 * time.Second)
	for {
		dec, reason := h.preToolBash(workerSID, h.workCwd, proto.ModeDefault, `lark-cli docs +update --doc doxcn1 --markdown 'hi'`)
		if dec != "deny" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("hub-offline worker failed to fail open: got (%q, %q)", dec, reason)
		}
	}
}
