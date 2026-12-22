package dispatchcontrol

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"testing"
	"time"
)

var _ sampleStore = (*db.DB)(nil)

type sampleMemory struct {
	revisionDB
	mode string
}

func (m *sampleMemory) Setting(_ context.Context, _ string, out any) (bool, error) {
	return true, json.Unmarshal([]byte(m.mode), out)
}
func (m *sampleMemory) PutSetting(context.Context, string, any) error {
	panic("unexpected setting mutation")
}
func (m *sampleMemory) ReadTodoRun(context.Context, string) (db.TodoRun, error) {
	return db.TodoRun{RunEpoch: 1}, nil
}

func TestDispatchObservedReportPublication(t *testing.T) {
	st := &sampleMemory{mode: `{"mode":"off"}`}
	ctx := t.Context()
	start := time.Now()
	report := func(line string) (bool, error) {
		return Turn(ctx, st, "private-task", "p", "private-box", "private-agent", start, conclusions(start, "private conclusion", line))
	}
	if ok, err := report("private conclusion"); ok || err != nil {
		t.Fatal(ok, err)
	}
	st.mode = `{"mode":"shadow","provider":"dispatch-policy","projects":["p"]}`
	if ok, err := report("different"); ok || err != nil {
		t.Fatal(ok, err)
	}
	results := make(chan bool, 16)
	for range cap(results) {
		go func() {
			ok, err := report("private conclusion")
			if err != nil {
				t.Error(err)
			}
			results <- ok
		}()
	}
	wins := 0
	for range cap(results) {
		if <-results {
			wins++
		}
	}
	if wins != 1 {
		t.Fatal(wins)
	}
	first, err := Samples(ctx, st)
	if err != nil || strings.Contains(first, "private") || strings.Contains(first, `"first_stall_at":null`) || !strings.Contains(first, `"stall_samples":1`) {
		t.Fatal(first, err)
	}
	st.mode = `{"mode":"off"}`
	if ok, err := report("private conclusion"); ok || err != nil {
		t.Fatal(ok, err)
	}
	again, err := Samples(ctx, st)
	if err != nil || again != first {
		t.Fatal(again, err)
	}
}
func TestDispatchReviewCyclePublication(t *testing.T) {
	for _, n := range []int{1, 2, 3} {
		st := &sampleMemory{mode: `{"mode":"shadow","provider":"dispatch-policy"}`}
		read := func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
			at := time.Unix(int64(i+1), 0)
			if i == 1 {
				return "accepted", "", 0, at, nil
			}
			if i == 2 {
				return "rework", "external_input", 1, at, nil
			}
			if i == 3 {
				return "rework", "substantive_new", 2, at, nil
			}
			if i == 0 {
				return "rework", "quality_defect", 1, at, nil
			}
			return "rework", "quality_defect", 3 + (i-4)/2, at, []assistantwire.ReviewCheck{{Criterion: "criterion", Evidence: "defect"}}
		}
		for _, want := range []bool{true, false} {
			if _, ok, err := Quality(t.Context(), st, "id", "p", 4+n*2, read); ok != want || err != nil {
				t.Fatal(ok, err)
			}
		}
		var row sample
		if err := json.Unmarshal(st.raw, &row); err != nil || row.Count == nil || *row.Count != n || row.Proposal != []string{"", "retry", "handoff", "keep"}[n] || row.Action != "keep" {
			t.Fatal(row, err)
		}
		got, err := Samples(t.Context(), st)
		if err != nil || !strings.Contains(got, `"first_stall_at":null`) {
			t.Fatal(got, err)
		}
	}
}

func TestDispatchReportMetricsAreNotConclusions(t *testing.T) {
	st := &sampleMemory{mode: `{"mode":"shadow","provider":"dispatch-policy"}`}
	for _, line := range []string{"耗时 45 分钟", "Token 消耗 120000", "工具调用 230 次", "改动量 900 行", "duration: 600s", "tokens: 2391", "tool calls: 42", "diff: 300 lines"} {
		if ok, err := Turn(t.Context(), st, "t", "p", "box", "s", time.Unix(1, 0), conclusions(time.Unix(1, 0), line, line)); ok || err != nil {
			t.Fatal(line, ok, err)
		}
	}
	if st.rev != 0 {
		t.Fatal("counter generated an observation")
	}
}

func TestDispatchReviewMissingIdentityNoUpgrade(t *testing.T) {
	st := &sampleMemory{mode: `{"mode":"shadow","provider":"dispatch-policy"}`}
	_, ok, err := Quality(t.Context(), st, "t", "p", 2, func(i int) (string, string, int, time.Time, []assistantwire.ReviewCheck) {
		return "rework", "quality_defect", i + 1, time.Now(), nil
	})
	if ok || err != ErrRejected || st.rev != 0 {
		t.Fatal(ok, err, st.rev)
	}
}

func conclusions(at time.Time, a, b string) []proto.Item {
	return []proto.Item{
		{ID: "first", AssistantRound: Digest("r1"), TS: at, Role: "assistant", Kind: proto.KindText, Text: a},
		{ID: "second", AssistantRound: Digest("r2"), TS: at, Role: "assistant", Kind: proto.KindText, Text: b},
	}
}
