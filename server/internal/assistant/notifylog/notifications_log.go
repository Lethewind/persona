package notifylog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Durable log of notify_user and scheduled-task push records persisted in manager Postgres settings
// (`assistant.notifications`). Bounded by count and age so clients can display a unified timeline
// even when push grading is off or a scheduled task's conversation is not listed in sidebar Recent.

const (
	notificationsKey         = "assistant.notifications"
	maxNotificationRecords   = 200
	defaultNotificationLimit = 100
	maxNotificationAge       = 30 * 24 * time.Hour
	// MaxTitleRunes and MaxBodyRunes bound a record's title and body (and what the root writes into them).
	MaxTitleRunes         = 160
	MaxBodyRunes          = 600
	runNotificationPrefix = "run:"
	// runNotificationJitter allows for doneDelay/jitter after the watch or its settlement.
	runNotificationJitter = 5 * time.Minute
	// pendingDeliveryFailureMaxAge bounds how long an early push.delivery_failed event waits in memory for its
	// corresponding Record call before being swept.
	pendingDeliveryFailureMaxAge = 10 * time.Minute
	pendingOutboxResultMaxAge    = 10 * time.Minute
)

var errNotificationsUnavailable = errors.New("assistant notifications unavailable")

type pendingDeliveryFailure struct {
	pushID  assistantwire.PushID
	outcome assistantwire.PushDeliveryOutcome
	reason  string
	level   string
	title   string
	body    string
	at      time.Time
}

type pendingOutboxResult struct {
	result assistantwire.NotifyResult
	at     time.Time
}

type persistedNotifications struct {
	Items     []assistantwire.NotificationRecord `json:"items"`
	AckedRuns map[string]time.Time               `json:"acked_runs,omitempty"`
	// ReopenedRuns are scheduled runs the owner put back to unhandled: a run that needed nothing starts handled.
	ReopenedRuns map[string]time.Time `json:"reopened_runs,omitempty"`
	// MainBackgroundSeenAt, MainBackgroundSeenBySession, and RoutinesSeenAt are monotonic cross-device seen watermarks.
	MainBackgroundSeenAt        time.Time                       `json:"main_background_seen_at,omitzero"`
	MainBackgroundSeenBySession map[wireids.SessionID]time.Time `json:"main_background_seen_by_session,omitempty"`
	RoutinesSeenAt              time.Time                       `json:"routines_seen_at,omitzero"`
}

// notificationView is an immutable copy of the log's records and committed seen watermarks: never changed once published.
type notificationView struct {
	items          []assistantwire.NotificationRecord
	backgroundSeen assistantwire.BackgroundSeen
}

// publishViewLocked makes the log's items and committed seen watermarks visible to lock-free readers. mu is held.
func (c *Component) publishViewLocked() {
	c.view.Store(&notificationView{items: slices.Clone(c.items), backgroundSeen: c.publishedBackgroundSeen.Clone()})
}

// View is the log's records as of its last change, for readers that must not wait on its lock while a Postgres
// write holds it (the root's notified_snapshot.go). ok is false until the log has been read once.
func (c *Component) View() (items []assistantwire.NotificationRecord, ok bool) {
	if v := c.view.Load(); v != nil {
		return v.items, true
	}
	return nil, false
}

// Warm ensures the log has been read into memory at least once, deduplicating concurrent warm reads in the
// background. It waits until the read finishes or ctx expires (a caller timeout lets the shared background load
// finish off the caller's path) and returns the published view if available.
func (c *Component) Warm(ctx context.Context) ([]assistantwire.NotificationRecord, bool) {
	if v, ok := c.View(); ok {
		return v, true
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if done := c.startWarm(ctx); done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return c.View()
}

func (c *Component) startWarm(ctx context.Context) <-chan struct{} {
	c.warmMu.Lock()
	defer c.warmMu.Unlock()
	if c.view.Load() != nil {
		return nil
	}
	if ch := c.warmCh; ch != nil {
		return ch
	}
	ch := make(chan struct{})
	c.warmCh = ch
	baseCtx := context.WithoutCancel(ctx)
	go func() {
		loadCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		c.mu.Lock()
		err := c.loadLocked(loadCtx)
		c.mu.Unlock()
		if err != nil {
			c.host.Logf("assistant: read notifications for the snapshot: %v", err)
		}
		c.warmMu.Lock()
		if c.warmCh == ch {
			c.warmCh = nil
		}
		c.warmMu.Unlock()
		close(ch)
	}()
	return ch
}

// ClaimOnce atomically reserves a deterministic external-receipt ID. Existing durable records and claims suppress
// repeated completion observations; a failed log read fails closed rather than risking a duplicate interruption.
func (c *Component) ClaimOnce(ctx context.Context, id string) bool {
	if id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(ctx); err != nil {
		c.host.Logf("assistant: load notifications for receipt claim: %v", err)
		return false
	}
	if slices.ContainsFunc(c.items, func(rec assistantwire.NotificationRecord) bool { return string(rec.ID) == id }) || c.claims[id] {
		return false
	}
	if c.claims == nil {
		c.claims = make(map[string]bool)
	}
	c.claims[id] = true
	return true
}

// ClaimP0Fallback atomically checks whether notification id is eligible for a one-shot P0 fallback and reserves its
// idempotency key in followups without holding the book lock across any subsequent channel I/O.
func (c *Component) ClaimP0Fallback(
	ctx context.Context,
	id assistantwire.NotificationID,
	followups *FollowupBook,
	now time.Time,
) (rec assistantwire.NotificationRecord, key string, ok bool, err error) {
	if id == "" {
		return assistantwire.NotificationRecord{}, "", false, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(ctx); err != nil {
		c.host.Logf("assistant: load notifications for delivery follow-up: %v", err)
		return assistantwire.NotificationRecord{}, "", false, err
	}
	idx := slices.IndexFunc(c.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id })
	if idx < 0 {
		return assistantwire.NotificationRecord{}, "", false, nil
	}
	item := c.items[idx]
	if item.DeliveryFailed && item.PushLevel == assistantwire.LevelP0 && item.FallbackStatus == "" {
		fbKey := P0FallbackKey(item.ID, item.PushID)
		if followups != nil && followups.ClaimP0Fallback(fbKey, now) {
			return item, fbKey, true, nil
		}
	}
	return assistantwire.NotificationRecord{}, "", false, nil
}

// RecordFallbackOutcome records a P0 fallback attempt's channel, status and reason on notification id, persists the
// book, and broadcasts NotificationsChanged after releasing the book lock.
func (c *Component) RecordFallbackOutcome(
	ctx context.Context,
	id assistantwire.NotificationID,
	ch string,
	status assistantwire.PushFallbackStatus,
	reason string,
	now time.Time,
) {
	if id == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	c.mu.Lock()
	if err := c.loadLocked(ctx); err == nil {
		if i := slices.IndexFunc(c.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id }); i >= 0 {
			c.items[i].FallbackChannel = ch
			c.items[i].FallbackStatus = status
			c.items[i].FallbackReason = reason
			if err := c.saveLocked(ctx, now); err != nil {
				c.host.Logf("assistant: save notifications after P0 Feishu fallback: %v", err)
			}
		}
	}
	c.mu.Unlock()
	c.host.NotificationsChanged(ctx)
}

