package nodeclient

import (
	"bufio"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ReportQueuePath is the node-local transport spool, not authoritative task state.
func ReportQueuePath() string { return filepath.Join(identity.HomeDir(), "report-outbox") }

// ReportSubmit is a local, report-only request. Older nodes reject an unknown
// kind without running a tool. BoundReport is a private spool format, never a socket method.
const (
	ReportSubmit       = "report.submit"
	BoundReport        = "report.bound"
	ReadonlyStopReport = "report.readonly_stop"
)

// ValidReportSubmitRequest reports whether r is a well-formed local report.submit
// handoff without caller-claimed session, assistant, guest, or narrower-scope fields.
func ValidReportSubmitRequest(r Request) bool {
	return r.Kind == ReportSubmit && r.Name == "report_to_supervisor" &&
		!r.Assistant && !r.Guest && r.ToolSet == "" && r.MCPScope == "" &&
		r.A2AToken == "" && r.ReadonlyReportToken == "" && r.SessionID == ""
}

// ReadonlyToolAllowed reports whether a Windows read-only Codex sandbox socket
// may invoke this request kind and tool name.
func ReadonlyToolAllowed(kind, name string) bool {
	switch kind {
	case "cli.call":
		if assistantwire.IsReadonlyReportTool(name) {
			return true
		}
		switch name {
		case "task_spawn", "todo_decision_add":
			return true
		}
	case ReportSubmit:
		return name == "report_to_supervisor"
	}
	return false
}

// ReadonlyToolRetryableRequest reports whether a read-only sandbox dial may retry
// briefly on WSAEACCES while the node refreshes its socket capability ACL.
func ReadonlyToolRetryableRequest(req any) bool {
	b, err := json.Marshal(req)
	if err != nil {
		return false
	}
	var call struct{ Kind, Name string }
	return json.Unmarshal(b, &call) == nil && ReadonlyToolAllowed(call.Kind, call.Name)
}

// ServeReadonlyToolConn handles one restricted read-only sandbox socket connection:
// reads a single bounded JSON request line, enforces the coordination-tool / report.submit
// allowlist, verifies the kernel peer via bind, and dispatches either host-side
// report admission or cliCall.
func ServeReadonlyToolConn(
	ctx context.Context,
	c net.Conn,
	ownPane func(string) string,
	peerPID func(net.Conn) (int, error),
	bind func(int, Request) (session, pane, thread string),
	acceptReport func(context.Context, string, string, string, string, json.RawMessage) proto.ToolResult,
	cliCall func(context.Context, net.Conn, Request) proto.ToolResult,
) {
	defer c.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(ctx, func() { c.Close() })()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(io.LimitReader(c, (1<<20)+1))
	line, err := r.ReadBytes('\n')
	if err != nil || len(line) > 1<<20 {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	var req Request
	var result proto.ToolResult
	pid, peerErr := peerPID(c)
	decodeErr := json.Unmarshal(line, &req)
	if ownPane != nil {
		req.Pane = ownPane(req.Pane)
	}
	switch {
	case decodeErr != nil || !ReadonlyToolAllowed(req.Kind, req.Name):
		result = proto.ErrorResult(proto.ToolErrorDeclined, "read-only socket accepts only Agent task coordination tools", 0)
	case req.Kind == ReportSubmit && !ValidReportSubmitRequest(req):
		result = ReportRefused()
	case peerErr != nil:
		result = proto.ErrorResult(proto.ToolErrorDeclined, "read-only tool requires the verified process of this Persona Agent session", 0)
	default:
		session, pane, thread := bind(pid, req)
		if session == "" {
			result = proto.ErrorResult(proto.ToolErrorDeclined, "read-only tool requires the verified process of this Persona Agent session", 0)
		} else {
			go func() { _, _ = r.ReadByte(); cancel() }()
			if req.Kind == ReportSubmit {
				result = acceptReport(ctx, session, pane, thread, req.OpID, req.Args)
			} else {
				result = cliCall(ctx, c, req)
			}
		}
	}
	_ = json.NewEncoder(c).Encode(result)
}

// BoundReportArgs replaces caller-supplied receipt fields with the node's own
// binding and occurrence time.
func BoundReportArgs(args json.RawMessage, op, todo string, at time.Time) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil || fields == nil {
		return nil
	}
	for k := range fields {
		if strings.EqualFold(k, "report_id") || strings.EqualFold(k, "reported_at") || strings.EqualFold(k, "report_todo_id") {
			delete(fields, k)
		}
	}
	if len(op) != 36 || !ValidSessionID(op) {
		op = NewAttempt()
	}
	fields["report_id"], _ = json.Marshal(op)
	fields["reported_at"], _ = json.Marshal(at.UTC())
	if todo != "" {
		fields["report_todo_id"], _ = json.Marshal(todo)
	}
	raw, _ := json.Marshal(fields)
	return raw
}

func BoundReportTag(r Request, machine, key string) ([]byte, error) {
	r.Input = nil
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("persona-worker-report-v1\x00" + machine + "\x00"))
	mac.Write(raw)
	return mac.Sum(nil), nil
}

