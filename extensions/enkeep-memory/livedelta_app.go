package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ensureLiveDeltaHooks binds the host app's cache-invalidation and ledger/portrait tombstone
// synchronization hooks onto a.c exactly once (safe under -race even in tests that skip a.init).
func (a *app) ensureLiveDeltaHooks() {
	if a == nil || a.c == nil {
		return
	}
	a.deltaHooksOnce.Do(func() {
		a.c.SetLiveDeltaHooks(
			func() { a.invalidateMemoryCaches("delta") },
			a.onLiveDeltaTombstoneLocked,
			a.onLiveDeltaRestoreLocked,
		)
	})
}

// onLiveDeltaTombstoneLocked runs inside curate.drainLiveDeltaLocked while holding c.runMu and c.St.Lock().
// It propagates a LiveDelta mark_wrong event into shared lineage tombstones across ledger and portrait.
func (a *app) onLiveDeltaTombstoneLocked(ev store.LiveDeltaEvent) {
	if a == nil || a.c == nil || a.c.St == nil {
		return
	}
	by := strings.TrimSpace(ev.MarkedBy)
	if by == "" {
		by = "assistant"
	}
	at := strings.TrimSpace(ev.At)
	if at == "" {
		at = time.Now().UTC().Format(time.RFC3339)
	}
	day := strings.TrimSpace(ev.Day)
	if day == "" {
		day = a.localDay()
	}

	// Enrich lineage from live primary state, ledger, and portrait where available.
	ledgerRef := strings.TrimSpace(ev.LedgerRef)
	textFP := strings.TrimSpace(ev.TextFingerprint)
	var evIDs []string
	addEv := func(raw string) {
		if id := stripMemoryIDPrefix(raw); id != "" && !slices.Contains(evIDs, id) {
			evIDs = append(evIDs, id)
		}
	}
	for _, id := range ev.EvidenceIDs {
		addEv(id)
	}
	var allTargets []string
	for _, raw := range ev.TargetIDs {
		id := stripMemoryIDPrefix(raw)
		if id == "" {
			continue
		}
		allTargets = append(allTargets, id)
		if e := a.c.St.S.Entries[id]; e != nil {
			addEv(e.ID)
			for _, mid := range e.Members {
				addEv(mid)
			}
			if ledgerRef == "" && strings.TrimSpace(e.LedgerRef) != "" {
				ledgerRef = strings.TrimSpace(e.LedgerRef)
			}
			if textFP == "" && strings.TrimSpace(e.Text) != "" {
				textFP = strings.TrimSpace(e.Text)
			}
		} else if isLedgerRuleIDStr(id) {
			if ledgerRef == "" {
				ledgerRef = id
			}
		} else if !strings.HasPrefix(id, "pt-") {
			addEv(id)
		}
	}
	if len(allTargets) > 0 {
		// Resolve ledger/portrait targets so marking a rule or portrait claim ID also retires its counterpart.
		if h := a.ensureLedger(); h != nil {
			_ = h.Reload()
		}
		if ls := a.ledgerSnapshot(); ls != nil {
			for _, id := range allTargets {
				if r := ls.Resolve(id); r != nil {
					if ledgerRef == "" {
						ledgerRef = r.ID
					}
					for _, eid := range r.BaseEvidenceIDs() {
						addEv(eid)
						if e := a.c.St.S.Entries[eid]; e != nil && strings.TrimSpace(e.LedgerRef) == r.ID {
							_, _ = a.c.MarkWrongBy(eid, by, ev.Reason)
						}
					}
					if textFP == "" {
						textFP = strings.TrimSpace(r.Text)
					}
				}
			}
		}
		var pt *portrait.Portrait
		if loaded, err := portrait.LoadExisting(a.c.St.Dir); err == nil && loaded != nil {
			pt = loaded
		} else {
			pt = a.portraitLoadedSnapshot()
		}
		if pt != nil {
			for _, id := range allTargets {
				if cl, ok := pt.FindClaim(id); ok {
					if ledgerRef == "" {
						ledgerRef = portrait.ClaimLedgerRef(cl)
					}
					for _, eid := range portrait.ClaimBaseEvidenceIDs(cl) {
						addEv(eid)
					}
					if textFP == "" {
						textFP = strings.TrimSpace(cl.Shown())
					}
				}
			}
		}
	}
	evIDs = entry.NormalizeLineageIDs(evIDs)
	if ledgerRef == "" && len(evIDs) == 0 && textFP == "" {
		return
	}
	// Inside a daily pass's transaction the ledger change joins the pass's staged ledger: written straight to the
	// disk, it would be replaced by that staged copy at the pass's commit, which then truncates this event.
	if staged, err := a.c.UpdateStagedLedgerLocked(func(ls *ledger.State) (bool, error) {
		ls.RetireByLineage(ledgerRef, evIDs, textFP, by, ledgerDay(day), ev.Reason)
		return true, nil
	}); staged {
		if err != nil {
			a.logf("enkeep-memory: stage ledger rejection: %v", err)
		}
		a.invalidateLocalMemoryCaches()
	} else {
		a.syncLedgerRejection(ledgerRef, evIDs, textFP, by, day, ev.Reason, "")
	}
	a.syncPortraitRejectionLocked(ledgerRef, evIDs, textFP, by, at, ev.Reason)
}

