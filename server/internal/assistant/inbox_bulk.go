package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Filing many items (or bringing them back) in one request: Clean up all over what the list shows, Mark all as seen / Clear all on
// a section, and their Undo (docs/assistant/inbox.md"Clean up all"). Done stays in Persona, as for one item: Feishu, the mail
// servers and the connectors are not told.

// inboxBulkMax caps Add to to-dos (an item makes a to-do); filing is bounded by its body's size (inboxreconcile, #31188).
const inboxBulkMax = 1000

// Why an item of a bulk request was left as it was.
const (
	bulkSkipMissing = "missing" // no such item (forgotten, or never there)
	bulkSkipChanged = "changed" // new messages came into it after the list the user acted on
)

type inboxBulkTarget struct {
	ID string `json:"id"`
	// Version is the item's `version` as listed; empty skips the check (the item as it is now).
	Version string `json:"version,omitempty"`
}

type inboxBulkSkip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type inboxBulkResult struct {
	// Changed are the items this request moved (done or back), as listed now: "Undo" sends these back.
	Changed []InboxItem `json:"changed"`
	// Unchanged were already in the state asked for (a retried request, another device): nothing written.
	Unchanged []string        `json:"unchanged"`
	Skipped   []inboxBulkSkip `json:"skipped"`
	// Failed are the ids whose requested state could not be written or confirmed while another filing is pending.
	// The client keeps them in the list and can retry. Additive: older clients see no changed entry for those ids.
	Failed []string `json:"failed"`
}

func inboxVersion(it *InboxItem) string { return inboxreconcile.ItemVersion(it.ID, it.Last) }

// Bulk actions (POST /api/v1/inbox/bulk).
const (
	bulkDone    = "done"
	bulkDismiss = "dismiss"
	bulkReopen  = "reopen" // Move back / Undo
	bulkTodo    = "todo"
	bulkTask    = "task"
)

func doneByOf(dismiss bool) string      { return inboxreconcile.DoneByOf(dismiss) }
func doneByAction(action string) string { return inboxreconcile.DoneByAction(action) }

type inboxBulkFilter = inboxreconcile.BulkFilter

func (b *inboxBook) matchesBulkFilter(it *InboxItem, f *inboxBulkFilter) bool {
	if !f.MatchItem(true, it.Connector != nil, it.Source, it.Account, it.Tier, it.Kind) {
		return false
	}
	if it.open() {
		return true
	}
	latest := b.filing[it.ID]
	if latest == nil || !b.holdsFiling(latest) {
		return false
	}
	for w := latest; w != nil && (!w.settled || w.failed); w = w.previousWrite {
		if !w.settled && w.applied.DoneAt == nil {
			return true
		}
	}
	committed, _ := b.filingSnapshot(it, nil)
	return committed.open()
}

// setInboxDoneBulk files (done) or brings back (!done) the targets in one go: setInboxBulk without a filter.
func (s *Service) setInboxDoneBulk(ctx context.Context, targets []inboxBulkTarget, done bool, now time.Time) inboxBulkResult {
	action := bulkReopen
	if done {
		action = bulkDone
	}
	return s.setInboxBulk(ctx, action, targets, nil, time.Time{}, now)
}

// setInboxBulk files (done / dismiss) or brings back (reopen) the targets, or with a filter the open items it picks
// that arrived by asOf, in one go, written and announced once: what one item's "Done" does (setInboxDone), many times.
// Filing is idempotent (an item already done keeps when and why it was done) and leaves what changed since the list
// the user acted on (a target's version, or under a filter what arrived after asOf), so what came in meanwhile is
// not filed unseen. Bringing back does not check it (an item done meanwhile by a reply elsewhere comes back too, as
// with "Move back" on one item).
func (s *Service) setInboxBulk(ctx context.Context, action string, targets []inboxBulkTarget, filter *inboxBulkFilter,
	asOf, now time.Time) inboxBulkResult {
	return s.setInboxBulkTodos(ctx, action, targets, filter, asOf, now, nil)
}

