package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/autopull"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

// Opt-in idle/night-shift direction autopull and low-watermark repository replenishment
// under autonomous orchestration. Core state, persistence, turn-mark tracking, policy checks,
// prompt builders, and self-check projection live in server/internal/assistant/autopull.

const (
	autopullIdleDirectionsKey          = autopull.IdleDirectionsKey
	autopullReplenishIdleDirectionsKey = autopull.ReplenishIdleDirectionsKey
	autopullReplenishStateKey          = autopull.ReplenishStateKey
	autopullQuietHeldReason            = autopull.QuietHeldReason
	autopullReplenishMarker            = autopull.ReplenishMarker
	autopullDefaultDirectionCap        = autopull.DefaultDirectionCap
	autopullMaxBookEntries             = autopull.MaxBookEntries
	autopullMaxAncestorDepth           = autopull.MaxAncestorDepth
)

type autopullDirectionTodos struct {
	ready               []Todo
	openCount           int
	restOrExternalCount int
	quotaBlockedCount   int
	quotaDetail         *assistantwire.SelfCheckAutopullQuotaLimitDetail
	hasPendingDecision  bool
}

type autopullDirection struct {
	id           string
	name         string
	project      string
	machine      string
	boundMachine string
}

func autopullIdleDirectionsOf(v Settings) bool {
	return v.AutopullIdleDirections != nil && *v.AutopullIdleDirections
}

func autopullReplenishIdleDirectionsOf(v Settings) bool {
	return v.AutopullReplenishIdleDirections != nil && *v.AutopullReplenishIdleDirections
}

func (v Settings) autopullIdleDirectionsActive() bool {
	return v.modelLedOn() && autopullIdleDirectionsOf(v)
}

func (v Settings) autopullReplenishIdleDirectionsActive() bool {
	return v.autopullIdleDirectionsActive() && autopullReplenishIdleDirectionsOf(v)
}

func (s *Service) setBoolOptInSetting(ctx context.Context, key, badKey, changeKey string, raw json.RawMessage,
	get func(Settings) bool, set func(*Settings, *bool), summary func(bool) string) (*ownChange, error) {
	var val *bool
	if err := json.Unmarshal(raw, &val); err != nil || val == nil {
		return nil, i18n.Err(badKey)
	}
	next, before := *val, get(s.settings(ctx))
	if next == before {
		return &ownChange{summary: key + " is unchanged"}, nil
	}
	if s.store() == nil {
		return nil, fmt.Errorf("no database on this manager")
	}
	return &ownChange{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, changeKey, i18n.Args{"before": fmt.Sprint(before), "after": fmt.Sprint(next)})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { b := next; set(v, &b); return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return summary(next), nil
		},
	}, nil
}

func (s *Service) setAutopullReplenishIdleDirections(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setBoolOptInSetting(ctx, autopullReplenishIdleDirectionsKey, "assistant-profile.bad_autopull_replenish_idle_directions",
		"assistant-settings_tool.change_autopull_replenish_idle_directions", raw, autopullReplenishIdleDirectionsOf,
		func(v *Settings, b *bool) { v.AutopullReplenishIdleDirections = b },
		func(next bool) string {
			return settings.AutopullReplenishAppliedSummary(autopullReplenishIdleDirectionsKey, next, supervisionModeAll, autopullIdleDirectionsKey)
		})
}

func (s *Service) setAutopullIdleDirections(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setBoolOptInSetting(ctx, autopullIdleDirectionsKey, "assistant-profile.bad_autopull_idle_directions",
		"assistant-settings_tool.change_autopull_idle_directions", raw, autopullIdleDirectionsOf,
		func(v *Settings, b *bool) { v.AutopullIdleDirections = b },
		func(next bool) string { return settings.AutopullIdleAppliedSummary(autopullIdleDirectionsKey, next) })
}

func (s *Service) setPrioritizeOwnerRequests(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	return s.setBoolOptInSetting(ctx, settings.PrioritizeOwnerRequestsKey, "assistant-profile.bad_prioritize_owner_requests",
		"assistant-settings_tool.change_prioritize_owner_requests", raw, prioritizeOwnerRequestsOf,
		func(v *Settings, b *bool) { v.PrioritizeOwnerRequests = b },
		func(next bool) string {
			return settings.PrioritizeOwnerRequestsAppliedSummary(settings.PrioritizeOwnerRequestsKey, next)
		})
}

func (s *Service) autopullCanonMachine(machine string) string {
	machine = strings.TrimSpace(machine)
	if machine == "" {
		return ""
	}
	return s.canonical(machine)
}

func (s *Service) autopullNow() time.Time { return s.autopull.Now() }

func (s *Service) recordAutopullReplenishTodoCreated(ctx context.Context, dirID, todoID string) {
	s.autopull.RecordReplenishTodoCreated(ctx, s.store(), s.logf, dirID, todoID)
}

func (s *Service) recordAutopullReplenishTodoDeleted(ctx context.Context, t Todo, now time.Time) {
	var supervisor string
	var supUpdated time.Time
	if t.Supervision != nil {
		supervisor = t.Supervision.Supervisor
		supUpdated = t.Supervision.UpdatedAt
	}
	ev := autopull.NewDeletedTodoEvent(
		t.ID, t.Notes, t.DirectionID, supervisor, t.Origin,
		t.DoneAt != nil && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "",
		t.Cancelled() || t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled || (t.Supervision != nil && t.Supervision.State == reviewCancelled),
		t.CancelledAt, t.DoneAt, supUpdated, t.UpdatedAt, t.CreatedAt,
	)
	s.autopull.RecordReplenishTodoDeleted(ctx, s.store(), s.logf, ev, now)
}

func appendAutopullReplenishMarker(notes string) string { return autopull.AppendReplenishMarker(notes) }

func (s *Service) onAutopullTurnWorking(machine, sessionID string, wokeByTask bool) {
	s.autopull.OnTurnWorking(s.autopullCanonMachine(machine), sessionID, wokeByTask)
}

func (s *Service) onAutopullTurnEndSeen(machine, sessionID string, background bool) {
	s.autopull.OnTurnEndSeen(s.autopullCanonMachine(machine), sessionID, background)
}

