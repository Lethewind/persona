package kbhistory

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func retryPage(n int64) history.HistoryPage {
	return history.HistoryPage{Deferred: true, Retry: true, DeferredReason: "incomplete", Remaining: n}
}

func retryFixture(t *testing.T, ids ...string) *historyTest {
	src := &fakeHistory{}
	for _, id := range ids {
		src.chats = append(src.chats, history.HistoryChat{ID: id, Kind: "dm"})
	}
	ht := newHistoryTest(t, src)
	ht.plan(true, nil)
	return ht
}

func retryStatus(ht *historyTest) string {
	tools := ht.driver
	return tools.historyStatusText(context.Background(), testLanguage{}, ht.e, ht.cfg, testSource)
}

func TestHistoryRetryProgressAndSourceRestart(t *testing.T) {
	for name, estimates := range map[string][]int64{
		"decreasing": {3, 2, 1},
		"restart":    {3, 2, 5, 4, 3, 2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			ht := retryFixture(t, "a")
			var last time.Time
			ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				now := ht.clock.Now()
				if n > 1 {
					st := ht.state("a")
					if st.Retries != n-1 || st.State != history.HistoryRunning || st.RetryLast != estimates[n-2] || q != ht.src.queries[0] {
						t.Fatalf("attempt %d: %+v, query %+v", n, st, q)
					}
					if now.Sub(last) < 3*time.Second || now.Before(st.RetryAt) {
						t.Fatal("pacing or deadline bypassed")
					}
					// A decrease releases the chat at once the first time; repeated empty answers back off per chat.
					wait := historyProgressBackoff(st.Retries)
					if n > 2 && estimates[n-2] < estimates[n-3] && (st.RetryAt.Sub(st.UpdatedAt) != wait && !(wait == 0 && st.RetryAt.IsZero()) ||
						st.Stalls != 0 || now.Sub(last) > wait+8*time.Second) {
						t.Fatalf("decrease waited the wrong time (want %v): %+v", wait, st)
					}
				}
				last = now
				if n <= len(estimates) {
					return retryPage(estimates[n-1]), nil, true
				}
				return history.HistoryPage{}, nil, true
			}
			ht.run()
			if st := ht.state("a"); st.State != history.HistoryDone || st.Retries != 0 || st.Deferred != len(estimates) {
				t.Fatalf("final %+v", st)
			}
			entries, err := os.ReadDir(historyBackupDir(ht.data))
			if err != nil || len(entries) != 1 {
				t.Fatalf("backups %d: %v", len(entries), err)
			}
		})
	}
}

func TestHistoryDeepCursorSurvivesRepeatedRestarts(t *testing.T) {
	// A source restart within the zero-yield retry budget keeps the deep cursor intact and delivers
	// the older page once the source catches up.
	const cursor = "9000"
	estimates := []int64{5, 4, 9, 8, 7, 6, 5}
	ht := retryFixture(t, "a")
	var previous time.Time
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		now := ht.clock.Now()
		if n == 1 {
			previous = now
			return history.HistoryPage{More: true, Older: cursor}, nil, true
		}
		seen := n - 2
		st := ht.state("a")
		if seen > len(estimates) || q.Before != cursor || q != ht.src.queries[1] ||
			st.Cursor != cursor || st.State != history.HistoryRunning || st.Retries != seen ||
			st.ZeroYieldRetries != seen || st.Read != 0 || st.Written != 0 || st.LastError != "" {
			t.Fatalf("query %d lost the deep checkpoint: %+v, %+v", n, q, st)
		}
		if now.Sub(previous) < 3*time.Second || now.Before(st.RetryAt) {
			t.Fatalf("query %d bypassed pacing or the retry deadline", n)
		}
		previous = now
		if seen > 0 {
			last := estimates[seen-1]
			stalled := seen == 1 || last >= estimates[seen-2]
			wait := historyProgressBackoff(st.Retries)
			if st.RetryLast != last || stalled && (st.Stalls != 1 || st.RetryAt.IsZero()) ||
				!stalled && (st.Stalls != 0 || wait == 0 && !st.RetryAt.IsZero() || wait > 0 && st.RetryAt.Sub(st.UpdatedAt) != wait) {
				t.Fatalf("wrong progress after %d retry answers: %+v", seen, st)
			}
		}
		if seen < len(estimates) {
			// No messages, more flag or cursors. Only the retry contract is present.
			return history.HistoryPage{Deferred: true, Retry: true, Remaining: estimates[seen]}, nil, true
		}
		return history.HistoryPage{Messages: historyConv("a", 1, recentStart(1, time.Minute), time.Minute)}, nil, true
	}
	ht.run()
	st := ht.state("a")
	if ht.src.pages != len(estimates)+2 || st.State != history.HistoryDone || st.Deferred != len(estimates) ||
		st.Read != 1 || st.Written != 1 || st.Retries != 0 || st.Stalls != 0 || st.ZeroYieldRetries != 0 || st.RetryLast != 0 || !st.RetryAt.IsZero() {
		t.Fatalf("expected completion only after the older message: %d queries, %+v", ht.src.pages, st)
	}
}

