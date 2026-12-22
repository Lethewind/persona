package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

type hookModel struct {
	fn func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error)
}

func (m hookModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	return m.fn(ctx, purpose, system, user, maxTokens)
}

func updateMetaInStore(t *testing.T, ctx context.Context, st *fakeStore, id string, mutate func(map[string]any)) {
	t.Helper()
	did := kbdoc.DomainID(id)
	snap, err := st.ReadSnapshot(ctx, did)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	meta := st.meta(did)
	mutate(meta)
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     did,
		BaseRevision: snap.Revision,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(raw, '\n')}},
	}); err != nil {
		t.Fatalf("update meta: %v", err)
	}
}

func TestTitleRecordingsDoesNotClobberConcurrentlySettledTitle(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	const id = "00000000-0000-4000-8000-000000000031"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})

	model := hookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
		// Simulate WriteMinutes settling the title while the live-title LLM call is in flight.
		updateMetaInStore(t, ctx, st, id, func(m map[string]any) {
			m["ai_title"] = "Minutes settled title"
			m["ai_title_from"] = "minutes"
			m["name"] = "Minutes settled title"
		})
		return []byte(`{"title":"Stale live title","keep":false}`), nil
	}}

	svc := sw.New(st, model, sw.WithClock(func() time.Time { return fixedNow }))
	if _, err := svc.TitleRecordings(ctx, 5); err != nil {
		t.Fatalf("TitleRecordings: %v", err)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if meta["ai_title"] != "Minutes settled title" {
		t.Fatalf("ai_title = %q, want %q", meta["ai_title"], "Minutes settled title")
	}
	if meta["ai_title_from"] != "minutes" {
		t.Fatalf("ai_title_from = %q, want %q", meta["ai_title_from"], "minutes")
	}
	if meta["name"] != "Minutes settled title" {
		t.Fatalf("name = %q, want %q", meta["name"], "Minutes settled title")
	}
}

func TestTitleRecordingsSkipsConcurrentlyTrimmedRecording(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	const id = "00000000-0000-4000-8000-000000000032"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})

	model := hookModel{fn: func(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
		// Simulate transcript expiration trimming the recording while the LLM call is in flight.
		updateMetaInStore(t, ctx, st, id, func(m map[string]any) {
			m["trimmed_at"] = fixedNow.Format(time.RFC3339Nano)
		})
		return []byte(`{"title":"Late title","keep":false}`), nil
	}}

	svc := sw.New(st, model, sw.WithClock(func() time.Time { return fixedNow }))
	if _, err := svc.TitleRecordings(ctx, 5); err != nil {
		t.Fatalf("TitleRecordings: %v", err)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if meta["ai_title"] != nil && meta["ai_title"] != "" {
		t.Fatalf("trimmed recording received ai_title = %q, want empty", meta["ai_title"])
	}
	if got, _ := meta["live_titles"].(float64); got != 0 {
		t.Fatalf("trimmed recording live_titles = %v, want 0", meta["live_titles"])
	}
}

func TestTitleRecordingsDoesNotThrottleOnModelOutage(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	const id = "00000000-0000-4000-8000-000000000033"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})

	model.setError(sw.PurposeMeetingTitle, sw.ErrModelPaused)
	svc := newTestService(t, st, model, nil)
	n, err := svc.TitleRecordings(ctx, 5)
	if err != nil {
		t.Fatalf("TitleRecordings on model outage: %v", err)
	}
	if n != 0 {
		t.Fatalf("TitleRecordings calls on outage = %d, want 0", n)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if got, _ := meta["live_titles"].(float64); got != 0 {
		t.Fatalf("live_titles after model outage = %v, want 0", meta["live_titles"])
	}

	// Once the model recovers, the very next round (at the same clock time) must title immediately.
	model.setResponse(sw.PurposeMeetingTitle, `{"title":"Recovered title","keep":false}`)
	n, err = svc.TitleRecordings(ctx, 5)
	if err != nil {
		t.Fatalf("TitleRecordings after recovery: %v", err)
	}
	if n != 1 {
		t.Fatalf("TitleRecordings calls after recovery = %d, want 1", n)
	}
	meta = st.meta(kbdoc.DomainID(id))
	if meta["ai_title"] != "Recovered title" || meta["ai_title_from"] != "live" {
		t.Fatalf("title not written after recovery: %+v", meta)
	}
}

