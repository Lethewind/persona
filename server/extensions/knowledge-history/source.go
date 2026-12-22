package kbhistory

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// ---- choosing what runs ----

// historyBlock is why a configured source does not run now ("" it can), as the selection sel reads now: "widened"
// when it reads more than the owner approved (the caller takes the approval back). info is what the hub says the
// connector offers (nil: not asked yet, so whether its anchors are still to gather is not known).
func (d *historyDriver) historyBlock(src history.KBHistorySource, info *history.ArchiveSource, e Assets, sel Rules) (string, Plan) {
	if src.SearchIndexNeeded() && !e.Indexed() {
		return "needs_search_index", nil
	}
	p, ok, err := e.LoadPlan(src.Name)
	switch {
	case err != nil:
		return "plan_unreadable", nil
	case !ok:
		return "no_plan", nil
	}
	w, err := p.Check()
	switch {
	case errors.Is(err, history.ErrHistoryNotApproved):
		return "not_approved", p
	case errors.Is(err, history.ErrHistorySelectionUnavailable):
		return "selection_unavailable", p
	case err != nil:
		return "plan_unreadable", nil
	}
	if w.Changed {
		return "widened", p
	}
	return d.completion(src.Name, p, info, e, sel), p
}

func (d *historyDriver) sourceState(src history.KBHistorySource, info *history.ArchiveSource, e Assets, sel Rules) sourceState {
	why, p := d.historyBlock(src, info, e, sel)
	if why != "deferred" {
		return sourceState{State: why}
	}
	return d.deferredStateFor(src, p, e, sel, info)
}

// deferredState records whether a person requested another try or the
// source reports a read mode different from the one recorded when they were deferred. It checks both the source's
// last reported mode and each chat's own DeferredFill: a process that stopped after changing the source status but
// before requeuing every chat must not strand the ones still carrying the old mode.
func (d *historyDriver) deferredState(source string, p Plan, e Assets, sel Rules, info *history.ArchiveSource) sourceState {
	return d.deferredStateFor(history.KBHistorySource{Name: source}, p, e, sel, info)
}

func (d *historyDriver) deferredStateFor(src history.KBHistorySource, p Plan, e Assets, sel Rules, info *history.ArchiveSource) sourceState {
	source := src.Name
	st := readStatus(d.data)[source]
	state := sourceState{State: "deferred", Requeue: st.RequeueDeferred}
	if state.Requeue || info.HistoryFill == "" {
		return state
	}
	if st.HistoryFill != "" && st.HistoryFill != info.HistoryFill {
		state.ModeChanged = true
		return state
	}
	deferChats := normalizeChatList(src.DeferChats)
	for _, r := range planReading(p, sel) {
		if matchesChatList(deferChats, r.chat.ID) {
			continue
		}
		id := archiveID(r.chat.FiledAs, r.chat.ID)
		hs, ok, err := e.HistoryState(id)
		if err == nil && ok && hs.State == history.HistoryDeferred && Covers(hs.Plan, r.need) &&
			hs.DeferredFill != "" && hs.DeferredFill != info.HistoryFill {
			state.ModeChanged = true
			return state
		}
	}
	return state
}

// completion reads the authoritative checkpoints. Errors end scheduling without claiming
// success. Deferred chats take precedence so a mode change can still release them.
func (d *historyDriver) completion(source string, p Plan, info *history.ArchiveSource, e Assets, sel Rules) string {
	personal := false
	state := "done"
	for _, r := range planReading(p, sel) {
		hs, ok, err := e.HistoryState(archiveID(r.chat.FiledAs, r.chat.ID))
		if err != nil || !ok || !Covers(hs.Plan, r.need) {
			return ""
		}
		switch {
		case hs.State == history.HistoryDeferred:
			state = "deferred"
		case !hs.Finished():
			return ""
		case hs.State == history.HistoryError && state != "deferred":
			state = "error"
		}
		personal = personal || !r.need.Whole
	}
	if info != nil && info.HistoryAnchors {
		u := unlistedNeed(sel, source)
		if personal || u.Read {
			summary, err := loadHistoryAnchorsSummary(d.data, source)
			if err != nil || !summary.Done || (u.Read && u.Days > 0 && e != nil && !summary.covers(e.CutoffFor(u.Days))) {
				return ""
			}
			// The last search page can be durable before the plan update,
			// even if every listed chat already finished.
			if u.Read && len(summary.unlistedChats(p)) > 0 {
				return ""
			}
		}
	}
	return state
}

// Covers: a read under plan covers need (nil plan: a state from before plans were kept, covering nothing).
func Covers(plan *history.ReadPlan, need history.ReadPlan) bool {
	return plan != nil && !need.Wider(*plan)
}

