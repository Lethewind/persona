package history

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// DiscoverConfig tunes one RunDiscover round. The app maps curate.HistoryLaneConfig onto
// it; tests construct it directly.
type DiscoverConfig struct {
	// Now is the round clock (defaults to time.Now). It drives the rotation bucket and all
	// timestamps; tests pin it.
	Now time.Time
	// DayLoc is the calendar location used to derive the start day from meta.last_at (the
	// Hub splits day files in its own timezone). Nil means UTC.
	DayLoc *time.Location

	// MaxKBGets caps kb.get meta reads in this round (default DefaultMaxKBGetsPerRun).
	MaxKBGets int
	// BucketMod is the rotation width for routine metadata checks (default RotationBuckets=7).
	BucketMod int
	// FullReconcileDays is the periodic full-chain reconciliation cadence in UTC days
	// (default DefaultFullReconcileDays=28).
	FullReconcileDays int
	// MaxBytesPerNight / MaxDaysPerNight bound the prev-chain walk; 0 means unlimited.
	MaxBytesPerNight int
	MaxDaysPerNight  int

	// Horizon is the YYYY-MM-DD epoch boundary for era stamping (empty: all "current").
	Horizon string
	// Sources is the optional source allow-list; SourceAllowed is the resolved matcher.
	Sources       []string
	SourceAllowed SourceAllowedFunc

	// BatchID labels every queue item of this round; empty derives a timestamp batch id.
	BatchID string
	// Shadow is carried into the report so shadow runs are identifiable. Discovery itself never
	// calls a model: discovery and enqueue are the whole shadow loop.
	Shadow bool
}

// WithDefaults returns a copy with zero values filled.
func (c DiscoverConfig) WithDefaults() DiscoverConfig {
	if c.Now.IsZero() {
		c.Now = time.Now()
	}
	if c.MaxKBGets <= 0 {
		c.MaxKBGets = DefaultMaxKBGetsPerRun
	}
	if c.BucketMod <= 0 {
		c.BucketMod = RotationBuckets
	}
	if c.FullReconcileDays <= 0 {
		c.FullReconcileDays = DefaultFullReconcileDays
	}
	if c.BatchID == "" {
		c.BatchID = "batch-" + c.Now.UTC().Format("20060102T150405Z")
	}
	if c.SourceAllowed == nil {
		c.SourceAllowed = func(string) bool { return true }
	}
	return c
}

// Bucket returns tonight's rotation bucket for the configured clock.
func (c DiscoverConfig) Bucket() int {
	return NightBucket(c.Now, c.BucketMod)
}

// DiscoverDeps are the injected dependencies of RunDiscover.
type DiscoverDeps struct {
	KB      KBReader
	Store   *Store
	Config  DiscoverConfig
	Covered CoveredFunc
	Logf    func(format string, args ...any)
}

