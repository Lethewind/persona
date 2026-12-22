package logicalhistory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	nodeBranchPrefix        = "node:"
	pendingEditGroupTTL     = 5 * time.Minute
	branchSnapshotPageLimit = 2000
	branchSnapshotMaxPages  = 4
	maxBranchPreviewRunes   = 160
)

// RewindInnerKey marks the context of a rewind that Rewind already handles, so the root's device-call path sends it on
// to the node instead of routing it back here.
type RewindInnerKey struct{}
type branchSnapshotReadKey struct{}

// conversationBranchStore is the Postgres persistence surface implemented by *db.DB.
type conversationBranchStore interface {
	CreatePendingBranch(ctx context.Context, snap db.ConversationBranchSnapshot) (db.ConversationBranch, error)
	CommitBranch(ctx context.Context, branchID proto.BranchID) (db.ConversationBranch, error)
	DeletePendingBranch(ctx context.Context, branchID proto.BranchID) error
	BindBranchReplacement(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, groupID proto.BranchGroupID, supersededBy proto.ItemID) (int64, error)
	ListCommittedBranches(ctx context.Context, machine wireids.MachineID, session wireids.SessionID) ([]db.ConversationBranch, error)
	GetCommittedBranch(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, branchID proto.BranchID) (*db.ConversationBranch, []proto.Item, error)
	FindArchivedBranchItem(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, itemID proto.ItemID) (*db.ArchivedBranchItem, error)
	ArchivedFeedIDs(ctx context.Context, session wireids.SessionID) (map[proto.FeedID]bool, error)
	FeedRowsByIDs(ctx context.Context, conversation string, ids []proto.FeedID) ([]db.FeedRow, error)
}

type pendingEditGroup struct {
	groupID proto.BranchGroupID
	at      time.Time
}

type memBranchEntry struct {
	branch db.ConversationBranch
	items  []proto.Item
}

// branchBook keeps short-lived edit_group_id hints and a store-less in-memory fallback for unit tests.
type branchBook struct {
	mu          sync.Mutex
	pendingEdit map[[2]string]pendingEditGroup
	mem         map[proto.BranchID]memBranchEntry
}

type rewindCallParams struct {
	SessionID       wireids.SessionID  `json:"session_id"`
	TargetItemID    proto.ItemID       `json:"target_item_id,omitempty"`
	Prompt          string             `json:"prompt,omitempty"`
	Occurrence      int                `json:"occurrence,omitempty"`
	PromptsAfter    *int               `json:"prompts_after,omitempty"`
	Restore         string             `json:"restore,omitempty"`
	ExpectedHistory string             `json:"expected_history,omitempty"`
	Reason          proto.RewindReason `json:"reason,omitempty"`
}

type sendEditGroupParams struct {
	SessionID   wireids.SessionID   `json:"session_id"`
	EditGroupID proto.BranchGroupID `json:"edit_group_id,omitempty"`
}

type itemLookupParams struct {
	SessionID wireids.SessionID `json:"session_id"`
	ItemID    proto.ItemID      `json:"item_id"`
}

type branchOverlayEntry struct {
	branch db.ConversationBranch
	source proto.BranchSource
}

type mergedBranchGroup struct {
	groupID proto.BranchGroupID
	entries []branchOverlayEntry
}

func (g mergedBranchGroup) total() int {
	// The last version is the current conversation, even before a replacement is sent.
	return len(g.entries) + 1
}

type branchItemsPageParams struct {
	SessionID  wireids.SessionID `json:"session_id"`
	Limit      int               `json:"limit"`
	FoldWork   bool              `json:"fold_work"`
	LazyImages bool              `json:"lazy_images"`
	BeforeSeq  int               `json:"before_seq,omitempty"`
}

// assistantRewindEnabled reports whether Assistant conversation rewind and in-place editing is active.
// Defaults to true; operators may turn it off via manager.json ("assistant.assistant_rewind_enabled": false)
// without affecting read-only viewing of already saved historical branches (#18238).
func (c *Component) assistantRewindEnabled(ctx context.Context) bool {
	return !c.host.Hello(ctx).Assistant.AssistantRewindOff
}

// ApplyRewindSwitch clears rewind/edit capabilities on Assistant session rows when the
// operational kill switch is turned off. Agent rows are unaffected.
func (c *Component) ApplyRewindSwitch(ctx context.Context, row *proto.Session) {
	if row == nil || !row.Assistant || c.assistantRewindEnabled(ctx) {
		return
	}
	if row.Capabilities != nil {
		caps := *row.Capabilities
		caps.Rewind = proto.Bool(false)
		caps.EditInPlace = false
		caps.RewindCode = proto.Bool(false)
		row.Capabilities = &caps
	}
}

func (s *Component) isRewindAssistantConversation(ctx context.Context, machine, sid string) bool {
	if sid == "" {
		return false
	}
	if c, ok := s.host.ListedSession(ctx, machine, sid); ok {
		return c.Assistant
	}
	if s.host.IsMain(ctx, machine, sid) {
		return true
	}
	if s.host.Supervises(ctx, sid) {
		return true
	}
	if st, ok := s.host.Store().(ports.LogicalConversationStore); ok {
		if c, err := s.host.LogicalConversation(ctx, st, machine, sid); err == nil && c != nil {
			return true
		}
	}
	return false
}

