package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/prompts"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

// PinsPerWeek bounds the new "record this" proposals a week makes: the limit is the user's attention, not money.
const PinsPerWeek = 30

// weeklyHeartbeatInterval controls the periodic runtime health heartbeat emitted during long weekly runs.
const weeklyHeartbeatInterval = 5 * time.Minute

// weeklyRunner coordinates stage/batch checkpoints, usage buffering, progress reporting, and telemetry heartbeats
// for a single RunWeekly execution.
type weeklyRunner struct {
	c              *Curator
	cp             *WeeklyCheckpoint
	run            *store.Run
	usage          *bufferedUsage
	metered        *model.Metered
	baseModelCalls int
	dry            bool
	live           *Live

	progMu   sync.Mutex
	curStage string
	curDone  int
	curTotal int
}

func (w *weeklyRunner) totalModelCalls() int {
	n := w.baseModelCalls
	if w.metered != nil {
		n += w.metered.CallsCount()
	}
	return n
}

func (w *weeklyRunner) setProgress(stage string, done, total int, unit string) {
	w.progMu.Lock()
	w.curStage = stage
	w.curDone = done
	w.curTotal = total
	w.progMu.Unlock()
	w.live.progress(func(p *Progress) {
		p.Stage = stage
		p.StageNum = WeeklyStageNumber(stage)
		p.StageTotal = WeeklyTotalStages
		p.Done = done
		p.Total = total
		p.Unit = unit
		p.Paused = false
	})
}

func (w *weeklyRunner) currentStageProgress(fallback string) (stage, prog string) {
	w.progMu.Lock()
	stage = w.curStage
	done, total := w.curDone, w.curTotal
	w.progMu.Unlock()
	if stage == "" {
		stage = fallback
	}
	num := WeeklyStageNumber(stage)
	if total > 0 {
		return stage, fmt.Sprintf("%d/%d(%d/%d)", num, WeeklyTotalStages, done, total)
	}
	return stage, fmt.Sprintf("%d/%d", num, WeeklyTotalStages)
}

// commitLocked persists the current weekly state in strict atomic order:
// 1) drain LiveDelta (when publishing) -> 2) flush buffered model usage -> 3) FlushEvents ->
// 4) streaming atomic Save state.json -> 5) atomic SaveWeeklyCheckpoint ->
// 6) optional stage-boundary Publish -> 7) Truncate LiveDelta strictly after Publish.
// Caller MUST hold c.runMu and c.St.Lock().
func (w *weeklyRunner) commitLocked(publish bool) error {
	w.usage.Flush(w.c.St)
	w.cp.ModelCalls = w.totalModelCalls()
	w.cp.Counts = maps.Clone(w.run.Counts)
	w.cp.Notes = slices.Clone(w.run.Notes)
	now := w.c.now().UTC().Format(time.RFC3339)
	w.cp.UpdatedAt = now
	if w.dry {
		return nil
	}
	var drainSeq uint64
	if publish {
		var derr error
		drainSeq, _, derr = w.c.drainLiveDeltaLocked()
		if derr != nil {
			return derr
		}
	}
	if err := w.c.St.FlushEvents(); err != nil {
		return err
	}
	if err := w.c.St.Save(); err != nil {
		return err
	}
	w.cp.StateSavedAt = now
	if err := SaveWeeklyCheckpoint(w.c.St.Dir, w.cp); err != nil {
		return err
	}
	if publish {
		w.c.Publish()
		if err := w.c.truncateLiveDeltaAfterPublish(drainSeq); err != nil {
			return err
		}
	}
	return nil
}

// finishStageLocked marks stage completed and commits state + checkpoint + projection atomically.
// Caller MUST hold c.St.Lock().
func (w *weeklyRunner) finishStageLocked(stage string, publish bool) error {
	w.cp.Stage = stage
	w.cp.MarkCompleted(stage)
	return w.commitLocked(publish)
}

// pauseAtBoundary commits the checkpoint with Paused=true under a short lock and returns ErrBackgroundPaused.
func (w *weeklyRunner) pauseAtBoundary(stage string) error {
	w.c.St.Lock()
	w.cp.Stage = stage
	w.cp.Paused = true
	err := w.commitLocked(true)
	w.c.St.Unlock()
	w.live.progress(func(p *Progress) {
		p.Stage = stage
		p.StageNum = WeeklyStageNumber(stage)
		p.StageTotal = WeeklyTotalStages
		p.Paused = true
	})
	w.c.logf("weekly %s paused cleanly at %s (completed=%d/%d)", w.cp.Week, stage, w.cp.CompletedTopStages(), WeeklyTotalStages)
	if err != nil {
		return err
	}
	return ErrBackgroundPaused
}

// saveOnCancel persists the current weekly stage and fine-grained cursors before returning on
// context cancellation so the next run resumes without repeating completed stages or people.
func (w *weeklyRunner) saveOnCancel(stage string) {
	if w == nil || w.dry || w.c == nil || w.c.St == nil || w.c.St.Dir == "" {
		return
	}
	done := w.c.St.BeginInFlightSave()
	defer done()
	w.c.St.Lock()
	w.cp.Stage = stage
	err := w.commitLocked(false)
	w.c.St.Unlock()
	if err != nil {
		w.c.logf("weekly %s save checkpoint on cancel at %s: %v", w.cp.Week, stage, err)
	}
}

func isCancelErr(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// logHeartbeat emits one structured telemetry line per completed stage or every 5 minutes.
func (w *weeklyRunner) logHeartbeat(stage string) {
	if !w.dry {
		memguard.EnsureHeadroomThrottled()
	}
	if w.dry || w.c.Logf == nil {
		return
	}
	st, prog := w.currentStageProgress(stage)
	if stage != "" {
		st = stage
	}
	sample := memguard.Sample()
	stateBytes := w.c.St.StateFileBytes()
	evStats := w.c.St.EventStats()
	line := memguard.FormatHeartbeat("weekly/"+st, prog, sample, stateBytes, evStats.ActiveBytes, evStats.ArchiveCount)
	if high, _ := memguard.TrackRSSHigh(sample); high {
		if snap := w.c.Live.Snapshot(); snap != nil && snap.State != nil {
			line += fmt.Sprintf(" rss_high=true entries=%d items=%d proposals=%d",
				len(snap.State.Entries), len(snap.State.Items), len(snap.State.Proposals))
		}
	}
	w.c.logf("heartbeat: %s", line)
}

func (w *weeklyRunner) startHeartbeatLoop(ctx context.Context) func() {
	if w.dry || w.c.Logf == nil {
		return func() {}
	}
	stopCh := make(chan struct{})
	var once sync.Once
	go func() {
		t := time.NewTicker(weeklyHeartbeatInterval)
		defer t.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				w.logHeartbeat("")
			}
		}
	}()
	return func() { once.Do(func() { close(stopCh) }) }
}

func (w *weeklyRunner) invokeHook(stage string) error {
	if w.c.WeeklyHook == nil {
		return nil
	}
	return w.c.WeeklyHook(stage, w.cp.Clone())
}

// upsertRunLocked replaces an existing run with matching ID or appends run (keeps crash-resumed S11/S12 idempotent).
func upsertRunLocked(runs []*store.Run, run *store.Run) []*store.Run {
	for i, r := range runs {
		if r != nil && r.ID == run.ID {
			runs[i] = run
			return runs
		}
	}
	return append(runs, run)
}

