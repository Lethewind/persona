package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/appserver"
	runtimesdk "github.com/nwverse/persona/integrations/runtime-sdk-go"

	"github.com/nwverse/persona/integrations/traex/internal/fakenode"
)

func TestMapResolution(t *testing.T) {
	cases := []struct {
		name    string
		res     wireResolution
		want    ApprovalDecision
		wantErr bool
	}{
		{name: "allow", res: wireResolution{Allow: boolPtr(true)}, want: DecisionAccept},
		{name: "approve", res: wireResolution{Approve: boolPtr(true)}, want: DecisionAccept},
		{name: "deny explicit false", res: wireResolution{Allow: boolPtr(false), Message: "no"}, want: DecisionDecline},
		{name: "cancel flag", res: wireResolution{Cancel: true}, want: DecisionCancel},
		{name: "cancel action", res: wireResolution{Action: "cancel"}, want: DecisionCancel},
		{name: "dismiss declines", res: wireResolution{Dismiss: true}, want: DecisionDecline},
		{name: "empty fails closed", res: wireResolution{}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := mapResolution(tc.res)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error for undecidable resolution")
				}
				if got != DecisionDecline {
					t.Fatalf("undecidable decision = %d, want fail-closed decline", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("decision = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestApprovalInteractionIDStable(t *testing.T) {
	req := &appserver.ApprovalRequest{TurnID: "turn-1", ItemID: "cmd-1"}
	id1 := approvalInteractionID(req)
	id2 := approvalInteractionID(req)
	if id1 == "" || id1 != id2 {
		t.Fatalf("interaction id not stable: %q %q", id1, id2)
	}
	if id1 != "traex-turn-1-cmd-1" {
		t.Fatalf("id = %q", id1)
	}
}

func TestMapResolutionWireAlwaysAndFeedback(t *testing.T) {
	cases := []struct {
		name       string
		wireJSON   string
		want       ApprovalDecision
		wantReason string
	}{
		{
			name:     "allow always maps to accept for session",
			wireJSON: `{"allow":true,"always":true}`,
			want:     DecisionAcceptSession,
		},
		{
			name:     "approve always maps to accept for session",
			wireJSON: `{"approve":true,"always":true}`,
			want:     DecisionAcceptSession,
		},
		{
			name:     "allow with always_allow choice maps to accept for session",
			wireJSON: `{"allow":true,"always_allow":{"scope":"session"}}`,
			want:     DecisionAcceptSession,
		},
		{
			name:     "allow with null always_allow stays one-shot accept",
			wireJSON: `{"allow":true,"always_allow":null}`,
			want:     DecisionAccept,
		},
		{
			name:       "deny with always still declines and preserves feedback",
			wireJSON:   `{"allow":false,"always":true,"feedback":"use --dry-run instead"}`,
			want:       DecisionDecline,
			wantReason: "use --dry-run instead",
		},
		{
			name:       "deny preserves feedback reason",
			wireJSON:   `{"allow":false,"feedback":"avoid modifying production"}`,
			want:       DecisionDecline,
			wantReason: "avoid modifying production",
		},
		{
			name:       "deny falls back to receipt_message",
			wireJSON:   `{"allow":false,"receipt_message":"denied by owner"}`,
			want:       DecisionDecline,
			wantReason: "denied by owner",
		},
		{
			name:       "dismiss preserves reason",
			wireJSON:   `{"dismiss":true,"reason":"dismissed_in_chat"}`,
			want:       DecisionDecline,
			wantReason: "dismissed_in_chat",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var res wireResolution
			if err := json.Unmarshal([]byte(tc.wireJSON), &res); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got, reason, err := mapResolution(res)
			if err != nil {
				t.Fatalf("mapResolution: unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("decision = %d, want %d", got, tc.want)
			}
			if reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", reason, tc.wantReason)
			}
		})
	}
}

func TestNodeApproverPublishesInventoryAndPreservesPayloads(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-approval-wire-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	var captured []map[string]any
	var node *fakenode.Node
	node = fakenode.Start(t, fakenode.Options{
		Dir: sockDir,
		OnRequest: func(method string, params json.RawMessage) (any, error) {
			if method != interactionCreateMethod {
				return nil, fmt.Errorf("unexpected method %s", method)
			}
			var body struct {
				Interaction map[string]any `json:"interaction"`
			}
			if err := json.Unmarshal(params, &body); err != nil {
				return nil, err
			}
			sid, _ := body.Interaction["session_id"].(string)
			// Enforce the real node contract (server/internal/node/runtimes_events.go):
			// runtime.sessions listing sid must arrive before interaction.create.
			listed := false
			for _, ev := range node.EventsNamed(runtimesdk.EventRuntimeSessions) {
				var snap runtimesdk.SessionsEvent
				if json.Unmarshal(ev.Params, &snap) != nil {
					continue
				}
				for _, row := range snap.Sessions {
					if row.SessionID == sid {
						listed = true
					}
				}
			}
			if !listed {
				return nil, fmt.Errorf("session %s is not listed by this runtime", sid)
			}
			captured = append(captured, body.Interaction)
			return map[string]any{"allow": true}, nil
		},
	})

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	// Simulate a newly started session whose first turn asks for approval
	// before handleStart's trailing PushSnapshot or the periodic poller runs.
	const (
		nodeSID  = "node-first-turn"
		threadID = "thread-first-turn"
	)
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)
	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.CWD = "/work/repo"
	st.owned = true
	d.mu.Unlock()

	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()

	// 1. Command approval on unlisted fresh session.
	dec, _, err := d.nodeApprover(callCtx, threadID, &appserver.ApprovalRequest{
		ThreadID: threadID,
		TurnID:   "turn-1",
		ItemID:   "cmd-1",
		Cwd:      "/work/repo",
		Command:  json.RawMessage(`"go test ./..."`),
		Reason:   "verify unit tests",
	})
	if err != nil || dec != DecisionAccept {
		t.Fatalf("command nodeApprover = (%d, %v), want (Accept, nil)", dec, err)
	}

	// 2. File-change approval carries Edit tool_name, tool_use_id, paths/file_changes, and reason.
	dec, _, err = d.nodeApprover(callCtx, threadID, &appserver.ApprovalRequest{
		ThreadID:    threadID,
		TurnID:      "turn-1",
		ItemID:      "edit-1",
		Cwd:         "/work/repo",
		GrantRoot:   "/work/repo",
		Reason:      "patch handler",
		FileChanges: map[string]json.RawMessage{"a.go": json.RawMessage(`{"type":"update"}`)},
	})
	if err != nil || dec != DecisionAccept {
		t.Fatalf("fileChange nodeApprover = (%d, %v), want (Accept, nil)", dec, err)
	}

	// 3. Permissions approval carries permissions tool_name, tool_use_id, permissions tool_input, and reason.
	dec, _, err = d.nodeApprover(callCtx, threadID, &appserver.ApprovalRequest{
		ThreadID:    threadID,
		TurnID:      "turn-1",
		ItemID:      "perm-1",
		Cwd:         "/work/repo",
		Reason:      "fetch upstream spec",
		Permissions: json.RawMessage(`{"network":["example.com"]}`),
	})
	if err != nil || dec != DecisionAccept {
		t.Fatalf("permissions nodeApprover = (%d, %v), want (Accept, nil)", dec, err)
	}

	if len(captured) != 3 {
		t.Fatalf("captured %d interactions, want 3", len(captured))
	}

	// Verify command card.
	if captured[0]["tool_use_id"] != "cmd-1" {
		t.Fatalf("command tool_use_id = %v, want cmd-1", captured[0]["tool_use_id"])
	}
	if sum, _ := captured[0]["summary"].(string); !strings.Contains(sum, "go test ./...") || !strings.Contains(sum, "verify unit tests") {
		t.Fatalf("command summary = %q, want command + reason", sum)
	}

	// Verify file-change card.
	if captured[1]["tool_use_id"] != "edit-1" || captured[1]["tool_name"] != "Edit" {
		t.Fatalf("fileChange card = %+v, want tool_use_id=edit-1 tool_name=Edit", captured[1])
	}
	if captured[1]["tool_input"] == nil {
		t.Fatalf("fileChange tool_input is nil: %+v", captured[1])
	}
	if sum, _ := captured[1]["summary"].(string); !strings.Contains(sum, "a.go") || !strings.Contains(sum, "patch handler") {
		t.Fatalf("fileChange summary = %q, want path + reason", sum)
	}

	// Verify permissions card.
	if captured[2]["tool_use_id"] != "perm-1" || captured[2]["tool_name"] != "permissions" {
		t.Fatalf("permissions card = %+v, want tool_use_id=perm-1 tool_name=permissions", captured[2])
	}
	if captured[2]["tool_input"] == nil {
		t.Fatalf("permissions tool_input is nil: %+v", captured[2])
	}
	if sum, _ := captured[2]["summary"].(string); !strings.Contains(sum, "fetch upstream spec") {
		t.Fatalf("permissions summary = %q, want reason", sum)
	}
}

func marshalJSONString(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal(%T): %v", v, err)
	}
	return string(b)
}

func TestHandleApprovalDispatchesPermissionsLegacyAndElicitation(t *testing.T) {
	home := t.TempDir()
	d, err := New(Config{Home: home, PollInterval: time.Hour})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	// Nil approver must still fail closed with an error across all methods.
	for _, method := range []string{
		appserver.RequestPermissions,
		appserver.RequestUserInput,
		appserver.RequestExecCommandApproval,
		appserver.RequestApplyPatchApproval,
		"mcpServer/elicitation/request",
	} {
		if _, err := d.handleApproval(context.Background(), &appserver.ServerRequest{Method: method}, &appserver.ApprovalRequest{ThreadID: "t1"}); err == nil {
			t.Fatalf("nil approver for %s returned nil error, want fail-closed error", method)
		}
	}

	// 1. item/permissions/requestApproval
	permReq := &appserver.ApprovalRequest{
		ThreadID:    "t1",
		Permissions: json.RawMessage(`{"network":["example.com"],"fs":null}`),
	}
	for _, tc := range []struct {
		name     string
		decision ApprovalDecision
		retErr   error
		wantJSON string
	}{
		{
			name:     "accept filters nulls and uses turn scope",
			decision: DecisionAccept,
			wantJSON: `{"permissions":{"network":["example.com"]},"scope":"turn"}`,
		},
		{
			name:     "accept session uses session scope",
			decision: DecisionAcceptSession,
			wantJSON: `{"permissions":{"network":["example.com"]},"scope":"session"}`,
		},
		{
			name:     "decline returns empty permissions",
			decision: DecisionDecline,
			wantJSON: `{"permissions":{},"scope":"turn"}`,
		},
		{
			name:     "cancel returns empty permissions",
			decision: DecisionCancel,
			wantJSON: `{"permissions":{},"scope":"turn"}`,
		},
		{
			name:     "error returns empty permissions",
			retErr:   fmt.Errorf("node unavailable"),
			wantJSON: `{"permissions":{},"scope":"turn"}`,
		},
	} {
		t.Run("permissions/"+tc.name, func(t *testing.T) {
			d.SetApprover(func(context.Context, string, *appserver.ApprovalRequest) (ApprovalDecision, string, error) {
				return tc.decision, "denied", tc.retErr
			})
			got, err := d.handleApproval(context.Background(), &appserver.ServerRequest{Method: appserver.RequestPermissions}, permReq)
			if err != nil {
				t.Fatalf("handleApproval error: %v", err)
			}
			if gotJSON := marshalJSONString(t, got); gotJSON != tc.wantJSON {
				t.Fatalf("got %s, want %s", gotJSON, tc.wantJSON)
			}
		})
	}

	// 2. Legacy execCommandApproval and applyPatchApproval
	for _, method := range []string{appserver.RequestExecCommandApproval, appserver.RequestApplyPatchApproval} {
		for _, tc := range []struct {
			name     string
			decision ApprovalDecision
			reason   string
			retErr   error
			wantJSON string
		}{
			{name: "accept", decision: DecisionAccept, wantJSON: `{"decision":"approved"}`},
			{name: "accept_session", decision: DecisionAcceptSession, wantJSON: `{"decision":"approved_for_session"}`},
			{name: "cancel", decision: DecisionCancel, wantJSON: `{"decision":"abort"}`},
			{name: "decline", decision: DecisionDecline, reason: "blocked by policy", wantJSON: `{"decision":{"denied":{"rejection":"blocked by policy"}}}`},
			{name: "error", retErr: fmt.Errorf("timeout"), wantJSON: `{"decision":{"denied":{"rejection":"approval unavailable: timeout"}}}`},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				d.SetApprover(func(context.Context, string, *appserver.ApprovalRequest) (ApprovalDecision, string, error) {
					return tc.decision, tc.reason, tc.retErr
				})
				got, err := d.handleApproval(context.Background(), &appserver.ServerRequest{Method: method}, &appserver.ApprovalRequest{ThreadID: "t1"})
				if err != nil {
					t.Fatalf("handleApproval error: %v", err)
				}
				if gotJSON := marshalJSONString(t, got); gotJSON != tc.wantJSON {
					t.Fatalf("got %s, want %s", gotJSON, tc.wantJSON)
				}
			})
		}
	}

	// 3. mcpServer/elicitation/request
	mcpCallReq := &appserver.ApprovalRequest{
		ThreadID:   "t1",
		ServerName: "github",
		Message:    "Create issue?",
	}
	mcpCallReq.Meta.Kind = "mcp_tool_call"
	mcpCallReq.Meta.ToolParams = json.RawMessage(`{"title":"bug"}`)
	for _, tc := range []struct {
		name     string
		decision ApprovalDecision
		retErr   error
		wantJSON string
	}{
		{name: "accept", decision: DecisionAccept, wantJSON: `{"_meta":null,"action":"accept","content":{}}`},
		{name: "cancel", decision: DecisionCancel, wantJSON: `{"_meta":null,"action":"cancel","content":null}`},
		{name: "decline", decision: DecisionDecline, wantJSON: `{"_meta":null,"action":"decline","content":null}`},
		{name: "error", retErr: fmt.Errorf("offline"), wantJSON: `{"_meta":null,"action":"decline","content":null}`},
	} {
		t.Run("elicitation/"+tc.name, func(t *testing.T) {
			d.SetApprover(func(context.Context, string, *appserver.ApprovalRequest) (ApprovalDecision, string, error) {
				return tc.decision, "", tc.retErr
			})
			got, err := d.handleApproval(context.Background(), &appserver.ServerRequest{Method: "mcpServer/elicitation/request"}, mcpCallReq)
			if err != nil {
				t.Fatalf("handleApproval error: %v", err)
			}
			if gotJSON := marshalJSONString(t, got); gotJSON != tc.wantJSON {
				t.Fatalf("got %s, want %s", gotJSON, tc.wantJSON)
			}
		})
	}

	// Non-mcp_tool_call elicitation (e.g. form) fails closed without invoking approver.
	called := false
	d.SetApprover(func(context.Context, string, *appserver.ApprovalRequest) (ApprovalDecision, string, error) {
		called = true
		return DecisionAccept, "", nil
	})
	formReq := &appserver.ApprovalRequest{ThreadID: "t1", Mode: "form"}
	got, err := d.handleApproval(context.Background(), &appserver.ServerRequest{Method: "mcpServer/elicitation/request"}, formReq)
	if err != nil {
		t.Fatalf("form elicitation error: %v", err)
	}
	if called {
		t.Fatal("unsupported form elicitation must fail closed without invoking approver")
	}
	if gotJSON := marshalJSONString(t, got); gotJSON != `{"_meta":null,"action":"decline","content":null}` {
		t.Fatalf("form elicitation got %s, want decline", gotJSON)
	}
}

