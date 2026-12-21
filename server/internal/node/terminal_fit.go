package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/host"
)

// The fit book, fit drive loop and sweep moved to agentexec/termhost (fitbook.go / fitmgr.go). This file keeps the
// node directory binding, the sweep lifecycle hook used by engine startup, and thin shims for callers/tests.

// fitsFile is the on-disk fit record file name (the book owns the path under n.dir).
const fitsFile = termhost.FitsFile

// fitBook is the process-wide book for this node's directory.
func (n *Node) fitBook() *fitBook { return termhost.BookFor(n.dir) }

// sweepFits gives back fits an earlier run or a failed give-back left; it runs for the connection lifetime.
func (n *Node) sweepFits(ctx context.Context) { n.termManager().SweepFits(ctx) }

// sweepFitsOnce performs one sweep pass.
func (n *Node) sweepFitsOnce(ctx context.Context) { n.termManager().SweepFitsOnce(ctx) }

// fitterOf resolves a kind's Fitter, including the Orca fallback the node owns.
func (n *Node) fitterOf(kind string) host.Fitter { return termDeps{n: n}.FitterForKind(kind) }

// terminalFit is the node-facing entry used by the watch path and tests; the orchestration lives in termhost.
func (n *Node) terminalFit(ctx context.Context, id string, f host.Fitter, pane host.PaneRef, p termControl) (map[string]any, error) {
	out, err := n.termManager().Fit(ctx, id, f, pane, termhost.NewControlRequest(p.Cols, p.Rows, p.Takeover, p.Fit))
	if err != nil {
		return nil, mapTerminalError(err)
	}
	return map[string]any{"cols": out.Cols(), "rows": out.Rows(), "control": true, "fitted": true}, nil
}

// unfitRecord gives a fit back; retained as a thin node entry for tests/direct callers.
func (n *Node) unfitRecord(f host.Fitter, pane, id, hold string) {
	n.termManager().UnfitRecord(f, pane, id, hold)
}

// letGoFit ends a fit drive; retained for tests.
func (n *Node) letGoFit(s *termStream) { n.termManager().LetGoFit(s) }
