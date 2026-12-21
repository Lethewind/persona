package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDurableReportDeadLettersPermanentRefusal(t *testing.T) {
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(deadLetterAlert) (string, error) { return deadLetterNotifySent, nil }
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })
	for _, when := range []string{"initial", "replay"} {
		t.Run(when, func(t *testing.T) {
			t.Setenv("PERSONA_HOME", t.TempDir())
			req := Request{Name: "report_to_supervisor", CodexThreadID: "thread", Args: json.RawMessage(`{"kind":"done","text":"Complete."}`)}
			refusal, _ := json.Marshal(proto.TextResult("invalid report", true))
			calls := 0
			send := func(context.Context, any) ([]byte, error) {
				calls++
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
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("dead-letter file is not private: %v, %v", info, err)
			}
		})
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
	st, _ := os.Stat(ReportQueuePath() + "/" + entries[0].Name())
	if st.Mode().Perm() != 0600 {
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