func TestHandleApprovalRequestUserInputThroughNode(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-user-input-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	var captured []map[string]any
	responses := []map[string]any{
		{"answers": map[string]string{"Pick target?": "staging", "Select checks?": "lint, race"}},
		{"cancel": true},
	}
	respIdx := 0

	node := fakenode.Start(t, fakenode.Options{
		Dir: sockDir,
		OnRequest: func(method string, params json.RawMessage) (any, error) {
			if method != interactionCreateMethod {
				return nil, fmt.Errorf("unexpected method %s", method)
			}
			var body struct {
				Interaction map[string]any `json:"interaction"`
			}
			if err := json.Unmarshal(params, &body); err != nil {
				return nil, err
			}
			captured = append(captured, body.Interaction)
			res := responses[respIdx]
			respIdx++
			return res, nil
		},
	})

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.UseNodeApproval()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	const (
		nodeSID  = "node-user-input"
		threadID = "thread-user-input"
	)
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)
	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.CWD = "/work/repo"
	st.owned = true
	d.mu.Unlock()

	rawParams := json.RawMessage(`{
		"threadId":"thread-user-input",
		"turnId":"turn-1",
		"itemId":"ask-1",
		"questions":[
			{"id":"q1","header":"Env","question":"Pick target?","options":[{"label":"staging","description":"staging cluster"}]},
			{"id":"q2","header":"Checks","question":"Select checks?","multiSelect":true,"options":[{"label":"lint"},{"label":"race"}]}
		]
	}`)
	var parsed appserver.ApprovalRequest
	if err := json.Unmarshal(rawParams, &parsed); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	parsed.Raw = rawParams

	req := &appserver.ServerRequest{Method: appserver.RequestUserInput, Params: rawParams}
	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()

	// 1. Answered question returns UserInputAnswer keyed by question ID.
	got, err := d.handleApproval(callCtx, req, &parsed)
	if err != nil {
		t.Fatalf("handleApproval(requestUserInput) err: %v", err)
	}
	wantAnswered := `{"answers":{"q1":{"answers":["staging"]},"q2":{"answers":["lint","race"]}}}`
	if gotJSON := marshalJSONString(t, got); gotJSON != wantAnswered {
		t.Fatalf("answered user input = %s, want %s", gotJSON, wantAnswered)
	}

	// Verify the interaction card sent to the node was a question card with questions preserved.
	if len(captured) != 1 {
		t.Fatalf("captured %d interactions, want 1", len(captured))
	}
	if captured[0]["kind"] != "question" {
		t.Fatalf("interaction kind = %v, want question", captured[0]["kind"])
	}
	if captured[0]["tool_name"] != "request_user_input" {
		t.Fatalf("interaction tool_name = %v, want request_user_input", captured[0]["tool_name"])
	}
	if captured[0]["can_cancel"] != true {
		t.Fatalf("interaction can_cancel = %v, want true", captured[0]["can_cancel"])
	}
	qs, _ := captured[0]["questions"].([]any)
	if len(qs) != 2 {
		t.Fatalf("interaction questions len = %d, want 2 (%+v)", len(qs), captured[0]["questions"])
	}
	q2, _ := qs[1].(map[string]any)
	if q2["multi_select"] != true {
		t.Fatalf("second question multi_select = %v, want true", q2["multi_select"])
	}

	// 2. Cancelled question returns empty answers map (never {"decision":...}).
	got, err = d.handleApproval(callCtx, req, &parsed)
	if err != nil {
		t.Fatalf("cancelled requestUserInput err: %v", err)
	}
	if gotJSON := marshalJSONString(t, got); gotJSON != `{"answers":{}}` {
		t.Fatalf("cancelled user input = %s, want {\"answers\":{}}", gotJSON)
	}

	// 3. Custom non-node Approver still returns valid empty UserInputAnswer shape.
	d.SetApprover(func(context.Context, string, *appserver.ApprovalRequest) (ApprovalDecision, string, error) {
		return DecisionDecline, "no ui", nil
	})
	got, err = d.handleApproval(callCtx, req, &parsed)
	if err != nil {
		t.Fatalf("custom approver requestUserInput err: %v", err)
	}
	if gotJSON := marshalJSONString(t, got); gotJSON != `{"answers":{}}` {
		t.Fatalf("custom approver user input = %s, want {\"answers\":{}}", gotJSON)
	}
}

