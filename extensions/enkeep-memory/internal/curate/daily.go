package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/convsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/pressure"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/prompts"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/speaker"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/wire"
)

// ErrDailyReadRefusedRetry is returned by RunDailyWithPriorRefusals on the first DailyReadRefusalRetries
// attempts for a scheduled daily day when any unit was refused by the platform, so transient bad_request
// refusals (such as missing_generation or unavailable) are retried under backoff before skipping them.
var ErrDailyReadRefusedRetry = errors.New("daily read refused: retrying before accepting skips")

// DailyReadRefusalRetries is how many times a scheduled daily pass fails and retries under backoff
// (5m, then 15m) when read refusals occur before accepting partial skips on the next attempt (0.7.8).
const DailyReadRefusalRetries = 2

// RunDaily curates one day: every entity with material that day goes through the same triage, the admitted ones
// are digested with citations, the answers are checked, and what passes becomes items and graph assertions. It is
// idempotent: a unit whose admitted lines and prompt did not change since it was last digested is skipped.
func (c *Curator) RunDaily(ctx context.Context, day string, dry bool) (*store.Run, error) {
	return c.RunDailyWithPriorRefusals(ctx, day, dry, -1)
}

// admitSmallDay applies the light-user shortcut: when the day is small, units
// still undecided by the rules are admitted. Blocks, bulk mail, noise, and
// private units stay excluded, and line-level privacy filtering is reapplied
// before any raw line is marked readable. It reports whether the shortcut was
// active so the caller can keep the existing run note.
func admitSmallDay(decisions []triage.Decision, units []Unit, cfg triage.Config) bool {
	if !triage.SmallDay(decisions, cfg) {
		return false
	}
	for i := range decisions {
		d := &decisions[i]
		// Mail the rules could not place still goes to the model: marketing is dropped for everyone.
		if d.Action == triage.Include || d.Rule == triage.RBlock || d.Rule == triage.MBulk || d.Rule == triage.RPrivate ||
			d.Rule == triage.MOther || d.Rule == triage.RNoise || d.Rule == triage.RNoIntersect || d.Rule == triage.RIntersect {
			continue
		}
		if d.Shown == nil {
			d.Shown = map[int]bool{}
		}
		visible := 0
		for _, l := range units[i].Lines {
			if triage.PrivateLine(l.Body, cfg.Private) {
				continue
			}
			d.Shown[l.N] = true
			visible++
		}
		if visible == 0 {
			// No line survived the privacy filter. Match the normal all-private
			// verdict instead of admitting an empty unit for extraction.
			d.Action, d.Rule, d.Tier = triage.Drop, triage.RPrivate, ""
			d.Shown = map[int]bool{}
			d.Tokens, d.Score = 0, 0
			d.Reason = "当天没有可读的消息"
			continue
		}
		d.Action, d.Rule = triage.Include, triage.RSmall
		if cfg.Tiers && d.Tier == "" {
			d.Tier = triage.TierBackground // read because the day is small, not because it is the owner's
		}
	}
	return true
}

// RunDailyWithPriorRefusals runs RunDaily with an explicit count of prior read-refusal retry attempts for day.
// When priorRefusalRetries >= 0 and < DailyReadRefusalRetries (used by the scheduled daily pass for yesterday),
// any non-zero refusedSkipped returns ErrDailyReadRefusedRetry before acquiring Done/Items sidecars so transient
// platform refusals can recover under backoff. A negative value disables that retry gate (used by reruns and
// dry runs) while keeping the proportional refusal guard active.
//
// A pass that is not a dry run keeps its progress in the day's own checkpoint (daily_checkpoint.go) and writes
// state.json once, at the commit: a pass stopped before it resumes from the checkpoint with no repeated model call,
// and a pass stopped after it only runs the stance pass that is left. A cancel (a shutdown) returns
// context.Canceled after the checkpoint's last records, never a failure that would count against the day. A pass
// suspended on host pressure stops the same way, releases its transaction and the run lock, and returns
// pressure.ErrSuspended: the day is run again once the pressure has come down.
func (c *Curator) RunDailyWithPriorRefusals(ctx context.Context, day string, dry bool, priorRefusalRetries int) (*store.Run, error) {
	if !dry {
		c.lockRun()
		defer c.runMu.Unlock()
	}
	var cp *dailyCheckpoint
	if !dry && c.St != nil && c.St.Dir != "" {
		c.St.Lock()
		forced := slices.Contains(c.St.S.ForceReruns, day)
		c.St.Unlock()
		var err error
		if cp, err = openDailyCheckpoint(c.St.Dir, day, forced, c.now, c.logf); err != nil {
			c.logf("daily %s runs without a checkpoint: %v", day, err)
			cp = nil
		}
	}
	var (
		run *store.Run
		err error
	)
	parent := ctx // ctx below is also ended by the pass's own suspension
	if !dry {
		var done func()
		ctx, done = c.governDaily(ctx, day, cp)
		defer done()
	}
	// The pass's model usage is kept whole, so a pass stopped before its commit still notes the calls it paid for.
	// It is also journaled on disk, for a pass whose process ends first; what an earlier pass left there joins it.
	usage := &bufferedUsage{keepAll: !dry}
	if !dry && c.St != nil && c.St.Dir != "" {
		c.St.Lock()
		usage.attachJournal(c.St, c.now, c.logf)
		c.St.Unlock()
	}
	commitStarted := false
	if cp.hasCompleted(DailyStageS5) {
		run, err = c.resumeDailyStance(ctx, day, cp, usage)
	} else {
		run, err = c.runDaily(ctx, day, dry, priorRefusalRetries, cp, usage, &commitStarted)
	}
	if ctx.Err() != nil && err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		// A call that failed because the pass was stopped is the stop, not a failure of the day.
		err = ctx.Err()
	}
	// Suspended with something left: the pass before its commit, or only the stance pass after it.
	suspended := pressure.Suspended(ctx) && parent.Err() == nil && (err != nil || cp != nil && !cp.hasCompleted(DailyStageS6))
	if suspended {
		err = fmt.Errorf("daily %s: %w", day, pressure.ErrSuspended)
	}
	var pause *dailyPause
	paused := errors.As(err, &pause) || errors.Is(err, ErrBackgroundPaused)
	if !dry && c.St != nil && (pause != nil || c.St.TxnPoisoned()) && parent.Err() == nil {
		// Stopped before the commit, the process going on: the state is read again from the disk (nothing of the
		// pass was written), the calls it paid for are noted, and a pause leaves only its marker.
		c.St.Lock()
		poisoned := c.St.TxnPoisoned()
		if rerr := c.reloadIfPoisoned(false); rerr != nil {
			err = errors.Join(err, rerr)
		} else {
			noted, replayed := 0, false
			var relTelemetry func()
			if poisoned {
				if rel, lerr := c.St.AcquireLedger(store.LedgerDomainTelemetry); lerr == nil {
					relTelemetry = rel
					noted, replayed = usage.Replay(c.St), true
					if noted > 0 {
						c.St.MarkLedgerDirty(store.LedgerDomainTelemetry)
					}
				}
			}
			if pause != nil {
				err = c.notePauseOf(day, pause.cause, pause.what)
			}
			if pause != nil || noted > 0 {
				// Only a pause marker or the calls the stopped pass paid for are worth a write.
				if serr := c.St.Save(); serr != nil {
					c.logf("daily %s: saving the pause marker: %v", day, serr)
					replayed = false // the state in memory numbers the calls it holds; the journal keeps them for the disk
				}
			}
			if replayed {
				usage.saved()
			}
			if relTelemetry != nil {
				relTelemetry()
			}
			if pause != nil || noted > 0 || commitStarted || c.St.LastReloadSwappedSplit() || c.St.LastReloadReplayedHistory() > 0 || c.Live == nil || c.Live.Snapshot() == nil {
				c.Publish()
			}
		}
		c.St.Unlock()
	} else if pause != nil {
		err = pause.cause
	}
	if cp != nil {
		switch {
		case parent.Err() != nil:
			cp.stop(true, parent.Err().Error())
		case suspended, paused:
			// A pause keeps the checkpoint: the next pass replays what was asked and goes on from there.
			cp.stop(true, err.Error())
		case errors.Is(err, ErrDailyReadRefusedRetry):
			// Preserve the checkpoint and Stage-1 refusal-retry snapshot so the retry re-reads only refused units.
			cp.stop(true, "read_refused_retry")
		case err != nil:
			cp.removeStage1RefusalRetrySnapshot()
			cp.stop(false, sanitizeCheckpointError(err))
		}
	}
	if suspended {
		memguard.Reclaim("daily") // what the pass held is garbage now, and the host is short of room
	}
	return run, err
}

