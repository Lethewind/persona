package taskapp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxfollow"
	"github.com/nwverse/persona/server/internal/assistant/inboxfollow/inboxfollowadapt"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	wire "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
)

// TerminalEvent carries a task's terminal, non-terminal progress, or recovery transition snapshot to Inbox re-evaluation.
// Fields remain unexported so application packages do not declare exported data records.
type TerminalEvent struct {
	taskID          string
	title           string
	summary         string
	legacyInboxItem string
	eventAt         time.Time
	eventKind       inboxfollow.TaskEventKind
	personal        bool
	progress        bool
	recovery        bool
	progressKind    inboxfollow.TaskProgressKind
	transitionKey   string
}

// NewTerminalEvent constructs a TerminalEvent from a task's terminal state.
func NewTerminalEvent(taskID, title, summary, legacyInboxItem string, eventAt time.Time, cancelled bool, startError string) TerminalEvent {
	if eventAt.IsZero() {
		eventAt = time.Now().UTC()
	}
	return TerminalEvent{
		taskID:          strings.TrimSpace(taskID),
		title:           title,
		summary:         summary,
		legacyInboxItem: strings.TrimSpace(legacyInboxItem),
		eventAt:         eventAt.UTC(),
		eventKind:       inboxfollowadapt.TaskEventKindOf(cancelled, startError),
	}
}

// NewProgressEvent constructs a non-terminal task progress event (blocked or needs_owner)
// serialized through TerminalQueue with lower coalescing priority than terminal events.
func NewProgressEvent(taskID, title, summary, legacyInboxItem, transitionKey string, eventAt time.Time, kind inboxfollow.TaskProgressKind) TerminalEvent {
	if eventAt.IsZero() {
		eventAt = time.Now().UTC()
	}
	return TerminalEvent{
		taskID:          strings.TrimSpace(taskID),
		title:           title,
		summary:         summary,
		legacyInboxItem: strings.TrimSpace(legacyInboxItem),
		eventAt:         eventAt.UTC(),
		progress:        true,
		progressKind:    kind,
		transitionKey:   strings.TrimSpace(transitionKey),
	}
}

// NewRecoveryEvent constructs a non-terminal task recovery event emitted when a task transitions
// out of blocked/needs_owner into a healthy state. Terminal events strictly outrank recovery events.
func NewRecoveryEvent(taskID, title, legacyInboxItem string, eventAt time.Time) TerminalEvent {
	if eventAt.IsZero() {
		eventAt = time.Now().UTC()
	}
	return TerminalEvent{
		taskID:          strings.TrimSpace(taskID),
		title:           title,
		legacyInboxItem: strings.TrimSpace(legacyInboxItem),
		eventAt:         eventAt.UTC(),
		recovery:        true,
	}
}

// IsTaskProgressToken reports whether token names a non-terminal progress signal ("blocked" or "needs_owner").
func IsTaskProgressToken(token string) bool {
	switch strings.ToLower(strings.TrimSpace(token)) {
	case "blocked", "needs_owner":
		return true
	default:
		return false
	}
}

// NewTodoTerminalEvent builds a TerminalEvent directly from raw Todo fields, picking the canonical
// terminal timestamp and summary consistently across live hooks and handPass recovery.
func NewTodoTerminalEvent(
	taskID, title, legacyInboxItem, doneReason, cancelledReason, startError string,
	cancelled bool,
	doneAt, cancelledAt *time.Time,
	updatedAt time.Time,
) TerminalEvent {
	at, summary := updatedAt, doneReason
	if cancelled {
		if strings.TrimSpace(cancelledReason) != "" {
			summary = cancelledReason
		}
		if cancelledAt != nil {
			at = *cancelledAt
		} else if doneAt != nil {
			at = *doneAt
		}
	} else {
		if doneAt != nil {
			at = *doneAt
		}
		if strings.TrimSpace(startError) != "" {
			summary = startError
		}
	}
	return NewTerminalEvent(taskID, title, summary, legacyInboxItem, at, cancelled, startError)
}

// Valid reports whether e identifies a valid terminal, progress, or recovery event.
func (e TerminalEvent) Valid() bool {
	if e.taskID == "" {
		return false
	}
	if e.progress {
		var zero inboxfollow.TaskProgressKind
		return e.progressKind != zero
	}
	return true
}

// IsProgress reports whether e is a non-terminal progress event rather than a terminal or recovery transition.
func (e TerminalEvent) IsProgress() bool { return e.progress }

// IsRecovery reports whether e is a non-terminal recovery transition out of blocked/needs_owner.
func (e TerminalEvent) IsRecovery() bool { return e.recovery }