// runOnce runs the sources that can run now, one after another under one lock and one backup, until none can.
func (d *historyDriver) runOnce(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cfg := d.cfg(ctx)
	if !cfg.On() {
		return nil
	}
	e, err := d.assets(ctx)
	if err != nil {
		return err
	}
	if _, stopped := readStop(e); stopped || e.ReadOnly() {
		return nil
	}
	d.zone = e.Zone()
	sel := e.Selection()
	// Approved plans first (no call at all otherwise), then what the connectors offer, then what is left to do. A plan
	// the selection now reads more of than was approved loses its approval, and the owner is told.
	var approved []history.KBHistorySource
	for _, src := range cfg.Sources {
		why, p := d.historyBlock(src, nil, e, sel)
		switch why {
		case "widened":
			n, err := p.RevokeIfWidened()
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				// A failed withdrawal blocks this source only. No connector
				// calls are allowed for it until the next successful check.
				if !errors.Is(err, history.ErrHistorySelectionUnavailable) {
					d.blocked(ctx, src.Name, NewReason("plan_save_failed", "class", errClass(err)))
				}
				continue
			}
			if n > 0 {
				d.blocked(ctx, src.Name, NewReason("plan_changed", "count", strconv.Itoa(n)))
			}
			continue
		case "not_approved", "plan_unreadable", "no_plan":
			d.blocked(ctx, src.Name, NewReason(why))
			continue
		}
		if why == "" || why == "done" || why == "deferred" || why == "error" {
			approved = append(approved, src)
		}
	}
	if len(approved) == 0 {
		return nil
	}
	list, err := d.src.Archives(ctx)
	if err != nil {
		return fmt.Errorf("the connectors: %w", err)
	}
	infos := map[string]history.ArchiveSource{}
	for _, a := range list {
		if a.History {
			infos[a.ID] = a
		}
	}
	states := make([]sourceState, len(approved))
	for i, src := range approved {
		info, ok := infos[src.Name]
		if !ok {
			// Keep the last terminal error across a temporary connector
			// outage, including a manager restart during the outage.
			d.setStatus(src.Name, func(st *sourceStatus) {
				if st.State != "error" {
					st.State = "unavailable"
				}
			})
			states[i].State = "unavailable"
			continue
		}
		states[i] = d.sourceState(src, &info, e, sel)
		if states[i].State == "error" {
			d.blocked(ctx, src.Name, NewReason("error"))
		}
	}
	order, err := d.schedule(ctx, states)
	if err != nil || len(order) == 0 {
		return err
	}
	d.zone = e.Zone()
	if d.key, err = logKey(d.data); err != nil {
		return err
	}
	now := d.now()
	lock, took, err := lockHistory(d.data, d.instance, now)
	if err != nil {
		if errors.Is(err, errHistoryLocked) || errors.Is(err, errHistoryLeased) {
			return nil // another process imports
		}
		return err
	}
	d.lock = lock
	defer func() {
		d.lock.release()
		d.lock = nil
		d.running.Store(nil)
	}()
	if took != nil {
		d.log(logLine{Event: "takeover", historyReason: NewReason("stale_lease", "pid", strconv.Itoa(took.PID), "heartbeat", took.Heartbeat.UTC().Format(time.RFC3339))})
	}
	// The import rewrites day files: the data directory is backed up first, and nothing runs without a backup.
	path, err := e.Backup(now)
	if err != nil {
		d.log(logLine{Event: "backup", Result: "failed", historyReason: NewReason("backup_failed", "class", errClass(err))})
		return fmt.Errorf("backup before the import: %w", err)
	}
	d.log(logLine{Event: "backup", Result: "ok", historyReason: NewReason("backup", "file", filepath.Base(path))})
	// A connector may have changed capabilities during backup. Keep the original snapshot if refresh fails or omits a source.
	if latest, err := d.src.Archives(ctx); err == nil {
		for _, info := range latest {
			infos[info.ID] = info
		}
	}
	for _, i := range order {
		src := approved[i]
		info := infos[src.Name]
		if !info.History {
			d.setStatus(src.Name, func(st *sourceStatus) {
				if st.State != "error" {
					st.State = "unavailable"
				}
			})
			continue
		}
		// Recheck consent and completion after backup and any preceding source.
		if !d.sourceState(src, &info, e, e.Selection()).due() {
			continue
		}
		err := d.runSource(ctx, src, info)
		var h *Halt
		switch {
		case err == nil:
		case errors.As(err, &h):
			switch {
			case h.stop:
				d.stopAll(ctx, h.why)
			default:
				switch h.why.Code {
				case "plan_changed", "not_approved", "plan_gone":
					d.blocked(ctx, src.Name, h.why)
					continue
				}
				d.log(logLine{Event: "end", historyReason: h.why})
				stop, stopped := readStop(e)
				d.setStatus(src.Name, func(st *sourceStatus) {
					st.State, st.Until = "idle", time.Time{}
					if stopped { // a STOP made by hand or by kb_history_stop
						at := stop.At
						if at.IsZero() {
							at = d.now().UTC()
						}
						st.State, st.LastStop = "stopped", &statusEvent{At: at, historyReason: stop.historyReason}
					}
				})
			}
			return nil
		default:
			return err
		}
	}
	return nil
}

