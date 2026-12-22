package kbhistory

import (
	"context"
	mrand "math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// firstQueried is the chats of queries in the order each was first asked for.
func firstQueried(qs []history.HistoryQuery) []string {
	var out []string
	for _, q := range qs {
		if !slices.Contains(out, q.Chat) {
			out = append(out, q.Chat)
		}
	}
	return out
}

// Ready chats are read by rank: direct messages and chats a stopped run cut off first, then the higher yield per
// page; equal ranks rotate; the chat whose turn just ended goes again only when nothing else is ready; run_last
// chats come after every other ready chat; and when nothing is ready the earliest deadline is the wait.
func TestHistoryNextWorkRanksReadyChats(t *testing.T) {
	now := time.Date(2024, 2, 3, 12, 0, 0, 0, time.UTC)
	group := func(id string, seed float64) historyWork {
		return historyWork{chat: planChat{ID: id, Kind: "group"}, id: id, seed: seed}
	}
	cut := group("cut", 1)
	cut.interrupted = true
	dm := historyWork{chat: planChat{ID: "dm", Kind: "dm"}, id: "dm"}
	waiting := group("waiting", 50)
	waiting.retryAt = now.Add(time.Hour)
	work := []historyWork{group("tail", 1), group("busy", 50), dm, cut, group("big", 50), waiting, group("busy2", 40)}
	last := func(w historyWork) bool { return runsLast([]string{"big"}, w) }
	d := &historyDriver{yields: map[string]float64{}}
	pick := func(start int, avoid string) string {
		t.Helper()
		i, wait := nextHistoryWork(work, start, now, last, d.rank, avoid)
		if wait != 0 {
			t.Fatalf("waits %v", wait)
		}
		return work[i].id
	}
	// The interrupted chat (one message per page expected) ranks with the direct message, above it on yield.
	if got := pick(0, ""); got != "cut" {
		t.Fatalf("first %s, want cut", got)
	}
	d.observeYield("cut", 0)
	if got := pick(0, "cut"); got != "dm" {
		t.Fatalf("second %s, want dm", got)
	}
	// After its first page the interrupted chat ranks by what it gave, not first any more.
	if got := d.rank(cut); got.first || got.yield != 0 {
		t.Fatalf("cut rank %+v", got)
	}
	// Full-page chats share the top bucket and take turns from the rotation start.
	if got := pick(0, "dm"); got != "busy" {
		t.Fatalf("third %s, want busy", got)
	}
	d.observeYield("dm", 0)
	if got := pick(2, "busy"); got != "dm" { // the direct message stays first
		t.Fatalf("fourth %s, want dm", got)
	}
	if got := pick(3, "dm"); got != "busy2" {
		t.Fatalf("fifth %s, want busy2 (rotation among equals)", got)
	}
	// A chat whose pages came back nearly empty falls below the productive ones.
	d.observeYield("busy", 1)
	d.observeYield("busy", 0)
	if got := pick(0, "dm"); got != "busy2" {
		t.Fatalf("sixth %s, want busy2", got)
	}
	// The chat whose turn just ended goes again when it is the only other one ready; run_last stays after it.
	only := []historyWork{work[1], work[4]}
	if i, _ := nextHistoryWork(only, 0, now, last, d.rank, "busy"); only[i].id != "busy" {
		t.Fatalf("picked %s, want busy again", only[i].id)
	}
	if i, _ := nextHistoryWork([]historyWork{work[4], work[5]}, 0, now, last, d.rank, ""); i != 0 {
		t.Fatal("a ready run_last chat must run rather than idle")
	}
	if _, wait := nextHistoryWork([]historyWork{waiting}, 0, now, last, d.rank, ""); wait != time.Hour {
		t.Fatalf("wait %v", wait)
	}
}

// The expected yield before a chat's first page: what is left of its estimate (a page at most), one message for an
// unknown estimate, nothing while it waits out deferred answers. Buckets group powers of two up to a full page.
func TestHistoryQueuedSeedAndBuckets(t *testing.T) {
	for _, c := range []struct {
		estimate, read, retries int
		whole                   bool
		want                    float64
	}{
		{500, 0, 0, true, 50}, {500, 480, 0, true, 20}, {12, 30, 0, true, 1}, {0, 0, 0, true, 1}, {500, 0, 2, true, 0},
		// A personal read visits anchor windows, not the whole history: the listed estimate must not make it a
		// full-page candidate before its first window. A deferred personal chat still seeds at zero.
		{500, 0, 0, false, 1}, {500, 480, 0, false, 1}, {500, 0, 2, false, 0},
	} {
		w := queued(historyWork{chat: planChat{Kind: "group", Estimate: c.estimate}, need: history.ReadPlan{Whole: c.whole}},
			history.HistoryState{Read: c.read, Retries: c.retries}, false)
		if w.seed != c.want || w.interrupted {
			t.Errorf("%+v: seed %v", c, w.seed)
		}
	}
	for perPage, want := range map[float64]int{0: 0, 0.4: 0, 1: 1, 3: 2, 7: 3, 15: 4, 20: 5, 32: 6, 50: 6, 90: 6} {
		if got := historyYieldBucket(perPage); got != want {
			t.Errorf("bucket(%v) = %d, want %d", perPage, got, want)
		}
	}
}

// Repeated deferred answers back off per chat even while the estimate keeps going down: the first decrease is
// released at once, then 30s doubling up to the zero-yield limit (historyProgressBackoff itself caps at 30 minutes).
// A committed page starts over.
func TestHistoryDeferredProgressBacksOff(t *testing.T) {
	now := time.Date(2024, 2, 3, 12, 0, 0, 0, time.UTC)
	var st history.HistoryState
	want := []time.Duration{5 * time.Minute, 0, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
		8 * time.Minute}
	for i, w := range want {
		if !scheduleRetry(&st, int64(1000-i), now) {
			t.Fatalf("answer %d ended the retries", i+1)
		}
		got := time.Duration(0)
		if !st.RetryAt.IsZero() {
			got = st.RetryAt.Sub(now)
		}
		if got != w || i > 0 && st.Stalls != 0 || st.ZeroYieldRetries != i+1 {
			t.Fatalf("answer %d: wait %v, want %v (%+v)", i+1, got, w, st)
		}
	}
	if scheduleRetry(&st, int64(1000-len(want)), now) || st.ZeroYieldRetries != historyZeroYieldLimit {
		t.Fatalf("answer %d should trip the zero-yield limit: %+v", historyZeroYieldLimit, st)
	}
	if got := historyProgressBackoff(9); got != 30*time.Minute {
		t.Fatalf("backoff cap at 9 = %v, want 30m", got)
	}
	// The stall rule is unchanged: six answers without a decrease end in a visible deferral.
	stalled := history.HistoryState{}
	for i := range historyStallLimit {
		if ok := scheduleRetry(&stalled, 7, now); ok != (i < historyStallLimit-1) {
			t.Fatalf("stall %d: %v", i+1, ok)
		}
	}
	clearRetry(&st)
	if scheduleRetry(&st, 5, now); st.RetryAt.Sub(now) != 5*time.Minute || st.Retries != 1 || st.ZeroYieldRetries != 1 {
		t.Fatalf("a committed page must start a fresh budget: %+v", st)
	}
}

// The progress backoff counts every deferred answer since the last committed page, not only the consecutive
// decreases. A stall therefore does not restart its exponent when the estimate starts falling again; the stall count
// itself still resets and a new non-decrease uses the longer stall wait.
func TestHistoryProgressBackoffCountsAnswersAcrossStalls(t *testing.T) {
	now := time.Date(2024, 2, 3, 12, 0, 0, 0, time.UTC)
	var st history.HistoryState
	for _, c := range []struct {
		remaining int64
		wantWait  time.Duration
		stalls    int
	}{
		{100, 5 * time.Minute, 1},
		{100, 10 * time.Minute, 2},
		{90, 30 * time.Second, 0}, // third answer: 30 s, not the "first decrease" zero wait
		{80, time.Minute, 0},
		{80, 5 * time.Minute, 1}, // no decrease: the reset stall schedule starts at 5 min again
	} {
		if !scheduleRetry(&st, c.remaining, now) {
			t.Fatalf("answer remaining %d ended retries: %+v", c.remaining, st)
		}
		if got := st.RetryAt.Sub(now); got != c.wantWait || st.Stalls != c.stalls {
			t.Fatalf("remaining %d: wait %v stalls %d, want %v/%d (%+v)", c.remaining, got, st.Stalls, c.wantWait, c.stalls, st)
		}
	}
}

// While one chat keeps answering deferred with a falling estimate, the others read on, and the deferred chat is
// asked again only after growing waits rather than on every turn.
func TestHistoryDeferredChatYieldsToProductiveOnes(t *testing.T) {
	const n = 300
	src := &fakeHistory{
		chats: []history.HistoryChat{{ID: "stuck", Kind: "dm"}, {ID: "busy", Kind: "group", Estimate: n}},
		convs: map[string][]history.SourceMessage{"busy": historyConv("busy", n, recentStart(n, time.Hour), time.Hour)},
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, map[string]string{"busy": "full"})
	var asked []time.Time
	src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Chat != "stuck" {
			return history.HistoryPage{}, nil, false
		}
		asked = append(asked, ht.clock.Now())
		if len(asked) <= 7 {
			return retryPage(int64(100 - len(asked))), nil, true
		}
		return history.HistoryPage{}, nil, true
	}
	ht.run()
	if st := ht.state("stuck"); st.State != history.HistoryDone || st.Retries != 0 || st.Deferred != 7 {
		t.Fatalf("stuck %+v", st)
	}
	if st := ht.state("busy"); st.State != history.HistoryDone || st.Written != n {
		t.Fatalf("busy %+v", st)
	}
	// Answers 3.. each wait at least the per-chat backoff of the answer before.
	for k := 3; k < len(asked); k++ {
		if gap, min := asked[k].Sub(asked[k-1]), historyProgressBackoff(k); gap < min {
			t.Fatalf("ask %d came %v after the one before, want at least %v", k+1, gap, min)
		}
	}
}

