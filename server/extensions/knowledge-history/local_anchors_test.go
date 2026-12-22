package kbhistory

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

type backupAwareHistory struct {
	*fakeHistory
	data   string
	latest []history.ArchiveSource
	err    error
}

func (f *backupAwareHistory) Archives(ctx context.Context) ([]history.ArchiveSource, error) {
	files, err := filepath.Glob(filepath.Join(historyBackupDir(f.data), "kb-*.tar.gz"))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return f.fakeHistory.Archives(ctx)
	}
	return f.latest, f.err
}

func TestLocalAnchorSeedRefreshAfterBackup(t *testing.T) {
	before := history.ArchiveSource{ID: testSource, History: true, HistoryAnchors: true, HistoryFill: "local"}
	after := before
	after.HistoryLocalAnchors = true
	for _, tc := range []struct {
		name    string
		initial history.ArchiveSource
		latest  []history.ArchiveSource
		err     error
	}{
		{"added", before, []history.ArchiveSource{after}, nil},
		{"unavailable", after, nil, errors.New("archive lookup failed")},
		{"missing", after, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeHistory{
				info:  tc.initial,
				chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
			}
			ht := newHistoryTest(t, src)
			ht.d.src = &backupAwareHistory{src, ht.data, tc.latest, tc.err}
			ht.selection(func(s *testSelection) {
				s.History = map[string]testHistorySelection{testSource: {BackDays: intPtr(3), Messages: historyMessages(t, intPtr(2), intPtr(0), false)}}
			})
			ht.plan(true, nil)
			seeds := 0
			src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
				if q.Fill == "local" {
					seeds++
				}
				return history.HistoryAnchors{Fill: q.Fill}, nil, true
			}
			ht.run()
			if seeds != 1 {
				t.Fatalf("local seed calls = %d, want 1", seeds)
			}
		})
	}
}

func TestRunOnceSkipsSourceWhenPostBackupRefreshDropsHistory(t *testing.T) {
	msgs := historyConv("g", 10, recentStart(10, time.Minute), time.Minute, 5)
	src := &fakeHistory{
		info:  history.ArchiveSource{ID: testSource, History: true},
		chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
		convs: map[string][]history.SourceMessage{"g": msgs},
	}
	ht := newHistoryTest(t, src)
	ht.d.src = &backupAwareHistory{
		fakeHistory: src,
		data:        ht.data,
		latest:      []history.ArchiveSource{{ID: testSource, History: false}},
	}
	ht.plan(true, map[string]string{"g": "full"})
	ht.run()

	if n := src.count("page"); n != 0 {
		t.Fatalf("expected no history page calls after refresh reported History=false, got %d (%v)", n, src.calls)
	}
	if st := ht.d.status(testSource); st.State != "unavailable" {
		t.Fatalf("status = %q, want unavailable", st.State)
	}
}

