package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDurableReportDeadLettersPermanentRefusal(t *testing.T) {
	oldAlert := deadLetterAlertFunc
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })
	for _, when := range []string{"initial", "replay"} {
		t.Run(when, func(t *testing.T) {
			t.Setenv("PERSONA_HOME", t.TempDir())
			alerts := 0
			deadLetterAlertFunc = func(deadLetterAlert) (string, error) {
				alerts++
				return deadLetterNotifySent, nil
			}
			req := Request{Name: "report_to_supervisor", CodexThreadID: "thread", Args: json.RawMessage(`{"kind":"done","text":"Complete."}`)}
			rejected := proto.TextResult("invalid report", true)
			if when == "replay" {
				rejected.ErrorKind = proto.ToolErrorDeclined
			}
			refusal, _ := json.Marshal(rejected)
			var original Request
			calls := 0
			send := func(_ context.Context, raw any) ([]byte, error) {
				calls++
				if calls == 1 {
					original = raw.(Request)
				}
				if when == "replay" && calls <= 2 {
					res := proto.TextResult("try later", true)
					res.ErrorKind = proto.ToolErrorUnavailable
					if calls == 2 {
						res.ErrorKind = proto.ToolErrorRateLimited
					}
					return json.Marshal(res)
				}
				return refusal, nil
			}
			line, err := DurableReportCall(t.Context(), req, send)
			if err != nil {
				t.Fatalf("initial call: %s, %v", line, err)
			}
			if when == "initial" {
				var result proto.ToolResult
				if json.Unmarshal(line, &result) != nil || !result.IsError || len(result.Content) == 0 ||
					!strings.Contains(result.Content[0].Text, "NOT received by your supervisor") ||
					!strings.Contains(result.Content[0].Text, "invalid report") {
					t.Fatalf("dead-lettered result must be an explicit not-delivered error: %s", line)
				}
			}
			for range 3 {
				if err := ReplayReports(t.Context(), send); err != nil {
					t.Fatal(err)
				}
			}
			want := 1
			if when == "replay" {
				want = 3
			}
			if calls != want {
				t.Fatalf("delivery attempted %d times, want %d", calls, want)
			}
			dir := filepath.Join(ReportQueuePath(), "dead-letter")
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("dead-letter entries = %v, err = %v", entries, err)
			}
			info, err := entries[0].Info()
			if err != nil || !info.Mode().IsRegular() || osproc.PosixFileMode && info.Mode().Perm() != 0600 {
				t.Fatalf("dead-letter file is not private: %v, %v", info, err)
			}
			// A late response from another sender must not overwrite the winning reason.
			path := filepath.Join(ReportQueuePath(), entries[0].Name())
			if err := deadLetterReport(original, path, proto.TextResult("late refusal", true), false); err != nil || alerts != 1 {
				t.Fatalf("late refusal: alerts = %d, err = %v", alerts, err)
			}
			raw, err := os.ReadFile(filepath.Join(dir, entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			var stored Request
			if err := json.Unmarshal(raw, &stored); err != nil || !reflect.DeepEqual(stored, original) {
				t.Fatalf("original request changed: %s, %v", raw, err)
			}
			var record struct {
				Rejection map[string]any `json:"rejection"`
			}
			wantRejection := map[string]any{"is_error": true, "reason": "invalid report"}
			if rejected.ErrorKind != "" {
				wantRejection["error_kind"] = rejected.ErrorKind
			}
			if err := json.Unmarshal(raw, &record); err != nil || !reflect.DeepEqual(record.Rejection, wantRejection) {
				t.Fatalf("unexpected rejection: %s, %v", raw, err)
			}
		})
	}
}

