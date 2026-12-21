// The Herdr event-watch loops and the per-host due predicate, extracted from
// internal/node/herdrevents.go. The node supplies the host registry, the live
// pane set, pane-ref resolution and logging through HerdrWatchDeps; the signal
// state and pacing stay in signals.go. Timing/backoff semantics are unchanged.

package herdr

import (
	"context"
	"strings"
	"time"

	herdrapi "github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
)

// HerdrWatchDeps are the node capabilities the Herdr subscription loop needs.
type HerdrWatchDeps interface {
	// Watcher returns the classic Herdr host as a Watcher (nil when absent).
	Watcher() host.Watcher
	// LivePanes returns the sorted Herdr pane ids of the last snapshot.
	LivePanes() []string
	// PaneRef resolves a pane id to its host reference.
	PaneRef(pane string) host.PaneRef
	// Logf prints a throttled retry line.
	Logf(format string, args ...any)
}

// RunHerdrWatch keeps one Herdr subscription open, reopening it when Herdr
// closes it or the pane set changes. It is a faithful move of Node.watchHerdr.
func RunHerdrWatch(ctx context.Context, e *Events, d HerdrWatchDeps) {
	w := d.Watcher()
	if w == nil {
		return
	}
	me := e.WatcherID()
	backoff := time.Second
	var logs herdrapi.LogBackoff // a stream that stays down is reported less and less often
	for ctx.Err() == nil {
		panes := d.LivePanes()
		sctx, cancel := context.WithCancel(ctx)
		e.SetSubscription(strings.Join(panes, " "), cancel)
		started := time.Now()
		refs := make([]host.PaneRef, len(panes))
		for i, p := range panes {
			refs[i] = d.PaneRef(p)
		}
		err := w.Watch(sctx, refs, func(urgent bool) {
			e.SetLive(me) // the first one is SubscriptionStarted: snapshot to cover the gap before it
			e.Poke(urgent)
		})
		e.ClearLive(me)
		cancel()
		resubbed := e.TakeResubbed()
		if resubbed || ctx.Err() != nil {
			continue
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
			logs.Reset()
		}
		if err != nil && backoff >= 8*time.Second && logs.Due(time.Now()) {
			d.Logf("herdr events: %v (retrying in %s)", err, backoff)
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// RunHostWatch keeps a non-Herdr watcher host's change stream open (herdr-core
// today), reopening with backoff. Faithful move of Node.watchHost.
func RunHostWatch(ctx context.Context, w host.Watcher, sig *WatcherSignals) {
	me := sig.WatcherID()
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		_ = w.Watch(ctx, nil, func(urgent bool) {
			sig.SetLive(me) // the first one is the stream starting: snapshot to cover the gap before it
			sig.Poke(urgent)
		})
		sig.ClearLive(me)
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// HostDue reports whether a host needs a snapshot on this tick: always without
// a signal; for a watcher host when kicked, its stream is not live, the slow
// snapshot elapsed, or it runs a compatible CLI pane whose spinner title emits
// no event (hasTraex). Faithful move of Node.hostDue's predicate.
func HostDue(sig *WatcherSignals, last time.Time, kicked, hasTraex bool) bool {
	if kicked || !sig.IsLive() || time.Since(last) >= SlowSnapshot {
		return true
	}
	return hasTraex
}
