package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

func init() {
	nodeRPC(devicewire.MethodSessionsSearch, (*Node).sessionsSearch)
}

// searchSlot is the node's alias of the core's single-flight cancellation slot;
// SearchBook.Active is read by the supersession tests.
type searchSlot = sessionexec.SearchSlot

// sessionsSearch answers sessions.search: a bounded local scan of this node's own Agent sessions
// (sessions_search_scan.go), never a transcript, a path or the query itself in anything it logs. Only one scan
// runs per node at a time; a new call supersedes whatever sessions.search call is still running.
func (n *Node) sessionsSearch(ctx context.Context, p devicewire.SessionsSearchParams) (devicewire.SessionsSearchReply, error) {
	var none devicewire.SessionsSearchReply
	prep, err := sessionexec.PrepareSearch(p.Query, p.Harness, p.Limit, p.BudgetMS)
	if err != nil {
		return none, err
	}

	parent := ctx // distinct from the budget's own deadline below: parent.Err() is the caller's own cancellation/deadline, never ours
	ctx, cancel := context.WithTimeout(ctx, prep.Budget)
	defer cancel()

	slot := sessionexec.NewSearchSlot(cancel)
	prev := n.searchBook.Begin(slot)
	if prev != nil {
		prev.Supersede()
	}
	defer n.searchBook.End(slot)

	reply := n.sessionsSearchScan(ctx, prep.Words, p, prep.Limit)
	if slot.Superseded() {
		return none, sessionexec.SupersededError()
	}
	if err := parent.Err(); err != nil {
		// The caller's own context ended — cancelled (rpc.cancel) or its own deadline, shorter than our budget —
		// never our own budget timeout (ctx's, derived from parent): that one still answers a normal partial reply.
		return none, err
	}
	return reply, nil
}
