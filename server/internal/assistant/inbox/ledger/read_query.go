package ledger

import (
	"encoding/json"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Small read-only lookups the routes and tools ask of one item. They return values or copies; callers never get a
// live item.

// ItemCopy returns a deep clone of the item id from memory.
func (b *Book) ItemCopy(id string) (record.InboxItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return record.InboxItem{}, false
	}
	return inboxread.Clone(*it), true
}

// ReadItem projects one item for the read tools. The caller holds mu.
func (b *Book) readItemLocked(it *record.InboxItem) inboxreconcile.ReadItem {
	body := it.Body
	if body == "" {
		body = it.ReadContext(b.items)
	}
	r := inboxreconcile.NewReadItem(it.ID, it.Source, b.SourceName(it.Source), it.Kind, it.Title, it.Sender, it.Where, it.UserPath(), it.Tier, it.Status, it.Now, inboxreconcile.ItemVersion(it.ID, it.Last)).
		WithFlags(it.Open(), it.Urgent, it.Mentioned, it.Read, it.Count).
		WithLifecycle(it.DoneBy, it.DoneAt, it.StartedAt, it.UpdatedAt).
		WithText(it.Summary, it.Recap, it.Preview, body, it.Reason).
		WithMailText(it.SourcePreviewFromMail()).
		WithMailBody(false)
	if it.Handling != nil {
		r = r.WithHandling(it.Handling.State, it.Handling.Error)
	}
	if it.Suggestion != nil {
		r = r.WithSuggestion(it.Suggestion.Kind, it.Suggestion.Note, it.Suggestion.Text)
	}
	followNext, parentKind, parentID := "", "", ""
	if it.Follow != nil {
		followNext = it.Follow.Next
	}
	if it.Parent != nil {
		parentKind, parentID = it.Parent.Kind, it.Parent.ID
	}
	return r.WithLinks(followNext, parentKind, parentID)
}

// ReconcileStage is the guarded change one inbox_reconcile request stages: the guard decision and, when it passes,
// the settled write plus the fields the root needs to save and answer.
type ReconcileStage struct {
	write    *Write
	item     *record.InboxItem
	version  string
	recID    string
	tell     bool
	doneBy   string
	guardErr error
}

// Write is the settled write to save.
func (s ReconcileStage) Write() *Write { return s.write }

// Item is the changed item (or the guard-rejected item).
func (s ReconcileStage) Item() *record.InboxItem { return s.item }

// Version is the item version after the change.
func (s ReconcileStage) Version() string { return s.version }

// RecID is the new done chain entry id.
func (s ReconcileStage) RecID() string { return s.recID }

// Tell reports whether the handling conversation should be told.
func (s ReconcileStage) Tell() bool { return s.tell }

// DoneBy is the done_by value used.
func (s ReconcileStage) DoneBy() string { return s.doneBy }

// GuardErr is the guard rejection, if any.
func (s ReconcileStage) GuardErr() error { return s.guardErr }

// ReconcileStage checks the guard under the lock and, when the request is valid, applies the done/reopen transition and
// settles the write. The save itself stays with the root flow.
func (b *Book) ReconcileStage(req inboxreconcile.ParsedRequest, vis *assistantwire.InboxVisibilityConfig, detail string, now time.Time) ReconcileStage {
	id := string(req.ItemID())
	undo := req.Action() == assistantwire.InboxReconcileUndo
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if err := inboxreconcile.EvaluateGuard(req, b.reconcileSnapshotLocked(it, vis)); err != nil {
		// Read the fields the error result needs while the lock is still held.
		doneBy, version := "", ""
		if it != nil {
			doneBy = it.DoneBy
			version = record.VersionOf(it)
		}
		return ReconcileStage{item: it, version: version, doneBy: doneBy, guardErr: err}
	}
	w := BeginWrite(it)
	recID, tell := "", false
	if undo {
		it.Reopen()
	} else {
		it.Done(now, record.DoneByManager)
		tell = b.CloseHandling(it, record.DoneByManager, now)
		it.Suggestion = nil
		if it.Follow != nil {
			it.Follow.CheckAt, it.Follow.Due = nil, false
		}
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: now.UTC(), By: record.DoneByManager,
			Text: i18n.T(b.UserLang(), "assistant-inbox_chain.done_manager"), Detail: detail})
		recID = it.Chain[len(it.Chain)-1].ID
	}
	ver := record.VersionOf(it)
	b.Settle(w)
	return ReconcileStage{write: w, item: it, version: ver, recID: recID, tell: tell, doneBy: record.DoneByManager}
}