// setInboxBulkTodos is setInboxBulk; for bulkTodo, todoOf maps each item to the to-do made from it (the chain links it).
func (s *Service) setInboxBulkTodos(ctx context.Context, action string, targets []inboxBulkTarget, filter *inboxBulkFilter,
	asOf, now time.Time, todoOf map[string]string, undoArchive ...map[string]string) inboxBulkResult {
	done := action != bulkReopen
	res := inboxBulkResult{Changed: []InboxItem{}, Unchanged: []string{}, Skipped: []inboxBulkSkip{}, Failed: []string{}}
	var writes []*inboxFiling
	seen := map[string]bool{}
	if !done { // the done past inboxForget come back from their rows to be reopened (inbox_history.go)
		ids := make([]string, 0, len(targets))
		for _, t := range targets {
			ids = append(ids, t.ID)
		}
		s.restoreInbox(ctx, ids)
	}
	b := &s.inbox
	b.mu.Lock()
	if filter != nil {
		visCfg, allowed, extVis := inboxcontext.BulkVisibility(ctx)
		targets = nil
		for _, it := range b.items {
			if extVis && !inboxVisibilityAllowedLocked(b, it, visCfg, allowed) {
				continue
			}
			if b.matchesBulkFilter(it, filter) {
				if it.arrivedAfter(asOf) {
					res.Skipped = append(res.Skipped, inboxBulkSkip{it.ID, bulkSkipChanged})
				} else {
					targets = append(targets, inboxBulkTarget{ID: it.ID})
				}
			}
		}
		slices.SortFunc(targets, func(a, b inboxBulkTarget) int { return strings.Compare(a.ID, b.ID) })
		slices.SortFunc(res.Skipped, func(a, b inboxBulkSkip) int { return strings.Compare(a.ID, b.ID) })
	}
	for _, t := range targets {
		if seen[t.ID] {
			continue
		}
		seen[t.ID] = true
		it, ok := b.items[t.ID]
		pending := b.filing[t.ID]
		switch {
		case !ok:
			res.Skipped = append(res.Skipped, inboxBulkSkip{t.ID, bulkSkipMissing})
		case pending != nil && b.holdsFiling(pending):
			// Its optimistic marker may still roll back. Only a committed state can be acknowledged unchanged.
			res.Failed = append(res.Failed, t.ID)
		case len(undoArchive) > 0 && (t.Version != inboxVersion(it) || undoArchive[0][t.ID] != taskInboxArchive(it, todoOf[t.ID])):
			res.Skipped = append(res.Skipped, inboxBulkSkip{t.ID, bulkSkipChanged})
		case done && !it.open(), !done && it.open():
			res.Unchanged = append(res.Unchanged, t.ID)
		case done && t.Version != "" && t.Version != inboxVersion(it):
			res.Skipped = append(res.Skipped, inboxBulkSkip{t.ID, bulkSkipChanged})
		default:
			w := b.beginFiling(it, now, doneByAction(action))
			if done {
				switch action {
				case bulkTodo:
					b.fileTodo(it, now, todoOf[it.ID])
				case bulkTask:
					it.done(now, bulkTask)
					b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: now.UTC(), By: bulkTask,
						Text: i18n.T(b.userLang(), "assistant-inbox_chain.linked_task_done"),
						Link: &InboxChainLink{Type: LinkTodo, ID: todoOf[it.ID]}})
				default:
					b.file(it, now, w.why)
				}
				w.close = true
			} else {
				it.DoneAt, it.DoneBy = nil, ""
			}
			b.settleFiling(w)
			writes = append(writes, w)
		}
	}
	b.mu.Unlock()
	failed := s.saveInboxFilings(ctx, writes)
	var settledIDs []string
	b.mu.Lock()
	for _, w := range writes {
		if failed[w.it.ID] {
			res.Failed = append(res.Failed, w.it.ID)
		} else {
			res.Changed = append(res.Changed, w.it.listed())
			if done && (action == bulkDone || action == bulkDismiss) {
				settledIDs = append(settledIDs, w.it.ID)
			}
		}
	}
	b.mu.Unlock()
	for _, id := range settledIDs {
		settleInboxSpawnedTodos(ctx, s, id, inboxcontext.TriggerArchived)
	}
	slices.Sort(res.Failed)
	return res
}

var errBulkTooMany = i18n.ErrEnglish("inbox-errors.bulk_limit")

// inboxBulkReply is POST /api/v1/inbox/bulk's answer: the result, the changed ids, and the request that undoes it.
type inboxBulkReply struct {
	Action string `json:"action"`
	inboxBulkResult
	IDs  []string       `json:"ids"`
	Undo *inboxBulkUndo `json:"undo,omitempty"`
}

type inboxBulkUndo struct {
	Action string   `json:"action"`
	IDs    []string `json:"ids"`
}

