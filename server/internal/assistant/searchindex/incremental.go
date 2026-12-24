package searchindex

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/aisearch"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Prefix-preserving incremental indexing and staged generations (PostgreSQL logical-decoding / replay-resume
// discipline). Every row stores a content checksum and its conversation's rolling prefix hash in (seq, item_id)
// order. On a history-token change the existing prefix is verified against the source transcript in bounded steps:
// an identical prefix keeps the cursor and only the history token moves; a divergent tail or a rewind atomically
// deletes every row at or after the first diverged seq (so retracted messages are never searchable again) and resumes
// forward from divergeSeq-1. A staged generation holds a full rebuild beside the live index until it catches up.

// indexStore is the store's incremental and staged-generation surface, implemented by *db.DB. A store that lacks it
// (an old in-memory fake) keeps the legacy whole-conversation path.
type indexStore interface {
	SearchIndexRowsAfter(ctx context.Context, machine, session string, afterSeq int, afterItemID string, limit int) ([]db.SearchItemRow, error)
	SearchStageIndexRowsAfter(ctx context.Context, machine, session string, afterSeq int, afterItemID string, limit int) ([]db.SearchItemRow, error)
	PutSearchPage(ctx context.Context, machine, session, history string, afterSeq int, prefixHash string, items []db.SearchItemRow) error
	PutSearchStagePage(ctx context.Context, generation, machine, session, history string, afterSeq int, prefixHash string, items []db.SearchItemRow) error
	PruneSearchTail(ctx context.Context, machine, session, history string, divergeSeq int, prefixHash string) error
	PruneSearchStageTail(ctx context.Context, generation, machine, session, history string, divergeSeq int, prefixHash string) error
	UpdateSearchHistory(ctx context.Context, machine, session, history string, prefixHash string) error
	UpdateSearchStageHistory(ctx context.Context, machine, session, history string, prefixHash string) error
	SearchStageCursors(ctx context.Context) ([]db.SearchCursorRow, error)
	SearchRebuildState(ctx context.Context) (db.SearchRebuildRow, bool, error)
	BeginSearchRebuild(ctx context.Context, generation string, targetReset int64) error
	SwapSearchStage(ctx context.Context, generation string, targetReset int64, caughtUp []db.SearchConversationKey) error
}

// errSearchBudget says a bounded unit of background work spent its pages/time budget; the checkpoint is saved and
// the next sweep continues at once (unlike errSearchYielded, which waits for foreground reads or pressure to clear).
var errSearchBudget = errors.New("searchindex: step budget reached")

var _ indexStore = (*db.DB)(nil)

func sourceRowChecksum(r db.SearchItemRow) string {
	return db.SearchRowChecksum(r.Seq, r.ItemID, r.Role, r.Body, r.Folded)
}

// searchTimestampAtDBPrecision normalizes a timestamp to the precision PostgreSQL timestamptz stores: microseconds,
// rounded to the nearest value (Postgres rounds, it does not truncate). The content digest deliberately excludes the
// timestamp, so timestamp parity is compared separately at this precision rather than folded into the checksum.
func searchTimestampAtDBPrecision(t time.Time) time.Time {
	return t.UTC().Round(time.Microsecond)
}

func sameSearchTimestamp(stored, source time.Time) bool {
	return searchTimestampAtDBPrecision(stored).Equal(searchTimestampAtDBPrecision(source))
}

func sameSearchRow(stored, source db.SearchItemRow) bool {
	if stored.Seq != source.Seq || stored.ItemID != source.ItemID {
		return false
	}
	// A timestamp correction (e.g. a cross-day fix) must diverge even though the body digest is unchanged. Compare at
	// database precision so a microsecond round-trip does not look like a rewrite.
	if !sameSearchTimestamp(stored.TS, source.TS) {
		return false
	}
	checksum := sourceRowChecksum(source)
	if stored.Checksum != "" {
		return stored.Checksum == checksum
	}
	return stored.Role == source.Role && stored.Body == source.Body && stored.Folded == source.Folded
}

func sortSearchRows(rows []db.SearchItemRow) {
	slices.SortFunc(rows, func(a, b db.SearchItemRow) int {
		if c := cmp.Compare(a.Seq, b.Seq); c != 0 {
			return c
		}
		return cmp.Compare(a.ItemID, b.ItemID)
	})
}