// weeklyStageLeaseSpec declares the minimum cold-tier, full-hydration, and lazy-ledger leases
// required by each weekly stage so resumed or narrow stages (notably S10_weekly_people) never
// pull in the cold tier, unrelated ledgers, or full-corpus entry hydration.
func weeklyStageLeaseSpec(stage string) stageLeaseSpec {
	switch stage {
	case StageS01ItemsAge:
		return stageLeaseSpec{}
	case StageS02Consolidate, StageS03MergeClasses, StageS04LiftAbstracts, StageS05ReviewImpact:
		return stageLeaseSpec{
			needsCold:        true,
			needsFullHydrate: true,
			ledgerDomains:    store.AllLazyLedgerDomains(),
		}
	case StageS06ItemsConsolidate:
		return stageLeaseSpec{
			ledgerDomains: []store.LedgerDomain{store.LedgerDomainProposals},
		}
	case StageS07GraphAge:
		return stageLeaseSpec{
			ledgerDomains: []store.LedgerDomain{store.LedgerDomainGraph, store.LedgerDomainProposals},
		}
	case StageS08Reconcile:
		// reconcileExec acquires cold + all ledgers + full hydration only when deleted sources are found.
		return stageLeaseSpec{}
	case StageS09HealthPropose:
		return stageLeaseSpec{
			needsCold:     true,
			ledgerDomains: []store.LedgerDomain{store.LedgerDomainAdmitted, store.LedgerDomainDigests, store.LedgerDomainProposals},
		}
	case StageS10WeeklyPeople:
		// Zero holdCold(), zero HydrateAllEntriesLocked(): S10 uses NewColdPersonLoader / FaultIn
		// on Focus contacts only and reads/writes Proposals + Applied (lastProfile).
		return stageLeaseSpec{
			ledgerDomains: []store.LedgerDomain{store.LedgerDomainProposals, store.LedgerDomainApplied},
		}
	case StageS11AutoApplyFinalize:
		return stageLeaseSpec{
			ledgerDomains: []store.LedgerDomain{
				store.LedgerDomainProposals,
				store.LedgerDomainApplied,
				store.LedgerDomainGraph,
				store.LedgerDomainCorrections,
				store.LedgerDomainTelemetry,
			},
		}
	case StageS12aSynth:
		return stageLeaseSpec{
			needsCold:        true,
			needsFullHydrate: true,
			ledgerDomains:    store.AllLazyLedgerDomains(),
		}
	case StageS12bLedgerMap, StageS12cPortraitRefresh:
		return stageLeaseSpec{}
	default:
		return stageLeaseSpec{}
	}
}

func firstPendingWeeklyStage(cp *WeeklyCheckpoint, dry bool) string {
	for _, stage := range []string{
		StageS01ItemsAge,
		StageS02Consolidate,
		StageS03MergeClasses,
		StageS04LiftAbstracts,
		StageS05ReviewImpact,
		StageS06ItemsConsolidate,
		StageS07GraphAge,
		StageS08Reconcile,
		StageS09HealthPropose,
		StageS10WeeklyPeople,
		StageS11AutoApplyFinalize,
	} {
		if cp == nil || !cp.HasCompleted(stage) {
			return stage
		}
	}
	if !dry && (cp == nil || !cp.HasCompleted(StageS12SynthPostWeekly)) {
		for _, sub := range []string{StageS12aSynth, StageS12bLedgerMap, StageS12cPortraitRefresh} {
			if cp == nil || !cp.HasCompleted(sub) {
				return sub
			}
		}
	}
	return ""
}