// runDaily is RunDailyWithPriorRefusals' pass; cp is nil for a dry run or when the checkpoint cannot be kept.
func (c *Curator) runDaily(ctx context.Context, day string, dry bool, priorRefusalRetries int, cp *dailyCheckpoint, usage *bufferedUsage, commitStarted *bool) (*store.Run, error) {
	live := c.Live
	if dry {
		live = nil // a trial on the curator's copy is not the curator's run
		ctx = withDryRunContext(ctx)
	}
	live.begin("daily", day, c.now())
	defer live.end()
	c.St.Lock()
	stLocked := true
	defer func() {
		if stLocked {
			c.St.Unlock()
		}
	}()
	// The pass is one transaction (daily_txn.go): nothing it changes reaches the disk before the commit, and an exit
	// before it drops what was staged and leaves the store to be read again.
	committed := false
	if !dry {
		c.St.BeginTxn()
		c.txf.reset()
		defer func() {
			if committed {
				return
			}
			if !stLocked {
				c.St.Lock()
				stLocked = true
			}
			c.txf.reset() // the exits, profile summary and ledger the pass staged go with it
			c.St.AbortTxn()
		}()
	}
	// RunDaily no longer loads the full cold tier via holdCold/AcquireCold.
	// Consolidation and re-tiering stream the cold segments in fixed batches while hot state stays compact.
	c.St.BeginEventBatch()
	defer func() {
		if stLocked {
			_ = c.St.EndEventBatch()
		}
	}()
	// The pass's model usage is buffered (calls run with the store's lock released) and kept in the state under it.
	defer func() {
		if stLocked {
			usage.Flush(c.St)
		}
	}()
	// lockFree is the model for calls made by this goroutine with the store's lock held: the lock is released for
	// the call's length, and the reply goes through the day's checkpoint. Calls made by workers (prefetch, signals,
	// exits) or by code that takes the lock itself (consolidation) use the checkpoint alone.
	var sio *storeIO // the lock holder's outside calls release the store's lock (store_io.go)
	if !dry {
		sio = newStoreIO(c.St)
	}
	lockFree := func(mm model.Model) model.Model {
		if dry || mm == nil {
			return mm
		}
		return &storeUnlockedModel{inner: cp.model(mm), io: sio}
	}
	// Stage 1's reading (the owner, the day's units, the known entities, the contacts, the focus) is made with the
	// lock released for every call to the knowledge base: ioCtx is this goroutine's own and never a worker's.
	ioCtx := withStoreIO(ctx, sio)
	s1Ctx := withStage1ReadBudget(ioCtx, day, c.stage1ReadTimeout())
	var daySince, dayUntil string
	if ds, perr := time.ParseInLocation("2006-01-02", day, c.loc()); perr == nil {
		de := ds.AddDate(0, 0, 1)
		daySince = ds.UTC().Format(time.RFC3339)
		dayUntil = de.UTC().Format(time.RFC3339)
		if !dry && cp != nil {
			s1Ctx = withStage1SourceCache(s1Ctx, cp.openStage1Sources(ds, de, schema.DailyPrompt, schema.Ruleset))
		}
	}
	clearProbe := func() {
		if cl, ok := c.Src.(interface{ ClearProbeCache() }); ok {
			cl.ClearProbeCache()
		}
	}
	defer clearProbe()
	prog := passProgressOf(ctx)
	if prog != nil {
		prog.EnterStage(DailyStageS1)
	}
	cp.begin(DailyStageS1)
	c.logf("daily %s stage S1 start", day)
	// Snapshot pre-pass DirtyRecordings and out-of-band mark sequences before reading recordings so
	// commit-time clearing never drops a concurrent kb.changed event that arrives during the pass.
	dirtySnap := c.St.SnapshotDirtyRecordingsLocked()
	// Drain pending LiveDelta events at the start of primary writes (do NOT truncate until Save+Publish).
	var pendingDrainSeq uint64
	if !dry {
		if seq, _, derr := c.drainLiveDeltaLocked(); derr != nil {
			c.logf("daily %s start live-delta drain: %v", day, derr)
		} else {
			pendingDrainSeq = seq
		}
	}
	// Snapshot pre-run Updated timestamps only on historical reruns (day < latestActiveDay) so Consolidate
	// settles only touched entries at effectiveToday and never flips untouched dormant entries.
	var histPrevUpdated map[string]string
	if latest := latestActiveDayOf(c.St.S); latest != "" && day < latest {
		histPrevUpdated = make(map[string]string, len(c.St.S.Entries))
		for id, e := range c.St.S.Entries {
			if e != nil {
				histPrevUpdated[id] = e.Updated
			}
		}
	}
	t0 := time.Now()
	run := &store.Run{ID: fmt.Sprintf("daily-%s-%d", day, c.now().Unix()), Kind: "daily", Period: day,
		Started: c.now().UTC().Format(time.RFC3339), DryRun: dry, Counts: map[string]int{}}
	run.ID = cp.setRunID(run.ID) // a resumed pass keeps the first id: the requests carrying it stay the same
	var frozen *dailyStage1Snapshot
	resumedS1 := false
	frozenUnitsTotal := 0
	frozenLanguage := ""
	var frozenDroppedRefs []string
	if cp != nil && cp.hasCompleted(DailyStageS1) {
		if s, serr := cp.readStage1Snapshot(schema.DailyPrompt, schema.Ruleset); serr == nil {
			frozen = s
			resumedS1 = true
		} else if !errors.Is(serr, os.ErrNotExist) {
			// Never log the path or the error: both can contain installation details.
			c.logf("daily %s frozen S1 snapshot unavailable; reading the day again", day)
		}
	}
	forcedRun := slices.Contains(c.St.S.ForceReruns, day)
	srcCfgHash := stage1SourceConfigHash(c.St.S, c.Config(), c.recordingsEnabled())
	retryExp := stage1RefusalRetryExpectation{
		PromptVersion:    schema.DailyPrompt,
		Ruleset:          schema.Ruleset,
		Forced:           forcedRun,
		Since:            daySince,
		Until:            dayUntil,
		SourceConfigHash: srcCfgHash,
	}
	var refusalRetry *dailyStage1RefusalRetrySnapshot
	if !dry && !resumedS1 && cp != nil && cp.resumed {
		if r, rerr := cp.readStage1RefusalRetrySnapshot(retryExp); rerr == nil {
			refusalRetry = r
		} else if !errors.Is(rerr, os.ErrNotExist) {
			cp.removeStage1RefusalRetrySnapshot()
			c.logf("daily %s stage-1 refusal-retry snapshot unavailable; reading the day again", day)
		}
	}
	var owner []string
	if frozen != nil {
		owner = append([]string(nil), frozen.Owner...)
	} else if refusalRetry != nil && refusalRetry.Owner != nil {
		owner = append([]string(nil), refusalRetry.Owner...)
	} else {
		var oerr error
		owner, oerr = c.ownerNamesWithBudget(s1Ctx)
		if oerr != nil {
			return nil, oerr
		}
	}
	if !dry {
		c.collectBegin(day)
	}
	_ = c.drainBodyStateSkipRunRefs()
	triageCfg := c.Config().triage()
	var (
		units                  []Unit
		refusedSkipped         int
		refusedEntries         []dailyRefusedEntry
		stage1Pickups          int
		recResolutions         []recordingDirtyResolution
		err                    error
		restoredDecisions      []triage.Decision
		preservedBodySkips     map[string]int
		preservedBodySkipByRef map[string]string
		collectorSaved         json.RawMessage
		rereadRecIDs           map[string]bool
		commitDirtyBaseline    *store.DirtyRecordingsBaseline
	)
	if frozen != nil {
		units = frozen.admittedUnits()
		c.importCollectorCheckpoint(frozen.Collector)
		refusedSkipped = frozen.RefusedSkipped
		frozenDirtyBase := frozen.DirtyBaseline
		commitDirtyBaseline = &frozenDirtyBase
		rawFrozenRes := restoreRecordingResolutions(frozen.RecordingRes)
		recResolutions = make([]recordingDirtyResolution, 0, len(rawFrozenRes))
		for _, r := range rawFrozenRes {
			recID := strings.TrimSpace(r.id)
			if recID != "" && c.St.RecordingDirtyChangedSinceBaselineLocked(recID, frozenDirtyBase) {
				if run != nil && run.Counts != nil {
					run.Counts["recording_dirty_preserved_concurrent"]++
				}
				continue
			}
			recResolutions = append(recResolutions, r)
		}
		restoredDecisions = append([]triage.Decision(nil), frozen.Decisions...)
	} else if refusalRetry != nil {
		forgotten := c.effectiveForgottenSourcesLocked()
		recOn := c.recordingsEnabled()
		rawUnits := refusalRetry.units()
		units = make([]Unit, 0, len(rawUnits))
		changedRecIDs := map[string]bool{}
		for _, u := range rawUnits {
			if frozenUnitForgotten(u.Ref, u.Meta.Source, forgotten) {
				continue
			}
			if u.Entity == "recordings" {
				if !recOn {
					continue
				}
				if recID := recordingIDOfUnit(&u); recID != "" && c.St.RecordingDirtyChangedSinceBaselineLocked(recID, refusalRetry.DirtyBaseline) {
					changedRecIDs[recID] = true
					continue
				}
			}
			units = append(units, u)
		}
		// Apply current BlockChats, BlockSenders, and Private rules before retry, snapshot re-save, or verifyRelays.
		units = filterUnitsForCurrentPrivacy(units, triageCfg)
		preservedCount := len(units)

		rawRes := filterRecordingResolutionsForgotten(restoreRecordingResolutions(refusalRetry.RecordingRes), forgotten)
		recResolutions = make([]recordingDirtyResolution, 0, len(rawRes))
		for _, r := range rawRes {
			if !recOn {
				continue
			}
			recID := strings.TrimSpace(r.id)
			if recID != "" && c.St.RecordingDirtyChangedSinceBaselineLocked(recID, refusalRetry.DirtyBaseline) {
				changedRecIDs[recID] = true
				continue
			}
			recResolutions = append(recResolutions, r)
		}
		if recOn && c.St != nil && c.St.S != nil {
			for id, reason := range c.St.S.DirtyRecordings {
				recID := strings.TrimSpace(id)
				if recID == "" || strings.TrimSpace(reason) == "" {
					continue
				}
				if frozenUnitForgotten("recordings/"+recID, entry.SrcRecording, forgotten) {
					continue
				}
				if c.St.RecordingDirtyChangedSinceBaselineLocked(recID, refusalRetry.DirtyBaseline) {
					changedRecIDs[recID] = true
				}
			}
		}

		retryList := make([]dailyRefusedEntry, 0, len(refusalRetry.RefusedEntries)+len(changedRecIDs))
		inRetry := map[string]bool{}
		rereadRecIDs = map[string]bool{}
		for _, item := range refusalRetry.RefusedEntries {
			ref := item.Entry.Kind + "/" + item.Entry.ID
			if frozenUnitForgotten(ref, item.Entry.Source, forgotten) {
				continue
			}
			if entryBlockedByChat(item.Entry, item.ConvMeta, triageCfg) {
				continue
			}
			if item.Entry.Kind == "recordings" {
				if !recOn {
					continue
				}
				rereadRecIDs[strings.TrimSpace(item.Entry.ID)] = true
			}
			if inRetry[ref] {
				continue
			}
			inRetry[ref] = true
			retryList = append(retryList, item)
		}
		if recOn && len(changedRecIDs) > 0 {
			sortedChanged := make([]string, 0, len(changedRecIDs))
			for id := range changedRecIDs {
				sortedChanged = append(sortedChanged, id)
			}
			sort.Strings(sortedChanged)
			for _, id := range sortedChanged {
				ref := "recordings/" + id
				rereadRecIDs[id] = true
				if inRetry[ref] {
					continue
				}
				inRetry[ref] = true
				retryList = append(retryList, dailyRefusedEntry{
					Entry:      wire.KBEntry{Kind: "recordings", ID: id},
					IsExtraRec: true,
				})
			}
		}

		collectorSaved = append(json.RawMessage(nil), refusalRetry.Collector...)
		c.importCollectorCheckpoint(collectorSaved)
		if len(refusalRetry.BodyStateSkipByRef) > 0 {
			preservedBodySkipByRef = make(map[string]string, len(refusalRetry.BodyStateSkipByRef))
			for ref, st := range refusalRetry.BodyStateSkipByRef {
				if frozenUnitForgotten(ref, "", forgotten) {
					continue
				}
				if !recOn && strings.HasPrefix(ref, "recordings/") {
					continue
				}
				_, id, _ := strings.Cut(ref, "/")
				if triage.BlockedChat(triageCfg.BlockChats, id, "") {
					continue
				}
				if inRetry[ref] {
					// Re-read entry replaces its old body_state_skipped contribution.
					continue
				}
				preservedBodySkipByRef[ref] = st
			}
		} else if len(refusalRetry.BodyStateSkips) > 0 {
			preservedBodySkips = cloneIntMap(refusalRetry.BodyStateSkips)
		}
		var recovered []Unit
		var stillRefused []dailyRefusedEntry
		recovered, stillRefused, stage1Pickups, err = c.retryRefusedUnits(s1Ctx, day, retryList, refusalRetry.Pickups, &recResolutions)
		if err == nil {
			recovered = filterUnitsForCurrentPrivacy(recovered, triageCfg)
			units = mergeDailyUnitsByRef(units, recovered)
			refusedEntries = dedupeRefusedEntries(stillRefused, units)
			recResolutions = dedupeRecordingResolutions(recResolutions)
			refusedSkipped = len(refusedEntries)
			c.logf("daily %s stage S1 refusal retry: preserved=%d retried=%d recovered=%d still_refused=%d",
				day, preservedCount, len(retryList), len(recovered), refusedSkipped)
		}
	} else {
		var frameRefs map[string]int
		if cp != nil {
			if f := cp.stage1().UnitFrame; f != nil {
				frameRefs = f.Lines
			}
		}
		allowPastEnd := func(kind, id string) bool {
			if frameRefs == nil {
				return false
			}
			_, ok := frameRefs[kind+"/"+id]
			return ok
		}
		units, refusedSkipped, refusedEntries, stage1Pickups, recResolutions, err = c.unitsWithStatsAndRecordingResolutionsAndRefusals(s1Ctx, day, allowPastEnd, true)
		if err == nil {
			refusedEntries = dedupeRefusedEntries(refusedEntries, units)
			recResolutions = dedupeRecordingResolutions(recResolutions)
			refusedSkipped = len(refusedEntries)
		}
	}
	if errors.Is(err, convsrc.ErrAway) {
		// The assistant's computer is not connected: the day cannot be read whole now. Not done; tried again after
		// the same wait as when the model is unavailable, instead of only at the next start.
		if dry {
			return nil, c.notePauseOf(day, err, "assistant")
		}
		return nil, &dailyPause{cause: err, what: "assistant"}
	}
	if err != nil {
		return nil, err
	}
	var bodySkips map[string]int
	var bodySkipByRef map[string]string
	if frozen != nil {
		bodySkips = cloneIntMap(frozen.BodyStateSkips)
	} else {
		curSkipRefs := c.drainBodyStateSkipRunRefs()
		if len(preservedBodySkipByRef) > 0 || len(curSkipRefs) > 0 {
			bodySkipByRef = make(map[string]string, len(preservedBodySkipByRef)+len(curSkipRefs))
			for ref, st := range preservedBodySkipByRef {
				bodySkipByRef[ref] = st
			}
			for ref, st := range curSkipRefs {
				bodySkipByRef[ref] = st
			}
			for _, u := range units {
				delete(bodySkipByRef, u.Ref)
			}
			bodySkips = bodySkipCountsFromRefs(bodySkipByRef)
		} else if len(preservedBodySkips) > 0 {
			bodySkips = cloneIntMap(preservedBodySkips)
		}
	}
	// Compute the effective recording dirty baseline for both refusal-retry and formal S1 snapshots:
	// preserve the earlier attempt's baseline for recordings NOT re-read in this attempt, and advance
	// only recordings freshly re-read under dirtySnap.
	curBase := c.St.ExportDirtyBaselineLocked(dirtySnap)
	effectiveDirtyBase := curBase
	if refusalRetry != nil && refusalRetry.DirtyBaseline.StoreInstance != "" && refusalRetry.DirtyBaseline.StoreInstance == curBase.StoreInstance {
		effectiveDirtyBase = store.DirtyRecordingsBaseline{
			StoreInstance: curBase.StoreInstance,
			Reasons:       cloneStringMap(refusalRetry.DirtyBaseline.Reasons),
			MarkSeq:       make(map[string]uint64, len(refusalRetry.DirtyBaseline.MarkSeq)+len(rereadRecIDs)),
		}
		for k, v := range refusalRetry.DirtyBaseline.MarkSeq {
			effectiveDirtyBase.MarkSeq[k] = v
		}
		for id := range rereadRecIDs {
			if r, ok := curBase.Reasons[id]; ok {
				if effectiveDirtyBase.Reasons == nil {
					effectiveDirtyBase.Reasons = map[string]string{}
				}
				effectiveDirtyBase.Reasons[id] = r
			} else {
				delete(effectiveDirtyBase.Reasons, id)
			}
			if seq, ok := curBase.MarkSeq[id]; ok {
				effectiveDirtyBase.MarkSeq[id] = seq
			} else {
				delete(effectiveDirtyBase.MarkSeq, id)
			}
		}
	}
	// Proportional refusal guard: if too many units were refused compared to what was read, leave the day open
	// and fail before acquiring Done/Items so a widespread refusal never silently drops a day.
	if !resumedS1 && refusedSkipped >= 3 && refusedSkipped > len(units) {
		return nil, fmt.Errorf("daily %s: %d units refused by the platform, only %d read; day left open", day, refusedSkipped, len(units))
	}
	// Retry-before-skip guard: platform transient refusals share Code "bad_request" with permanent
	// segment refusals; retry the first DailyReadRefusalRetries attempts under backoff before accepting skips.
	if !resumedS1 && !dry && refusedSkipped > 0 && priorRefusalRetries >= 0 && priorRefusalRetries < DailyReadRefusalRetries {
		if cp != nil && len(refusedEntries) > 0 {
			frozenUnits := make([]dailyFrozenUnit, len(units))
			for i := range units {
				frozenUnits[i] = freezeDailyUnit(units[i])
			}
			collRaw := c.exportCollectorCheckpoint()
			if len(collRaw) == 0 {
				collRaw = collectorSaved
			}
			savedOwner := make([]string, len(owner))
			copy(savedOwner, owner)
			snap := dailyStage1RefusalRetrySnapshot{
				PromptVersion:      schema.DailyPrompt,
				Ruleset:            schema.Ruleset,
				Forced:             forcedRun,
				Since:              daySince,
				Until:              dayUntil,
				SourceConfigHash:   srcCfgHash,
				Owner:              savedOwner,
				Units:              frozenUnits,
				RefusedEntries:     refusedEntries,
				Pickups:            stage1Pickups,
				RecordingRes:       snapshotRecordingResolutions(recResolutions),
				DirtyBaseline:      effectiveDirtyBase,
				Collector:          collRaw,
				BodyStateSkips:     cloneIntMap(bodySkips),
				BodyStateSkipByRef: cloneStringMap(bodySkipByRef),
			}
			if serr := cp.writeStage1RefusalRetrySnapshot(snap); serr != nil {
				cp.removeStage1RefusalRetrySnapshot()
				c.logf("daily %s stage-1 refusal-retry snapshot skipped (too_large=%t); retry will read the day again", day, errors.Is(serr, errStage1SnapshotTooLarge))
			}
		}
		return nil, fmt.Errorf("%w: daily %s had %d refused unit(s) (retry %d/%d before accepting skips)",
			ErrDailyReadRefusedRetry, day, refusedSkipped, priorRefusalRetries+1, DailyReadRefusalRetries)
	}
	if cp != nil && !resumedS1 {
		cp.removeStage1RefusalRetrySnapshot()
	}
	if !resumedS1 {
		c.verifyRelays(s1Ctx, units)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := stage1TrackerErr(s1Ctx); err != nil {
			return nil, err
		}
	}
	if !resumedS1 && cp != nil {
		// A resumed pass keeps exactly the units (and lines) the first read had, so its requests are the first ones;
		// the first read keeps that frame before any call to the model.
		if f := cp.stage1().UnitFrame; f != nil {
			var dropped, changed int
			units, dropped, changed = f.apply(units)
			if dropped+changed > 0 {
				c.logf("daily %s resumed on the first read's units: %d new left for the next pass, %d recording(s) changed meanwhile", day, dropped, changed)
			}
		} else {
			cp.writeStage1(false, func(s *dailyStage1) { s.UnitFrame = newUnitFrame(units) })
		}
	}
	if !dry {
		c.Live.SetReadRefused("daily", day, refusedSkipped)
	}
	if refusedSkipped > 0 {
		run.Counts["read_refused_skipped"] = refusedSkipped
		run.Notes = append(run.Notes, fmt.Sprintf("读取阶段跳过 %d 个被平台拒绝访问的会话（这些会话当天的内容不会自动补读；平台分段的内容已包含在所属对话里不丢；其他拒读需要时用 enkeep_rerun 重跑这一天）", refusedSkipped))
	}
	for st, cnt := range bodySkips {
		run.Counts["body_state_skipped:"+st] += cnt
	}
	// Acquire Done/Items sidecars only after the read stage succeeds so a read-stage failure never loads
	// items-v3.json into heap or rewrites it unchanged on deferred release (0.7.8).
	releaseDone, err := c.St.AcquireDone()
	if err != nil {
		return nil, err
	}
	doneReleased := false
	dropDone := func() {
		if !doneReleased {
			doneReleased = true
			// Persistence ordering invariant: never flush uncommitted Done overlay records
			// into done-index.jsonl if RunDaily exits before state.json commits them. Every
			// committed path persists state.json strictly before flushing done-index.jsonl
			// (clearing doneDirty); any remaining dirty keys belong to an uncommitted exit
			// and must be discarded before releaseDone.
			c.St.DiscardDirtyDone()
			releaseDone()
		}
	}
	defer dropDone()
	releaseItems, err := c.St.AcquireItems()
	if err != nil {
		return nil, err
	}
	itemsReleased := false
	dropItems := func() {
		if !itemsReleased {
			itemsReleased = true
			releaseItems()
		}
	}
	defer dropItems()
	releaseLedgers, err := c.holdAllLedgers()
	if err != nil {
		return nil, err
	}
	ledgerReleased := false
	releaseLedgersOnce := func() {
		if ledgerReleased {
			return
		}
		ledgerReleased = true
		releaseLedgers()
		if c.CommitPhaseObserver != nil {
			refs := c.St.TotalLedgerRefs()
			held := true
			if c.St.TryLock() {
				held = false
				c.St.Unlock()
			}
			c.CommitPhaseObserver("release_ledgers", fmt.Sprintf("refs=%d locked=%v", refs, held))
		}
	}
	// Fallback only. The success path releases ledgers explicitly while
	// holding St.Lock between Save and Publish (see the S5 commit below); this
	// defer covers early returns and commit failures and reacquires the lock
	// if the body already unlocked, because ledger release requires it.
	defer func() {
		if ledgerReleased {
			return
		}
		if stLocked {
			if c.CommitPhaseObserver != nil {
				c.CommitPhaseObserver("fallback_release", "still_locked")
			}
			releaseLedgersOnce()
			return
		}
		c.St.Lock()
		if c.CommitPhaseObserver != nil {
			c.CommitPhaseObserver("fallback_release", "reacquired_lock")
		}
		releaseLedgersOnce()
		c.St.Unlock()
	}()
	if frozen != nil {
		var recheck dailyResumeRecheck
		units, restoredDecisions, recheck = c.recheckFrozenDailyAdmission(day, units, restoredDecisions, c.Config().triage())
		c.logf("daily %s resumed S1 from frozen snapshot: units=%d admitted=%d removed_forgotten=%d blocked_chats=%d filtered_sender_lines=%d private_lines=%d empty_units=%d",
			day, frozen.UnitsTotal, len(units), recheck.ForgottenUnits, recheck.BlockedChats, recheck.BlockedSenders, recheck.PrivateLines, recheck.EmptyUnits)
	}
	var preclean PrecleanStats
	if !resumedS1 {
		units, preclean = PrecleanUnits(units, c.St.S)
	}
	if preclean.BoilerplateLines > 0 {
		run.Counts["preclean_boilerplate_lines"] = preclean.BoilerplateLines
	}
	if preclean.TemplateLines > 0 {
		run.Counts["preclean_template_lines"] = preclean.TemplateLines
	}
	if d := preclean.BytesBefore - preclean.BytesAfter; d > 0 {
		run.Counts["preclean_bytes_stripped"] = d
	}
	if preclean.S3UnitsDropped > 0 {
		run.Counts["preclean_s3_units_dropped"] = preclean.S3UnitsDropped
	}
	var m model.Model
	var metered *model.Metered
	if c.Model != nil {
		metered = &model.Metered{Model: c.Model, Usage: usage, Day: day}
		m = metered
	}
	// 0. Who is who (3.2): the intersection list counts the day's dealings, the attribution checks sample it.
	if cp != nil {
		// The ledger cache write may have been staged in the transaction that never committed; the S1 snapshot
		// is the resume path's copy and prevents another full project fan-out.
		c.adoptResumeKBProjects(cp.stage1().KBProjects)
	}
	var known *known
	if frozen != nil {
		known = frozen.Known.restore()
		if !dry {
			// Only admitted units are in the snapshot; dropped-unit speaker checks
			// cannot be reconstructed without reading the KB again. Contacts and
			// source notes for the admitted set are replayed locally with the frozen owner.
			c.replayContacts(day, units, owner)
			c.checkSpeakers(day, units)
			c.weakOwnerNote(units)
		}
	} else {
		var kerr error
		known, kerr = c.knownEntitiesWithBudget(s1Ctx)
		if kerr != nil {
			return nil, kerr
		}
		if err := ctx.Err(); err != nil {
			return nil, err // stopped during the entity reads; the checkpoint keeps the first read's frame
		}
		if cp != nil {
			cp.writeStage1(false, func(s1 *dailyStage1) { s1.KBProjects = c.kbProjectsCacheSnapshot() })
		}
		if !dry {
			c.observeContacts(s1Ctx, day, units)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if err := stage1TrackerErr(s1Ctx); err != nil {
				return nil, err
			}
			c.checkSpeakers(day, units)
			c.weakOwnerNote(units)
		}
	}
	// 1. Triage: one set of rules for every source. A frozen snapshot restores
	// the exact decisions instead of asking the rules or the model again.
	cfg := c.Config().triage()
	byRef := map[string]*Unit{}
	for i := range units {
		u := &units[i]
		byRef[u.Ref] = u
	}
	funnel := store.Funnel{Chats: map[string]int{}, Tokens: map[string]int{}, Sources: map[string]int{}}
	if cfg.Tiers {
		funnel.Tiers, funnel.TierTokens = map[string]int{}, map[string]int{}
	}
	var admitted []triage.Decision
	var decisions []triage.Decision
	modelDown := false
	var downErr error // the hub's answer when the model was unavailable
	if frozen != nil {
		decisions = restoredDecisions
		admitted = append([]triage.Decision(nil), decisions...)
		if frozen.Funnel.Chats != nil || frozen.Funnel.Sources != nil {
			funnel = frozen.Funnel
		}
		funnel.Admitted = len(admitted)
		for k, v := range frozen.TriageCounts {
			run.Counts[k] += v
		}
		if frozen.RecordingByKind != nil {
			run.RecordingByKind = store.CloneRecordingByKind(frozen.RecordingByKind)
		}
		c.St.S.Funnel[day] = funnel
		c.recordAdmitted(day, admitted, dry)
	} else {
		contacts, topics := c.contactSet(), c.topics(known)
		decisions = make([]triage.Decision, len(units))
		for i := range units {
			u := &units[i]
			decisions[i] = triage.Decide(triage.Chat{Entity: u.Entity, Meta: u.Meta, Lines: u.Lines, OwnerRecently: u.OwnerRecently, OwnerLast: u.OwnerLast, OwnerNames: owner,
				Who: u.Who, Contacts: contacts, Topics: topics}, cfg)
			decisions[i].Chat = u.Ref
		}
		// Contacts and topic lists are only consumed by triage.Decide.
		contacts = nil
		topics = nil
		if admitSmallDay(decisions, units, cfg) {
			run.Notes = append(run.Notes, "当天数据量小，除屏蔽、群发邮件外全部读（其他邮件仍由模型分类）")
		}
		live.progress(func(p *Progress) { p.Stage, p.Total = "分拣", len(decisions) })
	}
	if resumedS1 {
		frozenUnitsTotal = frozen.UnitsTotal
		frozenLanguage = frozen.Language
		frozenDroppedRefs = append([]string(nil), frozen.DroppedRefs...)
		// The admitted units, decisions, known-entity table, funnel and collector
		// state have all been transferred or copied. Drop the rest of the frozen
		// payload before the model-facing Stage 2 work.
		frozen = nil
		restoredDecisions = nil
	}
	if !resumedS1 {
		aiCalls := 0
		for i := range decisions {
			if decisions[i].Action == triage.AI {
				aiCalls++
			}
		}
		for i := range decisions {
			if err := ctx.Err(); err != nil {
				return nil, err // stopped: the triage asked so far is in the checkpoint
			}
			d := &decisions[i]
			u := byRef[d.Chat]
			if d.Action == triage.AI {
				live.progress(func(p *Progress) { p.Done, p.Unit = i+1, u.Meta.Name })
				c.aiTriage(ioCtx, lockFree(m), u, d, owner, run, &modelDown, &downErr, aiCalls >= 2)
			}
			funnel.Chats[d.Rule+"→"+d.Action]++
			funnel.Tokens[d.Action] += d.Tokens
			funnel.Sources[sourceOf(u)]++
			admittedUnit := d.Action == triage.Include || d.Action == triage.Window
			if isRecordingUnit(u) {
				recSt, recKind := recordingKindStatsFor(run, u)
				if recSt != nil {
					recSt.Scanned++
					if funnel.RecordingKinds == nil {
						funnel.RecordingKinds = map[string]int{}
					}
					funnel.RecordingKinds[recKind]++
					run.Counts["recording_scanned:"+recKind]++
					if admittedUnit {
						recSt.Admitted++
						run.Counts["recording_admitted:"+recKind]++
					}
				}
				if !admittedUnit && (d.Action == triage.Drop || (!modelDown && (d.Action != triage.DigestOnly || m != nil))) {
					if recID := recordingIDOfUnit(u); recID != "" {
						skipCur := formatRecordingNonContentCursor("triage", u.EntryUpdated)
						recResolutions = append(recResolutions, recordingDirtyResolution{
							id:         recID,
							reason:     "triage_skipped",
							cursor:     skipCur,
							clearDirty: true,
						})
					}
				}
			}
			if admittedUnit {
				admitted = append(admitted, *d)
				if cfg.Tiers {
					funnel.Tiers[d.Tier]++
					funnel.TierTokens[d.Tier] += d.Tokens
				}
			} else if cfg.Tiers && d.Rule == triage.RNoise {
				funnel.Tiers["noise"]++
				funnel.TierTokens["noise"] += tokensOf(u)
			}
			run.Counts["triage_"+d.Action]++
		}
		funnel.Admitted = len(admitted)
		c.St.S.Funnel[day] = funnel
		c.recordAdmitted(day, admitted, dry)
		triage.Order(admitted)
		if n := c.focusFirst(s1Ctx, admitted, byRef); n > 0 {
			run.Counts["focus_first"] = n // first-run replay: units about the user's focus (first-run question 3) first
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := stage1TrackerErr(s1Ctx); err != nil {
			return nil, err
		}
	}
	live.progress(func(p *Progress) {
		p.Stage, p.Done, p.Total, p.Unit, p.Refused = "摘要", 0, len(admitted), "", countRefusalsOnly(run.Refusals)
	})

	tTriage := time.Now()
	if !resumedS1 {
		if refusedSkipped > 0 {
			c.logf("daily %s stage read+triage done: units=%d admitted=%d refused_skipped=%d elapsed=%.1fs", day, len(units), len(admitted), refusedSkipped, tTriage.Sub(t0).Seconds())
		} else {
			c.logf("daily %s stage read+triage done: units=%d admitted=%d elapsed=%.1fs", day, len(units), len(admitted), tTriage.Sub(t0).Seconds())
		}
	}
	// 2. Digest every admitted unit, most valuable first. With Workers > 1 the calls are made concurrently first;
	// the answers are then taken in this same order, so everything the answers change stays single-threaded.
	// The recording-unit entity lexicon depends only on persisted state, never on the individual unit; compute it
	// at most once from the pre-digest state snapshot whenever this pass has any admitted recording unit so both
	// prefetch and sequential digestion (and Workers == 1 vs Workers > 1) share identical request keys.
	b := c.builder(day, owner)
	var sharedRecordingLexicon *string
	if m != nil && !modelDown {
		for _, d := range admitted {
			if isRecordingUnit(byRef[d.Chat]) {
				lex := buildRecordingLexicon(c.state(), DefaultRecordingLexiconBytes)
				if saved := cp.stage1(); saved.Complete && saved.RecordingLexicon != nil {
					lex = *saved.RecordingLexicon // the first pass's requests, whatever was saved since
				}
				sharedRecordingLexicon = &lex
				break
			}
		}
	}
	var priorDone *forcedDayDone
	var stageLedger *string
	if slices.Contains(c.St.S.ForceReruns, day) {
		var ferr error
		priorDone, ferr = c.buildForcedDayDone(day)
		if ferr != nil {
			return nil, ferr
		}
		stageLedger = &priorDone.ledgerDigest
	}
	if !dry {
		if preSeq, _, derr := c.drainLiveDeltaLocked(); derr != nil {
			c.logf("daily %s pre-digest live-delta drain: %v", day, derr)
		} else if preSeq > pendingDrainSeq {
			pendingDrainSeq = preSeq
		}
		c.beginDailyClaimsReread(day, schema.DailyPrompt, schema.Ruleset, run.ID)
		defer c.releaseClaimsReread()
		if m != nil && !modelDown {
			if resumedS1 {
				c.forgetDroppedUnitsClaimsReread(day, droppedDecisionRefs(frozenDroppedRefs))
			} else {
				c.forgetDroppedUnitsClaimsReread(day, decisions)
			}
		}
	}
	stageLang := c.language()
	if frozenLanguage != "" {
		stageLang = frozenLanguage
	}
	if m != nil && !modelDown && stageLedger == nil {
		ld := c.ledgerDigest()
		if saved := cp.stage1(); saved.Complete && saved.StageLedger != nil {
			ld = *saved.StageLedger // the first pass's requests, whatever was saved since
		}
		stageLedger = &ld
	}
	var pw *prefetchWindow
	var prefetchedAttempts int
	closePrefetch := func() {
		if pw != nil {
			pw.Close()
			prefetchedAttempts = pw.attempted // Close joined the workers.
			pw = nil
			m = metered
		}
	}
	attemptsAtStart := metered.AttemptsCount()
	if m != nil && !modelDown && c.workers() > 1 {
		prefetchOpts := c.prefetchOpts
		prefetchOpts.lang = stageLang
		pw = c.newPrefetchWindow(ctx, day, metered, admitted, byRef, b, owner, known, sharedRecordingLexicon, stageLedger, priorDone, prefetchOpts)
		m = pw
		defer closePrefetch()
	}
	partSeq := 0
	// Stage 1 is done: what Stage 2's requests are built from is kept, so a resumed pass asks the same.
	unitsTotal := len(units)
	if resumedS1 {
		unitsTotal = frozenUnitsTotal
	} else {
		cp.writeStage1(true, func(s1 *dailyStage1) {
			s1.Units, s1.Admitted, s1.Refused = len(units), len(admitted), refusedSkipped
			s1.StageLedger, s1.RecordingLexicon = stageLedger, sharedRecordingLexicon
		})
		snap := dailyStage1Snapshot{
			PromptVersion:   schema.DailyPrompt,
			Ruleset:         schema.Ruleset,
			Owner:           append([]string(nil), owner...),
			Language:        stageLang,
			UnitsTotal:      len(units),
			AdmittedTotal:   len(admitted),
			RefusedSkipped:  refusedSkipped,
			Units:           make([]dailyFrozenUnit, 0, len(admitted)),
			Decisions:       append([]triage.Decision(nil), admitted...),
			Known:           snapshotKnownFrom(known),
			Funnel:          funnel,
			TriageCounts:    snapshotTriageCounts(run.Counts),
			BodyStateSkips:  cloneIntMap(bodySkips),
			Collector:       c.exportCollectorCheckpoint(),
			RecordingByKind: store.CloneRecordingByKind(run.RecordingByKind),
			DroppedRefs:     droppedTriageRefs(decisions),
			RecordingRes:    snapshotRecordingResolutions(recResolutions),
			DirtyBaseline:   effectiveDirtyBase,
		}
		for _, d := range admitted {
			if u := byRef[d.Chat]; u != nil {
				snap.Units = append(snap.Units, freezeDailyUnit(*u))
			}
		}
		if len(snap.Units) == len(snap.Decisions) {
			if serr := cp.writeStage1Snapshot(snap); serr != nil {
				// No path, content or underlying error is logged.
				c.logf("daily %s frozen S1 snapshot not written; a later resume will read the day again", day)
			}
		}
	}
	cp.setRecordingByKind(run.RecordingByKind)
	cp.complete(DailyStageS1)
	if cp != nil {
		cp.removeStage1RefusalRetrySnapshot()
		cp.removeStage1Sources()
	}
	clearProbe()
	if c.DailyStageHook != nil && !dry {
		c.DailyStageHook(DailyStageS1)
	}
	if cp.hasCompleted(DailyStageS2) {
		cp.beginS2Replay()
		if prog != nil {
			prog.EnterStage(DailyStageS2Replay)
		}
	} else {
		cp.begin(DailyStageS2)
		if prog != nil {
			prog.EnterStage(DailyStageS2)
		}
	}
	s2HighDone, s2HighTotal := cp.s2HighWater()
	tS2 := time.Now()
	nAdmitted := len(admitted)
	visited := 0
	if prog != nil {
		prog.NoteUnits(0, nAdmitted)
	}
	c.logf("daily %s stage S2 start: admitted=%d replay=%t", day, nAdmitted, cp.hasCompleted(DailyStageS2) || s2HighDone > 0)
	var recIdx *soleRecordingIndex
	if !dry {
		c.St.StartDoneJournal()
		defer c.St.StopDoneJournal()
	}
	// Stance inputs are capped copies of the same units. A sequential pass is
	// about to release each unit's lines, so it builds them now. A prefetch
	// window still owns its bounded unit references and keeps the bodies until
	// it closes; that path builds them after close, immediately before the
	// Stage 2 slices are released.
	stanceMode := c.Config().StanceLayerMode()
	stanceV2Mode := c.Config().EffectiveStanceV2Mode()
	var stanceUnits []stance.Unit
	var stanceV2Units []stancev2.Unit
	buildStanceInputs := func() {
		if dry || c.Model == nil || modelDown {
			return
		}
		if stanceMode == StanceLayerShadow || stanceMode == StanceLayerOn {
			stanceUnits = buildStanceUnitsFromAdmitted(day, admitted, byRef, c.dailyStanceMaxUnits(), cfg.Private)
		}
		if stanceV2Mode == StanceV2Shadow || stanceV2Mode == StanceV2On {
			stanceV2Units = buildStanceV2UnitsFromAdmitted(day, admitted, byRef, c.dailyStanceV2MaxUnits(), cfg.Private)
		}
	}
	stanceInputsBuilt := false
	if pw == nil {
		buildStanceInputs()
		stanceInputsBuilt = true
	}
	// Stage 2 no longer writes state.json as it goes: each finished unit is a line of the checkpoint, its answer is
	// in raw/, and the state is written once, at the commit.
	refOccurrences := make(map[string]int, len(admitted))
	var passRecRefs map[string]struct{}
	for _, d := range admitted {
		refOccurrences[d.Chat]++
		if u := byRef[d.Chat]; isRecordingUnit(u) {
			if passRecRefs == nil {
				passRecRefs = map[string]struct{}{}
			}
			passRecRefs[u.Ref] = struct{}{}
		}
	}
	s2RecCtx := withStage1ReadBudget(ioCtx, day, c.stage1ReadTimeout())
	for ui, d := range admitted {
		if err := ctx.Err(); err != nil {
			closePrefetch()
			return nil, err
		}
		if err := yieldStep(ioCtx); err != nil {
			closePrefetch()
			return nil, err
		}
		u := byRef[d.Chat]
		if !dry {
			_ = c.St.TakeDoneJournal() // keys of a unit that did not finish are not this one's
		}
		var err error
		if m == nil || modelDown {
			run.Counts["digest_skipped_no_model"]++
			continue
		}
		visited++
		live.progress(func(p *Progress) { p.Unit = u.Meta.Name })
		var recTrack *recordingDigestTrack
		if isRecordingUnit(u) {
			var rerr error
			recTrack, rerr = c.beginRecordingDigest(s2RecCtx, &recIdx, passRecRefs, u, !dry) // its knowledge-base read releases the store's lock
			if rerr != nil {
				closePrefetch()
				return nil, rerr
			}
		}
		digestedBefore := run.Counts["digested"] + run.Counts["digest_replayed"]
		skippedBefore := countDailySkipped(run.Refusals)
		wasMarkedBefore := c.claimsReread != nil && claimsRereadHas(c.St.S, c.claimsReread.roundKey, u.Ref, u.Day)
		if !dry {
			c.setActiveClaimsRereadUnit(u.Ref, u.Day)
		}
		var cachedParts []dailyCachedPart
		// A unit over the batch size is read in parts (dailyParts); a part the model refuses or answers unreadably
		// is split further. On a forced rerun, dailyForcedPlan walks the shared split tree to replay already-answered
		// sub-parts (including from earlier prompt versions) and send only never-answered or unparseable leaves.
		for _, p := range dailyParts(u, d) {
			for _, wp := range dailyForcedPlanWithLang(stageLang, u, p.d, p.part, known, priorDone) {
				if wp.missingRaw {
					run.Counts["digest_raw_missing"]++
				}
				if wp.unparsedRaw {
					run.Counts["digest_unparsed_requeued"]++
				}
				wpSkippedBefore := countDailySkipped(run.Refusals)
				err = c.batch("daily", u, wp.d, wp.part, wp.depth, run, func(d triage.Decision, part string) error {
					return c.digestWithTrackLexiconAndKey(ctx, lockFree(m), b, u, d, part, owner, known, run, recTrack, sharedRecordingLexicon, stageLedger, wp.matchedKey, stageLang, wp.missingRaw, wp.unparsedRaw, &cachedParts, len(admitted) >= 2)
				})
				if pw != nil {
					pw.Advance(partSeq)
				}
				partSeq++
				if err != nil {
					break
				}
				if len(wp.staleKeys) > 0 && countDailySkipped(run.Refusals) == wpSkippedBefore {
					c.clearUnparsedRejectionsForKeys(wp.staleKeys)
				}
			}
			if err != nil {
				break
			}
		}
		if err != nil {
			if !dry {
				// Treat a mid-unit model interruption identically to a partial refusal:
				// restore pre-round groups, drop the backup and reread marker, and roll
				// back this unit's authoritative-read epoch so a later resume re-runs
				// forget-then-insert cleanly (including superseding any fast-path event
				// observed while the model was unavailable).
				c.finishUnitClaimsReread(u.Ref, u.Day, true)
			}
			closePrefetch()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			// A unit the model could not read: unavailable, or an error that held after every fallback model. The day
			// is not done either way (0.2.0-beta.33): what was read is kept, the rest waits and the day runs again from
			// where it stopped, as when the model is away. Counting the unit as an error and finishing the day would
			// mark the day read with the current prompt, and a rerun would then skip the unit for good.
			modelDown, downErr = true, err
			if h, ok := model.Held(err); ok {
				// The hub held the model's connection past the call's wait: the unit goes back to the queue, not an error.
				run.Notes = append(run.Notes, "模型等闸（hub 压闸："+h.Message+"）：没读完的段放回队列，闸开后这一天接着读")
			} else if errors.Is(err, model.ErrUnavailable) {
				run.Notes = append(run.Notes, "模型不可用（"+modelReason(err)+"）：只做了分拣和确定性检查")
			} else if !errors.Is(err, model.ErrUnreadableOutput) {
				run.Notes = append(run.Notes, fmt.Sprintf("%s：%v（这一天稍后从这里接着读）", u.Meta.Name, err))
				run.Counts["digest_errors"]++
			}
			continue
		}
		if !dry {
			hadSkipped := countDailySkipped(run.Refusals) > skippedBefore
			if !hadSkipped && !wasMarkedBefore && len(cachedParts) > 0 && c.claimsReread != nil && claimsRereadHas(c.St.S, c.claimsReread.roundKey, u.Ref, u.Day) {
				for _, part := range cachedParts {
					if raw, rerr := c.St.Raw(part.done.Raw); rerr == nil {
						c.ingestWithTrack(b, u, part.d, owner, known, string(raw), part.done, run, c.storedRewrite(part.done), recTrack)
					}
				}
			}
			c.finishUnitClaimsReread(u.Ref, u.Day, hadSkipped)
		}
		if recTrack != nil {
			if run.Counts["digested"]+run.Counts["digest_replayed"] > digestedBefore {
				if recSt, recKind := recordingKindStatsFor(run, u); recSt != nil {
					recSt.Digested++
					run.Counts["recording_digested:"+recKind]++
				}
				c.finishRecordingDigestWithDirtySnapAndBaseline(recTrack, u.Day, run, dry, dirtySnap, commitDirtyBaseline)
			} else if !dry {
				c.commitRecordingUnitGuardedWithBaseline(recTrack.unit, dirtySnap, commitDirtyBaseline, run)
			}
		}
		if pw != nil {
			pw.noteUnitProgress(ui + 1)
		}
		live.progress(func(p *Progress) {
			p.Done = ui + 1
			p.Refused = countRefusalsOnly(run.Refusals)
		})
		if prog != nil {
			prog.NoteUnits(ui+1, len(admitted))
		}
		if !dry {
			displayDone := max(s2HighDone, ui+1)
			displayTotal := max(s2HighTotal, len(admitted))
			if ui+1 <= s2HighDone {
				cp.noteReplayedUnits(ui + 1)
			}
			cp.setRecordingByKind(run.RecordingByKind)
			cp.unitDone(u.Ref, c.St.TakeDoneJournal()) // the unit's raw/ keys, for the audit and a forget
			cp.progress(displayDone, displayTotal)
			if pw == nil && refOccurrences[d.Chat] == 1 {
				// No prefetch goroutine can still read this unit, and no second
				// occurrence shares its pointer: release its body now.
				u.Lines = nil
			}
			if c.DailyUnitHook != nil {
				c.DailyUnitHook(displayDone)
			}
			if c.BackgroundPaused() {
				// pause_background stops here and keeps what was read in the state, as before: the pause is the
				// user's, and the next pass reuses the state (the checkpoint is dropped once the state moved on).
				closePrefetch()
				live.progress(func(p *Progress) { p.Paused = true })
				return nil, ErrBackgroundPaused
			}
		}
	}
	closePrefetch()
	digestProgress := DailyDigestProgress{
		ModelAttempts: metered.AttemptsCount() - attemptsAtStart + prefetchedAttempts,
		VisitedUnits:  visited,
		SavedParts:    run.Counts["digested"] - run.Counts["digest_raw_reused"],
		PendingParts:  run.Counts["daily_unreadable_pending"],
	}
	cp.setDigestProgress(digestProgress)
	c.logf("daily %s extraction: attempts=%d visited=%d raw_saved=%d pending_parts=%d", day,
		digestProgress.ModelAttempts, digestProgress.VisitedUnits, digestProgress.SavedParts, digestProgress.PendingParts)
	if m != nil && modelDown {
		// The model went away before every admitted unit was read (or before the rules' open cases were triaged): the
		// day is not done. What was read is kept; the day runs again when the model is back, from where it stopped.
		if downErr == nil {
			downErr = model.ErrUnavailable
		}
		if errors.Is(downErr, model.ErrUnreadableOutput) {
			// The unfinished checkpoint is retried by the normal daily backoff.
			// Its accepted raw parts can be replayed, and source cursors stay at the prior commit.
			return nil, downErr
		}
		if dry {
			return nil, c.notePause(day, downErr)
		}
		return nil, &dailyPause{cause: downErr}
	}
	if m != nil && !dry {
		c.clearPause()
	}
	if !stanceInputsBuilt {
		closePrefetch() // idempotent; guarantees no background reader remains
		buildStanceInputs()
		stanceInputsBuilt = true
	}
	if n := run.Counts["digest_raw_missing"]; n > 0 {
		run.Notes = append(run.Notes, fmt.Sprintf("强制重跑有 %d 个已记录块缺失原始答复，已按未读重新送模型", n))
		c.logf("daily %s forced rerun: %d done part(s) missing raw answer, re-sent to model", day, n)
		if !dry {
			if rec, ok := c.Model.(interface{ RecordMissingRaw(int) }); ok {
				rec.RecordMissingRaw(n)
			}
		}
	}
	if n := run.Counts["digest_unparsed_requeued"]; n > 0 {
		run.Notes = append(run.Notes, fmt.Sprintf("强制重跑有 %d 个历史已读块的原始答复不可解析，已按未读重新送模型", n))
		c.logf("daily %s forced rerun: %d done part(s) had unparseable raw answer, re-sent to model", day, n)
	}
	// Snapshot triage-admitted units (capped to the per-day stance limit upfront
	// so excess bodies are never retained across Stage 3/4) BEFORE releasing
	// Stage 2 slices. Blocked chats/senders, privacy keywords, bulk mail, noise,
	// and non-intersect units are strictly excluded.
	if !dry {
		cp.progress(max(s2HighDone, len(admitted)), max(s2HighTotal, len(admitted)))
	}
	cp.writeStage1(true, func(s1 *dailyStage1) { s1.StanceUnits, s1.StanceUnitsSet = stanceUnits, true })
	// The prefetch window is closed, so no background reader can still use the
	// units' bodies. They are not needed by Stages 3-6.
	for _, d := range admitted {
		if u := byRef[d.Chat]; u != nil {
			u.Lines = nil
		}
	}
	// Release digest-only sidecars (Items + Done), Stage 1/2 lookup tables, and the key-only forced-rerun index
	// immediately after Stage 2 digestion so their heap never overlaps with Stage 3 streaming consolidation,
	// Stage 4 exits, or the post-commit stance pass.
	priorDone = nil
	recIdx = nil
	stageLedger = nil
	sharedRecordingLexicon = nil
	b = nil
	known = nil
	owner = nil
	cfg = triage.Config{}
	nUnits := unitsTotal
	docObserved := docObservations(units) // recorded at the commit: what this pass read of the documents and meetings
	units = nil
	byRef = nil
	admitted = nil
	decisions = nil
	// The units' Done records wait for the commit: they are taken out of the overlay here, so releasing the sidecar
	// discards them instead of writing done-index.jsonl ahead of state.json, and put back right before Stage 5.
	pendingDone := c.St.DirtyDoneRecords()
	c.ageItemCommitments(maxDay(day, latestActiveDayOf(c.St.S)), run)
	dropItems()
	dropDone()
	cp.setRecordingByKind(run.RecordingByKind)
	cp.complete(DailyStageS2)
	c.logf("daily %s stage S2 done: units=%d/%d replayed=%d real=%d elapsed=%.1fs",
		day, nAdmitted, nAdmitted, run.Counts["digest_replayed"], run.Counts["digested"], time.Since(tS2).Seconds())
	if c.DailyStageHook != nil && !dry {
		c.DailyStageHook(DailyStageS2)
	}
	if !dry {
		c.finishClaimsReread()
	}
	if c.St.HasColdTier() && !c.St.ColdLoaded() {
		runtime.GC()
	}
	tDigest := time.Now()
	// 3. Consolidation: the day's new entries recalled, judged and filed, counted, statuses settled.
	// Only a day the model really read counts as active: a day without a model, or one whose
	// units were all screened out before any call, is not counted, or the reruns' empty days would put entries to
	// sleep early. A unit read before with the same prompt and reused counts as read.
	if nUnits > 0 && dayRead(metered, run) {
		c.MarkActive(day)
		cp.markActiveDay()
	}
	if !dry {
		// Drain any LiveDelta tombstones/fast observations that arrived during digestion before consolidation.
		if midSeq, _, derr := c.drainLiveDeltaKeepEpochsLocked(); derr != nil {
			c.logf("daily %s pre-consolidate live-delta drain: %v", day, derr)
		} else if midSeq > pendingDrainSeq {
			pendingDrainSeq = midSeq
		}
		if _, err := c.Migrate(); err != nil {
			run.Notes = append(run.Notes, "迁移旧判断层："+err.Error())
		}
		var cm model.Model
		if m != nil && !modelDown {
			cm = m
		}
		var histTouched map[string]bool
		if histPrevUpdated != nil {
			histTouched = map[string]bool{}
			for id, e := range c.St.S.Entries {
				if e != nil && e.Updated != histPrevUpdated[id] {
					histTouched[id] = true
				}
			}
			histPrevUpdated = nil
		}
		// Consolidation takes the store's lock per batch (the weekly pass's way): the lock is free while the model
		// judges, and the replies go to the checkpoint.
		if err := yieldPoint(ioCtx); err != nil {
			return nil, err
		}
		cp.begin(DailyStageS3)
		usage.Flush(c.St)
		c.St.Unlock()
		stLocked = false
		cerr := c.consolidateExec(ctx, cp.model(cm), day, run, histTouched, true, true)
		c.St.Lock()
		stLocked = true
		if cerr != nil {
			return nil, cerr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cp.complete(DailyStageS3)
		if c.DailyStageHook != nil {
			c.DailyStageHook(DailyStageS3)
		}
		// settle_v2 wiring (default off = no-op). Runs after the legacy
		// consolidation so it sees the final statuses; shadow is read-only and
		// writes the content-free comparison report, on applies settler closures and
		// current statuses through the COW entry API before exits are compiled.
		if _, err := c.RunSettleV2(day, run); err != nil {
			c.logf("daily %s settle_v2: %v", day, err)
			run.Counts["settle_v2_error"]++
		}
		cp.complete(DailyStageS3b)
	}
	tCons := time.Now()
	// 4. Proposals that a day can already make, and the queue's upkeep; commitments past due are flagged.
	if !dry {
		// Drain any LiveDelta tombstones/fast observations before signals & exit compilation.
		if midSeq, _, derr := c.drainLiveDeltaKeepEpochsLocked(); derr != nil {
			c.logf("daily %s pre-exits live-delta drain: %v", day, derr)
		} else if midSeq > pendingDrainSeq {
			pendingDrainSeq = midSeq
		}
	}
	c.expire()
	c.markCommitments(day, run)
	if err := yieldPoint(ioCtx); err != nil {
		return nil, err
	}
	// Signals and exits keep the store's lock between their touches of the state; their calls to the hub and the
	// model (and the signals' fan-outs) run with it released (store_io.go).
	if err := c.afterDailyCheckpointed(withStoreIO(ctx, sio), lockFree(m), day, run, dry, cp); err != nil { // signals and the ledger, then the exits (curate/exits.go)
		if cerr := ctx.Err(); cerr != nil {
			// A stop, not the hub holding the model: nothing is noted, the state is not written.
			return nil, cerr
		}
		// The hub held the model past a call's wait (model.ErrPaused): the day stays open, as when a unit could not
		// be read; the next pass runs it again from here (what was kept is not asked again).
		return nil, &dailyPause{cause: err}
	}
	if c.DailyStageHook != nil && !dry {
		c.DailyStageHook(DailyStageS4c)
	}
	if err := ctx.Err(); err != nil && !dry {
		return nil, err
	}
	if !dry {
		// The last safe point before the writes: nothing between here and the commit waits on the host.
		if err := yieldPoint(ioCtx); err != nil {
			return nil, err
		}
		noteYields(ctx, run)
		// Commit deterministic non-admitted recording resolutions (cursor advancement + DirtyRecordings cleanup)
		// and preserve any concurrent kb.changed marks that arrived during this pass.
		c.applyRecordingDirtyResolutionsLockedWithBaseline(recResolutions, dirtySnap, commitDirtyBaseline, run)
		c.St.PreserveConcurrentDirtyRecordingsLocked(dirtySnap)
		// Where the day's time went (0.2.0-beta.41), to find what is not a model call: wall seconds per stage.
		if refusedSkipped > 0 {
			c.logf("daily %s took %.0fs: read and triage %.0fs, digest %.0fs, consolidate %.0fs, signals and exits %.0fs (read_refused_skipped=%d)", day, time.Since(t0).Seconds(),
				tTriage.Sub(t0).Seconds(), tDigest.Sub(tTriage).Seconds(), tCons.Sub(tDigest).Seconds(), time.Since(tCons).Seconds(), refusedSkipped)
		} else {
			c.logf("daily %s took %.0fs: read and triage %.0fs, digest %.0fs, consolidate %.0fs, signals and exits %.0fs", day, time.Since(t0).Seconds(),
				tTriage.Sub(t0).Seconds(), tDigest.Sub(tTriage).Seconds(), tCons.Sub(tDigest).Seconds(), time.Since(tCons).Seconds())
		}
		if recSummary := FormatRecordingKindStats(run.RecordingByKind); recSummary != "" {
			c.logf("daily %s recordings by kind: %s", day, recSummary)
		}
		// Commit source cursors and ActiveDays only after the whole day completed. In particular, the model-down return
		// above leaves them untouched so a retry rereads everything the model could not summarize.
		c.collectEnd(day, nUnits)
		if m != nil && !modelDown && dayRead(metered, run) {
			c.commitDocObserved(day, docObserved)
		}
	}
	if metered != nil {
		run.Counts["model_calls"] = metered.Calls
	}
	m = nil
	metered = nil
	usage.Flush(c.St)
	for _, u := range c.St.S.Usage {
		if u.Day == day {
			run.Tokens += u.In + u.Out
		}
	}
	cacheRead, cacheWrite := 0, 0
	for _, u := range c.St.S.Usage {
		if u != nil && u.Day == day {
			cacheRead += u.CacheRead
			cacheWrite += u.CacheWrite
		}
	}
	if cacheRead > 0 || cacheWrite > 0 {
		c.logf("daily %s model cache read=%d write=%d", day, cacheRead, cacheWrite)
	}
	run.Finished = c.now().UTC().Format(time.RFC3339)
	run.Report = c.dailyReport(day, run, funnel)
	funnel = store.Funnel{}
	c.St.S.Runs = append(c.St.S.Runs, run)
	if dry {
		return run, nil
	}
	// Two-phase LiveDelta commit order:
	// Phase 1 (without fastMu): Drain LiveDelta -> Re-tier/Save Primary State -> Publish -> Truncate LiveDelta.
	// Phase 2 (under fastMu.TryLock): Clear quiescent epoch tables via SaveHotStateOnly -> Publish.
	endSeq, _, derr := c.drainLiveDeltaKeepEpochsLocked()
	if derr != nil {
		return run, derr
	}
	drainSeq := max(pendingDrainSeq, endSeq)
	stage1 := func() error {
		switch {
		case c.St.HasColdTier() && !c.St.ColdLoaded():
			return c.St.RetierStreaming("")
		case !c.St.HasColdTier() && (store.ColdForced() || len(c.St.S.Entries) >= store.ColdTierMinEntries):
			return c.St.Retier("")
		default:
			return c.St.Save()
		}
	}
	// The units' Done records (and those other holders released meanwhile) go back under a fresh acquisition so the
	// commit writes them right after state.json.
	var releaseCommitDone func()
	if txnDone := c.St.TakeTxnDone(); len(pendingDone)+len(txnDone) > 0 {
		rel, derr := c.St.AcquireDone()
		if derr != nil {
			return run, derr
		}
		for _, d := range txnDone {
			c.St.PutDone(d)
		}
		for _, d := range pendingDone {
			c.St.PutDone(d)
		}
		releaseCommitDone = rel
	}
	pendingDone = nil
	hooks := dailyCommitHooksOf(ctx)
	if hooks.PreCommit != nil {
		// What the caller keeps about the day (its rerun bookkeeping, the cost line) joins this one commit.
		hooks.PreCommit(day, run)
	}
	cp.begin(DailyStageS5)
	c.dailyCommitting.Store(true)
	defer c.dailyCommitting.Store(false)
	cp.setCommitting(true)
	if commitStarted != nil {
		*commitStarted = true
	}
	err = c.St.CommitTxn()
	// What the pass kept beside the state (the exits, the profile summary, the ledger, the day's events, the signals
	// side ledger) goes to the disk right after state.json and before the commit publishes: the pages and the
	// publish hooks read the new day's files, never the day before's.
	sideWritten := false
	writeSide := func() {
		sideWritten = true
		if ferr := c.txf.flush(); ferr != nil {
			c.logf("daily %s commit: writing the exits, the profile summary or the ledger: %v", day, ferr)
		}
		if eerr := c.St.FinishTxnEvents(); eerr != nil {
			c.logf("daily %s commit: appending the day's events: %v", day, eerr)
		}
		cp.promoteSignalsSide(c.St.Dir) // the signals side ledger follows the state it belongs with
	}
	commitState := func() error {
		c.St.PreserveConcurrentDirtyRecordingsLocked(dirtySnap)
		if err := stage1(); err != nil {
			return err
		}
		writeSide()
		return nil
	}
	if err == nil {
		// Ledger leases are released between Save and Publish while St.Lock
		// is held: refs reach zero, pending served entries dehydrate, and the
		// published projection is slim. The deferred release is only a fallback.
		beforePublish := func() {
			if c.CommitPhaseObserver != nil {
				c.CommitPhaseObserver("save_done", "")
			}
			releaseLedgersOnce()
		}
		committed, err = c.commitTwoPhaseLockedWithHook(commitState, drainSeq, beforePublish, true)
		if committed && err != nil {
			c.logf("daily %s commit: state written, then: %v", day, err)
			err = nil
		}
		if err == nil && !committed {
			err = errors.New("daily commit: nothing was written")
		}
	}
	if committed && !sideWritten {
		writeSide()
	}
	cp.setCommitting(false)
	c.dailyCommitting.Store(false)
	if releaseCommitDone != nil {
		if err != nil {
			c.St.DiscardDirtyDone()
		}
		releaseCommitDone()
	}
	stage1 = nil
	if err == nil {
		usage.saved()
		cp.complete(DailyStageS5)
		// The Done overlay flush inside releaseCommitDone succeeded; drop the
		// in-memory offset index now so it is not pinned for the rest of the
		// process. The next point query rebuilds it from the unchanged file.
		c.St.InvalidateDoneIndex()
		// After the commit the remaining stance pass needs stage1-triage.json,
		// never the frozen read payload. Remove it now rather than waiting for S6.
		cp.removeStage1Snapshot()
	} else {
		stanceUnits = nil
		committed = false
		// The commit failed: the fence goes back up (poisoned, the store to be read again) before the lock is let
		// go below, so no writer saves or publishes the pass's uncommitted state meanwhile. The aborted batch is
		// empty: ending it below only closes it.
		c.txf.reset()
		c.St.AbortTxn()
	}
	// Idempotent fallback for the early-error paths: release ledger leases
	// while the lock is still held (the success path already released before
	// Publish). This keeps the acquire/release lock contract in every branch.
	releaseLedgersOnce()
	// Flush the event batch and release c.St.Lock() BEFORE memguard.Reclaim so
	// transient batch/persistence buffers are collectible, serving readers are not
	// stalled by GC/FreeOSMemory, and memguard headroom converges before stance runs.
	_ = c.St.EndEventBatch()
	c.St.Unlock()
	stLocked = false
	if c.CommitPhaseObserver != nil {
		c.CommitPhaseObserver("unlocked", "")
	}
	// Post-commit convergence must not be swallowed by the ordinary reclaim
	// cooldown; this critical phase also applies the tighter down-hysteresis.
	memguard.ReclaimCritical("daily:post_commit")
	if c.CommitPhaseObserver != nil {
		c.CommitPhaseObserver("post_commit_reclaim", "")
	}
	if err != nil {
		return run, err
	}
	c.logPostStageMemory(day, "S5")
	if c.DailyStageHook != nil {
		c.DailyStageHook(DailyStageS5)
	}
	if hooks.Committed != nil && ctx.Err() == nil {
		hooks.Committed(day)
	}
	c.dailyStancePhase(ctx, day, stanceUnits, stanceMode, cp, usage)
	// The isolated stance-v2 shadow pipeline keeps its own store and runs after the stance stage, outside the
	// checkpoint: a stopped pass does not resume it.
	if len(stanceV2Units) > 0 && ctx.Err() == nil {
		c.runDailyStanceV2PostPassUnlocked(ctx, day, stanceV2Mode, stanceV2Units)
	}
	return run, nil
}

// dailyStancePhase is Stage 6: incremental judgement-and-stance extraction strictly AFTER the commit (primary state
// saved and published), outside c.St.Lock() and still serialized under c.runMu, so there is zero mid-run consistency
// window and zero mutation of state.json. Its replies go to the checkpoint; the checkpoint is removed once the stage
// completes, and left for the next pass (which runs only this stage) when ctx was cancelled first. Its usage is noted
// in memory and saved with the next write of the state; until a daily pass saves it, the usage journal keeps it.
func (c *Curator) dailyStancePhase(ctx context.Context, day string, stanceUnits []stance.Unit, stanceMode string, cp *dailyCheckpoint, usage *bufferedUsage) {
	cp.begin(DailyStageS6)
	stanceDir := ""
	if c.St != nil {
		stanceDir = strings.TrimSpace(c.St.Dir)
	}
	if len(stanceUnits) > 0 && stanceDir != "" {
		stanceCfg := c.Config()
		stanceRoute, routeErr := c.resolveStanceRoute()
		if routeErr != nil {
			c.logf("daily %s stance pass skipped (mode=%s): %v", day, stanceMode, routeErr)
			if lerr := stance.WithLock(stanceDir, func(fresh *stance.State) (bool, error) {
				fresh.LastRun = &stance.RunSummary{
					Day:        day,
					At:         c.now().UTC().Format(time.RFC3339),
					Scanned:    0,
					RouteError: routeErr.Error(),
				}
				return true, nil
			}); lerr != nil {
				c.logf("daily %s stance route-error record failed: %v", day, lerr)
			}
		} else {
			// Metered under the checkpoint, as in the stages before: a reply answered from it is not another call.
			var stanceModel model.Model
			if c.Model != nil {
				stanceModel = cp.model(&model.Metered{Model: c.Model, Usage: usage, Day: day})
			}
			stanceRep, stanceErr := c.runDailyStancePassUnlocked(ctx, day, stanceDir, stanceUnits, stanceModel, stanceRoute, stanceCfg, nil)
			if stanceErr != nil {
				c.logf("daily %s stance pass error (mode=%s): %v", day, stanceMode, stanceErr)
			}
			if stanceRep.Inserted > 0 || stanceRep.Updated > 0 || stanceRep.Superseded > 0 || stanceRep.Rejected > 0 || stanceRep.Yielded {
				c.logf("daily %s stance pass (mode=%s): scanned=%d extracted=%d inserted=%d updated=%d superseded=%d rejected=%d skipped_meta=%d yielded=%v(%s)",
					day, stanceMode, stanceRep.Scanned, stanceRep.Extracted, stanceRep.Inserted, stanceRep.Updated, stanceRep.Superseded, stanceRep.Rejected, stanceRep.SkippedMetadataOnly, stanceRep.Yielded, stanceRep.YieldReason)
			}
			needPublish := stanceMode == StanceLayerOn && stanceRep.StateDirty
			if usage.pending() || needPublish {
				c.St.Lock()
				usage.Flush(c.St)
				if needPublish {
					c.PublishBackground()
				}
				c.St.Unlock()
			}
			cp.passSummary(DailyStageS6, map[string]int{"scanned": stanceRep.Scanned, "attempted": stanceRep.Attempted,
				"extracted": stanceRep.Extracted, "inserted": stanceRep.Inserted, "updated": stanceRep.Updated})
			if stanceRep.Yielded && ctx.Err() == nil {
				// Stopped early (memory, a pause): the units left wait in the checkpoint for a later stance-only pass.
				cp.stop(true, "stance pass yielded: "+stanceRep.YieldReason)
				return
			}
		}
	}
	if ctx.Err() != nil {
		return
	}
	cp.complete(DailyStageS6)
	c.logPostStageMemory(day, "S6")
	cp.finish()
}

// resumeDailyStance finishes a day whose commit is done but whose stance pass was stopped: only the stance units kept
// in the checkpoint are read, and those already answered are not asked again.
func (c *Curator) resumeDailyStance(ctx context.Context, day string, cp *dailyCheckpoint, usage *bufferedUsage) (*store.Run, error) {
	live := c.Live
	live.begin("daily", day, c.now())
	defer live.end()
	run := &store.Run{ID: cp.setRunID(fmt.Sprintf("daily-%s-%d", day, c.now().Unix())), Kind: "daily", Period: day,
		Started: c.now().UTC().Format(time.RFC3339), Counts: map[string]int{"daily_stance_resume": 1}}
	var units []stance.Unit
	stanceMode := c.Config().StanceLayerMode()
	if c.Model != nil && (stanceMode == StanceLayerShadow || stanceMode == StanceLayerOn) {
		units = cp.stage1().StanceUnits
	}
	c.logf("daily %s resumes after its commit: stance pass only (%d unit(s))", day, len(units))
	cp.promoteSignalsSide(c.St.Dir) // a crash between the commit and the promotion left the staged copy
	if usage.pending() {
		// What the stopped pass's calls used after its last save; the calls its commit holds are not noted again.
		c.St.Lock()
		usage.Flush(c.St)
		c.St.Unlock()
	}
	c.dailyStancePhase(ctx, day, units, stanceMode, cp, usage)
	run.Finished = c.now().UTC().Format(time.RFC3339)
	return run, nil
}

func sourceOf(u *Unit) string {
	if u.Entity != "chats" {
		return u.Entity
	}
	s := u.Meta.Source
	if s == "" {
		s, _, _ = strings.Cut(u.Meta.ID, "-")
	}
	return s + "/" + u.Meta.Kind
}

// privateSafeName applies the line privacy predicate to a chat display name
// before it is placed in a model request. An empty keyword list returns the
// original value verbatim so existing requests stay byte-identical.
func privateSafeName(name string, private []string) string {
	if len(private) > 0 && triage.PrivateLine(name, private) {
		return ""
	}
	return name
}

// aiTriage asks the model about a unit the rules could not place, unless a tag for the same signals is less than a
// week old. Without a model (or when its answer fails the checks) the unit is kept for the week, not dropped.
func (c *Curator) aiTriage(ctx context.Context, m model.Model, u *Unit, d *triage.Decision, owner []string, run *store.Run, down *bool, why *error, cacheSystem ...bool) {
	fp := triage.Fingerprint(triage.Chat{Meta: u.Meta}, *d)
	if t := c.St.S.Triage[u.Ref]; t != nil && t.Fingerprint == fp && t.At >= addDays(u.Day, -7) {
		c.applyTag(u, d, t.Admit, t.Category, t.Reason+"（缓存）")
		run.Counts["triage_cached"]++
		return
	}
	if m == nil || *down {
		d.Action, d.Reason = triage.DigestOnly, d.Reason+"；模型不可用，先只进周级"
		return
	}
	head, skipped := triage.Head(u.Lines, d.Shown)
	cfg := c.Config()
	in := schema.TriageInput{Chat: privateSafeName(u.Meta.Name, cfg.PrivateKeywords), Kind: u.Meta.Kind, Source: sourceOf(u), Members: len(u.Meta.People),
		Owner: owner, Skipped: skipped, Language: c.language()}
	for _, l := range head {
		in.Lines = append(in.Lines, schema.MsgLine{N: l.N, Time: l.Time, Speaker: l.Speaker, Text: l.Body})
	}
	resp, err := m.Complete(ctx, model.Request{Step: "triage", Tier: tier(cfg.DailyTier), System: prompts.Triage,
		User: schema.Must(in), MaxTokens: 4000, Schema: prompts.TriageSchema, CacheSystem: model.BatchCache("triage", len(cacheSystem) > 0 && cacheSystem[0])})
	if err != nil {
		if errors.Is(err, model.ErrUnavailable) {
			*down, *why = true, err
		}
		if cause, ok := model.SplitCauseOf(err); ok { // only a decision about the unit: no need to split it, the week reads it
			r := c.batchFailure("triage", u, lineNumbers(head), cause, err)
			r.Outcome = store.RefusalWeekly
			run.Refusals = append(run.Refusals, r)
			if cause == model.SplitCauseRefused {
				run.Counts["triage_refused"]++
				d.Action, d.Reason = triage.DigestOnly, d.Reason+"；模型拒答，先只进周级"
			} else {
				d.Action, d.Reason = triage.DigestOnly, d.Reason+"；模型回复不可解析，先只进周级"
			}
			return
		}
		d.Action, d.Reason = triage.DigestOnly, d.Reason+"；模型没答上，先只进周级"
		return
	}
	var out schema.TriageOutput
	w := c.window(u, d.Shown, owner)
	if json.Unmarshal([]byte(resp.Text), &out) != nil || !slices.Contains([]string{"include", "digest_only", "drop"}, out.Admit) {
		d.Action, d.Reason = triage.DigestOnly, d.Reason+"；模型答案格式不对，先只进周级"
		run.Counts["triage_rejected"]++
		return
	}
	if _, rej, _ := w.Evidence(out.Evidence); rej != "" && out.Admit == "drop" {
		// A drop must be justified by the lines; one that is not is only a downgrade.
		out.Admit, out.Reason = "digest_only", out.Reason+"（理由核验不过："+rej+"）"
		run.Counts["triage_rejected"]++
	}
	c.St.S.Triage[u.Ref] = &store.TriageTag{Chat: u.Ref, Fingerprint: fp, Admit: out.Admit, Category: out.Category,
		Relevance: out.Relevance, Reason: out.Reason, At: u.Day}
	c.applyTag(u, d, out.Admit, out.Category, out.Reason)
	if u.Meta.Kind == "mail" && (out.Category == "marketing" || out.Category == "newsletter") {
		c.proposeMailDowngrade(u, out.Category)
	}
}

func (c *Curator) applyTag(u *Unit, d *triage.Decision, admit, category, reason string) {
	d.Reason = "模型：" + reason
	if category != "" {
		d.Reason += "（" + category + "）"
	}
	switch admit {
	case "include":
		d.Action, d.Score = triage.Include, 40+float64(u.Meta.Relevance)*0.3
	case "drop":
		d.Action = triage.Drop
	default:
		d.Action = triage.DigestOnly
	}
}

func (c *Curator) window(u *Unit, shown map[int]bool, owner []string) *verify.Window {
	w := &verify.Window{Chat: u.Ref, Day: u.Day, Kind: u.Meta.Kind, All: map[int]norm.Line{}, Shown: shown, Owner: owner,
		Names: append([]string{u.Meta.Name, u.Ref}, u.Meta.Aliases...)}
	for _, l := range u.Lines {
		w.All[l.N] = l
	}
	return w
}

// knownEntities are the knowledge base's people and projects, for naming in prompts and seeding graph nodes, and
// what the release rules (5.4) need: the user's projects' names and aliases, whether kb.owner is too thin to tell
// the user's lines in groups and mail, and the K7 switches.
type known struct {
	people   map[string]string // id → name
	projects map[string]string
	byName   map[string][]string // canonical name or alias → refs
	// topics are the user's projects' names and aliases that are distinctive enough to look for in a line.
	topics []string
	// weak: kb.owner has a name at most; groups and mail teach nothing about the user (③④⑥, 5.0).
	weak bool
	// k7: facts about others are released at all (K7); k7group: a group's line naming a project of the user's is
	// released (K7.group).
	k7, k7group bool
	// contacts are the person ids on the intersection list: where a person called by the given name only is looked for
	// when the unit's members do not have them.
	contacts []string
}

func (c *Curator) knownEntities(ctx context.Context) *known {
	k, _ := c.knownEntitiesWithBudget(ctx)
	return k
}

func (c *Curator) knownEntitiesWithBudget(ctx context.Context) (*known, error) {
	k7 := entry.On(c.St.S.Switches, entry.K7WorldFacts)
	k7group := entry.On(c.St.S.Switches, entry.K7GroupByProject)
	var contacts []string
	for _, ct := range c.St.S.Contacts {
		if ct.Manual != "removed" {
			contacts = append(contacts, strings.TrimPrefix(ct.Person, "person:"))
		}
	}
	slices.Sort(contacts)
	return c.fetchKnownEntitiesWithBudget(ctx, k7, k7group, contacts)
}

// fetchKnownEntities populates a known-entity table via KB RPCs without reading c.St.S,
// so callers can invoke it lock-free before acquiring a short store lock.
func (c *Curator) fetchKnownEntities(ctx context.Context, k7, k7group bool, contacts []string) *known {
	k, _ := c.fetchKnownEntitiesWithBudget(ctx, k7, k7group, contacts)
	return k
}

func (c *Curator) fetchKnownEntitiesWithBudget(ctx context.Context, k7, k7group bool, contacts []string) (*known, error) {
	k := &known{
		people:   map[string]string{},
		projects: map[string]string{},
		byName:   map[string][]string{},
		k7:       k7,
		k7group:  k7group,
		contacts: slices.Clone(contacts),
	}
	index := func(name, ref string) {
		q := norm.Q(name)
		if q != "" && !slices.Contains(k.byName[q], ref) {
			k.byName[q] = append(k.byName[q], ref)
		}
	}
	if c.Src != nil {
		// People are listed once; project metadata comes from the shared incremental cache, whose entries
		// carry the aliases this table needs. A cold cache still resolves missing or changed projects with
		// bounded concurrency, while a warm cache and a resumed pass issue no per-project Gets.
		if ctx.Err() != nil {
			return k, ctx.Err()
		}
		_, inDay := stage1ReadBudgetOf(ctx)
		names, perr := c.ensurePeopleNames(ctx, !inDay)
		if perr != nil {
			return k, perr
		}
		for id, name := range names {
			if ctx.Err() != nil {
				return k, ctx.Err()
			}
			k.people[id] = name
			index(name, "people/"+id)
		}
		if ctx.Err() != nil {
			return k, ctx.Err()
		}
		projects, perr := c.kbProjectsWithBudget(ctx)
		if perr != nil {
			return k, perr
		}
		for i, p := range projects {
			if i%32 == 0 && ctx.Err() != nil {
				return k, ctx.Err()
			}
			if p.ID == "" {
				continue
			}
			k.projects[p.ID] = p.Name
			index(p.Name, "projects/"+p.ID)
			names := []string{p.Name}
			for _, a := range p.Aliases {
				if !graphGeneric(a) {
					index(a, "projects/"+p.ID)
					names = append(names, a)
				}
			}
			for _, n := range names {
				if distinctiveName(n) && !slices.Contains(k.topics, n) {
					k.topics = append(k.topics, n)
				}
			}
		}
	}
	w := c.whoC()
	w.mu.Lock()
	for id, p := range w.details {
		if k.people[id] == "" && p.Name != "" {
			k.people[id] = p.Name
			index(p.Name, "people/"+id)
		}
		if k.people[id] == "" {
			continue
		}
		for _, a := range p.Aliases {
			index(a, "people/"+id)
		}
	}
	w.mu.Unlock()
	if c.Src != nil && ctx.Err() == nil {
		k.weak = c.speakerOwner(ctx).Weak
	}
	if ctx.Err() != nil {
		return k, ctx.Err()
	}
	if err := stage1TrackerErr(ctx); err != nil {
		return k, err
	}
	return k, nil
}

// digestRequest builds the daily call for one unit and its ledger key. It is the one place the request is made:
// the sequential pass and the concurrent prefetch (Workers > 1) both use it, so they ask the same thing.
// Direct callers without a pass-level lexicon compute the recording lexicon on demand; RunDaily passes its
// pre-digest shared lexicon through digestRequestWithLexicon.
func (c *Curator) digestRequest(b *graph.Builder, u *Unit, d triage.Decision, owner []string, k *known) (model.Request, string) {
	return c.digestRequestWithLexicon(b, u, d, owner, k, nil)
}

func (c *Curator) digestRequestWithLexicon(b *graph.Builder, u *Unit, d triage.Decision, owner []string, k *known, sharedLexicon *string) (model.Request, string) {
	return c.digestRequestWithLexiconAndLedger(b, u, d, owner, k, sharedLexicon, nil, "")
}

// digestReqSnapshot captures the state-derived inputs needed to construct one daily model request
// purely, so the sequential pass and the bounded-window prefetch producer share one single builder.
type digestReqSnapshot struct {
	cfg        Config
	lang       string
	regTypes   []string
	regPreds   []schema.Predicate
	provenance *schema.Provenance
	ledger     string
	lexicon    string
}

func (c *Curator) digestRequestWithLexiconAndLedger(b *graph.Builder, u *Unit, d triage.Decision, owner []string, k *known, sharedLexicon, sharedLedger *string, stageLang string) (model.Request, string) {
	// Reuse the mtime+size-cached digest: every part of every admitted unit used to re-read and
	// re-unmarshal ledger-state.json here, hundreds of times per daily pass.
	// Stage 2 passes a pre-Stage-2 digest snapshot so earlier units (or concurrent fast passes)
	// do not invalidate prefetched request keys in the same pass.
	var digest string
	if sharedLedger != nil {
		digest = *sharedLedger
	} else {
		digest = c.ledgerDigest()
	}
	// The <=1 KiB entity lexicon is injected ONLY for recording (speech-to-text) units.
	lexicon := ""
	if isRecordingUnit(u) {
		if sharedLexicon != nil {
			lexicon = *sharedLexicon
		} else {
			lexicon = buildRecordingLexicon(c.state(), DefaultRecordingLexiconBytes)
		}
	}
	var regTypes []string
	var regPreds []schema.Predicate
	if b != nil && b.Reg != nil {
		regTypes = b.Reg.Types
		regPreds = b.Reg.List()
	}
	lang := stageLang
	if lang == "" {
		lang = c.language()
	}
	return buildDigestRequest(digestReqSnapshot{
		cfg:        c.Config(),
		lang:       lang,
		regTypes:   regTypes,
		regPreds:   regPreds,
		provenance: unitProvenance(u, c.state()),
		ledger:     digest,
		lexicon:    lexicon,
	}, u, d, owner, k)
}

func buildDigestRequest(snap digestReqSnapshot, u *Unit, d triage.Decision, owner []string, k *known) (model.Request, string) {
	lang := snap.lang
	// Chat display names are metadata, not admitted lines. Apply the same
	// privacy predicate before placing the name in either the header or the
	// known-chat entity; with no keywords the original value is untouched.
	chatName := privateSafeName(u.Meta.Name, snap.cfg.PrivateKeywords)
	in := schema.DailyInput{Day: u.Day, Chat: u.Ref, ChatName: chatName, Kind: u.Meta.Kind, Owner: owner, Tier: d.Tier,
		Types: snap.regTypes, Predicates: snap.regPreds, Language: lang, Graph: snap.cfg.Graph,
		Source: unitCode(u), Origin: string(unitOrigin(u.Ref)), UserWord: norm.UserWord(lang)}
	in.Provenance = snap.provenance
	if in.Kind == "" {
		in.Kind = strings.TrimSuffix(u.Entity, "s")
	}
	kind := u.Meta.Kind
	if kind == "" {
		kind = in.Kind
	}
	var sig strings.Builder
	speakers := map[string]bool{}
	var bodies strings.Builder
	for _, l := range u.Lines {
		if d.Shown[l.N] {
			who := whoOf(u, k, l, kind)
			in.Lines = append(in.Lines, schema.MsgLine{N: l.N, Time: l.Time, Speaker: l.Speaker, Text: l.Body, Who: who})
			appendDailySigLine(&sig, l, who)
			speakers[norm.Q(l.Speaker)] = true
			bodies.WriteString(l.Body + "\n")
		}
	}
	text := bodies.String()
	in.Known = append(in.Known, dailyKnownPeople(u.Meta.People, k, speakers, text)...)
	for _, pid := range u.Meta.Projects {
		if name := k.projects[pid]; name != "" {
			in.Known = append(in.Known, schema.Entity{ID: "projects/" + pid, Type: "project", Name: name})
		}
	}
	if u.Entity == "chats" {
		in.Known = append(in.Known, schema.Entity{ID: u.Ref, Type: "chat", Name: chatName})
	}
	if u.Meta.Pinned != "" {
		for _, l := range strings.Split(u.Meta.Pinned, "\n") {
			if l = strings.TrimSpace(l); l == "" {
				continue
			}
			if len(snap.cfg.PrivateKeywords) > 0 && triage.PrivateLine(l, snap.cfg.PrivateKeywords) {
				continue
			}
			in.Pinned = append(in.Pinned, l)
		}
	}
	key := hash("daily", u.Ref, u.Day, sig.String(), schema.DailyPrompt, lang)[:20]
	userJSON := schema.Must(in)
	digest := snap.ledger
	lexicon := snap.lexicon
	switch {
	case digest != "" && lexicon != "":
		userJSON = schema.Must(dailyInputWithLedgerLexicon{DailyInput: in, LedgerDigest: digest, RecordingLexicon: lexicon})
	case digest != "":
		userJSON = schema.Must(dailyInputWithLedger{DailyInput: in, LedgerDigest: digest})
	case lexicon != "":
		userJSON = schema.Must(dailyInputWithLexicon{DailyInput: in, RecordingLexicon: lexicon})
	}
	return model.Request{Step: "daily", Tier: tier(snap.cfg.DailyTier), System: prompts.Daily,
		User: userJSON, MaxTokens: dailyMaxTokens, Schema: prompts.DailySchema, RequireValidOutput: true}, key
}

// appendDailySigLine writes one shown line into the signature that feeds the Done key. The exact
// format is shared by digestRequest and the lightweight dailyDoneKey path in prefetch so the early
// DoneHas check can never compute a different key than the sequential digestWithTrack pass.
func appendDailySigLine(sig *strings.Builder, l norm.Line, who string) {
	fmt.Fprintf(sig, "%d\x00%s\x00%s\x00%s\n", l.N, l.Speaker, l.Body, who)
}

// dailyKind resolves the kind used for speaker attribution, identical to digestRequest's fallback:
// the meta kind wins; when it is empty the entity plural is trimmed to its singular form.
func dailyKind(u *Unit) string {
	if u.Meta.Kind != "" {
		return u.Meta.Kind
	}
	return strings.TrimSuffix(u.Entity, "s")
}

// dailyLineSignature builds the per-line signature string for one decision's shown lines.
func dailyLineSignature(u *Unit, d triage.Decision, k *known, kind string) string {
	var sig strings.Builder
	for _, l := range u.Lines {
		if d.Shown[l.N] {
			appendDailySigLine(&sig, l, whoOf(u, k, l, kind))
		}
	}
	return sig.String()
}

// dailyDoneKeyWithLang computes only the Done key of a daily part (the hash of ref, day, line
// signature and prompt/language), without building the request JSON, ledger digest or lexicon.
// prefetch uses it for the early DoneHas skip; the returned key is byte-identical to digestRequest's
// key (covered by TestDailyKeyMatchesDigestRequestKey).
func dailyDoneKeyWithLang(lang string, u *Unit, d triage.Decision, k *known) string {
	return hash("daily", u.Ref, u.Day, dailyLineSignature(u, d, k, dailyKind(u)), schema.DailyPrompt, lang)[:20]
}

// forcedDayDone indexes only the stored daily Done keys and prior prompt versions for one forced-rerun day
// (never raw answer bodies or full Done structs) so heap stays minimal and is freed after Stage 2.
type forcedDayDone struct {
	prompts         []string        // distinct prior daily prompt versions found on day, newest first
	keys            map[string]bool // Done.Key set for day's daily records whose raw answer file is present and readable
	missingRawKeys  map[string]bool // Done.Key set for day's daily records (current or prior prompt) whose raw file is missing
	unparsedRawKeys map[string]bool // Done.Key set for day's daily records (current or prior prompt) whose raw file fails parseDailyOutput
	ledgerDigest    string          // pre-Stage-2 ledger digest snapshot shared by prefetch and sequential pass
}

type dailyWorkPart struct {
	d           triage.Decision
	part        string
	depth       int
	matchedKey  string   // non-empty when an existing Done key (current or prior prompt, with readable raw) matches this part
	missingRaw  bool     // true when a Done key (current or prior prompt) existed for this part but its raw answer file was missing
	unparsedRaw bool     // true when a Done key (current or prior prompt) existed for this part but its raw answer failed parseDailyOutput
	staleKeys   []string // Done keys whose unparseable raw caused re-send, so their hot Rejections are cleared upon recovery
}

// parseDailyOutput is the single daily JSON object parser shared by live digestion, forced-rerun raw
// inspection, and forced-rerun replay fallback.
func parseDailyOutput(raw []byte) (schema.DailyOutput, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return schema.DailyOutput{}, errors.New("daily output is not a JSON object")
	}
	var out schema.DailyOutput
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return schema.DailyOutput{}, err
	}
	if out.Summary == nil && out.Facts == nil && out.Mentions == nil && out.Assertions == nil &&
		out.Observations == nil && out.Practices == nil && out.Knowledge == nil && out.Judgements == nil && out.Rules == nil {
		return schema.DailyOutput{}, errors.New("daily output has no extraction arrays")
	}
	return out, nil
}

