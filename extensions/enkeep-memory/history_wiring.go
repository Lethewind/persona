package main

// Application wiring for the History Lane executor.
//
// This file connects the pure internal/history engine (RunExecute, the
// PurgeHistoryEra rollback core and ReplayArchiveMonth) to the running extension
// app:
//
//   - RunHistoryExecute assembles history.ExecDeps/ExecConfig from the normalized
//     curate.HistoryLaneConfig: the lane's dedicated model chain and PRIVATE
//     model.Limiter (never model.Shared), the store-backed KB reader, the durable
//     history sidecar, the state sink and the slot population provider, the
//     low-peak window gate, the daily-run/pause yield signal and the live-RSS
//     memory guard (adaptive from runtime memory limit when memory_yield_mib=0,
//     or explicit 128..1024 MiB, with a throttled GC recheck inside the engine).
//   - maybeRunHistory is the scheduler hook called after each primary-pass tick.
//     It is a strict no-op (no sidecar open, no goroutine) when
//     history_lane.enabled is false (the default) or mode is "off".
//   - historyStateSink persists pilot/active projections through the store's
//     locked save path; every persisted entry carries era=history evidence so the
//     PurgeHistoryEra one-click rollback removes exactly the lane's writes.
//
// All fixtures and tests are synthetic; this file contains no
// personal wording, host names or deployment identifiers.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// historyDiscoverInterval throttles the model-free discovery reconciliation inside
// scheduled lane rounds. Discovery is idempotent and budget-bounded, but listing the
// KB chats is RPC work, so a process runs it at most once per interval while the
// executor rounds may run back-to-back under the single-run guard.
const historyDiscoverInterval = 10 * time.Minute

// historyRunSeams are test overrides for the production ports. Nil fields fall back
// to the real Hub/store adapters. Tests in package main set histSeams on a bare app.
type historyRunSeams struct {
	Caller     history.ContractCaller
	Sink       history.HistorySink
	Population history.SlotPopulationProvider
	Now        func() time.Time
	Sleep      history.SleepFunc
	// MemorySample overrides the current-RSS memory sampler (tests inject a low
	// fixed value so the yield never fires under -race instrumentation). When
	// nil the engine's guard uses the live VmRSS sampler with the throttled GC
	// recheck; an injected sampler stays pure and never triggers a real GC.
	MemorySample history.MemorySampler
	// AfterRound, when set, is invoked (with the round report and error) after a
	// scheduled runHistoryRound finishes and its run guard is cleared; tests use
	// it to synchronize.
	AfterRound func(rep *history.ExecReport, err error)
}

// historyLaneBundle is the process-mounted lane model chain. The private limiter and
// the contract caller are reused across rounds so the RPM sliding window carries
// across rounds; the bundle is rebuilt when the routing/limit signature changes
// (hot config update).
type historyLaneBundle struct {
	sig    string
	lim    *model.Limiter
	caller history.ContractCaller
}

func historyLaneConfigSignature(hl curate.HistoryLaneConfig) string {
	return fmt.Sprintf("mode=%s|model=%s|effort=%s|max_tokens=%d|conc=%d|rpm=%d|mem_yield=%d",
		hl.Mode, hl.Model, hl.Effort, hl.MaxTokens, hl.MaxConcurrency, hl.MaxRPM, hl.MemoryYieldMiB)
}

// historyLaneCaller returns the mounted ContractCaller for hl, building the dedicated
// model chain and independent limiter on first use or after a config change.
func (a *app) historyLaneCaller(hl curate.HistoryLaneConfig) history.ContractCaller {
	curRt, routeGen := a.currentRouteSnapshot()
	sig := fmt.Sprintf("%s|route_gen=%d", historyLaneConfigSignature(hl), routeGen)
	a.histMu.Lock()
	defer a.histMu.Unlock()
	if a.histBundle != nil && a.histBundle.sig == sig {
		return a.histBundle.caller
	}
	// The lane's OWN limiter: configured concurrency/RPM with the widened caps
	// (defaults 2/8; ramp 3/12 -> 4/20; hard caps 8/60). It is attached to the
	// dedicated lane Hub via Hub.Limit, which is the Hub's documented per-call turn
	// gate. A non-nil Hub.Limit makes Hub.limiter() return this limiter instead of
	// the process-wide model.Shared() (4/20) used by the online Curator's Hub. The
	// Hub acquires the turn exactly once per call; wrapping the same Hub in
	// model.Limited with the same limiter would acquire two turns per call and halve
	// the configured concurrency/RPM, so the Hub.Limit seam is the correct mount.
	lim := &model.Limiter{Concurrent: hl.MaxConcurrency, PerMinute: hl.MaxRPM}
	var transport model.Model
	if a.hub != nil && a.c != nil {
		laneHub := model.Hub{
			H:                       a.hub,
			Extension:               a.c.Extension,
			Route:                   historyLaneRoute(hl, curRt),
			Limit:                   lim,
			SupportsCandidateEffort: model.SupportsCandidateEffort(a.hubCapabilities()),
			SupportsCacheSystem:     model.SupportsCacheSystem(a.hubCapabilities()),
		}
		transport = laneHub
	}
	caller := &history.ModelContractCaller{
		Model:     transport,
		MaxTokens: hl.MaxTokens,
		LaneModel: hl.Model,
		Effort:    hl.Effort,
	}
	a.histBundle = &historyLaneBundle{sig: sig, lim: lim, caller: caller}
	return caller
}