// ClaimDeliveryFollowup atomically marks notification id's originating-conversation follow-up as sent if eligible,
// persists the mark, broadcasts NotificationsChanged after releasing the book lock, and returns the record snapshot.
func (c *Component) ClaimDeliveryFollowup(
	ctx context.Context,
	id assistantwire.NotificationID,
	now time.Time,
) (assistantwire.NotificationRecord, bool) {
	if id == "" {
		return assistantwire.NotificationRecord{}, false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var (
		wakeRec    assistantwire.NotificationRecord
		doFollowup bool
	)
	c.mu.Lock()
	if err := c.loadLocked(ctx); err != nil {
		c.mu.Unlock()
		return assistantwire.NotificationRecord{}, false
	}
	if idx := slices.IndexFunc(c.items, func(x assistantwire.NotificationRecord) bool { return x.ID == id }); idx >= 0 {
		r := &c.items[idx]
		eligible := r.DeliveryFailed &&
			r.Kind == assistantwire.NotificationKindNotifyUser &&
			r.SessionID != "" &&
			!r.DeliveryFollowupSent &&
			!r.DeliverySuppressWake &&
			r.FallbackStatus != assistantwire.PushFallbackSent
		if eligible {
			r.DeliveryFollowupSent = true
			wakeRec = *r
			doFollowup = true
			if err := c.saveLocked(ctx, now); err != nil {
				c.host.Logf("assistant: save notifications before delivery follow-up: %v", err)
			}
		}
	}
	c.mu.Unlock()
	if !doFollowup {
		return assistantwire.NotificationRecord{}, false
	}
	c.host.NotificationsChanged(ctx)
	return wakeRec, true
}

// Routes serves the log to the apps: the list, a record's handled state, and monotonic detached-surface seen watermarks.
func (c *Component) Routes() { c.RoutesOn(c.host) }

// RoutesOn registers the notification routes through r. Production supplies the kernel-backed route port; component
// tests keep using their Host.
func (c *Component) RoutesOn(r platform.Routes) {
	r.Handle(assistantwire.CardMetadataRoute, c.cardMetadata)
	r.Handle("GET /api/v1/assistant/notifications", c.listNotifications)
	r.Handle("POST /api/v1/assistant/notifications/{id}/ack", c.ackNotification)
	r.Handle(assistantwire.RouteAssistantNotificationsSeen, c.markBackgroundSeen)
}

func normalizeNotificationAck(ack assistantwire.NotificationAck) assistantwire.NotificationAck {
	if ack.State != "" {
		return ack
	}
	if !ack.At.IsZero() {
		return assistantwire.HandledNotificationAck(ack.At)
	}
	return assistantwire.UnhandledNotificationAck()
}

// loadLocked reads persisted notifications from Postgres once per process (retrying after a failed read). mu is held.
func (c *Component) loadLocked(ctx context.Context) error {
	if c.loaded {
		return nil
	}
	if c.host.Store() == nil {
		c.loaded = true
		c.publishViewLocked()
		return nil
	}
	var saved persistedNotifications
	found, err := c.host.Store().Setting(ctx, notificationsKey, &saved)
	if err != nil {
		return err
	}
	if found {
		for i := range saved.Items {
			saved.Items[i].Ack = normalizeNotificationAck(saved.Items[i].Ack)
		}
		c.items = saved.Items
		if len(saved.AckedRuns) > 0 {
			c.ackedRuns = saved.AckedRuns
		}
		if len(saved.ReopenedRuns) > 0 {
			c.reopenedRuns = saved.ReopenedRuns
		}
		bySession := make(map[wireids.SessionID]time.Time, len(saved.MainBackgroundSeenBySession))
		for sid, at := range saved.MainBackgroundSeenBySession {
			if sid != "" && !at.IsZero() {
				bySession[sid] = at.UTC()
			}
		}
		if len(bySession) == 0 {
			bySession = nil
		}
		c.backgroundSeen = assistantwire.BackgroundSeen{
			MainSeenAt:        saved.MainBackgroundSeenAt.UTC(),
			MainSeenBySession: bySession,
			RoutinesSeenAt:    saved.RoutinesSeenAt.UTC(),
		}
		c.publishedBackgroundSeen = c.backgroundSeen.Clone()
	}
	c.loaded = true
	c.publishViewLocked()
	return nil
}

// saveLocked prunes stale entries and persists the bounded notification book. mu is held.
// Refuses to write while unloaded so a failed initial read can never overwrite persisted history.
// Only committed backgroundSeen watermarks are published to lock-free readers so a failed write can never leak
// a provisional watermark into a monotonic client cache.
func (c *Component) saveLocked(ctx context.Context, now time.Time) error {
	if !c.loaded {
		return errNotificationsUnavailable
	}
	cutoff := now.Add(-maxNotificationAge)
	c.items = slices.DeleteFunc(c.items, func(it assistantwire.NotificationRecord) bool {
		return !it.At.IsZero() && it.At.Before(cutoff)
	})
	if len(c.items) > maxNotificationRecords {
		c.items = append([]assistantwire.NotificationRecord(nil), c.items[len(c.items)-maxNotificationRecords:]...)
	}
	for id, at := range c.ackedRuns {
		if at.Before(cutoff) {
			delete(c.ackedRuns, id)
		}
	}
	for id, at := range c.reopenedRuns {
		if at.Before(cutoff) {
			delete(c.reopenedRuns, id)
		}
	}
	c.publishViewLocked() // publish updated items with prior committed watermarks; slow Postgres must not block item readers
	if c.host.Store() != nil {
		if err := c.host.Store().PutSetting(ctx, notificationsKey, persistedNotifications{
			Items:                       c.items,
			AckedRuns:                   c.ackedRuns,
			ReopenedRuns:                c.reopenedRuns,
			MainBackgroundSeenAt:        c.backgroundSeen.MainSeenAt,
			MainBackgroundSeenBySession: c.backgroundSeen.MainSeenBySession,
			RoutinesSeenAt:              c.backgroundSeen.RoutinesSeenAt,
		}); err != nil {
			return err
		}
	}
	c.publishedBackgroundSeen = c.backgroundSeen.Clone()
	c.outboxDirty = false
	c.publishViewLocked()
	return nil
}

// BackgroundSeen returns the committed monotonic read watermarks for detached background surfaces, or nil if unset.
// Reads lock-free from the published snapshot once the notification log has loaded.
func (c *Component) BackgroundSeen(ctx context.Context) *assistantwire.BackgroundSeen {
	if v := c.view.Load(); v != nil {
		if v.backgroundSeen.Empty() {
			return nil
		}
		snap := v.backgroundSeen.Clone()
		return &snap
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(ctx); err != nil {
		return nil
	}
	if c.publishedBackgroundSeen.Empty() {
		return nil
	}
	snap := c.publishedBackgroundSeen.Clone()
	return &snap
}

// scheduledTaskForSession returns the scheduled task (id, title) whose own conversation is session, if any.
func (c *Component) scheduledTaskForSession(ctx context.Context, machine, session string) (id, title string, ok bool) {
	if session == "" {
		return "", "", false
	}
	sc, err := c.host.LockedSchedule(ctx)
	if err != nil {
		return "", "", false
	}
	defer sc.Mu.Unlock()
	l := c.host.Lang(ctx)
	for _, t := range sc.Tasks {
		if t.RunSessionID == session && (machine == "" || t.RunMachineID == "" || t.RunMachineID == machine) {
			return t.ID, t.LabelIn(l), true
		}
	}
	return "", "", false
}

// RunEligible says run is a scheduled run that really ran: not skipped by the owner or its condition, nor an end mark.
func RunEligible(run schedule.ScheduleRun) bool {
	return run.ID != "" && !run.OwnerSkipped && !run.ConditionSkipped && !run.Ended && run.Status != schedule.RunSkipped
}

// RunMatchesSession says run ran in conversation session on machine ("" matches any machine).
func RunMatchesSession(run schedule.ScheduleRun, machine, session string) bool {
	if session == "" || run.SessionID != session {
		return false
	}
	return machine == "" || run.MachineID == "" || run.MachineID == machine
}

func runNotificationDedupAfter(run schedule.ScheduleRun) time.Duration {
	return max(schedule.RunWatchTimeout, min(run.WatchExtendedUntil.Sub(run.At), schedule.RoundTTL)) + runNotificationJitter
}

// RunForSession returns the latest executed ScheduleRun in (machine, session) that
// owns a turn starting at turnStart (when known) and finishing or notifying at at.
func (c *Component) RunForSession(ctx context.Context, machine, session string, turnStart, at time.Time) (schedule.ScheduleRun, bool) {
	if session == "" {
		return schedule.ScheduleRun{}, false
	}
	sc, err := c.host.LockedSchedule(ctx)
	if err != nil {
		return schedule.ScheduleRun{}, false
	}
	defer sc.Mu.Unlock()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	ref := at
	if !turnStart.IsZero() {
		ref = turnStart
	}
	var best schedule.ScheduleRun
	found := false
	for _, run := range sc.Runs {
		if !RunEligible(run) || run.At.IsZero() || !RunMatchesSession(run, machine, session) {
			continue
		}
		if run.At.After(ref.Add(reportLead)) {
			continue
		}
		matched := false
		if !turnStart.IsZero() && turnStart.Sub(run.At) <= reportSlack {
			matched = true
		} else if delta := at.Sub(run.At); delta >= -reportLead && delta <= runNotificationDedupAfter(run) {
			matched = true
		}
		if !matched {
			continue
		}
		if !found || run.At.After(best.At) {
			best = run
			found = true
		}
	}
	return best, found
}

// notificationConversationTitle is how a notification names its conversation: the main conversation by that name, any
// other by its own title, and "" while it has none (the node then lists the directory's name, "assistant", which is no
// name for the owner). conversationName is the same rule for the model.
func notificationConversationTitle(c proto.Session, main string, l i18n.Lang) string {
	if main != "" && c.SessionID == main {
		return i18n.T(l, "assistant-feishu_cards.main_chat")
	}
	if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
		return t
	}
	return ""
}

// startingAck is a new record's state. A scheduled task's record starts handled unless it needs the owner: its run
// failed, nobody was told (the push failed), or the turn asks something, was cut off or is blocked (needsOwner). A
// routine run that went as planned is history, not a to-do; notify_user alerts always start unhandled (#22038).
func startingAck(rec assistantwire.NotificationRecord, needsOwner bool) assistantwire.NotificationAck {
	if rec.Kind != assistantwire.NotificationKindRoutinePush || needsOwner || rec.DeliveryFailed ||
		rec.RunStatus == assistantwire.NotificationRunStatusFailed {
		return assistantwire.UnhandledNotificationAck()
	}
	return assistantwire.HandledNotificationAck(rec.At)
}

// Record appends a notify_user or scheduled-task push record to the durable log and broadcasts an update:
// in is the record as its writer knows it (the root's recordNotification, push_delivery_followup.go), and needsOwner says the record
// starts unhandled whatever its kind (startingAck). The ack, the delivery outcome, the follow-up flag and the fallback
// are the log's own, so in's Ack, DeliveryOutcome, DeliveryFollowupSent and Fallback* are ignored; its DeliveryReason
// counts only with DeliveryFailed.
func (c *Component) Record(ctx context.Context, in assistantwire.NotificationRecord, needsOwner bool) {
	machine, session := string(in.MachineID), string(in.SessionID)
	title := textfmt.Clip(strings.TrimSpace(in.Title), MaxTitleRunes)
	body := textfmt.Clip(strings.TrimSpace(in.Body), MaxBodyRunes)
	if title == "" && body == "" {
		return
	}
	id := string(in.ID)
	if id == "" {
		id = "ntf_" + randomHex(8)
	}
	at := in.At.UTC()
	if in.At.IsZero() {
		at = time.Now().UTC()
	}
	todoID := string(in.TodoID)
	if todoID == "" && machine != "" && session != "" {
		if t, ok := c.host.SessionTodo(ctx, machine, session); ok {
			todoID = t
		}
	}
	taskID, taskTitle := string(in.TaskID), in.TaskTitle
	if (taskID == "" || taskTitle == "") && session != "" {
		if tid, title, ok := c.scheduledTaskForSession(ctx, machine, session); ok {
			if taskID == "" {
				taskID = tid
			}
			if taskTitle == "" {
				taskTitle = title
			}
		}
	}
	runID, runStatus := string(in.RunID), in.RunStatus
	if runID == "" && taskID != "" && session != "" {
		if run, ok := c.RunForSession(ctx, machine, session, time.Time{}, at); ok {
			runID = run.ID
			if runStatus == "" && !run.Phase.Unresolved() {
				if st := assistantwire.NotificationRunStatus(run.Status); st.Valid() {
					runStatus = st
				}
			}
		}
	}
	convTitle := in.ConversationTitle
	if convTitle == "" && machine != "" && session != "" {
		if conv, ok := c.host.Session(ctx, machine, session); ok {
			convTitle = textfmt.Clip(notificationConversationTitle(conv, c.host.MainConversation(ctx), c.host.Lang(ctx)), MaxTitleRunes)
		}
	}

	rec := assistantwire.NotificationRecord{
		ID:                   assistantwire.NotificationID(id),
		Kind:                 in.Kind,
		Source:               in.Source,
		Title:                title,
		Body:                 body,
		At:                   at,
		MachineID:            wireids.MachineID(machine),
		SessionID:            wireids.SessionID(session),
		ConversationTitle:    convTitle,
		TodoID:               wireids.TodoID(todoID),
		TaskID:               assistantwire.ScheduledTaskID(taskID),
		TaskTitle:            textfmt.Clip(strings.TrimSpace(taskTitle), MaxTitleRunes),
		RunID:                assistantwire.ScheduleRunID(runID),
		RunStatus:            runStatus,
		Space:                in.Space,
		SpaceKnown:           in.SpaceKnown,
		Held:                 in.Held,
		HeldReason:           in.HeldReason,
		PushID:               in.PushID,
		PushLevel:            in.PushLevel,
		DeliverySuppressWake: in.DeliverySuppressWake,
	}
	if in.DeliveryFailed {
		rec.DeliveryFailed = true
		rec.DeliveryOutcome = assistantwire.PushDeliveryOutcomeUnknown
		rec.DeliveryReason = textfmt.Clip(strings.TrimSpace(in.DeliveryReason), MaxBodyRunes)
	}

	var triggerFollowup bool
	c.mu.Lock()
	if err := c.loadLocked(ctx); err != nil {
		c.mu.Unlock()
		c.host.Logf("assistant: load notifications: %v", err)
		return
	}
	if pending, ok := c.takePendingOutboxLocked(rec.ID); ok {
		rec.Held, rec.HeldReason = pending.Held, pending.Reason
		c.outboxDirty = true
	}
	if pending, ok := c.takePendingFailureLocked(rec.ID, rec.PushID, rec.At); ok {
		if pending.pushID != "" {
			rec.PushID = pending.pushID
		}
		if rec.PushLevel == "" && pending.level != "" {
			rec.PushLevel = pending.level
		}
		rec.DeliveryFailed = true
		rec.DeliveryOutcome = pending.outcome
		rec.DeliveryReason = pending.reason
		triggerFollowup = true
	}
	rec.Ack = startingAck(rec, needsOwner)
	if rec.Ack.State != assistantwire.NotificationAckHandled && rec.RunID != "" && notificationIsFailureForRun(rec) {
		// Reconcile out-of-order arrival: if the owner already acknowledged synthetic run:<id>
		// before this real failure push was recorded, keep the run handled instead of reopening it.
		if ackAt, ok := c.ackedRuns[string(rec.RunID)]; ok {
			rec.Ack = assistantwire.HandledNotificationAck(ackAt)
		}
	}
	if idx := slices.IndexFunc(c.items, func(x assistantwire.NotificationRecord) bool { return x.ID == rec.ID }); idx >= 0 {
		existing := c.items[idx]
		// The owner's (or the first write's) state stays, unless this write learns nobody was told.
		if !rec.DeliveryFailed || existing.DeliveryFailed {
			rec.Ack = existing.Ack
		}
		if !rec.DeliveryFailed && existing.DeliveryFailed {
			rec.DeliveryFailed = existing.DeliveryFailed
			rec.DeliveryOutcome = existing.DeliveryOutcome
			rec.DeliveryReason = existing.DeliveryReason
		}
		if rec.PushID == "" && existing.PushID != "" {
			rec.PushID = existing.PushID
		}
		if rec.PushLevel == "" && existing.PushLevel != "" {
			rec.PushLevel = existing.PushLevel
		}
		if existing.DeliveryFollowupSent {
			rec.DeliveryFollowupSent = true
		}
		if existing.DeliverySuppressWake {
			rec.DeliverySuppressWake = true
		}
		if rec.FallbackChannel == "" && existing.FallbackChannel != "" {
			rec.FallbackChannel = existing.FallbackChannel
		}
		if rec.FallbackStatus == "" && existing.FallbackStatus != "" {
			rec.FallbackStatus = existing.FallbackStatus
			rec.FallbackReason = existing.FallbackReason
		}
		if rec.DeliveryFailed && (!rec.DeliveryFollowupSent || (rec.PushLevel == assistantwire.LevelP0 && rec.FallbackStatus == "")) {
			triggerFollowup = true
		}
		c.items[idx] = rec
	} else {
		c.items = append(c.items, rec)
	}
	if err := c.saveLocked(ctx, rec.At); err != nil {
		c.host.Logf("assistant: save notifications: %v", err)
	}
	c.mu.Unlock()
	c.host.NotificationsChanged(ctx)
	if triggerFollowup {
		c.host.DeliveryFollowUpSoon(ctx, rec.ID)
	}
}

// SettleOutbox applies final replay outcomes to records the manager wrote while their pushes were queued. Missing,
// unknown, and unacknowledged outcomes leave the record unchanged, which is the safe downgrade for an older hub.
func (c *Component) SettleOutbox(ctx context.Context, results []assistantwire.OutboxNotificationResult) error {
	c.mu.Lock()
	if !c.outboxDirty && !slices.ContainsFunc(results, knownReplayOutcome) {
		c.mu.Unlock()
		return nil
	}
	if err := c.loadLocked(ctx); err != nil {
		c.mu.Unlock()
		return fmt.Errorf("load notifications for outbox settlement: %w", err)
	}
	now := time.Now().UTC().Round(0)
	for _, item := range results {
		if !knownReplayOutcome(item) {
			continue
		}
		res := item.Result
		idx := slices.IndexFunc(c.items, func(rec assistantwire.NotificationRecord) bool { return rec.ID == item.ID })
		if idx < 0 {
			c.rememberPendingOutboxLocked(string(item.ID), res, now)
			continue
		}
		rec := &c.items[idx]
		if rec.Held != res.Held || rec.HeldReason != res.Reason {
			rec.Held, rec.HeldReason, c.outboxDirty = res.Held, res.Reason, true
		}
	}
	changed := c.outboxDirty
	if changed {
		if err := c.saveLocked(ctx, now); err != nil {
			c.mu.Unlock()
			return fmt.Errorf("save notifications after outbox settlement: %w", err)
		}
	}
	c.mu.Unlock()
	if changed {
		c.host.NotificationsChanged(ctx)
	}
	return nil
}

func knownReplayOutcome(item assistantwire.OutboxNotificationResult) bool {
	return item.ID != "" && item.Result.OK && !item.Result.Unknown && !item.Result.Queued
}

func (c *Component) rememberPendingOutboxLocked(id string, result assistantwire.NotifyResult, now time.Time) {
	for key, pending := range c.pendingOutbox {
		if now.Sub(pending.at.Round(0)) > pendingOutboxResultMaxAge {
			delete(c.pendingOutbox, key)
		}
	}
	if _, exists := c.pendingOutbox[id]; !exists && len(c.pendingOutbox) >= maxNotificationRecords {
		oldest, oldestAt := "", now
		for key, pending := range c.pendingOutbox {
			if oldest == "" || pending.at.Before(oldestAt) {
				oldest, oldestAt = key, pending.at
			}
		}
		delete(c.pendingOutbox, oldest)
	}
	if c.pendingOutbox == nil {
		c.pendingOutbox = map[string]pendingOutboxResult{}
	}
	c.pendingOutbox[id] = pendingOutboxResult{result: result, at: now.Round(0)}
}

func (c *Component) takePendingOutboxLocked(id assistantwire.NotificationID) (assistantwire.NotifyResult, bool) {
	key := string(id)
	pending, ok := c.pendingOutbox[key]
	if !ok {
		return assistantwire.NotifyResult{}, false
	}
	delete(c.pendingOutbox, key)
	if time.Now().UTC().Round(0).Sub(pending.at.Round(0)) > pendingOutboxResultMaxAge {
		return assistantwire.NotifyResult{}, false
	}
	return pending.result, true
}

func pendingFailureKey(prefix, value string) string { return prefix + ":" + value }

func (c *Component) prunePendingFailuresLocked(now time.Time) {
	if len(c.pendingFailures) == 0 {
		return
	}
	cutoff := now.Add(-pendingDeliveryFailureMaxAge)
	for k, v := range c.pendingFailures {
		if v.at.Before(cutoff) {
			delete(c.pendingFailures, k)
		}
	}
	if len(c.pendingFailures) > maxNotificationRecords*2 {
		// Drop the oldest entries if a flood of unmatched failures arrives.
		for len(c.pendingFailures) > maxNotificationRecords {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range c.pendingFailures {
				if oldestKey == "" || v.at.Before(oldestAt) {
					oldestKey, oldestAt = k, v.at
				}
			}
			delete(c.pendingFailures, oldestKey)
		}
	}
}

func (c *Component) takePendingFailureLocked(id assistantwire.NotificationID, pushID assistantwire.PushID, now time.Time) (pendingDeliveryFailure, bool) {
	c.prunePendingFailuresLocked(now)
	if len(c.pendingFailures) == 0 {
		return pendingDeliveryFailure{}, false
	}
	if id != "" {
		k := pendingFailureKey("ntf", string(id))
		if f, ok := c.pendingFailures[k]; ok {
			delete(c.pendingFailures, k)
			if f.pushID != "" {
				delete(c.pendingFailures, pendingFailureKey("push", string(f.pushID)))
			}
			return f, true
		}
	}
	if pushID != "" {
		k := pendingFailureKey("push", string(pushID))
		if f, ok := c.pendingFailures[k]; ok {
			delete(c.pendingFailures, k)
			return f, true
		}
	}
	return pendingDeliveryFailure{}, false
}

// PushDeliveryFailed handles the hub's asynchronous push.delivery_failed event: it logs the failure, marks the
// matching durable notification record as delivery failed, runs the one-shot P0 Feishu bot DM fallback when
// applicable, and follows up in the originating conversation once (respecting anti-loop rules).
func (c *Component) PushDeliveryFailed(ctx context.Context, ev assistantwire.PushDeliveryFailed) {
	reason := textfmt.Clip(strings.TrimSpace(ev.Reason), MaxBodyRunes)
	outcome := ev.Outcome
	if !outcome.Valid() {
		outcome = assistantwire.PushDeliveryOutcomeUnknown
	}
	c.host.Logf("assistant: push delivery failed (push_id=%s notification_id=%s related_key=%s level=%s outcome=%s refused=%d unknown=%d reason=%s)",
		ev.PushID, ev.NotificationID, ev.RelatedKey, ev.Level, outcome, ev.RefusedCount, ev.UnknownCount, reason)

	if ev.NotificationID == "" && ev.PushID == "" {
		return
	}
	wctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	now := time.Now().UTC()

	var matchedID assistantwire.NotificationID
	c.mu.Lock()
	if err := c.loadLocked(wctx); err != nil {
		c.mu.Unlock()
		c.host.Logf("assistant: load notifications for delivery failure: %v", err)
		return
	}
	idx := -1
	if ev.NotificationID != "" {
		idx = slices.IndexFunc(c.items, func(x assistantwire.NotificationRecord) bool { return x.ID == ev.NotificationID })
	}
	if idx < 0 && ev.PushID != "" {
		idx = slices.IndexFunc(c.items, func(x assistantwire.NotificationRecord) bool { return x.PushID == ev.PushID })
	}
	if idx < 0 {
		if ev.NotificationID == "" && ev.Level == assistantwire.LevelP0 && (strings.TrimSpace(ev.Title) != "" || strings.TrimSpace(ev.Body) != "") {
			id := assistantwire.NotificationID("ntf_push_" + string(ev.PushID))
			rec := assistantwire.NotificationRecord{
				ID:              id,
				Kind:            assistantwire.NotificationKindNotifyUser,
				Source:          "p0_push",
				Title:           textfmt.Clip(strings.TrimSpace(ev.Title), MaxTitleRunes),
				Body:            textfmt.Clip(strings.TrimSpace(ev.Body), MaxBodyRunes),
				At:              now,
				PushID:          ev.PushID,
				PushLevel:       assistantwire.LevelP0,
				DeliveryFailed:  true,
				DeliveryOutcome: outcome,
				DeliveryReason:  reason,
				Ack:             assistantwire.UnhandledNotificationAck(),
			}
			c.items = append(c.items, rec)
			matchedID = id
			if err := c.saveLocked(wctx, now); err != nil {
				c.host.Logf("assistant: save synthesized P0 notification after delivery failure: %v", err)
			}
			c.mu.Unlock()
			c.host.NotificationsChanged(wctx)
			c.host.DeliveryFollowUp(wctx, matchedID)
			return
		}
		if c.pendingFailures == nil {
			c.pendingFailures = map[string]pendingDeliveryFailure{}
		}
		entry := pendingDeliveryFailure{
			pushID:  ev.PushID,
			outcome: outcome,
			reason:  reason,
			level:   ev.Level,
			title:   ev.Title,
			body:    ev.Body,
			at:      now,
		}
		if ev.NotificationID != "" {
			c.pendingFailures[pendingFailureKey("ntf", string(ev.NotificationID))] = entry
		}
		if ev.PushID != "" {
			c.pendingFailures[pendingFailureKey("push", string(ev.PushID))] = entry
		}
		c.prunePendingFailuresLocked(now)
		c.mu.Unlock()
		return
	}
	if ev.PushID != "" {
		c.items[idx].PushID = ev.PushID
	}
	if ev.Level != "" && c.items[idx].PushLevel == "" {
		c.items[idx].PushLevel = ev.Level
	}
	if !c.items[idx].DeliveryFailed {
		c.items[idx].Ack = assistantwire.UnhandledNotificationAck() // nobody was told: it needs the owner now
	}
	c.items[idx].DeliveryFailed = true
	c.items[idx].DeliveryOutcome = outcome
	c.items[idx].DeliveryReason = reason
	matchedID = c.items[idx].ID
	if err := c.saveLocked(wctx, now); err != nil {
		c.host.Logf("assistant: save notifications after delivery failure: %v", err)
	}
	c.mu.Unlock()
	c.host.NotificationsChanged(wctx)
	c.host.DeliveryFollowUp(wctx, matchedID)
}

func sessionRunBounds(runs []schedule.ScheduleRun, target schedule.ScheduleRun) (prevAt, nextAt time.Time) {
	if target.SessionID == "" || target.At.IsZero() {
		return time.Time{}, time.Time{}
	}
	for _, other := range runs {
		if other.ID == target.ID || !RunEligible(other) || other.At.IsZero() {
			continue
		}
		if !RunMatchesSession(other, target.MachineID, target.SessionID) {
			continue
		}
		if other.At.Before(target.At) {
			if prevAt.IsZero() || other.At.After(prevAt) {
				prevAt = other.At
			}
		} else if other.At.After(target.At) {
			if nextAt.IsZero() || other.At.Before(nextAt) {
				nextAt = other.At
			}
		}
	}
	return prevAt, nextAt
}

func notificationIsFailureForRun(it assistantwire.NotificationRecord) bool {
	return it.Kind == assistantwire.NotificationKindRoutinePush &&
		it.RunStatus == assistantwire.NotificationRunStatusFailed &&
		(it.Source == "schedule_failed" || it.Source == "schedule_streak" || it.Source == "schedule_run" || it.Source == "brief_fallback")
}

func notificationCoversRun(items []assistantwire.NotificationRecord, run schedule.ScheduleRun, prevRunAt, nextRunAt time.Time, requireFailureCoverage bool) bool {
	covered, _ := notificationCoverage(items, run, prevRunAt, nextRunAt, requireFailureCoverage)
	return covered
}

func notificationCoverage(items []assistantwire.NotificationRecord, run schedule.ScheduleRun, prevRunAt, nextRunAt time.Time, requireFailureCoverage bool) (covered, anyUnhandled bool) {
	for _, it := range items {
		// In the routines attention surface, an intermediate non-failure progress alert (e.g. notify_user
		// handled before the run failed) must never mask a subsequent terminal failed run.
		if requireFailureCoverage && run.Status == schedule.RunFailed && !notificationIsFailureForRun(it) {
			continue
		}
		matched := false
		if run.ID != "" && string(it.RunID) == run.ID {
			matched = true
		} else if it.RunID == "" && run.SessionID != "" && string(it.SessionID) == run.SessionID && !run.At.IsZero() && !it.At.IsZero() &&
			(run.MachineID == "" || it.MachineID == "" || string(it.MachineID) == run.MachineID) {
			delta := it.At.Sub(run.At)
			if delta >= -reportLead && delta <= runNotificationDedupAfter(run) &&
				(nextRunAt.IsZero() || it.At.Before(nextRunAt)) &&
				(delta >= 0 || prevRunAt.IsZero() || it.At.Before(prevRunAt)) {
				matched = true
			}
		}
		if matched {
			covered = true
			if !it.Ack.Handled() {
				anyUnhandled = true
				return true, true
			}
		}
	}
	return covered, anyUnhandled
}

func runToNotification(run schedule.ScheduleRun, acked, reopened map[string]time.Time, useCompletedAt bool) assistantwire.NotificationRecord {
	var ack assistantwire.NotificationAck
	if at, ok := acked[run.ID]; ok && !at.IsZero() {
		ack = assistantwire.HandledNotificationAck(at)
	} else if _, ok := reopened[run.ID]; ok || run.Status == schedule.RunFailed {
		ack = assistantwire.UnhandledNotificationAck()
	} else {
		ack = assistantwire.HandledNotificationAck(run.At) // ran and told nobody anything: nothing to do
	}
	at := run.At.UTC()
	if useCompletedAt && !run.CompletedAt.IsZero() && run.CompletedAt.After(run.At) {
		at = run.CompletedAt.UTC()
	}
	return assistantwire.NotificationRecord{
		ID:        assistantwire.NotificationID(runNotificationPrefix + run.ID),
		Kind:      assistantwire.NotificationKindRoutinePush,
		Source:    "schedule_run",
		Title:     textfmt.Clip(strings.TrimSpace(run.Title), MaxTitleRunes),
		Body:      textfmt.Clip(strings.TrimSpace(cmp.Or(run.Error, run.Summary)), MaxBodyRunes),
		At:        at,
		MachineID: wireids.MachineID(run.MachineID),
		SessionID: wireids.SessionID(run.SessionID),
		TaskID:    assistantwire.ScheduledTaskID(run.RefID),
		TaskTitle: textfmt.Clip(strings.TrimSpace(run.Title), MaxTitleRunes),
		RunID:     assistantwire.ScheduleRunID(run.ID),
		RunStatus: assistantwire.NotificationRunStatus(run.Status),
		Ack:       ack,
	}
}

func (c *Component) listNotifications(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	limit := defaultNotificationLimit
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			apierr.Write(w, http.StatusBadRequest, errors.New("limit must be a positive integer"))
			return
		}
		limit = min(n, maxNotificationRecords)
	}
	// Preserve exact newest-first ordering and run.At timestamps for ordinary Inbox/native consumers.
	// Only explicit routine-attention callers opt into prioritizing unhandled routine records and CompletedAt ordering.
	prioritizeRoutines := strings.TrimSpace(r.URL.Query().Get("surface")) == "routines" ||
		strings.TrimSpace(r.URL.Query().Get("prioritize_routines")) == "1"

	ctx := r.Context()
	c.mu.Lock()
	if err := c.loadLocked(ctx); err != nil {
		c.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	recorded := append([]assistantwire.NotificationRecord(nil), c.items...)
	ackedRuns := maps.Clone(c.ackedRuns)
	reopenedRuns := maps.Clone(c.reopenedRuns)
	var seen *assistantwire.BackgroundSeen
	if !c.publishedBackgroundSeen.Empty() {
		snap := c.publishedBackgroundSeen.Clone()
		seen = &snap
	}
	c.mu.Unlock()

	// Merge recent scheduled runs that have no dedicated notification record yet (e.g., historical runs or
	// runs mirrored directly to a channel), skipping owner/condition skips, ended markers, runs that ended as nothing to
	// report (schedule_quiet.go), dashboard routines and busy skips (RunSkipped: the occurrence never ran, and its one
	// notice, when there is one, is a recorded schedule_skipped row with this run's id). A busy skip listed here would
	// be a warning-sounding row nobody was ever told, so the newest page of real notices would hold nine of them.
	var handledFailedRuns []string
	var runEntries []assistantwire.NotificationRecord
	scheduleIncomplete := false
	if sc, err := c.host.LockedSchedule(ctx); err == nil {
		pageTasks := make(map[string]bool)
		for _, t := range sc.Tasks {
			if t.PageID != "" {
				pageTasks[t.ID] = true
			}
		}
		for i := len(sc.Runs) - 1; i >= 0; i-- {
			run := sc.Runs[i]
			if run.Phase.Unresolved() || !RunEligible(run) || run.Quiet || pageTasks[run.RefID] {
				continue
			}
			if run.SessionID == "" && run.Status != schedule.RunFailed {
				continue
			}
			prevAt, nextAt := sessionRunBounds(sc.Runs, run)
			if covered, anyUnhandled := notificationCoverage(recorded, run, prevAt, nextAt, prioritizeRoutines); covered {
				if prioritizeRoutines && run.Status == schedule.RunFailed && !anyUnhandled {
					handledFailedRuns = append(handledFailedRuns, run.ID)
				}
				continue
			}
			entry := runToNotification(run, ackedRuns, reopenedRuns, prioritizeRoutines)
			if prioritizeRoutines && run.Status == schedule.RunFailed && entry.Ack.Handled() {
				handledFailedRuns = append(handledFailedRuns, run.ID)
			}
			runEntries = append(runEntries, entry)
		}
		sc.Mu.Unlock()
	} else {
		scheduleIncomplete = true
	}

	out := make([]assistantwire.NotificationRecord, 0, len(recorded)+len(runEntries))
	out = append(out, recorded...)
	out = append(out, runEntries...)
	main, lang := c.host.MainConversation(ctx), c.host.Lang(ctx)
	mainName := i18n.T(lang, "assistant-feishu_cards.main_chat")
	for i := range out {
		if main != "" && string(out[i].SessionID) == main {
			// Named here, in the reader's language: records written before carry the node's title, the directory's name.
			out[i].ConversationTitle = mainName
			continue
		}
		if out[i].ConversationTitle == "" && out[i].MachineID != "" && out[i].SessionID != "" {
			if conv, ok := c.host.Session(ctx, string(out[i].MachineID), string(out[i].SessionID)); ok {
				out[i].ConversationTitle = textfmt.Clip(notificationConversationTitle(conv, main, lang), MaxTitleRunes)
			}
		}
	}
	slices.SortFunc(out, func(a, b assistantwire.NotificationRecord) int {
		if !a.At.Equal(b.At) {
			if a.At.After(b.At) {
				return -1
			}
			return 1
		}
		return strings.Compare(string(b.ID), string(a.ID))
	})
	unhandledCount := 0
	unhandledRoutineCount := 0
	for i := range out {
		if !out[i].Ack.Handled() {
			unhandledCount++
			if isRoutineNotification(out[i]) {
				unhandledRoutineCount++
			}
		}
	}
	var handledRunIDs []assistantwire.ScheduleRunID
	if prioritizeRoutines {
		if len(out) > limit {
			out = truncatePreservingUnhandledRoutine(out, limit)
		}
		present := make(map[string]bool, len(out))
		for i := range out {
			if out[i].RunID != "" && notificationIsFailureForRun(out[i]) {
				present[string(out[i].RunID)] = true
			}
		}
		seenHandled := make(map[string]bool)
		addHandled := func(id string) {
			if id == "" || present[id] || seenHandled[id] {
				return
			}
			seenHandled[id] = true
			handledRunIDs = append(handledRunIDs, assistantwire.ScheduleRunID(id))
		}
		for _, id := range handledFailedRuns {
			addHandled(id)
		}
		// Always emit handled failure run IDs from ackedRuns and recorded notifications (including evicted runs
		// and correlation-covered records lacking an explicit RunID in out) so clients never resurrect handled
		// failures across non-truncated responses or mismatched /runs snapshots (Carbon P1-2, R9-13).
		unhandledFailureRuns := make(map[string]bool)
		handledFailureRuns := make(map[string]bool)
		for i := range recorded {
			if recorded[i].RunID == "" || !notificationIsFailureForRun(recorded[i]) {
				continue
			}
			rid := string(recorded[i].RunID)
			if recorded[i].Ack.Handled() {
				handledFailureRuns[rid] = true
			} else {
				unhandledFailureRuns[rid] = true
			}
		}
		for rid, at := range ackedRuns {
			if !at.IsZero() && !unhandledFailureRuns[rid] && reopenedRuns[rid].IsZero() {
				addHandled(rid)
			}
		}
		for rid := range handledFailureRuns {
			if !unhandledFailureRuns[rid] && reopenedRuns[rid].IsZero() {
				addHandled(rid)
			}
		}
		slices.Sort(handledRunIDs)
	} else if len(out) > limit {
		out = out[:limit]
	}
	apierr.WriteJSON(w, assistantwire.NotificationsResponse{
		Notifications:         out,
		BackgroundSeen:        seen,
		UnhandledCount:        unhandledCount,
		UnhandledRoutineCount: &unhandledRoutineCount,
		ScheduleIncomplete:    scheduleIncomplete,
		HandledRunIDs:         handledRunIDs,
		HandledRunIDsComplete: prioritizeRoutines && !scheduleIncomplete,
	})
}