func ReportRefused() proto.ToolResult {
	return proto.ErrorResult(proto.ToolErrorDeclined, "This report could not be accepted for the current worker session.", 0)
}

func VerifyBoundReportTag(input json.RawMessage, expected []byte) bool {
	var tag []byte
	return json.Unmarshal(input, &tag) == nil && hmac.Equal(expected, tag)
}

func BoundReportTodo(args json.RawMessage) (string, error) {
	var binding struct {
		Todo string `json:"report_todo_id"`
	}
	err := json.Unmarshal(args, &binding)
	return binding.Todo, err
}

func CallBoundReport(ctx context.Context, r Request, session string, call func(context.Context, string, any, any) error) (proto.ToolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	method := "mcp.call"
	if r.Kind == ReadonlyStopReport {
		method = assistantwire.NodeReadonlyStop
	}
	params := map[string]any{"name": r.Name, "args": r.Args, "session_id": session, "assistant": false, "guest": false}
	var result proto.ToolResult
	err := call(ctx, method, params, &result)
	if ReadonlyStopUnsupported(r.Kind, err) {
		return ReportRefused(), nil
	}
	return result, err
}

// ReadonlyStopUnsupported recognizes explicit replies from an older manager or hub.
func ReadonlyStopUnsupported(kind string, err error) bool {
	var reply *rpc.Error
	if kind != ReadonlyStopReport || !errors.As(err, &reply) {
		return false
	}
	return reply.Code == "method_not_found" ||
		reply.Code == "unknown_method" ||
		reply.Code == "" && (reply.Message == "unknown method agent.readonly_stop" ||
			reply.Message == "no handler for agent.readonly_stop")
}

var storeReportFunc = storeReport

// DurableReportCall keeps a worker report until delivery is acknowledged or permanently refused.
// Only stable pane/thread bindings can be replayed: raw claimed session IDs are not credentials.
func DurableReportCall(ctx context.Context, req any, send Dialer) ([]byte, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var r Request
	if json.Unmarshal(raw, &r) != nil || r.Name != "report_to_supervisor" || r.Assistant || r.Guest ||
		r.ReadonlyReportToken != "" || r.A2AToken != "" || (r.MCPScope != "" && r.MCPScope != MCPScopeAgyAgent) || r.ToolSet != "" || (r.Pane == "" && r.CodexThreadID == "") {
		return send(ctx, req)
	}
	var args map[string]json.RawMessage
	if json.Unmarshal(r.Args, &args) != nil || args == nil {
		return send(ctx, req)
	}
	original := r
	id := original.OpID
	if len(id) != 36 || !ValidSessionID(id) {
		id = NewAttempt()
	}
	args["report_id"], _ = json.Marshal(id)
	at := time.Now().UTC()
	args["reported_at"], _ = json.Marshal(at)
	r.Args, _ = json.Marshal(args)
	// Replay resolves this binding again through the node's own session registry and the manager's task scope.
	r.Kind, r.SessionID, r.LaunchKey = "cli.call", "", ""
	r.Input, _ = json.Marshal(reportCallerSnapshot())
	path, err := storeReportFunc(r)
	if err == nil {
		return sendStoredReport(ctx, r, path, send)
	}
	// A read-only shell may contact the node, but cannot persist on its behalf.
	// Never fall back to an unscoped send or turn a narrower MCP grant into a CLI request.
	if reportStorageReadOnly(err) && (original.Kind == "cli.call" || original.Kind == "mcp.call") {
		return submitReport(ctx, Request{Kind: ReportSubmit, Name: r.Name, Pane: r.Pane, CodexThreadID: r.CodexThreadID, Args: original.Args, OpID: id}, send)
	}
	return json.Marshal(ReportStorageFailure())
}

