package autopull

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A manager keeps only the most recent causal event per task. A new card
// occurrence replaces the old one even when the runtime reuses its ID.
const (
	recoveryKey     = "assistant.supervision_recovery"
	recoveryQuiet   = 30 * time.Minute
	recoveryGrace   = time.Hour
	RecoveryHorizon = 48 * time.Hour
)

type incident struct {
	WakeOnly  bool      `json:"wake_only,omitempty"`
	Decision  bool      `json:"decision,omitempty"`
	Attempt   time.Time `json:"attempt,omitzero"`
	Cause     string    `json:"cause"`
	Card      string    `json:"card,omitempty"`
	Created   time.Time `json:"created"`
	At        time.Time `json:"at"`
	Owner     string    `json:"owner,omitempty"`
	Woke      time.Time `json:"woke,omitzero"`
	Escalated time.Time `json:"escalated,omitzero"`
	Retry     time.Time `json:"retry,omitzero"`
	Failures  int       `json:"failures,omitempty"`
}

// ObserveGuard records a refusal after the platform has made its decision.
// No prompt text, tool arguments or error strings enter the ledger.
func (b *Book) ObserveGuard(id, owner string, permission bool) {
	if owner == "" {
		return
	}
	cause := "read-only to writable continuation refused"
	if permission {
		cause = "continuation permission increase refused"
	}
	now := b.Now().UTC()
	b.observe(id, incident{Owner: owner, Cause: cause, Created: now, At: now})
}

func (b *Book) ObserveCard(ix proto.Interaction, status string, r proto.Resolution) {
	b.ObserveCardAfter(ix, status, r, time.Time{})
}

// ObserveCardAfter includes the card's own ordered decision writes in its baseline.
func (b *Book) ObserveCardAfter(ix proto.Interaction, status string, r proto.Resolution, last time.Time) {
	if ix.TodoID == "" || ix.ID == "" || ix.CreatedAt.IsZero() || ix.Private || ix.MirrorOf != "" || ix.ToolName == "ask_user" && cardpolicy.QuestionOwnerSource(ix) == "" {
		return
	}
	switch ix.Kind {
	case proto.IxQuestion, proto.IxPlan, proto.IxPermission, proto.IxElicitation:
	default:
		return
	}
	outcome := r.Outcome()
	switch status {
	case "expired":
		outcome = proto.OutcomeExpired
	case "cancelled":
		if outcome != proto.OutcomeWithdrawn {
			return
		}
	case "resolved":
	default:
		return
	}
	switch outcome {
	case proto.OutcomeAllowed:
		outcome = "approved"
	case proto.OutcomeAnswered, proto.OutcomeDeclined, proto.OutcomeExpired, proto.OutcomeWithdrawn:
	default:
		return
	}
	at := b.Now().UTC()
	if last.After(at) {
		at = last.UTC()
	}
	b.observe(string(ix.TodoID), incident{Cause: outcome, Card: ix.ID, Created: ix.CreatedAt.UTC(), At: at})
}

// An irreversible decision past its reminder deadline can still be open.
// Only a committed terminal timestamp can end the wait.
func (b *Book) ObserveDecision(id, key string, asked, answered, withdrawn time.Time, byDefault bool) {
	outcome := proto.OutcomeAnswered
	if !withdrawn.IsZero() {
		answered, outcome = withdrawn, proto.OutcomeWithdrawn
	} else if byDefault {
		outcome = proto.OutcomeExpired
	}
	if asked.IsZero() || answered.Before(asked) || key == "" {
		return
	}
	b.observe(id, incident{Decision: true, Cause: outcome, Card: key, Created: asked.UTC(), At: answered.UTC()})
}

func (b *Book) observe(id string, e incident) {
	if id == "" || e.At.Before(e.Created) {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.incidents == nil {
		b.incidents = make(map[string]incident)
	}
	old, ok := b.incidents[id]
	if ok && (!e.At.After(old.At) || e.Card != "" && e.Card == old.Card && !e.Created.After(old.Created)) {
		return
	}
	b.incidents[id] = e
	b.recoveryDirty = true
	b.trimRecoveryLocked()
}

func (b *Book) trimRecoveryLocked() {
	for len(b.incidents) > MaxBookEntries {
		oldest := ""
		for k, v := range b.incidents {
			if oldest == "" || v.At.Before(b.incidents[oldest].At) {
				oldest = k
			}
		}
		delete(b.incidents, oldest)
		b.recoveryDirty = true
	}
}

// Recovery carries an immutable observation through the live task checks.
type Recovery struct {
	id string
	incident
}

func (r Recovery) Task() string { return r.id }

func (b *Book) Current(r Recovery) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.incidents[r.id] == r.incident
}

