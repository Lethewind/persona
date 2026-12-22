package durablehistory

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// historyDeltaLimit bounds one after_seq catch-up page. The source's forward page cap is 500 items; asking for
	// no more keeps the delta small even when the newest page itself is a multi-turn, unfolded read.
	historyDeltaLimit = 500
	// historyDeltaMaxPages bounds one incremental catch-up. A conversation that grew beyond two forward pages is a
	// bulk import, not an active-turn delta: the reader falls back to the ordinary source page read.
	historyDeltaMaxPages = 2
	// historyDeltaTimeout bounds one catch-up's source and store work, including a shared reference for readers that
	// joined it.
	historyDeltaTimeout = historyPersistTimeout
	// historyDeltaCoalesce batches consecutive revision and item hints for the same active conversation before one
	// incremental catch-up runs.
	historyDeltaCoalesce = 100 * time.Millisecond
)

const (
	deltaPersisted = iota
	deltaFallback
	deltaSourceError
	deltaPersistError
)

type deltaResult struct {
	kind           int
	updated        *db.ConversationHistory
	err            error
	change         uint64
	revision       int64
	end            int
	page           Page
	summaryPending bool
	// commitPending reports that the source page ended in live projections above committed_to_seq, so only the
	// committed prefix was persisted and the conversation must stay dirty pending a later sync.
	commitPending bool
}

// newestHistoryRead says whether p asks for the newest page of a conversation (the folded transcript view), which
// can be built from a small incremental delta. Older windows and strict exports keep their direct source reads.
func newestHistoryRead(p Params) bool {
	return p.Before == nil && p.After == nil && p.Through == nil && !p.Strict
}

func deltaFlightKey(ctx context.Context, machine, sid, history string, tail int) string {
	return machine + "\x00" + sid + "\x00" + history + "\x00" + strconv.Itoa(tail) +
		"\x00" + strconv.FormatBool(ctx.Value(histguard.LogicalSourceKey{}) != nil) +
		"\x00" + strconv.FormatBool(ctx.Value(histguard.LogicalHistoryOnlyKey{}) != nil)
}

// catchUpHistoryDelta coalesces one incremental after_seq catch-up for the stored generation and tail of h. Concurrent
// readers and the background wake for the same conversation share the source RPC, the store transaction, and the
// updated record.
func (c *Component) catchUpHistoryDelta(ctx context.Context, st PageStore, machine, sid string, h *db.ConversationHistory) deltaResult {
	if h == nil || h.History == "" || h.TailSeq == nil || *h.TailSeq <= 0 {
		return deltaResult{kind: deltaFallback}
	}
	key := deltaFlightKey(ctx, machine, sid, h.History, *h.TailSeq)
	flight := c.history.deltaSync.DoChan(key, func() (any, error) {
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyDeltaTimeout)
		defer cancel()
		if run := c.host.RunCtx(); run != nil && run.Done() != nil {
			stop := context.AfterFunc(run, cancel)
			defer stop()
		}
		return c.runHistoryDelta(opCtx, st, machine, sid, h), nil
	})
	select {
	case <-ctx.Done():
		return deltaResult{kind: deltaSourceError, err: ctx.Err()}
	case res := <-flight:
		if res.Err != nil {
			return deltaResult{kind: deltaSourceError, err: res.Err}
		}
		out, ok := res.Val.(deltaResult)
		if !ok {
			return deltaResult{kind: deltaFallback}
		}
		return out
	}
}

