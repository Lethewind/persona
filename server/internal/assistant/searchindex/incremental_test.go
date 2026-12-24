package searchindex

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/chatsearch"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// memIndexStore is the indexStore/searchStore in memory: live and staged generations, cursors with prefix hashes,
// deletions, resets and the write/prune/swap journal the tests assert on.
type memIndexStore struct {
	mu                    sync.Mutex
	active                map[searchKey][]db.SearchItemRow
	stage                 map[searchKey][]db.SearchItemRow
	activeCur             map[searchKey]db.SearchCursorRow
	stageCur              map[searchKey]db.SearchCursorRow
	reset                 int64
	rebuild               *db.SearchRebuildRow
	fullResets            int
	puts                  []putRecord
	prunes                []pruneRecord
	swaps                 int
	resetCalls            int
	failPut               error
	putDelay              time.Duration
	onPut                 func(stage bool, machine, session string, afterSeq int, rows []db.SearchItemRow)
	searchCalls           int
	failAfterSwapCursors  int
	failActiveCursors     int
	cursorsAfterSwapCalls int
}

type putRecord struct {
	stage            bool
	machine, session string
	history          string
	afterSeq         int
	seqs             []int
	prefixHash       string
	rows             int
}

type pruneRecord struct {
	stage            bool
	machine, session string
	history          string
	divergeSeq       int
	prefixHash       string
}

func newMemIndexStore() *memIndexStore {
	return &memIndexStore{
		active:    map[searchKey][]db.SearchItemRow{},
		stage:     map[searchKey][]db.SearchItemRow{},
		activeCur: map[searchKey]db.SearchCursorRow{},
		stageCur:  map[searchKey]db.SearchCursorRow{},
	}
}

func (m *memIndexStore) SearchReset(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reset, nil
}

func (m *memIndexStore) RequestResetAt(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reset++
	m.resetCalls++
	m.stage = map[searchKey][]db.SearchItemRow{}
	m.stageCur = map[searchKey]db.SearchCursorRow{}
	m.rebuild = &db.SearchRebuildRow{Generation: rebuildGeneration(m.reset), TargetReset: m.reset, StartedAt: now}
}

func (m *memIndexStore) PurgeSearch(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.active = map[searchKey][]db.SearchItemRow{}
	m.activeCur = map[searchKey]db.SearchCursorRow{}
	m.stage = map[searchKey][]db.SearchItemRow{}
	m.stageCur = map[searchKey]db.SearchCursorRow{}
	m.rebuild = nil
	return nil
}

func (m *memIndexStore) SearchRebuildState(context.Context) (db.SearchRebuildRow, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rebuild == nil {
		return db.SearchRebuildRow{}, false, nil
	}
	return *m.rebuild, true, nil
}

func (m *memIndexStore) BeginSearchRebuild(_ context.Context, generation string, targetReset int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stage = map[searchKey][]db.SearchItemRow{}
	m.stageCur = map[searchKey]db.SearchCursorRow{}
	m.rebuild = &db.SearchRebuildRow{Generation: generation, TargetReset: targetReset, StartedAt: time.Now()}
	return nil
}

func (m *memIndexStore) SwapSearchStage(_ context.Context, generation string, targetReset int64, caughtUp []db.SearchConversationKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rebuild == nil || m.rebuild.Generation != generation || m.rebuild.TargetReset != targetReset {
		return db.ErrSearchRebuildStale
	}
	covered := map[searchKey]bool{}
	for _, k := range caughtUp {
		covered[searchKey{k.MachineID, k.SessionID}] = true
	}
	// A partial stage read of a conversation that did not catch up (or left the inventory) is discarded; a live
	// conversation not covered is carried over whole from the live generation.
	for k := range m.stage {
		if !covered[k] {
			delete(m.stage, k)
			delete(m.stageCur, k)
		}
	}
	for k := range m.stageCur {
		if !covered[k] {
			delete(m.stageCur, k)
			delete(m.stage, k)
		}
	}
	for k, rows := range m.active {
		if covered[k] {
			continue
		}
		m.stage[k] = slices.Clone(rows)
	}
	for k, cur := range m.activeCur {
		if covered[k] {
			continue
		}
		m.stageCur[k] = cur
	}
	m.active = cloneRows(m.stage)
	m.activeCur = cloneCursors(m.stageCur)
	m.stage = map[searchKey][]db.SearchItemRow{}
	m.stageCur = map[searchKey]db.SearchCursorRow{}
	m.rebuild = nil
	m.swaps++
	if m.failAfterSwapCursors > 0 {
		m.failActiveCursors = m.failAfterSwapCursors
		m.failAfterSwapCursors = 0
	}
	return nil
}

func cloneRows(in map[searchKey][]db.SearchItemRow) map[searchKey][]db.SearchItemRow {
	out := make(map[searchKey][]db.SearchItemRow, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}
	return out
}

