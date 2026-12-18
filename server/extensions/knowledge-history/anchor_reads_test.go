package kbhistory

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func configureMentions(t *testing.T, ht *historyTest, ignore bool, mentionSpan int) {
	t.Helper()
	configureAnchorSpans(t, ht, ignore, 0, mentionSpan)
}

func configureAnchorSpans(t *testing.T, ht *historyTest, ignore bool, mineSpan, mentionSpan int) {
	t.Helper()
	ht.selection(func(s *testSelection) {
		mr := historyMessages(t, intPtr(mineSpan), intPtr(mentionSpan), false)
		r := mr.Rules["mentions"]
		r.IgnoreBotSenders = boolPtr(ignore)
		r.IncludeAll = boolPtr(false)
		mr.Rules["mentions"] = r
		s.History[testSource] = testHistorySelection{Messages: mr, BackDays: intPtr(30)}
	})
}

func TestUnreadableCompleteCachedAnchors(t *testing.T) {
	msgs := historyConv("g", 125, recentStart(125, time.Minute), time.Minute)
	src := positionalSource("g", msgs, span(0, 59)...)
	msgs[120].SenderType = "bot"
	msgs[121].MentionedAll = true
	msgs[122].At = time.Now().UTC().AddDate(0, 0, -40)
	msgs[123].ID = msgs[60].ID
	for i := 60; i < len(msgs); i++ {
		m := msgs[i]
		a := history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mention: true, Message: &m}
		if i == 124 {
			a.Message = nil
		}
		src.anchors[m.At.Year()] = append(src.anchors[m.At.Year()], a)
	}
	src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		return history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}, nil, true
	}
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Chat != "" {
			t.Fatalf("unexpected refresh %+v", q)
		}
		return history.HistoryAnchors{}, nil, false
	}
	ht := newHistoryTest(t, src)
	configureMentions(t, ht, true, 0)
	ht.plan(true, nil)
	ht.run()
	st := ht.state("g")
	if got := ht.kept("g"); !slices.Equal(got, span(0, 119)) || st.Written != 120 || st.State != history.HistoryUnreadable {
		t.Fatalf("kept %v, written %d, state %s", got, st.Written, st.State)
	}
}

func TestUnreadableCachePermission(t *testing.T) {
	const allowed = `{"unreadable":true,"cached_anchors_allowed":true}`
	for _, tc := range []struct {
		name, raw  string
		prior      int
		incomplete bool
		callErr    error
		pace       *history.Pace
		state      string
		refresh    int
	}{
		{name: "legacy", raw: `{"unreadable":true,"local_only":true,"fill":"local"}`, state: history.HistoryUnreadable, refresh: 1},
		{name: "restricted", raw: `{"unreadable":true,"cached_anchors_allowed":false}`, state: history.HistoryUnreadable, refresh: 1},
		{name: "incomplete", raw: allowed, incomplete: true, state: history.HistoryUnreadable, refresh: 1},
		{name: "call_error", raw: allowed, callErr: &testWireError{Code: "gone"}, state: history.HistoryUnreadable},
		{name: "paced", raw: allowed, pace: &history.Pace{RetryAfterMS: 60000}, state: history.HistoryPaused},
		{name: "prior_deferral", raw: allowed, prior: 1, state: history.HistoryUnreadable},
		{name: "excluded", raw: `{"unreadable":true,"cached_anchors_allowed":true,"deferred":true,"deferred_reason":"visibility_excluded"}`, state: history.HistoryDeferred},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			st.Deferred = tc.prior
			m := ht.src.convs["g"][100]
			hit := history.HistoryAnchor{Chat: "g", Position: "100", At: m.At, Mine: true, Message: &m}
			w.cache = &historyAnchorsCache{Done: !tc.incomplete, Anchors: []history.HistoryAnchor{hit}}
			var page history.HistoryPage
			if err := json.Unmarshal([]byte(tc.raw), &page); err != nil {
				t.Fatal(err)
			}
			page.Pace = tc.pace
			ht.src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) { return page, tc.callErr, true }
			refresh := 0
			ht.src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
				if q.Chat != "g" {
					t.Fatalf("unexpected scope %+v", q)
				}
				refresh++
				fresh := m
				fresh.Text = "Fresh result #101."
				hit.Message = &fresh
				return history.HistoryAnchors{Anchors: []history.HistoryAnchor{hit}}, nil, true
			}
			if _, err := ht.d.stepPositional(context.Background(), ht.e, w, st); err != nil {
				t.Fatal(err)
			}
			var want []int
			if tc.refresh > 0 {
				want = []int{101}
			}
			if got := ht.kept("g"); refresh != tc.refresh || !slices.Equal(got, want) || st.Written != len(want) || st.State != tc.state {
				t.Fatalf("refresh %d kept %v state %+v", refresh, got, st)
			}
		})
	}
}

