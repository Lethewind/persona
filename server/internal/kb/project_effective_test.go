package kb

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
)

func TestEffectiveProjectReuse(t *testing.T) {
	ctx := context.Background()
	calls := 0
	e := testEngine(t, knowledgeReplyModel{reply: `{"summary":"Current release","one_line":"In review","kind":"short"}`, call: func(string, string) { calls++ }})
	dirtyProject(t, e, "example")
	if e.RefreshProjects(ctx, 1) != 1 || calls != 1 {
		t.Fatal("first refresh")
	}
	p := mustProject(t, e, "example")
	p.markDirty()
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if e.RefreshProjects(ctx, 1) != 0 || calls != 1 {
		t.Fatalf("duplicate sent: %d", calls)
	}
	p = mustProject(t, e, "example")
	if p.Dirty || p.OneLine != "In review" {
		t.Fatal("metadata")
	}
	editApply(t, e, KindProject, p.Slug, Update{Pinned: str("scope changed")})
	p = mustProject(t, e, p.Slug)
	p.markDirty()
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if n := e.RefreshProjects(ctx, 1); n != 1 || calls != 2 {
		pp, _ := e.Store.Project(p.Slug)
		t.Fatalf("missed changed instruction n=%d calls=%d dirty=%v pin=%q status=%s", n, calls, pp.Dirty, pp.Pinned, pp.Status)
	}
	p = mustProject(t, e, "example")
	p.markDirty()
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutSummary(KindProject, p.Slug, "Manual correction"); err != nil {
		t.Fatal(err)
	}
	if e.RefreshProjects(ctx, 1) != 1 || calls != 3 {
		t.Fatal("missed manual edit")
	}
}

func TestEffectiveProjectViews(t *testing.T) {
	a := "- 2026-06-01 10:10 · monitor · active"
	b := "- 2026-06-01 12:10 · monitor · active"
	c := "- 2026-06-01 12:20 · monitor · failed"
	d := "- 2026-06-02 12:20 · monitor · active"
	in := prompts.KBProjectInput{
		Log:   []string{a, a, b, c, b, d},
		Chats: []prompts.KBProjectChat{{ID: "empty"}, {ID: "open", State: "open"}, {ID: "summary", Summary: "news"}},
	}
	v := projectPromptView(in)
	if len(v.Log) != 5 || len(v.Chats) != 2 || len(in.Log) != 6 || len(in.Chats) != 3 || v.Log[3] != b || in.Log[1] != a {
		t.Fatalf("projection %+v", v)
	}
}

func TestEffectiveProjectRace(t *testing.T) {
	e := testEngine(t, knowledgeReplyModel{reply: `{"summary":"Reviewed","one_line":"Ready"}`, call: func(string, string) {}})
	dirtyProject(t, e, "example")
	e.RefreshProjects(context.Background(), 1)
	p := mustProject(t, e, "example")
	p.markDirty()
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	in := e.projectInput(p)
	owner := e.knowledgeOwner()
	in.Language = owner.Language
	in.systemPrompt = prompts.RenderKBProject(owner)
	in.reuseSummary = true
	if !canReuseProject(p, in) {
		t.Fatal("expected reusable")
	}
	in.timelineOK = false
	if canReuseProject(p, in) {
		t.Fatal("incomplete timeline")
	}
	in.timelineOK = true
	changed := in
	changed.systemPrompt += " additional instruction"
	if canReuseProject(p, changed) {
		t.Fatal("new writing instructions")
	}
	changed = in
	changed.Tags = []string{"unrelated"}
	if !canReuseProject(p, changed) {
		t.Fatal("global tag drift")
	}
	next := *p
	next.Note = "arrived late"
	if err := e.Store.PutProject(&next); err != nil {
		t.Fatal(err)
	}
	if err := e.commitProject(p, in, projectDigest{}); err != nil {
		t.Fatal(err)
	}
	current, _ := e.Store.Project("example")
	if !current.Dirty || current.Note != next.Note {
		t.Fatal("lost concurrent update")
	}
}