func appendMissingSkips(dst *[]inboxBulkSkip, ids []string, order map[string]int) {
	for _, id := range ids {
		*dst = append(*dst, inboxBulkSkip{ID: id, Reason: bulkSkipMissing})
	}
	inboxcontext.OrderSkips(*dst, func(s inboxBulkSkip) string { return s.ID }, order)
}

func (s *Service) inboxBulkRoutes() {
	s.handle("POST /api/v1/inbox/done", inboxreconcile.DoneHandler(s.inboxUp, func(
		w http.ResponseWriter, r *http.Request, raw []inboxreconcile.BulkTarget, done bool, now time.Time,
	) {
		inboxcontext.ServeBulk(inboxVisGate(s), w, r, false, toBulkTargets(raw),
			func(t inboxBulkTarget) string { return t.ID },
			func(ctx context.Context, kept []inboxBulkTarget) (inboxBulkResult, error) {
				return s.setInboxDoneBulk(ctx, kept, done, now), nil
			}, func(out *inboxBulkResult, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	}))
	s.handle("POST /api/v1/inbox/bulk", inboxreconcile.BulkHandler(s.inboxUp, func(
		w http.ResponseWriter, r *http.Request, action string, raw []inboxreconcile.BulkTarget,
		rf *inboxreconcile.BulkFilter, asOf, now time.Time,
	) {
		inboxcontext.ServeBulk(inboxVisGate(s), w, r, rf != nil, toBulkTargets(raw),
			func(t inboxBulkTarget) string { return t.ID },
			func(ctx context.Context, kept []inboxBulkTarget) (inboxBulkReply, error) {
				res := s.setInboxBulk(ctx, action, kept, rf, asOf, now)
				ids, undoAction, undoIDs := inboxcontext.BuildBulkReply(action, bulkReopen, res.Changed, func(it InboxItem) string { return it.ID })
				out := inboxBulkReply{Action: action, inboxBulkResult: res, IDs: ids}
				if undoAction != "" {
					out.Undo = &inboxBulkUndo{Action: undoAction, IDs: undoIDs}
				}
				return out, nil
			}, func(out *inboxBulkReply, hidden []string, ord map[string]int) {
				appendMissingSkips(&out.Skipped, hidden, ord)
			})
	}))
}

func toBulkTargets(in []inboxreconcile.BulkTarget) []inboxBulkTarget {
	out := make([]inboxBulkTarget, len(in))
	for i, t := range in {
		out[i] = inboxBulkTarget{ID: t.ID(), Version: t.Version()}
	}
	return out
}

// InboxTaskSources is the Inbox book side of the Task Kernel's manual commands.
func (s *Service) InboxTaskSources(ctx context.Context, ids []assistantwire.ExternalInboxItemID) ([]taskapp.InboxSource, error) {
	if err := s.inboxReady(ctx); err != nil {
		return nil, taskapp.ErrInboxUnavailable
	}
	s.restoreInbox(ctx, inboxTaskIDs(ids))
	b := &s.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	items := make([]taskapp.InboxSource, 0, len(ids))
	for _, id := range ids {
		if it := b.items[string(id)]; it != nil && !it.VisibilityExcluded {
			snap := *it
			b.backfillExternalPath(&snap)
			event := inboxExternalUpdate(&snap)
			event.Title = clipRunesTo(strings.TrimSpace(it.Title), 200)
			event.Summary = strings.TrimSpace(firstNonEmpty(it.Summary, it.Preview))
			event.Path = slices.Clone(event.Path)
			version := assistantwire.TaskInboxVersion(inboxVersion(it))
			items = append(items, taskapp.NewInboxSource(event, version, it.Source, it.entityContext()))
		}
	}
	return items, nil
}

func inboxTaskIDs(ids []assistantwire.ExternalInboxItemID) []string {
	return inboxreconcile.InboxTaskIDs(ids)
}

// FileTaskInbox uses Inbox's regular filing and rollback path, with an exact archive credential for Undo.
func (s *Service) FileTaskInbox(ctx context.Context, task assistantwire.TaskID, items []assistantwire.TaskInboxArchive, undo bool) assistantwire.TaskInboxFiling {
	rawTargets, related, archives := inboxreconcile.PrepareTaskFiling(task, items)
	targets := toBulkTargets(rawTargets)
	action, stamps := bulkTask, []map[string]string(nil)
	if undo {
		action, stamps = bulkReopen, []map[string]string{archives}
		if s.inboxReady(ctx) != nil {
			return inboxreconcile.FailedTaskFiling(items)
		}
	}
	res := s.setInboxBulkTodos(ctx, action, targets, nil, time.Time{}, time.Now(), related, stamps...)
	skipped, changed := make([]string, len(res.Skipped)), make([]string, len(res.Changed))
	for i, e := range res.Skipped {
		skipped[i] = e.ID
	}
	for i, it := range res.Changed {
		changed[i] = it.ID
	}
	out := inboxreconcile.MapTaskFiling(res.Failed, skipped, changed)
	if !undo {
		u := assistantwire.TaskInboxUndo{}
		b := &s.inbox
		b.mu.Lock()
		for _, t := range targets {
			if it := b.items[t.ID]; it != nil && t.Version == inboxVersion(it) && !slices.Contains(res.Failed, t.ID) {
				if id := taskInboxArchive(it, string(task)); id != "" && b.filing[t.ID] == nil {
					u.Items = append(u.Items, assistantwire.TaskInboxArchive{
						TaskInboxSelection: assistantwire.TaskInboxSelection{ID: assistantwire.ExternalInboxItemID(t.ID), Version: assistantwire.TaskInboxVersion(t.Version)},
						ArchiveID:          assistantwire.TaskInboxArchiveID(id)})
				}
			}
		}
		b.mu.Unlock()
		if len(u.Items) > 0 {
			out.Undo = &u
		}
	}
	return out
}

// SyncInboxTaskLink reconciles in-memory Inbox pointers and triggers a list delta refresh after a task link write.
func (s *Service) SyncInboxTaskLink(ctx context.Context, item assistantwire.ExternalInboxItemID, clearTask, setTask assistantwire.TaskID) {
	if s.inboxReady(ctx) != nil {
		return
	}
	b := &s.inbox
	var w *inboxWrite
	var notify []assistantwire.InboxChangedItem
	b.mu.Lock()
	if it := b.items[string(item)]; it != nil {
		b.listMemo.forget(it.ID)
		changed := false
		if clearTask != "" {
			if it.Agent != nil && it.Agent.TodoID == string(clearTask) {
				w = beginWrite(it)
				it.Agent.TodoID, it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = "", "", false
				changed = true
			}
			if it.TodoForward != nil && it.TodoForward.TodoID == string(clearTask) {
				if w == nil {
					w = beginWrite(it)
				}
				it.TodoForward = nil
				changed = true
			}
			if it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetTask && it.Follow.TaskID == clearTask {
				if w == nil {
					w = beginWrite(it)
				}
				it.Follow = nil
				if it.Handling != nil && it.Handling.State == HandlingWaiting {
					b.setHandling(it, HandlingDone, "", time.Now())
				}
				changed = true
			}
		}
		if setTask != "" && it.Agent != nil && (it.Agent.TodoID == "" || it.Agent.TodoID == string(setTask)) {
			if it.Agent.TodoID != string(setTask) || it.Agent.TaskMatchOf != "" || it.Agent.TaskMatchHigh {
				if w == nil {
					w = beginWrite(it)
				}
				it.Agent.TodoID = string(setTask)
				it.Agent.TaskMatchOf, it.Agent.TaskMatchHigh = "", false
				changed = true
			}
		}
		if changed && w != nil {
			b.settle(w)
		} else {
			notify = []assistantwire.InboxChangedItem{{ID: it.ID, Source: it.Source, Kind: it.Kind, Title: it.Title}}
		}
	}
	b.mu.Unlock()
	if w != nil {
		s.saveWrites(ctx, []*inboxWrite{w}, "its task link update")
	} else if len(notify) > 0 {
		s.inboxChanged(ctx, notify)
	}
	// A manual binding can match an older unforwarded event whose PR/task link did
	// not exist when its collection round ran. Run the idempotent forward pass now
	// instead of waiting for the next inbox collection (#26188). The forward ledger
	// makes the extra pass safe; a clear only removes a binding and needs no forward.
	if setTask != "" && s.inboxTodoForwardOn(ctx) {
		s.forwardInboxSoon(ctx)
	}
}

func taskInboxArchive(it *InboxItem, task string) string {
	if it.DoneAt != nil && it.DoneBy == bulkTask {
		for _, e := range slices.Backward(it.Chain) {
			if e.Kind == ChainDone {
				if e.By == bulkTask && e.At.Equal(*it.DoneAt) && e.Link != nil && e.Link.ID == task {
					return e.ID
				}
				break
			}
		}
	}
	return ""
}

func (s *Service) inboxReconcileTools(ctx context.Context, machine, session string) []proto.Tool {
	if machine == "" || session == "" || s.isPageRoutineConversation(ctx, machine, session) || s.isGuest(ctx, machine, session) || s.isInboxModelCall(ctx, machine, session, "") {
		return nil
	}
	return localizedMCPTools(toolsNamed([]string{inboxreconcile.ToolName}), s.toolLanguage(ctx))
}

func (s *Service) inboxReadAllowed(ctx context.Context, machine, session string, assistant bool) bool {
	if machine == "" || s.isGuest(ctx, machine, session) || s.isPageRoutineConversation(ctx, machine, session) {
		return false
	}
	if assistant {
		return session != ""
	}
	return !slices.ContainsFunc(s.hello(ctx).Assistant.WorkMachines, func(work string) bool { return s.sameMachine(machine, work) })
}

func (s *Service) inboxReadTools(ctx context.Context, machine, session string, assistant bool) []proto.Tool {
	if !s.inboxReadAllowed(ctx, machine, session, assistant) {
		return nil
	}
	return localizedMCPTools(toolsNamed(inboxreconcile.ReadToolNames), s.toolLanguage(ctx))
}

func inboxReadItemLocked(b *inboxBook, it *InboxItem) inboxreconcile.ReadItem {
	r := inboxreconcile.NewReadItem(it.ID, it.Source, b.sourceName(it.Source), it.Kind, it.Title, it.Sender, it.Where, it.Folder, it.Tier, it.Status, it.Now, inboxreconcile.ItemVersion(it.ID, it.Last)).
		WithFlags(it.open(), it.Urgent, it.Mentioned, it.Read, it.Count).
		WithLifecycle(it.DoneBy, it.DoneAt, it.StartedAt, it.UpdatedAt).
		WithText(it.Summary, it.Recap, it.Preview, firstNonEmpty(it.Body, it.Context), it.Reason)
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

func (s *Service) inboxVisibleReadItemsLocked(vis *assistantwire.InboxVisibilityConfig, skipMerged bool) []inboxreconcile.ReadItem {
	b, cutoff := &s.inbox, time.Now().Add(-inboxKeepDone)
	items := make([]inboxreconcile.ReadItem, 0, len(b.items))
	for _, it := range b.items {
		if it != nil && (!skipMerged || it.MergedInto == "") && !inboxVisibilityWithMembersExcludedLocked(b, it, vis) && (it.DoneAt == nil || !it.DoneAt.Before(cutoff)) {
			items = append(items, inboxReadItemLocked(b, it))
		}
	}
	return items
}

func (s *Service) toolInboxList(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunList(args, func() ([]inboxreconcile.ReadItem, error) {
		cfg, err := s.inboxConfigFresh(ctx)
		if err == nil {
			err = s.inboxReady(ctx)
		}
		if err != nil {
			return nil, err
		}
		s.inbox.mu.Lock()
		defer s.inbox.mu.Unlock()
		return s.inboxVisibleReadItemsLocked(cfg.Visibility, true), nil
	})
}

func (s *Service) toolInboxGet(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.RunGet(args, func(id string) (inboxreconcile.ReadItem, bool, error) {
		cfg, err := s.inboxConfigFresh(ctx)
		if err == nil {
			err = s.inboxReady(ctx)
		}
		if err != nil {
			return inboxreconcile.ReadItem{}, false, err
		}
		b := &s.inbox
		b.mu.Lock()
		if it := b.items[id]; it != nil && !inboxVisibilityWithMembersExcludedLocked(b, it, cfg.Visibility) {
			view := inboxReadItemLocked(b, it)
			b.mu.Unlock()
			return view, true, nil
		}
		b.mu.Unlock()
		stored, ok, err := s.storedInboxItem(ctx, id)
		b.mu.Lock()
		defer b.mu.Unlock()
		if err != nil || !ok || inboxVisibilityWithMembersExcludedLocked(b, &stored, cfg.Visibility) {
			return inboxreconcile.ReadItem{}, false, err
		}
		return inboxReadItemLocked(b, &stored), true, nil
	})
}

func (s *Service) toolInboxReconcile(ctx context.Context, args json.RawMessage) (string, error) {
	return inboxreconcile.Run(ctx, inboxReconcileHost{s}, args)
}

type inboxReconcileHost struct{ s *Service }

func (h inboxReconcileHost) Prepare(ctx context.Context) error {
	c, _ := ctx.Value(toolCallerKey{}).(toolCaller)
	if c.conversation == "" || isOutwardReader(ctx) || h.s.isPageRoutineConversation(ctx, c.machine, c.conversation) {
		return errors.New("inbox_reconcile is only available in the owner's own assistant conversations")
	}
	if _, guest, err := h.s.guestOf(ctx, c.machine, c.conversation); err != nil || guest {
		return errors.New("inbox_reconcile is only available in the owner's own assistant conversations")
	}
	return h.s.inboxReady(ctx)
}

func (h inboxReconcileHost) snapshotLocked(b *inboxBook, it *InboxItem, vis *assistantwire.InboxVisibilityConfig) inboxreconcile.ItemSnapshot {
	if it == nil {
		return inboxreconcile.ItemSnapshot{}
	}
	inFlight := it.Handling != nil && (it.Handling.State == HandlingLooking || it.Handling.State == HandlingAgent) ||
		it.Agent != nil && (it.Agent.Wake || it.Handling == nil && it.Agent.State == AgentRunning)
	followNext, explicitTask := "", false
	if it.Follow != nil {
		followNext, explicitTask = it.Follow.Next, it.Follow.TargetKind == assistantwire.FollowTargetTask
	}
	snap := inboxreconcile.NewItemSnapshot(it.open(), inboxVisibilityWithMembersExcludedLocked(b, it, vis), it.MergedInto != "",
		it.externallyRouted(), b.filing[it.ID] != nil && b.holdsFiling(b.filing[it.ID]), inboxVersion(it), it.UpdatedAt, it.DoneBy).
		WithWorkflow(inFlight, currentSuggestion(it) != nil, it.OwnerResponse != nil && it.OwnerResponse.Position != "").
		WithReply(itemOffers(it).CanReply == assistantwire.InboxOfferedTrue, it.Kind, it.Source, it.Tier,
			it.Lark != nil && it.Lark.AtMe, it.RepliedOf != "" && it.RepliedOf == it.Last || ownSend(it, ""),
			it.Agent != nil && it.Agent.SessionID != "", explicitTask, followNext)
	for _, e := range slices.Backward(it.Chain) {
		if e.Kind == ChainDone {
			return snap.WithLatestDone(inboxreconcile.MatchLatestDone(it.DoneAt, e.ID, e.By, e.At))
		}
	}
	return snap
}

func (h inboxReconcileHost) Apply(ctx context.Context, req inboxreconcile.ParsedRequest, detail string, now time.Time) (assistantwire.InboxReconcileResult, error) {
	fullCfg, err := h.s.inboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.InboxReconcileResult{}, err
	}
	b, id, undo := &h.s.inbox, string(req.ItemID()), req.Action() == assistantwire.InboxReconcileUndo
	if undo {
		h.s.restoreInbox(ctx, []string{id})
	}
	b.mu.Lock()
	it := b.items[id]
	if err := inboxreconcile.EvaluateGuard(req, h.snapshotLocked(b, it, fullCfg.Visibility)); err != nil {
		var res assistantwire.InboxReconcileResult
		switch {
		case errors.Is(err, inboxreconcile.ErrAlreadyDone):
			res, err = inboxreconcile.DoneResult(req, false, it.DoneBy, inboxVersion(it), ""), nil
		case errors.Is(err, inboxreconcile.ErrAlreadyOpen):
			res, err = inboxreconcile.UndoResult(req, false, inboxVersion(it)), nil
		}
		b.mu.Unlock()
		return res, err
	}
	w, recID, tell := beginWrite(it), "", false
	if undo {
		it.reopen()
	} else {
		it.done(now, doneByManager)
		tell = b.closeHandling(it, doneByManager, now)
		it.Suggestion = nil
		if it.Follow != nil {
			it.Follow.CheckAt, it.Follow.Due = nil, false
		}
		b.chainAdd(it, InboxChainEntry{Kind: ChainDone, At: now.UTC(), By: doneByManager, Text: i18n.T(b.userLang(), "assistant-inbox_chain.done_manager"), Detail: detail})
		recID = it.Chain[len(it.Chain)-1].ID
	}
	ver := inboxVersion(it)
	b.settle(w)
	b.mu.Unlock()
	if h.s.saveWrites(ctx, []*inboxWrite{w}, "its inbox reconciliation")[id] {
		return assistantwire.InboxReconcileResult{}, errInboxNotPersisted
	}
	if tell {
		h.s.tellSoon(ctx, it)
	}
	if undo {
		return inboxreconcile.UndoResult(req, true, ver), nil
	}
	return inboxreconcile.DoneResult(req, true, doneByManager, ver, recID), nil
}