// blocked records a source-level halt without stopping other sources. The
// scheduler sees a withdrawn plan as not_approved on every subsequent poll.
func (d *historyDriver) blocked(ctx context.Context, source string, why historyReason) {
	if !d.recordBlock(source, why) {
		return
	}
	event := "end"
	if why.Code == "error" {
		event = "error"
	}
	d.log(logLine{Source: source, Event: event, historyReason: why})
	if d.notify != nil {
		d.notify(context.WithoutCancel(ctx), source, why)
	}
}

// stopAll stops the whole import for a person to look: STOP, a log line, the status and a push.
func (d *historyDriver) stopAll(ctx context.Context, why historyReason) {
	now := d.now()
	e, err := d.assets(ctx)
	if err == nil {
		err = writeStop(e, stopRecord{At: now.UTC(), historyReason: why, By: "driver", Source: d.source})
	}
	if err != nil {
		d.logf("kb history: write STOP: %v", err)
	}
	d.log(logLine{Event: "stop", historyReason: why})
	d.setStatus(d.source, func(st *sourceStatus) {
		st.State = "stopped"
		st.LastStop = &statusEvent{At: now.UTC(), historyReason: why}
		d.savePaceStates(st)
	})
	if d.notify != nil {
		d.notify(context.WithoutCancel(ctx), d.source, why)
	}
}

// ---- one source ----

// historyWork is a chat the run imports, with what the selection reads of it (as of the step).
type historyWork struct {
	cache    *historyAnchorsCache // complete search snapshot, scoped to one positional step
	chat     planChat
	id       string // the knowledge-base chat id
	need     history.ReadPlan
	retryAt  time.Time
	retrying bool
	verified bool // current run received a usable page for this chat
	// Scheduling hints from the checkpoint the chat was queued from (queued): the previous run stopped in the middle
	// of its turn, and the messages per page expected before this run has read one.
	interrupted bool
	seed        float64
}