// historyLaneRoute builds the route the lane Hub uses. When a dedicated lane model
// is configured it returns a FRESH Route whose only primary candidate is that
// model: this (a) keeps the override effective even when the online Curator has no
// main route (a nil main route would otherwise make Hub drop Request.Models and
// fall back to the purpose model), and (b) gives the lane its own legacy-until
// degradation state instead of sharing the main route's. Stats/Logf are shared
// with the main route when present so lane attempts stay in the same route report
// and log lines; the candidate chain and legacy state stay independent. When no
// lane model is set the lane inherits the main route (nil means the purpose model).
func historyLaneRoute(hl curate.HistoryLaneConfig, mainRoute *model.Route) *model.Route {
	laneModel := strings.TrimSpace(hl.Model)
	if laneModel == "" {
		return mainRoute
	}
	rt := &model.Route{Primary: []string{laneModel}}
	if mainRoute != nil {
		rt.Stats = mainRoute.Stats
		rt.Logf = mainRoute.Logf
	}
	return rt
}

// historyLanguage resolves the contract BCP-47 language from config/hub locale,
// defaulting to English for bare test apps.
func (a *app) historyLanguage() string {
	if a != nil && a.c != nil {
		if l := a.prefLang(); l != "" {
			return l
		}
	}
	return "en"
}

// historyExecMode maps the curate mode enum onto the engine's RunMode. The off mode
// is gated before this call; unknown values normalize to shadow by both layers.
func historyExecMode(mode string) history.RunMode {
	switch curate.NormalizeHistoryMode(mode) {
	case curate.HistoryModePilot:
		return history.ModePilot
	case curate.HistoryModeActive:
		return history.ModeActive
	default:
		return history.ModeShadow
	}
}

// historyYieldCheck is the seamless cooperation signal for the executor: it yields
// immediately when background scheduling is paused or any primary pass (daily,
// weekly, backfill, overview) is running. The executor also re-checks before every
// unit, so a daily pass starting mid-round stops new dispatch and leaves the unit
// pending for a later round.
func (a *app) historyYieldCheck(_ context.Context) (bool, string) {
	if a.isDraining() || a.closing.Load() {
		return true, "draining"
	}
	if a.backgroundPaused() {
		return true, "pause_background"
	}
	if r := a.runningNow(); r != "" {
		return true, "primary_pass_running:" + r
	}
	return false, ""
}

// historySlotPopulation adapts *store.Store to the executor's SlotPopulationProvider:
// the live entry map (online lane plus previously committed pilot/active history
// entries) is read under the store lock so settlement resolves against existing incumbents.
type historySlotPopulation struct {
	st *store.Store
}

