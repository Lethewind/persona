package kb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

var projectEvidenceTime = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

func projectViews(t *testing.T, e *Engine, id string) (Entry, *Detail) {
	t.Helper()
	detail, err := e.Get(KindProject, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range e.List(KindProject, "") {
		if row.ID == id {
			if !reflect.DeepEqual(row.Freshness, detail.Freshness) || !reflect.DeepEqual(row.Sources, detail.Sources) || row.ProjectMode != detail.ProjectMode {
				t.Fatalf("list and detail disagree: %+v / %+v", row, detail)
			}
			return row, detail
		}
	}
	t.Fatalf("%s is missing from the list", id)
	return Entry{}, nil
}

func projectUpdateOK(t *testing.T, e *Engine, id string, u Update) {
	t.Helper()
	if _, err := e.Apply(KindProject, id, u); err != nil {
		t.Fatal(err)
	}
}

func projectSourceUpdateOK(t *testing.T, e *Engine, id string, u UserUpdate) {
	t.Helper()
	if _, err := e.ApplyUser(KindProject, id, u); err != nil {
		t.Fatal(err)
	}
}

func fieldReview(t *testing.T, f kbwire.ProjectFieldFreshness, reason string, count int) {
	t.Helper()
	if f.ReviewReason != reason || f.NeedsReview != (reason != "") || f.UncoveredEvidenceCount == nil || *f.UncoveredEvidenceCount != count {
		t.Fatalf("want reason %q and %d uncovered evidence units, got %+v", reason, count, f)
	}
}

func TestProjectCoverageAfterLockedAndPartialRefresh(t *testing.T) {
	ctx := context.Background()
	model := &scriptModel{replies: []string{
		`{"summary":"Two items pending","one_line":"Pending"}`,
		`{"summary":"All items delivered","one_line":"Delivered"}`,
		`{"one_line":"Delivered again"}`,
	}}
	e := testEngine(t, model)
	projectUpdateOK(t, e, "example", Update{Log: "Two items pending"})
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}
	firstRow, first := projectViews(t, e, "example")
	firstSummary, firstLine := first.Freshness.Fields["summary"], first.Freshness.Fields["one_line"]
	fieldReview(t, firstSummary, "", 0)
	fieldReview(t, firstLine, "", 0)
	if !reflect.DeepEqual(firstSummary.Cutoff, firstLine.Cutoff) || firstSummary.Writer != "persona" || firstSummary.Source != "kb.project" {
		t.Fatalf("initial coverage: %+v", first.Freshness)
	}
	// Submitting the same bytes adds the hold without changing the value or its provenance.
	projectUpdateOK(t, e, "example", Update{Summary: first.Summary})
	projectUpdateOK(t, e, "example", Update{Log: "All items delivered"})
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("locked refresh = %d", n)
	}
	row, after := projectViews(t, e, "example")
	summary, one := after.Freshness.Fields["summary"], after.Freshness.Fields["one_line"]
	fieldReview(t, summary, "new_evidence", 1)
	fieldReview(t, one, "", 0)
	p, _ := e.Store.Project("example")
	if after.Summary != first.Summary || row.OneLine != "Delivered" || p.Dirty || !taggingFieldLocked(&p.Tagging, "summary") ||
		!reflect.DeepEqual(summary.Cutoff, firstSummary.Cutoff) || summary.LockReason != "field_locked" || summary.ReviewBy != "user" ||
		one.Cutoff.TimelineThrough <= summary.Cutoff.TimelineThrough || row.Updated.Before(firstRow.Updated) {
		t.Fatalf("locked summary changed or gap lost: %+v / %+v / %+v", p, summary, one)
	}

	// Use a second unlocked project to prove an omitted output cannot advance its cutoff.
	e = testEngine(t, &scriptModel{replies: []string{model.replies[0], model.replies[2]}})
	projectUpdateOK(t, e, "partial", Update{Log: "First item"})
	e.RefreshProjects(ctx, 1)
	_, first = projectViews(t, e, "partial")
	projectUpdateOK(t, e, "partial", Update{Log: "Second item"})
	e.RefreshProjects(ctx, 1)
	_, after = projectViews(t, e, "partial")
	fieldReview(t, after.Freshness.Fields["summary"], "new_evidence", 1)
	fieldReview(t, after.Freshness.Fields["one_line"], "", 0)
	if after.Summary != first.Summary || !reflect.DeepEqual(after.Freshness.Fields["summary"].Cutoff, first.Freshness.Fields["summary"].Cutoff) {
		t.Fatalf("partial output changed summary coverage: %+v", after.Freshness)
	}
}

func TestProjectCoverageSurvivesFailureAndReopen(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, &scriptModel{replies: []string{`{"summary":"First","one_line":"First line"}`}})
	projectUpdateOK(t, e, "example", Update{Log: "First evidence"})
	e.RefreshProjects(ctx, 1)
	_, first := projectViews(t, e, "example")
	for i := range projectLogWindow + 3 {
		// Identical times and even repeated text still occupy different positions.
		if err := e.Store.AppendLog("example", projectEvidenceTime, "example", fmt.Sprintf("New detail %d", i%2)); err != nil {
			t.Fatal(err)
		}
	}
	projectUpdateOK(t, e, "example", Update{Log: "Queue refresh"})
	failed := &failingModel{err: errors.New("synthetic model failure")}
	e.Model = failed
	if n := e.RefreshProjects(ctx, 1); n != 0 || failed.calls != 1 {
		t.Fatalf("refresh = %d, model calls = %d", n, failed.calls)
	}
	p, _ := e.Store.Project("example")
	p.Dirty = false
	if err := e.Store.writeProjectReplayMetadata(p); err != nil { // the mark cleared as a rewrite clears it
		t.Fatal(err)
	}
	store, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: store}
	_, after := projectViews(t, e, "example")
	for _, field := range []string{"summary", "one_line"} {
		view := after.Freshness.Fields[field]
		fieldReview(t, view, "new_evidence", projectLogWindow+4)
		if !reflect.DeepEqual(view.Cutoff, first.Freshness.Fields[field].Cutoff) || after.Freshness.TimelineEnd <= view.Cutoff.TimelineThrough {
			t.Fatalf("%s cutoff advanced after failure or metadata edit: %+v", field, view)
		}
	}
	// A successful retry covers the supplied tail; its start remains visible
	// so the caller can see the earlier entries were outside this model input.
	e.Model = &scriptModel{replies: []string{`{"summary":"Second","one_line":"Second line"}`}}
	if err := e.refreshProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	_, after = projectViews(t, e, "example")
	summary, one := after.Freshness.Fields["summary"], after.Freshness.Fields["one_line"]
	if !reflect.DeepEqual(summary.Cutoff, one.Cutoff) || !summary.Cutoff.TimelineTruncated || summary.Cutoff.TimelineFrom <= first.Freshness.TimelineEnd ||
		summary.Cutoff.TimelineThrough != after.Freshness.TimelineEnd {
		t.Fatalf("incorrect retry window: %+v", after.Freshness)
	}
}