func cloneCursors(in map[searchKey]db.SearchCursorRow) map[searchKey]db.SearchCursorRow {
	out := make(map[searchKey]db.SearchCursorRow, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (m *memIndexStore) SearchCursors(context.Context) ([]db.SearchCursorRow, error) {
	m.mu.Lock()
	if m.failActiveCursors > 0 {
		m.failActiveCursors--
		m.cursorsAfterSwapCalls++
		m.mu.Unlock()
		return nil, errors.New("active cursor reload failed")
	}
	m.mu.Unlock()
	return m.cursorsOf(true)
}

func (m *memIndexStore) SearchStageCursors(context.Context) ([]db.SearchCursorRow, error) {
	return m.cursorsOf(false)
}

func (m *memIndexStore) cursorsOf(active bool) ([]db.SearchCursorRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.activeCur
	if !active {
		src = m.stageCur
	}
	var out []db.SearchCursorRow
	for _, c := range src {
		out = append(out, c)
	}
	return out, nil
}

func (m *memIndexStore) PutSearchItems(_ context.Context, machine, session, history string, after int, items []db.SearchItemRow, reset bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{machine, session}
	if reset {
		m.fullResets++
		delete(m.active, k)
	}
	rows := upsertRows(m.active[k], items, 0, "")
	m.active[k] = rows
	m.activeCur[k] = db.SearchCursorRow{MachineID: machine, SessionID: session, History: history, AfterSeq: after}
	return nil
}

func upsertRows(rows []db.SearchItemRow, items []db.SearchItemRow, deleteFrom int, deleteStage string) []db.SearchItemRow {
	if deleteStage == "tail" {
		rows = slices.DeleteFunc(rows, func(r db.SearchItemRow) bool { return r.Seq >= deleteFrom })
	}
	for _, it := range items {
		idx := slices.IndexFunc(rows, func(r db.SearchItemRow) bool { return r.Seq == it.Seq && r.ItemID == it.ItemID })
		if idx >= 0 {
			rows[idx] = it
		} else {
			rows = append(rows, it)
		}
	}
	sortSearchRows(rows)
	return rows
}

func (m *memIndexStore) PutSearchPage(ctx context.Context, machine, session, history string, afterSeq int, prefixHash string, items []db.SearchItemRow) error {
	return m.putPage(ctx, false, "", machine, session, history, afterSeq, prefixHash, items)
}

func (m *memIndexStore) PutSearchStagePage(ctx context.Context, generation, machine, session, history string, afterSeq int, prefixHash string, items []db.SearchItemRow) error {
	return m.putPage(ctx, true, generation, machine, session, history, afterSeq, prefixHash, items)
}

func (m *memIndexStore) putPage(ctx context.Context, stage bool, generation, machine, session, history string, afterSeq int, prefixHash string, items []db.SearchItemRow) error {
	m.mu.Lock()
	if stage {
		if m.rebuild == nil || m.rebuild.Generation != generation {
			m.mu.Unlock()
			return db.ErrSearchRebuildStale
		}
	}
	if m.putDelay > 0 {
		delay := m.putDelay
		m.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		m.mu.Lock()
	}
	if m.failPut != nil {
		err := m.failPut
		m.mu.Unlock()
		return err
	}
	k := searchKey{machine, session}
	table, cursors := m.active, m.activeCur
	if stage {
		table, cursors = m.stage, m.stageCur
	}
	table[k] = upsertRows(table[k], items, 0, "")
	cursors[k] = db.SearchCursorRow{MachineID: machine, SessionID: session, History: history, AfterSeq: afterSeq, PrefixHash: prefixHash}
	rec := putRecord{stage: stage, machine: machine, session: session, history: history, afterSeq: afterSeq, prefixHash: prefixHash, rows: len(items)}
	for _, r := range items {
		rec.seqs = append(rec.seqs, r.Seq)
	}
	m.puts = append(m.puts, rec)
	hook := m.onPut
	m.mu.Unlock()
	if hook != nil {
		hook(stage, machine, session, afterSeq, slices.Clone(items))
	}
	return nil
}

func (m *memIndexStore) PruneSearchTail(ctx context.Context, machine, session, history string, divergeSeq int, prefixHash string) error {
	return m.pruneTail(false, "", machine, session, history, divergeSeq, prefixHash)
}

func (m *memIndexStore) PruneSearchStageTail(ctx context.Context, generation, machine, session, history string, divergeSeq int, prefixHash string) error {
	return m.pruneTail(true, generation, machine, session, history, divergeSeq, prefixHash)
}

func (m *memIndexStore) pruneTail(stage bool, generation, machine, session, history string, divergeSeq int, prefixHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if stage && (m.rebuild == nil || m.rebuild.Generation != generation) {
		return db.ErrSearchRebuildStale
	}
	k := searchKey{machine, session}
	table, cursors := m.active, m.activeCur
	if stage {
		table, cursors = m.stage, m.stageCur
	}
	table[k] = slices.DeleteFunc(table[k], func(r db.SearchItemRow) bool { return r.Seq >= divergeSeq })
	cursors[k] = db.SearchCursorRow{MachineID: machine, SessionID: session, History: history, AfterSeq: max(divergeSeq-1, 0), PrefixHash: prefixHash}
	m.prunes = append(m.prunes, pruneRecord{stage: stage, machine: machine, session: session, history: history, divergeSeq: divergeSeq, prefixHash: prefixHash})
	return nil
}

func (m *memIndexStore) UpdateSearchHistory(_ context.Context, machine, session, history string, prefixHash string) error {
	return m.updateHistory(false, machine, session, history, prefixHash)
}

func (m *memIndexStore) UpdateSearchStageHistory(_ context.Context, machine, session, history string, prefixHash string) error {
	return m.updateHistory(true, machine, session, history, prefixHash)
}

func (m *memIndexStore) updateHistory(stage bool, machine, session, history string, prefixHash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cursors := m.activeCur
	if stage {
		cursors = m.stageCur
	}
	k := searchKey{machine, session}
	c := cursors[k]
	c.MachineID, c.SessionID = machine, session
	c.History, c.PrefixHash = history, prefixHash
	cursors[k] = c
	return nil
}

func (m *memIndexStore) SearchIndexRowsAfter(_ context.Context, machine, session string, afterSeq int, afterItemID string, limit int) ([]db.SearchItemRow, error) {
	return m.rowsAfter(true, machine, session, afterSeq, afterItemID, limit), nil
}

func (m *memIndexStore) SearchStageIndexRowsAfter(_ context.Context, machine, session string, afterSeq int, afterItemID string, limit int) ([]db.SearchItemRow, error) {
	return m.rowsAfter(false, machine, session, afterSeq, afterItemID, limit), nil
}

func (m *memIndexStore) rowsAfter(active bool, machine, session string, afterSeq int, afterItemID string, limit int) []db.SearchItemRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	table := m.active
	if !active {
		table = m.stage
	}
	rows := slices.Clone(table[searchKey{machine, session}])
	sortSearchRows(rows)
	out := rows[:0]
	for _, r := range rows {
		if r.Seq < afterSeq || (r.Seq == afterSeq && r.ItemID <= afterItemID) {
			continue
		}
		out = append(out, r)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (m *memIndexStore) DropSearchConversation(_ context.Context, machine, session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := searchKey{machine, session}
	delete(m.active, k)
	delete(m.stage, k)
	delete(m.activeCur, k)
	delete(m.stageCur, k)
	return nil
}

func (m *memIndexStore) SearchAssistantItems(_ context.Context, machines, sessions, words []string, per int) ([]db.SearchHitRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.searchCalls++
	var out []db.SearchHitRow
	for i := range machines {
		k := searchKey{machines[i], sessions[i]}
		var hits []db.SearchItemRow
		for _, r := range m.active[k] {
			if chatsearch.Holds(r.Folded, words) {
				hits = append(hits, r)
			}
		}
		sort.Slice(hits, func(a, b int) bool {
			if hits[a].Seq != hits[b].Seq {
				return hits[a].Seq > hits[b].Seq
			}
			return hits[a].ItemID > hits[b].ItemID
		})
		for n, r := range hits {
			if n == per {
				break
			}
			out = append(out, db.SearchHitRow{MachineID: k.machine, SessionID: k.session, Seq: r.Seq, ItemID: r.ItemID, Role: r.Role, TS: r.TS, Body: r.Body, Hits: len(hits)})
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].TS.After(out[b].TS) })
	return out, nil
}

func (m *memIndexStore) rows(active bool, session string) []db.SearchItemRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	table := m.active
	if !active {
		table = m.stage
	}
	return slices.Clone(table[searchKey{"server", session}])
}

func (m *memIndexStore) cursor(active bool, session string) (db.SearchCursorRow, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cursors := m.activeCur
	if !active {
		cursors = m.stageCur
	}
	c, ok := cursors[searchKey{"server", session}]
	return c, ok
}

// testHost is the component Host with a mutable conversation list and deletion/non-visibility answers.
type testHost struct {
	*fakeHost
	mu      sync.Mutex
	deleted map[string]bool
	denied  map[string]bool
}

func newTestHost(t testing.TB, list ...proto.Session) *testHost {
	t.Helper()
	return &testHost{
		fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t), list: list},
		deleted:  map[string]bool{},
		denied:   map[string]bool{},
	}
}

func (h *testHost) ConversationAvailable(_ context.Context, _ string, id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.deleted[id] {
		return db.ErrConversationDeleted
	}
	if h.denied[id] {
		return errors.New("conversation not visible in this space")
	}
	return nil
}

func (h *testHost) ConversationDeleted(_ context.Context, _ string, id string) (bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.deleted[id], nil
}

func (h *testHost) Conversations(context.Context) ([]proto.Session, string) {
	return slices.Clone(h.list), "main"
}

func (h *testHost) setList(list ...proto.Session) {
	h.mu.Lock()
	h.list = list
	h.mu.Unlock()
}

// testFeed pages a fake transcript after a seq with a configurable page size and history token.
type testFeed struct {
	mu           sync.Mutex
	items        map[string][]proto.Item
	history      map[string]string
	missing      map[string]bool // transcript answers not_found
	missingAfter map[string]int  // transcript answers not_found once read after this seq
	attempts     map[string]int
	page         int
	reads        []string
	delay        time.Duration
	fail         error
}

func newTestFeed() *testFeed {
	return &testFeed{items: map[string][]proto.Item{}, history: map[string]string{}, missing: map[string]bool{}, missingAfter: map[string]int{}, attempts: map[string]int{}}
}

func (f *testFeed) attemptCount(session string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.attempts[session]
}

