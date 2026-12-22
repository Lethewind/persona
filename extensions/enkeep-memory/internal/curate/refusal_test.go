package curate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// The hub's refusal, as model.Hub passes it on.
var errDeclined = fmt.Errorf("%w: model.complete: ai: the model declined to answer", model.ErrRefused)

// A refused batch is never split or retried: it is called once and immediately recorded as skipped.
// An unreadable batch still splits in halves down to minRefusedBatch/maxRefusalDepth to recover clean lines.
func TestRefusedBatchIsSplit(t *testing.T) {
	c := &Curator{}
	u := &Unit{Ref: "chats/c1", Meta: kbsrc.Meta{Name: "Synthetic Group"}, Day: "2026-11-03"}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{}}
	for n := 1; n <= 40; n++ {
		d.Shown[n] = true
	}

	// Refusal: strictly 1 call, no halving, immediately skipped.
	run := &store.Run{Counts: map[string]int{}}
	refuseCalls := 0
	err := c.inBatches("daily", u, d, run, func(d triage.Decision, part string) error {
		refuseCalls++
		return errDeclined
	})
	if err != nil {
		t.Fatal(err)
	}
	if refuseCalls != 1 {
		t.Fatalf("refusal calls = %d, want 1 (must not split on refusal)", refuseCalls)
	}
	if len(run.Refusals) != 1 || run.Refusals[0].From != 1 || run.Refusals[0].To != 40 ||
		run.Refusals[0].Outcome != store.RefusalSkipped || run.Refusals[0].Reason != "ai: the model declined to answer" {
		t.Fatalf("refusals = %+v, want single 1-40 skipped refusal", run.Refusals)
	}
	if run.Counts["daily_refused"] != 1 || run.Counts["daily_refused_skipped"] != 1 || run.Counts["daily_refused_lines"] != 40 {
		t.Errorf("counts %v", run.Counts)
	}

	// Unreadable output: still splits in halves and recovers every clean sub-batch.
	run = &store.Run{Counts: map[string]int{}}
	var read []int
	parts := map[string]bool{}
	err = c.inBatches("daily", u, d, run, func(d triage.Decision, part string) error {
		if d.Shown[17] {
			return &model.UnreadableOutputError{Message: "cut off at max_tokens"}
		}
		parts[part] = true
		read = append(read, shownLines(d)...)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(read)
	var want []int
	for n := 1; n <= 40; n++ {
		if n < 16 || n > 20 {
			want = append(want, n)
		}
	}
	if !slices.Equal(read, want) {
		t.Fatalf("read %v, want every line but 16–20", read)
	}
	for _, p := range []string{"1-10", "11-15", "21-40"} {
		if !parts[p] {
			t.Errorf("no batch %s (got %v)", p, parts)
		}
	}
	var got []string
	for _, r := range run.Refusals {
		got = append(got, fmt.Sprintf("%d-%d %s", r.From, r.To, r.Outcome))
	}
	if w := []string{"1-40 split", "1-20 split", "11-20 split", "16-20 skipped"}; !slices.Equal(got, w) {
		t.Fatalf("unreadable splits %v, want %v", got, w)
	}
	if run.Counts["daily_refused"] != 0 || run.Counts["daily_refused_skipped"] != 0 {
		t.Errorf("unreadable splits polluted refusal counts: %v", run.Counts)
	}

	// Any other error is the caller's: not split, not skipped.
	run = &store.Run{Counts: map[string]int{}}
	calls := 0
	err = c.inBatches("daily", u, d, run, func(triage.Decision, string) error { calls++; return model.ErrUnavailable })
	if !errors.Is(err, model.ErrUnavailable) || calls != 1 || len(run.Refusals) != 0 {
		t.Fatalf("an unavailable model: %v after %d calls, %d refusals", err, calls, len(run.Refusals))
	}
}

// A refused unit is skipped in one call without splitting, while other normal units on the same day
// are still digested and recorded normally.
func TestDailyRefusalKeepsTheRest(t *testing.T) {
	m := &stub.Model{}
	declinedCalls := 0
	declines := stub.Scripted(func(r model.Request) (string, error) {
		if (r.Step == "daily" || r.Step == "memory") && strings.Contains(r.User, "限流上限") {
			declinedCalls++
			return "", errDeclined
		}
		resp, err := m.Complete(context.Background(), r)
		return resp.Text, err
	})
	c, _ := newCurator(t, declines, "shadow")
	c.Live = &Live{}
	run, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatal(err)
	}
	if declinedCalls != 1 {
		t.Fatalf("declinedCalls = %d, want 1 (must not split or retry refused unit)", declinedCalls)
	}
	var atlas []store.Refusal
	for _, r := range run.Refusals {
		if r.Unit == "chats/lark-grp-atlas" && r.Step == "daily" {
			atlas = append(atlas, r)
		}
	}
	if len(atlas) != 1 || atlas[0].Outcome != store.RefusalSkipped || atlas[0].From != 3 || atlas[0].To != 7 {
		t.Fatalf("Orchard refusals: %+v, want single skipped 3-7", atlas)
	}
	if run.Counts["digested"] == 0 || run.Counts["digest_errors"] != 0 {
		t.Errorf("the other units: %v", run.Counts)
	}
	for _, s := range []string{"## 模型拒答", "chats/lark-grp-atlas", "Orchard 项目群", "3–7（5 行）", "ai: the model declined to answer", "跳过"} {
		if !strings.Contains(run.Report, s) {
			t.Errorf("the report does not say %q:\n%s", s, run.Report)
		}
	}
	// The health page's snapshot has them.
	if s := c.Live.Snapshot(); s == nil || s.Daily == nil || s.Daily.Period != "2026-11-03" || len(s.Daily.Refusals) != len(run.Refusals) || s.Daily.Skipped != 5 {
		t.Fatalf("snapshot: %+v", s)
	}
	// Again: the already-digested units are unchanged.
	calls := m.Calls["daily"]
	again, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatal(err)
	}
	if m.Calls["daily"] != calls || again.Counts["digest_unchanged"] == 0 {
		t.Errorf("parts digested again: %d → %d calls, %v", calls, m.Calls["daily"], again.Counts)
	}
	// Forgetting the source takes its refusals and their report lines with it.
	if _, err := c.Forget("lark"); err != nil {
		t.Fatal(err)
	}
	for _, r := range c.St.S.Runs {
		if slices.ContainsFunc(r.Refusals, func(x store.Refusal) bool { return strings.HasPrefix(x.Unit, "chats/lark-") }) ||
			strings.Contains(r.Report, "chats/lark-grp-atlas") {
			t.Fatalf("a forgotten source's refusal is still there: %+v\n%s", r.Refusals, r.Report)
		}
	}
	if s := c.Live.Snapshot(); slices.ContainsFunc(s.Daily.Refusals, func(x store.Refusal) bool { return strings.HasPrefix(x.Unit, "chats/lark-") }) {
		t.Fatalf("the snapshot still has a forgotten source's refusal: %+v", s.Daily.Refusals)
	}
}

// A declined triage call sends the unit to the weekly pass, as when the model is down, and says why.
func TestTriageRefusal(t *testing.T) {
	m := &stub.Model{}
	declines := stub.Scripted(func(r model.Request) (string, error) {
		if r.Step == "triage" {
			return "", errDeclined
		}
		resp, err := m.Complete(context.Background(), r)
		return resp.Text, err
	})
	c, _ := newCurator(t, declines, "shadow")
	run, err := c.RunDaily(context.Background(), "2026-11-03", false)
	if err != nil {
		t.Fatal(err)
	}
	if run.Counts["triage_refused"] == 0 || !slices.ContainsFunc(run.Refusals, func(r store.Refusal) bool {
		return r.Step == "triage" && r.Outcome == store.RefusalWeekly
	}) {
		t.Fatalf("triage refusals: %v %+v", run.Counts, run.Refusals)
	}
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