func TestReplayReportsRedactsDeadLetterDiagnostics(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(deadLetterAlert) (string, error) { return deadLetterNotifySent, nil }
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })
	dir := ReportQueuePath()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// A spooled request from another version may have fields unknown to this node.
	const legacy = `{"kind":"cli.call","name":"report_to_supervisor","args":{"text":"original"},"extra":9007199254740993}`
	if err := os.WriteFile(filepath.Join(dir, "old.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	err := ReplayReports(t.Context(), func(context.Context, any) ([]byte, error) {
		res := proto.ErrorResult(proto.ToolErrorDeclined, "invalid report: https://example.test/?token=hidden-url\n"+
			"Authorization: Bearer hidden-auth\napi_key=hidden-key\n"+strings.Repeat("\u20ac", 1800), 0)
		res.SourceDeviceName = "hidden-device"
		res.Content = append(res.Content, proto.Content{Type: "image", Data: "hidden-data"})
		return json.Marshal(res)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "dead-letter", "old.json"), deadLetterLedgerPath()} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(raw, []byte("invalid report")) || bytes.Contains(raw, []byte("hidden-")) ||
			bytes.Contains(raw, []byte("example.test")) || bytes.Contains(raw, []byte("http_status")) {
			t.Fatalf("missing refusal or unsafe metadata in %s", path)
		}
		if filepath.Ext(path) == ".json" {
			var record struct {
				Extra     int64
				Rejection struct{ Reason string }
			}
			if err := json.Unmarshal(raw, &record); err != nil || record.Extra != 9007199254740993 ||
				len(record.Rejection.Reason) > 4096 || strings.ContainsRune(record.Rejection.Reason, '\ufffd') {
				t.Fatalf("bad legacy field or clipped diagnostic: %v", err)
			}
		}
	}
}

func TestDurableReportRecoversAcrossRestart(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	req := Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: "thread", Args: json.RawMessage(`{"kind":"done","text":"Investigation ready; awaiting supervisor."}`)}
	var original Request
	line, err := DurableReportCall(t.Context(), req, func(_ context.Context, r any) ([]byte, error) { original = r.(Request); return nil, ErrNoNode })
	if err != nil {
		t.Fatal(err)
	}
	var queued proto.ToolResult
	if json.Unmarshal(line, &queued) != nil || queued.IsError {
		t.Fatalf("not queued: %s", line)
	}
	entries, err := os.ReadDir(ReportQueuePath())
	if err != nil || len(entries) != 1 {
		t.Fatalf("queue: %v %v", entries, err)
	}
	st, err := entries[0].Info()
	if err != nil || !st.Mode().IsRegular() || osproc.PosixFileMode && st.Mode().Perm() != 0600 {
		t.Fatal("report is not private")
	}
	// Transient failures leave the on-disk record intact, without an attempt limit.
	for range 6 {
		if err := ReplayReports(t.Context(), func(context.Context, any) ([]byte, error) { return nil, errors.New("hub unavailable") }); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	deliver := func(_ context.Context, raw any) ([]byte, error) {
		r := raw.(Request)
		calls++
		if string(r.Args) != string(original.Args) || r.CodexThreadID != "thread" || r.SessionID != "" {
			t.Fatalf("binding or receipt changed: %+v", r)
		}
		return json.Marshal(proto.TextResult("Delivered", false))
	}
	if err := ReplayReports(t.Context(), deliver); err != nil {
		t.Fatal(err)
	}
	if err := ReplayReports(t.Context(), deliver); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("replayed %d times", calls)
	}
	entries, _ = os.ReadDir(ReportQueuePath())
	if len(entries) != 0 {
		t.Fatal("acknowledged report retained")
	}
}