func (f *testFeed) fetch(ctx context.Context, _ string, session string, after int) (searchPage, error) {
	if f.delay > 0 {
		select {
		case <-ctx.Done():
			return searchPage{}, ctx.Err()
		case <-time.After(f.delay):
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.attempts[session]++
	if err := f.fail; err != nil {
		f.fail = nil
		return searchPage{}, err
	}
	if f.missing[session] {
		return searchPage{}, &rpc.Error{Code: "not_found", Message: "missing"}
	}
	if at, ok := f.missingAfter[session]; ok && after >= at {
		return searchPage{}, &rpc.Error{Code: "not_found", Message: "missing"}
	}
	f.reads = append(f.reads, fmt.Sprintf("%s %d", session, after))
	var page []proto.Item
	for _, it := range f.items[session] {
		if it.Seq > after {
			page = append(page, it)
		}
	}
	more := f.page > 0 && len(page) > f.page
	if more {
		page = page[:f.page]
	}
	return searchPage{Items: slices.Clone(page), MoreAfter: more, History: f.history[session]}, nil
}

func tmsg(seq int, role, text string) proto.Item {
	return proto.Item{ID: fmt.Sprintf("i%d#0", seq), Seq: seq, Role: role, Kind: proto.KindText, Text: text, TS: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC).Add(time.Duration(seq) * time.Minute)}
}

func longConversation(n int, word string) []proto.Item {
	out := make([]proto.Item, 0, n)
	for i := 1; i <= n; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		out = append(out, tmsg(i, role, fmt.Sprintf("%s seq-%d", word, i)))
	}
	return out
}

func fastPacing(c *Component) {
	c.search.mu.Lock()
	c.search.init()
	c.search.pagePace = time.Microsecond
	c.search.backfillPace = time.Microsecond
	c.search.rebuildPace = time.Microsecond
	c.search.sweepBudgetOverride = time.Hour
	c.search.readBudgetOverride = time.Hour
	c.search.mu.Unlock()
}

func indexRig(t testing.TB, convs ...string) (*Component, *testHost, *testFeed, *memIndexStore) {
	t.Helper()
	list := make([]proto.Session, 0, len(convs))
	for i, id := range convs {
		list = append(list, proto.Session{SessionID: id, Title: id, Assistant: true, Rev: 1, UpdatedAt: time.Date(2026, 11, 13, 9, 0, i, 0, time.UTC)})
	}
	h := newTestHost(t, list...)
	feed := newTestFeed()
	st := newMemIndexStore()
	c := New(h)
	c.UseIndexFakes(feed.fetch, st)
	fastPacing(c)
	return c, h, feed, st
}

func runSweeps(t testing.TB, c *Component, done func() bool) {
	t.Helper()
	for i := 0; i < 2000; i++ {
		if done() {
			return
		}
		if next := c.searchSweep(t.Context()); next > 0 && done() {
			return
		}
	}
	t.Fatal("sweeps did not reach the expected state")
}

func answerWords(t *testing.T, c *Component, q string) []string {
	t.Helper()
	a := c.AnswerQuery(t.Context(), q)
	var out []string
	for _, r := range a.Results {
		for _, hit := range r.Hits {
			out = append(out, fmt.Sprintf("%s:%d:%s", r.SessionID, hit.Seq, hit.Snippet))
		}
	}
	return out
}

// (a) Normal append and equivalent handoff with a changed history token keep the verified prefix and cursor: zero
// full rebuilds and zero tail prunes.
func TestPrefixPreservingAppendAndEquivalentHandoff(t *testing.T) {
	c, h, feed, st := indexRig(t, "long")
	feed.page = 25
	feed.history["long"] = "h1"
	items := longConversation(450, "prefixword")
	feed.items["long"] = items
	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "long")
		return ok && cur.AfterSeq == 450
	})
	if got := len(st.rows(true, "long")); got != 450 {
		t.Fatalf("initial indexed rows %d, want 450", got)
	}
	if st.fullResets != 0 || len(st.prunes) != 0 {
		t.Fatalf("initial index did fullResets=%d prunes=%v", st.fullResets, st.prunes)
	}
	curBefore, _ := st.cursor(true, "long")
	rowsBefore := st.rows(true, "long")
	prefixBefore, _ := st.cursor(true, "long")

	// Normal append: only the new suffix is read; cursor advances, nothing is pruned or rebuilt.
	feed.reads = nil
	feed.items["long"] = append(slices.Clone(items), tmsg(451, "user", "appendtoken-451"), tmsg(452, "assistant", "appendtoken-452"))
	h.mu.Lock()
	h.list[0].Rev = 2
	h.mu.Unlock()
	runSweeps(t, c, func() bool {
		cur, _ := st.cursor(true, "long")
		return cur.AfterSeq == 452
	})
	if len(feed.reads) == 0 || feed.reads[0] != "long 450" {
		t.Fatalf("append reads %v, want to start after the cursor 450", feed.reads)
	}
	for _, r := range feed.reads {
		if r == "long 0" {
			t.Fatalf("normal append read the conversation from 0: %v", feed.reads)
		}
	}
	if st.fullResets != 0 || len(st.prunes) != 0 {
		t.Fatalf("append did fullResets=%d prunes=%v", st.fullResets, st.prunes)
	}
	if got := answerWords(t, c, "appendtoken-452"); len(got) != 1 {
		t.Fatalf("appended message not searchable: %v", got)
	}

	// Equivalent handoff: the history token moves but the transcript prefix is identical. The cursor stays
	// (afterSeq only moves forward with newly indexed messages), the history token updates, zero rebuilds.
	feed.reads = nil
	feed.history["long"] = "h2"
	feed.items["long"] = append(slices.Clone(feed.items["long"]), tmsg(453, "user", "handofftoken-453"))
	h.mu.Lock()
	h.list[0].Rev = 3
	h.mu.Unlock()
	runSweeps(t, c, func() bool {
		cur, _ := st.cursor(true, "long")
		return cur.History == "h2" && cur.AfterSeq == 453
	})
	if st.fullResets != 0 || len(st.prunes) != 0 {
		t.Fatalf("equivalent handoff did fullResets=%d prunes=%v", st.fullResets, st.prunes)
	}
	curAfter, _ := st.cursor(true, "long")
	if curAfter.History != "h2" || curAfter.AfterSeq != 453 {
		t.Fatalf("cursor after handoff %+v", curAfter)
	}
	if got := len(st.rows(true, "long")); got != 453 {
		t.Fatalf("rows after handoff %d, want 453", got)
	}
	if !slices.Equal(rowsBefore, st.rows(true, "long")[:len(rowsBefore)]) {
		t.Fatal("verified prefix rows changed during append/handoff")
	}
	if prefixBefore.PrefixHash == "" || curBefore.PrefixHash == "" {
		t.Fatal("cursor has no prefix hash")
	}
	if got := answerWords(t, c, "handofftoken-453"); len(got) != 1 {
		t.Fatalf("handoff appended message not searchable: %v", got)
	}
}

// (b) A tail revision keeps the verified prefix rows and atomically deletes/replaces only rows at or after the first
// diverged seq.
func TestTailRevisionReindexesOnlyDivergedTail(t *testing.T) {
	c, h, feed, st := indexRig(t, "long")
	feed.page = 25
	feed.history["long"] = "h1"
	feed.items["long"] = longConversation(900, "stableword")
	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "long")
		return ok && cur.AfterSeq == 900
	})
	before := st.rows(true, "long")
	if len(before) != 900 {
		t.Fatalf("initial rows %d", len(before))
	}
	prefixRows := slices.Clone(before[:699])
	st.mu.Lock()
	st.puts = nil
	st.mu.Unlock()

	revised := slices.Clone(feed.items["long"])
	for i := 699; i < 900; i++ {
		revised[i] = tmsg(i+1, "assistant", fmt.Sprintf("revisedtail seq-%d", i+1))
	}
	feed.items["long"] = revised
	feed.history["long"] = "h2"
	h.mu.Lock()
	h.list[0].Rev = 2
	h.mu.Unlock()
	runSweeps(t, c, func() bool {
		cur, _ := st.cursor(true, "long")
		return cur.History == "h2" && cur.AfterSeq == 900
	})
	if st.fullResets != 0 {
		t.Fatalf("tail revision did %d full resets", st.fullResets)
	}
	if len(st.prunes) != 1 {
		t.Fatalf("prunes %+v, want one tail prune", st.prunes)
	}
	if p := st.prunes[0]; p.divergeSeq != 700 || p.history != "h2" || p.stage {
		t.Fatalf("prune %+v, want divergeSeq 700 in live generation", p)
	}
	after := st.rows(true, "long")
	if len(after) != 900 {
		t.Fatalf("rows after tail revision %d, want 900", len(after))
	}
	if !slices.Equal(after[:699], prefixRows) {
		t.Fatal("rows before the divergence changed")
	}
	for _, rec := range st.puts {
		for _, seq := range rec.seqs {
			if seq < 700 {
				t.Fatalf("tail revision rewrote seq %d below divergeSeq 700: %+v", seq, rec)
			}
		}
	}
	if got := answerWords(t, c, "stableword seq-150"); len(got) != 1 {
		t.Fatalf("prefix message lost: %v", got)
	}
	if got := answerWords(t, c, "stableword seq-750"); len(got) != 0 {
		t.Fatalf("old tail message still searchable: %v", got)
	}
	if got := answerWords(t, c, "revisedtail seq-750"); len(got) != 1 {
		t.Fatalf("revised tail message not searchable: %v", got)
	}
}

