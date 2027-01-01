package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestHistoryOrdinaryResumeKeepsPendingRequeue(t *testing.T) {
	p, h := directHistory(t, 60, "a")
	h.hook = func(n int, _ history.HistoryQuery, v *history.HistoryPage) error {
		if n == 2 {
			*v = history.HistoryPage{Deferred: true, DeferredReason: "local_gap"}
		}
		return nil
	}
	ctl, run := New(h)
	slot := runProgram(t)
	if err := run(t.Context(), slot, nil); err != nil || p.state(t, "a").State != history.HistoryDeferred {
		t.Fatal(err)
	}
	changeStatus(t, p.dir, func(st *lineStatus) { st.RequeueDeferred = true })
	if _, err := ctl.Call(t.Context(), slot, "kb_history_resume", json.RawMessage(`{"source":"source0"}`)); err != nil {
		t.Fatal(err)
	}
	if !readStatus(p.dir)["source0"].RequeueDeferred {
		t.Fatal("dropped pending requeue")
	}
}

type planEvents struct {
	*pairSource
	notices []string
}

func (e *planEvents) Notify(_ context.Context, title, body string) {
	e.notices = append(e.notices, title+" "+body)
}
func TestHistoryWidenedSelectionRevokesTheApproval(t *testing.T) {
	c := &pairChat{id: "g", kind: "group"}
	for i := range 300 {
		c.rows = append(c.rows, pairRow{pos: int64(i), mine: i == 250, at: time.Now().UTC().Add(time.Duration(i-301) * time.Hour)})
	}
	p := newPairFeeds(t, t.TempDir(), 50, 0, &pairFeed{chats: []*pairChat{c}})
	h := &planEvents{pairSource: p.h}
	h.hook = func(i int, _ history.HistoryQuery, _ *history.HistoryPage) error {
		if i == 2 {
			rule := p.sel.Messages.Rules[kb.RuleGroup]
			rule.On = true
			p.sel.Messages.Rules[kb.RuleGroup] = rule
		}
		return nil
	}
	ctl := &controls{host: h, instance: "widen"}
	slot := runProgram(t)
	_, err := p.observe(t, ctl, nil)
	if err != nil && !errors.Is(err, history.ErrHistoryNotApproved) && !errors.Is(err, history.ErrHistoryReadChanged) {
		t.Fatal(err)
	}
	check := func() {
		jobs := ctl.JobSnapshots(t.Context(), slot)
		if len(jobs) != 1 || jobs[0].State != "waiting_confirmation" {
			t.Fatal(jobs)
		}
	}
	check()
	changeStatus(t, p.dir, func(st *lineStatus) { st.State = "idle" })
	check()
	plan, _, err := h.assets.LoadPlan("source0")
	if err != nil || plan.ApprovedAt() != nil || h.pages != 2 || len(h.notices) != 1 || !strings.Contains(h.notices[0], i18n.T("en", "assistant-kb_history.plan_changed_title")) {
		t.Fatal("withdrawal", err, plan.ApprovedAt(), h.pages, h.notices)
	}
	if err := ctl.dispatch(t.Context(), slot, nil); err != nil || h.pages != 2 || len(h.notices) != 1 {
		t.Fatal(err, h.pages, h.notices)
	}
	h.hook = nil
	if _, err := plan.Approve(p.now); err != nil {
		t.Fatal(err)
	}
	if ok, err := h.assets.Handoff(t.Context(), "source0", "owner", false, plan.ApprovedAt(), h.assets.HistoryRevision()); err != nil || !ok {
		t.Fatal(err)
	}
	p.accelerate(t)
	p.kept(t, "g", pairSpan(0, 299))
}