func (c *Component) runHistoryDelta(ctx context.Context, st PageStore, machine, sid string, h *db.ConversationHistory) deltaResult {
	k := searchKey{machine, sid}
	c.history.mu.Lock()
	change := c.history.changes[k]
	c.history.mu.Unlock()
	revision := int64(0)
	if cur, known := c.host.ListedSession(ctx, machine, sid); known {
		revision = cur.Rev
	}
	tail := *h.TailSeq
	after := tail
	through := tail
	var items []proto.Item
	var sourcePages []Page
	finished := false
	for pageIndex := 0; pageIndex < historyDeltaMaxPages; pageIndex++ {
		page, err := c.SharedRead(ctx, machine, map[string]any{
			"session_id": sid, "after_seq": after, "limit": historyDeltaLimit, "lazy_images": true,
		})
		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			return deltaResult{kind: deltaSourceError, err: err}
		}
		sourcePages = append(sourcePages, page)
		if page.History != h.History || page.ClearFloorSeq != nil {
			return deltaResult{kind: deltaFallback}
		}
		if page.ToSeq != nil && *page.ToSeq < after {
			return deltaResult{kind: deltaFallback} // the source end moved backwards: a rewind or truncation
		}
		if page.FromSeq != nil && (*page.FromSeq < 0 || *page.FromSeq != after) {
			return deltaResult{kind: deltaFallback} // a gap, overlap or foreign numbering cannot be trusted for a delta
		}
		for _, it := range page.Items {
			if it.ID == "" || it.Seq <= after || (page.ToSeq != nil && it.Seq > *page.ToSeq) {
				return deltaResult{kind: deltaFallback}
			}
		}
		end := page.endSeq()
		if page.ToSeq == nil && len(page.Items) == 0 {
			end = after
		}
		if end < after {
			return deltaResult{kind: deltaFallback}
		}
		items = append(items, page.Items...)
		through = end
		if !page.MoreAfter {
			finished = true
			break
		}
		if end <= after {
			return deltaResult{kind: deltaFallback} // a non-advancing cursor is overflow, not progress
		}
		after = end
	}
	if !finished {
		return deltaResult{kind: deltaFallback} // more than bounded delta pages remain
	}
	// Bound the delta to the committed contiguous prefix. Projection items above the watermark are kept out of the
	// write and the logical end; the live reader still gets them from the source answer.
	commit := maxCommittedWatermark(sourcePages...)
	kept, capThrough, fullyCommitted := committedPersistPrefix(items, commit, through)
	commitPending := commit != nil && !fullyCommitted
	fromSeq, toSeq := tail, capThrough
	if commit != nil && !fullyCommitted && (len(kept) == 0 || capThrough <= tail) {
		// Nothing newly committed in this catch-up: do not write, and leave the conversation pending.
		return deltaResult{kind: deltaPersisted, end: tail, commitPending: true}
	}
	merged := Page{Items: kept, History: h.History, FromSeq: &fromSeq, ToSeq: &toSeq, CommittedToSeq: commit}
	updated, kind, summaryPending, err := c.persistHistoryDelta(ctx, st, machine, sid, h, merged, revision, fullyCommitted)
	if kind != deltaPersisted {
		return deltaResult{kind: kind, err: err}
	}
	return deltaResult{kind: deltaPersisted, updated: updated, change: change, revision: revision, end: capThrough,
		page: merged, summaryPending: summaryPending, commitPending: commitPending}
}

