package curate

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/export"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

// The fast path reads today's assistant conversation once the user corrects the assistant in it, and only lines it
// has not looked at; other conversations and other sources are not read. Synthetic fixture.
func TestRunFast(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	conv := filepath.Join(dir, "chats", "persona-1")
	if err := os.MkdirAll(filepath.Join(conv, "messages"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(conv, "meta.json"), `{"source":"persona","kind":"assistant","name":"助手","id":"persona-1"}`)
	day := filepath.Join(conv, "messages", "2026-11-09.md")
	write(day, "# 2026-11-09\n\n- 09:00 我: 把磁盘清理一下\n- 09:01 助手: 要开始吗？\n")
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &stub.Model{}
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	c := &Curator{Src: fx, Model: m, St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }}
	ctx := context.Background()
	if n, err := c.RunFast(ctx); err != nil || n != 0 || m.Calls["daily"] != 0 {
		t.Fatalf("no correction yet: %d %v %v", n, err, m.Calls)
	}
	write(day, "# 2026-11-09\n\n- 09:00 我: 把磁盘清理一下\n- 09:01 助手: 要开始吗？\n- 09:02 我: 我说过了，花盆别再摆窗台\n")
	if fx, err = kbsrc.LoadFixture(dir); err != nil {
		t.Fatal(err)
	}
	c.Src = fx
	if n, err := c.RunFast(ctx); err != nil || n != 1 || m.Calls["daily"] == 0 {
		t.Fatalf("correction: %d %v %v", n, err, m.Calls)
	}
	calls := m.Calls["daily"]
	if n, _ := c.RunFast(ctx); n != 0 || m.Calls["daily"] != calls {
		t.Errorf("read again without new lines: %d", n)
	}
	seen, _ := c.St.FastSeenOverlay()
	if seen["chats/persona-1@2026-11-09"] == 0 || len(c.St.S.ActiveDays) != 0 {
		t.Errorf("seen %v, active %v", seen, c.St.S.ActiveDays)
	}
	// Any newly observed interaction/tools correction rule from RunFast is tagged fast_hot:<day> for the hot slot.
	for _, e := range c.St.S.Entries {
		if entry.KindOf(e) == entry.KindRules && (e.Type == "correction" || e.Rejected != "" || entry.Hard(e)) {
			if got := entry.FastHotDay(e); got != "2026-11-09" {
				t.Errorf("fast path correction %s missing fast_hot:2026-11-09, got %q", e.ID, got)
			}
		}
	}
}

// A correction made on two days within a week, or explicitly Pinned, is Hard
// (a single-day anger/ban cue does not auto-promote to Hard).
func TestHardRule(t *testing.T) {
	ev := func(day, q string) entry.Evidence { return entry.Evidence{Who: entry.WhoSelf, Day: day, Quote: q} }
	one := &entry.Entry{Facet: entry.Interaction, Type: "correction", Status: entry.Candidate, Evidence: []entry.Evidence{ev("2026-11-20", "please water the ferns at dusk")}}
	twice := &entry.Entry{Facet: entry.Interaction, Type: "correction", Status: entry.Candidate,
		Evidence: []entry.Evidence{ev("2026-11-20", "please water the ferns at dusk"), ev("2026-11-23", "water the ferns at dusk")}}
	ban := &entry.Entry{Facet: entry.Interaction, Type: "correction", Status: entry.Candidate, Evidence: []entry.Evidence{ev("2026-11-20", "以后一律傍晚浇蕨类")}}
	pinned := &entry.Entry{Facet: entry.Interaction, Type: "correction", Status: entry.Candidate, Pinned: true, Evidence: []entry.Evidence{ev("2026-11-20", "water the ferns at dusk")}}
	if entry.Hard(one) || !entry.Hard(twice) || entry.Hard(ban) || !entry.Hard(pinned) {
		t.Fatalf("hard: one %v twice %v ban %v pinned %v", entry.Hard(one), entry.Hard(twice), entry.Hard(ban), entry.Hard(pinned))
	}
	if !export.Stable(twice) || export.Stable(one) || export.Stable(ban) {
		t.Error("multi-day hard rule stands at once; single-day candidate (even with ban cue) does not")
	}
	if entry.Score(twice) <= entry.Score(one) {
		t.Errorf("scores %d <= %d", entry.Score(twice), entry.Score(one))
	}
	far := &entry.Entry{Facet: entry.Interaction, Type: "correction", Evidence: []entry.Evidence{ev("2026-10-01", "a"), ev("2026-11-20", "b")}}
	if entry.Hard(far) {
		t.Error("two days seven weeks apart")
	}
}