// ReportStorageFailure is a definitive refusal before any delivery attempt.
func ReportStorageFailure() proto.ToolResult {
	return proto.TextResult("Could not save this report locally. It was not queued or sent.", true)
}

func submitReport(ctx context.Context, r Request, send Dialer) ([]byte, error) {
	line, err := send(ctx, r)
	var result proto.ToolResult
	switch {
	case errors.Is(err, ErrNoNode):
		return json.Marshal(proto.ErrorResult(proto.ToolErrorUnavailable, "The local node is unavailable. This report was not queued or sent.", 0))
	case err != nil || json.Unmarshal(line, &result) != nil || len(result.Content) == 0:
		return json.Marshal(proto.ErrorResult(proto.ToolErrorUnavailable, "Report delivery is unconfirmed. Check the task before submitting again.", 0))
	default:
		return line, nil
	}
}

// DeliverBoundReport is used only after the node authenticates the worker.
// File names never come from a request or a manager-supplied value.
func DeliverBoundReport(ctx context.Context, r Request, send Dialer) proto.ToolResult {
	path, err := storeReport(r)
	if err != nil {
		return ReportStorageFailure()
	}
	line, _ := sendStoredReport(ctx, r, path, send)
	var result proto.ToolResult
	if json.Unmarshal(line, &result) != nil {
		return proto.ErrorResult(proto.ToolErrorUnavailable, "Report delivery is unconfirmed.", 0)
	}
	return result
}

// A retry can reuse an operation ID. Give each pending file its own name so it cannot
// overwrite a concurrent submission or a different worker's queued report.
func storeReport(r Request) (string, error) {
	dir := ReportQueuePath()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, NewAttempt()+".json")
	if err := writeReportFile(path, raw); err != nil {
		return "", err
	}
	if r.Kind == BoundReport {
		// Also commit the outbox entry in its parent on the first write.
		if err := secretkey.SyncDir(filepath.Dir(dir)); err != nil {
			_ = os.Remove(path)
			return "", err
		}
		if err := secretkey.SyncDir(dir); err != nil {
			_ = os.Remove(path)
			return "", err
		}
	}
	return path, nil
}

func writeReportFile(path string, raw []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), path)
}

func sendStoredReport(ctx context.Context, r Request, path string, send Dialer) ([]byte, error) {
	line, err := send(ctx, r)
	if reportAcknowledged(line, err) {
		_ = os.Remove(path)
		return line, err
	}
	if refusal, ok := permanentReportRefusal(line, err); ok {
		if dlErr := deadLetterReport(r, path, refusal, true); dlErr != nil {
			log.Printf("worker report %s: could not move to dead-letter: %v", filepath.Base(path), dlErr)
			return line, nil
		}
		// Replace the bare hub rejection with an explicit not-delivered result and
		// the correction path, so the worker never mistakes a dead-lettered
		// report for one the supervisor received.
		return permanentRefusalResult(line, r), nil
	}
	message := "Report saved in the local delivery queue. Delivery is unconfirmed. The node will retry with the same report ID."
	if errors.Is(err, ErrNoNode) {
		message = "Report saved in the local delivery queue. It has not reached the supervisor yet. The node will retry after reconnecting."
	}
	queued, _ := json.Marshal(proto.TextResult(message, false))
	return queued, nil
}

func reportAcknowledged(line []byte, err error) bool {
	var res proto.ToolResult
	return err == nil && json.Unmarshal(line, &res) == nil && !res.IsError && len(res.Content) > 0
}

func permanentReportRefusal(line []byte, err error) (proto.ToolResult, bool) {
	var res proto.ToolResult
	permanent := err == nil && json.Unmarshal(line, &res) == nil && res.IsError &&
		res.ErrorKind != proto.ToolErrorUnavailable && res.ErrorKind != proto.ToolErrorRateLimited
	return res, permanent
}

// Only the caller that moves the report may annotate it and raise the alert.
func deadLetterReport(r Request, path string, refusal proto.ToolResult, interactive bool) error {
	dir := filepath.Join(filepath.Dir(path), "dead-letter")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	dst := filepath.Join(dir, filepath.Base(path))
	if err := os.Rename(path, dst); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // a concurrent call already settled the record
		}
		return err
	}
	// The socket returns a tool result, with no HTTP status. Keep only its
	// diagnostic text and optional error kind, never the raw reply or views.
	var reason string
	for _, block := range refusal.Content {
		if (block.Type == "text" || block.Type == "") && strings.TrimSpace(block.Text) != "" {
			reason = safeReportDiagnostic(block.Text, 4096)
			break
		}
	}
	if err := saveReportRejection(dst, reason, safeReportDiagnostic(refusal.ErrorKind, 64)); err != nil {
		// The original is already safe. Still record the reason in the ledger.
		log.Printf("worker report %s: could not save rejection: %v", filepath.Base(path), err)
	}
	log.Printf("worker report %s: permanently refused, moved to dead-letter", filepath.Base(path))
	safe, _ := json.Marshal(proto.TextResult(reason, true))
	recordDeadLetter(r, path, safe, true, interactive)
	return nil
}