func isRoutineNotification(r assistantwire.NotificationRecord) bool {
	return r.Kind == assistantwire.NotificationKindRoutinePush || r.TaskID != "" || r.RunID != ""
}

// truncatePreservingUnhandledRoutine keeps unhandled routine notifications ahead of window truncation so
// older unacknowledged failures retain their real notification IDs instead of falling back to synthetic run:<id>.
func truncatePreservingUnhandledRoutine(out []assistantwire.NotificationRecord, limit int) []assistantwire.NotificationRecord {
	if len(out) <= limit {
		return out
	}
	keep := make([]bool, len(out))
	kept := 0
	for i := range out {
		if !out[i].Ack.Handled() && isRoutineNotification(out[i]) {
			keep[i] = true
			kept++
			if kept == limit {
				break
			}
		}
	}
	for i := range out {
		if kept >= limit {
			break
		}
		if !keep[i] {
			keep[i] = true
			kept++
		}
	}
	res := make([]assistantwire.NotificationRecord, 0, limit)
	for i := range out {
		if keep[i] {
			res = append(res, out[i])
		}
	}
	return res
}

func (c *Component) markBackgroundSeen(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	if r.Body == nil {
		apierr.Write(w, http.StatusBadRequest, errors.New("request body is required"))
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	var in assistantwire.BackgroundSeenRequest
	if err := json.Unmarshal(raw, &in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ctx := r.Context()
	now := time.Now().UTC()
	c.mu.Lock()
	if err := c.loadLocked(ctx); err != nil {
		c.mu.Unlock()
		apierr.Write(w, http.StatusServiceUnavailable, err)
		return
	}
	sessionID := in.SessionID
	if in.Surface == assistantwire.BackgroundSeenSurfaceMain && strings.TrimSpace(string(sessionID)) == "" {
		sessionID = wireids.SessionID(strings.TrimSpace(c.host.MainConversation(ctx)))
	}
	prev := c.backgroundSeen.Clone()
	next, changed, err := scheduledrun.AdvanceSeen(prev, in.Surface, sessionID, in.ObservedAt, now)
	if err != nil {
		c.mu.Unlock()
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if changed {
		nextItems := append([]assistantwire.NotificationRecord(nil), c.items...)
		nextAcked := maps.Clone(c.ackedRuns)
		nextReopened := maps.Clone(c.reopenedRuns)
		if err := c.persistCandidateLocked(ctx, now, nextItems, nextAcked, nextReopened, next); err != nil {
			c.mu.Unlock()
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
	}
	committed := c.publishedBackgroundSeen.Clone()
	c.mu.Unlock()
	if changed {
		c.host.NotificationsChanged(ctx)
	}
	apierr.WriteJSON(w, assistantwire.BackgroundSeenResponse{BackgroundSeen: committed, Changed: changed})
}

func (c *Component) ackNotification(w http.ResponseWriter, r *http.Request) {
	if !userOnly(w, r) {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		apierr.Write(w, http.StatusBadRequest, errors.New("notification id is required"))
		return
	}
	state := assistantwire.NotificationAckHandled
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1024))
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var in assistantwire.NotificationAckRequest
			if err := json.Unmarshal(raw, &in); err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
			if in.State != "" {
				if !in.State.Valid() {
					apierr.Write(w, http.StatusBadRequest, errors.New("invalid notification ack state"))
					return
				}
				state = in.State
			}
		}
	}

	ctx := r.Context()
	now := time.Now().UTC()

	var (
		rec    assistantwire.NotificationRecord
		acted  bool
		status int
		err    error
	)
	if runID, isRun := strings.CutPrefix(id, runNotificationPrefix); isRun {
		if runID == "" {
			apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
			return
		}
		var foundRun schedule.ScheduleRun
		found := false
		if sc, err := c.host.LockedSchedule(ctx); err == nil {
			for i := len(sc.Runs) - 1; i >= 0; i-- {
				if sc.Runs[i].ID == runID {
					foundRun = sc.Runs[i]
					found = true
					break
				}
			}
			sc.Mu.Unlock()
		}
		if !found {
			apierr.Write(w, http.StatusNotFound, errors.New("notification not found"))
			return
		}
		rec, acted, status, err = c.applyRunAck(ctx, foundRun, runID, state, now)
	} else {
		rec, acted, status, err = c.applyNotificationAck(ctx, assistantwire.NotificationID(id), state, now)
	}
	if err != nil {
		apierr.Write(w, status, err)
		return
	}
	c.host.NotificationsChanged(ctx)
	if acted {
		c.recordAction(ctx, rec, now)
	}
	apierr.WriteJSON(w, assistantwire.NotificationAckResponse{Notification: rec})
}