func compareRowKey(a, b db.SearchItemRow) int {
	if c := cmp.Compare(a.Seq, b.Seq); c != 0 {
		return c
	}
	return cmp.Compare(a.ItemID, b.ItemID)
}

// indexedPageRows is what the index keeps of a fetched page, in the canonical (seq, item_id) order the prefix hash
// chain uses: a turn holding a private space's one-time borrow is skipped (#29609), as on the ordinary write path.
func indexedPageRows(session string, page searchPage) []db.SearchItemRow {
	items := spaceborrow.Without(session, page.Items)
	rows, _, _ := aisearch.IndexRows(items, page.CommittedToSeq)
	sortSearchRows(rows)
	return rows
}

// verifyState is the resumable checkpoint of a prefix verification / divergence search for one conversation. It is
// kept in memory across yields; every indexed page written after the divergence is persisted in the database.
type verifyState struct {
	oldHistory string
	newHistory string
	oldSeq     int
	// source stream
	srcAfter     int
	srcEnded     bool
	srcRows      []db.SearchItemRow
	rawItems     []proto.Item
	rawMore      bool
	rawCommit    *int
	srcFetched   bool
	pagesFetched int
	// stored index stream (keyset paged from the database, ordered by seq,item_id)
	stored         []db.SearchItemRow
	storedAfterSeq int
	storedAfterID  string
	storedDone     bool
	lastStoredSeq  int
	chain          string
	chainBeforeSeq string
	lastMatchedSeq int
	lastMatchedID  string
	haveMatched    bool
	rowsCompared   int
	bytes          int64
	lastUsed       uint64
}

func newVerifyState(cur searchCursor, newHistory string) *verifyState {
	return &verifyState{
		oldHistory:     cur.history,
		newHistory:     newHistory,
		oldSeq:         cur.afterSeq,
		storedAfterSeq: -1,
	}
}

func (st *verifyState) releaseRawPage() {
	st.rawItems = nil
	st.rawMore = false
	st.rawCommit = nil
	st.srcFetched = false
}

// compactSearchRows copies remaining rows into a fresh slice so consumed prefixes of a larger
// backing array cannot stay pinned across yields even when len(rows) == cap(rows).
func compactSearchRows(rows []db.SearchItemRow) []db.SearchItemRow {
	if len(rows) == 0 {
		return nil
	}
	out := make([]db.SearchItemRow, len(rows))
	copy(out, rows)
	return out
}

func (st *verifyState) compactBuffers() {
	st.srcRows = compactSearchRows(st.srcRows)
	st.stored = compactSearchRows(st.stored)
}

func searchItemRowBytes(r db.SearchItemRow) int64 {
	const rowStructBytes = 128
	return rowStructBytes + int64(len(r.ItemID)+len(r.Role)+len(r.Body)+len(r.Folded)+len(r.Checksum)+len(r.PrefixHash))
}

func (st *verifyState) estimatedCheckpointBytes() int64 {
	const stateStructBytes = 256
	n := int64(stateStructBytes) +
		int64(len(st.oldHistory)+len(st.newHistory)+len(st.storedAfterID)+len(st.chain)+len(st.chainBeforeSeq)+len(st.lastMatchedID))
	for _, r := range st.srcRows {
		n += searchItemRowBytes(r)
	}
	for _, r := range st.stored {
		n += searchItemRowBytes(r)
	}
	return n
}

func (st *verifyState) estimatedBytes() int64 {
	n := st.estimatedCheckpointBytes()
	for _, it := range st.rawItems {
		const rawItemStructBytes = 256
		n += rawItemStructBytes + int64(len(it.ID)+len(it.Role)+len(it.Kind)+len(it.Text)+len(it.ToolName)+len(it.ToolUseID)+len(it.ToolInput))
	}
	return n
}

// atSeqBoundary reports whether both the stored and source streams are strictly past lastMatchedSeq
// (or finished), so yielding or dropping row buffers cannot split a single sequence group.
func (st *verifyState) atSeqBoundary() bool {
	if !st.haveMatched {
		return true
	}
	storedClear := (len(st.stored) > 0 && st.stored[0].Seq > st.lastMatchedSeq) || (len(st.stored) == 0 && st.storedDone)
	srcClear := len(st.srcRows) == 0 || st.srcRows[0].Seq > st.lastMatchedSeq
	return storedClear && srcClear
}