func TestHistoryDualTrackRemoteHoldWakesOnRequeueDeferred(t *testing.T) {
	for _, state := range []string{"quiet", "resting"} {
		t.Run(state, func(t *testing.T) {
			a, b := &pairChat{id: "a", kind: "dm"}, &pairChat{id: "b", kind: "dm"}
			g := &pairChat{id: "g", kind: "group"}
			for _, c := range []*pairChat{a, b, g} {
				n := 10
				if c == g {
					n = 11
				}
				for i := range n {
					at := time.Now().UTC().Truncate(time.Second).Add(time.Duration(i-n-1) * time.Minute)
					c.rows = append(c.rows, pairRow{pos: int64(i), at: at, mention: c == g && i == 5})
					if c == g && i == 5 {
						c.hits = []pairHit{{pos: 5, at: at, mention: true}}
					}
				}
			}
			p := newPairFeeds(t, t.TempDir(), 50, 50, &pairFeed{chats: []*pairChat{a, b, g}, searches: true})
			p.horizon(t, 3)
			h := &continuityFeed{pairSource: p.h, fill: "local"}
			cfg := &h.config.Sources[0]
			cfg.Profile = "careful"
			cfg.QuietPeriodsPerDay = &history.KBRange{}
			start := p.now
			until := start.Add(30 * time.Minute)
			for _, id := range []string{"a", "b"} {
				need := h.assets.Selection().Need("source0", history.HistoryChat{ID: id, Kind: "dm"})
				st := history.HistoryState{Source: "source0", SourceID: history.HistoryChatID(id), Connector: "source0", Plan: &need, Mode: history.HistoryFull}
				if id == "a" {
					st.State = history.HistoryRunning
					st.Retries = 4
					st.Stalls = 4
					st.RetryAt = start.Add(time.Hour)
				} else {
					st.State = history.HistoryDeferred
					st.DeferredReason = "local_gap"
					st.DeferredFill = "local"
				}
				if err := seedHistory(t, p.dir, "source0-"+id, st); err != nil {
					t.Fatal(err)
				}
			}
			cut := h.assets.CutoffFor(3)
			cache := &historyAnchorsCache{Source: "source0", Since: cut, Years: []historyAnchorYear{{Year: start.Year(), Since: cut, Until: start, Periods: []historyAnchorPeriod{{Since: cut, Until: start}}}}}
			if err := saveHistoryAnchors(p.dir, "source0", cache, start); err != nil {
				t.Fatal(err)
			}
			statuses := map[string]any{"source0": map[string]any{"state": state, "until": until, "history_fill": "local", "pace": historyPaceState{NotBefore: until, Waiting: state, Mult: 1, BatchLeft: 50}}}
			if err := writeJSONFile(historyDir(p.dir)+"/status.json", statuses); err != nil {
				t.Fatal(err)
			}
			var bRead, search time.Time
			h.hook = func(_ int, q history.HistoryQuery, _ *history.HistoryPage) error {
				if q.Chat == "b" && bRead.IsZero() {
					bRead = p.now
				}
				return nil
			}
			h.refuse = func(q history.HistoryAnchorsQuery) error {
				if search.IsZero() {
					search = p.now
				}
				return nil
			}
			ctl := &controls{host: h, instance: "requeue"}
			called := false
			_, err := p.observe(t, ctl, func(r *session, op engineOp, _ any) bool {
				if op.Op == "wait" && !called && p.now.Sub(start) >= 30*time.Second {
					called = true
					out, err := ctl.Call(t.Context(), r.slot, "kb_history_resume", json.RawMessage(`{"source":"source0","requeue_deferred":true}`))
					if err != nil || !readStatus(p.dir)["source0"].RequeueDeferred {
						t.Fatal(out, err)
					}
				}
				return false
			})
			t.Log("requeue", called, "local", bRead.Sub(start), "search", search.Sub(start))
			if err != nil || !called || bRead.IsZero() || bRead.Sub(start) >= 5*time.Minute || search.Before(until) || readStatus(p.dir)["source0"].RequeueDeferred {
				t.Fatal(err, h.logs)
			}
			p.done(t, "a", "b", "g")
		})
	}
}

