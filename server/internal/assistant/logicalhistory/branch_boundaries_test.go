package logicalhistory

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type pagedTranscriptDevices struct {
	ports.Devices
	items          []proto.Item
	branches       []proto.BranchPoint
	pageSize       int
	emitFromSeq    bool
	beforeSeqCalls []int
	emptyPageGap   map[int]int // before_seq -> from_seq for an empty non-item page
}

func (d *pagedTranscriptDevices) CallNode(_ context.Context, _, method string, raw json.RawMessage) (json.RawMessage, error) {
	switch method {
	case assistantwire.DeviceSessionBranches:
		return json.Marshal(map[string]any{"branches": d.branches})
	case assistantwire.DeviceSessionItems:
		var p struct {
			Limit     int `json:"limit"`
			BeforeSeq int `json:"before_seq"`
		}
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
		d.beforeSeqCalls = append(d.beforeSeqCalls, p.BeforeSeq)
		if gapFrom, ok := d.emptyPageGap[p.BeforeSeq]; ok {
			return json.Marshal(map[string]any{
				"history":  "h1",
				"items":    []proto.Item{},
				"from_seq": gapFrom,
				"has_more": true,
			})
		}
		var eligible []proto.Item
		for _, it := range d.items {
			if p.BeforeSeq > 0 && it.Seq >= p.BeforeSeq {
				continue
			}
			eligible = append(eligible, it)
		}
		limit := d.pageSize
		if limit <= 0 || (p.Limit > 0 && p.Limit < limit) {
			limit = p.Limit
		}
		start := max(0, len(eligible)-limit)
		page := eligible[start:]
		hasMore := start > 0
		res := map[string]any{
			"history":  "h1",
			"items":    page,
			"has_more": hasMore,
		}
		if d.emitFromSeq {
			from := 0
			if hasMore && len(page) > 0 {
				from = page[0].Seq - 1
			}
			res["from_seq"] = from
		}
		return json.Marshal(res)
	}
	return json.RawMessage(`{}`), nil
}

type pagedBranchHost struct {
	fakeHost
	devs ports.Devices
}

func (h pagedBranchHost) PhysicalDevices() ports.Devices { return h.devs }

type waitingPreviewStore struct {
	*platformtest.MemStore
	waiting int
}

func (s *waitingPreviewStore) ConversationInputUnsettled(context.Context, string, string) (bool, error) {
	return false, nil
}

func (s *waitingPreviewStore) ConversationInputsWaiting(context.Context, string, string) (int, error) {
	return s.waiting, nil
}

func TestReadBackFromSeqBoundaryAndFirstSeq(t *testing.T) {
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	items := make([]proto.Item, 5)
	for i := range items {
		seq := i + 1
		items[i] = proto.Item{
			ID:   fmt.Sprintf("u%d#0", seq),
			Seq:  seq,
			TS:   base.Add(time.Duration(seq) * time.Minute),
			Role: "user",
			Kind: proto.KindText,
			Text: fmt.Sprintf("turn %d", seq),
		}
	}

	t.Run("preserves boundary item and seq 1 with exclusive from_seq", func(t *testing.T) {
		devs := &pagedTranscriptDevices{items: items, pageSize: 2, emitFromSeq: true}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		if !whole {
			t.Fatalf("expected whole=true after reading all pages, got whole=false (calls=%v)", devs.beforeSeqCalls)
		}
		var seqs []int
		for _, it := range got {
			seqs = append(seqs, it.Seq)
		}
		if want := []int{1, 2, 3, 4, 5}; !slices.Equal(seqs, want) {
			t.Fatalf("readBack dropped items across from_seq boundaries: got seqs %v, want %v (before_seq calls=%v)", seqs, want, devs.beforeSeqCalls)
		}
	})

	t.Run("preserves seq 1 when from_seq equals 1 with has_more true", func(t *testing.T) {
		devs := &pagedTranscriptDevices{items: items[:3], pageSize: 2, emitFromSeq: true}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		if !whole {
			t.Fatalf("expected whole=true, got false (calls=%v)", devs.beforeSeqCalls)
		}
		var seqs []int
		for _, it := range got {
			seqs = append(seqs, it.Seq)
		}
		if want := []int{1, 2, 3}; !slices.Equal(seqs, want) {
			t.Fatalf("readBack dropped seq 1 when from_seq=1: got seqs %v, want %v (calls=%v)", seqs, want, devs.beforeSeqCalls)
		}
	})

	t.Run("advances past empty non-item page when from_seq is present", func(t *testing.T) {
		devs := &pagedTranscriptDevices{
			items:        items[:2],
			pageSize:     2,
			emitFromSeq:  true,
			emptyPageGap: map[int]int{0: 2},
		}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		if !whole || len(got) != 2 || got[0].Seq != 1 || got[1].Seq != 2 {
			t.Fatalf("readBack failed to advance past empty page: whole=%v got=%+v calls=%v", whole, got, devs.beforeSeqCalls)
		}
	})
}