// dropRowBuffersToCursor releases buffered srcRows and stored pages while keeping a resumable
// sequence cursor only at a proven complete sequence boundary (never rewinding to an earlier seq).
// Returns false when no clean boundary exists so the caller can fall back cleanly without livelock.
func (st *verifyState) dropRowBuffersToCursor() bool {
	st.releaseRawPage()
	if len(st.srcRows) == 0 && len(st.stored) == 0 {
		return true
	}
	if !st.haveMatched {
		if len(st.srcRows) == 0 && st.srcAfter > 0 {
			st.stored = nil
			st.storedAfterSeq = -1
			st.storedAfterID = ""
			st.storedDone = false
			return true
		}
		return false
	}
	if !st.atSeqBoundary() {
		return false
	}
	if len(st.srcRows) > 0 {
		st.srcRows = nil
		st.srcAfter = st.lastMatchedSeq
		st.srcEnded = false
	}
	if len(st.stored) > 0 {
		st.stored = nil
		st.storedAfterSeq = st.lastMatchedSeq
		st.storedAfterID = st.lastMatchedID
		st.storedDone = false
	}
	return true
}

func maxItemSeq(items []proto.Item) int {
	last := 0
	for _, it := range items {
		last = max(last, it.Seq)
	}
	return last
}

func (st *verifyState) seedPage(session string, page searchPage) {
	st.rawItems = page.Items
	st.rawMore = page.MoreAfter
	st.rawCommit = page.CommittedToSeq
	st.srcRows = indexedPageRows(session, page)
	st.srcAfter = max(st.srcAfter, maxItemSeq(page.Items))
	st.srcEnded = !page.MoreAfter || len(page.Items) == 0
	st.srcFetched = true
	st.pagesFetched++
}

// reusable returns the source page already fetched, filtered to the items after seq after, when it can be written
// directly without another source read.
func (st *verifyState) reusable(after int) *searchPage {
	var items []proto.Item
	for _, it := range st.rawItems {
		if it.Seq > after {
			items = append(items, it)
		}
	}
	if len(items) == 0 && st.rawMore {
		return nil
	}
	return &searchPage{Items: items, MoreAfter: st.rawMore, History: st.newHistory, CommittedToSeq: st.rawCommit}
}

// verifyOutcome is the result of verifying the indexed prefix under a new history token.
type verifyOutcome struct {
	identical bool
	// divergeSeq is the first seq at or after which stored rows diverge from the source (or that source added inside
	// the already-read range). It is 0 when identical.
	divergeSeq int
	history    string
	chain      string
	// rawTail is the highest raw source seq (searchable rows included, non-searchable tool/turn rows too) of the
	// fully verified source stream on an identical completion. It lets a rewind that removed only non-searchable
	// tail rows move the source cursor back to the new real tail instead of leaving it past it. rawTailKnown
	// distinguishes a verified zero tail (an emptied source) from the early return that leaves rawTail unset.
	rawTail      int
	rawTailKnown bool
	// page, when non-nil, is a source page already fetched from seq divergeSeq-1 that can be written next without
	// another source read.
	page *searchPage
}

func divergenceOutcome(st *verifyState, divergeSeq int) *verifyOutcome {
	chain := st.chain
	if st.haveMatched && st.lastMatchedSeq >= divergeSeq {
		// Rows of the diverged seq itself are pruned with it (seq >= divergeSeq); the kept prefix ends before them.
		chain = st.chainBeforeSeq
	}
	out := &verifyOutcome{divergeSeq: max(divergeSeq, 0), history: st.newHistory, chain: chain}
	after := max(divergeSeq-1, 0)
	if st.srcFetched {
		out.page = st.reusable(after)
	}
	return out
}