// ledgerDay is the day part of at, the way syncLedgerRejection records it.
func ledgerDay(at string) string {
	day := strings.TrimSpace(at)
	if len(day) >= 10 {
		day = day[:10]
	}
	return day
}

// onLiveDeltaRestoreLocked runs inside curate.drainLiveDeltaLocked while holding c.runMu and c.St.Lock().
// It symmetrically removes matching shared lineage tombstones from ledger and portrait.
func (a *app) onLiveDeltaRestoreLocked(ev store.LiveDeltaEvent) {
	if a == nil || a.c == nil || a.c.St == nil {
		return
	}
	ledgerRef := strings.TrimSpace(ev.LedgerRef)
	textFP := strings.TrimSpace(ev.TextFingerprint)
	var evIDs []string
	addEv := func(raw string) {
		if id := stripMemoryIDPrefix(raw); id != "" && !slices.Contains(evIDs, id) {
			evIDs = append(evIDs, id)
		}
	}
	for _, id := range ev.EvidenceIDs {
		addEv(id)
	}
	for _, raw := range ev.TargetIDs {
		id := stripMemoryIDPrefix(raw)
		if id == "" {
			continue
		}
		if e := a.c.St.S.Entries[id]; e != nil {
			addEv(e.ID)
			for _, mid := range e.Members {
				addEv(mid)
			}
			if ledgerRef == "" && strings.TrimSpace(e.LedgerRef) != "" {
				ledgerRef = strings.TrimSpace(e.LedgerRef)
			}
			if textFP == "" && strings.TrimSpace(e.Text) != "" {
				textFP = strings.TrimSpace(e.Text)
			}
		} else if isLedgerRuleIDStr(id) {
			if ledgerRef == "" {
				ledgerRef = id
			}
		} else if !strings.HasPrefix(id, "pt-") {
			addEv(id)
		}
	}
	evIDs = entry.NormalizeLineageIDs(evIDs)
	if ledgerRef == "" && len(evIDs) == 0 && textFP == "" {
		return
	}
	removeTombstone := func(ls *ledger.State) (bool, error) {
		return ls.RemoveLineageTombstone(ledgerRef, evIDs) > 0, nil
	}
	if staged, err := a.c.UpdateStagedLedgerLocked(removeTombstone); staged {
		if err != nil {
			a.logf("enkeep-memory: stage ledger restore: %v", err)
		}
	} else if h := a.ensureLedger(); h != nil {
		_ = h.Reload()
		_ = h.Update(removeTombstone)
	}
	_ = a.mutatePortraitLocked(func(_ *store.State, pt *portrait.Portrait, _ string) (bool, error) {
		return pt.RemoveLineageTombstone(ledgerRef, evIDs, textFP) > 0, nil
	})
	// Runs inside the primary drain transaction: drop local projections only. The outer caller notifies after
	// state.json has been saved and published successfully.
	a.invalidateLocalMemoryCaches()
}