// Direct messages are read first, then the chats with a full page left, and chats with little left last, whatever
// order the queue was shuffled into.
func TestHistoryQueueReadsDirectAndProductiveChatsFirst(t *testing.T) {
	for seed := range uint64(6) {
		src := &fakeHistory{
			chats: []history.HistoryChat{
				{ID: "tail", Kind: "group", Estimate: 2}, {ID: "busy", Kind: "group", Estimate: 400}, {ID: "dm1", Kind: "dm", Estimate: 3},
			},
			convs: map[string][]history.SourceMessage{
				"tail": historyConv("tail", 2, recentStart(2, time.Hour), time.Hour),
				"busy": historyConv("busy", 60, recentStart(60, time.Hour), time.Hour),
				"dm1":  historyConv("dm1", 3, recentStart(3, time.Hour), time.Hour),
			},
		}
		ht := newHistoryTest(t, src)
		ht.d.rng = mrand.New(mrand.NewPCG(seed, 7))
		ht.plan(true, map[string]string{"tail": "full", "busy": "full"})
		ht.run()
		if got := firstQueried(src.queries); !slices.Equal(got, []string{"dm1", "busy", "tail"}) {
			t.Fatalf("seed %d: first reads %v", seed, got)
		}
		for _, id := range []string{"tail", "busy", "dm1"} {
			if st := ht.state(id); st.State != history.HistoryDone {
				t.Fatalf("seed %d: %s %+v", seed, id, st)
			}
		}
	}
}