// verifyPrefix verifies the existing indexed prefix against the source under the new history token in bounded,
// resumable steps. It returns an outcome when the prefix is fully verified (identical or first diverged seq),
// errSearchYielded when a foreground read or pressure paused it, or errSearchBudget when its step budget ran out;
// in both paused cases the returned state is the checkpoint to resume from.
func (s *Component) verifyPrefix(ctx context.Context, st indexStore, machine, session string, cur searchCursor, trigger *searchPage, state *verifyState, staging bool) (*verifyOutcome, *verifyState, error) {
	if trigger == nil || trigger.History == "" {
		return &verifyOutcome{identical: true, history: cur.history, chain: s.cursorPrefix(searchKey{machine, session})}, nil, nil
	}
	if state != nil && (state.oldHistory != cur.history || state.oldSeq != cur.afterSeq || state.newHistory != trigger.History) {
		state = nil
	}
	if state == nil {
		state = newVerifyState(cur, trigger.History)
		if cur.afterSeq == 0 {
			state.seedPage(session, *trigger)
		}
	}
	rowsBudget := searchVerifyRowsStep
	pagesBudget := searchVerifyPagesStep
	limit := s.verifyByteLimit()
	for {
		if err := ctx.Err(); err != nil {
			return nil, state, err
		}
		if s.paused(ctx) {
			return nil, state, errSearchYielded
		}
		// Stored index stream.
		if len(state.stored) == 0 && !state.storedDone {
			var rows []db.SearchItemRow
			var err error
			if staging {
				rows, err = st.SearchStageIndexRowsAfter(ctx, machine, session, state.storedAfterSeq, state.storedAfterID, 500)
			} else {
				rows, err = st.SearchIndexRowsAfter(ctx, machine, session, state.storedAfterSeq, state.storedAfterID, 500)
			}
			if err != nil {
				return nil, state, err
			}
			if len(rows) > 0 {
				last := rows[len(rows)-1]
				state.storedAfterSeq, state.storedAfterID = last.Seq, last.ItemID
				state.stored = rows
				if len(rows) < 500 {
					state.storedDone = true
				}
			} else {
				state.storedDone = true
			}
		}
		// Source stream.
		if len(state.srcRows) == 0 {
			state.releaseRawPage()
			if state.srcEnded {
				if len(state.stored) == 0 && !state.storedDone {
					continue
				}
				if len(state.stored) == 0 {
					return &verifyOutcome{identical: true, history: state.newHistory, chain: state.chain,
						rawTail: state.srcAfter, rawTailKnown: true}, nil, nil
				}
				return divergenceOutcome(state, state.stored[0].Seq), nil, nil
			}
			if len(state.stored) > 0 && state.haveMatched && state.stored[0].Seq <= state.lastMatchedSeq {
				return divergenceOutcome(state, state.stored[0].Seq), nil, nil
			}
			if pagesBudget <= 0 {
				return nil, state, errSearchBudget
			}
			before := state.srcAfter
			page, err := s.searchFetch(ctx, machine, session, state.srcAfter)
			if err != nil {
				return nil, state, err
			}
			pagesBudget--
			if page.History != "" && page.History != state.newHistory {
				// The source changed again under verification: restart for the latest history token.
				fresh := newVerifyState(cur, page.History)
				if before == 0 {
					fresh.seedPage(session, page)
				}
				state = fresh
				continue
			}
			state.rawItems = page.Items
			state.rawMore = page.MoreAfter
			state.rawCommit = page.CommittedToSeq
			state.srcRows = indexedPageRows(session, page)
			state.srcAfter = max(state.srcAfter, maxItemSeq(page.Items))
			state.srcEnded = !page.MoreAfter || len(page.Items) == 0
			state.srcFetched = true
			state.pagesFetched++
			if len(state.srcRows) == 0 && !state.srcEnded && state.srcAfter <= before {
				state.releaseRawPage()
				return nil, state, errors.New("searchindex: source page made no progress during prefix verification")
			}
			if len(state.srcRows) == 0 {
				state.releaseRawPage()
				continue
			}
		}
		if len(state.stored) == 0 {
			if !state.storedDone {
				continue
			}
			boundary := max(state.oldSeq, state.lastStoredSeq)
			trow := state.srcRows[0]
			if trow.Seq > boundary {
				return &verifyOutcome{identical: true, history: state.newHistory, chain: state.chain}, nil, nil
			}
			return divergenceOutcome(state, trow.Seq), nil, nil
		}
		if rowsBudget <= 0 {
			if state.atSeqBoundary() {
				return nil, state, errSearchBudget
			}
			if state.estimatedCheckpointBytes() > limit {
				// Remaining buffered rows still belong to lastMatchedSeq and exceed the global cap, so
				// no safe checkpoint can be retained; explicitly convert this conversation to a full rebuild.
				return &verifyOutcome{divergeSeq: 0, history: state.newHistory}, nil, nil
			}
		}
		srow, trow := state.stored[0], state.srcRows[0]
		switch c := compareRowKey(srow, trow); {
		case c == 0:
			if !sameSearchRow(srow, trow) {
				return divergenceOutcome(state, srow.Seq), nil, nil
			}
			candidate := db.SearchPrefixHash(state.chain, sourceRowChecksum(trow))
			if srow.PrefixHash != "" && srow.PrefixHash != candidate {
				return divergenceOutcome(state, srow.Seq), nil, nil
			}
			if !state.haveMatched || state.lastMatchedSeq != trow.Seq {
				state.chainBeforeSeq = state.chain
				state.lastMatchedSeq = trow.Seq
				state.lastMatchedID = trow.ItemID
				state.haveMatched = true
			} else {
				state.lastMatchedID = trow.ItemID
			}
			state.chain = candidate
			state.lastStoredSeq = max(state.lastStoredSeq, srow.Seq)
			state.stored[0] = db.SearchItemRow{}
			state.stored = state.stored[1:]
			state.srcRows[0] = db.SearchItemRow{}
			state.srcRows = state.srcRows[1:]
			if len(state.srcRows) == 0 {
				state.releaseRawPage()
			}
			state.rowsCompared++
			rowsBudget--
		case c < 0:
			// A stored row is gone from the source (or rewritten with another item id): first retracted/diverged seq.
			return divergenceOutcome(state, srow.Seq), nil, nil
		default:
			// The source has an indexed row the stored prefix lacks.
			return divergenceOutcome(state, trow.Seq), nil, nil
		}
		if rowsBudget <= 0 && state.atSeqBoundary() {
			// Yield the step budget only at a complete seq boundary so oversized checkpoints never rewind or livelock.
			return nil, state, errSearchBudget
		}
	}
}