// ReconcileSnapshot builds the guard snapshot the inbox_reconcile tool evaluates for one item. The caller holds mu.
func (b *Book) reconcileSnapshotLocked(it *record.InboxItem, vis *assistantwire.InboxVisibilityConfig) inboxreconcile.ItemSnapshot {
	if it == nil {
		return inboxreconcile.ItemSnapshot{}
	}
	inFlight := it.Handling != nil && (it.Handling.State == record.HandlingLooking || it.Handling.State == record.HandlingAgent) ||
		it.Agent != nil && (it.Agent.Wake || it.Handling == nil && it.Agent.State == record.AgentRunning)
	followNext, explicitTask := "", false
	if it.Follow != nil {
		followNext, explicitTask = it.Follow.Next, it.Follow.TargetKind == assistantwire.FollowTargetTask
	}
	snap := inboxreconcile.NewItemSnapshot(it.Open(), b.VisibilityWithMembersExcludedLocked(it, vis), it.MergedInto != "",
		it.ExternallyRouted(), b.filingHoldsIDLocked(it.ID), record.VersionOf(it), it.UpdatedAt, it.DoneBy).
		WithWorkflow(inFlight, record.CurrentSuggestion(it) != nil, it.OwnerResponse != nil && it.OwnerResponse.Position != "").
		WithReply(record.ItemOffers(it).CanReply == assistantwire.InboxOfferedTrue, it.Kind, it.Source, it.Tier,
			it.AtMeMention(), it.RepliedOf != "" && it.RepliedOf == it.Last || it.OwnSend(""),
			it.Agent != nil && it.Agent.SessionID != "", explicitTask, followNext)
	for _, e := range slices.Backward(it.Chain) {
		if e.Kind == record.ChainDone {
			return snap.WithLatestDone(inboxreconcile.MatchLatestDone(it.DoneAt, e.ID, e.By, e.At))
		}
	}
	return snap
}

// AgentSessionRef is one agent conversation the report lists.
type AgentSessionRef struct {
	machineID string
	sessionID string
}

// MachineID is the machine the session runs on.
func (r AgentSessionRef) MachineID() string { return r.machineID }

// SessionID is the agent session id.
func (r AgentSessionRef) SessionID() string { return r.sessionID }

// AgentSessions returns the distinct agent session references on items, sorted by session id.
func (b *Book) AgentSessions() []AgentSessionRef {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]AgentSessionRef, 0)
	for _, it := range b.items {
		if a := it.Agent; a != nil && a.SessionID != "" {
			out = append(out, AgentSessionRef{machineID: a.MachineID, sessionID: a.SessionID})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].sessionID < out[j].sessionID })
	return out
}

// DetailShown returns the shown copy of id (following a merge survivor) with the cross-source duplicate link applied,
// and whether the item exists and the extension visibility boundary allows it. The route maps a hidden extension
// request to 404.
func (b *Book) DetailShown(id string, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, extVis bool) (c record.InboxItem, exists, visible bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	c, ok := b.snapshotShownLocked(id)
	if !ok {
		return record.InboxItem{}, false, false
	}
	if extVis && !b.VisibilityAllowedLocked(&c, cfg, allowed) {
		return c, true, false
	}
	if c.Kind == record.KindMention && c.Connector != nil { // only these have a duplicate: other details need no scan
		cutoff := b.core.Now().Add(-KeepDone)
		record.ApplyDuplicateLink(&c, record.BuildDuplicateIndex(b.items, true, cutoff, b.ListedDoneCut(cutoff, true)))
	}
	return c, true, true
}

// VisibleCopy reports whether a decoded or stored copy passes the visibility boundary, taking the lock.
func (b *Book) VisibleCopy(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.VisibilityAllowedLocked(it, cfg, allowed)
}

// SavedItems returns the items that are still the live book rows and were not failed, excluding items still held for
// model admission (they are not in the book yet). The input pointers are the flow's candidates.
func (b *Book) SavedItems(items []*record.InboxItem, failed map[string]bool) []*record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]*record.InboxItem, 0, len(items))
	for _, it := range items {
		if !failed[it.ID] && b.items[it.ID] == it {
			out = append(out, it)
		}
	}
	return out
}

// NeedsYouCounts counts the open "Needs you" items and the unread among them, and whether any open hand-off exists.
// Duplicate rows hidden by the list projection are excluded, matching the roster count.
func (b *Book) NeedsYouCounts() (count, unread int, hasOpenHandoffs bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cutoff := b.core.Now().Add(-KeepDone)
	cut := b.ListedDoneCut(cutoff, true)
	duplicates := record.BuildDuplicateIndex(b.items, true, cutoff, cut)
	for _, it := range b.items {
		if duplicates.Hidden(it.ID) {
			continue
		}
		hasOpenHandoffs = hasOpenHandoffs || len(it.Handoffs) > 0 && it.Open()
		if it.Section() == record.TierAction {
			count++
			if !it.Read {
				unread++
			}
		}
	}
	return count, unread, hasOpenHandoffs
}