func TestTitleRecordingsExcludesEchoSegments(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	const id = "00000000-0000-4000-8000-000000000034"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})
	did := kbdoc.DomainID(id)
	snap, err := st.ReadSnapshot(ctx, did)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	segs := []map[string]any{
		{"start": 0, "end": 10, "text": "Quarterly budget review notes", "n": 1},
		{"start": 10, "end": 20, "text": "ECHO_SENTINEL_PERSONA_REPLY", "echo": true, "n": 2},
		{"start": 20, "end": 30, "text": "Next milestone is Friday", "n": 3},
	}
	rawSegs, err := json.MarshalIndent(segs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     did,
		BaseRevision: snap.Revision,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: append(rawSegs, '\n')}},
	}); err != nil {
		t.Fatalf("update segments: %v", err)
	}

	model.setResponse(sw.PurposeMeetingTitle, `{"title":"Quarterly budget review","keep":false}`)
	svc := newTestService(t, st, model, nil)
	n, err := svc.TitleRecordings(ctx, 5)
	if err != nil {
		t.Fatalf("TitleRecordings: %v", err)
	}
	if n != 1 {
		t.Fatalf("TitleRecordings calls = %d, want 1", n)
	}
	calls := model.Calls()
	if len(calls) != 1 {
		t.Fatalf("model calls = %d, want 1", len(calls))
	}
	if !strings.Contains(calls[0].User, "Quarterly budget review notes") {
		t.Fatalf("prompt missing non-echo segment: %s", calls[0].User)
	}
	if strings.Contains(calls[0].User, "ECHO_SENTINEL_PERSONA_REPLY") {
		t.Fatalf("prompt leaked echo segment text: %s", calls[0].User)
	}
}

func TestTitleRecordingsFailedAttemptDoesNotBlockRetryAfterInterval(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fakeModel)
	}{
		{
			name: "invalid JSON",
			setup: func(m *fakeModel) {
				m.setResponse(sw.PurposeMeetingTitle, "not valid json")
				m.setResponse(sw.PurposeMeetingTitle, `{"title":"Retried title","keep":false}`)
			},
		},
		{
			name: "non-outage error",
			setup: func(m *fakeModel) {
				m.setError(sw.PurposeMeetingTitle, errors.New("malformed upstream payload"))
				m.setResponse(sw.PurposeMeetingTitle, `{"title":"Retried title","keep":false}`)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			st := newFakeStore()
			model := newFakeModel()
			const id = "00000000-0000-4000-8000-000000000035"
			seedMeeting(t, st, id, func(m map[string]any) {
				m["title"] = ""
				m["chars"] = 500
				m["complete"] = false
				m["ended_at"] = "0001-01-01T00:00:00Z"
			})
			tc.setup(model)

			now := fixedNow
			svc := sw.New(st, model, sw.WithClock(func() time.Time { return now }))

			n, err := svc.TitleRecordings(ctx, 5)
			if err == nil {
				t.Fatal("first TitleRecordings succeeded, want error")
			}
			if n != 1 {
				t.Fatalf("first TitleRecordings calls = %d, want 1", n)
			}
			meta := st.meta(kbdoc.DomainID(id))
			if got, _ := meta["live_titles"].(float64); got != 1 {
				t.Fatalf("live_titles after failure = %v, want 1", meta["live_titles"])
			}
			if got, _ := meta["live_title_chars"].(float64); got != 0 {
				t.Fatalf("live_title_chars after failure = %v, want 0", meta["live_title_chars"])
			}

			// After LiveTitleEvery (10m) elapses, retry must run without needing chars to double.
			now = fixedNow.Add(11 * time.Minute)
			n, err = svc.TitleRecordings(ctx, 5)
			if err != nil {
				t.Fatalf("retry TitleRecordings: %v", err)
			}
			if n != 1 {
				t.Fatalf("retry TitleRecordings calls = %d, want 1", n)
			}
			meta = st.meta(kbdoc.DomainID(id))
			if meta["ai_title"] != "Retried title" || meta["ai_title_from"] != "live" {
				t.Fatalf("title not written after retry: %+v", meta)
			}
			if got, _ := meta["live_title_chars"].(float64); got != 500 {
				t.Fatalf("live_title_chars after success = %v, want 500", meta["live_title_chars"])
			}
		})
	}
}