func TestRunFastSkipsSaveWhenUnchanged(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	conv := filepath.Join(dir, "chats", "persona-1")
	if err := os.MkdirAll(filepath.Join(conv, "messages"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(conv, "meta.json"), `{"source":"persona","kind":"assistant","name":"助手","id":"persona-1"}`)
	day := filepath.Join(conv, "messages", "2026-11-09.md")
	write(day, "# 2026-11-09\n\n- 09:00 我: 看看日志\n- 09:01 助手: 好的\n")

	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	storeDir := t.TempDir()
	st, err := store.Open(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	m := &stub.Model{}
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	c := &Curator{Src: fx, Model: m, St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }}
	ctx := context.Background()

	// Save an initial state.json so we can prove pure FastSeen updates NEVER rewrite state.json.
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(storeDir, "state.json")
	fastSeenPath := filepath.Join(storeDir, store.FastSeenFile)
	past := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(statePath, past, past); err != nil {
		t.Fatalf("chtimes state.json: %v", err)
	}

	// First call advances FastSeen into lightweight fast-seen.json and MUST NOT rewrite state.json.
	if n, err := c.RunFast(ctx); err != nil || n != 0 {
		t.Fatalf("first RunFast: n=%d err=%v", n, err)
	}
	if fi, err := os.Stat(statePath); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("state.json was unexpectedly rewritten on pure FastSeen update: err=%v mtime=%v want=%v", err, fi.ModTime(), past)
	}
	if err := os.Chtimes(fastSeenPath, past, past); err != nil {
		t.Fatalf("chtimes fast-seen.json: %v", err)
	}

	// Second call with no new lines must NOT rewrite fast-seen.json OR state.json.
	if n, err := c.RunFast(ctx); err != nil || n != 0 {
		t.Fatalf("second RunFast: n=%d err=%v", n, err)
	}
	if fi, err := os.Stat(fastSeenPath); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("fast-seen.json was unexpectedly rewritten when nothing changed: err=%v mtime=%v want=%v", err, fi.ModTime(), past)
	}
	if fi, err := os.Stat(statePath); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("state.json was unexpectedly rewritten when nothing changed: err=%v mtime=%v want=%v", err, fi.ModTime(), past)
	}

	// Appending a new non-cue line advances fast-seen.json while keeping state.json writes at 0.
	write(day, "# 2026-11-09\n\n- 09:00 我: 看看日志\n- 09:01 助手: 好的\n- 09:02 我: 知道了\n")
	if fx, err = kbsrc.LoadFixture(dir); err != nil {
		t.Fatal(err)
	}
	c.Src = fx
	if n, err := c.RunFast(ctx); err != nil || n != 0 {
		t.Fatalf("third RunFast: n=%d err=%v", n, err)
	}
	if fi, err := os.Stat(fastSeenPath); err != nil || fi.ModTime().Equal(past) {
		t.Fatalf("fast-seen.json was not updated after FastSeen advanced: err=%v", err)
	}
	if fi, err := os.Stat(statePath); err != nil || !fi.ModTime().Equal(past) {
		t.Fatalf("state.json was unexpectedly rewritten on pure FastSeen advance: err=%v mtime=%v want=%v", err, fi.ModTime(), past)
	}

	// Restart (store.Open) unions fast-seen.json with state.json so cursors are never lost.
	re, err := store.Open(storeDir)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	if got := re.S.FastSeen["chats/persona-1@2026-11-09"]; got < 3 {
		t.Fatalf("FastSeen cursor lost across restart: got %d, want >= 3 (map=%v)", got, re.S.FastSeen)
	}
}