func (s *Service) holdAutopullQuietTurn(machine, sessionID string) {
	s.autopull.HoldQuietTurn(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) clearAutopullStaleTurns(machine, sessionID string) {
	s.autopull.ClearStaleTurns(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) pruneAutopullGoneTurns(machine string, list []proto.Session) {
	s.autopull.PruneGoneTurns(s.autopullCanonMachine(machine), list)
}

func (s *Service) markAutopullReplenishTurn(machine, sessionID string, now time.Time) {
	s.autopull.MarkReplenishTurn(s.autopullCanonMachine(machine), sessionID, now)
}

func (s *Service) clearAutopullReplenishTurn(machine, sessionID string) {
	s.autopull.ClearReplenishTurn(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) autopullReplenishTurnActive(machine, sessionID string) bool {
	return s.autopull.ReplenishTurnActive(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) markAutopullQuietTurn(machine, sessionID string, now time.Time) {
	s.autopull.MarkQuietTurn(s.autopullCanonMachine(machine), sessionID, now)
}

func (s *Service) clearAutopullQuietTurn(machine, sessionID string) {
	s.autopull.ClearQuietTurn(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) autopullQuietTurnActive(machine, sessionID string) bool {
	return s.autopull.QuietTurnActive(s.autopullCanonMachine(machine), sessionID)
}

func (s *Service) consumeAutopullQuietTurn(machine, sessionID string) bool {
	return s.autopull.ConsumeQuietTurn(s.autopullCanonMachine(machine), sessionID)
}

// autopullIdleDirectionsLoop runs the bounded periodic sweep until ctx ends.
func (s *Service) autopullIdleDirectionsLoop(ctx context.Context) {
	t := time.NewTicker(s.autopull.Interval())
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.runAutopullTick(ctx)
		}
	}
}

// runAutopullTick runs one tick within autopull.TickTimeout. A panic in it is a defect and is not recovered here, as in the
// other loops the schedule starts (archguard's recover-site rule); EndTick still clears the running flag.
func (s *Service) runAutopullTick(ctx context.Context) {
	tickCtx, cancel := context.WithTimeout(ctx, autopull.TickTimeout)
	defer cancel()
	s.autopullIdleDirectionsTick(tickCtx)
}

// AutopullTick executes one idle-direction sweep for integration tests (without wrapping autopull.TickTimeout).
func (s *Service) AutopullTick(ctx context.Context) int { return s.autopullIdleDirectionsTick(ctx) }

// SetAutopullNow injects a deterministic clock for autopull in integration tests.
func (s *Service) SetAutopullNow(fn func() time.Time) { s.autopull.SetNow(fn) }

func autopullDirIDs(dirs []autopullDirection) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		out = append(out, d.id)
	}
	return out
}

func autopullTodoPreviews(ready []Todo, boostOn bool) []autopull.TodoPreview {
	out := make([]autopull.TodoPreview, 0, len(ready))
	for _, td := range ready {
		out = append(out, autopull.NewTodoPreview(td.ID, td.Title, td.Priority).
			WithOwnerRequested(autonomy.OwnerRequestBoosted(boostOn, td.OwnerRequested, td.OwnerPriorityOverride)))
	}
	return out
}

// autopullIdleDirectionsTick performs one bounded, fail-closed sweep of active
// directions and quietly wakes at most maxPerTick idle leaders with open capacity
// and unattended-eligible ready to-dos (or opt-in low-watermark repo replenishment).
func (s *Service) autopullIdleDirectionsTick(ctx context.Context) int {
	if ctx.Err() != nil {
		return 0
	}
	cfg := s.settings(ctx)
	if !cfg.autopullIdleDirectionsActive() {
		return 0
	}
	supMode := s.supervisionMode(ctx)
	if !autopull.SupervisionAllowsIdle(supMode) || s.hello(ctx).Assistant.Standby {
		return 0
	}

	now, cooldown, maxPerTick, startCursor, ok := s.autopull.BeginTick()
	if !ok {
		return 0
	}
	nextCursor := startCursor
	defer func() { s.autopull.EndTick(nextCursor) }()

	replenishEnabled := autopullReplenishIdleDirectionsOf(cfg) && autopull.SupervisionAllowsReplenish(supMode)
	replenishStateReady := true
	if replenishEnabled {
		replenishStateReady = s.autopull.EnsureReplenishLoaded(ctx, s.store(), s.logf)
	}

	dirs, loaded := s.autopullActiveDirections(ctx, cfg)
	if !loaded {
		return 0
	}
	activeSet := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		activeSet[d.id] = true
	}
	s.autopull.PruneCooldowns(ctx, s.store(), s.logf, activeSet, now)
	if len(dirs) == 0 {
		nextCursor = 0
		s.autopull.RecordSweep(now, assistantwire.SelfCheckAutopullNoReadyTodos, nil)
		return 0
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return 0
	}

	devices := s.devices(ctx)
	reachable := autopull.ReachableDevices(devices, s.canonical)
	if len(reachable) == 0 {
		s.autopull.RecordGlobalSweep(now, autopullDirIDs(dirs), assistantwire.SelfCheckAutopullLeaderOffline)
		return 0
	}

	sessionsByMachine, sessionReadOK := s.autopullMachineSessions(ctx, devices)
	admCfg := s.admissionSettings(ctx)
	headroomByMachine := s.autopullMachineHeadroomMap(ctx, admCfg, devices, sessionsByMachine, sessionReadOK)
	if len(headroomByMachine) == 0 {
		s.autopull.RecordGlobalSweep(now, autopullDirIDs(dirs), assistantwire.SelfCheckAutopullNoHeadroom)
		return 0
	}
	qSnap := s.autopullQuotaSnapshot(ctx, now, sessionsByMachine)

	pending := s.autopullPendingCards()
	present := s.ownersPresent(now)
	quietWindow, inQuietHours := autopullInQuietHours(cfg, now)
	replenishMaxPerTick := s.autopull.ReplenishMaxPerTickLimit()

	sweep := autopull.NewSweepTracker(len(dirs))
	boostOn := prioritizeOwnerRequestsOf(cfg)
	dirOrder := autopull.OrderDirectionIndices(len(dirs), startCursor, boostOn, func(i int) bool {
		return s.directionHasOwnerBoostedReady(dirs[i].id, cfg, now)
	})
	for _, idx := range dirOrder {
		if ctx.Err() != nil {
			break
		}
		dir := dirs[idx]
		if sweep.Woken() >= maxPerTick {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullTickCap)
			continue
		}
		if s.autopull.InCooldown(dir.id, now, cooldown) {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullCooldown)
			continue
		}
		canonDirMachine := s.canonical(dir.machine)
		if _, online := reachable[canonDirMachine]; !online || !sessionReadOK[canonDirMachine] {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderOffline)
			continue
		}
		if s.autopullLeaderPolicyBlocked(ctx, dir.machine, dir.id) {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullPolicyBlocked)
			continue
		}
		active := s.autopullDirectionActive(ctx, dir.id, sessionsByMachine, sessionReadOK)
		capLimit := s.directionCap(ctx, dir.id, dir.project, admCfg)
		effectiveCap := autopull.EffectiveCap(capLimit)
		if active >= effectiveCap {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullAtCap)
			continue
		}
		if leaderReason := s.autopullLeaderStatus(ctx, dir.machine, dir.id, sessionsByMachine, sessionReadOK, pending, present); leaderReason != "" {
			sweep.RecordSkip(dir.id, leaderReason)
			continue
		}
		dirPick, _, pickErr := s.models().ReadModelPick(ctx, dir.machine, dir.id)
		if pickErr != nil {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
			continue
		}
		if blocked, qd := qSnap.Check(s.autopullLeaderQuota(ctx, qSnap, cfg, dir.machine, dirPick, sessionsByMachine[canonDirMachine][dir.id])); blocked {
			sweep.RecordQuota(dir.id, qd)
			continue
		}
		classified := s.classifyAutopullDirectionTodos(ctx, cfg, admCfg, dir, active, dirPick, sessionsByMachine, sessionReadOK, headroomByMachine, pending, qSnap, now)
		if len(classified.ready) > 0 {
			previews := autopullTodoPreviews(classified.ready, boostOn)
			msg := relayMsg{
				From:      superviseTool,
				FromTitle: superviseTool,
				Tool:      superviseTool,
				Text:      autopull.FormatWakeText(dir.name, previews, active, capLimit, quietWindow, inQuietHours),
				Internal:  true,
				At:        now.UTC(),
				OnceID:    autopull.OnceID(dir.id, now, previews),
			}
			c, listed := s.session(ctx, dir.machine, dir.id)
			if !listed || !autopull.SessionWakeable(c) || !assistantwire.ReportsTurnErrors(c.Agent) || s.directRelayBlocked(ctx, dir.machine, c, listed, dir.id, msg) {
				sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
				continue
			}
			if inQuietHours {
				s.markAutopullQuietTurn(dir.machine, dir.id, now)
			}
			err := s.tryDirectRelay(ctx, dir.machine, dir.id, &msg)
			if relaySuppressed(err) {
				if inQuietHours {
					s.clearAutopullQuietTurn(dir.machine, dir.id)
				}
				break
			}
			s.autopull.RecordWake(dir.id, now)
			if err != nil && !errors.Is(err, errSupervisionRelayUnconfirmed) {
				if inQuietHours && !relayInDoubt(err) {
					s.clearAutopullQuietTurn(dir.machine, dir.id)
				}
				s.logf("autopull: wake %s on %s failed: %v", short(dir.id), dir.machine, err)
				sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
				continue
			}
			sweep.RecordWake(dir.id, false)
			nextCursor = (idx + 1) % len(dirs)
			s.logf("autopull: quietly woke idle direction %s (%d ready, active %d/%d, quiet_hours=%v)",
				short(dir.id), len(classified.ready), active, effectiveCap, inQuietHours)
			continue
		}

		if classified.quotaBlockedCount > 0 {
			sweep.RecordQuota(dir.id, classified.quotaDetail)
			continue
		}
		// Zero unattended-eligible ready to-dos: evaluate opt-in low-watermark repo replenishment.
		baseReason := assistantwire.SelfCheckAutopullNoReadyTodos
		if classified.openCount > 0 && classified.restOrExternalCount > 0 {
			baseReason = assistantwire.SelfCheckAutopullAllRestOrExternal
		}
		if !replenishEnabled || !replenishStateReady || active > 0 {
			sweep.RecordSkip(dir.id, baseReason)
			continue
		}
		if classified.hasPendingDecision {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullPendingDecision)
			continue
		}
		boundRepos := s.autopullDirectionBoundRepos(ctx, dir)
		if !boundRepos.HasBoundRepo() {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullNoBoundRepo)
			continue
		}
		quality := s.autopullReplenishQuality(ctx, dir.id, now)
		if quality.BackoffActive() {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullQualityBackoff)
			continue
		}
		if quality.InCooldown() {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullCooldown)
			continue
		}
		if capOutcome, qd := s.autopullReplenishCapacityCheck(ctx, cfg, admCfg, dir, dirPick, boundRepos, sessionsByMachine, sessionReadOK, headroomByMachine, qSnap); capOutcome != "" {
			if capOutcome == assistantwire.SelfCheckAutopullQuotaLimit {
				sweep.RecordQuota(dir.id, qd)
			} else {
				sweep.RecordSkip(dir.id, capOutcome)
			}
			continue
		}
		if sweep.ReplenishWoken() >= replenishMaxPerTick {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullTickCap)
			continue
		}
		lessons := s.autopullDirectionLessons(ctx, dir)
		msg := relayMsg{
			From:      superviseTool,
			FromTitle: superviseTool,
			Tool:      superviseTool,
			Text:      autopull.FormatReplenishWakeText(dir.name, boundRepos, lessons, quietWindow, inQuietHours),
			Internal:  true,
			At:        now.UTC(),
			OnceID:    autopull.ReplenishOnceID(dir.id, now),
		}
		c, listed := s.session(ctx, dir.machine, dir.id)
		if !listed || !autopull.SessionWakeable(c) || !assistantwire.ReportsTurnErrors(c.Agent) || s.directRelayBlocked(ctx, dir.machine, c, listed, dir.id, msg) {
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
			continue
		}
		if inQuietHours {
			s.markAutopullQuietTurn(dir.machine, dir.id, now)
		}
		s.markAutopullReplenishTurn(dir.machine, dir.id, now)
		err := s.tryDirectRelay(ctx, dir.machine, dir.id, &msg)
		if relaySuppressed(err) {
			if inQuietHours {
				s.clearAutopullQuietTurn(dir.machine, dir.id)
			}
			s.clearAutopullReplenishTurn(dir.machine, dir.id)
			break
		}
		s.autopull.RecordWake(dir.id, now)
		if err == nil || errors.Is(err, errSupervisionRelayUnconfirmed) || relayInDoubt(err) {
			s.autopull.RecordReplenishWake(ctx, s.store(), s.logf, dir.id, now)
		}
		if err != nil && !errors.Is(err, errSupervisionRelayUnconfirmed) {
			if !relayInDoubt(err) {
				if inQuietHours {
					s.clearAutopullQuietTurn(dir.machine, dir.id)
				}
				s.clearAutopullReplenishTurn(dir.machine, dir.id)
			}
			s.logf("autopull: replenish wake %s on %s failed: %v", short(dir.id), dir.machine, err)
			sweep.RecordSkip(dir.id, assistantwire.SelfCheckAutopullLeaderBusy)
			continue
		}
		sweep.RecordWake(dir.id, true)
		nextCursor = (idx + 1) % len(dirs)
		s.logf("autopull: quietly woke starved repo direction %s for read-only replenishment (%d bound repos, quiet_hours=%v)",
			short(dir.id), boundRepos.Count(), inQuietHours)
	}

	return sweep.Finish(&s.autopull, now)
}