// buildLiveDeltaTombstoneEvents resolves target lineages strictly lock-free (never acquiring c.runMu or c.St.Lock())
// from the published snapshot (when present), ledger snapshot, and portrait snapshot, returning one LiveDeltaEvent
// per unique ID plus any IDs absent from the last published snapshot.
func (a *app) buildLiveDeltaTombstoneEvents(kind store.LiveDeltaKind, ids []string, markedBy, reason, fallbackText string) (evs []store.LiveDeltaEvent, unknown []string) {
	now := time.Now().UTC().Format(time.RFC3339)
	day := ""
	if a.c != nil {
		day = a.localDay()
	}
	var eff *store.State
	hasSnap := false
	if a.c != nil && a.c.Live != nil {
		if snap := a.c.Live.Snapshot(); snap != nil && snap.State != nil {
			hasSnap = true
			eff, _, _ = a.c.EffectiveState(snap.State)
		}
	}
	ls := a.ledgerSnapshot()
	pt := a.portraitLoadedSnapshot()

	seen := map[string]bool{}
	for _, rawID := range ids {
		id := stripMemoryIDPrefix(rawID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true

		var (
			ledgerRef string
			evIDs     []string
			textFP    string
			found     bool
		)
		addEv := func(s string) {
			if s = stripMemoryIDPrefix(s); s != "" && !slices.Contains(evIDs, s) {
				evIDs = append(evIDs, s)
			}
		}
		if eff != nil {
			if e := eff.Entries[id]; e != nil {
				found = true
				addEv(e.ID)
				for _, mid := range e.Members {
					addEv(mid)
				}
				ledgerRef = strings.TrimSpace(e.LedgerRef)
				textFP = strings.TrimSpace(e.Text)
			}
		}
		if ls != nil {
			if r := ls.Resolve(id); r != nil {
				found = true
				if ledgerRef == "" {
					ledgerRef = r.ID
				}
				for _, eid := range r.BaseEvidenceIDs() {
					addEv(eid)
				}
				if textFP == "" {
					textFP = strings.TrimSpace(r.Text)
				}
			}
		}
		if pt != nil {
			if cl, ok := pt.FindClaim(id); ok {
				found = true
				if ledgerRef == "" {
					ledgerRef = portrait.ClaimLedgerRef(cl)
				}
				for _, eid := range portrait.ClaimBaseEvidenceIDs(cl) {
					addEv(eid)
				}
				if textFP == "" {
					textFP = strings.TrimSpace(cl.Shown())
				}
			}
		}
		if !found {
			if hasSnap {
				unknown = append(unknown, id)
			}
			if isLedgerRuleIDStr(id) {
				ledgerRef = id
			} else if !strings.HasPrefix(id, "pt-") {
				addEv(id)
			}
		}
		if textFP == "" && strings.TrimSpace(fallbackText) != "" {
			textFP = strings.TrimSpace(fallbackText)
		}
		evs = append(evs, store.LiveDeltaEvent{
			Kind:            kind,
			At:              now,
			Day:             day,
			TargetIDs:       []string{id},
			LedgerRef:       ledgerRef,
			EvidenceIDs:     entry.NormalizeLineageIDs(evIDs),
			TextFingerprint: textFP,
			MarkedBy:        markedBy,
			Reason:          strings.TrimSpace(reason),
		})
	}
	if len(evs) == 0 && strings.TrimSpace(fallbackText) != "" {
		evs = append(evs, store.LiveDeltaEvent{
			Kind:            kind,
			At:              now,
			Day:             day,
			TextFingerprint: strings.TrimSpace(fallbackText),
			MarkedBy:        markedBy,
			Reason:          strings.TrimSpace(reason),
		})
	}
	return evs, unknown
}

// scheduleLiveDeltaDrain starts a singleflight background worker that drains live-delta.jsonl into primary
// state as soon as c.runMu and c.St.Lock() become free (without ever blocking the caller or deadlocking Close()).
func (a *app) scheduleLiveDeltaDrain() {
	if a == nil || a.c == nil || a.c.St == nil || a.readOnly {
		return
	}
	a.ensureLiveDeltaHooks()
	a.deltaDrainMu.Lock()
	if a.deltaDrainClosed || a.deltaDrainPaused || a.deltaDrainActive || a.isDraining() {
		a.deltaDrainMu.Unlock()
		return
	}
	if a.deltaCloseCh == nil {
		a.deltaCloseCh = make(chan struct{})
	}
	if a.deltaPauseCh == nil {
		a.deltaPauseCh = make(chan struct{})
	}
	closeCh := a.deltaCloseCh
	pauseCh := a.deltaPauseCh
	a.deltaDrainActive = true
	a.deltaDrainWG.Add(1)
	a.drain.activeDelta.Add(1)
	a.deltaDrainMu.Unlock()
	go a.runLiveDeltaDrainWorker(closeCh, pauseCh)
}

// pauseLiveDeltaForDrain temporarily suspends LiveDelta background draining without closing
// deltaCloseCh so action="resume" can seamlessly restart draining pending events.
func (a *app) pauseLiveDeltaForDrain() {
	if a == nil {
		return
	}
	a.deltaDrainMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.deltaDrainMu.Unlock()
		return
	}
	a.deltaDrainPaused = true
	if a.deltaPauseCh != nil {
		close(a.deltaPauseCh)
		a.deltaPauseCh = nil
	}
	a.deltaDrainMu.Unlock()
}