func TestProjectManualSummaryAndUnknownHistoricalWriter(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, &scriptModel{replies: []string{`{"summary":"Ignored automatic summary","one_line":"Reviewed one line"}`}})
	p := &Project{Slug: "historical", Name: "Historical", OneLine: "Original one line",
		Tagging: Tagging{LockedFields: []string{"summary", "one_line"}}}
	if err := e.Store.PutProject(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.Store.Path(KindProject, p.Slug, "summary.md"), []byte("Original summary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	projectUpdateOK(t, e, p.Slug, Update{Log: "Older conclusion needs review"})
	_, before := projectViews(t, e, p.Slug)
	for _, field := range []string{"summary", "one_line"} {
		view := before.Freshness.Fields[field]
		fieldReview(t, view, "coverage_unknown", 1)
		if view.Writer != "" || view.Cutoff != nil || view.ReviewBy != "user" {
			t.Fatalf("invented historical provenance: %+v", view)
		}
	}
	projectUpdateOK(t, e, p.Slug, Update{Summary: "Updated by the owner", Lock: new(false)})
	e.RefreshProjects(ctx, 1)
	row, after := projectViews(t, e, p.Slug)
	one := after.Freshness.Fields["one_line"]
	fieldReview(t, one, "summary_edited", 1)
	summary := after.Freshness.Fields["summary"]
	if row.OneLine != p.OneLine || after.Summary != "Updated by the owner\n" || one.ReviewBy != "user" || one.Writer != "" ||
		summary.Writer != "user" || summary.Source != "kb.update" || summary.Cutoff != nil || summary.LockReason != "field_locked" {
		t.Fatalf("manual edit or legacy lock missing: %+v / %+v", row, after)
	}
	projectUpdateOK(t, e, "unlocked", Update{Log: "First evidence"})
	e.RefreshProjects(ctx, 1)
	old, _ := projectViews(t, e, "unlocked")
	projectUpdateOK(t, e, "unlocked", Update{Summary: "Owner version"})
	_, after = projectViews(t, e, "unlocked")
	one = after.Freshness.Fields["one_line"]
	fieldReview(t, one, "summary_edited", 0)
	if one.ReviewBy != "persona" || !reflect.DeepEqual(one.Cutoff, old.Freshness.Fields["one_line"].Cutoff) {
		t.Fatalf("manual edit changed derived coverage: %+v", one)
	}
	e.RefreshProjects(ctx, 1)
	_, after = projectViews(t, e, "unlocked")
	fieldReview(t, after.Freshness.Fields["one_line"], "", 0)
}

func TestProjectReferenceOnlyEnforcesWritesAfterReopen(t *testing.T) {
	e := testEngine(t, nil)
	projectUpdateOK(t, e, "example", Update{Summary: "Old summary", Log: "Old detail", Goal: "Old goal"})
	p, _ := e.Store.Project("example")
	frozen := e.projectInput(p)
	ref := referenceOnly
	projectSourceUpdateOK(t, e, "example", UserUpdate{ProjectMode: &ref, SourceURLs: []string{"https://example.org/guide"}, Update: Update{Aliases: []string{"Guide"}}})
	store, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	e.Store = store
	model := &scriptModel{replies: []string{`{"summary":"Do not store","one_line":"Do not store"}`}}
	e.Model = model
	var logs []string
	e.Logf = func(f string, args ...any) { logs = append(logs, fmt.Sprintf(f, args...)) }
	if err := e.commitProject(p, frozen, projectDigest{Summary: "Do not store", OneLine: "Do not store"}); !errors.Is(err, ErrReferenceOnly) {
		t.Fatalf("in-flight refresh was not refused: %v", err)
	}
	if n := e.RefreshProjects(context.Background(), 1); n != 0 || model.calls != 0 {
		t.Fatalf("reference-only project called the model: %d / %d", n, model.calls)
	}
	c := &Chat{ID: "example-thread", Name: "Example thread"}
	if err := store.PutChat(c); err != nil {
		t.Fatal(err)
	}
	if id := e.evolveProject("Guide", "long", []string{"Generated alias"}, "Generated role", c, true, "Do not store", projectEvidenceTime); id != "example" {
		t.Fatalf("could not route using the alias: %q", id)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "reference-only") || strings.Contains(logs[0], "Do not store") {
		t.Fatalf("unobservable or payload-bearing refusal: %v", logs)
	}
	for _, err := range []error{
		store.AppendLog("example", projectEvidenceTime, "example", "Do not store"),
		store.PutSummary(KindProject, "example", "Do not store"),
		store.WriteLog("example", []string{"- Do not store"}),
		e.AppendProjectMemory("example", ProjectMemoryRecord{ID: "example-memory", Conclusion: "Do not store"}),
	} {
		if !errors.Is(err, ErrReferenceOnly) {
			t.Fatalf("detail write was not refused: %v", err)
		}
	}
	if _, err := e.Apply(KindProject, "new-id", Update{Name: "example", Summary: "Do not store"}); !errors.Is(err, ErrReferenceOnly) {
		t.Fatalf("name collision bypassed the policy: %v", err)
	}
	if _, err := e.Apply(KindProject, "example", Update{Aliases: []string{"No partial write"}, Log: "Do not store", Summary: "Do not store"}); !errors.Is(err, ErrReferenceOnly) || !strings.Contains(err.Error(), "log, summary") {
		t.Fatalf("mixed update was not refused with both fields: %v", err)
	}
	if _, err := e.ApplyExtension(KindProject, "example", Update{Summary: "Do not store"}, ExtensionWrite{Extension: "example"}); !errors.Is(err, ErrReferenceOnly) {
		t.Fatalf("extension bypassed the boundary: %v", err)
	}
	row, after := projectViews(t, e, "example")
	current, _ := store.Project("example")
	if row.ProjectMode != ref || row.OneLine != "" || after.Summary != "Old summary\n" || len(after.Log) != 1 ||
		!strings.Contains(after.Log[0], "Old detail") || current.Goal != "Old goal" || !taggingFieldLocked(&current.Tagging, "summary") ||
		!slices.Equal(current.Aliases, []string{"Guide"}) || !slices.Equal(current.Chats, []string{c.ID}) {
		t.Fatalf("reference-only history or routing changed: %+v / %+v", current, after)
	}
	projectSourceUpdateOK(t, e, "example", UserUpdate{ProjectMode: new("full")})
	projectUpdateOK(t, e, "example", Update{Log: "New permitted detail"})
	_, after = projectViews(t, e, "example")
	if after.ProjectMode != "" || len(after.Log) != 2 || !strings.Contains(after.Log[1], "New permitted detail") {
		t.Fatalf("reference-only policy could not be reversed: %+v", after)
	}
}

func TestProjectAckTimelineAdvancesLockedSummaryCoverage(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, &scriptModel{replies: []string{`{"summary":"First summary","one_line":"First line"}`}})
	projectUpdateOK(t, e, "ack", Update{Log: "First evidence"})
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}
	_, first := projectViews(t, e, "ack")
	firstSummary := first.Freshness.Fields["summary"]
	if firstSummary.Cutoff == nil || firstSummary.NeedsReview {
		t.Fatalf("expected clean locked-ready coverage, got %+v", first.Freshness)
	}
	beforeBody := first.Summary

	// Lock the summary without changing its bytes, then add newer timeline evidence.
	projectUpdateOK(t, e, "ack", Update{Summary: beforeBody})
	projectUpdateOK(t, e, "ack", Update{Log: "Second evidence"})
	_, after := projectViews(t, e, "ack")
	fieldReview(t, after.Freshness.Fields["summary"], "new_evidence", 1)
	p, _ := e.Store.Project("ack")
	if !taggingFieldLocked(&p.Tagging, "summary") {
		t.Fatal("summary is not locked")
	}

	timeline := e.Store.projectTimeline(p, false)
	ackThrough := timeline.end
	if ackThrough <= firstSummary.Cutoff.TimelineThrough {
		t.Fatalf("timeline did not advance: %d <= %d", ackThrough, firstSummary.Cutoff.TimelineThrough)
	}
	if _, err := e.ApplyUser(KindProject, "ack", UserUpdate{
		AckTimelineThrough: &ackThrough, AckTimelineHash: after.Freshness.TimelineHash,
		NotOwner: true, SensitiveCategories: []string{"finance"},
	}); err != nil {
		t.Fatalf("ack: %v", err)
	}
	p, _ = e.Store.Project("ack")
	rec := p.FieldCoverage["summary"]
	if rec.Cutoff == nil || rec.Cutoff.TimelineThrough != ackThrough || rec.TimelineHash == "" {
		t.Fatalf("summary coverage did not advance: %+v", rec)
	}
	if got := e.Store.Summary(KindProject, "ack"); got != beforeBody {
		t.Fatalf("summary body changed: %q != %q", got, beforeBody)
	}
	_, after = projectViews(t, e, "ack")
	view := after.Freshness.Fields["summary"]
	if view.NeedsReview || view.ReviewReason != "" || view.UncoveredEvidenceCount == nil || *view.UncoveredEvidenceCount != 0 {
		t.Fatalf("ack did not drain the pending evidence: %+v", view)
	}
	if view.LockReason != "field_locked" || view.ReviewBy != "user" {
		t.Fatalf("ack changed the lock: %+v", view)
	}

	// Newer evidence makes it need review again.
	projectUpdateOK(t, e, "ack", Update{Log: "Third evidence"})
	_, after = projectViews(t, e, "ack")
	fieldReview(t, after.Freshness.Fields["summary"], "new_evidence", 1)
}