func (r Recovery) StillOwnedBy(owner, to string) bool {
	if r.Woke.IsZero() {
		return owner != "" && owner == to
	}
	return owner != "" && owner == r.Owner
}

// A delivered instruction or an answer still being reconciled owns its round.
func (r Recovery) HeldByDecision(asked, accepted time.Time, superseded, delivery bool) bool {
	return accepted.IsZero() || asked.After(r.Created) || asked.Equal(r.Created) && (superseded || delivery)
}

func (r Recovery) Moved(times ...time.Time) bool {
	for _, at := range times {
		if at.After(r.At) {
			return true
		}
	}
	return false
}

// A reminder to reissue the exact expired card is not a live question.
// A replacement, including one with a reused ID, still blocks the wake.
func (r Recovery) ExpiredOccurrence(id string, created time.Time) bool {
	return r.Cause == proto.OutcomeExpired && r.MatchesCard(id) && r.Created.Equal(created)
}

func (r Recovery) MatchesCard(id string) bool { return r.Card != "" && r.Card == id }

func (r Recovery) ReviewAllows(state string, updated time.Time) bool {
	switch state {
	case "", "rework":
		// The decision settlement itself clears needs_user. Supervisor sends
		// and reviews are tracked separately by the follow-up ledger.
		return !r.Moved(updated) || r.Decision && (r.Woke.IsZero() || !updated.After(r.Woke))
	case "pending_review":
		return !r.Moved(updated)
	case "needs_user":
		return r.Card != "" && !r.Moved(updated)
	default:
		return false
	}
}

func (r Recovery) HoldsWait(phase assistantwire.TaskPhase, wait *assistantwire.TaskWaitState) bool {
	if phase == assistantwire.TaskPhaseDone {
		return true
	}
	if wait == nil {
		return phase == assistantwire.TaskPhaseWaiting
	}
	return wait.WaitingOn != assistantwire.WaitUser || !r.MatchesCard(wait.Target.Ref)
}

func RecoveryBusy(c proto.Session, now time.Time) bool {
	return SessionInFlight(c) || c.BlocksSteer() || c.State == proto.StateWorking || c.AwaitsReply ||
		len(c.Queued) > 0 || c.Activity != "" || c.ActivityAt != nil && now.Sub(*c.ActivityAt) < recoveryQuiet ||
		now.Sub(c.UpdatedAt) < recoveryQuiet || StopBarsWake(c)
}

func (r Recovery) message(to, generation string, now time.Time) (string, string) {
	stage := "Supervisor recovery"
	if !r.Woke.IsZero() {
		stage = "Main escalation after a delivered supervisor reminder without task progress"
	}
	detail := "platform guardrail: " + r.Cause
	if r.Card != "" {
		detail = "card " + SafeID(r.Card) + " " + r.Cause
	}
	text := fmt.Sprintf("%s (internal). Task %s, %s at %s. Check current task evidence and resume only authorized work. Respect declines and permission boundaries. If blocked, raise a valid decision or explicitly park the task.", stage, SafeID(r.id), detail, r.At.UTC().Format(time.RFC3339))
	key := fmt.Sprintf("%s@%s|%s@%d|%s|%s", r.id, generation, r.Card, r.Created.UnixNano(), r.Cause, stage)
	// Preserve the bucket across uncertain retries, including a manager handover.
	return text, "recovery:" + IdleOnceID(to, []string{key}, cmp.Or(r.Attempt, now))
}

func (b *Book) recoveryDue(saved map[string]incident, now time.Time, main string, s *assistantwire.SelfCheckStallRecovery) []Recovery {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.incidents == nil {
		b.incidents = make(map[string]incident)
	}
	for id, e := range saved {
		cur, ok := b.incidents[id]
		// A replay of a terminal callback must not replace its durable receipt.
		same := cur.Card == e.Card && cur.Created.Equal(e.Created)
		if !ok || !same && cur.At.Before(e.At) || same && cur.Woke.IsZero() && cur.Failures == 0 {
			b.incidents[id] = e
		}
	}
	b.trimRecoveryLocked()
	var due []Recovery
	for id, e := range b.incidents {
		if now.Sub(e.At) > RecoveryHorizon {
			delete(b.incidents, id)
			b.recoveryDirty = true
			continue
		}
		if e.Woke.After(s.LastWakeAt) {
			s.LastWakeAt = e.Woke
		}
		if e.Escalated.After(s.LastEscalationAt) {
			s.LastEscalationAt = e.Escalated
		}
		if !e.Woke.IsZero() && (e.WakeOnly || main == "" || e.Owner == main) {
			continue
		}
		if now.Sub(e.At) >= recoveryQuiet && e.Escalated.IsZero() {
			due = append(due, Recovery{id, e})
		}
	}

	slices.SortFunc(due, func(a, c Recovery) int {
		return cmp.Or(a.Retry.Compare(c.Retry), a.At.Compare(c.At), cmp.Compare(a.id, c.id))
	})
	return due
}