func (c *Curator) clearRejectionsForKeys(keys []string) {
	if len(keys) == 0 || c == nil || c.St == nil || c.St.S == nil || len(c.St.S.Rejections) == 0 {
		return
	}
	c.St.S.Rejections = slices.DeleteFunc(c.St.S.Rejections, func(r store.Rejection) bool {
		return slices.Contains(keys, r.Key)
	})
}

func (c *Curator) clearUnparsedRejectionsForKeys(keys []string) int {
	if len(keys) == 0 || c == nil || c.St == nil || c.St.S == nil || len(c.St.S.Rejections) == 0 {
		return 0
	}
	before := len(c.St.S.Rejections)
	c.St.S.Rejections = slices.DeleteFunc(c.St.S.Rejections, func(r store.Rejection) bool {
		return r.Class == "answer" && r.Code == verify.Schema && slices.Contains(keys, r.Key)
	})
	return before - len(c.St.S.Rejections)
}

func dailyPromptVersion(prompt string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(prompt, "daily/"))
	if err != nil {
		return 0
	}
	return n
}

func (c *Curator) hasRawFile(name string) bool {
	if name == "" || c == nil || c.St == nil || c.St.Dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(c.St.Dir, "raw", filepath.Base(name)))
	return err == nil
}

// loadValidRawDaily returns a previously stored, parseable raw daily answer for key so
// crash recovery can replay units digested inside an uncommitted checkpoint window with
// zero daily model calls (stored rewrites are reused when present; a unit whose previous
// rewrite call failed may retry one rewrite call).
func (c *Curator) loadValidRawDaily(key string) (rawName, text string, ok bool) {
	if key == "" || c == nil || c.St == nil || c.St.Dir == "" {
		return "", "", false
	}
	name := key + ".json"
	raw, err := c.St.Raw(name)
	if err != nil {
		return "", "", false
	}
	if _, err := parseDailyOutput(raw); err != nil {
		return "", "", false
	}
	return name, string(raw), true
}