func (c *Component) NoteSendEditGroup(machine string, raw json.RawMessage) {
	var p sendEditGroupParams
	if json.Unmarshal(raw, &p) != nil || p.SessionID == "" || p.EditGroupID == "" {
		return
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingEdit == nil {
		b.pendingEdit = map[[2]string]pendingEditGroup{}
	}
	b.pendingEdit[[2]string{machine, string(p.SessionID)}] = pendingEditGroup{
		groupID: p.EditGroupID,
		at:      time.Now().UTC(),
	}
}

func (c *Component) peekEditGroup(machine, sid string) proto.BranchGroupID {
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.pendingEdit[[2]string{machine, sid}]
	if !ok {
		return ""
	}
	if time.Since(entry.at) > pendingEditGroupTTL {
		delete(b.pendingEdit, [2]string{machine, sid})
		return ""
	}
	return entry.groupID
}

func (c *Component) clearEditGroup(machine, sid string, groupID proto.BranchGroupID) {
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	key := [2]string{machine, sid}
	if entry, ok := b.pendingEdit[key]; ok && (groupID == "" || entry.groupID == groupID) {
		delete(b.pendingEdit, key)
	}
}

// Rewind intercepts session.rewind for both Assistant conversations and Agent sessions:
// enforces the operational kill switch on Assistant conversations, snapshots [target .. tail] into
// conversation_branches as pending BEFORE forwarding to the node, commits on success (or discards
// pending on failure), supersedes cached assistant.quotes, and attaches branch_id/branch_group_id.
func (s *Component) Rewind(ctx context.Context, machine string, call devicewire.NodeCall) (json.RawMessage, error) {
	var req rewindCallParams
	if err := json.Unmarshal(call.Params, &req); err != nil || req.SessionID == "" {
		return nil, &rpc.Error{Code: assistantwire.CodeBadRequest, Message: "session_id is required"}
	}
	sid := string(req.SessionID)
	isAssistant := s.isRewindAssistantConversation(ctx, machine, sid)
	if isAssistant && !s.assistantRewindEnabled(ctx) {
		return nil, &rpc.Error{Code: "rewind_unsupported", Message: "Assistant rewind is currently disabled."}
	}

	var logicalConv *db.LogicalConversation
	if st, ok := s.host.Store().(ports.LogicalConversationStore); ok {
		c, err := s.host.LogicalConversation(ctx, st, machine, sid)
		if err != nil {
			return nil, err
		}
		if c != nil {
			if c.Deleted {
				return nil, db.ErrConversationDeleted
			}
			if c.MachineID != machine || c.SessionID != sid {
				return nil, s.host.Refusal(ctx, "private_segment")
			}
			if c.Switch != nil && c.Switch.Phase != "active" {
				return nil, &rpc.Error{Code: "rewind_busy", Message: "Wait for the conversation switch to finish before rewinding."}
			}
			if sw, ok := s.host.Store().(ports.LogicalSwitchStore); ok {
				if pending, err := sw.ConversationInputPending(ctx, machine, sid); err != nil {
					return nil, err
				} else if pending {
					return nil, &rpc.Error{Code: "rewind_busy", Message: "Wait for queued messages before rewinding."}
				}
			}
			active, ok := c.Active()
			if !ok {
				return nil, &rpc.Error{Code: "rewind_unsupported", Message: "No active segment."}
			}
			if req.TargetItemID != "" {
				if _, err := ActiveItemID(active, string(req.TargetItemID)); err != nil {
					return nil, &rpc.Error{Code: proto.CodeRewindRetiredSegment, Message: "Messages from before switching engines or computers cannot be rewound."}
				}
			}
			if req.ExpectedHistory != "" && c.History != "" && req.ExpectedHistory != c.History {
				return nil, &rpc.Error{Code: "rewind_mismatch", Message: "The conversation changed before rewinding. Reload and try again."}
			}
			logicalConv = c
		}
	}

	// Snapshot the active branch tail BEFORE mutating on the node.
	var pendingBranchID proto.BranchID
	var pendingGroupID proto.BranchGroupID
	var truncatedIDs []string

	snapItems, snapHistory, snapOK := s.readRewindSnapshotItems(ctx, machine, sid, logicalConv, req)
	if snapOK {
		if targetIdx := locateRewindTargetIndex(snapItems, req); targetIdx >= 0 {
			targetItem := snapItems[targetIdx]
			tailStart := targetIdx
			if targetLine := itemLineKey(proto.ItemID(targetItem.ID)); targetLine != "" {
				for tailStart > 0 && itemLineKey(proto.ItemID(snapItems[tailStart-1].ID)) == targetLine {
					tailStart--
				}
			}
			var anchorID proto.ItemID
			if tailStart > 0 {
				anchorID = proto.ItemID(snapItems[tailStart-1].ID)
			}
			tailItems := snapItems[tailStart:]
			truncatedIDs = make([]string, 0, len(tailItems))
			for _, it := range tailItems {
				if it.ID != "" {
					truncatedIDs = append(truncatedIDs, it.ID)
				}
			}
			var feedIDs []proto.FeedID
			if isAssistant {
				feedIDs = s.collectSupersededFeedIDs(ctx, sid, targetItem.TS, tailStart == 0)
			}
			groupID := s.chooseBranchGroupID(ctx, machine, sid, anchorID, proto.ItemID(targetItem.ID))
			branchID := proto.BranchID("br_" + randomHex(6))
			kind := proto.BranchKindRewind
			if req.Reason == proto.RewindReasonEdit {
				kind = proto.BranchKindEdit
			}
			snap := db.ConversationBranchSnapshot{
				ID:             branchID,
				GroupID:        groupID,
				MachineID:      wireids.MachineID(machine),
				SessionID:      wireids.SessionID(sid),
				AnchorItemID:   anchorID,
				ReplacedItemID: proto.ItemID(targetItem.ID),
				Kind:           kind,
				Preview:        clipBranchPreviewText(transcript.StripInjected(targetItem.Text)),
				FeedIDs:        feedIDs,
				SourceHistory:  snapHistory,
				Items:          tailItems,
				CreatedAt:      time.Now().UTC(),
			}
			if _, err := s.createPendingBranch(ctx, snap); err != nil {
				return nil, err
			}
			pendingBranchID = branchID
			pendingGroupID = groupID
		}
	}

	// Dispatch the actual rewind to the node (through the Host's LogicalRewind for logical conversations).
	innerCtx := context.WithValue(ctx, RewindInnerKey{}, true)
	out, err := s.dispatchSessionRewind(innerCtx, machine, call, logicalConv)
	if err != nil {
		if pendingBranchID != "" {
			_ = s.deletePendingBranch(context.WithoutCancel(ctx), pendingBranchID)
		}
		return nil, err
	}

	if pendingBranchID != "" {
		if _, commitErr := s.commitBranch(context.WithoutCancel(ctx), pendingBranchID); commitErr != nil {
			s.host.Logf("commit conversation branch %s: %v", pendingBranchID, commitErr)
		} else {
			s.host.SupersedeQuotes(context.WithoutCancel(ctx), sid, truncatedIDs)
		}
	}
	s.host.HistoryRewound(machine, sid)
	if logicalConv != nil {
		if active, ok := logicalConv.Active(); ok {
			s.host.HistoryRewound(active.MachineID, active.SessionID)
		}
	}

	if pendingBranchID != "" {
		out = attachBranchReplyFields(out, pendingBranchID, pendingGroupID)
	}
	return out, nil
}

func (c *Component) dispatchSessionRewind(ctx context.Context, machine string, call devicewire.NodeCall, logicalConv *db.LogicalConversation) (json.RawMessage, error) {
	if logicalConv != nil {
		out, handled, err := c.host.LogicalRewind(ctx, machine, call)
		if handled {
			return out, err
		}
	}
	d := c.host.PhysicalDevices()
	if d == nil {
		return c.host.Hub().DeviceCall(ctx, assistantwire.DeviceCall{Device: machine, Method: call.Method, Params: call.Params})
	}
	rawReq, err := json.Marshal(call)
	if err != nil {
		return nil, err
	}
	out, handled, err := d.Request(ctx, devicewire.MethodCall, rawReq)
	if err != nil {
		return nil, err
	}
	if !handled {
		return d.CallNode(ctx, machine, call.Method, call.Params)
	}
	if raw, ok := out.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(out)
}

func attachBranchReplyFields(raw json.RawMessage, branchID proto.BranchID, groupID proto.BranchGroupID) json.RawMessage {
	doc := map[string]json.RawMessage{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return raw
		}
	}
	if b, err := json.Marshal(branchID); err == nil {
		doc["branch_id"] = b
	}
	if g, err := json.Marshal(groupID); err == nil {
		doc["branch_group_id"] = g
	}
	merged, err := json.Marshal(doc)
	if err != nil {
		return raw
	}
	return merged
}

func (c *Component) readRewindSnapshotItems(ctx context.Context, machine, sid string, logicalConv *db.LogicalConversation, req rewindCallParams) ([]proto.Item, string, bool) {
	snapCtx := histguard.WithLiveRead(context.WithValue(ctx, branchSnapshotReadKey{}, true))
	var combined []proto.Item
	var history string
	var beforeSeq *int
	for pageNum := 0; pageNum < branchSnapshotMaxPages; pageNum++ {
		params := map[string]any{
			"session_id":  sid,
			"limit":       branchSnapshotPageLimit,
			"fold_work":   false,
			"lazy_images": true,
		}
		if beforeSeq != nil {
			params["before_seq"] = *beforeSeq
		}
		rawParams, err := json.Marshal(params)
		if err != nil {
			return nil, "", false
		}
		var pageData json.RawMessage
		if logicalConv != nil {
			st, ok := c.host.Store().(ports.LogicalConversationStore)
			if !ok {
				return nil, "", false
			}
			pageData, err = c.Call(snapCtx, st, logicalConv, assistantwire.DeviceSessionItems, rawParams)
		} else if d := c.host.PhysicalDevices(); d != nil {
			pageData, err = d.CallNode(snapCtx, machine, assistantwire.DeviceSessionItems, rawParams)
		} else {
			pageData, err = c.host.Hub().DeviceCall(snapCtx, assistantwire.DeviceCall{Device: machine, Method: assistantwire.DeviceSessionItems, Params: rawParams})
		}
		if err != nil {
			return nil, "", false
		}
		var page durablehistory.Page
		if json.Unmarshal(pageData, &page) != nil {
			return nil, "", false
		}
		if history == "" {
			history = page.History
		}
		if len(page.Items) > 0 {
			combined = append(slices.Clone(page.Items), combined...)
		}
		if locateRewindTargetIndex(combined, req) >= 0 {
			return combined, history, true
		}
		hasMore := page.HasMore != nil && *page.HasMore
		if !hasMore || len(page.Items) == 0 {
			break
		}
		firstSeq := page.Items[0].Seq
		if page.FromSeq != nil && *page.FromSeq > 0 {
			firstSeq = *page.FromSeq
		}
		if firstSeq <= 1 || (beforeSeq != nil && firstSeq >= *beforeSeq) {
			break
		}
		nextBefore := firstSeq
		beforeSeq = &nextBefore
	}
	return combined, history, len(combined) > 0
}