func TestHistoryRetryStalls(t *testing.T) {
	for name, estimate := range map[string]int64{"constant": 7, "chat_mode_unknown": 0, "increasing": 1} {
		t.Run(name, func(t *testing.T) {
			ht := retryFixture(t, "a")
			ht.src.hook = func(n int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
				if n > 6 {
					t.Fatal("stall limit bypassed")
				}
				if n > 1 {
					st := ht.state("a")
					if st.Stalls != n-1 || st.RetryAt.Sub(st.UpdatedAt) != time.Duration([]int{5, 10, 20, 40, 60}[n-2])*time.Minute {
						t.Fatalf("backoff %+v", st)
					}
				}
				page := retryPage(estimate)
				if name == "increasing" {
					page.Remaining = int64(n)
				}
				page.DeferredReason = name
				return page, nil, true
			}
			ht.run()
			ht.run()
			st := ht.state("a")
			if st.State != history.HistoryDeferred || st.DeferredReason != "stalled:"+name || st.Stalls != 6 || ht.src.pages != 6 || st.Finished() {
				t.Fatalf("state %+v", st)
			}
		})
	}
}

func TestHistoryRetrySawtoothBound(t *testing.T) {
	ht := retryFixture(t, "a")
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n > historyZeroYieldLimit || q != ht.src.queries[0] {
			t.Fatalf("unbounded retries or changed query at call %d: %+v", n, q)
		}
		return retryPage(int64(1 + n%2)), nil, true
	}
	ht.run()
	ht.run() // A later scheduler poll cannot silently start a new budget.
	st := ht.state("a")
	status := readStatus(ht.data)[testSource]
	if ht.src.pages != historyZeroYieldLimit || st.Retries != historyZeroYieldLimit || st.ZeroYieldRetries != historyZeroYieldLimit || st.Stalls != 0 || st.Finished() ||
		st.State != history.HistoryDeferred || st.DeferredReason != "stalled:incomplete" ||
		status.State != "deferred" || status.DeferredChats != 1 || status.RetryChats != 0 {
		t.Fatalf("expected visible deferral on the zero-yield limit despite a final decrease: %+v, %+v", st, status)
	}
}

func TestHistoryRetryYieldsAndWaitsOnce(t *testing.T) {
	ht := retryFixture(t, "a", "b")
	var first string
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		switch n {
		case 1:
			first = q.Chat
			return retryPage(9), nil, true
		case 2:
			if q.Chat == first || !ht.clock.Now().Before(ht.state(first).RetryAt) {
				t.Fatal("blocked the other chat")
			}
			if !strings.Contains(retryStatus(ht), "retrying:1") {
				t.Fatal(retryStatus(ht))
			}
		case 3:
			if q.Chat != first || ht.clock.Now().Before(ht.state(first).RetryAt) {
				t.Fatal("wrong wakeup")
			}
		}
		return history.HistoryPage{}, nil, true
	}
	ht.run()
	if ht.src.pages != 3 || readStatus(ht.data)[testSource].State != "done" {
		t.Fatalf("calls %v", ht.src.calls)
	}
}

