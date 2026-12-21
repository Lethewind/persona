package recording

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// After the meeting: the follow-up (docs/assistant/meeting-minutes.md "After the meeting: the follow-up"). The
// owner's first message about a meeting that is over makes a normal Persona conversation (every tool, its memory and
// live snapshot), origin meeting_followup, whose first message is the owner's own: the meeting's material (the seed)
// in a collapsed context block, then their words. No turn runs on the seed alone. Later calls send their words to it.
// It is made once per recording, under the recording's lock and across restarts: the creation is written as pending
// in meeting.json under a session id derived from the recording before the node is asked.

// followupTranscriptRunes is how much of the transcript of record the seed holds; a longer one gives its start and its
// end.
const followupTranscriptRunes = 100000

// followupPhotoRunes is how much of the photos' recognized text the seed holds, the earliest photos' first; the rest
// is cut (kb_get has it whole).
const followupPhotoRunes = 20000

// Read the minutes, remaining photos and transcript of record from the store that owns the follow-up.
type followupStore struct {
	writers     *writers.Writers
	readMinutes func(recordingwire.ID) (*recordingwire.Minutes, error)
	photoTexts  func(string) []recordingwire.PhotoText
	segments    func(recordingwire.ID) []kbwire.RecordingSegment
}

// followupRoute is POST /api/v1/recordings/{id}/followup.
func (s *Recordings) followupRoute(w http.ResponseWriter, r *http.Request) {
	if !meetingCaller(w, r) {
		return
	}
	e := s.meetingEngine(w, r)
	if e == nil {
		return
	}
	raw, ok := meetingBody(w, r, maxMeetingSendBody, "32 MiB")
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, _, ok := meetingRecording(w, e, id); !ok {
		return
	}
	msg, err := parseMeetingMessage(raw)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	store := followupOf(e)
	m, rec, err := store.writers.MeetingRead(id)
	if err != nil {
		writeMeetingError(w, err)
		return
	}
	switch {
	case meetingRunning(rec, m, time.Now()):
		apierr.WriteCode(w, http.StatusConflict, codeMeetingRunning, i18n.Err("assistant-meeting.meeting_running"))
		return
	// A trimmed recording keeps chars in meta.json with its transcript gone, so its only material is its minutes (an
	// all-day one past recording_days keeps its recap and no minutes: nothing to seed a follow-up with).
	case (rec.Chars == 0 || rec.Trimmed()) && !store.writers.HasMinutes(string(rec.ID)):
		apierr.WriteCode(w, http.StatusConflict, codeNoMaterial, i18n.Err("assistant-meeting.no_material"))
		return
	}
	ctx, cancel := meetingSendCtx(r)
	defer cancel()
	conv, created, err := s.followupSend(ctx, store, string(rec.ID), msg)
	if err != nil {
		writeSendError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"followup": conv, "created": created, "client_msg_id": "followup-" + msg.ID})
}

// meetingRunning: recording rec's meeting is not over for a follow-up: no ended_at (counted as ended feedStale after
// its last upload, and a trimmed one as ended), or a room still starting, ready or unavailable. The rule is
// livealgo.MeetingRunning; the stored recording/meeting shapes are mapped onto the pure snapshot.
func meetingRunning(rec recordingwire.Recording, m recordingwire.Meeting, now time.Time) bool {
	in := livealgo.MeetingRunningInput{
		Trimmed:    rec.Trimmed(),
		EndedAtSet: rec.EndedAt != nil,
		Updated:    rec.Updated,
	}
	if m.Room != nil {
		in.RoomPresent = true
		in.RoomState = livealgo.RoomState(m.Room.State)
	}
	return livealgo.MeetingRunning(in, now)
}