func TestHandleApprovalFileChangeUsesItemStartedPaths(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-fc-paths-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	var captured []map[string]any
	node := fakenode.Start(t, fakenode.Options{
		Dir: sockDir,
		OnRequest: func(method string, params json.RawMessage) (any, error) {
			if method != interactionCreateMethod {
				return nil, fmt.Errorf("unexpected method %s", method)
			}
			var body struct {
				Interaction map[string]any `json:"interaction"`
			}
			if err := json.Unmarshal(params, &body); err != nil {
				return nil, err
			}
			captured = append(captured, body.Interaction)
			return map[string]any{"allow": true}, nil
		},
	})

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.UseNodeApproval()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	const (
		nodeSID  = "node-fc"
		threadID = "thread-fc"
	)
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)
	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.CWD = "/work/repo"
	st.owned = true
	d.mu.Unlock()

	// Preceding item/started carries changed paths; modern fileChange approval omits fileChanges and grantRoot.
	d.handleAppEvent(appserver.NotifyItemStarted, &appserver.EventParams{
		ThreadID: threadID,
		Item: &appserver.EventItem{
			Type: "fileChange",
			ID:   "fc-1",
			Changes: []struct {
				Path string `json:"path"`
			}{
				{Path: "internal/a.go"},
				{Path: "internal/b.go"},
			},
		},
	})

	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()
	got, err := d.handleApproval(
		callCtx,
		&appserver.ServerRequest{Method: appserver.RequestFileApproval},
		&appserver.ApprovalRequest{
			ThreadID: threadID,
			TurnID:   "turn-1",
			ItemID:   "fc-1",
			Reason:   "apply refactor",
		},
	)
	if err != nil {
		t.Fatalf("handleApproval(fileChange) err: %v", err)
	}
	if gotJSON := marshalJSONString(t, got); gotJSON != `{"decision":"accept"}` {
		t.Fatalf("decision = %s, want accept", gotJSON)
	}
	if len(captured) != 1 {
		t.Fatalf("captured %d interactions, want 1", len(captured))
	}
	card := captured[0]
	if card["tool_name"] != "Edit" {
		t.Fatalf("tool_name = %v, want Edit", card["tool_name"])
	}
	if sum, _ := card["summary"].(string); !strings.Contains(sum, "internal/a.go") || !strings.Contains(sum, "internal/b.go") || !strings.Contains(sum, "apply refactor") {
		t.Fatalf("summary = %q, want both changed paths and reason", sum)
	}
	input, _ := card["tool_input"].(map[string]any)
	if input == nil || input["file_path"] != "internal/a.go" {
		t.Fatalf("tool_input = %#v, want file_path=internal/a.go", card["tool_input"])
	}
	rawPaths, _ := input["paths"].([]any)
	if len(rawPaths) != 2 || rawPaths[0] != "internal/a.go" || rawPaths[1] != "internal/b.go" {
		t.Fatalf("tool_input.paths = %#v, want [internal/a.go internal/b.go]", input["paths"])
	}

	// item/completed clears cached paths so completed items neither leak nor pollute later requests.
	d.handleAppEvent(appserver.NotifyItemCompleted, &appserver.EventParams{
		ThreadID: threadID,
		Item: &appserver.EventItem{
			Type: "fileChange",
			ID:   "fc-1",
		},
	})
	_, err = d.handleApproval(
		callCtx,
		&appserver.ServerRequest{Method: appserver.RequestFileApproval},
		&appserver.ApprovalRequest{
			ThreadID: threadID,
			TurnID:   "turn-2",
			ItemID:   "fc-1",
		},
	)
	if err != nil {
		t.Fatalf("second handleApproval(fileChange) err: %v", err)
	}
	if len(captured) != 2 {
		t.Fatalf("captured %d interactions, want 2", len(captured))
	}
	card2 := captured[1]
	if card2["tool_name"] != "Edit" {
		t.Fatalf("second tool_name = %v, want Edit even without paths", card2["tool_name"])
	}
	if card2["tool_input"] != nil {
		t.Fatalf("second tool_input = %#v, want nil after item/completed cleared cached paths", card2["tool_input"])
	}
	if sum, _ := card2["summary"].(string); strings.Contains(sum, "internal/a.go") {
		t.Fatalf("second summary leaked stale path: %q", sum)
	}
}