// (c) A genuine rewind keeps the verified common prefix, atomically deletes every retracted row from divergeSeq on,
// and retracted messages are never searchable again.
func TestRewindPermanentlyRemovesRetractedItems(t *testing.T) {
	c, h, feed, st := indexRig(t, "long")
	feed.page = 20
	feed.history["long"] = "h1"
	items := longConversation(200, "rewindword")
	feed.items["long"] = items
	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "long")
		return ok && cur.AfterSeq == 200
	})
	if got := answerWords(t, c, "rewindword seq-199"); len(got) != 1 {
		t.Fatalf("tail message should start searchable: %v", got)
	}

	// Rewind to the first 80 messages: rows 81..200 are retracted.
	feed.items["long"] = slices.Clone(items[:80])
	feed.history["long"] = "h2"
	h.mu.Lock()
	h.list[0].Rev = 2
	h.mu.Unlock()
	runSweeps(t, c, func() bool {
		cur, _ := st.cursor(true, "long")
		return cur.History == "h2" && cur.AfterSeq == 80
	})
	if st.fullResets != 0 {
		t.Fatalf("rewind did %d full resets", st.fullResets)
	}
	if len(st.prunes) != 1 || st.prunes[0].divergeSeq != 81 {
		t.Fatalf("rewind prunes %+v, want divergeSeq 81", st.prunes)
	}
	if rows := st.rows(true, "long"); len(rows) != 80 || rows[len(rows)-1].Seq != 80 {
		t.Fatalf("rows after rewind %d (last %d), want 80 rows through seq 80", len(rows), rows[len(rows)-1].Seq)
	}
	for _, q := range []string{"rewindword seq-81", "rewindword seq-120", "rewindword seq-200"} {
		if got := answerWords(t, c, q); len(got) != 0 {
			t.Fatalf("retracted message %q still searchable: %v", q, got)
		}
	}
	if got := answerWords(t, c, "rewindword seq-40"); len(got) != 1 {
		t.Fatalf("common prefix message lost: %v", got)
	}

	// A branch rewrite with the same seq numbering also replaces only the rewritten tail.
	feed.items["long"] = slices.Clone(feed.items["long"])
	for i := 49; i < 80; i++ {
		feed.items["long"][i] = tmsg(i+1, "assistant", fmt.Sprintf("branchword seq-%d", i+1))
	}
	feed.history["long"] = "h3"
	h.mu.Lock()
	h.list[0].Rev = 3
	h.mu.Unlock()
	runSweeps(t, c, func() bool {
		cur, _ := st.cursor(true, "long")
		return cur.History == "h3" && cur.AfterSeq == 80
	})
	if len(st.prunes) != 2 || st.prunes[1].divergeSeq != 50 {
		t.Fatalf("branch rewrite prunes %+v, want second divergeSeq 50", st.prunes)
	}
	if got := answerWords(t, c, "rewindword seq-60"); len(got) != 0 {
		t.Fatalf("rewritten branch old message still searchable: %v", got)
	}
	if got := answerWords(t, c, "branchword seq-60"); len(got) != 1 {
		t.Fatalf("branch rewrite new message not searchable: %v", got)
	}
	if got := answerWords(t, c, "rewindword seq-20"); len(got) != 1 {
		t.Fatalf("branch rewrite lost common prefix: %v", got)
	}
}

// (d) An online staged rebuild keeps serving valid live hits until the atomic swap, never exposes staged rows early,
// and deletion, permission and space-borrow boundaries stay enforced throughout.
func TestOnlineStagedRebuildServesLiveAndHonorsBoundaries(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "old", "hidden")
	feed.history["trip"] = "h1"
	feed.history["old"] = "h1"
	feed.history["hidden"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "oldliveword trip"), tmsg(2, "assistant", "oldliveword reply")}
	feed.items["old"] = []proto.Item{tmsg(1, "user", "oldliveword old")}
	feed.items["hidden"] = []proto.Item{tmsg(1, "user", "oldliveword hidden")}
	runSweeps(t, c, func() bool {
		_, ok := st.cursor(true, "hidden")
		return ok
	})
	if got := answerWords(t, c, "oldliveword"); len(got) != 4 {
		t.Fatalf("live index before rebuild: %v", got)
	}

	// Request a full rebuild (search-reindex): the live generation stays intact and queries keep returning it.
	st.RequestResetAt(time.Now())
	hold := c.ForegroundRead()
	next := c.searchSweep(t.Context())
	if next <= 0 {
		hold()
		t.Fatalf("background sweep did not yield to a foreground read during rebuild start: next=%v", next)
	}
	if got := answerWords(t, c, "oldliveword"); len(got) != 4 {
		hold()
		t.Fatalf("live hits disappeared as soon as the rebuild was requested: %v", got)
	}
	if st.swaps != 0 || len(st.rows(true, "trip")) != 2 {
		hold()
		t.Fatalf("rebuild cleared live generation before catching up: swaps=%d live=%d", st.swaps, len(st.rows(true, "trip")))
	}
	hold()

	// New generation source: new hits for trip, a space-borrow turn that must never be indexed, and the same old.
	const borrowSecret = "borrowsecret-29609"
	feed.items["trip"] = []proto.Item{
		tmsg(1, "user", "newliveword trip"),
		{ID: "b1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "what did my notes say"},
		{ID: "b2#0", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t", Text: spaceborrow.Envelope("b1", "health", 2, borrowSecret)},
		tmsg(4, "assistant", "Here is "+borrowSecret),
		tmsg(5, "assistant", "newliveword reply"),
	}
	feed.items["old"] = []proto.Item{tmsg(1, "user", "newliveword old")}
	// "hidden" becomes denied to the main list (permission / space boundary): it leaves Conversations.
	h.mu.Lock()
	h.list = []proto.Session{
		{SessionID: "trip", Title: "trip", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 1, 0, time.UTC)},
		{SessionID: "old", Title: "old", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 2, 0, time.UTC)},
	}
	h.mu.Unlock()
	// Pause after the first staged write so staged rows exist while the rebuild is still in progress.
	var once sync.Once
	var stageHold func()
	st.mu.Lock()
	st.onPut = func(stage bool, _, session string, _ int, _ []db.SearchItemRow) {
		if stage && session == "trip" {
			once.Do(func() { stageHold = c.ForegroundRead() })
		}
	}
	st.mu.Unlock()
	feed.page = 4 // trip has multiple pages (first page holds the whole borrow turn) so the rebuild can pause
	next = c.searchSweep(t.Context())
	if next <= 0 {
		t.Fatal("rebuild did not yield after foreground read became active")
	}
	if len(st.rows(false, "trip")) == 0 {
		t.Fatalf("expected partial staged rows, got none (puts=%+v)", st.puts)
	}
	// Staged rows are not visible to live search; the live generation is still the old snapshot and newliveword
	// is not searchable yet.
	if got := answerWords(t, c, "oldliveword"); len(got) != 3 { // trip's 2 rows + old's 1; hidden is no longer listed
		t.Fatalf("live generation not serving during partial rebuild: %v", got)
	}
	if got := answerWords(t, c, "newliveword"); len(got) != 0 {
		t.Fatalf("staged rows leaked into live search before swap: %v", got)
	}
	if got := answerWords(t, c, "oldliveword hidden"); len(got) != 0 {
		t.Fatalf("permission/space boundary not enforced during rebuild: %v", got)
	}
	// Deletion during the rebuild: remove old from both generations immediately.
	h.mu.Lock()
	h.deleted["old"] = true
	h.list = h.list[:1]
	h.mu.Unlock()
	if err := c.Drop(t.Context(), "server", "old"); err != nil {
		t.Fatal(err)
	}
	if len(st.rows(true, "old")) != 0 || len(st.rows(false, "old")) != 0 {
		t.Fatal("deletion did not remove the conversation from both generations")
	}
	if got := answerWords(t, c, "oldliveword"); len(got) != 2 { // only trip's 2 rows still
		t.Fatalf("deleted conversation still searchable or live trip lost: %v", got)
	}
	if stageHold != nil {
		stageHold()
	}
	st.mu.Lock()
	st.onPut = nil
	fastPacing(c)
	st.mu.Unlock()

	// Complete the rebuild; the swap happens atomically once caught up.
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	if st.rebuild != nil {
		t.Fatal("rebuild record survived the swap")
	}
	if got := answerWords(t, c, "newliveword"); len(got) == 0 {
		t.Fatalf("new generation not searchable after swap: %v", got)
	}
	if got := answerWords(t, c, "oldliveword"); len(got) != 0 {
		t.Fatalf("old generation still searchable after swap: %v", got)
	}
	for _, q := range []string{borrowSecret, "what did my notes say"} {
		if got := answerWords(t, c, q); len(got) != 0 {
			t.Fatalf("space-borrow turn leaked after rebuild (%s): %v", q, got)
		}
	}
	if got := answerWords(t, c, "newliveword hidden"); len(got) != 0 {
		t.Fatalf("denied conversation leaked after rebuild: %v", got)
	}
	if len(st.rows(true, "old")) != 0 {
		t.Fatalf("deleted conversation rows appeared after swap: old=%d", len(st.rows(true, "old")))
	}
	// A conversation still present in the live generation but absent from the inventory (offline machine or denied
	// space) is preserved across the swap, never returned by search while unlisted, and dropped on deletion.
	if got := answerWords(t, c, "hidden"); len(got) != 0 {
		t.Fatalf("unlisted conversation rows leaked into search after swap: %v", got)
	}
}