// TestLocalAnchorSeedFastPaginationUnlocksPersonalChatsAndRemoteCompletes verifies that when a source declares
// HistoryLocalAnchors and reports HistoryFill=="local":
//  1. Multi-page fill="local" anchor seeding runs on localPacer (omitting chat/since/until and using the local page
//     limit) and persists LocalSeed.Done=true once More is false without marking anchors.Done.
//  2. Approved personal chats hit by the local seed are immediately activated and read on localPacer while
//     anchors.Done is still false.
//  3. Remote stepAnchors continues on remotePacer (careful profile, remote page limit, time-bounded queries), fills
//     in remaining remote-only anchors, and finishes with anchors.Done=true.
func TestLocalAnchorSeedFastPaginationUnlocksPersonalChatsAndRemoteCompletes(t *testing.T) {
	const total = 160
	start := recentStart(total, time.Minute)
	msgs1 := historyConv("g1", total, start, time.Minute, 120)
	msgs2 := historyConv("g2", total, start, time.Minute, 80)
	msgs3 := historyConv("g3", total, start, time.Minute, 40)
	msgs4 := historyConv("g4", total, start, time.Minute, 100)

	src := &fakeHistory{
		info: history.ArchiveSource{
			ID:                  testSource,
			History:             true,
			HistoryAnchors:      true,
			HistoryLocalAnchors: true,
			HistoryFill:         "local",
		},
		chats: []history.HistoryChat{
			{ID: "g1", Kind: "group"},
			{ID: "g2", Kind: "group"},
			{ID: "g3", Kind: "group"},
			{ID: "g4", Kind: "group"},
		},
		convs: map[string][]history.SourceMessage{
			"g1": msgs1,
			"g2": msgs2,
			"g3": msgs3,
			"g4": msgs4,
		},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.cfg.Sources[0].PageLimit = 0 // defaults: 200 local, 50 remote
	noQuiet := history.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *testSelection) {
		days := 3
		s.History = map[string]testHistorySelection{
			testSource: {
				BackDays: &days,
				Messages: historyMessages(t, intPtr(3), intPtr(0), false),
			},
		}
	})
	ht.plan(true, nil)

	var localAnchorQueries []history.HistoryAnchorsQuery
	var localAnchorTimes []time.Time
	var remoteAnchorQueries []history.HistoryAnchorsQuery
	var remoteAnchorTimes []time.Time
	var pageChats []string
	var pageTimes []time.Time
	checkedBeforeRemoteDone := false

	src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		pageChats = append(pageChats, q.Chat)
		pageTimes = append(pageTimes, src.clock.Now())
		return history.HistoryPage{}, nil, false
	}

	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Fill == "local" {
			localAnchorQueries = append(localAnchorQueries, q)
			localAnchorTimes = append(localAnchorTimes, src.clock.Now())
			if q.Chat != "" || !q.Since.IsZero() || !q.Until.IsZero() {
				t.Fatalf("local seed query must omit chat/since/until, got %+v", q)
			}
			if q.Limit != historyLocalPageLimit {
				t.Fatalf("local seed limit = %d, want %d", q.Limit, historyLocalPageLimit)
			}
			switch q.Cursor {
			case "":
				return history.HistoryAnchors{
					Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "120", Mine: true, At: msgs1[120].At}},
					Next:    "ls-1",
					More:    true,
					Fill:    "local",
				}, nil, true
			case "ls-1":
				return history.HistoryAnchors{
					Anchors: []history.HistoryAnchor{{Chat: "g2", Position: "80", Mine: true, At: msgs2[80].At}},
					Next:    "ls-2",
					More:    true,
					Fill:    "local",
				}, nil, true
			case "ls-2":
				return history.HistoryAnchors{
					Anchors: []history.HistoryAnchor{{Chat: "g3", Position: "40", Mine: true, At: msgs3[40].At}},
					More:    false,
					Fill:    "local",
				}, nil, true
			default:
				t.Fatalf("unexpected local seed cursor %q", q.Cursor)
			}
		}

		remoteAnchorQueries = append(remoteAnchorQueries, q)
		remoteAnchorTimes = append(remoteAnchorTimes, src.clock.Now())
		if q.Fill != "" {
			t.Fatalf("remote anchor query carried unexpected fill %q", q.Fill)
		}
		if q.Since.IsZero() || q.Until.IsZero() {
			t.Fatalf("remote anchor query missing time bounds: %+v", q)
		}
		if q.Limit != historyPageLimit {
			t.Fatalf("remote anchor limit = %d, want %d", q.Limit, historyPageLimit)
		}
		if !checkedBeforeRemoteDone {
			checkedBeforeRemoteDone = true
			cache, err := loadHistoryAnchors(ht.data, testSource)
			if err != nil {
				t.Fatalf("load anchors before remote completion: %v", err)
			}
			if cache.Done {
				t.Fatal("local anchor seed must never mark anchors.Done")
			}
			if cache.LocalSeed == nil || !cache.LocalSeed.Done || cache.LocalSeed.Cursor != "" {
				t.Fatalf("local seed state before first remote page = %+v, want done with empty cursor", cache.LocalSeed)
			}
			// All three locally seeded personal chats must already have read their windows on localPacer
			// before the first careful (>= 2s) remote anchor request fires.
			for _, id := range []string{"g1", "g2", "g3"} {
				st := ht.state(id)
				if st.State != history.HistoryRunning || st.Positions == nil || st.Positions.WindowsDone {
					t.Fatalf("chat %s state before first remote anchor call = %+v pos=%+v", id, st, st.Positions)
				}
				if !slices.Contains(pageChats, id) {
					t.Fatalf("chat %s was not activated before first remote anchor call; pages=%v", id, pageChats)
				}
			}
		}
		// Remote search returns g1 again (deduped) plus remote-only g4.
		if len(remoteAnchorQueries) == 1 {
			return history.HistoryAnchors{
				Anchors: []history.HistoryAnchor{
					{Chat: "g1", Position: "120", Mine: true, At: msgs1[120].At},
					{Chat: "g4", Position: "100", Mine: true, At: msgs4[100].At},
				},
				Next: "rem-1",
				More: true,
			}, nil, true
		}
		return history.HistoryAnchors{}, nil, true
	}

	runStart := ht.clock.Now()
	ht.run()

	if len(localAnchorQueries) != 3 {
		t.Fatalf("expected 3 local seed pages, got %d: %+v", len(localAnchorQueries), localAnchorQueries)
	}
	if elapsed := localAnchorTimes[2].Sub(runStart); elapsed >= 2*time.Second {
		t.Fatalf("3 local seed pages took %v, expected < 2s on localPacer", elapsed)
	}
	if len(pageTimes) < 3 || pageTimes[2].Sub(runStart) >= 2*time.Second {
		t.Fatalf("expected first 3 locally seeded personal chat pages < 2s, got count=%d times=%v", len(pageTimes), pageTimes)
	}
	if len(remoteAnchorQueries) < 2 {
		t.Fatalf("expected at least 2 remote anchor calls, got %d", len(remoteAnchorQueries))
	}
	if firstRemote := remoteAnchorTimes[0].Sub(runStart); firstRemote < 2*time.Second {
		t.Fatalf("first remote anchor call ran after %v, expected careful >= 2s", firstRemote)
	}
	if gap := remoteAnchorTimes[1].Sub(remoteAnchorTimes[0]); gap < 2*time.Second {
		t.Fatalf("remote anchor gap = %v, expected careful >= 2s", gap)
	}
	if !checkedBeforeRemoteDone {
		t.Fatal("remote anchor hook never checked pre-completion state")
	}

	cache, err := loadHistoryAnchors(ht.data, testSource)
	if err != nil {
		t.Fatalf("load final anchors: %v", err)
	}
	if !cache.Done {
		t.Fatal("expected final anchors.Done=true after remote completion")
	}
	if cache.LocalSeed == nil || !cache.LocalSeed.Done || cache.LocalSeed.Cursor != "" {
		t.Fatalf("final local_seed = %+v, want done with empty cursor", cache.LocalSeed)
	}
	for id, want := range map[string][]int{
		"g1": span(117, 123),
		"g2": span(77, 83),
		"g3": span(37, 43),
		"g4": span(97, 103),
	} {
		if st := ht.state(id); st.State != history.HistoryDone {
			t.Fatalf("chat %s final state = %+v, want done", id, st)
		}
		if got := ht.kept(id); !slices.Equal(got, want) {
			t.Fatalf("chat %s kept = %v, want %v", id, got, want)
		}
	}
}