func safeReportDiagnostic(s string, limit int) string {
	s = transcript.MaskSecrets(strings.TrimSpace(s))
	return textfmt.ClipBytes(deadLetterURLRe.ReplaceAllString(s, "<url>"), limit)
}

// Keep the request at the top level for older readers, including fields this
// node may not know about. Replace it atomically so a failed write loses nothing.
func saveReportRejection(path, reason, kind string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if fields == nil {
		return errors.New("missing report object")
	}
	fields["rejection"], _ = json.Marshal(struct {
		IsError   bool   `json:"is_error"`
		ErrorKind string `json:"error_kind,omitempty"`
		Reason    string `json:"reason,omitempty"`
	}{true, kind, reason})
	raw, err = json.Marshal(fields)
	if err != nil {
		return err
	}
	return writeReportFile(path, raw)
}

// ReplayReports retries unsettled reports. Callers provide scoped delivery.
func ReplayReports(ctx context.Context, send Dialer) error {
	entries, err := os.ReadDir(ReportQueuePath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	type queuedReport struct {
		path string
		req  Request
		at   time.Time
	}
	var reports []queuedReport
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(ReportQueuePath(), entry.Name())
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // a concurrent call already settled the record
		}
		if err != nil {
			return err
		}
		var req Request
		if json.Unmarshal(raw, &req) != nil || req.Name != "report_to_supervisor" || req.Assistant || req.Guest || (req.Kind != "cli.call" && req.Kind != BoundReport && req.Kind != ReadonlyStopReport) {
			continue
		}
		var args struct {
			ReportedAt time.Time `json:"reported_at"`
		}
		_ = json.Unmarshal(req.Args, &args)
		reports = append(reports, queuedReport{path: path, req: req, at: args.ReportedAt})
	}
	// The hub's RuntimeAt guard rejects an older report after a newer one commits. Replay in occurrence order;
	// legacy records without a timestamp retain the filename order and go after timestamped reports.
	sort.SliceStable(reports, func(i, j int) bool {
		if reports[i].at.IsZero() != reports[j].at.IsZero() {
			return !reports[i].at.IsZero()
		}
		if reports[i].at.Equal(reports[j].at) {
			return filepath.Base(reports[i].path) < filepath.Base(reports[j].path)
		}
		return reports[i].at.Before(reports[j].at)
	})
	for _, report := range reports {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line, err := send(ctx, report.req)
		if reportAcknowledged(line, err) {
			if err := os.Remove(report.path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if refusal, ok := permanentReportRefusal(line, err); ok {
			if dlErr := deadLetterReport(report.req, report.path, refusal, false); dlErr != nil {
				return dlErr
			}
		}
	}
	return nil
}

// reportCallerProcess is a private transport snapshot, never a caller-supplied session credential.
type reportCallerProcess struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

func reportCallerSnapshot() []reportCallerProcess {
	var out []reportCallerProcess
	for pid, depth := os.Getpid(), 0; pid > 1 && depth < 64; depth++ {
		if start := procinfo.StartMark(pid); start != "" {
			out = append(out, reportCallerProcess{PID: pid, Start: start})
		}
		next, err := procinfo.Parent(pid)
		if err != nil || next <= 1 || next == pid {
			break
		}
		pid = next
	}
	return out
}

// ReportCallerLineage returns only original processes that still have the same OS start identity.
// Missing provenance or recycled PIDs must not turn a rejected Assistant call into an Agent call on replay.
func ReportCallerLineage(req Request) []int {
	var frames []reportCallerProcess
	if json.Unmarshal(req.Input, &frames) != nil || len(frames) > 64 {
		return nil
	}
	var out []int
	for _, frame := range frames {
		if frame.PID > 1 && frame.Start != "" && procinfo.StartMark(frame.PID) == frame.Start {
			out = append(out, frame.PID)
		}
	}
	return out
}
