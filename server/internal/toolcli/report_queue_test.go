package toolcli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestToolCLIQueuesReportWhenNodeIsDown(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("CODEX_THREAD_ID", "worker-thread")
	old := dial
	dial = func(context.Context, any) ([]byte, error) { return nil, nodeclient.ErrNoNode }
	t.Cleanup(func() { dial = old })
	var stdout, stderr bytes.Buffer
	code := Main(t.Context(), []string{"report_to_supervisor", `{"kind":"done","text":"Investigation ready"}`}, strings.NewReader(""), &stdout, &stderr)
	if code != exitOK || !strings.Contains(stdout.String(), "not reached the supervisor yet") {
		t.Fatalf("exit %d: %s %s", code, &stdout, &stderr)
	}
	files, err := os.ReadDir(nodeclient.ReportQueuePath())
	if err != nil || len(files) != 1 {
		t.Fatalf("missing durable report: %v %v", files, err)
	}
}

func readOnlyReportHome(t *testing.T) {
	t.Helper()
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("CODEX_THREAD_ID", "10000000-0000-0000-0000-000000000001")
	makeReadOnlyOutbox(t, nodeclient.ReportQueuePath())
}

func TestToolCLIReadOnlyOutboxHandsOffReportSubmit(t *testing.T) {
	readOnlyReportHome(t)

	old := dial
	t.Cleanup(func() { dial = old })

	var got nodeclient.Request
	dial = func(_ context.Context, raw any) ([]byte, error) {
		got = raw.(nodeclient.Request)
		return json.Marshal(proto.TextResult("Report saved in the local delivery queue. Delivery is unconfirmed. The node will retry with the same report ID.", false))
	}
	var stdout, stderr bytes.Buffer
	code := Main(t.Context(), []string{"report_to_supervisor", `{"kind":"done","text":"Read-only audit complete"}`}, strings.NewReader(""), &stdout, &stderr)
	if code != exitOK || !strings.Contains(stdout.String(), "local delivery queue") {
		t.Fatalf("exit %d: stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
	if got.Kind != nodeclient.ReportSubmit || got.Name != "report_to_supervisor" || got.CodexThreadID != "10000000-0000-0000-0000-000000000001" || len(got.OpID) != 36 {
		t.Fatalf("unexpected report.submit request: %+v", got)
	}
	// Directory permissions must remain strictly read-only.
	if f, err := os.CreateTemp(nodeclient.ReportQueuePath(), ".probe-"); err == nil {
		f.Close()
		t.Fatal("sandbox can write to report-outbox after handoff")
	} else if !os.IsPermission(err) {
		t.Fatalf("expected permission denial, got %v", err)
	}

	// When the local node is unreachable, exit unavailable and never claim queued.
	dial = func(context.Context, any) ([]byte, error) { return nil, nodeclient.ErrNoNode }
	stdout.Reset()
	stderr.Reset()
	code = Main(t.Context(), []string{"report_to_supervisor", `{"kind":"done","text":"Read-only audit complete"}`}, strings.NewReader(""), &stdout, &stderr)
	if code != exitUnavailable || !strings.Contains(stderr.String(), "not queued or sent") {
		t.Fatalf("expected exitUnavailable on ErrNoNode, got code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestToolCLIReportLostSubmitReply(t *testing.T) {
	readOnlyReportHome(t)
	sandbox, host := os.Getenv("PERSONA_HOME"), t.TempDir()
	old := dial
	t.Cleanup(func() { dial = old })

	// Use the manager's receipt protocol. Only the storage and the downstream effect are fakes.
	var receipts platformtest.MemStore
	effects := 0
	receive := func(ctx context.Context, raw any) ([]byte, error) {
		r := raw.(nodeclient.Request)
		var a struct {
			ID   string    `json:"report_id"`
			Todo string    `json:"report_todo_id"`
			At   time.Time `json:"reported_at"`
		}
		if err := json.Unmarshal(r.Args, &a); err != nil {
			t.Fatal(err)
		}
		_, answer, finish, err := supervisequeue.BeginReport(ctx, &receipts, "todo", "machine", r.SessionID, a.ID, a.Todo, a.At, time.Time{})
		if finish != nil {
			effects++
			answer = "Recorded"
			finish(&answer, &err)
		}
		if err != nil {
			t.Fatal(err)
		}
		return json.Marshal(proto.TextResult(answer, false))
	}

	var ops []string
	dial = func(ctx context.Context, raw any) ([]byte, error) {
		req := raw.(nodeclient.Request)
		if !nodeclient.ValidReportSubmitRequest(req) {
			t.Fatalf("expected report.submit, got %+v", req)
		}
		ops = append(ops, req.OpID)
		t.Setenv("PERSONA_HOME", host)
		defer t.Setenv("PERSONA_HOME", sandbox)
		bound := nodeclient.Request{Kind: nodeclient.BoundReport, Name: req.Name, SessionID: "worker",
			Args: nodeclient.BoundReportArgs(req.Args, req.OpID, "todo", time.Now())}
		if len(ops) == 1 {
			// The first request is durable before the IPC reply is lost.
			res := nodeclient.DeliverBoundReport(ctx, bound, func(context.Context, any) ([]byte, error) {
				return nil, nodeclient.ErrNoNode
			})
			files, err := os.ReadDir(nodeclient.ReportQueuePath())
			if err != nil || len(files) != 1 || res.IsError {
				t.Fatalf("host failed to queue: %v %v %v", files, err, res)
			}
			return nil, io.EOF
		}
		return json.Marshal(nodeclient.DeliverBoundReport(ctx, bound, receive))
	}

	const tool, payload = "report_to_supervisor", `{"kind":"progress","text":"Audit complete"}`
	code, out, stderr := runMain(tool, payload)
	var failure struct {
		OpID  string `json:"op_id"`
		Error string `json:"error"`
	}
	if code != exitUnavailable || out != "" || json.Unmarshal([]byte(stderr), &failure) != nil ||
		len(ops) != 1 || failure.OpID == "" || failure.OpID != ops[0] || !strings.Contains(failure.Error, "--op-id "+failure.OpID) {
		t.Fatalf("missing retry identity after lost reply: exit %d, %q %q", code, out, stderr)
	}
	t.Setenv("PERSONA_HOME", host)
	if err := nodeclient.ReplayReports(t.Context(), receive); err != nil || effects != 1 {
		t.Fatalf("host replay: effects=%d err=%v", effects, err)
	}
	t.Setenv("PERSONA_HOME", sandbox)
	code, out, stderr = runMain(tool, "--op-id", failure.OpID, payload)
	if code != exitOK || out != "Recorded\n" || len(ops) != 2 || ops[1] != ops[0] || effects != 1 {
		t.Fatalf("retry: exit %d, %q %q ops=%v effects=%d", code, out, stderr, ops, effects)
	}
	// A fresh report with identical content is a new operation.
	code, out, stderr = runMain(tool, payload)
	if code != exitOK || len(ops) != 3 || ops[2] == ops[0] || effects != 2 {
		t.Fatalf("new report: exit %d, %q %q ops=%v effects=%d", code, out, stderr, ops, effects)
	}
}

func TestToolCLIReportOpIDBoundaries(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	t.Setenv("CODEX_THREAD_ID", "worker-thread")
	const id = "10000000-0000-4000-8000-000000000001"
	const payload = `{"kind":"progress","text":"Audit complete"}`
	old := dial
	t.Cleanup(func() { dial = old })
	var sent []nodeclient.Request
	dial = func(_ context.Context, raw any) ([]byte, error) {
		sent = append(sent, raw.(nodeclient.Request))
		return nil, nodeclient.ErrNoNode
	}
	for _, bad := range []string{"", `..\escape`, `C:\outbox\item`, "../item", strings.Repeat("-", 36)} {
		if code, _, _ := runMain("report_to_supervisor", "--op-id", bad, payload); code != exitUsage || len(sent) != 0 {
			t.Fatalf("accepted malformed operation ID %q", bad)
		}
	}
	for range 2 {
		code, _, stderr := runMain("report_to_supervisor", "--op-id", id, payload)
		if code != exitOK {
			t.Fatalf("exit %d: %s", code, stderr)
		}
	}
	files, err := os.ReadDir(nodeclient.ReportQueuePath())
	if err != nil || len(files) != 2 || len(sent) != 2 {
		t.Fatalf("a caller-selected ID must never overwrite a queued file: %v %v", files, err)
	}
	for _, r := range sent {
		if r.OpID != id || !bytes.Contains(r.Args, []byte(`"report_id":"`+id+`"`)) {
			t.Fatalf("lost operation ID on writable path: %+v", r)
		}
	}
}
