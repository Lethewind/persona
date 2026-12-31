package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// switchedHost has a conversation that went on, on another computer, in a second segment. Each computer has its own transcript, and
// what the conversation is made of comes from the store.
type switchedHost struct {
	rewindHost
	nodes map[string]*transcriptNode // by computer
	away  map[string]bool            // whose items cannot be read
}

type switchedDevices struct {
	*transcriptNode // for what a rewind does not ask
	h               switchedHost
}

func (d switchedDevices) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	return d.h.CallNode(ctx, machine, method, raw)
}

func (h switchedHost) PhysicalDevices() ports.Devices { return switchedDevices{h.nodes["first"], h} }
func (h switchedHost) CallNode(ctx context.Context, machine, method string, raw json.RawMessage) (json.RawMessage, error) {
	if method == assistantwire.DeviceSessionItems && h.away[machine] {
		return nil, errors.New("not now")
	}
	return h.nodes[machine].CallNode(ctx, machine, method, raw)
}
func (h switchedHost) ReadPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return h.CallNode(ctx, machine, method, raw)
}
func (h switchedHost) LogicalConversation(ctx context.Context, _ ports.LogicalConversationStore, machine, sid string) (*db.LogicalConversation, error) {
	return h.store.LogicalConversation(ctx, machine, sid)
}
func (h switchedHost) LogicalRewind(ctx context.Context, _ string, call devicewire.NodeCall) (json.RawMessage, bool, error) {
	params, err := editObject(call.Params, func(doc map[string]json.RawMessage) {
		var target string
		_ = json.Unmarshal(doc["target_item_id"], &target)
		_, own, _ := proto.ParseSegmentItemID(target)
		doc["target_item_id"], _ = json.Marshal(own)
	})
	if err != nil {
		return nil, true, err
	}
	out, err := h.CallNode(ctx, "second", call.Method, params)
	return out, true, err
}

