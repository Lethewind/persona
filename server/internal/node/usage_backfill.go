package node

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Backfill planning/scanning rules live in usageledger. The root keeps the
// manager RPC orchestration and the *Node file discovery/scan methods the
// white-box tests call.

var backfillDelay = usageledger.BackfillDelay

const (
	backfillRate  = usageledger.BackfillRate
	backfillRead  = usageledger.BackfillRead
	backfillChunk = usageledger.BackfillChunk
	backfillCall  = usageledger.BackfillCall
	backfillSlice = usageledger.BackfillSlice
	backfillPast  = usageledger.BackfillPast
	backfillSmall = usageledger.BackfillSmall
	backfillHead  = usageledger.BackfillHead
)

type (
	backfillRange  = usageledger.Range
	backfillStatus = usageledger.Status
	backfillFile   = usageledger.BackfillFile
	readLimiter    = usageledger.Limiter
	limitedReader  = usageledger.LimitedReader
)

func backfillPlan(agents []string, st backfillStatus) (ranges map[string]backfillRange, since, before time.Time, ok bool) {
	return usageledger.Plan(agents, st)
}

func backfillWeek(buckets []proto.UsageBucket, ranges map[string]backfillRange, start, end time.Time) ([]proto.UsageBucket, []string) {
	return usageledger.Week(buckets, ranges, start, end)
}

func backfillRequests(buckets []proto.UsageBucket, end time.Time, done bool) []map[string]any {
	return requestsToMaps(usageledger.Requests(buckets, end, done))
}

func requestsToMaps(reqs []usageledger.Request) []map[string]any {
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

func backfillStart(files []backfillFile, firsts []time.Time, since time.Time) time.Time {
	return usageledger.Start(files, firsts, since)
}

func hasAgentRange(ranges map[string]backfillRange, agent string) bool {
	_, ok := ranges[agent]
	return ok
}

// backfillUsage asks the manager for history ranges and scans week by week.
func (n *Node) backfillUsage(ctx context.Context, stateLoaded <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-stateLoaded:
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(backfillDelay):
	}
	if n.peer == nil {
		return
	}
	names := n.usageAgents()
	var st backfillStatus
	cctx, cancel := context.WithTimeout(ctx, backfillCall)
	err := n.peer.Call(cctx, "usage.backfill.status", map[string]any{"agents": names, "zst": true}, &st)
	cancel()
	if err != nil {
		return
	}
	ranges, since, before, ok := backfillPlan(names, st)
	if !ok {
		return
	}
	started := time.Now()
	lim := &readLimiter{Rate: backfillRate, Start: started}
	files := n.backfillFilesFor(ctx, since, lim, ranges)
	queries := slices.DeleteFunc(n.usageQueries(), func(q usageQuery) bool { _, want := ranges[q.agent()]; return !want })
	var firsts []time.Time
	for _, q := range queries {
		firsts = append(firsts, q.first(ctx, n))
	}
	read, hours := 0, 0
	resolved := map[string]*proto.UsageDir{}
	for start := backfillStart(files, firsts, since); start.Before(before); {
		end := start.Add(backfillSlice)
		if end.After(before) {
			end = before
		}
		buckets, err := n.usageScanHorizon(ctx, files, queries, start, end, before, lim, 3600)
		if err != nil {
			if ctx.Err() == nil && n.logger != nil {
				n.logger.Printf("usage backfill: %v (%d hours stored)", err, hours)
			}
			return
		}
		buckets, agents := backfillWeek(buckets, ranges, start, end)
		for _, req := range backfillRequests(buckets, end, end.Equal(before)) {
			req["agents"] = agents
			req["zst"] = true
			if dirs := n.backfillDirs(ctx, req["buckets"].([]proto.UsageBucket), resolved); len(dirs) > 0 {
				req["dirs"] = dirs
			}
			var res struct {
				Stored int `json:"stored"`
			}
			cctx, cancel := context.WithTimeout(ctx, backfillCall)
			err := n.peer.Call(cctx, "usage.backfill", req, &res)
			cancel()
			if err != nil {
				n.logger.Printf("usage backfill: %v (%d hours stored)", err, hours)
				return
			}
			hours += res.Stored
		}
		read += len(buckets)
		start = end
	}
	n.logger.Printf("usage backfill: %d buckets read in %s, %d hours stored", read, time.Since(started).Round(time.Second), hours)
}

