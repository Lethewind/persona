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

	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic cross-machine failover (#15119): moves main, leaders, and default routines when a computer stays offline.

const (
	defaultMachineFallbackMinutes = 10
	minMachineFallbackMinutes     = 1
	maxMachineFallbackMinutes     = 1440
	maxMachineFallbacks           = 8
	machineFallbackKeep           = 7 * 24 * time.Hour
	machineFallbackSweepTimeout   = 2 * time.Minute
)

func machineFallbacksOf(v Settings) []string {
	return cleanMachineFallbacks(v.MachineFallbacks)
}

func cleanMachineFallbacks(names []string) []string {
	var out []string
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

func machineFallbackMinutesOf(v Settings) int {
	if v.MachineFallbackMinutes != nil && *v.MachineFallbackMinutes >= minMachineFallbackMinutes && *v.MachineFallbackMinutes <= maxMachineFallbackMinutes {
		return *v.MachineFallbackMinutes
	}
	return defaultMachineFallbackMinutes
}

func machineFallbackThreshold(v Settings) time.Duration {
	return time.Duration(machineFallbackMinutesOf(v)) * time.Minute
}

// A logical root may look online through its active segment. Only the physical
// link is evidence of an outage. Reachable can lead Online on reconnect.
func (s *Service) machineLink(ctx context.Context, machine string) (online, reachable, known bool) {
	if pd := s.logicalHistory().PhysicalDevices(); pd != nil {
		m, ok := pd.Summary(machine)
		return m.Online, m.Reachable, ok
	}
	d, ok := s.device(ctx, machine)
	return d.Online, d.Reachable, ok
}

func (s *Service) machinePhysicallyOnline(ctx context.Context, machine string) bool {
	if machine == "" {
		return false
	}
	if pd := s.logicalHistory().PhysicalDevices(); pd != nil {
		if m, ok := pd.Summary(machine); ok {
			return m.Online
		}
	}
	if d, ok := s.device(ctx, machine); ok {
		return d.Online || d.Reachable
	}
	return false
}

func (s *Service) machinePhysicallyOffline(ctx context.Context, machine string) bool {
	if machine == "" {
		return false
	}
	if pd := s.logicalHistory().PhysicalDevices(); pd != nil {
		if m, ok := pd.Summary(machine); ok {
			return !m.Online
		}
	}
	if d, ok := s.device(ctx, machine); ok {
		return !d.Online && !d.Reachable
	}
	return false
}

func (s *Service) isFailoverEligibleOffline(ctx context.Context, machine, sid string) bool {
	return slices.ContainsFunc(s.machineFallbackConversations(ctx), func(pair [2]string) bool {
		return pair[1] == sid && s.physicalSameMachine(pair[0], machine)
	})
}

// A covered page alone says nothing about the end of the transcript.
// Bind the outage to the physical segment's generation and proven tail.
func (s *Service) machineFallbackEvidence(ctx context.Context, machine, id string, c *db.LogicalConversation, now time.Time) (convswitch.ConversationSwitchMachineFallback, bool) {
	var mf convswitch.ConversationSwitchMachineFallback
	source := logwire.Segment{MachineID: machine, SessionID: id}
	if c != nil {
		active, ok := c.Active()
		if !ok || c.Deleted || active.MachineID == "" || active.SessionID == "" {
			return mf, false
		}
		source = active
	}
	online, reachable, known := s.machineLink(ctx, source.MachineID)
	if !known {
		return mf, false
	}
	if online || reachable {
		s.noteNodeOnline(source.MachineID, now)
		return mf, false
	}
	since, tracked := s.nodeOfflineSince(source.MachineID)
	if !tracked {
		s.noteNodeOffline(source.MachineID, now)
		return mf, false
	}
	hs, ok := s.store().(conversationHistoryStore)
	if !ok || now.Sub(since) < machineFallbackThreshold(s.settings(ctx)) {
		return mf, false
	}
	mf.SourceMachine, mf.OfflineSince = source.MachineID, since.UTC()
	h, err := hs.ConversationHistory(ctx, source.MachineID, source.SessionID)
	if err != nil {
		return mf, false
	}
	if h == nil {
		return mf, s.logicalHistory().IsZeroTurnPreparedSegment(ctx, c, source)
	}
	if h.History == "" || source.SourceHistory != "" && source.SourceHistory != h.History || h.Revision < source.SourceRevision {
		return mf, false
	}
	if h.TailSeq == nil || *h.TailSeq != 0 && !logread.Covers(h.Coverage, 0, *h.TailSeq) {
		return mf, false
	}
	mf.History, mf.TailSeq = h.History, *h.TailSeq
	return mf, true
}

func (s *Service) machineFallbackValid(ctx context.Context, machine, id string, c *db.LogicalConversation, p logicalSwitchRequest) bool {
	mf := p.MachineFallback
	onTarget := func(name string) bool { return s.physicalSameMachine(name, p.MachineID) }
	if mf == nil || mf.TargetMachine != p.MachineID || !s.isFailoverEligibleOffline(ctx, machine, id) ||
		!slices.ContainsFunc(machineFallbacksOf(s.settings(ctx)), onTarget) || onTarget(mf.SourceMachine) {
		return false
	}
	_, reachable, ok := s.machineLink(ctx, p.MachineID)
	if !ok || !reachable {
		return false
	}
	current, ok := s.machineFallbackEvidence(ctx, machine, id, c, time.Now())
	return ok && current.SourceMachine == mf.SourceMachine && current.OfflineSince.Equal(mf.OfflineSince) &&
		current.History == mf.History && current.TailSeq == mf.TailSeq
}

func (s *Service) machineFallbackReady(ctx context.Context, c *db.LogicalConversation, p logicalSwitchRequest) bool {
	target, err := s.logicalTarget(ctx, p.MachineID, p.Launcher)
	if err != nil || !target.SupervisionPolicy {
		return false
	}
	_, bad := s.models().LauncherUnusable(ctx, p.MachineID, p.Launcher)
	return !bad && s.machineFallbackValid(ctx, c.MachineID, c.SessionID, c, p)
}

func (s *Service) cancelMachineFallback(ctx context.Context, st logicalhistory.LogicalSwitchStore, c *db.LogicalConversation) error {
	op := c.Switch
	cancelled, err := st.CancelConversationSwitch(ctx, c.MachineID, c.SessionID, op.OperationID, op.ExpectedEpoch, "machine failover conditions changed")
	if cancelled {
		s.afterLogicalSwitchCancel(ctx, st, c.MachineID, c.SessionID)
	}
	return err
}

// machineFallbackConversations returns the logical (machine, session) pairs protected by automatic
// cross-machine failover: the main conversation and active direction leaders.
func (s *Service) machineFallbackConversations(ctx context.Context) [][2]string {
	cfg := s.settings(ctx)
	var out [][2]string
	add := func(machine, sid string) {
		pair := [2]string{machine, sid}
		if machine != "" && sid != "" && !slices.Contains(out, pair) {
			out = append(out, pair)
		}
	}
	add(cfg.mainRouteMachine(), cfg.Main)
	for _, leader := range s.supervisors(ctx).ActiveIDs(ctx) {
		if d := s.directionOf(leader); d != nil && d.Outside != nil {
			continue
		}
		add(s.directionMachine(ctx, cfg, leader), leader)
	}
	return out
}

// Prefer the current launcher, then the configured and discovered alternatives.
func (s *Service) machineFallbackLauncher(ctx context.Context, machine, preferred string, cfg Settings) (launcher, passed string) {
	candidates := s.models().MachineFallbackCandidates(ctx, machine, preferred, cfg.Launcher, limitFallbacksOf(cfg))
	return s.compatibleFallbackLauncher(ctx, machine, candidates, false)
}

func (s *Service) compatibleFallbackLauncher(ctx context.Context, machine string, candidates []string, newSpace bool) (launcher, passed string) {
	var skipped []string
	for _, name := range candidates {
		if name == "" || proto.IsExternalLauncher(name) || newSpace && s.models().ModelPickRefusal(ctx, machine, name, s.lang(ctx), true) != nil {
			continue
		}
		if h, found := s.models().LauncherHealth(ctx, machine, name); found && h.Unusable() {
			skipped = append(skipped, name+": "+cmp.Or(h.Kind, h.State))
			continue
		}
		target, err := s.logicalTarget(ctx, machine, name)
		if err != nil {
			skipped = append(skipped, name+": "+err.Error())
			continue
		}
		if !target.SupervisionPolicy {
			skipped = append(skipped, name+": no supervision policy")
			continue
		}
		return name, strings.Join(skipped, "; ")
	}
	return "", strings.Join(skipped, "; ")
}

// Only the main conversation and internal leaders can authorize automatic failover.
func (s *Service) machineFallbackSweep(ctx context.Context, now time.Time) {
	cfg := s.settings(ctx)
	backups := machineFallbacksOf(cfg)
	st, ok := s.store().(logicalhistory.LogicalSwitchStore)
	if !ok || len(backups) == 0 || !s.segmentsEnabled(ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, machineFallbackSweepTimeout)
	defer cancel()
	for _, pair := range s.machineFallbackConversations(ctx) {
		machine, id := pair[0], pair[1]
		c, err := s.physicalLogicalConversation(ctx, st, machine, id)
		if err != nil || c != nil && (c.Switch != nil || c.SessionID != id || !s.physicalSameMachine(c.MachineID, machine)) {
			continue
		}
		// An absorbed machine name can authorize a root, but the batch and wakes need its durable key.
		epoch := int64(1)
		if c != nil {
			machine, epoch = c.MachineID, c.Epoch
		}
		evidence, ok := s.machineFallbackEvidence(ctx, machine, id, c, now)
		if !ok {
			continue
		}
		row, known := s.session(ctx, machine, id)
		if row.IsDeleted() || known && (!row.Assistant || row.PaneID != "") {
			continue
		}
		if !known {
			row = proto.Session{MachineID: machine, SessionID: id, Assistant: true, Launcher: cfg.Launcher, PermissionMode: cmp.Or(cfg.DefaultPermissionMode, "default")}
		}
		before := models.ExecutionNow(machine, row, c)
		if before.Machine != evidence.SourceMachine || proto.IsAgyAccountLauncher(before.Launcher) {
			continue
		}
		source := convswitch.ConversationSwitchItem{Machine: machine, ConversationID: id, Before: before, ExpectedEpoch: epoch}
		sw := s.convswitch()
		state, err := sw.Refresh(ctx)
		if err != nil {
			s.logf("machine fallback %s/%s: %v", machine, short(id), err)
			continue
		}
		intent := convswitch.MachineIntent(source, backups, now, evidence)
		err = sw.SubmitIntent(ctx, &state, intent, func(to *models.ConversationExecution) error {
			_, reachable, ok := s.machineLink(ctx, to.Machine)
			if !ok || !reachable || s.physicalSameMachine(to.Machine, before.Machine) {
				return errors.New("unreachable backup")
			}
			launcher, why := s.machineFallbackLauncher(ctx, to.Machine, before.Launcher, cfg)
			if launcher == "" {
				return errors.New(cmp.Or(why, "no compatible launcher"))
			}
			to.Launcher = launcher
			return nil
		})
		if err != nil {
			s.logf("machine fallback %s/%s: %v", machine, short(id), err)
			if errors.Is(err, convswitch.ErrMachineFallbackRateLimited) {
				break
			}
		}
	}
}

// settleMachineFallbacks wakes queued undelivered and relay messages once a failover batch
// finishes switching, and prunes old settled failover batches.
func (s *Service) settleMachineFallbacks(ctx context.Context, state *convswitch.ConversationSwitchState, now time.Time) bool {
	changed := false
	for i := range state.Batches {
		b := &state.Batches[i]
		mf := b.MachineFallback
		if mf == nil || mf.Drained || !convswitch.ItemsSettled(b.Items) {
			continue
		}
		for _, item := range b.Items {
			if item.Outcome == convswitch.Switched {
				s.keptMessages().WakeFor(item.Machine, item.ConversationID)
				s.wakeRelaysFor(item.Machine, item.ConversationID)
			}
		}

		mf.Drained = true
		changed = true
	}
	if pruneMachineFallbacks(state, now) {
		changed = true
	}
	return changed
}

func pruneMachineFallbacks(state *convswitch.ConversationSwitchState, now time.Time) bool {
	before := len(state.Batches)
	state.Batches = slices.DeleteFunc(state.Batches, func(b convswitch.ConversationSwitchBatch) bool {
		return b.MachineFallback != nil && b.MachineFallback.Drained && now.Sub(b.CreatedAt) > machineFallbackKeep && convswitch.ItemsSettled(b.Items)
	})
	return len(state.Batches) != before
}

// wakeRelaysFor clears delivery backoff for sid and immediately drains its queued relay messages
// after a cross-machine failover rebind.
func (s *Service) wakeRelaysFor(machine, sid string) {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(context.Background()) || len(b.st.Queue[sid]) == 0 {
		b.mu.Unlock()
		return
	}
	delete(b.failedAt, sid)
	delete(b.msgFailedAt, sid)
	delete(b.stuck, sid)
	delete(b.roleChange, sid)
	b.mu.Unlock()
	row := proto.Session{MachineID: machine, SessionID: sid, Assistant: true, Status: proto.StatusIdle, State: proto.StateIdle}
	if s.devs != nil {
		rows, _ := s.devs.Sessions(machine)
		for _, r := range rows {
			if r.SessionID == sid {
				row = r
				break
			}
		}
	}
	s.drainRelays(machine, []proto.Session{row})
}

// machineFallbackScheduleMachine returns a backup computer for an unbound default scheduled
// routine when defMachine has been offline past assistant.machine_fallback_minutes.
func (s *Service) machineFallbackScheduleMachine(ctx context.Context, defMachine string, now time.Time) string {
	cfg := s.settings(ctx)
	fallbacks := machineFallbacksOf(cfg)
	if len(fallbacks) == 0 || defMachine == "" {
		return defMachine
	}
	if !s.machinePhysicallyOffline(ctx, defMachine) {
		return defMachine
	}
	offlineAt, tracked := s.nodeOfflineSince(defMachine)
	if !tracked || now.Sub(offlineAt) < machineFallbackThreshold(cfg) {
		return defMachine
	}
	for _, cand := range fallbacks {
		if cand == "" || cand == defMachine {
			continue
		}
		if s.machinePhysicallyOnline(ctx, cand) {
			return cand
		}
	}
	return defMachine
}

// ---- assistant.machine_fallbacks and assistant.machine_fallback_minutes in persona_settings ----

func (s *Service) getMachineFallbacks(ctx context.Context) (string, error) {
	var b strings.Builder
	cfg := s.settings(ctx)
	if now := machineFallbacksOf(cfg); len(now) == 0 {
		b.WriteString("now: [] (off: automatic cross-machine failover is disabled)\n")
	} else {
		raw, _ := json.Marshal(now)
		fmt.Fprintf(&b, "now: %s (threshold: %d minutes)\n", raw, machineFallbackMinutesOf(cfg))
	}
	devs := s.devices(ctx)
	if len(devs) > 0 {
		b.WriteString("available computers:\n")
		for _, d := range devs {
			status := "offline"
			if d.Online || d.Reachable {
				status = "online"
			}
			fmt.Fprintf(&b, "- %s (%s, %s)\n", d.ID, cmp.Or(d.Name, d.ID), status)
		}
	}
	return b.String(), nil
}

func (s *Service) setMachineFallbacks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, i18n.Err("assistant-settings_tool.bad_machine_fallbacks")
	}
	value := cleanMachineFallbacks(names)
	if len(value) > maxMachineFallbacks {
		return nil, i18n.Err("assistant-settings_tool.bad_machine_fallbacks")
	}
	if len(value) > 0 {
		devs := s.devices(ctx)
		known := map[string]bool{}
		for _, d := range devs {
			known[d.ID] = true
		}
		for _, id := range value {
			if len(known) > 0 && !known[id] {
				return nil, i18n.Err("assistant-settings_tool.machine_fallback_unknown_machine", i18n.Args{"machine": id})
			}
		}
	}
	before := machineFallbacksOf(s.settings(ctx))
	if slices.Equal(before, value) {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.machine_fallbacks_unchanged")}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	savedMsg := i18n.T(s.lang(ctx), "assistant-settings_tool.machine_fallbacks_saved", i18n.Args{"value": settings.FormatFallbackList(s.lang(ctx), value)})
	namesByID := s.machineApprovalNames(ctx, append(slices.Clone(before), value...))
	show := func(l i18n.Lang, ids []string) string {
		names := make([]string, 0, len(ids))
		for _, id := range ids {
			names = append(names, namesByID[id])
		}
		if len(names) == 0 {
			return i18n.T(l, "assistant-settings_tool.none")
		}
		return strings.Join(names, " · ")
	}
	details, _ := json.Marshal(map[string][]string{"before": settings.NonNilStrings(before), "after": settings.NonNilStrings(value)})
	return &ownChange{
		preview:        &settingChangePreview{details: details},
		proposalDigest: settingProposalDigest("assistant.machine_fallbacks", "set", strings.Join(before, "\n"), strings.Join(value, "\n")),
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_machine_fallbacks", i18n.Args{"before": show(l, before), "after": show(l, value)})
		},
		cardDiff: func(l i18n.Lang) *settings.CardDiff {
			return settings.NewCardDiff(l, []settings.CardDiffGroup{{
				Title:  i18n.T(l, "assistant-settings_tool.title_machine_fallbacks"),
				Fields: []settings.CardDiffField{settings.DiffField(settings.DiffLabel(l, "order"), show(l, before), show(l, value))},
			}})
		},
		apply: func(ctx context.Context) (string, error) {
			if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MachineFallbacks = value; return nil }); err != nil {
				return "", err
			}
			s.settingsChanged(ctx)
			return savedMsg, nil
		}, reversible: s.settingsReversible(ctx, settings.NonNilStrings(before), settings.NonNilStrings(value), func(v Settings) any { return v.MachineFallbacks },
			func(v *Settings) error { v.MachineFallbacks = value; return nil }, savedMsg, nil)}, nil
}

func (s *Service) setMachineFallbackMinutes(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var minutes *int
	if err := json.Unmarshal(raw, &minutes); err != nil || minutes == nil || *minutes < minMachineFallbackMinutes || *minutes > maxMachineFallbackMinutes {
		return nil, i18n.Err("assistant-settings_tool.bad_machine_fallback_minutes")
	}
	value := *minutes
	before := machineFallbackMinutesOf(s.settings(ctx))
	if before == value {
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.machine_fallback_minutes_unchanged")}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	savedMsg := i18n.T(s.lang(ctx), "assistant-settings_tool.machine_fallback_minutes_saved", i18n.Args{"value": value})
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_machine_fallback_minutes", i18n.Args{"before": before, "after": value})
	}, apply: func(ctx context.Context) (string, error) {
		vCopy := value
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.MachineFallbackMinutes = &vCopy; return nil }); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return savedMsg, nil
	}, reversible: s.settingsReversible(ctx, before, value, func(v Settings) any { return v.MachineFallbackMinutes },
		func(v *Settings) error { vCopy := value; v.MachineFallbackMinutes = &vCopy; return nil }, savedMsg, nil)}, nil
}
