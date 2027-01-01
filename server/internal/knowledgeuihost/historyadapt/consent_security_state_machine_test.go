package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func newInt(i int) *int { return &i }
func stagingEntryCount(t *testing.T, data string) int {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(data, "history", "media-staging"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			n++
		}
	}
	return n
}

func TestLiveMediaDisableStopsMidRunAndMidPageDownloads(t *testing.T) {
	t.Run("between_pages", func(t *testing.T) {
		const n = 20
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		msgs[2].Type, msgs[2].Media = "IMAGE", []string{"img-old"}
		msgs[18].Type, msgs[18].Media = "IMAGE", []string{"img-new"}
		var fetched []string
		src := &consentSource{
			info:    history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats:   []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs:   map[string][]history.SourceMessage{"a": msgs},
			pageCap: 5,
			media: func(ref string) (history.Media, error) {
				fetched = append(fetched, ref)
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newConsentFixture(t, src)
		ht.plan(nil)

		src.hook = func(i int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
			if i == 2 {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
			}
			return history.HistoryPage{}, nil, false
		}
		ht.run()

		if !slices.Equal(fetched, []string{"img-new"}) {
			t.Fatalf("fetched media = %v, want only [img-new] before live media=off", fetched)
		}
		if st := ht.state("a"); st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		if got := ht.kept("a"); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("kept = %v, want all %d messages", got, n)
		}
	})

	t.Run("mid_page_purges_staging_and_reschedules", func(t *testing.T) {
		const n = 10
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		msgs[8].Type, msgs[8].Media = "IMAGE", []string{"img-1", "img-2"}
		var fetched []string
		ht := newConsentFixture(t, &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
		})
		ht.src.media = func(ref string) (history.Media, error) {
			fetched = append(fetched, ref)
			if ref == "img-1" {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
			}
			return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
		}
		ht.plan(nil)
		ht.run()

		if !slices.Equal(fetched, []string{"img-1"}) {
			t.Fatalf("fetched media = %v, want only [img-1] (img-2 must not be fetched after media=off)", fetched)
		}
		if stop, stopped := ht.e.ReadStop(); stopped {
			t.Fatalf("live media=off must not write STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("unexpected notices on live media=off: %v", ht.notices)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media entries left on disk after media=off: %d", left)
		}
		if st := ht.state("a"); st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		if got := ht.kept("a"); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("kept = %v, want all %d messages", got, n)
		}
	})
}

func TestDownloadConsentRevocationAndNarrowingGuards(t *testing.T) {
	t.Run("chat_excluded_mid_page_blocks_next_media_and_purges_staging", func(t *testing.T) {
		msgsA := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
		msgsA[7].Type, msgsA[7].Media = "IMAGE", []string{"img-a1", "img-a2"}
		msgsB := historyConv("b", 5, recentStart(5, time.Hour), time.Hour)
		src := &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "b", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgsA, "b": msgsB},
		}
		ht := newConsentFixture(t, src)
		var fetched []string
		src.media = func(ref string) (history.Media, error) {
			fetched = append(fetched, ref)
			if ref == "img-a1" {
				// Narrowing: exclude chat a while keeping chat b approved.
				ht.selection(func(s *kb.Selection) {
					s.SetItem(kb.SelectionItem{Kind: kb.ItemChat, Source: testSource, ID: "a", Read: false})
				})
			}
			return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
		}
		ht.plan(nil)
		ht.run()

		if !slices.Equal(fetched, []string{"img-a1"}) {
			t.Fatalf("fetched = %v, want only [img-a1] (img-a2 must not be fetched after chat a exclusion)", fetched)
		}
		if ht.text("a") != "" {
			t.Fatalf("excluded chat a must not be archived, got:\n%s", ht.text("a"))
		}
		if got := ht.kept("b"); !slices.Equal(got, span(0, 4)) {
			t.Fatalf("approved chat b must still complete, kept = %v", got)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media for excluded chat survived on disk: %d", left)
		}
		if stop, stopped := ht.e.ReadStop(); stopped {
			t.Fatalf("narrowing exclusion must not write STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("narrowing exclusion must not emit not_approved alert: %v", ht.notices)
		}
		if p, _, _ := ht.e.LoadPlan(testSource); p.ApprovedAt() == nil {
			t.Fatal("narrowing exclusion must keep plan approved")
		}
	})

	t.Run("widened_selection_mid_page_revokes_and_purges_staging", func(t *testing.T) {
		msgsA := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
		msgsA[7].Type, msgsA[7].Media = "IMAGE", []string{"img-w1", "img-w2", "img-w3"}
		msgsG := historyConv("g", 8, recentStart(8, time.Hour), time.Hour)
		src := &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"a": msgsA, "g": msgsG},
		}
		ht := newConsentFixture(t, src)
		var fetched []string
		stagedAfterFirst := 0
		src.media = func(ref string) (history.Media, error) {
			fetched = append(fetched, ref)
			if ref == "img-w2" {
				// Confirm img-w1 was actually staged on disk before widening triggers during img-w2.
				stagedAfterFirst = stagingEntryCount(t, ht.data)
				ht.selection(func(s *kb.Selection) {
					r := s.Messages.Rules["group"]
					r.On = true
					s.Messages.Rules["group"] = r
				})
			}
			return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
		}
		ht.plan(nil)
		ht.run()

		if stagedAfterFirst != 1 {
			t.Fatalf("staged entries after img-w1 = %d, want 1", stagedAfterFirst)
		}
		if !slices.Equal(fetched, []string{"img-w1", "img-w2"}) {
			t.Fatalf("fetched = %v, want [img-w1 img-w2] (img-w3 must not be fetched after widening)", fetched)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media survived widening revocation: %d", left)
		}
		if p, _, _ := ht.e.LoadPlan(testSource); p.ApprovedAt() != nil {
			t.Fatal("widened plan approval was not revoked")
		}
		if len(ht.notices) != 1 || ht.notices[0] != i18n.T(i18n.En, "assistant-kb_history.plan_changed_body", i18n.Args{"source": testSource, "count": "1"}) {
			t.Fatalf("notices = %v, want single plan_changed notice", ht.notices)
		}
	})

	t.Run("write_history_read_changed_reschedules_without_not_approved", func(t *testing.T) {
		const n = 20
		msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, 10)
		msgs[18].Type, msgs[18].Media = "IMAGE", []string{"img-narrow"}
		src := &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"g": msgs},
			media: func(ref string) (history.Media, error) {
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newConsentFixture(t, src)
		ht.plan(map[string]string{"g": "full"})

		var fired atomic.Bool
		ht.writeError = func(context.Context) error {
			if fired.CompareAndSwap(false, true) {
				// Simulate narrowing from whole -> personal right before WriteHistory commits.
				ht.selection(func(s *kb.Selection) {
					s.RemoveItem(testSource, kb.ItemChat, "g")
				})
				return fmt.Errorf("write authorize: %w", history.ErrHistoryReadChanged)
			}
			return nil
		}
		ht.run()

		if !fired.Load() {
			t.Fatal("writeError hook did not run")
		}
		if stop, stopped := ht.e.ReadStop(); stopped {
			t.Fatalf("ErrHistoryReadChanged during WriteHistory wrote STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("ErrHistoryReadChanged during WriteHistory emitted false alert: %v", ht.notices)
		}
		if st := ht.state("g"); st.State != history.HistoryDone || st.Mode != history.HistoryAnchorMode {
			t.Fatalf("state = %+v, want done in anchor mode after narrowing", st)
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "done" {
			t.Fatalf("source status = %+v, want done (not not_approved)", ss)
		}
	})

	t.Run("write_history_not_approved_on_widening_revokes_plan_and_purges_staging", func(t *testing.T) {
		msgs := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
		msgs[7].Type, msgs[7].Media = "IMAGE", []string{"img-w"}
		src := &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "g", Kind: "group"}},
			convs: map[string][]history.SourceMessage{"a": msgs, "g": historyConv("g", 5, recentStart(5, time.Hour), time.Hour)},
			media: func(ref string) (history.Media, error) {
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newConsentFixture(t, src)
		ht.plan(nil)

		ht.writeError = func(context.Context) error {
			// Stage a file to verify cleanup on WriteHistory ErrHistoryNotApproved.
			_ = ht.stage("a", "img-w", history.Media{Mime: "image/png", Data: []byte("png")})
			ht.selection(func(s *kb.Selection) {
				r := s.Messages.Rules["group"]
				r.On = true
				s.Messages.Rules["group"] = r
			})
			return history.ErrHistoryNotApproved
		}
		ht.run()

		if p, _, _ := ht.e.LoadPlan(testSource); p.ApprovedAt() != nil {
			t.Fatal("widened plan approval stayed on disk after WriteHistory ErrHistoryNotApproved")
		}
		if len(ht.notices) != 1 || ht.notices[0] != i18n.T(i18n.En, "assistant-kb_history.plan_changed_body", i18n.Args{"source": testSource, "count": "1"}) {
			t.Fatalf("notices = %v, want single plan_changed notice", ht.notices)
		}
	})

	t.Run("write_history_not_approved_after_media_disable_reschedules_and_purges_staging", func(t *testing.T) {
		const n = 8
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		msgs[7].Type, msgs[7].Media = "IMAGE", []string{"img-m1"}
		var mediaCalls atomic.Int32
		src := &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
			media: func(ref string) (history.Media, error) {
				mediaCalls.Add(1)
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			},
		}
		ht := newConsentFixture(t, src)
		ht.plan(nil)

		// Pre-stage a leftover image from an earlier interrupted attempt to verify purge even when
		// WriteHistory rejects before invoking opt.Download.
		if err := ht.stage("a", "img-m1", history.Media{Mime: "image/png", Data: []byte("png-stale")}); err != nil {
			t.Fatal(err)
		}
		if got := stagingEntryCount(t, ht.data); got != 1 {
			t.Fatalf("pre-staged entries = %d, want 1", got)
		}

		var writeCalls atomic.Int32
		ht.writeError = func(context.Context) error {
			if writeCalls.Add(1) == 1 {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
				return fmt.Errorf("host media window denied: %w", history.ErrHistoryNotApproved)
			}
			return nil
		}
		ht.run()

		if got := writeCalls.Load(); got != 2 {
			t.Fatalf("WriteHistory calls = %d, want 2 (reschedule once, then text-only commit)", got)
		}
		if got := mediaCalls.Load(); got != 0 {
			t.Fatalf("media RPCs = %d, want 0 after media=off reschedule", got)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media entries left on disk after media=off WriteHistory rejection: %d", left)
		}
		if stop, stopped := ht.e.ReadStop(); stopped {
			t.Fatalf("media=off WriteHistory reschedule must not write STOP: %+v", stop)
		}
		if len(ht.notices) != 0 {
			t.Fatalf("media=off WriteHistory reschedule must not emit not_approved alert: %v", ht.notices)
		}
		if st := ht.state("a"); st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "done" {
			t.Fatalf("source status = %+v, want done (not not_approved)", ss)
		}
		if got := ht.kept("a"); !slices.Equal(got, span(0, n-1)) {
			t.Fatalf("kept = %v, want all %d messages", got, n)
		}
		if strings.Contains(ht.text("a"), "[附件](") { // i18n-ignore: archive data
			t.Fatalf("archived text must not include fetched media after media=off:\n%s", ht.text("a"))
		}
	})

	t.Run("plain_text_write_history_not_approved_refuses_without_loop", func(t *testing.T) {
		msgs := historyConv("a", 6, recentStart(6, time.Hour), time.Hour)
		src := &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
		}
		ht := newConsentFixture(t, src)
		ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
		ht.plan(nil)

		var writeCalls atomic.Int32
		ht.writeError = func(context.Context) error {
			writeCalls.Add(1)
			return history.ErrHistoryNotApproved
		}
		ht.run()

		if got := writeCalls.Load(); got != 1 {
			t.Fatalf("WriteHistory calls = %d, want 1 (must refuse, not loop-reschedule)", got)
		}
		if ht.text("a") != "" {
			t.Fatalf("unapproved write must not archive text, got:\n%s", ht.text("a"))
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "not_approved" {
			t.Fatalf("source status = %+v, want not_approved", ss)
		}
		if len(ht.notices) != 1 || ht.notices[0] != i18n.T(i18n.En, "assistant-kb_history.approval_needed_body", i18n.Args{"source": testSource}) {
			t.Fatalf("notices = %v, want single not_approved notice", ht.notices)
		}
	})

	t.Run("media_enabled_write_history_not_approved_without_media_disable_refuses_without_loop", func(t *testing.T) {
		msgs := historyConv("a", 6, recentStart(6, time.Hour), time.Hour)
		msgs[5].Type, msgs[5].Media = "IMAGE", []string{"img-keep"}
		src := &consentSource{
			info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
			chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs: map[string][]history.SourceMessage{"a": msgs},
		}
		ht := newConsentFixture(t, src)
		ht.plan(nil)
		if err := ht.stage("a", "img-keep", history.Media{Mime: "image/png", Data: []byte("png")}); err != nil {
			t.Fatal(err)
		}

		var writeCalls atomic.Int32
		ht.writeError = func(context.Context) error {
			writeCalls.Add(1)
			return history.ErrHistoryNotApproved
		}
		ht.run()

		if got := writeCalls.Load(); got != 1 {
			t.Fatalf("WriteHistory calls = %d, want 1 (media stayed enabled, must refuse without loop)", got)
		}
		if left := stagingEntryCount(t, ht.data); left != 0 {
			t.Fatalf("staged media left on disk after WriteHistory ErrHistoryNotApproved: %d", left)
		}
		if ss := readStatus(ht.data)[testSource]; ss.State != "not_approved" {
			t.Fatalf("source status = %+v, want not_approved", ss)
		}
		if len(ht.notices) != 1 || ht.notices[0] != i18n.T(i18n.En, "assistant-kb_history.approval_needed_body", i18n.Args{"source": testSource}) {
			t.Fatalf("notices = %v, want single not_approved notice", ht.notices)
		}
	})
}