func TestReplayReportsUsesReportedAtOrder(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	dir := ReportQueuePath()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Reverse lexical order: random UUID filenames must not determine hub admission order.
	for _, item := range []struct {
		file, text, at string
	}{
		{"001-newest.json", "newest", "2026-12-07T12:03:00Z"},
		{"002-middle.json", "middle", "2026-12-07T12:02:00Z"},
		{"003-oldest.json", "oldest", "2026-12-07T12:01:00Z"},
	} {
		args, _ := json.Marshal(map[string]string{"kind": "progress", "text": item.text, "reported_at": item.at})
		raw, _ := json.Marshal(Request{Kind: "cli.call", Name: "report_to_supervisor", Args: args})
		if err := os.WriteFile(filepath.Join(dir, item.file), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	err := ReplayReports(t.Context(), func(_ context.Context, raw any) ([]byte, error) {
		req := raw.(Request)
		var args struct{ Text string }
		if err := json.Unmarshal(req.Args, &args); err != nil {
			return nil, err
		}
		got = append(got, args.Text)
		return json.Marshal(proto.TextResult("Delivered", false))
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"oldest", "middle", "newest"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replay order = %v, want %v", got, want)
	}
}

func TestDurableReportDoesNotQueueOtherToolsOrClaimedSessions(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	for _, req := range []Request{
		{Name: "agent_send", CodexThreadID: "thread"},
		{Name: "report_to_supervisor", SessionID: "claimed"},
		{Name: "report_to_supervisor", Assistant: true, CodexThreadID: "thread"},
		{Name: "report_to_supervisor", MCPScope: MCPScopeDesktop, Pane: "w0:p1"},
	} {
		_, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return nil, ErrNoNode })
		if !errors.Is(err, ErrNoNode) {
			t.Fatal("unscoped call queued")
		}
	}
	if _, err := os.Stat(ReportQueuePath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected queue: %v", err)
	}
}

func TestDurableReportQueuesAgyAgentScope(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	req := Request{
		Kind:     "mcp.call",
		Name:     "report_to_supervisor",
		Pane:     "w0:p1",
		MCPScope: MCPScopeAgyAgent,
		Args:     json.RawMessage(`{"kind":"done","text":"Complete."}`),
	}
	line, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return nil, ErrNoNode })
	if err != nil {
		t.Fatalf("DurableReportCall: %v", err)
	}
	var queued proto.ToolResult
	if json.Unmarshal(line, &queued) != nil || queued.IsError {
		t.Fatalf("expected queued ack for agy-agent scope, got: %s", line)
	}
	entries, err := os.ReadDir(ReportQueuePath())
	if err != nil || len(entries) != 1 {
		t.Fatalf("queue entries = %v, err = %v", entries, err)
	}
}

func TestReportCallerLineageRejectsRecycledProcess(t *testing.T) {
	req := Request{Input: json.RawMessage(`[{"pid":2,"start":"linux:0"}]`)}
	if got := ReportCallerLineage(req); len(got) != 0 {
		t.Fatalf("recycled process accepted: %v", got)
	}
}

func TestReadOnlyWorkerReportHandoff(t *testing.T) {
	if os.Geteuid() == 0 || runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires Unix directory permissions")
	}
	t.Setenv("PERSONA_HOME", t.TempDir())
	if err := os.Mkdir(ReportQueuePath(), 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ReportQueuePath(), 0700) })
	req := Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: "thread",
		Args: json.RawMessage(`{"kind":"done","text":"Complete"}`)}
	calls := 0
	line, err := DurableReportCall(t.Context(), req, func(_ context.Context, raw any) ([]byte, error) {
		calls++
		in := raw.(Request)
		if in.Kind != "report.submit" || in.CodexThreadID != req.CodexThreadID || in.SessionID != "" || len(in.Input) != 0 || string(in.Args) != string(req.Args) {
			t.Fatal("unexpected report handoff")
		}
		return json.Marshal(proto.TextResult("Recorded", false))
	})
	if err != nil || calls != 1 || !bytes.Contains(line, []byte("Recorded")) {
		t.Fatalf("report was not handed off: calls=%d, err=%v", calls, err)
	}
	for cause, outcome := range map[error]string{ErrNoNode: "not queued", io.EOF: "unconfirmed"} {
		line, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) {
			return nil, cause
		})
		var res proto.ToolResult
		if err != nil || json.Unmarshal(line, &res) != nil || !res.IsError || len(res.Content) == 0 ||
			!strings.Contains(res.Content[0].Text, outcome) {
			t.Fatalf("wrong outcome for %v: %s, %v", cause, line, err)
		}
	}
}

