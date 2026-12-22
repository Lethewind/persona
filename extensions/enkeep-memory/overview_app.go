package main

// The periodic cross-event overview in the app (internal/overview): when its passes run, the light refresh on every
// published snapshot, its entries in memory.entries, and the operations the tools start.
//
//   - weekly (L1): after the week's curation pass, before the weekly report, which waits for it;
//   - monthly (L2): on the first Monday of a month, after that week's overview, for the month before;
//   - L3: every snapshot the curator publishes (after a run, a mark, a delete, a forgotten source);
//   - a backtest (patterns built only from what came before a week, checked against the week's real choices) and a
//     blind spot check, when an operator asks for them (enkeep_overview_run).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/profile"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/signals"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Kinds of the overview's passes (app.start).
const (
	kindOverview      = "overview"
	kindOverviewMonth = "overview-month"
	kindBacktest      = "overview-backtest"
	kindAudit         = "overview-audit"
)

// overviewModelCheck validates a configured overview tier model id.
// It returns ("", true) when m names a forbidden model family, ("", false) when empty,
// and (trimmed, false) otherwise. It never substitutes a hardcoded provider model.
func overviewModelCheck(m string) (string, bool) {
	m = strings.TrimSpace(m)
	if m == "" {
		return "", false
	}
	if stance.IsForbiddenGPTModel(m) {
		return "", true
	}
	return m, false
}

// openOverview opens the overview's state beside the store and hooks the light refresh on the curator's snapshots. A
// file that cannot be read leaves the overview off (logged) rather than the extension down; the file is not touched.
func (a *app) openOverview(dir string) {
	h, err := overview.Open(dir)
	if err != nil {
		log.Printf("enkeep-memory: overview state not read, overview off until it is fixed: %v", err)
		return
	}
	a.ov = h
	a.c.OnPublish = a.onPublish
	a.c.ProfileInput = overview.OverviewBackedProvider{Snapshot: h.Snapshot}
}

// markNextPublishStartup marks the immediately following onPublish call as the initial
// startup publish emitted by init() after loading persisted state/ledger/overview/portrait.
func (a *app) markNextPublishStartup() {
	if a == nil {
		return
	}
	a.pubMu.Lock()
	a.pubNextStartup = true
	a.pubMu.Unlock()
}

func (a *app) clearStartupPublishState() {
	if a == nil {
		return
	}
	a.pubMu.Lock()
	a.pubCfgGen++
	a.pubNextStartup = false
	a.pubStartupState = nil
	a.pubMu.Unlock()
}

func (a *app) startupCfgChanged(startCfgGen uint64) bool {
	if a == nil {
		return false
	}
	a.pubMu.Lock()
	changed := a.pubCfgGen != startCfgGen
	a.pubMu.Unlock()
	return changed
}

// onPublish invalidates snapshot-keyed memory caches synchronously in O(1) time (safe while the caller holds
// c.St.Lock()) and enqueues the heavy ledger/overview/portrait/pool refresh into a lock-free, debounced,
// singleflight background worker keeping only the latest published snapshot.
func (a *app) onPublish(st *store.State) {
	if active, _ := a.wireApplicabilityFlags(); active {
		a.syncWirePlaceIndexProjectsSync(st)
	}
	// Publish runs after the primary state save; this also covers daily/weekly checkpoints and
	// people/contact writes that change the memory projection.
	a.invalidateMemoryCaches("curate")
	if a == nil || st == nil {
		return
	}
	a.cancelIdleReclaim()
	a.pubMu.Lock()
	if a.pubClosed {
		a.pubNextStartup = false
		a.pubStartupState = nil
		a.pubMu.Unlock()
		return
	}
	if a.pubNextStartup {
		a.pubNextStartup = false
		a.pubStartupState = st
		a.pubStartupCfgGen = a.pubCfgGen
	} else {
		a.pubStartupState = nil
	}
	a.pubLatest = st
	a.pubDirty = true
	a.pubGenQueued++
	if a.isDraining() {
		a.pubMu.Unlock()
		return
	}
	if !a.pubRunning && a.pubTimer == nil {
		delay := a.pubDebounce
		if delay == 0 {
			delay = publishRefreshDebounceDefault
		}
		if delay > 0 {
			a.pubTimer = time.AfterFunc(delay, a.kickPublishWorker)
		} else {
			a.pubRunning = true
			a.pubWG.Add(1)
			a.drain.activePub.Add(1)
			a.pubMu.Unlock()
			go a.runPublishWorker()
			return
		}
	}
	a.pubMu.Unlock()
}