func isRewindSnapshotUserItem(it proto.Item) bool {
	return conversationhistory.IsRewindSnapshotUserItem(it)
}

func locateRewindTargetIndex(items []proto.Item, req rewindCallParams) int {
	if req.TargetItemID != "" {
		for i, it := range items {
			if it.ID == string(req.TargetItemID) {
				return i
			}
		}
		return -1
	}
	want := strings.TrimSpace(req.Prompt)
	if want == "" {
		return -1
	}
	occurrence := req.Occurrence
	if occurrence < 1 {
		occurrence = 1
	}
	seen := 0
	promptsAfter := 0
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if !isRewindSnapshotUserItem(it) {
			continue
		}
		text := strings.TrimSpace(transcript.StripInjected(it.Text))
		if text == want {
			seen++
			if seen == occurrence {
				if req.PromptsAfter != nil && *req.PromptsAfter != promptsAfter {
					return -1
				}
				return i
			}
		}
		promptsAfter++
	}
	return -1
}

func (c *Component) collectSupersededFeedIDs(ctx context.Context, conversation string, targetTS time.Time, firstMessage bool) []proto.FeedID {
	raw, err := c.host.RawFeed(ctx, conversation, time.Time{})
	if err != nil || len(raw) == 0 {
		return nil
	}
	archived, _ := c.archivedFeedIDs(ctx, conversation)
	var ids []proto.FeedID
	for _, it := range raw {
		if it.ID == "" || archived[proto.FeedID(it.ID)] {
			continue
		}
		if !targetTS.IsZero() {
			if !it.At.IsZero() && !it.At.Before(targetTS) {
				ids = append(ids, proto.FeedID(it.ID))
			}
		} else if firstMessage {
			ids = append(ids, proto.FeedID(it.ID))
		}
	}
	return ids
}

func (c *Component) chooseBranchGroupID(ctx context.Context, machine, sid string, anchorID, targetID proto.ItemID) proto.BranchGroupID {
	committed, err := c.listCommittedBranches(ctx, machine, sid)
	if err == nil {
		// Multi-edit chain: target was itself the replacement of an existing group.
		for i := len(committed) - 1; i >= 0; i-- {
			if committed[i].SupersededByItemID == targetID && committed[i].GroupID != "" {
				return committed[i].GroupID
			}
		}
		// Repeated pure rewind at the exact same anchor while unbound.
		for i := len(committed) - 1; i >= 0; i-- {
			if committed[i].AnchorItemID == anchorID && committed[i].SupersededByItemID == "" && committed[i].GroupID != "" {
				return committed[i].GroupID
			}
		}
	}
	return proto.BranchGroupID("bg_" + randomHex(6))
}