func (n *Node) backfillFiles(ctx context.Context, since time.Time, lim *readLimiter) []backfillFile {
	return n.backfillFilesFor(ctx, since, lim, nil)
}

func (n *Node) backfillFilesFor(ctx context.Context, since time.Time, lim *readLimiter, agents map[string]backfillRange) []backfillFile {
	paths := n.usageFiles(since)
	out := make([]backfillFile, 0, len(paths))
	buf := make([]byte, backfillHead)
	budget := usagezst.NewBackfillBudget(usagezst.DefaultCacheLimit())
	wrap := func(r io.Reader) io.Reader { return &limitedReader{Ctx: ctx, R: r, Lim: lim} }
	onPlain := func(nr int) {
		if lim != nil {
			_ = lim.Wait(ctx, nr)
		}
	}
	for _, p := range paths {
		if ctx.Err() != nil {
			break
		}
		if agents != nil && !hasAgentRange(agents, p.Source.Agent()) {
			continue
		}
		f := backfillFile{Path: p}
		if usagezst.IsZst(p.Path) {
			f.Zst = usagezst.NewBackfillState(budget)
		}
		f.First, f.Cwd = usagezst.ReadHead(ctx, p.Path, usageOpen, buf, wrap, onPlain)
		out = append(out, f)
	}
	return out
}

func (n *Node) backfillScan(ctx context.Context, files []backfillFile, queries []usageQuery, start, end time.Time, lim *readLimiter) ([]proto.UsageBucket, error) {
	return n.usageScan(ctx, files, queries, start, end, lim, 3600)
}

func (n *Node) usageScan(ctx context.Context, files []backfillFile, queries []usageQuery, start, end time.Time, lim *readLimiter, step int64) ([]proto.UsageBucket, error) {
	return n.usageScanHorizon(ctx, files, queries, start, end, time.Time{}, lim, step)
}

// ledgerQueryAdapter maps the root *Node-shaped usageQuery to the leaf Query
// port.
type ledgerQueryAdapter struct {
	q usageQuery
	n *Node
}

func (a ledgerQueryAdapter) Agent() string { return a.q.agent() }

func (a ledgerQueryAdapter) Poll(ctx context.Context, _ usageledger.QueryEnv, cutoff time.Time) []tokenuse.Record {
	return a.q.poll(ctx, a.n, cutoff)
}

func (a ledgerQueryAdapter) Between(ctx context.Context, _ usageledger.QueryEnv, start, end time.Time) ([]tokenuse.Record, error) {
	return a.q.between(ctx, a.n, start, end)
}

func (a ledgerQueryAdapter) First(ctx context.Context, _ usageledger.QueryEnv) time.Time {
	return a.q.first(ctx, a.n)
}

func (a ledgerQueryAdapter) Dir(session string) string { return a.q.dir(session) }

func (n *Node) usageScanHorizon(ctx context.Context, files []backfillFile, queries []usageQuery, start, end, horizon time.Time, lim *readLimiter, step int64) ([]proto.UsageBucket, error) {
	m := usageledger.NewMeter()
	m.LauncherOf = func(session string) string {
		st, _ := n.state.get(session)
		return st.Launcher
	}
	if dirs := n.usageDirs.get(); dirs != nil {
		m.FileDir = n.usageFileDirs(dirs.Temps)
		m.RecordDir = func(q usageledger.Query, session string) string {
			return n.usageSessionDir(session, q.Dir(session), dirs.Temps)
		}
		m.CwdDir = func(bf *backfillFile) string {
			session := bf.Path.Source.Session(bf.Path.Path)
			return n.usageSessionDir(session, bf.Cwd, dirs.Temps)
		}
	}
	lq := make([]usageledger.Query, len(queries))
	for i, q := range queries {
		lq[i] = ledgerQueryAdapter{q: q, n: n}
	}
	return usageledger.ScanHorizon(ctx, m, files, lq, opencodeNodeEnv{n: n}, start, end, horizon, lim, step)
}

func (n *Node) backfillDirs(ctx context.Context, buckets []proto.UsageBucket, resolved map[string]*proto.UsageDir) []proto.UsageDir {
	return usageledger.BackfillDirs(ctx, n.home, buckets, resolved)
}