// persistHistoryDelta stores the small forward delta as it arrived, without the full-text item upgrades of a full
// page store: a newest-page reader gets its folded page from Postgres promptly, and truncated items upgrade behind it.
func (c *Component) persistHistoryDelta(ctx context.Context, st PageStore, machine, sid string, h *db.ConversationHistory, page Page, revision int64, tail bool) (*db.ConversationHistory, int, bool, error) {
	persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyPersistTimeout)
	defer cancel()
	if run := c.host.RunCtx(); run != nil && run.Done() != nil {
		if err := run.Err(); err != nil {
			return nil, deltaPersistError, false, err
		}
		stop := context.AfterFunc(run, cancel)
		defer stop()
	}
	if err := c.host.ConversationAvailable(persistCtx, machine, sid); err != nil {
		if errors.Is(err, db.ErrConversationDeleted) {
			return nil, deltaFallback, false, err
		}
		return nil, deltaPersistError, false, err
	}
	items := append([]proto.Item(nil), page.Items...)
	for i := range items {
		if items[i].ID == "" {
			return nil, deltaFallback, false, errors.New("source item has no stable identity")
		}
	}
	release, ok := c.history.persisting.TryAcquire(searchKey{machine, sid})
	if !ok {
		return nil, deltaFallback, false, nil
	}
	defer release(c.Wake)
	from, through := *page.FromSeq, *page.ToSeq
	latest, err := st.ConversationHistory(persistCtx, machine, sid)
	if err != nil {
		c.host.Logf("assistant: read durable history before delta: %v", err)
		return nil, deltaFallback, false, err
	}
	if latest == nil || latest.History != h.History {
		return nil, deltaFallback, false, nil
	}
	if latest.TailSeq != nil && *latest.TailSeq > through {
		return nil, deltaFallback, false, nil // a concurrent writer already moved further; never lower the stored tail
	}
	err = st.PutConversationPage(persistCtx, db.ConversationPage{
		MachineID: machine, SessionID: sid, History: h.History, ExpectedHistory: h.History,
		Revision: revision, FromSeq: from, ThroughSeq: through, Tail: tail, Items: items,
	})
	if err != nil {
		if errors.Is(err, db.ErrConversationHistoryChanged) {
			return nil, deltaFallback, false, err
		}
		c.host.Logf("assistant: persist history delta: %v", err)
		return nil, deltaPersistError, false, err
	}
	updated, err := st.ConversationHistory(persistCtx, machine, sid)
	if err != nil {
		c.host.Logf("assistant: read durable history after delta: %v", err)
		return nil, deltaFallback, false, err
	}
	if updated == nil || updated.History != h.History || updated.Revision != revision {
		return nil, deltaFallback, false, nil
	}
	// A delta that claims the full tail must still observe a non-nil tail_seq. A partial (non-tail) delta at a
	// higher revision is reconciled by the store: the revision advance clears the old tail proof, so TailSeq is
	// nil even though the write landed. Accept that only when the committed span this delta added is continuously
	// covered; otherwise the delta did not establish a trustworthy prefix and the caller falls back.
	if updated.TailSeq == nil {
		if tail {
			return nil, deltaFallback, false, nil
		}
		if page.FromSeq == nil || page.ToSeq == nil || !logread.Covers(updated.Coverage, *page.FromSeq, *page.ToSeq) {
			return nil, deltaFallback, false, nil
		}
	}
	summaryPending := false
	if err := c.refreshDeltaSummary(persistCtx, st, machine, sid, page); err != nil {
		// The delta is committed; an optional summary refresh must not discard it. Leave dirty/probe state
		// untouched and wake the background sync so a later Sync can rebuild the summary.
		c.host.Logf("assistant: refresh durable history summary after delta: %v", err)
		summaryPending = true
	}
	return updated, deltaPersisted, summaryPending, nil
}

// refreshDeltaSummary rebuilds the handoff summary when this delta invalidated it with a compaction boundary, as the
// full page sync does. Without it a compact delta clears summary_known, then the cleared dirty/probe state lets the
// next Sync take its complete-history early exit and leave handoffs on the live source until a later probe.
func (c *Component) refreshDeltaSummary(ctx context.Context, st PageStore, machine, sid string, page Page) error {
	compact := false
	for _, it := range page.Items {
		if it.Compact != nil {
			compact = true
			break
		}
	}
	if !compact {
		return nil
	}
	fresh, err := st.ConversationHistory(ctx, machine, sid)
	if err != nil || fresh == nil {
		return err
	}
	if fresh.SummaryKnown {
		return nil
	}
	var handoff historyHandoffAnswer
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = c.Source(cctx, machine, assistantwire.DeviceAssistantHandoff, map[string]any{"session_id": sid}, &handoff)
	cancel()
	if err != nil {
		return err
	}
	// The summary is read separately; fence a rewrite between the page and summary reads.
	cctx, cancel = context.WithTimeout(ctx, 10*time.Second)
	generation, verifyErr := c.Generation(cctx, machine, sid, intValue(fresh.TailSeq))
	cancel()
	if verifyErr != nil {
		return verifyErr
	}
	if generation != fresh.History {
		return db.ErrConversationHistoryChanged
	}
	return putHistorySummary(ctx, st, machine, sid, fresh.History, fresh.Revision, fresh.TailSeq, textfmt.ClipHandoffSummaryBytes(handoff.Summary, textfmt.HandoffSummaryMaxBytes))
}