// OverlayBranches attaches lightweight branch_group metadata to edited active user Items
// and tail_branches for detached pure rewinds on session.items responses (#18238).
func (c *Component) OverlayBranches(ctx context.Context, machine string, reqRaw, respRaw json.RawMessage) json.RawMessage {
	if ctx.Value(branchSnapshotReadKey{}) != nil || ctx.Value(histguard.LogicalSourceKey{}) != nil || ctx.Value(histguard.SourceKey{}) != nil {
		return respRaw
	}
	var hp durablehistory.Params
	if json.Unmarshal(reqRaw, &hp) != nil || hp.SessionID == "" || hp.UserInputs || hp.Strict {
		return respRaw
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(respRaw, &doc) != nil {
		return respRaw
	}
	var history string
	if rawH, ok := doc["history"]; ok {
		_ = json.Unmarshal(rawH, &history)
	}
	hubBranches, err := c.listCommittedBranches(ctx, machine, hp.SessionID)
	if err != nil {
		c.host.Logf("list conversation branches %s/%s: %v", machine, textfmt.Short(hp.SessionID), err)
		hubBranches = nil
	}
	wantNodeBranches := len(hubBranches) > 0 || hasRewindHistorySuffix(history)
	var nodePoints []proto.BranchPoint
	var logicalSegID string
	if wantNodeBranches {
		nodePoints, logicalSegID = c.fetchNodeBranchPoints(ctx, machine, hp.SessionID)
	}
	if len(hubBranches) == 0 && len(nodePoints) == 0 {
		return respRaw
	}

	var items []proto.Item
	if rawItems, ok := doc["items"]; ok && len(rawItems) > 0 {
		if json.Unmarshal(rawItems, &items) != nil {
			return respRaw
		}
	}
	var moreAfter bool
	if rawMore, ok := doc["more_after"]; ok {
		_ = json.Unmarshal(rawMore, &moreAfter)
	}
	isLatestPage := (hp.Before == nil || *hp.Before <= 0) && hp.Through == nil && !moreAfter

	// Auto-bind unbound committed Hub branches when their replacement user item is now active.
	if isLatestPage && len(hubBranches) > 0 {
		preferredGroup := c.peekEditGroup(machine, hp.SessionID)
		bindOrder := make([]int, 0, len(hubBranches))
		for i, b := range hubBranches {
			if b.ItemCount > 0 && b.SupersededByItemID == "" && b.GroupID == preferredGroup {
				bindOrder = append(bindOrder, i)
			}
		}
		for i, b := range hubBranches {
			if b.ItemCount > 0 && b.SupersededByItemID == "" && b.GroupID != preferredGroup {
				bindOrder = append(bindOrder, i)
			}
		}
		boundGroups := map[proto.BranchGroupID]proto.ItemID{}
		for _, idx := range bindOrder {
			b := hubBranches[idx]
			if existing, ok := boundGroups[b.GroupID]; ok {
				hubBranches[idx].SupersededByItemID = existing
				continue
			}
			if repl := findReplacementUserItem(items, b.AnchorItemID, b.ReplacedItemID); repl != "" {
				if _, bindErr := c.bindBranchReplacement(ctx, machine, hp.SessionID, b.GroupID, repl); bindErr == nil {
					hubBranches[idx].SupersededByItemID = repl
					boundGroups[b.GroupID] = repl
					c.clearEditGroup(machine, hp.SessionID, b.GroupID)
				}
			}
		}
	}

	merged := mergeConversationBranchGroups(machine, hp.SessionID, items, hubBranches, nodePoints, logicalSegID)

	itemIdxByID := make(map[proto.ItemID]int, len(items))
	for i, it := range items {
		if it.ID != "" {
			itemIdxByID[proto.ItemID(it.ID)] = i
		}
	}

	changed := false
	var tailBranches []proto.BranchSummary
	for _, g := range merged {
		entries := g.entries
		if len(entries) == 0 {
			continue
		}
		latest := entries[len(entries)-1].branch
		if latest.SupersededByItemID != "" {
			if idx, ok := itemIdxByID[latest.SupersededByItemID]; ok {
				items[idx].BranchGroup = g.project(items[idx])
				changed = true
			}
			continue
		}
		if isLatestPage && anchorMatchesActiveTail(items, latest.AnchorItemID) {
			for _, e := range entries {
				if e.branch.SupersededByItemID != "" {
					continue
				}
				tailBranches = append(tailBranches, proto.BranchSummary{
					BranchID:     e.branch.ID,
					GroupID:      g.groupID,
					AnchorItemID: e.branch.AnchorItemID,
					Kind:         e.branch.Kind,
					Preview:      e.branch.Preview,
					ItemCount:    e.branch.ItemCount,
					CreatedAt:    e.branch.CreatedAt,
					Source:       e.source,
				})
			}
		}
	}

	if !changed && len(tailBranches) == 0 {
		return respRaw
	}
	if changed {
		if rawItems, err := json.Marshal(items); err == nil {
			doc["items"] = rawItems
		}
	}
	if len(tailBranches) > 0 {
		if rawTails, err := json.Marshal(tailBranches); err == nil {
			doc["tail_branches"] = rawTails
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return respRaw
	}
	return out
}

func (g mergedBranchGroup) project(active proto.Item) *proto.BranchGroup {
	total := g.total()
	versions := make([]proto.BranchVersion, 0, total)
	for i, e := range g.entries {
		versions = append(versions, proto.BranchVersion{
			BranchID:     e.branch.ID,
			VersionIndex: i + 1,
			Kind:         e.branch.Kind,
			Preview:      e.branch.Preview,
			ItemCount:    e.branch.ItemCount,
			CreatedAt:    e.branch.CreatedAt,
			Source:       e.source,
		})
	}
	versions = append(versions, proto.BranchVersion{
		VersionIndex: total,
		Current:      true,
		ItemID:       proto.ItemID(active.ID),
		Preview:      clipBranchPreviewText(transcript.StripInjected(active.Text)),
	})
	return &proto.BranchGroup{
		GroupID:      g.groupID,
		AnchorItemID: g.entries[0].branch.AnchorItemID,
		CurrentIndex: total,
		Total:        total,
		Versions:     versions,
	}
}

// itemLineKey strips a trailing "#<block>" suffix from an item ID while preserving
// any "segment:<seg>:" prefix so line-level deduplication stays scoped to its segment.
func itemLineKey(id proto.ItemID) string {
	s := string(id)
	if i := strings.LastIndexByte(s, '#'); i > 0 {
		return s[:i]
	}
	return s
}

// itemEntryUUID returns the underlying transcript entry UUID for an item ID,
// stripping both any "segment:<seg>:" prefix and any trailing "#<block>" suffix.
func itemEntryUUID(id proto.ItemID) string {
	raw := string(id)
	if _, inner, ok := proto.ParseSegmentItemID(raw); ok && inner != "" {
		raw = inner
	}
	if i := strings.LastIndexByte(raw, '#'); i > 0 {
		return raw[:i]
	}
	return raw
}

func nodeBranchLineKey(bp proto.BranchPoint, logicalSegID string) string {
	if key := itemLineKey(bp.ReplacedItemID); key != "" {
		return key
	}
	if bp.RootUUID == "" {
		return ""
	}
	if logicalSegID != "" {
		return proto.SegmentItemID(logicalSegID, string(bp.RootUUID))
	}
	return string(bp.RootUUID)
}

// mergeConversationBranchGroups combines committed Hub branch snapshots with Node Claude JSONL
// siblings (e.g. manual terminal /rewind), deduplicating by transcript entry UUID so Hub snapshots
// win even when the user text block sits at a non-#0 index (such as #1 after <persona-context>).
// Both session.items overlay and GET /branches/node:<root_uuid> share this grouping and ordering
// so GroupID, AnchorItemID, SupersededByItemID, and VersionIndex always agree.
func mergeConversationBranchGroups(
	machine, sid string,
	items []proto.Item,
	hubBranches []db.ConversationBranch,
	nodePoints []proto.BranchPoint,
	logicalSegID string,
) []mergedBranchGroup {
	groups := map[proto.BranchGroupID][]branchOverlayEntry{}
	var groupOrder []proto.BranchGroupID
	hubReplacedLines := map[string]bool{}
	for _, b := range hubBranches {
		if b.ItemCount == 0 {
			continue
		}
		if _, seen := groups[b.GroupID]; !seen {
			groupOrder = append(groupOrder, b.GroupID)
		}
		groups[b.GroupID] = append(groups[b.GroupID], branchOverlayEntry{branch: b, source: proto.BranchSourceHub})
		if key := itemLineKey(b.ReplacedItemID); key != "" {
			hubReplacedLines[key] = true
		}
	}

	for _, bp := range nodePoints {
		if !isVisibleNodeBranch(bp) {
			continue
		}
		nodeLineKey := nodeBranchLineKey(bp, logicalSegID)
		if hubReplacedLines[nodeLineKey] {
			continue
		}
		anchorID := matchAnchorItemByLineUUID(items, bp.AnchorUUID, logicalSegID)
		anchorMatchedInItems := anchorID != ""
		if anchorID == "" && bp.AnchorUUID != "" {
			rawAnchor := string(bp.AnchorUUID) + "#0"
			if logicalSegID != "" {
				anchorID = proto.ItemID(proto.SegmentItemID(logicalSegID, rawAnchor))
			} else {
				anchorID = proto.ItemID(rawAnchor)
			}
		}
		supersededID := matchUserItemByLineUUID(items, bp.SupersededUUID, logicalSegID)
		if supersededID == "" && bp.SupersededUUID != "" {
			supersededID = proto.ItemID(string(bp.SupersededUUID) + "#0")
			if logicalSegID != "" {
				supersededID = proto.ItemID(proto.SegmentItemID(logicalSegID, string(supersededID)))
			}
		}
		gid := proto.BranchGroupID("bg_node_" + string(cmp.Or(bp.AnchorUUID, bp.RootUUID)))
		for _, existingGID := range groupOrder {
			list := groups[existingGID]
			if len(list) == 0 {
				continue
			}
			last := list[len(list)-1].branch
			sameSuperseded := supersededID != "" && itemLineKey(last.SupersededByItemID) == itemLineKey(supersededID)
			chainedReplacement := last.SupersededByItemID != "" && itemLineKey(last.SupersededByItemID) == nodeLineKey
			sameUnboundAnchor := supersededID == "" && last.SupersededByItemID == "" &&
				(last.AnchorItemID == anchorID ||
					(anchorID != "" && last.AnchorItemID != "" && itemLineKey(last.AnchorItemID) == itemLineKey(anchorID)))
			if sameSuperseded || chainedReplacement || sameUnboundAnchor {
				gid = existingGID
				if !anchorMatchedInItems && last.AnchorItemID != "" {
					anchorID = last.AnchorItemID
				}
				break
			}
		}
		if _, seen := groups[gid]; !seen {
			groupOrder = append(groupOrder, gid)
		}
		replacedID := bp.ReplacedItemID
		if replacedID == "" {
			rawReplaced := string(bp.RootUUID) + "#0"
			if logicalSegID != "" {
				replacedID = proto.ItemID(proto.SegmentItemID(logicalSegID, rawReplaced))
			} else {
				replacedID = proto.ItemID(rawReplaced)
			}
		}
		entry := branchOverlayEntry{
			branch: db.ConversationBranch{
				ID:                 proto.BranchID(nodeBranchPrefix + string(bp.RootUUID)),
				GroupID:            gid,
				MachineID:          wireids.MachineID(machine),
				SessionID:          wireids.SessionID(sid),
				AnchorItemID:       anchorID,
				ReplacedItemID:     replacedID,
				SupersededByItemID: supersededID,
				VersionIndex:       len(groups[gid]) + 1,
				Kind:               proto.BranchKindRewind,
				Preview:            bp.Preview,
				ItemCount:          bp.ItemCount,
				CreatedAt:          bp.CreatedAt,
			},
			source: proto.BranchSourceNode,
		}
		groups[gid] = append(groups[gid], entry)
	}

	out := make([]mergedBranchGroup, 0, len(groupOrder))
	for _, gid := range groupOrder {
		entries := groups[gid]
		if len(entries) == 0 {
			continue
		}
		slices.SortFunc(entries, func(a, b branchOverlayEntry) int {
			return cmp.Or(
				cmp.Compare(a.branch.VersionIndex, b.branch.VersionIndex),
				a.branch.CreatedAt.Compare(b.branch.CreatedAt),
				cmp.Compare(a.branch.ID, b.branch.ID),
			)
		})
		for i := range entries {
			entries[i].branch.VersionIndex = i + 1
		}
		out = append(out, mergedBranchGroup{groupID: gid, entries: entries})
	}
	return out
}

// isVisibleNodeBranch requires a recorded rewind. Inferred siblings also arise when a
// runtime restarts or a user resends an interrupted prompt, even if some reply text exists.
func isVisibleNodeBranch(bp proto.BranchPoint) bool {
	return bp.Manual && bp.RootUUID != "" && bp.ItemCount > 0
}

func findReplacementUserItem(items []proto.Item, anchorID, replacedID proto.ItemID) proto.ItemID {
	start := 0
	if anchorID != "" {
		found := -1
		for i, it := range items {
			if proto.ItemID(it.ID) == anchorID {
				found = i
				break
			}
		}
		if found < 0 {
			return ""
		}
		start = found + 1
	}
	replacedLine := itemLineKey(replacedID)
	for i := start; i < len(items); i++ {
		if !isRewindSnapshotUserItem(items[i]) {
			continue
		}
		id := proto.ItemID(items[i].ID)
		if id == "" || id == replacedID || (replacedLine != "" && itemLineKey(id) == replacedLine) {
			return ""
		}
		if strings.TrimSpace(transcript.StripInjected(items[i].Text)) != "" {
			return id
		}
		lineKey := itemLineKey(id)
		for j := i + 1; j < len(items) && itemLineKey(proto.ItemID(items[j].ID)) == lineKey; j++ {
			if isRewindSnapshotUserItem(items[j]) && strings.TrimSpace(transcript.StripInjected(items[j].Text)) != "" {
				return proto.ItemID(items[j].ID)
			}
		}
		return id
	}
	return ""
}

func anchorMatchesActiveTail(items []proto.Item, anchorID proto.ItemID) bool {
	start := 0
	if anchorID != "" {
		found := -1
		for i, it := range items {
			if proto.ItemID(it.ID) == anchorID {
				found = i
				break
			}
		}
		if found < 0 {
			return false
		}
		start = found + 1
	}
	for i := start; i < len(items); i++ {
		if isRewindSnapshotUserItem(items[i]) {
			return false
		}
	}
	return true
}

func itemMatchesLineUUID(id string, lineUUID proto.LineUUID, logicalSegID string) (matched bool, segMatch bool) {
	if id == "" || lineUUID == "" {
		return false, false
	}
	prefix := string(lineUUID) + "#"
	if seg, raw, prefixed := proto.ParseSegmentItemID(id); prefixed {
		if strings.HasPrefix(raw, prefix) {
			return true, logicalSegID != "" && seg == logicalSegID
		}
		return false, false
	}
	if strings.HasPrefix(id, prefix) {
		return true, logicalSegID == ""
	}
	return false, false
}

// matchAnchorItemByLineUUID returns the last item belonging to lineUUID so multi-block anchor turns
// (for example thinking #0 followed by text #1) keep the entire anchor turn in the branch prefix.
func matchAnchorItemByLineUUID(items []proto.Item, lineUUID proto.LineUUID, logicalSegID string) proto.ItemID {
	var best, fallback proto.ItemID
	for _, it := range items {
		matched, segMatch := itemMatchesLineUUID(it.ID, lineUUID, logicalSegID)
		if !matched {
			continue
		}
		if segMatch {
			best = proto.ItemID(it.ID)
		} else {
			fallback = proto.ItemID(it.ID)
		}
	}
	if best != "" {
		return best
	}
	return fallback
}

// matchUserItemByLineUUID resolves the primary editable user text item belonging to lineUUID,
// preferring visible user text blocks over leading context-only or image blocks on the same line.
func matchUserItemByLineUUID(items []proto.Item, lineUUID proto.LineUUID, logicalSegID string) proto.ItemID {
	var bestVisible, bestUser, bestAny proto.ItemID
	var fbVisible, fbUser, fbAny proto.ItemID
	for _, it := range items {
		matched, segMatch := itemMatchesLineUUID(it.ID, lineUUID, logicalSegID)
		if !matched {
			continue
		}
		id := proto.ItemID(it.ID)
		isUser := isRewindSnapshotUserItem(it)
		isVisible := isUser && strings.TrimSpace(transcript.StripInjected(it.Text)) != ""
		if segMatch {
			if bestAny == "" {
				bestAny = id
			}
			if isUser && bestUser == "" {
				bestUser = id
			}
			if isVisible && bestVisible == "" {
				bestVisible = id
			}
		} else {
			if fbAny == "" {
				fbAny = id
			}
			if isUser && fbUser == "" {
				fbUser = id
			}
			if isVisible && fbVisible == "" {
				fbVisible = id
			}
		}
	}
	return cmp.Or(bestVisible, bestUser, bestAny, fbVisible, fbUser, fbAny)
}

func primaryBranchItemID(items []proto.Item, rootUUID string, fallback proto.ItemID) proto.ItemID {
	var userVisible, userAny, rootAny proto.ItemID
	fallbackPresent := false
	for _, it := range items {
		if it.ID == "" {
			continue
		}
		id := proto.ItemID(it.ID)
		if fallback != "" && id == fallback {
			fallbackPresent = true
		}
		if rootUUID != "" && itemEntryUUID(id) == rootUUID {
			if rootAny == "" {
				rootAny = id
			}
			if isRewindSnapshotUserItem(it) {
				if userAny == "" {
					userAny = id
				}
				if userVisible == "" && strings.TrimSpace(transcript.StripInjected(it.Text)) != "" {
					userVisible = id
				}
			}
		}
	}
	if userVisible != "" {
		return userVisible
	}
	if userAny != "" {
		return userAny
	}
	if fallbackPresent {
		return fallback
	}
	if rootAny != "" {
		return rootAny
	}
	if fallback != "" {
		return fallback
	}
	if len(items) > 0 {
		return proto.ItemID(items[0].ID)
	}
	return ""
}

func hasRewindHistorySuffix(history string) bool {
	idx := strings.LastIndex(history, ".r")
	if idx < 0 || idx+2 >= len(history) {
		return false
	}
	for _, r := range history[idx+2:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (s *Component) fetchNodeBranchPoints(ctx context.Context, machine, sid string) ([]proto.BranchPoint, string) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	targetMachine, targetSID := machine, sid
	var logicalSegID string
	if st, ok := s.host.Store().(ports.LogicalConversationStore); ok {
		if c, err := s.host.LogicalConversation(cctx, st, machine, sid); err == nil && c != nil {
			active, ok := c.Active()
			if !ok {
				return nil, ""
			}
			targetMachine, targetSID = active.MachineID, active.SessionID
			if active.Ordinal > 1 {
				logicalSegID = active.ID
			}
		}
	}
	params, err := json.Marshal(map[string]any{"session_id": targetSID})
	if err != nil {
		return nil, logicalSegID
	}
	var raw json.RawMessage
	if logicalSegID != "" || targetMachine != machine || targetSID != sid {
		raw, err = s.host.ReadPhysical(cctx, targetMachine, assistantwire.DeviceSessionBranches, json.RawMessage(params))
	} else if d := s.host.PhysicalDevices(); d != nil {
		raw, err = d.CallNode(cctx, targetMachine, assistantwire.DeviceSessionBranches, params)
	} else if s.host.Hub() != nil {
		raw, err = s.host.Hub().DeviceCall(cctx, assistantwire.DeviceCall{Device: targetMachine, Method: assistantwire.DeviceSessionBranches, Params: params})
	}
	if err != nil || len(raw) == 0 {
		return nil, logicalSegID
	}
	var res struct {
		Branches []proto.BranchPoint `json:"branches"`
	}
	if json.Unmarshal(raw, &res) != nil {
		return nil, logicalSegID
	}
	if logicalSegID != "" {
		for i := range res.Branches {
			if rawID := string(res.Branches[i].ReplacedItemID); rawID != "" {
				if _, _, prefixed := proto.ParseSegmentItemID(rawID); !prefixed {
					res.Branches[i].ReplacedItemID = proto.ItemID(proto.SegmentItemID(logicalSegID, rawID))
				}
			}
		}
	}
	return res.Branches, logicalSegID
}

// ArchivedItem serves session.item from conversation_branch_items when the requested item
// was truncated off the active branch, attaching branch_ref so clients can jump to the historical branch.
func (c *Component) ArchivedItem(ctx context.Context, machine string, raw json.RawMessage, origErr error) (json.RawMessage, bool) {
	if errors.Is(origErr, db.ErrConversationDeleted) {
		return nil, false
	}
	var p itemLookupParams
	if json.Unmarshal(raw, &p) != nil || p.SessionID == "" || p.ItemID == "" {
		return nil, false
	}
	sid := string(p.SessionID)
	if c.host.ConversationAvailable(ctx, machine, sid) != nil {
		return nil, false
	}
	found, err := c.findArchivedBranchItem(ctx, machine, sid, p.ItemID)
	if err != nil || found == nil {
		return nil, false
	}
	it := found.Item
	ref := found.Ref
	it.BranchRef = &ref
	out, err := json.Marshal(it)
	if err != nil {
		return nil, false
	}
	return out, true
}

// FilterArchivedFeed removes assistant_feed cards attributed to committed historical branches from the
// active conversation feed so they appear only when viewing the corresponding historical branch (#18238).
func (c *Component) FilterArchivedFeed(ctx context.Context, conversation string, items []assistantwire.FeedItem) []assistantwire.FeedItem {
	if len(items) == 0 || conversation == "" {
		return items
	}
	archived, err := c.archivedFeedIDs(ctx, conversation)
	if err != nil || len(archived) == 0 {
		return items
	}
	out := make([]assistantwire.FeedItem, 0, len(items))
	for _, it := range items {
		if archived[proto.FeedID(it.ID)] {
			continue
		}
		out = append(out, it)
	}
	return out
}

func (c *Component) branchFeedItems(ctx context.Context, conversation string, ids []proto.FeedID) []assistantwire.FeedItem {
	if conversation == "" || len(ids) == 0 {
		return []assistantwire.FeedItem{}
	}
	var items []assistantwire.FeedItem
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		rows, err := bs.FeedRowsByIDs(ctx, conversation, ids)
		if err != nil {
			c.host.Logf("branch feed rows %s: %v", textfmt.Short(conversation), err)
			return []assistantwire.FeedItem{}
		}
		for _, r := range rows {
			items = append(items, assistantwire.FeedItem{ID: r.ID, Conversation: r.Conversation, At: r.At, Kind: r.Kind, Ref: r.Ref, Body: r.Body})
		}
	} else {
		items = c.host.CachedFeed(conversation, ids)
		slices.SortFunc(items, func(a, b assistantwire.FeedItem) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.ID, b.ID)) })
	}
	c.host.PresentFeed(ctx, items)
	if items == nil {
		return []assistantwire.FeedItem{}
	}
	return items
}