func TestWideAnchorDirectionalReads(t *testing.T) {
	for _, mode := range []string{"full", "short", "deleted", "stalled", "deferred", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			ht.cfg.Sources[0].PageLimit = 0
			ht.d.info.HistoryPageLimit = 90
			msgs := ht.src.convs["g"]
			ht.src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Before == "" || q.Around != "" || q.After != "" || q.Limit != 90 || n == 1 && q.Before != "151" {
					t.Fatalf("unexpected query %+v", q)
				}
				end, err := strconv.Atoi(q.Before)
				if err != nil {
					t.Fatal(err)
				}
				if n == 1 {
					switch mode {
					case "deleted":
						return history.HistoryPage{More: true, Older: "145", Deferred: true, DeferredReason: "history_cursor_unknown"}, nil, true
					case "stalled":
						return history.HistoryPage{More: true, Older: q.Before}, nil, true
					case "deferred":
						return history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}, nil, true
					case "unreadable":
						return history.HistoryPage{Unreadable: true}, nil, true
					}
				}
				limit := q.Limit
				if mode == "short" {
					limit = 30
				}
				lo := max(0, end-limit)
				return history.HistoryPage{Messages: msgs[lo:end], Older: strconv.Itoa(lo), More: lo > 0}, nil, true
			}
			for range 5 {
				done, err := ht.d.stepPositional(context.Background(), ht.e, w, st)
				if err != nil {
					t.Fatal(err)
				}
				if done || !hasUnreadWindow(st.Positions.Have, historyWindows(st.Positions.Anchors, 50, 0)) {
					break
				}
			}
			if mode == "stalled" || mode == "deferred" || mode == "unreadable" {
				wantState := history.HistoryDeferred
				if mode == "unreadable" {
					wantState = history.HistoryUnreadable
				}
				if ht.src.pages != 1 || len(st.Positions.Have) != 0 || st.State != wantState {
					t.Fatalf("state %+v, calls %v", st, ht.src.calls)
				}
				return
			}
			want := span(50, 150)
			calls := 2
			if mode == "full" && ht.src.pages == 2 && ht.src.queries[1].Before != "61" {
				t.Fatalf("wrong second cursor %+v", ht.src.queries)
			}
			if mode == "short" {
				calls = 4
			}
			if mode == "deleted" {
				want = span(50, 144)
				calls = 3
			}
			if got := ht.kept("g"); !slices.Equal(got, want) || ht.src.pages != calls || st.Written != len(want) || !historyCovered(st.Positions.Have, 150) {
				t.Fatalf("kept %v queries %+v state %+v", got, ht.src.queries, st)
			}
		})
	}
}

func TestBotMentionWindowSelection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		bot, ignore bool
		want        []int
	}{
		{"bot_dm", true, true, []int{10}},
		{"bot_dm_allowed", true, false, []int{10, 100}},
		{"group", false, true, []int{10, 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := historyConv("g", 110, recentStart(110, time.Minute), time.Minute, 10)
			src := positionalSource("g", msgs, 10)
			src.info.HistoryPageLimit = 90
			if tc.bot {
				src.chats[0].Kind = "dm"
				src.chats[0].Bot = true
			}
			m := msgs[100]
			src.anchors[m.At.Year()] = append(src.anchors[m.At.Year()], history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Mention: true})
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].PageLimit = 0
			configureMentions(t, ht, tc.ignore, 0)
			ht.plan(true, nil)
			ht.run()
			if got := ht.kept("g"); !slices.Equal(got, tc.want) || len(src.queries) != len(tc.want) {
				t.Fatalf("kept %v, queries %+v", got, src.queries)
			}
			for _, q := range src.queries {
				if q.Limit != 1 || q.Around == "" {
					t.Fatalf("expected a single position: %+v", q)
				}
			}
		})
	}
}