func (d *historyDriver) runSource(ctx context.Context, src history.KBHistorySource, info history.ArchiveSource) (retErr error) {
	d.source, d.info, d.halted, d.pausedSince, d.lastOK = src.Name, info, nil, time.Time{}, false
	d.sourceCfg = src
	d.pageOverride = src.PageLimit            // The first window can be planned before the first gate.
	d.runLast = normalizeRunLast(src.RunLast) // so is the first pick, and nothing carries over from another source
	d.deferChats = normalizeChatList(src.DeferChats)
	name := src.Name
	d.running.Store(&name)
	status := d.status(src.Name)
	// A changed read mode releases every conversation deferred under the old one. Later requests are drained by the same writer.
	fillChanged := info.HistoryFill != "" && status.HistoryFill != "" && status.HistoryFill != info.HistoryFill
	requeueAll := status.RequeueDeferred || fillChanged
	if info.HistoryFill == "" && status.HistoryFill != "" {
		// Keep the last page-reported mode for pace selection and for the state written by this run.
		info.HistoryFill = status.HistoryFill
		d.info.HistoryFill = status.HistoryFill
	}
	d.localPaceUsed = status.LocalPace != nil || info.HistoryFill == "local"
	d.localAnchorSeedDisabled = false
	d.dualTrack = false
	d.verifiedChats = map[string]bool{}
	d.yields, d.lastTurn, d.resumeTurn = map[string]float64{}, "", status.Turn
	d.droppedMentions = map[string]map[int64]bool{}
	d.unreadableDuringSearch = map[string]bool{}
	defer func() {
		// A resume note is useful only when the run was cut off between calls. Keep it for a gate refusal, an
		// ended context or the source's own stop; a failure at a committed boundary, a long pause or another halt
		// must not make that chat jump the queue on the next run.
		if !historyKeepTurnNote(ctx, retErr) {
			d.clearTurnNote()
		}
		d.pollDeferred = nil
		d.localAnchorSeedDisabled = false
		d.dualTrack = false
		d.verifiedChats = nil
		d.yields, d.lastTurn, d.resumeTurn = nil, "", ""
		d.droppedMentions = nil
		d.unreadableDuringSearch = nil
	}()
	// Do not clear RequeueDeferred or replace status.HistoryFill here: an interruption during the wait or
	// state loading must leave the release evidence for the next round. They are committed only after
	// every deferred chat below has been saved as running.
	// Both tracks carry over their own saved state: remotePacer governs history_anchors, archive_media and
	// non-local archive.history calls; localPacer governs archive.history only while fill is "local". A carried-over
	// source-level pause ("paused", e.g. retry_after) applies to both tracks immediately, while a track-local rest or
	// quiet period only holds back that track.
	now := d.now()
	d.remotePacer = newHistoryPacer(PaceFor(src), d.rng, d.zone, now, status.SlowUntil)
	d.remotePacer.slowPending = status.SlowPending
	if ps := status.Pace; ps != nil {
		d.remotePacer.restore(*ps, now)
		if !ps.PausedSince.IsZero() {
			d.pausedSince = ps.PausedSince
		}
	}
	d.localPacer = newHistoryPacer(localPaceFor(src), d.rng, d.zone, now, status.SlowUntil)
	d.localPacer.slowPending = status.SlowPending
	if lps := status.LocalPace; lps != nil {
		d.localPacer.restore(*lps, now)
		if !lps.PausedSince.IsZero() && (d.pausedSince.IsZero() || lps.PausedSince.Before(d.pausedSince)) {
			d.pausedSince = lps.PausedSince
		}
	}
	d.log(logLine{Event: "start", historyReason: NewReason("start", "profile", d.remotePacer.pace.Profile)})
	d.alerts.clear(d.data, src.Name)
	d.setStatus(src.Name, func(st *sourceStatus) { st.State = "running"; st.Since = now.UTC() })
	if err := d.beat(true); err != nil {
		return err
	}
	if pauseEnd := carriedPauseUntil(status, now); pauseEnd.After(now) {
		d.log(logLine{Event: "rest", historyReason: NewReason("carried_over", "state", "paused")})
		if err := d.wait(ctx, nil, pauseEnd.Sub(now), "paused", historyReason{}); err != nil {
			return err
		}
	}
	e, err := d.assets(ctx)
	if err != nil {
		return halt(false, "kb_unavailable")
	}
	var anchors *historyAnchorsCache
	if info.HistoryAnchors {
		anchors, err = loadHistoryAnchors(d.data, d.source)
		if err != nil {
			return halt(true, "anchors_unreadable")
		}
		defer func() {
			anchors.releaseActiveChat()
			if anchors.evicted {
				var evictedChats, evictedEntries int64
				if anchors.lru != nil {
					evictedChats = anchors.lru.evictedChats
					evictedEntries = anchors.lru.evictedEntries
				}
				d.logf("kbhistory: anchors lru resident_entries=%d resident_bytes=%d evicted_chats=%d evicted_entries=%d reloads=%d full_scans=%d",
					anchors.residentAnchorCount(), anchors.residentAnchorBytes(), evictedChats, evictedEntries, anchors.reloadCount, anchors.fullScanReloads)
			}
		}()
	}
	work, days, err := d.sourceWork(ctx, e, anchors, requeueAll, info.HistoryFill)
	if err != nil {
		return err
	}
	// Every deferred chat that was due has been saved as running. Only now is it safe to consume the release marker
	// and record the new source mode; dying before this point leaves both for the next round.
	if info.HistoryFill != "" || status.RequeueDeferred {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := updateStatus(d.data, src.Name, func(st *sourceStatus) {
			if info.HistoryFill != "" {
				st.HistoryFill = info.HistoryFill
			}
			st.acknowledgeRequeue(status)
		}); err != nil {
			return failed(ctx, "state_save_failed", err)
		}
	}
	var search *historyAnchorSearch
	if anchors != nil && days > 0 {
		anchors.reach(d.now(), e.CutoffFor(days), e.Zone())
		if !anchors.Done {
			search = &historyAnchorSearch{cache: anchors, zone: e.Zone()}
			// Keep the full status mirror, scheduling whole chats plus personal chats that already have unread
			// numeric anchor windows. Personal chats without ready anchors wait for stepAnchors to feed them or
			// for finishSearch once the anchor search completes.
			filtered := work[:0]
			for _, w := range work {
				if w.need.Whole {
					filtered = append(filtered, w)
					continue
				}
				ready, err := d.personalReadyDuringSearch(e, w, anchors)
				if err != nil {
					return halt(true, "anchors_unreadable")
				}
				if ready {
					filtered = append(filtered, w)
				}
			}
			work = filtered
		} else {
			added, err := d.addUnlisted(ctx, anchors)
			if err != nil {
				return err
			}
			if added {
				work, _, err = d.sourceWork(ctx, e, anchors, false, "")
				if err != nil {
					return err
				}
			}
		}
	}
	d.rng.Shuffle(len(work), func(i, j int) { work[i], work[j] = work[j], work[i] })
	anchorTurn := false
	finishSearch := func() ([]historyWork, error) {
		if _, err := d.addUnlisted(ctx, search.cache); err != nil {
			return nil, err
		}
		if err := d.gate(ctx); err != nil {
			return nil, err
		}
		// Reconcile the updated plan and checkpoints. Never release chats
		// deferred during this run a second time.
		search = nil
		reloaded, _, err := d.sourceWork(ctx, e, anchors, false, "")
		if err != nil {
			return nil, err
		}
		d.rng.Shuffle(len(reloaded), func(i, j int) { reloaded[i], reloaded[j] = reloaded[j], reloaded[i] })
		return reloaded, nil
	}
	i := 0
	activatePersonalDuringSearch := func() error {
		if search == nil {
			return nil
		}
		if touched := search.takeTouched(); len(touched) > 0 {
			var err error
			work, err = d.enqueueReadyPersonalChats(e, work, anchors, touched)
			if err != nil {
				return err
			}
		}
		return nil
	}
	advanceLocalAnchors := func() error {
		if err := d.stepLocalAnchors(ctx, search); err != nil {
			return err
		}
		return activatePersonalDuringSearch()
	}

	advanceAnchors := func() error {
		d.inAnchorStep = true
		err := d.stepAnchors(ctx, search)
		d.inAnchorStep = false
		if errors.Is(err, errLocalWorkReady) {
			return activatePersonalDuringSearch()
		}
		if err != nil {
			return err
		}
		if search.cache.Done {
			var err error
			work, err = finishSearch()
			if err != nil {
				return err
			}
			i = 0
			return nil
		}
		return activatePersonalDuringSearch()
	}
	// A wait can occur inside a step that holds a pointer into work. Stage released
	// chats separately until that step has committed its own cursor and yielded.
	var pending []historyWork
	d.pollDeferred = func(ctx context.Context) (bool, error) {
		observed := d.status(name)
		if !observed.RequeueDeferred {
			return false, nil
		}
		if err := d.gate(ctx); err != nil {
			return false, err
		}
		p, ok, err := e.LoadPlan(name)
		if err != nil || !ok || p.ApprovedAt() == nil {
			return false, halt(false, "plan_gone")
		}
		sel := e.Selection()
		released, err := releaseDeferredChats(ctx, e, name, p, sel, d.now().UTC(), d.deferChats)
		if err != nil {
			return false, failed(ctx, "state_save_failed", err)
		}
		for _, w := range released {
			if search == nil || w.need.Whole {
				pending = append(pending, w)
				continue
			}
			ready, err := d.personalReadyDuringSearch(e, w, anchors)
			if err != nil {
				return false, halt(true, "anchors_unreadable")
			}
			if ready {
				pending = append(pending, w)
			}
		}
		if err := d.gate(ctx); err != nil {
			return false, err
		}
		if err := updateStatus(d.data, name, func(st *sourceStatus) { st.acknowledgeRequeue(observed) }); err != nil {
			return false, failed(ctx, "state_save_failed", err)
		}
		return len(pending) > 0, nil
	}
	for {
		if _, err := d.pollDeferred(ctx); err != nil {
			return err
		}
		if len(pending) > 0 {
			// Search completion or a touched anchor may already have restored a released chat.
			queued := make(map[string]bool, len(work))
			for _, w := range work {
				queued[w.id] = true
			}
			for _, w := range pending {
				if !queued[w.id] {
					work = append(work, w)
					queued[w.id] = true
				}
			}
			pending = nil
		}
		if len(work) == 0 && search == nil {
			break
		}

		// Dual-track scheduling: when local work (fast local anchor seeding or local archive.history) and remote
		// anchor search run side by side, each track runs on its own pacer so remote rests/quiet periods never
		// stall local reads, and local rests never stall remote anchor searches.
		needLocalSeed := search != nil && d.wantLocalAnchorSeed(search.cache)
		d.dualTrack = d.useLocalHistoryPace() && search != nil && (len(work) > 0 || needLocalSeed)
		if d.dualTrack {
			now := d.now()
			var next int
			var delay time.Duration
			if !needLocalSeed {
				next, delay = nextHistoryWork(work, i, now, d.lastFilter(), d.rank, d.lastTurn)
			}
			remoteAt, remoteHold := d.preparePacer(d.remotePacer, now)
			localAt, localHold := d.preparePacer(d.localPacer, now)
			workAt, workHold, workWaitPacer := localAt, localHold, d.localPacer
			if !needLocalSeed && delay > 0 {
				retryAt := now.Add(delay)
				if workHold == "" || retryAt.After(workAt) {
					workAt, workHold, workWaitPacer = retryAt, "retry_wait", nil
				}
			}
			switch {
			case workHold != "" && remoteHold != "":
				if !workAt.After(remoteAt) {
					if err := d.wait(ctx, workWaitPacer, workAt.Sub(now), workHold, historyReason{}); err != nil {
						return err
					}
				} else {
					if err := d.wait(ctx, d.remotePacer, remoteAt.Sub(now), remoteHold, historyReason{}); err != nil {
						return err
					}
				}
				continue
			case remoteHold == "" && (workHold != "" || !remoteAt.After(now) || remoteAt.Before(workAt)):
				if err := advanceAnchors(); err != nil {
					return err
				}
				continue
			case needLocalSeed:
				if err := advanceLocalAnchors(); err != nil {
					return err
				}
				continue
			default:
				i = next
				w := &work[i]
				c, need, ok := d.chatNeed(ctx, w.chat.ID)
				if !ok || !need.Read {
					work = append(work[:i], work[i+1:]...)
					continue
				}
				if !need.Whole {
					if anchors != nil && !anchors.covers(e.CutoffFor(need.Days)) && e.CutoffFor(need.Days).Before(anchors.since()) {
						if err := d.gate(ctx); err != nil {
							return err
						}
						anchors.reach(d.now(), e.CutoffFor(need.Days), e.Zone())
						search = &historyAnchorSearch{cache: anchors, zone: e.Zone()}
					}
					ready, err := d.personalReadyDuringSearch(e, historyWork{chat: c, id: w.id, need: need}, anchors)
					if err != nil {
						return halt(true, "anchors_unreadable")
					}
					if !ready {
						work = append(work[:i], work[i+1:]...)
						continue
					}
				}
				w.chat, w.need = c, need
				d.beginTurn(w)
				done, err := d.step(ctx, w, anchors)
				if anchors != nil {
					anchors.releaseActiveChat()
				}
				if err != nil {
					return err
				}
				d.endTurn(w)
				if done {
					work = append(work[:i], work[i+1:]...)
					continue
				}
				i++
				continue
			}
		}

		// Retry deadlines are per chat. Even when every chat is waiting,
		// deferred or finished, the source still owes the remaining search.
		var next int
		var delay time.Duration
		if len(work) > 0 && !anchorTurn {
			next, delay = nextHistoryWork(work, i, d.now(), d.lastFilter(), d.rank, d.lastTurn)
		}
		if search != nil && (anchorTurn || len(work) == 0 || delay > 0) {
			if err := advanceAnchors(); err != nil {
				return err
			}
			anchorTurn = false
			continue
		}
		if delay > 0 {
			// Keep the lease and backup for this run. The normal gate checks STOP during the wait.
			if err := d.wait(ctx, nil, delay, "retry_wait", historyReason{}); err != nil {
				return err
			}
			continue
		}
		i = next
		w := &work[i]
		d.beginTurn(w)
		pages := d.pagePacer().switchPages()
		if search != nil {
			anchorTurn = true
		}
		gone := false
		var remotePages, localPages int
		const maxPagesDuringSearch, maxLocalPagesPerTurn = 3, 50
		for n := 0; n < pages && !gone; n++ {
			if search != nil && (remotePages >= maxPagesDuringSearch || localPages >= maxLocalPagesPerTurn) {
				break
			}
			// What is read comes from the selection as it is now: the owner may change it while the import runs.
			c, need, ok := d.chatNeed(ctx, w.chat.ID)
			if !ok || !need.Read {
				gone = true
				break
			}
			// A narrower selection can turn a whole chat into a personal
			// read whose cutoff the original search did not have to cover.
			if anchors != nil && !need.Whole && !anchors.covers(e.CutoffFor(need.Days)) {
				restartedSearch := false
				if search == nil || e.CutoffFor(need.Days).Before(anchors.since()) {
					if err := d.gate(ctx); err != nil {
						return err
					}
					anchors.reach(d.now(), e.CutoffFor(need.Days), e.Zone())
					search = &historyAnchorSearch{cache: anchors, zone: e.Zone()}
					anchorTurn = true
					restartedSearch = true
				}
				ready, err := d.personalReadyDuringSearch(e, historyWork{chat: c, id: w.id, need: need}, anchors)
				if err != nil {
					return halt(true, "anchors_unreadable")
				}
				if !ready {
					gone = true
					break
				}
				if restartedSearch {
					break
				}
			}
			w.chat, w.need = c, need
			wasLocal := d.useLocalHistoryPace()
			d.lastStepLocal = false
			done, err := d.step(ctx, w, anchors)
			if d.lastStepLocal {
				localPages++
			} else {
				remotePages++
			}
			if err != nil {
				return err
			}
			gone = done
			if w.retrying || d.useLocalHistoryPace() != wasLocal || len(pending) > 0 || n+1 < pages && d.status(name).RequeueDeferred {
				break
			}
			// A run_last chat's batch yields as soon as another chat is ready again.
			if last := d.lastFilter(); last != nil && last(*w) && otherReady(work, d.now(), last) {
				break
			}
			// So does a turn that gives under two messages a page, once a better ranked chat is ready.
			if d.betterReady(work, *w, d.now()) {
				break
			}
		}
		d.endTurn(w)
		if anchors != nil {
			anchors.releaseActiveChat()
		}
		if gone {
			work = append(work[:i], work[i+1:]...)
			continue
		}
		i++
	}
	status = d.status(src.Name)
	if n := status.DeferredChats; n > 0 {
		d.log(logLine{Event: "deferred", historyReason: NewReason("deferred", "chats", strconv.Itoa(n))})
		d.setStatus(src.Name, func(st *sourceStatus) { st.State = "deferred"; st.Until = time.Time{} })
		return nil
	}
	if status.ErrorChats > 0 {
		d.blocked(ctx, src.Name, NewReason("error"))
		return nil
	}
	d.log(logLine{Event: "done"})
	d.setStatus(src.Name, func(st *sourceStatus) { st.State = "done" })
	return nil
}

