package meetingroom

import (
	"sync"
	"time"
)

// reminder is one due guard reminder: its reason and the minutes it says.
type reminder struct {
	Reason  string
	Minutes int
}

// Reminder is the exported alias.
type Reminder = reminder

// meetingGuard is a run's in-memory reminder state, ported from meeting_guard
// .go: when each reason reminded, until when Keep Recording silences it, and
// the quiet speech snapshot used for unanswered auto-end. A manager restart may
// remind again; nothing here is persisted.
type meetingGuard struct {
	mu             sync.Mutex
	remindedAt     map[string]time.Time
	keptUntil      map[string]time.Time
	quietFrom      float64
	quietFromWall  time.Time
	quietSpeech    float64
	quietSpeechSeq int64
	stopped        bool
	ended          bool
}

func newMeetingGuard() *meetingGuard {
	return &meetingGuard{
		remindedAt: map[string]time.Time{},
		keptUntil:  map[string]time.Time{},
	}
}

// due reports whether reason may remind at now: never reminded since its last
// keep, and not silenced by a keep window.
func (g *meetingGuard) due(reason string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.remindedAt[reason].IsZero() && !now.Before(g.keptUntil[reason])
}

func (g *meetingGuard) remindLocked(reason string, now time.Time) {
	if g.remindedAt == nil {
		g.remindedAt = map[string]time.Time{}
	}
	g.remindedAt[reason] = now
}

// MarkStopped marks the run stopped/ended so guard checks return.
func (g *meetingGuard) MarkStopped() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = true
	g.ended = true
}

// Keep applies Keep Recording for reason at now: forgets the reminder, silences
// it for keep, and for quiet restarts the quiet edge/wall clock. False when the
// run is over. Ported from hubRun.keep.
func (g *meetingGuard) Keep(reason string, now time.Time, keep time.Duration, edgeSeconds float64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped || g.ended {
		return false
	}
	delete(g.remindedAt, reason)
	if g.keptUntil == nil {
		g.keptUntil = map[string]time.Time{}
	}
	g.keptUntil[reason] = now.Add(keep)
	if reason == ReminderQuiet {
		g.quietFrom = edgeSeconds
		g.quietFromWall = now
	}
	return true
}

// GuardInput is the run snapshot the check evaluates. EdgeSeconds is the
// recorded audio edge; SpeechTo/SpeechSeq are the latest speech position and
// sequence; CreatedAt/SpeechAt anchor the no-audio wall-clock path.
type guardInput struct {
	EdgeSeconds float64
	SpeechTo    float64
	SpeechSeq   int64
	CreatedAt   time.Time
	SpeechAt    time.Time
	Bot         bool
}

// GuardInput is the exported alias of a reminder-check input.
type GuardInput = guardInput

// GuardResult is what one guard check decided.
type guardResult struct {
	Due     []reminder
	AutoEnd bool
}

// GuardResult is the exported alias of a reminder-check result.
type GuardResult = guardResult

// Check evaluates the reminders at now under policy. It performs no IO and does
// not mutate the run's stopped state; the caller sends frames/pushes and runs
// the auto-end outside the lock. The quiet snapshot is stored on a quiet
// reminder.
func (g *meetingGuard) Check(in guardInput, policy guardPolicy, now time.Time) guardResult {
	if policy.Quiet <= 0 && policy.Limit <= 0 {
		return guardResult{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped || g.ended {
		return guardResult{}
	}

	var quietDue, longDue bool
	var longMinutes int
	if in.EdgeSeconds > 0 {
		quietDue = policy.Quiet > 0 && in.EdgeSeconds-max(in.SpeechTo, g.quietFrom) >= policy.Quiet.Seconds()
		longDue = policy.Limit > 0 && in.EdgeSeconds >= policy.Limit.Seconds()
		longMinutes = int(in.EdgeSeconds / 60)
	} else {
		wallSince := in.CreatedAt
		if in.SpeechAt.After(wallSince) {
			wallSince = in.SpeechAt
		}
		if g.quietFromWall.After(wallSince) {
			wallSince = g.quietFromWall
		}
		quietDue = policy.Quiet > 0 && !wallSince.IsZero() && now.Sub(wallSince) >= policy.Quiet
		longDue = policy.Limit > 0 && !in.CreatedAt.IsZero() && now.Sub(in.CreatedAt) >= policy.Limit
		if !in.CreatedAt.IsZero() {
			longMinutes = int(now.Sub(in.CreatedAt) / time.Minute)
		}
	}

	var due []reminder
	if quietDue && g.dueLocked(ReminderQuiet, now) {
		g.remindLocked(ReminderQuiet, now)
		g.quietSpeech = in.SpeechTo
		g.quietSpeechSeq = in.SpeechSeq
		due = append(due, reminder{Reason: ReminderQuiet, Minutes: int(policy.Quiet / time.Minute)})
	}
	if longDue && g.dueLocked(ReminderLong, now) {
		g.remindLocked(ReminderLong, now)
		due = append(due, reminder{Reason: ReminderLong, Minutes: longMinutes})
	}

	end := false
	effectiveAutoEnd := policy.AutoEnd || in.Bot
	if at := g.remindedAt[ReminderQuiet]; effectiveAutoEnd && policy.Quiet > 0 && !at.IsZero() &&
		policy.AutoEndWait > 0 && now.Sub(at) >= policy.AutoEndWait &&
		in.SpeechTo <= g.quietSpeech && in.SpeechSeq == g.quietSpeechSeq {
		end = true
	}
	return guardResult{Due: due, AutoEnd: end}
}

func (g *meetingGuard) dueLocked(reason string, now time.Time) bool {
	return g.remindedAt[reason].IsZero() && !now.Before(g.keptUntil[reason])
}

// ReminderKey is the stable push RelatedKey prefix + id + reason.
func ReminderKey(id, reason string) string {
	return "meeting-reminder:" + id + ":" + reason
}

// ReminderNotificationID builds the deduped notification id. The unix stamp is
// supplied by the caller clock; the host's notification store dedupes by
// RelatedKey, so the id need not be stable across retries.
func ReminderNotificationID(reason, id string, unixNano int64) string {
	return "ntf_meeting_" + reason + "_" + id + "_" + itoa(int(unixNano))
}
