package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func syntheticBatch(seed, n int, start time.Time, step time.Duration) []record {
	out := make([]record, n)
	for i := range out {
		at := start.Add(time.Duration(i) * step).UnixMilli()
		out[i] = record{
			ID: fmt.Sprintf("%08d-1111-4222-8333-444455556666", seed+i), At: at, End: at + 500,
			Text: fmt.Sprintf("合成转写%d", seed+i), Source: "rayneo-io",
		}
	}
	return out
}

func encoded(rs []record) []byte {
	if rs == nil {
		rs = []record{}
	}
	return encode(map[string]any{"records": rs})
}

func withASR(rs []record) []record {
	for i := range rs {
		rs[i].ASR = "qwen"
		rs[i].Speaker = "self"
		rs[i].Session = "aabbccdd"
	}
	return rs
}

func countSummaryDocs(h *testHub) int {
	n := 0
	for _, d := range h.docs {
		if len(d.Tags) > 1 && d.Tags[1] == "summary" {
			n++
		}
	}
	return n
}

func TestMultiBatchDrainSummaryASRAndAckOrder(t *testing.T) {
	z := zoneOf("Asia/Shanghai")
	base := todayInZone(z).Add(10 * time.Hour)
	b1 := withASR(syntheticBatch(100, 10, base, time.Second))
	b2 := withASR(syntheticBatch(200, 10, base.Add(20*time.Second), time.Second))
	b3 := withASR(syntheticBatch(300, 3, base.Add(40*time.Second), time.Second))
	s, h := fixture(t)
	s.dir = t.TempDir()
	s.cfg.Summarize = true
	s.models = true
	h.pulls = [][]byte{encoded(b1), encoded(b2), encoded(b3)}
	h.changeReply = func(r *wire.DeviceRelayCallResult) {
		if strings.Contains(h.trace[len(h.trace)-1], `"op":"status"`) {
			r.Result = []byte(`{"transcript_sync":true,"speaker_tags":true,"asr_tags":true}`)
		}
	}
	calls := 0
	h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		if p.Label != "rayneo-summary" || len(p.Models)+len(p.Candidates) != 0 {
			t.Fatal("model routing")
		}
		return wire.ModelCompleteResult{Text: fmt.Sprintf("批次摘要%d", calls), StopReason: "end_turn"}, nil
	}
	result, err := s.run(t.Context(), h, false)
	if err != nil || result.count != 23 || result.batches != 3 || result.limited || calls != 3 {
		t.Fatal(result, err, calls)
	}
	if h.pullCalls != 3 || h.ackCalls != 3 || len(h.docs) != 26 || countSummaryDocs(h) != 3 {
		t.Fatal("wrong pull/ack/doc counts", h.pullCalls, h.ackCalls, len(h.docs), countSummaryDocs(h))
	}
	if len(h.acks[0]) != 10 || len(h.acks[1]) != 10 || len(h.acks[2]) != 3 {
		t.Fatal("batch sizes", h.acks)
	}
	// Every batch must finish all raw puts, its summary model call and summary
	// put before its ACK. A short final batch stops without an extra pull.
	pos := 2
	for i, rs := range [][]record{b1, b2, b3} {
		if !strings.Contains(h.trace[pos], `"op":"pull"`) || !strings.Contains(h.trace[pos], `"limit":10`) ||
			!strings.Contains(h.trace[pos], `"speaker_tags":true`) || !strings.Contains(h.trace[pos], `"asr_tags":true`) {
			t.Fatal("pull shape", i, h.trace[pos])
		}
		pos++
		for range rs {
			if h.trace[pos] != "put" {
				t.Fatal("put order", i, pos, h.trace[pos])
			}
			pos++
		}
		if h.trace[pos] != "model" || h.trace[pos+1] != "put" || !strings.Contains(h.trace[pos+2], `"op":"ack"`) {
			t.Fatal("summary/ack order", i, h.trace[pos:])
		}
		pos += 3
	}
	if pos != len(h.trace) {
		t.Fatal("unexpected extra requests", h.trace[pos:])
	}
	for _, r := range append(append(append([]record{}, b1...), b2...), b3...) {
		d, ok := h.docs[document(s.cfg.Device, r).ID]
		if !ok || !d.Sensitive || !strings.Contains(d.Body, r.Text) {
			t.Fatal("raw doc lost", r.ID)
		}
	}
	segments, e := s.day(todayInZone(z))
	if e != nil || len(segments) != 1 || len(segments[0].Lines) != 23 || len(segments[0].Notes) != 3 {
		t.Fatal("timeline loss", e, len(segments))
	}
	for _, x := range segments[0].Lines {
		if x.ASR != "qwen" {
			t.Fatal("ASR provenance lost", x.ASR)
		}
	}
	text := segments[0].summary()
	for i := 1; i <= 3; i++ {
		if !strings.Contains(text, fmt.Sprintf("批次摘要%d", i)) {
			t.Fatal("summary missing from timeline", i, text)
		}
	}
}