// resumeLiveDeltaAfterDrain clears the temporary drain pause and kicks draining for any pending events.
func (a *app) resumeLiveDeltaAfterDrain() {
	if a == nil || a.readOnly {
		return
	}
	a.deltaDrainMu.Lock()
	closed := a.deltaDrainClosed
	a.deltaDrainPaused = false
	a.deltaDrainMu.Unlock()
	if !closed && !a.isDraining() {
		a.scheduleLiveDeltaDrain()
	}
}

func (a *app) isLiveDeltaPaused() bool {
	if a == nil {
		return true
	}
	a.deltaDrainMu.Lock()
	paused := a.deltaDrainPaused || a.deltaDrainClosed
	a.deltaDrainMu.Unlock()
	return paused || a.isDraining()
}

func (a *app) runLiveDeltaDrainWorker(closeCh, pauseCh <-chan struct{}) {
	exitedCleanly := false
	defer func() {
		if !exitedCleanly {
			a.deltaDrainMu.Lock()
			a.deltaDrainActive = false
			a.deltaDrainMu.Unlock()
		}
		a.drain.activeDelta.Add(-1)
		a.deltaDrainWG.Done()
	}()
	// tryExit checks under deltaDrainMu whether the worker must stop (closed/paused/draining)
	// and atomically clears deltaDrainActive before releasing the lock. If resume cleared the
	// pause before we exited (while deltaDrainActive=true suppressed spawning a replacement),
	// tryExit refreshes pauseCh and returns false so this worker continues draining.
	tryExit := func(onlyIfPausedOrClosed bool) bool {
		a.deltaDrainMu.Lock()
		if a.deltaDrainClosed || a.closing.Load() || a.deltaDrainPaused || a.isDraining() {
			a.deltaDrainActive = false
			exitedCleanly = true
			a.deltaDrainMu.Unlock()
			return true
		}
		if !onlyIfPausedOrClosed {
			a.deltaDrainActive = false
			exitedCleanly = true
			a.deltaDrainMu.Unlock()
			return true
		}
		if a.deltaPauseCh == nil {
			a.deltaPauseCh = make(chan struct{})
		}
		pauseCh = a.deltaPauseCh
		a.deltaDrainMu.Unlock()
		return false
	}
	t := time.NewTicker(15 * time.Millisecond)
	defer t.Stop()
	for {
		if a.isClosed() || a.isLiveDeltaPaused() {
			if tryExit(true) {
				return
			}
		}
		pending, _ := a.c.St.LiveDelta().PendingUpTo()
		if len(pending) == 0 {
			if tryExit(false) {
				return
			}
		}
		if unlock, ok := a.c.TryLockPrimary(); ok {
			err := a.drainLiveDeltaPrimaryLocked(context.Background())
			unlock()
			if err != nil {
				a.logf("enkeep-memory: background live-delta drain: %v", err)
			}
			if a.isClosed() || a.isLiveDeltaPaused() {
				if tryExit(true) {
					return
				}
			}
			// Re-check once in case more events arrived before exiting.
			if rem, _ := a.c.St.LiveDelta().PendingUpTo(); len(rem) == 0 {
				if tryExit(false) {
					return
				}
			}
		}
		select {
		case <-closeCh:
			return
		case <-pauseCh:
			if tryExit(true) {
				return
			}
		case <-t.C:
		}
	}
}