func TestEffectiveProjectDuplicateAndBudget(t *testing.T) {
	ctx := context.Background()
	m := &pacingModel{}
	e := testEngine(t, m)
	dirtyProject(t, e, "first")
	at := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	appendLine := func(at time.Time) {
		t.Helper()
		if err := e.Store.appendProjectLog("first", at, "source", "ready", ""); err != nil {
			t.Fatal(err)
		}
		p := mustProject(t, e, "first")
		p.markDirty()
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	appendLine(at)
	if e.RefreshProjects(ctx, 1) != 1 {
		t.Fatal("first call")
	}
	before := mustProject(t, e, "first")
	appendLine(at)
	dirtyProject(t, e, "second")
	if e.RefreshProjects(ctx, 1) != 1 || mustProject(t, e, "second").Dirty {
		t.Fatal("duplicate spent the budget")
	}
	after := mustProject(t, e, "first")
	if after.Dirty || !after.RewrittenAt.Equal(before.RewrittenAt) || len(e.Store.Log("first", 10)) != 2 {
		t.Fatal("changed pacing or deleted evidence")
	}
	for _, key := range []string{"summary", "one_line"} {
		if after.FieldCoverage[key].Cutoff.TimelineThrough <= before.FieldCoverage[key].Cutoff.TimelineThrough {
			t.Fatalf("missing coverage for %s", key)
		}
	}
	appendLine(at.Add(time.Minute))
	if e.RefreshProjects(ctx, 1) != 1 {
		t.Fatal("ignored a different timestamp")
	}
	p := mustProject(t, e, "first")
	p.askRewrite()
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if e.RefreshProjects(ctx, 1) != 1 || mustProject(t, e, "first").RefreshAsked {
		t.Fatal("ignored explicit refresh")
	}
	if _, calls, _, _ := m.counts(); calls != 4 {
		t.Fatalf("got %d calls", calls)
	}
}

func TestEffectiveProjectRepeatedWindow(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, &pacingModel{})
	dirtyProject(t, e, "window")
	appendStates := func(n int) {
		t.Helper()
		for i := range n {
			state := []string{"started", "stopped"}[i%2]
			if err := e.Store.AppendLog("window", projectEvidenceTime, "source", state); err != nil {
				t.Fatal(err)
			}
		}
		p := mustProject(t, e, "window")
		p.markDirty()
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	appendStates(projectLogWindow + 2)
	if e.RefreshProjects(ctx, 1) != 1 {
		t.Fatal("first rewrite")
	}
	before := e.projectInput(mustProject(t, e, "window"))
	appendStates(2)
	after := e.projectInput(mustProject(t, e, "window"))
	if before.timelineHash != after.timelineHash || before.cutoff.TimelineThrough == after.cutoff.TimelineThrough {
		t.Fatal("fixture must move the window without changing its contents")
	}
	if e.RefreshProjects(ctx, 1) != 1 {
		t.Fatal("missed the new start and stop events")
	}
}

func TestEffectiveProjectSummaryLimit(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		limit int
	}{{"short", 1800}, {"long", 3000}} {
		t.Run(tc.kind, func(t *testing.T) {
			calls := 0
			reply := fmt.Sprintf(`{"kind":%q,"summary":"# Duplicate\n\n%s","one_line":"Ready","goal":"Ship"}`, tc.kind, strings.Repeat("界", 10000))
			e := testEngine(t, knowledgeReplyModel{reply: reply, call: func(string, string) { calls++ }})
			var logs strings.Builder
			e.Logf = func(format string, args ...any) { fmt.Fprintf(&logs, format, args...) }
			dirtyProject(t, e, "example")
			if err := e.Store.PutSummary(KindProject, "example", strings.Repeat("旧", 9000)); err != nil {
				t.Fatal(err)
			}
			if e.RefreshProjects(context.Background(), 1) != 1 {
				t.Fatal("refresh failed")
			}
			p := mustProject(t, e, "example")
			summary := e.Store.Summary(KindProject, p.Slug)
			want := "# " + p.Name + "\n\n" + strings.Repeat("界", tc.limit-1) + "…\n"
			if summary != want || !strings.Contains(logs.String(), fmt.Sprintf("runes=10000 limit=%d", tc.limit)) {
				t.Fatalf("got %d bytes, logs %s", len(summary), logs.String())
			}
			hash := evidenceHash([]byte(summary))
			if p.FieldCoverage["summary"].ValueHash != hash || p.FieldCoverage["one_line"].SummaryHash != hash {
				t.Fatal("coverage must hash the saved summary")
			}
			p.markDirty()
			if err := e.Store.PutProject(p); err != nil {
				t.Fatal(err)
			}
			if e.RefreshProjects(context.Background(), 1) != 0 || calls != 1 || mustProject(t, e, p.Slug).Dirty {
				t.Fatal("identical evidence should reuse the capped summary")
			}
		})
	}
}