// Routes registers the read-only session inspection routes.
func (c *Component) Routes() {
	c.host.Handle(assistantwire.RouteConversationBranch, c.handleGetConversationBranch)
	c.host.Handle(assistantwire.RouteSessionContextDetail, c.contextDetail)
}

func (c *Component) handleGetConversationBranch(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mid := r.PathValue("mid")
	sid := r.PathValue("sid")
	rawBranchID := r.PathValue("branch_id")
	if mid == "" || sid == "" || rawBranchID == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("machine_id, session_id, and branch_id are required"))
		return
	}
	mid = c.host.Canonical(mid)
	if r.Header.Get(assistantwire.RoleHeader) == roleExtension && c.host.HiddenFromExtension(ctx, sid) {
		apierr.Write(w, http.StatusNotFound, errNoSuchConversation)
		return
	}
	if err := c.host.ConversationAvailable(ctx, mid, sid); err != nil {
		apierr.Call(w, err)
		return
	}

	q := r.URL.Query()
	foldWork := q.Get("fold_work") != "0"
	lazyImages := q.Get("lazy_images") == "1"

	if rootUUID, isNode := strings.CutPrefix(rawBranchID, nodeBranchPrefix); isNode {
		c.serveNodeBranchSubtree(w, ctx, mid, sid, proto.BranchID(rawBranchID), rootUUID, foldWork, lazyImages)
		return
	}

	branch, items, err := c.getCommittedBranch(ctx, mid, sid, proto.BranchID(rawBranchID))
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	if branch == nil {
		apierr.Write(w, http.StatusNotFound, errNoSuchConversation)
		return
	}

	var total int
	if allBranches, listErr := c.listCommittedBranches(ctx, mid, sid); listErr == nil && len(allBranches) > 0 {
		// Preserve nested inner branch_group indicators inside historical branch views.
		c.overlayNestedBranchGroups(items, allBranches, branch.ID)
		groups := c.readBranchGroupsForPayload(ctx, mid, sid, allBranches)
		if member, groupTotal := branchPayloadVersion(groups, branch.ID, ""); groupTotal > 0 {
			branch = &member
			total = groupTotal
		}
	}
	if foldWork {
		items = transcript.FoldWork(items)
	}
	feed := c.branchFeedItems(ctx, sid, branch.FeedIDs)

	apierr.WriteJSON(w, assistantwire.ConversationBranchResponse{
		BranchID:           branch.ID,
		GroupID:            branch.GroupID,
		AnchorItemID:       branch.AnchorItemID,
		ReplacedItemID:     branch.ReplacedItemID,
		SupersededByItemID: branch.SupersededByItemID,
		VersionIndex:       branch.VersionIndex,
		Total:              total,
		ReturnVersionIndex: total,
		Kind:               branch.Kind,
		Source:             proto.BranchSourceHub,
		ReadOnly:           true,
		Partial:            branch.Partial,
		ItemCount:          branch.ItemCount,
		CreatedAt:          branch.CreatedAt,
		Items:              historicalBranchItems(items, lazyImages),
		Feed:               feed,
	})
}