// DiscoverReport is the structured outcome of one reconciliation round. Every counter is
// deterministic and safe to assert in tests and to surface in the history status view.
type DiscoverReport struct {
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Batch      string `json:"batch"`
	Shadow     bool   `json:"shadow"`

	// ListedChats is the number of chats returned by the single full kb.list pass.
	ListedChats int `json:"listed_chats"`
	// RotationBucket is tonight's 0..6 bucket; RotationChats is how many listed chats hash
	// into it.
	RotationBucket int `json:"rotation_bucket"`
	RotationChats  int `json:"rotation_chats"`

	// DirtyIDs is the number of merged dirty chat ids loaded from dirty.jsonl.
	DirtyIDs int `json:"dirty_ids"`
	// DirtyHits is the subset of dirty ids present in the kb.list chats; DirtyNotListed is
	// the remainder (still checked via direct kb.get when the get budget allows).
	DirtyHits      int `json:"dirty_hits"`
	DirtyNotListed int `json:"dirty_not_listed"`

	// Candidates is the planned check set after list-level source filtering and before the
	// kb.get cap; KBGets is the meta reads actually performed; DeferredGetBudget is the
	// number of candidates left for next round because the MaxKBGets cap was reached.
	Candidates        int `json:"candidates"`
	KBGets            int `json:"kb_gets"`
	MaxKBGets         int `json:"max_kb_gets"`
	DeferredGetBudget int `json:"deferred_get_budget"`

	// SourceSkipped counts chats outside the configured source allow-list, whether filtered
	// from the list source (zero kb.get) or from authoritative meta after kb.get.
	SourceSkipped int `json:"source_skipped"`
	// ChatsChecked is successful meta reads that passed the source filter and entered
	// reconciliation.
	ChatsChecked int `json:"chats_checked"`
	// ChatsUnchanged is chats whose meta matched the watermark (no chain walk needed).
	ChatsUnchanged int `json:"chats_unchanged"`
	// ChatsLocated is chats that entered the prev-chain locator.
	ChatsLocated int `json:"chats_located"`
	// ChatsEarlyStopped / ChatsDeltaMismatch / ChatsEarlyStopUnreconciled count incremental
	// early-stop outcomes.
	ChatsEarlyStopped          int `json:"chats_early_stopped"`
	ChatsDeltaMismatch         int `json:"chats_delta_mismatch"`
	ChatsEarlyStopUnreconciled int `json:"chats_early_stop_unreconciled"`
	// FullReconcileDue / FullReconcileDone count periodic full-chain reconciliation chats
	// due at planning and completed in this round.
	FullReconcileDue  int `json:"full_reconcile_due"`
	FullReconcileDone int `json:"full_reconcile_done"`
	// ChatsTruncated / ChatsStartMissing / ChatsChainGap count incomplete locator outcomes
	// (those chats keep their watermark resume state and dirty hint).
	ChatsTruncated    int `json:"chats_truncated"`
	ChatsStartMissing int `json:"chats_start_missing"`
	ChatsChainGap     int `json:"chats_chain_gap"`
	// ChatErrors counts per-chat reconciliation errors (the round continues; the chat is
	// not consumed). Error strings are capped in Errors.
	ChatErrors int      `json:"chat_errors"`
	Errors     []string `json:"errors,omitempty"`

	// Day-level findings across all located chats.
	NewDays          int `json:"new_days"`
	AppendedDays     int `json:"appended_days"`
	UnchangedDays    int `json:"unchanged_days"`
	BootstrapSkipped int `json:"bootstrap_skipped"`
	// CurrentSkipped counts newly discovered current-era days whose fingerprints were
	// recorded without enqueueing them (only when a horizon is configured).
	CurrentSkipped int `json:"current_skipped"`
	Enqueued       int `json:"enqueued"`
	// CurrentBacklogSkipped counts pre-existing pending current-era items terminated at
	// round start with SkipReasonCurrentEra.
	CurrentBacklogSkipped int `json:"current_backlog_skipped"`
	// QueueCompacted reports that the event log was rewritten to drop terminal events.
	QueueCompacted bool `json:"queue_compacted"`
	// SupersededDays counts older pending (chat, day) fingerprints terminated by a newer
	// fingerprint for the same day.
	SupersededDays int `json:"superseded_days"`

	// Read accounting and budget state.
	BytesRead       int  `json:"bytes_read"`
	DaysProcessed   int  `json:"days_processed"`
	BudgetTruncated bool `json:"budget_truncated"`

	// Sidecar maintenance outcomes.
	RepairedDirtyTail bool `json:"repaired_dirty_tail"`
	RepairedQueueTail bool `json:"repaired_queue_tail"`
	// DayFPRepaired is the number of monthly dayfp logs whose torn tail was repaired on
	// first load this round.
	DayFPRepaired  int `json:"dayfp_repaired_months"`
	DirtyCompacted int `json:"dirty_compacted"`
	DirtyRemaining int `json:"dirty_remaining"`
	QueuePending   int `json:"queue_pending"`

	// BySource aggregates checked, located, enqueued, and truncated counts per normalized
	// source id (never chat ids or message text).
	BySource map[string]SourceDiscoverStats `json:"by_source,omitempty"`
}

// SourceDiscoverStats summarizes one discovery round's outcomes for a single KB source.
type SourceDiscoverStats struct {
	Checked   int `json:"checked"`
	Located   int `json:"located"`
	Enqueued  int `json:"enqueued"`
	Truncated int `json:"truncated"`
}

