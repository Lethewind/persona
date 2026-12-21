package node

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/proto"
)

// The token-usage ledger state machine (meter aggregation, fork dedupe,
// backfill scanning) lives in agentexec/usageledger. These aliases keep the
// node root's call sites and white-box tests on the historical names; the
// *Node lifecycle and peer reporting stay here.

const (
	usageWindow  = usageledger.Window
	usageEvery   = usageledger.Every
	usageMaxRead = usageledger.MaxRead
	usageMaxLine = usageledger.MaxLine
)

// usageOpen is the replaceable opener seam tests wrap to count opens.
var usageOpen = os.Open

type (
	usageKey   = usageledger.Key
	usageFile  = usageledger.File
	usagePath  = usageledger.Path
	usageMeter = usageledger.Meter
)

func newUsageMeter() *usageMeter { return usageledger.NewLiveMeter() }

// usageReportMap renders the typed leaf report as the historical "usage"
// notification map. It keeps white-box tests and the wire payload identical.
func usageReportMap(m *usageMeter, now time.Time) (map[string]any, bool) {
	rep, ok := m.Report(now)
	if !ok {
		return nil, false
	}
	params := map[string]any{
		"buckets":   rep.Buckets,
		"full":      rep.Full,
		"launchers": rep.Launchers,
	}
	if len(rep.Dirs) > 0 {
		params["dirs"] = rep.Dirs
	}
	return params, true
}

func startOffsetFrom(path string, size int64, cutoff time.Time, small int64) (int64, int64) {
	return usageledger.StartOffsetFrom(path, size, cutoff, small)
}

func firstTime(b []byte) time.Time { return usageledger.FirstTime(b) }

func loadAverage() float64 { return usageledger.LoadAverage() }

// usageFiles lists the files that may hold usage of the window, every adapter's.
func (n *Node) usageFiles(cutoff time.Time) []usagePath {
	var out []usagePath
	for _, ad := range n.usageAdapters() {
		for _, p := range ad.Paths(cutoff) {
			if st, err := os.Stat(p); err == nil && st.ModTime().After(cutoff) && n.scopedTranscriptAllows(p) {
				out = append(out, usagePath{Path: p, Stat: st, Source: ad})
			}
		}
	}
	return out
}

// meterUsage scans every usageEvery and reports what changed.
func (n *Node) meterUsage(ctx context.Context, stateLoaded <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-stateLoaded:
	}
	if ctx.Err() != nil {
		return
	}
	m := newUsageMeter()
	m.LauncherOf = func(session string) string {
		st, _ := n.state.get(session)
		return st.Launcher
	}
	if keeps, temps, sessions := n.usageKeepsDirs(ctx); keeps {
		dirs := newUsageDirs(n.home)
		dirs.Temps, dirs.Sessions = temps, sessions
		m.Sessions = sessions
		if sessions && n.codices != nil {
			m.LegacyCodex = n.legacyCodexHome()
		}
		go dirs.Run(ctx)
		n.usageDirs.p.Store(dirs)
		defer n.usageDirs.p.CompareAndSwap(dirs, nil)
		n.meterDirs(m, dirs)
	}
	queries := n.usageQueries()
	t := time.NewTicker(usageledger.LiveEvery)
	defer t.Stop()
	var lastUsage time.Time
	for {
		now := time.Now()
		cutoff := now.Add(-usageWindow)
		for _, f := range n.usageFiles(cutoff) {
			if ctx.Err() != nil {
				return
			}
			m.Scan(f, cutoff)
		}
		for _, q := range queries {
			for _, r := range q.poll(ctx, n, cutoff) {
				m.Add(&usageFile{Dir: m.DirOfRecord(ledgerQueryAdapter{q: q, n: n}, r.Session)}, r, cutoff)
			}
		}
		m.Prune(cutoff)
		n.flushRuntimeUsage()
		if n.peer != nil {
			if now.Sub(lastUsage) >= usageEvery { // the minute-bucket report keeps its 10s cadence
				lastUsage = now
				if params, ok := usageReportMap(m, now); ok {
					params["load"], params["cpus"] = loadAverage(), runtime.NumCPU()
					_ = n.peer.Notify("usage", params)
				}
			}
			if fr := m.LiveFrameFromRuntime(now, &n.runtimeUsage); fr != nil { // runtime reports share the ring; five-second frame, quiet when idle; a fresh Serve's first frame is Full
				_ = n.peer.Notify(proto.EventLiveRate, fr)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
