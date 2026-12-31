package logicalhistory

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// branchHost is fakeHost with one machine, whose node reports these branches for every conversation.
type branchHost struct {
	fakeHost
	node *branchNode
}

func (h branchHost) PhysicalDevices() ports.Devices { return h.node }

type branchNode struct {
	ports.Devices
	points []proto.BranchPoint
}

func (n *branchNode) CallNode(context.Context, string, string, json.RawMessage) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"branches": n.points})
}

func TestBranchesSuppressInterruptOnlyVersions(t *testing.T) {
	node := &branchNode{points: []proto.BranchPoint{
		{RootUUID: "interrupted-empty", AnchorUUID: "anchor", SupersededUUID: "current"},
		{RootUUID: "interrupted-identical", AnchorUUID: "anchor", SupersededUUID: "current", Preview: "Current prompt", ItemCount: 2},
		{RootUUID: "interrupted-partial", AnchorUUID: "anchor", SupersededUUID: "current", Preview: "Other prompt", ItemCount: 3},
		{RootUUID: "empty-manual", AnchorUUID: "anchor", SupersededUUID: "current", Manual: true},
	}}
	c := New(branchHost{fakeHost{platformtest.NewBase(t)}, node})
	ctx := t.Context()
	if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
		ID: "br_empty", GroupID: "bg_edit", MachineID: "server", SessionID: "agent-1",
		AnchorItemID: "anchor#0", ReplacedItemID: "empty#0", Kind: proto.BranchKindRewind,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CommitPendingBranch(ctx, "br_empty"); err != nil {
		t.Fatal(err)
	}
	params := json.RawMessage(`{"session_id":"agent-1","limit":80}`)
	page := json.RawMessage(`{"history":"h1.r4","items":[
		{"id":"anchor#0","seq":1,"role":"assistant","kind":"text","text":"Previous reply"},
		{"id":"current#0","seq":8,"role":"user","kind":"text","text":"Current prompt"}
	]}`)
	if got := c.OverlayBranches(ctx, "server", params, page); !bytes.Equal(got, page) {
		t.Fatalf("interrupt-only branches changed the page: %s", got)
	}
	node.points = append(node.points, proto.BranchPoint{
		RootUUID: "edited", AnchorUUID: "anchor", SupersededUUID: "current", Preview: "Original prompt", ItemCount: 1, Manual: true,
	})
	var projected struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(c.OverlayBranches(ctx, "server", params, page), &projected); err != nil {
		t.Fatal(err)
	}
	group := projected.Items[1].BranchGroup
	if group == nil || group.CurrentIndex != 2 || group.Total != 2 || group.Versions[0].BranchID != "node:edited" {
		t.Fatalf("expected only the recorded edit, got %+v", group)
	}
}