// TestLocalAnchorSeedResumesCursorAcrossRestartAndNeverRescansWhenDone verifies that LocalSeed.Cursor survives
// restarts through the append-only anchor journal and that once LocalSeed.Done is persisted, subsequent restarts
// never re-run fill="local" anchor seeding even while remote anchor search is still unfinished.
func TestLocalAnchorSeedResumesCursorAcrossRestartAndNeverRescansWhenDone(t *testing.T) {
	const total = 120
	start := recentStart(total, time.Minute)
	msgs1 := historyConv("g1", total, start, time.Minute, 90)
	msgs2 := historyConv("g2", total, start, time.Minute, 50)

	src := &fakeHistory{
		info: history.ArchiveSource{
			ID:                  testSource,
			History:             true,
			HistoryAnchors:      true,
			HistoryLocalAnchors: true,
			HistoryFill:         "local",
		},
		chats: []history.HistoryChat{
			{ID: "g1", Kind: "group"},
			{ID: "g2", Kind: "group"},
		},
		convs: map[string][]history.SourceMessage{
			"g1": msgs1,
			"g2": msgs2,
		},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.cfg.Sources[0].PageLimit = 0
	noQuiet := history.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *testSelection) {
		days := 3
		s.History = map[string]testHistorySelection{
			testSource: {
				BackDays: &days,
				Messages: historyMessages(t, intPtr(2), intPtr(0), false),
			},
		}
	})
	ht.plan(true, nil)

	// Run 1: cancel right after local seed page 1 persists LocalSeed.Cursor="ls-resume-1".
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	var seenLocalCursors []string
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Fill == "local" {
			seenLocalCursors = append(seenLocalCursors, q.Cursor)
			if q.Cursor == "" {
				cancel1()
				return history.HistoryAnchors{
					Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "90", Mine: true, At: msgs1[90].At}},
					Next:    "ls-resume-1",
					More:    true,
					Fill:    "local",
				}, nil, true
			}
		}
		t.Fatalf("unexpected anchor call in run 1: %+v", q)
		return history.HistoryAnchors{}, nil, true
	}
	if err := ht.d.runOnce(ctx1); !errors.Is(err, context.Canceled) {
		t.Fatalf("run 1: got %v, want context.Canceled", err)
	}
	cache1, err := loadHistoryAnchors(ht.data, testSource)
	if err != nil {
		t.Fatalf("load cache after run 1: %v", err)
	}
	if cache1.Done || cache1.LocalSeed == nil || cache1.LocalSeed.Done || cache1.LocalSeed.Cursor != "ls-resume-1" {
		t.Fatalf("cache after run 1: done=%v local_seed=%+v", cache1.Done, cache1.LocalSeed)
	}

	// Run 2: resume from "ls-resume-1", finish local seed (LocalSeed.Done=true), and cancel before remote finishes.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ht.d.instance = "test-2"
	ht.d.remotePacer, ht.d.localPacer = nil, nil
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Fill == "local" {
			seenLocalCursors = append(seenLocalCursors, q.Cursor)
			if q.Cursor != "ls-resume-1" {
				t.Fatalf("run 2 resumed with cursor %q, want ls-resume-1", q.Cursor)
			}
			return history.HistoryAnchors{
				Anchors: []history.HistoryAnchor{{Chat: "g2", Position: "50", Mine: true, At: msgs2[50].At}},
				More:    false,
				Fill:    "local",
			}, nil, true
		}
		// Cancel after first remote page so run 3 restarts with LocalSeed.Done=true and cache.Done=false.
		cancel2()
		return history.HistoryAnchors{Next: "rem-1", More: true}, nil, true
	}
	if err := ht.d.runOnce(ctx2); !errors.Is(err, context.Canceled) {
		t.Fatalf("run 2: got %v, want context.Canceled", err)
	}
	cache2, err := loadHistoryAnchors(ht.data, testSource)
	if err != nil {
		t.Fatalf("load cache after run 2: %v", err)
	}
	if cache2.Done || cache2.LocalSeed == nil || !cache2.LocalSeed.Done || cache2.LocalSeed.Cursor != "" {
		t.Fatalf("cache after run 2: done=%v local_seed=%+v", cache2.Done, cache2.LocalSeed)
	}

	// Run 3: LocalSeed.Done is true; must never send fill="local" again while finishing remote anchor search.
	ht.d.instance = "test-3"
	ht.d.remotePacer, ht.d.localPacer = nil, nil
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Fill == "local" {
			t.Fatalf("local seed re-ran after LocalSeed.Done=true: %+v", q)
		}
		return history.HistoryAnchors{}, nil, true
	}
	ht.run()

	if !slices.Equal(seenLocalCursors, []string{"", "ls-resume-1"}) {
		t.Fatalf("local seed cursors = %v, want [\"\" \"ls-resume-1\"]", seenLocalCursors)
	}
	cache3, err := loadHistoryAnchors(ht.data, testSource)
	if err != nil {
		t.Fatalf("load cache after run 3: %v", err)
	}
	if !cache3.Done || cache3.LocalSeed == nil || !cache3.LocalSeed.Done {
		t.Fatalf("final cache: done=%v local_seed=%+v", cache3.Done, cache3.LocalSeed)
	}
	for id, want := range map[string][]int{"g1": span(88, 92), "g2": span(48, 52)} {
		if st := ht.state(id); st.State != history.HistoryDone {
			t.Fatalf("chat %s final state = %+v, want done", id, st)
		}
		if got := ht.kept(id); !slices.Equal(got, want) {
			t.Fatalf("chat %s kept = %v, want %v", id, got, want)
		}
	}
}

