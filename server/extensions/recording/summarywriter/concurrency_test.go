package summarywriter_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	sw "github.com/nwverse/persona/server/extensions/recording/summarywriter"
)

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

// TestConcurrentTitleAndMinutes exercises the service under -race with
// concurrent rounds over distinct recordings and one shared store.
func TestConcurrentRoundsRace(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	model.defaultForPurpose[sw.PurposeMeetingMinutes] = validMinutesAnswer
	model.defaultForPurpose[sw.PurposeMeetingTitle] = `{"title":"并发标题","keep":false}`
	svc := newTestService(t, st, model, nil, sw.WithCASAttempts(200))

	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n*2)
	for i := 0; i < n; i++ {
		idTitle := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		idMinutes := fmt.Sprintf("00000000-0000-4000-8001-%012d", i+1)
		seedMeeting(t, st, idTitle, func(m map[string]any) {
			m["chars"] = 500
			m["complete"] = false
			m["ended_at"] = "0001-01-01T00:00:00Z"
		})
		seedMeeting(t, st, idMinutes, func(m map[string]any) {
			m["chars"] = 500
		})
		wg.Add(2)
		go func(id string) {
			defer wg.Done()
			if _, err := svc.TitleRecordings(ctx, 1); err != nil {
				errs <- err
			}
		}(idTitle)
		go func(id string) {
			defer wg.Done()
			if _, err := svc.AskMinutes(ctx, id); err != nil {
				errs <- err
			}
		}(idMinutes)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	// Every minute recording has minutes; titles may be throttled per recording
	// but no race or CAS corruption occurred.
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("00000000-0000-4000-8001-%012d", i+1)
		raw := st.partBytes(kbdoc.DomainID(id), kbdoc.DocMinutes)
		if len(raw) == 0 {
			t.Fatalf("meeting %d missing minutes", i+1)
		}
	}
}

// TestMultiPartMinutesMerge drives the chunk -> per-part notes -> merge path
// with a transcript large enough to force multiple chunks.
func TestMultiPartMinutesMerge(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	model := newFakeModel()
	// Chunk calls return notes that cite lines; the merge returns the final.
	partAnswer := `{
	  "title":"长会", "headline":"分段要点",
	  "topics":[{"title":"导出","points":[{"text":"大导出有问题","line":2}],"decisions":[]}],
	  "points":[{"text":"大导出有问题","line":2}],
	  "decisions":[],"actions":[],"open":[],"debates":[]
	}`
	mergeAnswer := validMinutesAnswer
	// Long lines force ChunkLines past the 16k one-call threshold.
	long := strings.Repeat("导出上限和回归测试的详细讨论内容", 8)
	segs := make([]map[string]any, 0, 120)
	for i := 1; i <= 120; i++ {
		segs = append(segs, map[string]any{
			"start": float64(i * 10), "end": float64(i*10 + 5),
			"text": fmt.Sprintf("第 %d 句：%s", i, long), "n": i,
		})
	}
	id := "00000000-0000-4000-8000-000000000099"
	seedMeeting(t, st, id, func(m map[string]any) {
		m["segments"] = 300
		m["chars"] = 20000
	})
	// Replace segments with the large fixture (seedMeeting wrote 5).
	rawSegs, _ := jsonMarshal(segs)
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID: kbdoc.DomainID(id), BaseRevision: 1,
		Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: rawSegs}},
	}); err != nil {
		t.Fatal(err)
	}
	// Script enough part responses (chunks count is bounded by the algo).
	for i := 0; i < 40; i++ {
		model.setResponse(sw.PurposeMeetingMinutes, partAnswer)
	}
	model.setResponse(sw.PurposeMeetingMinutes, mergeAnswer)
	svc := newTestService(t, st, model, nil)
	res, err := svc.AskMinutes(ctx, id)
	if err != nil {
		t.Fatalf("AskMinutes multipart: %v", err)
	}
	if res == nil || res.Version != 1 {
		t.Fatalf("result %+v", res)
	}
	calls := model.Calls()
	if len(calls) < 2 {
		t.Fatalf("expected part + merge calls, got %d", len(calls))
	}
	last := calls[len(calls)-1]
	if !contains(last.User, "各段笔记") {
		t.Fatalf("merge user prompt missing parts notes:\n%s", last.User[:400])
	}
}