// followupSend sends msg to recording id's follow-up, making it with msg the first time; the follow-up and whether
// this call made it.
func (s *Recordings) followupSend(ctx context.Context, store followupStore, id string, msg meetingMessage) (recordingwire.ConvView, bool, error) {
	unlock := s.meetLocks.lock(id)
	defer unlock()
	w := store.writers
	m, rec, err := w.MeetingRead(id)
	if err != nil {
		return recordingwire.ConvView{}, false, err
	}
	msgID := "followup-" + msg.ID
	opID := recordingwire.MeetingFollowupOpID(msg.ID)
	if f := m.Followup; f != nil && f.Pending {
		// A creation a restart left unsettled: the node's conversation under that id is the one (made by this call,
		// its message went with it); else a call other than the one making it drops the record and makes it now, and
		// the one making it makes it again under the same id.
		found, ok := s.followupFound(ctx, id, f)
		found.OpID = f.OpID // the call that made it
		switch {
		case ok && f.OpID == opID:
			s.followupSet(w, id, &found)
			return recordingwire.ConvView{MachineID: found.MachineID.String(), SessionID: found.SessionID.String()}, true, nil
		case ok:
			m.Followup = &found
			s.followupSet(w, id, &found)
		case f.OpID != opID:
			m.Followup = nil
			s.followupSet(w, id, nil)
		}
	}
	if f := m.Followup; f != nil && !f.Pending && f.SessionID != "" {
		if f.OpID == opID {
			// The call that made it, repeated (its answer lost, its receipt left unknown): its words went with the
			// creation; nothing is sent again.
			return recordingwire.ConvView{MachineID: f.MachineID.String(), SessionID: f.SessionID.String()}, true, nil
		}
		p := map[string]any{"session_id": f.SessionID.String(), "text": msg.Text, "client_msg_id": msgID}
		if len(msg.Images) > 0 {
			p["images"] = msg.Images
		}
		s.UserSpoke(ctx, SessionRef{MachineID: f.MachineID.String(), SessionID: f.SessionID.String()})
		params, err := s.SendParams(ctx, SendParams{MachineID: f.MachineID.String(), SessionID: f.SessionID.String(), Params: p})
		if err != nil {
			return recordingwire.ConvView{}, false, err
		}
		if err := s.sendOnce(ctx, f.MachineID.String(), params); err != nil {
			return recordingwire.ConvView{}, false, err
		}
		return recordingwire.ConvView{MachineID: f.MachineID.String(), SessionID: f.SessionID.String()}, false, nil
	}
	machine := s.settings(ctx).MachineID
	if machine == "" {
		return recordingwire.ConvView{}, false, s.h.MissingAssistantMachine(ctx)
	}
	want := meetingSessionID(id, partFollowup)
	pending := &recordingwire.MeetingFollowup{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(want), Pending: true, OpID: opID}
	if !s.followupSet(w, id, pending) {
		return recordingwire.ConvView{}, false, errors.New("the meeting could not be written")
	}
	text := s.followupSeed(ctx, store, rec, m, msg.Text)
	sess, err := s.h.StartSignedIn(ctx, StartParams{Text: text, Images: msg.Images, Origin: OriginMeetingFollowup, OriginRef: id, MachineID: machine,
		NewSessionID: want, ClientMsgID: msgID})
	if err != nil {
		return recordingwire.ConvView{}, false, err
	}
	s.titleFixed(sess.MachineID, sess.SessionID, rec.StartedAt, titleMeeting, feedMeetingName(rec, s.location(ctx)))
	made := &recordingwire.MeetingFollowup{MachineID: wireids.MachineID(sess.MachineID), SessionID: wireids.SessionID(sess.SessionID), OpID: opID}
	s.followupSet(w, id, made)
	return recordingwire.ConvView{MachineID: sess.MachineID, SessionID: sess.SessionID}, true, nil
}

// followupSet writes recording id's follow-up (nil: none); false when it could not be written.
func (s *Recordings) followupSet(w *writers.Writers, id string, f *recordingwire.MeetingFollowup) bool {
	if _, err := w.MeetingUpdate(id, func(m *recordingwire.Meeting, _ recordingwire.Recording) error { m.Followup = f; return nil }); err != nil {
		s.logf("meeting %s: follow-up: %v", short(id), err)
		return false
	}
	return true
}

