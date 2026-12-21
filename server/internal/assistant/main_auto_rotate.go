package assistant

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type idleMainRotation struct {
	ref     SessionRef
	policy  idleRotationPolicy
	checkAt time.Time
	row     proto.Session
	watch   *conversationRotation
	handoff mainHandoff
}

// mainRotationHistory keeps at most one chat's age evidence and index result. Idle chats below the turn threshold
// do not need another index read until their transcript changes.
type mainRotationHistory struct {
	ref          SessionRef
	rev          int64
	updated      time.Time
	total        int
	retryTurnsAt time.Time
	firstItemAt  time.Time
	retryAgeAt   time.Time
}

func (s *Service) mainAutoRotateLoop(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	var history mainRotationHistory
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-tick.C:
			if _, err := s.rotateMainIfIdle(ctx, now, &history); err != nil && ctx.Err() == nil {
				var conflict *rpc.Error
				if !errors.As(err, &conflict) || (conflict.Code != "busy" && conflict.Code != "main_changed") {
					s.logf("assistant: idle main rotation: %v", err)
				}
			}
		}
	}
}

func (s *Service) rotateMainIfIdle(ctx context.Context, now time.Time, history *mainRotationHistory) (string, error) {
	cfg := s.settings(ctx)
	policy := idleAutoRotateOf(cfg)
	ref := SessionRef{MachineID: cfg.mainRouteMachine(), SessionID: cfg.Main}
	if !policy.enabled || ref.SessionID == "" || ref.MachineID == "" || s.store() == nil || s.hello(ctx).Assistant.Standby {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	watch := s.conversationGuard.watchRotation(ref.SessionID)
	if watch == nil {
		return "", nil
	}
	defer s.conversationGuard.endRotation(watch)
	row, ok := s.idleRotationSession(ctx, ref, now, policy.minutes)
	if !ok {
		return "", nil
	}
	started := row.StartedAt()
	age := time.Duration(policy.days) * 24 * time.Hour
	if !rotationAgeReached(now, age, started) && !rotationAgeReached(now, age, row.UpdatedAt) &&
		s.mainRotationTurnCount(ctx, history, ref, row, now) < policy.turns {
		// Older and some current nodes omit the creation time. A timestamp near the start of the retained history
		// proves a lower bound on its age, including when the logical chat has changed engines.
		if !rotationAgeReached(now, age, s.mainRotationFirstItem(ctx, history, ref, now)) {
			return "", nil
		}
	}
	// Read the handoff while writes can still proceed. A message accepted during either read cancels this attempt.
	handoff, err := s.prepareMainHandoff(ctx, ref.MachineID, ref.SessionID)
	if err != nil {
		return "", err // keep the current chat when its context cannot be read
	}
	if handoff.Partial {
		return "", nil
	}
	prepared := idleMainRotation{ref: ref, policy: policy, checkAt: now, row: row, watch: watch, handoff: handoff}
	old, _, err := s.replaceMain(ctx, true, ref.SessionID, &prepared)
	if err != nil || old == "" {
		return old, err
	}
	s.conversationGuard.endRotation(watch) // delivery can proceed once the durable cutover is complete
	finish, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancelFinish()
	s.renameFormerMain(finish, ref.MachineID, old, prepared.handoff.Until)
	s.settingsChanged(finish)
	s.afterConversationArchived(finish, ref.MachineID, old)
	return old, nil
}

func rotationAgeReached(now time.Time, age time.Duration, at time.Time) bool {
	return !at.IsZero() && now.Sub(at) >= age
}

func (s *Service) mainRotationTurnCount(ctx context.Context, cached *mainRotationHistory, ref SessionRef, row proto.Session, now time.Time) int {
	if cached.ref == ref && cached.rev == row.Rev && cached.updated.Equal(row.UpdatedAt) &&
		(cached.retryTurnsAt.IsZero() || now.Before(cached.retryTurnsAt)) {
		return cached.total
	}
	if cached.ref != ref {
		*cached = mainRotationHistory{ref: ref}
	}
	cached.rev, cached.updated = row.Rev, row.UpdatedAt
	cached.total, cached.retryTurnsAt = 0, time.Time{}
	var index proto.UserInputIndex
	read, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	if err := s.call(read, ref.MachineID, DeviceSessionItems, map[string]any{
		"session_id": ref.SessionID, "user_inputs": true, "meta_only": true,
	}, &index); err != nil {
		cached.retryTurnsAt = now.Add(5 * time.Minute)
		return 0
	}
	cached.total = index.Total
	return index.Total
}

func (s *Service) mainRotationFirstItem(ctx context.Context, cached *mainRotationHistory, ref SessionRef, now time.Time) time.Time {
	if !cached.firstItemAt.IsZero() || now.Before(cached.retryAgeAt) {
		return cached.firstItemAt
	}
	read, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	var page struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(read, ref.MachineID, DeviceSessionItems, map[string]any{
		"session_id": ref.SessionID, "from_seq": 1, "through_seq": 8, "lazy_images": true,
	}, &page); err == nil {
		for _, item := range page.Items {
			if !item.TS.IsZero() && (cached.firstItemAt.IsZero() || item.TS.Before(cached.firstItemAt)) {
				cached.firstItemAt = item.TS
			}
		}
	}
	cached.retryAgeAt = now.Add(5 * time.Minute)
	return cached.firstItemAt
}

func (s *Service) idleRotationSession(ctx context.Context, ref SessionRef, now time.Time, minutes int) (proto.Session, bool) {
	row, ok := s.readMainSession(ctx, ref.MachineID, ref.SessionID)
	if !ok || row.IsDeleted() || row.LogicalPlaceholder || row.Archived || row.Starting ||
		(row.Status != proto.StatusIdle && row.Status != proto.StatusDone) || row.Compaction.Running() ||
		row.State == proto.StateWorking || row.State == proto.StateNeedsYou || row.State == proto.StateOffline || row.State == proto.StateUnknown || row.PendingInteractions > 0 ||
		row.BackgroundWorking || backgroundRunning(row) || len(row.Queued) > 0 ||
		logicalrow.HasPendingInput(&row) {
		return row, false
	}
	last := row.UpdatedAt
	if started := row.StartedAt(); started.After(last) {
		last = started
	}
	compacting, lastIn, lastEnd := s.mainAutoCompact.Activity(maincompact.NewRef(ref.MachineID, ref.SessionID))
	if lastIn.After(last) {
		last = lastIn
	}
	if lastEnd.After(last) {
		last = lastEnd
	}
	if compacting || last.IsZero() || now.Sub(last) < time.Duration(minutes)*time.Minute ||
		s.queuedFor(ref.SessionID) > 0 || s.meetingTurnNow(ref.MachineID, ref.SessionID) ||
		s.autoCompact().HasPendingInteraction(ref.MachineID, ref.SessionID) {
		return row, false
	}
	return row, true
}

// putAwayIdleMain commits the route, archive and handoff together. A write failure leaves the active chat and any
// previous handoff intact. Called under main.mu with a reservation on the old chat's writes.
func (s *Service) putAwayIdleMain(ctx context.Context, rotation *idleMainRotation) error {
	ref := rotation.ref
	_, err := s.updateSettingsSave(ctx, func(v *Settings) error {
		*v = s.profileDefaults(ctx, *v)
		if !isMainSession(*v, ref.MachineID, ref.SessionID) {
			return &rpc.Error{Code: "main_changed", Message: i18n.T(s.lang(ctx), "assistant-start.main_changed")}
		}
		if idleAutoRotateOf(*v) != rotation.policy || s.hello(ctx).Assistant.Standby {
			return &rpc.Error{Code: "busy", Message: i18n.T(s.lang(ctx), "assistant-start.main_busy")}
		}
		markMainAway(v, ref.MachineID, ref.SessionID, rotation.handoff.Until)
		v.MainRotatedFrom = &ref
		return nil
	}, func(ctx context.Context, w settings.ProfileEdit, profile storedSettings) error {
		b := &s.archived
		b.mu.Lock()
		defer b.mu.Unlock()
		if !s.archivedLocked(ctx) {
			return errors.New("archived conversations could not be read")
		}
		archived := maps.Clone(b.m)
		archived[ref.SessionID] = &convArchived{MachineID: ref.MachineID, At: rotation.handoff.Until, By: titleByUser}
		if err := w.Put(ctx, map[string]any{settingsKey: profile, archivedKey: archived, mainHandoffKey: rotation.handoff}); err != nil {
			return err
		}
		b.m = archived
		return nil
	})
	return err
}