// SummaryLine returns a single-line, privacy-safe summary of the discovery round
// containing round totals and per-source checked/enqueued/truncated counts (never chat
// identifiers or message content).
func (r *DiscoverReport) SummaryLine() string {
	if r == nil {
		return "discover done (nil report)"
	}
	bySrc := "none"
	if len(r.BySource) > 0 {
		keys := make([]string, 0, len(r.BySource))
		for k := range r.BySource {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			st := r.BySource[k]
			parts = append(parts, fmt.Sprintf("%s:checked=%d/enq=%d/trunc=%d", k, st.Checked, st.Enqueued, st.Truncated))
		}
		bySrc = strings.Join(parts, ",")
	}
	return fmt.Sprintf(
		"discover done listed=%d candidates=%d gets=%d checked=%d located=%d days=%d enqueued=%d current_skipped=%d current_backlog_skipped=%d early_stopped=%d delta_mismatch=%d early_stop_unreconciled=%d full_due=%d full_done=%d truncated=%d budget_truncated=%t queue_pending=%d by_source=[%s]",
		r.ListedChats, r.Candidates, r.KBGets, r.ChatsChecked, r.ChatsLocated,
		r.DaysProcessed, r.Enqueued, r.CurrentSkipped, r.CurrentBacklogSkipped,
		r.ChatsEarlyStopped, r.ChatsDeltaMismatch,
		r.ChatsEarlyStopUnreconciled, r.FullReconcileDue, r.FullReconcileDone,
		r.ChatsTruncated, r.BudgetTruncated, r.QueuePending, bySrc,
	)
}

const (
	maxReportErrors = 20

	// planTierActive covers never-scanned, incomplete, resumable, dirty, and list-changed chats.
	planTierActive = 0
	// planTierFullReconcile covers scanned chats due for periodic 28-day full-chain reconciliation
	// (or resuming an interrupted full-chain reconciliation).
	planTierFullReconcile = 1
	// planTierRotationMeta covers scanned chats in tonight's weekly metadata-check bucket.
	planTierRotationMeta = 2

	// minPerRoundChatShares ensures that even when only one source has pending work, a single
	// long chat cannot consume the entire round's day or byte budget when other chats are waiting.
	minPerRoundChatShares = 4

	// fullReconcileOverdueIntervals lets chats enter full-chain reconciliation outside
	// their nightly hash bucket only after at least two full intervals, preserving the
	// bucket's spread through the first interval.
	fullReconcileOverdueIntervals = 2
)

// plannedChat is one candidate after reconciliation planning. Candidates are grouped into
// three work tiers, interleaved round-robin across sources (least-recently-served source
// first), and ordered oldest-checked-first within each source.
type plannedChat struct {
	id            string
	source        string
	tier          int
	fullReconcile bool
	sortTime      time.Time
}

