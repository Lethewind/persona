package supervisequeue

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type Incident = assistantwire.StuckIncident

// OverdueSignal identifies deadline wakes that must stay revalidatable in the outbox.
func OverdueSignal(key string) bool {
	return strings.HasPrefix(strings.TrimPrefix(key, "escalated@"), StuckOverdue+"@")
}

// DeferDeadline keeps the scheduling floor in the durable signal while the
// in-memory hold tracks exponential backoff and turn release.
func (h Hold) DeferDeadline(now, notBefore time.Time, busyTo string) (Hold, time.Time) {
	next := h.Defer(now, time.Time{}, busyTo)
	return next, next.Due(notBefore)
}

// Observation contains only facts collected before entering the ledger.
type Observation struct {
	task                           string
	minutes                        int
	key, cause, supervisor, detail string
	now, progress                  time.Time
	escalateSeconds                int
}

func ObserveStall(task, key, cause, supervisor, detail string, minutes, escalateSeconds int, now, progress time.Time) Observation {
	return Observation{
		task: task, key: key, cause: cause, supervisor: supervisor, detail: detail,
		minutes: minutes, escalateSeconds: escalateSeconds, now: now, progress: progress,
	}
}

const (
	quiet = iota
	wake
	escalate
)

// advance updates the ledger in place. Only a future deadline ends an open
// overdue cycle. A changed past timestamp cannot buy a new initial wake.
// Each repeat gets a distinct delivery identity and its own receipt.
func advance(i *Incident, o Observation, main string, grace time.Duration, budget bool) int {
	now := o.now.UTC()
	overdue := o.cause == StuckOverdue
	same := i.Cause == o.cause && (i.Key == o.key || overdue)
	if overdue && o.supervisor == "" {
		return quiet
	}
	if same && overdue {
		gap := 2 * time.Hour
		if i.Repeated {
			gap = 6 * time.Hour
		}
		reassigned := o.supervisor != i.Supervisor
		if reassigned && !budget {
			return quiet
		}
		if reassigned || now.Sub(i.WokeAt) >= gap && budget {
			if !i.EscalatedAt.IsZero() && i.EscalationKey == "" {
				i.EscalationKey = "escalated@" + i.Key
			}
			*i = Incident{Cause: o.cause, Key: o.key + "@" + now.Format(time.RFC3339Nano),
				Detail: o.detail, Supervisor: o.supervisor, WokeAt: now, Repeated: i.Repeated || !reassigned,
				EscalatedAt: i.EscalatedAt, EscalationKey: i.EscalationKey}
			return wake
		}
	}
	if !same {
		if !budget {
			return quiet
		}
		if overdue {
			o.key += "@" + now.Format(time.RFC3339Nano)
		}
		*i = Incident{Key: o.key, Cause: o.cause, Supervisor: o.supervisor, Detail: o.detail,
			WokeAt: now, EscalateAfterSeconds: o.escalateSeconds}
		return wake
	}
	if !i.HandledAt.IsZero() || !i.EscalatedAt.IsZero() && !overdue {
		return quiet
	}
	if o.progress.After(i.WokeAt) || o.supervisor != i.Supervisor {
		i.HandledAt = now // its supervisor took it up, or it went to another one
		return quiet
	}
	if !i.EscalatedAt.IsZero() {
		return quiet
	}
	if i.EscalateAfterSeconds > 0 {
		grace = time.Duration(i.EscalateAfterSeconds) * time.Second
	}
	if now.Sub(i.WokeAt) < grace || main == "" {
		return quiet
	}
	if overdue {
		if !budget || main == i.Supervisor {
			return quiet
		}
		i.Detail = o.detail
		i.EscalationKey = "escalated@" + i.Key
	}
	i.EscalatedAt = now
	return escalate
}

// ForgetDeadline invalidates queued wakes even if the new deadline passes
// between sweeps. Other causes have their own resolution conditions.
func (incidents Incidents) ForgetDeadline(id string) bool {
	if i := incidents[id]; i != nil && i.Cause == StuckOverdue {
		delete(incidents, id)
		return true
	}
	return false
}

type Incidents map[string]*Incident

func (m *Incidents) observe(o Observation, main string, grace time.Duration, budget bool) (*Incident, int, bool) {
	if *m == nil {
		*m = make(Incidents)
	}
	inc := (*m)[o.task]
	if inc == nil {
		inc = &Incident{}
	}
	before := *inc
	action := advance(inc, o, main, grace, budget)
	if *inc != before {
		(*m)[o.task] = inc
	}
	return inc, action, *inc != before
}

// Notice is a snapshot so delivery never needs to hold the ledger lock.
type Notice struct {
	task       string
	minutes    int
	escalation bool
	incident   Incident
}

// Delivery returns a copy suitable for constructing the queued signal.
func (n Notice) Delivery() (task string, minutes int, escalation bool, incident Incident) {
	return n.task, n.minutes, n.escalation, n.incident
}

// Sweep shares one budget across initial wakes, repeats and deadline escalations.
func (m *Incidents) Sweep(cases []Observation, unread, heldDeadline map[string]bool, main string, grace time.Duration, budget int) ([]Notice, bool) {
	var notices []Notice
	changed := false
	seen := make(map[string]bool, len(cases))
	for _, o := range cases {
		seen[o.task] = true
		inc, action, updated := m.observe(o, main, grace, budget > 0)
		changed = changed || updated
		if action == quiet {
			continue // the next pass takes it
		}
		if action == wake || o.cause == StuckOverdue {
			budget--
		}
		notices = append(notices, Notice{task: o.task, minutes: o.minutes, escalation: action == escalate, incident: *inc})
	}
	for id, inc := range *m {
		if heldDeadline[id] && inc != nil && inc.Cause == StuckOverdue {
			continue
		}
		if !seen[id] && !unread[id] {
			delete(*m, id) // moving again, closed, or waiting on purpose: the stretch is over
			changed = true
		}
	}
	return notices, changed
}