func (a *app) notifyPubWaitersLocked() {
	if a.pubDoneCh != nil {
		close(a.pubDoneCh)
		a.pubDoneCh = nil
	}
}

func (a *app) kickPublishWorker() {
	a.pubMu.Lock()
	a.pubTimer = nil
	if a.pubClosed || a.pubRunning || !a.pubDirty || a.isDraining() {
		a.notifyPubWaitersLocked()
		a.pubMu.Unlock()
		return
	}
	a.pubRunning = true
	a.pubWG.Add(1)
	a.drain.activePub.Add(1)
	a.pubMu.Unlock()
	go a.runPublishWorker()
}

func (a *app) runPublishWorker() {
	defer a.drain.activePub.Add(-1)
	defer a.pubWG.Done()
	for {
		a.pubMu.Lock()
		if a.pubClosed || !a.pubDirty || a.isDraining() {
			a.pubRunning = false
			a.notifyPubWaitersLocked()
			a.pubMu.Unlock()
			return
		}
		st := a.pubLatest
		gen := a.pubGenQueued
		hook := a.onPublishRefreshHook
		isStartup := st != nil && st == a.pubStartupState
		startCfgGen := a.pubStartupCfgGen
		a.pubStartupState = nil
		a.pubLatest = nil
		a.pubDirty = false
		a.pubMu.Unlock()

		a.runPublishRefreshWithMode(st, isStartup, startCfgGen)
		if hook != nil {
			hook(st)
		}

		a.pubMu.Lock()
		if gen > a.pubGenDone {
			a.pubGenDone = gen
		}
		if a.pubClosed || !a.pubDirty || a.isDraining() {
			closed := a.pubClosed || a.isDraining()
			a.pubMu.Unlock()
			if !closed {
				a.reclaimOrScheduleIdle("publish_refresh")
			}
			a.pubMu.Lock()
			if a.pubClosed || !a.pubDirty || a.isDraining() {
				a.pubRunning = false
				a.notifyPubWaitersLocked()
				a.pubMu.Unlock()
				return
			}
			a.pubMu.Unlock()
			continue
		}
		a.notifyPubWaitersLocked()
		a.pubMu.Unlock()
	}
}

func (a *app) runPublishRefresh(st *store.State) {
	a.runPublishRefreshWithMode(st, false, 0)
}

func (a *app) runPublishRefreshWithMode(st *store.State, startupInitial bool, startCfgGen uint64) {
	if a.isClosed() || st == nil {
		return
	}
	defer st.AcquireServeTransient()()
	ledChanged := a.reloadLedgerChanged()
	if a.isClosed() {
		return
	}
	ovDiskChanged := a.reloadOverviewChanged()
	if a.isClosed() {
		return
	}
	ptDiskChanged := a.reloadPortraitFromDisk(a.stateDir())
	if a.isClosed() {
		return
	}
	if startupInitial && a.startupCfgChanged(startCfgGen) {
		startupInitial = false
	}
	// On the initial startup publish right after init() loaded fresh, config-consistent
	// persisted files, skip redundant overview/portrait refreshes when none of the sidecar
	// files changed on disk and no refresh-relevant UpdateConfig arrived. This preserves
	// immutable snapshot pointers so the first memory.entries RPC and warmMemoryPoolForSnapshot
	// coalesce in extrasSF and poolViewSF instead of racing a double build.
	if !startupInitial || ledChanged || ovDiskChanged || ptDiskChanged {
		a.overviewRefreshCore(st, false)
		if a.isClosed() {
			return
		}
		a.portraitRefreshLightCore(st, false)
		if a.isClosed() {
			return
		}
	}
	a.syncWirePlaceIndexForState(st)
	if a.isClosed() {
		return
	}
	a.warmMemoryPoolForSnapshot(st)
}

func (a *app) reloadOverviewChanged() bool {
	if a == nil || a.ov == nil {
		return false
	}
	reloaded, err := a.ov.Reload()
	if err != nil {
		log.Printf("enkeep-memory: overview reload: %v", err)
		return false
	}
	if reloaded {
		a.ovRefreshMu.Lock()
		a.ovRefreshValid = false
		a.ovRefreshMu.Unlock()
		a.invalidateMemoryCaches("curate")
		return true
	}
	return false
}