// hasValidRawDaily reports whether a parseable raw daily answer for key already exists on disk.
// Safe to call concurrently from the prefetch producer goroutine.
func (c *Curator) hasValidRawDaily(key string) bool {
	_, _, ok := c.loadValidRawDaily(key)
	return ok
}

// buildForcedDayDone scans the store's Done set once for day, recording only key strings and distinct
// prior prompt versions for Step=="daily". Records whose raw file is missing go to missingRawKeys;
// zero-count records whose raw file fails parseDailyOutput are streamed one file at a time (immediately
// releasing the bytes) and recorded in unparsedRawKeys instead of keys so forced reruns re-send them.
// Used exclusively for State.ForceReruns.
func (c *Curator) buildForcedDayDone(day string) (*forcedDayDone, error) {
	fd := &forcedDayDone{
		keys:            map[string]bool{},
		missingRawKeys:  map[string]bool{},
		unparsedRawKeys: map[string]bool{},
		ledgerDigest:    c.ledgerDigest(),
	}
	promptSet := map[string]bool{}
	err := c.St.RangeDone(func(d *store.Done) error {
		if d == nil || d.Step != "daily" || d.Day != day || d.Key == "" {
			return nil
		}
		if d.Prompt != "" && d.Prompt != schema.DailyPrompt {
			promptSet[d.Prompt] = true
		}
		if d.Passed == 0 && d.Flagged == 0 && d.Reject == 0 {
			raw, rerr := c.St.Raw(d.Raw)
			if rerr != nil {
				fd.missingRawKeys[d.Key] = true
				return nil
			}
			if _, perr := parseDailyOutput(raw); perr != nil {
				fd.unparsedRawKeys[d.Key] = true
				return nil
			}
			fd.keys[d.Key] = true
			return nil
		}
		if c.hasRawFile(d.Raw) {
			fd.keys[d.Key] = true
			return nil
		}
		fd.missingRawKeys[d.Key] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	for p := range promptSet {
		fd.prompts = append(fd.prompts, p)
	}
	sort.Slice(fd.prompts, func(i, j int) bool {
		vi, vj := dailyPromptVersion(fd.prompts[i]), dailyPromptVersion(fd.prompts[j])
		if vi != vj {
			return vi > vj
		}
		return fd.prompts[i] > fd.prompts[j]
	})
	return fd, nil
}

// dailyForcedPlanWithLang resolves one dailyParts chunk against a forced-rerun day's key-only Done
// index using the exact binary split tree shared with SplitOn (model.ResolveSplit). It
// resolves coverage under schema.DailyPrompt across the whole split tree first, then resolves any
// still-unmatched subtrees against prior prompts (newest first). When prior is nil (normal daily
// runs, non-forced reruns, rerun_range) it returns the single chunk unchanged.
func dailyForcedPlanWithLang(lang string, u *Unit, d triage.Decision, part string, k *known, prior *forcedDayDone) []dailyWorkPart {
	if prior == nil || (len(prior.keys) == 0 && len(prior.missingRawKeys) == 0 && len(prior.unparsedRawKeys) == 0) {
		return []dailyWorkPart{{d: d, part: part}}
	}
	lines := shownLines(d)
	kind := dailyKind(u)
	type orderedSig struct {
		n int
		s string
	}
	ordered := make([]orderedSig, 0, len(lines))
	for _, l := range u.Lines {
		if d.Shown[l.N] {
			var sb strings.Builder
			appendDailySigLine(&sb, l, whoOf(u, k, l, kind))
			ordered = append(ordered, orderedSig{n: l.N, s: sb.String()})
		}
	}
	sigFor := func(ns []int) string {
		var sig strings.Builder
		if len(ns) > 0 {
			lo, hi := ns[0], ns[len(ns)-1]
			for _, os := range ordered {
				if os.n >= lo && os.n <= hi {
					sig.WriteString(os.s)
				}
			}
		}
		return sig.String()
	}
	matchPrompt := func(ns []int, prompt string) (string, bool) {
		key := hash("daily", u.Ref, u.Day, sigFor(ns), prompt, lang)[:20]
		return key, prior.keys[key]
	}
	type plannedLeaf struct {
		items      []int
		depth      int
		matchedKey string
	}
	work := []plannedLeaf{{items: lines, depth: 0}}
	searchPrompts := make([]string, 0, 1+len(prior.prompts))
	searchPrompts = append(searchPrompts, schema.DailyPrompt)
	searchPrompts = append(searchPrompts, prior.prompts...)
	for _, prompt := range searchPrompts {
		next := make([]plannedLeaf, 0, len(work))
		for _, w := range work {
			if w.matchedKey != "" {
				next = append(next, w)
				continue
			}
			remDepth := maxRefusalDepth - w.depth
			if remDepth <= 0 {
				remDepth = -1
			}
			sub := model.ResolveSplit(w.items, model.SplitPolicy{MinBatch: minRefusedBatch, MaxDepth: remDepth}, func(ns []int) bool {
				_, ok := matchPrompt(ns, prompt)
				return ok
			})
			for _, lf := range sub {
				mk := ""
				if lf.Matched {
					mk, _ = matchPrompt(lf.Items, prompt)
				}
				next = append(next, plannedLeaf{items: lf.Items, depth: w.depth + lf.Depth, matchedKey: mk})
			}
		}
		work = next
	}
	out := make([]dailyWorkPart, 0, len(work))
	for _, w := range work {
		pd := d
		p := part
		if w.depth > 0 {
			pd.Shown = make(map[int]bool, len(w.items))
			for _, n := range w.items {
				pd.Shown[n] = true
			}
			if len(w.items) > 0 {
				p = fmt.Sprintf("%d-%d", w.items[0], w.items[len(w.items)-1])
			}
		}
		missingRaw := false
		unparsedRaw := false
		var staleKeys []string
		if w.matchedKey == "" && (len(prior.missingRawKeys) > 0 || len(prior.unparsedRawKeys) > 0) {
			s := sigFor(w.items)
			for _, prompt := range searchPrompts {
				key := hash("daily", u.Ref, u.Day, s, prompt, lang)[:20]
				if prior.unparsedRawKeys[key] {
					unparsedRaw = true
					staleKeys = append(staleKeys, key)
				} else if prior.missingRawKeys[key] && !unparsedRaw {
					missingRaw = true
				}
			}
		}
		out = append(out, dailyWorkPart{d: pd, part: p, depth: w.depth, matchedKey: w.matchedKey, missingRaw: missingRaw, unparsedRaw: unparsedRaw, staleKeys: staleKeys})
	}
	return out
}

// dailyKnownPeople returns the people entities a daily request injects: each member whose canonical
// name matches a shown speaker, or whose name (at least two raw runes) occurs in the canonical form
// of the assembled shown-line body. The predicate is exactly the old inline expression
//
//	speakers[norm.Q(name)] || (utf8.RuneCountInString(name) >= 2 && norm.Contains(text, name))
//
// but the body is canonicalized at most once per call (lazily, only when a member needs the substring
// test) and each name is canonicalized once, turning O(members*|body|) repeated normalization into
// O(|body| + members*|name|). Iteration order and the one-entity-per-member append are unchanged.
func dailyKnownPeople(ids []string, k *known, speakers map[string]bool, text string) []schema.Entity {
	var people map[string]string
	if k != nil {
		people = k.people
	}
	var out []schema.Entity
	canonText := ""
	canonReady := false
	for _, pid := range ids {
		name := people[pid]
		if name == "" {
			continue
		}
		qName := norm.Q(name)
		if speakers[qName] {
			out = append(out, schema.Entity{ID: "people/" + pid, Type: "person", Name: name})
			continue
		}
		// norm.Contains(text, name) is Q(name) != "" && strings.Contains(Q(text), Q(name)); the
		// raw rune-count gate is evaluated before the substring test exactly as before.
		if utf8.RuneCountInString(name) >= 2 && qName != "" {
			if !canonReady {
				canonText = norm.Q(text)
				canonReady = true
			}
			if strings.Contains(canonText, qName) {
				out = append(out, schema.Entity{ID: "people/" + pid, Type: "person", Name: name})
			}
		}
	}
	return out
}

type dailyCachedPart struct {
	d    triage.Decision
	done *store.Done
}

// digest is the daily call for one unit (or one part of a unit the model refused whole).
func (c *Curator) digest(ctx context.Context, m model.Model, b *graph.Builder, u *Unit, d triage.Decision, part string, owner []string, k *known, run *store.Run) error {
	return c.digestWithTrack(ctx, m, b, u, d, part, owner, k, run, nil)
}

func (c *Curator) digestWithTrack(ctx context.Context, m model.Model, b *graph.Builder, u *Unit, d triage.Decision, part string, owner []string, k *known, run *store.Run, recTrack *recordingDigestTrack) error {
	return c.digestWithTrackAndLexicon(ctx, m, b, u, d, part, owner, k, run, recTrack, nil)
}

func (c *Curator) digestWithTrackAndLexicon(ctx context.Context, m model.Model, b *graph.Builder, u *Unit, d triage.Decision, part string, owner []string, k *known, run *store.Run, recTrack *recordingDigestTrack, sharedLexicon *string) error {
	return c.digestWithTrackLexiconAndKey(ctx, m, b, u, d, part, owner, k, run, recTrack, sharedLexicon, nil, "", "", false, false, nil, false)
}

func (c *Curator) digestWithTrackLexiconAndKey(ctx context.Context, m model.Model, b *graph.Builder, u *Unit, d triage.Decision, part string, owner []string, k *known, run *store.Run, recTrack *recordingDigestTrack, sharedLexicon, sharedLedger *string, matchedKey, stageLang string, missingAlreadyCounted, unparsedAlreadyCounted bool, cachedOut *[]dailyCachedPart, multipleUnits bool) error {
	countedMissing := missingAlreadyCounted
	countedUnparsed := unparsedAlreadyCounted
	if matchedKey != "" {
		cached, doneOK, doneErr := c.St.DoneGet(matchedKey)
		if doneErr != nil {
			return doneErr
		}
		if doneOK {
			switch c.replayForcedWithTrack(b, u, d, owner, k, cached, run, recTrack) {
			case forcedReplayDone:
				return nil
			case forcedReplayUnparsed:
				if !countedUnparsed {
					run.Counts["digest_unparsed_requeued"]++
					countedUnparsed = true
				}
			default:
				// Raw answer disappeared after index scan: treat as unmatched and fall through to the model.
				if !countedMissing {
					run.Counts["digest_raw_missing"]++
					countedMissing = true
				}
			}
		}
	}
	req, key := c.digestRequestWithLexiconAndLedger(b, u, d, owner, k, sharedLexicon, sharedLedger, stageLang)
	req.CacheSystem = model.BatchCache("daily", multipleUnits)
	cached, doneOK, doneErr := c.St.DoneGet(key)
	if doneErr != nil {
		return doneErr
	}
	if doneOK {
		switch c.replayForcedWithTrack(b, u, d, owner, k, cached, run, recTrack) {
		case forcedReplayDone:
			return nil
		case forcedReplaySkipped:
			if cachedOut != nil && cached != nil {
				*cachedOut = append(*cachedOut, dailyCachedPart{d: d, done: cached})
			}
			run.Counts["digest_unchanged"]++
			return nil
		case forcedReplayUnparsed:
			if !countedUnparsed {
				run.Counts["digest_unparsed_requeued"]++
				countedUnparsed = true
			}
		case forcedReplayMissing:
			// Forced rerun hit a current-prompt Done record whose raw answer is missing: count once and re-send.
			if !countedMissing {
				run.Counts["digest_raw_missing"]++
				countedMissing = true
			}
		}
	}
	var (
		raw       string
		replyText string
		reusedRaw bool
	)
	if !doneOK && !missingAlreadyCounted && !unparsedAlreadyCounted {
		if name, text, ok := c.loadValidRawDaily(key); ok {
			raw, replyText, reusedRaw = name, text, true
		}
	}
	if !reusedRaw {
		resp, err := m.Complete(ctx, req)
		if err != nil {
			return err
		}
		if err := resp.OutputError(); err != nil {
			return err
		}
		if _, perr := parseDailyOutput([]byte(resp.Text)); perr != nil {
			var models []string
			if resp.Model != "" {
				models = []string{resp.Model}
			}
			return &model.UnreadableOutputError{
				Message: "unparseable daily JSON: " + perr.Error(),
				Models:  models,
			}
		}
		var perr error
		raw, perr = c.St.PutRaw(key, []byte(resp.Text))
		if perr != nil {
			return perr
		}
		replyText = resp.Text
	}
	done := &store.Done{Key: key, Step: "daily", Chat: u.Ref, Day: u.Day, At: c.now().UTC().Format(time.RFC3339), Raw: raw,
		Prompt: schema.DailyPrompt, Ruleset: schema.Ruleset, Part: part, Tier: d.Tier}
	for n := range d.Shown {
		done.Shown = append(done.Shown, n)
	}
	sort.Ints(done.Shown)
	liveFix := func(in schema.RewriteInput) (schema.RewriteOutput, bool) {
		run.Counts["rewrite_calls"]++
		r, err := m.Complete(ctx, model.Request{Step: "rewrite", Tier: tier(c.Config().DailyTier), System: prompts.Rewrite,
			User: schema.Must(in), MaxTokens: rewriteMaxTokens, Schema: prompts.RewriteSchema})
		var out schema.RewriteOutput
		if err != nil || json.Unmarshal([]byte(r.Text), &out) != nil {
			run.Counts["rewrite_failed"]++
			return out, false
		}
		if _, err := c.St.PutRaw(rewriteKey(key), []byte(r.Text)); err != nil {
			c.logf("rewrite of %s not kept: %v", key, err)
		}
		return out, true
	}
	fix := liveFix
	if reusedRaw {
		stored := c.storedRewrite(done)
		fix = func(in schema.RewriteInput) (schema.RewriteOutput, bool) {
			if out, ok := stored(in); ok {
				return out, true
			}
			return liveFix(in)
		}
	}
	// Clear prior rejections stamped with this exact part key before ingesting so
	// re-processing after a post-state/pre-done crash never duplicates rejections while
	// leaving every other unit's and part's rejections intact.
	c.clearRejectionsForKeys([]string{key})
	c.ingestWithTrack(b, u, d, owner, k, replyText, done, run, fix, recTrack)
	c.St.PutDone(done)
	run.Counts["digested"]++
	if reusedRaw {
		run.Counts["digest_raw_reused"]++
	}
	return nil
}

type forcedReplayStatus uint8

const (
	forcedReplaySkipped forcedReplayStatus = iota
	forcedReplayDone
	forcedReplayMissing
	forcedReplayUnparsed
)

// replayForced checks again, without a model call, an answer kept before for a day queued with force
// (0.2.0-beta.41): the request is the same, so the answer is reused, but the checks may have changed since (a category
// collected now that was refused then). The answer's earlier rejections go and ingest runs over it again; what it
// kept before is found again and not counted twice (a sighting counts once per session and day). False when the day
// is not forced or the stored answer is gone or unparseable.
func (c *Curator) replayForced(b *graph.Builder, u *Unit, d triage.Decision, owner []string, k *known, done *store.Done, run *store.Run) bool {
	return c.replayForcedWithTrack(b, u, d, owner, k, done, run, nil) == forcedReplayDone
}

func (c *Curator) replayForcedWithTrack(b *graph.Builder, u *Unit, d triage.Decision, owner []string, k *known, done *store.Done, run *store.Run, recTrack *recordingDigestTrack) forcedReplayStatus {
	if done.Step != "daily" || !slices.Contains(c.St.S.ForceReruns, u.Day) {
		return forcedReplaySkipped
	}
	raw, err := c.St.Raw(done.Raw)
	if err != nil {
		return forcedReplayMissing
	}
	if _, perr := parseDailyOutput(raw); perr != nil {
		return forcedReplayUnparsed
	}
	c.clearRejectionsForKeys([]string{done.Key})
	c.ingestWithTrack(b, u, d, owner, k, string(raw), done, run, c.storedRewrite(done), recTrack)
	if done.Ruleset != schema.Ruleset {
		done.Ruleset = schema.Ruleset
		c.St.PutDone(done)
	}
	run.Counts["digest_replayed"]++
	if done.Prompt != "" && done.Prompt != schema.DailyPrompt {
		run.Counts["digest_replayed_prior_prompt"]++
	}
	return forcedReplayDone
}

// ingest checks an answer and keeps what passes. It is also what Revalidate replays over stored raw answers.
func (c *Curator) ingest(b *graph.Builder, u *Unit, d triage.Decision, owner []string, k *known, text string, done *store.Done, run *store.Run, fix rewriter) {
	c.ingestWithTrack(b, u, d, owner, k, text, done, run, fix, nil)
}

func (c *Curator) ingestWithTrack(b *graph.Builder, u *Unit, d triage.Decision, owner []string, k *known, text string, done *store.Done, run *store.Run, fix rewriter, recTrack *recordingDigestTrack) {
	// Also covers frozen units and cached replies from before the source filter.
	if unitCode(u) == entry.SrcMemory {
		return
	}
	var (
		rejStart      int
		passedBefore  int
		flaggedBefore int
	)
	if run != nil && isRecordingUnit(u) {
		if c.St != nil && c.St.S != nil {
			rejStart = len(c.St.S.Rejections)
		}
		if run.Counts != nil {
			passedBefore = run.Counts["passed"]
			flaggedBefore = run.Counts["flagged"]
		}
		defer func() {
			var passedDelta, flaggedDelta int
			if run.Counts != nil {
				passedDelta = run.Counts["passed"] - passedBefore
				flaggedDelta = run.Counts["flagged"] - flaggedBefore
			}
			var addedRejs []store.Rejection
			if c.St != nil && c.St.S != nil && rejStart <= len(c.St.S.Rejections) {
				addedRejs = c.St.S.Rejections[rejStart:]
			}
			recordRecordingIngestOutcome(run, u, passedDelta, flaggedDelta, addedRejs)
		}()
	}
	out, err := parseDailyOutput([]byte(text))
	if err != nil {
		c.reject(done, "answer", verify.Schema, "", u.Day)
		run.Counts["rejected"]++
		run.Counts["answer_unparsed"]++
		return
	}
	var hints dailyLedgerHints
	_ = json.Unmarshal([]byte(text), &hints)
	c.forgetClaimsForUnitDayOnce(u.Ref, u.Day)

	standaloneRec := false
	if recTrack == nil && isRecordingUnit(u) {
		recTrack, _ = c.beginRecordingDigest(context.Background(), nil, nil, u, false)
		standaloneRec = true
	}
	prevEntries := snapshotEntries(c.St.S)
	touched := map[string]bool{}

	current := schema.DailyAtLeast(done.Prompt, 8) // daily/8: observations, impact, language and K13 checks
	var rewritten map[string]bool
	var v2 []extractObsNorm
	if current {
		// The answer as a whole against its schema: counted (the hub asks again for one that does not conform; a
		// model run any other way does not), then every item is checked on its own all the same.
		if errs := verify.Conforms(prompts.DailySchema, text, 3); len(errs) > 0 {
			run.Counts["answer_nonconforming"]++
			c.reject(done, "answer_shape", verify.Schema, strings.Join(errs, "; "), u.Day)
		} else {
			run.Counts["answer_conforming"]++
		}
		// Extract-v2 metadata is parsed once here, before wording repair: NonReal
		// observations are deterministically dropped in ingestObservations,
		// so fixWording must not spend a rewrite model call on them. The same
		// aligned slice is passed to ingestObservations below.
		v2 = parseExtractV2Observations(text, len(out.Observations))
		rewritten = c.fixWording(&out, owner, fix, run, v2)
	}
	w := c.window(u, d.Shown, owner)
	if k != nil {
		for _, p := range u.Meta.People {
			w.Names = append(w.Names, k.people[p])
		}
	}
	dg := &store.Digest{Chat: u.Ref, Day: u.Day, Key: done.Key}
	tier := d.Tier
	if tier == "" {
		tier = done.Tier
	}
	if tier == triage.TierBackground {
		// A group the owner keeps quiet in gives its entities and how they relate, nothing else: what happened
		// there and what was decided is not the owner's record.
		out.Summary = nil
		out.Facts = tierOut(c, done, u, out.Facts, store.Fact, run)
		out.Practices = tierOut(c, done, u, out.Practices, store.Practice, run)
		out.Knowledge = tierOut(c, done, u, out.Knowledge, store.Knowledge, run)
		out.Assertions = structural(c, done, u, out.Assertions, structuralPredicates, run)
	}
	if tier == triage.TierCode {
		// Code review gives no relations: what a pull request references, fixes or depends on is the forge's own
		// links, and what it says about owners is mostly an agent's write-up.
		out.Assertions = structural(c, done, u, out.Assertions, nil, run)
	}
	for _, p := range out.Summary {
		ev, rej, _ := w.Evidence(p.Evidence)
		if rej != "" {
			c.reject(done, "summary", rej, p.Text, u.Day)
			continue
		}
		for i := range ev {
			ev[i].Quote = verify.Redact(ev[i].Quote)
		}
		dg.Points = append(dg.Points, store.Point{Text: verify.Redact(p.Text), Evidence: ev})
	}
	// In a fixed order, so the rejection log and the digest's items come out the same on every run.
	for _, ci := range []struct {
		class string
		items []schema.Item
	}{{store.Fact, out.Facts}, {store.Practice, out.Practices}, {store.Knowledge, out.Knowledge}} {
		class, items := ci.class, ci.items
		for fi, it := range items {
			ev, rej, flags := w.Item(it)
			var sens []string
			if rej == "" && current && class == store.Fact {
				rej, sens = c.factGate(it, ev, owner)
				if rewritten[fmt.Sprintf("f%d", fi)] {
					flags = append(flags, flagRewritten)
				}
			}
			if rej == "" && class == store.Fact {
				rej = recordingFactAboutOwnerGateWithKnown(u, k, it, ev, owner)
			}
			if rej == "" && class == store.Fact {
				sens = ensureFinancePayloadCategory(it, sens)
			}
			allowFinanceMail := class == store.Fact && slices.Contains(sens, entry.CatFinance) && isFinanceTriagedMail(c.St.S, u, d)
			allDayGate := isAllDayRecordingForExternalWorkGate(u)
			if rej == "" {
				gateCtx := itemGateContext{
					allDayRecording: allDayGate,
					sensitive:       sens,
				}
				if class == store.Fact && schema.DailyAtLeast(done.Prompt, 8) && slices.Contains(schema.WorldKinds, it.Kind) &&
					(tier == "" || tier == triage.TierOwn || tier == triage.TierEngaged) && aboutKnown(k, it.About) {
					rej = worldGateWithOptions(w, it, ev, k, allowFinanceMail, gateCtx) // a fact about the user's world (5.4)
				} else {
					rej = itemGateWithOptions(w, class, it, ev, k, allowFinanceMail, gateCtx)
				}
			}
			if rej == "" && (tier == triage.TierEngaged || tier == triage.TierCode) && class != store.Fact && !ownLine(w, ev) {
				// In a group the owner takes part in, a way of working or a piece of knowledge is the owner's only
				// when the owner said it: the group's consensus is not the owner's practice. So in code review.
				rej = verify.TierNotAllowed
			}
			if rej == "" && class == store.Fact && current {
				rej = factCheck(it) // a fact that changes nothing the assistant does is not kept
			}
			preSupplyEv := ev
			if rej == "" {
				ev, rej = w.Supply(it.Claim, ev) // its names, numbers and times are in the lines it cites (F1, 9.5)
			}
			if rej == "" && allDayGate && class == store.Fact && allDayEvidenceHasSensitivePayload(ev) {
				// Supply may append a wider same-line window or a nearby line. If any final persisted quote carries
				// a sensitive category or financial payload, fail closed whenever admission depended on the all-day
				// release branch rather than the stricter non-all-day owner gate.
				if itemGateWithOptions(w, class, it, preSupplyEv, k, allowFinanceMail) != "" {
					rej = verify.NotAboutOwner
				}
			}
			if rej == "" && tier == triage.TierCode && class == store.Fact {
				// A pull request's progress (opened, approved, merged) is the forge's own record and soon over.
				rej = verify.TierNotAllowed
			}
			if rej != "" {
				claim := it.Claim
				if rej == verify.DetailNotInEvidence {
					claim = withMissing(claim, w.Missing)
				}
				c.reject(done, class, rej, claim, u.Day)
				run.Counts["rejected"]++
				if rej == verify.TierNotAllowed {
					run.Counts["rejected_tier"]++
				}
				done.Reject++
				continue
			}
			for i := range ev {
				ev[i].Quote = verify.Redact(ev[i].Quote)
			}
			evKept := factEvidence(ev, allowFinanceMail)
			id := c.keepItemWithPrompt(class, it, evKept, flags, u.Day, firstNonEmpty(strings.TrimSpace(done.Prompt), schema.DailyPrompt))
			dg.Items = append(dg.Items, id)
			if current && class == store.Fact {
				we := c.worldEntry(u, k, w, it, evKept, flags, sens)
				we.OriginVersion = entryOriginVersion(done.Prompt)
				if eid := c.Observe(we, run.ID); eid != "" {
					run.Counts["obs:world"]++
					touched[eid] = true
				}
			}
			if len(flags) > 0 {
				done.Flagged++
				run.Counts["flagged"]++
			} else {
				done.Passed++
				run.Counts["passed"]++
			}
			run.Counts[class]++
		}
	}
	// Answers to daily/7 and earlier carry judgements and rules; daily/8 gives them as observations.
	c.ingestJudgements(w, u, tier, out.Judgements, done, run)
	c.ingestRules(w, u, tier, out.Rules, done, run)
	if current {
		// v2 was parsed before wording repair (and NonReal items were skipped by
		// fixWording); ingestObservations applies the non-real context hard filter and contract-v2 projection.
		c.ingestObservations(w, u, k, tier, out.Observations, owner, rewritten, done, run, v2)
	}
	if c.Config().Graph {
		c.ingestGraph(b, w, u, out, k, done, run)
	}

	collectTouchedEntries(c.St.S, prevEntries, u, k, out.Observations, c.language(), touched)
	if current {
		c.recordLedgerObservations(u, out.Observations, hints.Observations, touched, run)
	}
	if recTrack != nil {
		c.stampAndTrackRecordingEntries(recTrack, touched, run.ID)
		if standaloneRec {
			c.finishRecordingDigest(recTrack, u.Day, run, run != nil && run.DryRun)
		}
	}

	at := u.Ref + "@" + u.Day
	if done.Part != "" {
		at += "#" + done.Part
	}
	c.St.S.Digests[at] = dg
}

// selfUnverified: the user's own line in a group or mail while kb.owner is too thin to tell the user's lines and
// mentions there (5.0): ③④⑥ are not taken from it until the user adds their accounts and aliases.
const selfUnverified = "SELF_UNVERIFIED"

// itemGate is what an item may be about, once its citations check out. Legacy PRIVATE_FINANCE hard rejection is
// removed in v0.5: financial facts are tagged CatFinance via Payload-First and controlled at scene-gated exits
// (K22.finance defaults off). An item is kept when at least one of its lines is:
//   - the user's own words (speaker norm.Me after relabelling: ghost-written lines are not), saying something of
//     their own; a practice (④) not from a group or mail while kb.owner is weak (5.0);
//   - another person naming the user (an @-mention or the real name; generic words never count);
//   - for a fact or a piece of knowledge about the user's world (5.4, K7): the other side of a direct chat (said to
//     the user), or a line of a group, mail or thread whose content names one of the user's projects or its alias
//     (K7.group);
//   - for a non-sensitive work-domain objective world fact (WorldKinds plus external work decision/commitment) with
//     a concrete non-owner subject from a genuine all-day recording: an unattributed other line, after the recording
//     self-fact gate and subject to the narrow meeting exclusion;
//   - for a structured mail billing/finance fact that passed finance triage and carries CatFinance: a non-quoted
//     sender line of the mail (never assistant or agent-draft).
//
// Being in the knowledge base is not a reason: with many contacts everyone in a group is there. A line of an older
// mail quoted inside a message is nobody's here: it is not the outer sender's words, nor the user's.
func itemGate(w *verify.Window, class string, it schema.Item, ev []store.Evidence, k *known) string {
	return itemGateWithOptions(w, class, it, ev, k, false)
}

// itemGateContext carries unit facts that verify.Window does not retain. The daily ingest path always supplies it;
// omitting it fails closed because a Window's kind alone cannot distinguish an ambient day recording from a
// conventional meeting captured by the same wearable.
type itemGateContext struct {
	allDayRecording bool
	sensitive       []string
}

func itemGateWithOptions(w *verify.Window, class string, it schema.Item, ev []store.Evidence, k *known, allowFinanceMail bool, ctx ...itemGateContext) string {
	allDayRecording := false
	var sensitive []string
	if len(ctx) > 0 {
		allDayRecording = ctx[0].allDayRecording
		sensitive = ctx[0].sensitive
	}
	allDayWorkFact := allDayExternalWorkFact(w, class, it, ev, k, sensitive, allDayRecording)
	// What it rests on: the user's own words, saying something of their own (not only "好" to what was said), or a
	// person addressing the user by name. The assistant, an agent's draft or a bot is never the source, even when it
	// names the user or the user agreed to it (except automated billing/bank mail senders for triaged CatFinance facts).
	assistant, weakSelf := false, false
	for _, e := range ev {
		l := w.All[e.N]
		if speaker.QuotedIn(w.Kind, l.Body, e.Quote) { // mail, and group quote blocks
			continue
		}
		switch role := voice.Role(l, w.Kind); {
		case role == voice.RoleUser && !voice.Agreement(e.Quote):
			if class == store.Practice && k.selfOff(w) {
				weakSelf = true
				continue
			}
			return ""
		case role == voice.RoleOther && voice.Mentions(l.Body, w.Owner):
			return ""
		case role == voice.RoleOther && allDayWorkFact && !voice.Agreement(e.Quote):
			// An ambient recording has no voiceprint and does not address the owner by name. Once gate ② has kept
			// owner-about facts out, a non-sensitive external work fact may rest on one of its unattributed lines.
			return ""
		case role == voice.RoleOther && class != store.Practice && k.release(w, it, l, e):
			return ""
		case allowFinanceMail && w.Kind == "mail" && class == store.Fact &&
			(role == voice.RoleOther || role == voice.RoleBot) && !voice.Agreement(e.Quote):
			return ""
		case !voice.Source(role) || role == voice.RoleUser:
			assistant = true
		}
	}
	switch {
	case weakSelf:
		return selfUnverified
	case assistant:
		return verify.AssistantSource
	}
	return verify.NotAboutOwner
}

// isAllDayRecordingForExternalWorkGate is deliberately narrower than speaker.IsAllDayRecording. A wearable can
// capture a conventional meeting; source and tag markers alone must not relax that meeting's owner gate.
func isAllDayRecordingForExternalWorkGate(u *Unit) bool {
	if u == nil || u.Entity != "recordings" || isMeetingRecordingKind(u.Meta.Kind) {
		return false
	}
	return speaker.IsAllDayRecording(speakerUnit(u))
}

func isMeetingRecordingKind(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "meeting", "meetings":
		return true
	}
	return false
}

// allDayExternalWorkFact is the narrow release for objective external work facts from an all-day recording. It does
// not replace gate ②: owner-about and owner-inclusive items are excluded here as well, so calling a gate directly
// cannot bypass the self-speaker requirement. Qualifying items must be non-sensitive work-domain facts of an objective
// work-world kind (schema.WorldKinds plus external work decision and commitment) naming a concrete non-owner subject
// (a known KB entity or a distinctive non-generic work topic/system/tool). Subjective evaluations, subjectless or
// generic-subject chatter, owner-inclusive collective subjects, unknown person refs, practices, knowledge,
// observations, sensitive payloads (including Why and cited quotes), and life-domain material keep the stricter rules.
func allDayExternalWorkFact(w *verify.Window, class string, it schema.Item, ev []store.Evidence, k *known, sensitive []string, allDay bool) bool {
	if !allDay || w == nil || class != store.Fact || isMeetingRecordingKind(w.Kind) {
		return false
	}
	if !isAllDayExternalWorkKind(it.Kind) {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(it.Domain), entry.Work) {
		return false
	}
	if strings.TrimSpace(it.Sensitive) != "" || len(sensitive) > 0 {
		return false
	}
	texts := make([]string, 0, 5+len(ev))
	texts = append(texts, it.Claim, it.Impact, it.About, it.ImpactObject, it.Why)
	for _, e := range ev {
		texts = append(texts, e.Quote)
	}
	if allDayTextsHaveSensitivePayload(texts...) {
		return false
	}
	if aboutIncludesOwner(it.About, k, w.Owner) {
		return false
	}
	return allDayConcreteWorkSubject(it.About, k)
}

func allDayTextsHaveSensitivePayload(texts ...string) bool {
	if len(entry.PayloadCategories(entry.World, texts...)) > 0 {
		return true
	}
	for _, t := range texts {
		if voice.Finance(t) {
			return true
		}
	}
	return false
}

func allDayEvidenceHasSensitivePayload(ev []store.Evidence) bool {
	if len(ev) == 0 {
		return false
	}
	quotes := make([]string, 0, len(ev))
	for _, e := range ev {
		if q := strings.TrimSpace(e.Quote); q != "" {
			quotes = append(quotes, q)
		}
	}
	return len(quotes) > 0 && allDayTextsHaveSensitivePayload(quotes...)
}

// asciiWordTokens splits s into lowercased ASCII alphanumeric tokens separated by any non-ASCII-alnum rune,
// so phrases like "our team", "my-manager", "Psi's team", and "Psi团队" yield clean word tokens without
// matching unrelated words like "mysql" or "epsilon".
func asciiWordTokens(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r < utf8.RuneSelf && ((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')))
	})
}

func isHanRune(r rune) bool { return r >= 0x4e00 && r <= 0x9fff }

func hasHanRune(s string) bool {
	for _, r := range s {
		if isHanRune(r) {
			return true
		}
	}
	return false
}

// hanTokens extracts contiguous Han character runs from s so multi-script owner aliases
// still yield their Chinese name components for fragment matching.
func hanTokens(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !isHanRune(r)
	})
}