// RunDiscover runs one history discovery and reconciliation round:
//
//  1. self-heal torn sidecar tails and load the merged dirty set + watermarks;
//  2. one full kb.list kind=chats pass; list-source allow-list filtering happens here with
//     zero kb.get calls (preventing budget starvation), and candidates are grouped into three
//     tiers (active work -> 28-day full-chain reconciliation -> 7-day routine metadata check),
//     interleaved round-robin across sources (least-recently-served source first) and ordered
//     oldest-checked-first within each source;
//  3. bounded kb.get meta reads (≤ MaxKBGets) with strict authoritative source filtering
//     and lightweight skip watermarks for out-of-scope sources;
//  4. for growth/first-seen/resume/full-reconcile chats, locateChat walks the prev chain with
//     a per-chat fair day slice of the round budget and a run-scoped monthly fingerprint cache,
//     writing fingerprints and typed queue items with resume checkpoints on truncation without
//     aborting other sources in the same round;
//  5. persist watermarks (advanced only after clean completion or incremental early-stop),
//     compact consumed dirty ids under the scan-start SeenAt snapshot, report.
//
// Fatal setup/list/watermark errors return a non-nil error (the report may be partial);
// per-chat errors are counted in the report and do not abort the round.
func RunDiscover(ctx context.Context, deps DiscoverDeps) (*DiscoverReport, error) {
	if deps.KB == nil {
		return nil, errors.New("history: RunDiscover requires a KBReader")
	}
	if deps.Store == nil {
		return nil, errors.New("history: RunDiscover requires a Store")
	}
	cfg := deps.Config.WithDefaults()
	logf := deps.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	now := cfg.Now
	nowRFC := now.UTC().Format(time.RFC3339Nano)
	rep := &DiscoverReport{
		StartedAt: nowRFC,
		Batch:     cfg.BatchID,
		Shadow:    cfg.Shadow,
		MaxKBGets: cfg.MaxKBGets,
	}
	addError := func(format string, args ...any) {
		rep.ChatErrors++
		if len(rep.Errors) < maxReportErrors {
			rep.Errors = append(rep.Errors, fmt.Sprintf(format, args...))
		}
		logf(format, args...)
	}

	// Singleton sidecars from the Store so the event path and this run share locks/caches.
	dirty := deps.Store.DirtySet()
	queue := deps.Store.TypedQueue()
	fpCache := NewDayFPCache(deps.Store)

	// 1. Torn-tail self-heal before any streaming read.
	if repaired, err := dirty.RepairTornTail(); err != nil {
		return rep, fmt.Errorf("repair dirty log: %w", err)
	} else {
		rep.RepairedDirtyTail = repaired
	}
	if repaired, err := queue.RepairTornTail(); err != nil {
		return rep, fmt.Errorf("repair queue log: %w", err)
	} else {
		rep.RepairedQueueTail = repaired
	}

	// Current-era items are handled by the online lane. With a horizon configured, stop
	// carrying any backlog left by older builds and keep the event log compacted. The skip
	// records retain a distinct reason and contain no chat content in the log line.
	if validHorizon(cfg.Horizon) {
		skipped, serr := queue.SkipPendingEra(EraCurrent, SkipReasonCurrentEra)
		if serr != nil {
			return rep, fmt.Errorf("skip current-era queue items: %w", serr)
		}
		rep.CurrentBacklogSkipped = skipped
		if skipped > 0 {
			logf("history queue: skipped %d pending current-era item(s), reason=%s", skipped, SkipReasonCurrentEra)
		}
	}
	if compacted, kept, cerr := queue.CompactIfNeeded(); cerr != nil {
		logf("history queue: automatic compaction failed: %v", cerr)
	} else if compacted {
		rep.QueueCompacted = true
		logf("history queue: compacted to %d pending item(s)", kept)
	}

	dirtyMap, err := dirty.Merged()
	if err != nil {
		return rep, fmt.Errorf("load dirty set: %w", err)
	}
	rep.DirtyIDs = len(dirtyMap)

	wms, err := deps.Store.Watermarks().Load()
	if err != nil {
		return rep, fmt.Errorf("load watermarks: %w", err)
	}

	// 2. One full chats listing (the adapter pages with limit 200 internally).
	chats, err := deps.KB.ListChats(ctx)
	if err != nil {
		return rep, fmt.Errorf("kb.list chats: %w", err)
	}
	rep.ListedChats = len(chats)
	listed := make(map[string]KBChat, len(chats))
	for _, c := range chats {
		listed[c.ID] = c
	}

	bucket := cfg.Bucket()
	fullBucket := NightBucket(now, cfg.FullReconcileDays)
	rep.RotationBucket = bucket
	planned := map[string]*plannedChat{}
	// consumed collects chat ids the round reconciled or resolved as out-of-scope/gone;
	// their dirty hints are compacted against the scan-start SeenAt snapshot. Declared
	// before planning so list-level source skips can mark consumption too.
	consumed := map[string]bool{}
	planSource := func(id string) string {
		if c, ok := listed[id]; ok && strings.TrimSpace(c.Source) != "" {
			return normalizeSourceKey(c.Source)
		}
		if wm, ok := wms[id]; ok && strings.TrimSpace(wm.Source) != "" {
			return normalizeSourceKey(wm.Source)
		}
		if dr, ok := dirtyMap[id]; ok && strings.TrimSpace(dr.Source) != "" {
			return normalizeSourceKey(dr.Source)
		}
		return ""
	}
	sortTimeFor := func(id string, tier int) time.Time {
		wm, hasWM := wms[id]
		if !hasWM {
			return time.Time{}
		}
		if tier == planTierFullReconcile {
			if t, ok := parseWatermarkTime(lastFullScannedAt(wm)); ok {
				return t
			}
			return time.Time{}
		}
		if t, ok := parseWatermarkTime(wm.CheckedAt); ok {
			return t
		}
		return time.Time{}
	}
	addPlanned := func(id string, tier int, fullReconcile bool) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		p, ok := planned[id]
		if !ok {
			p = &plannedChat{
				id:            id,
				source:        planSource(id),
				tier:          tier,
				fullReconcile: fullReconcile,
				sortTime:      sortTimeFor(id, tier),
			}
			planned[id] = p
			return
		}
		if fullReconcile {
			p.fullReconcile = true
		}
		if tier < p.tier {
			p.tier = tier
			p.sortTime = sortTimeFor(id, tier)
		}
	}
	// markSourceSkip records a lightweight watermark for an out-of-scope source: only
	// Source+CheckedAt, Scanned stays false so opening the allow-list later re-admits it.
	wmsDirty := false
	markSourceSkip := func(id, source string) {
		rep.SourceSkipped++
		wms[id] = ChatWatermark{Source: source, CheckedAt: nowRFC}
		wmsDirty = true
	}
	// sourceFiltered ids must not be re-added by the dirty-id planning loop below: a dirty
	// hint for an out-of-scope chat still has to respect the source allow-list.
	sourceFiltered := map[string]bool{}

	for _, c := range chats {
		inBucket := StableBucket(c.ID, cfg.BucketMod) == bucket
		if inBucket {
			rep.RotationChats++
		}
		// Filter on the list-projected source before spending any kb.get. This
		// prevents a deployment with sources=["openwechat"] from burning the 400-get
		// cap on hundreds of github/lark/mail chats every night.
		if c.Source != "" && !cfg.SourceAllowed(c.Source) {
			markSourceSkip(c.ID, c.Source)
			sourceFiltered[c.ID] = true
			consumed[c.ID] = true
			continue
		}
		// Compatibility for list rows without a source (older Hub / Fixture): a prior
		// meta-stage source filter left a lightweight skip marker; honor it without a get.
		if wm, hasWM := wms[c.ID]; hasWM && !wm.Scanned && wm.Source != "" && !cfg.SourceAllowed(wm.Source) {
			markSourceSkip(c.ID, wm.Source)
			sourceFiltered[c.ID] = true
			consumed[c.ID] = true
			continue
		}
		wm, hasWM := wms[c.ID]
		inFullBucket := StableBucket(c.ID, cfg.FullReconcileDays) == fullBucket
		fullDue := isFullReconcileDue(wm, hasWM, now, cfg.FullReconcileDays, inFullBucket)
		if fullDue {
			rep.FullReconcileDue++
		}
		_, isDirty := dirtyMap[c.ID]
		active := !hasWM ||
			(!wm.Scanned && wm.ResumeDay == "") ||
			(wm.ResumeDay != "" && !wm.ResumeFullScan) ||
			listLastAtChanged(c.Updated, wm.LastAt) ||
			isDirty
		switch {
		case active:
			addPlanned(c.ID, planTierActive, fullDue)
		case fullDue:
			addPlanned(c.ID, planTierFullReconcile, true)
		case inBucket:
			addPlanned(c.ID, planTierRotationMeta, false)
		}
	}
	for id := range dirtyMap {
		if _, ok := listed[id]; ok {
			rep.DirtyHits++
		} else {
			rep.DirtyNotListed++
		}
		// Every dirty id is an active-tier candidate unless planning already filtered it by
		// source; dirty ids absent from the listing are still meta-read directly (and
		// resolved as not-found or source-filtered after kb.get).
		if sourceFiltered[id] {
			continue
		}
		addPlanned(id, planTierActive, false)
	}

	// Track each source's latest reconciled CheckedAt so least-recently-served (and never-
	// reconciled) sources rotate to the front across rounds even under tight budgets.
	sourceLastChecked := map[string]time.Time{}
	for id, wm := range wms {
		if sourceFiltered[id] || (!wm.Scanned && wm.ResumeDay == "") {
			continue
		}
		checked, ok := parseWatermarkTime(wm.CheckedAt)
		if !ok {
			continue
		}
		src := normalizeSourceKey(wm.Source)
		if src == "" {
			src = planSource(id)
		}
		if prev, exists := sourceLastChecked[src]; !exists || checked.After(prev) {
			sourceLastChecked[src] = checked
		}
	}

	ordered := orderPlannedChats(planned, sourceLastChecked)
	rep.Candidates = len(ordered)
	if len(ordered) > cfg.MaxKBGets {
		rep.DeferredGetBudget = len(ordered) - cfg.MaxKBGets
		ordered = ordered[:cfg.MaxKBGets]
	}

	// Track remaining candidates per tier and source so each LocateChat call receives a
	// fair day slice within its tier without letting Tier-2 meta checks shrink Tier-0 slices.
	var tierChats [3]int
	var tierSrcCounts [3]map[string]int
	for t := range tierSrcCounts {
		tierSrcCounts[t] = map[string]int{}
	}
	for _, p := range ordered {
		tierChats[p.tier]++
		tierSrcCounts[p.tier][p.source]++
	}

	// 3+4. Meta reads and location.
	budget := &RunBudget{MaxBytes: cfg.MaxBytesPerNight, MaxDays: cfg.MaxDaysPerNight}
	var cancelErr error
	for _, p := range ordered {
		if err := ctx.Err(); err != nil {
			cancelErr = err
			break
		}
		if !budget.DayAllowed() {
			budget.Truncated = true
			break
		}
		curTierSources := len(tierSrcCounts[p.tier])
		curTierChats := tierChats[p.tier]
		tierChats[p.tier]--
		if tierSrcCounts[p.tier][p.source]--; tierSrcCounts[p.tier][p.source] <= 0 {
			delete(tierSrcCounts[p.tier], p.source)
		}

		meta, gerr := deps.KB.GetChatMeta(ctx, p.id)
		rep.KBGets++
		if gerr != nil {
			if ctx.Err() != nil || errors.Is(gerr, context.Canceled) || errors.Is(gerr, context.DeadlineExceeded) {
				cancelErr = gerr
				break
			}
			if errors.Is(gerr, ErrKBChatNotFound) {
				// The chat vanished from KB: nothing to reconcile; drop its hint.
				consumed[p.id] = true
				continue
			}
			addError("kb.get chat %q: %v", p.id, gerr)
			continue
		}
		if meta.ID == "" {
			meta.ID = p.id
		}
		// Authoritative source filter with no empty-source bypass. The matcher is
		// the configured allow-list (an empty list or "*" allows every source).
		if !cfg.SourceAllowed(meta.Source) {
			markSourceSkip(p.id, meta.Source)
			consumed[p.id] = true
			logf("history: skip chat %q source %q outside allow-list", p.id, meta.Source)
			continue
		}
		rep.ChatsChecked++
		srcKey := safeSummarySourceKey(meta.Source)
		if rep.BySource == nil {
			rep.BySource = map[string]SourceDiscoverStats{}
		}
		srcStats := rep.BySource[srcKey]
		srcStats.Checked++
		rep.BySource[srcKey] = srcStats

		wm, hasWM := wms[p.id]
		// Any non-scanned record must go through location; a Scanned=false
		// lightweight marker or checkpoint must never be mistaken for an unchanged chat.
		lastChanged := !meta.LastAt.IsZero() && !SameInstant(meta.LastAt, wm.LastAt)
		fullScan := p.fullReconcile || wm.ResumeFullScan
		needsLocate := fullScan || !hasWM || !wm.Scanned || wm.ResumeDay != "" || meta.Messages != wm.Messages || lastChanged
		if !needsLocate {
			rep.ChatsUnchanged++
			wms[p.id] = ChatWatermark{
				Source:           meta.Source,
				Messages:         meta.Messages,
				LastAt:           formatInstant(meta.LastAt),
				CheckedAt:        nowRFC,
				Scanned:          true,
				FullScannedAt:    lastFullScannedAt(wm),
				FullCountMatched: wm.FullCountMatched,
				ScanRawMessages:  wm.ScanRawMessages,
			}
			wmsDirty = true
			consumed[p.id] = true
			continue
		}

		chatBudget := &RunBudget{}
		if budget.MaxDays > 0 {
			chatBudget.MaxDays = chatDaySlice(budget.MaxDays-budget.Days, curTierSources, curTierChats)
		}
		if budget.MaxBytes > 0 {
			chatBudget.MaxBytes = chatByteSlice(budget.MaxBytes-budget.Bytes, curTierSources, curTierChats)
		}

		rep.ChatsLocated++
		srcStats.Located++
		rep.BySource[srcKey] = srcStats

		res, lerr := locateChat(ctx, deps.KB, queue, cfg, meta, wm, deps.Covered, chatBudget, fpCache, cfg.BatchID, now, fullScan)
		budget.Days += chatBudget.Days
		budget.Bytes += chatBudget.Bytes
		if lerr != nil {
			if ctx.Err() != nil || errors.Is(lerr, context.Canceled) || errors.Is(lerr, context.DeadlineExceeded) {
				if res != nil && res.DaysScan > 0 {
					rep.NewDays += res.NewDays
					rep.AppendedDays += res.AppendedDays
					rep.UnchangedDays += res.UnchangedDays
					rep.BootstrapSkipped += res.BootstrapSkip
					rep.CurrentSkipped += res.CurrentSkipped
					rep.Enqueued += res.Enqueued
					rep.SupersededDays += res.Superseded
					srcStats.Enqueued += res.Enqueued
					if res.Truncated {
						rep.ChatsTruncated++
						srcStats.Truncated++
					}
					rep.BySource[srcKey] = srcStats
					wms[p.id] = res.WM
					wmsDirty = true
				}
				cancelErr = lerr
				break
			}
			addError("locate chat %q: %v", p.id, lerr)
			continue
		}
		rep.NewDays += res.NewDays
		rep.AppendedDays += res.AppendedDays
		rep.UnchangedDays += res.UnchangedDays
		rep.BootstrapSkipped += res.BootstrapSkip
		rep.CurrentSkipped += res.CurrentSkipped
		rep.Enqueued += res.Enqueued
		rep.SupersededDays += res.Superseded
		srcStats.Enqueued += res.Enqueued
		if res.EarlyStopped {
			rep.ChatsEarlyStopped++
		}
		if res.EarlyStopDeltaMismatch {
			rep.ChatsDeltaMismatch++
		}
		if res.EarlyStopUnreconciled {
			rep.ChatsEarlyStopUnreconciled++
		}
		if fullScan && res.Complete && !res.EarlyStopped && !res.Truncated && !res.StartMissing && !res.ChainGap {
			rep.FullReconcileDone++
		}
		if res.Truncated {
			rep.ChatsTruncated++
			rep.BudgetTruncated = true
			srcStats.Truncated++
		}
		rep.BySource[srcKey] = srcStats
		if res.StartMissing {
			rep.ChatsStartMissing++
		}
		if res.ChainGap {
			rep.ChatsChainGap++
		}
		// Persist the locator's watermark transition (advanced record, resume checkpoint or
		// unchanged prior record).
		wms[p.id] = res.WM
		wmsDirty = true
		if res.Complete && !res.StartMissing && !res.ChainGap {
			// Invariant: the watermark is advanced only after the walk finished cleanly
			// and every fingerprint/queue write is durable (LocateChat fsyncs).
			consumed[p.id] = true
		}
		// A single chat hitting its per-chat day or byte slice saves ResumeDay and yields
		// to the next source/chat rather than aborting the whole round; the round stops only
		// when the run-level budget is exhausted (checked at the top of the next iteration).
	}
	// Budget counters are run-global and authoritative (LocateChat adds each processed day).
	rep.BytesRead = budget.Bytes
	rep.DaysProcessed = budget.Days
	rep.BudgetTruncated = rep.BudgetTruncated || budget.Truncated
	rep.DayFPRepaired = fpCache.RepairCount()

	if cancelErr != nil {
		// Persist completed records and resume checkpoints before returning cancellation so
		// partial round progress and source rotation timestamps are not lost. If the
		// watermark save fails, leave dirty hints untouched just like the normal path.
		watermarksSaved := true
		if wmsDirty {
			if err := deps.Store.Watermarks().Save(wms); err != nil {
				logf("history: save watermarks on cancel: %v", err)
				watermarksSaved = false
			}
		}
		if watermarksSaved && len(consumed) > 0 {
			consumedSnapshot := make(map[string]string, len(consumed))
			for id := range consumed {
				consumedSnapshot[id] = dirtyMap[id].SeenAt
			}
			if kept, removed, err := dirty.Compact(consumedSnapshot); err == nil {
				rep.DirtyRemaining = kept
				rep.DirtyCompacted = removed
			}
		}
		rep.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		return rep, cancelErr
	}

	// 5. Persist watermarks (advanced/resume/skip entries all live in the map).
	if err := deps.Store.Watermarks().Save(wms); err != nil {
		return rep, fmt.Errorf("save watermarks: %w", err)
	}

	// Compact the dirty set against the scan-start SeenAt snapshot so a hint that arrived
	// during this round for an already-consumed chat is preserved.
	consumedSnapshot := make(map[string]string, len(consumed))
	for id := range consumed {
		consumedSnapshot[id] = dirtyMap[id].SeenAt
	}
	kept, removed, err := dirty.Compact(consumedSnapshot)
	if err != nil {
		return rep, fmt.Errorf("compact dirty set: %w", err)
	}
	rep.DirtyRemaining = kept
	rep.DirtyCompacted = removed

	if compacted, kept, cerr := queue.CompactIfNeeded(); cerr != nil {
		logf("history queue: end-of-round compaction failed: %v", cerr)
	} else if compacted {
		rep.QueueCompacted = true
		logf("history queue: compacted to %d pending item(s)", kept)
	}
	pending, err := queue.PendingCount()
	if err != nil {
		return rep, fmt.Errorf("count queue pending: %w", err)
	}
	rep.QueuePending = pending
	rep.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return rep, nil
}