// TestLocalAnchorSeedNeverSentWithoutCapability verifies that legacy connectors without HistoryLocalAnchors never
// receive fill="local" anchor queries even when HistoryFill=="local".
func TestLocalAnchorSeedNeverSentWithoutCapability(t *testing.T) {
	const total = 80
	msgs := historyConv("g1", total, recentStart(total, time.Minute), time.Minute, 40)
	src := &fakeHistory{
		info: history.ArchiveSource{
			ID:                  testSource,
			History:             true,
			HistoryAnchors:      true,
			HistoryLocalAnchors: false,
			HistoryFill:         "local",
		},
		chats: []history.HistoryChat{{ID: "g1", Kind: "group"}},
		convs: map[string][]history.SourceMessage{"g1": msgs},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	noQuiet := history.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *testSelection) {
		days := 3
		s.History = map[string]testHistorySelection{
			testSource: {BackDays: &days, Messages: historyMessages(t, intPtr(2), intPtr(0), false)},
		}
	})
	ht.plan(true, nil)

	remoteCalls := 0
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Fill != "" {
			t.Fatalf("legacy connector without history_local_anchors received fill=%q: %+v", q.Fill, q)
		}
		remoteCalls++
		if remoteCalls == 1 {
			return history.HistoryAnchors{
				Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "40", Mine: true, At: msgs[40].At}},
			}, nil, true
		}
		return history.HistoryAnchors{}, nil, true
	}

	ht.run()
	if remoteCalls == 0 {
		t.Fatal("expected remote anchor calls")
	}
	cache, err := loadHistoryAnchors(ht.data, testSource)
	if err != nil {
		t.Fatalf("load cache: %v", err)
	}
	if !cache.Done || cache.LocalSeed != nil {
		t.Fatalf("cache = done:%v local_seed:%+v, want done:true local_seed:nil", cache.Done, cache.LocalSeed)
	}
}