var ownerCollectiveNouns = map[string]bool{
	"all": true, "boss": true, "both": true, "colleague": true, "colleagues": true,
	"company": true, "coworker": true, "coworkers": true, "department": true,
	"dept": true, "division": true, "folks": true, "group": true, "guys": true,
	"lead": true, "leader": true, "manager": true, "member": true, "members": true,
	"org": true, "organization": true, "people": true, "side": true, "squad": true,
	"staff": true, "supervisor": true, "team": true, "unit": true,
}

// aboutIncludesOwner reports whether about directly refers to or includes the owner: direct owner/self labels,
// first-person or collective subjects ("我们", "咱们", "我方", "我这边", "本组", "our team", "my team",
// "my manager", ...), or phrases containing any non-generic owner name, alias, Chinese given-name fragment
// (for >=3-char Chinese names), or ASCII name token.
func aboutIncludesOwner(about string, k *known, owner []string) bool {
	if aboutRefersToOwnerWithKnown(about, k, owner) {
		return true
	}
	s := strings.TrimSpace(about)
	if s == "" {
		return false
	}
	if kind, id, ok := parseTypedEntityRef(s); ok && kind == "people" {
		if id != "" && k != nil {
			if name := strings.TrimSpace(k.people[id]); name != "" && aboutIncludesOwner(name, nil, owner) {
				return true
			}
		}
		s = id
	}
	q := norm.Q(s)
	if q == "" {
		return false
	}
	for _, marker := range []string{"我", "咱", "自己", "本人", "本组", "本团队", "本部门", "本司", "主人", "机主"} {
		if strings.Contains(q, marker) {
			return true
		}
	}
	switch q {
	case "ourteam", "myteam", "mymanager", "ourgroup", "mygroup",
		"ourorg", "myorg", "myboss", "ourlead", "mylead", "ourside", "myside":
		return true
	}
	tokens := asciiWordTokens(s)
	for i, tok := range tokens {
		next := ""
		if i+1 < len(tokens) {
			next = tokens[i+1]
		}
		switch tok {
		case "my", "ours", "myself", "ourselves":
			return true
		case "our":
			if (len(tokens) == 1 && q == tok) || ownerCollectiveNouns[next] || (next == "" && hasHanRune(s)) {
				return true
			}
		case "us", "we", "me", "i", "self":
			if (len(tokens) == 1 && q == tok) || ownerCollectiveNouns[next] {
				return true
			}
		}
	}
	for _, o := range owner {
		if strings.TrimSpace(o) == "" || voice.Generic(o) {
			continue
		}
		oq := norm.Q(o)
		if oq == "" {
			continue
		}
		if hasHanRune(oq) {
			if utf8.RuneCountInString(oq) >= 2 && strings.Contains(q, oq) {
				return true
			}
			for _, ht := range hanTokens(oq) {
				hr := []rune(ht)
				if len(hr) >= 3 {
					given := string(hr[len(hr)-2:])
					if !voice.Generic(given) && strings.Contains(q, given) {
						return true
					}
				}
			}
		} else if len(oq) >= 4 && strings.Contains(q, oq) {
			return true
		}
		for _, ot := range asciiWordTokens(o) {
			if len(ot) >= 3 && !voice.Generic(ot) && slices.Contains(tokens, ot) {
				return true
			}
		}
	}
	return false
}