// persistCandidateLocked prunes cloned candidate state and persists it before mutating in-memory
// records, ack maps, or backgroundSeen watermarks, preventing partial mutations on write failure.
func (c *Component) persistCandidateLocked(
	ctx context.Context,
	now time.Time,
	nextItems []assistantwire.NotificationRecord,
	nextAcked, nextReopened map[string]time.Time,
	nextSeen assistantwire.BackgroundSeen,
) error {
	if !c.loaded {
		return errNotificationsUnavailable
	}
	cutoff := now.Add(-maxNotificationAge)
	nextItems = slices.DeleteFunc(nextItems, func(it assistantwire.NotificationRecord) bool {
		return !it.At.IsZero() && it.At.Before(cutoff)
	})
	if len(nextItems) > maxNotificationRecords {
		nextItems = append([]assistantwire.NotificationRecord(nil), nextItems[len(nextItems)-maxNotificationRecords:]...)
	}
	for id, at := range nextAcked {
		if at.Before(cutoff) {
			delete(nextAcked, id)
		}
	}
	for id, at := range nextReopened {
		if at.Before(cutoff) {
			delete(nextReopened, id)
		}
	}
	if c.host.Store() != nil {
		if err := c.host.Store().PutSetting(ctx, notificationsKey, persistedNotifications{
			Items:                       nextItems,
			AckedRuns:                   nextAcked,
			ReopenedRuns:                nextReopened,
			MainBackgroundSeenAt:        nextSeen.MainSeenAt,
			MainBackgroundSeenBySession: nextSeen.MainSeenBySession,
			RoutinesSeenAt:              nextSeen.RoutinesSeenAt,
		}); err != nil {
			return err
		}
	}
	c.items = nextItems
	c.ackedRuns = nextAcked
	c.reopenedRuns = nextReopened
	c.backgroundSeen = nextSeen.Clone()
	c.publishedBackgroundSeen = c.backgroundSeen.Clone()
	c.publishViewLocked()
	return nil
}