func TestReadonlyStopUnsupportedMatchesLegacyManagerErrors(t *testing.T) {
	if !ReadonlyStopUnsupported(ReadonlyStopReport, &rpc.Error{Code: "method_not_found"}) {
		t.Fatal("expected method_not_found to match")
	}
	if !ReadonlyStopUnsupported(ReadonlyStopReport, &rpc.Error{Code: "unknown_method"}) {
		t.Fatal("expected unknown_method to match")
	}
	if !ReadonlyStopUnsupported(ReadonlyStopReport, &rpc.Error{Message: "unknown method agent.readonly_stop"}) {
		t.Fatal("expected unknown method message to match")
	}
	if ReadonlyStopUnsupported(BoundReport, &rpc.Error{Code: "method_not_found"}) {
		t.Fatal("ordinary BoundReport must not match ReadonlyStopUnsupported")
	}
}

func TestReplayReportsAdmitsReadonlyStopReport(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	req := Request{
		Kind:      ReadonlyStopReport,
		Name:      "report_to_supervisor",
		SessionID: "sess-1",
		Args:      json.RawMessage(`{"readonly_tool":"PowerShell","readonly_reason":"write_denied","report_id":"11111111-1111-4111-8111-111111111111","report_todo_id":"todo_1"}`),
	}
	// First send fails transiently so the record stays in the outbox.
	res := DeliverBoundReport(context.Background(), req, func(context.Context, any) ([]byte, error) {
		return nil, errors.New("temporary offline")
	})
	if res.IsError {
		t.Fatalf("expected queued delivery result, got error %+v", res)
	}
	replayed := 0
	err := ReplayReports(context.Background(), func(_ context.Context, raw any) ([]byte, error) {
		got := raw.(Request)
		if got.Kind != ReadonlyStopReport {
			t.Fatalf("unexpected replayed kind %q", got.Kind)
		}
		replayed++
		return json.Marshal(proto.TextResult("delivered", false))
	})
	if err != nil {
		t.Fatal(err)
	}
	if replayed != 1 {
		t.Fatalf("replayed = %d, want 1", replayed)
	}
}

func TestReadOnlyStorageHandoffPreservesOpIDAndRejectsNonReadOnlyErrors(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	oldStore := storeReportFunc
	t.Cleanup(func() { storeReportFunc = oldStore })

	const explicitOpID = "11111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		name      string
		storeErr  error
		kind      string
		opID      string
		wantSend  bool
		wantOpID  string
		wantError bool
	}{
		{
			name:     "permission denied cli.call preserves explicit op_id",
			storeErr: &os.PathError{Op: "open", Path: `C:\Users\example\.persona\report-outbox\.pending-1`, Err: os.ErrPermission},
			kind:     "cli.call",
			opID:     explicitOpID,
			wantSend: true,
			wantOpID: explicitOpID,
		},
		{
			name:     "permission denied mcp.call generates fresh op_id when invalid",
			storeErr: os.ErrPermission,
			kind:     "mcp.call",
			opID:     `..\escape`,
			wantSend: true,
		},
		{
			name:     "erofs cli.call hands off",
			storeErr: syscall.EROFS,
			kind:     "cli.call",
			wantSend: true,
		},
		{
			name:      "non-readonly storage error refuses without send",
			storeErr:  errors.New("no space left on device"),
			kind:      "cli.call",
			wantSend:  false,
			wantError: true,
		},
		{
			name:      "non-cli non-mcp kind refuses without send",
			storeErr:  os.ErrPermission,
			kind:      BoundReport,
			wantSend:  false,
			wantError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeReportFunc = func(Request) (string, error) { return "", tc.storeErr }
			req := Request{
				Kind:          tc.kind,
				Name:          "report_to_supervisor",
				CodexThreadID: "10000000-0000-0000-0000-000000000001",
				Pane:          "w1:p1",
				OpID:          tc.opID,
				Args:          json.RawMessage(`{"kind":"done","text":"Audit finished"}`),
			}
			calls := 0
			var sent Request
			line, err := DurableReportCall(t.Context(), req, func(_ context.Context, raw any) ([]byte, error) {
				calls++
				sent = raw.(Request)
				return json.Marshal(proto.TextResult("Recorded", false))
			})
			if err != nil {
				t.Fatalf("DurableReportCall: %v", err)
			}
			var res proto.ToolResult
			if json.Unmarshal(line, &res) != nil {
				t.Fatalf("invalid ToolResult JSON: %s", line)
			}
			if !tc.wantSend {
				if calls != 0 || !res.IsError || !strings.Contains(res.Content[0].Text, "Could not save this report locally") {
					t.Fatalf("unexpected non-handoff outcome: calls=%d res=%+v", calls, res)
				}
				return
			}
			if calls != 1 || res.IsError {
				t.Fatalf("expected single successful handoff, calls=%d res=%+v", calls, res)
			}
			if sent.Kind != ReportSubmit || sent.Name != "report_to_supervisor" || sent.CodexThreadID != req.CodexThreadID || sent.Pane != req.Pane || sent.SessionID != "" || len(sent.Input) != 0 {
				t.Fatalf("unexpected handoff envelope: %+v", sent)
			}
			if string(sent.Args) != string(req.Args) {
				t.Fatalf("handoff mutated caller args: got %s want %s", sent.Args, req.Args)
			}
			if tc.wantOpID != "" && sent.OpID != tc.wantOpID {
				t.Fatalf("op_id = %q, want %q", sent.OpID, tc.wantOpID)
			}
			if len(sent.OpID) != 36 || !ValidSessionID(sent.OpID) {
				t.Fatalf("invalid handoff op_id: %q", sent.OpID)
			}
		})
	}
}

func TestReadonlyToolRequestValidationAndRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		kind, name string
		want       bool
	}{
		{"cli.call", "report_to_supervisor", true},
		{"cli.call", "a2a_report", true},
		{"cli.call", "a2a_get", true},
		{"cli.call", "a2a_read", true},
		{"cli.call", "a2a_sessions", true},
		{"cli.call", "expand_event", true},
		{"cli.call", "todo_repositories_get", true},
		{"cli.call", "task_spawn", true},
		{"cli.call", "todo_decisions", true},
		{"cli.call", "todo_decision_add", true},
		{ReportSubmit, "report_to_supervisor", true},
		{ReportSubmit, "a2a_report", false},
		{ReportSubmit, "task_spawn", false},
		{ReportSubmit, "todo_decisions", false},
		{ReportSubmit, "agent_start", false},
		{"cli.call", "a2a_send", false},
		{"cli.call", "agent_start", false},
		{"mcp.call", "report_to_supervisor", false},
		{"ping", "", false},
	} {
		if got := ReadonlyToolAllowed(tc.kind, tc.name); got != tc.want {
			t.Fatalf("ReadonlyToolAllowed(%q, %q) = %v, want %v", tc.kind, tc.name, got, tc.want)
		}
		if got := ReadonlyToolRetryableRequest(Request{Kind: tc.kind, Name: tc.name}); got != tc.want {
			t.Fatalf("ReadonlyToolRetryableRequest(%q, %q) = %v, want %v", tc.kind, tc.name, got, tc.want)
		}
	}

	valid := Request{Kind: ReportSubmit, Name: "report_to_supervisor", CodexThreadID: "10000000-0000-0000-0000-000000000001", OpID: "11111111-1111-4111-8111-111111111111"}
	if !ValidReportSubmitRequest(valid) {
		t.Fatal("valid ReportSubmit rejected")
	}
	for name, mut := range map[string]func(*Request){
		"wrong kind":            func(r *Request) { r.Kind = "cli.call" },
		"wrong tool":            func(r *Request) { r.Name = "task_spawn" },
		"assistant":             func(r *Request) { r.Assistant = true },
		"guest":                 func(r *Request) { r.Guest = true },
		"tool_set":              func(r *Request) { r.ToolSet = "supervise" },
		"mcp_scope":             func(r *Request) { r.MCPScope = MCPScopeDesktop },
		"a2a_token":             func(r *Request) { r.A2AToken = "tok" },
		"readonly_report_token": func(r *Request) { r.ReadonlyReportToken = "tok" },
		"session_id":            func(r *Request) { r.SessionID = "forged" },
	} {
		bad := valid
		mut(&bad)
		if ValidReportSubmitRequest(bad) {
			t.Fatalf("ValidReportSubmitRequest accepted %s: %+v", name, bad)
		}
	}
}