// isAllDayExternalWorkKind reports whether kind is an objective external work-world fact kind eligible for
// controlled all-day recording release: schema.WorldKinds plus external work decisions and commitments.
// Subjective evaluations remain excluded without a verified owner voiceprint.
func isAllDayExternalWorkKind(kind string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	return slices.Contains(schema.WorldKinds, k) || k == "decision" || k == "commitment"
}

var allDayGenericSubjects = map[string]bool{
	"all": true, "allday": true, "alldayrecording": true, "anyone": true, "boss": true,
	"call": true, "chat": true, "chats": true, "colleague": true, "colleagues": true,
	"commitment": true, "company": true, "coworker": true, "coworkers": true,
	"daily": true, "dailyrecap": true, "day": true, "decision": true, "discussion": true,
	"everyone": true, "general": true, "group": true, "issue": true, "lead": true,
	"manager": true, "misc": true, "na": true, "none": true, "note": true, "notes": true,
	"office": true, "other": true, "others": true, "people": true, "person": true,
	"plan": true, "recap": true, "recording": true, "recordings": true,
	"somebody": true, "someone": true, "staff": true, "status": true, "summary": true,
	"sync": true, "task": true, "tasks": true, "teamlead": true, "them": true,
	"theboss": true, "thelead": true, "themanager": true, "themeeting": true,
	"theproject": true, "theteam": true, "they": true, "thismeeting": true,
	"thisproject": true, "today": true, "topic": true, "unknown": true,
	"update": true, "updates": true, "work": true,
	"一般": true, "上级": true, "事项": true, "事情": true, "今天": true, "他人": true, "任务": true,
	"会议": true, "公司": true, "全天": true, "全天录音": true, "其他": true, "决定": true,
	"决策": true, "办公室": true, "同事": true, "同步": true, "团队": true, "大家": true,
	"小组": true, "工作": true, "当天": true, "录音": true, "承诺": true, "旁人": true,
	"无": true, "日常": true, "杂项": true, "某人": true, "有人": true, "未知": true,
	"沟通": true, "状态": true, "纪要": true, "组内": true, "组长": true, "组里": true,
	"经理": true, "聊天": true, "讨论": true, "计划": true, "进展": true, "这边": true,
	"部门": true, "闲聊": true, "领导": true, "摘要": true, "别人": true,
}

// allDayConcreteWorkSubject reports whether about identifies a concrete non-generic external work subject:
// a known KB entity (person/project by case-insensitive "/" or ":" ref, or by name) or a distinctive non-generic
// work topic/system/tool. Unknown person/people references, subjectless items, and generic placeholders are rejected.
func allDayConcreteWorkSubject(about string, k *known) bool {
	about = strings.TrimSpace(about)
	if about == "" {
		return false
	}
	if kind, id, ok := parseTypedEntityRef(about); ok {
		if id == "" {
			return false
		}
		if kind == "people" {
			return k != nil && k.people[id] != ""
		}
		if k != nil && k.projects[id] != "" {
			return true
		}
		about = id
	} else if aboutKnown(k, about) {
		return true
	}
	q := norm.Q(about)
	if q == "" || allDayGenericSubjects[q] {
		return false
	}
	return distinctiveName(about)
}

// selfOff: the user's lines in this window may not teach ③④⑥ (a weak kb.owner, a group or mail).
func (k *known) selfOff(w *verify.Window) bool {
	return k != nil && k.weak && (w.Kind == "group" || w.Kind == "mail")
}

// release says whether another person's line supports a fact about the user's world (5.4): the other side of a
// direct chat speaks to the user; in a group, a mail or a thread, only a line whose content (or the claim it
// supports) names one of the user's projects or aliases. Not "the person is in the knowledge base", not everything.
func (k *known) release(w *verify.Window, it schema.Item, l norm.Line, e store.Evidence) bool {
	if k == nil || !k.k7 {
		return false
	}
	if w.Kind == "dm" {
		return true
	}
	if !k.k7group || w.Kind == "bot" {
		return false
	}
	body := l.Body
	if w.Kind == "mail" {
		body = speaker.OwnText(body)
	}
	text := it.Claim + "\n" + body // the content: the line and the claim it supports; not the model's About
	for _, t := range k.topics {
		if voice.Mentions(text, []string{t}) {
			return true
		}
	}
	return false
}

// aboutKnown says whether a fact is about a person or project the knowledge base has: by id, or by a name or alias
// some known entity goes by. It only picks the gate; being known releases nothing by itself (worldGate).
func aboutKnown(k *known, about string) bool {
	about = strings.TrimSpace(about)
	if about == "" || k == nil {
		return false
	}
	if kind, id, ok := strings.Cut(about, "/"); ok {
		return (kind == "people" && k.people[id] != "") || (kind == "projects" && k.projects[id] != "")
	}
	return len(k.byName[norm.Q(about)]) > 0
}

// worldGate is the gate for a fact about the user's world (5.4). It used to take anyone's word when the fact was
// about someone in the knowledge base; with many contacts that let a group's noise back in (verification 2: 17
// released, 3 noise). It now releases by the same rules as itemGate: the user's words, a line naming the user, the
// other side of a direct chat, a group line naming one of the user's projects, or a finance-triaged mail carrying
// CatFinance.
func worldGate(w *verify.Window, it schema.Item, ev []store.Evidence, k *known) string {
	return worldGateWithOptions(w, it, ev, k, false)
}

func worldGateWithOptions(w *verify.Window, it schema.Item, ev []store.Evidence, k *known, allowFinanceMail bool, ctx ...itemGateContext) string {
	return itemGateWithOptions(w, store.Fact, it, ev, k, allowFinanceMail, ctx...)
}

// sourced keeps the evidence an entry rests on: the user's and other people's lines. The assistant's, agents' and
// bots' lines it cited were context.
func sourced(ev []store.Evidence) []store.Evidence {
	var out []store.Evidence
	for _, e := range ev {
		if voice.Source(e.Role) {
			out = append(out, e)
		}
	}
	return out
}

// factEvidence returns the evidence lines backing a kept fact: sourced() normally, plus non-AI automated mail sender
// lines (RoleBot) when a finance-triaged mail billing fact carrying CatFinance was admitted.
func factEvidence(ev []store.Evidence, allowFinanceMail bool) []store.Evidence {
	out := sourced(ev)
	if len(out) > 0 || !allowFinanceMail {
		return out
	}
	for _, e := range ev {
		if e.Role == voice.RoleBot {
			out = append(out, e)
		}
	}
	return out
}

func (c *Curator) reject(done *store.Done, class, code, claim, day string) {
	// The log keeps what was rejected, never a credential in it (SECRET rejections included).
	c.St.S.Rejections = append(c.St.S.Rejections, store.Rejection{Key: done.Key, Class: class, Code: code, Claim: verify.Redact(claim), Day: day})
}

// keepItem adds an item or adds evidence to the same claim seen before. Identity is the class, what it is about
// and the claim in canonical form, so restating a fact on another day strengthens it instead of copying it.
func (c *Curator) keepItem(class string, it schema.Item, ev []store.Evidence, flags []string, day string) string {
	return c.keepItemWithPrompt(class, it, ev, flags, day, schema.DailyPrompt)
}

func (c *Curator) keepItemWithPrompt(class string, it schema.Item, ev []store.Evidence, flags []string, day, prompt string) string {
	id := "i-" + hash(class, norm.Q(it.About), norm.Q(it.Claim))[:12]
	week := ISOWeek(day)
	items := c.St.MutateItems()
	cur := items[id]
	if cur == nil {
		// Same quotes within 7 days as an existing item of the class: the same observation worded differently.
		if dup := c.sameQuotes(class, ev, day); dup != nil {
			cur, id = dup, dup.ID
		}
	}
	if cur == nil {
		cur = &store.Item{ID: id, Class: class, Claim: it.Claim, About: it.About, Scope: it.Scope, Why: strings.TrimSpace(it.Why), Kind: it.Kind, Impact: strings.TrimSpace(it.Impact), When: it.When,
			Confidence: it.Confidence, Flags: flags, FirstSeen: day, Prompt: firstNonEmpty(strings.TrimSpace(prompt), schema.DailyPrompt), Ruleset: schema.Ruleset}
		switch class {
		case store.Practice:
			cur.Status = "observed"
		default:
			cur.Status = "candidate"
		}
		items[id] = cur
	} else if len(flags) == 0 && len(cur.Flags) > 0 {
		cur.Flags = nil // clean evidence for the same claim outweighs a flagged one
	}
	if cur.Why == "" {
		cur.Why = strings.TrimSpace(it.Why)
	}
	for _, e := range ev {
		if !slices.ContainsFunc(cur.Evidence, func(x store.Evidence) bool { return x.Chat == e.Chat && x.Day == e.Day && x.N == e.N }) {
			cur.Evidence = append(cur.Evidence, e)
		}
	}
	if !slices.Contains(cur.Days, day) {
		cur.Days = append(cur.Days, day)
		sort.Strings(cur.Days)
	}
	if !slices.Contains(cur.Weeks, week) {
		cur.Weeks = append(cur.Weeks, week)
		sort.Strings(cur.Weeks)
	}
	if day > cur.LastSeen {
		cur.LastSeen = day
	}
	if cur.Confidence != "high" && it.Confidence == "high" {
		cur.Confidence = "high"
	}
	cur.Sources = sources(cur.Evidence)
	cur.Updated = day
	promote(cur)
	return id
}

func (c *Curator) sameQuotes(class string, ev []store.Evidence, day string) *store.Item {
	qk := quoteKey(ev)
	for _, it := range c.St.S.Items {
		if it.Class == class && it.Status != "merged" && it.LastSeen >= addDays(day, -7) && quoteKey(it.Evidence) == qk {
			return it
		}
	}
	return nil
}

func quoteKey(ev []store.Evidence) string {
	var qs []string
	for _, e := range ev {
		qs = append(qs, norm.Q(e.Quote))
	}
	sort.Strings(qs)
	return strings.Join(qs, "|")
}

// sources counts independent sources: distinct chats (documents, meetings…), so anything said in one chat counts
// once however many people repeat it there. Chats that carry the same words (the canonical quote text, norm.Q) are
// one source too: a mirrored repository, a message cross-posted to several groups, a mail forwarded to a chat.
func sources(ev []store.Evidence) int {
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if parent[x] == x {
			return x
		}
		parent[x] = find(parent[x])
		return parent[x]
	}
	byQuote := map[string]string{} // canonical quote → the first chat it was seen in
	for _, e := range ev {
		if _, ok := parent[e.Chat]; !ok {
			parent[e.Chat] = e.Chat
		}
		q := norm.Q(e.Quote)
		if q == "" {
			continue
		}
		if first, ok := byQuote[q]; ok {
			parent[find(e.Chat)] = find(first)
		} else {
			byQuote[q] = e.Chat
		}
	}
	n := 0
	for ch := range parent {
		if find(ch) == ch {
			n++
		}
	}
	return n
}

// ownKept says whether a fact is one the owner's own words settle alone: a decision or a commitment in their own
// line, stated plainly. Another person's word, or a guess, still needs a second source.
func ownKept(it *store.Item) bool {
	if it.Class != store.Fact || it.Confidence != "high" || (it.Kind != "decision" && it.Kind != "commitment") {
		return false
	}
	return slices.ContainsFunc(it.Evidence, func(e store.Evidence) bool { return e.Role == voice.RoleUser && e.Speaker == norm.Me })
}

// promote moves an item up as its evidence grows. Practices: observed → recurring (seen on two days or from two
// independent sources) → established (seen in two different weeks, or from three sources). Facts and knowledge:
// candidate → active only with two independent sources and no flags, however confident the model was: one chat's
// word is a candidate, not something the assistant relies on.
func promote(it *store.Item) {
	switch it.Class {
	case store.Practice:
		if it.Status == "observed" && (len(it.Days) >= 2 || it.Sources >= 2) {
			it.Status = "recurring"
		}
		if (it.Status == "recurring" || it.Status == "dormant") && (len(it.Weeks) >= 2 || it.Sources >= 3) && len(it.Flags) == 0 {
			it.Status = "established"
		}
	default:
		if it.Status == "candidate" && len(it.Flags) == 0 && (it.Sources >= 2 || ownKept(it)) {
			it.Status = "active"
		}
		if it.Status == "stale" {
			it.Status = "active"
		}
	}
}