// SweepRecovery shares the serialized idle tick and its quiet relay. There
// is one send attempt per pass, one confirmed reminder per occurrence and
// at most one escalation. Failed attempts have a separate retry timer.
func (b *Book) SweepRecovery(ctx context.Context, st SettingStore, now time.Time, main string,
	inspect func(Recovery) (owner, generation string), send func(Recovery, string, string, string) (bool, bool, bool),
) int {
	s := assistantwire.SelfCheckStallRecovery{EvaluatedAt: now, Reason: "no_stall"}
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if s.LastWakeAt.Before(b.recovery.LastWakeAt) {
			s.LastWakeAt = b.recovery.LastWakeAt
		}
		if s.LastEscalationAt.Before(b.recovery.LastEscalationAt) {
			s.LastEscalationAt = b.recovery.LastEscalationAt
		}
		b.recovery = s
	}()
	if st == nil {
		s.Reason = "store_unavailable"
		return 0
	}
	var saved map[string]incident
	if _, err := st.Setting(ctx, recoveryKey, &saved); err != nil {
		s.Reason = "store_unavailable"
		return 0
	}
	due := b.recoveryDue(saved, now, main, &s)
	delivered := 0
	for _, r := range due {
		if ctx.Err() != nil {
			s.Reason = "cancelled"
			break
		}
		if r.Retry.After(now) {
			s.Reason = "backoff"
			continue
		}
		owner, generation := inspect(r)
		if owner == "" || r.Owner != "" && r.Owner != owner {
			s.Reason = "held"
			continue
		}
		if r.Card == "" {
			s.Guardrails++
		} else {
			s.TerminalCards++
		}
		to := owner
		if !r.Woke.IsZero() {
			if now.Sub(r.Woke) < recoveryGrace {
				s.Reason = "grace"
				continue
			}
			to = main
		}
		b.mu.Lock()
		current := b.incidents[r.id] == r.incident
		for _, e := range b.incidents {
			if e.Owner == to && WithinRecentWindow(e.Woke, now, DirectionCooldown) || to == main && WithinRecentWindow(e.Escalated, now, DirectionCooldown) {
				current = false
				break
			}
		}
		b.mu.Unlock()
		if ctx.Err() != nil {
			s.Reason = "cancelled"
			break
		}
		if !current || b.InCooldown(to, now, DirectionCooldown) {
			s.Reason = "cooldown"
			continue
		}
		text, once := r.message(to, generation, now)
		next := r.incident
		next.Owner = owner
		ok, suppressed, uncertain := send(r, to, text, once)
		if ok && !suppressed && !uncertain {
			delivered = 1
			next.Failures, next.Retry, next.Attempt = 0, time.Time{}, time.Time{}
			if r.Woke.IsZero() {
				s.Reason = "wake"
				next.Woke, s.LastWakeAt = now, now
				next.WakeOnly = main == "" || owner == main
			} else {
				s.Reason = "escalated"
				next.Escalated, s.LastEscalationAt = now, now
			}
		} else {
			s.Reason = "relay_failed"
			if suppressed {
				s.Reason = "relay_suppressed"
			} else if uncertain {
				s.Reason = "unconfirmed"
			}
			next.Attempt = cmp.Or(next.Attempt, now)
			next.Retry = now.Add(IdleCheckInterval << max(0, min(next.Failures, 3)))
			next.Failures++
		}
		b.mu.Lock()
		if b.incidents[r.id] == r.incident {
			b.incidents[r.id] = next
			b.recoveryDirty = true
		}
		b.mu.Unlock()
		break
	}
	b.mu.Lock()
	dirty := b.recoveryDirty
	var snapshot map[string]incident
	if dirty {
		snapshot = maps.Clone(b.incidents)
		b.recoveryDirty = false
	}
	b.mu.Unlock()
	if dirty && st.PutSetting(ctx, recoveryKey, snapshot) != nil {
		b.mu.Lock()
		b.recoveryDirty = true
		b.mu.Unlock()
		s.Reason = "save_failed"
	}
	return delivered
}