// drainLiveDeltaPrimaryLocked executes strict LiveDelta drain order while holding c.runMu + c.St.Lock():
// Drain LiveDelta -> optional withdraw (when tombstones drained) -> Save primary state -> Publish -> Truncate LiveDelta.
func (a *app) drainLiveDeltaPrimaryLocked(ctx context.Context) error {
	a.ensureLiveDeltaHooks()
	pending, _ := a.c.St.LiveDelta().PendingUpTo()
	if len(pending) == 0 {
		return nil
	}
	hasTombstone := false
	for _, ev := range pending {
		if ev.Kind == store.LiveDeltaMarkWrong {
			hasTombstone = true
			break
		}
	}
	a.c.St.BeginEventBatch()
	drainSeq, applied, err := a.c.DrainLiveDeltaLocked()
	_ = a.c.St.EndEventBatch()
	if err != nil {
		return err
	}
	if drainSeq == 0 {
		return nil
	}
	if hasTombstone && applied > 0 {
		a.withdraw(ctx)
	}
	if err := a.c.St.SaveReleasingLock(); err != nil {
		return err
	}
	a.c.Publish()
	if err := a.c.TruncateLiveDeltaAfterPublish(drainSeq); err != nil {
		return err
	}
	a.invalidateMemoryCaches("delta")
	a.warmMemoryPoolAsync()
	if a.hub != nil {
		_ = a.hub.Invalidate("enkeep-memory")
		_ = a.hub.Invalidate("enkeep-memory-today")
	}
	return nil
}

// queuedLiveDeltaMarkText formats the non-blocking response when mark_wrong took effect immediately in
// LiveDelta while a background pass holds c.runMu or c.St.Lock().
func (a *app) queuedLiveDeltaMarkText(ids, unknown []string) string {
	what := "a curation pass"
	if r := a.runningNow(); r != "" {
		what = r
	}
	var out strings.Builder
	fmt.Fprintf(&out, "Queued (LiveDelta active — local exits suppressed immediately): %s is running and holds the state, so %d entr(ies) will be persisted to primary state (by assistant, with the reason) as soon as it ends.", what, len(ids))
	if len(unknown) > 0 {
		fmt.Fprintf(&out, " Not in the last snapshot (skipped then if still unknown): %s.", strings.Join(unknown, ", "))
	}
	return out.String()
}