func TestHistoryRetryStopAndReload(t *testing.T) {
	ht := retryFixture(t, "a")
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if n == 1 {
			return retryPage(12), nil, true
		}
		if n != 2 || ht.clock.Now().Before(ht.state("a").RetryAt) || q != ht.src.queries[0] {
			t.Fatal("early or changed query after restart")
		}
		return history.HistoryPage{}, nil, true
	}
	var stopped time.Time
	ht.d.sleep = func(ctx context.Context, dur time.Duration) error {
		if ss := readStatus(ht.data)[testSource]; ss.State == "retry_wait" {
			if ss.RetryChats != 1 || !ss.Until.Equal(ht.state("a").RetryAt) {
				t.Fatalf("wait status %+v", ss)
			}
			stopped = ht.clock.Now()
			if err := writeStop(ht.e, stopRecord{At: stopped, By: "tool", historyReason: NewReason("stop_file")}); err != nil {
				t.Fatal(err)
			}
		}
		return ht.clock.Sleep(ctx, dur)
	}
	ht.run()
	if stopped.IsZero() || ht.clock.Now().Sub(stopped) > 30*time.Second || ht.src.pages != 1 {
		t.Fatal("STOP missed")
	}
	if err := ht.e.RemoveStop(); err != nil {
		t.Fatal(err)
	}
	// Discard transient scheduling state and even the status mirror before reloading.
	ht.d.sleep = ht.clock.Sleep
	ht.d.remotePacer, ht.d.localPacer = nil, nil
	if err := os.Remove(historyStatusPath(ht.data)); err != nil {
		t.Fatal(err)
	}
	ht.run()
	if ht.state("a").State != history.HistoryDone {
		t.Fatal("did not resume")
	}
}

func historyCheckpointBytes(t *testing.T, st history.HistoryState) string {
	t.Helper()
	b, err := json.Marshal([]any{st.Cursor, st.Filter, st.Positions})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHistoryRetryCheckpointBytes(t *testing.T) {
	ht := retryFixture(t, "a")
	ht.d.source = testSource
	w := historyWork{id: archiveID(testSource, "a"), chat: planChat{ID: "a", FiledAs: testSource}}
	st := history.HistoryState{Source: testSource, State: history.HistoryRunning, Cursor: "81", Filter: &history.AnchorFilterState{Older: 4, Ring: []history.SourceMessage{{ID: "x", Text: "example"}}}, Positions: &history.PositionState{Have: [][2]int64{{90, 91}}, Anchors: []history.PositionAnchor{{Pos: 90}}}}
	before := historyCheckpointBytes(t, st)
	for _, remaining := range []int64{7, 6, 5} {
		page := retryPage(remaining)
		page.More, page.Older = true, "42"
		page.Messages = []history.SourceMessage{{Text: "discard"}}
		handled, done, err := ht.d.answered(context.Background(), ht.e, w, &st, page, Call{}, nil, nil)
		st = ht.state("a")
		if err != nil || !handled || done || st.State != history.HistoryRunning || st.LastError != "" || historyCheckpointBytes(t, st) != before || st.Written != 0 || st.Read != 0 {
			t.Fatalf("checkpoint %+v: %v", st, err)
		}
	}
}

func TestHistoryMissingTopicMetadataWaitsForRequeue(t *testing.T) {
	for _, reason := range []string{"unknown-newest-topic", "local_gap"} {
		t.Run(reason, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			st.Cursor = "81"
			st.Filter = &history.AnchorFilterState{Ring: []history.SourceMessage{{ID: "pending", Text: "buffered"}}}
			st.Positions.Have = [][2]int64{{50, 60}}
			if err := ht.e.PutHistoryState(w.id, *st); err != nil {
				t.Fatal(err)
			}
			before := historyCheckpointBytes(t, ht.state("g"))
			ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if n != 1 || q.Around != "100" {
					t.Fatalf("unexpected fallback while topic metadata is missing: %+v", q)
				}
				return history.HistoryPage{Deferred: true, DeferredReason: reason}, nil, true
			}
			ht.run()
			// A normal message page exists in the fixture. It cannot establish coverage
			// of topic sequence numbers, even if another scheduler poll sees it.
			ht.src.hook = nil
			ht.run()
			saved := ht.state("g")
			status := readStatus(ht.data)[testSource]
			if ht.src.pages != 1 || saved.State != history.HistoryDeferred || saved.DeferredReason != reason ||
				saved.Finished() || saved.Retries != 0 || !saved.RetryAt.IsZero() || historyCheckpointBytes(t, saved) != before ||
				status.State != "deferred" || status.RetryChats != 0 || status.DeferredChats != 1 || ht.text("g") != "" {
				t.Fatalf("unverified topic range was consumed: %+v, calls %v", saved, ht.src.calls)
			}

			// Once the source has refreshed, an explicit requeue repeats the original
			// anchor query before a successful page can change the checkpoint.
			ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if n == 2 && (q != ht.src.queries[0] || historyCheckpointBytes(t, ht.state("g")) != before) {
					t.Fatalf("changed resume query or checkpoint: %+v", q)
				}
				return history.HistoryPage{}, nil, false
			}
			if _, err := ht.driver.Call(context.Background(), "kb_history_resume",
				[]byte(`{"source":"chat","requeue_deferred":true}`)); err != nil {
				t.Fatal(err)
			}
			ht.run()
			if ht.src.pages < 2 || ht.state("g").State != history.HistoryDone || !slices.Contains(ht.kept("g"), 100) {
				t.Fatalf("did not resume the original window: %+v", ht.state("g"))
			}
		})
	}
}

