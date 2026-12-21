package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/autonomy"
	"github.com/nwverse/persona/server/internal/assistant/availability"
	"github.com/nwverse/persona/server/internal/assistant/convswitch"
	"github.com/nwverse/persona/server/internal/assistant/leaderdown"
	"github.com/nwverse/persona/server/internal/assistant/logicalhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A stopped Assistant conversation can continue on a backup and return once
// its original launcher recovers. Both switches wait for the first input.

const (
	// limitFallbackMinWait: a limit that resets sooner is waited out as before (continued a minute after the reset):
	// a switch costs a summary and a new process, and would come straight back.
	limitFallbackMinWait = 10 * time.Minute
	// After five confirmed non-deliveries the next input carries the summary.
	limitFallbackContinueTries = 5
	// limitFallbackKeep: how long a finished fallback and its restore stay in the switch state.
	limitFallbackKeep = 7 * 24 * time.Hour
	// maxLimitFallbacks: how many launchers assistant.limit_fallbacks may name.
	maxLimitFallbacks = 8
	// limitFallbackStartTimeout bounds a start: it reads the node's launchers and starts the switch.
	limitFallbackStartTimeout = 2 * time.Minute
)

// limitFallbacksOf is assistant.limit_fallbacks as it applies: trimmed, without repeats or blanks, in order.
func limitFallbacksOf(v Settings) []string {
	return models.CleanLimitFallbacks(v.LimitFallbacks)
}

// limitFallbackModelRoute reports a model this launcher cannot run, not an upstream outage that may recover on retry.
func limitFallbackModelRoute(sess proto.Session) bool {
	if strings.TrimSpace(sess.TurnError) == "" {
		sess.TurnError, sess.TurnErrorKind = latestTurnError(sess)
	}
	return sessionTurnErrorCode(sess) == proto.TurnErrorModelRoute && !turnErrorTransient(sess)
}

// Start a fallback only for a stopped turn with a long quota wait or a model the launcher cannot run.
func (s *Service) limitFallbackTurnSettled(ctx context.Context, machine, sid string) {
	if s.store() == nil {
		return
	}
	// As the node lists it, when the fleet is here (launcherLimitTurnSettled): session.get costs a pass over the list.
	sess, ok := s.nodeSession(machine, sid)
	if !s.fleetOn() {
		sess, ok = s.session(ctx, machine, sid)
	}
	if !ok {
		return
	}
	lim := limitOfTurn(sess)
	if lim.TurnError == "" && s.supervisionRoleOf(ctx, sid).IsLeader() { // clean turn re-arms the category key (Q2)
		s.supervise.mu.Lock()
		delete(s.supervise.sent, leaderdown.ID(machine, sid))
		s.supervise.mu.Unlock()
	}
	agy := proto.IsAgyAccountLauncher(sess.Launcher)
	reset, known := usageLimitReset(lim)
	now := time.Now()
	fb := convswitch.ConversationSwitchFallback{}
	switch {
	case known:
		if reset.Sub(now) < limitFallbackMinWait {
			return
		}
		fb.ResetsAt = reset.UTC()
	case sess.UpdatedAt.IsZero() || !limitFallbackModelRoute(sess) && !(agy && lim.TurnErrorKind == proto.TurnErrorUsageLimit):
		return
	default:
		fb.FailedTurnAt = sess.UpdatedAt.UTC()
	}
	if !s.limitFallbackEligible(ctx, machine, sid, sess) {
		return
	}
	v := s.settings(ctx)
	if !agy && !autonomy.LimitFallbacksOn(v.OrchestrationPolicy, v.LimitFallbacksOff, v.LimitFallbacks) {
		s.leaderDown().Started(ctx, machine, sid, sess, fb.ResetsAt, fb.FailedTurnAt, leaderdown.ReasonOff, "")
		return
	}
	s.limitFallbackStart(ctx, machine, sid, now, fb)
}

