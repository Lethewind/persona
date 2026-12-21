package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/hooks"
)

func (n *Node) replay() *hooks.Replay {
	return hooks.NewReplay(n.peer, &n.ahead, &n.questions, n.ownPane, n.observeReplay, n.notifyCall, n.logf).
		WithControlBarrier(n.stopLoss.ControlReady(), func(kind string, req sockRequest) bool {
			return n.stopLoss.AllowSpoolInput(kind, req.Input, n.lookupStopLossSession)
		})
}

func (n *Node) replaySpool(ctx context.Context, sp *hooks.Spool) bool {
	return n.replay().Run(ctx, sp, n.replayed, n.stateReady, n.stateMissed)
}

func (n *Node) observeReplay(req sockRequest, in hookInput, at time.Time) (string, bool) {
	sid := string(in.SessionID)
	if sess := n.paneHerdrSession(req.Pane); n.herdrSessionBlocked(sess) && !n.isAssistantSession(sid) && !n.keptSessions()[sid] {
		n.noteHerdrSessionID(sid, sess)
		return "", false // a blocked named herdr session (herdrsessions.go): kept while the hub was away, never sent
	}
	if n.sessionBlocked(sid, in.Cwd) {
		return "", false // a blocked Agent folder (agentdirs.go): kept while the hub was away, never sent
	}
	if req.ReportOnly && !n.takesReport(in) {
		return "", false
	}
	stopSig := n.hooks.Record(req, in, at)
	if !req.ReportOnly {
		if paneKindOK(n, req.Pane) && !n.ahead.PaneTaken(req.Pane) {
			n.bindPane(req.Pane, sid)
		}
	}
	n.rememberTranscript(in)
	return stopSig, true
}
