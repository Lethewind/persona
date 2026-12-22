package summarywriter_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/extensions/recording/recapalgo"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

func seedEnglishDay(t *testing.T, st *fakeStore, id string, textRev int, segments []map[string]any) {
	t.Helper()
	start := time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)
	meta := map[string]any{
		"id": id, "name": "All-day recording 2026-11-11", "revision": float64(1),
		"started_at": start.Format(time.RFC3339Nano), "duration": 3600.0,
		"language": "en-US", "device": "phone", "complete": true,
		"segments": len(segments), "chars": 200, "kind": "day", "day": "2026-11-11",
		"tz": "UTC", "part": 1, "next": len(segments) + 1, "base": 1, "text_rev": textRev,
		"updated": fixedNow.Format(time.RFC3339Nano),
	}
	rawMeta, _ := json.MarshalIndent(meta, "", "  ")
	rawSegs, _ := json.MarshalIndent(segments, "", "  ")
	if _, err := st.Commit(context.Background(), kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: 0,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')},
			{Kind: kbdoc.DocSegments, Content: append(rawSegs, '\n')},
		},
	}); err != nil {
		t.Fatalf("seed day: %v", err)
	}
}

func TestWriteDayRecapsAdvancesRecapNotedTextAndSkipsUnchangedRound(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()

	const chunkNote = `{
  "summary": "Reviewed export limit",
  "entries": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit and assigned regression tests.",
  "timeline": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`

	model.setResponse(sw.PurposeCompress, chunkNote)
	model.setResponse(sw.PurposeCompress, mergeAnswer)
	svc := newTestService(t, st, model, nil)

	const id = "00000000-0000-4000-8000-000000000021"
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		{"start": 60, "end": 120, "text": "Bo will add regression tests before Friday", "n": 2},
	}
	seedEnglishDay(t, st, id, 1, segs)

	n, err := svc.WriteDayRecaps(ctx, 5)
	if err != nil {
		t.Fatalf("first WriteDayRecaps: %v", err)
	}
	if n != 1 {
		t.Fatalf("first WriteDayRecaps wrote %d, want 1", n)
	}
	meta := st.meta(kbdoc.DomainID(id))
	if got, _ := meta["recap_text"].(float64); got != 1 {
		t.Fatalf("recap_text = %v, want 1", meta["recap_text"])
	}
	if got, _ := meta["recap_noted_text"].(float64); got != 1 {
		t.Fatalf("recap_noted_text = %v, want 1", meta["recap_noted_text"])
	}
	callsAfterFirst := len(model.Calls())

	// A second round with no new transcript text must be a no-op and must not
	// invoke the model again or bump recap_version.
	model.setResponse(sw.PurposeCompress, chunkNote)
	model.setResponse(sw.PurposeCompress, mergeAnswer)
	n, err = svc.WriteDayRecaps(ctx, 5)
	if err != nil {
		t.Fatalf("second WriteDayRecaps: %v", err)
	}
	if n != 0 {
		t.Fatalf("second WriteDayRecaps wrote %d on unchanged text_rev, want 0", n)
	}
	if got := len(model.Calls()); got != callsAfterFirst {
		t.Fatalf("model calls after unchanged round = %d, want %d", got, callsAfterFirst)
	}
	meta = st.meta(kbdoc.DomainID(id))
	if got, _ := meta["recap_version"].(float64); got != 1 {
		t.Fatalf("recap_version after unchanged round = %v, want 1", meta["recap_version"])
	}

	// Advancing text_rev must schedule one fresh recap and advance recap_noted_text.
	meta["text_rev"] = float64(2)
	rawMeta, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	snap, err := st.ReadSnapshot(ctx, kbdoc.DomainID(id))
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(id),
		BaseRevision: snap.Revision,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
	}); err != nil {
		t.Fatalf("bump text_rev: %v", err)
	}

	n, err = svc.WriteDayRecaps(ctx, 5)
	if err != nil {
		t.Fatalf("third WriteDayRecaps: %v", err)
	}
	if n != 1 {
		t.Fatalf("third WriteDayRecaps wrote %d after text_rev bump, want 1", n)
	}
	meta = st.meta(kbdoc.DomainID(id))
	if got, _ := meta["recap_noted_text"].(float64); got != 2 {
		t.Fatalf("recap_noted_text after text_rev bump = %v, want 2", meta["recap_noted_text"])
	}
	if got, _ := meta["recap_version"].(float64); got != 2 {
		t.Fatalf("recap_version after text_rev bump = %v, want 2", meta["recap_version"])
	}
}