// tryGatewayFallback is called after the transient wake was cleared and the stopped work state was stored.
func (s *Service) tryGatewayFallback(ctx context.Context, machine string, c proto.Session) {
	if c.UpdatedAt.IsZero() {
		return
	}
	if v := s.settings(ctx); !autonomy.LimitFallbacksOn(v.OrchestrationPolicy, v.LimitFallbacksOff, v.LimitFallbacks) {
		s.leaderDown().Started(ctx, machine, c.SessionID, c, time.Time{}, c.UpdatedAt.UTC(), leaderdown.ReasonOff, "")
		return
	}
	s.limitFallbackStart(ctx, machine, c.SessionID, time.Now(), convswitch.ConversationSwitchFallback{FailedTurnAt: c.UpdatedAt.UTC()})
}

func (s *Service) limitFallbackStillStopped(ctx context.Context, machine, sid string, c proto.Session, fb convswitch.ConversationSwitchFallback) bool {
	if fb.FailedTurnAt.IsZero() {
		reset, known := usageLimitReset(limitOfTurn(c))
		return known && reset.Equal(fb.ResetsAt) && s.limitFallbackInScope(ctx, machine, sid, c)
	}
	if !s.limitFallbackEligible(ctx, machine, sid, c) {
		return false
	}
	failedAt := fb.FailedTurnAt
	route := limitFallbackModelRoute(c)
	agyQuota := proto.IsAgyAccountLauncher(c.Launcher) && limitOfTurn(c).TurnErrorKind == proto.TurnErrorUsageLimit
	if !c.UpdatedAt.Equal(failedAt) || c.Status != proto.StatusDone && c.Status != proto.StatusIdle || c.ReadOnlyReason != "" ||
		!turnErrorTransient(c) && !route && !agyQuota {
		return false
	}
	if e, ok := s.workEntry([2]string{machine, sid}); ok && (workRetiredForTurn(e.Work, failedAt) || e.Work.Deferred && sameTurn(c, e.TurnAt)) {
		return false
	}
	if agyQuota {
		return true
	}
	text, failing := gatewayOrUpstreamTurnFailure(c)
	if route {
		text, _ = latestTurnError(c)
		failing = text != ""
	}
	return failing && !modelretry.AccountExhausted(text)
}

// Initial admission and gateway retries require a stopped conversation.
func (s *Service) limitFallbackEligible(ctx context.Context, machine, sid string, sess proto.Session) bool {
	return !sess.Starting && sess.Status != proto.StatusWorking && !s.meetingTurnNow(machine, sid) &&
		s.limitFallbackInScope(ctx, machine, sid, sess)
}

func (s *Service) limitFallbackInScope(ctx context.Context, machine, sid string, sess proto.Session) bool {
	if !sess.Assistant || sess.PaneID != "" || sess.IsDeleted() || sess.HiddenByDirectory() || spaceOf(sess) != "" || s.isReviewer(machine, sid) {
		return false
	}
	if _, guest, err := s.guestOf(ctx, machine, sid); err != nil || guest {
		return false
	}
	if s.protectedModelConversation(ctx, machine, sid) {
		return true
	}
	round, ok := s.availLastRound(machine, sid)
	return ok && round.source == availability.RoundOwner
}

// Antigravity quotas are per model and checked separately from launcher health.
func (s *Service) limitFallbackPassedOver(ctx context.Context, machine, name, model string) string {
	if h, found := s.models().LauncherHealth(ctx, machine, name); found && h.Unusable() && !h.AgyQuota() {
		return cmp.Or(h.Kind, h.State)
	}
	if model != "" {
		if until, cooling := s.models().ModelCapacityCooldown(ctx, machine, name, "", model, time.Now()); cooling {
			return "capacity_cooldown until " + until.UTC().Format(time.RFC3339)
		}
	}
	return ""
}