// beginTurn notes in status.json that w's turn has started: a run that ends before endTurn leaves the note, and the
// next run reads w first. Best effort, like every status update.
func (d *historyDriver) beginTurn(w *historyWork) {
	ref := historyHash(d.key, w.chat.FiledAs, w.chat.ID)
	d.setStatus(d.source, func(st *sourceStatus) { st.Turn = ref })
}

// endTurn clears the note beginTurn left and remembers w as the chat whose turn just ended (nextHistoryWork's avoid).
func (d *historyDriver) endTurn(w *historyWork) {
	d.lastTurn = w.id
	d.clearTurnNote()
}

// clearTurnNote removes the best-effort resume reference without changing lastTurn. updateStatus skips the write
// when it is already empty.
func (d *historyDriver) clearTurnNote() {
	if d.source == "" {
		return
	}
	d.setStatus(d.source, func(st *sourceStatus) { st.Turn = "" })
}

// historyKeepTurnNote says whether an unfinished turn may stay marked for the next run. Only an interruption before
// the next call qualifies: a gate/authorization refusal, the run context ending, or a source-requested stop. Other
// halts end at a boundary and clear the note in runSource's defer.
func historyKeepTurnNote(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ctx != nil && ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var h *Halt
	return errors.As(err, &h) && (h.fromGate || h.why.Code == "source_stop")
}