func TestAnchorQueryThreshold(t *testing.T) {
	ht, _, st := proofFixture(t)
	d := ht.d
	d.info.HistoryPageLimit = 90
	if got := d.windowQuery(st.Positions, 75, 125, 0); got.Around != "100" {
		t.Fatalf("51 positions fit around the anchor: %+v", got)
	}
	if got := d.windowQuery(st.Positions, 74, 125, 0); got.Before != "126" {
		t.Fatalf("52 positions need a directional read: %+v", got)
	}
	d.info.HistoryFill = "local"
	d.localPacer = newHistoryPacer(localPaceFor(ht.cfg.Sources[0]), d.rng, time.UTC, d.now(), time.Time{})
	if got := d.windowQuery(st.Positions, 50, 150, 0); got.Around != "100" {
		t.Fatalf("local history should use around: %+v", got)
	}
	d.info.HistoryFill = ""
	d.info.HistoryPageLimit = 50
	if got := d.windowQuery(st.Positions, 50, 150, 0); got.Around != "100" {
		t.Fatalf("small connector page: %+v", got)
	}
}

func TestBotMentionCheckpointKeepsMine(t *testing.T) {
	ht, w, st := proofFixture(t)
	w.chat.Bot, w.need.IgnoreBotSenders = true, true
	st.Positions.Anchors = append(st.Positions.Anchors, history.PositionAnchor{Pos: 160})
	cache := historyAnchorsCache{Done: true}
	changed, _, err := cache.syncPositions(ht.e, w, st, nil)
	if err != nil || !changed || len(st.Positions.Anchors) != 1 || !st.Positions.Anchors[0].Mine {
		t.Fatalf("restored anchors %+v err=%v", st.Positions.Anchors, err)
	}
}

func TestUnreadableCachedAnchorGuards(t *testing.T) {
	ht, w, st := proofFixture(t)
	w.chat.Bot, w.need.IgnoreBotSenders = true, true
	m := ht.src.convs["g"][100]
	m.Mine = false
	w.cache = &historyAnchorsCache{Done: true, Anchors: []history.HistoryAnchor{
		{Chat: "g", Position: m.Position, At: m.At, Mention: true, Message: &m},
	}}
	st.Positions.Anchors[0].Mine = false
	for _, ps := range []*history.PositionState{st.Positions, {}, nil} {
		st.Positions = ps
		page := history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}
		if err := ht.d.unreadableHits(context.Background(), ht.e, w, st, page); err != nil {
			t.Fatal(err)
		}
		if got := ht.kept("g"); len(got) != 0 || st.Written != 0 || len(ht.src.calls) != 0 {
			t.Fatalf("kept %v, written %d, calls %v", got, st.Written, ht.src.calls)
		}
	}
}

// Resume a completed search so the first window is planned before any call refreshes the page limit.
func resumeAnchorSearch(t *testing.T, ht *historyTest, hits ...history.HistoryAnchor) {
	t.Helper()
	ht.plan(true, nil)
	cut := ht.e.CutoffFor(30)
	cache := &historyAnchorsCache{Source: testSource, Since: cut, Done: true, Anchors: hits, Years: historyYears(ht.clock.Now(), cut, time.UTC)}
	for i := range cache.Years {
		y := &cache.Years[i]
		y.Done, y.Hits, y.Periods = true, 1, nil
	}
	saveAnchorJournalTestCache(t, ht.data, cache, 0)
	ht.run()
}