// DrainPublish flushes any debounced or in-flight async onPublish refresh and waits for it to finish.
// Never call while holding c.St.Lock().
func (a *app) DrainPublish() {
	if a == nil {
		return
	}
	a.drainPublishContext(nil)
	a.warmWG.Wait()
}

// drainPublishContext flushes any debounced or in-flight async onPublish refresh and waits for
// it (and any warm pool goroutines) to finish unless ctx is canceled, Close begins, or Drain
// starts. Never call while holding c.St.Lock(). Returns true when drained cleanly.
func (a *app) drainPublishContext(ctx context.Context) bool {
	if a == nil {
		return true
	}
	for {
		if ctx != nil && ctx.Err() != nil {
			return false
		}
		a.pubMu.Lock()
		if a.pubClosed {
			a.pubMu.Unlock()
			return false
		}
		if a.pubTimer != nil {
			a.pubTimer.Stop()
			a.pubTimer = nil
		}
		if a.pubDirty && !a.pubRunning {
			if a.isDraining() {
				a.pubMu.Unlock()
				return false
			}
			a.pubRunning = true
			a.pubWG.Add(1)
			a.drain.activePub.Add(1)
			a.pubMu.Unlock()
			go a.runPublishWorker()
			continue
		}
		if !a.pubRunning && (!a.pubDirty || a.isDraining()) {
			a.pubMu.Unlock()
			break
		}
		ch := a.pubDoneCh
		if ch == nil {
			ch = make(chan struct{})
			a.pubDoneCh = ch
		}
		a.pubMu.Unlock()
		if ctx == nil {
			<-ch
			continue
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		}
	}
	if ctx == nil {
		return true
	}
	if ctx.Err() != nil || a.isClosed() || a.isDraining() {
		return false
	}
	warmDone := make(chan struct{})
	go func() {
		a.warmWG.Wait()
		close(warmDone)
	}()
	select {
	case <-warmDone:
		return true
	case <-ctx.Done():
		return false
	}
}

// overviewRefresh is L3 on a published snapshot.
func (a *app) overviewRefresh(st *store.State) {
	a.overviewRefreshCore(st, true)
}

// correctionLogStatForRefresh returns (size, modTimeUnixNano) of
// applicability-corrections.jsonl whenever claimsRead is "on" or "shadow" (both
// modes read the corrections log during overview.RefreshWithOptions). Under "off"
// it performs zero filesystem syscalls and returns (0, 0).
func (a *app) correctionLogStatForRefresh(claimsRead string) (int64, int64) {
	if curate.NormalizeClaimsRead(claimsRead) == curate.ClaimsReadOff {
		return 0, 0
	}
	return statCorrectionsFile(a.stateDir(), a.statCorrectionLog)
}

func (a *app) overviewRefreshCore(st *store.State, checkDisk bool) {
	if a.readOnly || a.ov == nil || st == nil {
		return
	}
	if checkDisk {
		a.reloadOverviewChanged()
	}
	appMerge := a.applicabilityMergeMode()
	claimsRead := a.claimsReadMode()
	corrSize, corrMod := a.correctionLogStatForRefresh(claimsRead)
	key := overviewRefreshKey{
		st:         st,
		ov:         a.ov.Snapshot(),
		appMerge:   appMerge,
		claimsRead: claimsRead,
		corrSize:   corrSize,
		corrMod:    corrMod,
	}
	if st.IsProjection() {
		a.ovRefreshMu.Lock()
		skip := a.ovRefreshValid && a.ovRefreshKey == key
		a.ovRefreshMu.Unlock()
		if skip {
			return
		}
	}
	stateDir := ""
	if a.c != nil && a.c.St != nil {
		stateDir = a.c.St.Dir
	}
	changed := false
	err := a.ov.Update(func(s *overview.State) (bool, error) {
		changed = overview.RefreshWithOptions(st, s, time.Now(), overview.RefreshOptions{
			ApplicabilityMerge: appMerge,
			ClaimsRead:         claimsRead,
			StateDir:           stateDir,
			Logf:               a.logf,
		})
		return changed, nil
	})
	if err != nil {
		log.Printf("enkeep-memory: overview refresh: %v", err)
		return
	}
	if changed {
		a.ovRefreshMu.Lock()
		a.ovRefreshValid = false
		a.ovRefreshMu.Unlock()
		a.invalidateMemoryCaches("curate")
		return
	}
	if st.IsProjection() && a.ov.Snapshot() == key.ov {
		a.ovRefreshMu.Lock()
		a.ovRefreshKey = key
		a.ovRefreshValid = true
		a.ovRefreshMu.Unlock()
	}
}