// carriedPauseUntil returns the latest active source-level "paused" deadline persisted in status.json (e.g. a
// source retry_after or transient pause), or zero if none applies. Pacer-local "resting" or "quiet" waits remain on
// their own pacer so a remote quiet period never blocks local archive.history reads.
func carriedPauseUntil(status sourceStatus, now time.Time) time.Time {
	var end time.Time
	for _, ps := range []*historyPaceState{status.Pace, status.LocalPace} {
		if ps != nil && ps.Waiting == "paused" && ps.NotBefore.After(now) && ps.NotBefore.After(end) {
			end = ps.NotBefore
		}
	}
	return end
}

// sourceWork restores the queue and its status mirror from authoritative chat
// checkpoints. Live releases are merged separately between steps.
func (d *historyDriver) sourceWork(ctx context.Context, e Assets, anchors *historyAnchorsCache, requeueAll bool, fill string) ([]historyWork, int, error) {
	p, _, err := e.LoadPlan(d.source)
	if err != nil || p == nil {
		return nil, 0, halt(false, "plan_gone")
	}
	sel := e.Selection()
	var work []historyWork
	days := 0
	if anchors != nil {
		if u := unlistedNeed(sel, d.source); u.Read {
			days = u.Days
		}
	}
	mirror := map[string]historyChatStatus{}
	for _, r := range planReading(p, sel) {
		w := historyWork{chat: r.chat, id: archiveID(r.chat.FiledAs, r.chat.ID), need: r.need}
		st, interrupted, err := d.loadCheckpoint(e, w)
		if err != nil {
			return nil, 0, halt(true, "state_unreadable", "chat", historyHash(d.key, w.chat.FiledAs, w.chat.ID))
		}
		ref := historyHash(d.key, w.chat.FiledAs, w.chat.ID)
		if !st.Finished() && d.isDeferredByConfig(w.chat.ID) {
			if st.State != history.HistoryDeferred || st.Retries > 0 || st.Stalls > 0 || st.ZeroYieldRetries > 0 || !st.RetryAt.IsZero() {
				applyConfigDefer(&st)
				if err := d.saveState(ctx, e, w, &st); err != nil {
					return nil, 0, err
				}
			}
		} else if st.State == history.HistoryDeferred && (requeueAll || fill != "" && st.DeferredFill != "" && st.DeferredFill != fill) {
			// Both manual and mode-based releases enforce the same visibility boundary.
			releaseDeferred(&st)
			if err := d.saveState(ctx, e, w, &st); err != nil {
				return nil, 0, err
			}
		}
		mirror[ref] = chatProgress(st)
		active := !st.Finished() && st.State != history.HistoryDeferred
		// An unfinished search must still converge for completion(). Once
		// complete, only a runnable personal read can extend its horizon.
		if anchors != nil && !r.need.Whole && (!anchors.Done || active) {
			days = max(days, r.need.Days)
		}
		if !active {
			continue
		}
		w = queued(w, st, interrupted || d.resumeTurn != "" && ref == d.resumeTurn)
		w.retryAt = st.RetryAt
		work = append(work, w)
	}
	d.replaceChatProgress(mirror)
	return work, days, nil
}