// limitFallbackStartLauncher: params are a new conversation's start on machine, resolved for purpose from Model
// configuration, not picked by the owner (startOnResult says when). When the launcher they resolved to is one its
// health already shows unusable there (a usage limit until its reset, a failing gateway), the conversation starts on
// the first launcher of assistant.limit_fallbacks that can take it, with that launcher's default model and effort,
// rather than sending its first message into a refusal it would then have to fall back from. Nothing is moved back
// later (its launcher note names a usage limit only when that is what the health shows, and otherwise just says the
// launcher is unavailable): the conversation stays where it started, as one moved by an explicit switch does, and the next new
// conversation reads the health again, so one started after the reset runs on the configured launcher. With the
// setting off, no launcher able to take it, or an Antigravity quota (per model: FinishMainChatModel's own check),
// params are left as they are.
func (s *Service) limitFallbackStartLauncher(ctx context.Context, machine, purpose string, params map[string]any) {
	name, _ := params["launcher"].(string)
	if name == "" || proto.IsExternalLauncher(name) {
		return
	}
	h, found := s.models().LauncherHealth(ctx, machine, name)
	if !found || !h.Unusable() || h.AgyQuota() {
		return
	}
	v := s.settings(ctx)
	if !autonomy.LimitFallbacksOn(v.OrchestrationPolicy, v.LimitFallbacksOff, v.LimitFallbacks) {
		return
	}
	auto := autonomy.LimitFallbacksAuto(v.OrchestrationPolicy, v.LimitFallbacksOff, v.LimitFallbacks)
	model, _ := params["model"].(string)
	current := models.ConversationExecution{Machine: machine, Launcher: name, Model: model}
	var skipped []string
	for _, to := range s.models().LimitFallbackOrder(ctx, current, limitFallbacksOf(v), h.Kind == models.ErrKindUsageLimit, auto, maxLimitFallbacks, s.launchers) {
		if to == name || proto.IsExternalLauncher(to) {
			continue
		}
		if why := s.limitFallbackPassedOver(ctx, machine, to, ""); why != "" {
			skipped = append(skipped, to+": "+why)
			continue
		}
		next := maps.Clone(params)
		next["launcher"] = to
		delete(next, "model")
		delete(next, "effort")
		delete(next, "service_tier")
		if err := s.models().ApplyModel(ctx, purpose, next); err != nil {
			skipped = append(skipped, to+": "+err.Error())
			continue
		}
		if _, err := s.models().FinishMainChatModel(ctx, machine, purpose, next, false); err != nil {
			skipped = append(skipped, to+": "+err.Error())
			continue
		}
		clear(params)
		maps.Copy(params, next)
		used, _ := params["launcher"].(string)
		s.logf("limit fallback: new conversation on %s: %s is %s, starting on %s", machine, name, cmp.Or(h.Kind, h.State), used)
		note := "assistant-start.launcher_unavailable_backup"
		if h.Kind == models.ErrKindUsageLimit {
			note = "assistant-start.launcher_limit_backup"
		}
		models.LeaveLauncherNote(ctx, i18n.T(s.lang(ctx), note, i18n.Args{"launcher": name, "to": used}))
		return
	}
	s.logf("limit fallback: new conversation on %s: %s is %s, and no backup launcher can take it (%s)", machine, name,
		cmp.Or(h.Kind, h.State), cmp.Or(strings.Join(skipped, "; "), "none listed but its own"))
}