func TestMultiBatchShortEmptyReplayAndCap(t *testing.T) {
	t.Run("empty stops immediately", func(t *testing.T) {
		s, h := fixture(t)
		res, err := s.run(t.Context(), h, false)
		if err != nil || res.count != 0 || res.batches != 0 || h.pullCalls != 1 || h.ackCalls != 0 {
			t.Fatal(res, err, h.trace)
		}
	})
	t.Run("short batch stops without extra pull", func(t *testing.T) {
		s, h := fixture(t)
		h.pulls = [][]byte{encoded(syntheticBatch(10, 3, time.UnixMilli(1704067200123), time.Second))}
		res, err := s.run(t.Context(), h, false)
		if err != nil || res.count != 3 || res.batches != 1 || res.limited || h.pullCalls != 1 || h.ackCalls != 1 || len(h.docs) != 3 {
			t.Fatal(res, err, h.trace)
		}
	})
	t.Run("full then empty stops", func(t *testing.T) {
		s, h := fixture(t)
		h.pulls = [][]byte{
			encoded(syntheticBatch(20, 10, time.UnixMilli(1704067200123), time.Second)),
			encoded(nil),
		}
		res, err := s.run(t.Context(), h, false)
		if err != nil || res.count != 10 || res.batches != 1 || res.limited || h.pullCalls != 2 || h.ackCalls != 1 {
			t.Fatal(res, err, h.trace)
		}
	})
	t.Run("replayed full batch stops with no duplicate work", func(t *testing.T) {
		s, h := fixture(t)
		s.cfg.Summarize = true
		s.models = true
		batch := encoded(syntheticBatch(30, 10, time.UnixMilli(1704067200123), time.Second))
		h.pulls = [][]byte{batch, batch, batch}
		calls := 0
		h.model = func(wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			calls++
			return wire.ModelCompleteResult{Text: "合成摘要", StopReason: "end_turn"}, nil
		}
		res, err := s.run(t.Context(), h, false)
		if err != nil || res.count != 10 || res.batches != 1 || res.limited || calls != 1 || h.putCalls != 11 || h.ackCalls != 1 || h.pullCalls != 2 || !strings.Contains(res.note, "重复") {
			t.Fatal(res, err, calls, h.trace)
		}
		if len(h.docs) != 11 || countSummaryDocs(h) != 1 {
			t.Fatal("duplicate writes", len(h.docs))
		}
	})
	t.Run("batch cap is bounded", func(t *testing.T) {
		s, h := fixture(t)
		for i := 0; i < maxSyncBatches+1; i++ {
			h.pulls = append(h.pulls, encoded(syntheticBatch(1000+i*10, 10, time.UnixMilli(1704067200123).Add(time.Duration(i)*time.Minute), time.Second)))
		}
		res, err := s.run(t.Context(), h, false)
		if err != nil || res.count != limit*maxSyncBatches || res.batches != maxSyncBatches || !res.limited || h.pullCalls != maxSyncBatches || h.ackCalls != maxSyncBatches {
			t.Fatal(res, err, h.pullCalls, h.ackCalls)
		}
		if len(h.docs) != limit*maxSyncBatches {
			t.Fatal("docs", len(h.docs))
		}
	})
}