func (s *Service) autopullActiveDirections(ctx context.Context, cfg Settings) ([]autopullDirection, bool) {
	ids, names := s.currentLeaders(ctx, cfg)
	if len(ids) == 0 {
		return nil, true
	}
	inactive, err := s.inactiveDirectionLeaders(ctx, ids)
	if err != nil {
		return nil, false
	}
	inactiveSet := make(map[string]bool, len(inactive))
	for _, id := range inactive {
		inactiveSet[id] = true
	}
	out := make([]autopullDirection, 0, len(ids))
	for _, id := range ids {
		if id == "" || id == cfg.Main || id == cfg.BackgroundSupervisor || inactiveSet[id] {
			continue
		}
		d, _, loaded := s.directionSnapshot(ctx, id)
		if !loaded {
			return nil, false
		}
		if d.Outside != nil || d.EndedAt != nil {
			continue
		}
		machine := s.directionMachine(ctx, cfg, id)
		if machine == "" {
			continue
		}
		out = append(out, autopullDirection{
			id:           id,
			name:         cmp.Or(strings.TrimSpace(names[id]), strings.TrimSpace(d.Name), short(id)),
			project:      strings.TrimSpace(d.Project),
			machine:      machine,
			boundMachine: strings.TrimSpace(d.MachineID),
		})
	}
	return out, true
}

func (s *Service) autopullMachineSessions(ctx context.Context, devices []Device) (map[string]map[string]proto.Session, map[string]bool) {
	byMachine := map[string]map[string]proto.Session{}
	readOK := map[string]bool{}
	for _, d := range devices {
		if !d.Reachable || d.ID == "" {
			continue
		}
		canon := s.canonical(d.ID)
		list, err := s.sessions(ctx, d.ID)
		if err != nil {
			continue
		}
		readOK[canon] = true
		m := make(map[string]proto.Session, len(list))
		for _, sess := range list {
			if sess.SessionID != "" {
				m[sess.SessionID] = sess
			}
		}
		byMachine[canon] = m
	}
	return byMachine, readOK
}