// ingestGraph turns verified assertions into graph relations.
func (c *Curator) ingestGraph(b *graph.Builder, w *verify.Window, u *Unit, out schema.DailyOutput, k *known, done *store.Done, run *store.Run) {
	mentionType := map[string]string{}
	for _, mn := range out.Mentions {
		mentionType[norm.Q(mn.Surface)] = mn.Type
	}
	resolve := func(name string, allowed []string, ev *store.Evidence) (string, []string) {
		// A conversation or session is never an entity: its id stands for the project it belongs to, when it has
		// exactly one; otherwise the relation is not written.
		if kind, _, _ := strings.Cut(name, "/"); kind == "chats" || kind == "agents" || name == u.Ref || name == u.Meta.ID || graph.SessionLike(name) {
			if len(u.Meta.Projects) != 1 {
				return "", []string{name}
			}
			name = "projects/" + u.Meta.Projects[0]
			if k.projects[u.Meta.Projects[0]] == "" {
				return "", []string{name}
			}
		}
		if kind, id, ok := strings.Cut(name, "/"); ok && slices.Contains([]string{"people", "projects", "docs", "meetings", "events"}, kind) {
			typ := map[string]string{"people": "person", "projects": "project", "chats": "chat", "docs": "doc", "meetings": "meeting", "events": "meeting"}[kind]
			disp := k.people[id]
			if kind == "projects" {
				disp = k.projects[id]
			}
			if name == u.Ref {
				disp = u.Meta.Name
			}
			if typ == "person" && strings.TrimSpace(disp) == "" {
				return "", []string{name}
			}
			if disp == "" {
				disp = id
			}
			nid := b.Seed(typ, name, disp, nil)
			return nid, append([]string{disp}, b.Names(nid)...)
		}
		typ := mentionType[norm.Q(name)]
		if typ == "" && len(allowed) > 0 {
			typ = allowed[0]
		}
		// A name the knowledge base has: seed from it, so nodes point at entities.
		refs := k.byName[norm.Q(name)]
		if typ == "person" {
			var personRef string
			for _, ref := range refs {
				if strings.HasPrefix(ref, "people/") {
					if personRef != "" && personRef != ref {
						return "", []string{name}
					}
					personRef = ref
				}
			}
			if personRef != "" {
				_, pid, _ := strings.Cut(personRef, "/")
				nid := b.Seed(typ, personRef, k.people[pid], nil)
				return nid, append([]string{name}, b.Names(nid)...)
			}
		} else if len(refs) == 1 && typ == "project" && strings.HasPrefix(refs[0], "projects/") {
			nid := b.Seed(typ, refs[0], name, nil)
			return nid, b.Names(nid)
		}
		nid, ok := b.Resolve(name, typ, "", ev)
		if !ok {
			return "", []string{name}
		}
		return nid, append([]string{name}, b.Names(nid)...)
	}
	proposed := map[string]bool{}
	learn := LearnPeople(c.St.S, unitSource(u))
	for _, a := range out.Assertions {
		pr, ok := b.Reg.Predicates[a.P]
		if !ok && len(a.Evidence) > 0 {
			// A type the user's table does not have yet (5.4): uninformative ones never join; another joins once it
			// came up twice (one unit-day counts once), and this relation is taken from then on.
			name := graph.TypeName(a.P)
			if graph.Uninformative(name) {
				c.reject(done, "assertion", relationEmpty, a.S+" "+a.P+" "+a.O, u.Day)
				run.Counts["rejected"]++
				continue
			}
			var now bool
			c.St.S.Types[entry.World], now = graph.Propose(c.St.S.Types[entry.World], name, proposed[name])
			proposed[name] = true
			if !now {
				c.reject(done, "assertion", typePending, a.S+" "+a.P+" "+a.O, u.Day)
				run.Counts["rejected"]++
				run.Counts["graph_type_proposed"]++
				continue
			}
			pr, ok = graph.Learned(name), true
			b.Reg.Predicates[name] = pr
			a.P = name
			run.Counts["graph_type_learned"]++
		}
		if !ok || len(a.Evidence) == 0 {
			c.reject(done, "assertion", verify.Schema, a.S+" "+a.P+" "+a.O, u.Day)
			run.Counts["rejected"]++
			continue
		}
		if a.S == a.O || (a.P == "collaborates_with" && strings.TrimSpace(a.Attrs["on"]) == "") {
			// "works with" without what they work on says nothing the chat's membership does not.
			c.reject(done, "assertion", relationEmpty, a.S+" "+a.P+" "+a.O, u.Day)
			run.Counts["rejected"]++
			continue
		}
		first := &store.Evidence{Chat: u.Ref, Day: u.Day, N: a.Evidence[0].N, Quote: a.Evidence[0].Quote}
		sID, sNames := resolve(a.S, pr.Subject, first)
		oID, oNames := resolve(a.O, pr.Object, first)
		if sID == "" || oID == "" || !slices.Contains(pr.Subject, b.TypeOf(sID)) || !slices.Contains(pr.Object, b.TypeOf(oID)) {
			c.reject(done, "assertion", verify.Schema, a.S+" "+a.P+" "+a.O, u.Day)
			run.Counts["rejected"]++
			continue
		}
		ev, rej, flags := w.Assertion(a, sNames, oNames, b.TypeOf(sID) == "person")
		if rej == "" && (b.TypeOf(sID) == "person" || b.TypeOf(oID) == "person") {
			rej = c.peopleRelationGate(u, a, learn, b.TypeOf(sID) == "person" && b.TypeOf(oID) == "person")
		}
		if rej != "" {
			c.reject(done, "assertion", rej, a.S+" "+a.P+" "+a.O, u.Day)
			run.Counts["rejected"]++
			continue
		}
		attrs := a.Attrs
		for i := range ev {
			ev[i].Quote = verify.Redact(ev[i].Quote)
		}
		id, outcome := b.Add(sID, a.P, oID, attrs, a.When, ev, a.Confidence, flags, firstNonEmpty(strings.TrimSpace(done.Prompt), schema.DailyPrompt))
		run.Counts["graph_"+outcome]++
		if schema.DailyAtLeast(done.Prompt, 8) && outcome != "conflict" {
			// ⑤ relations are entries too (the graph keeps the knowledge base's side of them).
			if src := sourced(ev); len(src) > 0 {
				re := c.relationEntry(u, k, w, a.S, a.P, a.O, sNames[0], oNames[0], pr.Meaning, src)
				re.OriginVersion = entryOriginVersion(done.Prompt)
				if eid := c.Observe(re, run.ID); eid != "" {
					run.Counts["obs:relation"]++
				}
			}
		}
		if outcome == "conflict" {
			c.proposeGraphConflict(b, id)
		}
	}
}

// Codes of relations not written.
const (
	typePending    = "TYPE_PENDING"        // a new relation type seen once: it joins the user's table the second time
	speakerUnres   = "SPEAKER_UNRESOLVED"  // a relation between people resting on a line whose speaker is not resolved
	peopleLearnOff = "PEOPLE_LEARNING_OFF" // the source's attribution failed its check (K16): no people relations
)

// peopleRelationGate: a relation involving a person is taken only when its source may teach people (K16), and, when
// it is between two people, only from lines whose speaker is resolved (3.2).
func (c *Curator) peopleRelationGate(u *Unit, a schema.Assertion, learn, between bool) string {
	if !learn {
		return peopleLearnOff
	}
	if u.Who == nil || !between {
		return ""
	}
	for _, e := range a.Evidence {
		why := u.WhoWhy[e.N]
		if u.Who[e.N] == "" && (why == speaker.WhyAmbiguous || why == speaker.WhyNone || why == speaker.WhyUnsupported || why == speaker.WhyQuoted) &&
			(u.Entity == "chats" || u.Entity == "recordings") {
			return speakerUnres
		}
	}
	return ""
}

// modelReason is why the model could not be called, as the hub said (model.ErrUnavailable's wrapped message).
func modelReason(err error) string {
	msg := strings.TrimPrefix(err.Error(), model.ErrUnavailable.Error())
	msg = strings.TrimSpace(strings.TrimPrefix(msg, ":"))
	if msg == "" {
		return "hub 没有给扩展用的模型"
	}
	return msg
}

// tokensOf is the estimated size of a unit's whole day, as the triage counts it (for a unit it did not admit).
func tokensOf(u *Unit) int {
	t := 0
	for _, l := range u.Lines {
		t += norm.Tokens(l.Speaker+": "+l.Body) + 4
	}
	return t
}

// tierOut rejects every item of a class a background unit gave: it gives none (TIER_NOT_ALLOWED), and returns nil.
func tierOut(c *Curator, done *store.Done, u *Unit, items []schema.Item, class string, run *store.Run) []schema.Item {
	for _, it := range items {
		c.reject(done, class, verify.TierNotAllowed, it.Claim, u.Day)
		run.Counts["rejected"]++
		run.Counts["rejected_tier"]++
	}
	return nil
}

// structuralPredicates are the relations a background unit may give: who is in what, who owns or reports to whom,
// what depends on or points at what. Decisions, commitments, assignments and blockers are not among them.
var structuralPredicates = []string{"owns", "member_of", "reports_to", "depends_on", "decides", "collaborates_with"}

// structural keeps the relations whose predicate is allowed and rejects the rest (TIER_NOT_ALLOWED).
func structural(c *Curator, done *store.Done, u *Unit, as []schema.Assertion, allowed []string, run *store.Run) []schema.Assertion {
	var out []schema.Assertion
	for _, a := range as {
		if slices.Contains(allowed, a.P) {
			out = append(out, a)
			continue
		}
		c.reject(done, "assertion", verify.TierNotAllowed, a.S+" "+a.P+" "+a.O, u.Day)
		run.Counts["rejected"]++
		run.Counts["rejected_tier"]++
	}
	return out
}

// ownLine says whether one of the cited lines is the owner's own words.
func ownLine(w *verify.Window, ev []store.Evidence) bool {
	for _, e := range ev {
		if voice.Own(w.All[e.N]) {
			return true
		}
	}
	return false
}

// Triage is what the rules say of every unit of a day (no model, nothing kept): for reports and offline reruns
// that compare the tiers. Units the rules leave to the model are given as triage.AI.
func (c *Curator) Triage(ctx context.Context, day string) ([]triage.Decision, error) {
	owner := c.ownerNames(ctx)
	units, err := c.unitsReadOnly(ctx, day)
	if err != nil {
		return nil, err
	}
	cfg := c.Config().triage()
	contacts, topics := c.contactSet(), c.topics(c.knownEntities(ctx))
	out := make([]triage.Decision, len(units))
	for i := range units {
		u := &units[i]
		out[i] = triage.Decide(triage.Chat{Entity: u.Entity, Meta: u.Meta, Lines: u.Lines, OwnerRecently: u.OwnerRecently,
			OwnerLast: u.OwnerLast, OwnerNames: owner, Who: u.Who, Contacts: contacts, Topics: topics}, cfg)
		out[i].Chat = u.Ref
		if out[i].Action == triage.Drop {
			out[i].Tokens = tokensOf(u)
		}
	}
	return out, nil
}

// dayRead tells whether the daily pass had model output for the day: a successful call, or a unit read before and
// reused.
func dayRead(metered *model.Metered, run *store.Run) bool {
	if metered != nil && metered.Calls > 0 {
		return true
	}
	return run.Counts["digested"]+run.Counts["digest_unchanged"]+run.Counts["digest_replayed"] > 0
}

// dailyInputWithLedger extends schema.DailyInput with an optional compact rule ledger digest
// so empty-ledger requests stay byte-identical while populated ledgers prevent rule fragmentation.
type dailyInputWithLedger struct {
	schema.DailyInput
	LedgerDigest string `json:"ledger_digest,omitempty"`
}

// dailyLedgerObsHint extracts optional ledger_ref / ledger_rel hints emitted by daily extraction models.
type dailyLedgerObsHint struct {
	Facet     string `json:"facet"`
	Type      string `json:"type"`
	Text      string `json:"text"`
	Choice    string `json:"choice"`
	LedgerRef string `json:"ledger_ref"`
	LedgerRel string `json:"ledger_rel"`
}

type dailyLedgerHints struct {
	Observations []dailyLedgerObsHint `json:"observations"`
}

func (c *Curator) loadLedger() *ledger.State {
	if c == nil || c.St == nil || c.St.Dir == "" {
		return ledger.NewState()
	}
	if raw, removed, ok := c.txf.stagedFile(filepath.Join(c.St.Dir, ledger.File)); ok && !removed {
		// The daily pass's own ledger, not yet written (daily_txn.go).
		ls, err := ledger.ParseState(raw)
		if err != nil {
			c.logf("ledger load (staged): %v", err)
			return ledger.NewState()
		}
		return ls
	}
	ls, err := ledger.LoadState(c.St.Dir)
	if err != nil {
		c.logf("ledger load: %v", err)
		return ledger.NewState()
	}
	return ls
}

// ledgerDigestCache memoizes the compact ledger digest across the digestRequest calls of a daily
// pass (and across passes in the long-lived serve). The cache key is the ledger-state.json
// (mtime, size): ledger.SaveState replaces the file atomically, so every ledger change changes the
// mtime (nanosecond resolution on the supported Linux/macOS filesystems) and usually the size too,
// and the next digest call reloads and re-parses. While the file is unchanged the cached digest is
// byte-identical to a fresh load + Digest, which keeps prefetch-built and sequential-built request
// keys identical. A stat/load failure is never cached, so a transient error retries on the next call.
type ledgerDigestCache struct {
	mu     sync.Mutex
	dir    string
	mod    time.Time
	size   int64
	digest string
	valid  bool
	// The digest of a daily pass's staged ledger, by the staging's generation.
	staged       bool
	stagedGen    uint64
	stagedDigest string
}

// ledgerDigest returns ledger.State.Digest(DefaultDigestMaxRules) for the current ledger file,
// memoized by file mtime+size (see ledgerDigestCache).
func (c *Curator) ledgerDigest() string {
	if c == nil || c.St == nil || c.St.Dir == "" {
		return ledger.NewState().Digest(ledger.DefaultDigestMaxRules)
	}
	lc := &c.ledgerDigestMemo
	lc.mu.Lock()
	defer lc.mu.Unlock()
	path := filepath.Join(c.St.Dir, ledger.File)
	if raw, removed, ok, gen := c.txf.stagedFileGen(path); ok {
		// The daily pass's own ledger, not yet written (daily_txn.go).
		if lc.staged && lc.stagedGen == gen {
			return lc.stagedDigest
		}
		ls := ledger.NewState()
		if !removed {
			if parsed, err := ledger.ParseState(raw); err == nil {
				ls = parsed
			} else {
				c.logf("ledger load (staged): %v", err)
			}
		}
		lc.staged, lc.stagedGen, lc.stagedDigest = true, gen, ls.Digest(ledger.DefaultDigestMaxRules)
		return lc.stagedDigest
	}
	fi, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// LoadState treats a missing file as an empty initialized state, whose digest is "".
			lc.dir, lc.mod, lc.size, lc.digest, lc.valid = c.St.Dir, time.Time{}, 0, "", true
			return ""
		}
		return c.loadLedger().Digest(ledger.DefaultDigestMaxRules)
	}
	if lc.valid && lc.dir == c.St.Dir && lc.mod.Equal(fi.ModTime()) && lc.size == fi.Size() {
		return lc.digest
	}
	ls, err := ledger.LoadState(c.St.Dir)
	if err != nil {
		c.logf("ledger load: %v", err)
		return ledger.NewState().Digest(ledger.DefaultDigestMaxRules)
	}
	d := ls.Digest(ledger.DefaultDigestMaxRules)
	lc.dir = c.St.Dir
	lc.mod = fi.ModTime()
	lc.size = fi.Size()
	lc.digest = d
	lc.valid = true
	return d
}

func (c *Curator) saveLedger(ls *ledger.State, dry bool) {
	if dry || c == nil || c.St == nil || c.St.Dir == "" || c.St.NoEvents || ls == nil {
		return
	}
	if c.St.TxnActive() {
		// Inside the daily pass's transaction: written with its commit, dropped with a stop before it.
		b, err := ledger.EncodeState(ls)
		if err != nil {
			c.logf("ledger save: %v", err)
			return
		}
		c.txf.put(txnFileOp{path: filepath.Join(c.St.Dir, ledger.File), data: b})
		return
	}
	if err := ledger.SaveState(c.St.Dir, ls); err != nil {
		c.logf("ledger save: %v", err)
	}
}

type entrySnap struct {
	exists  bool
	updated string
	evCount int
	count   int
}

func snapshotEntries(st *store.State) map[string]entrySnap {
	out := make(map[string]entrySnap, len(st.Entries))
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		out[id] = entrySnap{exists: true, updated: e.Updated, evCount: st.EntryEvidenceCount(e), count: e.Count}
	}
	return out
}

func collectTouchedEntries(st *store.State, prev map[string]entrySnap, u *Unit, k *known, obs []schema.Observation, lang string, touched map[string]bool) {
	for id, e := range st.Entries {
		if e == nil {
			continue
		}
		s := prev[id]
		if !s.exists || e.Updated != s.updated || st.EntryEvidenceCount(e) != s.evCount || e.Count != s.count {
			touched[id] = true
		}
	}
	// Also capture identical re-observations under a fixed test clock where Updated/Count/len(Evidence) stayed equal.
	for _, o := range obs {
		f := entry.Facet(strings.TrimSpace(o.Facet))
		if !f.Valid() || f == entry.World {
			continue
		}
		person := ""
		if f == entry.People {
			person = personOf(u, k, o.Person)
		}
		candidates := []string{strings.TrimSpace(o.Text)}
		if syn := textFromFields(f, o, lang); syn != "" && syn != candidates[0] {
			candidates = append(candidates, syn)
		}
		for _, txt := range candidates {
			if txt == "" {
				continue
			}
			id := EntryID(f, entry.Action, txt, person)
			if e := st.Entries[id]; e != nil && e.Live() && hasEvidenceAt(st, e, u.Ref, u.Day) {
				touched[id] = true
			}
		}
	}
}

func hasEvidenceAt(st *store.State, e *entry.Entry, ref, day string) bool {
	for _, ev := range st.EntryEvidence(e) {
		if ev.Ref == ref && (day == "" || ev.Day == day) {
			return true
		}
	}
	return false
}

func isDailyLedgerEligible(e *entry.Entry, hasRef bool) bool {
	if e == nil || !e.Live() || e.Deleted || entry.IsEphemeral(e) || entry.IsAdhocIncidentShell(e) || entry.IsAssistantReportingScript(e) {
		return false
	}
	// S6 assistant notes only backflow into the ledger via corroborated ledger.Map, never single daily sightings.
	if entry.IsAssistantNote(e.Origin) {
		return false
	}
	if hasRef {
		return true
	}
	if entry.IsGuardrailExempt(e) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(e.Type)) {
	case "guardrail", "boundary", "anti_misread", "cognitive_pattern", "communication_pattern":
		return true
	}
	// Allow all four behavioral facets (Interaction, Judgement, Workflow, Tools)
	// when classified as universal_contract or workflow_policy; env_procedure and ephemeral stay out.
	if entry.IsWorkMethodFacet(e.Facet) && e.Predicate == "" {
		mc := entry.ClassifyMemoryClassV06(e)
		return mc == entry.ClassUniversalContract || mc == entry.ClassWorkflowPolicy
	}
	return false
}

func matchLedgerHint(e *entry.Entry, obs []schema.Observation, hints []dailyLedgerObsHint, lang string) (ref, rel string) {
	if e == nil {
		return "", ""
	}
	eq := norm.Q(e.Text)
	cq := norm.Q(e.Choice)
	// Prefer typed schema.Observation.LedgerRef / LedgerRel fields (already synced with fixWording).
	for _, o := range obs {
		oref := strings.TrimSpace(o.LedgerRef)
		orel := ledger.NormalizeRel(o.LedgerRel)
		if oref == "" && orel == "" {
			continue
		}
		if of := strings.TrimSpace(o.Facet); of != "" && entry.Facet(of) != e.Facet {
			continue
		}
		if oq := norm.Q(o.Text); oq != "" && oq == eq {
			return oref, orel
		}
		if ocq := norm.Q(o.Choice); ocq != "" && (ocq == cq || ocq == eq) {
			return oref, orel
		}
		if sq := norm.Q(textFromFields(e.Facet, o, lang)); sq != "" && sq == eq {
			return oref, orel
		}
	}
	for i, h := range hints {
		href := strings.TrimSpace(h.LedgerRef)
		hrel := ledger.NormalizeRel(h.LedgerRel)
		if href == "" && hrel == "" {
			continue
		}
		if hf := strings.TrimSpace(h.Facet); hf != "" && entry.Facet(hf) != e.Facet {
			continue
		}
		if hq := norm.Q(h.Text); hq != "" && hq == eq {
			return href, hrel
		}
		if hcq := norm.Q(h.Choice); hcq != "" && (hcq == cq || hcq == eq) {
			return href, hrel
		}
		if i < len(obs) {
			if oq := norm.Q(obs[i].Text); oq != "" && oq == eq {
				return href, hrel
			}
			if sq := norm.Q(textFromFields(e.Facet, obs[i], lang)); sq != "" && sq == eq {
				return href, hrel
			}
		}
	}
	return "", ""
}

// recordLedgerObservations feeds newly observed/updated rule and guardrail entries into ledger-state.json,
// backfills e.LedgerRef, and enqueues any deterministic rule proposals (e.g. rule_promote_hard).
func (c *Curator) recordLedgerObservations(u *Unit, obs []schema.Observation, hints []dailyLedgerObsHint, touched map[string]bool, run *store.Run) {
	if len(touched) == 0 || c == nil || c.St == nil || c.St.S == nil {
		return
	}
	var ls *ledger.State
	changed := false
	lang := c.language()
	ids := make([]string, 0, len(touched))
	for id := range touched {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		e := c.St.S.Entries[id]
		href, hrel := matchLedgerHint(e, obs, hints, lang)
		if !isDailyLedgerEligible(e, href != "" || strings.TrimSpace(e.LedgerRef) != "") {
			continue
		}
		if ls == nil {
			ls = c.loadLedger()
			if run == nil || !run.DryRun {
				c.St.EnsureProvenanceCacheLocked()
				if lr := ledger.EnsureProvenanceCache(ls, c.St.S); !lr.Skipped {
					changed = true
				}
			}
		}
		if href != "" && e.LedgerRef == "" {
			e = c.mutateEntry(id)
			e.LedgerRef = href
		}
		// Unified three-path canonical event identity (L0_ID, day, ref) so daily, ledger.Map, and
		// S12b_ledger_map never double-count across out-of-order replays.
		uRef, uDay := "", ""
		if u != nil {
			uRef, uDay = u.Ref, u.Day
		}
		sightingID := ledger.CanonicalSightingID(e.ID, uDay, uRef)
		matchedEv, quote, matchedScope := ledger.SelectObservationEvidence(c.St.S, e, uRef, uDay)
		scopedUnit := strings.TrimSpace(uRef) != "" || strings.TrimSpace(uDay) != ""
		isViol := (!scopedUnit || matchedScope) &&
			entry.IsWorkMethodFacet(e.Facet) &&
			strings.EqualFold(e.Type, "correction") &&
			!entry.IsAssistantNote(e.Origin) &&
			!strings.EqualFold(strings.TrimSpace(matchedEv.Era), entry.EraHistory) &&
			!strings.EqualFold(strings.TrimSpace(string(matchedEv.Ch)), string(entry.ChannelASR)) &&
			strings.TrimSpace(matchedEv.Source) != entry.SrcRecording &&
			!strings.HasPrefix(strings.ToLower(strings.TrimSpace(matchedEv.Ref)), "recordings/") &&
			!matchedEv.SessionClass.IsUntrusted() &&
			!entry.IsNonOwnerOrUnverifiedSpeaker(matchedEv.Speaker) &&
			!matchedEv.Reported &&
			!isNonDirectCorrectionText("", quote)
		origin := ledger.OriginExtracted
		userConfirmed := entry.IsTrueUserOwned(e)
		switch {
		case e.Origin == entry.SelfReport || e.Origin == entry.FromOnboarding:
			origin = ledger.OriginUserAuthored
			userConfirmed = true
		case e.Origin == entry.Seed:
			if strings.EqualFold(strings.TrimSpace(e.TrustLevel), entry.SeedTrustHypothesis) {
				origin = ledger.OriginSeedHypothesis
				userConfirmed = false
			} else {
				origin = ledger.OriginSeedConfirmed
				userConfirmed = true
			}
		case entry.IsAssistantNote(e.Origin):
			origin = ledger.OriginCorroboratedClue
			userConfirmed = false
		}
		scope := "global"
		for _, sc := range e.Scopes {
			if sc.Kind == entry.ScopeGlobal {
				scope = "global"
				break
			}
			if sc.Kind != "" && strings.TrimSpace(sc.Name) != "" {
				scope = sc.Kind + ":" + strings.TrimSpace(sc.Name)
				break
			}
		}
		hintRef := matchedEv.Ref
		if hintRef == "" {
			hintRef = uRef
		}
		obsEv := ledger.ObservationEvent{
			EntryID:            sightingID,
			LedgerRef:          e.LedgerRef,
			Rel:                hrel,
			Kind:               ledger.RuleKindOfEntry(e),
			Scope:              scope,
			Text:               e.Shown(),
			Exception:          e.Exception,
			Day:                uDay,
			Scene:              uRef,
			Quote:              quote,
			Origin:             origin,
			Hard:               e.Pinned || (e.Seed != nil && e.Seed.Hard && origin == ledger.OriginSeedConfirmed),
			GuardrailExempt:    entry.IsGuardrailExempt(e),
			Categories:         e.Cats(),
			OriginSpace:        e.OriginSpace,
			IsViolation:        isViol,
			UserConfirmed:      userConfirmed,
			Source:             matchedEv.Source,
			EvidenceRef:        matchedEv.Ref,
			EvidenceDay:        matchedEv.Day,
			EvidenceUnmatched:  scopedUnit && !matchedScope,
			Speaker:            matchedEv.Speaker,
			Era:                matchedEv.Era,
			Ch:                 matchedEv.Ch,
			SessionClass:       matchedEv.SessionClass,
			Authority:          matchedEv.Authority,
			Role:               matchedEv.Role,
			Who:                matchedEv.Who,
			Reported:           matchedEv.Reported,
			SessionHint:        c.St.S.QuoteHint(hintRef),
			Workspace:          matchedEv.Workspace,
			Domain:             e.Domain,
			MemoryClassV06:     entry.ClassifyMemoryClassV06(e),
			PermissionPolarity: entry.ClassifyEntryPermissionPolarity(e, ""),
			IsAdhocShell:       entry.IsAdhocIncidentShell(e),
		}
		ledger.PopulateExplicitHardCue(c.St.S, e, &obsEv)
		ar := ledger.RecordWithStorePolicy(ls, c.St.S, obsEv, uDay, c.Config().LedgerPolicy())
		if ar.RuleID == "" || ar.Tombstoned {
			continue
		}
		if r := ls.Resolve(ar.RuleID); r != nil {
			ledger.HydrateFromEntry(r, c.St.S, e)
		}
		changed = true
		if e.LedgerRef != ar.RuleID || e.Clock != entry.ClockGuardrail {
			e = c.mutateEntry(id)
			e.LedgerRef = ar.RuleID
			e.Clock = entry.ClockGuardrail
			c.commitPatch(entry.EvObserve, e, ar.RuleID, "ledger_ref", run.ID, &entry.EventPatch{
				LedgerRef:   entry.StrPtr(ar.RuleID),
				Clock:       entry.ClockPtr(entry.ClockGuardrail),
				KeepUpdated: true,
			})
		}
		if run != nil && run.Counts != nil {
			run.Counts["ledger_recorded"]++
			if ar.Created {
				run.Counts["ledger_created"]++
			} else if ar.Matched {
				run.Counts["ledger_matched"]++
			}
		}
		for _, rp := range ar.Proposals {
			beforeProps := len(c.St.S.Proposals)
			if pid := c.proposeLedgerAction(rp, e); pid != "" && len(c.St.S.Proposals) > beforeProps && run != nil && run.Counts != nil {
				run.Counts["ledger_proposals"]++
			}
		}
	}
	if changed {
		c.saveLedger(ls, run != nil && run.DryRun)
	}
}

// ensureFinancePayloadCategory guarantees Payload-First CatFinance tagging on financial facts even when the model
// left it.Sensitive blank (undoing legacy observe.go PRIVATE_FINANCE stripping so K22.finance scene-gating applies).
func ensureFinancePayloadCategory(it schema.Item, sens []string) []string {
	if slices.Contains(sens, entry.CatFinance) {
		return sens
	}
	payload := entry.PayloadCategories(entry.World, it.Claim, it.Impact)
	if slices.Contains(payload, entry.CatFinance) || voice.Finance(it.Claim) || voice.Finance(it.Impact) {
		return append(slices.Clone(sens), entry.CatFinance)
	}
	return sens
}