func (c *Component) overlayNestedBranchGroups(items []proto.Item, all []db.ConversationBranch, excludeBranchID proto.BranchID) {
	if len(items) == 0 || len(all) == 0 {
		return
	}
	groups := map[proto.BranchGroupID][]branchOverlayEntry{}
	var order []proto.BranchGroupID
	for _, b := range all {
		if b.ID == excludeBranchID || b.ItemCount == 0 {
			continue
		}
		if _, seen := groups[b.GroupID]; !seen {
			order = append(order, b.GroupID)
		}
		groups[b.GroupID] = append(groups[b.GroupID], branchOverlayEntry{branch: b, source: proto.BranchSourceHub})
	}
	idxByID := make(map[proto.ItemID]int, len(items))
	for i, it := range items {
		if it.ID != "" {
			idxByID[proto.ItemID(it.ID)] = i
		}
	}
	for _, gid := range order {
		entries := groups[gid]
		slices.SortFunc(entries, func(a, b branchOverlayEntry) int {
			return cmp.Or(
				cmp.Compare(a.branch.VersionIndex, b.branch.VersionIndex),
				a.branch.CreatedAt.Compare(b.branch.CreatedAt),
				cmp.Compare(a.branch.ID, b.branch.ID),
			)
		})
		latest := entries[len(entries)-1].branch
		if latest.SupersededByItemID == "" {
			continue
		}
		if idx, ok := idxByID[latest.SupersededByItemID]; ok {
			items[idx].BranchGroup = (mergedBranchGroup{groupID: gid, entries: entries}).project(items[idx])
		}
	}
}

