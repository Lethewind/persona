package historyadapt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Use the original hourly direct messages and ten-row pages. Only the clock
// between calls is accelerated. The program and archive writer are real.
func directHistory(t *testing.T, n int, ids ...string) (*pair, *resumeFeed) {
	t.Helper()
	var chats []*pairChat
	start := time.Now().UTC().Add(-time.Duration(n+24) * time.Hour).Truncate(time.Hour)
	for _, id := range ids {
		c := &pairChat{id: id, kind: "dm"}
		for i := range n {
			c.rows = append(c.rows, pairRow{pos: int64(i), at: start.Add(time.Duration(i) * time.Hour)})
		}
		chats = append(chats, c)
	}
	p := newPairFeeds(t, t.TempDir(), 50, 0, &pairFeed{chats: chats, limit: 10})
	h := &resumeFeed{pairSource: p.h}
	h.config.Sources[0].PageLimit = 10
	h.config.Sources[0].QuietPeriodsPerDay = &history.KBRange{0, 0}
	h.config.Sources[0].IntervalSeconds = &history.KBRange{.000001, .000001}
	h.hook = func(_ int, q history.HistoryQuery, pg *history.HistoryPage) error {
		for i, m := range pg.Messages {
			pg.Messages[i] = history.SourceMessage{ID: q.Chat + "-" + m.Position, Position: m.Position, SenderID: "u1", SenderName: "Alice Example", Type: "TEXT", Text: fmt.Sprintf("SECRET text %s #%s.", q.Chat, m.Position), At: m.At}
		}
		return nil
	}
	return p, h
}

type pictureFeed struct{ *resumeFeed }

func (h pictureFeed) ArchiveMedia(ctx context.Context, src, ref string) (history.Media, error) {
	if ref == "not-a-picture" {
		h.images = append(h.images, ref)
		return history.Media{Mime: "video/mp4", Data: []byte("mp4")}, nil
	}
	return h.resumeFeed.ArchiveMedia(ctx, src, ref)
}