// Background catch-up pauses cleanly while a foreground read is active or pressure is elevated, keeps its persisted
// cursor, and resumes without losing or duplicating progress.
func TestBackpressureYieldsAndResumesFromPersistedCheckpoint(t *testing.T) {
	c, _, feed, st := indexRig(t, "long")
	feed.page = 10
	feed.history["long"] = "h1"
	feed.items["long"] = longConversation(100, "paceword")
	// Pause after the first persisted page with a foreground read.
	var hold func()
	var once sync.Once
	st.mu.Lock()
	st.onPut = func(_ bool, _, _ string, after int, _ []db.SearchItemRow) {
		if after >= 10 {
			once.Do(func() { hold = c.ForegroundRead() })
		}
	}
	st.mu.Unlock()
	next := c.searchSweep(t.Context())
	if next <= 0 {
		t.Fatal("sweep did not yield to foreground read")
	}
	if hold == nil {
		t.Fatal("no foreground hold was acquired")
	}
	cur, ok := st.cursor(true, "long")
	if !ok || cur.AfterSeq == 0 || cur.AfterSeq >= 100 {
		t.Fatalf("yielded sweep did not persist a partial checkpoint: %+v", cur)
	}
	rowsAtPause := len(st.rows(true, "long"))
	if rowsAtPause == 0 || rowsAtPause >= 100 {
		t.Fatalf("rows at pause %d, want partial progress", rowsAtPause)
	}
	// While foreground is active, a sweep does nothing and yields again.
	st.mu.Lock()
	putsBefore := len(st.puts)
	st.mu.Unlock()
	next = c.searchSweep(t.Context())
	if next <= 0 || len(st.puts) != putsBefore {
		t.Fatalf("background work ran while foreground active: next=%v puts %d -> %d", next, putsBefore, len(st.puts))
	}
	hold()
	st.mu.Lock()
	st.onPut = nil
	st.mu.Unlock()

	// Pressure elevated: background yields with the checkpoint untouched.
	pressure := true
	c.SetPressureCheck(func(context.Context) bool { return pressure })
	putsBefore = len(st.puts)
	next = c.searchSweep(t.Context())
	if next <= 0 || len(st.puts) != putsBefore {
		t.Fatalf("background work ran under database pressure: next=%v", next)
	}
	pressure = false
	c.SetPressureCheck(nil)

	// Resume: progress continues from the persisted checkpoint without refetching from zero or duplicating rows.
	feed.mu.Lock()
	feed.reads = nil
	feed.mu.Unlock()
	runSweeps(t, c, func() bool {
		cur, _ := st.cursor(true, "long")
		return cur.AfterSeq == 100
	})
	feed.mu.Lock()
	reads := slices.Clone(feed.reads)
	feed.mu.Unlock()
	for _, r := range reads {
		if r == "long 0" {
			t.Fatalf("resume re-read the conversation from 0 after a persisted checkpoint: %v", reads)
		}
	}
	rows := st.rows(true, "long")
	if len(rows) != 100 {
		t.Fatalf("rows after resume %d, want 100", len(rows))
	}
	seen := map[int]bool{}
	for _, r := range rows {
		if seen[r.Seq] {
			t.Fatalf("duplicate row for seq %d after resume", r.Seq)
		}
		seen[r.Seq] = true
	}
	if got := answerWords(t, c, "paceword seq-100"); len(got) != 1 {
		t.Fatalf("last message not searchable after resume: %v", got)
	}
}