func TestHistoryDeletedThousandPositions(t *testing.T) {
	ht := retryFixture(t, "a")
	ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		switch n {
		case 1:
			return history.HistoryPage{More: true, Older: "1100"}, nil, true
		case 2:
			return history.HistoryPage{More: true, Older: "700", Deferred: true, DeferredReason: "history_cursor_unknown"}, nil, true
		case 3:
			return history.HistoryPage{More: true, Older: "300", Deferred: true, DeferredReason: "history_cursor_unknown"}, nil, true
		case 4:
			return history.HistoryPage{More: true, Older: "100"}, nil, true
		}
		return history.HistoryPage{Messages: historyConv("a", 1, recentStart(1, time.Minute), time.Minute)}, nil, true
	}
	ht.run()
	var cursors []string
	for _, q := range ht.src.queries {
		cursors = append(cursors, q.Before)
	}
	if !slices.Equal(cursors, []string{"", "1100", "700", "300", "100"}) || ht.state("a").Written != 1 || ht.state("a").State != history.HistoryDone {
		t.Fatalf("queries %v, state %+v", cursors, ht.state("a"))
	}
}

func TestHistoryErrorIsNotCompletion(t *testing.T) {
	ht := retryFixture(t, "a")
	ht.src.hook = func(int, history.HistoryQuery) (history.HistoryPage, error, bool) {
		return history.HistoryPage{More: true, Older: "stuck"}, nil, true
	}
	ht.run()
	ht.src.info.History = false
	ht.run()
	ht.src.info.History = true
	// A scheduler restart drops the in-memory cache.
	ht.d = NewDriver(testHost{ht.src, ht}, "restart").newRun(ht.data)
	ht.run()
	ss := readStatus(ht.data)[testSource]
	if len(ht.notices) != 1 {
		t.Fatalf("expected one error notice, got %v", ht.notices)
	}
	if ht.src.pages != 2 || ss.State != "error" || ss.ErrorChats != 1 || !strings.Contains(retryStatus(ht), "source:chat state:state_error") {
		t.Fatalf("%+v %s", ss, retryStatus(ht))
	}
}

// status.json keeps the key "retrying" for a chat that waits for its retry, whatever the Go field is called: people and
// tools read the file (the field was renamed so it no longer shares its name with durablehistory's test hook).
func TestChatStatusKeepsTheRetryingKey(t *testing.T) {
	b, err := json.Marshal(historyChatStatus{State: history.HistoryRunning, RetryWaiting: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"retrying":true`) {
		t.Fatalf("chat status = %s, want the key retrying", b)
	}
	var back historyChatStatus
	if err := json.Unmarshal([]byte(`{"state":"running","retrying":true}`), &back); err != nil || !back.RetryWaiting {
		t.Fatalf("read back %+v (%v), want RetryWaiting", back, err)
	}
	if b, _ := json.Marshal(historyChatStatus{State: history.HistoryRunning}); strings.Contains(string(b), "retrying") {
		t.Fatalf("chat status = %s, want no retrying key when it does not wait", b)
	}
}