func (e TerminalEvent) isNonTerminal() bool { return e.progress || e.recovery }

// ProgressKind returns the closed core TaskProgressKind for a progress event.
func (e TerminalEvent) ProgressKind() inboxfollow.TaskProgressKind { return e.progressKind }

// TransitionKey returns the edge-debounced transition fingerprint for a progress event.
func (e TerminalEvent) TransitionKey() string { return e.transitionKey }

// TaskID returns the transitioned task's identifier.
func (e TerminalEvent) TaskID() string { return e.taskID }

// LegacyInboxItem returns the task's legacy todos.inbox_item backlink, if any.
func (e TerminalEvent) LegacyInboxItem() string { return e.legacyInboxItem }

// EventAt returns the normalized UTC transition timestamp.
func (e TerminalEvent) EventAt() time.Time { return e.eventAt }

// EventKind returns the closed core TaskEventKind for this transition.
func (e TerminalEvent) EventKind() inboxfollow.TaskEventKind { return e.eventKind }

// IsDone reports whether the task transitioned to normal completion (not cancelled, failed_start, progress, or recovery).
func (e TerminalEvent) IsDone() bool { return !e.progress && !e.recovery && e.eventKind.IsDone() }

// WithPersonal returns a copy of e marked as originating from an ItemTypePersonal todo.
func (e TerminalEvent) WithPersonal(personal bool) TerminalEvent {
	e.personal = personal
	return e
}

// IsPersonal reports whether e originated from an ItemTypePersonal todo.
func (e TerminalEvent) IsPersonal() bool { return e.personal }

// ForItemType marks e with personal-task semantics and clears e to the zero (invalid)
// TerminalEvent when the task is not eligible for Inbox terminal reconciliation.
func (e TerminalEvent) ForItemType(itemType string, doneAt *time.Time, cancelled bool, startError string, isConcern, isAsk bool) TerminalEvent {
	if !TerminalReconcileEligible(itemType, doneAt, cancelled, startError, isConcern, isAsk) {
		return TerminalEvent{}
	}
	e.personal = itemType == db.ItemTypePersonal
	return e
}

// TerminalReconcileEligible reports whether a task's terminal state may trigger Inbox reconciliation.
// Concerns and ask-todos are always excluded; ItemTypePersonal todos only qualify on normal completion
// (never cancelled or failed_start) and only reconcile explicitly bound Inbox items.
func TerminalReconcileEligible(itemType string, doneAt *time.Time, cancelled bool, startError string, isConcern, isAsk bool) bool {
	if doneAt == nil || isConcern || isAsk {
		return false
	}
	if itemType == db.ItemTypePersonal {
		return !cancelled && strings.TrimSpace(startError) == ""
	}
	return true
}

// Sanitized returns prompt-safe metadata, chain copy key/detail, and idempotency dedup key for terminal events.
func (e TerminalEvent) Sanitized() inboxfollowadapt.Record {
	return inboxfollowadapt.SanitizeTaskTerminal(
		wire.TaskID(e.taskID),
		e.eventKind,
		instant.At(e.eventAt),
		e.title,
		e.summary,
	)
}

// SanitizedProgress returns prompt-safe metadata, chain copy key/detail, and idempotency dedup key for progress events.
func (e TerminalEvent) SanitizedProgress() inboxfollowadapt.Record {
	return inboxfollowadapt.SanitizeTaskProgress(
		wire.TaskID(e.taskID),
		e.progressKind,
		e.transitionKey,
		e.title,
		e.summary,
	)
}

// SanitizedRecovery returns prompt-safe metadata and chain copy key/detail for recovery events.
func (e TerminalEvent) SanitizedRecovery() inboxfollowadapt.Record {
	return inboxfollowadapt.SanitizeTaskRecovery(wire.TaskID(e.taskID), e.title)
}

const maxTerminalQueueDepth = 256

// TerminalQueue serializes asynchronous task-terminal re-evaluation workers with bounded depth,
// per-task coalescing, and clean shutdown draining without leaking goroutines or slice backing arrays.
type TerminalQueue struct {
	mu       sync.Mutex
	cond     *sync.Cond
	queue    []TerminalEvent
	drained  []TerminalEvent
	restored []TerminalEvent
	busy     bool
	closed   bool
}

func (q *TerminalQueue) condLocked() *sync.Cond {
	if q.cond == nil {
		q.cond = sync.NewCond(&q.mu)
	}
	return q.cond
}