// RunWeekly executes the 12-stage + batch checkpoint weekly consolidation state machine:
//
//	S01_items_age -> S02_consolidate -> S03_merge_classes (every 5 batches) -> S04_lift_abstracts ->
//	S05_review_impact (every 10 batches) -> S06_items_consolidate -> S07_graph_age -> S08_reconcile ->
//	S09_health_propose -> S10_weekly_people -> S11_auto_apply_finalize -> S12_synth_post_weekly
//	(S12a_synth -> S12b_ledger_map -> S12c_portrait_refresh).
//
// Background write passes are strictly serialized by c.runMu, while c.St.Lock() is NEVER held across
// HTTP model calls or KB RPCs so foreground UI, memory.entries, and tools remain responsive.
// weekly-checkpoint.json is removed ONLY after both S11 and all S12 sub-stages complete.
func (c *Curator) RunWeekly(ctx context.Context, week string, dry bool) (*store.Run, error) {
	days, err := WeekDays(week)
	if err != nil {
		return nil, err
	}
	// The week is processed as of its own last day, whenever it runs: a late run of last week must not work on this
	// week's material (a W44 run that only touched W45 items was the bug).
	today := days[6]

	if !dry {
		c.lockRun()
		defer c.runMu.Unlock()
	}

	live := c.Live
	if dry {
		live = nil
	}
	live.begin("weekly", week, c.now())
	live.progress(func(p *Progress) {
		p.Stage = StageS01ItemsAge
		p.StageNum = 1
		p.StageTotal = WeeklyTotalStages
	})
	defer live.end()

	// Load existing same-week checkpoint (or archive an expired cross-week checkpoint) BEFORE acquiring
	// any cold-tier or ledger leases so resumed runs skip all leases belonging to completed stages.
	var cp *WeeklyCheckpoint
	if !dry && c.St.Dir != "" {
		loaded, lerr := LoadWeeklyCheckpoint(c.St.Dir)
		if lerr != nil {
			c.logf("weekly checkpoint unreadable, starting fresh: %v", lerr)
			_ = RemoveWeeklyCheckpoint(c.St.Dir)
		} else if loaded != nil {
			if loaded.Week == week {
				cp = loaded
				cp.Paused = false
			} else {
				c.logf("weekly checkpoint expired (found %s, running %s): archiving and starting fresh", loaded.Week, week)
				_ = ArchiveExpiredWeeklyCheckpoint(c.St.Dir, loaded, c.now())
			}
		}
	}

	// If a prior interrupted run flattened the cold tier into state.json and our next pending stage does
	// not need the full cold tier (e.g. resuming directly into S10_weekly_people), safely re-tier first
	// at this coldRefs == 0 boundary before entering the stage.
	if !dry && c.St.Dir != "" {
		if firstStage := firstPendingWeeklyStage(cp, dry); firstStage != "" && !weeklyStageLeaseSpec(firstStage).needsCold {
			c.St.Lock()
			if c.St.NeedsColdRetier() {
				if retiered, rerr := c.St.RetierIfNeededLocked(); rerr != nil {
					c.logf("weekly pre-stage cold re-tier: %v", rerr)
				} else if retiered {
					c.Publish()
				}
			}
			c.St.Unlock()
		}
	}

	leases := &weeklyLeaseHolder{c: c}
	defer leases.release()

	var run *store.Run
	var findings []Finding
	baseModelCalls := 0
	if cp != nil {
		run = &store.Run{
			ID:      cp.RunID,
			Kind:    "weekly",
			Period:  week,
			Started: cp.StartedAt,
			DryRun:  dry,
			Counts:  maps.Clone(cp.Counts),
			Notes:   slices.Clone(cp.Notes),
		}
		if run.Counts == nil {
			run.Counts = map[string]int{}
		}
		findings = slices.Clone(cp.Findings)
		baseModelCalls = cp.ModelCalls
		c.logf("weekly %s resuming run %s (completed=%d/%d stages)", week, cp.RunID, cp.CompletedTopStages(), WeeklyTotalStages)
	} else {
		started := c.now().UTC().Format(time.RFC3339)
		runID := fmt.Sprintf("weekly-%s-%d", week, c.now().Unix())
		run = &store.Run{
			ID:      runID,
			Kind:    "weekly",
			Period:  week,
			Started: started,
			DryRun:  dry,
			Counts:  map[string]int{},
		}
		cp = &WeeklyCheckpoint{
			Version:   WeeklyCheckpointVersion,
			Week:      week,
			RunID:     runID,
			StartedAt: started,
			UpdatedAt: started,
			Stage:     StageS01ItemsAge,
			Counts:    map[string]int{},
		}
	}

	usage := &bufferedUsage{}
	var m model.Model
	var metered *model.Metered
	if c.Model != nil {
		metered = &model.Metered{Model: c.Model, Usage: usage, Day: today}
		m = metered
	}

	w := &weeklyRunner{
		c:              c,
		cp:             cp,
		run:            run,
		usage:          usage,
		metered:        metered,
		baseModelCalls: baseModelCalls,
		dry:            dry,
		live:           live,
	}
	stopHB := w.startHeartbeatLoop(ctx)
	defer stopHB()

	checkBoundary := func(stage string) error {
		if err := ctx.Err(); err != nil {
			w.saveOnCancel(stage)
			return err
		}
		if !dry {
			memguard.EnsureHeadroomThrottled()
		}
		if !dry && c.BackgroundPaused() {
			return w.pauseAtBoundary(stage)
		}
		return nil
	}

	var cachedOwner []string
	ownerLoaded := false
	getOwner := func() []string {
		if !ownerLoaded {
			if c.Src != nil {
				cachedOwner = c.ownerNames(ctx)
			}
			ownerLoaded = true
		}
		return cachedOwner
	}

	var cachedKnown *known
	getKnown := func() *known {
		if cachedKnown != nil {
			return cachedKnown
		}
		c.St.Lock()
		k7 := entry.On(c.St.S.Switches, entry.K7WorldFacts)
		k7group := entry.On(c.St.S.Switches, entry.K7GroupByProject)
		var contacts []string
		for _, ct := range c.St.S.Contacts {
			if ct.Manual != "removed" {
				contacts = append(contacts, strings.TrimPrefix(ct.Person, "person:"))
			}
		}
		c.St.Unlock()
		slices.Sort(contacts)
		cachedKnown = c.fetchKnownEntities(ctx, k7, k7group, contacts)
		return cachedKnown
	}

	// ---- S01_items_age: item promotion and ageing ----------------------------------------------------------------
	if !cp.HasCompleted(StageS01ItemsAge) {
		if err := checkBoundary(StageS01ItemsAge); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS01ItemsAge)); err != nil {
			return nil, err
		}
		w.setProgress(StageS01ItemsAge, 0, 1, "")
		c.St.Lock()
		releaseItems, ierr := c.St.AcquireItems()
		if ierr != nil {
			c.St.Unlock()
			return nil, ierr
		}
		for _, it := range c.St.MutateItems() {
			if it.FirstSeen > today {
				continue
			}
			before := it.Status
			if weekItem(it, days) {
				it.Sources = sources(it.Evidence) // counted again under the current rule (distinct chats, mirrors once)
				promote(it)
			}
			switch it.Class {
			case store.Practice:
				if (it.Status == "recurring" || it.Status == "established") && it.LastSeen < addDays(today, -56) && !it.Pinned {
					it.Status = "dormant"
				}
			case store.Fact:
				if it.Status == "active" && !it.Pinned && it.LastSeen < addDays(today, -c.Config().StaleDays) {
					it.Status = "stale"
				}
			}
			if it.Status != before {
				run.Counts["status_"+it.Status]++
			}
		}
		releaseItems()
		err = w.finishStageLocked(StageS01ItemsAge, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.setProgress(StageS01ItemsAge, 1, 1, "")
		w.logHeartbeat(StageS01ItemsAge)
		if err := w.invokeHook(StageS01ItemsAge); err != nil {
			return nil, err
		}
	}

	// ---- S02_consolidate: legacy migrate + unlocked pending-entry consolidation + single full settleAll ---------
	if !cp.HasCompleted(StageS02Consolidate) {
		if err := checkBoundary(StageS02Consolidate); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS02Consolidate)); err != nil {
			return nil, err
		}
		if !dry {
			memguard.EnsureHeadroomForLiveHeap(0)
		}
		w.setProgress(StageS02Consolidate, 0, 1, "")
		c.St.Lock()
		c.St.BeginEventBatch()
		if rep, merr := c.Migrate(); merr != nil {
			run.Notes = append(run.Notes, "迁移旧判断层："+merr.Error())
		} else {
			run.Counts["migrated_new"] = rep.New
		}
		if eerr := c.St.EndEventBatch(); eerr != nil {
			c.logf("weekly migrate event flush: %v", eerr)
		}
		c.St.Unlock()

		if cerr := c.consolidateUnlocked(ctx, m, today, run, !dry); cerr != nil {
			if errors.Is(cerr, ErrBackgroundPaused) {
				return nil, w.pauseAtBoundary(StageS02Consolidate)
			}
			if isCancelErr(cerr) || ctx.Err() != nil {
				w.saveOnCancel(StageS02Consolidate)
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				return nil, cerr
			}
			c.St.Lock()
			run.Notes = append(run.Notes, "整理没做完："+cerr.Error())
			c.St.Unlock()
		}
		c.St.Lock()
		err = w.finishStageLocked(StageS02Consolidate, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.setProgress(StageS02Consolidate, 1, 1, "")
		w.logHeartbeat(StageS02Consolidate)
		if err := w.invokeHook(StageS02Consolidate); err != nil {
			return nil, err
		}
	}

	// ---- S03_merge_classes: Dormant excluded + MergeGroupSigs delta skip + <=4 workers + every-5-batch commit ----
	if !cp.HasCompleted(StageS03MergeClasses) {
		if err := checkBoundary(StageS03MergeClasses); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS03MergeClasses)); err != nil {
			return nil, err
		}
		w.setProgress(StageS03MergeClasses, 0, 1, "")
		if m == nil {
			c.St.Lock()
			run.Notes = append(run.Notes, "模型不可用：本周没有升抽象层，也没有做影响复核")
			err = w.finishStageLocked(StageS03MergeClasses, true)
			c.St.Unlock()
			if err != nil {
				return nil, err
			}
		} else {
			if merr := c.runMergeClasses(ctx, m, today, run, w, true); merr != nil {
				var hookErr weeklyHookError
				if errors.As(merr, &hookErr) {
					return nil, hookErr.err
				}
				var commitErr weeklyCommitError
				if errors.As(merr, &commitErr) {
					return nil, commitErr.err
				}
				if errors.Is(merr, ErrBackgroundPaused) {
					return nil, w.pauseAtBoundary(StageS03MergeClasses)
				}
				if isCancelErr(merr) || ctx.Err() != nil {
					w.saveOnCancel(StageS03MergeClasses)
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, merr
				}
				c.St.Lock()
				run.Notes = append(run.Notes, "类的合并没做完："+merr.Error())
				c.St.Unlock()
			}
			c.St.Lock()
			err = w.finishStageLocked(StageS03MergeClasses, true)
			c.St.Unlock()
			if err != nil {
				return nil, err
			}
		}
		if !dry {
			memguard.Reclaim("weekly:S03")
		}
		w.logHeartbeat(StageS03MergeClasses)
		if err := w.invokeHook(StageS03MergeClasses); err != nil {
			return nil, err
		}
	}

	// ---- S04_lift_abstracts: lock-free abstract gate + targeted settlement ---------------------------------------
	if !cp.HasCompleted(StageS04LiftAbstracts) {
		if err := checkBoundary(StageS04LiftAbstracts); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS04LiftAbstracts)); err != nil {
			return nil, err
		}
		w.setProgress(StageS04LiftAbstracts, 0, 1, "")
		if m != nil {
			if aerr := c.runLiftAbstracts(ctx, m, today, run, w, true); aerr != nil {
				if errors.Is(aerr, ErrBackgroundPaused) {
					return nil, w.pauseAtBoundary(StageS04LiftAbstracts)
				}
				if isCancelErr(aerr) || ctx.Err() != nil {
					w.saveOnCancel(StageS04LiftAbstracts)
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, aerr
				}
				c.St.Lock()
				run.Notes = append(run.Notes, "抽象层没做完："+aerr.Error())
				c.St.Unlock()
			}
		}
		c.St.Lock()
		err = w.finishStageLocked(StageS04LiftAbstracts, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.setProgress(StageS04LiftAbstracts, 1, 1, "")
		w.logHeartbeat(StageS04LiftAbstracts)
		if err := w.invokeHook(StageS04LiftAbstracts); err != nil {
			return nil, err
		}
	}

	// ---- S05_review_impact: <=4 workers + every-10-batch commit + targeted settlement ----------------------------
	if !cp.HasCompleted(StageS05ReviewImpact) {
		if err := checkBoundary(StageS05ReviewImpact); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS05ReviewImpact)); err != nil {
			return nil, err
		}
		w.setProgress(StageS05ReviewImpact, 0, 1, "")
		if m != nil {
			if rerr := c.runReviewImpact(ctx, m, today, run, w, true); rerr != nil {
				var hookErr weeklyHookError
				if errors.As(rerr, &hookErr) {
					return nil, hookErr.err
				}
				var commitErr weeklyCommitError
				if errors.As(rerr, &commitErr) {
					return nil, commitErr.err
				}
				if errors.Is(rerr, ErrBackgroundPaused) {
					return nil, w.pauseAtBoundary(StageS05ReviewImpact)
				}
				if isCancelErr(rerr) || ctx.Err() != nil {
					w.saveOnCancel(StageS05ReviewImpact)
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, rerr
				}
				c.St.Lock()
				run.Notes = append(run.Notes, "影响复核没做完："+rerr.Error())
				c.St.Unlock()
			}
		}
		c.St.Lock()
		err = w.finishStageLocked(StageS05ReviewImpact, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		// Release the S02-S05 full-corpus lease before reclaiming so cold entries re-tier and
		// hydrated entries re-dehydrate before S06-S10 run.
		leases.release()
		if !dry {
			memguard.Reclaim("weekly:S05")
		}
		w.logHeartbeat(StageS05ReviewImpact)
		if err := w.invokeHook(StageS05ReviewImpact); err != nil {
			return nil, err
		}
	}
	// Ensure any full-corpus lease held by earlier stages is released before narrow stages S06+.
	leases.release()

	// ---- S06_items_consolidate: on-demand Done + lock-free item cluster consolidation ----------------------------
	if !cp.HasCompleted(StageS06ItemsConsolidate) {
		if err := checkBoundary(StageS06ItemsConsolidate); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS06ItemsConsolidate)); err != nil {
			return nil, err
		}
		w.setProgress(StageS06ItemsConsolidate, 0, 1, "")
		if serr := c.consolidateItemsUnlocked(ctx, m, week, days, run, !dry); serr != nil {
			if errors.Is(serr, ErrBackgroundPaused) {
				return nil, w.pauseAtBoundary(StageS06ItemsConsolidate)
			}
			if isCancelErr(serr) || ctx.Err() != nil {
				w.saveOnCancel(StageS06ItemsConsolidate)
			}
			return nil, serr
		}
		c.St.Lock()
		err = w.finishStageLocked(StageS06ItemsConsolidate, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.setProgress(StageS06ItemsConsolidate, 1, 1, "")
		w.logHeartbeat(StageS06ItemsConsolidate)
		if err := w.invokeHook(StageS06ItemsConsolidate); err != nil {
			return nil, err
		}
	}

	// ---- S07_graph_age: stale graph assertions & same-name node merge proposals ----------------------------------
	if !cp.HasCompleted(StageS07GraphAge) {
		if err := checkBoundary(StageS07GraphAge); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS07GraphAge)); err != nil {
			return nil, err
		}
		w.setProgress(StageS07GraphAge, 0, 1, "")
		owner := getOwner()
		c.St.Lock()
		b := c.builder(today, owner)
		run.Counts["graph_staled"] = b.Age(today, c.Config().StaleDays, addDays)
		for _, pair := range b.SameNameCandidates() {
			from, into := c.St.S.Graph.Nodes[pair[0]], c.St.S.Graph.Nodes[pair[1]]
			c.propose("graph_merge", fmt.Sprintf("「%s」和「%s」可能是同一个%s", from.Name, into.Name, from.Type),
				"名字相同；合并只影响图谱，能撤销", "graph/"+from.ID, Change{From: from.ID, Into: into.ID}, nil, nil, "")
			run.Counts["proposal_graph_merge"]++
		}
		err = w.finishStageLocked(StageS07GraphAge, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.setProgress(StageS07GraphAge, 1, 1, "")
		w.logHeartbeat(StageS07GraphAge)
		if err := w.invokeHook(StageS07GraphAge); err != nil {
			return nil, err
		}
	}

	// ---- S08_reconcile: dedup + non-KB filter + 4-way lock-free kb.get + single streaming forget -----------------
	if !cp.HasCompleted(StageS08Reconcile) {
		if err := checkBoundary(StageS08Reconcile); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS08Reconcile)); err != nil {
			return nil, err
		}
		w.setProgress(StageS08Reconcile, 0, 1, "")
		reconciled, transientErrs, rerr := c.reconcileExec(ctx, true)
		if rerr != nil {
			if isCancelErr(rerr) || ctx.Err() != nil {
				w.saveOnCancel(StageS08Reconcile)
			}
			return nil, rerr
		}
		c.St.Lock()
		run.Counts["reconciled"] = reconciled
		if transientErrs > 0 {
			run.Counts["reconcile_transient_errors"] = transientErrs
		}
		err = w.finishStageLocked(StageS08Reconcile, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		if !dry {
			memguard.Reclaim("weekly:S08")
		}
		w.setProgress(StageS08Reconcile, 1, 1, "")
		w.logHeartbeat(StageS08Reconcile)
		if err := w.invokeHook(StageS08Reconcile); err != nil {
			return nil, err
		}
	}

	// ---- S09_health_propose: lock-free KB reads -> short-lock health + proposePins + proposeWorld ----------------
	if !cp.HasCompleted(StageS09HealthPropose) {
		if err := checkBoundary(StageS09HealthPropose); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS09HealthPropose)); err != nil {
			return nil, err
		}
		w.setProgress(StageS09HealthPropose, 0, 1, "")
		owner := getOwner()
		kb := c.fetchHealthKB(ctx)
		k := getKnown()
		c.St.Lock()
		releaseItems, ierr := c.St.AcquireItems()
		if ierr != nil {
			c.St.Unlock()
			return nil, ierr
		}
		findings = c.applyHealthLocked(kb, owner, today, run)
		cp.Findings = slices.Clone(findings)
		c.proposePinsWithKnown(days, k, nil, run)
		releaseItems()
		c.proposeWorldWithKnown(days, k, nil, run)
		err = w.finishStageLocked(StageS09HealthPropose, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.setProgress(StageS09HealthPropose, 1, 1, "")
		w.logHeartbeat(StageS09HealthPropose)
		if err := w.invokeHook(StageS09HealthPropose); err != nil {
			return nil, err
		}
	}
	// Release all S02-S09 leases (including cold tier and unrelated ledgers) before entering S10 so
	// ReleaseLedger triggers re-dehydration and the cold tier re-tiers cleanly.
	leases.release()

	// ---- S10_weekly_people: lock-free rhythm + Focus Roster cards + person page proposals ------------------------
	if !cp.HasCompleted(StageS10WeeklyPeople) {
		if err := checkBoundary(StageS10WeeklyPeople); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS10WeeklyPeople)); err != nil {
			return nil, err
		}
		w.setProgress(StageS10WeeklyPeople, 0, 1, "")
		k := getKnown()
		if perr := c.weeklyPeopleUnlocked(ctx, m, days, k, run, w); perr != nil {
			var commitErr weeklyCommitError
			if errors.As(perr, &commitErr) {
				return nil, commitErr.err
			}
			if errors.Is(perr, ErrBackgroundPaused) {
				return nil, w.pauseAtBoundary(StageS10WeeklyPeople)
			}
			if isCancelErr(perr) || ctx.Err() != nil {
				w.saveOnCancel(StageS10WeeklyPeople)
			}
			return nil, perr
		}
		c.St.Lock()
		err = w.finishStageLocked(StageS10WeeklyPeople, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.logHeartbeat(StageS10WeeklyPeople)
		if err := w.invokeHook(StageS10WeeklyPeople); err != nil {
			return nil, err
		}
	}

	// ---- S11_auto_apply_finalize: spot check + batched WAL autoApply + expire + finalize Runs --------------------
	// NOTE: weekly-checkpoint.json is intentionally KEPT after S11 so any crash during S12 resumes remaining
	// S12a/S12b/S12c sub-stages without re-running S01–S11 or skipping portrait.Refresh.
	if !cp.HasCompleted(StageS11AutoApplyFinalize) {
		if err := checkBoundary(StageS11AutoApplyFinalize); err != nil {
			return nil, err
		}
		if err := leases.transition(weeklyStageLeaseSpec(StageS11AutoApplyFinalize)); err != nil {
			return nil, err
		}
		w.setProgress(StageS11AutoApplyFinalize, 0, 1, "")
		c.St.Lock()
		releaseSampleItems, ierr := c.St.AcquireItems()
		if ierr != nil {
			c.St.Unlock()
			return nil, ierr
		}
		c.sample(week, days)
		releaseSampleItems()
		c.St.Unlock()

		applied := c.autoApplyWithLock(ctx, run.ID, !dry, true)
		if err := checkBoundary(StageS11AutoApplyFinalize); err != nil {
			return nil, err
		}

		c.St.Lock()
		run.Counts["auto_applied"] = applied
		run.Counts["expired"] = c.expire()
		c.afterWeekly(week, days, run, dry) // the correction ledger's spot check (curate/exits.go)
		usage.Flush(c.St)
		run.Counts["model_calls"] = w.totalModelCalls()
		run.Tokens = 0
		for _, u := range c.St.S.Usage {
			if u.Day >= days[0] && u.Day <= today {
				run.Tokens += u.In + u.Out
			}
		}
		run.Finished = c.now().UTC().Format(time.RFC3339)
		releaseReportItems, rerr := c.St.AcquireItems()
		if rerr == nil {
			run.Report = c.weeklyReport(week, days, run, findings)
			releaseReportItems()
		} else {
			run.Report = c.weeklyReport(week, days, run, findings)
		}
		c.St.S.Runs = upsertRunLocked(c.St.S.Runs, run)
		err = w.finishStageLocked(StageS11AutoApplyFinalize, true)
		c.St.Unlock()
		if err != nil {
			return nil, err
		}
		w.setProgress(StageS11AutoApplyFinalize, 1, 1, "")
		w.logHeartbeat(StageS11AutoApplyFinalize)
		if err := w.invokeHook(StageS11AutoApplyFinalize); err != nil {
			return nil, err
		}
	}

	// ---- S12_synth_post_weekly: S12a_synth -> S12b_ledger_map -> S12c_portrait_refresh ---------------------------
	if !dry && !cp.HasCompleted(StageS12SynthPostWeekly) {
		if !cp.HasCompleted(StageS12aSynth) {
			if err := checkBoundary(StageS12aSynth); err != nil {
				return nil, err
			}
			if err := leases.transition(weeklyStageLeaseSpec(StageS12aSynth)); err != nil {
				return nil, err
			}
			w.setProgress(StageS12aSynth, 0, 3, "")
			if _, serr := c.runSynthForWeekly(ctx, today, run.ID, dry); serr != nil {
				if errors.Is(serr, ErrBackgroundPaused) {
					return nil, w.pauseAtBoundary(StageS12aSynth)
				}
				if isCancelErr(serr) || ctx.Err() != nil {
					w.saveOnCancel(StageS12aSynth)
				}
				return nil, serr
			}
			c.St.Lock()
			err = w.finishStageLocked(StageS12aSynth, true)
			c.St.Unlock()
			if err != nil {
				return nil, err
			}
			w.setProgress(StageS12aSynth, 1, 3, "")
			w.logHeartbeat(StageS12aSynth)
			if err := w.invokeHook(StageS12aSynth); err != nil {
				return nil, err
			}
		}

		// Release S12a full-corpus lease before S12b/S12c so post-weekly ledger.Map and portrait.Refresh
		// observe the re-tiered slim hot snapshot.
		leases.release()

		if !cp.HasCompleted(StageS12bLedgerMap) {
			if err := checkBoundary(StageS12bLedgerMap); err != nil {
				return nil, err
			}
			if err := leases.transition(weeklyStageLeaseSpec(StageS12bLedgerMap)); err != nil {
				return nil, err
			}
			w.setProgress(StageS12bLedgerMap, 1, 3, "")
			if c.PostWeekly != nil && c.PostWeekly.LedgerMap != nil {
				if lerr := c.PostWeekly.LedgerMap(ctx, today); lerr != nil {
					if errors.Is(lerr, ErrBackgroundPaused) {
						return nil, w.pauseAtBoundary(StageS12bLedgerMap)
					}
					if isCancelErr(lerr) || ctx.Err() != nil {
						w.saveOnCancel(StageS12bLedgerMap)
					}
					return nil, lerr
				}
			}
			c.St.Lock()
			err = w.finishStageLocked(StageS12bLedgerMap, true)
			c.St.Unlock()
			if err != nil {
				return nil, err
			}
			w.setProgress(StageS12bLedgerMap, 2, 3, "")
			w.logHeartbeat(StageS12bLedgerMap)
			if err := w.invokeHook(StageS12bLedgerMap); err != nil {
				return nil, err
			}
		}

		if !cp.HasCompleted(StageS12cPortraitRefresh) {
			if err := checkBoundary(StageS12cPortraitRefresh); err != nil {
				return nil, err
			}
			if err := leases.transition(weeklyStageLeaseSpec(StageS12cPortraitRefresh)); err != nil {
				return nil, err
			}
			w.setProgress(StageS12cPortraitRefresh, 2, 3, "")
			if c.PostWeekly != nil && c.PostWeekly.PortraitRefresh != nil {
				if perr := c.PostWeekly.PortraitRefresh(ctx, today); perr != nil {
					if errors.Is(perr, ErrBackgroundPaused) {
						return nil, w.pauseAtBoundary(StageS12cPortraitRefresh)
					}
					if isCancelErr(perr) || ctx.Err() != nil {
						w.saveOnCancel(StageS12cPortraitRefresh)
					}
					return nil, perr
				}
			}
			c.St.Lock()
			cp.MarkCompleted(StageS12cPortraitRefresh)
			cp.MarkCompleted(StageS12SynthPostWeekly)
			cp.Stage = StageS12SynthPostWeekly
			err = w.commitLocked(true)
			c.St.Unlock()
			if err != nil {
				return nil, err
			}
			w.setProgress(StageS12cPortraitRefresh, 3, 3, "")
			w.logHeartbeat(StageS12cPortraitRefresh)
			if err := w.invokeHook(StageS12cPortraitRefresh); err != nil {
				return nil, err
			}
		} else {
			// Guard against legacy partial state where S12c completed without parent marker.
			c.St.Lock()
			err = w.finishStageLocked(StageS12SynthPostWeekly, true)
			c.St.Unlock()
			if err != nil {
				return nil, err
			}
		}
	}

	// Release any remaining per-stage lease before final compaction and reclaim.
	leases.release()

	// Only delete weekly-checkpoint.json once BOTH S11 and S12 (including S12a/S12b/S12c) are complete.
	if !dry && cp.HasCompleted(StageS11AutoApplyFinalize) && cp.HasCompleted(StageS12SynthPostWeekly) {
		// The weekly compaction: history past its hot window (digests, rejections, decided proposals, old run
		// reports, skipped digs, the Done ledger) moves to the archive, so state.json does not grow back.
		// A state that was never compacted (small, or a test's) stays a single file: the archive starts with the
		// first compact-state run, and from then on every weekly pass keeps it compact.
		if c.St.Dir != "" && (c.St.HasDoneIndex() || c.St.HasItemsSidecar() || c.St.HasColdTier()) {
			c.St.Lock()
			if crep, cerr := c.St.CompactState(today, false); cerr != nil {
				c.logf("weekly compaction: %v", cerr)
			} else if crep != nil {
				c.logf("weekly compaction as of %s: digests %d, rejections %d, proposals %d, digs %d, run reports %d archived",
					today, crep.DigestsArchived, crep.RejectionsArchived, crep.ProposalsArchived, crep.DigsArchived, crep.RunReportsArchived)
			}
			c.St.Unlock()
		}
		if rerr := RemoveWeeklyCheckpoint(c.St.Dir); rerr != nil {
			c.logf("remove weekly checkpoint: %v", rerr)
		}
		memguard.Reclaim("weekly")
	}

	// If resumed after S11, return the finalized weekly Run stored in c.St.S.Runs.
	c.St.Lock()
	var finalized *store.Run
	for _, r := range c.St.S.Runs {
		if r != nil && r.ID == cp.RunID {
			finalized = r
			break
		}
	}
	c.St.Unlock()
	if finalized != nil {
		return finalized, nil
	}
	return run, nil
}

