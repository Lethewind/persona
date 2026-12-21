package node

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/proto"
	usagemeter "github.com/nwverse/persona/server/internal/usagemeter"
)

// Directory re-split orchestration stays in the node root because it drives
// the manager RPC and the connection-scoped DirBook; the pure request/planning
// rules live in usageledger.

var resplitDelay = usageledger.ResplitDelay

const (
	resplitPassTemp = usageledger.ResplitPassTemp
	resplitPasses   = usageledger.ResplitPasses
	resplitStep     = usageledger.ResplitStep
)

func resplitLabel(pass string) string { return usageledger.Label(pass) }

func resplitRequests(buckets []proto.UsageBucket, end time.Time) []map[string]any {
	reqs := usageledger.ResplitRequests(buckets, end)
	out := make([]map[string]any, len(reqs))
	for i, r := range reqs {
		out[i] = map[string]any{
			"buckets": r.Buckets,
			"through": r.Through,
			"done":    r.Done,
		}
	}
	return out
}

// resplitUsage asks the manager for the week's re-split passes.
func (n *Node) resplitUsage(ctx context.Context, stateLoaded <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-stateLoaded:
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(resplitDelay):
	}
	dirs := n.usageDirs.get()
	if n.peer == nil || dirs == nil {
		return
	}
	for range resplitPasses {
		if !n.resplitPass(ctx, dirs) {
			return
		}
	}
}

// resplitPass runs one manager-named pass.
func (n *Node) resplitPass(ctx context.Context, dirs *usageDirs) bool {
	var st struct {
		backfillRange
		Pass string `json:"pass"`
	}
	ask := map[string]any{}
	if dirs.Temps {
		ask["temp_dirs"] = true
	}
	cctx, cancel := context.WithTimeout(ctx, backfillCall)
	err := n.peer.Call(cctx, "usage.resplit.status", ask, &st)
	cancel()
	if err != nil || st.Done || st.Since >= st.Before {
		return false
	}
	if st.Pass != "" && (st.Pass != resplitPassTemp || !dirs.Temps) {
		return false
	}
	since, before := time.Unix(st.Since, 0), time.Unix(st.Before, 0)
	started := time.Now()
	lim := &readLimiter{Rate: backfillRate, Start: started}
	files := slices.DeleteFunc(n.backfillFiles(ctx, since, lim), func(f backfillFile) bool {
		return !usagemeter.FileMetered(f.Source.Agent())
	})
	queries := slices.DeleteFunc(n.usageQueries(), func(q usageQuery) bool {
		return !usagemeter.FileMetered(q.agent())
	})
	buckets, err := n.usageScanHorizon(ctx, files, queries, since, before, before, lim, int64(resplitStep/time.Second))
	if err != nil {
		return false
	}
	if st.Pass == resplitPassTemp {
		buckets = usageledger.FilterTemp(buckets, n.home)
	}
	resolved := map[string]*proto.UsageDir{}
	moved := 0
	for _, req := range resplitRequests(buckets, before) {
		if dirs := n.backfillDirs(ctx, req["buckets"].([]proto.UsageBucket), resolved); len(dirs) > 0 {
			req["dirs"] = dirs
		}
		if st.Pass != "" {
			req["pass"] = st.Pass
		}
		var res struct {
			Moved int `json:"moved"`
		}
		cctx, cancel := context.WithTimeout(ctx, backfillCall)
		err := n.peer.Call(cctx, "usage.resplit", req, &res)
		cancel()
		if err != nil {
			n.logger.Printf("usage re-split%s: %v (%d split)", resplitLabel(st.Pass), err, moved)
			return false
		}
		moved += res.Moved
	}
	n.logger.Printf("usage re-split%s: %d buckets read in %s, %d split", resplitLabel(st.Pass), len(buckets), time.Since(started).Round(time.Second), moved)
	return true
}