func (x *searchIndex) verifyByteLimit() int64 {
	if x.verifyMaxBytes > 0 {
		return x.verifyMaxBytes
	}
	return searchVerifyMaxBytes
}

func (s *Component) verifyByteLimit() int64 {
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	return s.search.verifyByteLimit()
}

func (x *searchIndex) deleteVerifyLocked(k searchKey) {
	if old, ok := x.verify[k]; ok {
		if old != nil {
			x.verifyBytes -= old.bytes
			if x.verifyBytes < 0 {
				x.verifyBytes = 0
			}
		}
		delete(x.verify, k)
	}
}

func (x *searchIndex) clearVerifyLocked() {
	x.verify = map[searchKey]*verifyState{}
	x.verifyBytes = 0
}

// saveVerifyState stores or clears k's resumable prefix-verification checkpoint within the global
// byte cap. It returns false when a non-nil checkpoint could not be safely retained under the cap.
func (s *Component) saveVerifyState(k searchKey, state *verifyState) bool {
	s.search.mu.Lock()
	s.search.init()
	limit := s.search.verifyByteLimit()
	// Remove any existing checkpoint before mutating state: on the resume path, state can be the
	// same pointer already stored in verify[k], so overwriting state.bytes first would cause
	// deleteVerifyLocked to subtract the new estimate instead of the previously accounted bytes.
	s.search.deleteVerifyLocked(k)
	s.search.mu.Unlock()

	if state == nil {
		return true
	}
	state.releaseRawPage()
	newBytes := state.estimatedBytes()
	if newBytes > limit {
		if !state.dropRowBuffersToCursor() {
			return false
		}
		newBytes = state.estimatedBytes()
		if newBytes > limit {
			return false
		}
	} else {
		state.compactBuffers()
	}

	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	s.search.init()
	limit = s.search.verifyByteLimit()
	s.search.deleteVerifyLocked(k)
	if newBytes > limit {
		return false
	}
	state.bytes = newBytes
	s.search.verifyTouchSeq++
	state.lastUsed = s.search.verifyTouchSeq
	s.search.verify[k] = state
	s.search.verifyBytes += state.bytes
	for s.search.verifyBytes > limit && len(s.search.verify) > 0 {
		var victim searchKey
		var oldest uint64
		found := false
		for ck, cs := range s.search.verify {
			if ck == k && len(s.search.verify) > 1 {
				continue
			}
			if cs == nil {
				victim, found = ck, true
				break
			}
			if !found || cs.lastUsed < oldest {
				victim, oldest, found = ck, cs.lastUsed, true
			}
		}
		if !found {
			break
		}
		s.search.deleteVerifyLocked(victim)
	}
	return s.search.verify[k] != nil
}