func TestHistoryPaceStatusIndependentRecovery(t *testing.T) {
	for _, first := range []string{"remote", "local"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			p, h := directHistory(t, 114, "a")
			h.limit = 1
			cfg := &h.config.Sources[0]
			cfg.PageLimit = 1
			cfg.BatchCalls = &history.KBRange{500, 500}
			cfg.IntervalSeconds = nil
			host := &continuityFeed{pairSource: p.h, fill: "remote"}
			ctl := &controls{host: host, instance: "pace"}
			slot := runProgram(t)
			order := []string{"remote", "local", "remote", "local"}
			latest := "6000"
			if first == "local" {
				order[2], order[3] = "local", "remote"
				latest = "3000"
			}
			for range 10 {
				order = append(order, "local")
			}
			for range 100 {
				order = append(order, "remote")
			}
			check := func(remote, local, last string) {
				t.Helper()
				st := readStatus(p.dir)["source0"]
				out, err := ctl.Call(t.Context(), slot, "kb_history_status", nil)
				if err != nil || st.LastSlow == nil || st.LastSlow.Args["ms"] != last {
					t.Fatal(h.pages, st.LastSlow, err, out)
				}
				for _, track := range []struct {
					label, mult, ms string
					event           *statusEvent
				}{
					{"Remote", remote, "3000", st.RemoteLastSlow}, {"Local", local, "6000", st.LocalLastSlow},
				} {
					prefix := track.label + " reads — Current interval ×" + track.mult + ". "
					want := prefix + "No slow request recorded."
					if track.event != nil {
						want = prefix + "Last slow request at " + track.event.At.In(pairZone).Format("2006-01-02 15:04") + " (history, " + track.ms + " ms)."
					}
					if !strings.Contains(out, want) {
						t.Fatal(h.pages, want, out)
					}
				}
				if h.pages >= 4 && (st.LocalLastSlow == nil || st.RemoteLastSlow == nil) {
					t.Fatal("lost slow request", st)
				}
			}
			h.hook = func(i int, q history.HistoryQuery, pg *history.HistoryPage) error {
				pg.LocalOnly = order[i-1] == "local"
				if i < len(order) {
					pg.Fill = order[i]
				}
				took := time.Millisecond
				if i == 3 || i == 4 {
					took = 3 * time.Second
					if order[i-1] == "local" {
						took *= 2
					}
				}
				p.now = p.now.Add(took)
				return nil
			}
			_, err := p.observe(t, ctl, func(_ *session, op engineOp, _ any) bool {
				if op.Op == "commit" {
					var req publication
					if unpack(op.Args, &req) != nil || len(req.Rows) == 0 {
						return false
					}
					switch h.pages {
					case 3:
						if first == "remote" {
							check("2", "1", "3000")
						} else {
							check("1", "2", "6000")
						}
					case 4:
						check("2", "2", latest)
						return true
					}
				}
				return false
			})
			if err != nil || h.pages != 4 {
				t.Fatal(h.pages, err)
			}
			p.open(t)
			host.fill = "local"
			_, err = p.observe(t, ctl, func(_ *session, op engineOp, _ any) bool {
				if op.Op == "commit" {
					var req publication
					if unpack(op.Args, &req) != nil || len(req.Rows) == 0 {
						return false
					}
					switch h.pages {
					case 14:
						check("2", "1", latest)
					case 39:
						check("1.6", "1", latest)
					case 114:
						check("1", "1", latest)
					}
				}
				return false
			})
			if err != nil || h.pages != 114 {
				t.Fatal(h.pages, err)
			}
		})
	}
}