// ExistingIDs reports which of ids the book has, counting the items the running round started.
func (b *Book) ExistingIDs(ids []string) map[string]bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	found := make(map[string]bool, len(ids))
	for _, id := range ids {
		found[id] = b.Has(id)
	}
	return found
}

// VisibleReadItems projects the items visible under cfg for the read tools. When skipMerged is set, merged members
// are omitted; done items older than KeepDone are omitted.
func (b *Book) VisibleReadItems(cfg *assistantwire.InboxVisibilityConfig, skipMerged bool) []inboxreconcile.ReadItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.visibleReadItemsLocked(cfg, skipMerged)
}

// visibleReadItemsLocked is VisibleReadItems for a caller that already holds mu.
func (b *Book) visibleReadItemsLocked(cfg *assistantwire.InboxVisibilityConfig, skipMerged bool) []inboxreconcile.ReadItem {
	cutoff := b.core.Now().Add(-KeepDone)
	items := make([]inboxreconcile.ReadItem, 0, len(b.items))
	for _, it := range b.items {
		if it != nil && (!skipMerged || it.MergedInto == "") && !b.VisibilityWithMembersExcludedLocked(it, cfg) &&
			(it.DoneAt == nil || !it.DoneAt.Before(cutoff)) {
			items = append(items, b.readItemLocked(it))
		}
	}
	return items
}

// ReadStoredItem projects a row read from the store after the live book missed it, applying the visibility boundary.
func (b *Book) ReadStoredItem(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig) (inboxreconcile.ReadItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.VisibilityWithMembersExcludedLocked(it, cfg) {
		return inboxreconcile.ReadItem{}, false
	}
	return b.readItemLocked(it), true
}

// ReadItemForID projects one visible item by id; false when absent or excluded.
func (b *Book) ReadItemForID(id string, cfg *assistantwire.InboxVisibilityConfig) (inboxreconcile.ReadItem, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil || b.VisibilityWithMembersExcludedLocked(it, cfg) {
		return inboxreconcile.ReadItem{}, false
	}
	return b.readItemLocked(it), true
}

// ReadContext builds the merged context text for one item under the lock.
func (b *Book) ReadContext(id string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return "", false
	}
	return it.ReadContext(b.items), true
}

// DetailJSON returns the extension inbox.item JSON for id with internal-only fields cleared.
func (b *Book) DetailJSON(id string) ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return nil, false
	}
	c := it.ExtensionSlotCopy()
	c.LastAlias = ""
	c.ExternalReview, c.ExternalReviewGen = nil, 0
	c.Handoffs = inboxreconcile.DetailHandoffs(it.Handoffs)
	raw, _ := json.Marshal(&c)
	return raw, true
}

// IsGroupChat reports whether the referenced item is a group conversation.
func (b *Book) IsGroupChat(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	return it != nil && it.IsGroupChat()
}

// CardDoneFacts returns the done stamp, the reply-sent done stamp when the chain confirms it, and the merged-into id
// for one card lookup.
func (b *Book) CardDoneFacts(id string) (doneAt, sentAt *time.Time, mergedInto string, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	it := b.items[id]
	if it == nil {
		return nil, nil, "", false
	}
	return it.DoneAt, it.RepliedDoneAt(), it.MergedInto, true
}

// HasBriefingUpdates reports whether an open, shown item past the noise tier needs action or changed since since.
func (b *Book) HasBriefingUpdates(since time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.Open() && !it.VisibilityExcluded && it.Tier != record.StatusNoise &&
			(it.Tier == record.TierAction || !it.UpdatedAt.Before(since)) {
			return true
		}
	}
	return false
}

// ChatTitle returns the best known display title for a chat feed from the items, or "".
func (b *Book) ChatTitle(feed string) string {
	if feed == "" {
		return ""
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if title := textfmt.Clip(textfmt.OneLine(it.ChatFeedTitle(feed)), 60); title != "" {
			return title
		}
	}
	return ""
}

// FollowingItems returns listed copies of open matters waiting on a follow-up state.
func (b *Book) FollowingItems() []record.InboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []record.InboxItem
	for _, it := range b.items {
		if !it.Open() {
			continue
		}
		if now := it.NowKey(); now != "waiting" && now != "follow_up_ask" && now != "check_due" {
			continue
		}
		out = append(out, it.Listed())
	}
	return out
}

// OriginAgentCopies returns deep copies of loaded items bound to agent sessions, keyed by session id.
func (b *Book) OriginAgentCopies() map[string]*record.InboxItem {
	out := map[string]*record.InboxItem{}
	if !b.Loaded() {
		return out
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, it := range b.items {
		if it.Agent != nil && it.Agent.SessionID != "" {
			cp := inboxread.Clone(*it)
			out[it.Agent.SessionID] = &cp
		}
	}
	return out
}
