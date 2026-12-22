package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

// interceptCommitStore runs onFirstCommit once on the first Commit call to
// simulate a concurrent writer winning the CAS race.
type interceptCommitStore struct {
	*fakeStore
	fired         bool
	onFirstCommit func(ctx context.Context, base *fakeStore) error
}

func (s *interceptCommitStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if !s.fired && s.onFirstCommit != nil {
		s.fired = true
		if err := s.onFirstCommit(ctx, s.fakeStore); err != nil {
			return kbdoc.CommitReceipt{}, err
		}
		return kbdoc.CommitReceipt{}, &kbdoc.Error{Code: kbdoc.CodeConflict, Field: "base_revision", Message: "stale"}
	}
	return s.fakeStore.Commit(ctx, c)
}

func TestSetMinutesTodosCASRetryDoesNotOverwriteNewerVersion(t *testing.T) {
	ctx := context.Background()
	base := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeMeetingMinutes, validMinutesAnswer)

	const id = "00000000-0000-4000-8000-000000000051"
	seedMeeting(t, base, id, nil)
	seedSvc := newTestService(t, base, model, nil)
	if _, err := seedSvc.WriteMinutes(ctx, 1); err != nil {
		t.Fatalf("seed WriteMinutes: %v", err)
	}

	did := kbdoc.DomainID(id)
	st := &interceptCommitStore{
		fakeStore: base,
		onFirstCommit: func(ctx context.Context, f *fakeStore) error {
			// Concurrent WriteMinutes commits version 2 before SetMinutesTodos lands.
			var v2 map[string]any
			if err := json.Unmarshal(f.partBytes(did, kbdoc.DocMinutes), &v2); err != nil {
				return err
			}
			v2["version"] = float64(2)
			v2["title"] = "Version 2 minutes"
			rawMin, err := json.MarshalIndent(v2, "", "  ")
			if err != nil {
				return err
			}
			meta := f.meta(did)
			meta["minutes_version"] = float64(2)
			rawMeta, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				return err
			}
			snap, err := f.ReadSnapshot(ctx, did)
			if err != nil {
				return err
			}
			_, err = f.Commit(ctx, kbdoc.Commit{
				DomainID:     did,
				BaseRevision: snap.Revision,
				Docs: []kbdoc.DocPart{
					{Kind: kbdoc.DocMinutes, Content: append(rawMin, '\n')},
					{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')},
				},
			})
			return err
		},
	}

	svc := sw.New(st, model, sw.WithClock(func() time.Time { return fixedNow }))
	if _, err := svc.SetMinutesTodos(ctx, id, 1, map[string]string{"a1": "todo-1"}, nil); !errors.Is(err, sw.ErrMinutesStale) {
		t.Fatalf("SetMinutesTodos err = %v, want ErrMinutesStale", err)
	}

	var stored map[string]any
	if err := json.Unmarshal(base.partBytes(did, kbdoc.DocMinutes), &stored); err != nil {
		t.Fatal(err)
	}
	if got, _ := stored["version"].(float64); got != 2 {
		t.Fatalf("stored minutes version = %v, want 2 (must not be reverted to v1)", stored["version"])
	}
}