func (s *Service) autopullQuotaSnapshot(ctx context.Context, now time.Time, sessionsByMachine map[string]map[string]proto.Session) *autopull.QuotaSnapshot {
	snap, mc := autopull.NewQuotaSnapshot(now, s.canonical), s.models()
	info := func(machine, launcher, agent string) (string, proto.ChannelKind, bool) {
		return snap.CachedChannel(machine, launcher, agent, func() (string, proto.ChannelKind, bool) {
			ch, kind := mc.ResolveHealthChannel(ctx, machine, launcher)
			return ch, kind, mc.IsMultiModelQuotaLauncher(ctx, machine, launcher, agent)
		})
	}
	recs, limits := mc.QuotaLimitSnapshot(ctx)
	recsByMachine := make(map[string][]models.LauncherHealth, len(recs))
	for _, r := range recs {
		ch, kind, mm := info(r.Machine, r.Launcher, r.Agent)
		cm := s.canonical(r.Machine)
		recsByMachine[cm] = append(recsByMachine[cm], r)
		snap.AddHealth(r.Machine, r.Launcher, cmp.Or(ch, r.Channel), cmp.Or(r.ChannelKind, kind), r.Agent, r.State, r.Kind, r.Model, r.QuotaScope, r.Error, r.LimitFamilies(), r.ResetsAt, r.LimitResets, r.CheckedAt, mm)
	}
	for canonMachine, sessions := range sessionsByMachine {
		mRecs := recsByMachine[canonMachine]
		for _, sess := range sessions {
			if sess.Archived || sess.IsDeleted() || sess.Status == proto.StatusWorking || sess.TurnErrorKind != proto.TurnErrorUsageLimit {
				continue
			}
			ch, _, mm := info(cmp.Or(sess.MachineID, canonMachine), sess.Launcher, sess.Agent)
			if slices.ContainsFunc(mRecs, func(r models.LauncherHealth) bool { return mc.QuotaRecoveredForSession(ctx, r, sess, mm) }) {
				continue
			}
			snap.AddSession(canonMachine, sess, ch, mm)
		}
	}
	for _, lim := range limits {
		l := cmp.Or(lim.Launcher, lim.FallbackLauncher)
		ch, _, mm := info(lim.Machine, l, "")
		rec := slices.ContainsFunc(recsByMachine[s.canonical(lim.Machine)], func(r models.LauncherHealth) bool { return mc.QuotaRecoveredFor(ctx, r, lim) })
		snap.AddAccountLimit(lim.Machine, lim.Launcher, lim.FallbackLauncher, ch, lim.Scope, lim.Model, lim.Error, mm, lim.Reset, lim.At, rec)
	}
	return snap
}

func (s *Service) autopullQuotaTarget(ctx context.Context, qSnap *autopull.QuotaSnapshot, machine, launcher, model, agent, fallbackScope string) autopull.QuotaTarget {
	launcher = strings.TrimSpace(launcher)
	if qSnap.Empty() || launcher == "" {
		return autopull.QuotaTarget{}
	}
	mc := s.models()
	ch, _, mm := qSnap.CachedChannel(machine, launcher, agent, func() (string, proto.ChannelKind, bool) {
		c, k := mc.ResolveHealthChannel(ctx, machine, launcher)
		return c, k, mc.IsMultiModelQuotaLauncher(ctx, machine, launcher, agent)
	})
	scope, defModel := qSnap.CachedTarget(machine, launcher, func() (string, string) {
		return mc.LauncherQuotaScope(ctx, machine, launcher), mc.DefaultLauncherModel(ctx, machine, launcher)
	})
	model = cmp.Or(strings.TrimSpace(model), defModel)
	aliases := qSnap.CachedAliases(machine, launcher, model, func() []string { return mc.LauncherModelAliases(ctx, machine, launcher, model) })
	return autopull.NewQuotaTarget(machine, launcher, ch, cmp.Or(scope, fallbackScope), model, aliases, mm)
}

func (s *Service) autopullLeaderQuota(ctx context.Context, qSnap *autopull.QuotaSnapshot, cfg Settings, machine string, dirPick models.ModelPick, leader proto.Session) autopull.QuotaTarget {
	if qSnap.Empty() {
		return autopull.QuotaTarget{}
	}
	launcher := strings.TrimSpace(cmp.Or(dirPick.Launcher, leader.Launcher, s.launcherNow(ctx), cfg.Launcher))
	model, agent, scope := dirPick.Model, dirPick.Runtime, ""
	if launcher == strings.TrimSpace(leader.Launcher) {
		model, agent, scope = cmp.Or(model, autopull.SessionModel(leader)), cmp.Or(agent, leader.Agent), leader.QuotaScope()
	}
	return s.autopullQuotaTarget(ctx, qSnap, machine, launcher, model, agent, scope)
}

func (s *Service) autopullTaskQuotaCheck(ctx context.Context, qSnap *autopull.QuotaSnapshot, machine string, task PlanTask, dirPick models.ModelPick, targetLauncher string) (bool, *assistantwire.SelfCheckAutopullQuotaLimitDetail) {
	if qSnap.Empty() {
		return false, nil
	}
	if task.Launcher == "" && strings.TrimSpace(task.Tier) != "" {
		if cands := s.models().TierCandidatesFor(ctx, task.Tier); len(cands) > 0 {
			targets := make([]autopull.QuotaTarget, 0, len(cands))
			for _, c := range cands {
				targets = append(targets, s.autopullQuotaTarget(ctx, qSnap, machine, c.Launcher, c.Model, c.Runtime, ""))
			}
			return qSnap.CheckCandidates(targets)
		}
	}
	model := task.Model
	if model == "" && (task.Launcher == "" || task.Launcher == dirPick.Launcher) {
		model = dirPick.Model
	}
	return qSnap.Check(s.autopullQuotaTarget(ctx, qSnap, machine, targetLauncher, model, task.Runtime, ""))
}

func (s *Service) autopullMachineHeadroomMap(ctx context.Context, admCfg AdmissionSettings, devices []Device, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, d := range devices {
		if !d.Reachable || d.ID == "" {
			continue
		}
		if s.autopullMachineHasHeadroom(ctx, admCfg, d, sessionsByMachine, sessionReadOK) {
			out[s.canonical(d.ID)] = true
		}
	}
	return out
}

func (s *Service) autopullMachineHasHeadroom(ctx context.Context, admCfg AdmissionSettings, d Device, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) bool {
	if !d.Reachable || d.ID == "" {
		return false
	}
	admEnabled := admCfg.Enabled == nil || *admCfg.Enabled
	canon := s.canonical(d.ID)
	lim := s.limitsForAt(ctx, s.placementNow(), d.ID, "", "", admCfg)
	if s.devs != nil {
		_, managed, why := s.machineFacts(d.ID)
		if managed {
			if why != nil || (admEnabled && s.machineViolation(ctx, d.ID, lim) != nil) {
				return false
			}
			return sessionReadOK[canon]
		}
	}
	if !sessionReadOK[canon] {
		return false
	}
	if admEnabled && lim.MaxProcs() > 0 {
		working := 0
		for _, sess := range sessionsByMachine[canon] {
			if autopull.SessionInFlight(sess) {
				working++
			}
		}
		s.admission.mu.Lock()
		claims := s.admission.machineClaims[d.ID]
		if canon != d.ID {
			claims += s.admission.machineClaims[canon]
		}
		s.admission.mu.Unlock()
		if working+claims >= lim.MaxProcs() {
			return false
		}
	}
	return true
}

func (s *Service) autopullGroupActive(g admissionline.GroupCap, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) int {
	m := g.Matcher(s.canonical)
	if m.Empty() {
		return 0
	}
	type linkedAgent struct{ machine, session string }
	var tasks [][]linkedAgent
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Cancelled() || directionIdle(t) {
			continue
		}
		var agents []linkedAgent
		for _, a := range t.Agents {
			if a.active() {
				agents = append(agents, linkedAgent{a.MachineID, a.SessionID})
			}
		}
		if len(agents) > 0 {
			tasks = append(tasks, agents)
		}
	}
	s.todos.mu.RUnlock()

	n := 0
	for _, agents := range tasks {
		for _, a := range agents {
			canon := s.canonical(a.machine)
			if !m.AllowsMachine(canon) {
				continue
			}
			if sessionReadOK[canon] {
				if sess, ok := sessionsByMachine[canon][a.session]; ok && autopull.SessionInFlight(sess) && m.AllowsLauncher(sess.Launcher) {
					n++
					break
				}
				continue
			}
			if row := s.fleetPrevious(canon)[a.session]; row.Status == proto.StatusWorking && m.AllowsLauncher(row.Launcher) {
				n++
				break
			}
		}
	}
	return n
}