// TestLocalAnchorSeedNeverSentWhenFillNotLocal verifies that even when HistoryLocalAnchors is declared, fill="local"
// anchor queries are never sent unless HistoryFill is explicitly "local".
func TestLocalAnchorSeedNeverSentWhenFillNotLocal(t *testing.T) {
	for _, fill := range []string{"", "ephemeral"} {
		name := fill
		if name == "" {
			name = "empty"
		}
		t.Run(name, func(t *testing.T) {
			const total = 80
			msgs := historyConv("g1", total, recentStart(total, time.Minute), time.Minute, 40)
			src := &fakeHistory{
				info: history.ArchiveSource{
					ID:                  testSource,
					History:             true,
					HistoryAnchors:      true,
					HistoryLocalAnchors: true,
					HistoryFill:         fill,
				},
				chats: []history.HistoryChat{{ID: "g1", Kind: "group"}},
				convs: map[string][]history.SourceMessage{"g1": msgs},
			}

			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].Profile = historyProfileCareful
			noQuiet := history.KBRange{0, 0}
			ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
			ht.selection(func(s *testSelection) {
				days := 3
				s.History = map[string]testHistorySelection{
					testSource: {BackDays: &days, Messages: historyMessages(t, intPtr(2), intPtr(0), false)},
				}
			})
			ht.plan(true, nil)

			remoteCalls := 0
			src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
				if q.Fill != "" {
					t.Fatalf("HistoryFill=%q sent fill=%q anchor request: %+v", fill, q.Fill, q)
				}
				remoteCalls++
				if remoteCalls == 1 {
					return history.HistoryAnchors{
						Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "40", Mine: true, At: msgs[40].At}},
					}, nil, true
				}
				return history.HistoryAnchors{}, nil, true
			}

			ht.run()
			if remoteCalls == 0 {
				t.Fatal("expected remote anchor calls")
			}
			cache, err := loadHistoryAnchors(ht.data, testSource)
			if err != nil {
				t.Fatalf("load cache: %v", err)
			}
			if !cache.Done || cache.LocalSeed != nil {
				t.Fatalf("cache = done:%v local_seed:%+v, want done:true local_seed:nil", cache.Done, cache.LocalSeed)
			}
		})
	}
}