func TestSetMinutesTodosCASRetryMergesConcurrentTodoUpdate(t *testing.T) {
	ctx := context.Background()
	base := newFakeStore()
	model := newFakeModel()
	const twoActionsAnswer = `{
  "title": "Export review",
  "where": "",
  "attendees": ["Ada", "Bo"],
  "headline": "Keep export cap and add tests.",
  "conclusions": [{"text": "Keep the 4 MB export cap", "line": 3}],
  "topics": [{
    "title": "Export limit",
    "points": [{"text": "Exports above 4 MB drop items", "line": 2, "who": "Ada"}],
    "decisions": [{"text": "Keep the 4 MB cap in this release", "line": 3}]
  }],
  "points": [{"text": "Exports above 4 MB drop items", "line": 2, "who": "Ada"}],
  "decisions": [{"text": "Keep the 4 MB cap in this release", "line": 3}],
  "actions": [
    {"who": "Bo", "what": "Add regression test", "by": "Friday", "due_date": "2026-11-13", "line": 4},
    {"who": "Ada", "what": "Document export limit", "by": "Friday", "due_date": "2026-11-13", "line": 2}
  ],
  "open": [],
  "debates": []
}`
	model.setResponse(sw.PurposeMeetingMinutes, twoActionsAnswer)

	const id = "00000000-0000-4000-8000-000000000052"
	seedMeeting(t, base, id, nil)
	seedSvc := newTestService(t, base, model, nil)
	if _, err := seedSvc.WriteMinutes(ctx, 1); err != nil {
		t.Fatalf("seed WriteMinutes: %v", err)
	}

	did := kbdoc.DomainID(id)
	st := &interceptCommitStore{
		fakeStore: base,
		onFirstCommit: func(ctx context.Context, f *fakeStore) error {
			// Concurrent writer sets TodoID on a2 before our update to a1 lands.
			var doc map[string]any
			if err := json.Unmarshal(f.partBytes(did, kbdoc.DocMinutes), &doc); err != nil {
				return err
			}
			actions := doc["actions"].([]any)
			actions[1].(map[string]any)["todo_id"] = "todo-a2"
			rawMin, err := json.MarshalIndent(doc, "", "  ")
			if err != nil {
				return err
			}
			meta := f.meta(did)
			rawMeta, err := json.MarshalIndent(meta, "", "  ")
			if err != nil {
				return err
			}
			snap, err := f.ReadSnapshot(ctx, did)
			if err != nil {
				return err
			}
			_, err = f.Commit(ctx, kbdoc.Commit{
				DomainID:     did,
				BaseRevision: snap.Revision,
				Docs: []kbdoc.DocPart{
					{Kind: kbdoc.DocMinutes, Content: append(rawMin, '\n')},
					{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')},
				},
			})
			return err
		},
	}

	svc := sw.New(st, model, sw.WithClock(func() time.Time { return fixedNow }))
	doc, err := svc.SetMinutesTodos(ctx, id, 1, map[string]string{"a1": "todo-a1"}, nil)
	if err != nil {
		t.Fatalf("SetMinutesTodos: %v", err)
	}
	if len(doc.Actions) != 2 {
		t.Fatalf("actions len = %d, want 2", len(doc.Actions))
	}
	if doc.Actions[0].TodoID != "todo-a1" || doc.Actions[1].TodoID != "todo-a2" {
		t.Fatalf("actions after CAS retry = %+v, want a1=todo-a1 and a2=todo-a2", doc.Actions)
	}
}

func TestMergeMinutesModernTopicsAndPartDebates(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()

	const id = "00000000-0000-4000-8000-000000000053"
	start := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	const totalLines = 180
	segs := make([]map[string]any, 0, totalLines)
	pad := strings.Repeat("x", 70)
	for i := 1; i <= totalLines; i++ {
		segs = append(segs, map[string]any{
			"start": float64((i - 1) * 10),
			"end":   float64(i * 10),
			"text":  fmt.Sprintf("Line %d Ada and Bo discuss the release scope %s", i, pad),
			"n":     i,
		})
	}
	meta := map[string]any{
		"id": id, "name": "Long release review", "title": "Long release review", "revision": float64(1),
		"started_at": start.Format(time.RFC3339Nano), "ended_at": start.Add(totalLines * 10 * time.Second).Format(time.RFC3339Nano),
		"duration": float64(totalLines * 10), "language": "en-US", "device": "phone", "complete": true,
		"segments": totalLines, "chars": totalLines * 110, "kind": "meeting", "updated": fixedNow.Format(time.RFC3339Nano),
	}
	rawMeta, _ := json.MarshalIndent(meta, "", "  ")
	rawSegs, _ := json.MarshalIndent(segs, "", "  ")
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: 0,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')},
			{Kind: kbdoc.DocSegments, Content: append(rawSegs, '\n')},
		},
	}); err != nil {
		t.Fatalf("seed long meeting: %v", err)
	}

	const part1Answer = `{
  "title": "Long release review",
  "topics": [{
    "title": "Release scope",
    "points": [{"text": "Keep the v1 schema frozen", "line": 1, "who": "Ada"}]
  }],
  "debates": [{
    "question": "Should we ship the cache rewrite this sprint?",
    "topic": "Release scope",
    "status": "open",
    "positions": [{"stance": "Ship it now to cut latency", "line": 5, "who": "Ada"}]
  }]
}`
	const part2Answer = `{
  "title": "Long release review",
  "topics": [{
    "title": "Rollout plan",
    "points": [{"text": "Roll out to canary first", "line": 150, "who": "Bo"}]
  }],
  "debates": [{
    "question": "Should we ship the cache rewrite this sprint?",
    "topic": "Rollout plan",
    "status": "open",
    "positions": [{"stance": "Defer until next sprint for soak testing", "line": 155, "who": "Bo"}]
  }]
}`
	// Modern topic-only merge answer with empty top-level points/decisions/actions/open.
	const mergeAnswer = `{
  "title": "Long release review",
  "headline": "Freeze v1 schema and roll out via canary",
  "topics": [
    {"title": "Release scope", "points": [{"text": "Keep the v1 schema frozen", "line": 1, "who": "Ada"}]},
    {"title": "Rollout plan", "points": [{"text": "Roll out to canary first", "line": 150, "who": "Bo"}]}
  ],
  "debates": [{
    "question": "Should we ship the cache rewrite this sprint?",
    "topic": "Release scope",
    "status": "open",
    "positions": [
      {"stance": "Ship it now to cut latency", "line": 5, "who": "Ada"},
      {"stance": "Defer until next sprint for soak testing", "line": 155, "who": "Bo"}
    ]
  }]
}`
	model.setResponse(sw.PurposeMeetingMinutes, part1Answer)
	model.setResponse(sw.PurposeMeetingMinutes, part2Answer)
	model.setResponse(sw.PurposeMeetingMinutes, mergeAnswer)

	svc := newTestService(t, st, model, nil)
	n, err := svc.WriteMinutes(ctx, 5)
	if err != nil {
		t.Fatalf("WriteMinutes on multi-chunk meeting: %v", err)
	}
	if n != 1 {
		t.Fatalf("WriteMinutes wrote %d, want 1 (meta=%+v)", n, st.meta(kbdoc.DomainID(id)))
	}
	raw := st.partBytes(kbdoc.DomainID(id), kbdoc.DocMinutes)
	var doc struct {
		Debates []struct {
			Question  string `json:"question"`
			Positions []any  `json:"positions"`
		} `json:"debates"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("decode minutes: %v", err)
	}
	if len(doc.Debates) != 1 || len(doc.Debates[0].Positions) != 2 {
		t.Fatalf("debates = %+v, want 1 debate with 2 positions preserved across merge", doc.Debates)
	}
}