func (p historySlotPopulation) SlotPopulation(_ context.Context) ([]*entry.Entry, error) {
	if p.st == nil {
		return nil, nil
	}
	p.st.Lock()
	defer p.st.Unlock()
	ids := make([]string, 0, len(p.st.S.Entries))
	for id, e := range p.st.S.Entries {
		if e != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	out := make([]*entry.Entry, 0, len(ids))
	for _, id := range ids {
		out = append(out, p.st.S.Entries[id])
	}
	return out, nil
}

// historyStateSink is the production HistorySink. CommitHistoryUnit applies the
// projection's evidence-backed entries to the shared in-memory store immediately so later
// units settle against them, but does NOT rewrite state.json or publish per unit. The
// executor calls FlushHistory at its checkpoint boundaries. A full save also covers any
// save another lane performed after the last commit; StateSaveCount lets Flush observe
// that without a second write. pendingBytes and observedSaveGen are guarded by the store
// lock, and the app reuses one sink across rounds so a failed save cannot reset the cap.
//
// Re-applying the same projection is idempotent: entry IDs are deterministic and the sink
// replaces the whole entry (including its evidence slice), so an unacked unit replayed
// after another path saved state cannot create duplicate entries or evidence rows.
type historyStateSink struct {
	a *app
	// publish is an optional test seam; production uses a.c.Publish.
	publish func()
	// beforeFlush is an optional test seam used to hold a round at its final
	// checkpoint while app.Close tries to stop and drain it.
	beforeFlush func()

	pendingBytes    int64
	observedSaveGen int64
	needsPublish    bool
	// flushing is set while a flush writes its snapshot outside the store lock; lateBytes counts the entry bytes
	// committed meanwhile (the snapshot does not hold them).
	flushing  bool
	lateBytes int64
}

func (s *historyStateSink) store() (*store.Store, error) {
	if s == nil || s.a == nil || s.a.c == nil || s.a.c.St == nil {
		return nil, errors.New("history sink: app store is not available")
	}
	return s.a.c.St, nil
}

// observeExternalSaveLocked clears staged byte accounting when a save completed after the
// previous observation. Callers hold the store lock.
func (s *historyStateSink) observeExternalSaveLocked(st *store.Store) {
	if s.flushing {
		return // the flush in flight settles the accounting once its write lands
	}
	gen := st.StateSaveCount()
	if gen > s.observedSaveGen {
		s.pendingBytes = 0
	}
	s.observedSaveGen = gen
}

func (s *historyStateSink) CommitHistoryUnit(_ context.Context, p *history.UnitProjection, _ history.RunMode) error {
	st, err := s.store()
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	st.Lock()
	defer st.Unlock()
	s.observeExternalSaveLocked(st)
	var (
		commit []*entry.Entry
		sizes  []int64
	)
	for _, e := range p.Entries {
		if e == nil || len(e.Evidence) == 0 {
			continue
		}
		b, merr := json.Marshal(e)
		if merr != nil {
			return fmt.Errorf("marshal history entry for checkpoint accounting: %w", merr)
		}
		commit = append(commit, e)
		sizes = append(sizes, int64(len(b)))
	}
	// Staged durably first (history/staged-entries.jsonl): a crash before the next checkpoint save does not lose
	// the unit's entries, and the store adds them back on open.
	if err := st.StageHistoryEntries(commit); err != nil {
		return fmt.Errorf("stage history entries: %w", err)
	}
	for i, e := range commit {
		st.PutNewEntry(e)
		s.pendingBytes += sizes[i]
		if s.flushing {
			s.lateBytes += sizes[i]
		}
		s.needsPublish = true
	}
	return nil
}

// PendingHistoryBytes reports the serialized entry bytes staged since the last observed
// save. The store lock makes this safe between concurrent executor rounds.
func (s *historyStateSink) PendingHistoryBytes() int64 {
	st, err := s.store()
	if err != nil {
		return 0
	}
	st.Lock()
	defer st.Unlock()
	return s.pendingBytes
}

// NeedsHistoryPublish reports whether a history mutation is still missing its batched
// snapshot publication. An external state save may reset pendingBytes without publishing.
func (s *historyStateSink) NeedsHistoryPublish() bool {
	st, err := s.store()
	if err != nil {
		return false
	}
	st.Lock()
	defer st.Unlock()
	return s.needsPublish
}

// FlushHistory performs at most one full state save for the staged history commits. If
// another path already saved after the last commit, that save is sufficient. The save is
// detached: its snapshot is taken under the store lock and written after the lock is
// released, so memory.entries and kb.changed are not held up by the write. On success it
// publishes one updated snapshot; on failure the pending byte count is retained for the
// next trigger and the executor withholds queue acknowledgements.
func (s *historyStateSink) FlushHistory() (bool, error) {
	st, err := s.store()
	if err != nil {
		return false, err
	}
	if s.beforeFlush != nil {
		s.beforeFlush()
	}
	st.Lock()
	defer st.Unlock()
	if st.TxnActive() {
		// A daily pass's transaction keeps the state off the disk: the history commits stay staged (their own log
		// replays them) and pending, acknowledged only once a save really wrote them.
		return false, nil
	}
	gen := st.StateSaveCount()
	saved := false
	switch {
	case s.flushing:
		// Another flush is writing its snapshot: save in the lock (a newer snapshot, which supersedes it).
		if s.pendingBytes > 0 {
			if err := st.Save(); err != nil {
				return false, err
			}
			saved = true
			s.pendingBytes, s.lateBytes = 0, 0
			s.observedSaveGen = st.StateSaveCount()
		}
	case gen > s.observedSaveGen:
		// A save by the daily lane, fast path or another writer already persisted every
		// commit made before it (the store lock prevents an interleaving here). It may
		// not have published, so needsPublish deliberately survives this reset.
		s.pendingBytes = 0
		s.observedSaveGen = gen
	case s.pendingBytes > 0:
		doneSave := st.BeginInFlightSave()
		defer doneSave()
		snap, err := st.PrepareDetachedSave()
		if err != nil {
			return false, err
		}
		if snap != nil {
			s.flushing = true
			s.lateBytes = 0
			werr := func() error {
				st.Unlock()
				defer st.Lock() // retaken even if the write panics
				return snap.Write()
			}()
			s.flushing = false
			late := s.lateBytes
			s.lateBytes = 0
			if werr != nil {
				return false, werr
			}
			st.FinishDetachedSaveLocked(snap)
			s.pendingBytes = late
		} else {
			s.pendingBytes = 0
		}
		saved = true
		s.observedSaveGen = st.StateSaveCount()
	default:
		s.observedSaveGen = gen
	}
	if s.needsPublish {
		if s.publish != nil {
			s.publish()
		} else if s.a.c != nil {
			s.a.c.Publish()
		}
		s.needsPublish = false
	}
	return saved, nil
}

// cancelHistory cancels any currently running history lane round without marking the lane
// permanently closed so resume can schedule future rounds cleanly.
func (a *app) cancelHistory() {
	if a == nil {
		return
	}
	a.histMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.histMu.Unlock()
		return
	}
	cancel := a.histCancel
	a.histCancel = nil
	a.histMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// flushHistoryCheckpoint serializes drain/close history checkpoint flushes under histFlushMu
// and exposes committing=true via Store.BeginInFlightSave and drain.histFlushing.
func (a *app) flushHistoryCheckpoint(tag string) {
	if a == nil {
		return
	}
	a.histFlushMu.Lock()
	defer a.histFlushMu.Unlock()
	a.histMu.Lock()
	sink := a.histSink
	a.histMu.Unlock()
	if sink == nil {
		return
	}
	if sink.PendingHistoryBytes() == 0 && !sink.NeedsHistoryPublish() {
		return
	}
	a.drain.histFlushing.Store(true)
	defer a.drain.histFlushing.Store(false)
	var doneSave func()
	if a.c != nil && a.c.St != nil {
		doneSave = a.c.St.BeginInFlightSave()
		defer doneSave()
	}
	if _, err := sink.FlushHistory(); err != nil {
		log.Printf("enkeep-memory history: %s checkpoint flush failed: %v", tag, err)
	}
}

// flushHistoryOnDrain flushes staged history entries during graceful drain after histWG reaches 0.
func (a *app) flushHistoryOnDrain() {
	a.flushHistoryCheckpoint("drain")
}

// flushHistoryOnClose is the final best-effort checkpoint retry after all scheduled
// history goroutines have drained. Queue acknowledgements owned by a finished round
// were already written after its successful flush; a failed flush leaves those items
// pending for zero-model archive replay on the next start.
func (a *app) flushHistoryOnClose() {
	a.flushHistoryCheckpoint("close")
}

// RunHistoryExecute assembles one executor round from the live app configuration and
// runs it. It is safe to call directly from tests and from the scheduled round. When
// the lane is disabled or mode=off it returns an empty report without opening the
// sidecar or touching any model/store path.
func (a *app) RunHistoryExecute(ctx context.Context) (*history.ExecReport, error) {
	if a == nil || a.c == nil || a.c.St == nil {
		return nil, errors.New("enkeep-memory: history execute requires an initialized app")
	}
	cur := a.cfg()
	hl := cur.HistoryLane
	a.mu.Lock()
	loc := a.hubLoc
	a.mu.Unlock()
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now
	if a.c.Now != nil {
		now = a.c.Now
	}
	if !hl.HistoryExecutionEnabled() {
		return &history.ExecReport{
			StartedAt:  now().UTC().Format(time.RFC3339Nano),
			FinishedAt: now().UTC().Format(time.RFC3339Nano),
			Mode:       string(history.ModeShadow),
			Outcomes:   []history.UnitOutcome{},
			Errors:     []string{},
		}, nil
	}
	// Runtime fail-closed defense for pilot scope: ParseConfig already rejects an
	// enabled pilot with no scope, but tests/direct callers and hot config paths
	// can reach here with a raw struct. The engine's filterPilotScope admits the
	// whole queue when both allow-lists are empty, which would commit the entire
	// backlog to state.json; refuse instead.
	if historyExecMode(hl.Mode) == history.ModePilot &&
		len(hl.PilotMonths) == 0 && len(hl.PilotChats) == 0 {
		return nil, errors.New("enkeep-memory: history_lane mode=pilot requires pilot_months or pilot_chats scope; refusing to process the full backlog")
	}

	hs, err := a.historyStore()
	if err != nil {
		return nil, err
	}
	seams := a.histSeams
	var caller history.ContractCaller
	if seams != nil && seams.Caller != nil {
		caller = seams.Caller
	} else {
		caller = a.historyLaneCaller(hl)
	}
	var sink history.HistorySink
	if seams != nil && seams.Sink != nil {
		sink = seams.Sink
	} else {
		a.histMu.Lock()
		if a.histSink == nil {
			a.histSink = &historyStateSink{a: a}
		}
		sink = a.histSink
		a.histMu.Unlock()
	}
	var population history.SlotPopulationProvider
	if seams != nil && seams.Population != nil {
		population = seams.Population
	} else {
		population = historySlotPopulation{st: a.c.St}
	}
	if seams != nil && seams.Now != nil {
		now = seams.Now
	}
	var sleep history.SleepFunc
	var memorySample history.MemorySampler
	if seams != nil {
		sleep = seams.Sleep
		memorySample = seams.MemorySample
	}

	corrections, _, corrErr := store.LoadCorrections(a.c.St.Dir)
	if corrErr != nil {
		log.Printf("enkeep-memory history: load corrections for settlement: %v", corrErr)
		corrections = nil
	}

	cfg := history.ExecConfig{
		Mode:           historyExecMode(hl.Mode),
		Now:            now,
		Sleep:          sleep,
		MaxConcurrency: hl.MaxConcurrency,
		MaxRPM:         hl.MaxRPM,
		// hl is normalized by ParseConfig (0 -> adaptive from runtime memory limit
		// and container cgroup ceiling; explicit 128..1024 honored within cgroup
		// safety ceiling).
		MemoryYieldMiB:       hl.EffectiveMemoryYieldMiB(),
		MemorySample:         memorySample,
		MaxUnitsPerRun:       60,
		Horizon:              hl.HistoryHorizon,
		EventPriorityEnabled: true, // four-level ranking (correction/conflict, vacancy, event lexicon)
		Language:             a.historyLanguage(),
		InWindow:             func(at time.Time) bool { return hl.InWindow(at, loc) },
		YieldCheck:           a.historyYieldCheck,
		VacantSlots:          nil, // tier-2 vacancy signal stays off until the slot projection is wired
		PilotMonths:          hl.PilotMonths,
		PilotChats:           hl.PilotChats,
		Sources:              append([]string(nil), hl.Sources...),
		// Deep-copy the hot-reloaded privacy policy from the same config
		// snapshot as HistoryLane; workers may outlive the next update.
		PrivacyKeywords: append([]string(nil), cur.PrivateKeywords...),
		BlockChats:      append([]string(nil), cur.BlockChats...),
		BlockSenders:    append([]string(nil), cur.BlockSenders...),
		Corrections:     corrections,
		Aliases:         nil,
		Sink:            sink,
		Population:      population,
		Model:           caller,
		Logf: func(format string, args ...any) {
			log.Printf("enkeep-memory history: "+format, args...)
		},
	}
	return history.RunExecute(ctx, history.ExecDeps{
		Store:  hs,
		KB:     history.NewKBSourceAdapter(a.c.Src),
		Config: cfg,
	})
}

// maybeRunHistory is the schedule() hook. It performs the cheap dark/window/budget/
// guard checks and launches one background round. Default installs (enabled=false)
// return before any history sidecar open or goroutine creation.
func (a *app) maybeRunHistory(ctx context.Context) {
	if a == nil || a.c == nil || a.backgroundPaused() || a.isDraining() || a.closing.Load() {
		return
	}
	hl := a.cfg().HistoryLane
	a.mu.Lock()
	loc := a.hubLoc
	a.mu.Unlock()
	if loc == nil {
		loc = time.UTC
	}
	if !hl.HistoryExecutionEnabled() {
		return
	}
	nowFn := time.Now
	if a.c.Now != nil {
		nowFn = a.c.Now
	}
	now := nowFn().In(loc)
	if !hl.InWindow(now, loc) {
		return
	}
	// A primary pass or startup split migration owns the state; the lane yields.
	if r := a.runningNow(); r != "" || a.stateSplitMigrating() {
		return
	}
	key := now.Format(historyNightKeyLayout)
	hctx, hcancel := context.WithCancel(ctx)
	a.histMu.Lock()
	if a.histClosed || a.histRunning || a.isDraining() || a.closing.Load() || a.backgroundPaused() {
		a.histMu.Unlock()
		hcancel()
		return
	}
	if a.histNightKey != key {
		a.histNightKey = key
		a.histNightCalls = 0
	}
	if hl.MaxCallsPerNight > 0 && a.histNightCalls >= hl.MaxCallsPerNight {
		a.histMu.Unlock()
		hcancel()
		log.Printf("enkeep-memory history: nightly call budget %d reached for %s; rounds defer to the next window",
			hl.MaxCallsPerNight, key)
		return
	}
	a.histRunning = true
	a.histCancel = hcancel
	a.histWG.Add(1)
	a.drain.activeHist.Add(1)
	a.histMu.Unlock()
	go func() {
		defer a.drain.activeHist.Add(-1)
		defer a.histWG.Done()
		defer hcancel()
		a.runHistoryRound(hctx, key)
	}()
}

const historyNightKeyLayout = "2006-01-02"

// runHistoryRound runs one scheduled lane round: a throttled model-free discovery
// reconciliation first (keeps the queue fresh from kb.changed hints and KB scans),
// then the executor. It clears the run guard and updates the night call budget.
// The AfterRound seam runs last, after the guard is cleared, so a caller that
// waits on it observes the round as fully finished.
func (a *app) runHistoryRound(ctx context.Context, nightKey string) {
	seams := a.histSeams
	var (
		rep *history.ExecReport
		err error
	)
	if seams != nil && seams.AfterRound != nil {
		defer func() { seams.AfterRound(rep, err) }()
	}
	defer func() {
		a.histMu.Lock()
		a.histRunning = false
		a.histCancel = nil
		a.histMu.Unlock()
	}()
	// Snapshot the lane config for the round-done log (the executor itself
	// re-reads the same block inside RunHistoryExecute).
	hl := a.cfg().HistoryLane

	// Throttled discovery (production path only; tests drive RunHistoryExecute directly).
	a.histMu.Lock()
	lastDiscover := a.histLastDiscover
	a.histMu.Unlock()
	if time.Since(lastDiscover) >= historyDiscoverInterval {
		a.histMu.Lock()
		a.histLastDiscover = time.Now()
		a.histMu.Unlock()
		if drep, derr := a.RunHistoryDiscover(ctx); derr != nil {
			log.Printf("enkeep-memory history: scheduled discovery: %v", derr)
		} else if drep != nil {
			log.Printf("enkeep-memory history: %s", drep.SummaryLine())
		}
	}

	rep, err = a.RunHistoryExecute(ctx)
	if err != nil {
		log.Printf("enkeep-memory history: scheduled execute round: %v", err)
	} else if rep != nil {
		a.histMu.Lock()
		if a.histNightKey == nightKey {
			a.histNightCalls += rep.ModelCalls
		}
		a.histMu.Unlock()
		log.Printf("enkeep-memory history: round done mode=%s scanned=%d planned=%d processed=%d shadow=%d "+
			"replayed=%d archived=%d done=%d acked=%d yielded=%t reason=%s model_calls=%d errors=%d mem_yield_mib=%d",
			rep.Mode, rep.Scanned, rep.Planned, rep.Processed, rep.Shadow, rep.Replayed,
			rep.Archived, rep.DoneMarked, rep.Acked, rep.Yielded, rep.YieldReason,
			rep.ModelCalls, len(rep.Errors), hl.EffectiveMemoryYieldMiB())
	}
}