// Enqueue schedules ev for serialized processing via run unless CloseAndWait has begun.
// Pending entries for the same task ID coalesce in place to the latest event; when full,
// the oldest entry is dropped (handPass reconciles any overflowed terminal transition).
func (q *TerminalQueue) Enqueue(ev TerminalEvent, run func(TerminalEvent)) {
	if !ev.Valid() || run == nil {
		return
	}
	q.mu.Lock()
	if q.closed {
		if len(q.drained) < maxTerminalQueueDepth {
			q.drained = append(q.drained, ev)
		}
		q.mu.Unlock()
		return
	}
	coalesced := false
	evNonTerminal := ev.isNonTerminal()
	if !evNonTerminal {
		// Terminal events strictly outrank and clear all pending entries (terminal, progress, and recovery)
		// for the same task so a stale non-terminal signal can never trail behind a terminal transition.
		dst := 0
		for _, cur := range q.queue {
			if cur.taskID == ev.taskID {
				if !coalesced {
					q.queue[dst] = ev
					dst++
					coalesced = true
				}
				continue
			}
			q.queue[dst] = cur
			dst++
		}
		clear(q.queue[dst:])
		q.queue = q.queue[:dst]
	} else {
		// Coalesce non-terminal events per (taskID, isRecovery) separately so a runtime recovery
		// cannot clobber an unconsumed supervision blocked/needs_owner signal (or vice versa),
		// while terminal events already queued for taskID strictly win.
		for i := range q.queue {
			if q.queue[i].taskID != ev.taskID {
				continue
			}
			if !q.queue[i].isNonTerminal() {
				coalesced = true
				break
			}
			if q.queue[i].recovery == ev.recovery {
				q.queue[i] = ev
				coalesced = true
				break
			}
		}
	}
	if !coalesced {
		if len(q.queue) >= maxTerminalQueueDepth {
			dropIdx := -1
			for i := range q.queue {
				if q.queue[i].isNonTerminal() {
					dropIdx = i
					break
				}
			}
			if dropIdx < 0 && evNonTerminal {
				// Queue is saturated with higher-priority terminal events; drop incoming non-terminal signal.
				q.mu.Unlock()
				return
			}
			if dropIdx < 0 {
				dropIdx = 0
			}
			copy(q.queue[dropIdx:], q.queue[dropIdx+1:])
			q.queue[len(q.queue)-1] = ev
		} else {
			q.queue = append(q.queue, ev)
		}
	}
	if q.busy {
		q.mu.Unlock()
		return
	}
	q.busy = true
	q.mu.Unlock()
	go func() {
		normalExit := false
		defer func() {
			if normalExit {
				return
			}
			q.mu.Lock()
			clear(q.queue)
			q.queue = nil
			q.busy = false
			q.condLocked().Broadcast()
			q.mu.Unlock()
		}()
		for {
			q.mu.Lock()
			if len(q.queue) == 0 || q.closed {
				clear(q.queue)
				q.queue = nil
				q.busy = false
				q.condLocked().Broadcast()
				normalExit = true
				q.mu.Unlock()
				return
			}
			next := q.queue[0]
			copy(q.queue, q.queue[1:])
			q.queue[len(q.queue)-1] = TerminalEvent{}
			q.queue = q.queue[:len(q.queue)-1]
			if len(q.queue) == 0 {
				q.queue = nil
			}
			q.mu.Unlock()
			run(next)
		}
	}()
}

// Wait blocks until all currently queued events finish processing without closing the queue.
func (q *TerminalQueue) Wait() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.busy || len(q.queue) > 0 {
		q.condLocked().Wait()
	}
}

// CloseAndWait prevents new dispatches, preserves pending backlog for handover snapshot, and waits for any active worker.
func (q *TerminalQueue) CloseAndWait() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	if len(q.queue) > 0 {
		q.drained = append(q.drained[:0], q.queue...)
	}
	clear(q.queue)
	q.queue = nil
	for q.busy {
		q.condLocked().Wait()
	}
}

type terminalEventWire struct {
	Task          string    `json:"task"`
	Title         string    `json:"title,omitempty"`
	Summary       string    `json:"summary,omitempty"`
	LegacyItem    string    `json:"legacy_item,omitempty"`
	EventAt       time.Time `json:"event_at"`
	EventTag      string    `json:"event_tag,omitempty"`
	Personal      bool      `json:"personal,omitempty"`
	Progress      bool      `json:"progress,omitempty"`
	Recovery      bool      `json:"recovery,omitempty"`
	ProgressTag   string    `json:"progress_tag,omitempty"`
	TransitionKey string    `json:"transition_key,omitempty"`
}

type terminalQueueSnapshotV1 struct {
	Events []terminalEventWire `json:"events,omitempty"`
}