func (s *Component) cursorPrefix(k searchKey) string {
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	return s.search.prefix[k]
}

func (s *Component) setCursorPrefix(k searchKey, chain string) {
	s.search.mu.Lock()
	s.search.init()
	s.search.prefix[k] = chain
	s.search.mu.Unlock()
}

func (s *Component) staging() bool {
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	return s.search.rebuild
}

// currentRebuildGeneration returns the generation the active staged rebuild is writing for, or "" in live mode. Stage
// writes fence on it in the database so a rebuild that was replaced mid-flight rejects the stale worker.
func (s *Component) currentRebuildGeneration() string {
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	return s.search.rebuildGen
}

func (s *Component) reconcileHistory(ctx context.Context, st indexStore, c proto.Session, cur searchCursor, trigger *searchPage, staging bool) (*verifyOutcome, *verifyState, error) {
	k := searchKey{c.MachineID, c.SessionID}
	s.search.mu.Lock()
	state := s.search.verify[k]
	if state != nil {
		s.search.deleteVerifyLocked(k)
		if state.oldHistory != cur.history || state.oldSeq != cur.afterSeq || state.newHistory != trigger.History {
			state = nil
		}
	}
	s.search.mu.Unlock()
	// Tried at every step: the logical snapshot may only now have caught up with the new token.
	if ahead := s.verifyAfterFrozen(ctx, st, k, cur, trigger.History, state, staging); ahead != nil {
		state = ahead
	}
	return s.verifyPrefix(ctx, st, c.MachineID, c.SessionID, cur, trigger, state, staging)
}

func (s *Component) pruneTail(ctx context.Context, st indexStore, c proto.Session, history string, divergeSeq int, prefixHash string, staging bool) error {
	fence := s.host.DeletionFence()
	fence.Lock()
	defer fence.Unlock()
	if err := s.host.ConversationAvailable(ctx, c.MachineID, c.SessionID); err != nil {
		return err
	}
	writeCtx, cancel := backgroundWriteCtx(ctx)
	defer cancel()
	if staging {
		return st.PruneSearchStageTail(writeCtx, s.currentRebuildGeneration(), c.MachineID, c.SessionID, history, divergeSeq, prefixHash)
	}
	return st.PruneSearchTail(writeCtx, c.MachineID, c.SessionID, history, divergeSeq, prefixHash)
}

type itemKey struct {
	seq int
	id  string
}

func chunkItems(items []proto.Item, maxItems int) [][]proto.Item {
	if len(items) == 0 {
		return nil
	}
	if maxItems <= 0 {
		maxItems = searchMaxChunkItems
	}
	var chunks [][]proto.Item
	for i := 0; i < len(items); {
		groupEnd := i + 1
		for groupEnd < len(items) && items[groupEnd].Seq == items[i].Seq {
			groupEnd++
		}
		chunk := append([]proto.Item(nil), items[i:groupEnd]...)
		next := groupEnd
		for next < len(items) {
			end := next + 1
			for end < len(items) && items[end].Seq == items[next].Seq {
				end++
			}
			if len(chunk)+(end-next) > maxItems {
				break
			}
			chunk = append(chunk, items[next:end]...)
			next = end
		}
		chunks = append(chunks, chunk)
		i = next
	}
	return chunks
}

// applyPageChunks writes one fetched page into the index in bounded chunks, advancing its cursor after every chunk
// so a yield mid-page never loses or duplicates progress. It returns whether the conversation reached its end.
func (s *Component) applyPageChunks(ctx context.Context, st indexStore, c proto.Session, cur searchCursor, page searchPage, staging bool, backfill bool) (searchCursor, bool, error) {
	return s.applyPageChunksCursor(ctx, st, c, cur, page, staging, backfill, cur != (searchCursor{}))
}

