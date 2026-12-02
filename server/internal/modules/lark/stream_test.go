package lark

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

// Clearing live streamed text (e.g. when a turn transitions from text output into a tool call) must update the card
// entity via FeishuCardUpdate instead of calling FeishuCardStream with an empty string, which Feishu CardKit rejects
// with 99992402 ("field validation failed") and permanently disables streaming for the run.
func TestKitProgressClearsStreamedTextWithoutEmptyStreamCall(t *testing.T) {
	f := newFakeHub()
	f.answerApp(AppFeishu, FeishuCardUpdate, func(json.RawMessage) (any, error) { return map[string]any{}, nil })
	f.answerApp(AppFeishu, FeishuCardStream, func(raw json.RawMessage) (any, error) {
		var p struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &p)
		if p.Text == "" {
			return nil, feishuAPIError(99992402)
		}
		return map[string]any{}, nil
	})
	s := newTestService(t, f)
	sink := s.sink()
	r := &channel.Run{ID: "run1", Ext: map[string]string{"card_id": "card_1"}}
	prog := &runLive{kit: &cardKit{id: "card_1"}}

	// 1. Initial streamed text.
	c1 := progressCard("", "Persona", 5*time.Second, []string{"读 `a.go`"}, "正在分析...", assistantwire.RunProgress{})
	if !sink.kitProgress(context.Background(), r, prog, c1) {
		t.Fatal("initial kitProgress failed")
	}
	if prog.kit.off || prog.kit.streamed != "正在分析..." {
		t.Fatalf("after initial stream: off=%v streamed=%q", prog.kit.off, prog.kit.streamed)
	}

	// 2. Live words clear to "" while shape is unchanged or updated: must use FeishuCardUpdate, never empty FeishuCardStream.
	c2 := progressCard("", "Persona", 5*time.Second, []string{"读 `a.go`"}, "", assistantwire.RunProgress{})
	if !sink.kitProgress(context.Background(), r, prog, c2) {
		t.Fatal("clearing kitProgress failed (likely sent empty FeishuCardStream)")
	}
	if prog.kit.off || prog.kit.streamed != "" {
		t.Fatalf("after clear: off=%v streamed=%q", prog.kit.off, prog.kit.streamed)
	}

	// 3. Subsequent non-empty text resumes streaming cleanly.
	c3 := progressCard("", "Persona", 8*time.Second, []string{"读 `a.go`", "运行 `go test`"}, "测试通过", assistantwire.RunProgress{})
	if !sink.kitProgress(context.Background(), r, prog, c3) {
		t.Fatal("resumed kitProgress failed")
	}
	if prog.kit.off || prog.kit.streamed != "测试通过" {
		t.Fatalf("after resume: off=%v streamed=%q", prog.kit.off, prog.kit.streamed)
	}

	streams := f.appParams(AppFeishu, FeishuCardStream)
	if len(streams) != 2 {
		t.Fatalf("FeishuCardStream calls = %d, want 2: %+v", len(streams), streams)
	}
	for i, p := range streams {
		if p["text"] == "" {
			t.Fatalf("FeishuCardStream[%d] sent empty text: %+v", i, p)
		}
	}
	updates := f.appParams(AppFeishu, FeishuCardUpdate)
	if len(updates) < 2 {
		t.Fatalf("FeishuCardUpdate calls = %d, want at least 2 (initial + clear)", len(updates))
	}
}