func (s *Service) autopullDirectionActive(ctx context.Context, dirID string, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool) int {
	type linkedAgent struct{ machine, session string }
	type todoEntry struct {
		id          string
		planPending bool
		agents      []linkedAgent
	}
	var entries []todoEntry
	leaders, _ := s.directionLeadIDs(ctx)
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Cancelled() || !todoMatchesSupervisorDirection(*t, dirID, dirID, leaders) {
			continue
		}
		if t.planPending {
			entries = append(entries, todoEntry{id: t.ID, planPending: true})
			continue
		}
		if directionIdle(t) {
			continue
		}
		var agents []linkedAgent
		for _, a := range t.Agents {
			if a.active() {
				agents = append(agents, linkedAgent{a.MachineID, a.SessionID})
			}
		}
		if len(agents) > 0 {
			entries = append(entries, todoEntry{id: t.ID, agents: agents})
		}
	}
	s.todos.mu.RUnlock()

	countedTodos := map[string]bool{}
	live := 0
	for _, item := range entries {
		if item.planPending {
			if item.id != "" {
				countedTodos[item.id] = true
			}
			live++
			continue
		}
		for _, a := range item.agents {
			canon := s.canonical(a.machine)
			inFlight := false
			if sessionReadOK[canon] {
				if sess, ok := sessionsByMachine[canon][a.session]; ok && autopull.SessionInFlight(sess) {
					inFlight = true
				}
			} else if s.seenWorking(a.machine, a.session) {
				inFlight = true
			}
			if inFlight {
				if item.id != "" {
					countedTodos[item.id] = true
				}
				live++
				break
			}
		}
	}

	seenPlans := map[string]bool{}
	var startedPlans []*TaskPlan
	if st := s.store(); st != nil {
		if rows, err := st.TaskPlans(ctx, dirID); err == nil {
			for _, row := range rows {
				if row.State == planStarted && !seenPlans[row.ID] {
					seenPlans[row.ID] = true
					startedPlans = append(startedPlans, planFromRow(row))
				}
			}
		}
	}
	for _, p := range s.queueCandidatePlans(ctx) {
		if p != nil && p.State == planStarted && !seenPlans[p.ID] {
			seenPlans[p.ID] = true
			startedPlans = append(startedPlans, p)
		}
	}
	for _, p := range startedPlans {
		for _, pt := range p.Tasks {
			if pt.Queue == nil {
				continue
			}
			belongs := p.Conversation == dirID || strings.TrimSpace(pt.Supervisor) == dirID
			if !belongs && pt.TodoID != "" {
				if t, ok := s.todoNow(pt.TodoID); ok && todoMatchesSupervisorDirection(t, dirID, dirID, leaders) {
					belongs = true
				}
			}
			if !belongs {
				continue
			}
			if pt.TodoID != "" {
				if countedTodos[pt.TodoID] {
					continue
				}
				countedTodos[pt.TodoID] = true
			}
			live++
		}
	}

	s.admission.mu.Lock()
	claims := s.admission.directionClaims[dirID]
	s.admission.mu.Unlock()
	return live + claims
}

func (s *Service) autopullPendingCards() autopull.PendingSnapshot {
	snap := autopull.NewPendingSnapshot()
	for _, ix := range s.pendingQuestions() {
		snap.AddInteraction(ix)
	}
	s.fleet.mu.Lock()
	for _, p := range s.fleet.interactions {
		if p != nil && (!p.claimed || p.prepared != nil) {
			snap.AddInteraction(p.ix)
		}
	}
	s.fleet.mu.Unlock()
	for _, ix := range s.workCards() {
		snap.AddInteraction(ix)
	}
	s.ownerWaits.mu.Lock()
	for _, w := range s.ownerWaits.cards {
		snap.AddOwnerWait(w.SessionID, w.Supervisor, w.TodoID)
	}
	s.ownerWaits.mu.Unlock()
	return snap
}

func autopullPendingHasTodoCard(p autopull.PendingSnapshot, t Todo) bool {
	if p.HasTodoCard(t.ID, t.PlanID) {
		return true
	}
	for _, a := range t.Agents {
		if a.active() && p.HasSession(a.SessionID) {
			return true
		}
	}
	return false
}

