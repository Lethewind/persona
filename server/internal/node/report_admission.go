package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

var reportRefused = nodeclient.ReportRefused

// submitWorkerReport handles only a worker's report. A pane or thread supplied
// by the client must agree with the caller identified from the socket peer.
func (n *Node) submitWorkerReport(ctx context.Context, c net.Conn, req sockRequest) proto.ToolResult {
	if !nodeclient.ValidReportSubmitRequest(req) || n.awaitStateLoaded(ctx) != nil || n.closedRuntimeWorkerCaller(c) || n.guestCaller(c) {
		return reportRefused()
	}
	if res, handled := n.submitPlatformWorkerReport(ctx, c, req); handled {
		return res
	}
	if !peerSameUser(c) {
		return reportRefused()
	}
	session := n.cliAgentCaller(req)
	if line := n.peerLineage(c); len(line) > 0 {
		if t3, inT3 := n.t3codeCodexCaller(line, parentPID, req); inT3 {
			session, req.Pane = t3, ""
		} else if session == "" && req.CodexThreadID == "" {
			session, req.Pane = n.runtimeClaudeCaller(line, true), ""
		}
	}
	if session == "" {
		return reportRefused()
	}
	verified, assistant := n.a2aCaller(ctx, c, req, session)
	if assistant || verified != session {
		return reportRefused()
	}
	// The shared daemon may have inherited an unrelated pane.
	if req.CodexThreadID != "" {
		req.Pane = ""
	}
	return n.acceptWorkerReport(ctx, session, req.Pane, req.CodexThreadID, req.OpID, req.Args)
}

// A scoped MCP grant and a verified local worker share the same queue, storing only the verified binding and args.
func (n *Node) acceptWorkerReport(ctx context.Context, session, pane, thread, op string, args json.RawMessage) proto.ToolResult {
	return n.acceptBoundReport(ctx, nodeclient.BoundReport, session, pane, thread, op, args)
}

// queueCLIReport persists a verified live cli.call report as a node-signed bound report after a transient hub error.
func (n *Node) queueCLIReport(ctx context.Context, session, thread string, req sockRequest, fallback proto.ToolResult) proto.ToolResult {
	op := req.OpID
	if op == "" {
		var r struct {
			ReportID string `json:"report_id"`
		}
		_ = json.Unmarshal(req.Args, &r)
		op = r.ReportID
	}
	if res := n.deliverBoundReport(ctx, nodeclient.BoundReport, session, "", thread, op, req.Args, func(context.Context, any) ([]byte, error) { return nil, errors.New("hub delivery deferred") }); !res.IsError {
		return res
	}
	return fallback
}

func (n *Node) reportReadonlyStop(ctx context.Context, session string, args json.RawMessage) {
	if n.reportTodo(session) != "" && n.acceptBoundReport(ctx, nodeclient.ReadonlyStopReport, session, "", "", "", args).IsError {
		n.logf("read-only stop: could not queue supervisor alert for %s", short(session))
	}
}

func (n *Node) acceptBoundReport(ctx context.Context, kind, session, pane, thread, op string, args json.RawMessage) proto.ToolResult {
	return n.deliverBoundReport(ctx, kind, session, pane, thread, op, args, n.forwardBoundReport)
}

func (n *Node) deliverBoundReport(ctx context.Context, kind, session, pane, thread, op string, args json.RawMessage, send nodeclient.Dialer) proto.ToolResult {
	if n.awaitStateLoaded(ctx) != nil || !n.workerReportAllowed(session) {
		return reportRefused()
	}
	raw := nodeclient.BoundReportArgs(args, op, n.reportTodo(session), time.Now())
	if raw == nil {
		return reportRefused()
	}
	r := sockRequest{Kind: kind, Name: "report_to_supervisor", SessionID: session, Pane: pane, CodexThreadID: thread, Args: raw}
	tag, err := n.reportTag(r)
	if err != nil {
		return nodeclient.ReportStorageFailure()
	}
	r.Input, _ = json.Marshal(tag)
	return nodeclient.DeliverBoundReport(ctx, r, send)
}

func (n *Node) workerReportAllowed(session string) bool {
	if session == "" || n.isAssistantSession(session) || n.assistantOrigin(session) != "" {
		return false
	}
	guest, _, _, _, _ := n.guests(nil).Resolve(session, "")
	return !guest
}

func (n *Node) reportTodo(session string) string {
	if n.state == nil {
		return ""
	}
	st, _ := n.state.Get(session)
	return cmp.Or(st.TodoCreationID(), record.LegacyTodoCreationID(st.CreationID()))
}

// Legacy clients can also write the outbox. A node-owned record must prove
// admission independently of any session field in that directory.
func (n *Node) reportTag(r sockRequest) ([]byte, error) {
	key, err := readLaunchKey(nodeclient.LaunchKeyPath())
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	machine := n.machineID
	n.mu.Unlock()
	return nodeclient.BoundReportTag(r, machine, key)
}

func (n *Node) forwardBoundReport(ctx context.Context, raw any) ([]byte, error) {
	r := raw.(nodeclient.Request)
	expected, err := n.reportTag(r)
	if err != nil {
		return nil, err
	}
	if !nodeclient.VerifyBoundReportTag(r.Input, expected) {
		return json.Marshal(reportRefused())
	}
	session := n.cliAgentCaller(r)
	if r.CodexThreadID != "" && runtimeSessionID(r.SessionID) {
		session, _ = n.t3codeCodexRowOf(r.CodexThreadID)
	}
	todo, err := nodeclient.BoundReportTodo(r.Args)
	if err != nil {
		return json.Marshal(reportRefused())
	}
	// A completed worker may have exited before reconnect: only its persisted task binding stands in for a missing row.
	if todo != "" {
		if current := n.reportTodo(r.SessionID); current == "" {
			return nil, errors.New("worker task binding is not available")
		} else if current != todo {
			return json.Marshal(reportRefused())
		}
		session = cmp.Or(session, r.SessionID)
	}
	if session == "" && r.Pane == "" && r.CodexThreadID == "" {
		if _, ok := n.outsideClaude(r.SessionID); ok {
			session = r.SessionID
		}
	}
	if session == "" || n.peer == nil {
		return nil, errors.New("worker binding is not available")
	}
	if session != r.SessionID || !n.workerReportAllowed(session) {
		return json.Marshal(reportRefused())
	}
	tvOwner := n.captureToolViewOwner(session)
	result, err := nodeclient.CallBoundReport(ctx, r, session, n.peer.Call)
	if err != nil {
		return nil, err
	}
	n.stripToolViewsForOwner(tvOwner, r.Name, &result)
	return json.Marshal(result)
}