func (a *app) overviewRunner() *overview.Runner {
	cfg := a.cfg()
	lang := cfg.Language
	if lang == "" {
		lang = a.c.Lang
	}
	stateDir := ""
	if a.c != nil && a.c.St != nil {
		stateDir = a.c.St.Dir
	}
	longM, longForbidden := overviewModelCheck(cfg.ModelLong)
	shortM, shortForbidden := overviewModelCheck(cfg.ModelShort)
	return &overview.Runner{M: a.c.Model, Long: longM, Short: shortM,
		LongForbidden: longForbidden, ShortForbidden: shortForbidden,
		RequireTierModels: cfg.Route() != nil,
		Lang:              lang, Now: a.c.Now, Logf: a.logf,
		ApplicabilityMerge: a.applicabilityMergeMode(), ClaimsRead: a.claimsReadMode(),
		OverviewPrincipleV2: a.overviewPrincipleV2Mode(), StateDir: stateDir}
}

// snapshotState is the last published state, read-only; an error before the first.
func (a *app) snapshotState() (*store.State, error) {
	snap := a.c.Live.Snapshot()
	if snap == nil || snap.State == nil {
		return nil, errors.New("no snapshot of the state yet")
	}
	return snap.State, nil
}

// overviewDue says whether the week's overview is still to run (and was not tried since this process started).
func (a *app) overviewDue(week string) bool {
	return a.ov != nil && a.ov.Snapshot().Weeks[week] == nil && !a.attempted(kindOverview+"@"+week)
}

// overviewSettled: the week's overview ran, or was tried and is no longer running (it failed), or is off: the weekly
// report need not wait. A try is recorded when the pass starts, so a running pass is not settled.
func (a *app) overviewSettled(week string) bool {
	if a.ov == nil || a.ov.Snapshot().Weeks[week] != nil {
		return true
	}
	a.mu.Lock()
	running := a.running == kindOverview+" "+week
	a.mu.Unlock()
	return !running && a.attempted(kindOverview+"@"+week)
}

// monthDue is the month to consolidate on the week starting monday, once the week's overview is settled: on the
// first Monday of a month, the month before; and, when no month was ever consolidated (a first install, an upgrade),
// the last complete month once, as the passes catch up their most recent missed run. "" otherwise.
func (a *app) monthDue(monday time.Time, lastWeek string) string {
	if a.ov == nil || !a.overviewSettled(lastWeek) {
		return ""
	}
	s := a.ov.Snapshot()
	if monday.Day() > 7 && (len(s.Months) > 0 || len(s.Weeks) == 0) {
		return ""
	}
	month := monday.AddDate(0, 0, -monday.Day()).Format("2006-01") // the last complete month
	if s.Months[month] != nil || a.attempted(kindOverviewMonth+"@"+month) {
		return ""
	}
	return month
}

// runOverview runs one overview pass of kind for period on the last snapshot.
func (a *app) runOverview(ctx context.Context, kind, period string) error {
	if a.ov == nil {
		return errors.New("the overview is off (its state could not be read)")
	}
	st, err := a.snapshotState()
	if err != nil {
		return err
	}
	r := a.overviewRunner()
	switch kind {
	case kindOverview:
		return a.overviewWeek(ctx, r, st, period)
	case kindOverviewMonth:
		return a.overviewMonth(ctx, r, st, period)
	case kindBacktest:
		return a.overviewBacktest(ctx, r, st, period)
	case kindAudit:
		au, err := r.Audit(ctx, st, a.ov.Snapshot())
		if au != nil {
			if uerr := a.ov.Update(func(s *overview.State) (bool, error) {
				s.Audits = append(s.Audits, *au)
				return true, nil
			}); uerr != nil && err == nil {
				err = uerr
			}
		}
		return err
	}
	return fmt.Errorf("unknown overview pass %q", kind)
}

