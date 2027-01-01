package historyadapt

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestHistoryPaceStatusMissingTracks(t *testing.T) {
	dir := t.TempDir()
	c := &controls{host: statusHost{lang: i18n.En, data: dir}}
	status := func() string {
		out, err := c.Call(t.Context(), &importNoticeHost{program: errVersion}, "kb_history_status", nil)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	set := func(st lineStatus) {
		if err := writeJSONFile(filepath.Join(historyDir(dir), "status.json"), map[string]lineStatus{"chat": st}); err != nil {
			t.Fatal(err)
		}
	}
	if got := status(); strings.Contains(got, "interval") || strings.Contains(got, "slow request") {
		t.Fatal(got)
	}
	event := &statusEvent{At: time.Now(), historyReason: newReason("very_slow_list", "method", "history_chats", "ms", "6500", "limit", "5000")}
	set(lineStatus{Pace: &historyPaceState{Mult: 1}, LastSlow: event})
	if got := status(); !strings.Contains(got, "6500") || !strings.Contains(got, "Current interval ×1. No slow request") || strings.Contains(got, "Local reads") {
		t.Fatal(got)
	}
	set(lineStatus{LastSlow: event, RemoteLastSlow: event, LocalPace: &historyPaceState{}})
	if got := status(); strings.Count(got, i18n.T("en", "assistant-kb_history.status_interval_unknown")) != 2 || !strings.Contains(got, "history_chats, 6500 ms") || strings.Count(got, "No slow request") != 1 || strings.Contains(got, "×0") {
		t.Fatal(got)
	}
}

func TestBlockSurvivesStatusFailureAndResets(t *testing.T) {
	p, h := directHistory(t, 3, "a")
	ctl := &controls{host: h, instance: "first"}
	slot := runProgram(t)
	path := filepath.Join(historyDir(p.dir), "status.json")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	block := func(code string) {
		why := newReason(code)
		if ctl.recordBlock(p.dir, "source0", why, p.now, h.Logf) {
			ctl.stopped(t.Context(), "source0", why)
		}
	}
	block("plan_save_failed")
	block("plan_save_failed")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	block("plan_save_failed")
	if st := readStatus(p.dir)["source0"]; h.notices != 1 || st.LastStop == nil || st.LastStop.Code != "plan_save_failed" {
		t.Fatal("recovery", st, h.notices)
	}
	if err := ctl.dispatch(t.Context(), slot, nil); err != nil {
		t.Fatal(err)
	}
	block("plan_save_failed")
	if h.notices != 2 {
		t.Fatal("run did not reset", h.notices)
	}
	block("plan_unreadable")
	if _, err := ctl.Call(t.Context(), slot, "kb_history_resume", []byte(`{"source":"source0"}`)); err != nil {
		t.Fatal(err)
	}
	if st := readStatus(p.dir)["source0"]; st.State != "idle" {
		t.Fatal(st)
	}
	block("plan_unreadable")
	if h.notices != 4 {
		t.Fatal("resume did not reset", h.notices)
	}
}

type blockObserver struct {
	*resumeFeed
	t    *testing.T
	sent atomic.Int32
}

func (h *blockObserver) Notify(_ context.Context, title, body string) {
	st := readStatus(h.assets.DataDir())["source0"]
	if st.State != "not_approved" || st.LastStop == nil || !strings.Contains(body, "source0") || title == "" {
		h.t.Error("notice preceded status", title, body)
	}
	h.sent.Add(1)
}
func TestConcurrentBlockClaimsOneNotice(t *testing.T) {
	p, h := directHistory(t, 3, "a")
	observer := &blockObserver{resumeFeed: h, t: t}
	c := &controls{host: observer}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for _, why := range []historyReason{newReason("plan_changed", "count", "1"), newReason("not_approved")} {
				if c.recordBlock(p.dir, "source0", why, p.now, h.Logf) {
					c.stopped(t.Context(), "source0", why)
				}
			}
		})
	}
	wg.Wait()
	if observer.sent.Load() != 1 {
		t.Fatal(observer.sent.Load())
	}
}

type failedWithdrawal struct{ assistantwire.KBHistoryPlan }

func (failedWithdrawal) Check() (assistantwire.KBHistoryWidening, bool, error) {
	return assistantwire.KBHistoryWidening{Changed: true, Count: 1}, true, nil
}
func (failedWithdrawal) RevokeIfWidened() (int, error) { return 0, os.ErrPermission }

type partialAssets struct{ assistantwire.KBHistoryAssets }

func (a partialAssets) LoadPlan(id string) (assistantwire.KBHistoryPlan, bool, error) {
	p, ok, err := a.KBHistoryAssets.LoadPlan(id)
	if id == "source0" {
		return failedWithdrawal{p}, true, nil
	}
	return p, ok, err
}
func (a partialAssets) Handoff(ctx context.Context, source, owner string, media bool, approved *time.Time, revision uint64) (bool, error) {
	if source == "source0" {
		return false, history.ErrHistoryNotApproved
	}
	return a.KBHistoryAssets.Handoff(ctx, source, owner, media, approved, revision)
}
func TestFailedWithdrawalAllowsHealthySource(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 2, 5, &pairFeed{chats: []*pairChat{pairWhole("blocked", 3)}}, &pairFeed{chats: []*pairChat{pairWhole("a", 3)}})
	h := &resumeFeed{pairSource: p.h}
	h.assets = partialAssets{h.assets}
	for i := range h.config.Sources {
		h.config.Sources[i].IntervalSeconds = &history.KBRange{.000001, .000001} // do waits on the real clock
	}
	slot := runProgram(t)
	_, do := New(h)
	for range 2 {
		if err := do(t.Context(), slot, nil); err != nil {
			t.Fatal(err)
		}
	}
	st, _, _ := h.assets.HistoryState("source1-a")
	if st.State != history.HistoryDone || h.notices != 1 || h.pages != 0 || readStatus(p.dir)["source0"].LastStop.Code != "plan_save_failed" {
		t.Fatal(st, h.notices, h.pages)
	}
}
func TestHistoryConfigurationChangesEndQuietly(t *testing.T) {
	for _, code := range []string{"disabled", "not_listed"} {
		t.Run(code, func(t *testing.T) {
			p, h := directHistory(t, 3, "a")
			h.hook = func(int, history.HistoryQuery, *history.HistoryPage) error {
				if code == "disabled" {
					h.config.Enabled = false
				} else {
					h.config.Sources = []history.KBHistorySource{{Name: "other"}}
				}
				return nil
			}
			_, do := New(h)
			err := do(t.Context(), runProgram(t), nil)
			if !errors.Is(err, history.ErrHistoryNotApproved) || h.notices != 0 {
				t.Fatal(err, h.notices)
			}
			if st := readStatus(p.dir)["source0"]; st.LastStop != nil {
				t.Fatal(st)
			}
			if st, _, _ := h.assets.HistoryState("source0-a"); st.Read != 0 || st.Written != 0 {
				t.Fatal(st)
			}
		})
	}
}