func TestNodeUserInputRejectsDuplicateWordingAndIDsBeforeCreate(t *testing.T) {
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "traex-user-input-dup-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	createCalls := 0
	node := fakenode.Start(t, fakenode.Options{
		Dir: sockDir,
		OnRequest: func(method string, params json.RawMessage) (any, error) {
			if method != interactionCreateMethod {
				return nil, fmt.Errorf("unexpected method %s", method)
			}
			createCalls++
			return map[string]any{"answers": map[string]string{
				"Pick target?": "staging",
				"Pick region?": "us-west",
			}}, nil
		},
	})

	d, err := New(Config{
		Home:         home,
		SocketPath:   node.SocketPath,
		PollInterval: time.Hour,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	d.UseNodeApproval()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = d.Close()
	})
	if err := d.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 5*time.Second)
	defer readyCancel()
	if _, err := d.WaitReady(readyCtx); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	const (
		nodeSID  = "node-dup-user-input"
		threadID = "thread-dup-user-input"
	)
	d.identity.Bind(nodeSID, threadID, true, ownedStarted)
	st := d.stateFor(nodeSID)
	d.mu.Lock()
	st.AppThread = threadID
	st.CWD = "/work/repo"
	st.owned = true
	d.mu.Unlock()

	runCase := func(rawJSON string) string {
		t.Helper()
		raw := json.RawMessage(rawJSON)
		var parsed appserver.ApprovalRequest
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		parsed.Raw = raw
		callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
		defer callCancel()
		got, err := d.handleApproval(callCtx, &appserver.ServerRequest{
			Method: appserver.RequestUserInput,
			Params: raw,
		}, &parsed)
		if err != nil {
			t.Fatalf("handleApproval: %v", err)
		}
		return marshalJSONString(t, got)
	}

	// 1. Duplicate trimmed question wording must be rejected locally without calling interaction.create.
	gotDupText := runCase(`{
		"threadId":"thread-dup-user-input",
		"turnId":"turn-1",
		"itemId":"ask-dup-text",
		"questions":[
			{"id":"q1","question":"Pick target?","options":[{"label":"staging"}]},
			{"id":"q2","question":"  Pick target?  ","options":[{"label":"prod"}]}
		]
	}`)
	if gotDupText != `{"answers":{}}` {
		t.Fatalf("duplicate wording reply = %s, want empty answers", gotDupText)
	}
	if createCalls != 0 {
		t.Fatalf("duplicate wording invoked interaction.create %d times, want 0", createCalls)
	}

	// 2. Duplicate question IDs must also be rejected locally without calling interaction.create.
	gotDupID := runCase(`{
		"threadId":"thread-dup-user-input",
		"turnId":"turn-1",
		"itemId":"ask-dup-id",
		"questions":[
			{"id":"q1","question":"Pick target?","options":[{"label":"staging"}]},
			{"id":" q1 ","question":"Pick region?","options":[{"label":"us-west"}]}
		]
	}`)
	if gotDupID != `{"answers":{}}` {
		t.Fatalf("duplicate id reply = %s, want empty answers", gotDupID)
	}
	if createCalls != 0 {
		t.Fatalf("duplicate id invoked interaction.create %d times, want 0", createCalls)
	}

	// 3. Distinct wording and IDs still create a card and map answers.
	gotValid := runCase(`{
		"threadId":"thread-dup-user-input",
		"turnId":"turn-1",
		"itemId":"ask-valid",
		"questions":[
			{"id":"q1","question":"Pick target?","options":[{"label":"staging"}]},
			{"id":"q2","question":"Pick region?","options":[{"label":"us-west"}]}
		]
	}`)
	if createCalls != 1 {
		t.Fatalf("valid questions invoked interaction.create %d times, want 1", createCalls)
	}
	wantValid := `{"answers":{"q1":{"answers":["staging"]},"q2":{"answers":["us-west"]}}}`
	if gotValid != wantValid {
		t.Fatalf("valid reply = %s, want %s", gotValid, wantValid)
	}
}