// (e) Concurrent background rebuild and interactive foreground reads: foreground latency stays bounded, no foreground
// read times out, the background yields while foreground reads are active, and the rebuild still completes.
func TestConcurrentRebuildAndForegroundReadsStress(t *testing.T) {
	c, _, feed, st := indexRig(t, "long")
	feed.page = 20
	feed.history["long"] = "h1"
	feed.items["long"] = longConversation(600, "stressold")
	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "long")
		return ok && cur.AfterSeq == 600
	})
	fastPacing(c)
	c.search.mu.Lock()
	c.search.pagePace = 200 * time.Microsecond
	c.search.backfillPace = 200 * time.Microsecond
	c.search.rebuildPace = 200 * time.Microsecond
	c.search.sweepBudgetOverride = 2 * time.Millisecond
	c.search.readBudgetOverride = 2 * time.Millisecond
	c.search.mu.Unlock()
	st.mu.Lock()
	st.putDelay = 150 * time.Microsecond
	st.mu.Unlock()

	// New generation transcript for the rebuild.
	feed.mu.Lock()
	feed.items["long"] = longConversation(600, "stressnew")
	feed.history["long"] = "h2"
	feed.mu.Unlock()
	st.RequestResetAt(time.Now())

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var maxLatency time.Duration
	var timeouts int
	var reads int
	stop := make(chan struct{})
	readErr := make(chan error, 1)
	ready := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(ready)
		for {
			select {
			case <-stop:
				return
			default:
			}
			// An interactive foreground history read: active for a crisp window, then released.
			start := time.Now()
			release := c.ForegroundRead()
			rctx, rcancel := context.WithTimeout(ctx, 250*time.Millisecond)
			a := c.searchChats(rctx, "seq-100", searchLimit)
			if rctx.Err() != nil {
				timeouts++
			}
			if len(a.Results) != 1 {
				select {
				case readErr <- fmt.Errorf("foreground search returned %d results during rebuild", len(a.Results)):
				default:
				}
			}
			rcancel()
			latency := time.Since(start)
			release()
			if latency > maxLatency {
				maxLatency = latency
			}
			if latency > 100*time.Millisecond {
				select {
				case readErr <- fmt.Errorf("foreground read took %v", latency):
				default:
				}
			}
			reads++
			if ctx.Err() != nil {
				return
			}
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	<-ready
	for i := 0; i < 5000 && st.swaps == 0; i++ {
		if err := ctx.Err(); err != nil {
			break
		}
		next := c.searchSweep(ctx)
		if next > 0 {
			select {
			case <-time.After(min(next, 5*time.Millisecond)):
			case <-ctx.Done():
			}
		}
	}
	close(stop)
	wg.Wait()
	select {
	case err := <-readErr:
		t.Fatal(err)
	default:
	}
	if ctx.Err() != nil {
		t.Fatalf("concurrent rebuild and foreground reads did not finish: swaps=%d err=%v", st.swaps, ctx.Err())
	}
	if st.swaps != 1 {
		t.Fatalf("rebuild did not complete and swap: swaps=%d", st.swaps)
	}
	if reads == 0 {
		t.Fatal("foreground reader made no reads")
	}
	if timeouts != 0 {
		t.Fatalf("foreground reads timed out: %d", timeouts)
	}
	if maxLatency > 100*time.Millisecond {
		t.Fatalf("foreground read latency %v exceeded bound", maxLatency)
	}
	if got := len(st.rows(true, "long")); got != 600 {
		t.Fatalf("rebuild rows %d, want 600", got)
	}
	if got := answerWords(t, c, "stressnew seq-600"); len(got) != 1 {
		t.Fatalf("rebuilt message not searchable: %v", got)
	}
	if got := answerWords(t, c, "stressold seq-600"); len(got) != 0 {
		t.Fatalf("old generation still searchable after swap: %v", got)
	}
	if strings.Contains(strings.Join(answerWords(t, c, "stressnew"), " "), "stressold") {
		t.Fatal("mixed generations after swap")
	}
}

// BenchmarkForegroundSearchDuringStagedRebuild measures interactive search latency while a staged rebuild runs in
// the background: foreground queries stay bounded and never wait for the rebuild to finish.
func BenchmarkForegroundSearchDuringStagedRebuild(b *testing.B) {
	h := &fakeHost{FakeBase: platformtest.NewBase(b), list: []proto.Session{{SessionID: "long", Title: "long", Assistant: true, Rev: 1}}}
	feed := newTestFeed()
	feed.page = 20
	feed.history["long"] = "h1"
	feed.items["long"] = longConversation(600, "benchold")
	st := newMemIndexStore()
	c := New(h)
	c.UseIndexFakes(feed.fetch, st)
	fastPacingBench(c)
	for i := 0; i < 1000; i++ {
		c.searchSweep(context.Background())
		if cur, ok := st.cursor(true, "long"); ok && cur.AfterSeq == 600 {
			break
		}
	}
	feed.mu.Lock()
	feed.history["long"] = "h2"
	feed.items["long"] = longConversation(600, "benchnew")
	feed.mu.Unlock()
	st.RequestResetAt(time.Now())
	ctx := context.Background()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if next := c.searchSweep(ctx); next > 0 {
				select {
				case <-time.After(min(next, time.Millisecond)):
				case <-stop:
					return
				}
			}
		}
	}()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = c.AnswerQuery(ctx, "seq-100")
	}
	b.StopTimer()
	close(stop)
	wg.Wait()
}

func fastPacingBench(c *Component) {
	c.search.mu.Lock()
	c.search.init()
	c.search.pagePace = time.Microsecond
	c.search.backfillPace = time.Microsecond
	c.search.rebuildPace = time.Microsecond
	c.search.sweepBudgetOverride = time.Hour
	c.search.readBudgetOverride = time.Hour
	c.search.mu.Unlock()
}

// A live conversation temporarily absent from the inventory (an offline machine or a partial list) is carried over
// by an online rebuild swap instead of being wiped by the staged generation.
func TestStagedSwapPreservesUnreachableLiveChats(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "old", "offline")
	feed.history["trip"] = "h1"
	feed.history["old"] = "h1"
	feed.history["offline"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "oldtripword")}
	feed.items["old"] = []proto.Item{tmsg(1, "user", "oldoldword")}
	feed.items["offline"] = []proto.Item{tmsg(1, "user", "offlineword stays indexed")}
	runSweeps(t, c, func() bool {
		_, ok := st.cursor(true, "offline")
		return ok
	})
	if got := len(st.rows(true, "offline")); got != 1 {
		t.Fatalf("offline rows before rebuild %d", got)
	}
	// The inventory now omits the offline machine's conversation while the other two are rebuilt.
	h.mu.Lock()
	h.list = []proto.Session{
		{SessionID: "trip", Title: "trip", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 1, 0, time.UTC)},
		{SessionID: "old", Title: "old", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 2, 0, time.UTC)},
	}
	h.mu.Unlock()
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "newtripword")}
	feed.items["old"] = []proto.Item{tmsg(1, "user", "newoldword")}
	feed.history["trip"] = "h2"
	feed.history["old"] = "h2"
	st.RequestResetAt(time.Now())
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	if rows := st.rows(true, "offline"); len(rows) != 1 || rows[0].Body != "offlineword stays indexed" {
		t.Fatalf("offline live conversation wiped by staged swap: %+v", rows)
	}
	if cur, ok := st.cursor(true, "offline"); !ok || cur.AfterSeq != 1 {
		t.Fatalf("offline live cursor lost by staged swap: %+v ok=%v", cur, ok)
	}
	if got := answerWords(t, c, "newtripword"); len(got) != 1 {
		t.Fatalf("rebuilt conversation not searchable after swap: %v", got)
	}
	if got := answerWords(t, c, "offlineword"); len(got) != 0 {
		t.Fatalf("conversation outside the inventory returned during rebuild: %v", got)
	}
	// Once the machine lists it again, the preserved live rows and cursor are still there and searchable.
	h.mu.Lock()
	h.list = append(h.list, proto.Session{SessionID: "offline", Title: "offline", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 3, 0, time.UTC)})
	h.mu.Unlock()
	if got := answerWords(t, c, "offlineword"); len(got) != 1 {
		t.Fatalf("preserved offline conversation not searchable once listed again: %v", got)
	}
}

// A swap from a sweep that was working on an older rebuild generation is refused after a newer reset replaces the
// generation, never publishing half-built rows or clearing the new generation's rebuild record.
func TestStaleStagedSwapRejectedWhenNewerResetArrives(t *testing.T) {
	c, _, feed, st := indexRig(t, "long")
	feed.history["long"] = "h1"
	feed.items["long"] = []proto.Item{tmsg(1, "user", "oldgenerationword")}
	runSweeps(t, c, func() bool {
		_, ok := st.cursor(true, "long")
		return ok
	})
	st.RequestResetAt(time.Now()) // generation reset-1
	if !c.searchLoad(t.Context(), st) {
		t.Fatal("searchLoad failed")
	}
	if !c.staging() {
		t.Fatal("rebuild request did not enter staging")
	}
	// A second search-reindex arrives before the old sweep swaps.
	st.RequestResetAt(time.Now()) // generation reset-2, stage cleared
	err := c.swapStaged(t.Context(), st, nil)
	if !errors.Is(err, db.ErrSearchRebuildStale) {
		t.Fatalf("stale swap error = %v, want ErrSearchRebuildStale", err)
	}
	if st.swaps != 0 {
		t.Fatal("stale swap published rows")
	}
	rb, ok, _ := st.SearchRebuildState(t.Context())
	if !ok || rb.Generation != "reset-2" || rb.TargetReset != 2 {
		t.Fatalf("stale swap changed the newer rebuild record: %+v ok=%v", rb, ok)
	}
	if got := answerWords(t, c, "oldgenerationword"); len(got) != 1 {
		t.Fatalf("stale swap disturbed the live generation: %v", got)
	}
	// The next sweep reloads the newer generation, rebuilds and swaps it.
	feed.items["long"] = []proto.Item{tmsg(1, "user", "newgenerationword")}
	feed.history["long"] = "h2"
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	if st.rebuild != nil {
		t.Fatalf("new generation rebuild record left behind: %+v", st.rebuild)
	}
	if got := answerWords(t, c, "newgenerationword"); len(got) != 1 {
		t.Fatalf("new generation not searchable after swap: %v", got)
	}
	if got := answerWords(t, c, "oldgenerationword"); len(got) != 0 {
		t.Fatalf("old generation still searchable after new swap: %v", got)
	}
}