// A run that ends in the middle of a chat's turn (here: a shutdown while its page call is out) leaves the turn note;
// the next run reads that chat first, from where it was, ahead of chats with more to give, and keeps its progress.
func TestHistoryRestartReadsInterruptedChatFirst(t *testing.T) {
	src := &fakeHistory{
		chats: []history.HistoryChat{
			{ID: "cut", Kind: "group", Estimate: 40}, {ID: "g1", Kind: "group", Estimate: 900}, {ID: "g2", Kind: "group", Estimate: 900},
		},
		convs: map[string][]history.SourceMessage{
			"cut": historyConv("cut", 40, recentStart(40, time.Hour), time.Hour),
			"g1":  historyConv("g1", 40, recentStart(40, time.Hour), time.Hour),
			"g2":  historyConv("g2", 40, recentStart(40, time.Hour), time.Hour),
		},
	}
	ht := newHistoryTest(t, src)
	// The first run reads only cut, and is shut down during its second page call.
	ht.plan(true, map[string]string{"cut": "full", "g1": "off", "g2": "off"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	src.hook = func(k int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		if k == 2 {
			cancel()
		}
		return history.HistoryPage{}, nil, false
	}
	endedWithoutStop(t, ht, ht.d.runOnce(ctx))
	before := ht.state("cut")
	if before.Cursor == "" || before.Read == 0 || before.Finished() {
		t.Fatalf("first run left %+v", before)
	}
	if turn := readStatus(ht.data)[testSource].Turn; turn != historyHash(ht.d.key, testSource, "cut") {
		t.Fatalf("turn note %q", turn)
	}
	// Now g1 and g2 have a full page each to give, cut less than a page: cut still goes first.
	ht.plan(true, map[string]string{"g1": "full", "g2": "full"})
	src.hook = nil
	ht.d.instance = "test-2" // a new process, as after a restart
	skip := len(src.queries)
	ht.run()
	if len(src.queries) <= skip {
		t.Fatal("the second run read nothing")
	}
	q := src.queries[skip]
	if q.Chat != "cut" || q.Before != before.Cursor {
		t.Fatalf("resumed with %+v, want cut before %s", q, before.Cursor)
	}
	after := ht.state("cut")
	if after.State != history.HistoryDone || after.Read < before.Read || after.Written != 40 {
		t.Fatalf("progress lost: before %+v after %+v", before, after)
	}
	if turn := readStatus(ht.data)[testSource].Turn; turn != "" {
		t.Fatalf("turn note left after a finished run: %q", turn)
	}
}

// A checkpoint a stopped run paused in the middle of a turn is queued as interrupted, with its cursor and counters
// as they were; a pause for the chat's own pace is not.
func TestHistoryPausedCheckpointQueuesAsInterrupted(t *testing.T) {
	src := &fakeHistory{chats: []history.HistoryChat{{ID: "a", Kind: "group", Estimate: 100}, {ID: "b", Kind: "group", Estimate: 100}, {ID: "c", Kind: "group", Estimate: 100}}}
	ht := newHistoryTest(t, src)
	ht.plan(true, map[string]string{"a": "full", "b": "full", "c": "full"})
	p, _, err := ht.e.LoadPlan(testSource)
	if err != nil {
		t.Fatal(err)
	}
	needs := map[string]history.ReadPlan{}
	for _, r := range planReading(p, ht.e.Selection()) {
		needs[r.chat.ID] = r.need
	}
	for id, lastErr := range map[string]string{"a": "stopped", "b": "retry_after=1000", "c": "source_stop"} {
		need := needs[id]
		st := history.HistoryState{Source: testSource, Connector: testSource, SourceID: history.HistoryChatID(id), Mode: historyMode(need),
			State: history.HistoryPaused, LastError: lastErr, Cursor: "60", Read: 40, Written: 40, Plan: &need}
		if err := ht.e.PutHistoryState(archiveID(testSource, id), st); err != nil {
			t.Fatal(err)
		}
	}
	ht.d.source = testSource
	ht.d.yields = map[string]float64{}
	work, _, err := ht.d.sourceWork(context.Background(), ht.e, nil, false, "")
	if err != nil || len(work) != 3 {
		t.Fatalf("work %v: %v", work, err)
	}
	for _, w := range work {
		st, _, err := ht.d.loadCheckpoint(ht.e, w)
		if err != nil || st.State != history.HistoryRunning || st.Cursor != "60" || st.Read != 40 || st.Written != 40 {
			t.Fatalf("%s reloaded as %+v: %v", w.id, st, err)
		}
		if want := w.chat.ID == "a" || w.chat.ID == "c"; w.interrupted != want || ht.d.rank(w).first != want {
			t.Fatalf("%s interrupted %v", w.chat.ID, w.interrupted)
		}
	}
}

// A turn that gives under two messages a page yields once a better ranked chat is ready; a productive turn, a turn
// that has not read a page yet, and a turn whose only better chat waits or runs last do not.
func TestHistoryLowYieldTurnYields(t *testing.T) {
	now := time.Date(2024, 2, 3, 12, 0, 0, 0, time.UTC)
	probe := historyWork{chat: planChat{ID: "probe", Kind: "group"}, id: "probe", seed: 50}
	busy := historyWork{chat: planChat{ID: "busy", Kind: "group"}, id: "busy", seed: 50}
	d := &historyDriver{yields: map[string]float64{}}
	work := []historyWork{probe, busy}
	if d.betterReady(work, probe, now) {
		t.Fatal("yielded before its first page")
	}
	d.observeYield("probe", 1)
	if !d.betterReady(work, probe, now) {
		t.Fatal("a one-message turn kept going while a full-page chat was ready")
	}
	work[1].retryAt = now.Add(time.Minute)
	if d.betterReady(work, probe, now) {
		t.Fatal("yielded to a chat that is not ready")
	}
	work[1].retryAt = time.Time{}
	d.runLast = []string{"busy"}
	if d.betterReady(work, probe, now) {
		t.Fatal("yielded to a run_last chat")
	}
	d.runLast = nil
	d.yields["probe"] = 20
	if d.betterReady(work, probe, now) {
		t.Fatal("a productive turn yielded")
	}
}