// HandoverSnapshot encodes all queued, drained-on-close, and un-replayed restored Inbox task events.
func (q *TerminalQueue) HandoverSnapshot(_ context.Context) (int, []byte, error) {
	if q == nil {
		return 1, []byte("{}"), nil
	}
	q.mu.Lock()
	combined := make([]TerminalEvent, 0, len(q.restored)+len(q.drained)+len(q.queue))
	combined = append(combined, q.restored...)
	combined = append(combined, q.drained...)
	combined = append(combined, q.queue...)
	q.mu.Unlock()

	if len(combined) > maxTerminalQueueDepth {
		combined = combined[len(combined)-maxTerminalQueueDepth:]
	}
	snap := terminalQueueSnapshotV1{Events: make([]terminalEventWire, 0, len(combined))}
	for _, ev := range combined {
		if !ev.Valid() {
			continue
		}
		w := terminalEventWire{
			Task:          ev.taskID,
			Title:         ev.title,
			Summary:       ev.summary,
			LegacyItem:    ev.legacyInboxItem,
			EventAt:       ev.eventAt.UTC(),
			Personal:      ev.personal,
			Progress:      ev.progress,
			Recovery:      ev.recovery,
			TransitionKey: ev.transitionKey,
		}
		switch {
		case ev.progress:
			if ev.progressKind.IsBlocked() {
				w.ProgressTag = "blocked"
			} else if ev.progressKind.IsNeedsOwner() {
				w.ProgressTag = "needs_owner"
			}
		case !ev.recovery:
			switch {
			case ev.eventKind.IsCancelled():
				w.EventTag = "cancelled"
			case ev.eventKind.IsFailedStart():
				w.EventTag = "failed_start"
			default:
				w.EventTag = "done"
			}
		}
		snap.Events = append(snap.Events, w)
	}
	raw, err := json.Marshal(snap)
	return 1, raw, err
}

// HandoverRestore decodes Inbox task events into q's restored buffer without triggering side effects during Stage A.
func (q *TerminalQueue) HandoverRestore(_ context.Context, version int, payload []byte) error {
	if q == nil || len(payload) == 0 {
		return nil
	}
	if version != 1 {
		return fmt.Errorf("inbox_task_events: unsupported version %d", version)
	}
	var snap terminalQueueSnapshotV1
	if err := json.Unmarshal(payload, &snap); err != nil {
		return err
	}
	cut := time.Now().Add(-24 * time.Hour)
	events := make([]TerminalEvent, 0, len(snap.Events))
	for _, w := range snap.Events {
		if !w.EventAt.IsZero() && w.EventAt.Before(cut) {
			continue
		}
		var ev TerminalEvent
		switch {
		case w.Progress:
			var pk inboxfollow.TaskProgressKind
			switch w.ProgressTag {
			case "blocked":
				pk = inboxfollow.TaskProgressKindBlocked()
			case "needs_owner":
				pk = inboxfollow.TaskProgressKindNeedsOwner()
			default:
				continue
			}
			ev = NewProgressEvent(w.Task, w.Title, w.Summary, w.LegacyItem, w.TransitionKey, w.EventAt, pk)
		case w.Recovery:
			ev = NewRecoveryEvent(w.Task, w.Title, w.LegacyItem, w.EventAt)
		default:
			cancelled := w.EventTag == "cancelled"
			startErr := ""
			if w.EventTag == "failed_start" {
				startErr = w.Summary
				if startErr == "" {
					startErr = "failed_start"
				}
			}
			ev = NewTerminalEvent(w.Task, w.Title, w.Summary, w.LegacyItem, w.EventAt, cancelled, startErr)
		}
		ev = ev.WithPersonal(w.Personal)
		if ev.Valid() {
			events = append(events, ev)
		}
	}
	if len(events) > maxTerminalQueueDepth {
		events = events[len(events)-maxTerminalQueueDepth:]
	}
	q.mu.Lock()
	q.restored = events
	q.mu.Unlock()
	return nil
}

// ReplayRestored drains any restored handover events and passes each to dispatch.
func (q *TerminalQueue) ReplayRestored(dispatch func(TerminalEvent)) {
	if q == nil || dispatch == nil {
		return
	}
	q.mu.Lock()
	if len(q.restored) == 0 || q.closed {
		q.mu.Unlock()
		return
	}
	events := q.restored
	q.restored = nil
	q.mu.Unlock()
	for _, ev := range events {
		dispatch(ev)
	}
}