func (s *Component) applyPageChunksCursor(ctx context.Context, st indexStore, c proto.Session, cur searchCursor, page searchPage, staging bool, backfill, hasCursor bool) (searchCursor, bool, error) {
	k := searchKey{c.MachineID, c.SessionID}
	raw := slices.Clone(page.Items)
	slices.SortStableFunc(raw, func(a, b proto.Item) int { return cmp.Compare(a.Seq, b.Seq) })
	filtered := spaceborrow.Without(c.SessionID, page.Items)
	present := make(map[itemKey]bool, len(filtered))
	for _, it := range filtered {
		present[itemKey{it.Seq, it.ID}] = true
	}
	chunks := chunkItems(raw, searchMaxChunkItems)
	if len(chunks) == 0 {
		chunks = [][]proto.Item{{}}
	}
	chain := s.cursorPrefix(k)
	livePage := false
	start := time.Now()
	for i, chunk := range chunks {
		if err := ctx.Err(); err != nil {
			return cur, false, err
		}
		if s.paused(ctx) {
			return cur, false, errSearchYielded
		}
		if i > 0 && time.Since(start) >= s.search.readBudget() {
			return cur, false, errSearchBudget
		}
		var chunkFiltered []proto.Item
		for _, it := range chunk {
			if present[itemKey{it.Seq, it.ID}] {
				chunkFiltered = append(chunkFiltered, it)
			}
		}
		rows, _, _ := aisearch.IndexRows(chunkFiltered, page.CommittedToSeq)
		last, live := searchMark(chunk, page.CommittedToSeq)
		livePage = livePage || live
		sortSearchRows(rows)
		for j := range rows {
			checksum := sourceRowChecksum(rows[j])
			chain = db.SearchPrefixHash(chain, checksum)
			rows[j].Checksum = checksum
			rows[j].PrefixHash = chain
		}
		history := page.History
		if history == "" {
			history = cur.history
		}
		after := max(cur.afterSeq, last)
		skipWrite := hasCursor && !cur.reconcilePending && len(rows) == 0 && after == cur.afterSeq && history == cur.history
		if !skipWrite {
			fence := s.host.DeletionFence()
			fence.Lock()
			err := s.host.ConversationAvailable(ctx, c.MachineID, c.SessionID)
			if err == nil {
				writeCtx, cancel := backgroundWriteCtx(ctx)
				if staging {
					err = st.PutSearchStagePage(writeCtx, s.currentRebuildGeneration(), c.MachineID, c.SessionID, history, after, chain, rows)
				} else {
					err = st.PutSearchPage(writeCtx, c.MachineID, c.SessionID, history, after, chain, rows)
				}
				if err == nil {
					s.host.OwnerLines(writeCtx, c, rows, chunkFiltered)
				}
				cancel()
			}
			fence.Unlock()
			if err != nil {
				return cur, false, err
			}
			hasCursor = true
			cur.reconcilePending = false
		}
		cur = searchCursor{history: history, afterSeq: after, reconcilePending: cur.reconcilePending}
		s.setCursorPrefix(k, chain)
		if i+1 < len(chunks) {
			if err := pace(ctx, s.pacingGap(backfill, staging, 0)); err != nil {
				if ctx.Err() != nil {
					return cur, false, ctx.Err()
				}
				return cur, false, err
			}
		}
	}
	done := !page.MoreAfter || len(page.Items) == 0 || livePage
	return cur, done, nil
}

// searchReadIncremental is searchRead on an indexStore: history-token changes verify and prune only the diverged
// suffix, pages are bounded and paced, and foreground reads / database pressure yield with the cursor persisted.
func (s *Component) searchReadIncremental(ctx context.Context, st searchStore, ist indexStore, c proto.Session, cur searchCursor, backfill bool) (searchCursor, bool, error) {
	return s.searchReadIncrementalCursor(ctx, st, ist, c, cur, backfill, cur != (searchCursor{}))
}

