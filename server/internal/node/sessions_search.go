package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// sessions.search's bounds live with the decision core in sessionexec; these
// package-node aliases keep the node wiring and its white-box tests naming the
// same constants.
const (
	searchDefaultLimit      = sessionexec.SearchDefaultLimit
	searchMaxLimit          = sessionexec.SearchMaxLimit
	searchDefaultBudget     = sessionexec.SearchDefaultBudget
	searchMaxBudget         = sessionexec.SearchMaxBudget
	searchMaxHitsPerSession = sessionexec.SearchMaxHitsPerSession
	searchResultCap         = sessionexec.SearchResultCap
	searchMaxQueryRunes     = sessionexec.SearchMaxQueryRunes
)

// codeSearchSuperseded is sessions.search's refusal when a newer search on the same node cancelled this one.
const codeSearchSuperseded = sessionexec.CodeSearchSuperseded

func init() {
	nodeRPC(devicewire.MethodSessionsSearch, (*Node).sessionsSearch)
}

// searchSlot is the node's alias of the core's single-flight cancellation slot;
// Node.searchActive is touched directly by the supersession tests.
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
	n.searchMu.Lock()
	prev := n.searchActive
	n.searchActive = slot
	n.searchMu.Unlock()
	if prev != nil {
		prev.Supersede()
	}
	defer func() {
		n.searchMu.Lock()
		if n.searchActive == slot {
			n.searchActive = nil
		}
		n.searchMu.Unlock()
	}()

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