func TestPositionalModeCutoffAndNarrowingGuardrails(t *testing.T) {
	t.Run("no_backward_window_chaining_past_days_cutoff", func(t *testing.T) {
		// One message every 2 days over 60 messages (120 days). Days = 10, mine context = 5.
		// Position 58 is 2 days old (inside cutoff). Positions 54, 50, 46, 42, ... are all Mine
		// and within span=5 of each other, but strictly older than the 10-day cutoff.
		// Without a cutoff check on page-discovered anchors, positional mode chains all the way
		// back to position 0 across unconsented history.
		const n = 60
		start := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -(n-1)*2)
		var mine []int
		for p := 2; p < n; p += 4 {
			mine = append(mine, p)
		}
		msgs := historyConv("g", n, start, 48*time.Hour, mine...)
		src := positionalSource("g", msgs, 58)
		src.pageCap = 2
		ht := newConsentFixture(t, src)
		ht.selection(func(s *kb.Selection) {
			s.History[testSource] = kb.HistorySelection{BackDays: newInt(10)}
			r := s.Messages.Rules["mine"]
			ctx := 5
			r.Context = &ctx
			s.Messages.Rules["mine"] = r
		})
		ht.plan(nil)
		// Seed completed anchor search with only the in-cutoff anchor at pos 58.
		cut := ht.e.CutoffFor(10)
		cache := &historyAnchorsCache{
			Source: testSource,
			Since:  cut,
			Done:   true,
			Anchors: []history.HistoryAnchor{
				{Chat: "g", Position: "58", At: msgs[58].At, Mine: true},
			},
			Years: historyYears(ht.p.now, cut, time.UTC),
		}
		for i := range cache.Years {
			cache.Years[i].Done = true
			cache.Years[i].Hits = 1
			cache.Years[i].Periods = nil
		}
		saveAnchorJournalTestCache(t, ht.data, cache, 0)
		ht.run()

		st := ht.state("g")
		if st.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", st)
		}
		for _, a := range st.Positions.Anchors {
			if !a.At.IsZero() && a.At.Before(cut) {
				t.Fatalf("out-of-cutoff anchor %+v (cut=%v) leaked into ps.Anchors", a, cut)
			}
		}
		for _, q := range src.queries {
			for _, raw := range []string{q.Around, q.Before, q.After} {
				if raw == "" {
					continue
				}
				p, err := strconv.ParseInt(raw, 10, 64)
				if err == nil && p < 50 {
					t.Fatalf("positional mode chained past Days cutoff into old position %d (query=%+v)", p, q)
				}
			}
		}
	})

	t.Run("narrowing_prunes_stale_anchors_and_fallback_years", func(t *testing.T) {
		const n = 200
		now := time.Now().UTC().Truncate(24 * time.Hour)
		msgs := historyConv("g", n, now.AddDate(0, 0, -400), 48*time.Hour, 20, 195)
		msgs[190].Mentioned = true
		src := positionalSource("g", msgs, 20, 195)
		ht := newConsentFixture(t, src)
		ht.plan(nil)

		// Pre-populate a checkpoint saved under a wider personal plan (Mine+Mentions, 730 days)
		// with an old mine anchor (pos 20, ~360d old), a recent mine anchor (pos 195), a recent
		// mention anchor (pos 190), and an uncovered fallback year 2 years ago.
		oldYear := now.Year() - 2
		widePlan := ht.e.Selection().Need(testSource, history.HistoryChat{ID: "g", Kind: "group", Source: testSource})
		st := history.HistoryState{
			Source: testSource, Connector: testSource, SourceID: "g",
			Mode: history.HistoryAnchorMode, State: history.HistoryRunning,
			Plan: &widePlan,
			Positions: &history.PositionState{
				Anchors: []history.PositionAnchor{
					{Pos: 20, At: msgs[20].At, Mine: true},
					{Pos: 190, At: msgs[190].At, Mine: false, MentionChecked: true},
					{Pos: 195, At: msgs[195].At, Mine: true},
				},
				Fallback: []int{oldYear},
				Probed:   true,
			},
		}
		if err := seedHistory(t, ht.data, archiveID(testSource, "g"), st); err != nil {
			t.Fatal(err)
		}
		cut := ht.e.CutoffFor(30)
		cache := &historyAnchorsCache{
			Source: testSource,
			Since:  cut,
			Done:   true,
			Anchors: []history.HistoryAnchor{
				{Chat: "g", Position: "195", At: msgs[195].At, Mine: true},
			},
			Years: historyYears(ht.p.now, cut, time.UTC),
		}
		for i := range cache.Years {
			cache.Years[i].Done = true
			cache.Years[i].Hits = 1
			cache.Years[i].Periods = nil
		}
		saveAnchorJournalTestCache(t, ht.data, cache, 0)

		// Now narrow selection: turn OFF mentions and shorten BackDays to 30 days.
		ht.selection(func(s *kb.Selection) {
			r := s.Messages.Rules["mentions"]
			r.On = false
			s.Messages.Rules["mentions"] = r
			s.History[testSource] = kb.HistorySelection{BackDays: newInt(30)}
		})
		ht.run()

		gotSt := ht.state("g")
		if gotSt.State != history.HistoryDone {
			t.Fatalf("state = %+v, want done", gotSt)
		}
		for _, a := range gotSt.Positions.Anchors {
			if !a.Mine {
				t.Fatalf("disabled mention anchor %+v survived narrowing", a)
			}
			if !a.At.IsZero() && a.At.Before(cut) {
				t.Fatalf("expired anchor %+v (cut=%v) survived narrowing", a, cut)
			}
		}
		for _, q := range src.queries {
			if q.Around == "20" || q.Around == "190" {
				t.Fatalf("fetched pruned anchor query %+v after narrowing", q)
			}
			if q.Before == "" && q.Around == "" && q.After == "" {
				t.Fatalf("unexpected fallback full-history scan %+v for expired year %d", q, oldYear)
			}
		}
	})

}