// commit writes a pass's result and settles it against the newest snapshot at once (marks made while it ran).
func (a *app) commit(ctx context.Context, n *overview.State) error {
	err := a.ov.Update(func(s *overview.State) (bool, error) {
		*s = *n
		return true, nil
	})
	if err != nil {
		return err
	}
	// Holder.Update has durably persisted the overview state. Notify even when legacy refresh/portrait work
	// below reports "unchanged" or skips, because the explicit patterns themselves feed memory.entries.
	a.invalidateMemoryCaches("curate")
	if st, err := a.snapshotState(); err == nil {
		a.syncOverviewSingleSource(st) // v0.7 single mode: new patterns reach the standing set through the ledger
		a.overviewRefresh(st)
		a.overviewProfile(ctx, st)
		a.overviewPortrait(ctx, st)
	}
	return nil
}

// overviewPortrait refreshes portrait.json alongside weekly/monthly overview runs, without taking the store lock.
func (a *app) overviewPortrait(ctx context.Context, st *store.State) {
	if a.readOnly || st == nil || a.c == nil || a.c.St == nil || a.c.St.Dir == "" {
		return
	}
	pt, fp, saved, err := portrait.RefreshWithFingerprint(ctx, st, a.c.St.Dir, portrait.RefreshOptions{
		Model:              a.c.Model,
		Tier:               model.Medium,
		Lang:               a.prefLang(),
		DataThrough:        latestActiveDay(st),
		LedgerItems:        a.ledgerResidentItems(st),
		Now:                a.c.Now,
		Logf:               a.logf,
		ApplicabilityMerge: a.applicabilityMergeMode(),
	})
	if err != nil {
		a.logf("enkeep-memory: overview: portrait refresh: %v", err)
		return
	}
	if pt != nil {
		a.commitRefreshedPortrait(a.c.St.Dir, pt, fp, saved, true)
		a.warmMemoryPoolAsync()
	}
}

// overviewProfile writes the profile summary again from the new patterns when its basis changed, with the same one
// synthesis call the daily pass makes (a deterministic summary strings the patterns together; it is kept only when the
// model fails). It reads the snapshot, never the curated state.
func (a *app) overviewProfile(ctx context.Context, st *store.State) {
	if prev, err := profile.Load(a.c.St.Dir); err != nil || prev == nil {
		return
	}
	lang := a.cfg().Language
	if lang == "" {
		lang = a.c.Lang
	}
	o := profile.Options{Provider: a.c.ProfileInput, Model: a.c.Model, Tier: model.Small, Lang: lang, Now: a.c.Now, Logf: a.logf}
	if _, err := profile.Refresh(ctx, st, a.c.St.Dir, o); err != nil {
		a.logf("enkeep-memory: overview: profile summary: %v", err)
	}
}

// overviewWeek: the forward check of the patterns kept so far against the week, then L1. With no pattern used yet and
// no forward check ever (a first run on a history) the forward check is a backtest, once: patterns built from what came
// before the week only.
func (a *app) overviewWeek(ctx context.Context, r *overview.Runner, st *store.State, week string) error {
	n := a.ov.Snapshot().Clone()
	used := slices.ContainsFunc(n.Sorted(nil), func(p *overview.Pattern) bool { return p.Used() })
	if !used && len(n.Holdouts) == 0 {
		if err := a.overviewBacktest(ctx, r, st, week); err != nil {
			a.logf("enkeep-memory: overview %s: backtest: %v", week, err)
		}
		n = a.ov.Snapshot().Clone() // with the backtest's reading
	} else if used {
		h, err := r.Holdout(ctx, st, n, week, false)
		if err != nil {
			a.logf("enkeep-memory: overview %s: forward check: %v", week, err)
		}
		if h != nil && h.N > 0 {
			n.Holdouts = append(n.Holdouts, *h)
		}
	}
	run, err := r.Weekly(ctx, st, n, week, "")
	if run == nil {
		return err
	}
	if err != nil {
		run.Error = err.Error()
	}
	n.Weeks[week] = run
	if cerr := a.commit(ctx, n); cerr != nil {
		return cerr
	}
	a.logf("enkeep-memory: overview %s: %d call(s), %d pattern(s) made or moved, %v", week, run.Calls, len(run.Changed), run.Counts)
	return err
}

