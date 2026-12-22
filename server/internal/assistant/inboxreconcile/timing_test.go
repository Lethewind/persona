package inboxreconcile

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func timingEvents(turn string, ttft int64) []proto.Item {
	origin := time.Unix(1000, 0)
	at := func(ms int) time.Time { return origin.Add(time.Duration(ms) * time.Millisecond) }
	input, _ := json.Marshal(map[string]string{"processing_turn": turn, "text": "hidden-draft"})
	return []proto.Item{
		{Seq: 1, Role: "user", Kind: proto.KindText, TS: origin, Text: FormatProcessingPrompt(turn, "hidden-body", nil)},
		{Seq: 2, Role: "assistant", Kind: proto.KindToolUse, TS: at(10), ToolName: "hidden-tool", ToolUseID: "hidden-use-1"},
		{Seq: 3, Role: "assistant", Kind: proto.KindText, TS: at(15), Text: "hidden-answer", TTFTMS: proto.Int64(ttft)},
		{Seq: 4, Role: "assistant", Kind: proto.KindToolUse, TS: at(20), ToolUseID: "hidden-use-2"},
		{Seq: 5, Role: "user", Kind: proto.KindToolResult, TS: at(30), ToolUseID: "hidden-use-1", Text: "hidden-result"},
		{Seq: 6, Role: "user", Kind: proto.KindToolResult, TS: at(50), ToolUseID: "hidden-use-2"},
		{Seq: 7, Role: "assistant", Kind: proto.KindToolUse, TS: at(70), ToolUseID: "hidden-submit", ToolName: "mcp__persona__inbox_suggest", ToolInput: input},
	}
}