func TestProjectAckTimelineRejectsInvalidAndOutOfRange(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, &scriptModel{replies: []string{`{"summary":"First summary","one_line":"First line"}`}})
	projectUpdateOK(t, e, "ack", Update{Log: "First evidence"})
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}
	_, first := projectViews(t, e, "ack")
	projectUpdateOK(t, e, "ack", Update{Summary: first.Summary})
	projectUpdateOK(t, e, "ack", Update{Log: "Second evidence"})
	p, _ := e.Store.Project("ack")
	timeline := e.Store.projectTimeline(p, false)
	rec := p.FieldCoverage["summary"]
	logBytes, err := os.ReadFile(e.Store.Path(KindProject, "ack", "log.md"))
	if err != nil {
		t.Fatal(err)
	}
	prefixHash := evidenceHash(logBytes[:rec.Cutoff.TimelineThrough])

	tests := []struct {
		name string
		kind string
		id   string
		uu   UserUpdate
		want string
	}{
		{"non-project", KindChat, "ack", UserUpdate{AckTimelineThrough: new(int64(1))}, "ack_timeline_through applies to projects only"},
		{"negative", KindProject, "ack", UserUpdate{AckTimelineThrough: new(int64(-1))}, "must be a positive byte offset"},
		{"zero", KindProject, "ack", UserUpdate{AckTimelineThrough: new(int64(0))}, "must be a positive byte offset"},
		{"backwards", KindProject, "ack", UserUpdate{AckTimelineThrough: new(rec.Cutoff.TimelineThrough - 1), AckTimelineHash: evidenceHash(logBytes[:rec.Cutoff.TimelineThrough-1])}, "must not move the summary coverage backwards"},
		{"idempotent", KindProject, "ack", UserUpdate{AckTimelineThrough: &rec.Cutoff.TimelineThrough, AckTimelineHash: prefixHash}, ""},
		{"past-end", KindProject, "ack", UserUpdate{AckTimelineThrough: new(timeline.end + 10)}, "is outside the project timeline"},
		{"mid-line", KindProject, "ack", UserUpdate{AckTimelineThrough: new(rec.Cutoff.TimelineThrough + 1), AckTimelineHash: evidenceHash(logBytes[:rec.Cutoff.TimelineThrough+1])}, "is not the end of a timeline entry"},
		{"with-summary", KindProject, "ack", UserUpdate{AckTimelineThrough: &timeline.end, Update: Update{Summary: "changed"}}, "cannot be combined with other fields"},
		{"with-log", KindProject, "ack", UserUpdate{AckTimelineThrough: &timeline.end, Update: Update{Log: "changed"}}, "cannot be combined with other fields"},
		{"with-unmerge", KindProject, "ack", UserUpdate{AckTimelineThrough: &timeline.end, Unmerge: true}, "cannot be combined with other fields"},
		{"lock-lists", KindProject, "ack", UserUpdate{AckTimelineThrough: &timeline.end, LockLists: new(true)}, "cannot be combined with other fields"},
		{"lock-lists-false", KindProject, "ack", UserUpdate{AckTimelineThrough: &timeline.end, LockLists: new(false)}, "cannot be combined with other fields"},
		{"empty-tags", KindProject, "ack", UserUpdate{AckTimelineThrough: &timeline.end, Update: Update{Tags: []string{}}}, "cannot be combined with other fields"},
		{"without-hash", KindProject, "ack", UserUpdate{AckTimelineThrough: &timeline.end}, "reread the latest project timeline"},
		{"without-offset", KindProject, "ack", UserUpdate{AckTimelineHash: prefixHash}, "requires ack_timeline_through"},
	}
	for _, tc := range tests {
		if _, err := e.ApplyUser(tc.kind, tc.id, tc.uu); err == nil {
			if tc.want != "" {
				t.Fatalf("%s: expected error %q, got nil", tc.name, tc.want)
			}
			continue
		} else if tc.want == "" {
			t.Fatalf("%s: unexpected error: %v", tc.name, err)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error %q does not contain %q", tc.name, err, tc.want)
		}
	}

	// A project without a recorded summary cursor cannot ack.
	projectUpdateOK(t, e, "nocursor", Update{Log: "First evidence"})
	if _, err := e.ApplyUser(KindProject, "nocursor", UserUpdate{AckTimelineThrough: new(int64(1))}); err == nil || !strings.Contains(err.Error(), "requires a locked project summary") {
		t.Fatalf("no-cursor ack error = %v", err)
	}
}