func (c *Component) applyRunAck(
	ctx context.Context,
	foundRun schedule.ScheduleRun,
	runID string,
	state assistantwire.NotificationAckState,
	now time.Time,
) (assistantwire.NotificationRecord, bool, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(ctx); err != nil {
		return assistantwire.NotificationRecord{}, false, http.StatusServiceUnavailable, err
	}
	acted := state == assistantwire.NotificationAckHandled && RunEligible(foundRun) && !foundRun.Quiet &&
		!foundRun.Phase.Unresolved() && !runToNotification(foundRun, c.ackedRuns, c.reopenedRuns, false).Ack.Handled()
	nextAcked := maps.Clone(c.ackedRuns)
	if nextAcked == nil {
		nextAcked = map[string]time.Time{}
	}
	nextReopened := maps.Clone(c.reopenedRuns)
	if nextReopened == nil {
		nextReopened = map[string]time.Time{}
	}
	nextItems := append([]assistantwire.NotificationRecord(nil), c.items...)
	if state == assistantwire.NotificationAckHandled {
		nextAcked[runID] = now
		delete(nextReopened, runID)
	} else {
		delete(nextAcked, runID)
		nextReopened[runID] = now
	}
	for idx := range nextItems {
		if string(nextItems[idx].RunID) != runID || !notificationIsFailureForRun(nextItems[idx]) {
			continue
		}
		if state == assistantwire.NotificationAckHandled {
			nextItems[idx].Ack = assistantwire.HandledNotificationAck(now)
		} else {
			nextItems[idx].Ack = assistantwire.UnhandledNotificationAck()
		}
	}
	if err := c.persistCandidateLocked(ctx, now, nextItems, nextAcked, nextReopened, c.backgroundSeen.Clone()); err != nil {
		return assistantwire.NotificationRecord{}, false, http.StatusServiceUnavailable, err
	}
	return runToNotification(foundRun, c.ackedRuns, c.reopenedRuns, false), acted, http.StatusOK, nil
}