func (a *app) overviewMonth(ctx context.Context, r *overview.Runner, st *store.State, month string) error {
	t, err := time.Parse("2006-01", month)
	if err != nil {
		return fmt.Errorf("month %q: want YYYY-MM", month)
	}
	end := t.AddDate(0, 1, 0).Format("2006-01-02")
	n := a.ov.Snapshot().Clone()
	run, err := r.Monthly(ctx, st, n, month, end)
	if run == nil {
		return err
	}
	if err != nil {
		run.Error = err.Error()
	}
	n.Months[month] = run
	if cerr := a.commit(ctx, n); cerr != nil {
		return cerr
	}
	lang := a.cfg().Language
	if lang == "" {
		lang = a.c.Lang
	}
	title := "# enkeep memory · " + month + " consolidation\n\n"
	if overview.Chinese(lang) {
		title = "# enkeep 记忆 · " + month + " 月度巩固\n\n"
	}
	// The month's spot check: a model's blind verdicts on a sample of the used patterns, for the user to go over.
	if au, aerr := r.Audit(ctx, a.snapshotOr(st), a.ov.Snapshot()); aerr != nil {
		a.logf("enkeep-memory: spot check %s: %v", month, aerr)
	} else if len(au.Items) > 0 {
		if uerr := a.ov.Update(func(s *overview.State) (bool, error) {
			s.Audits = append(s.Audits, *au)
			return true, nil
		}); uerr != nil {
			a.logf("enkeep-memory: spot check %s: %v", month, uerr)
		}
	}
	full := title + overview.Section(a.ov.Snapshot(), run, lang)
	if serr := a.ov.SaveReport("monthly", month, full); serr != nil {
		a.logf("enkeep-memory: monthly report %s: %v", month, serr)
	}
	a.logf("enkeep-memory: overview month %s: %d call(s), %v", month, run.Calls, run.Counts)
	return err
}

// overviewBacktest builds the patterns from what came before the week only, in a scratch state (the kept patterns are
// not touched), and checks them against the week's real choices: the forward check without waiting a week. The
// scratch patterns are saved apart (overview-backtest.json) for review.
func (a *app) overviewBacktest(ctx context.Context, r *overview.Runner, st *store.State, week string) error {
	days, err := curate.WeekDays(week)
	if err != nil {
		return err
	}
	scratch := (&overview.State{}).Clone()
	prev := curate.ISOWeek(addDay(days[0], -1))
	// A backtest builds into a scratch state and must leave no evidence,
	// suggestion or shadow lines beside the real one: run it without a state
	// directory. Under applicability_merge on, new patterns start as candidates,
	// so the backtest scores only what the stricter gate would let in.
	bt := *r
	bt.StateDir = ""
	r = &bt
	run, err := r.Weekly(ctx, st, scratch, prev, days[0])
	if err != nil {
		return err
	}
	scratch.Weeks[prev] = run
	h, err := r.Holdout(ctx, st, scratch, week, true)
	if h != nil {
		h.Calls += run.Calls
		h.Notes = append(h.Notes, fmt.Sprintf("backtest: %d pattern(s) built from evidence before %s, %d used", len(scratch.Patterns), days[0],
			len(scratch.Sorted(func(p *overview.Pattern) bool { return p.Used() }))))
		scratch.Holdouts = append(scratch.Holdouts, *h)
		if uerr := a.ov.Update(func(s *overview.State) (bool, error) {
			s.Holdouts = append(s.Holdouts, *h)
			return true, nil
		}); uerr != nil && err == nil {
			err = uerr
		}
	}
	if serr := overview.SaveScratch(a.ov.Dir(), "overview-backtest.json", scratch); serr != nil && err == nil {
		err = serr
	}
	return err
}

// snapshotOr is the newest snapshot, or st when there is none.
func (a *app) snapshotOr(st *store.State) *store.State {
	if n, err := a.snapshotState(); err == nil {
		return n
	}
	return st
}

func addDay(day string, n int) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.AddDate(0, 0, n).Format("2006-01-02")
}

// overviewStatus is enkeep_overview_status's text without a violation window.
func (a *app) overviewStatus() string {
	return a.overviewStatusRange("", "", "")
}