// CollectConfirmedTerminalTargets resolves deduplicated, sorted Inbox item IDs confirmed for taskID:
// authoritative confirmed task_links + unsuppressed legacy backlink + extra in-memory candidates that pass
// InboxLinkAllowsAutomation (strictly excluding suggested and rejected links).
func CollectConfirmedTerminalTargets(
	ctx context.Context,
	store platform.Store,
	taskID, legacyBacklinkItemID string,
	extraItemIDs []string,
) ([]string, error) {
	ids, err := ConfirmedInboxItemsForTask(ctx, store, taskID, legacyBacklinkItemID)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(ids)+len(extraItemIDs))
	for _, id := range ids {
		seen[id] = true
	}
	for _, raw := range extraItemIDs {
		id := strings.TrimSpace(raw)
		if id == "" || seen[id] {
			continue
		}
		if InboxLinkAllowsAutomation(ctx, store, taskID, id, "") {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// UnresolvedOtherTasksForItems computes the set of candidate Inbox items that still have another
// unresolved confirmed task besides excludeTaskID across both task_links and unsuppressed legacy backlinks.
func UnresolvedOtherTasksForItems(
	ctx context.Context,
	store platform.Store,
	reader func(context.Context, []string) ([]db.InboxTodoLink, error),
	candidateIDs []string,
	excludeTaskID string,
	unresolved func(taskID string) bool,
	legacyBacklinks map[string][]string,
) (map[string]bool, error) {
	otherOpen, err := OtherOpenConfirmedTasksByInboxItem(ctx, reader, candidateIDs, excludeTaskID, unresolved)
	if err != nil {
		return nil, err
	}
	if otherOpen == nil {
		otherOpen = map[string]bool{}
	}
	for _, itemID := range candidateIDs {
		if otherOpen[itemID] {
			continue
		}
		for _, otherTaskID := range legacyBacklinks[itemID] {
			if otherTaskID == "" || otherTaskID == excludeTaskID || !unresolved(otherTaskID) {
				continue
			}
			if InboxTaskLinkConfirmedForFollow(ctx, store, otherTaskID, itemID, true) {
				otherOpen[itemID] = true
				break
			}
		}
	}
	return otherOpen, nil
}

// MergeTaskCandidateMap merges extra task->items pairs into dst while enforcing InboxLinkAllowsAutomation.
func MergeTaskCandidateMap(
	ctx context.Context,
	store platform.Store,
	dst map[string][]string,
	taskID, itemID string,
) {
	taskID, itemID = strings.TrimSpace(taskID), strings.TrimSpace(itemID)
	if taskID == "" || itemID == "" {
		return
	}
	if slices.Contains(dst[taskID], itemID) {
		return
	}
	if InboxLinkAllowsAutomation(ctx, store, taskID, itemID, "") {
		dst[taskID] = append(dst[taskID], itemID)
	}
}

// ReconcileTaskTerminal resolves confirmed Inbox targets and unresolved sibling tasks for one terminal task,
// then passes the sanitized metadata and target sets to apply.
func ReconcileTaskTerminal(
	ctx context.Context,
	store platform.Store,
	reader func(context.Context, []string) ([]db.InboxTodoLink, error),
	logf func(string, ...any),
	ev TerminalEvent,
	extraItemIDs []string,
	unresolved func(taskID string) bool,
	legacyBacklinks map[string][]string,
	apply func(ev TerminalEvent, sanitized inboxfollowadapt.Record, candidateIDs []string, otherOpen map[string]bool),
) {
	if !ev.Valid() || ev.isNonTerminal() || apply == nil || (ev.IsPersonal() && !ev.IsDone()) {
		return
	}
	legacyBacklink := ev.LegacyInboxItem()
	if ev.IsPersonal() {
		legacyBacklink = ""
	}
	ids, err := CollectConfirmedTerminalTargets(ctx, store, ev.TaskID(), legacyBacklink, extraItemIDs)
	if err != nil {
		if logf != nil {
			logf("inbox: resolve confirmed items for terminal task %s: %v", ev.TaskID(), err)
		}
		return
	}
	if len(ids) == 0 {
		return
	}
	otherOpen, err := UnresolvedOtherTasksForItems(ctx, store, reader, ids, ev.TaskID(), unresolved, legacyBacklinks)
	if err != nil {
		if logf != nil {
			logf("inbox: check other open tasks for %s: %v", ev.TaskID(), err)
		}
		return
	}
	apply(ev, ev.Sanitized(), ids, otherOpen)
}

// ReconcileTaskProgress resolves confirmed Inbox targets for one open task progress event
// (strictly excluding suggested and rejected links) and passes sanitized metadata to apply.
func ReconcileTaskProgress(
	ctx context.Context,
	store platform.Store,
	logf func(string, ...any),
	ev TerminalEvent,
	extraItemIDs []string,
	apply func(ev TerminalEvent, sanitized inboxfollowadapt.Record, candidateIDs []string),
) {
	if !ev.Valid() || !ev.IsProgress() || apply == nil {
		return
	}
	ids, err := CollectConfirmedTerminalTargets(ctx, store, ev.TaskID(), ev.LegacyInboxItem(), extraItemIDs)
	if err != nil {
		if logf != nil {
			logf("inbox: resolve confirmed items for task progress %s: %v", ev.TaskID(), err)
		}
		return
	}
	if len(ids) == 0 {
		return
	}
	apply(ev, ev.SanitizedProgress(), ids)
}

// RecoveryCandidate identifies one in-memory follow_up_ask Inbox item targeting a task along with whether
// a legacy task backlink/pointer confirms it when no governed task_links row exists.
// Fields remain unexported so application packages do not declare exported data records.
type RecoveryCandidate struct {
	itemID          string
	legacyConfirmed bool
}

// NewRecoveryCandidate builds a RecoveryCandidate for task-recovery link confirmation checks.
func NewRecoveryCandidate(itemID string, legacyConfirmed bool) RecoveryCandidate {
	return RecoveryCandidate{itemID: strings.TrimSpace(itemID), legacyConfirmed: legacyConfirmed}
}

func confirmedRecoveryCandidateIDs(ctx context.Context, store platform.Store, taskID, legacyInboxItem string, candidates []RecoveryCandidate) []string {
	var out []string
	seen := make(map[string]bool, len(candidates))
	legacyInboxItem = strings.TrimSpace(legacyInboxItem)
	for _, c := range candidates {
		if c.itemID == "" || seen[c.itemID] {
			continue
		}
		seen[c.itemID] = true
		legacy := c.legacyConfirmed || (legacyInboxItem != "" && c.itemID == legacyInboxItem)
		if InboxTaskLinkConfirmedForFollow(ctx, store, taskID, c.itemID, legacy) {
			out = append(out, c.itemID)
		}
	}
	slices.Sort(out)
	return out
}

// ReconcileTaskRecovery filters candidate follow_up_ask items through confirmed task-link governance
// and invokes apply with sanitized recovery metadata for one real-time task recovery transition.
func ReconcileTaskRecovery(
	ctx context.Context,
	store platform.Store,
	ev TerminalEvent,
	healthy bool,
	candidates []RecoveryCandidate,
	apply func(ev TerminalEvent, sanitized inboxfollowadapt.Record, candidateIDs []string),
) {
	if !ev.Valid() || !ev.IsRecovery() || !healthy || len(candidates) == 0 || apply == nil {
		return
	}
	ids := confirmedRecoveryCandidateIDs(ctx, store, ev.TaskID(), ev.LegacyInboxItem(), candidates)
	if len(ids) == 0 {
		return
	}
	apply(ev, ev.SanitizedRecovery(), ids)
}

// ReconcileFollowUpAskTasks runs periodic catch-up recovery over tasks targeted by in-memory follow_up_ask items.
// Tasks that are unhealthy, idle/stalled, or have no durable progress timestamp are skipped before any link store read.
func ReconcileFollowUpAskTasks(
	ctx context.Context,
	store platform.Store,
	byTask map[string][]RecoveryCandidate,
	now time.Time,
	loadTask func(taskID string) (title, legacyInboxItem string, snap TaskRecoverySnapshot, ok bool),
	apply func(taskID string, sanitized inboxfollowadapt.Record, candidateIDs []string, activelyAdvancing bool, progressAt time.Time),
) {
	if len(byTask) == 0 || loadTask == nil || apply == nil {
		return
	}
	for _, taskID := range slices.Sorted(maps.Keys(byTask)) {
		title, legacyInboxItem, snap, ok := loadTask(taskID)
		if !ok {
			continue
		}
		healthy, activelyAdvancing, progressAt := EvaluateTaskFollowRecovery(snap, now)
		if !healthy || !activelyAdvancing || progressAt.IsZero() {
			continue
		}
		ids := confirmedRecoveryCandidateIDs(ctx, store, taskID, legacyInboxItem, byTask[taskID])
		if len(ids) == 0 {
			continue
		}
		apply(taskID, inboxfollowadapt.SanitizeTaskRecovery(wire.TaskID(taskID), title), ids, activelyAdvancing, progressAt)
	}
}

// DecideItemProgress evaluates inboxfollowadapt.TaskProgressCheck for one Inbox item against a task progress event.
func DecideItemProgress(
	ev TerminalEvent,
	open, visExcluded, external, handlingWaiting, hasSuggestion, inFlight, canReply bool,
	hasFollow bool,
	targetKind wire.InboxFollowTargetKind,
	followTaskID wire.TaskID,
	followNext string,
	followChecks int,
	hasSession, twinReady, twinPending bool,
	lastKey string,
	wakeAt *time.Time,
	now time.Time,
	hasDeferred bool,
) (wake, surfaceDue, surfaceAsk, chainOnly bool) {
	var chk inboxfollowadapt.TaskProgressCheck
	chk.Event(ev.ProgressKind(), wire.TaskID(ev.TaskID()), ev.TransitionKey())
	chk.Item(open, visExcluded, external, handlingWaiting, hasSuggestion, inFlight, canReply)
	if hasFollow {
		chk.Follow(targetKind, followTaskID, followNext, followChecks)
	}
	chk.Twin(hasSession, twinReady, twinPending)
	chk.Dedup(lastKey)
	chk.Cooldown(InstantFromPtr(wakeAt), instant.At(now), hasDeferred)
	dec := chk.Decide()
	return dec.IsWakeTwinOnce(), dec.IsSurfaceOwnerDue(), dec.IsSurfaceFollowUpAsk(), dec.IsRecordChainOnly()
}

// ShouldSelfHealItem evaluates the 7-guard recovery matrix for one Inbox item linked to taskID.
func ShouldSelfHealItem(
	taskID string,
	open, visExcluded, external bool,
	tier string,
	pendingSuggestion, handlingDone, inFlight, hasUnread bool,
	handlingSince *time.Time,
	targetKind wire.InboxFollowTargetKind,
	followTaskID wire.TaskID,
	followChecks int,
	hasCheckAt, realtimeEdge, activelyAdvancing bool,
	progressAt time.Time,
) bool {
	var chk inboxfollowadapt.TaskRecoveryCheck
	chk.Task(wire.TaskID(taskID), true, true)
	chk.Item(open, visExcluded, external, tier, pendingSuggestion, handlingDone, inFlight, hasUnread, InstantFromPtr(handlingSince))
	chk.Follow(targetKind, followTaskID, followChecks, hasCheckAt)
	if realtimeEdge {
		chk.RealtimeRecovery(instant.At(progressAt))
	} else {
		chk.PeriodicProgress(activelyAdvancing, instant.At(progressAt))
	}
	return chk.Decide().IsSelfHealToWaiting()
}

// FindTaskEventMark locates the first task-event mark matching pred.
func FindTaskEventMark[M any](marks []M, match func(M) bool) (M, bool) {
	for _, m := range marks {
		if match(m) {
			return m, true
		}
	}
	var zero M
	return zero, false
}

// InstantFromPtr converts an optional *time.Time into an instant.Instant (zero when nil or zero).
func InstantFromPtr(at *time.Time) instant.Instant {
	var zero instant.Instant
	if at == nil {
		return zero
	}
	return instant.At(*at)
}

// MergeTaskEventMark combines a new key and/or wake timestamp with a prior mark so key updates
// preserve any prior WakeAt and wake stamps preserve any prior dedup Key.
func MergeTaskEventMark(prevKey string, prevWake *time.Time, key string, wakeAt *time.Time) (string, *time.Time) {
	if key == "" && wakeAt != nil {
		key = prevKey
	}
	if wakeAt == nil && prevWake != nil {
		t := *prevWake
		wakeAt = &t
	}
	return key, wakeAt
}

// UpsertTaskEventMark replaces any existing mark matching pred, builds the updated mark from the prior value
// (or nil when absent), appends it at the tail, and enforces maxMarks FIFO retention.
func UpsertTaskEventMark[M any](marks []M, maxMarks int, match func(M) bool, build func(prev *M) M) []M {
	var prev *M
	kept := make([]M, 0, len(marks)+1)
	for _, m := range marks {
		if match(m) {
			if prev == nil {
				cp := m
				prev = &cp
			}
			continue
		}
		kept = append(kept, m)
	}
	kept = append(kept, build(prev))
	if maxMarks > 0 && len(kept) > maxMarks {
		kept = append([]M(nil), kept[len(kept)-maxMarks:]...)
	}
	return kept
}

// DeleteTaskEventMark removes marks matching pred and returns nil when empty.
func DeleteTaskEventMark[M any](marks []M, match func(M) bool) []M {
	marks = slices.DeleteFunc(marks, match)
	if len(marks) == 0 {
		return nil
	}
	return marks
}

// QueueDeferredTaskEventNote coalesces an incoming deferred task-event note in place against an existing
// deferred note for the same task, rejecting progress overwrites of an already-deferred terminal note.
func QueueDeferredTaskEventNote[N any](
	pending []N,
	incoming N,
	isSameDeferredTask func(N) bool,
	incomingProgress bool,
	existingIsProgress func(N) bool,
	markDeferred func(N) N,
) (next []N, coalesced, rejected bool) {
	for i := range pending {
		cur := pending[i]
		if !isSameDeferredTask(cur) {
			continue
		}
		if incomingProgress && !existingIsProgress(cur) {
			return pending, false, true
		}
		pending[i] = markDeferred(incoming)
		return pending, true, false
	}
	return pending, false, false
}

// DropDeferredTaskProgressNotes removes deferred progress notes matching isDeferredProgress and reports
// whether any deferred note remains in pending.
func DropDeferredTaskProgressNotes[N any](pending []N, isDeferredProgress, isAnyDeferred func(N) bool) ([]N, bool) {
	if len(pending) == 0 {
		return pending, false
	}
	pending = slices.DeleteFunc(pending, isDeferredProgress)
	if len(pending) == 0 {
		return nil, false
	}
	return pending, slices.ContainsFunc(pending, isAnyDeferred)
}

// CollectMapped maps items into a result slice, keeping only entries where fn returns ok=true.
func CollectMapped[T, R any](items []T, fn func(T) (R, bool)) []R {
	var out []R
	for _, item := range items {
		if v, ok := fn(item); ok {
			out = append(out, v)
		}
	}
	return out
}

// CollectMapValues maps key/value entries of m into a result slice, keeping only entries where fn returns ok=true.
func CollectMapValues[K comparable, V, R any](m map[K]V, fn func(K, V) (R, bool)) []R {
	var out []R
	for k, v := range m {
		if r, ok := fn(k, v); ok {
			out = append(out, r)
		}
	}
	return out
}

// IndexUnresolvedTasks builds the unresolved task predicate and legacy backlinks map for sibling-task checks.
func IndexUnresolvedTasks[T any](items []T, excludeTaskID string, inspect func(T) (id, inboxItem string, unresolved bool)) (func(string) bool, map[string][]string) {
	unresolved, legacy := map[string]bool{}, map[string][]string{}
	for _, item := range items {
		id, inboxItem, ok := inspect(item)
		if !ok || id == excludeTaskID {
			continue
		}
		unresolved[id] = true
		if inboxItem != "" {
			legacy[inboxItem] = append(legacy[inboxItem], id)
		}
	}
	return func(id string) bool { return unresolved[id] }, legacy
}

// ReconcileAllTerminalTasks resolves confirmed links from openIDs and extraPairs pointing to tasks in
// terminalEvents and settles each terminal task in deterministic task-ID order.
func ReconcileAllTerminalTasks(
	ctx context.Context,
	store platform.Store,
	reader func(context.Context, []string) ([]db.InboxTodoLink, error),
	logf func(string, ...any),
	openIDs []string,
	extraPairs [][2]string,
	terminalEvents map[string]TerminalEvent,
	unresolved func(excludeTaskID string) (func(string) bool, map[string][]string),
	apply func(ev TerminalEvent, sanitized inboxfollowadapt.Record, candidateIDs []string, otherOpen map[string]bool),
) {
	if len(terminalEvents) == 0 || (len(openIDs) == 0 && len(extraPairs) == 0) {
		return
	}
	byTask, err := confirmedTasksByInboxItems(ctx, reader, openIDs,
		func(id string) bool {
			ev, ok := terminalEvents[id]
			return ok && (!ev.IsPersonal() || ev.IsDone())
		},
		func(id string) bool { return !terminalEvents[id].IsPersonal() },
	)
	if err != nil {
		if logf != nil {
			logf("inbox: read confirmed links for terminal tasks: %v", err)
		}
		return
	}
	if byTask == nil {
		byTask = map[string][]string{}
	}
	for _, pair := range extraPairs {
		if ev, ok := terminalEvents[pair[0]]; ok && (!ev.IsPersonal() || ev.IsDone()) {
			MergeTaskCandidateMap(ctx, store, byTask, pair[0], pair[1])
		}
	}
	for _, taskID := range slices.Sorted(maps.Keys(byTask)) {
		ev := terminalEvents[taskID]
		if ev.IsPersonal() && !ev.IsDone() {
			continue
		}
		ids := byTask[taskID]
		slices.Sort(ids)
		unresFn, backlinks := unresolved(taskID)
		otherOpen, err := UnresolvedOtherTasksForItems(ctx, store, reader, ids, taskID, unresFn, backlinks)
		if err != nil {
			if logf != nil {
				logf("inbox: check other open tasks for %s: %v", taskID, err)
			}
			continue
		}
		apply(ev, ev.Sanitized(), ids, otherOpen)
	}
}