// The computer answers a preview by its own transcript's id; the conversation names it under the active segment. What else the
// preview says goes through as it is, fields this version does not know included.
func TestPublicRewindPreviewNamesTheActiveSegment(t *testing.T) {
	c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{}})
	public := func(method string, active logwire.Segment, raw json.RawMessage) json.RawMessage {
		return c.PublicRewindPreview(t.Context(), method, "server", "chat", active, raw)
	}
	raw := json.RawMessage(`{"later":true,"target_item_id":"u2#0","turns":3}`)
	first := logwire.Segment{ID: "seg1", Ordinal: 1}
	if got := public(assistantwire.DeviceSessionRewindPreview, first, raw); !bytes.Equal(got, raw) {
		t.Fatalf("the first segment: %s", got)
	}
	var got struct {
		TargetItemID string `json:"target_item_id"`
		Turns        int    `json:"turns"`
		Later        bool   `json:"later"`
	}
	second := logwire.Segment{ID: "seg2", Ordinal: 2}
	if err := json.Unmarshal(public(assistantwire.DeviceSessionRewindPreview, second, raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.TargetItemID != proto.SegmentItemID("seg2", "u2#0") || got.Turns != 3 || !got.Later {
		t.Fatalf("a later segment: %+v", got)
	}
	if got := public(assistantwire.DeviceSessionRewind, second, raw); !bytes.Equal(got, raw) {
		t.Fatalf("another method's answer: %s", got)
	}
	if odd := json.RawMessage(`[]`); !bytes.Equal(public(assistantwire.DeviceSessionRewindPreview, second, odd), odd) {
		t.Fatal("an answer of another shape was changed")
	}
}

// movingNode cuts a rewind to u3 at u2, as Claude Code's does out of a refused turn, and says so; old does not move.
type movingNode struct {
	ports.Devices
	old   bool
	asked []proto.ItemID
}

func (*movingNode) Request(context.Context, string, json.RawMessage) (any, bool, error) {
	return nil, false, nil
}

func (n *movingNode) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	var p struct {
		TargetItemID proto.ItemID       `json:"target_item_id"`
		Reason       proto.RewindReason `json:"reason"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	switch method {
	case assistantwire.DeviceSessionItems:
		return json.RawMessage(`{"history":"h1","items":[
			{"id":"u1#0","seq":1,"ts":"2026-01-02T10:00:00Z","role":"user","kind":"text","text":"Hi"},
			{"id":"a1#0","seq":2,"ts":"2026-01-02T10:00:01Z","role":"assistant","kind":"text","text":"Hello"},
			{"id":"u2#0","seq":3,"ts":"2026-01-02T10:01:00Z","role":"user","kind":"text","text":"The refused question"},
			{"id":"a2#0","seq":4,"ts":"2026-01-02T10:01:01Z","role":"assistant","kind":"text","text":"Refused"},
			{"id":"u3#0","seq":5,"ts":"2026-01-02T10:02:00Z","role":"user","kind":"text","text":"The next question"},
			{"id":"a3#0","seq":6,"ts":"2026-01-02T10:02:01Z","role":"assistant","kind":"text","text":"Refused too"}]}`), nil
	case assistantwire.DeviceSessionRewind:
		n.asked = append(n.asked, p.TargetItemID)
		if n.old || p.Reason == proto.RewindReasonEdit {
			return json.RawMessage(`{"prompt":""}`), nil
		}
		return json.RawMessage(`{"prompt":"","target_item_id":"u2#0","moved":true}`), nil
	}
	return json.RawMessage(`{}`), nil
}

type movingHost struct {
	fakeHost
	node       *movingNode
	superseded *[]string
}

func (h movingHost) PhysicalDevices() ports.Devices                            { return h.node }
func (movingHost) IsMain(context.Context, string, string) bool                 { return true }
func (h movingHost) SupersedeQuotes(_ context.Context, _ string, ids []string) { *h.superseded = ids }
func (movingHost) RawFeed(context.Context, string, time.Time) ([]assistantwire.FeedItem, error) {
	at := time.Date(2026, 1, 2, 10, 0, 2, 0, time.UTC)
	return []assistantwire.FeedItem{{ID: "first", At: at}, {ID: "refused", At: at.Add(time.Minute)}, {ID: "next", At: at.Add(2 * time.Minute)}}, nil
}

// A rewind the computer moves to an earlier item archives everything that goes, with its cards and quotes, not only what lies after
// the item asked for, and says that it moved. An edit is not moved, nor is a rewind on a computer that says nothing of it.
func TestRewindArchivesTheActualCut(t *testing.T) {
	for _, tc := range []struct {
		name, reason, from, anchor string
		old                        bool
		gone                       []string
		cards                      []proto.FeedID
	}{
		{"moved", "rewind", "u2#0", "a1#0", false, []string{"u2#0", "a2#0", "u3#0", "a3#0"}, []proto.FeedID{"refused", "next"}},
		{"edit", "edit", "u3#0", "a2#0", false, []string{"u3#0", "a3#0"}, []proto.FeedID{"next"}},
		{"older node", "rewind", "u3#0", "a2#0", true, []string{"u3#0", "a3#0"}, []proto.FeedID{"next"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, superseded := &movingNode{old: tc.old}, []string(nil)
			c := New(movingHost{fakeHost{platformtest.NewBase(t)}, node, &superseded})
			out, err := c.Rewind(t.Context(), "server", devicewire.NodeCall{MachineID: "server", Method: assistantwire.DeviceSessionRewind,
				Params: json.RawMessage(`{"session_id":"chat","target_item_id":"u3#0","restore":"conversation","reason":"` + tc.reason + `"}`)})
			if err != nil {
				t.Fatal(err)
			}
			branches, err := c.listCommittedBranches(t.Context(), "server", "chat")
			if err != nil || len(branches) != 1 {
				t.Fatalf("branches %+v, %v", branches, err)
			}
			b, moved := branches[0], tc.from != "u3#0"
			if string(b.AnchorItemID) != tc.anchor || string(b.ReplacedItemID) != tc.from || b.ItemCount != len(tc.gone) || !slices.Equal(b.FeedIDs, tc.cards) {
				t.Errorf("branch from %s after %s, %d items, cards %v", b.ReplacedItemID, b.AnchorItemID, b.ItemCount, b.FeedIDs)
			}
			if !slices.Equal(superseded, tc.gone) {
				t.Errorf("superseded %v, want %v", superseded, tc.gone)
			}
			if len(node.asked) != 1 || node.asked[0] != "u3#0" || bytes.Contains(out, []byte(`"moved":true`)) != moved {
				t.Errorf("the computer was asked for %v; answer %s", node.asked, out)
			}
		})
	}
}

type subtreeHost struct {
	conversationReadHost
	items []proto.Item
}

func (h subtreeHost) ReadPhysical(_ context.Context, machine, method string, _ any) (json.RawMessage, error) {
	if machine != "second" || method != assistantwire.DeviceSessionBranchSubtree {
		return nil, errNoDevices
	}
	return json.Marshal(map[string]any{"items": h.items})
}

func TestSegmentBranchFingerprints(t *testing.T) {
	const digest = "abcdef0123456789abcdef0123456789"
	const prefix = "segment:TwO:"
	conv := &db.LogicalConversation{Segments: []logwire.Segment{
		{ID: "one", Ordinal: 1, State: "retired"},
		{ID: "TwO", Ordinal: 2, State: "active", MachineID: "second", SessionID: "physical"},
	}}
	items := []proto.Item{
		{ID: "line1#0", Seq: 1, SourceFingerprint: digest},
		{ID: prefix + "line2#0", Seq: 2, SourceFingerprint: prefix + digest},
		{ID: "stable", Seq: 3},
	}
	check := func(t *testing.T, got []proto.Item) {
		t.Helper()
		if len(got) != 3 || got[0].ID != prefix+"line1#0" || got[0].SourceFingerprint != prefix+digest ||
			got[1].ID != prefix+"line2#0" || got[1].SourceFingerprint != prefix+digest ||
			got[2].ID != prefix+"stable" || got[2].SourceFingerprint != "" {
			t.Errorf("incorrect branch identities: %+v", got)
		}
	}
	t.Run("cut and archive", func(t *testing.T) {
		raw, err := json.Marshal(cutReport{Target: "line1#0", Cut: &assistantwire.RewindReport{Items: items}})
		if err != nil {
			t.Fatal(err)
		}
		report, _ := readCutReport(raw, conv)
		check(t, report.Cut.Items)
		c := New(fakeHost{platformtest.NewBase(t)})
		ctx := t.Context()
		if _, err := c.createPendingBranch(ctx, db.ConversationBranchSnapshot{
			ID: "branch", GroupID: "group", MachineID: "origin", SessionID: "logical",
			ReplacedItemID: report.Target, Kind: proto.BranchKindRewind, Items: report.Cut.Items,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.commitBranch(ctx, "branch"); err != nil {
			t.Fatal(err)
		}
		found, err := c.findArchivedBranchItem(ctx, "origin", "logical", prefix+"line1#0")
		if err != nil || found == nil || found.Item.SourceFingerprint != prefix+digest {
			t.Fatalf("archived item lost its public fingerprint: %+v, %v", found, err)
		}
	})
	t.Run("node subtree", func(t *testing.T) {
		base := platformtest.NewBase(t)
		base.SetStore(&struct {
			*platformtest.MemStore
			ports.LogicalConversationStore
		}{base.MemStore(), inputStore{conv: conv}})
		c := New(subtreeHost{conversationReadHost{fakeHost{base}}, items})
		sub, err := c.readNodeSubtree(t.Context(), "origin", "logical", "root", false)
		if err != nil {
			t.Fatal(err)
		}
		check(t, sub.items)
	})
}