// TestLocalAnchorSeedMissingFillGuardChargesRemotePacerAndAbortsSeed verifies the mandatory safety guard: when a
// fill="local" anchor call returns without error/pace and omits Fill=="local", its observe()/after() slowness
// accounting is charged immediately to remotePacer (never localPacer), local seeding is disabled for the remainder
// of the run without setting LocalSeed.Done=true, and remote anchor search still finishes cleanly.
func TestLocalAnchorSeedMissingFillGuardChargesRemotePacerAndAbortsSeed(t *testing.T) {
	const total = 40
	start := recentStart(total, time.Minute)
	dmMsgs := historyConv("dm", total, start, time.Minute, 20)
	groupMsgs := historyConv("g1", total, start, time.Minute, 25)

	src := &fakeHistory{
		info: history.ArchiveSource{
			ID:                  testSource,
			History:             true,
			HistoryAnchors:      true,
			HistoryLocalAnchors: true,
			HistoryFill:         "local",
		},
		chats: []history.HistoryChat{
			{ID: "dm", Kind: "dm"},
			{ID: "g1", Kind: "group"},
		},
		convs: map[string][]history.SourceMessage{
			"dm": dmMsgs,
			"g1": groupMsgs,
		},
	}

	ht := newHistoryTest(t, src)
	ht.cfg.Sources[0].Profile = historyProfileCareful
	ht.cfg.Sources[0].PageLimit = 0
	noQuiet := history.KBRange{0, 0}
	ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
	ht.selection(func(s *testSelection) {
		days := 3
		s.History = map[string]testHistorySelection{
			testSource: {BackDays: &days, Messages: historyMessages(t, intPtr(2), intPtr(0), false)},
		}
	})
	ht.plan(true, map[string]string{"dm": "full", "g1": "anchor"})

	localCalls := 0
	var violatingFinish time.Time
	var firstDMPage time.Time
	var firstRemoteAnchor time.Time

	src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if q.Chat == "dm" && firstDMPage.IsZero() {
			firstDMPage = src.clock.Now()
		}
		return history.HistoryPage{}, nil, false
	}
	src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
		if q.Fill == "local" {
			localCalls++
			if localCalls > 1 {
				t.Fatalf("local seed continued after missing Fill:\"local\" response: call %d %+v", localCalls, q)
			}
			// Simulate a very slow call (> VerySlow) that omits Fill="local".
			ht.clock.Advance(VerySlow + time.Second)
			violatingFinish = ht.clock.Now()
			return history.HistoryAnchors{
				Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "25", Mine: true, At: groupMsgs[25].At}},
				Next:    "must-not-follow",
				More:    true,
				Fill:    "", // contract violation
			}, nil, true
		}
		if firstRemoteAnchor.IsZero() {
			firstRemoteAnchor = src.clock.Now()
			// LocalSeed must not be marked Done or carry the untrusted cursor.
			cache, err := loadHistoryAnchors(ht.data, testSource)
			if err != nil {
				t.Fatalf("load cache before remote anchor: %v", err)
			}
			if cache.LocalSeed != nil && (cache.LocalSeed.Done || cache.LocalSeed.Cursor != "") {
				t.Fatalf("violating response polluted LocalSeed: %+v", cache.LocalSeed)
			}
		}
		return history.HistoryAnchors{
			Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "25", Mine: true, At: groupMsgs[25].At}},
		}, nil, true
	}

	ht.run()

	if localCalls != 1 {
		t.Fatalf("expected exactly 1 local seed attempt before abort, got %d", localCalls)
	}
	if firstDMPage.IsZero() {
		t.Fatal("whole dm chat never read")
	}
	// The 30-minute very_slow rest must have been charged to remotePacer, not localPacer.
	if dmDelay := firstDMPage.Sub(violatingFinish); dmDelay >= 5*time.Second {
		t.Fatalf("local whole dm chat stalled %v after violating local seed; very_slow rest leaked to localPacer", dmDelay)
	}
	if firstRemoteAnchor.IsZero() {
		t.Fatal("remote anchor search never ran")
	}
	if remoteDelay := firstRemoteAnchor.Sub(violatingFinish); remoteDelay < historyVerySlowRest {
		t.Fatalf("first remote anchor ran after %v, want >= %v (very_slow rest charged to remotePacer)", remoteDelay, historyVerySlowRest)
	}
	st := readStatus(ht.data)[testSource]
	if st.RemoteLastSlow == nil || st.RemoteLastSlow.Args["method"] != "history_anchors" || st.LocalLastSlow != nil {
		t.Fatalf("misattributed seed slowdown: remote=%+v local=%+v", st.RemoteLastSlow, st.LocalLastSlow)
	}
	if st.Pace == nil || st.Pace.WatchUntil.IsZero() {
		t.Fatalf("remote pace watch_until not set after violating very_slow response: %+v", st.Pace)
	}
	if st.LocalPace != nil && !st.LocalPace.WatchUntil.IsZero() {
		t.Fatalf("local pace watch_until unexpectedly set: %+v", st.LocalPace)
	}
	cache, err := loadHistoryAnchors(ht.data, testSource)
	if err != nil {
		t.Fatalf("load final cache: %v", err)
	}
	if !cache.Done {
		t.Fatal("remote anchor search did not finish")
	}
	if cache.LocalSeed != nil && cache.LocalSeed.Done {
		t.Fatalf("LocalSeed.Done must stay false after contract violation: %+v", cache.LocalSeed)
	}
}