func TestFirstWindowUsesCurrentSourceLimit(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		previous, current, limit int
		before, around           string
	}{
		{"explicit_limit", 0, 30, 30, "", "100"},
		{"reset_previous_source", 30, 0, 90, "151", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := historyConv("g", 201, recentStart(201, time.Minute), time.Minute, 100)
			src := positionalSource("g", msgs)
			src.info.HistoryPageLimit = 90
			ht := newHistoryTest(t, src)
			ht.selection(func(s *testSelection) {
				s.History[testSource] = testHistorySelection{BackDays: intPtr(30)}
			})
			ht.d.pageOverride = tc.previous
			ht.cfg.Sources[0].PageLimit = tc.current
			resumeAnchorSearch(t, ht, history.HistoryAnchor{Chat: "g", Position: "100", At: msgs[100].At, Mine: true})
			if len(src.queries) == 0 || src.count("anchors") != 0 {
				t.Fatalf("expected a window first, calls %v", src.calls)
			}
			if q := src.queries[0]; q.Limit != tc.limit || q.Before != tc.before || q.Around != tc.around {
				t.Fatalf("first window %+v", q)
			}
		})
	}
}

func TestWideMentionRequiresValidation(t *testing.T) {
	for _, tc := range []struct {
		name              string
		context, pageSize int
		bot, all          bool
	}{
		{"short_bot", 50, 30, true, false},
		{"short_all", 50, 30, false, true},
		{"full_bot", 100, 90, true, false},
		{"full_all", 100, 90, false, true},
		{"direct_mention", 100, 90, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := historyConv("g", 201, recentStart(201, time.Minute), time.Minute)
			msgs[100].Mentioned, msgs[100].MentionedAll = !tc.all, tc.all
			if tc.bot {
				msgs[100].SenderType = "bot"
			}
			src := positionalSource("g", msgs)
			src.info.HistoryPageLimit = 90
			src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if n > 5 {
					t.Fatalf("window did not converge: %+v", src.queries)
				}
				if q.Around == "100" {
					side := min(q.Limit, tc.pageSize) / 2
					return history.HistoryPage{Messages: msgs[100-side : 101+side]}, nil, true
				}
				end, err := strconv.Atoi(q.Before)
				if err != nil || q.Limit != 90 {
					t.Fatalf("unexpected query %+v", q)
				}
				lo := max(0, end-tc.pageSize)
				return history.HistoryPage{Messages: msgs[lo:end], Older: strconv.Itoa(lo), More: lo > 0}, nil, true
			}
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].PageLimit = 0
			configureMentions(t, ht, true, tc.context)
			resumeAnchorSearch(t, ht, history.HistoryAnchor{Chat: "g", Position: "100", At: msgs[100].At, Mention: true})
			st, got := ht.state("g"), ht.kept("g")
			if tc.bot || tc.all {
				if len(got) != 0 || st.Written != 0 || src.pages != 1 || st.Positions == nil || !slices.Equal(st.Positions.Dropped, []int64{100}) {
					t.Fatalf("excluded mention kept %v, written %d, queries %+v", got, st.Written, src.queries)
				}
			} else if !slices.Equal(got, span(0, 200)) || st.Written != 201 || src.pages != 3 ||
				src.queries[1].Before != "201" || src.queries[2].Before != "75" {
				t.Fatalf("kept %v, written %d, queries %+v", got, st.Written, src.queries)
			}
			if q := src.queries[0]; q.Around != "100" || q.Limit != 50 || st.State != history.HistoryDone {
				t.Fatalf("initial query %+v, state %s", q, st.State)
			}
		})
	}
}

func TestWideMentionOverlapsOwner(t *testing.T) {
	for _, tc := range []struct {
		name string
		all  bool
		want []int
	}{
		{"excluded", true, []int{140}},
		{"accepted", false, span(0, 200)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msgs := historyConv("g", 201, recentStart(201, time.Minute), time.Minute, 140)
			msgs[100].MentionedAll, msgs[100].Mentioned = tc.all, !tc.all
			src := positionalSource("g", msgs)
			src.info.HistoryPageLimit = 90
			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].PageLimit = 0
			configureMentions(t, ht, true, 100)
			src.hook = func(n int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				// The owner page splits the mention window without reaching its center.
				if n == 2 && src.queries[0].Around == "140" {
					if got := ht.kept("g"); !slices.Equal(got, []int{140}) || q.Around != "100" {
						t.Fatalf("before validation kept %v, next query %+v", got, q)
					}
				}
				return history.HistoryPage{}, nil, false
			}
			resumeAnchorSearch(t, ht,
				history.HistoryAnchor{Chat: "g", Position: "100", At: msgs[100].At, Mention: true},
				history.HistoryAnchor{Chat: "g", Position: "140", At: msgs[140].At, Mine: true})
			st := ht.state("g")
			if got := ht.kept("g"); !slices.Equal(got, tc.want) || st.Written != len(tc.want) || st.State != history.HistoryDone {
				t.Fatalf("kept %v, written %d, state %s, queries %+v", got, st.Written, st.State, src.queries)
			}
		})
	}
}