type fastTestHub struct {
	hubapi.None
	sessions []hubapi.Session
	items    map[string][]hubapi.Item
}

func (f *fastTestHub) Sessions(context.Context, time.Time) ([]hubapi.Session, error) {
	return f.sessions, nil
}

func (f *fastTestHub) Items(_ context.Context, machine, session string, _ hubapi.ItemsQuery) ([]hubapi.Item, error) {
	return f.items[machine+"/"+session], nil
}

// RunFast covers SessionDirectHuman S3 sessions for direct user decisions and
// corrections while skipping dispatched tasks (ByPersona) and relayed lines.
func TestRunFastCoversSessionDirectHumanDecisionsAndCorrections(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
		t.Fatal(err)
	}
	fx, err := kbsrc.LoadFixture(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	fh := &fastTestHub{
		sessions: []hubapi.Session{
			{Machine: "m1", ID: "s-human-dec", Title: "design-reflection", Agent: "dsh", Started: day, Updated: day.Add(time.Hour)},
			{Machine: "m1", ID: "s-human-corr", Title: "daily-review", Agent: "dsh", Started: day, Updated: day.Add(time.Hour)},
			{Machine: "m1", ID: "s-dispatched", Title: "worker-task", Agent: "codex", ByPersona: true, Started: day, Updated: day.Add(time.Hour)},
		},
		items: map[string][]hubapi.Item{
			"m1/s-human-dec": {
				{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "我对比了两种花坛布局方案，核心看的是浇水方便和通风良好。"},
				{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "好的，方案 A 走道更宽。"},
				{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: "就按这个定，统一用方案 A 的花坛布局，记住以后新花坛都按这个样式砌。"},
			},
			"m1/s-human-corr": {
				{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "把这批旧书按出版年份先排好放到二号书架上。"},
				{Seq: 2, At: day.Add(time.Minute), Kind: hubapi.KindAgent, Text: "请问要先排精装本还是全部一起排？"},
				{Seq: 3, At: day.Add(2 * time.Minute), Kind: hubapi.KindUser, Text: "不是说过了吗，以后精装本别再和平装本混放。"},
			},
			"m1/s-dispatched": {
				{Seq: 1, At: day, Kind: hubapi.KindUser, Text: "请按派发模板执行并记住以后一律先摘南坡，别再漏摘。"},
			},
		},
	}
	src := srcs.With(fx, fh, time.UTC)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &stub.Model{}
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	c := &Curator{Src: src, Collect: src, Hub: fh, Model: m, St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }}

	n, err := c.RunFast(context.Background())
	if err != nil {
		t.Fatalf("RunFast: %v", err)
	}
	if n != 2 {
		t.Fatalf("RunFast read %d sessions, want 2 (s-human-dec + s-human-corr; s-dispatched skipped)", n)
	}
	seen, _ := c.St.FastSeenOverlay()
	if seen["agents/m1/s-human-dec@2026-11-09"] == 0 || seen["agents/m1/s-human-corr@2026-11-09"] == 0 {
		t.Errorf("FastSeen missing SessionDirectHuman S3 sessions: %v", seen)
	}
	if seen["agents/m1/s-dispatched@2026-11-09"] != 0 {
		t.Errorf("dispatched S3 session should be skipped by RunFast: %v", seen)
	}
	// Repeating with no new lines reads 0.
	if n2, err := c.RunFast(context.Background()); err != nil || n2 != 0 {
		t.Fatalf("second RunFast with no new lines: n=%d err=%v", n2, err)
	}
}