// limitFallbackStart binds the trigger to the failed route before probing any backup.
func (s *Service) limitFallbackStart(ctx context.Context, machine, sid string, now time.Time, fb convswitch.ConversationSwitchFallback) {
	st, ok := s.store().(logicalhistory.LogicalSwitchStore)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, limitFallbackStartTimeout)
	defer cancel()
	sw := s.convswitch()
	state, err := sw.Refresh(ctx)
	if err != nil {
		s.logf("limit fallback %s/%s: switch state: %v", machine, short(sid), err)
		return
	}
	row, ok := s.session(ctx, machine, sid)
	if !ok {
		return
	}
	if b, item, why, blocked := state.LimitFallbackBlockedDetail(machine, sid, now, fb.FailedTurnAt); blocked {
		s.logf("limit fallback %s/%s: %s", machine, short(sid), why)
		s.leaderDown().Blocked(ctx, machine, sid, row, fb, b, item)
		return
	}
	if !s.limitFallbackStillStopped(ctx, machine, sid, row, fb) {
		return
	}
	row.MachineID = machine
	source := sw.PlanItem(ctx, state, st, machine, sid, models.ConversationExecution{}, false, nil,
		func(context.Context, string, string) (proto.Session, error) { return row, nil })
	if source.Outcome == convswitch.Refused {
		s.logf("limit fallback %s/%s: %s", machine, short(sid), source.Reason)
		s.leaderDown().Started(ctx, machine, sid, row, fb.ResetsAt, fb.FailedTurnAt, leaderdown.ReasonBlocked, source.Reason)
		return
	}
	current := source.Before
	version, err := s.models().PickVersion(ctx, machine, sid)
	if err != nil {
		s.logf("limit fallback %s/%s: pick version: %v", machine, short(sid), err)
		return
	}
	fb.PickRevision = version.Revision + 1
	fb.ReturnRepeats = leaderdown.ReturnRepeats(ctx, st, state, source, now)
	fb.RestoreAt = fb.Deadline(now)
	if fb.FailedTurnAt.IsZero() || fb.ReturnRepeats > 0 {
		fb.RestoreAt = leaderdown.ReturnAt(fb.RestoreAt, now, fb.ReturnRepeats)
	}
	role, err := s.logicalRoleRequired(ctx, machine, sid)
	if err != nil {
		return
	}
	v := s.settings(ctx)
	auto := autonomy.LimitFallbacksAuto(v.OrchestrationPolicy, v.LimitFallbacksOff, v.LimitFallbacks)
	names := s.models().LimitFallbackOrder(ctx, current, limitFallbacksOf(v), limitOfTurn(row).TurnErrorKind == proto.TurnErrorUsageLimit, auto, maxLimitFallbacks, s.launchers)
	intent := convswitch.LimitIntent(source, names, now, fb)
	err = sw.SubmitIntent(ctx, &state, intent, func(to *models.ConversationExecution) error {
		if why := s.limitFallbackPassedOver(ctx, to.Machine, to.Launcher, current.Model); why != "" {
			return errors.New(why)
		}
		target, err := s.logicalTarget(ctx, to.Machine, to.Launcher)
		if err == nil && role && !target.SupervisionPolicy {
			return errors.New("no supervision policy")
		}
		return err
	})
	if err != nil {
		var noTarget *convswitch.NoEligibleLauncherError
		if errors.As(err, &noTarget) {
			s.leaderDown().StartedSkips(ctx, machine, sid, row, fb.ResetsAt, leaderdown.ReasonNoTarget, leaderdown.Skips(noTarget.Skips()))
		}
		s.logf("limit fallback %s/%s: %v", machine, short(sid), err)
	}
}

// leaderDown bridges the leaderdown component to the root supervision pipeline.
func (s *Service) leaderDown() *leaderdown.Notifier { return leaderdown.New(leaderDownHost{s}) }

type leaderDownHost struct{ s *Service }

func (h leaderDownHost) LDInfo(ctx context.Context, _ string, sid string) leaderdown.Info {
	cfg := h.s.settings(ctx)
	seat, _ := h.s.activeSupervisor(ctx, sid)
	return leaderdown.NewInfo(h.s.supervisionRoleOf(ctx, sid).IsLeader(), cfg.Main, h.s.lang(ctx),
		cmp.Or(h.s.leaderNames(ctx, []string{sid})[sid], sid), seat.Space, h.s.privateSupervisor(ctx, seat.Space))
}

func (h leaderDownHost) LDEmit(ctx context.Context, ev leaderdown.Event) {
	h.s.signal(superviseSignal{Kind: sigLeaderDown, Report: ev.Report(), To: ev.To(), RaisedBy: ev.RaisedBy(), SpaceSlug: ev.SpaceSlug(),
		Machine: ev.Machine(), Session: ev.Session(), Launcher: ev.Launcher(), Key: ev.Key(), Detail: ev.Detail(), At: ev.At()})
}