func TestTimingToolWindows(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func([]proto.Item)
		want   string
	}{
		{"overlap", func([]proto.Item) {}, "ttft_ms=5 first_text_item_ms=15 generation_wall_ms=70 text_to_suggest_ms=55 tool_coverage=complete tool_union_ms=40 wall_outside_tools_ms=30 text_tool_union_ms=35"},
		{"folded", func(e []proto.Item) {
			e[6].ToolName = "persona_tool_call"
			e[6].ToolInput = []byte(`{"name":"inbox_draft","arguments":{"processing_turn":"hidden-turn"}}`)
		}, "tool_union_ms=40"},
		{"no_tools", func(e []proto.Item) {
			for _, i := range []int{1, 3, 4, 5} {
				e[i].Role, e[i].Kind, e[i].ToolUseID = "assistant", proto.KindText, ""
			}
		}, "tool_coverage=complete tool_union_ms=0 wall_outside_tools_ms=70 text_tool_union_ms=0"},
		{"gap_before_text", func(e []proto.Item) { e[1].Seq++ }, "ttft_ms=unknown first_text_item_ms=unknown"},
		{"missing_first_text_time", func(e []proto.Item) { e[2].TS = time.Time{}; e[3].Kind, e[3].Text = proto.KindText, "later" }, "first_text_item_ms=unknown"},
		{"unmatched", func(e []proto.Item) { e[5].ToolUseID = "other" }, "tool_coverage=partial tool_union_ms=unknown wall_outside_tools_ms=unknown"},
		{"duplicate", func(e []proto.Item) { e[3].ToolUseID = e[1].ToolUseID }, "tool_union_ms=unknown"},
		{"open", func(e []proto.Item) { e[5].Kind = proto.KindText }, "tool_union_ms=unknown"},
		{"gap", func(e []proto.Item) { e[4].Seq++ }, "tool_union_ms=unknown"},
		{"missing_time", func(e []proto.Item) { e[1].TS = time.Time{} }, "tool_union_ms=unknown"},
		{"backwards", func(e []proto.Item) { e[3].TS = e[1].TS }, "tool_union_ms=unknown"},
		{"missing_ttft", func(e []proto.Item) { e[2].TTFTMS = nil }, "ttft_ms=unknown first_text_item_ms=15"},
		{"negative", func(e []proto.Item) { e[2].TTFTMS = proto.Int64(-1) }, "ttft_ms=unknown"},
		{"zero", func(e []proto.Item) { e[2].TTFTMS = proto.Int64(0) }, "ttft_ms=0 "},
		{"no_text", func(e []proto.Item) { e[2].Text = "  " }, "first_text_item_ms=unknown generation_wall_ms=70 text_to_suggest_ms=unknown"},
		{"no_prompt_time", func(e []proto.Item) { e[0].TS = time.Time{} }, "ttft_ms=5 first_text_item_ms=unknown generation_wall_ms=unknown"},
		{"queued", func(e []proto.Item) { e[0].Queued = true }, "ttft_ms=unknown first_text_item_ms=unknown generation_wall_ms=unknown"},
		{"another_prompt", func(e []proto.Item) { e[0].Text = FormatProcessingPrompt("other", "hidden", nil) }, "ttft_ms=unknown first_text_item_ms=unknown generation_wall_ms=unknown"},
		{"other_turn", func(e []proto.Item) { e[6].ToolInput = []byte(`{"processing_turn":"other"}`) }, "generation_wall_ms=unknown"},
		{"missing_end", func(e []proto.Item) { e[6].ToolName = "not_suggest" }, "generation_wall_ms=unknown"},
		{"superseded", func(e []proto.Item) { e[5] = proto.Item{Role: "user", Kind: proto.KindText, Text: "next"} }, "ttft_ms=unknown first_text_item_ms=unknown generation_wall_ms=unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := timingEvents("hidden-turn", 5)
			tc.change(events)
			var s streamTiming
			for i := range events {
				s.observe(&events[i], "hidden-turn")
			}
			if got := s.fields(); !strings.Contains(got, tc.want) || strings.Contains(got, "hidden") {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestTimingVersionAndSave(t *testing.T) {
	var s Stages
	now := time.Now()
	s.Triaged("hidden-version", now)
	s.Queue("hidden-version", true)
	s.Released("other")
	if !s.ready.IsZero() {
		t.Fatal("stale release")
	}
	s.Released("hidden-version")
	sample := s.Begin("hidden-version", "hidden-version", now, "hidden-turn", 8)
	ObserveMounts(sample.Dispatch(t.Context()), now)
	if sample != s.ForWrite("hidden-version", "hidden-turn", 9, true) || sample.ready.IsZero() || sample.sorted.IsZero() || sample.mounts <= 0 {
		t.Fatal("lost original stages")
	}
	for _, stale := range []*Timing{s.ForWrite("other", "hidden-turn", 9, true), s.ForWrite("hidden-version", "other", 9, true), s.ForWrite("hidden-version", "hidden-turn", 10, true)} {
		if stale.turn != "" || !stale.arrival.IsZero() {
			t.Fatal("reused mismatched timing")
		}
	}
	if s.ForWrite("hidden-version", "hidden-turn", 9, false) != nil {
		t.Fatal("hand-off attributed to processing session")
	}
	sample.Saved(now, now, now, true, func(string, ...any) { t.Fatal("failed save counted") })
	next := s.Begin("new", "hidden-version", now, "hidden-last", 9)
	if !next.arrival.IsZero() || !next.sorted.IsZero() || !next.ready.IsZero() {
		t.Fatal("inherited old version")
	}
	if elapsed(now, now.Add(-1)) != "unknown" {
		t.Fatal("negative duration treated as observed")
	}
}

func TestTimingConcurrentPrivacy(t *testing.T) {
	var sessions Sessions
	const n = 32
	var wg sync.WaitGroup
	// Each session races a save against split live items and a replayed page.
	// Exactly one record per turn may contain the completed runtime window.
	for i := range n {
		wg.Go(func() {
			sid := fmt.Sprintf("hidden-session-%d", i)
			turn := fmt.Sprintf("hidden-turn-%d", i)
			var s Stages
			old := s.Begin("old", "old", time.Now(), "hidden-old", 1)
			sample := s.Begin("new", "new", time.Now(), turn, 2)
			sample.Dispatch(t.Context())
			sessions.Sent(t.Context(), sample, "hidden-machine", sid, true, nil)
			old.preparing = sample.preparing.Add(-time.Second)
			sessions.Sent(t.Context(), old, "hidden-machine", sid, false, nil)
			var mu sync.Mutex
			var lines []string
			logf := func(f string, v ...any) { mu.Lock(); defer mu.Unlock(); lines = append(lines, fmt.Sprintf(f, v...)) }
			events := timingEvents(turn, int64(i))
			sessions.Observe("other", sid, events, logf)
			sessions.Observe("hidden-machine", sid, timingEvents("hidden-old", 999), logf)
			var pair sync.WaitGroup
			pair.Go(func() { sample.Saved(time.Now(), time.Now(), time.Now(), false, logf) })
			pair.Go(func() {
				sessions.Observe("hidden-machine", sid, events[:3], logf)
				sessions.Observe("hidden-machine", sid, events[3:], logf)
				sessions.Observe("hidden-machine", sid, events, logf)
			})
			pair.Wait()
			joined := strings.Join(lines, " ")
			if strings.Contains(joined, "hidden") || strings.Contains(joined, "ttft_ms=999 ") || strings.Count(joined, "event=saved ") != 1 || strings.Count(joined, "tool_union_ms=40 ") != 1 || !strings.Contains(joined, fmt.Sprintf("ttft_ms=%d ", i)) {
				t.Error("leak, wrong turn or duplicate sample")
			}
			for _, line := range lines {
				for _, field := range strings.Fields(line) {
					if !timingField.MatchString(field) {
						t.Error("unexpected diagnostic field")
					}
				}
			}
		})
	}
	wg.Wait()
}

var timingField = regexp.MustCompile(`^(inbox_timing|event=(saved|runtime)|route=reuse|tool_coverage=(complete|unknown)|[a-z_]+_ms=(unknown|[0-9]+))$`)

func TestTimingLiveSpanWire(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`{}`, "unknown"},
		{`{"stream_text_span_ms":0}`, "0"},
		{`{"stream_text_span_ms":12}`, "12"},
		{`{"stream_text_span_ms":-1}`, "unknown"},
		{`{"stream_text_span_ms":9223372036854775807}`, "unknown"},
	} {
		items := timingEvents("turn", 5)
		if err := json.Unmarshal([]byte(tc.input), &items[2]); err != nil {
			t.Fatal(err)
		}
		var s streamTiming
		for i := range items {
			s.observe(&items[i], "turn")
		}
		if !strings.HasSuffix(s.fields(), " stream_text_span_ms="+tc.want) {
			t.Errorf("%s: %s", tc.input, s.fields())
		}
	}
}

func TestTimingConservativeSamples(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func([]proto.Item)
		want   string
	}{
		{"missing_first", func(e []proto.Item) { e[2].TTFTMS = nil; e[6].TTFTMS = proto.Int64(42) }, "ttft_ms=unknown "},
		{"invalid_first", func(e []proto.Item) { e[2].TTFTMS = proto.Int64(-1); e[6].TTFTMS = proto.Int64(42) }, "ttft_ms=unknown "},
		{"early_tool", func(e []proto.Item) { e[1].TTFTMS = proto.Int64(31) }, "ttft_ms=31 "},
		{"clock_reversed", func(e []proto.Item) { e[2].TS = e[0].TS }, "first_text_item_ms=unknown "},
		{"assistant_result", func(e []proto.Item) { e[4].Role = "assistant" }, "tool_union_ms=40 "},
		{"duplicate_terminal_id", func(e []proto.Item) { e[6].ToolUseID = e[1].ToolUseID }, "tool_union_ms=unknown "},
		{"nested", func(e []proto.Item) { e[4].ToolUseID, e[5].ToolUseID = e[5].ToolUseID, e[4].ToolUseID }, "tool_union_ms=40 wall_outside_tools_ms=30 text_tool_union_ms=35"},
		{"disjoint", func(e []proto.Item) {
			e[3], e[4] = e[4], e[3]
			e[3].Seq, e[4].Seq = 4, 5
			e[3].TS, e[4].TS = e[4].TS, e[3].TS
		}, "tool_union_ms=30 wall_outside_tools_ms=40 text_tool_union_ms=25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := timingEvents("turn", 5)
			tc.change(e)
			var s streamTiming
			for i := range e {
				s.observe(&e[i], "turn")
			}
			if got := s.fields(); !strings.Contains(got, tc.want) {
				t.Errorf("want %s, got %s", tc.want, got)
			}
		})
	}
}