// listLastAtChanged compares a kb.list chat entry's Updated (last_at projection) with the
// watermark's stamped last_at. A missing stamp means "unknown" and is treated as changed so
// the meta read decides; a zero list time never forces a check by itself.
func listLastAtChanged(listUpdated time.Time, stampedLastAt string) bool {
	if listUpdated.IsZero() {
		return false
	}
	if strings.TrimSpace(stampedLastAt) == "" {
		return true
	}
	return !SameInstant(listUpdated, stampedLastAt)
}

// lastFullScannedAt returns the timestamp of the chat's last completed full-chain walk.
// Legacy Scanned records written before FullScannedAt existed fall back to CheckedAt
// because earlier builds always walked the full chain.
func lastFullScannedAt(wm ChatWatermark) string {
	if s := strings.TrimSpace(wm.FullScannedAt); s != "" {
		return s
	}
	if wm.Scanned {
		return strings.TrimSpace(wm.CheckedAt)
	}
	return ""
}

// isFullReconcileDue reports whether a chat should enter periodic full-chain reconciliation
// in this round: continuing an interrupted full reconcile, landing in tonight's full-reconcile
// bucket once at least fullDays UTC calendar days have elapsed, or reaching two full intervals
// for the overdue fallback outside the nightly bucket.
func isFullReconcileDue(wm ChatWatermark, hasWM bool, now time.Time, fullDays int, inFullBucket bool) bool {
	if !hasWM || fullDays <= 0 {
		return false
	}
	if wm.ResumeDay != "" && wm.ResumeFullScan {
		return true
	}
	if !wm.Scanned || wm.ResumeDay != "" {
		return false
	}
	lastFull, ok := parseWatermarkTime(lastFullScannedAt(wm))
	if !ok {
		return inFullBucket
	}
	ageDays := utcDayNumber(now) - utcDayNumber(lastFull)
	if ageDays >= int64(fullDays*fullReconcileOverdueIntervals) {
		return true
	}
	return inFullBucket && ageDays >= int64(fullDays)
}