func (c *Component) readActiveItemsForBranchMeta(ctx context.Context, machine, sid string, logicalConv *db.LogicalConversation, wantUUIDs map[proto.LineUUID]bool, logicalSegID string) []proto.Item {
	if len(wantUUIDs) == 0 {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	snapCtx := histguard.WithLiveRead(context.WithValue(cctx, branchSnapshotReadKey{}, true))
	var combined []proto.Item
	beforeSeq := 0
	for pageNum := 0; pageNum < branchSnapshotMaxPages; pageNum++ {
		rawParams, err := json.Marshal(branchItemsPageParams{
			SessionID:  wireids.SessionID(sid),
			Limit:      branchSnapshotPageLimit,
			FoldWork:   false,
			LazyImages: true,
			BeforeSeq:  beforeSeq,
		})
		if err != nil {
			return combined
		}
		var pageData json.RawMessage
		if logicalConv != nil {
			st, ok := c.host.Store().(ports.LogicalConversationStore)
			if !ok {
				return combined
			}
			pageData, err = c.Call(snapCtx, st, logicalConv, assistantwire.DeviceSessionItems, rawParams)
		} else if d := c.host.PhysicalDevices(); d != nil {
			pageData, err = d.CallNode(snapCtx, machine, assistantwire.DeviceSessionItems, rawParams)
		} else if c.host.Hub() != nil {
			pageData, err = c.host.Hub().DeviceCall(snapCtx, assistantwire.DeviceCall{Device: machine, Method: assistantwire.DeviceSessionItems, Params: rawParams})
		} else {
			return combined
		}
		if err != nil {
			return combined
		}
		var page durablehistory.Page
		if json.Unmarshal(pageData, &page) != nil {
			return combined
		}
		if len(page.Items) > 0 {
			combined = append(slices.Clone(page.Items), combined...)
		}
		allFound := true
		for u := range wantUUIDs {
			if matchAnchorItemByLineUUID(combined, u, logicalSegID) == "" {
				allFound = false
				break
			}
		}
		if allFound {
			return combined
		}
		hasMore := page.HasMore != nil && *page.HasMore
		if !hasMore || len(page.Items) == 0 {
			break
		}
		firstSeq := page.Items[0].Seq
		if page.FromSeq != nil && *page.FromSeq > 0 {
			firstSeq = *page.FromSeq
		}
		if firstSeq <= 1 || (beforeSeq > 0 && firstSeq >= beforeSeq) {
			break
		}
		beforeSeq = firstSeq
	}
	return combined
}

func (s *Component) serveNodeBranchSubtree(w http.ResponseWriter, ctx context.Context, mid, sid string, branchID proto.BranchID, rootUUID string, foldWork, lazyImages bool) {
	if rootUUID == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("branch root_uuid is required"))
		return
	}
	targetMachine, targetSID := mid, sid
	var logicalSeg *db.LogicalConversation
	var logicalSegID string
	if st, ok := s.host.Store().(ports.LogicalConversationStore); ok {
		if c, err := s.host.LogicalConversation(ctx, st, mid, sid); err == nil && c != nil {
			active, ok := c.Active()
			if !ok {
				apierr.Write(w, http.StatusNotFound, errNoSuchConversation)
				return
			}
			targetMachine, targetSID = active.MachineID, active.SessionID
			logicalSeg = c
			if active.Ordinal > 1 {
				logicalSegID = active.ID
			}
		}
	}
	params, err := json.Marshal(map[string]any{
		"session_id": targetSID,
		"root_uuid":  rootUUID,
		"unfolded":   !foldWork,
	})
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	var raw json.RawMessage
	if logicalSeg != nil {
		raw, err = s.host.ReadPhysical(ctx, targetMachine, assistantwire.DeviceSessionBranchSubtree, json.RawMessage(params))
	} else if d := s.host.PhysicalDevices(); d != nil {
		raw, err = d.CallNode(ctx, targetMachine, assistantwire.DeviceSessionBranchSubtree, params)
	} else if s.host.Hub() != nil {
		raw, err = s.host.Hub().DeviceCall(ctx, assistantwire.DeviceCall{Device: targetMachine, Method: assistantwire.DeviceSessionBranchSubtree, Params: params})
	} else {
		apierr.Write(w, http.StatusServiceUnavailable, errors.New("devices unavailable"))
		return
	}
	if err != nil {
		apierr.Call(w, err)
		return
	}
	var res struct {
		RootUUID proto.LineUUID `json:"root_uuid"`
		Items    []proto.Item   `json:"items"`
		Partial  bool           `json:"partial"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		apierr.Write(w, http.StatusBadGateway, err)
		return
	}
	items := res.Items
	if logicalSegID != "" {
		for i := range items {
			if items[i].ID != "" {
				if _, _, prefixed := proto.ParseSegmentItemID(items[i].ID); !prefixed {
					items[i].ID = proto.SegmentItemID(logicalSegID, items[i].ID)
				}
			}
		}
	}
	hubBranches, err := s.listCommittedBranches(ctx, mid, sid)
	if err != nil {
		s.host.Logf("list conversation branches for node subtree %s/%s: %v", mid, textfmt.Short(sid), err)
	}
	groups := s.readBranchGroupsForPayload(ctx, mid, sid, hubBranches)
	targetLineKey := rootUUID
	if logicalSegID != "" {
		targetLineKey = proto.SegmentItemID(logicalSegID, rootUUID)
	}
	member, total := branchPayloadVersion(groups, branchID, targetLineKey)
	if total == 0 {
		// A previously opened URL can still read a subtree that is no longer listed.
		member.GroupID = proto.BranchGroupID("bg_node_" + rootUUID)
		member.VersionIndex = 1
	}
	apierr.WriteJSON(w, assistantwire.ConversationBranchResponse{
		BranchID:           branchID,
		GroupID:            member.GroupID,
		AnchorItemID:       member.AnchorItemID,
		ReplacedItemID:     primaryBranchItemID(items, rootUUID, member.ReplacedItemID),
		SupersededByItemID: member.SupersededByItemID,
		VersionIndex:       member.VersionIndex,
		Total:              total,
		ReturnVersionIndex: total,
		Kind:               proto.BranchKindRewind,
		Source:             proto.BranchSourceNode,
		ReadOnly:           true,
		Partial:            res.Partial,
		ItemCount:          len(items),
		CreatedAt:          member.CreatedAt,
		Items:              historicalBranchItems(items, lazyImages),
		Feed:               []assistantwire.FeedItem{},
	})
}

// historicalBranchItems returns typed transcript records only. Live reply previews belong
// to the session stream and are discarded by decoding older node or stored JSON into proto.Item.
func historicalBranchItems(items []proto.Item, lazyImages bool) []proto.Item {
	if lazyImages {
		items = proto.WithoutImageData(items)
	}
	if items == nil {
		return []proto.Item{}
	}
	return items
}

func branchPayloadVersion(groups []mergedBranchGroup, id proto.BranchID, lineKey string) (db.ConversationBranch, int) {
	var byLine db.ConversationBranch
	var byLineTotal int
	for _, group := range groups {
		latest := group.entries[len(group.entries)-1].branch
		for _, entry := range group.entries {
			member := entry.branch
			member.AnchorItemID = group.entries[0].branch.AnchorItemID
			member.SupersededByItemID = latest.SupersededByItemID
			if member.ID == id {
				return member, group.total()
			}
			if lineKey != "" && itemLineKey(member.ReplacedItemID) == lineKey {
				byLine, byLineTotal = member, group.total()
			}
		}
	}
	return byLine, byLineTotal
}

// readBranchGroupsForPayload uses the same merge as the items endpoint, including
// the explicitly rewound node branches in groups that also have saved Hub versions.
func (c *Component) readBranchGroupsForPayload(ctx context.Context, mid, sid string, hubBranches []db.ConversationBranch) []mergedBranchGroup {
	nodePoints, segID := c.fetchNodeBranchPoints(ctx, mid, sid)
	wantUUIDs := map[proto.LineUUID]bool{}
	for _, bp := range nodePoints {
		if !isVisibleNodeBranch(bp) {
			continue
		}
		if bp.AnchorUUID != "" {
			wantUUIDs[bp.AnchorUUID] = true
		}
		if bp.SupersededUUID != "" {
			wantUUIDs[bp.SupersededUUID] = true
		}
	}
	var logical *db.LogicalConversation
	if len(wantUUIDs) > 0 {
		if st, ok := c.host.Store().(ports.LogicalConversationStore); ok {
			logical, _ = c.host.LogicalConversation(ctx, st, mid, sid)
		}
	}
	activeItems := c.readActiveItemsForBranchMeta(ctx, mid, sid, logical, wantUUIDs, segID)
	for i := range hubBranches {
		b := &hubBranches[i]
		if b.ItemCount > 0 && b.SupersededByItemID == "" {
			b.SupersededByItemID = findReplacementUserItem(activeItems, b.AnchorItemID, b.ReplacedItemID)
		}
	}
	return mergeConversationBranchGroups(mid, sid, activeItems, hubBranches, nodePoints, segID)
}

// ---- Storage helpers (Postgres conversationBranchStore with store-less in-memory fallback) ----

func (c *Component) createPendingBranch(ctx context.Context, snap db.ConversationBranchSnapshot) (db.ConversationBranch, error) {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.CreatePendingBranch(ctx, snap)
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.mem == nil {
		b.mem = map[proto.BranchID]memBranchEntry{}
	}
	nextVersion := 1
	for _, entry := range b.mem {
		if entry.branch.MachineID == snap.MachineID && entry.branch.SessionID == snap.SessionID &&
			entry.branch.GroupID == snap.GroupID && entry.branch.State == proto.BranchStateCommitted &&
			entry.branch.VersionIndex >= nextVersion {
			nextVersion = entry.branch.VersionIndex + 1
		}
	}
	items := slices.Clone(snap.Items)
	partial := false
	total := len(items)
	if len(items) > db.MaxBranchSnapshotItems {
		half := db.MaxBranchSnapshotItems / 2
		items = append(slices.Clone(items[:half]), items[len(items)-half:]...)
		partial = true
	}
	rec := db.ConversationBranch{
		ID:             snap.ID,
		GroupID:        snap.GroupID,
		MachineID:      snap.MachineID,
		SessionID:      snap.SessionID,
		AnchorItemID:   snap.AnchorItemID,
		ReplacedItemID: snap.ReplacedItemID,
		VersionIndex:   nextVersion,
		Kind:           snap.Kind,
		Preview:        clipBranchPreviewText(snap.Preview),
		ItemCount:      total,
		FeedIDs:        slices.Clone(snap.FeedIDs),
		SourceHistory:  snap.SourceHistory,
		State:          proto.BranchStatePending,
		Partial:        partial,
		CreatedAt:      snap.CreatedAt,
	}
	b.mem[snap.ID] = memBranchEntry{branch: rec, items: items}
	return rec, nil
}

func (c *Component) commitBranch(ctx context.Context, branchID proto.BranchID) (db.ConversationBranch, error) {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.CommitBranch(ctx, branchID)
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.mem[branchID]
	if !ok || entry.branch.State != proto.BranchStatePending {
		return db.ConversationBranch{}, errors.New("branch not found")
	}
	entry.branch.State = proto.BranchStateCommitted
	b.mem[branchID] = entry
	return entry.branch, nil
}

func (c *Component) deletePendingBranch(ctx context.Context, branchID proto.BranchID) error {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.DeletePendingBranch(ctx, branchID)
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	if entry, ok := b.mem[branchID]; ok && entry.branch.State == proto.BranchStatePending {
		delete(b.mem, branchID)
	}
	return nil
}

func (c *Component) bindBranchReplacement(ctx context.Context, machine, sid string, groupID proto.BranchGroupID, supersededBy proto.ItemID) (int64, error) {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.BindBranchReplacement(ctx, wireids.MachineID(machine), wireids.SessionID(sid), groupID, supersededBy)
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	var n int64
	for id, entry := range b.mem {
		if entry.branch.MachineID == wireids.MachineID(machine) && entry.branch.SessionID == wireids.SessionID(sid) &&
			entry.branch.GroupID == groupID && entry.branch.State == proto.BranchStateCommitted &&
			entry.branch.SupersededByItemID == "" {
			entry.branch.SupersededByItemID = supersededBy
			b.mem[id] = entry
			n++
		}
	}
	return n, nil
}

func (c *Component) listCommittedBranches(ctx context.Context, machine, sid string) ([]db.ConversationBranch, error) {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.ListCommittedBranches(ctx, wireids.MachineID(machine), wireids.SessionID(sid))
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []db.ConversationBranch
	for _, entry := range b.mem {
		if entry.branch.MachineID == wireids.MachineID(machine) && entry.branch.SessionID == wireids.SessionID(sid) &&
			entry.branch.State == proto.BranchStateCommitted {
			out = append(out, entry.branch)
		}
	}
	slices.SortFunc(out, func(a, b db.ConversationBranch) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.VersionIndex, b.VersionIndex), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func (c *Component) getCommittedBranch(ctx context.Context, machine, sid string, branchID proto.BranchID) (*db.ConversationBranch, []proto.Item, error) {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.GetCommittedBranch(ctx, wireids.MachineID(machine), wireids.SessionID(sid), branchID)
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, ok := b.mem[branchID]
	if !ok || entry.branch.State != proto.BranchStateCommitted ||
		entry.branch.MachineID != wireids.MachineID(machine) || entry.branch.SessionID != wireids.SessionID(sid) {
		return nil, nil, nil
	}
	br := entry.branch
	return &br, slices.Clone(entry.items), nil
}

func (c *Component) findArchivedBranchItem(ctx context.Context, machine, sid string, itemID proto.ItemID) (*db.ArchivedBranchItem, error) {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.FindArchivedBranchItem(ctx, wireids.MachineID(machine), wireids.SessionID(sid), itemID)
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	var matches []memBranchEntry
	for _, entry := range b.mem {
		if entry.branch.MachineID == wireids.MachineID(machine) && entry.branch.SessionID == wireids.SessionID(sid) &&
			entry.branch.State == proto.BranchStateCommitted {
			matches = append(matches, entry)
		}
	}
	slices.SortFunc(matches, func(a, b memBranchEntry) int {
		return cmp.Or(b.branch.CreatedAt.Compare(a.branch.CreatedAt), cmp.Compare(b.branch.VersionIndex, a.branch.VersionIndex), cmp.Compare(b.branch.ID, a.branch.ID))
	})
	for _, entry := range matches {
		for _, it := range entry.items {
			if proto.ItemID(it.ID) == itemID {
				total := 0
				hasReplacement := false
				for _, peer := range matches {
					if peer.branch.GroupID == entry.branch.GroupID {
						total++
						if peer.branch.SupersededByItemID != "" {
							hasReplacement = true
						}
					}
				}
				if hasReplacement {
					total++
				}
				return &db.ArchivedBranchItem{
					Item: it,
					Ref: proto.BranchRef{
						BranchID:     entry.branch.ID,
						GroupID:      entry.branch.GroupID,
						VersionIndex: entry.branch.VersionIndex,
						Total:        total,
					},
				}, nil
			}
		}
	}
	return nil, nil
}

func (c *Component) archivedFeedIDs(ctx context.Context, conversation string) (map[proto.FeedID]bool, error) {
	if bs, ok := c.host.Store().(conversationBranchStore); ok {
		return bs.ArchivedFeedIDs(ctx, wireids.SessionID(conversation))
	}
	b := &c.branches
	b.mu.Lock()
	defer b.mu.Unlock()
	var out map[proto.FeedID]bool
	for _, entry := range b.mem {
		if entry.branch.SessionID != wireids.SessionID(conversation) || entry.branch.State != proto.BranchStateCommitted {
			continue
		}
		for _, id := range entry.branch.FeedIDs {
			if id == "" {
				continue
			}
			if out == nil {
				out = map[proto.FeedID]bool{}
			}
			out[id] = true
		}
	}
	return out, nil
}

func clipBranchPreviewText(text string) string {
	s := strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(s) <= maxBranchPreviewRunes {
		return s
	}
	return string([]rune(s)[:maxBranchPreviewRunes])
}