// noteDeltaSynced clears the dirty changes observed by a successful delta without erasing changes that arrived while
// the source RPC ran, and records the source contact as the conversation's latest probe.
func (c *Component) noteDeltaSynced(k searchKey, change uint64, revision int64) {
	now := c.historyNow()
	c.history.mu.Lock()
	if c.history.checked == nil {
		c.history.checked = map[searchKey]uint64{}
	}
	if change > c.history.checked[k] {
		c.history.checked[k] = change
	}
	if c.history.probed == nil {
		c.history.probed = map[searchKey]time.Time{}
	}
	c.history.probed[k] = now
	if r, ok := c.history.retry[k]; ok && r.revision <= revision && r.change <= change {
		delete(c.history.retry, k)
	}
	c.history.mu.Unlock()
}

func deltaItemNeedsUpgrade(it proto.Item) bool {
	return (it.FullSize > 0 && it.FullSize <= logwire.MaxItemBytes) || (it.FullSize == 0 && isIncompleteExternalToolRow(it))
}

// startDeltaUpgrade completes truncated delta items behind the answer, through the same single store per
// conversation and pressure guard as any other background page store.
func (c *Component) startDeltaUpgrade(ctx context.Context, st PageStore, machine, sid string, updated *db.ConversationHistory, res deltaResult) {
	if updated == nil {
		return
	}
	// Replay complete seq groups that need a payload upgrade. Dropping a same-seq sibling would renumber its
	// position from zero in prepareConversationPageRows and collide with the omitted block; a seq group containing a
	// compact boundary is skipped entirely because replaying that boundary would clear the summary just refreshed.
	needsUpgrade := map[int]bool{}
	hasCompact := map[int]bool{}
	for _, it := range res.page.Items {
		if it.Compact != nil {
			hasCompact[it.Seq] = true
		}
		if deltaItemNeedsUpgrade(it) {
			needsUpgrade[it.Seq] = true
		}
	}
	upgradeItems := make([]proto.Item, 0, len(res.page.Items))
	for _, it := range res.page.Items {
		if needsUpgrade[it.Seq] && !hasCompact[it.Seq] {
			upgradeItems = append(upgradeItems, it)
		}
	}
	if len(upgradeItems) == 0 {
		return
	}
	// The delta was already stored with the new tail. Mark this payload-only store as not proving the end, so a
	// concurrent newer delta's tail can never be moved backwards by an older upgrade.
	page := res.page
	page.Items = upgradeItems
	page.MoreAfter = true
	_ = c.historyRememberLater(ctx, st, machine, sid, updated, Params{SessionID: sid, LazyImages: true}, page, res.revision)
}

// promptDeltaSync schedules one coalesced background delta pass for the conversations named by a node hint. The pass
// runs on the host's run context, so a canceled service stops it.
func (c *Component) promptDeltaSync(keys []searchKey) {
	if len(keys) == 0 {
		return
	}
	run := c.host.RunCtx()
	if run != nil && run.Err() != nil {
		return
	}
	c.history.mu.Lock()
	if c.history.deltaPending == nil {
		c.history.deltaPending = map[searchKey]struct{}{}
	}
	added := false
	for _, k := range keys {
		if k.machine == "" || k.session == "" {
			continue
		}
		if _, ok := c.history.deltaPending[k]; !ok {
			c.history.deltaPending[k] = struct{}{}
			added = true
		}
	}
	start := added && !c.history.deltaWorker
	if start {
		c.history.deltaWorker = true
	}
	c.history.mu.Unlock()
	if start {
		go c.deltaWorker()
	}
}

