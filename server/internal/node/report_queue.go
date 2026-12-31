package node

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// retryWorkerReports belongs to the node connection, so manager and node restarts both resume the transport spool.
func (n *Node) retryWorkerReports(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-n.stateReady:
	}
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		err := nodeclient.ReplayReports(ctx, n.replayWorkerReport)
		if err != nil && ctx.Err() == nil {
			n.logf("worker report replay: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (n *Node) replayWorkerReport(ctx context.Context, raw any) ([]byte, error) {
	req, ok := raw.(nodeclient.Request)
	if !ok {
		return nil, errors.New("invalid report envelope")
	}
	if req.Kind == nodeclient.BoundReport || req.Kind == nodeclient.ReadonlyStopReport {
		return n.forwardBoundReport(ctx, req)
	}
	session, allowed := n.queuedReportSession(req)
	if !allowed {
		return nil, errors.New("original worker caller cannot be verified")
	}
	if session == "" || n.isAssistantSession(session) || n.runtimeAssistant(session) || n.assistantOrigin(session) != "" || n.guests(nil).Tools(session) != nil {
		return nil, errors.New("worker binding is not available")
	}
	callCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := n.awaitStateLoaded(callCtx); err != nil {
		return nil, err
	}
	return json.Marshal(n.callCLISession(callCtx, nil, req, session, false, false, false))
}

// queuedReportCallerAllowed preserves the socket's Assistant-lineage refusal during detached replay.
func (n *Node) queuedReportCallerAllowed(req nodeclient.Request) bool {
	_, ok := n.queuedReportSession(req)
	return ok
}

func (n *Node) queuedReportSession(req nodeclient.Request) (string, bool) {
	line := nodeclient.ReportCallerLineage(req)
	if len(line) == 0 {
		return "", false
	}
	if _, assistant := assistantIn(line, n.assistantRoots()); assistant {
		return "", false
	}
	if req.CodexThreadID != "" {
		if env := outermostCodexThread(line); env != "" && env != req.CodexThreadID {
			return "", false
		}
		if t3, inT3 := n.t3codeCodexCaller(line, parentPID, req); inT3 {
			return t3, t3 != ""
		}
		return n.cliAgentCaller(req), true
	}
	// An old pane-only record has no immutable session. Do not transfer it
	// to a new occupant once its original Agent process is gone.
	for _, pid := range line {
		if slices.Contains(n.panesForKnownPID(pid), req.Pane) {
			return n.cliAgentCaller(req), true
		}
	}
	return "", false
}