func TestCheckpointCollisionBlocksFalseCompletionAndStatusAttribution(t *testing.T) {
	// Raw IDs "chat/1" and "chat_1" normalize to the exact same archiveID ("src-chat_1").
	if archiveID(testSource, "chat/1") != archiveID(testSource, "chat_1") {
		t.Fatalf("expected colliding archiveIDs for chat/1 and chat_1")
	}
	msgs1 := historyConv("chat/1", 10, recentStart(10, time.Hour), time.Hour)
	msgs2 := historyConv("chat_1", 10, recentStart(10, time.Hour), time.Hour)
	src := &consentSource{
		info: history.ArchiveSource{ID: testSource, History: true},
		chats: []history.HistoryChat{
			{ID: "chat/1", Name: "Slash One", Kind: "dm"},
			{ID: "chat_1", Name: "Under One", Kind: "dm"},
		},
		convs: map[string][]history.SourceMessage{"chat/1": msgs1, "chat_1": msgs2},
	}
	ht := newConsentFixture(t, src)
	ht.plan(nil)

	// Persist a completed checkpoint owned strictly by "chat/1".
	need := ht.e.Selection().Need(testSource, history.HistoryChat{ID: "chat/1", Kind: "dm", Source: testSource})
	doneState := history.HistoryState{
		Connector: testSource,
		SourceID:  "chat/1",
		Source:    testSource,
		Mode:      history.HistoryFull,
		State:     history.HistoryDone,
		Read:      10,
		Written:   10,
		Plan:      &need,
	}
	if err := seedHistory(t, ht.data, archiveID(testSource, "chat/1"), doneState); err != nil {
		t.Fatal(err)
	}

	// 1. completion() must NOT treat "chat_1" as done via "chat/1"'s colliding checkpoint.
	p, _, err := ht.e.LoadPlan(testSource)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := listedProgress(ht.cfg.Sources[0], ht.e, ht.e.Selection(), &lineStatus{}, true); got == "done" {
		t.Fatalf("completion() falsely returned %q despite checkpoint ownership collision", got)
	}

	// 2. JobSnapshots must NOT emit terminal StateCompleted.
	snaps := ht.driver.JobSnapshots(context.Background(), runProgram(t))
	if len(snaps) != 1 || snaps[0].State == bgjobwire.StateCompleted {
		t.Fatalf("JobSnapshots() = %+v, must not report completed on collision", snaps)
	}

	// 3. historyProgress must not attribute chat/1's done/read/written counts to chat_1.
	prog := historyProgress(i18n.En, ht.e, p, ht.e.Selection())
	if !strings.Contains(prog, "1 done") || !strings.Contains(prog, "1 to go") || !strings.Contains(prog, "10 messages read") {
		t.Fatalf("historyProgress misattributed colliding checkpoint: %s", prog)
	}

	lines := historyChatStatusLines(i18n.En, ht.e, p, ht.e.Selection(), true, false)
	if len(lines) != 2 || !slices.ContainsFunc(lines, func(s string) bool {
		return strings.Contains(s, "(chat_1): waiting") && strings.Contains(s, "0 read, 0 written")
	}) {
		t.Fatalf("collision leaked into chat status: %v", lines)
	}
	// 4. runOnce must actually enter runSource and surface state_unreadable instead of silently skipping chat_1.
	ht.run()
	stop, stopped := ht.e.ReadStop()
	if !stopped || stop.Code != "state_unreadable" {
		t.Fatalf("expected STOP(state_unreadable) on checkpoint collision, got stopped=%v stop=%+v", stopped, stop)
	}
}

