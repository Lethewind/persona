package historyadapt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func TestSearchOpaqueChat(t *testing.T) {
	chats := []*pairChat{{id: "gnum", kind: "group"}, {id: "gop", kind: "group"}}
	p := newPairFeeds(t, t.TempDir(), 2, 0, &pairFeed{searches: true, chats: chats})
	p.h.config.Sources[0].Profile = "careful"
	p.h.config.Sources[0].PageLimit = 10
	approvePair(t, p, 3)
	for j, c := range chats {
		n, hit := 60, 30
		if j == 1 {
			n, hit = 12, 5
		}
		start := time.Now().UTC().Add(-time.Duration(n+24) * time.Minute).Truncate(time.Hour)
		for i := range n {
			c.rows = append(c.rows, pairRow{pos: int64(i), at: start.Add(time.Duration(i) * time.Minute), mine: i == hit})
		}
	}
	cut, end := p.h.assets.CutoffFor(3), p.now
	rec := &historyAnchorsCache{
		Source: "source0",
		Since:  cut,
		Done:   false,
		Years: []historyAnchorYear{{
			Year:    end.Year(),
			Since:   cut,
			Until:   end,
			Hits:    2,
			Periods: []historyAnchorPeriod{{Since: cut, Until: end, Cursor: "p1", Hits: 2}},
		}},
		Anchors: []history.HistoryAnchor{
			{Chat: "gnum", Position: "30", Mine: true, At: chats[0].rows[30].at},
			{Chat: "gop", Position: "opaque-5", Mine: true, At: chats[1].rows[5].at},
		},
	}
	name := historyAnchorsPath(p.dir, "source0")
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, content, 0600); err != nil {
		t.Fatal(err)
	}
	p.h.hook = func(_ int, q history.HistoryQuery, page *history.HistoryPage) error {
		if q.Chat == "gop" {
			if cache, err := loadHistoryAnchors(p.dir, "source0"); err != nil || !cache.Done {
				t.Fatalf("opaque read before search completion: %+v %v", q, err)
			}
			for i := range page.Messages {
				page.Messages[i].Position = "opaque-" + page.Messages[i].Position
			}
		}
		return nil
	}
	p.h.refuse = func(q history.HistoryAnchorsQuery) error {
		if st := p.state(t, "gnum"); st.State != history.HistoryRunning || st.Positions == nil {
			t.Fatalf("numeric group did not run incrementally %+v", st)
		}
		if st, _, err := p.h.assets.HistoryState(archiveID("source0", "gop")); err != nil || st.State == history.HistoryDone || st.Filter != nil || st.Positions != nil {
			t.Fatalf("opaque touched before completion %+v %v", st, err)
		}
		return nil
	}
	// One careful wait in twenty is a long one of 10 to 20 seconds, which no setting turns off: spend it on the simulated clock.
	cfg := &p.h.config.Sources[0]
	cfg.IntervalSeconds, cfg.QuietPeriodsPerDay = &history.KBRange{.000001, .000001}, &history.KBRange{0, 0}
	p.accelerate(t)
	p.done(t, "gnum", "gop")
	if st := p.state(t, "gop"); st.Filter == nil || st.Positions != nil {
		t.Fatalf("unexpected fallback %+v", st)
	}
	p.kept(t, "gnum", pairSpan(28, 32))
	p.kept(t, "gop", pairSpan(3, 7))
	t.Logf("numeric kept 28..32, opaque kept 3..7 via filter, searches=%d, pages=%v", p.h.searched, p.h.perChat)
}
