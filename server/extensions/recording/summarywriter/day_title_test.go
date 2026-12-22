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

const dayRecID = "00000000-0000-4000-8000-000000000020"

func seedDay(t *testing.T, st *fakeStore, id string, segments []map[string]any, complete bool) {
	t.Helper()
	start := time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC)
	meta := map[string]any{
		"id": id, "name": "全天录音 2026-11-11", "revision": float64(1),
		"started_at": start.Format(time.RFC3339Nano), "duration": 3600.0,
		"language": "zh-CN", "device": "phone", "complete": complete,
		"segments": len(segments), "chars": 200, "kind": "day", "day": "2026-11-11",
		"tz": "Asia/Shanghai", "part": 1, "next": 3, "base": 1, "text_rev": 1,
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

const dayChunkNote = `{
  "summary": "评审导出上限",
  "entries": [{"from_line":1,"to_line":3,"kind":"meeting","title":"导出评审",
    "points":[{"text":"超过 4 MB 的条目会被丢掉","line":2,"who":"Ada"},{"text":"这一版先保留上限","line":3}]}],
  "actions": [{"who":"Bo","what":"补上回归测试","by":"周五前","due_date":"2026-11-13","line":4}]
}`

const dayMergeAnswer = `{
  "summary": "上午评审了导出上限，定下先保留 4 MB，并安排回归测试。",
  "timeline": [{"from_line":1,"to_line":3,"kind":"meeting","title":"导出评审","meeting":0,
    "points":[{"text":"超过 4 MB 的条目会被丢掉","line":2,"who":"Ada"},{"text":"这一版先保留上限","line":3}]}],
  "actions": [{"who":"Bo","what":"补上回归测试","by":"周五前","due_date":"2026-11-13","line":4}]
}`

func TestDayRecapMultiPartAndDeleteSummary(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	// One chunk note + one merge answer.
	model.setResponse(sw.PurposeCompress, dayChunkNote)
	model.setResponse(sw.PurposeCompress, dayMergeAnswer)
	note := &fakeNotifier{took: []string{"push", "room"}}
	svc := newTestService(t, st, model, note,
		sw.WithPushChannels("push", "room"),
	)
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "大家好，今天评审导出", "n": 1},
		{"start": 60, "end": 120, "text": "Ada 说导出超过 4 MB 的条目会被丢掉", "n": 2},
		{"start": 120, "end": 180, "text": "那这一版先保留上限", "n": 3},
		{"start": 180, "end": 240, "text": "Bo 你周五前补上回归测试", "n": 4},
	}
	seedDay(t, st, dayRecID, segs, true)
	// Pre-existing summary.md must be removed because the merge summary is
	// non-empty? No: non-empty summary is written, not deleted. Seed an old
	// summary and assert the new summary replaces it.
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(dayRecID),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("旧摘要\n")}},
	}); err != nil {
		t.Fatal(err)
	}

	n, err := svc.WriteDayRecaps(ctx, 5)
	if err != nil {
		t.Fatalf("WriteDayRecaps: %v", err)
	}
	if n != 1 {
		t.Fatalf("recaps written = %d, want 1", n)
	}
	recapRaw := st.partBytes(kbdoc.DomainID(dayRecID), kbdoc.DocRecap)
	var recap map[string]any
	if err := json.Unmarshal(recapRaw, &recap); err != nil {
		t.Fatal(err)
	}
	if recap["day"] != "2026-11-11" || recap["final"] != true {
		t.Fatalf("recap head: %+v", recap)
	}
	if len(recap["timeline"].([]any)) != 1 {
		t.Fatalf("timeline = %v", recap["timeline"])
	}
	if !contains(recap["markdown"].(string), "导出评审") {
		t.Fatalf("recap markdown missing title:\n%s", recap["markdown"])
	}
	// summary.md carries the merge summary.
	sum := st.partBytes(kbdoc.DomainID(dayRecID), kbdoc.DocSummary)
	if !contains(string(sum), "4 MB") {
		t.Fatalf("summary.md = %q", sum)
	}
	meta := st.meta(kbdoc.DomainID(dayRecID))
	if meta["recap_state"] != "ready" || meta["recap_version"].(float64) != 1 {
		t.Fatalf("meta recap: %+v", meta)
	}
	// Push delivery receipt merged both channels.
	if len(note.recapWritten) != 1 {
		t.Fatalf("recap push calls = %d", len(note.recapWritten))
	}
	took := meta["recap_push_took"].([]any)
	if len(took) != 2 {
		t.Fatalf("RecapPushTook = %v, want both channels", took)
	}
	if meta["recap_pushed"] != true {
		t.Fatalf("recap_pushed should be true after all channels took: %+v", meta)
	}
}

func TestDayRecapEmptySummaryDeletesSummaryDoc(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	// The merge has citations but an empty summary: BuildDayRecap accepts it
	// (cited > 0) and the empty summary drives DeleteDocs(summary).
	model.setResponse(sw.PurposeCompress, `{"summary":"","entries":[{"from_line":1,"to_line":1,"kind":"outside","title":"寒暄","points":[{"text":"一句无关的寒暄","line":1}]}],"actions":[]}`)
	model.setResponse(sw.PurposeCompress, `{"summary":"","timeline":[{"from_line":1,"to_line":1,"kind":"outside","title":"寒暄","points":[{"text":"一句无关的寒暄","line":1}]}],"actions":[]}`)
	svc := newTestService(t, st, model, nil)
	segs := []map[string]any{{"start": 0, "end": 10, "text": "一句无关的寒暄", "n": 1}}
	seedDay(t, st, dayRecID, segs, true)
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(dayRecID),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("旧摘要\n")}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.WriteDayRecaps(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := st.partBytes(kbdoc.DomainID(dayRecID), kbdoc.DocSummary); len(got) != 0 {
		t.Fatalf("summary.md should be deleted via DeleteDocs, got %q", got)
	}
}

