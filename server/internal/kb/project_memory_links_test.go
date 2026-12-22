package kb

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProjectMemoryLinksDePollutionAndAcceptedReader(t *testing.T) {
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: st}
	const slug = "alpha-project"
	if err := st.PutProject(&Project{Slug: slug, Name: "Alpha", Kind: "short", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	const (
		fullItem1     = "https://tracker.example.com/item?id=98765&view=detail"
		fullItem2     = "https://tracker.example.com/item?id=55555&view=detail"
		bareItem      = "https://tracker.example.com/item"
		partialItem1  = "https://tracker.example.com/item?id=98765"
		bareDoc       = "https://docs.example.test/doc/spec"
		fullDoc       = "https://docs.example.test/doc/spec?sheet=s1"
		trackedItem1  = "https://tracker.example.com/item?id=98765&view=detail&utm_source=chat&from=from_copylink"
		otherEndpoint = "https://status.example.com/board"
	)

	// 1. Seed accepted record with fullItem1 and bareDoc.
	t1 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	in1 := NewAcceptedProjectMemoryInput("todo-1", "agent-1", t1, "initial outcome", []string{fullItem1, bareDoc}, nil)
	if err := e.SettleAcceptedProjectMemory(slug, in1); err != nil {
		t.Fatal(err)
	}

	gotAccepted := e.AcceptedProjectMemoryLinks(slug, 20)
	if !slices.Equal(gotAccepted, []string{fullItem1, bareDoc}) {
		t.Fatalf("AcceptedProjectMemoryLinks = %v, want [%s %s]", gotAccepted, fullItem1, bareDoc)
	}

	// 2. AppendProjectMemory with truncated URLs must NOT pollute memory.jsonl links,
	//    while preserving distinct full URLs, bare-to-full upgrades, and unrelated URLs.
	if err := e.AppendProjectMemory(slug, ProjectMemoryRecord{
		ID:           "worker-rec-1",
		TodoID:       "todo-2",
		Agent:        "agent-2",
		Type:         ProjectMemoryOutcome,
		Conclusion:   "follow-up work",
		Links:        []string{bareItem, partialItem1, fullItem2, fullDoc, otherEndpoint},
		Verification: ProjectMemoryAgentReported,
		Origin:       OriginAgent,
		RecordedAt:   t1.Add(time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	recs := e.ProjectMemory(slug, 10)
	if len(recs) == 0 || recs[0].ID != "worker-rec-1" {
		t.Fatalf("expected worker-rec-1 newest, got %+v", recs)
	}
	wantWorkerLinks := []string{fullItem2, fullDoc, otherEndpoint}
	if !slices.Equal(recs[0].Links, wantWorkerLinks) {
		t.Fatalf("worker-rec-1 Links = %v, want %v (truncated links must be dropped)", recs[0].Links, wantWorkerLinks)
	}

	// Unaccepted agent_reported links must NOT appear in AcceptedProjectMemoryLinks.
	gotAccepted = e.AcceptedProjectMemoryLinks(slug, 20)
	if !slices.Equal(gotAccepted, []string{fullItem1, bareDoc}) {
		t.Fatalf("agent_reported leaked into AcceptedProjectMemoryLinks: %v", gotAccepted)
	}

	// 3. SettleAcceptedProjectMemory with truncated link in in.links must drop it
	//    and keep distinct full URLs + bare-to-full upgrade.
	t2 := t1.Add(2 * time.Hour)
	in2 := NewAcceptedProjectMemoryInput("todo-2", "agent-2", t2, "accepted follow-up", []string{bareItem, fullDoc}, nil)
	if err := e.SettleAcceptedProjectMemory(slug, in2); err != nil {
		t.Fatal(err)
	}
	recs = e.ProjectMemory(slug, 10)
	if recs[0].Verification != ProjectMemoryAccepted {
		t.Fatalf("expected accepted seal newest, got %+v", recs[0])
	}
	if slices.Contains(recs[0].Links, bareItem) {
		t.Fatalf("truncated bareItem polluted accepted settlement links: %v", recs[0].Links)
	}
	if !slices.Contains(recs[0].Links, fullDoc) || !slices.Contains(recs[0].Links, fullItem2) {
		t.Fatalf("expected fullDoc and fullItem2 preserved in accepted settlement, got %v", recs[0].Links)
	}

	// 4. Superseding an accepted record with a truncated link must preserve the accepted full URL.
	if err := e.AppendProjectMemory(slug, ProjectMemoryRecord{
		ID:           "supersede-accepted-1",
		TodoID:       "todo-1",
		Agent:        "agent-1",
		Type:         ProjectMemoryOutcome,
		Conclusion:   "updated wording",
		Links:        []string{bareItem},
		Verification: ProjectMemoryAccepted,
		Origin:       OriginAgent,
		RecordedAt:   t2.Add(time.Hour).Format(time.RFC3339Nano),
		SupersedesID: "accepted:todo-1:" + t1.Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	recs = e.ProjectMemory(slug, 10)
	if recs[0].ID != "supersede-accepted-1" {
		t.Fatalf("expected supersede-accepted-1 newest, got %+v", recs[0])
	}
	if !slices.Equal(recs[0].Links, []string{fullItem1}) {
		t.Fatalf("superseding accepted record downgraded link: got %v, want [%s]", recs[0].Links, fullItem1)
	}

	// 5. Tracking-param-stripped full link is NOT treated as truncated.
	if err := e.AppendProjectMemory(slug, ProjectMemoryRecord{
		ID:           "tracked-source",
		TodoID:       "todo-3",
		Agent:        "agent-3",
		Type:         ProjectMemoryOutcome,
		Conclusion:   "with tracking",
		Links:        []string{trackedItem1},
		Verification: ProjectMemoryAccepted,
		Origin:       OriginAgent,
		RecordedAt:   t2.Add(2 * time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.AppendProjectMemory(slug, ProjectMemoryRecord{
		ID:           "clean-after-tracked",
		TodoID:       "todo-4",
		Agent:        "agent-4",
		Type:         ProjectMemoryOutcome,
		Conclusion:   "clean link",
		Links:        []string{fullItem1},
		Verification: ProjectMemoryAccepted,
		Origin:       OriginAgent,
		RecordedAt:   t2.Add(3 * time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	recs = e.ProjectMemory(slug, 10)
	if recs[0].ID != "clean-after-tracked" || !slices.Equal(recs[0].Links, []string{fullItem1}) {
		t.Fatalf("tracking-stripped full link was wrongly dropped: %+v", recs[0])
	}

	// 6. Retiring an accepted record removes its links from AcceptedProjectMemoryLinks.
	const uniqueFull = "https://retired.example.com/ticket?id=777"
	if err := e.AppendProjectMemory(slug, ProjectMemoryRecord{
		ID:           "retire-me",
		TodoID:       "todo-5",
		Agent:        "agent-5",
		Type:         ProjectMemoryOutcome,
		Conclusion:   "obsolete",
		Links:        []string{uniqueFull},
		Verification: ProjectMemoryAccepted,
		Origin:       OriginAgent,
		RecordedAt:   t2.Add(4 * time.Hour).Format(time.RFC3339Nano),
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.AcceptedProjectMemoryLinks(slug, 50), uniqueFull) {
		t.Fatal("expected uniqueFull before retirement")
	}
	if _, err := e.RetireProjectMemory(slug, "retire-me", "outdated", ProjectMemoryOwner, t2.Add(5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(e.AcceptedProjectMemoryLinks(slug, 50), uniqueFull) {
		t.Fatal("retired accepted record's link must not appear in AcceptedProjectMemoryLinks")
	}
}

func TestProjectMemorySameBatchOrderingAndReaderBoundaries(t *testing.T) {
	t.Run("multi-outcome settlement drops earlier partial link when seal carries full link", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st}
		const slug = "multi-outcome-proj"
		if err := st.PutProject(&Project{Slug: slug, Name: "Multi", Kind: "short", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		t0 := time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC)
		const (
			partialURL = "https://tracker.example.com/multi?id=42"
			fullURL    = "https://tracker.example.com/multi?id=42&view=detail"
		)
		if err := e.AppendProjectMemoryBatch(slug, []ProjectMemoryRecord{
			{
				ID:           "w-1",
				TodoID:       "todo-multi",
				Agent:        "agent-1",
				Type:         ProjectMemoryOutcome,
				Conclusion:   "step 1",
				Links:        []string{partialURL},
				Verification: ProjectMemoryAgentReported,
				RecordedAt:   t0.Format(time.RFC3339Nano),
			},
			{
				ID:           "w-2",
				TodoID:       "todo-multi",
				Agent:        "agent-1",
				Type:         ProjectMemoryOutcome,
				Conclusion:   "step 2",
				Links:        []string{fullURL},
				Verification: ProjectMemoryAgentReported,
				RecordedAt:   t0.Add(time.Minute).Format(time.RFC3339Nano),
			},
		}); err != nil {
			t.Fatal(err)
		}
		in := NewAcceptedProjectMemoryInput("todo-multi", "agent-1", t0.Add(2*time.Minute), "final", []string{fullURL}, nil)
		if err := e.SettleAcceptedProjectMemory(slug, in); err != nil {
			t.Fatal(err)
		}
		accepted := e.AcceptedProjectMemoryLinks(slug, 20)
		if !slices.Equal(accepted, []string{fullURL}) {
			t.Fatalf("earlier promoted partial URL polluted accepted links: got %v, want [%s]", accepted, fullURL)
		}
	})

	t.Run("AppendProjectMemoryBatch drops truncated link appearing before full accepted link in same batch", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st}
		const slug = "batch-order-proj"
		if err := st.PutProject(&Project{Slug: slug, Name: "BatchOrder", Kind: "short", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		const (
			partialURL = "https://tracker.example.com/batch?id=7"
			fullURL    = "https://tracker.example.com/batch?id=7&tab=details"
		)
		if err := e.AppendProjectMemoryBatch(slug, []ProjectMemoryRecord{
			{
				ID:           "b-1",
				TodoID:       "todo-b",
				Agent:        "agent-1",
				Type:         ProjectMemoryOutcome,
				Conclusion:   "first",
				Links:        []string{partialURL},
				Verification: ProjectMemoryAccepted,
			},
			{
				ID:           "b-2",
				TodoID:       "todo-b",
				Agent:        "agent-1",
				Type:         ProjectMemoryOutcome,
				Conclusion:   "second",
				Links:        []string{fullURL},
				Verification: ProjectMemoryAccepted,
			},
		}); err != nil {
			t.Fatal(err)
		}
		accepted := e.AcceptedProjectMemoryLinks(slug, 20)
		if !slices.Equal(accepted, []string{fullURL}) {
			t.Fatalf("same-batch partial link leaked before full link: got %v, want [%s]", accepted, fullURL)
		}
	})

	t.Run("AcceptedProjectMemoryLinks ignores ID-less and non-accepted records and bounds tail scan", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{Store: st}
		const slug = "tail-scan-proj"
		if err := st.PutProject(&Project{Slug: slug, Name: "Tail", Kind: "short", Status: "active"}); err != nil {
			t.Fatal(err)
		}
		memPath := st.Path(KindProject, slug, "memory.jsonl")
		lines := []string{
			`{"id":"old-accepted","type":"outcome","conclusion":"` + strings.Repeat("x", 400) + `","links":["https://old.example.com/a?id=1"],"verification":"accepted"}`,
			`{"id":"","type":"outcome","conclusion":"no id","links":["https://noid.example.com/a?id=2"],"verification":"accepted"}`,
			`{"id":"empty-ver","type":"outcome","conclusion":"empty","links":["https://empty.example.com/a?id=3"],"verification":""}`,
			`{"id":"pending-ver","type":"outcome","conclusion":"pending","links":["https://pending.example.com/a?id=4"],"verification":"pending"}`,
			`{"id":"rejected-ver","type":"outcome","conclusion":"rejected","links":["https://rejected.example.com/a?id=5"],"verification":"rejected"}`,
			`{"id":"fresh-accepted","type":"outcome","conclusion":"fresh","links":["https://fresh.example.com/a?id=6"],"verification":"accepted"}`,
		}
		if err := os.WriteFile(memPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		// With normal scan bound, only valid ID + verification=="accepted" records appear.
		gotAll := e.AcceptedProjectMemoryLinks(slug, 20)
		wantAll := []string{"https://fresh.example.com/a?id=6", "https://old.example.com/a?id=1"}
		if !slices.Equal(gotAll, wantAll) {
			t.Fatalf("AcceptedProjectMemoryLinks full = %v, want %v", gotAll, wantAll)
		}

		// With tight projectLessonsScanMost, the truncated oldest line is cleanly skipped.
		origCap := projectLessonsScanMost
		projectLessonsScanMost = 450
		defer func() { projectLessonsScanMost = origCap }()
		gotTail := e.AcceptedProjectMemoryLinks(slug, 20)
		wantTail := []string{"https://fresh.example.com/a?id=6"}
		if !slices.Equal(gotTail, wantTail) {
			t.Fatalf("AcceptedProjectMemoryLinks bounded tail = %v, want %v", gotTail, wantTail)
		}
	})
}