func TestHistoryFullDownloadsImages(t *testing.T) {
	p, h := directHistory(t, 20, "a")
	store, err := kb.NewStore(p.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.CloseArchive()
	h.assets = (&kb.Engine{Store: store, ConsentSelection: func() *kb.Selection { return p.sel }, AttachmentDaysBySource: map[string]int{"source0": 3650}}).HistoryAssets(func(context.Context, string, bool) bool { return true })
	cfg := &h.config.Sources[0]
	cfg.Media = history.KBHistoryMediaOn
	cfg.ImageIntervalSeconds = &history.KBRange{.001, .001}
	plan, _, _ := h.assets.LoadPlan("source0")
	if ok, err := h.assets.Handoff(t.Context(), "source0", "owner", true, plan.ApprovedAt(), h.assets.HistoryRevision()); err != nil || !ok {
		t.Fatal("media", err)
	}
	base := h.hook
	h.hook = func(n int, q history.HistoryQuery, pg *history.HistoryPage) error {
		if err := base(n, q, pg); err != nil {
			return err
		}
		if n == 2 {
			msgs := pg.Messages
			msgs[5].Type, msgs[5].Media = "IMAGE", []string{"img-5"}
			msgs[7].Type, msgs[7].Media = "IMAGE", []string{"not-a-picture"}
			msgs[9].Type, msgs[9].Media = "FILE", []string{"doc.pdf"}
		}
		return nil
	}
	_, dispatch := New(pictureFeed{h})
	program := runProgram(t)
	for range 3 {
		if err := dispatch(t.Context(), program, nil); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.images) != 2 || h.pages != 2 {
		t.Fatalf("calls %v, pages %d", h.images, h.pages)
	}
	var text string
	if err := filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".md") || filepath.Base(filepath.Dir(path)) != "messages" {
			return err
		}
		raw, err := os.ReadFile(path)
		text += string(raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// These are the real archive spellings of the old fixture's [image](fetched:...), [image] and [file].
	if !strings.Contains(text, "#5. [附件](") || strings.Count(text, "[附件]") != 2 || !strings.Contains(text, "[文件]") || !strings.Contains(text, "#7. [附件]\n") { // i18n-ignore: archive data
		t.Fatalf("archived:\n%s", text)
	}
	if st, _, err := h.assets.HistoryState("source0-a"); err != nil || !st.Finished() || st.Read != 20 || st.Written != 20 {
		t.Fatal("incomplete page", st, err)
	}
	if _, stopped := h.assets.ReadStop(); stopped || h.notices != 0 {
		t.Fatal("invalid image stopped the import")
	}
}

// Interrupt the first actual wait after the second reply, leaving the
// original deadline on disk without sleeping through the requested pause.
type pauseObserver struct {
	*pairProgram
	after  func() bool
	cancel context.CancelFunc
}

func (p pauseObserver) CallJSON(ctx context.Context, method, path string, body json.RawMessage, lang string, out any) (string, error) {
	result, err := p.pairProgram.CallJSON(ctx, method, path, body, lang, out)
	var op engineOp
	if err == nil && p.after() && json.Unmarshal(*out.(*json.RawMessage), &op) == nil && op.Op == "wait" {
		p.cancel()
	}
	return result, err
}

func TestHistoryStopsWithoutRetrying(t *testing.T) {
	for _, tc := range []struct {
		name string
		page history.HistoryPage
		err  error
	}{
		{"pace stop", history.HistoryPage{Pace: &history.Pace{Stop: true, Reason: "sign in again"}}, nil},
		{"timeout", history.HistoryPage{}, context.DeadlineExceeded},
		{"unknown", history.HistoryPage{}, connectorFailure("brand_new_code", false)},
		{"coded timeout", history.HistoryPage{}, connectorFailure("UPSTREAM-TIMEOUT", false)},
		{"no code", history.HistoryPage{}, errors.New("something broke")},
		{"long pause", history.HistoryPage{Pace: &history.Pace{RetryAfterMS: 3 * 3600_000}}, nil},
		{"circuit", history.HistoryPage{}, connectorFailure("circuit_open", false)},
		{"conn closed", history.HistoryPage{}, rpc.ErrClosed},
		{"ten minutes", history.HistoryPage{Pace: &history.Pace{RetryAfterMS: 600_000}}, nil},
		{"two hours", history.HistoryPage{Pace: &history.Pace{RetryAfterMS: 2 * 3600_000}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, h := directHistory(t, 60, "a", "b")
			base := h.hook
			last := ""
			h.hook = func(n int, q history.HistoryQuery, pg *history.HistoryPage) error {
				last = q.Chat
				if n == 2 {
					*pg = tc.page
					return tc.err
				}
				return base(n, q, pg)
			}
			program := runProgram(t)
			_, dispatch := New(h)
			begin := time.Now()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := dispatch(ctx, pauseObserver{program, func() bool { return h.pages == 2 && tc.name == "ten minutes" }, cancel}, nil)
			if err != nil && !(tc.name == "ten minutes" && errors.Is(err, context.Canceled)) || h.pages != 2 {
				t.Fatalf("%d pages: %v", h.pages, err)
			}
			stop, stopped := h.assets.ReadStop()
			if tc.name == "two hours" && stop.Code != "pause_too_long" {
				t.Fatalf("expected pause budget exhausted, got %+v", stop)
			}
			if tc.name == "ten minutes" {
				st := readStatus(h.assets.DataDir())["source0"]
				wake := st.Until
				if ctx.Err() == nil || st.State != "paused" || stopped || h.notices != 0 || wake.Before(begin.Add(10*time.Minute)) {
					t.Fatal("wrong pause", wake, stop, h.notices)
				}
				return
			}
			if !stopped || stop.By != "driver" || stop.Code == "" || h.notices != 1 {
				t.Fatalf("STOP %+v %v, notices %d", stop, stopped, h.notices)
			}
			if st, _, _ := p.h.assets.HistoryState(archiveID("source0", last)); st.State != history.HistoryPaused {
				t.Fatalf("chat %s state %+v", last, st)
			}
			before := len(h.calls)
			if err := dispatch(t.Context(), program, nil); err != nil || len(h.calls) != before {
				t.Fatal("calls after stop", h.calls[before:], err)
			}
		})
	}
}

type continuityFeed struct {
	*pairSource
	listed, edits int
	listErr       error
	missing       bool
	localSearch   bool
	fill          string
}

func (h *continuityFeed) Archives(ctx context.Context) ([]history.ArchiveSource, error) {
	out, err := h.pairSource.Archives(ctx)
	if h.listErr != nil {
		return out, h.listErr
	}
	if h.missing {
		return nil, nil
	}
	out[0].HistoryLocalAnchors = h.localSearch
	out[0].HistoryFill = h.fill
	return out, err
}
func (h *continuityFeed) HistoryChats(context.Context, string) ([]history.HistoryChat, error) {
	h.listed++
	return []history.HistoryChat{{ID: "a", Kind: "dm"}}, nil
}
func (*continuityFeed) RefreshNames(context.Context, string, []history.HistoryChat) {}

func (h *continuityFeed) EditHistory(_ context.Context, _ string, edits history.KBHistoryEdit) error {
	h.edits += len(edits.Items)
	return nil
}

func TestHistoryFirstReview(t *testing.T) {
	for _, kind := range []string{"complete", "wider", "empty edit"} {
		t.Run(kind, func(t *testing.T) {
			p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{{id: "a", kind: "dm", rows: recentPairRows(2, nil)}}})
			approvePair(t, p, 1)
			p.run(t)
			h := &continuityFeed{pairSource: p.h}
			file := filepath.Join(p.dir, "history", "plan-source0.json")
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var data map[string]json.RawMessage
			if err := json.Unmarshal(raw, &data); err != nil {
				t.Fatal(err)
			}
			for k := range data {
				if strings.Contains(k, "owner") || strings.Contains(k, "handoff") || kind == "empty edit" && strings.HasPrefix(k, "approved") {
					delete(data, k)
				}
			}
			raw, _ = json.Marshal(data)
			if err := os.WriteFile(file, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if kind == "wider" {
				p.sel.History["source0"] = kb.HistorySelection{BackDays: new(30)}
			}
			c := &controls{host: h}
			prog := runProgram(t)
			call := func(name string, seq int) string {
				t.Helper()
				args := json.RawMessage(`{"source":"source0"}`)
				if name == "edit" {
					name, args = "plan", json.RawMessage(`{"source":"source0","set":[{"chat":"a","read":true,"store":true}]}`)
				} else if kind == "empty edit" && name == "plan" {
					args = json.RawMessage(`{"source":"source0","set":[]}`)
				}
				text, err := c.Call(reviewContext(t.Context(), strconv.Itoa(seq), seq), prog, "kb_history_"+name, args)
				if err != nil {
					t.Fatal(err)
				}
				return text
			}
			if kind != "empty edit" {
				if text := call("edit", 0); h.edits != 0 || !strings.Contains(text, i18n.T("en", "assistant-kb_history.step_review")) {
					t.Fatal("edited before confirming the account", text)
				}
			}
			if text := call("plan", 1); h.listed != 0 || !strings.Contains(text, i18n.T("en", "assistant-kb_history.step_review")) {
				t.Fatal("missing review or premature list", h.listed, text)
			}
			plan, _, _ := h.assets.LoadPlan("source0")
			if (plan.ApprovedAt() != nil) != (kind == "complete") {
				t.Fatal("wrong prior grant", plan.ApprovedAt())
			}
			call("resume", 2)
			if ok, err := h.assets.Handoff(t.Context(), "source0", "owner", false, nil, 0); !ok || err != nil {
				t.Fatal("handoff failed", err)
			}
			if text := call("plan", 3); h.listed != 1 || strings.Contains(text, i18n.T("en", "assistant-kb_history.step_review")) {
				t.Fatal("cannot refresh after confirmation", h.listed, text)
			}
			if text := call("edit", 4); h.edits != 1 {
				t.Fatal("cannot edit after confirmation", text)
			}
			if text := call("resume", 5); strings.Contains(text, i18n.T("en", "assistant-kb_history.step_review")) {
				t.Fatal("prompted again", text)
			}
			if err := c.dispatch(t.Context(), prog, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func datedChat(id, kind string, hit bool) *pairChat {
	c := &pairChat{id: id, kind: kind, rows: recentPairRows(3, nil)}
	if hit {
		c.rows[1].mine = true
		c.hits = []pairHit{{pos: 1, at: c.rows[1].at, mine: true, body: true}}
	}
	return c
}

func TestHistoryReleaseDeferred(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("a", "group", true), datedChat("b", "group", true)}, searches: true})
	deferList := &p.h.config.Sources[0].DeferChats
	*deferList = []string{"b", "b", "missing"}
	approvePair(t, p, 1)
	p.run(t)
	p.done(t, "a")
	if p.h.perChat["b"] != 0 {
		t.Fatal("read a deferred chat")
	}
	n := p.h.searched
	*deferList = []string{"b"}

	p.run(t)
	if n != p.h.searched {
		t.Fatal("duplicate or unknown IDs affected scope")
	}
	*deferList = nil
	ctrl := &controls{host: p.h}
	if _, err := ctrl.Call(t.Context(), runProgram(t), "kb_history_resume", json.RawMessage(`{"source":"source0","requeue_deferred":true}`)); err != nil {
		t.Fatal(err)
	}

	p.run(t)
	p.done(t, "a", "b")
	if p.h.searched != n || p.state(t, "b").Written != 3 {
		t.Fatal("empty chat after release", n, p.h.searched, p.h.perChat)
	}
	p.kept(t, "b", []int64{0, 1, 2})
}

func TestHistoryUnlistedWholeGroup(t *testing.T) {
	p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{datedChat("a", "dm", false)}, searches: true})
	p.sel.Messages.Rules[kb.RuleGroup] = kb.MessageRule{On: true}
	approvePair(t, p, 1)
	p.h.chats = append(p.h.chats, datedChat("gone", "group", true))
	p.h.config.Sources[0].IntervalSeconds = &history.KBRange{.000001, .000001}
	ctrl, dispatch := New(&continuityFeed{pairSource: p.h})
	program := runProgram(t)
	for range 4 {
		_ = dispatch(t.Context(), program, nil)
	}
	plan, _, err := p.h.assets.LoadPlan("source0")
	if err != nil || chatOf(plan, "gone") == nil || plan.ApprovedAt() != nil || p.h.perChat["gone"] != 0 {
		t.Fatal("missing pending group or premature read", plan.ChatCount(), plan.ApprovedAt(), p.h.perChat, err)
	}
	for i, name := range []string{"kb_history_plan", "kb_history_resume"} {
		text, err := ctrl.Call(reviewContext(t.Context(), name, i+1), program, name, json.RawMessage(`{"source":"source0"}`))
		if err != nil || i == 0 && (!strings.Contains(text, "gone") || p.h.perChat["gone"] != 0) {
			t.Fatal(text, err)
		}
	}
	for range 4 {
		if err := dispatch(t.Context(), program, nil); err != nil {
			t.Fatal(err)
		}
	}
	p.kept(t, "gone", []int64{0, 1, 2})
}