// A conversation that was only partially staged, then left the inventory, is not caught up: the swap discards its
// partial stage and preserves its complete previous live generation instead of leaving a truncated index.
func TestStagedSwapDiscardsPartialStageAndKeepsCompleteLiveIndex(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "offline")
	feed.history["trip"] = "h1"
	feed.history["offline"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "oldtripword")}
	feed.items["offline"] = []proto.Item{
		tmsg(1, "user", "oldofflineword one"),
		tmsg(2, "assistant", "oldofflineword two"),
		tmsg(3, "user", "oldofflineword three"),
	}
	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "offline")
		return ok && cur.AfterSeq == 3
	})
	// The offline machine disappears from the inventory after earlier sweeps left a partial staged read of it.
	h.mu.Lock()
	h.list = []proto.Session{{SessionID: "trip", Title: "trip", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 1, 0, time.UTC)}}
	h.mu.Unlock()
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "newtripword")}
	feed.history["trip"] = "h2"
	st.RequestResetAt(time.Now())
	if !c.searchLoad(t.Context(), st) {
		t.Fatal("searchLoad failed")
	}
	// A partial staged page and cursor for offline exist in the stage, but offline is not caught up now.
	partial := db.SearchItemRow{Seq: 1, ItemID: "o1#0", Role: "user", Body: "partialofflineword", Folded: "partialofflineword"}
	partial.Checksum = db.SearchRowChecksum(partial.Seq, partial.ItemID, partial.Role, partial.Body, partial.Folded)
	partial.PrefixHash = db.SearchPrefixHash("", partial.Checksum)
	if err := st.PutSearchStagePage(t.Context(), st.rebuild.Generation, "server", "offline", "h2", 1, partial.PrefixHash, []db.SearchItemRow{partial}); err != nil {
		t.Fatal(err)
	}
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	if got := answerWords(t, c, "newtripword"); len(got) != 1 {
		t.Fatalf("caught-up listed conversation not swapped: %v", got)
	}
	rows := st.rows(true, "offline")
	if len(rows) != 3 {
		t.Fatalf("offline live rows after swap %d, want complete 3-row live generation: %+v", len(rows), rows)
	}
	for i, r := range rows {
		if r.Body != []string{"oldofflineword one", "oldofflineword two", "oldofflineword three"}[i] {
			t.Fatalf("offline row %d = %q, partial stage or lost live row", i, r.Body)
		}
	}
	if got := answerWords(t, c, "partialofflineword"); len(got) != 0 {
		t.Fatalf("partial staged row survived swap: %v", got)
	}
	if cur, ok := st.cursor(true, "offline"); !ok || cur.History != "h1" || cur.AfterSeq != 3 {
		t.Fatalf("offline live cursor after swap %+v ok=%v, want h1 through 3", cur, ok)
	}
	// The preserved conversation is searchable with its old live rows when it is listed again.
	h.mu.Lock()
	h.list = append(h.list, proto.Session{SessionID: "offline", Title: "offline", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 2, 0, time.UTC)})
	h.mu.Unlock()
	if got := answerWords(t, c, "oldofflineword two"); len(got) != 1 {
		t.Fatalf("preserved complete live conversation not searchable: %v", got)
	}
}

// If reloading active cursors fails right after a successful swap, the component forces a reload on the next sweep so
// live conversations preserved by the swap do not stay missing from memory until a restart.
func TestSwapCursorReloadFailureRetriesAndRestoresMemoryCursors(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "offline")
	feed.history["trip"] = "h1"
	feed.history["offline"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "beforetrip")}
	feed.items["offline"] = []proto.Item{tmsg(1, "user", "offlineword preserved")}
	runSweeps(t, c, func() bool {
		_, ok := st.cursor(true, "offline")
		return ok
	})
	h.mu.Lock()
	h.list = []proto.Session{{SessionID: "trip", Title: "trip", Assistant: true, Rev: 2, UpdatedAt: time.Date(2026, 11, 13, 9, 0, 1, 0, time.UTC)}}
	h.mu.Unlock()
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "aftertrip")}
	feed.history["trip"] = "h2"
	st.mu.Lock()
	st.failAfterSwapCursors = 1
	st.mu.Unlock()
	st.RequestResetAt(time.Now())
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	if st.cursorsAfterSwapCalls == 0 {
		t.Fatal("reload failure was not exercised")
	}
	// The swap happened, but the cursor reload failed: the component must not think its cursors are loaded.
	if c.search.loaded {
		t.Fatal("component kept loaded=true after cursor reload failure")
	}
	if _, ok := c.IndexCursorOf("server", "offline"); ok {
		t.Fatal("offline cursor unexpectedly present before reload")
	}
	// The next sweep reloads active cursors from the database despite the unchanged reset count.
	if next := c.searchSweep(t.Context()); next < 0 {
		t.Fatalf("sweep next %v", next)
	}
	if !c.search.loaded {
		t.Fatal("component did not reload cursors on the next sweep")
	}
	if _, ok := c.IndexCursorOf("server", "offline"); !ok {
		t.Fatal("preserved offline live cursor missing from memory after retry reload")
	}
	if rows := st.rows(true, "offline"); len(rows) != 1 || rows[0].Body != "offlineword preserved" {
		t.Fatalf("preserved offline rows lost: %+v", rows)
	}
}

// A staged rebuild whose listed conversation answers not_found (0 pages read) must not count it as caught up: the
// swap still completes for the other, caught-up conversation, while the missing transcript's complete live index is
// carried over intact and stays searchable, and is not re-read until its version changes.
func TestStagedRebuildMissingTranscriptKeepsLiveIndex(t *testing.T) {
	c, _, feed, st := indexRig(t, "trip", "missing")
	feed.history["trip"] = "h1"
	feed.history["missing"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "oldtripword")}
	feed.items["missing"] = []proto.Item{tmsg(1, "user", "missingword one"), tmsg(2, "assistant", "missingword two")}
	runSweeps(t, c, func() bool {
		_, tripOK := st.cursor(true, "trip")
		_, missingOK := st.cursor(true, "missing")
		return tripOK && missingOK
	})
	if got := answerWords(t, c, "missingword"); len(got) != 2 {
		t.Fatalf("initial missing-transcript live index: %v", got)
	}

	// New generation: trip has new words, and missing's transcript now answers not_found.
	feed.mu.Lock()
	feed.history["trip"] = "h2"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "newtripword")}
	feed.missing["missing"] = true
	feed.mu.Unlock()
	st.RequestResetAt(time.Now())
	runSweeps(t, c, func() bool { return st.swaps == 1 })

	if st.swaps != 1 {
		t.Fatalf("staged rebuild swaps = %d, want 1", st.swaps)
	}
	if got := answerWords(t, c, "newtripword"); len(got) != 1 {
		t.Fatalf("caught-up conversation not swapped into the live generation: %v", got)
	}
	if got := answerWords(t, c, "oldtripword"); len(got) != 0 {
		t.Fatalf("old live rows of the caught-up conversation survived the swap: %v", got)
	}
	rows := st.rows(true, "missing")
	if len(rows) != 2 || rows[0].Body != "missingword one" || rows[1].Body != "missingword two" {
		t.Fatalf("missing-transcript live rows after swap: %+v, want the complete 2-row live generation", rows)
	}
	if got := answerWords(t, c, "missingword"); len(got) != 2 {
		t.Fatalf("missing-transcript chat no longer searchable after swap: %v", got)
	}
	if cur, ok := st.cursor(true, "missing"); !ok || cur.History != "h1" || cur.AfterSeq != 2 {
		t.Fatalf("missing-transcript live cursor after swap %+v ok=%v, want h1 through 2", cur, ok)
	}

	// Its live cursor was reloaded and the missing answer holds at this version: the next sweep must not hammer it.
	before := feed.attemptCount("missing")
	if next := c.searchSweep(t.Context()); next < 0 {
		t.Fatalf("sweep next %v", next)
	}
	if got := feed.attemptCount("missing"); got != before {
		t.Fatalf("missing-transcript chat re-read at the same version: attempts %d -> %d", before, got)
	}
	if st.swaps != 1 || len(st.rows(true, "missing")) != 2 {
		t.Fatalf("quiet sweep changed the swapped generation: swaps=%d rows=%+v", st.swaps, st.rows(true, "missing"))
	}
}