// followupFound is the follow-up a pending creation f made, when there is one: the conversation under its id on its
// computer, else one whose origin says it is this recording's follow-up (a node that started it under its own id).
func (s *Recordings) followupFound(ctx context.Context, id string, f *recordingwire.MeetingFollowup) (recordingwire.MeetingFollowup, bool) {
	if _, ok := s.h.Session(ctx, f.MachineID.String(), f.SessionID.String()); ok {
		return recordingwire.MeetingFollowup{MachineID: f.MachineID, SessionID: f.SessionID}, true
	}
	for _, o := range s.originsOf(ctx, OriginMeetingFollowup) {
		if o.ref == id {
			return recordingwire.MeetingFollowup{MachineID: wireids.MachineID(o.machine), SessionID: wireids.SessionID(o.session)}, true
		}
	}
	return recordingwire.MeetingFollowup{}, false
}

// followupSeed is the follow-up's first message: the meeting's material in a context block (prompts/meeting/
// followup_seed.md), then the owner's text.
func (s *Recordings) followupSeed(ctx context.Context, store followupStore, rec recordingwire.Recording, m recordingwire.Meeting, text string) string {
	loc := s.location(ctx)
	d := prompts.MeetingFollowupSeed{Title: feedMeetingName(rec, loc), Started: rec.StartLabelWithZone(loc),
		RecordingID: string(rec.ID), Trimmed: rec.Trimmed(), Text: text}
	if rec.Calendar != nil {
		d.Calendar = oneLine(rec.Calendar.Title)
	}
	if m.Private != nil {
		d.PrivateSet, d.Private = true, *m.Private
	}
	if mins, err := store.readMinutes(rec.ID); err == nil {
		d.Minutes = strings.TrimSpace(mins.Markdown)
	}
	if rec.Trimmed() {
		return prompts.RenderMeetingFollowupSeed(d)
	}
	// The photos still listed: their words after the minutes, the room's notes on them with the room thread. One the
	// owner deleted is in neither (a follow-up made before keeps its copy).
	budget := followupPhotoRunes
	for _, p := range meetingPhotos(store.photoTexts(string(rec.ID))) {
		if n := utf8.RuneCountInString(p.Text); n > budget {
			p.Text, d.PhotosCut = cutRunes(p.Text, budget), true
		}
		budget -= utf8.RuneCountInString(p.Text)
		if p.Caption != "" || p.Text != "" {
			d.Photos = append(d.Photos, p)
		}
		if p.Note != "" {
			d.Notes = append(d.Notes, p)
		}
	}
	if l, _, err := store.writers.LiveRead(string(rec.ID)); err == nil {
		d.Topics = meetingTopics(l.Topics)
		for _, h := range l.Highlights { // at their place in the transcript below
			d.Highlights = append(d.Highlights, prompts.MeetingHighlight{At: meetingClock(h.At), Text: oneLine(h.Text)})
		}
		for _, a := range l.Asks {
			if a.State == askAnswered {
				q := a.Question
				if q == "" && len(a.Heard) > 0 {
					q = a.Heard[len(a.Heard)-1].Text
				}
				d.Thread = append(d.Thread, prompts.MeetingQA{Question: oneLine(q), Answer: oneLine(a.Answer)})
			}
		}
	}
	var lines []string
	for _, sg := range recordingwire.MeetingLines(store.segments(rec.ID)) { // Persona's echo is not the meeting's (#5905)
		lines = append(lines, "["+meetingClock(sg.Start)+"] "+oneLine(sg.Text))
	}
	d.Transcript, d.Cut = cutMiddle(strings.Join(lines, "\n"), followupTranscriptRunes)
	return prompts.RenderMeetingFollowupSeed(d)
}

// cutMiddle is s within n runes: its start and its end with the middle left out; true when it was cut. The rule is
// livealgo.CutMiddle.
func cutMiddle(s string, n int) (string, bool) { return livealgo.CutMiddle(s, n) }