// orderPlannedChats arranges candidates by work tier (active -> full-reconcile -> weekly
// metadata check), interleaving round-robin across sources within each tier (least-recently-
// served source first, tie-breaking by source name) and ordering oldest-checked-first within
// each source (never-checked first, tie-breaking by chat id).
func orderPlannedChats(planned map[string]*plannedChat, sourceLastChecked map[string]time.Time) []*plannedChat {
	var byTier [3]map[string][]*plannedChat
	for _, p := range planned {
		t := p.tier
		if t < 0 || t >= len(byTier) {
			t = planTierRotationMeta
		}
		if byTier[t] == nil {
			byTier[t] = map[string][]*plannedChat{}
		}
		byTier[t][p.source] = append(byTier[t][p.source], p)
	}

	out := make([]*plannedChat, 0, len(planned))
	for t := range byTier {
		groups := byTier[t]
		if len(groups) == 0 {
			continue
		}
		sources := make([]string, 0, len(groups))
		for src, list := range groups {
			sort.Slice(list, func(i, j int) bool {
				if !list[i].sortTime.Equal(list[j].sortTime) {
					return list[i].sortTime.Before(list[j].sortTime)
				}
				return list[i].id < list[j].id
			})
			sources = append(sources, src)
		}
		sort.Slice(sources, func(i, j int) bool {
			ti := sourceLastChecked[sources[i]]
			tj := sourceLastChecked[sources[j]]
			if !ti.Equal(tj) {
				return ti.Before(tj)
			}
			return sources[i] < sources[j]
		})
		for idx := 0; ; idx++ {
			added := false
			for _, src := range sources {
				list := groups[src]
				if idx < len(list) {
					out = append(out, list[idx])
					added = true
				}
			}
			if !added {
				break
			}
		}
	}
	return out
}

// fairBudgetSlice divides a remaining round budget (days or bytes) so every remaining
// source gets a turn and no single chat can consume the entire round budget when other
// chats are waiting.
func fairBudgetSlice(remaining, remainingSources, remainingChats int) int {
	if remaining <= 0 {
		return 0
	}
	shares := remainingSources
	if singleSourceShares := min(remainingChats, minPerRoundChatShares); singleSourceShares > shares {
		shares = singleSourceShares
	}
	if shares <= 1 {
		return remaining
	}
	return max(1, remaining/shares)
}

// chatDaySlice returns the day budget granted to one LocateChat call.
func chatDaySlice(remainingDays, remainingSources, remainingChats int) int {
	return fairBudgetSlice(remainingDays, remainingSources, remainingChats)
}

// chatByteSlice returns the byte budget granted to one LocateChat call.
func chatByteSlice(remainingBytes, remainingSources, remainingChats int) int {
	return fairBudgetSlice(remainingBytes, remainingSources, remainingChats)
}