func TestReadActiveItemsForBranchMetaFromSeqBoundary(t *testing.T) {
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, TS: base, Role: "user", Kind: proto.KindText, Text: "first"},
		{ID: "a1#0", Seq: 2, TS: base.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
		{ID: "u2#0", Seq: 3, TS: base.Add(2 * time.Minute), Role: "user", Kind: proto.KindText, Text: "second"},
		{ID: "a2#0", Seq: 4, TS: base.Add(3 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "reply 2"},
	}
	devs := &pagedTranscriptDevices{items: items, pageSize: 2, emitFromSeq: true}
	c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
	got, whole := c.readActiveItemsForBranchMeta(t.Context(), "server", "chat", nil, map[proto.LineUUID]bool{"a1": true, "u1": true}, "")
	if !whole {
		t.Fatalf("expected whole=true after reading to start, got false (calls=%v)", devs.beforeSeqCalls)
	}
	var seqs []int
	for _, it := range got {
		seqs = append(seqs, it.Seq)
	}
	if want := []int{1, 2, 3, 4}; !slices.Equal(seqs, want) {
		t.Fatalf("readActiveItemsForBranchMeta dropped boundary items: got seqs %v, want %v (calls=%v)", seqs, want, devs.beforeSeqCalls)
	}
}

func TestOverlayBranchesRootAnchorRequiresConversationStart(t *testing.T) {
	ctx := t.Context()

	setup := func(t *testing.T) *Component {
		t.Helper()
		c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{}})
		if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
			ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
			AnchorItemID: "", ReplacedItemID: "u1_old#0", Kind: proto.BranchKindRewind,
			Preview: "old opening", Items: []proto.Item{{ID: "u1_old#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "old opening"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, "br_root"); err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("has_more tail page does not bind opening branch to later turn", func(t *testing.T) {
		c := setup(t)
		req := json.RawMessage(`{"session_id":"chat","turns":1}`)
		resp := json.RawMessage(`{"history":"h1","has_more":true,"items":[{"id":"u9#0","seq":17,"role":"user","kind":"text","text":"later turn"}]}`)
		out := c.OverlayBranches(ctx, "server", req, resp)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 {
			t.Fatalf("branches=%+v err=%v", branches, err)
		}
		if branches[0].SupersededByItemID != "" {
			t.Fatalf("opening branch bound to unrelated later turn on has_more page: %q (out=%s)", branches[0].SupersededByItemID, out)
		}
	})

	t.Run("after_seq delta does not bind opening branch or emit ghost tail_branches", func(t *testing.T) {
		c := setup(t)
		req := json.RawMessage(`{"session_id":"chat","after_seq":10}`)
		respUser := json.RawMessage(`{"history":"h1","from_seq":10,"to_seq":11,"more_after":false,"items":[{"id":"u6#0","seq":11,"role":"user","kind":"text","text":"delta turn"}]}`)
		_ = c.OverlayBranches(ctx, "server", req, respUser)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 {
			t.Fatalf("branches=%+v err=%v", branches, err)
		}
		if branches[0].SupersededByItemID != "" {
			t.Fatalf("opening branch bound on after_seq delta: %q", branches[0].SupersededByItemID)
		}

		respAssistantOnly := json.RawMessage(`{"history":"h1","from_seq":10,"to_seq":11,"more_after":false,"items":[{"id":"a5#0","seq":11,"role":"assistant","kind":"text","text":"reply"}]}`)
		out := c.OverlayBranches(ctx, "server", req, respAssistantOnly)
		var decoded struct {
			TailBranches []proto.BranchSummary `json:"tail_branches"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.TailBranches) != 0 {
			t.Fatalf("emitted ghost tail_branches on after_seq delta: %+v", decoded.TailBranches)
		}
	})

	t.Run("has_more assistant-only tail page does not emit ghost tail_branches", func(t *testing.T) {
		c := setup(t)
		req := json.RawMessage(`{"session_id":"chat","limit":1}`)
		resp := json.RawMessage(`{"history":"h1","has_more":true,"items":[{"id":"a5#0","seq":10,"role":"assistant","kind":"text","text":"reply"}]}`)
		out := c.OverlayBranches(ctx, "server", req, resp)
		var decoded struct {
			TailBranches []proto.BranchSummary `json:"tail_branches"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			t.Fatal(err)
		}
		if len(decoded.TailBranches) != 0 {
			t.Fatalf("emitted ghost tail_branches on has_more page: %+v", decoded.TailBranches)
		}
	})

	t.Run("include_before_clear pre-clear delta is not history origin", func(t *testing.T) {
		for _, afterSeq := range []int{5, 10} {
			c := setup(t)
			req := json.RawMessage(fmt.Sprintf(`{"session_id":"chat","include_before_clear":true,"after_seq":%d}`, afterSeq))
			respUser := json.RawMessage(fmt.Sprintf(
				`{"history":"h1","clear_floor_seq":10,"from_seq":%d,"to_seq":10,"more_after":false,"items":[{"id":"u6#0","seq":6,"role":"user","kind":"text","text":"pre-clear suffix"}]}`,
				afterSeq,
			))
			_ = c.OverlayBranches(ctx, "server", req, respUser)
			branches, err := c.listCommittedBranches(ctx, "server", "chat")
			if err != nil || len(branches) != 1 {
				t.Fatalf("after_seq=%d: branches=%+v err=%v", afterSeq, branches, err)
			}
			if branches[0].SupersededByItemID != "" {
				t.Fatalf("after_seq=%d: include_before_clear delta bound root branch to suffix item %q", afterSeq, branches[0].SupersededByItemID)
			}

			respAssistantOnly := json.RawMessage(fmt.Sprintf(
				`{"history":"h1","clear_floor_seq":10,"from_seq":%d,"to_seq":10,"more_after":false,"items":[{"id":"a6#0","seq":6,"role":"assistant","kind":"text","text":"pre-clear reply"}]}`,
				afterSeq,
			))
			out := c.OverlayBranches(ctx, "server", req, respAssistantOnly)
			var decoded struct {
				TailBranches []proto.BranchSummary `json:"tail_branches"`
			}
			if err := json.Unmarshal(out, &decoded); err != nil {
				t.Fatal(err)
			}
			if len(decoded.TailBranches) != 0 {
				t.Fatalf("after_seq=%d: include_before_clear delta emitted ghost tail_branches: %+v", afterSeq, decoded.TailBranches)
			}
		}
	})

	t.Run("include_before_clear true start cursor binds at origin while default mode clamps to clear floor", func(t *testing.T) {
		cFull := setup(t)
		reqFull := json.RawMessage(`{"session_id":"chat","include_before_clear":true,"after_seq":0}`)
		respFull := json.RawMessage(`{"history":"h1","clear_floor_seq":10,"from_seq":0,"to_seq":1,"more_after":false,"items":[{"id":"u1_new#0","seq":1,"role":"user","kind":"text","text":"first turn"}]}`)
		_ = cFull.OverlayBranches(ctx, "server", reqFull, respFull)
		branches, err := cFull.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 || branches[0].SupersededByItemID != "u1_new#0" {
			t.Fatalf("include_before_clear start cursor should bind: branches=%+v err=%v", branches, err)
		}

		cClamped := setup(t)
		reqClamped := json.RawMessage(`{"session_id":"chat","after_seq":5}`)
		respClamped := json.RawMessage(`{"history":"h1","clear_floor_seq":10,"from_seq":10,"to_seq":11,"more_after":false,"items":[{"id":"u11#0","seq":11,"role":"user","kind":"text","text":"post-clear first"}]}`)
		_ = cClamped.OverlayBranches(ctx, "server", reqClamped, respClamped)
		branches, err = cClamped.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 || branches[0].SupersededByItemID != "u11#0" {
			t.Fatalf("default mode clamped to clear floor should bind: branches=%+v err=%v", branches, err)
		}
	})
}