func TestProjectAckTimelineEstablishesLegacyLockedSummaryCoverage(t *testing.T) {
	e := testEngine(t, &scriptModel{replies: []string{}})
	at := projectEvidenceTime

	// Absent coverage: a legacy locked summary whose meta has no field_coverage record at all.
	legacy := &Project{Slug: "legacy", Name: "Legacy", Status: "active",
		Tagging: Tagging{LockedFields: []string{"summary"}}}
	if err := e.Store.PutProject(legacy); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.Store.Path(KindProject, "legacy", "summary.md"), []byte("Legacy summary\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.AppendLog("legacy", at, "source", "Old evidence"); err != nil {
		t.Fatal(err)
	}
	_, before := projectViews(t, e, "legacy")
	fieldReview(t, before.Freshness.Fields["summary"], "coverage_unknown", 1)
	p, _ := e.Store.Project("legacy")
	through, hash := before.Freshness.TimelineEnd, before.Freshness.TimelineHash
	if _, err := e.ApplyUser(KindProject, "legacy", UserUpdate{AckTimelineThrough: &through, AckTimelineHash: hash}); err != nil {
		t.Fatalf("legacy absent coverage ack: %v", err)
	}
	p, _ = e.Store.Project("legacy")
	rec := p.FieldCoverage["summary"]
	if rec.Cutoff == nil || rec.Cutoff.TimelineFrom != 0 || rec.Cutoff.TimelineThrough != through || rec.TimelineHash == "" || rec.ValueHash == "" {
		t.Fatalf("legacy coverage not established: %+v", rec)
	}
	if got := e.Store.Summary(KindProject, "legacy"); got != "Legacy summary\n" {
		t.Fatalf("legacy summary body changed: %q", got)
	}
	_, after := projectViews(t, e, "legacy")
	fieldReview(t, after.Freshness.Fields["summary"], "", 0)

	// Reopen and replay the same ack: the established cursor survives and the replay is an idempotent no-op.
	store, err := NewStore(e.Store.Dir)
	if err != nil {
		t.Fatal(err)
	}
	e = &Engine{Store: store}
	_, reopened := projectViews(t, e, "legacy")
	fieldReview(t, reopened.Freshness.Fields["summary"], "", 0)
	if _, err := e.ApplyUser(KindProject, "legacy", UserUpdate{AckTimelineThrough: &through, AckTimelineHash: hash}); err != nil {
		t.Fatalf("idempotent replay after reopen: %v", err)
	}
	p, _ = e.Store.Project("legacy")
	if rec := p.FieldCoverage["summary"]; rec.Cutoff == nil || rec.Cutoff.TimelineThrough != through {
		t.Fatalf("replay changed the cursor: %+v", rec)
	}

	// Manual summary coverage: a locked summary with a field record whose cutoff is nil.
	e = testEngine(t, &scriptModel{replies: []string{}})
	projectUpdateOK(t, e, "manual", Update{Summary: "Manual summary"})
	projectUpdateOK(t, e, "manual", Update{Log: "First evidence"})
	p, _ = e.Store.Project("manual")
	if rec := p.FieldCoverage["summary"]; rec.Cutoff != nil || !taggingFieldLocked(&p.Tagging, "summary") {
		t.Fatalf("manual summary setup is wrong: %+v", rec)
	}
	_, manual := projectViews(t, e, "manual")
	through, hash = manual.Freshness.TimelineEnd, manual.Freshness.TimelineHash
	if _, err := e.ApplyUser(KindProject, "manual", UserUpdate{AckTimelineThrough: &through, AckTimelineHash: hash}); err != nil {
		t.Fatalf("manual nil-cutoff ack: %v", err)
	}
	p, _ = e.Store.Project("manual")
	if rec := p.FieldCoverage["summary"]; rec.Cutoff == nil || rec.Cutoff.TimelineThrough != through || rec.ValueHash == "" {
		t.Fatalf("manual nil-cutoff coverage not established: %+v", rec)
	}
	if got := e.Store.Summary(KindProject, "manual"); got != "Manual summary\n" {
		t.Fatalf("manual summary body changed: %q", got)
	}
	_, after = projectViews(t, e, "manual")
	fieldReview(t, after.Freshness.Fields["summary"], "", 0)
}