func TestServeReadonlyToolConnReportSubmitRetryAndDedup(t *testing.T) {
	hostHome := t.TempDir()
	t.Setenv("PERSONA_HOME", hostHome)
	const (
		workerSession = "c0de-10000000000000000000000000000001"
		workerThread  = "10000000-0000-0000-0000-000000000001"
		workerTodo    = "todo_win_readonly_1"
		machineID     = "win-box"
		launchKey     = "test-launch-key-material"
	)

	var (
		mu              sync.Mutex
		hubOffline      bool
		hubRefuse       bool
		hubAttempts     int
		uniqueDelivered int
		receipts        = map[string]string{}
	)
	forward := func(_ context.Context, raw any) ([]byte, error) {
		r := raw.(Request)
		expected, err := BoundReportTag(r, machineID, launchKey)
		if err != nil {
			return nil, err
		}
		if !VerifyBoundReportTag(r.Input, expected) {
			return json.Marshal(ReportRefused())
		}
		var args struct {
			ReportID string `json:"report_id"`
			TodoID   string `json:"report_todo_id"`
			Text     string `json:"text"`
		}
		if err := json.Unmarshal(r.Args, &args); err != nil || args.ReportID == "" || args.TodoID != workerTodo {
			return json.Marshal(ReportRefused())
		}
		mu.Lock()
		defer mu.Unlock()
		hubAttempts++
		if hubRefuse {
			return json.Marshal(proto.ErrorResult(proto.ToolErrorDeclined, "task already closed", 0))
		}
		if hubOffline {
			return nil, io.ErrUnexpectedEOF
		}
		if prev, dup := receipts[args.ReportID]; dup {
			return json.Marshal(proto.TextResult(prev, false))
		}
		uniqueDelivered++
		ack := "Sent to your supervisor."
		receipts[args.ReportID] = ack
		return json.Marshal(proto.TextResult(ack, false))
	}

	accept := func(ctx context.Context, session, pane, thread, op string, args json.RawMessage) proto.ToolResult {
		boundArgs := BoundReportArgs(args, op, workerTodo, time.Now())
		r := Request{Kind: BoundReport, Name: "report_to_supervisor", SessionID: session, Pane: pane, CodexThreadID: thread, Args: boundArgs}
		tag, err := BoundReportTag(r, machineID, launchKey)
		if err != nil {
			return ReportStorageFailure()
		}
		r.Input, _ = json.Marshal(tag)
		// Host process always writes with its own real storeReport, never the sandbox's denied path.
		return DeliverBoundReport(ctx, r, forward)
	}

	dialReadonlyHost := func(peerPID int, peerErr error) Dialer {
		return func(ctx context.Context, req any) ([]byte, error) {
			server, client := net.Pipe()
			defer client.Close()
			go ServeReadonlyToolConn(
				ctx,
				server,
				func(p string) string { return p },
				func(net.Conn) (int, error) { return peerPID, peerErr },
				func(pid int, r Request) (string, string, string) {
					if pid == 4242 && r.CodexThreadID == workerThread {
						return workerSession, "", workerThread
					}
					return "", "", ""
				},
				accept,
				func(context.Context, net.Conn, Request) proto.ToolResult {
					return proto.TextResult("cli-ok", false)
				},
			)
			b, err := json.Marshal(req)
			if err != nil {
				return nil, err
			}
			if _, err := client.Write(append(b, '\n')); err != nil {
				return nil, err
			}
			line, err := io.ReadAll(client)
			return bytes.TrimSpace(line), err
		}
	}

	// Simulate sandbox child that cannot write to ReportQueuePath() directly.
	oldStore := storeReportFunc
	t.Cleanup(func() { storeReportFunc = oldStore })
	sandboxStoreDenied := func(Request) (string, error) {
		return "", &os.PathError{Op: "open", Path: `C:\Users\example\.persona\report-outbox\.pending-1`, Err: os.ErrPermission}
	}

	// 1. Normal reporting while hub is online: host queues, delivers, cleans outbox.
	storeReportFunc = sandboxStoreDenied
	req1 := Request{
		Kind:          "cli.call",
		Name:          "report_to_supervisor",
		CodexThreadID: workerThread,
		OpID:          "22222222-2222-4222-8222-222222222222",
		Args:          json.RawMessage(`{"kind":"progress","text":"First report"}`),
	}
	line, err := DurableReportCall(t.Context(), req1, dialReadonlyHost(4242, nil))
	if err != nil || !reportAcknowledged(line, nil) {
		t.Fatalf("normal readonly report failed: line=%s err=%v", line, err)
	}
	entries, err := os.ReadDir(ReportQueuePath())
	if err != nil || len(entries) != 0 {
		t.Fatalf("expected empty outbox after online ack, got %v err=%v", entries, err)
	}

	// 2. Transient hub failure: host persists BoundReport, returns queued ack, ReplayReports retries and delivers once.
	mu.Lock()
	hubOffline = true
	mu.Unlock()
	const retryOpID = "33333333-3333-4333-8333-333333333333"
	req2 := Request{
		Kind:          "cli.call",
		Name:          "report_to_supervisor",
		CodexThreadID: workerThread,
		OpID:          retryOpID,
		Args:          json.RawMessage(`{"kind":"done","text":"Final report"}`),
	}
	line, err = DurableReportCall(t.Context(), req2, dialReadonlyHost(4242, nil))
	if err != nil || !bytes.Contains(line, []byte("local delivery queue")) {
		t.Fatalf("expected queued ack on hub offline, got line=%s err=%v", line, err)
	}
	entries, err = os.ReadDir(ReportQueuePath())
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 queued BoundReport on host outbox, got %v err=%v", entries, err)
	}
	// Replay while still offline keeps the record queued.
	if err := ReplayReports(t.Context(), forward); err != nil {
		t.Fatalf("offline ReplayReports: %v", err)
	}
	entries, _ = os.ReadDir(ReportQueuePath())
	if len(entries) != 1 {
		t.Fatalf("record lost during offline replay: %v", entries)
	}

	// Hub comes back online: ReplayReports delivers once and removes file; second replay is a no-op.
	mu.Lock()
	hubOffline = false
	mu.Unlock()
	if err := ReplayReports(t.Context(), forward); err != nil {
		t.Fatalf("online ReplayReports: %v", err)
	}
	if err := ReplayReports(t.Context(), forward); err != nil {
		t.Fatalf("second online ReplayReports: %v", err)
	}
	entries, _ = os.ReadDir(ReportQueuePath())
	if len(entries) != 0 {
		t.Fatalf("acknowledged BoundReport not removed: %v", entries)
	}

	// 3. Duplicate submission with the same OpID (e.g. client retried after lost IPC ack) deduplicates via report_id.
	line, err = DurableReportCall(t.Context(), req2, dialReadonlyHost(4242, nil))
	if err != nil || !reportAcknowledged(line, nil) {
		t.Fatalf("duplicate op_id resubmit failed: line=%s err=%v", line, err)
	}
	mu.Lock()
	gotDelivered := uniqueDelivered
	mu.Unlock()
	if gotDelivered != 2 {
		t.Fatalf("uniqueDelivered = %d, want 2 (req1 once + req2 once)", gotDelivered)
	}

	// 4. Permanent refusal moves BoundReport to dead-letter and stops retrying.
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(deadLetterAlert) (string, error) { return deadLetterNotifySent, nil }
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })
	mu.Lock()
	hubRefuse = true
	beforeRefuse := hubAttempts
	mu.Unlock()
	req3 := Request{
		Kind:          "cli.call",
		Name:          "report_to_supervisor",
		CodexThreadID: workerThread,
		OpID:          "44444444-4444-4444-8444-444444444444",
		Args:          json.RawMessage(`{"kind":"done","text":"Late report"}`),
	}
	line, err = DurableReportCall(t.Context(), req3, dialReadonlyHost(4242, nil))
	var refused proto.ToolResult
	if err != nil || json.Unmarshal(line, &refused) != nil || !refused.IsError || !strings.Contains(refused.Content[0].Text, "NOT received by your supervisor") {
		t.Fatalf("expected explicit dead-letter refusal, got line=%s err=%v", line, err)
	}
	if err := ReplayReports(t.Context(), forward); err != nil {
		t.Fatalf("ReplayReports after dead-letter: %v", err)
	}
	mu.Lock()
	afterRefuse := hubAttempts
	hubRefuse = false
	mu.Unlock()
	if afterRefuse != beforeRefuse+1 {
		t.Fatalf("dead-lettered report was retried: before=%d after=%d", beforeRefuse, afterRefuse)
	}
	dlEntries, err := os.ReadDir(filepath.Join(ReportQueuePath(), "dead-letter"))
	if err != nil || len(dlEntries) != 1 {
		t.Fatalf("expected 1 dead-letter entry, got %v err=%v", dlEntries, err)
	}

	// 5. Security boundaries on ServeReadonlyToolConn: forged fields, unknown peer, disallowed tools all denied.
	for _, bad := range []struct {
		name    string
		req     Request
		peerPID int
		peerErr error
	}{
		{"forged session_id", Request{Kind: ReportSubmit, Name: "report_to_supervisor", CodexThreadID: workerThread, SessionID: "forged"}, 4242, nil},
		{"forged assistant", Request{Kind: ReportSubmit, Name: "report_to_supervisor", CodexThreadID: workerThread, Assistant: true}, 4242, nil},
		{"wrong tool on report.submit", Request{Kind: ReportSubmit, Name: "task_spawn", CodexThreadID: workerThread}, 4242, nil},
		{"disallowed cli tool", Request{Kind: "cli.call", Name: "agent_start", CodexThreadID: workerThread}, 4242, nil},
		{"unknown peer pid", Request{Kind: ReportSubmit, Name: "report_to_supervisor", CodexThreadID: workerThread}, 9999, nil},
		{"peer pid error", Request{Kind: ReportSubmit, Name: "report_to_supervisor", CodexThreadID: workerThread}, 0, errors.New("no peer")},
	} {
		t.Run(bad.name, func(t *testing.T) {
			out, err := dialReadonlyHost(bad.peerPID, bad.peerErr)(t.Context(), bad.req)
			var res proto.ToolResult
			if err != nil || json.Unmarshal(out, &res) != nil || !res.IsError {
				t.Fatalf("expected refusal for %s, got out=%s err=%v", bad.name, out, err)
			}
		})
	}
}