// switched is a conversation of one turn on the first computer and as many on the second. refused: all of the second's is one turn,
// which was refused at its end, so a rewind to that goes back to its beginning.
func switched(t *testing.T, turns int, refused bool) switchedHost {
	t.Helper()
	store, dir, superseded := openRewindDB(t), t.TempDir(), []string(nil)
	h := switchedHost{rewindHost{fakeHost: fakeHost{platformtest.NewBase(t)}, store: store, superseded: &superseded}, map[string]*transcriptNode{}, map[string]bool{}}
	history := map[string]string{}
	for machine, n := range map[string]int{"first": 1, "second": turns} {
		var file strings.Builder
		parent, enc := any(nil), json.NewEncoder(&file)
		for i := range 2 * n {
			role, uuid := "user", fmt.Sprintf("%su%d", machine[:1], i/2+1)
			if i%2 == 1 || refused && i > 0 {
				role, uuid = "assistant", fmt.Sprintf("%sa%d", machine[:1], i)
			}
			message := map[string]any{"id": "m" + uuid, "role": role, "content": []any{map[string]any{"type": "text", "text": "words of " + uuid}}}
			line := map[string]any{"type": role, "uuid": uuid, "parentUuid": parent, "timestamp": "2026-01-02T10:00:00Z", "message": message}
			if refused && machine == "second" && i == 2*n-1 {
				line["isApiErrorMessage"], message["stop_reason"] = true, "refusal"
			}
			if err := enc.Encode(line); err != nil {
				t.Fatal(err)
			}
			parent = uuid
		}
		path := filepath.Join(dir, machine+".jsonl")
		if err := os.WriteFile(path, []byte(file.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		f := transcript.NewFile(path)
		_, span, err := f.RefreshSpan()
		if err != nil {
			t.Fatal(err)
		}
		h.nodes[machine], history[machine] = &transcriptNode{path: path, file: f}, span.History
	}
	ctx := t.Context()
	for _, err := range []error{
		store.AdoptConversation(ctx, "first", "chat", "one", "claude", history["first"]),
		store.BeginConversationSwitch(ctx, "first", "chat", db.ConversationSwitch{OperationID: "op", ExpectedEpoch: 1, SourceSegment: "one", TargetSegment: "two", Request: json.RawMessage(`{}`)}),
		store.PrepareConversationSegment(ctx, "first", "chat", "op", logwire.Segment{ID: "two", MachineID: "second", SessionID: "chat-2", Engine: "claude", SourceHistory: history["second"]}, db.SegmentRoute{}, 2),
		store.ActivateConversationSegment(ctx, "first", "chat", "op", 1),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// rewind goes back to the second computer's item target; it returns what the manager kept.
func (h switchedHost) rewind(t *testing.T, target string) ([]db.ConversationBranch, error) {
	t.Helper()
	_, failed := New(h).Rewind(t.Context(), "first", devicewire.NodeCall{MachineID: "first", Method: assistantwire.DeviceSessionRewind,
		Params: json.RawMessage(`{"session_id":"chat","target_item_id":"` + proto.SegmentItemID("two", target) + `","restore":"conversation","reason":"rewind"}`)})
	kept, err := h.store.ListCommittedBranches(t.Context(), "first", "chat")
	if err != nil {
		t.Fatal(err)
	}
	return kept, failed
}

// shown is the end of the conversation as a client reads it now, with the branches that are offered there.
func (h switchedHost) shown(t *testing.T) (items []proto.Item, tails []proto.BranchSummary) {
	t.Helper()
	c, params := New(h), json.RawMessage(`{"session_id":"chat","limit":80}`)
	for try := 0; ; try++ {
		conv, err := h.store.LogicalConversation(t.Context(), "first", "chat")
		if err != nil {
			t.Fatal(err)
		}
		page, err := c.Call(t.Context(), h.store, conv, assistantwire.DeviceSessionItems, params)
		if errors.Is(err, db.ErrConversationHistoryChanged) && try == 0 { // the first to see the rewind: a client asks again
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Items []proto.Item          `json:"items"`
			Tails []proto.BranchSummary `json:"tail_branches"`
		}
		if err := json.Unmarshal(c.OverlayBranches(t.Context(), "first", params, page), &out); err != nil {
			t.Fatal(err)
		}
		return out.Items, out.Tails
	}
}

// A cut at the first item since the switch goes on after the last one before it, however long the conversation went on since, also when
// the computer moved it there, and when that is an older one, which does not say what it cut.
func TestARewindToTheSwitchGoesOnAfterTheSegmentBefore(t *testing.T) {
	for _, tc := range []struct {
		name, target   string
		turns          int
		refused, older bool
	}{
		{name: "asked for", target: "su1#0", turns: 2},
		{name: "asked for in a long one", target: "su1#0", turns: 300},
		{name: "moved there in a long one", target: "sa599#0", turns: 300, refused: true},
		{name: "in a long one on an older computer", target: "su1#0", turns: 300, older: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := switched(t, tc.turns, tc.refused)
			h.nodes["second"].older = tc.older
			kept, err := h.rewind(t, tc.target)
			if err != nil || len(kept) != 1 || kept[0].AnchorItemID != "fa1#0" || string(kept[0].ReplacedItemID) != proto.SegmentItemID("two", "su1#0") || kept[0].ItemCount != 2*tc.turns {
				t.Fatalf("kept %+v, %v", kept, err)
			}
			if items, tails := h.shown(t); len(items) != 2 || len(tails) != 1 || tails[0].BranchID != kept[0].ID {
				t.Fatalf("shows %d items and the branches %+v", len(items), tails)
			}
		})
	}
}

// When the manager cannot tell what a cut goes on after, or does not hear of it at all, it keeps nothing wrong: the branch the computer
// lists is shown, at its place.
func TestARewindAfterASwitchIsNeverLostNorMisplaced(t *testing.T) {
	for _, tc := range []struct {
		name, target, anchor string
		away                 []string
		lost                 bool
	}{
		{name: "nothing can be read", target: "su1#0", anchor: "fa1#0", away: []string{"first", "second"}},
		{name: "the first computer cannot be read", target: "su1#0", anchor: "fa1#0", away: []string{"first"}},
		{name: "the answer is lost", target: "su2#0", anchor: proto.SegmentItemID("two", "sa1#0"), lost: true},
		{name: "the answer is lost at the switch", target: "su1#0", anchor: "fa1#0", lost: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := switched(t, 2, false)
			for _, machine := range tc.away {
				h.away[machine] = true
			}
			if tc.lost {
				h.nodes["second"].lost = errors.New("connection lost")
			}
			kept, err := h.rewind(t, tc.target)
			if (err != nil) != tc.lost || len(kept) != 0 {
				t.Fatalf("kept %+v, %v", kept, err)
			}
			clear(h.away)
			_, tails := h.shown(t)
			own, _, _ := strings.Cut(tc.target, "#")
			if len(tails) != 1 || string(tails[0].BranchID) != "node:"+own || string(tails[0].AnchorItemID) != tc.anchor {
				t.Fatalf("the branches %+v", tails)
			}
		})
	}
}