func TestProjectAckTimelineAfterRezone(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, &scriptModel{replies: []string{
		`{"summary":"Original summary","one_line":"Original line"}`,
		`{"summary":"Background rewrite","one_line":"Refreshed line"}`,
	}})
	shanghaiZone := zone(t, "Asia/Shanghai")
	if _, err := e.Store.Rezone(shanghaiZone); err != nil {
		t.Fatal(err)
	}
	projectUpdateOK(t, e, "ack-rezone", Update{Pinned: new("Independent source"), Log: "Initial evidence"})
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}
	_, initial := projectViews(t, e, "ack-rezone")
	projectUpdateOK(t, e, "ack-rezone", Update{Summary: initial.Summary})
	projectUpdateOK(t, e, "ack-rezone", Update{Log: "Reviewed evidence"})
	ack := func(freshness *kbwire.ProjectFreshness) {
		t.Helper()
		if _, err := e.ApplyUser(KindProject, "ack-rezone", UserUpdate{AckTimelineThrough: &freshness.TimelineEnd, AckTimelineHash: freshness.TimelineHash}); err != nil {
			t.Fatalf("acknowledge through %d: %v", freshness.TimelineEnd, err)
		}
	}
	_, shanghai := projectViews(t, e, "ack-rezone")
	ack(shanghai.Freshness)
	logPath := e.Store.Path(KindProject, "ack-rezone", "log.md")
	shanghaiLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if moved, err := e.Store.Rezone(time.UTC); moved != 1 || err != nil {
		t.Fatalf("rezone moved %d timelines: %v", moved, err)
	}
	_, utc := projectViews(t, e, "ack-rezone")
	if utc.Freshness.TimelineEnd >= shanghai.Freshness.TimelineEnd {
		t.Fatalf("expected shorter UTC timeline, got %d after %d", utc.Freshness.TimelineEnd, shanghai.Freshness.TimelineEnd)
	}
	utcSummary := utc.Freshness.Fields["summary"]
	fieldReview(t, utcSummary, "", 0)
	fieldReview(t, utc.Freshness.Fields["one_line"], "new_evidence", 1)
	if !reflect.DeepEqual(initial.Freshness.Fields["summary"].Cutoff.Sources, utcSummary.Cutoff.Sources) {
		t.Fatalf("rezone changed source coverage: %+v", utcSummary.Cutoff)
	}
	ack(utc.Freshness)

	if err := os.WriteFile(logPath, shanghaiLog, 0o600); err != nil {
		t.Fatal(err)
	}
	if moved, err := e.Store.Rezone(shanghaiZone); moved != 0 || err != nil {
		t.Fatalf("restore original timeline after interrupted rewrite: moved %d, %v", moved, err)
	}
	_, interrupted := projectViews(t, e, "ack-rezone")
	fieldReview(t, interrupted.Freshness.Fields["summary"], "", 0)
	ack(shanghai.Freshness)
	if moved, err := e.Store.Rezone(time.UTC); moved != 1 || err != nil {
		t.Fatalf("retry rezone moved %d timelines: %v", moved, err)
	}

	projectUpdateOK(t, e, "ack-rezone", Update{Log: "New UTC evidence"})
	_, pending := projectViews(t, e, "ack-rezone")
	fieldReview(t, pending.Freshness.Fields["summary"], "new_evidence", 1)
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("refresh after append = %d", n)
	}
	_, refreshed := projectViews(t, e, "ack-rezone")
	fieldReview(t, refreshed.Freshness.Fields["summary"], "new_evidence", 1)
	ack(refreshed.Freshness)
	_, done := projectViews(t, e, "ack-rezone")
	fieldReview(t, done.Freshness.Fields["summary"], "", 0)
	if done.Summary != initial.Summary || done.Freshness.Fields["summary"].LockReason != "field_locked" {
		t.Fatalf("locked summary changed: %q, %+v", done.Summary, done.Freshness.Fields["summary"])
	}
}

func TestProjectAckAndRezonePreservePendingReplay(t *testing.T) {
	e := testEngine(t, nil)
	store := e.Store
	const slug, opID = "reviewed", "reviewed-project-edit"
	if _, err := store.Rezone(zone(t, "Asia/Shanghai")); err != nil {
		t.Fatal(err)
	}
	projectUpdateOK(t, e, slug, Update{Summary: "Locked summary"})
	update := UserUpdate{OpID: opID, Update: Update{Goal: "Earlier goal", Log: "Reviewed evidence"}}
	if _, err := e.ApplyUser(KindProject, slug, update); err != nil {
		t.Fatal(err)
	}
	var receipt opReplayEntry
	if found, err := readRegularJSONStrict(store.replayPath(opID), &receipt); err != nil || !found || !receipt.Completed {
		t.Fatalf("completed replay receipt: found %t, receipt %+v, err %v", found, receipt, err)
	}
	receipt.Completed, receipt.Result = false, ""
	if err := saveOpReplay(store.replayPath(opID), receipt); err != nil {
		t.Fatal(err)
	}
	projectUpdateOK(t, e, slug, Update{Goal: "Later goal"})
	_, reviewed := projectViews(t, e, slug)
	ack := UserUpdate{AckTimelineThrough: &reviewed.Freshness.TimelineEnd, AckTimelineHash: reviewed.Freshness.TimelineHash}
	if _, err := e.ApplyUser(KindProject, slug, ack); err != nil {
		t.Fatal(err)
	}
	meta := store.entityPath(KindProject, slug)
	assertReplayStep(t, meta, opID, replayPrimary, true)
	if moved, err := store.Rezone(time.UTC); err != nil || moved != 1 {
		t.Fatalf("rezone moved %d timelines: %v", moved, err)
	}
	assertReplayStep(t, meta, opID, replayPrimary, true)
	log, err := os.ReadFile(store.path(KindProject, slug, "log.md"))
	if err != nil || !bytes.Contains(log, []byte(replayLogMarker+opIDReceiptSum(opID))) {
		t.Fatalf("rezone dropped the keyed timeline marker: %q, %v", log, err)
	}
	reopenReplayStore(t, e)
	for range 2 {
		if got, err := e.ApplyUser(KindProject, slug, update); err != nil || got != slug {
			t.Fatalf("retry keyed update: %q, %v", got, err)
		}
	}
	project, _ := e.Store.Project(slug)
	_, view := projectViews(t, e, slug)
	if project.Goal != "Later goal" || view.Summary != reviewed.Summary ||
		len(view.Log) != 1 || !strings.HasSuffix(view.Log[0], "Reviewed evidence") {
		t.Fatalf("replay changed the reviewed project: %+v, %+v", project, view)
	}
	fieldReview(t, view.Freshness.Fields["summary"], "", 0)
}

func TestProjectAckFencesReservedSummaryReplay(t *testing.T) {
	e := testEngine(t, nil)
	store := e.Store
	const slug, opID = "reviewed", "reserved-summary"
	projectUpdateOK(t, e, slug, Update{Summary: "Locked summary", Log: "Reviewed evidence"})
	update := UserUpdate{OpID: opID, Update: Update{Summary: "Earlier pending summary", Note: "Pending note"}}
	payload, err := replayPayload(KindProject, slug, update)
	if err != nil {
		t.Fatal(err)
	}
	target, err := e.bindReplayProject(slug, update)
	if err != nil {
		t.Fatal(err)
	}
	receipt := opReplayEntry{Version: opReplayVersion, Payload: payload, ProjectTarget: target}
	if err := store.saveInitialReplay(store.replayPath(opID), KindProject, slug, update.Summary, &receipt); err != nil {
		t.Fatal(err)
	}
	edit := replayMetadataEdit{opID: opID, receipt: &receipt}
	before := store.Summary(KindProject, slug)
	if reserved, err := store.reserveReplaySummary(KindProject, slug, edit, []byte(before), []byte(update.Summary+"\n"), true); err != nil || !reserved {
		t.Fatalf("reserve pending summary: %t, %v", reserved, err)
	}
	_, reviewed := projectViews(t, e, slug)
	ack := UserUpdate{AckTimelineThrough: &reviewed.Freshness.TimelineEnd, AckTimelineHash: reviewed.Freshness.TimelineHash}
	if _, err := e.ApplyUser(KindProject, slug, ack); err != nil {
		t.Fatal(err)
	}
	reopenReplayStore(t, e)
	if got, err := e.ApplyUser(KindProject, slug, update); err != nil || got != slug {
		t.Fatalf("retry reserved update: %q, %v", got, err)
	}
	project, _ := e.Store.Project(slug)
	_, view := projectViews(t, e, slug)
	if view.Summary != before || project.Note != update.Note {
		t.Fatalf("replay must preserve the reviewed body and complete pending metadata: %+v, %+v", project, view)
	}
	fieldReview(t, view.Freshness.Fields["summary"], "", 0)
}