// consolidateItemsUnlocked runs S06_items_consolidate with on-demand Done loading and lock-free model calls.
func (c *Curator) consolidateItemsUnlocked(ctx context.Context, m model.Model, week string, days []string, run *store.Run, checkPause bool) error {
	type clusterJob struct {
		ids       []string
		reqBody   string
		key       string
		needModel bool
		out       schema.WeeklyOutput
		rawResp   string
		modelErr  error
	}

	c.St.Lock()
	releaseDone, err := c.St.AcquireDone()
	if err != nil {
		c.St.Unlock()
		return err
	}
	releaseItems, err := c.St.AcquireItems()
	if err != nil {
		releaseDone()
		c.St.Unlock()
		return err
	}
	var jobs []clusterJob
	for _, class := range []string{store.Fact, store.Practice, store.Knowledge} {
		for _, cl := range c.clusters(class, days) {
			in := schema.WeeklyInput{Week: week, Class: class, Language: c.language()}
			ids := make([]string, 0, len(cl))
			for _, it := range cl {
				ids = append(ids, it.ID)
				e := schema.WeeklyEntry{ID: it.ID, Claim: it.Claim, About: it.About, Days: it.Days, Sources: it.Sources, Status: it.Status, Pinned: it.Pinned, Valid: it.When}
				for _, ev := range it.Evidence {
					if len(e.Quotes) < 4 {
						e.Quotes = append(e.Quotes, ev.Quote)
					}
				}
				in.Items = append(in.Items, e)
			}
			body := schema.Must(in)
			key := hash("weekly", week, body, schema.WeeklyPrompt)[:20]
			_, doneOK, doneErr := c.St.DoneGet(key)
			if doneErr != nil {
				releaseDone()
				releaseItems()
				c.St.Unlock()
				return doneErr
			}
			needModel := m != nil && !doneOK
			jobs = append(jobs, clusterJob{ids: ids, reqBody: body, key: key, needModel: needModel})
		}
	}
	releaseItems()
	releaseDone()
	c.St.Unlock()

	if len(jobs) == 0 {
		return nil
	}
	modelJobs := 0
	for i := range jobs {
		if jobs[i].needModel {
			modelJobs++
		}
	}
	cacheWeekly := model.BatchCache("weekly", modelJobs >= 2)

	// Execute model calls completely lock-free.
	for i := range jobs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if checkPause && c.BackgroundPaused() {
			return ErrBackgroundPaused
		}
		if !jobs[i].needModel {
			continue
		}
		resp, merr := m.Complete(ctx, model.Request{Step: "weekly", Tier: tier(c.Config().WeeklyTier), System: prompts.Weekly,
			User: jobs[i].reqBody, MaxTokens: 4000, Schema: prompts.WeeklySchema, CacheSystem: cacheWeekly})
		if merr != nil {
			jobs[i].modelErr = merr
		} else if uerr := json.Unmarshal([]byte(resp.Text), &jobs[i].out); uerr != nil {
			jobs[i].modelErr = fmt.Errorf("answer not readable: %w", uerr)
		} else {
			jobs[i].rawResp = resp.Text
		}
	}

	// Apply cluster merges/conflicts under a short lock with on-demand Done and Items.
	c.St.Lock()
	defer c.St.Unlock()
	releaseDone, err = c.St.AcquireDone()
	if err != nil {
		return err
	}
	defer releaseDone()
	releaseItems, err = c.St.AcquireItems()
	if err != nil {
		return err
	}
	defer releaseItems()
	items := c.St.MutateItems()

	for i := range jobs {
		jb := &jobs[i]
		cl := make([]*store.Item, 0, len(jb.ids))
		byID := map[string]*store.Item{}
		for _, id := range jb.ids {
			if it := items[id]; it != nil && it.Status != "merged" && it.Status != "rejected" && it.Status != "superseded" {
				cl = append(cl, it)
				byID[id] = it
			}
		}
		if len(cl) < 2 {
			continue
		}
		out := jb.out
		if jb.needModel {
			if jb.rawResp != "" {
				raw, _ := c.St.PutRaw(jb.key, []byte(jb.rawResp))
				c.St.PutDone(&store.Done{Key: jb.key, Step: "weekly", Day: week, At: c.now().UTC().Format(time.RFC3339), Raw: raw, Prompt: schema.WeeklyPrompt, Ruleset: schema.Ruleset})
			} else {
				if jb.modelErr != nil && !errors.Is(jb.modelErr, model.ErrUnavailable) {
					run.Notes = append(run.Notes, "周级合并：模型出错 "+jb.modelErr.Error())
				}
				if jb.modelErr != nil {
					out = deterministicMerges(cl)
				}
			}
		} else if m == nil {
			out = deterministicMerges(cl)
		}
		c.applyItemClusterLocked(byID, out, run)
	}
	return nil
}