// overviewStatusRange is enkeep_overview_status's text; when from, to, or query is set, it appends per-contract
// violation recurrences and rates per 100 ask/decision cards for [from, to].
func (a *app) overviewStatusRange(from, to, query string) string {
	if a.ov == nil {
		return "The overview is off: its state could not be read (see the hub's log)."
	}
	s := a.ov.Snapshot()
	var b strings.Builder
	covered, by := overview.Coverage(s)
	fmt.Fprintf(&b, "Overview: %d pattern(s); %d of 6 facets with a used pattern.", len(s.Patterns), covered)
	for _, f := range overview.Facets {
		m := by[string(f)]
		fmt.Fprintf(&b, "\n- %s: core_stable %d, scoped %d, candidate %d, drifting %d, era_closed %d, retired %d", f, m[overview.Core],
			m[overview.Scoped], m[overview.Candidate], m[overview.Drifting], m[overview.EraClosed], m[overview.Retired])
	}
	for _, kind := range []string{"weeks", "months"} {
		runs := s.Weeks
		if kind == "months" {
			runs = s.Months
		}
		var keys []string
		for k := range runs {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys[max(0, len(keys)-3):] {
			r := runs[k]
			fmt.Fprintf(&b, "\nRun %s at %s: %d call(s), %d made or moved, counts %v", k, r.At, r.Calls, len(r.Changed), r.Counts)
			if r.Error != "" {
				fmt.Fprintf(&b, ", error: %s", r.Error)
			}
		}
	}
	for _, h := range s.Holdouts[max(0, len(s.Holdouts)-3):] {
		fmt.Fprintf(&b, "\nForward check %s (backtest %t) at %s: %d question(s), overview %d (%.0f%%, %d chars, %d pattern(s), %d excluded), scatter %d (%.0f%%, %d chars), none %d (%.0f%%); %d call(s)",
			h.Week, h.Backtest, h.At, h.N, h.Hits[overview.ArmOverview], h.Rate[overview.ArmOverview]*100, h.Chars[overview.ArmOverview], h.Patterns, h.Excluded,
			h.Hits[overview.ArmScatter], h.Rate[overview.ArmScatter]*100, h.Chars[overview.ArmScatter], h.Hits[overview.ArmNone], h.Rate[overview.ArmNone]*100, h.Calls)
		for _, n := range h.Notes {
			fmt.Fprintf(&b, "; %s", n)
		}
	}
	if n := len(s.Audits); n > 0 {
		au := s.Audits[n-1]
		fmt.Fprintf(&b, "\nSpot check at %s: %d pattern(s), verdicts %v (a model's blind verdicts, for the user to go over)", au.At, len(au.Items), au.Summary)
	}
	if s.Refreshed != "" {
		fmt.Fprintf(&b, "\nLast light refresh that changed anything: %s; %d evidence entr(ies) withdrawn.", s.Refreshed, len(s.Dead))
	}
	led := loadLedger(a.c.St.Dir)
	fmt.Fprintf(&b, "\nWeekly report: week %s pushed %t", led.Week, led.Pushed)
	if led.Err != "" {
		fmt.Fprintf(&b, " (%s)", led.Err)
	}
	b.WriteString(".")
	var snapSt *store.State
	if a.c != nil && a.c.Live != nil {
		snapSt, _ = a.snapshotState()
	}
	ex := overview.ExitsWithState(overview.ExitStateFor(snapSt, false), s)
	standing := 0
	for _, x := range ex {
		if x.Entry.Standing {
			standing++
		}
	}
	fmt.Fprintf(&b, "\nmemory.entries: %d overview entr(ies), %d standing.", len(ex), standing)
	if from != "" || to != "" || query != "" {
		cards, asks, days, _ := signals.AsksInRange(a.c.St.Dir, from, to)
		st, _ := a.snapshotState()
		stats := overview.ContractViolations(st, s, from, to, cards)
		q := strings.ToLower(query)
		fmt.Fprintf(&b, "\nContract violations (%s..%s, %d day(s) in signals, %d ask/decision card(s), %d total ask(s)):", from, to, days, cards, asks)
		shown := 0
		for _, v := range stats {
			if q != "" && !strings.Contains(strings.ToLower(v.ID+" "+v.Text), q) {
				continue
			}
			if q == "" && v.Recurrences == 0 {
				continue
			}
			shown++
			if cards > 0 {
				fmt.Fprintf(&b, "\n- [%s] (%s, pol=%s, hard=%t) recurrences=%d (%.2f/100 cards, days=%v, all_time=%d): %s",
					v.ID, v.Kind, v.Polarity, v.Hard, v.Recurrences, v.Per100Cards, v.Days, v.TotalAllTime, v.Text)
			} else {
				fmt.Fprintf(&b, "\n- [%s] (%s, pol=%s, hard=%t) recurrences=%d (cards=0, days=%v, all_time=%d): %s",
					v.ID, v.Kind, v.Polarity, v.Hard, v.Recurrences, v.Days, v.TotalAllTime, v.Text)
			}
		}
		if shown == 0 {
			fmt.Fprintf(&b, "\n- (no matching contract recurrences in window; %d active non-sensitive contract(s) checked)", len(stats))
		}
	}
	a.writeV05OverviewStatus(&b)
	return b.String()
}

// writeV05OverviewStatus appends v0.5 ledger, portrait, Focus people, and ExitTrace Top-20 non-standing audit lines.
func (a *app) writeV05OverviewStatus(b *strings.Builder) {
	st, _ := a.snapshotState()
	if ls := a.ledgerSnapshot(); ls != nil {
		var hard, active, proposed, demoted, guardrails int
		for _, r := range ls.Rules {
			if r == nil || r.MergedInto != "" || r.Status == ledger.StatusRetired {
				continue
			}
			switch r.Status {
			case ledger.StatusHard:
				hard++
			case ledger.StatusActive:
				active++
			case ledger.StatusProposed:
				proposed++
			case ledger.StatusDemoted:
				demoted++
			}
			if r.Kind == ledger.KindGuardrail && r.Status.StandingEligible() {
				guardrails++
			}
		}
		fmt.Fprintf(b, "\nLedger: %d live rule(s) (hard=%d, active=%d, proposed=%d, demoted=%d, guardrails=%d).",
			hard+active+proposed+demoted, hard, active, proposed, demoted, guardrails)
	}
	if pt := a.portraitLoadedSnapshot(); pt != nil {
		fmt.Fprintf(b, "\nPortrait: %d confirmed (guardrails=%d), %d proposed, %d sensitive (mode=%s, data_through=%s).",
			pt.ConfirmedCount, pt.GuardrailCount, pt.ProposedCount, pt.SensitiveCount, pt.Mode, pt.DataThrough)
	}
	if st != nil {
		today := latestActiveDay(st)
		if today == "" && a.c != nil {
			today = a.localDay()
		}
		focusLimit := people.DefaultFocusLimit
		autoPerson := false
		if a.c != nil {
			cfg := a.cfg()
			focusLimit = cfg.FocusLimit()
			autoPerson = slices.Contains(cfg.AutoApplyKinds, "person_card")
		}
		focus := people.FocusRoster(st.Contacts, focusLimit, today)
		written, pending := 0, 0
		for _, ct := range focus {
			if ct == nil || ct.LocalOnly {
				continue
			}
			switch curate.ProfileDeliveryIn(st, people.PersonID(ct.Person)).Status {
			case "written":
				written++
			case "pending", "shadow":
				pending++
			}
		}
		fmt.Fprintf(b, "\nFocus people: %d focus (limit=%d, written_to_kb=%d, pending_kb=%d, auto_writeback=%t).",
			len(focus), focusLimit, written, pending, autoPerson)

		room := memsrc.ResidentBytes
		if rb := a.cfg().ResidentBytes; rb > 0 {
			room = memsrc.ClampResidentBytes(rb)
		}
		cands, traces := a.exitTraces(st)
		topExcl := memsrc.TopExcludedTraces(traces, 20)
		fmt.Fprintf(b, "\nExitTrace (resident_budget=%dB, standing=%d, traced=%d, top_excluded=%d):",
			room, len(cands), len(traces), len(topExcl))
		if len(topExcl) == 0 {
			b.WriteString("\n- (none)")
		}
		for _, tr := range topExcl {
			extra := ""
			if tr.CoveredBy != "" {
				extra = ", covered_by=" + tr.CoveredBy
			}
			fmt.Fprintf(b, "\n- [%s] (%s, disp=%s, reason=%s%s): %s",
				tr.ID, tr.Kind, tr.Disposition, tr.ExcludeReason, extra, tr.Text)
		}
	}
}