func TestProjectAckFencesInitialSummaryReplay(t *testing.T) {
	for _, scenario := range []string{"unchanged", "ack_with_same_body", "ack_after_new_summary", "legacy_initial_receipt"} {
		t.Run(scenario, func(t *testing.T) {
			e := testEngine(t, nil)
			store := e.Store
			const slug, opID = "reviewed", "initial-summary"
			projectUpdateOK(t, e, slug, Update{Summary: "Original locked summary", Log: "Original evidence"})
			update := UserUpdate{OpID: opID, Update: Update{
				Summary: "Pending summary", Note: "Pending note", Log: "Pending evidence",
			}}
			logPath := store.path(KindProject, slug, "log.md")
			restore := blockReplayFile(t, logPath)
			_, err := e.ApplyUser(KindProject, slug, update)
			assertReplayFileBlocked(t, store, opID, logPath, err)
			restore()

			receiptPath := store.replayPath(opID)
			var receipt opReplayEntry
			found, err := readRegularJSONStrict(receiptPath, &receipt)
			generation, _, genErr := readRegularFileStrict(store.summaryGenerationPath(KindProject, slug))
			before := store.Summary(KindProject, slug)
			if err != nil || genErr != nil || !found || receipt.Completed || receipt.Summary == nil ||
				receipt.Summary.BeforeHash != evidenceHash([]byte(before)) || receipt.Summary.BeforeGeneration != string(generation) ||
				receipt.Summary.TargetHash != evidenceHash([]byte(update.Summary+"\n")) {
				t.Fatalf("initial receipt lost its summary baseline: %+v, read errors %v / %v", receipt.Summary, err, genErr)
			}
			assertReplayStep(t, store.entityPath(KindProject, slug), opID, replayPrimary, false)
			if scenario == "legacy_initial_receipt" {
				receipt.Summary = nil
				if err := saveOpReplay(receiptPath, receipt); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "ack_after_new_summary" || scenario == "legacy_initial_receipt" {
				projectUpdateOK(t, e, slug, Update{Summary: "New locked summary"})
			}
			want := update.Summary + "\n"
			var coverage projectFieldRecord
			if scenario != "unchanged" {
				projectUpdateOK(t, e, slug, Update{Log: "New reviewed evidence"})
				_, reviewed := projectViews(t, e, slug)
				projectSourceUpdateOK(t, e, slug, UserUpdate{
					AckTimelineThrough: &reviewed.Freshness.TimelineEnd, AckTimelineHash: reviewed.Freshness.TimelineHash,
				})
				project, _ := store.Project(slug)
				coverage = project.FieldCoverage["summary"]
				want = reviewed.Summary
			}
			reopenReplayStore(t, e)
			for range 2 {
				if got, err := e.ApplyUser(KindProject, slug, update); err != nil || got != slug {
					t.Fatalf("retry pending update: %q, %v", got, err)
				}
			}
			project, _ := e.Store.Project(slug)
			_, view := projectViews(t, e, slug)
			if view.Summary != want || project.Note != update.Note ||
				scenario != "unchanged" && !reflect.DeepEqual(project.FieldCoverage["summary"], coverage) {
				t.Fatalf("retry changed the acknowledged summary or lost metadata: %+v / %+v", view, project)
			}
		})
	}
}

func TestProjectCRLFTimelineHidesReplayMarkerAndKeepsAckBytes(t *testing.T) {
	e := testEngine(t, nil)
	const slug, opID, evidence = "reviewed", "crlf-replay", "Splendid canary evidence"
	projectUpdateOK(t, e, slug, Update{Summary: "Locked summary"})
	update := UserUpdate{OpID: opID, Update: Update{Log: evidence}}
	projectSourceUpdateOK(t, e, slug, update)
	path := e.Store.path(KindProject, slug, "log.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	marker := opIDReceiptSum(opID)
	if !bytes.Contains(raw, []byte(marker)) {
		t.Fatalf("unmarked fixture: %q", raw)
	}
	crlf := bytes.ReplaceAll(raw, []byte("\n"), []byte("\r\n"))
	if err := os.WriteFile(path, crlf, 0o600); err != nil {
		t.Fatal(err)
	}
	_, view := projectViews(t, e, slug)
	if len(view.Log) != 1 || !strings.HasSuffix(strings.TrimSuffix(view.Log[0], "\r"), evidence) ||
		view.Freshness.TimelineEnd != int64(len(crlf)) || view.Freshness.TimelineHash != evidenceHash(crlf) {
		t.Fatalf("projected timeline or its raw-byte identity changed: %+v", view)
	}
	checkSearch := func() {
		t.Helper()
		if hits := e.Search(marker, true, 10); len(hits) != 0 {
			t.Fatalf("search exposed the replay marker: %+v", hits)
		}
		hits := e.Search(evidence, true, 10)
		if len(hits) != 1 || !strings.Contains(hits[0].Line, evidence) || strings.Contains(hits[0].Line, marker) {
			t.Fatalf("search exposed the marker or lost the evidence: %+v", hits)
		}
	}
	checkSearch()
	if err := ageFiles(e.Store.Dir, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(t.Context()); err != nil || !e.Store.SearchIndexReady() {
		t.Fatalf("build search index: %v", err)
	}
	e = &Engine{Store: e.Store}
	checkSearch()
	projectSourceUpdateOK(t, e, slug, UserUpdate{
		AckTimelineThrough: &view.Freshness.TimelineEnd, AckTimelineHash: view.Freshness.TimelineHash,
	})
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, crlf) {
		t.Fatalf("ack changed raw timeline: %q, %v", after, err)
	}
}

func TestProjectAckTimelineRejectsRezoneOffsetCollision(t *testing.T) {
	e := testEngine(t, nil)
	if _, err := e.Store.Rezone(zone(t, "Asia/Shanghai")); err != nil {
		t.Fatal(err)
	}
	const slug = "collision"
	projectUpdateOK(t, e, slug, Update{Summary: "Locked conclusion"})
	const entry = "- 2026-12-11 12:00 · fixture · "
	before := logHeader(zone(t, "Asia/Shanghai")) + strings.Repeat("#", 18) + "\n" +
		entry + strings.Repeat("x", 85-len(logHeader(time.UTC))-len(entry)-1) + "\n"
	if len(before) != 114 {
		t.Fatalf("wrong Shanghai fixture length: %d", len(before))
	}
	path := e.Store.Path(KindProject, slug, "log.md")
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	_, old := projectViews(t, e, slug)
	if old.Freshness.TimelineEnd != 114 {
		t.Fatalf("old offset = %d", old.Freshness.TimelineEnd)
	}
	oldAck := UserUpdate{AckTimelineThrough: &old.Freshness.TimelineEnd, AckTimelineHash: old.Freshness.TimelineHash}
	if _, err := e.ApplyUser(KindProject, slug, oldAck); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.Rezone(time.UTC); err != nil {
		t.Fatal(err)
	}
	_, shortened := projectViews(t, e, slug)
	if shortened.Freshness.TimelineEnd != 85 {
		t.Fatalf("rewritten offset = %d", shortened.Freshness.TimelineEnd)
	}
	if err := e.Store.AppendLog(slug, projectEvidenceTime, "s", "n"); err != nil {
		t.Fatal(err)
	}
	list, collision := projectViews(t, e, slug)
	if collision.Freshness.TimelineEnd != old.Freshness.TimelineEnd ||
		collision.Freshness.TimelineHash == old.Freshness.TimelineHash ||
		list.Freshness.TimelineHash != collision.Freshness.TimelineHash {
		t.Fatalf("collision list/detail did not expose matching fresh tokens: %+v %+v", list.Freshness, collision.Freshness)
	}
	if _, err := e.ApplyUser(KindProject, slug, oldAck); err == nil || !strings.Contains(err.Error(), "reread") {
		t.Fatalf("stale token acknowledged unseen evidence: %v", err)
	}
	_, pending := projectViews(t, e, slug)
	fieldReview(t, pending.Freshness.Fields["summary"], "new_evidence", 1)
	if _, err := e.ApplyUser(KindProject, slug, UserUpdate{
		AckTimelineThrough: &pending.Freshness.TimelineEnd, AckTimelineHash: pending.Freshness.TimelineHash,
	}); err != nil {
		t.Fatal(err)
	}
	_, reviewed := projectViews(t, e, slug)
	fieldReview(t, reviewed.Freshness.Fields["summary"], "", 0)
}

func TestProjectCanonicalDeliveryAcrossViews(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, &scriptModel{replies: []string{`{"summary":"Open","one_line":"Open"}`}})
	sc := SourceChat{ID: "sample-garden-4", Name: "Garden delivery", Kind: "pr", State: "open",
		SourceURL: "https://github.com/Sample/Garden/pull/4"}
	c := &Chat{ID: ChatID("github", sc.ID), Source: "github", SourceID: sc.ID, Kind: "pr", Projects: []string{"delivery"}}
	if err := e.Store.PutChat(c); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Ingest(ctx, named("github"), sc, nil); err != nil {
		t.Fatal(err)
	}
	projectUpdateOK(t, e, "delivery", Update{Chats: []string{c.ID}, Log: "Waiting for source delivery"})
	projectSourceUpdateOK(t, e, "verification", UserUpdate{SourceURLs: []string{"https://github.com/sample/garden/issues/4#issuecomment-1",
		"https://github.com/sample/garden/pull/4?tab=files"}, Update: Update{Log: "Run an environment check", Lock: new(false)}})
	e.RefreshProjects(ctx, 2)
	_, settled := projectViews(t, e, "delivery")
	sc.State, sc.StateAt = "merged", projectEvidenceTime
	if _, err := e.Ingest(ctx, named("github"), sc, nil); err != nil {
		t.Fatal(err)
	}
	a, after := projectViews(t, e, "delivery")
	b, verification := projectViews(t, e, "verification")
	if len(a.Sources) != 1 || len(b.Sources) != 1 || len(verification.Log) != 1 || len(after.Log) != 1 ||
		a.Sources[0].ID != "github:sample/garden#4" || a.Sources[0].ID != b.Sources[0].ID || a.Sources[0].URL != b.Sources[0].URL {
		t.Fatalf("canonical identity or separate views lost: %+v / %+v", a, b)
	}
	for _, source := range []kbwire.ProjectSource{a.Sources[0], b.Sources[0]} {
		if source.DeliveryState != "merged" || source.DeliveryAt == nil || !source.DeliveryAt.Equal(sc.StateAt) || source.EnvironmentVerification != "unverified" {
			t.Fatalf("delivery was conflated with verification: %+v", source)
		}
	}
	fieldReview(t, after.Freshness.Fields["summary"], "new_evidence", 1)
	if !reflect.DeepEqual(settled.Freshness.Fields["summary"].Cutoff, after.Freshness.Fields["summary"].Cutoff) {
		t.Fatal("source delivery moved the summary cutoff")
	}
	if err := e.MergeProjects("delivery", "verification", "same source"); err == nil {
		t.Fatal("shared canonical source allowed an automatic merge")
	}
	projectViews(t, e, "delivery")
	projectViews(t, e, "verification")
}

func TestProjectSourceURLPreservesExistingCoverage(t *testing.T) {
	ctx := context.Background()
	model := &scriptModel{replies: []string{`{"summary":"Delivery pending","one_line":"Pending"}`}}
	e := testEngine(t, model)
	sc := SourceChat{ID: "sample-garden-4", Kind: "pr", State: "open", StateAt: projectEvidenceTime}
	c := &Chat{ID: ChatID("github", sc.ID), Source: "github", SourceID: sc.ID, Kind: sc.Kind,
		State: sc.State, StateAt: sc.StateAt, Projects: []string{"garden"}}
	if err := e.Store.PutChat(c); err != nil {
		t.Fatal(err)
	}
	projectUpdateOK(t, e, "garden", Update{Chats: []string{c.ID}, Log: "Review requested"})
	if n := e.RefreshProjects(ctx, 1); n != 1 {
		t.Fatalf("initial refresh = %d", n)
	}
	_, initial := projectViews(t, e, "garden")
	projectUpdateOK(t, e, "garden", Update{Summary: initial.Summary})
	_, before := projectViews(t, e, "garden")
	beforeSummary := before.Freshness.Fields["summary"]
	if beforeSummary.LockReason != "field_locked" || beforeSummary.Cutoff == nil || len(beforeSummary.Cutoff.Sources) != 1 ||
		beforeSummary.Cutoff.Sources[0].SourceID != "chats/"+c.ID {
		t.Fatalf("expected a locked summary with pre-URL coverage: %+v", beforeSummary)
	}

	sc.SourceURL = "https://github.com/sample/garden/pull/4"
	if _, err := e.Ingest(ctx, named("github"), sc, nil); err != nil {
		t.Fatal(err)
	}
	_, after := projectViews(t, e, "garden")
	if len(after.Freshness.Evidence) != 1 || after.Freshness.Evidence[0].SourceID != "github:sample/garden#4" {
		t.Fatalf("canonical source ID missing from current evidence: %+v", after.Freshness.Evidence)
	}
	for _, field := range []string{"summary", "one_line"} {
		view := after.Freshness.Fields[field]
		fieldReview(t, view, "", 0)
		if !reflect.DeepEqual(view, before.Freshness.Fields[field]) {
			t.Fatalf("%s coverage changed after recording the URL: %+v", field, view)
		}
	}
	if after.Freshness.NeedsReview {
		t.Fatal("recording the URL flagged the project for review")
	}
	if n := e.RefreshProjects(ctx, 1); n != 0 || model.calls != 1 {
		t.Fatalf("recording the URL scheduled a refresh: %d projects, %d total model calls", n, model.calls)
	}

	sc.State, sc.StateAt = "merged", projectEvidenceTime.Add(time.Hour)
	if _, err := e.Ingest(ctx, named("github"), sc, nil); err != nil {
		t.Fatal(err)
	}
	_, merged := projectViews(t, e, "garden")
	fieldReview(t, merged.Freshness.Fields["summary"], "new_evidence", 1)
	fieldReview(t, merged.Freshness.Fields["one_line"], "new_evidence", 1)
}

func TestProjectRefreshCommitsWhenSourceURLIsRecorded(t *testing.T) {
	ctx := context.Background()
	e := testEngine(t, nil)
	sc := SourceChat{ID: "sample-garden-4", Kind: "pr", State: "open", StateAt: projectEvidenceTime,
		SourceURL: "https://github.com/sample/garden/pull/4"}
	c := &Chat{ID: ChatID("github", sc.ID), Source: "github", SourceID: sc.ID, Kind: sc.Kind,
		State: sc.State, StateAt: sc.StateAt, Projects: []string{"garden"}}
	if err := e.Store.PutChat(c); err != nil {
		t.Fatal(err)
	}
	projectUpdateOK(t, e, "garden", Update{Chats: []string{c.ID}, Log: "Review requested"})
	e.Model = knowledgeReplyModel{reply: `{"summary":"Delivery pending","one_line":"Pending"}`, call: func(_, _ string) {
		if _, err := e.Ingest(ctx, named("github"), sc, nil); err != nil {
			t.Fatal(err)
		}
	}}
	e.RefreshProjects(ctx, 1)
	row, detail := projectViews(t, e, "garden")
	if row.OneLine != "Pending" || !strings.Contains(detail.Summary, "Delivery pending") {
		t.Fatalf("refresh was discarded when the URL was recorded: %+v / %q", row, detail.Summary)
	}
	fieldReview(t, detail.Freshness.Fields["summary"], "", 0)
	fieldReview(t, detail.Freshness.Fields["one_line"], "", 0)
}

// A rewrite reads the linked chats summarized most recently, not the first linked (#15308); a message that arrives in a
// linked chat while the model works neither reorders the input nor voids the rewrite.
func TestProjectRewriteReadsTheMostRecentlySummarizedChats(t *testing.T) {
	e := projectMemoryEngine(t, t.TempDir())
	var ids []string
	for i := range 10 {
		id := fmt.Sprintf("lark-c%d", i)
		ids = append(ids, id)
		// Linked oldest first: c0 was summarized on day 0, c9 on day 9; c1 has the newest message but an old summary.
		c := &Chat{ID: id, Source: "lark", SourceID: id, Kind: "group", Name: id, Projects: []string{"p"},
			CompressedAt: projectEvidenceTime.AddDate(0, 0, i), CoveredUntil: projectEvidenceTime.AddDate(0, 0, i), LastAt: projectEvidenceTime.AddDate(0, 0, i)}
		if i == 1 {
			c.LastAt = projectEvidenceTime.AddDate(0, 0, 30)
		}
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
		if err := e.Store.PutSummary(KindChat, id, "summary of "+id); err != nil {
			t.Fatal(err)
		}
	}
	// Never summarized: no summary and no CompressedAt, so it goes last.
	if err := e.Store.PutChat(&Chat{ID: "lark-new", Source: "lark", SourceID: "new", Kind: "group", Name: "new", Projects: []string{"p"},
		LastAt: projectEvidenceTime.AddDate(0, 0, 40)}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{Slug: "p", Name: "P", Status: "active", Chats: append([]string{"lark-new"}, ids...)}); err != nil {
		t.Fatal(err)
	}
	p, _ := e.Store.Project("p")
	in := e.projectInput(p)
	var got []string
	for _, c := range in.Chats {
		got = append(got, c.ID)
	}
	want := []string{"lark-c9", "lark-c8", "lark-c7", "lark-c6", "lark-c5", "lark-c4", "lark-c3", "lark-c2"}
	if !slices.Equal(got, want) {
		t.Fatalf("chats read = %v, want %v", got, want)
	}

	// A new message in a read chat and in an unread one: same input, so a rewrite started before still commits.
	before := summaryInputPrompt(e, p)
	for _, id := range []string{"lark-c9", "lark-c0"} {
		c, _ := e.Store.Chat(id)
		c.LastAt = projectEvidenceTime.AddDate(0, 0, 50)
		c.CoveredUntil = projectEvidenceTime.AddDate(0, 0, -1) // a late backfilled message moves the coverage back
		c.Pending++
		if err := e.Store.PutChat(c); err != nil {
			t.Fatal(err)
		}
	}
	if after := summaryInputPrompt(e, p); after != before {
		t.Fatalf("a new message changed the rewrite's input:\n--- before ---\n%s\n--- after ---\n%s", before, after)
	}

	// The oldest-linked chat summarized anew moves into what is read.
	c0, _ := e.Store.Chat("lark-c0")
	c0.CompressedAt = projectEvidenceTime.AddDate(0, 0, 50)
	if err := e.Store.PutChat(c0); err != nil {
		t.Fatal(err)
	}
	if in := e.projectInput(p); in.Chats[0].ID != "lark-c0" || len(in.Chats) != projectPromptChatsMost {
		t.Fatalf("after c0's new summary: first %s, %d chats", in.Chats[0].ID, len(in.Chats))
	}
}