func (s *Component) searchReadIncrementalCursor(ctx context.Context, st searchStore, ist indexStore, c proto.Session, cur searchCursor, backfill, hasCursor bool) (searchCursor, bool, error) {
	machine, session := c.MachineID, c.SessionID
	k := searchKey{machine, session}
	staging := s.staging()
	start := time.Now()
	s.noteFrozenPrefix(k, cur.history)
	var pending *searchPage
	for pages := 0; pages < searchIncrementalPagesPerRun; pages++ {
		if err := ctx.Err(); err != nil {
			return cur, false, err
		}
		if s.paused(ctx) {
			return cur, false, errSearchYielded
		}
		if err := s.host.ConversationAvailable(ctx, machine, session); err != nil {
			return cur, false, err
		}
		var page searchPage
		if pending != nil {
			page, pending = *pending, nil
		} else {
			fetched, err := s.searchFetch(ctx, machine, session, cur.afterSeq)
			if err != nil {
				if errors.Is(err, db.ErrConversationHistoryChanged) {
					// The history moved under every try of the read, so the cursor may be from its earlier numbering.
					// The next read starts over; the page that brings the new history reconciles the old prefix.
					cur.afterSeq = 0
				}
				return cur, false, err
			}
			page = fetched
		}
		if cur.history != "" && page.History != "" && page.History != cur.history {
			outcome, nextState, err := s.reconcileHistory(ctx, ist, c, cur, &page, staging)
			if err != nil {
				if nextState != nil && !s.saveVerifyState(k, nextState) && errors.Is(err, errSearchBudget) {
					// A budget-stopped verification whose checkpoint cannot fit within the global byte cap
					// explicitly falls back to a full rebuild of this conversation rather than replaying the same cursor.
					if pErr := s.pruneTail(ctx, ist, c, nextState.newHistory, 0, "", staging); pErr != nil {
						s.notePressure(pErr)
						return cur, false, pErr
					}
					cur = searchCursor{history: nextState.newHistory, afterSeq: 0}
					s.setCursorPrefix(k, "")
					pending = nil
					continue
				}
				if errors.Is(err, errSearchYielded) || errors.Is(err, errSearchBudget) {
					return cur, false, err
				}
				s.notePressure(err)
				return cur, false, err
			}
			s.saveVerifyState(k, nil)
			if outcome.identical {
				cur.reconcilePending = true // persist the replacement history and any verified raw-tail rewind even when no rows change
				cur.history = outcome.history
				s.setCursorPrefix(k, outcome.chain)
				// The indexed (searchable) prefix is unchanged, but the verified raw source tail can be lower: a
				// rewind removed only non-searchable rows (tool calls), or the source emptied completely. Move the
				// source cursor back to that real tail (including zero) so a later searchable append reusing a freed
				// sequence is not skipped by a cursor past the source end.
				if outcome.rawTailKnown && outcome.rawTail < cur.afterSeq {
					cur.afterSeq = outcome.rawTail
				}
				if page.History != "" && page.History != outcome.history {
					continue // the source changed again; refetch from the preserved cursor
				}
			} else {
				if err := s.pruneTail(ctx, ist, c, outcome.history, outcome.divergeSeq, outcome.chain, staging); err != nil {
					s.notePressure(err)
					return cur, false, err
				}
				cur = searchCursor{history: outcome.history, afterSeq: max(outcome.divergeSeq-1, 0)}
				s.setCursorPrefix(k, outcome.chain)
				pending = outcome.page
				continue
			}
		}
		newCur, done, err := s.applyPageChunksCursor(ctx, ist, c, cur, page, staging, backfill, hasCursor)
		cur = newCur
		if err != nil {
			if !errors.Is(err, errSearchYielded) && !errors.Is(err, errSearchBudget) && ctx.Err() == nil {
				s.notePressure(err)
			}
			if errors.Is(err, errSearchYielded) || errors.Is(err, errSearchBudget) {
				return cur, false, err
			}
			return cur, false, err
		}
		s.noteFrozenPrefix(k, cur.history)
		hasCursor = true
		if done {
			if s.paused(ctx) {
				return cur, false, errSearchYielded
			}
			return cur, true, nil
		}
		if err := pace(ctx, s.pacingGap(backfill, staging, pages)); err != nil {
			if ctx.Err() != nil {
				return cur, false, ctx.Err()
			}
			return cur, false, err
		}
		if s.paused(ctx) {
			return cur, false, errSearchYielded
		}
		if time.Since(start) >= s.search.readBudget() {
			return cur, false, errSearchBudget
		}
	}
	return cur, false, errSearchBudget
}