// conversationSwitchResolver finds a conversation on targetMachine (defaulting to defaultMachine) for a batch the
// manager makes itself, as the full-role HTTP route does.
func (s *Service) conversationSwitchResolver(defaultMachine string) convswitch.Resolver {
	return func(ctx context.Context, targetMachine, id string) (proto.Session, error) {
		machine := cmp.Or(targetMachine, defaultMachine)
		row, ok := s.session(ctx, machine, id)
		if !ok {
			return proto.Session{}, errors.New("conversation not found")
		}
		row.MachineID = machine
		return row, nil
	}
}

// A restore added here can start only on a later pass, after its batch is durable.
func (s *Service) settleLimitFallbacks(ctx context.Context, state *convswitch.ConversationSwitchState, now time.Time) bool {
	changed := false
	for i := range state.Batches {
		b := &state.Batches[i]
		fb := b.Fallback
		if fb == nil || fb.Done || len(b.Items) != 1 {
			continue
		}
		item := &b.Items[0]
		switch item.Outcome {
		case convswitch.Refused:
			// Nothing moved, or the target refused its first turn and the original came back: nothing to continue
			// or restore. Its turn waits for the reset as before.
			s.logf("limit fallback %s/%s: not switched: %s", item.Machine, short(item.ConversationID), item.Reason)
			fb.Done, changed = true, true
			continue
		case convswitch.Switching, convswitch.Switched:
		default:
			continue
		}
		if !fb.Continued {
			s.limitFallbackContinue(ctx, b)
			changed = true
		}
		if item.Outcome == convswitch.Switched && fb.Continued && !now.Before(fb.RestoreAt) {
			s.limitFallbackRestore(ctx, state, b, now)
			changed = true
		}
	}
	return pruneLimitFallbacks(state, now) || changed
}

// limitFallbackContinueText is the continuation in the owner's language.
func (s *Service) limitFallbackContinueText(ctx context.Context) string {
	return prompts.RenderLimitFallbackContinue(answerLanguage(s.hello(ctx).Locale))
}

// limitFallbackContinue hands b's continuation over: queued behind the started switch, it is the backup's first
// input, after the summary, so the work the limit stopped goes on there. An input already waiting for the backup
// (the owner's message, a supervision digest) is newer and goes first with the summary: no continuation then.
func (s *Service) limitFallbackContinue(ctx context.Context, b *convswitch.ConversationSwitchBatch) {
	fb, item := b.Fallback, b.Items[0]
	// A recovered handoff receipt already proves a first input was accepted.
	if item.Outcome == convswitch.Switched && item.Level == models.SwitchHandoff {
		fb.Continued = true
		return
	}
	if st, ok := s.store().(logicalhistory.LogicalSwitchStore); ok {
		pending, err := st.ConversationInputPending(ctx, item.Machine, item.ConversationID)
		if err != nil || pending {
			fb.Continued = pending
			return
		}
	}
	text := continueText
	if fb.FailedTurnAt.IsZero() {
		text = s.limitFallbackContinueText(ctx)
	}
	params := map[string]any{"session_id": item.ConversationID, "text": text,
		"client_msg_id": fb.ContinueID, "message_source": autoContinueSource()}
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err := s.call(cctx, item.Machine, DeviceSessionSend, params, nil)
	cancel()
	// A lost reply may already have started the turn. Only proven non-delivery
	// permits another attempt, always with the same message ID.
	if !logicalNotTaken(err) {
		fb.Continued = true
		return
	}
	fb.ContinueTries++
	fb.Continued = fb.ContinueTries >= limitFallbackContinueTries
	s.logf("limit fallback %s/%s: continuation (try %d): %v", item.Machine, short(item.ConversationID), fb.ContinueTries, err)
}