// chatProgress is the status.json view of a chat state.
func chatProgress(st history.HistoryState) historyChatStatus {
	return historyChatStatus{State: orText(st.State, "pending"), Read: st.Read, Written: st.Written, Deferred: st.Deferred,
		RetryWaiting: st.Retries > 0 && st.State == history.HistoryRunning, Reason: st.DeferredReason, UpdatedAt: st.UpdatedAt}
}

// enqueueReadyPersonalChats appends approved personal chats from touched that now have unread numeric anchor
// windows and are not already active in work. Unlisted chats are intentionally ignored until anchors.Done triggers
// addUnlisted.
func (d *historyDriver) enqueueReadyPersonalChats(e Assets, work []historyWork, anchors *historyAnchorsCache, touched []string) ([]historyWork, error) {
	if anchors == nil || len(touched) == 0 {
		return work, nil
	}
	p, ok, err := e.LoadPlan(d.source)
	if err != nil || !ok {
		return work, nil
	}
	inWork := make(map[string]bool, len(work))
	for _, w := range work {
		inWork[w.chat.ID] = true
	}
	sel := e.Selection()
	for _, chatID := range touched {
		if inWork[chatID] {
			continue
		}
		c := chatOf(p, chatID)
		if c == nil {
			continue // unlisted chats wait for addUnlisted at anchors.Done
		}
		need := Need(sel, d.source, *c)
		if !need.Read || need.Whole {
			continue
		}
		w := historyWork{chat: *c, id: archiveID(c.FiledAs, c.ID), need: need}
		st, err := d.loadState(e, w)
		if err != nil {
			return nil, halt(true, "state_unreadable", "chat", historyHash(d.key, w.chat.FiledAs, w.chat.ID))
		}
		ready, err := d.personalStateReadyDuringSearch(e, w, st, anchors)
		if err != nil {
			return nil, halt(true, "anchors_unreadable")
		}
		if !ready {
			continue
		}
		w = queued(w, st, false)
		w.retryAt = st.RetryAt
		w.verified = d.verifiedChats[w.id]
		work = append(work, w)
		inWork[chatID] = true
	}
	return work, nil
}

// chatNeed is the plan's chat and what the selection reads of it now; false when the plan no longer has it.
func (d *historyDriver) chatNeed(ctx context.Context, id string) (planChat, history.ReadPlan, bool) {
	e, err := d.assets(ctx)
	if err != nil {
		return planChat{}, history.ReadPlan{}, false
	}
	p, ok, err := e.LoadPlan(d.source)
	if err != nil || !ok {
		return planChat{}, history.ReadPlan{}, false
	}
	c := chatOf(p, id)
	if c == nil {
		return planChat{}, history.ReadPlan{}, false
	}
	sel := e.Selection()
	return *c, Need(sel, d.source, *c), true
}