func TestMultiBatchFailureIsRetryable(t *testing.T) {
	t.Run("pull disconnect after first batch", func(t *testing.T) {
		s, h := fixture(t)
		b1 := syntheticBatch(100, 10, time.UnixMilli(1704067200123), time.Second)
		b2 := syntheticBatch(200, 10, time.UnixMilli(1704067200123).Add(time.Minute), time.Second)
		b3 := syntheticBatch(300, 5, time.UnixMilli(1704067200123).Add(2*time.Minute), time.Second)
		h.pulls = [][]byte{encoded(b1), encoded(b2), encoded(b3)}
		h.failPullAt = 2
		res, err := s.run(t.Context(), h, false)
		if err == nil || err.Code != "pull_failed" || !strings.Contains(err.Message, "10") || res.count != 10 || h.ackCalls != 1 || len(h.docs) != 10 {
			t.Fatal(res, err, h.acks)
		}
		// The acknowledged first batch is gone from the Android queue; retry
		// starts at the failed second batch.
		h.pulls = [][]byte{encoded(b2), encoded(b3)}
		h.pullCalls, h.ackCalls, h.acks, h.trace, h.failPullAt = 0, 0, nil, nil, 0
		res, err = s.run(t.Context(), h, false)
		if err != nil || res.count != 15 || res.batches != 2 || h.ackCalls != 2 || len(h.docs) != 25 {
			t.Fatal(res, err, h.trace)
		}
	})
	t.Run("ack loss replays without another model call", func(t *testing.T) {
		s, h := fixture(t)
		s.cfg.Summarize = true
		s.models = true
		b1 := syntheticBatch(100, 10, time.UnixMilli(1704067200123), time.Second)
		b2 := syntheticBatch(200, 10, time.UnixMilli(1704067200123).Add(time.Minute), time.Second)
		b3 := syntheticBatch(300, 5, time.UnixMilli(1704067200123).Add(2*time.Minute), time.Second)
		calls := 0
		h.model = func(wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			calls++
			return wire.ModelCompleteResult{Text: fmt.Sprintf("摘要%d", calls), StopReason: "end_turn"}, nil
		}
		h.pulls = [][]byte{encoded(b1), encoded(b2), encoded(b3)}
		h.failAckAt = 2
		res, err := s.run(t.Context(), h, false)
		if err == nil || err.Code != "ack_failed" || !strings.Contains(err.Message, "重试") || res.count != 10 || calls != 2 || len(h.docs) != 22 {
			t.Fatal(res, err, calls, len(h.docs))
		}
		// b2's docs and summary were written but its ACK was lost; restarting
		// replays b2 idempotently without paying for another model call.
		h.pulls = [][]byte{encoded(b2), encoded(b3)}
		h.pullCalls, h.ackCalls, h.acks, h.trace, h.failAckAt = 0, 0, nil, nil, 0
		res, err = s.run(t.Context(), h, false)
		if err != nil || res.count != 15 || res.batches != 2 || calls != 3 || len(h.docs) != 28 || countSummaryDocs(h) != 3 {
			t.Fatal(res, err, calls, len(h.docs), countSummaryDocs(h), h.trace)
		}
	})
}

func TestMultiBatchTimeLimitAndTimeout(t *testing.T) {
	t.Run("time limit stops between batches", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		s, h := fixture(t)
		h.pulls = [][]byte{
			encoded(syntheticBatch(10, 10, time.UnixMilli(1704067200123), time.Second)),
			encoded(syntheticBatch(20, 10, time.UnixMilli(1704067200123).Add(time.Minute), time.Second)),
		}
		res, err := s.run(ctx, h, false)
		if err != nil || res.count != 10 || res.batches != 1 || !res.limited || h.pullCalls != 1 || h.ackCalls != 1 {
			t.Fatal(res, err, h.trace)
		}
	})
	t.Run("cancellation after ack stops cleanly", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s, h := fixture(t)
		h.pulls = [][]byte{
			encoded(syntheticBatch(10, 10, time.UnixMilli(1704067200123), time.Second)),
			encoded(syntheticBatch(20, 10, time.UnixMilli(1704067200123).Add(time.Minute), time.Second)),
		}
		h.afterAck = func(n int) {
			if n == 1 {
				cancel()
			}
		}
		res, err := s.run(ctx, h, false)
		if err != nil || res.count != 10 || res.batches != 1 || !res.limited || h.pullCalls != 1 || h.ackCalls != 1 {
			t.Fatal(res, err, h.trace)
		}
	})
	t.Run("timeout mid-batch never acknowledges early", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s, h := fixture(t)
		batch := syntheticBatch(10, 10, time.UnixMilli(1704067200123), time.Second)
		h.pulls = [][]byte{encoded(batch)}
		s.cfg.Summarize = true
		s.models = true
		h.beforePut = func(_ context.Context, n int) error {
			if n == 2 {
				cancel()
				return context.Canceled
			}
			return nil
		}
		modelCalls := 0
		h.model = func(wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			modelCalls++
			return wire.ModelCompleteResult{Text: "合成摘要", StopReason: "end_turn"}, nil
		}
		res, err := s.run(ctx, h, false)
		if err == nil || err.Code != "write_failed" || res.count != 0 || h.ackCalls != 0 || modelCalls != 0 || len(h.docs) != 1 {
			t.Fatal(res, err, h.trace, modelCalls)
		}
		if strings.Contains(strings.Join(h.trace, " "), `"op":"ack"`) {
			t.Fatal("early ack", h.trace)
		}
		h.beforePut, h.pullCalls, h.ackCalls, h.acks, h.trace = nil, 0, 0, nil, nil
		res, err = s.run(t.Context(), h, false)
		if err != nil || res.count != 10 || res.batches != 1 || h.ackCalls != 1 || modelCalls != 1 || len(h.docs) != 11 {
			t.Fatal(res, err, modelCalls, len(h.docs), h.trace)
		}
		if len(h.acks[0]) != 10 || len(h.docs) != 11 || countSummaryDocs(h) != 1 {
			t.Fatal("retry after timeout lost data", h.acks, len(h.docs))
		}
	})
}