// A still-unhealthy source postpones the return. A newer choice ends it.
func (s *Service) limitFallbackRestore(ctx context.Context, state *convswitch.ConversationSwitchState, b *convswitch.ConversationSwitchBatch, now time.Time) {
	fb, item := b.Fallback, b.Items[0]
	for _, other := range state.Batches {
		if other.RestoreOf == b.ID {
			fb.Done, fb.RestoreBatch = true, other.ID // restored already (conversations_switch restore_batch_id)
			return
		}
	}
	if h, blocked := s.models().FallbackRestoreBlocked(ctx, item.Before.Machine, item.Before.Launcher, item.Before.Model); blocked {
		next := now.Add(convswitch.LimitFallbackRecheck)
		if reset, ok := h.LimitReset(); ok && reset.After(now) {
			next = leaderdown.ReturnAt(reset, now, fb.ReturnRepeats)
		}
		s.logf("limit fallback %s/%s: %s still unusable (%s): back about %s", item.Machine, short(item.ConversationID),
			item.Before.Launcher, cmp.Or(h.Kind, h.State), next.UTC().Format(time.RFC3339))
		fb.RestoreAt = next.UTC()
		return
	}
	items, err := s.convswitch().Plan(ctx, *state, convswitch.ConversationsSwitchArgs{RestoreBatchID: b.ID}, s.conversationSwitchResolver(item.Machine))
	if err != nil {
		fb.RestoreAt = now.Add(convswitch.LimitFallbackRecheck).UTC()
		s.logf("limit fallback %s/%s: restore: %v", item.Machine, short(item.ConversationID), err)
		return
	}
	if items[0].Outcome == convswitch.Refused {
		// While the node is away its session row may also be missing from the plan.
		if s.limitRestoreNodeOffline(ctx, item.Machine) {
			fb.RestoreAt = now.Add(convswitch.LimitFallbackRecheck).UTC()
			return
		}
		fb.Done = true
		s.logf("limit fallback %s/%s: not restored: %s", item.Machine, short(item.ConversationID), items[0].Reason)
		return
	}
	state.QueueLimitReturn(b, items[0], now)
	s.logf("limit fallback %s/%s: back to %s (batch %s)", item.Machine, short(item.ConversationID), item.Before.Launcher, fb.RestoreBatch)
}

// A registered but unreachable node can come back. A removed machine is a permanent refusal.
func (s *Service) limitRestoreNodeOffline(ctx context.Context, machine string) bool {
	d, found := s.device(ctx, machine)
	return found && !d.Reachable
}

// pruneLimitFallbacks forgets finished fallbacks older than limitFallbackKeep, with their restores once those
// settled. A batch someone asked for is never pruned here.
func pruneLimitFallbacks(state *convswitch.ConversationSwitchState, now time.Time) bool {
	old := map[string]bool{}
	for _, b := range state.Batches {
		if b.Fallback != nil && b.Fallback.Done && now.Sub(b.CreatedAt) > limitFallbackKeep {
			old[b.ID] = true
		}
	}
	if len(old) == 0 {
		return false
	}
	settled := func(b convswitch.ConversationSwitchBatch) bool {
		for _, item := range b.Items {
			if item.Outcome != convswitch.Switched && item.Outcome != convswitch.Refused {
				return false
			}
		}
		return true
	}
	before := len(state.Batches)
	state.Batches = slices.DeleteFunc(state.Batches, func(b convswitch.ConversationSwitchBatch) bool {
		if b.RestoreOf != "" && old[b.RestoreOf] {
			return settled(b)
		}
		return old[b.ID] && !restorePending(*state, b.ID, settled)
	})
	return len(state.Batches) != before
}

// restorePending: the batch restoring id is still under way (it is kept, and so is the fallback it restores).
func restorePending(state convswitch.ConversationSwitchState, id string, settled func(convswitch.ConversationSwitchBatch) bool) bool {
	for _, b := range state.Batches {
		if b.RestoreOf == id && !settled(b) {
			return true
		}
	}
	return false
}

// ---- assistant.limit_fallbacks in persona_settings ----