// TestLocalAnchorSeedMissingFillGuardClearsPreScheduledRemoteNextCall verifies that when a violating fill="local"
// anchor response omits Fill=="local" without triggering a slow rest (v.rest == 0, both for a normal-duration call
// and a single slow call), charging it back to remotePacer clears any pre-scheduled remotePacer.nextCall so the
// immediately following remote stepAnchors call waits a full remote interval (including any doubled multiplier) after
// the violating call finishes instead of firing with a 0ms or compressed gap, while leaving localPacer unpolluted.
func TestLocalAnchorSeedMissingFillGuardClearsPreScheduledRemoteNextCall(t *testing.T) {
	for _, tc := range []struct {
		name           string
		took           time.Duration
		minRemoteDelay time.Duration
		wantRemoteMult float64
	}{
		{
			name:           "normal_duration_rest_zero",
			took:           1500 * time.Millisecond,
			minRemoteDelay: 2 * time.Second,
			wantRemoteMult: 1,
		},
		{
			name:           "single_slow_rest_zero",
			took:           2500 * time.Millisecond,
			minRemoteDelay: 4 * time.Second,
			wantRemoteMult: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const total = 40
			start := recentStart(total, time.Minute)
			dmMsgs := historyConv("dm", total, start, time.Minute, 20)
			groupMsgs := historyConv("g1", total, start, time.Minute, 25)

			src := &fakeHistory{
				info: history.ArchiveSource{
					ID:                  testSource,
					History:             true,
					HistoryAnchors:      true,
					HistoryLocalAnchors: true,
					HistoryFill:         "local",
				},
				chats: []history.HistoryChat{
					{ID: "dm", Kind: "dm"},
					{ID: "g1", Kind: "group"},
				},
				convs: map[string][]history.SourceMessage{
					"dm": dmMsgs,
					"g1": groupMsgs,
				},
			}

			ht := newHistoryTest(t, src)
			ht.cfg.Sources[0].Profile = historyProfileCareful
			ht.cfg.Sources[0].PageLimit = 0
			noQuiet := history.KBRange{0, 0}
			ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
			ht.selection(func(s *testSelection) {
				days := 3
				s.History = map[string]testHistorySelection{
					testSource: {BackDays: &days, Messages: historyMessages(t, intPtr(2), intPtr(0), false)},
				}
			})
			ht.plan(true, map[string]string{"dm": "full", "g1": "anchor"})

			localCalls := 0
			var violatingFinish time.Time
			var firstDMPage time.Time
			var firstRemoteAnchor time.Time

			src.hook = func(_ int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
				if q.Chat == "dm" && firstDMPage.IsZero() {
					firstDMPage = src.clock.Now()
				}
				return history.HistoryPage{}, nil, false
			}
			src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
				if q.Fill == "local" {
					localCalls++
					if localCalls > 1 {
						t.Fatalf("local seed continued after missing Fill:\"local\" response: call %d %+v", localCalls, q)
					}
					ht.clock.Advance(tc.took)
					violatingFinish = ht.clock.Now()
					return history.HistoryAnchors{
						Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "25", Mine: true, At: groupMsgs[25].At}},
						Next:    "must-not-follow",
						More:    true,
						Fill:    "", // contract violation with v.rest == 0
					}, nil, true
				}
				if firstRemoteAnchor.IsZero() {
					firstRemoteAnchor = src.clock.Now()
				}
				return history.HistoryAnchors{
					Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "25", Mine: true, At: groupMsgs[25].At}},
				}, nil, true
			}

			ht.run()

			if localCalls != 1 {
				t.Fatalf("expected exactly 1 local seed attempt before abort, got %d", localCalls)
			}
			if firstDMPage.IsZero() {
				t.Fatal("whole dm chat never read")
			}
			if dmDelay := firstDMPage.Sub(violatingFinish); dmDelay >= 2*time.Second {
				t.Fatalf("local whole dm chat stalled %v after violating local seed; localPacer was polluted", dmDelay)
			}
			if firstRemoteAnchor.IsZero() {
				t.Fatal("remote anchor search never ran")
			}
			if remoteDelay := firstRemoteAnchor.Sub(violatingFinish); remoteDelay < tc.minRemoteDelay {
				t.Fatalf("first remote anchor ran %v after violating finish, want >= %v (stale remotePacer.nextCall not cleared)", remoteDelay, tc.minRemoteDelay)
			}
			st := readStatus(ht.data)[testSource]
			if st.Pace == nil || st.Pace.Mult < tc.wantRemoteMult {
				t.Fatalf("remote pace mult = %+v, want >= %v", st.Pace, tc.wantRemoteMult)
			}
			if st.LocalPace != nil && st.LocalPace.Mult > 1 {
				t.Fatalf("local pace mult unexpectedly increased: %+v", st.LocalPace)
			}
			cache, err := loadHistoryAnchors(ht.data, testSource)
			if err != nil {
				t.Fatalf("load final cache: %v", err)
			}
			if !cache.Done {
				t.Fatal("remote anchor search did not finish")
			}
			if cache.LocalSeed != nil && cache.LocalSeed.Done {
				t.Fatalf("LocalSeed.Done must stay false after contract violation: %+v", cache.LocalSeed)
			}
		})
	}
}