func TestCrossMidnightKeepsLocalDatesAndExcludesMixedSummary(t *testing.T) {
	z := zoneOf("Asia/Shanghai")
	today := todayInZone(z)
	day1 := today.AddDate(0, 0, -1)
	pre := syntheticBatch(100, 5, day1.Add(23*time.Hour+30*time.Minute), time.Second)
	post := syntheticBatch(200, 5, today, time.Second)
	b1 := append(append([]record{}, pre...), post...)
	b2 := syntheticBatch(300, 3, today.Add(2*time.Minute), time.Second)
	s, h := fixture(t)
	s.dir = t.TempDir()
	s.cfg.Summarize = true
	s.models = true
	h.pulls = [][]byte{encoded(b1), encoded(b2)}
	calls := 0
	h.model = func(wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
		calls++
		if calls == 1 {
			return wire.ModelCompleteResult{Text: "跨午夜混合摘要", StopReason: "end_turn"}, nil
		}
		return wire.ModelCompleteResult{Text: "午夜后摘要", StopReason: "end_turn"}, nil
	}
	res, err := s.run(t.Context(), h, false)
	if err != nil || res.count != 13 || res.batches != 2 || len(h.docs) != 15 || countSummaryDocs(h) != 2 {
		t.Fatal(res, err, len(h.docs), countSummaryDocs(h))
	}
	gs1, e1 := s.day(day1)
	gs2, e2 := s.day(today)
	if e1 != nil || e2 != nil || len(gs1) != 1 || len(gs2) != 1 {
		t.Fatal(e1, e2, len(gs1), len(gs2))
	}
	got := map[string]int{}
	for _, g := range append(append([]segment{}, gs1...), gs2...) {
		for _, x := range g.Lines {
			got[x.Key]++
		}
	}
	if len(got) != 13 {
		t.Fatal("row loss", len(got))
	}
	for _, v := range got {
		if v != 1 {
			t.Fatal("row duplicated", got)
		}
	}
	if len(gs1[0].Lines) != 5 || len(gs2[0].Lines) != 8 {
		t.Fatal("rows under wrong local date", len(gs1[0].Lines), len(gs2[0].Lines))
	}
	if strings.Contains(gs1[0].summary(), "跨午夜混合摘要") || strings.Contains(gs2[0].summary(), "跨午夜混合摘要") {
		t.Fatal("mixed batch summary leaked across days")
	}
	if !strings.Contains(gs2[0].summary(), "午夜后摘要") {
		t.Fatal("unrelated same-day summary missing", gs2[0].summary())
	}
	view1 := actPage(t, s, "", "date", map[string]string{"date": day1.Format(time.DateOnly)}).View
	view2 := actPage(t, s, "", "date", map[string]string{"date": today.Format(time.DateOnly)}).View
	if view1.Filter == nil || view1.Filter.Value != day1.Format(time.DateOnly) || view2.Filter == nil || view2.Filter.Value != today.Format(time.DateOnly) {
		t.Fatal("date filter changed")
	}
	if strings.Contains(allText(view1), "跨午夜混合摘要") || strings.Contains(allText(view2), "跨午夜混合摘要") || !strings.Contains(allText(view2), "午夜后摘要") {
		t.Fatal("journal date scoping")
	}
	if !strings.Contains(allText(view1), "合成转写100") || strings.Contains(allText(view1), "合成转写200") || !strings.Contains(allText(view2), "午夜后摘要") {
		t.Fatal("records crossed dates in timeline")
	}
}

