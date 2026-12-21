package views

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Background importance judgment for chat timeline highlights (#18813):
//   - Only runs when Assistant Labs switch `timeline_highlights` is enabled.
//   - Phase A covers Assistant conversations; Agent sessions keep zero-cost deterministic marks.
//   - New turns run asynchronously after settle; opening an older conversation asynchronously
//     backfills up to the most recent 40 unjudged turns in small batches (8 per call).
//   - Results (including empty marks) persist in Postgres `timeline_turn_judgments`, so reads
//     never wait on the model and rewind / in-place edits invalidate automatically.

const (
	TimelineImportancePromptVer     = 2
	timelineImportanceBackfillMax   = 40
	TimelineImportanceBatchSize     = 8
	timelineImportanceMaxParallel   = 2
	timelineImportanceCallTimeout   = 60 * time.Second // one model call; CLI launchers spend seconds just starting (#36161)
	timelineImportanceMaxRetries    = 2
	timelineImportanceRetention     = 90 * 24 * time.Hour
	timelineImportancePruneEvery    = 24 * time.Hour
	timelineImportanceCooldown      = 2 * time.Minute
	timelineImportanceSingleMax     = 256
	timelineImportanceBatchMax      = 768
	timelineImportanceEventDelay    = time.Second
	timelineImportanceSkippedMaxSes = 512

	// timelineImportanceJobTimeout bounds one job: the wait for a slot plus every attempt of its model calls. It
	// leaves room for all attempts of one call, so the last retry is not cut short by the job's own deadline.
	timelineImportanceJobTimeout = (timelineImportanceMaxRetries+1)*timelineImportanceCallTimeout + time.Minute

	timelineAskHeadRunes    = 350
	timelineAskTailRunes    = 250
	timelineAnswerHeadRunes = 500
	timelineAnswerTailRunes = 400
	timelineCardMaxRunes    = 120
	timelinePrevAskRunes    = 60
	timelinePrevAnsRunes    = 90
	timelinePrevMaxRunes    = 300
	timelineReasonMaxRunes  = 60
)

type timelineTurnJudgmentStore interface {
	TimelineTurnJudgments(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, history string) (map[proto.UserInputItemID]db.TimelineTurnJudgment, error)
	UpsertTimelineTurnJudgments(ctx context.Context, rows []db.TimelineTurnJudgment) error
	PruneTimelineTurnJudgments(ctx context.Context, cutoff time.Time) (int64, error)
}

var _ timelineTurnJudgmentStore = (*db.DB)(nil)

type timelineImportanceChatModel interface {
	Chat(context.Context, ai.Request) (ai.Reply, error)
}

type timelineImportanceJob struct {
	machine     wireids.MachineID
	session     wireids.SessionID
	wantHistory string
	missingIDs  []proto.UserInputItemID
	backfill    bool
}

type timelineImportanceSkipped struct {
	history string
	ids     map[proto.UserInputItemID]bool
}

type timelineImportanceWorkerBook struct {
	mu        sync.Mutex
	running   map[string]bool
	dirty     map[string]timelineImportanceJob
	cooldown  map[string]time.Time
	skipped   map[string]timelineImportanceSkipped
	sem       chan struct{}
	lastPrune time.Time
	wg        sync.WaitGroup
}

type timelineHighlightsNotifications struct {
	mu      sync.Mutex
	pending map[string]bool
}

func (c *Component) timelineImportanceModel() timelineImportanceChatModel {
	if c.timelineImportanceChat != nil {
		return c.timelineImportanceChat
	}
	return c.host.TimelineImportancePurposeModel()
}

func timelineImportanceWorkerKey(machine wireids.MachineID, session wireids.SessionID) string {
	return string(machine) + "\x00" + string(session)
}

func (b *timelineImportanceWorkerBook) acquireSlot(ctx context.Context) bool {
	b.mu.Lock()
	if b.sem == nil {
		b.sem = make(chan struct{}, timelineImportanceMaxParallel)
	}
	sem := b.sem
	b.mu.Unlock()
	select {
	case sem <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (b *timelineImportanceWorkerBook) releaseSlot() {
	b.mu.Lock()
	sem := b.sem
	b.mu.Unlock()
	if sem != nil {
		<-sem
	}
}

func (b *timelineImportanceWorkerBook) isRunning(machine wireids.MachineID, session wireids.SessionID) bool {
	key := timelineImportanceWorkerKey(machine, session)
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running[key]
}

func (b *timelineImportanceWorkerBook) inCooldown(machine wireids.MachineID, session wireids.SessionID, now time.Time) bool {
	key := timelineImportanceWorkerKey(machine, session)
	b.mu.Lock()
	defer b.mu.Unlock()
	until, ok := b.cooldown[key]
	return ok && now.Before(until)
}

func (b *timelineImportanceWorkerBook) noteFailure(machine wireids.MachineID, session wireids.SessionID, now time.Time) {
	key := timelineImportanceWorkerKey(machine, session)
	b.mu.Lock()
	if b.cooldown == nil {
		b.cooldown = map[string]time.Time{}
	}
	b.cooldown[key] = now.Add(timelineImportanceCooldown)
	b.mu.Unlock()
}

func (b *timelineImportanceWorkerBook) clearCooldown(machine wireids.MachineID, session wireids.SessionID) {
	key := timelineImportanceWorkerKey(machine, session)
	b.mu.Lock()
	delete(b.cooldown, key)
	b.mu.Unlock()
}

func (b *timelineImportanceWorkerBook) isSkipped(machine wireids.MachineID, session wireids.SessionID, history string, id proto.UserInputItemID) bool {
	if history == "" || id == "" {
		return false
	}
	key := timelineImportanceWorkerKey(machine, session)
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.skipped[key]
	return ok && entry.history == history && entry.ids[id]
}

// markSkipped records turn IDs that could not be judged during backfill for this history
// (outside the bounded read window, empty/image-only turns, silent rounds, or omitted by the
// batch model) so subsequent highlights=1 reads stop re-enqueuing backfill in a loop.
// Returns true if at least one new ID was added.
func (b *timelineImportanceWorkerBook) markSkipped(machine wireids.MachineID, session wireids.SessionID, history string, ids []proto.UserInputItemID) bool {
	if history == "" || len(ids) == 0 {
		return false
	}
	key := timelineImportanceWorkerKey(machine, session)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.skipped == nil {
		b.skipped = map[string]timelineImportanceSkipped{}
	}
	if _, exists := b.skipped[key]; !exists && len(b.skipped) >= timelineImportanceSkippedMaxSes {
		clear(b.skipped)
	}
	entry := b.skipped[key]
	if entry.history != history || entry.ids == nil {
		entry = timelineImportanceSkipped{history: history, ids: map[proto.UserInputItemID]bool{}}
	}
	added := false
	for _, id := range ids {
		if id != "" && !entry.ids[id] {
			entry.ids[id] = true
			added = true
		}
	}
	// Bound memory per session to recent backfill windows.
	if len(entry.ids) > timelineImportanceBackfillMax*4 {
		trimmed := make(map[proto.UserInputItemID]bool, len(ids))
		for _, id := range ids {
			if id != "" {
				trimmed[id] = true
			}
		}
		entry.ids = trimmed
	}
	b.skipped[key] = entry
	return added
}

func (b *timelineImportanceWorkerBook) unskipItem(machine wireids.MachineID, session wireids.SessionID, history string, id proto.UserInputItemID) {
	if history == "" || id == "" {
		return
	}
	key := timelineImportanceWorkerKey(machine, session)
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.skipped[key]
	if ok && entry.history == history {
		delete(entry.ids, id)
	}
}

func mergeTimelineImportanceJobs(prev, next timelineImportanceJob) timelineImportanceJob {
	out := next
	out.backfill = prev.backfill || next.backfill
	if len(prev.missingIDs) > 0 {
		seen := make(map[proto.UserInputItemID]bool, len(prev.missingIDs)+len(next.missingIDs))
		merged := make([]proto.UserInputItemID, 0, len(prev.missingIDs)+len(next.missingIDs))
		for _, id := range prev.missingIDs {
			if !seen[id] {
				seen[id] = true
				merged = append(merged, id)
			}
		}
		for _, id := range next.missingIDs {
			if !seen[id] {
				seen[id] = true
				merged = append(merged, id)
			}
		}
		out.missingIDs = merged
	}
	return out
}

func (c *Component) enqueueTimelineImportanceJob(job timelineImportanceJob) bool {
	key := timelineImportanceWorkerKey(job.machine, job.session)
	b := &c.timelineImportanceWorkers
	b.mu.Lock()
	if b.running[key] {
		if prev, ok := b.dirty[key]; ok {
			b.dirty[key] = mergeTimelineImportanceJobs(prev, job)
		} else {
			if b.dirty == nil {
				b.dirty = map[string]timelineImportanceJob{}
			}
			b.dirty[key] = job
		}
		b.mu.Unlock()
		return true
	}
	if b.running == nil {
		b.running = map[string]bool{}
	}
	b.running[key] = true
	b.wg.Add(1)
	b.mu.Unlock()
	go c.runTimelineImportanceJob(job)
	return true
}

func (c *Component) runTimelineImportanceJob(job timelineImportanceJob) {
	defer c.timelineImportanceWorkers.wg.Done()
	key := timelineImportanceWorkerKey(job.machine, job.session)
	for {
		ctx, cancel := context.WithTimeout(c.host.RunCtx(), timelineImportanceJobTimeout)
		if c.timelineImportanceWorkers.acquireSlot(ctx) {
			c.executeTimelineImportanceJob(ctx, job)
			c.timelineImportanceWorkers.releaseSlot()
		}
		cancel()

		b := &c.timelineImportanceWorkers
		b.mu.Lock()
		next, hasDirty := b.dirty[key]
		if hasDirty {
			delete(b.dirty, key)
			b.mu.Unlock()
			job = next
			continue
		}
		delete(b.running, key)
		b.mu.Unlock()
		return
	}
}

// TimelineImportanceTurnSettled runs after an assistant turn finishes and settles.
func (c *Component) TimelineImportanceTurnSettled(ctx context.Context, machine, sid string) {
	if !c.host.TimelineHighlightsEnabled(ctx) {
		return
	}
	if _, durable := c.host.Store().(timelineTurnJudgmentStore); !durable {
		return
	}
	sess, ok := c.host.DecoratedSession(machine, sid)
	if !ok {
		sess, ok = c.host.Session(ctx, machine, sid)
	}
	if !ok || !sess.Assistant || sess.Starting || sess.Status == proto.StatusWorking {
		return
	}
	mid, session := wireids.MachineID(machine), wireids.SessionID(sid)
	c.timelineImportanceWorkers.clearCooldown(mid, session)
	c.enqueueTimelineImportanceJob(timelineImportanceJob{
		machine: mid,
		session: session,
	})
}

// maybeEnqueueTimelineBackfill schedules async batched judgment for up to the most recent 40 unjudged turns.
// Returns true if backfill is currently active (already running or just enqueued).
func (c *Component) maybeEnqueueTimelineBackfill(ctx context.Context, machine, sid, history string, missing []proto.UserInputItemID) bool {
	if len(missing) == 0 || history == "" || !c.host.TimelineHighlightsEnabled(ctx) {
		return false
	}
	if _, durable := c.host.Store().(timelineTurnJudgmentStore); !durable {
		return false
	}
	if !c.host.IsTimelineImportanceEligible(ctx, machine, sid) {
		return false
	}
	mid, session := wireids.MachineID(machine), wireids.SessionID(sid)
	if c.timelineImportanceWorkers.isRunning(mid, session) {
		return true
	}
	if c.timelineImportanceWorkers.inCooldown(mid, session, time.Now()) {
		return false
	}
	// Quick check: do not advertise pending backfill when no model is configured (unless a test chat hook is set).
	if c.timelineImportanceChat == nil {
		if _, err := c.host.TimelineImportanceFingerprint(ctx); ai.IsNotConfigured(err) {
			return false
		}
	}
	if len(missing) > timelineImportanceBackfillMax {
		missing = missing[len(missing)-timelineImportanceBackfillMax:]
	}
	return c.enqueueTimelineImportanceJob(timelineImportanceJob{
		machine:     mid,
		session:     session,
		wantHistory: history,
		missingIDs:  slices.Clone(missing),
		backfill:    true,
	})
}

func (c *Component) executeTimelineImportanceJob(ctx context.Context, job timelineImportanceJob) {
	jst, ok := c.host.Store().(timelineTurnJudgmentStore)
	if !ok || ctx.Err() != nil || !c.host.TimelineHighlightsEnabled(ctx) {
		return
	}
	c.maybePruneTimelineJudgments(ctx, jst)
	if ctx.Err() != nil {
		return
	}

	wantTail := 3
	if job.backfill {
		wantTail = timelineImportanceBackfillMax + 4
	}
	history, items, ok := c.host.ReadTimelineImportanceItems(ctx, string(job.machine), string(job.session), job.wantHistory, wantTail, !job.backfill)
	if !ok || history == "" || len(items) == 0 {
		if job.backfill {
			c.timelineImportanceWorkers.noteFailure(job.machine, job.session, time.Now())
		}
		return
	}
	turns := extractTimelineImportanceTurns(items)
	if len(turns) == 0 {
		if job.backfill {
			if c.timelineImportanceWorkers.markSkipped(job.machine, job.session, history, job.missingIDs) {
				c.timelineHighlightsChanged(string(job.session))
			}
		}
		return
	}
	cached, err := jst.TimelineTurnJudgments(ctx, job.machine, job.session, history)
	if err != nil {
		c.host.Logf("timeline importance: read cache %s: %v", textfmt.Short(string(job.session)), err)
		return
	}
	modelFP := ""
	if c.timelineImportanceChat == nil {
		fp, err := c.host.TimelineImportanceFingerprint(ctx)
		if ai.IsNotConfigured(err) {
			return
		}
		if err == nil {
			modelFP = fp
		}
	}

	if !job.backfill {
		latestIdx := len(turns) - 1
		latest := turns[latestIdx]
		c.timelineImportanceWorkers.unskipItem(job.machine, job.session, history, latest.item)
		if existing, hit := cached[latest.item]; hit && existing.PromptVersion == TimelineImportancePromptVer && existing.ContentHash == latest.hash {
			return
		}
		prev := buildTimelinePrevSummary(turns, latestIdx, cached)
		marks, reason, err := c.judgeTimelineTurnSingle(ctx, latest, prev)
		if err != nil {
			c.handleTimelineImportanceErr(job.machine, job.session, err)
			return
		}
		row := db.TimelineTurnJudgment{
			MachineID:     job.machine,
			SessionID:     job.session,
			History:       history,
			ItemID:        latest.item,
			Seq:           latest.seq,
			ContentHash:   latest.hash,
			PromptVersion: TimelineImportancePromptVer,
			ModelFP:       modelFP,
			Marks:         marks,
			Reason:        reason,
			JudgedAt:      time.Now().UTC(),
		}
		if err := jst.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{row}); err != nil {
			c.host.Logf("timeline importance: store %s: %v", textfmt.Short(string(job.session)), err)
			return
		}
		c.timelineImportanceWorkers.clearCooldown(job.machine, job.session)
		prevHad := len(cached[latest.item].Marks) > 0
		if len(marks) > 0 || prevHad {
			c.timelineHighlightsChanged(string(job.session))
		}
		return
	}

	// On-demand backfill: collect unjudged/stale turns within the requested missing set (capped to last 40).
	wanted := make(map[proto.UserInputItemID]bool, len(job.missingIDs))
	for _, id := range job.missingIDs {
		wanted[id] = true
	}
	startIdx := max(0, len(turns)-timelineImportanceBackfillMax)
	var todo []int
	for i := startIdx; i < len(turns); i++ {
		t := turns[i]
		if len(wanted) > 0 && !wanted[t.item] {
			continue
		}
		if existing, hit := cached[t.item]; hit && existing.PromptVersion == TimelineImportancePromptVer && existing.ContentHash == t.hash {
			continue
		}
		todo = append(todo, i)
	}
	wroteAny := false
	var batchErr error
	for off := 0; off < len(todo); off += TimelineImportanceBatchSize {
		end := min(off+TimelineImportanceBatchSize, len(todo))
		batchIdxs := todo[off:end]
		rows, err := c.judgeTimelineTurnsBatch(ctx, job.machine, job.session, history, modelFP, turns, batchIdxs, cached)
		if err != nil {
			batchErr = err
			c.handleTimelineImportanceErr(job.machine, job.session, err)
			break
		}
		if len(rows) > 0 {
			if err := jst.UpsertTimelineTurnJudgments(ctx, rows); err != nil {
				batchErr = err
				c.host.Logf("timeline importance: store batch %s: %v", textfmt.Short(string(job.session)), err)
				break
			}
			for _, r := range rows {
				cached[r.ItemID] = r
			}
			wroteAny = true
		}
	}
	newlySkipped := false
	if batchErr == nil && len(job.missingIDs) > 0 {
		// Any requested ID still absent from cached (outside the bounded read window, empty/image-only,
		// silent supervision round, or omitted by the model) is marked skipped for this history so
		// highlights=1 reads do not re-enqueue backfill in an infinite refresh loop.
		var unresolved []proto.UserInputItemID
		for _, id := range job.missingIDs {
			if existing, hit := cached[id]; !hit || existing.PromptVersion != TimelineImportancePromptVer {
				unresolved = append(unresolved, id)
			}
		}
		newlySkipped = c.timelineImportanceWorkers.markSkipped(job.machine, job.session, history, unresolved)
	}
	if wroteAny {
		c.timelineImportanceWorkers.clearCooldown(job.machine, job.session)
		c.timelineHighlightsChanged(string(job.session))
	} else if newlySkipped {
		// Broadcast once so clients holding highlights_pending=true refresh and clear the pending indicator.
		c.timelineHighlightsChanged(string(job.session))
	}
}

func (c *Component) handleTimelineImportanceErr(machine wireids.MachineID, session wireids.SessionID, err error) {
	if ai.IsNotConfigured(err) || errors.Is(err, context.Canceled) {
		return
	}
	c.timelineImportanceWorkers.noteFailure(machine, session, time.Now())
	if paused, _ := c.host.ModelPaused(err); paused {
		return
	}
	c.host.Logf("timeline importance %s: %s", textfmt.Short(string(session)), c.host.InfoTagFailure(err))
}

func (c *Component) maybePruneTimelineJudgments(ctx context.Context, jst timelineTurnJudgmentStore) {
	now := time.Now().UTC()
	b := &c.timelineImportanceWorkers
	b.mu.Lock()
	if !b.lastPrune.IsZero() && now.Sub(b.lastPrune) < timelineImportancePruneEvery {
		b.mu.Unlock()
		return
	}
	b.lastPrune = now
	b.mu.Unlock()

	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := jst.PruneTimelineTurnJudgments(pctx, now.Add(-timelineImportanceRetention)); err != nil {
		c.host.Logf("timeline importance: prune: %v", err)
	}
}

// timelineHighlightsChanged broadcasts a coalesced invalidation event after judgments persist.
func (c *Component) timelineHighlightsChanged(session string) {
	if session == "" {
		return
	}
	b := &c.timelineImportanceEvents
	b.mu.Lock()
	if b.pending == nil {
		b.pending = map[string]bool{}
	}
	if b.pending[session] {
		b.mu.Unlock()
		return
	}
	b.pending[session] = true
	b.mu.Unlock()
	time.AfterFunc(timelineImportanceEventDelay, func() {
		b.mu.Lock()
		delete(b.pending, session)
		b.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c.host.ConversationEvent(ctx, session, assistantwire.TimelineHighlightsEvent{
			Type:         assistantwire.TimelineHighlightsChanged,
			Conversation: wireids.ConversationID(session),
		})
	})
}

type timelineTurnMaterial struct {
	item   proto.UserInputItemID
	seq    int
	ask    string
	answer string
	card   string
	hash   string
}

func extractTimelineImportanceTurns(items []proto.Item) []timelineTurnMaterial {
	if len(items) == 0 {
		return nil
	}
	positions := transcript.UserInputPositionsWithHighlights(items, true, nil, nil)
	if len(positions) == 0 {
		return nil
	}
	// Map each genuine user turn start by item ID to its index in items.
	itemIdx := make(map[string]int, len(items))
	for i, it := range items {
		if it.ID != "" {
			if _, exists := itemIdx[it.ID]; !exists {
				itemIdx[it.ID] = i
			}
		}
	}
	type span struct {
		pos   proto.UserInputPosition
		start int
	}
	spans := make([]span, 0, len(positions))
	for _, pos := range positions {
		if pos.Origin != "" {
			continue // Only judge genuine user-initiated turns; automated rounds use deterministic signals.
		}
		if idx, ok := itemIdx[pos.ID]; ok {
			spans = append(spans, span{pos: pos, start: idx})
		}
	}
	if len(spans) == 0 {
		return nil
	}
	out := make([]timelineTurnMaterial, 0, len(spans))
	for i, sp := range spans {
		end := len(items)
		if i+1 < len(spans) {
			end = spans[i+1].start
		}
		for k := sp.start + 1; k < end; k++ {
			if items[k].Wake {
				end = k
				break
			}
		}
		turnItems := items[sp.start:end]
		if transcript.CompletedSilentSupervisionRound(turnItems) {
			continue
		}
		ask, answer, card := extractTurnPayload(turnItems)
		if ask == "" && answer == "" && card == "" {
			continue
		}
		out = append(out, timelineTurnMaterial{
			item:   proto.UserInputItemID(sp.pos.ID),
			seq:    sp.pos.Seq,
			ask:    ask,
			answer: answer,
			card:   card,
			hash:   timelineTurnContentHash(ask, answer, card),
		})
	}
	return out
}

func extractTurnPayload(turn []proto.Item) (ask, answer, card string) {
	var asks []string
	var answers []string
	toolUses := map[string]int{}
	var cardSummaries []string

	for index, it := range turn {
		switch it.Kind {
		case proto.KindText:
			if it.Role == "user" && it.ToolUseID == "" {
				clean := strings.TrimSpace(transcript.StripInjected(it.Text))
				if clean != "" {
					asks = append(asks, clean)
				}
			} else if it.Role == "assistant" && !it.Narration && !it.CodexHeartbeatQuiet {
				clean := strings.TrimSpace(it.Text)
				if clean != "" && (it.FullSize > 0 || !transcript.ReplyPlaceholder(clean)) {
					answers = append(answers, clean)
				}
			}
		case proto.KindToolUse:
			if it.ToolUseID != "" {
				toolUses[it.ToolUseID] = index
			}
		case proto.KindToolResult:
			useIndex, ok := toolUses[it.ToolUseID]
			if !ok || it.IsError {
				continue
			}
			if name := transcript.OwnerAnsweredDecisionTool(turn[useIndex], it); name != "" {
				cleaned := strings.TrimSpace(transcript.StripToolResultTimestampHeaders(it.Text))
				cardSummaries = append(cardSummaries, name+": "+collapseSpaces(cleaned))
			}
		}
	}
	ask = clipHeadTailRunes(strings.Join(asks, "\n"), timelineAskHeadRunes, timelineAskTailRunes)
	answer = clipHeadTailRunes(strings.Join(answers, "\n\n"), timelineAnswerHeadRunes, timelineAnswerTailRunes)
	card = clipRunes(strings.Join(cardSummaries, "; "), timelineCardMaxRunes)
	return ask, answer, card
}

func timelineTurnContentHash(ask, answer, card string) string {
	sum := sha256.Sum256([]byte(ask + "\x00" + answer + "\x00" + card))
	return hex.EncodeToString(sum[:16])
}

func buildTimelinePrevSummary(turns []timelineTurnMaterial, idx int, cached map[proto.UserInputItemID]db.TimelineTurnJudgment) []string {
	start := max(0, idx-2)
	if start >= idx {
		return nil
	}
	var out []string
	used := 0
	for i := start; i < idx; i++ {
		t := turns[i]
		askBit := firstSentenceRunes(t.ask, timelinePrevAskRunes)
		ansBit := firstSentenceRunes(t.answer, timelinePrevAnsRunes)
		if j, ok := cached[t.item]; ok && len(j.Marks) > 0 && strings.TrimSpace(j.Reason) != "" {
			ansBit = "[" + strings.Join(j.Marks, ",") + "] " + clipRunes(j.Reason, timelinePrevAnsRunes)
		}
		line := strings.TrimSpace("U: " + askBit + " | A: " + ansBit)
		if line == "U:  | A:" {
			continue
		}
		n := utf8.RuneCountInString(line)
		if used+n > timelinePrevMaxRunes {
			line = clipRunes(line, max(0, timelinePrevMaxRunes-used))
			if line != "" {
				out = append(out, line)
			}
			break
		}
		used += n
		out = append(out, line)
	}
	return out
}

type timelineSingleInput struct {
	Prev   []string `json:"prev,omitempty"`
	Ask    string   `json:"ask"`
	Answer string   `json:"answer"`
	Card   string   `json:"card,omitempty"`
}

type timelineSingleOutput struct {
	Marks  []string `json:"marks"`
	Reason string   `json:"reason"`
}

type timelineBatchTurnInput struct {
	Turn   proto.UserInputItemID `json:"id"`
	Prev   []string              `json:"prev,omitempty"`
	Ask    string                `json:"ask"`
	Answer string                `json:"answer"`
	Card   string                `json:"card,omitempty"`
}

type TimelineBatchInput struct {
	Turns []timelineBatchTurnInput `json:"turns"`
}

type TimelineBatchItemOutput struct {
	Turn   proto.UserInputItemID `json:"id"`
	Marks  []string              `json:"marks"`
	Reason string                `json:"reason"`
}

type TimelineBatchOutput struct {
	Results []TimelineBatchItemOutput `json:"results"`
}

func renderTimelineSinglePrompt(turn timelineTurnMaterial, prev []string) (string, string, error) {
	payload, err := json.Marshal(timelineSingleInput{
		Prev:   prev,
		Ask:    turn.ask,
		Answer: turn.answer,
		Card:   turn.card,
	})
	if err != nil {
		return "", "", err
	}
	return prompts.RenderTimelineImportance(prompts.TimelineImportance{Batch: false}), string(payload), nil
}

func renderTimelineBatchPrompt(turns []timelineTurnMaterial, idxs []int, cached map[proto.UserInputItemID]db.TimelineTurnJudgment) (string, string, error) {
	batch := make([]timelineBatchTurnInput, 0, len(idxs))
	for _, idx := range idxs {
		t := turns[idx]
		batch = append(batch, timelineBatchTurnInput{
			Turn:   t.item,
			Prev:   buildTimelinePrevSummary(turns, idx, cached),
			Ask:    t.ask,
			Answer: t.answer,
			Card:   t.card,
		})
	}
	payload, err := json.Marshal(TimelineBatchInput{Turns: batch})
	if err != nil {
		return "", "", err
	}
	return prompts.RenderTimelineImportance(prompts.TimelineImportance{Batch: true}), string(payload), nil
}

func parseTimelineSingleResponse(raw string) ([]string, string, error) {
	obj, err := ai.FirstObject(raw)
	if err != nil {
		return nil, "", err
	}
	var out timelineSingleOutput
	if err := json.Unmarshal([]byte(obj), &out); err != nil {
		return nil, "", err
	}
	marks := filterModelImportanceMarks(out.Marks)
	reason := ""
	if len(marks) > 0 {
		reason = clipRunes(collapseSpaces(out.Reason), timelineReasonMaxRunes)
	}
	return marks, reason, nil
}

func parseTimelineBatchResponse(raw string, known map[proto.UserInputItemID]bool) (map[proto.UserInputItemID]TimelineBatchItemOutput, error) {
	obj, err := ai.FirstObject(raw)
	if err != nil {
		return nil, err
	}
	var out TimelineBatchOutput
	if err := json.Unmarshal([]byte(obj), &out); err != nil {
		return nil, err
	}
	if len(out.Results) == 0 {
		return nil, ai.ErrNoObject
	}
	parsed := make(map[proto.UserInputItemID]TimelineBatchItemOutput, len(out.Results))
	for _, item := range out.Results {
		if known[item.Turn] {
			parsed[item.Turn] = item
		}
	}
	return parsed, nil
}

func (c *Component) judgeTimelineTurnSingle(ctx context.Context, turn timelineTurnMaterial, prev []string) ([]string, string, error) {
	system, user, err := renderTimelineSinglePrompt(turn, prev)
	if err != nil {
		return nil, "", err
	}
	var out timelineSingleOutput
	if err := c.callTimelineImportanceJSON(ctx, system, user, timelineImportanceSingleMax, &out); err != nil {
		return nil, "", err
	}
	marks := filterModelImportanceMarks(out.Marks)
	reason := ""
	if len(marks) > 0 {
		reason = clipRunes(collapseSpaces(out.Reason), timelineReasonMaxRunes)
	}
	return marks, reason, nil
}

func (c *Component) judgeTimelineTurnsBatch(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, history, modelFP string, turns []timelineTurnMaterial, idxs []int, cached map[proto.UserInputItemID]db.TimelineTurnJudgment) ([]db.TimelineTurnJudgment, error) {
	known := make(map[proto.UserInputItemID]bool, len(idxs))
	for _, idx := range idxs {
		known[turns[idx].item] = true
	}
	system, user, err := renderTimelineBatchPrompt(turns, idxs, cached)
	if err != nil {
		return nil, err
	}
	var out TimelineBatchOutput
	if err := c.callTimelineImportanceJSON(ctx, system, user, timelineImportanceBatchMax, &out); err != nil {
		return nil, err
	}
	if len(out.Results) == 0 {
		return nil, ai.ErrNoObject
	}
	parsed := make(map[proto.UserInputItemID]TimelineBatchItemOutput, len(out.Results))
	for _, item := range out.Results {
		if known[item.Turn] {
			parsed[item.Turn] = item
		}
	}
	now := time.Now().UTC()
	rows := make([]db.TimelineTurnJudgment, 0, len(idxs))
	for _, idx := range idxs {
		t := turns[idx]
		res, ok := parsed[t.item]
		if !ok {
			continue // Do not cache turns the batch model skipped; they can be retried later.
		}
		marks := filterModelImportanceMarks(res.Marks)
		reason := ""
		if len(marks) > 0 {
			reason = clipRunes(collapseSpaces(res.Reason), timelineReasonMaxRunes)
		}
		rows = append(rows, db.TimelineTurnJudgment{
			MachineID:     machine,
			SessionID:     session,
			History:       history,
			ItemID:        t.item,
			Seq:           t.seq,
			ContentHash:   t.hash,
			PromptVersion: TimelineImportancePromptVer,
			ModelFP:       modelFP,
			Marks:         marks,
			Reason:        reason,
			JudgedAt:      now,
		})
	}
	return rows, nil
}

func (c *Component) callTimelineImportanceJSON(ctx context.Context, system, user string, maxTokens int, out any) error {
	model := c.timelineImportanceModel()
	room := maxTokens
	var lastErr error
	for attempt := 0; attempt <= timelineImportanceMaxRetries; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		cctx, cancel := context.WithTimeout(ctx, timelineImportanceCallTimeout)
		reply, err := model.Chat(cctx, ai.Request{
			System:          system,
			Messages:        []ai.Message{{Role: ai.RoleUser, Content: user}},
			MaxTokens:       room,
			DisableThinking: true,
			BoundOutput:     true,
		})
		// A provider may return a successful reply after its deadline.
		err = cmp.Or(err, cctx.Err())
		cancel()
		if err != nil {
			lastErr = err
			if ai.IsNotConfigured(err) || errors.Is(err, ai.ErrRefused) || ctx.Err() != nil {
				return err
			}
			if paused, _ := c.host.ModelPaused(err); paused {
				return err
			}
			if !ai.Transient(err) {
				return err
			}
			continue
		}
		obj, perr := ai.FirstObject(reply.Text)
		if perr == nil {
			if uerr := json.Unmarshal([]byte(obj), out); uerr == nil {
				return nil
			} else {
				perr = uerr
			}
		}
		lastErr = perr
		if reply.Truncated && room == maxTokens {
			room *= 2
		}
	}
	return lastErr
}

// filterModelImportanceMarks accepts only the two model-owned categories (decision, conclusion).
// Live blocking state (needs_you) and manual stars (starred) are strictly deterministic.
func filterModelImportanceMarks(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	var kept []string
	for _, m := range raw {
		switch strings.ToLower(strings.TrimSpace(m)) {
		case proto.MarkDecision:
			kept = append(kept, proto.MarkDecision)
		case proto.MarkConclusion:
			kept = append(kept, proto.MarkConclusion)
		}
	}
	return proto.MergeHighlightMarks(nil, kept...)
}

func clipHeadTailRunes(s string, head, tail int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= head+tail {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:head])) + "\n…\n" + strings.TrimSpace(string(r[len(r)-tail:]))
}

func clipRunes(s string, limit int) string {
	s = strings.TrimSpace(s)
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= limit {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:limit]))
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func firstSentenceRunes(s string, limit int) string {
	s = collapseSpaces(s)
	if s == "" {
		return ""
	}
	for i, r := range s {
		// i18n-ignore: sentence boundaries across Latin and CJK transcripts
		if r == '\n' || r == '。' || r == '！' || r == '？' || r == '.' || r == '!' || r == '?' {
			end := i + utf8.RuneLen(r)
			if utf8.RuneCountInString(s[:end]) >= 8 {
				return clipRunes(s[:end], limit)
			}
		}
	}
	return clipRunes(s, limit)
}