// isFinanceTriagedMail reports whether u is a mail unit admitted through financial/billing/transactional triage
// (including the M4_finance_mail rule, never marketing, newsletter, or bulk-dropped mail), eligible for
// relaxed NOT_ABOUT_OWNER gating on CatFinance facts.
func isFinanceTriagedMail(st *store.State, u *Unit, d triage.Decision) bool {
	if u == nil || u.Meta.Kind != "mail" {
		return false
	}
	if d.Rule == triage.MBulk || d.Action == triage.Drop {
		return false
	}
	if d.Rule == triage.MFinance {
		return true
	}
	if st != nil {
		if tag := st.Triage[u.Ref]; tag != nil {
			cat := strings.ToLower(strings.TrimSpace(tag.Category))
			if cat == "marketing" || cat == "newsletter" || tag.Admit == "drop" {
				return false
			}
			if tag.Admit == "include" && isFinanceMailCategory(cat) {
				return true
			}
		}
	}
	if isFinanceMailRuleOrReason(d.Rule) || isFinanceMailRuleOrReason(d.Reason) {
		return true
	}
	for _, tag := range u.Meta.Tags {
		if isFinanceMailCategory(strings.ToLower(strings.TrimSpace(tag))) {
			return true
		}
	}
	return false
}

func isFinanceMailCategory(cat string) bool {
	switch cat {
	case "transactional", "finance", "financial", "billing", "bill", "statement", "invoice", "receipt", "财务", "账单":
		return true
	}
	return strings.Contains(cat, "finance") || strings.Contains(cat, "bill") || strings.Contains(cat, "transact")
}

func isFinanceMailRuleOrReason(s string) bool {
	l := strings.ToLower(strings.TrimSpace(s))
	if l == "" {
		return false
	}
	for _, kw := range []string{"finance", "billing", "bill", "transactional", "invoice", "statement", "财务", "账单", "银行"} {
		if strings.Contains(l, kw) {
			return true
		}
	}
	return false
}

// Recording version-upgrade tracking and old-entry retirement.

type recordingVersionInfo struct {
	SourceRev      string
	MinutesVersion int
}

type recordingDigestTrack struct {
	ref         string
	recID       string
	unit        Unit
	ver         recordingVersionInfo
	prior       []*entry.Entry
	observed    []*entry.Entry
	observedIDs map[string]bool
}

// isRecordingUnit reports whether u is a recording/transcript unit. The standard
// signals are the KB entity kind and the "recordings/" Ref (which unitCode maps to
// source S11); the adapter meta kind aliases ("recording" / "recordings") are also
// accepted so a recording unit with a non-standard Ref cannot bypass the
// recording no-correction guard in observe.go.
func isRecordingUnit(u *Unit) bool {
	if u == nil {
		return false
	}
	if u.Entity == "recordings" || strings.HasPrefix(u.Ref, "recordings/") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(u.Meta.Kind)) {
	case "recording", "recordings":
		return true
	}
	return speaker.IsAllDayRecording(speakerUnit(u))
}

func (c *Curator) beginRecordingDigest(ctx context.Context, recIdx **soleRecordingIndex, targetRefs map[string]struct{}, u *Unit, checkPause bool) (*recordingDigestTrack, error) {
	recID := strings.TrimPrefix(u.Ref, "recordings/")
	ver, verr := c.recordingVersion(ctx, u, recID)
	if verr != nil {
		return nil, verr
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	unit := *u
	if unit.Entity == "" {
		unit.Entity = "recordings"
	}
	if strings.TrimSpace(unit.CurrRev) == "" && ver.SourceRev != "" {
		unit.CurrRev = ver.SourceRev
	}
	if strings.TrimSpace(unit.Meta.SourceRev) == "" && ver.SourceRev != "" {
		unit.Meta.SourceRev = ver.SourceRev
	}
	if unit.Meta.MinutesVersion == 0 && ver.MinutesVersion > 0 {
		unit.Meta.MinutesVersion = ver.MinutesVersion
	}
	upgraded := unit.IsRecordingUpgrade() ||
		(unit.PrevRev != "" && ver.SourceRev != "" && unit.PrevRev != ver.SourceRev)
	dirty := c.St != nil && c.St.S != nil && c.St.S.DirtyRecordings[recID] != ""
	hasPriorDone := false
	if c.St != nil && c.St.S != nil {
		hasPriorDone, _ = c.St.DoneHasChat(u.Ref, "daily")
	}
	prior, err := c.soleRecordingCandidates(ctx, recIdx, targetRefs, checkPause, u.Ref, ver, upgraded || dirty, hasPriorDone)
	if err != nil {
		return nil, err
	}
	return &recordingDigestTrack{
		ref:         u.Ref,
		recID:       recID,
		unit:        unit,
		ver:         ver,
		prior:       prior,
		observedIDs: map[string]bool{},
	}, nil
}

func (c *Curator) recordingVersion(ctx context.Context, u *Unit, recID string) (recordingVersionInfo, error) {
	var ver recordingVersionInfo
	if u != nil {
		if s := strings.TrimSpace(u.CurrRev); s != "" {
			ver.SourceRev = s
		} else if s := strings.TrimSpace(u.Meta.SourceRev); s != "" {
			ver.SourceRev = s
		}
		if u.Meta.MinutesVersion > 0 {
			ver.MinutesVersion = u.Meta.MinutesVersion
		}
	}
	if (ver.SourceRev == "" || ver.MinutesVersion == 0) && c.Src != nil && recID != "" {
		if ctx == nil {
			ctx = context.Background()
		}
		detail, gerr := c.src(ctx).Get(ctx, "recordings", recID)
		if ctx.Err() != nil {
			return ver, ctx.Err()
		}
		if errors.Is(gerr, ErrDailyStage1ReadTimeout) {
			return ver, gerr
		}
		if gerr == nil {
			sig, mv := RecordingVersionSig(detail)
			if ver.MinutesVersion == 0 && mv > 0 {
				ver.MinutesVersion = mv
			}
			if ver.SourceRev == "" {
				if sig != "" {
					ver.SourceRev = sig
				} else if meta := kbsrc.DecodeMeta(detail); strings.TrimSpace(meta.SourceRev) != "" {
					ver.SourceRev = strings.TrimSpace(meta.SourceRev)
				}
			}
		}
	}
	if ver.SourceRev == "" && c.St != nil && c.St.S != nil {
		if cur := strings.TrimSpace(c.St.S.Cursors[RecordingCursorKey(recID)]); cur != "" {
			ver.SourceRev = cur
		}
	}
	if ver.MinutesVersion == 0 && ver.SourceRev != "" {
		ver.MinutesVersion = parseMinutesVersionFromRev(ver.SourceRev)
	}
	return ver, nil
}

func parseMinutesVersionFromRev(rev string) int {
	parts := strings.Split(strings.TrimSpace(rev), "|")
	if len(parts) < 2 {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

type soleRecIndexedEntry struct {
	id     string
	isCold bool
	ev     []entry.Evidence
}

// soleRecordingIndex maps a single-source recording ref to pre-existing live
// world/people Candidate entries backed solely by that ref. Built lazily at
// most once per daily pass so recording units never trigger O(recordings) cold
// scans.
type soleRecordingIndex struct {
	byRef map[string][]soleRecIndexedEntry
}

func soleRecordingEvidenceRef(e *entry.Entry, evList []entry.Evidence) (string, bool) {
	if e == nil || e.Deleted || e.Status != entry.Candidate {
		return "", false
	}
	if e.Facet != entry.World && e.Facet != entry.People {
		return "", false
	}
	if entry.IsTrueUserOwned(e) || e.Pinned || e.Origin == entry.Seed || len(evList) == 0 {
		return "", false
	}
	ref := evList[0].Ref
	if ref == "" {
		return "", false
	}
	for _, ev := range evList[1:] {
		if ev.Ref != ref {
			return "", false
		}
	}
	return ref, true
}

func soleRecordingEvidenceMatches(evList []entry.Evidence, recRef string, ver recordingVersionInfo, dirty, hasPriorDone bool) bool {
	if len(evList) == 0 {
		return false
	}
	for _, ev := range evList {
		if ev.Ref != recRef {
			return false
		}
		switch {
		case ver.MinutesVersion > 0:
			if ev.MinutesVersion > ver.MinutesVersion {
				return false
			} else if ev.MinutesVersion == ver.MinutesVersion &&
				(ver.SourceRev == "" || ev.SourceRev == "" || ev.SourceRev == ver.SourceRev) {
				return false
			}
		case ver.SourceRev != "":
			if ev.SourceRev == ver.SourceRev {
				return false
			}
		case dirty || hasPriorDone:
			// Recording flagged dirty or previously digested with different content.
		default:
			return false
		}
	}
	return true
}

func (c *Curator) buildSoleRecordingIndex(ctx context.Context, checkPause bool, targetRefs map[string]struct{}) (*soleRecordingIndex, error) {
	if err := c.dailyLoopCheckNow(ctx, checkPause); err != nil {
		return nil, err
	}
	idx := &soleRecordingIndex{byRef: map[string][]soleRecIndexedEntry{}}
	if len(targetRefs) == 0 {
		return idx, nil
	}
	steps := 0
	if c.St.HasColdTier() && !c.St.ColdLoaded() {
		if err := c.St.S.StreamColdEntries(true, func(e *entry.Entry) error {
			if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
				return err
			}
			if e == nil || e.Deleted || e.Status != entry.Candidate || (e.Facet != entry.World && e.Facet != entry.People) {
				return nil
			}
			evList := c.St.S.EntryEvidence(e)
			if ref, ok := soleRecordingEvidenceRef(e, evList); ok {
				if _, want := targetRefs[ref]; want {
					idx.byRef[ref] = append(idx.byRef[ref], soleRecIndexedEntry{id: e.ID, isCold: true, ev: evList})
				}
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	for _, id := range sortedKeys(c.St.S.Entries) {
		if err := c.dailyLoopStep(ctx, checkPause, &steps); err != nil {
			return nil, err
		}
		e := c.St.S.Entries[id]
		if e == nil || e.Deleted || e.Status != entry.Candidate || (e.Facet != entry.World && e.Facet != entry.People) {
			continue
		}
		evList := c.St.S.EntryEvidence(e)
		if ref, ok := soleRecordingEvidenceRef(e, evList); ok {
			if _, want := targetRefs[ref]; want {
				idx.byRef[ref] = append(idx.byRef[ref], soleRecIndexedEntry{id: e.ID, isCold: false})
			}
		}
	}
	for ref := range idx.byRef {
		slices.SortFunc(idx.byRef[ref], func(a, b soleRecIndexedEntry) int {
			return strings.Compare(a.id, b.id)
		})
	}
	return idx, c.dailyLoopCheckNow(ctx, checkPause)
}

// soleRecordingCandidates returns pre-existing live world/people Candidate entries backed solely by older versions
// of recRef. Multi-source, Stable, Pinned, Seed, or user-owned entries are never eligible for auto-retirement.
func (c *Curator) soleRecordingCandidates(ctx context.Context, idxPtr **soleRecordingIndex, targetRefs map[string]struct{}, checkPause bool, recRef string, ver recordingVersionInfo, dirty, hasPriorDone bool) ([]*entry.Entry, error) {
	if c == nil || c.St == nil || c.St.S == nil {
		return nil, nil
	}
	// Early gate: when there is no version signal and neither dirty nor prior Done,
	// the matcher can never match any entry, so avoid scanning altogether.
	if ver.MinutesVersion == 0 && ver.SourceRev == "" && !dirty && !hasPriorDone {
		return nil, nil
	}
	var idx *soleRecordingIndex
	if idxPtr != nil {
		idx = *idxPtr
	}
	if idx == nil {
		refs := targetRefs
		if len(refs) == 0 {
			refs = map[string]struct{}{recRef: {}}
		}
		var err error
		idx, err = c.buildSoleRecordingIndex(ctx, checkPause, refs)
		if err != nil {
			return nil, err
		}
		if idxPtr != nil {
			*idxPtr = idx
		}
	}
	items := idx.byRef[recRef]
	if len(items) == 0 {
		return nil, nil
	}
	var coldHits map[string]bool
	for _, it := range items {
		if it.isCold && c.St.S.Entries[it.id] == nil && soleRecordingEvidenceMatches(it.ev, recRef, ver, dirty, hasPriorDone) {
			if coldHits == nil {
				coldHits = map[string]bool{}
			}
			coldHits[it.id] = true
		}
	}
	if len(coldHits) > 0 {
		_, _ = c.St.FaultInBatch(coldHits)
	}
	var out []*entry.Entry
	seen := make(map[string]struct{}, len(items))
	for _, it := range items {
		if _, dup := seen[it.id]; dup {
			continue
		}
		seen[it.id] = struct{}{}
		e := c.St.S.Entries[it.id]
		if e == nil {
			continue
		}
		evList := c.St.S.EntryEvidence(e)
		if ref, ok := soleRecordingEvidenceRef(e, evList); ok && ref == recRef &&
			soleRecordingEvidenceMatches(evList, recRef, ver, dirty, hasPriorDone) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (c *Curator) stampAndTrackRecordingEntries(tr *recordingDigestTrack, touched map[string]bool, runID string) {
	if tr == nil || len(touched) == 0 || c == nil || c.St == nil || c.St.S == nil {
		return
	}
	ids := make([]string, 0, len(touched))
	for id := range touched {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		e := c.St.S.Entries[id]
		if e == nil || e.Deleted {
			continue
		}
		fromRec := false
		needStamp := false
		for _, ev := range c.St.S.EntryEvidence(e) {
			if ev.Ref != tr.ref {
				continue
			}
			fromRec = true
			if (tr.ver.SourceRev != "" && ev.SourceRev != tr.ver.SourceRev) ||
				(tr.ver.MinutesVersion > 0 && ev.MinutesVersion != tr.ver.MinutesVersion) {
				needStamp = true
			}
		}
		if !fromRec {
			continue
		}
		if needStamp {
			e = c.mutateEntry(id)
			for i := range e.Evidence {
				if e.Evidence[i].Ref != tr.ref {
					continue
				}
				if tr.ver.SourceRev != "" && e.Evidence[i].SourceRev != tr.ver.SourceRev {
					e.Evidence[i].SourceRev = tr.ver.SourceRev
				}
				if tr.ver.MinutesVersion > 0 && e.Evidence[i].MinutesVersion != tr.ver.MinutesVersion {
					e.Evidence[i].MinutesVersion = tr.ver.MinutesVersion
				}
			}
			now := c.stamp()
			e.Updated = now
			c.commitPatchAt(entry.EvObserve, e, "", "recording version stamp", runID, now, &entry.EventPatch{
				EvSet: slices.Clone(e.Evidence),
			})
		}
		if !tr.observedIDs[e.ID] {
			tr.observedIDs[e.ID] = true
			tr.observed = append(tr.observed, e)
		}
	}
}

func (c *Curator) finishRecordingDigest(tr *recordingDigestTrack, day string, run *store.Run, dry bool) {
	c.finishRecordingDigestWithDirtySnap(tr, day, run, dry, store.DirtyRecordingsSnapshot{})
}

func (c *Curator) finishRecordingDigestWithDirtySnap(tr *recordingDigestTrack, day string, run *store.Run, dry bool, dirtySnap store.DirtyRecordingsSnapshot) {
	c.finishRecordingDigestWithDirtySnapAndBaseline(tr, day, run, dry, dirtySnap, nil)
}

func (c *Curator) finishRecordingDigestWithDirtySnapAndBaseline(tr *recordingDigestTrack, day string, run *store.Run, dry bool, dirtySnap store.DirtyRecordingsSnapshot, base *store.DirtyRecordingsBaseline) {
	if tr == nil || c == nil || c.St == nil || c.St.S == nil {
		return
	}
	for _, old := range tr.prior {
		if old == nil || old.Deleted || old.Status != entry.Candidate {
			continue
		}
		if isCoveredByRecordingEntries(old, tr.observed, tr.observedIDs) {
			continue
		}
		old = c.mutateEntryPtr(old)
		now := c.stamp()
		old.Status = entry.Retired
		old.StatusAt = day
		if old.ValidTo == "" {
			old.ValidTo = day
		}
		old.Updated = now
		detail := "recording upgraded"
		switch {
		case tr.ver.MinutesVersion > 0:
			detail = fmt.Sprintf("recording upgraded to minutes_version=%d", tr.ver.MinutesVersion)
		case tr.ver.SourceRev != "":
			detail = "recording upgraded to source_rev=" + tr.ver.SourceRev
		}
		runID := ""
		if run != nil {
			runID = run.ID
		}
		c.commitPatchAt(entry.EvInvalid, old, "", detail, runID, now, &entry.EventPatch{
			Status:   entry.StatusPtr(entry.Retired),
			StatusAt: entry.StrPtr(day),
			ValidTo:  entry.StrPtr(old.ValidTo),
		})
		if old.Parent != "" {
			if parent := c.St.S.Entries[old.Parent]; parent != nil && !parent.Deleted {
				parent = c.mutateEntry(old.Parent)
				recount(c.St.S, parent)
				c.commitPatch(entry.EvObserve, parent, old.ID, "member retired on recording upgrade", runID, &entry.EventPatch{
					Recount:     true,
					KeepUpdated: true,
				})
			}
		}
		if run != nil && run.Counts != nil {
			run.Counts["recording_old_entries_retired"]++
		}
	}
	if !dry {
		c.commitRecordingUnitGuardedWithBaseline(tr.unit, dirtySnap, base, run)
	}
}

func recordingIDOfUnit(u *Unit) string {
	if u == nil {
		return ""
	}
	if id := strings.TrimSpace(strings.TrimPrefix(u.Ref, "recordings/")); id != "" && id != u.Ref {
		return id
	}
	return strings.TrimSpace(u.Meta.ID)
}

func (c *Curator) commitRecordingUnitGuarded(u Unit, dirtySnap store.DirtyRecordingsSnapshot) {
	c.commitRecordingUnitGuardedWithBaseline(u, dirtySnap, nil, nil)
}

func (c *Curator) commitRecordingUnitGuardedWithBaseline(u Unit, dirtySnap store.DirtyRecordingsSnapshot, base *store.DirtyRecordingsBaseline, run *store.Run) {
	if c == nil || c.St == nil || c.St.S == nil || u.Entity != "recordings" {
		return
	}
	id := recordingIDOfUnit(&u)
	if id == "" {
		return
	}
	if base != nil && c.St.RecordingDirtyChangedSinceBaselineLocked(id, *base) {
		if run != nil && run.Counts != nil {
			run.Counts["recording_dirty_preserved_concurrent"]++
		}
		return
	}
	rev := firstNonEmpty(strings.TrimSpace(u.CurrRev), strings.TrimSpace(u.Meta.SourceRev))
	if rev != "" {
		if c.St.S.Cursors == nil {
			c.St.S.Cursors = map[string]string{}
		}
		c.St.S.Cursors[RecordingCursorKey(id)] = rev
	}
	_, _ = c.St.ClearDirtyRecordingsLocked([]string{id}, dirtySnap)
}

func (c *Curator) applyRecordingDirtyResolutionsLocked(resolutions []recordingDirtyResolution, dirtySnap store.DirtyRecordingsSnapshot, run *store.Run) {
	c.applyRecordingDirtyResolutionsLockedWithBaseline(resolutions, dirtySnap, nil, run)
}

func (c *Curator) applyRecordingDirtyResolutionsLockedWithBaseline(resolutions []recordingDirtyResolution, dirtySnap store.DirtyRecordingsSnapshot, base *store.DirtyRecordingsBaseline, run *store.Run) {
	if c == nil || c.St == nil || c.St.S == nil || len(resolutions) == 0 {
		return
	}
	for _, res := range resolutions {
		id := strings.TrimSpace(res.id)
		if id == "" {
			continue
		}
		if base != nil && c.St.RecordingDirtyChangedSinceBaselineLocked(id, *base) {
			if run != nil && run.Counts != nil {
				run.Counts["recording_dirty_preserved_concurrent"]++
			}
			continue
		}
		if res.clearDirty {
			cleared, preserved := c.St.ClearDirtyRecordingsLocked([]string{id}, dirtySnap)
			if len(preserved) > 0 {
				if run != nil && run.Counts != nil {
					run.Counts["recording_dirty_preserved_concurrent"]++
				}
				continue
			}
			if len(cleared) > 0 && run != nil && run.Counts != nil {
				run.Counts["recording_dirty_cleared"]++
				if res.reason != "" {
					run.Counts["recording_dirty_cleared:"+res.reason]++
				}
			}
		} else if c.St.RecordingDirtyChangedSinceLocked(id, dirtySnap) {
			if run != nil && run.Counts != nil {
				run.Counts["recording_dirty_preserved_concurrent"]++
			}
			continue
		}
		if cur := strings.TrimSpace(res.cursor); cur != "" {
			if c.St.S.Cursors == nil {
				c.St.S.Cursors = map[string]string{}
			}
			c.St.S.Cursors[RecordingCursorKey(id)] = cur
		}
	}
}

// RecordingKindBucket classifies a recording unit's meta.kind into "meeting",
// "day" (all-day ambient/wearable recording), or fallback "other". Meetings always
// take precedence over wearable/source markers, matching the external-work gate.
func recordingKindBucket(u *Unit) string {
	if u == nil || !isRecordingUnit(u) {
		return ""
	}
	if isMeetingRecordingKind(u.Meta.Kind) {
		return "meeting"
	}
	if speaker.IsAllDayRecording(speakerUnit(u)) {
		return "day"
	}
	return "other"
}

var recordingKindOrder = []string{"day", "meeting", "other"}

func orderedRecordingKinds(stats map[string]*store.RecordingKindStats) []string {
	if len(stats) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(stats))
	out := make([]string, 0, len(stats))
	for _, k := range recordingKindOrder {
		if stats[k] != nil {
			out = append(out, k)
			seen[k] = true
		}
	}
	var extra []string
	for k, v := range stats {
		if v != nil && !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	return append(out, extra...)
}

func recordingKindStatsFor(run *store.Run, u *Unit) (*store.RecordingKindStats, string) {
	if run == nil {
		return nil, ""
	}
	kind := recordingKindBucket(u)
	if kind == "" {
		return nil, ""
	}
	if run.RecordingByKind == nil {
		run.RecordingByKind = map[string]*store.RecordingKindStats{}
	}
	st := run.RecordingByKind[kind]
	if st == nil {
		st = &store.RecordingKindStats{}
		run.RecordingByKind[kind] = st
	}
	return st, kind
}

func recordRecordingIngestOutcome(run *store.Run, u *Unit, passedDelta, flaggedDelta int, addedRejs []store.Rejection) {
	if run == nil || (passedDelta <= 0 && flaggedDelta <= 0 && len(addedRejs) == 0) {
		return
	}
	st, recKind := recordingKindStatsFor(run, u)
	if st == nil {
		return
	}
	if passedDelta > 0 {
		st.Passed += passedDelta
		if run.Counts != nil {
			run.Counts["recording_passed:"+recKind] += passedDelta
		}
	}
	if flaggedDelta > 0 {
		st.Flagged += flaggedDelta
		if run.Counts != nil {
			run.Counts["recording_flagged:"+recKind] += flaggedDelta
		}
	}
	for _, r := range addedRejs {
		// Non-fatal schema conformance warnings ("answer_shape") and summary-point drops
		// do not increment run.Counts["rejected"] / run.Counts["obs_rejected"]; exclude
		// them so per-kind rejection totals stay aligned with content gate outcomes.
		if r.Class == "answer_shape" || r.Class == "summary" {
			continue
		}
		st.Rejected++
		if run.Counts != nil {
			run.Counts["recording_rejected:"+recKind]++
		}
		if code := strings.TrimSpace(r.Code); code != "" {
			if st.RejectByCode == nil {
				st.RejectByCode = map[string]int{}
			}
			st.RejectByCode[code]++
			if run.Counts != nil {
				run.Counts["recording_rejected:"+recKind+":"+code]++
			}
		}
	}
}

// FormatRecordingKindStats renders a compact, content-free summary of per-kind
// recording metrics in deterministic order ("day", "meeting", "other") for logs
// and the daily-status CLI.
func FormatRecordingKindStats(stats map[string]*store.RecordingKindStats) string {
	kinds := orderedRecordingKinds(stats)
	if len(kinds) == 0 {
		return ""
	}
	parts := make([]string, 0, len(kinds))
	for _, k := range kinds {
		st := stats[k]
		if st == nil {
			continue
		}
		nao := 0
		if st.RejectByCode != nil {
			nao = st.RejectByCode[verify.NotAboutOwner]
		}
		parts = append(parts, fmt.Sprintf("%s(scanned=%d admitted=%d digested=%d passed=%d flagged=%d rejected=%d not_about_owner=%d)",
			k, st.Scanned, st.Admitted, st.Digested, st.Passed, st.Flagged, st.Rejected, nao))
	}
	return strings.Join(parts, " ")
}

func isCoveredByRecordingEntries(old *entry.Entry, observed []*entry.Entry, observedIDs map[string]bool) bool {
	if observedIDs[old.ID] {
		return true
	}
	oq := norm.Q(old.Text)
	for _, nw := range observed {
		if nw == nil || nw.Facet != old.Facet || nw.Person != old.Person {
			continue
		}
		if oq != "" && norm.Q(nw.Text) == oq {
			return true
		}
		if norm.Jaccard(nw.Text, old.Text) >= 0.70 {
			return true
		}
	}
	return false
}