type brokenStop struct{ *failedArchive }

func (a brokenStop) CommitPage(ctx context.Context, page assistantwire.KBHistoryCommit) error {
	if fn := page.SaveSource; fn != nil && a.noStop {
		page.SaveSource = func() error {
			path := filepath.Join(a.DataDir(), "history", "STOP")
			if err := os.Mkdir(path, 0700); err != nil {
				return err
			}
			defer os.Remove(path)
			return fn()
		}
	}
	return a.KBHistoryAssets.CommitPage(ctx, page)
}

func TestHistoryWriteFailureRecovery(t *testing.T) {
	for _, kind := range []string{"archive and stop", "search journal", "after search", "source stop"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			p, h := directHistory(t, 60, "a")
			fail := &failedArchive{KBHistoryAssets: h.assets, noStop: true, failure: os.ErrPermission}
			switch kind {
			case "archive and stop":
				h.assets = fail
			case "search journal", "after search":
				h.searches = true
				approvePair(t, p, 1)
				path := filepath.Join(p.dir, "history", "anchors-source0.json")
				raw, _ := json.Marshal(historyAnchorsCache{Format: 1, Source: "source0"})
				mode := os.FileMode(0400)
				if kind == "after search" {
					mode = 0600
					h.refuse = func(history.HistoryAnchorsQuery) error {
						if err := os.Chmod(path, 0400); err != nil {
							t.Fatal(err)
						}
						h.refuse = nil
						return nil
					}
				}
				if err := os.WriteFile(path, raw, mode); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(path, 0600) })
			case "source stop":
				h.assets = brokenStop{fail}
				h.hook = func(_ int, _ history.HistoryQuery, pg *history.HistoryPage) error {
					*pg = history.HistoryPage{Pace: &history.Pace{Stop: true}}
					return nil
				}
			}
			tools, dispatch := New(h)
			prog := runProgram(t)
			if err := dispatch(ctx, prog, nil); err == nil {
				t.Fatal("expected local failure", h.pages, h.searched)
			}
			before := h.pages + h.searched
			for range 2 {
				_ = dispatch(ctx, prog, nil)
			}
			if h.pages+h.searched != before || before == 0 && kind != "search journal" || h.notices != 1 {
				t.Fatal("repeated after failed write", before, h.pages, h.searched, h.notices)
			}
			if kind == "search journal" || kind == "after search" {
				want := 0
				if kind == "after search" {
					want = 1
				}
				stop, ok := h.assets.ReadStop()
				if !ok || stop.Code != "write_failed" || h.searched != want {
					t.Fatal("no search stop", stop)
				}
				if err := os.Chmod(filepath.Join(p.dir, "history", "anchors-source0.json"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			h.hook = nil
			fail.noStop = false
			if _, err := tools.Call(ctx, prog, "kb_history_resume", json.RawMessage(`{"source":"source0"}`)); err != nil {
				t.Fatal(err)
			}
			for range 3 {
				if err := dispatch(ctx, prog, nil); err != nil {
					t.Fatal(err)
				}
			}
			if h.pages+h.searched <= before {
				t.Fatal("repair and explicit resume did not release the same dispatcher")
			}
			p.done(t, "a")
		})
	}
}
func TestSteadyRemoteWithLocalSearch(t *testing.T) {
	for _, tc := range []struct {
		kind           string
		declared, want int
	}{
		{"dm", 200, 200}, {"dm", 0, 90}, {"group", 200, 50}, {"group", 0, 50},
	} {
		kind, want := tc.kind, tc.want
		t.Run(fmt.Sprintf("%s_%d", kind, tc.declared), func(t *testing.T) {
			chat := datedChat("a", kind, true)
			p := newPairFeeds(t, t.TempDir(), 1, 1, &pairFeed{chats: []*pairChat{chat}, searches: true, limit: 200})
			approvePair(t, p, 1)
			h := &continuityFeed{pairSource: p.h, localSearch: true, fill: "remote"}
			cfg := &h.config.Sources[0]
			cfg.Profile = "steady"
			cfg.QuietPeriodsPerDay = &history.KBRange{0, 0}
			cfg.IntervalSeconds = &history.KBRange{.000001, .000001}
			h.limit = tc.declared
			limit := 0
			h.hook = func(_ int, q history.HistoryQuery, _ *history.HistoryPage) error {
				if (q.Around != "") != (kind == "group") {
					t.Fatal("unexpected query", q)
				}
				limit = q.Limit
				return nil
			}
			// A steady wait is now and then a long one of 6 to 12 seconds, which no setting turns off: spend it on the simulated clock.
			ctl := &controls{host: h, instance: "steady"}
			for range 3 {
				if _, err := p.observe(t, ctl, nil); err != nil {
					t.Fatal(err)
				}
			}
			if limit != want {
				t.Fatal("remote limit with local search", limit, want)
			}
		})
	}
}
func connectorFailure(code string, retry bool) error {
	e := &rpc.Error{Code: strings.ToUpper(strings.ReplaceAll(code, "_", "-")), Message: "private-diagnostic"}
	if retry {
		e.Data = json.RawMessage(`{"retry_after_ms":30000}`)
	}
	return e
}