func (c *Curator) applyItemClusterLocked(byID map[string]*store.Item, out schema.WeeklyOutput, run *store.Run) {
	for _, mg := range out.Merges {
		keep := byID[mg.Keep]
		if keep == nil {
			continue
		}
		for _, d := range mg.Drop {
			drop := byID[d]
			if drop == nil || drop == keep || drop.Pinned {
				continue // never invented, never a pinned item dropped
			}
			drop.Status, drop.MergedInto = "merged", keep.ID
			for _, e := range drop.Evidence {
				if !slices.ContainsFunc(keep.Evidence, func(x store.Evidence) bool { return x.Chat == e.Chat && x.Day == e.Day && x.N == e.N }) {
					keep.Evidence = append(keep.Evidence, e)
				}
			}
			for _, dd := range drop.Days {
				if !slices.Contains(keep.Days, dd) {
					keep.Days = append(keep.Days, dd)
				}
			}
			for _, w := range drop.Weeks {
				if !slices.Contains(keep.Weeks, w) {
					keep.Weeks = append(keep.Weeks, w)
				}
			}
			sort.Strings(keep.Days)
			sort.Strings(keep.Weeks)
			run.Counts["merged"]++
		}
		keep.Sources = sources(keep.Evidence)
		// A rewording is accepted only when it stays close to one of the merged claims.
		if mg.Claim != "" && !keep.Pinned && norm.Jaccard(mg.Claim, keep.Claim) >= 0.5 {
			keep.Claim = mg.Claim
		}
		promote(keep)
	}
	for _, cf := range out.Conflicts {
		var ids []string
		var ev []store.Evidence
		for _, id := range cf.IDs {
			if it := byID[id]; it != nil && it.Status != "merged" {
				ids = append(ids, id)
				ev = append(ev, it.Evidence...)
			}
		}
		if len(ids) < 2 {
			continue
		}
		sort.Strings(ids)
		c.propose("item_conflict", "两条说法对不上："+byID[ids[0]].Claim, cf.Reason, "items/"+ids[0], Change{IDs: ids}, ids, ev, "")
		run.Counts["proposal_item_conflict"]++
	}
}