func TestIncrementalMentionInsideCoveredOwnerWindow(t *testing.T) {
	for _, kind := range []string{"bot", "all", "direct"} {
		t.Run(kind, func(t *testing.T) {
			ht, w, st := proofFixture(t)
			configureAnchorSpans(t, ht, true, 10, 80)
			ht.cfg.Sources[0].PageLimit = 0
			ht.plan(true, nil)
			w.need = Need(ht.e.Selection(), testSource, w.chat)
			st.Plan = &w.need
			msgs := ht.src.convs["g"]
			m := &msgs[105]
			m.Mentioned, m.MentionedAll = kind == "bot", kind == "all"
			if kind == "bot" {
				m.SenderType = "bot"
			}
			// The owner page covered the position before search supplied the mention.
			if done, err := ht.d.stepPositionalMode(t.Context(), ht.e, w, st, true); err != nil || !done || !historyCovered(st.Positions.Have, 105) {
				t.Fatalf("owner page done=%v, have=%v, err=%v", done, st.Positions.Have, err)
			}
			first := len(ht.src.queries)
			ht.src.pageCap = 30 // A short directional page misses the covered center.
			ht.d.info.HistoryPageLimit = 90
			ht.src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Around == "105" {
					return history.HistoryPage{Messages: []history.SourceMessage{*m}}, nil, true
				}
				return history.HistoryPage{}, nil, false
			}
			cache := historyAnchorsCache{Anchors: []history.HistoryAnchor{{Chat: "g", Position: m.Position, At: m.At, Mention: true}}}
			// Reload the checkpoint on every page, including after the center-only read.
			for step := 0; ; step++ {
				if step >= 10 {
					t.Fatalf("window did not converge: %+v", ht.src.queries)
				}
				done, err := ht.d.step(t.Context(), &w, &cache)
				if err != nil {
					t.Fatal(err)
				}
				if done {
					break
				}
			}
			got := ht.kept("g")
			if kind != "direct" {
				if !slices.Equal(got, span(90, 110)) || !slices.Equal(ht.state("g").Positions.Dropped, []int64{105}) {
					t.Fatalf("excluded mention kept %d messages, dropped %v", len(got), ht.state("g").Positions.Dropped)
				}
			} else if !slices.Equal(got, span(25, 185)) {
				t.Fatalf("missing context edges in %v", got)
			}
			if q := ht.src.queries[first]; q.Around != "105" || q.Limit != 1 {
				t.Fatalf("first read %+v", q)
			}
		})
	}
}

func TestUnreadableCachedImplicitMine(t *testing.T) {
	msgs := historyConv("g", 3, recentStart(3, time.Minute), time.Minute)
	src := positionalSource("g", msgs)
	src.hook = func(_ int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		return history.HistoryPage{Unreadable: true, CachedAnchorsAllowed: true}, nil, true
	}
	ht := newHistoryTest(t, src)
	m := msgs[1]
	resumeAnchorSearch(t, ht, history.HistoryAnchor{Chat: "g", Position: m.Position, At: m.At, Message: &m})
	if got := ht.kept("g"); !slices.Equal(got, []int{1}) || ht.state("g").State != history.HistoryUnreadable {
		t.Fatalf("cached hit kept %v, state %s", got, ht.state("g").State)
	}
	if c, _ := ht.e.Chat(archiveID(testSource, "g")); c.Mine || windowCounts(t, ht, "g")["mine"] != 1 {
		t.Fatalf("expected mine context with original sender, got %+v", c)
	}
}