type recapHookModel struct {
	base   *fakeModel
	onCall func(callNum int, purpose string)
	calls  int
}

func (m *recapHookModel) CompleteJSON(ctx context.Context, purpose, system, user string, maxTokens int) ([]byte, error) {
	m.calls++
	if m.onCall != nil {
		m.onCall(m.calls, purpose)
	}
	return m.base.CompleteJSON(ctx, purpose, system, user, maxTokens)
}

func TestWriteDayRecapsPreservesConfirmedRecapTodos(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	baseModel := newFakeModel()

	const chunkNote = `{
  "summary": "Reviewed export limit and release notes",
  "entries": [{"from_line":1,"to_line":3,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [
    {"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2},
    {"who":"Ada","what":"Send release notes","by":"Friday","due_date":"2026-11-13","line":3}
  ]
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit and assigned follow-ups.",
  "timeline": [{"from_line":1,"to_line":3,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [
    {"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2},
    {"who":"Ada","what":"Send release notes","by":"Friday","due_date":"2026-11-13","line":3}
  ]
}`

	const id = "00000000-0000-4000-8000-000000000022"
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		{"start": 60, "end": 120, "text": "Bo will add regression tests before Friday", "n": 2},
		{"start": 120, "end": 180, "text": "Ada will send release notes before Friday", "n": 3},
	}
	seedEnglishDay(t, st, id, 1, segs)

	updateMeta := func(mutate func(meta map[string]any)) {
		t.Helper()
		meta := st.meta(kbdoc.DomainID(id))
		mutate(meta)
		rawMeta, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatalf("marshal meta: %v", err)
		}
		snap, err := st.ReadSnapshot(ctx, kbdoc.DomainID(id))
		if err != nil {
			t.Fatalf("read snapshot: %v", err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(id),
			BaseRevision: snap.Revision,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
		}); err != nil {
			t.Fatalf("commit meta: %v", err)
		}
	}

	boTodo := map[string]any{
		"task": recapalgo.TaskKey("Bo", "Add regression test"),
		"at":   60.0,
		"todo": "todo-bo",
	}
	adaTodo := map[string]any{
		"task": recapalgo.TaskKey("Ada", "Send release notes"),
		"at":   120.0,
		"todo": "todo-ada",
	}
	updateMeta(func(meta map[string]any) {
		meta["recap_todos"] = []any{boTodo}
	})

	readActionTodos := func() map[string]string {
		t.Helper()
		raw := st.partBytes(kbdoc.DomainID(id), kbdoc.DocRecap)
		if len(raw) == 0 {
			t.Fatal("recap.json not written")
		}
		var doc struct {
			Actions []struct {
				Who    string `json:"who"`
				What   string `json:"what"`
				TodoID string `json:"todo_id"`
			} `json:"actions"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("decode recap.json: %v", err)
		}
		out := map[string]string{}
		for _, a := range doc.Actions {
			out[a.Who+":"+a.What] = a.TodoID
		}
		return out
	}

	hm := &recapHookModel{base: baseModel}
	svc := newTestService(t, st, hm, nil)

	// First generation (oldDoc == nil): must preserve recap_todos already in meta.json.
	baseModel.setResponse(sw.PurposeCompress, chunkNote)
	baseModel.setResponse(sw.PurposeCompress, mergeAnswer)
	if n, err := svc.WriteDayRecaps(ctx, 5); err != nil || n != 1 {
		t.Fatalf("first WriteDayRecaps = (%d, %v), want (1, nil)", n, err)
	}
	got := readActionTodos()
	if got["Bo:Add regression test"] != "todo-bo" {
		t.Errorf("first recap Bo todo_id = %q, want %q (all=%v)", got["Bo:Add regression test"], "todo-bo", got)
	}

	// Second generation (oldDoc != nil): bump text_rev and confirm Ada's to-do
	// concurrently while the merge call is in flight; both TodoIDs must appear.
	updateMeta(func(meta map[string]any) {
		meta["text_rev"] = float64(2)
	})
	hm.onCall = func(callNum int, _ string) {
		if callNum == 4 {
			updateMeta(func(meta map[string]any) {
				meta["recap_todos"] = []any{boTodo, adaTodo}
			})
		}
	}
	baseModel.setResponse(sw.PurposeCompress, chunkNote)
	baseModel.setResponse(sw.PurposeCompress, mergeAnswer)
	if n, err := svc.WriteDayRecaps(ctx, 5); err != nil || n != 1 {
		t.Fatalf("second WriteDayRecaps = (%d, %v), want (1, nil)", n, err)
	}
	got = readActionTodos()
	if got["Bo:Add regression test"] != "todo-bo" || got["Ada:Send release notes"] != "todo-ada" {
		t.Fatalf("regenerated recap todos = %v, want Bo=todo-bo and Ada=todo-ada", got)
	}
}

func TestWriteDayRecapsModelOutageLeavesRecordPending(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()

	const chunkNote = `{
  "summary": "Reviewed export limit",
  "entries": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit and assigned regression tests.",
  "timeline": [{"from_line":1,"to_line":2,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": [{"who":"Bo","what":"Add regression test","by":"Friday","due_date":"2026-11-13","line":2}]
}`

	model.setError(sw.PurposeCompress, sw.ErrModelPaused)
	model.setError(sw.PurposeCompress, sw.ErrModelUnavailable)
	model.setError(sw.PurposeCompress, sw.ErrModelPaused)
	model.setError(sw.PurposeCompress, sw.ErrModelUnavailable)
	model.setResponse(sw.PurposeCompress, chunkNote)
	model.setResponse(sw.PurposeCompress, mergeAnswer)
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)

	const id = "00000000-0000-4000-8000-000000000023"
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		{"start": 60, "end": 120, "text": "Bo will add regression tests before Friday", "n": 2},
	}
	seedEnglishDay(t, st, id, 1, segs)

	for i := 0; i < 4; i++ {
		n, err := svc.WriteDayRecaps(ctx, 5)
		if err != nil {
			t.Fatalf("outage round %d: unexpected error %v", i+1, err)
		}
		if n != 0 {
			t.Fatalf("outage round %d: wrote %d, want 0", i+1, n)
		}
	}
	meta := st.meta(kbdoc.DomainID(id))
	if meta["recap_state"] == "failed" {
		t.Fatalf("recap_state = failed after outages, want pending/empty")
	}
	if meta["recap_due"] != nil {
		t.Fatalf("recap_due = %+v after outages, want untouched nil", meta["recap_due"])
	}
	if len(note.minutesFailed) != 0 {
		t.Fatalf("failed notifications = %d after outages, want 0", len(note.minutesFailed))
	}

	// Once the outage clears, the next round generates the recap normally.
	n, err := svc.WriteDayRecaps(ctx, 5)
	if err != nil || n != 1 {
		t.Fatalf("recovery round: n=%d err=%v, want n=1 err=nil", n, err)
	}
	if got := st.meta(kbdoc.DomainID(id))["recap_state"]; got != "ready" {
		t.Fatalf("recap_state after recovery = %v, want ready", got)
	}
}

func TestDayRecapFailurePreservesClassifiedReason(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
	model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
	model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)

	const id = "00000000-0000-4000-8000-000000000024"
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
	}
	seedEnglishDay(t, st, id, 1, segs)

	for i := 0; i < 3; i++ {
		if _, err := svc.WriteDayRecaps(ctx, 5); err == nil {
			t.Fatalf("round %d: expected truncated failure", i+1)
		}
	}
	if len(note.minutesFailed) != 1 {
		t.Fatalf("failed notifications = %d, want 1", len(note.minutesFailed))
	}
	if got := note.minutesFailed[0].Reason; got != "truncated" {
		t.Fatalf("failed reason = %q, want %q", got, "truncated")
	}
}

func TestWriteDayRecapsStopsAfterFailureCapAndRespectsTimeoutBackoff(t *testing.T) {
	t.Run("stops calling model after failure cap even when text_rev exceeds recap_noted_text", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		svc := newTestService(t, st, model, &fakeNotifier{})

		const id = "00000000-0000-4000-8000-000000000025"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		for i := 0; i < 3; i++ {
			if _, err := svc.WriteDayRecaps(ctx, 5); err == nil {
				t.Fatalf("round %d: expected failure", i+1)
			}
		}
		callsAfterCap := len(model.Calls())

		n, err := svc.WriteDayRecaps(ctx, 5)
		if err != nil {
			t.Fatalf("4th WriteDayRecaps returned error %v, want nil (failed recording must be skipped)", err)
		}
		if n != 0 {
			t.Fatalf("4th WriteDayRecaps wrote %d, want 0", n)
		}
		if got := len(model.Calls()); got != callsAfterCap {
			t.Fatalf("model calls after failure cap = %d, want %d (no retry)", got, callsAfterCap)
		}
	})

	t.Run("respects timeout RetryAt backoff even when text_rev exceeds recap_noted_text", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setError(sw.PurposeCompress, sw.ErrModelTimeout)
		model.setError(sw.PurposeCompress, sw.ErrModelTimeout)
		svc := newTestService(t, st, model, &fakeNotifier{})

		const id = "00000000-0000-4000-8000-000000000026"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		if _, err := svc.WriteDayRecaps(ctx, 5); !errors.Is(err, sw.ErrModelTimeout) {
			t.Fatalf("first round err = %v, want ErrModelTimeout", err)
		}
		callsAfterTimeout := len(model.Calls())

		// Clock has not reached retry_at yet; the next round must skip this recording.
		n, err := svc.WriteDayRecaps(ctx, 5)
		if err != nil {
			t.Fatalf("backoff round err = %v, want nil", err)
		}
		if n != 0 {
			t.Fatalf("backoff round wrote %d, want 0", n)
		}
		if got := len(model.Calls()); got != callsAfterTimeout {
			t.Fatalf("model calls during timeout backoff = %d, want %d", got, callsAfterTimeout)
		}
	})
}

func TestAskDayRecapSilentSkipsPushAndRejectsTrimmedWithoutCommit(t *testing.T) {
	const chunkNote = `{
  "summary": "Reviewed export limit",
  "entries": [{"from_line":1,"to_line":1,"kind":"meeting","title":"Export review",
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": []
}`
	const mergeAnswer = `{
  "summary": "Reviewed the export limit.",
  "timeline": [{"from_line":1,"to_line":1,"kind":"meeting","title":"Export review","meeting":0,
    "points":[{"text":"Keep the 4 MB export limit for now","line":1,"who":"Ada"}]}],
  "actions": []
}`

	t.Run("silent AskDayRecap does not arm or deliver push notifications", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setResponse(sw.PurposeCompress, chunkNote)
		model.setResponse(sw.PurposeCompress, mergeAnswer)
		note := &fakeNotifier{took: []string{"push", "room"}}
		svc := newTestService(t, st, model, note, sw.WithPushChannels("push", "room"))

		const id = "00000000-0000-4000-8000-000000000027"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		res, err := svc.AskDayRecap(ctx, id, true)
		if err != nil {
			t.Fatalf("AskDayRecap(silent=true): %v", err)
		}
		if res == nil || res.Version != 1 {
			t.Fatalf("unexpected recap result: %+v", res)
		}
		if len(note.recapWritten) != 0 {
			t.Fatalf("silent AskDayRecap delivered %d push notifications, want 0", len(note.recapWritten))
		}
		meta := st.meta(kbdoc.DomainID(id))
		if pushed, _ := meta["recap_push"].(bool); pushed {
			t.Fatalf("silent AskDayRecap armed recap_push=true: %+v", meta)
		}
	})

	t.Run("AskDayRecap rejects trimmed day recording without mutating meta", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		svc := newTestService(t, st, model, &fakeNotifier{})

		const id = "00000000-0000-4000-8000-000000000028"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		meta := st.meta(kbdoc.DomainID(id))
		meta["trimmed_at"] = fixedNow.Add(24 * time.Hour).Format(time.RFC3339Nano)
		rawMeta, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(id),
			BaseRevision: st.revision(kbdoc.DomainID(id)),
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
		}); err != nil {
			t.Fatal(err)
		}
		revBefore := st.revision(kbdoc.DomainID(id))

		_, err = svc.AskDayRecap(ctx, id, true)
		if !errors.Is(err, sw.ErrTranscriptExpired) {
			t.Fatalf("AskDayRecap on trimmed day err = %v, want ErrTranscriptExpired", err)
		}
		if gotRev := st.revision(kbdoc.DomainID(id)); gotRev != revBefore {
			t.Fatalf("AskDayRecap on trimmed day mutated meta revision %d -> %d", revBefore, gotRev)
		}
		after := st.meta(kbdoc.DomainID(id))
		if asks, _ := after["recap_asks"].(float64); asks != 0 {
			t.Fatalf("recap_asks on trimmed day = %v, want 0", after["recap_asks"])
		}
	})

	t.Run("silent refresh arms waiting evening push when recap_wait is true", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setResponse(sw.PurposeCompress, chunkNote)
		model.setResponse(sw.PurposeCompress, mergeAnswer)
		note := &fakeNotifier{took: []string{"push", "room"}}
		svc := newTestService(t, st, model, note, sw.WithPushChannels("push", "room"))

		const id = "00000000-0000-4000-8000-000000000029"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		meta := st.meta(kbdoc.DomainID(id))
		meta["recap_wait"] = true
		rawMeta, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(id),
			BaseRevision: st.revision(kbdoc.DomainID(id)),
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
		}); err != nil {
			t.Fatal(err)
		}

		res, err := svc.AskDayRecap(ctx, id, true)
		if err != nil {
			t.Fatalf("AskDayRecap(silent=true) with recap_wait=true: %v", err)
		}
		if res == nil || res.Version != 1 {
			t.Fatalf("unexpected recap result: %+v", res)
		}
		if len(note.recapWritten) != 1 {
			t.Fatalf("recapWritten notifications = %d, want 1 (waiting evening push must not be swallowed)", len(note.recapWritten))
		}
		after := st.meta(kbdoc.DomainID(id))
		if wait, _ := after["recap_wait"].(bool); wait {
			t.Fatalf("recap_wait stayed true after silent refresh armed waiting push: %+v", after)
		}
	})

	t.Run("AskDayRecap aborts without mutating meta if concurrently trimmed during CAS", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()

		const id = "00000000-0000-4000-8000-00000000002a"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		var trimRev int64
		wrapped := &commitHookStore{
			fakeStore: st,
			beforeCommit: func(c kbdoc.Commit) {
				if trimRev != 0 || c.DomainID != kbdoc.DomainID(id) {
					return
				}
				meta := st.meta(kbdoc.DomainID(id))
				meta["trimmed_at"] = fixedNow.Add(24 * time.Hour).Format(time.RFC3339Nano)
				rawMeta, err := json.MarshalIndent(meta, "", "  ")
				if err != nil {
					t.Errorf("marshal trimmed meta: %v", err)
					return
				}
				rec, err := st.Commit(ctx, kbdoc.Commit{
					DomainID:     kbdoc.DomainID(id),
					BaseRevision: st.revision(kbdoc.DomainID(id)),
					Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
				})
				if err != nil {
					t.Errorf("inject concurrent trim: %v", err)
					return
				}
				trimRev = rec.Revision
			},
		}
		svc := sw.New(wrapped, model, sw.WithClock(func() time.Time { return fixedNow }))

		_, err := svc.AskDayRecap(ctx, id, true)
		if !errors.Is(err, sw.ErrTranscriptExpired) {
			t.Fatalf("AskDayRecap err = %v, want ErrTranscriptExpired", err)
		}
		if trimRev == 0 {
			t.Fatal("concurrent trim hook did not fire")
		}
		if gotRev := st.revision(kbdoc.DomainID(id)); gotRev != trimRev {
			t.Fatalf("meta revision after concurrent trim = %d, want %d (must not commit ask onto trimmed day)", gotRev, trimRev)
		}
		after := st.meta(kbdoc.DomainID(id))
		if asks, _ := after["recap_asks"].(float64); asks != 0 {
			t.Fatalf("recap_asks after concurrent trim = %v, want 0", after["recap_asks"])
		}
	})
}

type commitHookStore struct {
	*fakeStore
	beforeCommit func(kbdoc.Commit)
}

func (s *commitHookStore) Commit(ctx context.Context, c kbdoc.Commit) (kbdoc.CommitReceipt, error) {
	if s.beforeCommit != nil {
		s.beforeCommit(c)
	}
	return s.fakeStore.Commit(ctx, c)
}

func TestRecordRecapFailurePreservesTargetAcrossAppends(t *testing.T) {
	appendRev := func(t *testing.T, ctx context.Context, st *fakeStore, id string, rev, textRev int) {
		t.Helper()
		meta := st.meta(kbdoc.DomainID(id))
		meta["revision"] = float64(rev)
		meta["text_rev"] = float64(textRev)
		rawMeta, err := json.MarshalIndent(meta, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID:     kbdoc.DomainID(id),
			BaseRevision: st.revision(kbdoc.DomainID(id)),
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: append(rawMeta, '\n')}},
		}); err != nil {
			t.Fatalf("append revision %d: %v", rev, err)
		}
	}

	t.Run("preserves Fails and Silent across appends on the same base", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		model.setError(sw.PurposeCompress, sw.ErrModelTruncated)
		note := &fakeNotifier{}
		svc := newTestService(t, st, model, note)

		const id = "00000000-0000-4000-8000-00000000002b"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		// First attempt is a silent ask at revision 1 -> Fails=1, Silent=true.
		if _, err := svc.AskDayRecap(ctx, id, true); err == nil {
			t.Fatal("first AskDayRecap succeeded, want truncated error")
		}
		// Append arrives on the same base (revision 2, text_rev 2) -> second failure must keep Fails=2 and Silent=true.
		appendRev(t, ctx, st, id, 2, 2)
		if _, err := svc.WriteDayRecaps(ctx, 5); err == nil {
			t.Fatal("second WriteDayRecaps succeeded, want truncated error")
		}
		m := storedDayMeta(t, st, id)
		if m.RecapDue == nil || m.RecapDue.Fails != 2 || !m.RecapDue.Silent {
			t.Fatalf("after 2nd failure across append: recap_due = %+v, want Fails=2 Silent=true", m.RecapDue)
		}
		// Another append on the same base (revision 3, text_rev 3) -> third failure reaches cap.
		appendRev(t, ctx, st, id, 3, 3)
		if _, err := svc.WriteDayRecaps(ctx, 5); err == nil {
			t.Fatal("third WriteDayRecaps succeeded, want truncated error")
		}
		m = storedDayMeta(t, st, id)
		if m.RecapDue == nil || m.RecapDue.Fails != 3 || !m.RecapDue.Silent || m.RecapState != "failed" {
			t.Fatalf("after 3rd failure across append: state=%q due=%+v, want failed with Fails=3 Silent=true", m.RecapState, m.RecapDue)
		}
		callsAfterCap := len(model.Calls())

		// A further append on the same base must not bypass the failure cap.
		appendRev(t, ctx, st, id, 4, 4)
		if n, err := svc.WriteDayRecaps(ctx, 5); err != nil || n != 0 {
			t.Fatalf("post-cap WriteDayRecaps = (%d, %v), want (0, nil)", n, err)
		}
		if got := len(model.Calls()); got != callsAfterCap {
			t.Fatalf("model calls after cap + append = %d, want %d", got, callsAfterCap)
		}
	})

	t.Run("preserves Timeouts across appends on the same base", func(t *testing.T) {
		ctx := context.Background()
		st := newFakeStore()
		model := newFakeModel()
		model.setError(sw.PurposeCompress, sw.ErrModelTimeout)
		model.setError(sw.PurposeCompress, sw.ErrModelTimeout)
		now := fixedNow
		svc := sw.New(st, model, sw.WithClock(func() time.Time { return now }))

		const id = "00000000-0000-4000-8000-00000000002c"
		segs := []map[string]any{
			{"start": 0, "end": 60, "text": "Ada suggested keeping the 4 MB export limit for now", "n": 1},
		}
		seedEnglishDay(t, st, id, 1, segs)

		if _, err := svc.WriteDayRecaps(ctx, 5); !errors.Is(err, sw.ErrModelTimeout) {
			t.Fatalf("first timeout err = %v, want ErrModelTimeout", err)
		}
		// Append arrives during backoff -> must still respect backoff, and once backoff elapses Timeouts must accumulate to 2.
		appendRev(t, ctx, st, id, 2, 2)
		callsAfterFirst := len(model.Calls())
		if n, err := svc.WriteDayRecaps(ctx, 5); err != nil || n != 0 {
			t.Fatalf("during-backoff append WriteDayRecaps = (%d, %v), want (0, nil)", n, err)
		}
		if got := len(model.Calls()); got != callsAfterFirst {
			t.Fatalf("model calls during backoff after append = %d, want %d", got, callsAfterFirst)
		}

		now = now.Add(3 * time.Minute)
		if _, err := svc.WriteDayRecaps(ctx, 5); !errors.Is(err, sw.ErrModelTimeout) {
			t.Fatalf("second timeout err = %v, want ErrModelTimeout", err)
		}
		m := storedDayMeta(t, st, id)
		if m.RecapDue == nil || m.RecapDue.Timeouts != 2 {
			t.Fatalf("after 2nd timeout across append: recap_due = %+v, want Timeouts=2", m.RecapDue)
		}
	})
}