func TestReportQueuePathAndBoundReportArgsCrossPlatformBoundaries(t *testing.T) {
	home := filepath.Join(t.TempDir(), "persona-home")
	t.Setenv("PERSONA_HOME", home)
	if got, want := ReportQueuePath(), filepath.Join(home, "report-outbox"); got != want {
		t.Fatalf("ReportQueuePath() = %q, want %q", got, want)
	}

	// Windows-style drive path in PERSONA_HOME must stay clean when joined (no panic or double separators).
	winHome := `C:\Users\example\.persona`
	t.Setenv("PERSONA_HOME", winHome)
	gotWin := ReportQueuePath()
	if !strings.HasSuffix(gotWin, "report-outbox") || !strings.Contains(gotWin, "example") {
		t.Fatalf("unexpected Windows-style ReportQueuePath(): %q", gotWin)
	}

	// BoundReportArgs strips caller-forged receipt fields and replaces path-traversal op IDs.
	raw := BoundReportArgs(
		json.RawMessage(`{"kind":"done","text":"ok","report_id":"forged","REPORT_TODO_ID":"other","reported_at":"2000-01-01T00:00:00Z"}`),
		`..\..\evil`,
		"todo_real",
		time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
	)
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal BoundReportArgs: %v", err)
	}
	rid, _ := fields["report_id"].(string)
	if len(rid) != 36 || !ValidSessionID(rid) || strings.ContainsAny(rid, `/\`) {
		t.Fatalf("BoundReportArgs kept unsafe report_id: %q", rid)
	}
	if fields["report_todo_id"] != "todo_real" {
		t.Fatalf("report_todo_id = %v, want todo_real", fields["report_todo_id"])
	}
	if _, leaked := fields["REPORT_TODO_ID"]; leaked {
		t.Fatalf("case-variant REPORT_TODO_ID was not stripped: %+v", fields)
	}
}