// getLimitFallbacks says assistant.limit_fallbacks and the launchers it can name.
func (s *Service) getLimitFallbacks(ctx context.Context) (string, error) {
	var b strings.Builder
	if v := s.settings(ctx); autonomy.LimitFallbacksAuto(v.OrchestrationPolicy, v.LimitFallbacksOff, v.LimitFallbacks) {
		b.WriteString("now: unset, autonomous default: the machine's other launchers below, in order ([] turns it off)\n")
	} else if now := limitFallbacksOf(v); len(now) == 0 {
		b.WriteString("now: [] (off: a conversation a usage limit stopped waits for the reset)\n")
	} else {
		raw, _ := json.Marshal(now)
		fmt.Fprintf(&b, "now: %s\n", raw)
	}
	ls, err := s.launchers(ctx)
	if err != nil {
		fmt.Fprintf(&b, "(the machine's launchers could not be listed: %s)\n", err)
		return b.String(), nil
	}
	b.WriteString("available:\n")
	for _, l := range ls {
		fmt.Fprintf(&b, "- %s (model %s)\n", l.Name, orNone(l.Model))
	}
	return b.String(), nil
}

// setLimitFallbacks saves assistant.limit_fallbacks: launcher names of the assistant's machine, first choice first;
// [] turns it off.
func (s *Service) setLimitFallbacks(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, i18n.Err("assistant-settings_tool.bad_limit_fallbacks")
	}
	value := models.CleanLimitFallbacks(names)
	if len(value) > maxLimitFallbacks {
		return nil, i18n.Err("assistant-settings_tool.bad_limit_fallbacks")
	}
	if len(value) > 0 {
		ls, err := s.launchers(ctx)
		if err != nil {
			return nil, err
		}
		for _, name := range value {
			if proto.IsExternalLauncher(name) {
				return nil, i18n.Err("external-adapter.purpose_unsupported")
			}
			if !slices.ContainsFunc(ls, func(l proto.Launcher) bool { return l.Name == name }) && !s.models().FallbackHasLauncher(ctx, name, ls) {
				return nil, fmt.Errorf("no launcher %q on the assistant's machine (get lists them): %w", name, i18n.Err("assistant-models.err_provider_unsupported"))
			}
		}
	}
	before := limitFallbacksOf(s.settings(ctx))
	if slices.Equal(before, value) && (len(value) > 0 || !autonomy.LimitFallbacksAuto(s.settings(ctx).OrchestrationPolicy, s.settings(ctx).LimitFallbacksOff, nil)) { // [] over the autonomous default turns it off
		return &ownChange{summary: i18n.T(s.lang(ctx), "assistant-settings_tool.limit_fallbacks_unchanged")}, nil
	}
	if s.store() == nil {
		return nil, errors.New("no database on this hub")
	}
	verdict := settings.EvaluateLimitFallbacksGuard(before, value,
		func(name string) bool { return s.models().IsAPILauncher(ctx, name) },
		func(name string) string { return s.models().LauncherAPIWarning(ctx, name, "") },
	)
	savedMsg := i18n.T(s.lang(ctx), "assistant-settings_tool.limit_fallbacks_saved", i18n.Args{"value": settings.FormatFallbackList(s.lang(ctx), value)})
	ch := &ownChange{decisionClass: verdict.DecisionClass(), cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-settings_tool.change_limit_fallbacks", i18n.Args{"before": settings.FormatFallbackList(l, before), "after": settings.FormatFallbackList(l, value)})
	}, apply: func(ctx context.Context) (string, error) {
		if _, err := s.updateSettings(ctx, func(v *Settings) error { v.LimitFallbacks, v.LimitFallbacksOff = value, len(value) == 0; return nil }); err != nil {
			return "", err
		}
		s.settingsChanged(ctx)
		return savedMsg, nil
	}}
	if verdict.ReversibleOK() {
		ch.reversible = s.settingsReversible(ctx, settings.NonNilStrings(before), settings.NonNilStrings(value),
			func(v Settings) any { return [2]any{v.LimitFallbacks, v.LimitFallbacksOff} },
			func(v *Settings) error { v.LimitFallbacks, v.LimitFallbacksOff = value, len(value) == 0; return nil }, savedMsg, nil)
	}
	return ch, nil
}

// limitOfTurn is the shared latest-error/usage-limit decoration, owned by the leaderdown component.
var limitOfTurn = leaderdown.LimitOfTurn