func TestLocalSlowReasonText(t *testing.T) {
	for _, seconds := range []int{6, 16} {
		p, h := directHistory(t, 45, "a")
		cfg := &h.config.Sources[0]
		cfg.Profile = "careful"
		cfg.PageLimit = 15
		h.limit = 15
		h.hook = func(_ int, _ history.HistoryQuery, _ *history.HistoryPage) error {
			p.now = p.now.Add(time.Duration(seconds) * time.Second)
			return nil
		}
		if _, err := p.observe(t, &controls{host: h, instance: "local"}, nil); err != nil {
			t.Fatal(err)
		}
		st := readStatus(p.dir)["source0"]
		if st.State != "done" || st.LastSlow == nil || st.LastSlow.Args["seconds"] == "" || st.LastSlow.Args["minutes"] != "" {
			t.Fatal(st.LastSlow, st.State)
		}
		want := "slow_repeated"
		if seconds == 16 {
			want = "very_slow"
		}
		for _, lang := range []i18n.Lang{"en", "zh-Hans", "ja"} {
			txt := historyReasonText(lang, st.LastSlow.historyReason)
			if st.LastSlow.Code != want || strings.Contains(txt, "{") || strings.Contains(txt, "0 minutes") || txt == "" {
				t.Fatal(lang, txt, st.LastSlow)
			}
		}
	}
}

func TestResumeBackoffThroughTool(t *testing.T) {
	p, h := directHistory(t, 10, "a")
	ctl, _ := New(h)
	slot := runProgram(t)
	until := p.now.Add(time.Hour)
	changeStatus(t, p.dir, func(st *lineStatus) {
		st.State, st.Until = "resting", until
		st.Pace = &historyPaceState{Mult: 10, Waiting: "resting", NotBefore: until, BatchLeft: 40}
		st.LocalPace = &historyPaceState{Mult: 8, Waiting: "resting", NotBefore: until, BatchLeft: 40}
	})
	resume := func(extra string) lineStatus {
		out, err := ctl.Call(t.Context(), slot, "kb_history_resume", json.RawMessage(`{"source":"source0"`+extra+`}`))
		if err != nil || !strings.Contains(out, "source0") {
			t.Fatal(out, err)
		}
		return readStatus(p.dir)["source0"]
	}
	for _, extra := range []string{"", `,"slow":null`, `,"slow":false,"reset_backoff":false`, `,"slow":false,"reset":false`} {
		st := resume(extra)
		if st.BackoffResetVersion != 0 || st.Pace.Mult != 10 || !st.Pace.NotBefore.Equal(until) || st.State != "resting" || !st.Until.Equal(until) {
			t.Fatal(extra, st)
		}
	}
	st := resume(`,"reset_backoff":true`)
	if st.BackoffResetVersion != 1 || st.State != "idle" || !st.Until.IsZero() {
		t.Fatal(st)
	}
	for _, pace := range []*historyPaceState{st.Pace, st.LocalPace} {
		if pace.Mult != 1 || !pace.NotBefore.IsZero() || pace.Waiting != "" {
			t.Fatal(pace)
		}
	}
	changeStatus(t, p.dir, func(st *lineStatus) {
		st.Pace = &historyPaceState{Mult: 10, Waiting: "resting", NotBefore: until, BatchLeft: 40}
	})
	st = resume(`,"slow":true,"reset_backoff":true`)
	if st.BackoffResetVersion != 1 || !st.SlowPending || st.Pace.Mult != 10 {
		t.Fatal(st)
	}
}

type slowCheck struct {
	assistantwire.KBHistoryAssets
	p       *pair
	delayed bool
}

func (a *slowCheck) Authorize(ctx context.Context, q history.KBHistoryRead) (time.Time, error) {
	if a.p.h.pages == 1 && !a.delayed {
		a.p.now = a.p.now.Add(3 * time.Second)
		a.delayed = true
	}
	return a.KBHistoryAssets.Authorize(ctx, q)
}

func TestSlowAuthorizationCountsForPacing(t *testing.T) {
	p, _ := directHistory(t, 10, "a")
	p.h.config.Sources[0].IntervalSeconds = nil
	a := &slowCheck{KBHistoryAssets: p.h.assets, p: p}
	p.h.assets = a
	p.accelerate(t)
	st := readStatus(p.dir)["source0"]
	if !a.delayed || p.h.pages != 1 || st.Pace == nil || st.Pace.Mult != 2 || st.LastSlow == nil || st.LastSlow.Args["ms"] != "3000" {
		t.Fatal(a.delayed, p.h.pages, st)
	}
}
