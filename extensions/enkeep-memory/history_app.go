package main

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

// historyStore lazily opens the History Lane sidecar root (<dataDir>/history). In production
// dataDir is the init DataDir (same directory store.Open uses); tests that build the app
// directly without init fall back to the opened store's directory. The store is cached for
// the process lifetime; every primitive opens its own files per operation.
func (a *app) historyStore() (*history.Store, error) {
	a.histMu.Lock()
	defer a.histMu.Unlock()
	if a.histStore != nil {
		return a.histStore, nil
	}
	dir := strings.TrimSpace(a.dataDir)
	if dir == "" && a.c != nil && a.c.St != nil {
		dir = a.c.St.Dir
	}
	if dir == "" {
		return nil, errors.New("history: no data directory available")
	}
	hs, err := history.Open(dir)
	if err != nil {
		return nil, err
	}
	a.histStore = hs
	return hs, nil
}

// noteHistoryDirty persists a kb.changed chats message-change hint into
// history/dirty.jsonl for history discovery. The gate is exact:
//
//   - history_lane.enabled must be true (default false -> this method returns before any
//     sidecar open or disk write, so existing installs have zero behaviour change);
//   - the event must target the chats kind and a message-oriented what (empty what is
//     accepted conservatively for older hubs; metadata/summary/log events are ignored);
//   - when the event carries a source id it must pass HistoryLane.SourceAllowed; an absent
//     source is recorded anyway and filtered again from KB metadata during discovery, so a
//     valid source is never silently dropped.
//
// The append is a single fsynced JSONL write (the event SDK already dispatches each event
// in its own goroutine). Failures are logged and never propagate into the existing
// kb.changed / fast / dirty paths: the watermark-and-fingerprint reconciliation is the
// authoritative mechanism and the hint is only an acceleration.
func (a *app) noteHistoryDirty(e wire.KBChangedEvent, sourceHint string) {
	if a.readOnly || a.c == nil {
		return
	}
	hl := a.cfg().HistoryLane
	enabled := hl.Enabled
	if !enabled {
		return
	}
	id := strings.TrimSpace(e.ID)
	if id == "" {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(e.Kind))
	if kind != "chats" && kind != "chat" {
		return
	}
	what := strings.ToLower(strings.TrimSpace(e.What))
	if what != "" && what != "messages" {
		return
	}
	src := strings.TrimSpace(sourceHint)
	if src != "" && !hl.SourceAllowed(src) {
		return
	}
	hs, err := a.historyStore()
	if err != nil {
		log.Printf("enkeep-memory history: open sidecar for dirty hint: %v", err)
		return
	}
	rec := history.DirtyRecord{
		Chat:   id,
		Source: src,
		What:   what,
		SeenAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if err := hs.DirtySet().Append(rec); err != nil {
		log.Printf("enkeep-memory history: append dirty hint %q: %v", id, err)
	}
}

// RunHistoryDiscover wires top-level RunDiscover to the running app: the KB reader
// is the curator's source (the Hub RPC adapter in production, the synthetic Fixture in
// tests/dry runs), the alreadyCovered callback streams the effective Done set and matches
// the daily Done records' Chat ref ("chats/<id>" as written by curator.unit) and Day, and
// the history_lane config block maps onto the discovery budgets/horizon/source filter.
//
// It performs zero model calls and zero writes to state.json; in shadow mode (the default)
// its output is exactly the discovered + queued (chat, day) backlog for shadow
// reconciliation before history execution is enabled. The scheduled trigger,
// execution windows, main-lane yielding and the status surface belong to the executor
// and observability layers and are not wired here.
func (a *app) RunHistoryDiscover(ctx context.Context) (*history.DiscoverReport, error) {
	if a.c == nil || a.c.St == nil {
		return nil, errors.New("enkeep-memory: history discover requires an initialized app")
	}
	// Config is snapshotted via Curator.cfgMu; hubLoc is read under a.mu (effectively
	// immutable after init, kept locked so the race contract stays explicit).
	hl := a.cfg().HistoryLane
	a.mu.Lock()
	loc := a.hubLoc
	a.mu.Unlock()
	if loc == nil {
		loc = time.UTC
	}

	hs, err := a.historyStore()
	if err != nil {
		return nil, err
	}

	// alreadyCovered is evaluated only for first-sight days. Load the effective Done set
	// once per run (O(N) streaming through the indexed hot log and archive segments) into
	// an O(1) (chat, day) set, normalizing the Unit.Ref "chats/<id>" prefix; without a
	// DayNew the callback is never invoked and no Done scan happens.
	var coveredSet map[string]struct{}
	coveredLoaded := false
	covered := func(chatRef, day string) (bool, error) {
		if !coveredLoaded {
			coveredSet = map[string]struct{}{}
			err := a.c.St.RangeDone(func(d *store.Done) error {
				if d == nil || d.Day == "" {
					return nil
				}
				normChat := strings.TrimPrefix(d.Chat, "chats/")
				coveredSet[normChat+"\x00"+d.Day] = struct{}{}
				if d.Chat != normChat && d.Chat != "" {
					coveredSet[d.Chat+"\x00"+d.Day] = struct{}{}
				}
				return nil
			})
			if err != nil {
				return false, err
			}
			coveredLoaded = true
		}
		_, ok := coveredSet[chatRef+"\x00"+day]
		return ok, nil
	}

	cfg := history.DiscoverConfig{
		Now:              time.Now(),
		DayLoc:           loc,
		MaxBytesPerNight: hl.MaxBytesPerNight,
		MaxDaysPerNight:  hl.MaxDaysPerNight,
		Horizon:          hl.HistoryHorizon,
		Sources:          hl.Sources,
		SourceAllowed:    hl.SourceAllowed,
		Shadow:           hl.Shadow,
	}
	return history.RunDiscover(ctx, history.DiscoverDeps{
		KB:      history.NewKBSourceAdapter(a.c.Src),
		Store:   hs,
		Config:  cfg,
		Covered: covered,
		Logf: func(format string, args ...any) {
			log.Printf("enkeep-memory history: "+format, args...)
		},
	})
}