// clusters groups a class's live items of the week (seen on one of its days) that read alike (bigram Jaccard ≥ 0.6,
// or ≥ 0.4 about the same entity).
func (c *Curator) clusters(class string, days []string) [][]*store.Item {
	items := c.St.S.ItemsBy(class, func(it *store.Item) bool {
		return it.Status != "merged" && it.Status != "rejected" && it.Status != "superseded" && weekItem(it, days)
	})
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if parent[x] == "" || parent[x] == x {
			return x
		}
		parent[x] = find(parent[x])
		return parent[x]
	}
	for i, a := range items {
		for _, bb := range items[i+1:] {
			j := norm.Jaccard(a.Claim, bb.Claim)
			if j >= 0.6 || (j >= 0.4 && a.About != "" && norm.Q(a.About) == norm.Q(bb.About)) {
				parent[find(a.ID)] = find(bb.ID)
			}
		}
	}
	groups := map[string][]*store.Item{}
	for _, it := range items {
		if _, ok := parent[it.ID]; ok || slices.ContainsFunc(items, func(o *store.Item) bool { return parent[o.ID] == it.ID }) {
			groups[find(it.ID)] = append(groups[find(it.ID)], it)
		}
	}
	var out [][]*store.Item
	for _, g := range groups {
		if len(g) >= 2 {
			out = append(out, g)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i][0].ID < out[j][0].ID })
	return out
}

