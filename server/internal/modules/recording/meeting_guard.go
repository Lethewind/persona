package recording

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Reminders while a meeting records (#22603, docs/assistant/meeting-minutes.md "Reminders while a meeting records"):
// hub transcription bills by the second, and a meeting nobody ended (its recorder out of reach, or simply forgotten)
// billed hours of room noise with nobody told. While a hub-transcribed meeting records, its live run looks every
// guardEvery:
//
//   - quiet: no speech heard (no hub sentence but Persona's echo, no caption) for the owner's quiet minutes of audio;
//   - long: the meeting has recorded the owner's limit (calendar items carry no end yet: a follow-up reminds a matched
//     one at its end plus 30 minutes once they do).
//
// Each reminds once per recording: the recorder's socket gets {"type": "reminder", "reason", "minutes"} and the owner a
// push (the normal grading: level P1, keyed by the recording and reason; tapping it opens the Meetings page). Keep
// Recording (POST …/keep) silences that reason for guardKeep, after which it may remind again; for quiet the silence is
// counted again from there. With the owner's auto-end on, a quiet reminder that nobody answered (no Keep Recording,
// no speech since) ends the meeting guardAutoEnd later, as the hub's own end does (meeting_stop.go): billing stops and
// the minutes come. What was reminded is held by the run, in memory: a manager restarted mid-meeting may remind again.

// The reminders' reasons.
const (
	reminderQuiet = "quiet"
	reminderLong  = "long"
)

// codeBadReminder: POST …/keep names no reason.
const codeBadReminder = "bad_reminder"

// meetingGuard is a run's reminders: when each reason reminded (zero: not yet, or kept since), until when Keep
// Recording silences it, where the silence counts from after a Keep Recording (recording seconds and wall clock when
// no audio has arrived), and the speech heard up to the quiet reminder (for the auto-end).
type meetingGuard struct {
	remindedAt     map[string]time.Time
	keptUntil      map[string]time.Time
	quietFrom      float64
	quietFromWall  time.Time
	quietSpeech    float64
	quietSpeechSeq int64
}

// due: reason may remind at now (not reminded since it was last kept, and not silenced).
func (g *meetingGuard) due(reason string, now time.Time) bool {
	return g.remindedAt[reason].IsZero() && !now.Before(g.keptUntil[reason])
}

func (g *meetingGuard) remind(reason string, now time.Time) {
	if g.remindedAt == nil {
		g.remindedAt = map[string]time.Time{}
	}
	g.remindedAt[reason] = now
}

// guardCheck looks at the run's reminders at now: the owner's settings are read outside the run's lock, the reminders
// due go to the socket under it, and the push and the auto-end follow outside it.
func (r *hubRun) guardCheck(now time.Time) {
	policy := r.s.meetingPolicy(r.ctx)
	quiet, limit, autoEnd := policy.GuardQuiet, policy.GuardLimit, policy.GuardAutoEnd
	if quiet <= 0 && limit <= 0 {
		return
	}
	var due []reminder
	end := false
	r.mu.Lock()
	if r.stopped || r.ended {
		r.mu.Unlock()
		return
	}
	g := &r.guard
	var quietDue, longDue bool
	var longMinutes int
	if r.edge > 0 {
		edge := float64(r.edge) / recordingwire.AudioRate
		quietDue = quiet > 0 && edge-max(r.speechTo, g.quietFrom) >= quiet.Seconds()
		longDue = limit > 0 && edge >= limit.Seconds()
		longMinutes = int(edge / 60)
	} else {
		// When no audio frames have arrived, time the quiet and long reminders by the wall clock.
		wallSince := r.createdAt
		if r.speechAt.After(wallSince) {
			wallSince = r.speechAt
		}
		if g.quietFromWall.After(wallSince) {
			wallSince = g.quietFromWall
		}
		quietDue = quiet > 0 && !wallSince.IsZero() && now.Sub(wallSince) >= quiet
		longDue = limit > 0 && !r.createdAt.IsZero() && now.Sub(r.createdAt) >= limit
		if !r.createdAt.IsZero() {
			longMinutes = int(now.Sub(r.createdAt) / time.Minute)
		}
	}
	if quietDue && g.due(reminderQuiet, now) {
		g.remind(reminderQuiet, now)
		g.quietSpeech = r.speechTo
		g.quietSpeechSeq = r.speechSeq
		due = append(due, reminder{reason: reminderQuiet, minutes: int(quiet / time.Minute)})
	}
	if longDue && g.due(reminderLong, now) {
		g.remind(reminderLong, now)
		due = append(due, reminder{reason: reminderLong, minutes: longMinutes})
	}
	for _, d := range due {
		r.phoneSendLocked(map[string]any{"type": "reminder", "reason": d.reason, "minutes": d.minutes})
	}
	// Server-captured bot recordings auto-end on an unanswered quiet reminder even when the owner's general
	// phone/web auto-end setting is left at its default (off).
	effectiveAutoEnd := autoEnd || r.bot
	if at := g.remindedAt[reminderQuiet]; effectiveAutoEnd && quiet > 0 && !at.IsZero() &&
		now.Sub(at) >= r.s.tm().guardAutoEnd && r.speechTo <= g.quietSpeech && r.speechSeq == g.quietSpeechSeq {
		end = true
	}
	e := r.e
	r.mu.Unlock()
	for _, d := range due {
		r.s.remindPush(r.ctx, r.id, d)
	}
	if end {
		r.s.logf("recording %s: ended by the hub (quiet, nobody answered the reminder)", r.id)
		if err := r.s.hubEnd(e, r.id); err != nil {
			r.s.logf("recording %s: quiet end: %v", r.id, err)
		}
	}
}

// reminder is one reminder due: its reason and the minutes it says.
type reminder struct {
	reason  string
	minutes int
}

// keep is Keep Recording for reason at now: silenced for guardKeep, and for quiet the silence counts again from the live
// edge. False when the run is over.
func (r *hubRun) keep(reason string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped || r.ended {
		return false
	}
	g := &r.guard
	delete(g.remindedAt, reason)
	if g.keptUntil == nil {
		g.keptUntil = map[string]time.Time{}
	}
	g.keptUntil[reason] = now.Add(r.s.tm().guardKeep)
	if reason == reminderQuiet {
		g.quietFrom = float64(r.edge) / recordingwire.AudioRate
		g.quietFromWall = now
	}
	return true
}

// remindPush tells the owner of reminder d for recording id: a push through the normal grading, which opens the
// Meetings page (where any of the owner's devices ends it), carrying the recording; one id per recording, reason and
// reminder, so a retry is not a second push.
func (s *Recordings) remindPush(ctx context.Context, id string, d reminder) {
	name := id
	if e, err := s.kbGet(ctx); err == nil {
		if _, rec, err := writersOf(e).MeetingRead(id); err == nil && rec.Name != "" {
			name = rec.Name
		}
	}
	l := s.lang(ctx)
	set := s.settings(ctx)
	body := i18n.T(l, "assistant-meeting.reminder_quiet", i18n.Args{"name": name, "minutes": d.minutes})
	if d.reason == reminderLong {
		body = i18n.T(l, "assistant-meeting.reminder_long", i18n.Args{"name": name, "duration": reminderDuration(l, d.minutes)})
	}
	n := Notification{ID: "ntf_meeting_" + d.reason + "_" + id + "_" + strconv.FormatInt(time.Now().Unix(), 10), Kind: NotifyPush,
		Title: i18n.T(l, "assistant-meeting.reminder_title"), Body: body, DeviceID: set.MachineID, SessionID: set.Main,
		RecordingID: id, Link: "/meetings", Level: assistantwire.LevelP1, RelatedKey: assistantwire.MeetingReminderKeyPrefix + id + ":" + d.reason}
	if _, err := s.h.Notify(ctx, n); err != nil {
		s.logf("recording %s: reminder push: %v", id, err)
	}
}

// reminderDuration is how long a meeting has recorded, said in hours once it is an hour or more ("3 hours",
// "2 h 30 min"), as the apps say it.
func reminderDuration(l i18n.Lang, minutes int) string {
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return i18n.T(l, "assistant-meeting.reminder_duration_minutes", i18n.Args{"count": m})
	case m == 0:
		return i18n.T(l, "assistant-meeting.reminder_duration_hours", i18n.Args{"count": h})
	}
	return i18n.T(l, "assistant-meeting.reminder_duration_hours_minutes", i18n.Args{"hours": h, "minutes": m})
}

// keepRoute is POST /api/v1/recordings/{id}/keep {"reason": "quiet" | "long"}: Keep Recording. → {"kept": bool}
// (false: the meeting records on no live run here). Refusals as the other meeting routes, and 400 bad_reminder.
func (s *Recordings) keepRoute(w http.ResponseWriter, r *http.Request) {
	if !meetingCaller(w, r) {
		return
	}
	e := s.meetingEngine(w, r)
	if e == nil {
		return
	}
	raw, ok := meetingBody(w, r, 1<<10, "1 KiB")
	if !ok {
		return
	}
	_, rec, ok := meetingRecording(w, e, r.PathValue("id"))
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(raw, &body) != nil || body.Reason != reminderQuiet && body.Reason != reminderLong {
		apierr.WriteCode(w, http.StatusBadRequest, codeBadReminder, i18n.Err("assistant-meeting.bad_reminder"))
		return
	}
	run := s.hubRunOf(string(rec.ID))
	apierr.WriteJSON(w, map[string]any{"kept": run != nil && run.keep(body.Reason, time.Now())})
}