func TestTimingPartialThenComplete(t *testing.T) {
	var sessions Sessions
	var stages Stages
	sample := stages.Begin("v", "v", time.Now(), "turn", 0)
	sample.Dispatch(t.Context())
	sessions.Sent(t.Context(), sample, "machine", "session", true, nil)
	events := timingEvents("turn", 5)
	var lines []string
	logf := func(f string, a ...any) { lines = append(lines, fmt.Sprintf(f, a...)) }
	sessions.Observe("machine", "session", events[:3], logf)
	sample.Saved(time.Now(), time.Now(), time.Now(), false, logf)
	sessions.Observe("machine", "session", events[3:], logf)
	sessions.Observe("machine", "session", events, logf)
	if len(lines) != 2 || strings.Count(strings.Join(lines, " "), "ttft_ms=5 ") != 1 {
		t.Errorf("duplicate measurement: %v", lines)
	}
}

func TestTimingCanceledDispatch(t *testing.T) {
	var r Sessions
	var stages Stages
	sample := stages.Begin("v", "v", time.Now(), "turn", 0)
	ctx, cancel := context.WithCancel(sample.Dispatch(t.Context()))
	cancel()
	ObserveMounts(ctx, time.Now())
	r.Sent(ctx, sample, "machine", "session", true, nil)
	r.Sent(t.Context(), sample, "machine", "session", true, context.Canceled)
	if len(r.active) != 0 || !sample.returned.IsZero() || sample.mounts != 0 {
		t.Fatal("canceled dispatch counted")
	}
	sample.Saved(time.Now(), time.Now(), time.Time{}, false, func(string, ...any) { t.Fatal("unconfirmed write counted") })
}

