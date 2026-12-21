package views

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

type timelineCacheHost struct {
	Host
	life        context.Context
	history, fp string
	items       []proto.Item
	calls       int
}

func (h *timelineCacheHost) RunCtx() context.Context                        { return h.life }
func (h *timelineCacheHost) TimelineHighlightsEnabled(context.Context) bool { return true }
func (h *timelineCacheHost) ModelPaused(error) (bool, bool)                 { return false, false }
func (h *timelineCacheHost) InfoTagFailure(error) string                    { return "synthetic" }
func (h *timelineCacheHost) ConversationEvent(context.Context, string, any) {}
func (h *timelineCacheHost) TimelineImportanceFingerprint(context.Context) (string, error) {
	return h.fp, nil
}
func (h *timelineCacheHost) ReadTimelineImportanceItems(_ context.Context, _, _, _ string, turns int, _ bool) (string, []proto.Item, bool) {
	return h.history, h.items[max(0, len(h.items)-2*turns):], true
}
func (h *timelineCacheHost) Chat(ctx context.Context, r ai.Request) (ai.Reply, error) {
	h.calls++
	var in TimelineBatchInput
	if err := json.Unmarshal([]byte(r.Messages[0].Content), &in); err != nil {
		return ai.Reply{}, err
	}
	if len(in.Turns) == 0 {
		return ai.Reply{Text: `{"marks":["decision"],"reason":"chosen"}`}, nil
	}
	var out TimelineBatchOutput
	for _, v := range in.Turns {
		out.Results = append(out.Results, TimelineBatchItemOutput{Turn: v.Turn, Marks: []string{"decision"}, Reason: "chosen"})
	}
	b, _ := json.Marshal(out)
	return ai.Reply{Text: string(b)}, nil
}
func (h *timelineCacheHost) TimelineImportancePurposeModel() *ai.Client {
	return ai.NewRun(ai.Config{}, h.Chat)
}
func newTimelineCacheHost(n int) *timelineCacheHost {
	h := &timelineCacheHost{life: context.Background(), history: "h", fp: "fp"}
	for i := 0; i < n; i++ {
		h.items = append(h.items, proto.Item{ID: fmt.Sprintf("u%d#0", i), Seq: 2*i + 1, Role: "user", Kind: proto.KindText, Text: "question", TS: time.Now()}, proto.Item{ID: fmt.Sprintf("a%d#0", i), Seq: 2*i + 2, Role: "assistant", Kind: proto.KindText, Text: "answer", TS: time.Now()})
	}
	return h
}
func TestTimelineStorageRollbackPG(t *testing.T) {
	url := os.Getenv(dbtest.Env)
	if url == "" {
		t.Skip("needs isolated Postgres")
	}
	ctx := t.Context()
	d, e := db.Open(ctx, url, db.ManagerSet)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	row := db.TimelineTurnJudgment{MachineID: "m", SessionID: "rollback", History: "synthetic", ItemID: "ok", Seq: 1, PromptVersion: 1}
	bad := row
	bad.ItemID = proto.UserInputItemID(strings.Repeat("x", 513))
	err := d.UpsertTimelineTurnJudgments(ctx, []db.TimelineTurnJudgment{row, bad})
	if err == nil || !strings.Contains(err.Error(), "23514") {
		t.Fatalf("want check violation, got %v", err)
	}
	rows, e := d.TimelineTurnJudgments(ctx, row.MachineID, row.SessionID, row.History)
	if e != nil || len(rows) != 0 {
		t.Fatalf("partial write: rows=%d err=%v", len(rows), e)
	}
	t.Log("SQLSTATE 23514; zero rows after failed transaction")
}

func TestTimelineProbeWindow(t *testing.T) {
	h := newTimelineCacheHost(6)
	before := extractTimelineImportanceTurns(h.items)
	h.items[3].Text = "replacement"
	after := extractTimelineImportanceTurns(h.items)
	if len(before) != 6 || len(after) != 6 {
		t.Fatal("bad fixture")
	}
	for i := range before {
		changed := before[i].hash != after[i].hash
		t.Logf("index=%d changed=%v", i, changed)
		if changed != (i >= 1 && i <= 3) {
			t.Errorf("wrong invalidation at %d", i)
		}
	}
}