func (c *Component) deltaWorker() {
	var done <-chan struct{}
	if run := c.host.RunCtx(); run != nil {
		done = run.Done()
	}
	timer := time.NewTimer(historyDeltaCoalesce)
	defer timer.Stop()
	first := true
	for {
		if first {
			first = false
		} else {
			timer.Reset(historyDeltaCoalesce)
		}
		select {
		case <-done:
			c.stopDeltaWorker()
			return
		case <-timer.C:
		}
		c.history.mu.Lock()
		pending := c.history.deltaPending
		c.history.deltaPending = nil
		c.history.mu.Unlock()
		for k := range pending {
			if done != nil {
				select {
				case <-done:
					c.stopDeltaWorker()
					return
				default:
				}
			}
			c.syncActiveConversationDelta(k)
		}
		c.history.mu.Lock()
		if len(c.history.deltaPending) == 0 {
			c.history.deltaWorker = false
			c.history.mu.Unlock()
			return
		}
		c.history.mu.Unlock()
	}
}

func (c *Component) stopDeltaWorker() {
	c.history.mu.Lock()
	c.history.deltaWorker = false
	c.history.deltaPending = nil
	c.history.mu.Unlock()
}

func (c *Component) syncActiveConversationDelta(k searchKey) {
	run := c.host.RunCtx()
	if run == nil {
		run = context.Background()
	}
	ctx, cancel := context.WithTimeout(run, historyDeltaTimeout)
	defer cancel()
	if ctx.Err() != nil || c.history.pressure.Holding(c.historyNow()) {
		return
	}
	if c.MachineOffline(ctx, k.machine) {
		return
	}
	listed, ok := c.host.ListedSession(ctx, k.machine, k.session)
	if !ok || !listed.Assistant || listed.PaneID != "" || listed.IsDeleted() || listed.Rev <= 0 {
		return
	}
	if c.host.Shadows(ctx)(k.machine, k.session) {
		return
	}
	if err := c.host.ConversationAvailable(ctx, k.machine, k.session); err != nil {
		return
	}
	st := c.DB(ctx)
	if st == nil {
		return
	}
	_, force, idle := c.historyState(k, listed, c.historyNow())
	if idle || !force {
		return
	}
	h, err := st.ConversationHistory(ctx, k.machine, k.session)
	if err != nil {
		c.noteDeltaFailure(k, listed, err)
		return
	}
	if h == nil || h.History == "" || h.TailSeq == nil || *h.TailSeq <= 0 {
		c.Wake()
		return
	}
	if h.Revision == listed.Rev && !c.dirty(k) {
		return
	}
	if c.history.pressure.Holding(c.historyNow()) {
		return
	}
	res := c.catchUpHistoryDelta(ctx, st, k.machine, k.session, h)
	switch res.kind {
	case deltaPersisted:
		if res.updated == nil {
			c.Wake()
			return
		}
		if err := c.host.ObserveLogical(ctx, k.machine, k.session, h.History, res.updated.History, res.end, res.revision); err != nil {
			c.noteDeltaFailure(k, listed, err)
			c.Wake()
			return
		}
		c.startDeltaUpgrade(ctx, st, k.machine, k.session, res.updated, res)
		if hook, ok := c.host.(interface {
			AfterHistorySync(context.Context, PageStore, string, proto.Session)
		}); ok {
			hook.AfterHistorySync(ctx, st, k.machine, listed)
		}
		if res.commitPending {
			// Only the committed prefix landed; the live projection tail is not yet exported. Do not clear the
			// change as synced: wake the sweep so a later pass settles the replacement.
			c.Wake()
			return
		}
		if res.summaryPending {
			c.Wake()
		} else {
			c.noteDeltaSynced(k, res.change, res.revision)
		}
	case deltaFallback:
		c.Wake()
	case deltaSourceError, deltaPersistError:
		c.noteDeltaFailure(k, listed, res.err)
	}
}

func (c *Component) noteDeltaFailure(k searchKey, listed proto.Session, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	now := c.historyNow()
	c.history.mu.Lock()
	if c.history.retry == nil {
		c.history.retry = map[searchKey]historyRetry{}
	}
	c.history.retry[k] = historyRetry{until: now.Add(time.Minute), revision: listed.Rev, change: c.history.changes[k]}
	c.history.mu.Unlock()
	if !errors.Is(err, ErrGenerationUnavailable) {
		c.host.Logf("assistant: synchronize durable conversation: %v", err)
	}
}