func (s *Service) autopullLeaderStatus(ctx context.Context, machine, dirID string, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, pending autopull.PendingSnapshot, present map[string]time.Time) assistantwire.SelfCheckAutopullOutcome {
	if pending.HasSession(dirID) {
		return assistantwire.SelfCheckAutopullPendingDecision
	}
	if _, ownerHere := present[dirID]; ownerHere {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	canon := s.canonical(machine)
	if !sessionReadOK[canon] {
		return assistantwire.SelfCheckAutopullLeaderOffline
	}
	c, ok := sessionsByMachine[canon][dirID]
	if !ok {
		c, ok = s.session(ctx, machine, dirID)
	}
	if outcome := autopull.LeaderSessionStatus(c, ok); outcome != "" {
		return outcome
	}
	if s.runtimeWithoutSupervisionPolicy(ctx, machine, dirID) {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	if waiting, ok := s.relayWaitingFor(dirID); !ok || waiting {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	if s.relayReplacing(dirID) || s.relayHasUnresolvedSupervision(dirID) || s.directionClearInProgress(ctx, machine, dirID) {
		return assistantwire.SelfCheckAutopullLeaderBusy
	}
	if st := s.store(); st != nil {
		if rows, err := st.TaskPlans(ctx, dirID); err != nil {
			return assistantwire.SelfCheckAutopullLeaderBusy
		} else {
			for _, row := range rows {
				if row.State == planOpen {
					return assistantwire.SelfCheckAutopullPendingDecision
				}
			}
		}
	}
	return ""
}

func (s *Service) autopullLeaderPolicyBlocked(ctx context.Context, machine, dirID string) bool {
	if s.driftSessionPolicyBlocked(ctx, machine, dirID) {
		return true
	}
	noted, err := s.readNotedSpaces(ctx, []string{dirID})
	if err != nil {
		return true
	}
	return noted[dirID] != "" && driftTrackPolicyBlocked(s.trackPolicy(ctx, noted[dirID]))
}

func (s *Service) classifyAutopullDirectionTodos(ctx context.Context, cfg Settings, admCfg AdmissionSettings, dir autopullDirection, dirActive int, dirPick models.ModelPick, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, headroomByMachine map[string]bool, pending autopull.PendingSnapshot, qSnap *autopull.QuotaSnapshot, now time.Time) autopullDirectionTodos {
	var out autopullDirectionTodos
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return out
	}

	s.todos.mu.RLock()
	var candidates, nonReadyIDs []Todo
	for _, todo := range s.todos.todos {
		if todo == nil || !todoMatchesSupervisorDirection(*todo, dir.id, dir.id, cfg.Leaders) {
			continue
		}
		if todo.DoneAt != nil || todo.Cancelled() || todo.isConcern() || isAskTodo(todo.ID) || strings.TrimSpace(todo.MergedInto) != "" {
			continue
		}
		out.openCount++
		if (todo.Supervision != nil && (todo.Supervision.State == reviewNeedsUser || todo.Supervision.Waits != nil)) ||
			(todo.WaitState != nil && todo.WaitState.WaitingOn == assistantwire.WaitUser) {
			out.hasPendingDecision = true
		}
		// Evaluate structural readiness before copyTodoLocked so unaligned Supervision.Criteria
		// are checked verbatim before Supervision.clone() runs db.AlignTodoCriteria.
		if autopullTodoStructurallyReady(*todo, cfg.OrchestrationPolicy, now) {
			candidates = append(candidates, copyTodoLocked(todo))
			continue
		}
		nonReadyIDs = append(nonReadyIDs, Todo{ID: todo.ID, PlanID: todo.PlanID, Agents: slices.Clone(todo.Agents)})
		phase := strings.TrimSpace(string(todo.Phase))
		if !todoHasActiveAgent(*todo) && !todo.planPending && (phase == "" || todo.Phase == assistantwire.TaskPhaseWaiting) {
			out.restOrExternalCount++
		}
	}
	s.todos.mu.RUnlock()

	if out.openCount == 0 {
		return out
	}
	for _, todo := range nonReadyIDs {
		if autopullPendingHasTodoCard(pending, todo) {
			out.hasPendingDecision = true
			break
		}
	}
	for _, todo := range candidates {
		if autopullPendingHasTodoCard(pending, todo) {
			out.hasPendingDecision = true
		}
		if ok, qd := s.autopullTodoEligible(ctx, cfg, admCfg, dir, dirActive, dirPick, todo, sessionsByMachine, sessionReadOK, headroomByMachine, pending, qSnap, now); ok {
			out.ready = append(out.ready, todo)
		} else if qd != nil {
			out.quotaBlockedCount++
			out.quotaDetail = autopull.PickEarliestQuotaDetail(out.quotaDetail, qd)
		} else {
			out.restOrExternalCount++
		}
	}
	if len(out.ready) > 1 {
		boostOn := prioritizeOwnerRequestsOf(cfg)
		slices.SortFunc(out.ready, func(a, b Todo) int {
			return autonomy.CompareBacklogPriority(boostOn, a.OwnerRequested, a.OwnerPriorityOverride, a.Priority, a.CreatedAt, a.ID,
				b.OwnerRequested, b.OwnerPriorityOverride, b.Priority, b.CreatedAt, b.ID)
		})
	}
	return out
}

func (s *Service) directionHasOwnerBoostedReady(dirID string, cfg Settings, now time.Time) bool {
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	for _, todo := range s.todos.todos {
		if todo != nil && todo.OwnerRequested && !todo.OwnerPriorityOverride &&
			todoMatchesSupervisorDirection(*todo, dirID, dirID, cfg.Leaders) &&
			autopullTodoStructurallyReady(*todo, cfg.OrchestrationPolicy, now) {
			return true
		}
	}
	return false
}

func autopullTodoStructurallyReady(t Todo, policy string, now time.Time) bool {
	if t.DoneAt != nil || t.Cancelled() || t.StartError != "" ||
		t.isConcern() || isAskTodo(t.ID) || strings.TrimSpace(t.MergedInto) != "" ||
		strings.TrimSpace(string(t.Phase)) != "" || todoHasActiveAgent(t) || t.planPending ||
		(t.SomedayUntil != nil && t.SomedayUntil.After(now)) || t.ItemType == db.ItemTypePersonal ||
		strings.TrimSpace(t.WaitingKind) != "" || strings.TrimSpace(t.WaitingOn) != "" ||
		(t.WaitState != nil && (t.WaitState.WaitingOn != "" || strings.TrimSpace(t.WaitState.Reason) != "" || (!t.WaitState.Until.IsZero() && t.WaitState.Until.After(now)))) ||
		(t.Supervision != nil && (t.Supervision.parking() != nil || t.Supervision.Waits != nil || strings.TrimSpace(t.Supervision.State) != "")) ||
		(t.Delivery != nil && t.Delivery.held()) || t.ExternalRun != nil ||
		t.Responsible != nil || t.Audience == db.AudienceHuman || t.Thread != nil || t.Source != nil || strings.TrimSpace(t.InboxItem) != "" {
		return false
	}
	return !autopullTodoCategoryOrTextBlocked(t, policy)
}

func autopullTodoCategoryOrTextBlocked(t Todo, policy string) bool {
	texts := []string{t.Title, t.Notes}
	if t.Brief != nil {
		texts = append(append(texts, t.Brief.Goal, t.Brief.Reason), t.Brief.Criteria...)
	}
	if t.Supervision != nil {
		texts = append(texts, t.Supervision.DoneWhen...)
		for _, c := range t.Supervision.Criteria {
			texts = append(texts, c.Criterion)
		}
	}
	return autopull.CategoryBlocked(string(t.CategoryID)) || autopull.MatchesRiskPhrase(policy, texts...)
}

func (s *Service) autopullTodoPolicyOrSpacesBlocked(ctx context.Context, machine string, todo Todo) bool {
	if s.todoPolicyBlocked(ctx, machine, todo) || driftTrackPolicyBlocked(s.todoPolicy(ctx, todo)) {
		return true
	}
	for _, sp := range todo.Spaces {
		if driftTrackPolicyBlocked(s.trackPolicy(ctx, sp.Space)) {
			return true
		}
		if mapped := identity.SpaceAt(sp.Space); mapped != "" && driftTrackPolicyBlocked(s.trackPolicy(ctx, mapped)) {
			return true
		}
	}
	if convID := strings.TrimSpace(todo.ConversationID); convID != "" {
		convMachine := cmp.Or(s.conversationMachine(ctx, convID, ""), machine)
		if s.autopullLeaderPolicyBlocked(ctx, convMachine, convID) {
			return true
		}
	}
	return false
}

func (s *Service) autopullAncestorsBlocked(ctx context.Context, machine string, todo Todo, pending autopull.PendingSnapshot, now time.Time) bool {
	parentID := strings.TrimSpace(todo.PartOf)
	if parentID == "" {
		return false
	}
	visited := map[string]bool{}
	if todo.ID != "" {
		visited[todo.ID] = true
	}
	for depth := 0; parentID != ""; depth++ {
		if depth >= autopullMaxAncestorDepth || visited[parentID] {
			return true
		}
		visited[parentID] = true
		anc, ok := s.todoNow(parentID)
		if !ok || anc.DoneAt != nil || anc.Cancelled() || strings.TrimSpace(anc.MergedInto) != "" ||
			(anc.SomedayUntil != nil && anc.SomedayUntil.After(now)) ||
			(anc.Phase != "" && anc.Phase != assistantwire.TaskPhaseWorking) ||
			anc.ItemType == db.ItemTypePersonal || anc.Audience == db.AudienceHuman || anc.ExternalRun != nil ||
			strings.TrimSpace(anc.WaitingKind) != "" || strings.TrimSpace(anc.WaitingOn) != "" ||
			(anc.WaitState != nil && (anc.WaitState.WaitingOn != "" || strings.TrimSpace(anc.WaitState.Reason) != "" || (!anc.WaitState.Until.IsZero() && anc.WaitState.Until.After(now)))) ||
			(anc.Supervision != nil && (anc.Supervision.parking() != nil || anc.Supervision.Waits != nil || strings.TrimSpace(anc.Supervision.State) != "")) ||
			(anc.Delivery != nil && anc.Delivery.held()) ||
			autopullPendingHasTodoCard(pending, anc) || autopullTodoCategoryOrTextBlocked(anc, s.settings(ctx).OrchestrationPolicy) || s.autopullTodoPolicyOrSpacesBlocked(ctx, machine, anc) {
			return true
		}
		parentID = strings.TrimSpace(anc.PartOf)
	}
	return false
}

func (s *Service) autopullTodoEligible(ctx context.Context, cfg Settings, admCfg AdmissionSettings, dir autopullDirection, dirActive int, dirPick models.ModelPick, todo Todo, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, headroomByMachine map[string]bool, pending autopull.PendingSnapshot, qSnap *autopull.QuotaSnapshot, now time.Time) (bool, *assistantwire.SelfCheckAutopullQuotaLimitDetail) {
	if autopullPendingHasTodoCard(pending, todo) || s.autopullAncestorsBlocked(ctx, dir.machine, todo, pending, now) || s.autopullTodoPolicyOrSpacesBlocked(ctx, dir.machine, todo) {
		return false, nil
	}
	if proj := strings.TrimSpace(todo.Project); proj != "" {
		if projCap, ok := admCfg.DirectionCapByProject[proj]; ok && projCap > 0 && dirActive >= projCap {
			return false, nil
		}
	}
	if todo.PlanID != "" {
		p, err := s.loadPlan(ctx, todo.PlanID)
		if err != nil || p.State == planOpen {
			return false, nil
		}
	}
	task, err := s.readinessPlan(ctx, todo)
	if err != nil || task.Queue != nil {
		return false, nil
	}
	poolTask := task
	if poolTask.Pool != "" && s.execPools != nil {
		if err := s.applyTaskPool(ctx, &poolTask); err != nil {
			return false, nil
		}
		lim := s.withPoolLimit(ctx, admissionLimits{}, poolTask.Pool, cmp.Or(poolTask.Launcher, dirPick.Launcher, s.launcherNow(ctx), cfg.Launcher))
		for _, g := range lim.Groups {
			if g.Cap() > 0 && s.autopullGroupActive(g, sessionsByMachine, sessionReadOK)+s.groupClaims(g.Name()) >= g.Cap() {
				return false, nil
			}
		}
	}
	admEnabled := admCfg.Enabled == nil || *admCfg.Enabled
	targetLauncher := strings.TrimSpace(cmp.Or(poolTask.Launcher, dirPick.Launcher, s.launcherNow(ctx), cfg.Launcher))
	if admEnabled && len(admCfg.LauncherGroups) > 0 && targetLauncher != "" {
		if g, ok := models.LauncherGroupOf(admCfg.LauncherGroups, targetLauncher); ok && g.Cap > 0 && s.autopullGroupActive(admissionline.GroupCapOf(g), sessionsByMachine, sessionReadOK)+s.groupClaims(g.Name) >= g.Cap {
			return false, nil
		}
	}
	boundMachine := autopull.BoundMachine(poolTask.Machine, dirPick.MachineID, dir.boundMachine)
	if boundMachine != "" && !headroomByMachine[s.canonical(boundMachine)] {
		return false, nil
	}
	readiness, err := s.readTodoReadiness(ctx, todo, task, false)
	if err != nil || !readiness.ready() {
		return false, nil
	}
	if st, ok := s.store().(interface {
		TodoDispatchBlockers(context.Context, string, db.TodoDispatchGate) ([]db.TodoBlockerRow, error)
	}); ok && todo.ID != "" {
		blockers, err := st.TodoDispatchBlockers(ctx, todo.ID, s.todoDispatchGate(ctx, task))
		if err != nil || len(blockers) > 0 {
			return false, nil
		}
	}
	if blocked, qd := s.autopullTaskQuotaCheck(ctx, qSnap, cmp.Or(boundMachine, dir.machine), poolTask, dirPick, targetLauncher); blocked {
		return false, qd
	}
	return true, nil
}

func autopullInQuietHours(cfg Settings, now time.Time) (string, bool) {
	return autopull.InQuietHours(cfg.todosV2QuietHours(), zoneOf(cfg.Timezone), now)
}

func (s *Service) autopullDirectionBoundRepos(ctx context.Context, dir autopullDirection) autopull.BoundRepos {
	var eng *kb.Engine
	if dir.project != "" && s.knowledge != nil {
		if e, err := s.knowledge.Get(ctx); err == nil {
			eng = e
		}
	}

	leaders := s.settings(ctx).Leaders
	s.todos.mu.RLock()
	var todoIDs []string
	for _, t := range s.todos.todos {
		if t == nil || t.Cancelled() || t.isConcern() || t.ItemType == db.ItemTypePersonal || !todoMatchesSupervisorDirection(*t, dir.id, dir.id, leaders) {
			continue
		}
		if t.ID != "" {
			todoIDs = append(todoIDs, t.ID)
		}
	}
	s.todos.mu.RUnlock()

	var rows []repository.TaskRepository
	if len(todoIDs) > 0 {
		slices.Sort(todoIDs)
		if batchStore, ok := s.store().(todoRepositoryBatchStore); ok {
			if byTodo, err := batchStore.ListTodoRepositories(ctx, todoIDs); err == nil {
				for _, id := range todoIDs {
					rows = append(rows, byTodo[id]...)
				}
			}
		} else if repoStore, ok := s.store().(todoRepositoryStore); ok {
			limit := min(len(todoIDs), 50)
			for _, id := range todoIDs[:limit] {
				if set, err := repoStore.TodoRepositories(ctx, id); err == nil {
					rows = append(rows, set.Repositories...)
				}
			}
		}
	}
	var catalog repository.Catalog
	catalogOK := false
	if len(rows) > 0 {
		if doc, err := s.repositoryDocument(ctx); err == nil {
			catalog = doc.taskCatalog()
			catalogOK = true
		}
	}
	return autopull.CollectBoundRepos(eng, dir.project, rows, catalogOK, catalog)
}

func (s *Service) autopullDirectionLessons(ctx context.Context, dir autopullDirection) []string {
	if dir.project == "" || s.knowledge == nil {
		return nil
	}
	e, err := s.knowledge.Get(ctx)
	if err != nil || e == nil {
		return nil
	}
	return autopull.DirectionLessons(e, dir.project)
}

func (s *Service) autopullReplenishCapacityCheck(ctx context.Context, cfg Settings, admCfg AdmissionSettings, dir autopullDirection, dirPick models.ModelPick, boundRepos autopull.BoundRepos, sessionsByMachine map[string]map[string]proto.Session, sessionReadOK map[string]bool, headroomByMachine map[string]bool, qSnap *autopull.QuotaSnapshot) (assistantwire.SelfCheckAutopullOutcome, *assistantwire.SelfCheckAutopullQuotaLimitDetail) {
	boundMachine := autopull.BoundMachine(dirPick.MachineID, dir.boundMachine)
	if (boundMachine != "" && !headroomByMachine[s.canonical(boundMachine)]) || !boundRepos.HasReachableHeadroom(s.canonical, headroomByMachine) {
		return assistantwire.SelfCheckAutopullNoHeadroom, nil
	}
	admEnabled := admCfg.Enabled == nil || *admCfg.Enabled
	targetLauncher := strings.TrimSpace(cmp.Or(dirPick.Launcher, s.launcherNow(ctx), cfg.Launcher))
	if admEnabled && len(admCfg.LauncherGroups) > 0 && targetLauncher != "" {
		if g, ok := models.LauncherGroupOf(admCfg.LauncherGroups, targetLauncher); ok && g.Cap > 0 && s.autopullGroupActive(admissionline.GroupCapOf(g), sessionsByMachine, sessionReadOK)+s.groupClaims(g.Name) >= g.Cap {
			return assistantwire.SelfCheckAutopullNoHeadroom, nil
		}
	}
	targetRuntime := ""
	if targetLauncher == dirPick.Launcher {
		targetRuntime = dirPick.Runtime
	}
	if blocked, qd := qSnap.Check(s.autopullQuotaTarget(ctx, qSnap, cmp.Or(boundMachine, dir.machine), targetLauncher, dirPick.Model, targetRuntime, "")); blocked {
		return assistantwire.SelfCheckAutopullQuotaLimit, qd
	}
	return "", nil
}

func (s *Service) autopullReplenishQuality(ctx context.Context, dirID string, now time.Time) autopull.QualityState {
	if dirID == "" {
		return s.autopull.ComputeQuality("", nil, now)
	}
	s.autopull.EnsureReplenishLoaded(ctx, s.store(), s.logf)
	leaders := s.settings(ctx).Leaders
	s.todos.mu.RLock()
	var records []autopull.QualityRecord
	for _, t := range s.todos.todos {
		if t == nil || t.isConcern() || !todoMatchesSupervisorDirection(*t, dirID, dirID, leaders) {
			continue
		}
		var supUpdated time.Time
		if t.Supervision != nil {
			supUpdated = t.Supervision.UpdatedAt
		}
		records = append(records, autopull.NewQualityRecord(
			t.ID,
			t.DoneAt != nil && !t.Cancelled() && t.DoneBy != db.DoneByCancelled && t.StartError == "",
			autopull.HasReplenishMarker(t.Notes),
			t.Cancelled() || t.CancelledAt != nil || t.DoneBy == db.DoneByCancelled || t.StartError != "" || (t.Supervision != nil && (t.Supervision.State == reviewCancelled || t.Supervision.State == reviewParked)) || (t.SomedayUntil != nil && t.SomedayUntil.After(now)),
			t.CancelledAt, t.DoneAt, supUpdated, t.UpdatedAt, t.CreatedAt,
		))
	}
	s.todos.mu.RUnlock()
	return s.autopull.ComputeQuality(dirID, records, now)
}

func (s *Service) collectSelfCheckAutopullStatus(ctx context.Context, until time.Time) *assistantwire.SelfCheckAutopullStatus {
	return s.autopullStatusWithOldestReady(ctx, until, nil)
}

func (s *Service) autopullStatusWithOldestReady(ctx context.Context, until time.Time, oldestReady map[string]time.Time) *assistantwire.SelfCheckAutopullStatus {
	if ctx.Err() != nil {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, autopull.SelfCheckTimeout)
	defer cancel()

	cfg := s.settings(sctx)
	supMode := s.supervisionMode(sctx)
	standby := s.hello(sctx).Assistant.Standby
	enabled := autopullIdleDirectionsOf(cfg)
	replenishEnabled := autopullReplenishIdleDirectionsOf(cfg)
	activeMode := cfg.autopullIdleDirectionsActive() && autopull.SupervisionAllowsIdle(supMode) && !standby
	replenishActive := cfg.autopullReplenishIdleDirectionsActive() && autopull.SupervisionAllowsReplenish(supMode) && !standby
	replenishStateLoaded := s.autopull.EnsureReplenishLoaded(sctx, s.store(), s.logf)

	snap := s.autopull.StatusSnapshot()
	out := autopull.NewStatusShell(enabled, replenishEnabled, activeMode, replenishActive, replenishStateLoaded, orchestrationPolicyOf(cfg), supMode, snap)

	dirs, loaded := s.autopullActiveDirections(sctx, cfg)
	if !loaded {
		out.Unknown = true
		return out
	}
	if len(dirs) == 0 {
		return out
	}

	todosOK := true
	if err := s.ensureTodosLoaded(sctx); err != nil {
		s.logf("self_check: autopull load todos: %v", err)
		out.Unknown = true
		todosOK = false
	}

	admCfg := s.admissionSettings(sctx)
	devices := s.devices(sctx)
	reachable := autopull.ReachableDevices(devices, s.canonical)
	sessionsByMachine, sessionReadOK := s.autopullMachineSessions(sctx, devices)
	headroomByMachine := s.autopullMachineHeadroomMap(sctx, admCfg, devices, sessionsByMachine, sessionReadOK)
	pending := s.autopullPendingCards()
	present := s.ownersPresent(until)
	qSnap := s.autopullQuotaSnapshot(sctx, until, sessionsByMachine)
	var liveQuotaDetail *assistantwire.SelfCheckAutopullQuotaLimitDetail
	hasLiveQuota, hasLiveWakeable, hasUnknownDir := false, false, out.Unknown

	rows := make([]assistantwire.SelfCheckAutopullDirection, 0, len(dirs))
	for _, dir := range dirs {
		if sctx.Err() != nil {
			out.Unknown, hasUnknownDir = true, true
			break
		}
		effectiveCap := autopull.EffectiveCap(s.directionCap(sctx, dir.id, dir.project, admCfg))
		if s.autopullLeaderPolicyBlocked(sctx, dir.machine, dir.id) {
			rows = append(rows, autopull.PolicyBlockedRow(dir.id, dir.name, effectiveCap, activeMode, snap))
			continue
		}

		active := s.autopullDirectionActive(sctx, dir.id, sessionsByMachine, sessionReadOK)
		dirPick, _, pickErr := s.models().ReadModelPick(sctx, dir.machine, dir.id)
		var classified autopullDirectionTodos
		canonDirMachine := s.canonical(dir.machine)
		dirQuotaBlocked, dirQuotaDetail := false, (*assistantwire.SelfCheckAutopullQuotaLimitDetail)(nil)
		if pickErr != nil {
			hasUnknownDir = true
		} else {
			if todosOK {
				classified = s.classifyAutopullDirectionTodos(sctx, cfg, admCfg, dir, active, dirPick, sessionsByMachine, sessionReadOK, headroomByMachine, pending, qSnap, until)
			}
			dirQuotaBlocked, dirQuotaDetail = qSnap.Check(s.autopullLeaderQuota(sctx, qSnap, cfg, dir.machine, dirPick, sessionsByMachine[canonDirMachine][dir.id]))
			if !dirQuotaBlocked && len(classified.ready) == 0 && classified.quotaBlockedCount > 0 {
				dirQuotaBlocked, dirQuotaDetail = true, classified.quotaDetail
			}
		}
		if oldestReady != nil {
			for _, t := range classified.ready {
				if at := oldestReady[dir.id]; !t.CreatedAt.IsZero() && (at.IsZero() || t.CreatedAt.Before(at)) {
					oldestReady[dir.id] = t.CreatedAt
				}
			}
		}
		boundRepos := s.autopullDirectionBoundRepos(sctx, dir)
		quality := s.autopullReplenishQuality(sctx, dir.id, until)
		_, online := reachable[canonDirMachine]
		leaderStatus := s.autopullLeaderStatus(sctx, dir.machine, dir.id, sessionsByMachine, sessionReadOK, pending, present)
		row, liveOutcome := autopull.BuildDirectionRowWithLive(
			autopull.NewDirectionStatusInput(dir.id, dir.name, until).
				WithInventory(active, effectiveCap, len(classified.ready), classified.openCount, classified.restOrExternalCount, classified.hasPendingDecision).
				WithRepoAndQuality(boundRepos.Count(), quality).
				WithMode(activeMode, replenishEnabled, replenishActive, replenishStateLoaded).
				WithSnapshot(snap).
				WithHealth(len(reachable) > 0, dirQuotaBlocked, len(headroomByMachine) > 0, online, sessionReadOK[canonDirMachine], leaderStatus, pickErr != nil, func() assistantwire.SelfCheckAutopullOutcome {
					outc, qd := s.autopullReplenishCapacityCheck(sctx, cfg, admCfg, dir, dirPick, boundRepos, sessionsByMachine, sessionReadOK, headroomByMachine, qSnap)
					if outc == assistantwire.SelfCheckAutopullQuotaLimit {
						dirQuotaDetail = autopull.PickEarliestQuotaDetail(dirQuotaDetail, qd)
					}
					return outc
				}),
		)
		rows = append(rows, row)
		if liveOutcome == assistantwire.SelfCheckAutopullQuotaLimit {
			hasLiveQuota = true
			liveQuotaDetail = autopull.PickEarliestQuotaDetail(liveQuotaDetail, dirQuotaDetail)
		} else if liveOutcome == assistantwire.SelfCheckAutopullNotYetSwept {
			hasLiveWakeable = true
		}
	}
	out.QuotaLimitDetail = autopull.ResolveStatusQuotaDetail(activeMode, out.LastSweepOutcome, until, snap, liveQuotaDetail, hasLiveQuota, hasLiveWakeable, hasUnknownDir)
	autopull.SortDirections(rows)
	out.Directions = rows
	return out
}