// A staged read that writes page 1 to the stage and then hits a missing transcript on page 2 must not count as
// caught up: the swap discards the partial stage rows and cursors and keeps the chat's complete live index.
func TestStagedRebuildPartialStageThenMissingKeepsLiveIndex(t *testing.T) {
	c, _, feed, st := indexRig(t, "trip", "missing")
	feed.page = 1
	feed.history["trip"] = "h1"
	feed.history["missing"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "oldtripword")}
	feed.items["missing"] = []proto.Item{
		tmsg(1, "user", "oldword one"),
		tmsg(2, "assistant", "oldword two"),
		tmsg(3, "user", "oldword three"),
	}
	runSweeps(t, c, func() bool {
		cur, ok := st.cursor(true, "missing")
		return ok && cur.AfterSeq == 3
	})
	if got := len(st.rows(true, "missing")); got != 3 {
		t.Fatalf("initial missing-transcript rows %d, want 3", got)
	}

	// New generation: missing's page 1 is staged, then page 2 answers not_found.
	feed.mu.Lock()
	feed.history["trip"] = "h2"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "newtripword")}
	feed.history["missing"] = "h2"
	feed.items["missing"] = []proto.Item{
		tmsg(1, "user", "partialword one"),
		tmsg(2, "assistant", "partialword two"),
	}
	feed.missingAfter["missing"] = 1
	feed.mu.Unlock()
	st.RequestResetAt(time.Now())
	runSweeps(t, c, func() bool { return st.swaps == 1 })

	if st.swaps != 1 {
		t.Fatalf("staged rebuild swaps = %d, want 1", st.swaps)
	}
	rows := st.rows(true, "missing")
	if len(rows) != 3 || rows[0].Body != "oldword one" || rows[1].Body != "oldword two" || rows[2].Body != "oldword three" {
		t.Fatalf("missing-transcript live rows after swap %+v, want the complete 3-row live generation", rows)
	}
	if got := answerWords(t, c, "partialword"); len(got) != 0 {
		t.Fatalf("partial staged rows survived the swap: %v", got)
	}
	if got := answerWords(t, c, "oldword"); len(got) != 3 {
		t.Fatalf("original live rows of the missing-transcript chat not searchable: %v", got)
	}
	if cur, ok := st.cursor(true, "missing"); !ok || cur.History != "h1" || cur.AfterSeq != 3 {
		t.Fatalf("missing-transcript live cursor after swap %+v ok=%v, want h1 through 3", cur, ok)
	}
	if got := answerWords(t, c, "newtripword"); len(got) != 1 {
		t.Fatalf("caught-up conversation not swapped into the live generation: %v", got)
	}
	if got := answerWords(t, c, "oldtripword"); len(got) != 0 {
		t.Fatalf("old live rows of the caught-up conversation survived the swap: %v", got)
	}
}

// A listed chat whose search version is 0 (Rev 0, epoch UpdatedAt) and that has not yet been read in a staged rebuild
// must not be mistaken for a transcript found missing: a zero-value map lookup would match version 0, skip reading
// it, and let caughtUpKeys call the rebuild caught up before the chat was covered. Once its transcript does answer
// not_found at version 0, it must still be excluded from the caught-up set so its live index survives the swap.
func TestZeroVersionUnvisitedChatNotMistakenForMissing(t *testing.T) {
	c, h, feed, st := indexRig(t, "trip", "zero")
	h.mu.Lock()
	h.list[1].Rev = 0
	h.list[1].UpdatedAt = time.Unix(0, 0).UTC()
	h.mu.Unlock()
	feed.history["trip"] = "h1"
	feed.history["zero"] = "h1"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "oldtripword")}
	feed.items["zero"] = []proto.Item{tmsg(1, "user", "oldzeroword")}
	runSweeps(t, c, func() bool {
		_, tripOK := st.cursor(true, "trip")
		_, zeroOK := st.cursor(true, "zero")
		return tripOK && zeroOK
	})
	list, _ := c.Conversations(t.Context())
	zeroVer := int64(-1)
	for _, s := range list {
		if s.SessionID == "zero" {
			zeroVer = searchVersion(s)
		}
	}
	if zeroVer != 0 {
		t.Fatalf("zero chat searchVersion = %d, want 0 so the zero-value map lookup is exercised", zeroVer)
	}

	// Rebuild generation: trip catches up first; zero's staged read is held at its fetch.
	feed.mu.Lock()
	feed.history["trip"] = "h2"
	feed.items["trip"] = []proto.Item{tmsg(1, "user", "newtripword")}
	feed.history["zero"] = "h2"
	feed.items["zero"] = []proto.Item{tmsg(1, "user", "newzeroword")}
	feed.mu.Unlock()
	st.RequestResetAt(time.Now())

	entered, blocked := make(chan struct{}), make(chan struct{})
	var once sync.Once
	orig := feed.fetch
	c.search.mu.Lock()
	c.search.fetch = func(ctx context.Context, machine, session string, after int) (searchPage, error) {
		if session == "zero" {
			once.Do(func() { close(entered); <-blocked })
		}
		return orig(ctx, machine, session, after)
	}
	c.search.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.searchSweep(t.Context())
	}()
	select {
	case <-entered:
	case <-done:
		t.Fatal("staged sweep finished without reading the zero-version unvisited chat (skipped as missing)")
	case <-time.After(5 * time.Second):
		t.Fatal("staged sweep did not reach the zero-version unvisited chat")
	}
	// trip is read and caught up; zero is not. The swap must wait for zero rather than treating it as missing.
	list, _ = c.Conversations(t.Context())
	keys, caughtUp := c.caughtUpKeys(list)
	// Now let zero's fetch answer not_found (a transcript the computer does not have at version 0).
	feed.mu.Lock()
	feed.missing["zero"] = true
	feed.mu.Unlock()
	close(blocked)
	<-done
	c.search.mu.Lock()
	c.search.fetch = orig
	c.search.mu.Unlock()
	if caughtUp {
		t.Fatalf("staged rebuild reported caught up before the zero-version chat was read: %v", keys)
	}
	runSweeps(t, c, func() bool { return st.swaps == 1 })
	if st.swaps != 1 {
		t.Fatalf("staged rebuild swaps = %d, want 1", st.swaps)
	}
	if got := answerWords(t, c, "newtripword"); len(got) != 1 {
		t.Fatalf("caught-up chat not swapped: %v", got)
	}
	if rows := st.rows(true, "zero"); len(rows) != 1 || rows[0].Body != "oldzeroword" {
		t.Fatalf("zero-version missing chat's live rows after swap: %+v, want the original live row preserved", rows)
	}
	if got := answerWords(t, c, "oldzeroword"); len(got) != 1 {
		t.Fatalf("zero-version missing chat no longer searchable after swap: %v", got)
	}
}