func (c *Component) applyNotificationAck(
	ctx context.Context,
	targetID assistantwire.NotificationID,
	state assistantwire.NotificationAckState,
	now time.Time,
) (assistantwire.NotificationRecord, bool, int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.loadLocked(ctx); err != nil {
		return assistantwire.NotificationRecord{}, false, http.StatusServiceUnavailable, err
	}
	idx := slices.IndexFunc(c.items, func(x assistantwire.NotificationRecord) bool { return x.ID == targetID })
	if idx < 0 {
		return assistantwire.NotificationRecord{}, false, http.StatusNotFound, errors.New("notification not found")
	}
	nextItems := append([]assistantwire.NotificationRecord(nil), c.items...)
	nextAcked := maps.Clone(c.ackedRuns)
	if nextAcked == nil {
		nextAcked = map[string]time.Time{}
	}
	nextReopened := maps.Clone(c.reopenedRuns)
	if nextReopened == nil {
		nextReopened = map[string]time.Time{}
	}
	acted := state == assistantwire.NotificationAckHandled && nextItems[idx].Ack.State == assistantwire.NotificationAckUnhandled
	if state == assistantwire.NotificationAckHandled {
		nextItems[idx].Ack = assistantwire.HandledNotificationAck(now)
	} else {
		nextItems[idx].Ack = assistantwire.UnhandledNotificationAck()
	}
	rec := nextItems[idx]
	if runID := string(rec.RunID); runID != "" && notificationIsFailureForRun(rec) {
		if state == assistantwire.NotificationAckHandled {
			hasOtherUnhandled := slices.ContainsFunc(nextItems, func(x assistantwire.NotificationRecord) bool {
				return string(x.RunID) == runID && notificationIsFailureForRun(x) && x.Ack.State != assistantwire.NotificationAckHandled
			})
			if !hasOtherUnhandled {
				nextAcked[runID] = now
				delete(nextReopened, runID)
			}
		} else {
			delete(nextAcked, runID)
			nextReopened[runID] = now
		}
	}
	if err := c.persistCandidateLocked(ctx, now, nextItems, nextAcked, nextReopened, c.backgroundSeen.Clone()); err != nil {
		return assistantwire.NotificationRecord{}, false, http.StatusServiceUnavailable, err
	}
	return rec, acted, http.StatusOK, nil
}