func TestDayRecapPushPartialFailureRetriesAndDedupes(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.setResponse(sw.PurposeCompress, dayChunkNote)
	model.setResponse(sw.PurposeCompress, dayMergeAnswer)
	note := &fakeNotifier{took: []string{"push"}, pushErr: errFakePush}
	svc := newTestService(t, st, model, note, sw.WithPushChannels("push", "room"))
	segs := []map[string]any{
		{"start": 0, "end": 60, "text": "大家好，今天评审导出", "n": 1},
		{"start": 60, "end": 120, "text": "Ada 说上限会丢条目", "n": 2},
		{"start": 120, "end": 180, "text": "先保留上限", "n": 3},
	}
	seedDay(t, st, dayRecID, segs, true)
	if _, err := svc.WriteDayRecaps(ctx, 5); err != nil {
		t.Fatal(err)
	}
	meta := st.meta(kbdoc.DomainID(dayRecID))
	took := meta["recap_push_took"].([]any)
	if len(took) != 1 || took[0] != "push" {
		t.Fatalf("took = %v, want push only", took)
	}
	if meta["recap_push"] != true || meta["recap_push_tries"].(float64) != 1 {
		t.Fatalf("push should remain due with try count: %+v", meta)
	}
	// Second push attempt: the notifier now accepts room. The pushAt is in the
	// future due to backoff, so advance the clock via a new service clock.
	note.pushErr = nil
	note.took = []string{"room"}
	// Force the due time into the past by re-arming through a clock jump.
	future := fixedNow.Add(time.Hour)
	svc2 := sw.New(st, model,
		sw.WithClock(func() time.Time { return future }),
		sw.WithNotifier(sw.Notifier{OnDayRecapWritten: note.onRecapWritten}),
		sw.WithPushChannels("push", "room"),
	)
	if n, err := svc2.PushDayRecaps(ctx, 5); err != nil || n != 1 {
		t.Fatalf("retry push n=%d err=%v", n, err)
	}
	meta = st.meta(kbdoc.DomainID(dayRecID))
	took = meta["recap_push_took"].([]any)
	if len(took) != 2 {
		t.Fatalf("took after retry = %v, want push+room deduped", took)
	}
}

func TestTitleNamingPriorityAndTruncation(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	note := &fakeNotifier{}
	svc := newTestService(t, st, model, note)
	// A meeting with enough text but a user title is never titled.
	seedMeeting(t, st, testRecID, func(m map[string]any) { m["title"] = "用户已定名" })
	if n, err := svc.TitleRecordings(ctx, 5); err != nil || n != 0 {
		t.Fatalf("titled named recording n=%d err=%v", n, err)
	}

	// Unnamed, still-recording recording with enough chars gets a title.
	id2 := "00000000-0000-4000-8000-000000000002"
	seedMeeting(t, st, id2, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})
	model.setResponse(sw.PurposeMeetingTitle, `{"title":"  导出上限评审  ","keep":false}`)
	n, err := svc.TitleRecordings(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("title calls = %d, want 1", n)
	}
	meta := st.meta(kbdoc.DomainID(id2))
	if meta["ai_title"] != "导出上限评审" || meta["ai_title_from"] != "live" {
		t.Fatalf("title not stored: %+v", meta)
	}

	// A title over the 60-rune cap is clipped by TitleLine.
	idTrunc := "00000000-0000-4000-8000-000000000005"
	seedMeeting(t, st, idTrunc, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ended_at"] = "0001-01-01T00:00:00Z"
	})
	longTitle := strings.Repeat("标", 80)
	model.setResponse(sw.PurposeMeetingTitle, `{"title":"`+longTitle+`","keep":false}`)
	if _, err := svc.TitleRecordings(ctx, 5); err != nil {
		t.Fatal(err)
	}
	mt := st.meta(kbdoc.DomainID(idTrunc))
	got := mt["ai_title"].(string)
	if r := len([]rune(got)); r > 61 {
		t.Fatalf("clipped title runes = %d, want <= 61 (60 + ellipsis)", r)
	}
	// Second round throttled by LiveTitleEvery (fixed clock unchanged).
	if n, _ := svc.TitleRecordings(ctx, 5); n != 0 {
		t.Fatalf("throttle should prevent another call, got %d", n)
	}

	// Calendar title takes priority.
	id3 := "00000000-0000-4000-8000-000000000003"
	seedMeeting(t, st, id3, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["calendar"] = map[string]any{"title": "日历会议名", "attendees": []string{"Ada"}}
	})
	if n, _ := svc.TitleRecordings(ctx, 5); n != 0 {
		t.Fatalf("calendar-named recording must not be titled, got %d calls", n)
	}
}

func TestTitleRespectsSettledMinutes(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	svc := newTestService(t, st, model, nil)
	id := "00000000-0000-4000-8000-000000000004"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["title"] = ""
		m["chars"] = 500
		m["complete"] = false
		m["ai_title_from"] = "minutes"
	})
	if n, err := svc.TitleRecordings(ctx, 5); err != nil || n != 0 {
		t.Fatalf("settled by minutes: n=%d err=%v", n, err)
	}
}

var _ = errors.Is