// deterministicMerges: without a model, only near-identical wording (Jaccard ≥ 0.85) is merged.
func deterministicMerges(cl []*store.Item) schema.WeeklyOutput {
	var out schema.WeeklyOutput
	sort.Slice(cl, func(i, j int) bool {
		if cl[i].Sources != cl[j].Sources {
			return cl[i].Sources > cl[j].Sources
		}
		return cl[i].ID < cl[j].ID
	})
	keep := cl[0]
	mg := schema.Merge{Keep: keep.ID}
	for _, it := range cl[1:] {
		if norm.Jaccard(it.Claim, keep.Claim) >= 0.85 {
			mg.Drop = append(mg.Drop, it.ID)
		}
	}
	if len(mg.Drop) > 0 {
		out.Merges = append(out.Merges, mg)
	}
	return out
}

var classLabel = map[string]string{store.Fact: "事实", store.Practice: "做事方式", store.Knowledge: "知识"}

// weekItem says whether an item was seen on one of the week's days.
func weekItem(it *store.Item, days []string) bool {
	return slices.ContainsFunc(it.Days, func(d string) bool { return d >= days[0] && d <= days[6] })
}

// proposePins proposes recording ready items of the week as confirmed facts (pinned) on the person or project they
// are about. Ready is an active fact or piece of knowledge, or an established practice, from at least two
// independent sources: one chat's word is never pinned. An item that is about no known person or project is not
// pinned anywhere: a chat is a source, not what the item is about. The hub keeps pinned text through its own
// rewrites and shows it to the assistant.
func (c *Curator) proposePins(ctx context.Context, days []string, run *store.Run) {
	c.proposePinsWithKnown(days, nil, func() *known { return c.knownEntities(ctx) }, run)
}

// proposePinsWithKnown proposes recording ready items using pre-fetched known entities (zero RPCs when k != nil).
func (c *Curator) proposePinsWithKnown(days []string, k *known, loadKnown func() *known, run *store.Run) {
	ready := c.St.S.ItemsBy("", func(it *store.Item) bool {
		if it.Pinned || len(it.Flags) > 0 || !weekItem(it, days) || (sources(it.Evidence) < 2 && !ownKept(it)) {
			return false
		}
		return (it.Class != store.Practice && it.Status == "active") || (it.Class == store.Practice && it.Status == "established")
	})
	sort.SliceStable(ready, func(i, j int) bool { return ready[i].Sources > ready[j].Sources })
	n := 0
	for _, it := range ready {
		if n >= PinsPerWeek {
			break
		}
		if k == nil && loadKnown != nil {
			k = loadKnown()
		}
		if k == nil {
			continue
		}
		target := pinTarget(it, k)
		if target == "" {
			continue
		}
		kind, id, _ := strings.Cut(target, "/")
		e := it.Evidence[0]
		line := fmt.Sprintf("- %s：%s（%s %s #%d）", classLabel[it.Class], it.Claim, refName(e.Chat), e.Day, e.N)
		p := c.propose("pin_"+it.Class, classLabel[it.Class]+"："+it.Claim, fmt.Sprintf("写进「%s」的已确认事实；%d 个独立来源", target, it.Sources),
			target, Change{Update: &wire.KBUpdateParams{Kind: kind, ID: id}, PinLine: line}, []string{it.ID}, it.Evidence, "")
		if p.Created == c.today() {
			n++
			run.Counts["proposal_pin_"+it.Class]++
		}
	}
}