func TestTimingLegacyAndZero(t *testing.T) {
	for _, tc := range []struct{ payload, ttft, span string }{
		{`{}`, "unknown", "unknown"},
		{`{"ttft_ms":null,"stream_text_span_ms":null}`, "unknown", "unknown"},
		{`{"ttft_ms":0,"stream_text_span_ms":0}`, "0", "0"},
		{`{"ttft_ms":4,"stream_text_span_ms":5}`, "4", "5"},
	} {
		e := timingEvents("turn", 5)
		var item proto.Item
		if err := json.Unmarshal([]byte(tc.payload), &item); err != nil {
			t.Fatal(err)
		}
		e[2].TTFTMS, e[2].StreamTextSpanMS = item.TTFTMS, item.StreamTextSpanMS
		var s streamTiming
		for i := range e {
			s.observe(&e[i], "turn")
		}
		got := s.fields()
		if !strings.HasPrefix(got, "ttft_ms="+tc.ttft+" ") || !strings.HasSuffix(got, " stream_text_span_ms="+tc.span) || !strings.Contains(got, " tool_union_ms=40 ") {
			t.Error(got)
		}
		t.Log(got)
	}
}

func TestTimingSaveOnce(t *testing.T) {
	var sample Timing
	var wg sync.WaitGroup
	var mu sync.Mutex
	count := 0
	for range 32 {
		wg.Go(func() {
			sample.Saved(time.Now(), time.Now(), time.Now(), false, func(string, ...any) { mu.Lock(); defer mu.Unlock(); count++ })
		})
	}
	wg.Wait()
	if count != 1 {
		t.Fatalf("counted %d writes", count)
	}
}

func TestTimingWriteReceipt(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		version                                int
		invalid, failed, undone, skipped, want bool
	}{
		{name: "ack", version: 3, want: true},
		{name: "superseded", version: 4},
		{name: "not_stored", version: 3, skipped: true},
		{name: "failed", version: 3, failed: true},
		{name: "undone", version: 3, undone: true},
		{name: "invalid", version: 3, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stages Stages
			stages.Unobserved("legacy")
			sample := stages.Begin("legacy", "legacy", time.Now(), "turn", 2)
			if !sample.arrival.IsZero() {
				t.Fatal("inferred legacy arrival counted")
			}
			receipt := sample.Writing(3, time.Now())
			receipt.Snapshot(tc.version, !tc.invalid)
			if !tc.skipped {
				receipt.Confirm(tc.failed)
			}
			logged := false
			receipt.Report(tc.undone, func(f string, v ...any) {
				logged = true
				if !strings.Contains(fmt.Sprintf(f, v...), "arrival_to_saved_ms=unknown ") {
					t.Error("missing arrival treated as observed")
				}
			})
			if logged != tc.want {
				t.Errorf("saved=%t, want %t", logged, tc.want)
			}
		})
	}
}

func TestTimingCancelSecondDelivery(t *testing.T) {
	var live Stages
	first := live.Begin("one", "one", time.Now(), "active", 0)
	before := live
	attempt, turn := live.Prepare("one", "one", time.Now(), true, 0)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if turn == "" || attempt.Commit(ctx, &live) || live != before {
		t.Fatal("cancelled delivery superseded the active sample")
	}
	if live.ForWrite("one", "active", 1, true) != first {
		t.Fatal("the active suggestion lost its sample")
	}
	if attempt.Commit(t.Context(), &live) {
		t.Fatal("stale attempt overwrote a completed suggestion")
	}
	retry, next := live.Prepare("one", "one", time.Now(), true, 1)
	if next == "" || next == turn || !retry.Commit(t.Context(), &live) || retry.Commit(t.Context(), &live) {
		t.Fatal("retry did not advance exactly once")
	}
	if sample := live.ForWrite("one", next, 2, true); sample == nil || sample != retry.Sample() {
		t.Fatal("missing retry sample")
	}
	closed, turn := live.Prepare("one", "", time.Time{}, false, 2)
	if turn != "" || !closed.Commit(t.Context(), &live) || closed.Sample() != nil {
		t.Fatal("closing notice started another turn")
	}
}