func TestSyncBudgetsWithinHostLimits(t *testing.T) {
	// Connector extensions get a 2-minute host call timeout; keep a margin
	// and never make manual sync run as long as the scheduled budget.
	if manualSyncBudget >= scheduledSyncBudget || scheduledSyncBudget >= 2*time.Minute {
		t.Fatal("unsafe sync budgets", manualSyncBudget, scheduledSyncBudget)
	}
	if maxSyncBatches*limit < 100 {
		t.Fatal("catch-up cap too small")
	}
	if !strings.Contains(successToast(syncResult{count: 23, batches: 3, limited: true, note: "已保存 3 份新片段摘要。"}),
		"共 3 批") || !strings.Contains(successToast(syncResult{count: 23, batches: 3, limited: true}), "积压") {
		t.Fatal("backlog toast")
	}
}

func TestMultiBatchReviewAndPartialSummaryNote(t *testing.T) {
	base := time.Now().Add(-2 * time.Minute)
	b1 := syntheticBatch(400, 10, base, time.Second)
	b2 := syntheticBatch(500, 3, base.Add(20*time.Second), time.Second)
	for batchNo, rs := range [][]record{b1, b2} {
		for i := range rs {
			rs[i].Speaker, rs[i].Session = "self", "1122aacc"
			if i == 0 {
				rs[i].Text = fmt.Sprintf("我明天整理实验记录%s%d", []string{"甲", "乙"}[batchNo], i)
			} else {
				rs[i].Text = fmt.Sprintf("我一直喜欢用铅笔画画%s%d", []string{"甲", "乙"}[batchNo], i)
			}
		}
	}
	t.Run("review per batch", func(t *testing.T) {
		s, h := fixture(t)
		s.dir = t.TempDir()
		s.statusEnabled = true
		s.cfg.Summarize = true
		s.cfg.Review = true
		s.models = true
		h.pulls = [][]byte{encoded(b1), encoded(b2)}
		h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			if p.System != reviewInstructions {
				t.Fatal("review prompt")
			}
			var entries []map[string]any
			if json.Unmarshal([]byte(p.Messages[0].Content), &entries) != nil || len(entries) == 0 {
				t.Fatal("review input")
			}
			first, _ := entries[0]["转写"].(string)
			items := []clue{{1, "followup", first}}
			if len(entries) > 1 {
				second, _ := entries[1]["转写"].(string)
				items = append(items, clue{2, "memory", second})
			}
			return wire.ModelCompleteResult{Text: string(encode(extraction{"多批审核", items})), StopReason: "end_turn"}, nil
		}
		res, err := s.run(t.Context(), h, false)
		if err != nil || res.count != 13 || res.batches != 2 || len(h.docs) != 17 {
			t.Fatal(res, err, len(h.docs))
		}
		for _, d := range h.docs {
			if !d.Sensitive {
				t.Fatal("non-sensitive doc")
			}
		}
		s.feed.mu.RLock()
		feedRows := len(s.feed.rows)
		s.feed.mu.RUnlock()
		if feedRows != 2 || len(s.inbox(time.Now()).Things) != 2 {
			t.Fatal("review feed lost", feedRows)
		}
		if len(h.acks[0]) != 10 || len(h.acks[1]) != 3 {
			t.Fatal("ack batches", h.acks)
		}
	})
	t.Run("one summary failure keeps other batches", func(t *testing.T) {
		s, h := fixture(t)
		s.dir = t.TempDir()
		s.statusEnabled = true
		s.cfg.Summarize = true
		s.cfg.Review = true
		s.models = true
		h.pulls = [][]byte{encoded(b1), encoded(b2)}
		calls := 0
		h.model = func(p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
			calls++
			if calls == 1 {
				return wire.ModelCompleteResult{}, context.DeadlineExceeded
			}
			return wire.ModelCompleteResult{Text: string(encode(extraction{"第二批", []clue{{1, "followup", "我明天整理实验记录乙0"}}})), StopReason: "end_turn"}, nil
		}
		res, err := s.run(t.Context(), h, false)
		if err != nil || res.count != 13 || res.batches != 2 || calls != 2 || len(h.docs) != 14 || !strings.Contains(res.note, "仅保存原文") || !strings.Contains(res.note, "已保存 1 份新片段摘要") {
			t.Fatal(res, err, calls, len(h.docs))
		}
	})
}