func TestLiveSlowResumePressureLifecycleAndReadOnlyChats(t *testing.T) {
	t.Run("live_slow_resume_applies_during_active_run", func(t *testing.T) {
		const n = 25
		msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
		src := &consentSource{
			info:    history.ArchiveSource{ID: testSource, History: true},
			chats:   []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs:   map[string][]history.SourceMessage{"a": msgs},
			pageCap: 5,
		}
		ht := newConsentFixture(t, src)
		ht.plan(nil)

		slowApplied := false
		var first, second time.Time
		var observedMultAfterSlow float64
		var observedSlowPendingAfterSlow bool
		src.hook = func(i int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
			if i == 1 {
				first = ht.p.now
				// Owner calls kb_history_resume(slow: true) while the import is actively running.
				args, _ := json.Marshal(map[string]any{"source": testSource, "slow": true})
				if _, err := ht.driver.Call(context.Background(), runProgram(t), "kb_history_resume", args); err != nil {
					t.Errorf("kb_history_resume(slow:true): %v", err)
				}
				slowApplied = true
			}
			if i == 2 && slowApplied {
				second = ht.p.now
				observedMultAfterSlow = readStatus(ht.data)[testSource].Pace.Mult
				observedSlowPendingAfterSlow = readStatus(ht.data)[testSource].SlowPending
			}
			return history.HistoryPage{}, nil, false
		}
		ht.run()

		if !slowApplied {
			t.Fatal("slow resume hook did not run")
		}
		wantMax := 60.0 / 8 // standard profile interval cap divided by its maximum interval
		if gap := second.Sub(first); gap < 22500*time.Millisecond || gap > time.Minute {
			t.Fatalf("next call after slow resume took %s, want the 3–8s interval scaled by %.1f", gap, wantMax)
		}
		if observedMultAfterSlow < wantMax {
			t.Fatalf("pacer mult on next call after live slow:true = %.2f, want >= %.2f", observedMultAfterSlow, wantMax)
		}
		if observedSlowPendingAfterSlow {
			t.Fatal("SlowPending was not consumed when activating slow window on the next live call")
		}
		ss := readStatus(ht.data)[testSource]
		if ss.SlowPending || !ss.SlowUntil.After(ht.p.now) {
			t.Fatalf("expected active SlowUntil and cleared SlowPending after live slow:true, got %+v", ss)
		}
	})

	t.Run("pressure_level_cleared_on_restart_at_l0", func(t *testing.T) {
		msgs := historyConv("a", 15, recentStart(15, time.Hour), time.Hour)
		src := &consentSource{
			info:    history.ArchiveSource{ID: testSource, History: true},
			chats:   []history.HistoryChat{{ID: "a", Kind: "dm"}},
			convs:   map[string][]history.SourceMessage{"a": msgs},
			pageCap: 5,
		}
		ht := newConsentFixture(t, src)
		ht.plan(nil)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var polls int
		ht.pressure = func() int64 {
			polls++
			if polls == 2 {
				cancel()
			}
			return 2
		}

		// Spend the yield steps on the simulated clock. consentProgram would hide the pressure reported above.
		slot := interceptProgram{runProgram(t), func(op *engineOp) {
			if op.Op == "wait" {
				var step time.Duration
				if unpack(op.Args, &step) != nil {
					t.Error("invalid delay")
				}
				ht.p.now = ht.p.now.Add(step)
				op.Args = json.RawMessage("0")
			}
		}}
		run := &session{ctx: ctx, ctl: ht.driver, slot: slot, assets: ht.e, now: ht.now, closed: func() { t.Fatal("stop failed") }}
		err := run.run()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runOnce err = %v, want context.Canceled", err)
		}
		if ss, err := sourceStatus(ht.data); err != nil || string(ss[testSource]["pressure_level"]) != `"L2"` {
			t.Fatalf("expected L2 recorded before restart, got %+v", ss)
		}

		// Restart with a fresh L0 pressure controller under normal load: stale L2 must be cleared.
		ht.pressure = nil

		ht.run()
		ss, err := sourceStatus(ht.data)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range []string{"pressure_level", "pressure_reason"} {
			if raw := ss[testSource][field]; len(raw) > 0 && string(raw) != `""` {
				t.Fatal("stale pressure state", field, string(raw))
			}
		}
	})

	t.Run("readonly_archive_guards_chats_and_list_chats", func(t *testing.T) {
		ht := newConsentFixture(t, &consentSource{info: history.ArchiveSource{ID: testSource, History: true}, chats: []history.HistoryChat{{ID: "a", Kind: "dm"}}, convs: map[string][]history.SourceMessage{"a": historyConv("a", 5, recentStart(5, time.Hour), time.Hour)}})
		ht.plan(nil)
		ht.assets = readOnlyConsent{ht.e}
		files := func() []string {
			var entries []string
			if err := filepath.Walk(ht.data, func(path string, info os.FileInfo, err error) error {
				if err == nil {
					entries = append(entries, fmt.Sprint(path, info.ModTime(), info.Size()))
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return entries
		}
		before := files()
		roDriver := ht.driver
		chats, _, cached, err := roDriver.Chats(context.Background(), ht.data, testSource)
		if err != nil {
			t.Fatalf("Chats on read-only archive: %v", err)
		}
		if !cached || len(chats) != 1 || chats[0].ID != "a" {
			t.Fatalf("Chats on read-only archive = (chats=%+v, cached=%v), want cached plan", chats, cached)
		}
		if ht.calls != 0 {
			t.Fatalf("Chats on read-only archive called connector: %v", ht.calls)
		}
		if _, err := roDriver.listChats(context.Background(), ht.data, testSource); !errors.Is(err, history.ErrReadOnly) {
			t.Fatalf("ListChats on read-only archive err = %v, want ErrReadOnly", err)
		}
		if ht.calls != 0 {
			t.Fatalf("ListChats on read-only archive called connector: %v", ht.calls)
		}
		if !slices.Equal(before, files()) {
			t.Fatal("listing changed read-only archive")
		}
	})
}

type readOnlyConsent struct{ assistantwire.KBHistoryAssets }

func (readOnlyConsent) ReadOnly() bool { return true }

func TestConsentAndPositionalNarrowingStateMachineProperty(t *testing.T) {
	const numSeeds = 56
	var cov struct {
		seeds                int
		cutoffBlocked        int
		narrowMineOff        int
		narrowMentOff        int
		narrowDaysShort      int
		mediaDisabled        int
		chatExcluded         int
		writeResched         int
		mediaWriteResched    int
		plainTextNotApproved int
	}

	var mu sync.Mutex
	for seed := uint64(1); seed <= numSeeds; seed++ {
		cov.seeds++
		rng := mrand.New(mrand.NewPCG(seed, seed*0x9e3779b97f4a7c15+31))
		scenario := seed % 7

		switch scenario {
		case 0, 1:
			// Positional cutoff boundary + no backward chaining past Days.
			n := 30 + rng.IntN(25)
			days := 6 + rng.IntN(10)
			spanW := 2 + rng.IntN(4)
			now := time.Now().UTC().Truncate(24 * time.Hour)
			start := now.AddDate(0, 0, -(n - 1))
			var mine []int
			for p := 1; p < n; p += max(1, spanW-1) {
				mine = append(mine, p)
			}
			msgs := historyConv("g", n, start, 24*time.Hour, mine...)
			// Pick an in-cutoff anchor near the cutoff boundary.
			inCutPos := n - 2
			msgs[inCutPos].Mine = true
			src := positionalSource("g", msgs, inCutPos)
			src.pageCap = 2
			ht := newConsentFixture(t, src)
			ht.selection(func(s *kb.Selection) {
				s.History[testSource] = kb.HistorySelection{BackDays: &days}
				r := s.Messages.Rules["mine"]
				r.Context = &spanW
				s.Messages.Rules["mine"] = r
			})
			ht.plan(nil)
			cut := ht.e.CutoffFor(days)
			cache := &historyAnchorsCache{
				Source: testSource, Since: cut, Done: true,
				Anchors: []history.HistoryAnchor{{Chat: "g", Position: strconv.Itoa(inCutPos), At: msgs[inCutPos].At, Mine: true}},
				Years:   historyYears(ht.p.now, cut, time.UTC),
			}
			for i := range cache.Years {
				cache.Years[i].Done, cache.Years[i].Hits, cache.Years[i].Periods = true, 1, nil
			}
			saveAnchorJournalTestCache(t, ht.data, cache, 0)
			ht.run()

			st := ht.state("g")
			if st.State != history.HistoryDone {
				t.Fatalf("seed=%d state=%+v, want done", seed, st)
			}
			for _, a := range st.Positions.Anchors {
				if !a.At.IsZero() && a.At.Before(cut) {
					t.Fatalf("seed=%d out-of-cutoff anchor %+v leaked (cut=%v)", seed, a, cut)
				}
			}
			cov.cutoffBlocked++

		case 2, 3:
			// Resumed positional checkpoint narrowed: disable Mine or Mentions and/or shorten Days.
			now := time.Now().UTC().Truncate(24 * time.Hour)
			msgs := historyConv("g", 80, now.AddDate(0, 0, -160), 48*time.Hour, 10, 74)
			msgs[70].Mentioned = true
			src := positionalSource("g", msgs, 10, 74)
			ht := newConsentFixture(t, src)
			ht.plan(nil)

			widePlan := ht.e.Selection().Need(testSource, history.HistoryChat{ID: "g", Kind: "group", Source: testSource})
			st := history.HistoryState{
				Source: testSource, Connector: testSource, SourceID: "g",
				Mode: history.HistoryAnchorMode, State: history.HistoryRunning,
				Plan: &widePlan,
				Positions: &history.PositionState{
					Anchors: []history.PositionAnchor{
						{Pos: 10, At: msgs[10].At, Mine: true},
						{Pos: 70, At: msgs[70].At, Mine: false, MentionChecked: true},
						{Pos: 74, At: msgs[74].At, Mine: true},
					},
					Fallback: []int{now.Year() - 2},
					Probed:   true,
				},
			}
			if err := seedHistory(t, ht.data, archiveID(testSource, "g"), st); err != nil {
				t.Fatal(err)
			}
			narrowDays := 20 + rng.IntN(15)
			cut := ht.e.CutoffFor(narrowDays)
			cache := &historyAnchorsCache{
				Source: testSource, Since: cut, Done: true,
				Anchors: []history.HistoryAnchor{
					{Chat: "g", Position: "70", At: msgs[70].At, Mention: true},
					{Chat: "g", Position: "74", At: msgs[74].At, Mine: true},
				},
				Years: historyYears(ht.p.now, cut, time.UTC),
			}
			for i := range cache.Years {
				cache.Years[i].Done, cache.Years[i].Hits, cache.Years[i].Periods = true, 1, nil
			}
			saveAnchorJournalTestCache(t, ht.data, cache, 0)

			disableMine := scenario == 2
			ht.selection(func(s *kb.Selection) {
				s.History[testSource] = kb.HistorySelection{BackDays: &narrowDays}
				if disableMine {
					r := s.Messages.Rules["mine"]
					r.On = false
					s.Messages.Rules["mine"] = r
				} else {
					r := s.Messages.Rules["mentions"]
					r.On = false
					s.Messages.Rules["mentions"] = r
				}
			})
			ht.run()

			gotSt := ht.state("g")
			if gotSt.State != history.HistoryDone {
				t.Fatalf("seed=%d state=%+v, want done", seed, gotSt)
			}
			for _, a := range gotSt.Positions.Anchors {
				if !a.At.IsZero() && a.At.Before(cut) {
					t.Fatalf("seed=%d expired anchor %+v survived narrowing", seed, a)
				}
				if disableMine && a.Mine {
					t.Fatalf("seed=%d disabled mine anchor %+v survived", seed, a)
				}
				if !disableMine && !a.Mine {
					t.Fatalf("seed=%d disabled mention anchor %+v survived", seed, a)
				}
			}
			for _, q := range src.queries {
				if q.Around == "10" {
					t.Fatalf("seed=%d fetched expired pos 10", seed)
				}
				if disableMine && q.Around == "74" {
					t.Fatalf("seed=%d fetched disabled mine anchor 74", seed)
				}
				if !disableMine && q.Around == "70" {
					t.Fatalf("seed=%d fetched disabled mention anchor 70", seed)
				}
			}
			if disableMine {
				cov.narrowMineOff++
			} else {
				cov.narrowMentOff++
			}
			cov.narrowDaysShort++

		case 4:
			// Mid-page media disable or chat exclusion: zero extra media RPCs, zero staging leak, zero false STOP/not_approved.
			n := 6 + rng.IntN(6)
			msgsA := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
			msgsA[n-1].Type, msgsA[n-1].Media = "IMAGE", []string{"m1", "m2", "m3"}
			msgsB := historyConv("b", 4, recentStart(4, time.Hour), time.Hour)
			src := &consentSource{
				info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
				chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "b", Kind: "dm"}},
				convs: map[string][]history.SourceMessage{"a": msgsA, "b": msgsB},
			}
			ht := newConsentFixture(t, src)
			excludeChat := rng.IntN(2) == 0
			var fetched []string
			src.media = func(ref string) (history.Media, error) {
				mu.Lock()
				fetched = append(fetched, ref)
				mu.Unlock()
				if ref == "m1" {
					if excludeChat {
						ht.selection(func(s *kb.Selection) {
							s.SetItem(kb.SelectionItem{Kind: kb.ItemChat, Source: testSource, ID: "a", Read: false})
						})
					} else {
						ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
					}
				}
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			}
			ht.plan(nil)
			ht.run()

			if len(fetched) != 1 || fetched[0] != "m1" {
				t.Fatalf("seed=%d fetched=%v, want only [m1]", seed, fetched)
			}
			if stagingEntryCount(t, ht.data) != 0 {
				t.Fatalf("seed=%d staging leaked after revoke/disable", seed)
			}
			if stop, stopped := ht.e.ReadStop(); stopped {
				t.Fatalf("seed=%d unexpected STOP %+v", seed, stop)
			}
			if len(ht.notices) != 0 {
				t.Fatalf("seed=%d unexpected notices %v", seed, ht.notices)
			}
			if got := ht.kept("b"); !slices.Equal(got, span(0, 3)) {
				t.Fatalf("seed=%d chat b kept=%v, want [0..3]", seed, got)
			}
			if excludeChat {
				if ht.text("a") != "" {
					t.Fatalf("seed=%d excluded chat a was archived", seed)
				}
				cov.chatExcluded++
			} else {
				if st := ht.state("a"); st.State != history.HistoryDone {
					t.Fatalf("seed=%d chat a state=%+v, want done", seed, st)
				}
				cov.mediaDisabled++
			}

		case 5:
			// WriteHistory ErrHistoryReadChanged reschedules cleanly without false not_approved.
			n := 10 + rng.IntN(10)
			msgs := historyConv("g", n, recentStart(n, time.Hour), time.Hour, n/2)
			src := &consentSource{
				info:  history.ArchiveSource{ID: testSource, History: true},
				chats: []history.HistoryChat{{ID: "g", Kind: "group"}},
				convs: map[string][]history.SourceMessage{"g": msgs},
			}
			ht := newConsentFixture(t, src)
			ht.plan(map[string]string{"g": "full"})
			var fired atomic.Bool
			ht.writeError = func(context.Context) error {
				if fired.CompareAndSwap(false, true) {
					ht.selection(func(s *kb.Selection) { s.RemoveItem(testSource, kb.ItemChat, "g") })
					return history.ErrHistoryReadChanged
				}
				return nil
			}
			ht.run()
			if stop, stopped := ht.e.ReadStop(); stopped {
				t.Fatalf("seed=%d unexpected STOP %+v", seed, stop)
			}
			if len(ht.notices) != 0 {
				t.Fatalf("seed=%d unexpected notices %v", seed, ht.notices)
			}
			if st := ht.state("g"); st.State != history.HistoryDone || st.Mode != history.HistoryAnchorMode {
				t.Fatalf("seed=%d state=%+v, want done in anchor mode", seed, st)
			}
			cov.writeResched++

		case 6:
			// WriteHistory ErrHistoryNotApproved: reschedule only when opt.Download was installed and
			// media became disabled; plain-text writes must refuse with not_approved without looping.
			n := 5 + rng.IntN(6)
			msgs := historyConv("a", n, recentStart(n, time.Hour), time.Hour)
			msgs[n-1].Type, msgs[n-1].Media = "IMAGE", []string{"m-write"}
			disableMedia := rng.IntN(2) == 0
			var mediaCalls atomic.Int32
			src := &consentSource{
				info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
				chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
				convs: map[string][]history.SourceMessage{"a": msgs},
				media: func(ref string) (history.Media, error) {
					mediaCalls.Add(1)
					return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
				},
			}
			ht := newConsentFixture(t, src)
			if !disableMedia {
				ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
			}
			ht.plan(nil)
			if disableMedia {
				if err := ht.stage("a", "m-write", history.Media{Mime: "image/png", Data: []byte("png")}); err != nil {
					t.Fatal(err)
				}
			}
			var writeCalls atomic.Int32
			ht.writeError = func(context.Context) error {
				c := writeCalls.Add(1)
				if disableMedia && c == 1 {
					ht.cfg.Sources[0].Media = history.KBHistoryMediaOff
					return history.ErrHistoryNotApproved
				}
				if !disableMedia {
					return history.ErrHistoryNotApproved
				}
				return nil
			}
			ht.run()
			if disableMedia {
				if got := writeCalls.Load(); got != 2 {
					t.Fatalf("seed=%d writeCalls=%d, want 2", seed, got)
				}
				if mediaCalls.Load() != 0 {
					t.Fatalf("seed=%d mediaCalls=%d, want 0", seed, mediaCalls.Load())
				}
				if stagingEntryCount(t, ht.data) != 0 {
					t.Fatalf("seed=%d staging leaked after media=off WriteHistory rejection", seed)
				}
				if st := ht.state("a"); st.State != history.HistoryDone {
					t.Fatalf("seed=%d state=%+v, want done", seed, st)
				}
				if ss := readStatus(ht.data)[testSource]; ss.State != "done" {
					t.Fatalf("seed=%d status=%+v, want done", seed, ss)
				}
				cov.mediaWriteResched++
			} else {
				if got := writeCalls.Load(); got != 1 {
					t.Fatalf("seed=%d plain-text writeCalls=%d, want 1", seed, got)
				}
				if ss := readStatus(ht.data)[testSource]; ss.State != "not_approved" {
					t.Fatalf("seed=%d status=%+v, want not_approved", seed, ss)
				}
				cov.plainTextNotApproved++
			}
		}
	}

	for _, gate := range []struct {
		name string
		got  int
		want int
	}{
		{"seeds", cov.seeds, numSeeds},
		{"cutoffBlocked", cov.cutoffBlocked, 12},
		{"narrowMineOff", cov.narrowMineOff, 6},
		{"narrowMentOff", cov.narrowMentOff, 6},
		{"narrowDaysShort", cov.narrowDaysShort, 12},
		{"mediaDisabled", cov.mediaDisabled, 2},
		{"chatExcluded", cov.chatExcluded, 2},
		{"writeResched", cov.writeResched, 6},
		{"mediaWriteResched", cov.mediaWriteResched, 2},
		{"plainTextNotApproved", cov.plainTextNotApproved, 2},
	} {
		if gate.got < gate.want {
			t.Fatalf("anti-vacuity gate failed: %s=%d < %d (full=%+v)", gate.name, gate.got, gate.want, cov)
		}
	}
}