// TestLocalAnchorSeedCursorErrorDoesNotSplitRemoteWindows verifies that a local cursor rejection disables local
// seeding for the run and clears the stale local cursor without splitting remote windows or halting remote search,
// while Pace.Stop stops the import with the same safety semantics as gatherAnchorPage.
func TestLocalAnchorSeedCursorErrorDoesNotSplitRemoteWindows(t *testing.T) {
	t.Run("cursor_invalid_leaves_remote_windows_intact", func(t *testing.T) {
		const total = 60
		msgs := historyConv("g1", total, recentStart(total, time.Minute), time.Minute, 30)
		src := &fakeHistory{
			info: history.ArchiveSource{
				ID:                  testSource,
				History:             true,
				HistoryAnchors:      true,
				HistoryLocalAnchors: true,
				HistoryFill:         "local",
			},
			chats: []history.HistoryChat{{ID: "g1", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"g1": msgs},
		}

		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		noQuiet := history.KBRange{0, 0}
		ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
		ht.selection(func(s *testSelection) {
			days := 3
			s.History = map[string]testHistorySelection{
				testSource: {BackDays: &days, Messages: historyMessages(t, intPtr(2), intPtr(0), false)},
			}
		})
		ht.plan(true, nil)

		cut, end := ht.e.CutoffFor(3), ht.clock.Now()
		writeLegacyAnchorCache(t, ht.data, &historyAnchorsCache{
			Source:    testSource,
			Since:     cut,
			Done:      false,
			LocalSeed: &historyLocalAnchorSeed{Cursor: "stale-local-cursor"},
			Years: []historyAnchorYear{{
				Year:    end.Year(),
				Since:   cut,
				Until:   end,
				Periods: []historyAnchorPeriod{{Since: cut, Until: end}},
			}},
		})

		localCalls := 0
		remoteCalls := 0
		src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
			if q.Fill == "local" {
				localCalls++
				return history.HistoryAnchors{}, &testWireError{Code: "cursor_invalid", Message: "expired local cursor"}, true
			}
			remoteCalls++
			if !q.Since.Equal(cut) || !q.Until.Equal(end) {
				t.Fatalf("remote window was unexpectedly split: got [%v, %v], want [%v, %v]", q.Since, q.Until, cut, end)
			}
			return history.HistoryAnchors{
				Anchors: []history.HistoryAnchor{{Chat: "g1", Position: "30", Mine: true, At: msgs[30].At}},
			}, nil, true
		}

		ht.run()
		if localCalls != 1 {
			t.Fatalf("expected 1 local seed attempt, got %d", localCalls)
		}
		if remoteCalls != 1 {
			t.Fatalf("expected 1 intact remote anchor call, got %d", remoteCalls)
		}
		cache, err := loadHistoryAnchors(ht.data, testSource)
		if err != nil {
			t.Fatalf("load cache: %v", err)
		}
		if !cache.Done {
			t.Fatal("expected remote anchor search to finish")
		}
		if cache.LocalSeed == nil || cache.LocalSeed.Done || cache.LocalSeed.Cursor != "" {
			t.Fatalf("expected stale local cursor cleared and Done=false, got %+v", cache.LocalSeed)
		}
	})

	t.Run("pace_stop_halts_import", func(t *testing.T) {
		const total = 40
		msgs := historyConv("g1", total, recentStart(total, time.Minute), time.Minute, 20)
		src := &fakeHistory{
			info: history.ArchiveSource{
				ID:                  testSource,
				History:             true,
				HistoryAnchors:      true,
				HistoryLocalAnchors: true,
				HistoryFill:         "local",
			},
			chats: []history.HistoryChat{{ID: "g1", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"g1": msgs},
		}

		ht := newHistoryTest(t, src)
		ht.cfg.Sources[0].Profile = historyProfileCareful
		noQuiet := history.KBRange{0, 0}
		ht.cfg.Sources[0].QuietPeriodsPerDay = &noQuiet
		ht.selection(func(s *testSelection) {
			days := 3
			s.History = map[string]testHistorySelection{
				testSource: {BackDays: &days, Messages: historyMessages(t, intPtr(2), intPtr(0), false)},
			}
		})
		ht.plan(true, nil)

		src.anchorHook = func(q history.HistoryAnchorsQuery) (history.HistoryAnchors, error, bool) {
			if q.Fill == "local" {
				return history.HistoryAnchors{
					Pace: &history.Pace{Stop: true, Reason: "sign in again"},
				}, nil, true
			}
			t.Fatalf("remote anchor ran after local Pace.Stop: %+v", q)
			return history.HistoryAnchors{}, nil, true
		}

		ht.run()
		stop, stopped := readStop(ht.e)
		if !stopped || stop.Code != "source_stop" {
			t.Fatalf("expected source_stop STOP file, got stopped=%v stop=%+v", stopped, stop)
		}
	})
}
