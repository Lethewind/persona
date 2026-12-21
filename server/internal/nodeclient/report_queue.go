package nodeclient

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretkey"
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
	id := NewAttempt()
	args["report_id"], _ = json.Marshal(id)
	at := time.Now().UTC()
	args["reported_at"], _ = json.Marshal(at)
	r.Args, _ = json.Marshal(args)
	// Replay resolves this binding again through the node's own session registry and the manager's task scope.
	r.Kind, r.SessionID, r.LaunchKey = "cli.call", "", ""
	r.Input, _ = json.Marshal(reportCallerSnapshot())
	path, err := storeReport(r, id)
	if err == nil {
		return sendStoredReport(ctx, r, path, send)
	}
	// A read-only shell may contact the node, but cannot persist on its behalf.
	// Never fall back to an unscoped send or turn a narrower MCP grant into a CLI request.
	if (runtime.GOOS == "linux" || runtime.GOOS == "darwin") &&
		(errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS)) &&
		(original.Kind == "cli.call" || original.Kind == "mcp.call") {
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
	path, err := storeReport(r, NewAttempt())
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

func storeReport(r Request, id string) (string, error) {
	dir := ReportQueuePath()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".pending-")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(raw); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	path := filepath.Join(dir, id+".json")
	if err := os.Rename(tmp.Name(), path); err != nil {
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

func sendStoredReport(ctx context.Context, r Request, path string, send Dialer) ([]byte, error) {
	line, err := send(ctx, r)
	if reportAcknowledged(line, err) {
		_ = os.Remove(path)
		return line, err
	}
	if reportPermanentlyRefused(line, err) {
		moved, dlErr := deadLetterReport(path)
		if dlErr != nil {
			log.Printf("worker report %s: could not move to dead-letter: %v", filepath.Base(path), dlErr)
			return line, nil
		}
		recordDeadLetter(r, path, line, moved, true)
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

func reportPermanentlyRefused(line []byte, err error) bool {
	var res proto.ToolResult
	return err == nil && json.Unmarshal(line, &res) == nil && res.IsError &&
		res.ErrorKind != proto.ToolErrorUnavailable && res.ErrorKind != proto.ToolErrorRateLimited
}

// deadLetterReport moves one refused record into the dead-letter directory.
// moved is false when a concurrent call already settled the record (the source
// file is gone), so callers raise visibility exactly once per report.
func deadLetterReport(path string) (moved bool, err error) {
	dir := filepath.Join(filepath.Dir(path), "dead-letter")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	if err := os.Rename(path, filepath.Join(dir, filepath.Base(path))); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil // a concurrent call already settled the record
		}
		return false, err
	}
	log.Printf("worker report %s: permanently refused, moved to dead-letter", filepath.Base(path))
	return true, nil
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
		} else if reportPermanentlyRefused(line, err) {
			moved, dlErr := deadLetterReport(report.path)
			if dlErr != nil {
				return dlErr
			}
			recordDeadLetter(report.req, report.path, line, moved, false)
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
