package autofresh

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/durablehistory"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/segmentrotate"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Loop sweeps the conversations for an idle rotation once a minute until ctx ends (the assistant's run starts it).
func (s *Component) Loop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			s.host.Convswitch().Rotations().Sweep(ctx, s, now)
		}
	}
}

// Ready says whether a sweep may run now: a store that switches logical conversations, a manager that is neither
// stopping nor on standby, and segments switched on.
func (s *Component) Ready(ctx context.Context) bool {
	if s.host.Store() == nil || s.host.IsStopping() || s.host.Hello(ctx).Assistant.Standby {
		return false
	}
	if _, ok := s.host.Store().(ports.LogicalSwitchStore); !ok {
		return false
	}
	return s.host.SegmentsEnabled(ctx)
}

// Policy is the rotation policy in force (the root's, from the owner's settings and the manager's config).
func (s *Component) Policy() segmentrotate.Policy {
	return s.host.Policy()
}

// Targets are the conversations policy names, each on the machine it runs on; an outside or ended direction is
// left out.
func (s *Component) Targets(ctx context.Context, policy segmentrotate.Policy) []segmentrotate.Ref {
	roles := s.host.Roles(ctx)
	sids := segmentrotate.SelectTargetSessions(policy, roles.main, roles.leaders, nil)
	out := make([]segmentrotate.Ref, 0, len(sids))
	for _, sid := range sids {
		if machine := s.host.TargetMachine(ctx, sid); machine != "" {
			ref := segmentrotate.NewRef(machine, sid)
			if !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}

// Eligible is logical's active segment when the conversation is idle enough to rotate under policy at now.
func (s *Component) Eligible(ctx context.Context, logical segmentrotate.Ref, now time.Time, policy segmentrotate.Policy) (segmentrotate.ActiveSegment, bool) {
	c, ok := s.candidate(ctx, logical, now, policy, nil)
	return c.segment, ok
}

// ProbeMetrics reads the physical segment's history position and counts compaction markers in its recent page.
// It uses durable history at the segment's revision and falls back to the machine. The history position can
// exceed the page limit, so reaching the item threshold does not require reading that many items.
func (s *Component) ProbeMetrics(ctx context.Context, seg segmentrotate.ActiveSegment, policy segmentrotate.Policy) (compactions, itemCount int, ok bool) {
	phys := seg.Physical()
	if hs, hasHistory := s.host.Store().(durablehistory.PageStore); hasHistory {
		hist, err := hs.ConversationHistory(ctx, phys.Machine(), phys.Session())
		if err == nil && hist != nil && hist.TailSeq != nil && (seg.Rev() == 0 || hist.Revision == seg.Rev()) {
			itemCount = *hist.TailSeq
			if !seg.TaskBoundaryOnly() && policy.MaxItems() > 0 && itemCount >= policy.MaxItems() {
				return 0, itemCount, true
			}
			if policy.MinCompactions() <= 0 || itemCount == 0 {
				return 0, itemCount, true
			}
			readCtx, cancel := context.WithTimeout(ctx, s.host.HistoryTimeout())
			rows, readErr := hs.ConversationItems(readCtx, phys.Machine(), phys.Session(), hist.History, 0, *hist.TailSeq, segmentrotate.ProbeItemsLimit, true)
			cancel()
			if readErr == nil {
				for _, row := range rows {
					if segmentrotate.IsCompactionItem(row.Item) {
						compactions++
					}
				}
				return compactions, itemCount, true
			}
		}
	}

	readCtx, cancel := context.WithTimeout(ctx, s.host.HistoryTimeout())
	defer cancel()
	var page durablehistory.Page
	if err := s.host.LogicalHistory().PhysicalCall(readCtx, phys.Machine(), assistantwire.DeviceSessionItems, map[string]any{
		"session_id": phys.Session(), "limit": segmentrotate.ProbeItemsLimit, "lazy_images": true,
	}, &page); err != nil {
		return 0, 0, false
	}
	itemCount = len(page.Items)
	if page.ToSeq != nil {
		itemCount = max(itemCount, *page.ToSeq)
	}
	for _, it := range page.Items {
		// Some older sources report a position on each item without the page's tail.
		itemCount = max(itemCount, it.Seq)
		if segmentrotate.IsCompactionItem(it) {
			compactions++
		}
	}
	return compactions, itemCount, true
}

// StartRotation keeps the measurements from the probe, even if the route changes during I/O.
func (s *Component) StartRotation(ctx context.Context, ref segmentrotate.Ref, now time.Time, policy segmentrotate.Policy, trigger segmentrotate.Trigger) bool {
	return s.start(ctx, ref, now, policy, trigger, nil)
}

func idleAssistant(row *proto.Session) bool {
	return row.Assistant && row.PaneID == "" && !row.IsDeleted() && !row.Archived && !row.LogicalPlaceholder && !row.Starting &&
		(row.Status == proto.StatusIdle || row.Status == proto.StatusDone) && !row.Compaction.Running() &&
		row.State != proto.StateWorking && row.State != proto.StateNeedsYou && row.State != proto.StateOffline && row.State != proto.StateUnknown &&
		row.PendingInteractions == 0 && !row.BackgroundWorking && !row.BackgroundWaiting && !todoruntime.BackgroundRunning(*row) &&
		len(row.Queued) == 0 && !logicalrow.HasPendingInput(row)
}

type candidate struct {
	source  convswitch.ConversationSwitchItem
	segment segmentrotate.ActiveSegment
}

func (s *Component) candidate(ctx context.Context, ref segmentrotate.Ref, now time.Time, policy segmentrotate.Policy, recovery *time.Time) (candidate, bool) {
	st, ok := s.host.Store().(ports.LogicalSwitchStore)
	if !ok {
		return candidate{}, false
	}
	logicalMachine, sid := ref.Machine(), ref.Session()
	row, known := s.host.Session(ctx, logicalMachine, sid)
	if !known || !idleAssistant(&row) || s.host.ConversationSwitchBusy(logicalMachine, sid, row) {
		return candidate{}, false
	}
	if s.host.IsGuest(ctx, logicalMachine, sid) || s.host.QueuedFor(sid) > 0 || s.host.MeetingTurnNow(logicalMachine, sid) || s.host.HasPendingMainInteraction(logicalMachine, sid) {
		return candidate{}, false
	}
	last := row.UpdatedAt
	if started := row.StartedAt(); started.After(last) {
		last = started
	}
	if s.host.Roles(ctx).isMain(logicalMachine, sid) {
		compacting, lastIn, lastEnd := s.host.MainAutoCompact().Activity(maincompact.NewRef(logicalMachine, sid))
		if lastIn.After(last) {
			last = lastIn
		}
		if lastEnd.After(last) {
			last = lastEnd
		}
		if compacting || recovery != nil && lastIn.After(*recovery) {
			return candidate{}, false
		}
	}
	// The failed request replaces only the idle window and metrics. Keeping its
	// snapshot out of the minute sweep prevents a refusal from being retried there.
	taskBoundaryIdle := false
	if recovery != nil {
		if !segmentRefused(row.Compaction) || !compactionTime(row.Compaction).Equal(*recovery) || row.StartedAt().After(*recovery) {
			return candidate{}, false
		}
	} else {
		idle := now.Sub(last)
		fullIdle := idle >= policy.IdleDuration()
		taskBoundaryIdle = !fullIdle && policy.TaskBoundaryIdleDuration() > 0 && idle >= policy.TaskBoundaryIdleDuration() &&
			(policy.MinCompactions() > 0 || policy.MaxTokens() > 0)
		if last.IsZero() || !fullIdle && !taskBoundaryIdle || segmentRefused(row.Compaction) {
			return candidate{}, false
		}
	}
	c, err := st.LogicalConversation(ctx, logicalMachine, sid)
	if err != nil {
		return candidate{}, false
	}
	phys := ref
	epoch := int64(1)
	if c != nil {
		if c.Deleted || c.MachineID != logicalMachine || c.SessionID != sid || c.Switch != nil {
			return candidate{}, false
		}
		active, ok := c.Active()
		if !ok || s.host.IsZeroTurnPreparedSegment(ctx, c, active) {
			return candidate{}, false
		}
		epoch = c.Epoch
		phys = segmentrotate.NewRef(active.MachineID, active.SessionID)
		if phys != ref {
			if s.host.HasPendingMainInteraction(phys.Machine(), phys.Session()) || s.host.ConversationSwitchBusy(phys.Machine(), phys.Session(), row) {
				return candidate{}, false
			}
		}
	}
	if pending, err := st.ConversationInputPending(ctx, logicalMachine, sid); err != nil || pending {
		return candidate{}, false
	}
	if unresolved, err := st.ConversationUnresolvedInput(ctx, logicalMachine, sid); err != nil || unresolved != nil {
		return candidate{}, false
	}
	current := s.host.ExecutionNow(logicalMachine, row, c)
	if current.Machine == "" || current.Launcher == "" || current.Machine != phys.Machine() {
		return candidate{}, false
	}
	if _, bad := s.host.Models().LauncherUnusable(ctx, current.Machine, current.Launcher); bad {
		return candidate{}, false
	}
	tokens := int64(row.ContextTokens) + int64(row.OutputTokensValue())
	return candidate{
		source:  convswitch.ConversationSwitchItem{Machine: logicalMachine, ConversationID: sid, ExpectedEpoch: epoch, Before: current},
		segment: segmentrotate.NewActiveSegment(phys, row.Rev, last).WithEpoch(epoch).WithTaskBoundaryOnly(taskBoundaryIdle).WithTokens(tokens),
	}, true
}

func (s *Component) start(ctx context.Context, ref segmentrotate.Ref, now time.Time, policy segmentrotate.Policy, trigger segmentrotate.Trigger, recovery *time.Time) bool {
	sw := s.host.Convswitch()
	state, _, err := sw.Load(ctx)
	if err != nil || convswitch.Pending(state, ref.Machine(), ref.Session()) || sw.Rotations().CoolingDown(ref, now) ||
		autoFreshPersistedCoolingDown(state, ref.Machine(), ref.Session(), now, policy, recovery) {
		return false
	}
	c, ok := s.candidate(ctx, ref, now, policy, recovery)
	if !ok || recovery == nil && !trigger.Matches(c.segment) {
		return false
	}
	af := convswitch.ConversationSwitchAutoFresh{SourceSession: c.segment.Physical().Session(), Revision: c.segment.Rev(),
		ActivityAt: c.segment.Updated(), CompactionAt: recovery, Reason: "compact_failed_recovery"}
	if recovery == nil {
		af.Reason = trigger.Reason(policy)
		af.Compactions, af.Items = trigger.Counts()
		if af.Reason == "" {
			return false
		}
	}
	err = sw.SubmitIntent(ctx, &state, convswitch.FreshIntent(c.source, now, af), nil)
	if err == nil {
		return true
	}
	if errors.Is(err, db.ErrConversationSwitchBusy) {
		return false
	}
	s.host.Logf("automatic rotation %s: %v", textfmt.Short(ref.Session()), err)
	if convswitch.Pending(state, ref.Machine(), ref.Session()) {
		return true
	}
	sw.Rotations().NoteFailure(ref, now, policy.FailureCooldown())
	return false
}

// Valid is called only after receipt recovery has ruled out an already started operation.
func (s *Component) Valid(ctx context.Context, state convswitch.ConversationSwitchState, item convswitch.ConversationSwitchItem, af convswitch.ConversationSwitchAutoFresh) bool {
	ref := segmentrotate.NewRef(item.Machine, item.ConversationID)
	book := s.host.Convswitch().Rotations()
	now, policy := book.Now(), s.Policy()
	if !s.Ready(ctx) || book.CoolingDown(ref, now) || autoFreshPersistedCoolingDown(state, item.Machine, item.ConversationID, now, policy, af.CompactionAt) {
		return false
	}
	c, ok := s.candidate(ctx, ref, now, policy, af.CompactionAt)
	seg := c.segment
	if !ok || item.ExpectedEpoch != c.source.ExpectedEpoch || item.Before != c.source.Before ||
		seg.Physical().Session() != af.SourceSession || seg.Rev() != af.Revision || !seg.Updated().Equal(af.ActivityAt) {
		return false
	}
	return af.CompactionAt != nil || policy.Enabled() && slices.Contains(s.Targets(ctx, policy), ref) &&
		policy.TriggerReasonFor(af.Compactions, af.Items, seg.Tokens(), seg.TaskBoundaryOnly()) != ""
}

// Settle stages the timestamp in the same conditional write as the terminal outcome.
func (s *Component) Settle(_ context.Context, state *convswitch.ConversationSwitchState, _ time.Time) bool {
	now := s.host.Convswitch().Rotations().Now()
	changed := false
	for _, b := range state.Batches {
		if af := b.AutoFresh; af != nil && !af.Settled && convswitch.ItemsSettled(b.Items) {
			af.Settled, af.SettledAt = true, now.UTC()
			changed = true
		}
	}
	return pruneAutoFreshSegments(state, now) || changed
}

// Committed updates the in-memory backoff only for the writer that settled this batch.
func (s *Component) Committed(b convswitch.ConversationSwitchBatch) {
	book, policy := s.host.Convswitch().Rotations(), s.Policy()
	for _, it := range b.Items {
		ref := segmentrotate.NewRef(it.Machine, it.ConversationID)
		switch it.Outcome {
		case convswitch.Switched:
			book.NoteSuccess(ref, b.AutoFresh.SettledAt, policy.Cooldown())
		case convswitch.Refused:
			book.NoteFailure(ref, b.AutoFresh.SettledAt, policy.FailureCooldown())
		}
		s.host.Logf("automatic rotation %s (%s): %s %s", b.ID, b.AutoFresh.Reason, it.Outcome, it.Reason)
	}
}

func autoFreshPersistedCoolingDown(state convswitch.ConversationSwitchState, machine, sid string, now time.Time, policy segmentrotate.Policy, recovery *time.Time) bool {
	var settled []segmentrotate.SettledRecord
	for _, b := range state.Batches {
		if b.AutoFresh == nil || !b.AutoFresh.Settled {
			continue
		}
		for _, it := range b.Items {
			if it.Machine == machine && it.ConversationID == sid {
				if recovery != nil && b.AutoFresh.CompactionAt != nil && recovery.Equal(*b.AutoFresh.CompactionAt) {
					return true
				}
				at := cmp.Or(b.AutoFresh.SettledAt, b.CreatedAt)
				settled = append(settled, segmentrotate.NewSettledRecord(at, it.Outcome == convswitch.Switched))
			}
		}
	}
	return segmentrotate.PersistedCooldownActive(settled, now, policy.Cooldown(), policy.FailureCooldown())
}

type sessionBoundaryStore interface {
	FreshSessionBoundaries(context.Context, string, string, int, int) ([]db.FreshSessionBoundary, error)
}

// AddSessionBoundaries includes manual and automatic rotations, even with the idle policy off.
// Keep the last automatic receipt for older clients and pre-marker batches.
func (s *Component) AddSessionBoundaries(ctx context.Context, c *db.LogicalConversation, view map[string]any) error {
	return s.addSessionBoundaries(ctx, c, view, false)
}

// AddSessionBoundariesNegotiated also attaches timeline_entries when the client explicitly negotiated timeline
// metadata. The fresh_sessions rows and legacy receipt fields are identical in both modes.
func (s *Component) AddSessionBoundariesNegotiated(ctx context.Context, c *db.LogicalConversation, view map[string]any, timelineMeta bool) error {
	return s.addSessionBoundaries(ctx, c, view, timelineMeta)
}

func (s *Component) addSessionBoundaries(ctx context.Context, c *db.LogicalConversation, view map[string]any, timelineMeta bool) error {
	active, ok := c.Active()
	if !ok || active.Ordinal <= max(1, c.ClearFloorOrdinal) {
		return nil
	}
	var boundaries []db.FreshSessionBoundary
	if history, ok := s.host.Store().(sessionBoundaryStore); ok {
		var err error
		boundaries, err = history.FreshSessionBoundaries(ctx, c.MachineID, c.SessionID, c.ClearFloorOrdinal, active.Ordinal)
		if err != nil {
			return err
		}
		view["fresh_sessions"] = boundaries
	}
	if timelineMeta {
		view["timeline_entries"] = timelineEntries(boundaries)
	}
	if segment, ok := s.LastSegment(ctx, c); ok {
		view["last_auto_fresh_segment"] = segment.Ordinal
		view["last_auto_fresh_segment_after_seq"] = segment.Offset
	}
	return nil
}

type autoFreshSegmentReceiptStore interface {
	LastAutoFreshSegment(context.Context, string, string, int, int, []string) (int, error)
}

// LastSegment returns the last accepted automatic segment after the clear floor, even after a later manual switch.
func (s *Component) LastSegment(ctx context.Context, c *db.LogicalConversation) (logwire.Segment, bool) {
	if ordinal := s.lastSegmentOrdinal(ctx, c); ordinal > 1 {
		for _, seg := range c.Segments {
			if seg.Ordinal == ordinal && (seg.State == "active" || seg.State == "retired") {
				return seg, true
			}
		}
	}
	var none logwire.Segment
	return none, false
}

// Older receipts can be matched by the operation IDs of the automatic batches that produced them.
func (s *Component) lastSegmentOrdinal(ctx context.Context, c *db.LogicalConversation) int {
	st, ok := s.host.Store().(autoFreshSegmentReceiptStore)
	a, active := c.Active()
	if !ok || !active || a.Ordinal <= max(1, c.ClearFloorOrdinal) || !s.host.Rotates(ctx, c.MachineID, c.SessionID) {
		return 0
	}
	ordinal, err := st.LastAutoFreshSegment(ctx, c.MachineID, c.SessionID, c.ClearFloorOrdinal, a.Ordinal, nil)
	if err != nil || ordinal > 0 {
		return ordinal
	}
	state, _, err := s.host.Convswitch().Load(ctx)
	if err != nil {
		return 0
	}
	var legacy []string
	for _, batch := range state.Batches {
		if batch.AutoFresh == nil {
			continue
		}
		for _, item := range batch.Items {
			if item.Machine == c.MachineID && item.ConversationID == c.SessionID && item.Outcome == convswitch.Switched && item.OperationID != "" {
				legacy = append(legacy, item.OperationID)
			}
		}
	}
	if len(legacy) == 0 {
		return 0
	}
	ordinal, _ = st.LastAutoFreshSegment(ctx, c.MachineID, c.SessionID, c.ClearFloorOrdinal, a.Ordinal, legacy)
	return ordinal
}

func pruneAutoFreshSegments(state *convswitch.ConversationSwitchState, now time.Time) bool {
	before := len(state.Batches)
	state.Batches = slices.DeleteFunc(state.Batches, func(b convswitch.ConversationSwitchBatch) bool {
		if b.AutoFresh == nil || !b.AutoFresh.Settled || now.Sub(cmp.Or(b.AutoFresh.SettledAt, b.CreatedAt)) <= segmentrotate.BatchKeep {
			return false
		}
		return convswitch.ItemsSettled(b.Items)
	})
	return len(state.Batches) != before
}

// Roles is what the rotation reads of the owner's settings: the main conversation, the machine its route runs
// on, and the direction leaders.
type Roles struct {
	main, mainMachine string
	leaders           []string
}

// NewRoles is the owner's settings as the rotation reads them.
func NewRoles(main, mainMachine string, leaders []string) Roles {
	return Roles{main: main, mainMachine: mainMachine, leaders: leaders}
}

// isMain says whether conversation sid on machine is the owner's main conversation (the root's isMainSession).
func (r Roles) isMain(machine, sid string) bool {
	return sid != "" && r.main == sid && machine != "" && r.mainMachine == machine
}
