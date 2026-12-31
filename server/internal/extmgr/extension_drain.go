package extmgr

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/procdrain"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	defaultDrainTimeout = 30 * time.Second
	maxDrainTimeout     = 10 * time.Minute
	// shutdownDrainGrace gives in-flight extension handovers (e.g. context/media fetch plus channel.receive)
	// enough room to finish cleanly during manager shutdown while staying safely inside systemd TimeoutStopSec=20.
	// Idle extensions report SafeToCutover=true immediately without consuming this budget.
	shutdownDrainGrace = 8 * time.Second
)

type ExtensionDrainRequest = extwire.ExtensionDrainRequest
type ExtensionDrainItem = extwire.ExtensionDrainItem
type ExtensionDrainReport = extwire.ExtensionDrainReport

// DrainExtensions shares one deadline across every process and all subsequent status checks.
func (h *Manager) DrainExtensions(ctx context.Context, req ExtensionDrainRequest) ExtensionDrainReport {
	if req.Action == "" {
		req.Action = extension.DrainActionDrain
	}
	budget := defaultDrainTimeout
	if req.TimeoutMS > 0 {
		budget = time.Duration(min(req.TimeoutMS, int(maxDrainTimeout.Milliseconds()))) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	procs := make(map[wireids.ExtensionID]*host.Proc)
	report := ExtensionDrainReport{AllSafe: true, Drained: true, Extensions: []ExtensionDrainItem{}}
	if ps := h.extensions; ps != nil {
		ps.mu.Lock()
		for id, hp := range ps.byID {
			if hp != nil && hp.proc != nil && (len(req.ExtensionIDs) == 0 || slices.Contains(req.ExtensionIDs, wireids.ExtensionID(id))) {
				procs[wireids.ExtensionID(id)] = hp.proc
			}
		}
		ps.mu.Unlock()
	}
	var wg sync.WaitGroup
	for id, p := range procs {
		if state, _ := p.Status(); state == host.StateRunning {
			report.Extensions = append(report.Extensions, ExtensionDrainItem{ID: id})
		}
	}
	slices.SortFunc(report.Extensions, func(a, b ExtensionDrainItem) int { return cmp.Compare(a.ID, b.ID) })
	for i := range report.Extensions {
		item := &report.Extensions[i]
		wg.Go(func() { procdrain.Run(ctx, procs[item.ID], req, item) })
	}
	wg.Wait()
	for _, item := range report.Extensions {
		report.TimedOut = report.TimedOut || item.TimedOut
		if item.Error != "" || item.Supported && (!item.Result.SafeToCutover || item.Result.Committing) {
			report.AllSafe = false
		}
		if item.Error != "" || item.Supported && !item.Result.Drained {
			report.Drained = false
		}
	}
	return report
}

// finishBeforeRestart lets extension id's program finish before apply replaces it (procdrain.BeforeRestart), with no lock
// held and nothing revoked. It asks only a program that is sure to be stopped then: an apply over old stops old alone,
// and a package replacement or a restore stops the one it holds.
func (ps *extensions) finishBeforeRestart(ctx context.Context, id string, old *hubExtension) {
	ps.mu.Lock()
	hp, held := ps.byID[id], ps.packageSwaps[id] != nil // a hold always names the revision it is for
	ps.mu.Unlock()
	if hp == nil || hp.proc == nil || held || ps.reg == nil || old != nil && (hp != old || ctx.Err() != nil) ||
		ps.upgradeBackups.restoring(ps.reg.StorageKeyOf(id)) {
		return
	}
	if why := procdrain.BeforeRestart(ps.runtimeContext(ctx), hp.proc, hp.started, ps.reg.SnapshotExact(id)); why != "" {
		ps.logf("extension %s: restarted before it had finished: %s", id, why)
	}
}

func (h *Manager) ResumeExtensions(ctx context.Context, ids []string) ExtensionDrainReport {
	return h.DrainExtensions(ctx, ExtensionDrainRequest{Action: extension.DrainActionResume, ExtensionIDs: drainIDs(ids)})
}

func (h *Manager) DrainStatus(ctx context.Context, ids []string) ExtensionDrainReport {
	return h.DrainExtensions(ctx, ExtensionDrainRequest{Action: extension.DrainActionStatus, ExtensionIDs: drainIDs(ids)})
}

func drainIDs(ids []string) []wireids.ExtensionID {
	out := make([]wireids.ExtensionID, len(ids))
	for i, id := range ids {
		out[i] = wireids.ExtensionID(id)
	}
	return out
}
