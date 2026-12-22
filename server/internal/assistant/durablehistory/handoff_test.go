package durablehistory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type handoffItemsStore struct {
	PageStore
	rows []logwire.Item
}

func (h handoffItemsStore) ConversationItems(context.Context, string, string, string, int, int, int, bool) ([]logwire.Item, error) {
	return h.rows, nil
}

// The handoff read from stored history leaves background rounds out the same way the node does.
func TestStoredHandoffCanLeaveTheBackgroundRoundsOut(t *testing.T) {
	var rows []logwire.Item
	for i, it := range []proto.Item{
		{Role: "user", Kind: proto.KindText, Text: "plan the trip", ClientMsgID: "m1"},
		{Role: "assistant", Kind: proto.KindText, Text: "Here is a plan."},
		{Role: "user", Kind: proto.KindText, Text: "check the build task", Source: &proto.MessageSource{Kind: proto.SourceSupervision}},
		{Role: "assistant", Kind: proto.KindToolUse, Text: "tool"},
		{Role: "assistant", Kind: proto.KindText, Text: "The build task is on track."},
		{Role: "user", Kind: proto.KindText, Text: "hello from the side", Source: &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "side"}},
		{Role: "assistant", Kind: proto.KindText, Text: "Answered the side conversation."},
		{Role: "user", Kind: proto.KindText, Text: "book the hotel", ClientMsgID: "m2"},
		{Role: "assistant", Kind: proto.KindText, Text: "Booked."},
	} {
		it.ID, it.Seq = fmt.Sprintf("i%d", i+1), i+1
		row, err := logread.Bound(it)
		if err != nil || !row.Complete {
			t.Fatalf("item %d: %+v %v", i, row, err)
		}
		rows = append(rows, row)
	}
	tail := len(rows)
	// No coverage is recorded, so the handoff is partial, as it is while the source is offline.
	h := &db.ConversationHistory{MachineID: "server", SessionID: "conv1", History: "h1", TailSeq: &tail, SummaryKnown: true,
		Summary: "the plan so far"}
	recent := func(skip bool) string {
		out, ok := New(nil).Handoff(t.Context(), handoffItemsStore{rows: rows}, h, true, skip)
		if !ok {
			t.Fatalf("no handoff (skip %v)", skip)
		}
		var got struct {
			Summary string `json:"summary"`
			Partial bool   `json:"partial"`
			Recent  []struct {
				Text string `json:"text"`
			} `json:"recent"`
		}
		if err := json.Unmarshal(out, &got); err != nil || got.Summary != "the plan so far" || !got.Partial {
			t.Fatalf("handoff (skip %v): %s %v", skip, out, err)
		}
		var texts []string
		for _, r := range got.Recent {
			texts = append(texts, r.Text)
		}
		return strings.Join(texts, "|")
	}
	if got, want := recent(false), "plan the trip|Here is a plan.|check the build task|The build task is on track.|hello from the side|"+
		"Answered the side conversation.|book the hotel|Booked."; got != want {
		t.Fatalf("every round:\n got %s\nwant %s", got, want)
	}
	if got, want := recent(true), "plan the trip|Here is a plan.|book the hotel|Booked."; got != want {
		t.Fatalf("the owner's own:\n got %s\nwant %s", got, want)
	}
}