type logicalSegmentBranchHost struct {
	fakeHost
	conv *db.LogicalConversation
	devs ports.Devices
}

func (h logicalSegmentBranchHost) PhysicalDevices() ports.Devices { return h.devs }
func (h logicalSegmentBranchHost) LogicalConversation(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
	return h.conv, nil
}
func (h logicalSegmentBranchHost) ReadPhysical(ctx context.Context, machine, method string, params any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return h.devs.CallNode(ctx, machine, method, raw)
}

func TestOverlayBranchesSuppressesVisibleNodeRewindOnStalePage(t *testing.T) {
	ctx := t.Context()

	t.Run("mixed Hub and node group ignores stale node rewind and preserves group chain", func(t *testing.T) {
		node := &branchNode{points: []proto.BranchPoint{{
			RootUUID:       "u2",
			AnchorUUID:     "a0",
			ReplacedItemID: "u2#0",
			Preview:        "node rewound try 2",
			ItemCount:      2,
			Manual:         true,
			CreatedAt:      time.Date(2026, 2, 1, 10, 1, 0, 0, time.UTC),
		}}}
		c := New(branchHost{fakeHost{platformtest.NewBase(t)}, node})
		if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
			ID: "br_v1", GroupID: "bg_edit", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u1#0", Kind: proto.BranchKindRewind,
			Preview: "hub rewound try 1", Items: []proto.Item{{ID: "u1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "hub rewound try 1"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, "br_v1"); err != nil {
			t.Fatal(err)
		}

		req := json.RawMessage(`{"session_id":"chat","limit":80}`)
		stalePage := json.RawMessage(`{"history":"h1.r1","items":[{"id":"a0#0","seq":1,"role":"assistant","kind":"text","text":"anchor"},{"id":"u2#0","seq":2,"role":"user","kind":"text","text":"node rewound try 2"}]}`)
		_ = c.OverlayBranches(ctx, "server", req, stalePage)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 {
			t.Fatalf("branches=%+v err=%v", branches, err)
		}
		if branches[0].SupersededByItemID != "" {
			t.Fatalf("stale page bound Hub branch to rewound node item %q", branches[0].SupersededByItemID)
		}

		// Once the real replacement u3#0 appears, Hub binds cleanly and a later rewind reuses bg_edit.
		node.points[0].SupersededUUID = "u3"
		freshPage := json.RawMessage(`{"history":"h1.r1","items":[{"id":"a0#0","seq":1,"role":"assistant","kind":"text","text":"anchor"},{"id":"u3#0","seq":2,"role":"user","kind":"text","text":"real replacement"}]}`)
		_ = c.OverlayBranches(ctx, "server", req, freshPage)
		branches, err = c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 || branches[0].SupersededByItemID != "u3#0" {
			t.Fatalf("fresh page should bind to u3#0: branches=%+v err=%v", branches, err)
		}
		if got := c.chooseBranchGroupID(ctx, "server", "chat", "a0#0", "u3#0"); got != "bg_edit" {
			t.Fatalf("chooseBranchGroupID split mixed group: got %q, want bg_edit", got)
		}
	})

	t.Run("root_uuid-only visible node branch suppresses multi-block item while non-manual does not", func(t *testing.T) {
		node := &branchNode{points: []proto.BranchPoint{{
			RootUUID:   "u2",
			AnchorUUID: "a0",
			Preview:    "node rewound try 2",
			ItemCount:  2,
			Manual:     true,
		}}}
		c := New(branchHost{fakeHost{platformtest.NewBase(t)}, node})
		if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
			ID: "br_v1", GroupID: "bg_edit", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u1#0", Kind: proto.BranchKindRewind,
			Items: []proto.Item{{ID: "u1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "try 1"}},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, "br_v1"); err != nil {
			t.Fatal(err)
		}

		req := json.RawMessage(`{"session_id":"chat","limit":80}`)
		stalePage := json.RawMessage(`{"history":"h1.r1","items":[{"id":"a0#0","seq":1,"role":"assistant","kind":"text","text":"anchor"},{"id":"u2#1","seq":2,"role":"user","kind":"text","text":"try 2"}]}`)
		_ = c.OverlayBranches(ctx, "server", req, stalePage)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 || branches[0].SupersededByItemID != "" {
			t.Fatalf("root_uuid-only node rewind should suppress u2#1: branches=%+v err=%v", branches, err)
		}

		// Non-manual inferred sibling is not a visible rewind and must not suppress binding.
		node.points[0].Manual = false
		_ = c.OverlayBranches(ctx, "server", req, stalePage)
		branches, err = c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 || branches[0].SupersededByItemID != "u2#1" {
			t.Fatalf("non-manual node branch should not suppress binding: branches=%+v err=%v", branches, err)
		}
	})

	t.Run("readBranchGroupsForPayload suppresses stale node rewind in mixed group", func(t *testing.T) {
		base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
		devs := &pagedTranscriptDevices{
			pageSize:    10,
			emitFromSeq: true,
			items: []proto.Item{
				{ID: "a0#0", Seq: 1, TS: base, Role: "assistant", Kind: proto.KindText, Text: "anchor"},
				{ID: "u2#0", Seq: 2, TS: base.Add(time.Minute), Role: "user", Kind: proto.KindText, Text: "node rewound try 2"},
			},
			branches: []proto.BranchPoint{{
				RootUUID:       "u2",
				AnchorUUID:     "a0",
				ReplacedItemID: "u2#0",
				Preview:        "node rewound try 2",
				ItemCount:      2,
				Manual:         true,
				CreatedAt:      base.Add(time.Minute),
			}},
		}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
		hubBranches := []db.ConversationBranch{{
			ID: "br_v1", GroupID: "bg_edit", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u1#0", VersionIndex: 1,
			ItemCount: 1, State: proto.BranchStateCommitted, CreatedAt: base,
		}}
		groups := c.readBranchGroupsForPayload(ctx, "server", "chat", hubBranches)
		if len(groups) != 1 || groups[0].groupID != "bg_edit" || len(groups[0].entries) != 2 {
			t.Fatalf("expected single merged mixed group with 2 entries, got %+v", groups)
		}
		for _, e := range groups[0].entries {
			if e.branch.SupersededByItemID != "" {
				t.Fatalf("readBranchGroupsForPayload bound stale node rewind %q: %+v", e.branch.SupersededByItemID, groups[0].entries)
			}
		}
	})

	t.Run("switched segment suppresses segment-scoped node rewind on stale page", func(t *testing.T) {
		conv := &db.LogicalConversation{
			MachineID: "first",
			SessionID: "chat",
			Segments: []logwire.Segment{
				{ID: "seg1", Ordinal: 1, State: "retired", MachineID: "first", SessionID: "chat"},
				{ID: "seg2", Ordinal: 2, State: "active", MachineID: "second", SessionID: "chat-2"},
			},
		}
		base := platformtest.NewBase(t)
		base.SetStore(&struct {
			*platformtest.MemStore
			ports.LogicalConversationStore
		}{base.MemStore(), inputStore{conv: conv}})
		node := &branchNode{points: []proto.BranchPoint{{
			RootUUID:  "su2",
			ItemCount: 2,
			Manual:    true,
		}}}
		c := New(logicalSegmentBranchHost{fakeHost: fakeHost{base}, conv: conv, devs: node})
		if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
			ID: "br_seg2", GroupID: "bg_seg2", MachineID: "first", SessionID: "chat",
			AnchorItemID: "fa1#0", ReplacedItemID: proto.ItemID(proto.SegmentItemID("seg2", "su1#0")),
			Kind:  proto.BranchKindRewind,
			Items: []proto.Item{{ID: proto.SegmentItemID("seg2", "su1#0"), Seq: 3, Role: "user", Kind: proto.KindText, Text: "seg2 v1"}},
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, "br_seg2"); err != nil {
			t.Fatal(err)
		}

		req := json.RawMessage(`{"session_id":"chat","limit":80}`)
		stalePage := json.RawMessage(fmt.Sprintf(
			`{"history":"logical:1","items":[{"id":"fa1#0","seq":2,"role":"assistant","kind":"text","text":"seg1 end"},{"id":%q,"seq":3,"role":"user","kind":"text","text":"seg2 v2"}]}`,
			proto.SegmentItemID("seg2", "su2#0"),
		))
		_ = c.OverlayBranches(ctx, "first", req, stalePage)
		branches, err := c.listCommittedBranches(ctx, "first", "chat")
		if err != nil || len(branches) != 1 || branches[0].SupersededByItemID != "" {
			t.Fatalf("segment-scoped node rewind should suppress stale segment item: branches=%+v err=%v", branches, err)
		}
	})
}

func TestReadBranchGroupsForPayloadPartialTailDoesNotMisbindRootAnchor(t *testing.T) {
	ctx := t.Context()
	base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
	devs := &pagedTranscriptDevices{
		pageSize:    2,
		emitFromSeq: true,
		items: []proto.Item{
			{ID: "u1_real#0", Seq: 1, TS: base, Role: "user", Kind: proto.KindText, Text: "real first"},
			{ID: "a1#0", Seq: 2, TS: base.Add(time.Minute), Role: "assistant", Kind: proto.KindText, Text: "reply 1"},
			{ID: "a2#0", Seq: 3, TS: base.Add(2 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "anchor 2"},
			{ID: "u3#0", Seq: 4, TS: base.Add(3 * time.Minute), Role: "user", Kind: proto.KindText, Text: "third turn"},
		},
		branches: []proto.BranchPoint{
			{RootUUID: "u3_old", AnchorUUID: "a2", SupersededUUID: "u3", Preview: "old third", ItemCount: 1, Manual: true},
		},
	}
	c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
	hubBranches := []db.ConversationBranch{
		{
			ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
			AnchorItemID: "", ReplacedItemID: "u1_old#0", ItemCount: 1, State: proto.BranchStateCommitted,
		},
	}
	groups := c.readBranchGroupsForPayload(ctx, "server", "chat", hubBranches)
	for _, g := range groups {
		if g.groupID == "bg_root" && g.entries[0].branch.SupersededByItemID == "u3#0" {
			t.Fatalf("opening branch mis-bound to later turn u3#0 from partial tail page: %+v", g.entries[0].branch)
		}
	}
}

func TestOverlayBranchesStalePageDoesNotSelfBindMultiRewindGroup(t *testing.T) {
	ctx := t.Context()
	c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{}})
	for _, snap := range []db.ConversationBranchSnapshot{
		{
			ID: "br_v1", GroupID: "bg_edit", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u1#0", Kind: proto.BranchKindRewind,
			Preview: "try 1", Items: []proto.Item{{ID: "u1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "try 1"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		},
		{
			ID: "br_v2", GroupID: "bg_edit", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u2#0", Kind: proto.BranchKindRewind,
			Preview: "try 2", Items: []proto.Item{{ID: "u2#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "try 2"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 1, 0, 0, time.UTC),
		},
	} {
		if _, err := c.SnapshotBranch(ctx, snap); err != nil {
			t.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, snap.ID); err != nil {
			t.Fatal(err)
		}
	}
	// Stale page captured before br_v2 truncated u2#0 must not bind bg_edit to u2#0 itself.
	req := json.RawMessage(`{"session_id":"chat","limit":80}`)
	stalePage := json.RawMessage(`{"history":"h1","items":[{"id":"a0#0","seq":1,"role":"assistant","kind":"text","text":"anchor"},{"id":"u2#0","seq":2,"role":"user","kind":"text","text":"try 2"}]}`)
	_ = c.OverlayBranches(ctx, "server", req, stalePage)
	branches, err := c.listCommittedBranches(ctx, "server", "chat")
	if err != nil || len(branches) != 2 {
		t.Fatalf("branches=%+v err=%v", branches, err)
	}
	for _, b := range branches {
		if b.SupersededByItemID == "u2#0" {
			t.Fatalf("stale page self-bound multi-rewind group to its own replaced item u2#0: %+v", branches)
		}
	}
}

func TestBranchJSONHelpersRejectNullPayload(t *testing.T) {
	ctx := t.Context()
	nullJSON := json.RawMessage(`null`)

	if _, err := editObject(nullJSON, func(doc map[string]json.RawMessage) {
		doc["report_cut"] = json.RawMessage("true")
	}); err == nil {
		t.Fatal("editObject accepted JSON null without error")
	}

	if got := attachBranchReplyFields(nullJSON, "br_1", "bg_1"); string(got) != "null" {
		t.Fatalf("attachBranchReplyFields(null) = %s, want null", got)
	}

	base := platformtest.NewBase(t)
	base.SetStore(&waitingPreviewStore{MemStore: base.MemStore(), waiting: 2})
	c := New(branchHost{fakeHost{base}, &branchNode{}})

	if got := c.PublicRewindPreview(ctx, assistantwire.DeviceSessionRewindPreview, "server", "chat", logwire.Segment{}, nullJSON); string(got) != "null" {
		t.Fatalf("PublicRewindPreview(null) = %s, want null", got)
	}

	if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
		ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
		AnchorItemID: "", ReplacedItemID: "u1#0", Kind: proto.BranchKindRewind,
		Items: []proto.Item{{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hi"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CommitPendingBranch(ctx, "br_root"); err != nil {
		t.Fatal(err)
	}
	if got := c.OverlayBranches(ctx, "server", json.RawMessage(`{"session_id":"chat","limit":80}`), nullJSON); string(got) != "null" {
		t.Fatalf("OverlayBranches(null) = %s, want null", got)
	}
}

func TestNoteSendEditGroupPrunesExpiredAndCapsSize(t *testing.T) {
	c := New(fakeHost{platformtest.NewBase(t)})

	// Seed expired entries that are never read again.
	c.branches.mu.Lock()
	c.branches.pendingEdit = map[[2]string]pendingEditGroup{}
	oldAt := time.Now().UTC().Add(-2 * pendingEditGroupTTL)
	for i := range 50 {
		c.branches.pendingEdit[[2]string{"server", fmt.Sprintf("expired-%d", i)}] = pendingEditGroup{
			groupID: proto.BranchGroupID(fmt.Sprintf("bg-%d", i)),
			at:      oldAt,
		}
	}
	c.branches.mu.Unlock()

	c.NoteSendEditGroup("server", json.RawMessage(`{"session_id":"fresh","edit_group_id":"bg-fresh"}`))
	c.branches.mu.Lock()
	afterPrune := len(c.branches.pendingEdit)
	c.branches.mu.Unlock()
	if afterPrune != 1 {
		t.Fatalf("NoteSendEditGroup failed to prune expired entries: len=%d, want 1", afterPrune)
	}

	// Verify hard cap bounds growth even when all entries are fresh.
	for i := range pendingEditGroupMax + 128 {
		raw := json.RawMessage(fmt.Sprintf(`{"session_id":"s-%d","edit_group_id":"bg-%d"}`, i, i))
		c.NoteSendEditGroup("server", raw)
	}
	c.branches.mu.Lock()
	gotLen := len(c.branches.pendingEdit)
	c.branches.mu.Unlock()
	if gotLen > pendingEditGroupMax {
		t.Fatalf("pendingEdit grew unbounded: len=%d, cap=%d", gotLen, pendingEditGroupMax)
	}
}

func TestRapidReadBackPagingCompleteAndMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(1, 16).Draw(rt, "count")
		pageSize := rapid.IntRange(1, 6).Draw(rt, "pageSize")
		emitFromSeq := rapid.Bool().Draw(rt, "emitFromSeq")
		// Choose strictly increasing seq values (may include non-item line gaps).
		items := make([]proto.Item, count)
		seq := 0
		base := time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC)
		wantSeqs := make([]int, count)
		for i := range count {
			seq += rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("step_%d", i))
			wantSeqs[i] = seq
			items[i] = proto.Item{
				ID:   fmt.Sprintf("u%d#0", seq),
				Seq:  seq,
				TS:   base.Add(time.Duration(seq) * time.Second),
				Role: "user",
				Kind: proto.KindText,
				Text: fmt.Sprintf("msg %d", seq),
			}
		}
		devs := &pagedTranscriptDevices{items: items, pageSize: pageSize, emitFromSeq: emitFromSeq}
		c := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
		got, _, whole := c.readBack(t.Context(), "server", "chat", nil, false, func([]proto.Item, bool) bool {
			return false
		})
		// Verify before_seq cursors strictly decrease after the initial 0 call.
		for i := 2; i < len(devs.beforeSeqCalls); i++ {
			if devs.beforeSeqCalls[i] >= devs.beforeSeqCalls[i-1] {
				rt.Fatalf("non-monotonic before_seq progression: %v", devs.beforeSeqCalls)
			}
		}
		maxReadable := branchSnapshotMaxPages * pageSize
		if count <= maxReadable {
			if !whole {
				rt.Fatalf("expected whole=true for count=%d pageSize=%d emitFromSeq=%v (calls=%v)", count, pageSize, emitFromSeq, devs.beforeSeqCalls)
			}
			gotSeqs := make([]int, len(got))
			for i, it := range got {
				gotSeqs[i] = it.Seq
			}
			if !slices.Equal(gotSeqs, wantSeqs) {
				rt.Fatalf("readBack seq mismatch: got %v want %v (pageSize=%d emitFromSeq=%v calls=%v)", gotSeqs, wantSeqs, pageSize, emitFromSeq, devs.beforeSeqCalls)
			}
		}
	})
}

func TestRapidOverlayRootAnchorInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{}})
		if _, err := c.SnapshotBranch(ctx, db.ConversationBranchSnapshot{
			ID: "br_root", GroupID: "bg_root", MachineID: "server", SessionID: "chat",
			AnchorItemID: "", ReplacedItemID: "u1_old#0", Kind: proto.BranchKindRewind,
			Preview: "opening", Items: []proto.Item{{ID: "u1_old#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "opening"}},
			CreatedAt: time.Date(2026, 2, 1, 10, 0, 0, 0, time.UTC),
		}); err != nil {
			rt.Fatal(err)
		}
		if _, err := c.CommitPendingBranch(ctx, "br_root"); err != nil {
			rt.Fatal(err)
		}

		hasMore := rapid.Bool().Draw(rt, "hasMore")
		moreAfter := rapid.Bool().Draw(rt, "moreAfter")
		includeBeforeClear := rapid.Bool().Draw(rt, "includeBeforeClear")
		clearFloor := rapid.IntRange(0, 5).Draw(rt, "clearFloor")
		useAfter := rapid.Bool().Draw(rt, "useAfter")
		afterSeq := rapid.IntRange(0, 8).Draw(rt, "afterSeq")
		useFrom := !useAfter && rapid.Bool().Draw(rt, "useFrom")
		reqFromSeq := rapid.IntRange(0, 8).Draw(rt, "reqFromSeq")
		fromSeq := rapid.IntRange(0, 8).Draw(rt, "fromSeq")
		if useAfter && rapid.Bool().Draw(rt, "matchFromToAfter") {
			fromSeq = afterSeq
		}
		hasUserItem := rapid.Bool().Draw(rt, "hasUserItem")

		reqMap := map[string]any{"session_id": "chat", "limit": 20}
		if includeBeforeClear {
			reqMap["include_before_clear"] = true
		}
		if useAfter {
			reqMap["after_seq"] = afterSeq
		}
		if useFrom {
			reqMap["from_seq"] = reqFromSeq
		}
		reqRaw, _ := json.Marshal(reqMap)

		respItems := []proto.Item{{ID: "a9#0", Seq: 12, Role: "assistant", Kind: proto.KindText, Text: "reply"}}
		if hasUserItem {
			respItems = []proto.Item{{ID: "u9#0", Seq: 11, Role: "user", Kind: proto.KindText, Text: "later"}, respItems[0]}
		}
		respMap := map[string]any{
			"history":    "h1",
			"has_more":   hasMore,
			"more_after": moreAfter,
			"from_seq":   fromSeq,
			"items":      respItems,
		}
		if clearFloor > 0 {
			respMap["clear_floor_seq"] = clearFloor
		}
		respRaw, _ := json.Marshal(respMap)

		out := c.OverlayBranches(ctx, "server", reqRaw, respRaw)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil || len(branches) != 1 {
			rt.Fatalf("branches=%+v err=%v", branches, err)
		}
		var decoded struct {
			TailBranches []proto.BranchSummary `json:"tail_branches"`
		}
		if err := json.Unmarshal(out, &decoded); err != nil {
			rt.Fatal(err)
		}

		originFloor := 0
		if !includeBeforeClear {
			originFloor = clearFloor
		}
		startsAtOrigin := !hasMore &&
			(!useAfter || afterSeq <= originFloor) &&
			(!useFrom || reqFromSeq <= originFloor+1) &&
			fromSeq <= originFloor
		if !startsAtOrigin || moreAfter {
			if branches[0].SupersededByItemID != "" {
				rt.Fatalf("root-anchored branch bound when startsAtOrigin=%v moreAfter=%v includeBeforeClear=%v: %q", startsAtOrigin, moreAfter, includeBeforeClear, branches[0].SupersededByItemID)
			}
			if len(decoded.TailBranches) != 0 {
				rt.Fatalf("root-anchored ghost tail_branches emitted when startsAtOrigin=%v moreAfter=%v includeBeforeClear=%v: %+v", startsAtOrigin, moreAfter, includeBeforeClear, decoded.TailBranches)
			}
		} else if hasUserItem && branches[0].SupersededByItemID != "u9#0" {
			rt.Fatalf("expected root-anchored branch to bind at origin: %+v", branches[0])
		} else if !hasUserItem && len(decoded.TailBranches) != 1 {
			rt.Fatalf("expected root-anchored tail_branch at origin without user item, got %+v", decoded.TailBranches)
		}
	})
}

