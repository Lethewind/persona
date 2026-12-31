package node

import (
	"context"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
)

// Tests in agyoutside_test.go replace this read; production queries conversation_summaries.db.
var agySummaryStatusFn = readAgySummaryStatus

func (c agyCLI) status(id string, a host.Agent, now time.Time, _ *listRound) string {
	n := c.n
	return agy.ResolveLiveStatus(
		a.AgentStatus,
		n.workSent.recent(a.PaneID, now),
		func() string { return n.agySelfHealBlocked(id, a, now) },
		func() { n.noteBlockedAt(id, false, now) },
	)
}

// A sticky OSC 7501 blocked is healed only when all three independent sources agree.
func (n *Node) agySelfHealBlocked(id string, a host.Agent, now time.Time) string {
	since := n.noteBlockedAt(id, true, now)
	v := n.panes.View()
	report, conversation := v.AgyReport(a.PaneID), v.AgyReported(panebind.PaneRow(a)).Agreed()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return agy.SelfHealBlocked(
		ctx,
		a.PaneID,
		conversation,
		agy.NewHookStatusReport(report.Conversation(), report.Event(), report.Settled(), report.InvocationSteps(), report.At()),
		since,
		func(ctx context.Context, conv string) bool {
			return agySummaryIdle(ctx, n.agyRootKnownFor(conv), conv)
		},
		n.dialogScreen,
		func() bool {
			view := n.panes.View()
			return view.AgyReport(a.PaneID) == report && view.AgyReported(panebind.PaneRow(a)).Agreed() == conversation
		},
	)
}

func agySummaryIdle(ctx context.Context, root, conversation string) bool {
	status, notIdle, err := agySummaryStatusFn(ctx, root, conversation)
	return agy.SummaryStatusIdle(status, notIdle, err)
}

func readAgySummaryStatus(ctx context.Context, root, conversation string) (string, bool, error) {
	return agy.ReadSummaryStatus(ctx, codexhistory.SQLiteProgram, root, conversation)
}