func TestHistoryNarrowingPrunesZeroAtAnchorsFromCachedMessageTime(t *testing.T) {
	const n = 200
	now := time.Now().UTC().Truncate(24 * time.Hour)
	msgs := historyConv("g", n, now.AddDate(0, 0, -400), 48*time.Hour, 20, 195)
	src := positionalSource("g", msgs, 20, 195)
	ht := newConsentFixture(t, src)
	ht.plan(nil)

	widePlan := ht.e.Selection().Need(testSource, history.HistoryChat{ID: "g", Kind: "group", Source: testSource})
	st := history.HistoryState{
		Source: testSource, Connector: testSource, SourceID: "g",
		Mode: history.HistoryAnchorMode, State: history.HistoryRunning,
		Plan: &widePlan,
		Positions: &history.PositionState{
			Anchors: []history.PositionAnchor{
				{Pos: 20, Mine: true},
				{Pos: 195, Mine: true},
			},
			Probed: true,
		},
	}
	if err := seedHistory(t, ht.data, archiveID(testSource, "g"), st); err != nil {
		t.Fatal(err)
	}
	cut := ht.e.CutoffFor(30)
	oldMsg, recentMsg := msgs[20], msgs[195]
	cache := &historyAnchorsCache{
		Source: testSource,
		Since:  cut,
		Done:   true,
		Anchors: []history.HistoryAnchor{
			{Chat: "g", Position: "20", Mine: true, Message: &oldMsg},
			{Chat: "g", Position: "195", Mine: true, Message: &recentMsg},
		},
		Years: historyYears(ht.p.now, cut, time.UTC),
	}
	for i := range cache.Years {
		cache.Years[i].Done = true
		cache.Years[i].Hits = 1
		cache.Years[i].Periods = nil
	}
	saveAnchorJournalTestCache(t, ht.data, cache, 0)

	ht.selection(func(s *kb.Selection) {
		s.History[testSource] = kb.HistorySelection{BackDays: newInt(30)}
	})
	ht.run()

	got := ht.state("g")
	if got.Positions == nil {
		t.Fatalf("positions missing: %+v", got)
	}
	if len(got.Positions.Anchors) != 1 || got.Positions.Anchors[0].Pos != 195 {
		t.Fatalf("anchors = %+v, want only position 195", got.Positions.Anchors)
	}
	if !got.Positions.Anchors[0].At.Equal(recentMsg.At) {
		t.Fatalf("position 195 At = %v, want backfilled %v", got.Positions.Anchors[0].At, recentMsg.At)
	}
	for _, q := range src.queries {
		for _, raw := range []string{q.Around, q.Before, q.After} {
			if raw == "" {
				continue
			}
			p, err := strconv.ParseInt(raw, 10, 64)
			if err == nil && p <= 70 {
				t.Fatalf("expired history query issued after Days narrowing: %+v", q)
			}
		}
	}
}