func refName(ref string) string {
	_, id, _ := strings.Cut(ref, "/")
	return id
}

// pinTarget: the person or project an item is about, when the knowledge base has it: named by id
// ("people/<id>", "projects/<id>"), or by a name exactly one known person or project goes by. Anything else (a
// chat, a document, a name nobody or several have) is no target: there is no fallback to the chat the evidence is
// from.
func pinTarget(it *store.Item, k *known) string {
	about := strings.TrimSpace(it.About)
	if kind, id, ok := strings.Cut(about, "/"); ok {
		switch {
		case kind == "people" && k.people[id] != "", kind == "projects" && k.projects[id] != "":
			return about
		}
		return ""
	}
	if refs := k.byName[norm.Q(about)]; about != "" && len(refs) == 1 {
		return refs[0]
	}
	return ""
}

func (c *Curator) sample(week string, days []string) {
	if len(c.St.S.Samples[week]) > 0 {
		return
	}
	pool := c.St.S.ItemsBy("", func(it *store.Item) bool {
		return weekItem(it, days) && it.Status != "merged"
	})
	seed := int64(0)
	for _, r := range week {
		seed = seed*31 + int64(r)
	}
	rnd := rand.New(rand.NewSource(seed))
	rnd.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	var ids []string
	for i := 0; i < len(pool) && i < 10; i++ {
		ids = append(ids, pool[i].ID)
	}
	if c.St.S.Samples == nil {
		c.St.S.Samples = map[string][]string{}
	}
	c.St.S.Samples[week] = ids
	c.St.MarkLedgerDirty(store.LedgerDomainTelemetry)
}

// Judge records a spot-check verdict on an item; "wrong" also takes it out of use.
func (c *Curator) Judge(id, verdict string) error {
	c.St.Lock()
	defer c.St.Unlock()
	if c.DailyInFlight() {
		// The daily pass's transaction keeps the state off the disk until its commit: a change now (and any write to
		// the hub it makes) could be lost against the state.
		return ErrBusy
	}
	releaseItems, err := c.St.AcquireItems()
	if err != nil {
		return err
	}
	defer releaseItems()
	it := c.St.MutateItems()[id]
	if it == nil {
		return fmt.Errorf("没有 %s", id)
	}
	it.Verdict = verdict
	if verdict == "wrong" && !it.Pinned {
		it.Status = "rejected"
	}
	return c.St.Save()
}

// Revalidate checks stored raw answers again under the current rules, without calling the model: after a change
// to the checks, items are rebuilt from what the model said then. Lines are read again from the knowledge base.
func (c *Curator) Revalidate(ctx context.Context) (replayed int, err error) {
	// Capture the configured words once for the whole scan; callers may update
	// configuration while the store lock is held.
	private := c.Config().PrivateKeywords
	c.lockRun()
	defer c.runMu.Unlock()
	c.St.Lock()
	defer c.St.Unlock()
	releaseDone, err := c.St.AcquireDone()
	if err != nil {
		return 0, err
	}
	defer releaseDone()
	releaseItems, err := c.St.AcquireItems()
	if err != nil {
		return 0, err
	}
	defer releaseItems()
	releaseCold, cerr := c.holdCold()
	if cerr != nil {
		return 0, cerr
	}
	defer releaseCold()
	releaseLedgers, lerr := c.holdAllLedgers()
	if lerr != nil {
		return 0, lerr
	}
	defer releaseLedgers()
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()
	pendingDrainSeq, _, _ := c.drainLiveDeltaLocked()
	owner := c.ownerNames(ctx)
	k := c.knownEntities(ctx)
	run := &store.Run{ID: fmt.Sprintf("revalidate-%d", c.now().Unix()), Kind: "revalidate", Counts: map[string]int{}}
	c.beginRevalidateClaimsReread(schema.Ruleset, run.ID)
	defer c.releaseClaimsReread()
	// Stream the indexed Done set via the byte-offset index instead of the fully loaded map; each replayed
	// record's refreshed Ruleset is upserted through PutDone and flushed at release.
	readUnit := func(d *store.Done) (Unit, bool) {
		kind, id, _ := strings.Cut(d.Chat, "/")
		u, ok, err := c.unit(ctx, kind, wire.KBEntry{ID: id}, d.Day)
		if err != nil || !ok {
			return Unit{}, false
		}
		return u, true
	}
	rangeErr := c.St.RangeDone(func(d *store.Done) error {
		if d.Step != "daily" || d.Ruleset == schema.Ruleset {
			return nil
		}
		var (
			u        Unit
			unitRead bool
		)
		if len(private) > 0 {
			// An empty stored Shown cannot be distinguished from an authorization
			// stripped by the retention window, so the raw answer is not replayed.
			if len(d.Shown) == 0 {
				run.Counts["revalidate_privacy_skip_empty_shown"]++
				return nil
			}
			// Validate every historical line number against the current unit before
			// loading raw. A missing number may be a deleted or changed line, and a
			// private line may be repeated by the stored answer itself: either way
			// only a whole-record skip keeps raw text out of claims, digests and
			// rejection logs.
			var ok bool
			u, ok = readUnit(d)
			if !ok {
				return nil
			}
			unitRead = true
			byNumber := make(map[int]norm.Line, len(u.Lines))
			for _, l := range u.Lines {
				byNumber[l.N] = l
			}
			for _, n := range d.Shown {
				l, exists := byNumber[n]
				if !exists || triage.PrivateLine(l.Body, private) {
					run.Counts["revalidate_privacy_skip_tainted"]++
					return nil
				}
			}
		}
		raw, err := c.St.Raw(d.Raw)
		if err != nil {
			return nil
		}
		if _, perr := parseDailyOutput(raw); perr != nil {
			return nil
		}
		if !unitRead {
			var ok bool
			u, ok = readUnit(d)
			if !ok {
				return nil
			}
		}
		dec := triage.Decision{Chat: d.Chat, Shown: map[int]bool{}, Tier: d.Tier}
		for _, n := range d.Shown {
			dec.Shown[n] = true
		}
		c.ingest(c.builder(d.Day, owner), &u, dec, owner, k, string(raw), d, run, c.storedRewrite(d))
		c.finishUnitClaimsReread(d.Chat, d.Day, false)
		d.Ruleset = schema.Ruleset
		c.St.PutDone(d)
		replayed++
		return nil
	})
	if rangeErr != nil {
		return replayed, rangeErr
	}
	emptyShownSkips := run.Counts["revalidate_privacy_skip_empty_shown"]
	taintedSkips := run.Counts["revalidate_privacy_skip_tainted"]
	if skipped := emptyShownSkips + taintedSkips; skipped > 0 {
		// Counts only: never include a unit reference, line body or keyword here.
		c.logf("revalidate privacy: skipped %d daily record(s) with unverifiable shown lines (empty_shown=%d, tainted=%d)",
			skipped, emptyShownSkips, taintedSkips)
	}
	c.finishClaimsReread()
	return replayed, c.DrainAndCommitLiveDeltaLocked(pendingDrainSeq)
}