func TestRapidMixedHubNodeReplacementSuppression(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		candidates := []string{"u1", "u2", "u3", "u4"}
		hubReplaced := map[string]bool{"u1": true}
		hubSnaps := []db.ConversationBranchSnapshot{{
			ID: "br_1", GroupID: "bg_mix", MachineID: "server", SessionID: "chat",
			AnchorItemID: "a0#0", ReplacedItemID: "u1#0", Kind: proto.BranchKindRewind,
			Items: []proto.Item{{ID: "u1#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "u1"}},
		}}
		if rapid.Bool().Draw(rt, "secondHubBranch") {
			hubReplaced["u2"] = true
			hubSnaps = append(hubSnaps, db.ConversationBranchSnapshot{
				ID: "br_2", GroupID: "bg_mix", MachineID: "server", SessionID: "chat",
				AnchorItemID: "a0#0", ReplacedItemID: "u2#0", Kind: proto.BranchKindRewind,
				Items: []proto.Item{{ID: "u2#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: "u2"}},
			})
		}

		visibleNodeReplaced := map[string]bool{}
		var nodePoints []proto.BranchPoint
		for _, id := range candidates[1:] {
			if !rapid.Bool().Draw(rt, "hasNode_"+id) {
				continue
			}
			manual := rapid.Bool().Draw(rt, "manual_"+id)
			itemCount := rapid.IntRange(0, 2).Draw(rt, "count_"+id)
			omitReplacedID := rapid.Bool().Draw(rt, "omitReplaced_"+id)
			bp := proto.BranchPoint{
				RootUUID:   proto.LineUUID(id),
				AnchorUUID: "a0",
				ItemCount:  itemCount,
				Manual:     manual,
			}
			if !omitReplacedID {
				bp.ReplacedItemID = proto.ItemID(id + "#0")
			}
			if rapid.Bool().Draw(rt, "hasSuperseded_"+id) {
				bp.SupersededUUID = "u5"
			}
			nodePoints = append(nodePoints, bp)
			if manual && itemCount > 0 {
				visibleNodeReplaced[id] = true
			}
		}

		candLine := rapid.SampledFrom(append(slices.Clone(candidates), "u5")).Draw(rt, "candidate")
		candBlock := rapid.IntRange(0, 1).Draw(rt, "block")
		candID := fmt.Sprintf("%s#%d", candLine, candBlock)
		wantSuppressed := hubReplaced[candLine] || visibleNodeReplaced[candLine]

		// Verify OverlayBranches.
		c := New(branchHost{fakeHost{platformtest.NewBase(t)}, &branchNode{points: nodePoints}})
		for _, snap := range hubSnaps {
			if _, err := c.SnapshotBranch(ctx, snap); err != nil {
				rt.Fatal(err)
			}
			if _, err := c.CommitPendingBranch(ctx, snap.ID); err != nil {
				rt.Fatal(err)
			}
		}
		req := json.RawMessage(`{"session_id":"chat","limit":80}`)
		page := json.RawMessage(fmt.Sprintf(
			`{"history":"h1.r1","items":[{"id":"a0#0","seq":1,"role":"assistant","kind":"text","text":"anchor"},{"id":%q,"seq":2,"role":"user","kind":"text","text":"prompt"}]}`,
			candID,
		))
		_ = c.OverlayBranches(ctx, "server", req, page)
		branches, err := c.listCommittedBranches(ctx, "server", "chat")
		if err != nil {
			rt.Fatal(err)
		}
		for _, b := range branches {
			if wantSuppressed && b.SupersededByItemID != "" {
				rt.Fatalf("OverlayBranches bound suppressed candidate %q: %+v", candID, b)
			}
			if !wantSuppressed && string(b.SupersededByItemID) != candID {
				rt.Fatalf("OverlayBranches failed to bind unsuppressed candidate %q: %+v", candID, b)
			}
		}

		// Verify readBranchGroupsForPayload with the same active page.
		devs := &pagedTranscriptDevices{
			pageSize:    10,
			emitFromSeq: true,
			items: []proto.Item{
				{ID: "a0#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "anchor"},
				{ID: candID, Seq: 2, Role: "user", Kind: proto.KindText, Text: "prompt"},
			},
			branches: nodePoints,
		}
		cp := New(pagedBranchHost{fakeHost{platformtest.NewBase(t)}, devs})
		var payloadHub []db.ConversationBranch
		for i, snap := range hubSnaps {
			payloadHub = append(payloadHub, db.ConversationBranch{
				ID: snap.ID, GroupID: snap.GroupID, MachineID: snap.MachineID, SessionID: snap.SessionID,
				AnchorItemID: snap.AnchorItemID, ReplacedItemID: snap.ReplacedItemID,
				VersionIndex: i + 1, ItemCount: 1, State: proto.BranchStateCommitted,
			})
		}
		groups := cp.readBranchGroupsForPayload(ctx, "server", "chat", payloadHub)
		for _, g := range groups {
			if g.groupID != "bg_mix" {
				continue
			}
			for _, e := range g.entries {
				if e.source != proto.BranchSourceHub {
					continue
				}
				if wantSuppressed && e.branch.SupersededByItemID != "" {
					rt.Fatalf("readBranchGroupsForPayload bound suppressed candidate %q: %+v", candID, e.branch)
				}
			}
		}
	})
}