func TestMediaConsentDuringTransfer(t *testing.T) {
	for _, phase := range []string{"before_fetch", "after_fetch", "stop", "narrow", "disable_after_first"} {
		t.Run(phase, func(t *testing.T) {
			msgs := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
			msgs[7].Type, msgs[7].Media = "IMAGE", []string{"first", "second", "third"}
			h := newConsentFixture(t, &consentSource{
				info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
				chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
				convs: map[string][]history.SourceMessage{"a": msgs},
			})
			h.plan(nil)
			// Reapprove the same listing through another archive handle. Its
			// generated time, rules, owner and this run's revision do not change.
			renew := func() {
				plan, found, err := kb.LoadHistoryPlan(h.data, testSource)
				if err != nil || !found {
					t.Fatal(err)
				}
				at := *plan.ApprovedAt()
				engine := kb.Engine{Store: h.store, ConsentSelection: func() *kb.Selection { return h.p.sel }}
				if _, _, err := engine.ApproveHistory(plan, at.Add(time.Minute)); err != nil || plan.ApprovedAt().Equal(at) {
					t.Fatal("renew", err)
				}
			}
			if phase == "before_fetch" {
				h.writeError = func(context.Context) error { renew(); return nil }
			}
			var refs []string
			h.src.media = func(ref string) (history.Media, error) {
				refs = append(refs, ref)
				if len(refs) == 2 {
					if stagingEntryCount(t, h.data) != 1 {
						t.Fatal("first image was not staged")
					}
					switch phase {
					case "after_fetch":
						renew()
					case "disable_after_first":
						h.cfg.Sources[0].Media = history.KBHistoryMediaOff
					case "stop":
						if err := h.e.WriteStop(history.KBHistoryStop{Source: testSource, Code: "stopped", At: h.p.now}); err != nil {
							t.Fatal(err)
						}
					case "narrow":
						h.selection(func(s *kb.Selection) {
							s.SetItem(kb.SelectionItem{Source: testSource, Kind: kb.ItemChat, ID: "a", Read: false})
						})
					}
				}
				return history.Media{Mime: "image/png", Data: []byte("png-" + ref)}, nil
			}
			h.run()
			want, staged := 2, 0
			if phase == "before_fetch" {
				want = 0
			}
			if phase == "stop" {
				staged = 1
			}
			if n := stagingEntryCount(t, h.data); len(refs) != want || n != staged {
				t.Fatalf("fetch %v staged %d, want %d and %d", refs, n, want, staged)
			}
			if phase == "disable_after_first" {
				if !slices.Equal(h.kept("a"), span(0, 7)) {
					t.Fatal("missing text")
				}
			} else if h.text("a") != "" {
				t.Fatal("unapproved page published")
			}
			if err := filepath.WalkDir(h.data, func(path string, e os.DirEntry, err error) error {
				if err == nil && !e.IsDir() && strings.EqualFold(filepath.Ext(path), ".png") {
					t.Error("unapproved image on disk")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRetentionAndOwnerReaction(t *testing.T) {
	msgs := historyConv("g", 20, recentStart(20, time.Hour), time.Hour)
	msgs[10].Reactions = []history.SourceReaction{{Mine: true, Key: "+"}}
	h := newConsentFixture(t, positionalSource("g", msgs, 10))
	h.plan(nil)
	plan := h.e.Selection().Need(testSource, h.src.chats[0])
	saved := history.HistoryState{Source: testSource, Connector: testSource, SourceID: "g", State: history.HistoryRunning, Mode: history.HistoryAnchorMode, Plan: &plan,
		Positions: &history.PositionState{Anchors: []history.PositionAnchor{{Pos: 10, At: msgs[10].At}, {Pos: 12, At: msgs[12].At}}, Probed: true}}
	if err := seedHistory(t, h.data, archiveID(testSource, "g"), saved); err != nil {
		t.Fatal(err)
	}
	h.selection(func(s *kb.Selection) {
		r := s.Messages.Rules[kb.RuleMentions]
		r.On = false
		s.Messages.Rules[kb.RuleMentions] = r
		s.History[testSource] = kb.HistorySelection{BackDays: newInt(30)}
	})
	cut := h.e.CutoffFor(30)
	cache := &historyAnchorsCache{Source: testSource, Since: cut, Done: true, Anchors: []history.HistoryAnchor{
		{Chat: "g", Position: "10", Mention: true, Message: &msgs[10]},
		{Chat: "g", Position: "12", Mention: true, Message: &msgs[12]},
	}, Years: historyYears(h.p.now, cut, time.UTC)}
	for i := range cache.Years {
		cache.Years[i].Done, cache.Years[i].Hits, cache.Years[i].Periods = true, 2, nil
	}
	saveAnchorJournalTestCache(t, h.data, cache, 0)
	h.run()
	st := h.state("g")
	if st.State != history.HistoryDone || st.Positions == nil || len(st.Positions.Anchors) != 1 || st.Positions.Anchors[0].Pos != 10 {
		t.Fatalf("owner reaction lost or mention retained: %+v", st.Positions)
	}
}

func TestExpiredActiveFallback(t *testing.T) {
	msgs := historyConv("g", 8, recentStart(8, time.Hour), time.Hour)
	h := newConsentFixture(t, positionalSource("g", msgs))
	h.plan(nil)
	plan := h.e.Selection().Need(testSource, h.src.chats[0])
	year := h.p.now.Year() - 2
	old := msgs[0]
	old.At = time.Date(year, 5, 1, 0, 0, 0, 0, time.UTC)
	saved := history.HistoryState{Source: testSource, Connector: testSource, SourceID: "g", State: history.HistoryRunning, Mode: history.HistoryAnchorMode, Plan: &plan,
		Positions: &history.PositionState{Year: year, Fallback: []int{year - 1}, Probed: true, WindowsDone: true},
		Filter:    &history.AnchorFilterState{Read: 1, Ring: []history.SourceMessage{old}}}
	if err := seedHistory(t, h.data, archiveID(testSource, "g"), saved); err != nil {
		t.Fatal(err)
	}
	h.selection(func(s *kb.Selection) { s.History[testSource] = kb.HistorySelection{BackDays: newInt(30)} })
	cut := h.e.CutoffFor(30)
	cache := &historyAnchorsCache{Source: testSource, Since: cut, Done: true, Years: historyYears(h.p.now, cut, time.UTC)}
	for i := range cache.Years {
		cache.Years[i].Done, cache.Years[i].Hits, cache.Years[i].Periods = true, 1, nil
	}
	saveAnchorJournalTestCache(t, h.data, cache, 0)
	h.run()
	st := h.state("g")
	if st.State != history.HistoryDone || st.Positions == nil || st.Positions.Year != 0 || len(st.Positions.Fallback) != 0 || st.Filter != nil || len(h.src.queries) != 0 {
		t.Fatalf("expired fallback retained: %+v queries %d", st, len(h.src.queries))
	}
}

func TestLiveExclusionWhileReading(t *testing.T) {
	h := newConsentFixture(t, &consentSource{
		info:  history.ArchiveSource{ID: testSource, History: true},
		chats: []history.HistoryChat{{ID: "a", Kind: "dm"}, {ID: "b", Kind: "dm"}},
		convs: map[string][]history.SourceMessage{
			"a": historyConv("a", 6, recentStart(6, time.Hour), time.Hour),
			"b": historyConv("b", 6, recentStart(6, time.Hour), time.Hour),
		},
	})
	h.plan(nil)
	var excluded string
	h.src.hook = func(i int, q history.HistoryQuery) (history.HistoryPage, error, bool) {
		if i == 1 {
			excluded = q.Chat
			h.selection(func(s *kb.Selection) {
				s.SetItem(kb.SelectionItem{Source: testSource, Kind: kb.ItemChat, ID: excluded, Read: false})
			})
		}
		return history.HistoryPage{}, nil, false
	}
	h.run()
	if excluded == "" || h.text(excluded) != "" || len(h.notices) > 0 || len(h.src.queries) != 2 {
		t.Fatal("unexpected publication, notice or repeat", excluded, h.notices, h.src.queries)
	}
	if other := h.src.queries[1].Chat; other == excluded || !slices.Equal(h.kept(other), span(0, 5)) {
		t.Fatal("remaining chat did not complete", other)
	}
}

// The page itself may be returning while the owner turns off images. It
// can already have a staged image from an earlier interrupted transfer.
func TestDisableBeforePublicationPurgesPreviousAttempt(t *testing.T) {
	msgs := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
	msgs[7].Type, msgs[7].Media = "IMAGE", []string{"old"}
	h := newConsentFixture(t, &consentSource{
		info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
		chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
		convs: map[string][]history.SourceMessage{"a": msgs},
		media: func(string) (history.Media, error) { t.Fatal("unexpected fetch"); return history.Media{}, nil },
	})
	h.plan(nil)
	if err := h.stage("a", "old", history.Media{Mime: "image/png", Data: []byte("png")}); err != nil {
		t.Fatal(err)
	}
	h.src.hook = func(i int, _ history.HistoryQuery) (history.HistoryPage, error, bool) {
		if i == 1 {
			h.cfg.Sources[0].Media = history.KBHistoryMediaOff
		}
		return history.HistoryPage{}, nil, false
	}
	h.run()
	if n := stagingEntryCount(t, h.data); n != 0 || len(h.kept("a")) != 8 || h.state("a").State != history.HistoryDone {
		t.Fatalf("staged=%d pages=%d kept=%v", n, len(h.src.queries), h.kept("a"))
	}
}

type narrowingSearch struct {
	*consentFixture
	chat   string
	during func()
}

func (h narrowingSearch) HistoryAnchors(ctx context.Context, source string, q history.HistoryAnchorsQuery) (history.HistoryAnchors, error) {
	hits, err := h.consentFixture.HistoryAnchors(ctx, source, q)
	if q.Chat == h.chat && len(hits.Anchors) > 0 {
		h.during()
	}
	return hits, err
}

func TestSourceSearchRequiresCurrentListing(t *testing.T) {
	for _, at := range []string{"openIndex", "anchors", "return", "stageHits", "saveIndex"} {
		t.Run(at, func(t *testing.T) {
			src := positionalSource("g", historyConv("g", 10, recentStart(10, time.Hour), time.Hour, 5), 5)
			src.chats = append(src.chats, history.HistoryChat{ID: "d", Kind: "dm"})
			src.convs["d"] = historyConv("d", 3, recentStart(3, time.Hour), time.Hour)
			h := newConsentFixture(t, src)
			h.plan(nil)
			var changed bool
			var nextOp engineOp
			narrow := func() {
				changed = true
				h.selection(func(s *kb.Selection) {
					s.SetItem(kb.SelectionItem{Source: testSource, Kind: kb.ItemChat, ID: "g", Read: false})
				})
			}
			h.driver.host = narrowingSearch{consentFixture: h, during: func() {
				if at == "anchors" && changed {
					t.Fatal("connector received a search after exclusion")
				}
				if at == "return" && !changed {
					narrow()
				}
			}}
			slot := &consentProgram{pairProgram: runProgram(t), now: &h.p.now}
			slot.before = func(op engineOp) {
				if changed {
					if nextOp.Op == "" {
						nextOp = op
					}
					return
				}
				if op.Op == at {
					var req struct{ Search string }
					if at != "saveIndex" || json.Unmarshal(op.Args, &req) == nil && req.Search != "" {
						narrow()
					}
				}
			}
			run := func() error {
				r := session{ctx: t.Context(), ctl: h.driver, slot: slot, assets: h.e, now: h.now}
				return r.run()
			}
			err := run()
			if !changed || nextOp.Op != "done" || len(nextOp.Args) != 0 || !errors.Is(err, history.ErrHistoryReadChanged) {
				t.Errorf("expected immediate cancellation at %s, changed=%t next=%q err=%v", at, changed, nextOp.Op, err)
			}
			cache, err := loadHistoryAnchors(h.data, testSource)
			if err != nil || slices.Contains(cache.chatOrder, "g") {
				t.Fatalf("stale result reached the journal: %v %v", cache.chatOrder, err)
			}
			if _, stop := h.e.ReadStop(); stop || readStatus(h.data)[testSource].State == "stopped" || len(h.notices) != 0 || h.driver.busy(h.data) {
				t.Fatal("stale search left a stop, notice or lease", stop, h.notices)
			}
			// Reuse the process to ensure the canceled exchange released the round.
			slot.before = nil
			h.driver.host = h
			if err := run(); err != nil || h.text("g") != "" || !h.state("d").Finished() {
				t.Fatal("next wake failed to use the narrowed listing", err)
			}
		})
	}
}

func TestRetryCommitClearsOnlyItsStagedImages(t *testing.T) {
	for _, at := range []string{"exclude", "shorten", "widen", "text", "stop"} {
		t.Run(at, func(t *testing.T) {
			msgs := historyConv("a", 8, recentStart(8, time.Hour), time.Hour)
			msgs[7].Type, msgs[7].Media = "IMAGE", []string{"first", "second"}
			h := newConsentFixture(t, &consentSource{
				info:  history.ArchiveSource{ID: testSource, History: true, Media: true},
				chats: []history.HistoryChat{{ID: "a", Kind: "dm"}},
				convs: map[string][]history.SourceMessage{"a": msgs},
			})
			if at == "widen" {
				h.p.sel.History[testSource] = kb.HistorySelection{BackDays: newInt(3)}
			}
			h.plan(nil)
			img := history.Media{Mime: "image/png", Data: []byte("png")}
			var fetched []string
			h.src.media = func(ref string) (history.Media, error) {
				fetched = append(fetched, ref)
				if len(fetched) == 2 {
					return history.Media{}, connectorFailure("MAIN_QUEUE_TIMEOUT", false)
				}
				return img, nil
			}
			h.run()
			if st, ok := h.e.ReadStop(); !ok || st.Code != "call_timeout" || stagingEntryCount(t, h.data) != 1 || h.text("a") != "" {
				t.Fatal("timeout did not retain just the first image", st, fetched)
			}
			if err := h.e.RemoveStop(); err != nil {
				t.Fatal(err)
			}
			staged := h.imagePath("a", "first")
			if _, err := os.Stat(staged); err != nil {
				t.Fatal("missing original staged file", err)
			}
			if err := h.stage("other", "first", img); err != nil {
				t.Fatal(err)
			}
			if at == "text" {
				h.cfg.Sources[0].Media = history.KBHistoryMediaOff
			}
			slot := &consentProgram{pairProgram: runProgram(t), now: &h.p.now}
			entered := false
			slot.before = func(op engineOp) {
				var q publication
				if entered || op.Op != "commit" || json.Unmarshal(op.Args, &q) != nil || len(q.Rows) == 0 {
					return
				}
				entered = true
				switch at {
				case "exclude":
					h.selection(func(s *kb.Selection) {
						s.SetItem(kb.SelectionItem{Source: testSource, Kind: kb.ItemChat, ID: "a", Read: false})
					})
				case "widen":
					h.selection(func(s *kb.Selection) { delete(s.History, testSource) })
				case "shorten":
					h.selection(func(s *kb.Selection) {
						s.History[testSource] = kb.HistorySelection{BackDays: newInt(3)}
					})
				case "text":
					if q.Media {
						t.Fatal("expected text-only commit")
					}
				case "stop":
					if err := h.e.WriteStop(history.KBHistoryStop{At: h.p.now, Code: "stopped"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			r := session{ctx: t.Context(), ctl: h.driver, slot: slot, assets: h.e, now: h.now}
			err := r.run()
			if !entered || err != nil && !errors.Is(err, history.ErrHistoryNotApproved) {
				t.Fatal("retry commit", entered, err)
			}
			want := 1
			if at == "stop" {
				want++
			}
			if n := stagingEntryCount(t, h.data); n != want {
				t.Fatalf("staged entries after retry = %d, want %d, fetches %v", n, want, fetched)
			}
			if _, err := os.Stat(staged); at == "stop" && err != nil || at != "stop" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("wrong image retained", err)
			}
			if at == "exclude" || at == "stop" || at == "widen" {
				if h.text("a") != "" || len(fetched) != 2 {
					t.Fatal("published or fetched after denial", fetched)
				}
			} else if !slices.Equal(h.kept("a"), span(0, 7)) || at == "text" && len(fetched) != 2 {
				t.Fatal("missing text or unexpected fetch", h.kept("a"), fetched)
			}
		})
	}
}

func TestSharedRevisionDoesNotRefreshAnotherSourceListing(t *testing.T) {
	first := &pairFeed{chats: []*pairChat{{id: "g", kind: "group"}}, searches: true}
	second := &pairFeed{chats: []*pairChat{{id: "h", kind: "group"}}, searches: true}
	p := newPairFeeds(t, t.TempDir(), 2, 2, first, second)
	store, err := kb.NewStore(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.CloseArchive()
	a := (&kb.Engine{Store: store, ConsentSelection: func() *kb.Selection { return p.sel }}).HistoryAssets(func(context.Context, string, bool) bool { return true })
	r := session{ctx: t.Context(), ctl: &controls{host: p.h}, slot: runProgram(t), assets: a, now: p.h.now}
	defer r.close()
	if err := r.open(); err != nil || len(r.order) != 2 {
		t.Fatal("open", err, r.order)
	}
	one, two := r.sources[r.order[0]], r.sources[r.order[1]]
	unlock := store.ChangeHistoryConsent()
	for _, f := range p.h.feeds {
		p.sel.SetItem(kb.SelectionItem{Source: f.name, Kind: kb.ItemChat, ID: f.chats[0].id, Read: false})
	}
	unlock()
	if err := r.current(one); err != nil {
		t.Fatal("first source did not accept the narrower selection", err)
	}
	raw, _ := json.Marshal(indexSlice{Source: two.ref})
	if out, err := r.answer(engineOp{Op: "summary", Args: raw}); out != nil || !errors.Is(err, history.ErrHistoryReadChanged) {
		t.Fatal("second source used its old listing", out, err)
	}
}

func TestScopedSearchRechecksChatOnReturn(t *testing.T) {
	for _, excluded := range []string{"g", "other"} {
		t.Run(excluded, func(t *testing.T) {
			src := positionalSource("g", historyConv("g", 10, recentStart(10, time.Hour), time.Hour, 5), 5)
			src.chats = append(src.chats, history.HistoryChat{ID: "other", Kind: "group"})
			delete(src.convs, "g") // An unreadable page triggers the scoped lookup.
			h := newConsentFixture(t, src)
			h.plan(nil)
			var changed bool
			h.driver.host = narrowingSearch{h, "g", func() {
				changed = true
				h.selection(func(s *kb.Selection) {
					s.SetItem(kb.SelectionItem{Source: testSource, Kind: kb.ItemChat, ID: excluded, Read: false})
				})
			}}
			slot := &consentProgram{pairProgram: runProgram(t), now: &h.p.now}
			r := session{ctx: t.Context(), ctl: h.driver, slot: slot, assets: h.e, now: h.now}
			var next string
			slot.before = func(op engineOp) {
				if changed && next == "" {
					next = r.req.Kind
					if excluded == "g" && (next != "cancel" || r.req.Result != nil || op.Op != "done" || len(op.Args) != 0) {
						t.Errorf("excluded chat returned search results to plugin: %s, next op %s", next, op.Op)
					}
				}
			}
			err := r.run()
			if excluded == "g" {
				if next != "cancel" || !consentError(err) || h.text("g") != "" || len(h.notices) != 0 {
					t.Fatal("expected quiet cancellation", next, err, h.notices)
				}
			} else if next != "reply" || !slices.Equal(h.kept("g"), []int{5}) {
				t.Fatal("unrelated exclusion blocked scoped lookup", next, err, h.kept("g"))
			}
		})
	}
}

type renderingPlan struct {
	*consentFixture
	during func()
}

// Plan formatting asks for the time zone after it has read the selection.
func (h renderingPlan) Location(context.Context) *time.Location {
	h.during()
	return time.UTC
}

func TestHandoffUsesDisplayedRevision(t *testing.T) {
	for _, change := range []bool{true, false} {
		t.Run(fmt.Sprintf("restore=%t", change), func(t *testing.T) {
			src := &consentSource{info: history.ArchiveSource{ID: testSource, History: true},
				chats: []history.HistoryChat{{ID: "g", Kind: "group", Name: "hidden group"}, {ID: "d", Kind: "dm"}}}
			h := newConsentFixture(t, src)
			h.p.sel.Messages.Rules[kb.RuleMentions] = kb.MessageRule{}
			setMine := func(on bool) {
				h.selection(func(s *kb.Selection) { s.Messages.Rules[kb.RuleMine] = kb.MessageRule{On: on} })
			}
			setMine(true)
			p, _, err := h.e.LoadPlan(testSource)
			if err != nil {
				t.Fatal(err)
			}
			if err = p.Regenerate(src.chats, h.p.now); err != nil {
				t.Fatal(err)
			}
			if _, err = p.Approve(h.p.now); err != nil {
				t.Fatal(err)
			}
			setMine(false)
			rendered := false
			h.driver.host = renderingPlan{h, func() {
				rendered = true
				if change {
					setMine(true)
				}
			}}
			slot := runProgram(t)
			call := func(name string, seq int) string {
				t.Helper()
				text, err := h.driver.Call(reviewContext(t.Context(), name, seq), slot, "kb_history_"+name, json.RawMessage(`{"source":"chat"}`))
				if err != nil {
					t.Fatal(err)
				}
				return text
			}
			path := filepath.Join(historyDir(h.data), "plan-"+testSource+".json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			plan := call("plan", 1)
			_, hidden, ok := strings.Cut(plan, i18n.T("en", "assistant-kb_history.group_none", i18n.Args{"count": 1, "messages": 0}))
			if !rendered || !ok || !strings.Contains(hidden, "hidden group") {
				t.Fatal("plan did not show the narrowed scope", plan)
			}
			answer := call("resume", 2)
			saved, found, err := h.e.LoadPlan(testSource)
			if err != nil || !found || saved.ApprovedAt() == nil || !saved.ApprovedAt().Equal(h.p.now) {
				t.Fatal("lost prior approval", err)
			}
			if !change {
				setMine(true)
			}
			w, recorded, err := saved.Check()
			if change {
				if answer != i18n.T("en", "assistant-kb_history.step_review") || recorded || err != nil {
					t.Fatal("confirmed a scope that was not displayed", answer, recorded, err)
				}
				if after, err := os.ReadFile(path); err != nil || !slices.Equal(before, after) {
					t.Fatal("stale confirmation changed the saved approval", err)
				}
			} else if answer != i18n.T("en", "assistant-kb_history.step_confirmed") || !recorded || !w.Changed || err != nil {
				t.Fatal("single confirmation did not bind just the displayed scope", answer, w, recorded, err)
			}
		})
	}
}

func TestFirstPositionChunkDenialClearsStagedImage(t *testing.T) {
	// One new owner message on the page pushes the checkpoint over a chunk boundary.
	const chunkSize = 8192
	msgs := historyConv("g", chunkSize+1, recentStart(chunkSize+1, time.Second), time.Second, chunkSize-1, chunkSize)
	msgs[chunkSize].Type, msgs[chunkSize].Media = "IMAGE", []string{"first", "second"}
	src := positionalSource("g", msgs, chunkSize-1)
	src.info.Media = true
	var fetched []string
	src.media = func(ref string) (history.Media, error) {
		fetched = append(fetched, ref)
		if ref == "second" {
			return history.Media{}, connectorFailure("MAIN_QUEUE_TIMEOUT", false)
		}
		return history.Media{Mime: "image/png", Data: []byte("png")}, nil
	}
	h := newConsentFixture(t, src)
	h.plan(nil)
	need := h.e.Selection().Need(testSource, src.chats[0])
	ps := &history.PositionState{Probed: true}
	for i := range chunkSize {
		ps.Anchors = append(ps.Anchors, history.PositionAnchor{Pos: int64(i), At: msgs[i].At, Mine: true})
	}
	saved := history.HistoryState{Source: testSource, Connector: testSource, SourceID: "g", State: history.HistoryRunning,
		Mode: history.HistoryAnchorMode, Plan: &need, Positions: ps}
	if err := h.store.PutHistoryState(archiveID(testSource, "g"), saved); err != nil {
		t.Fatal(err)
	}
	h.run()
	if stop, ok := h.e.ReadStop(); !ok || stop.Code != "call_timeout" || stagingEntryCount(t, h.data) != 1 || h.text("g") != "" {
		t.Fatal("first image was not staged before timeout", stop, fetched, len(src.queries))
	}
	if err := h.e.RemoveStop(); err != nil {
		t.Fatal(err)
	}
	entered := false
	slot := &consentProgram{pairProgram: runProgram(t), now: &h.p.now}
	slot.before = func(op engineOp) {
		var q publication
		if entered || op.Op != "commit" || unpack(op.Args, &q) != nil || q.Page == "" {
			return
		}
		if !q.More || q.Offset != 0 || q.Next.Positions == nil || len(q.Next.Positions.Anchors) != chunkSize || len(q.Rows) != 0 || stagingEntryCount(t, h.data) != 1 {
			t.Fatal("expected a first position chunk without rows over a staged image")
		}
		entered = true
		h.selection(func(s *kb.Selection) {
			s.SetItem(kb.SelectionItem{Source: testSource, Kind: kb.ItemChat, ID: "g", Read: false})
		})
	}
	r := session{ctx: t.Context(), ctl: h.driver, slot: slot, assets: h.e, now: h.now}
	err := r.run()
	if !entered || err != nil && !consentError(err) || !slices.Equal(fetched, []string{"first", "second"}) || h.text("g") != "" {
		t.Fatal("expected denial before further publication or download", entered, err, fetched)
	}
	if n := stagingEntryCount(t, h.data); n != 0 {
		t.Fatalf("first position chunk left %d staged images", n)
	}
}
