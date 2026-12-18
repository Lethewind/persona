package recording

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Just me (docs/assistant/meeting-minutes.md "Just me"): the owner's private question during a meeting goes to the
// main chat (one is started when there is none) as their own message, with the meeting named in a collapsed context
// block. Nothing of it is stored with the recording. The turn it starts carries a mark, owned by the resident
// meetingsessionapp.Service the assistant owns and reached here through Host's SessionPort, kept with the main chat
// until that turn ends and for at most its max: while it stands nothing of the turn reaches a screen other than the
// meeting page (no completion push, nothing mirrored to the Lark bot or the channels, notify_user and phone_notify
// push nothing, a card it raises is pushed without its content). A turn that stops with background work still running
// has not ended: the turn that work's report wakes is the same work, and keeps the mark (its end is the held work's
// one completion push, fleet_push.go).

const justMeMsgPrefix = "just-me-"

// justMeRoute is POST /api/v1/recordings/{id}/just-me.
func (s *Recordings) justMeRoute(w http.ResponseWriter, r *http.Request) {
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
	_, rec, ok := meetingRecording(w, e, id)
	if !ok {
		return
	}
	msg, err := parseMeetingMessage(raw)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	switch {
	case rec.Kind != recordingwire.RecordingMeeting:
		apierr.WriteCode(w, http.StatusConflict, codeNotMeeting, i18n.Err("assistant-meeting.not_meeting"))
		return
	case rec.EndedAt != nil:
		apierr.WriteCode(w, http.StatusConflict, codeMeetingEnded, i18n.Err("assistant-meeting.meeting_ended"))
		return
	}
	ctx, cancel := meetingSendCtx(r)
	defer cancel()
	loc := s.location(ctx)
	cal := ""
	if rec.Calendar != nil {
		cal = oneLine(rec.Calendar.Title)
	}
	text := prompts.RenderMeetingJustMe(prompts.MeetingJustMe{Title: feedMeetingName(rec, loc), Calendar: cal, RecordingID: string(rec.ID),
		At: timeInMeeting(rec, time.Now()), Text: msg.Text})
	msgID := justMeMsgPrefix + msg.ID
	machine, session, err := s.justMeSend(ctx, text, msg.Images, msgID)
	if err != nil {
		writeSendError(w, err)
		return
	}
	apierr.WriteJSON(w, map[string]any{"conversation": map[string]string{"machine_id": machine, "session_id": session}, "client_msg_id": msgID})
}

// justMeSend sends text to the main chat as the owner's own message under msgID, its turn marked first; a main chat
// is started with it when there is none. The main chat it went to.
func (s *Recordings) justMeSend(ctx context.Context, text string, images []proto.Image, msgID string) (string, string, error) {
	cfg := s.settings(ctx)
	if cfg.Main == "" || cfg.MachineID == "" {
		// Marked under the id it is started with, before it starts: its turn may end before the start answers.
		want := meetingSessionID(msgID+":"+randomHex(8), "main")
		undo := func() {}
		if cfg.MachineID != "" {
			undo = s.h.SessionJustMeMark(cfg.MachineID, want)
		}
		sess, err := s.start(ctx, StartParams{Main: true, Text: text, Images: images, NewSessionID: want, ClientMsgID: msgID})
		if err != nil {
			if sendNotDelivered(err) {
				undo()
			}
			return "", "", err
		}
		if sess.SessionID != want || !s.sameMachine(sess.MachineID, cfg.MachineID) {
			undo()
			_ = s.h.SessionJustMeMark(sess.MachineID, sess.SessionID) // a node that picked its own id
		}
		return sess.MachineID, sess.SessionID, nil
	}
	machine, session := cfg.MachineID, cfg.Main
	p := map[string]any{"session_id": session, "text": text, "client_msg_id": msgID}
	if len(images) > 0 {
		p["images"] = images
	}
	params, err := s.SendParams(ctx, SendParams{MachineID: machine, SessionID: session, Params: p})
	if err != nil {
		return "", "", err
	}
	undo := s.h.SessionJustMeMark(machine, session)
	s.UserSpoke(ctx, SessionRef{MachineID: machine, SessionID: session})
	if err := s.sendOnce(ctx, machine, params); err != nil {
		if sendNotDelivered(err) {
			undo()
		}
		return "", "", err
	}
	return machine, session, nil
}

// sendNotDelivered reports errors where the message never reached the computer, so a provisional Just me mark is
// safe to roll back (unlike timeouts or mid-flight drops where the turn may still run).
func sendNotDelivered(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && re.Code == CodeBadRequest {
		return true
	}
	return errors.Is(err, ErrNoDevice) || offlineErr(err)
}

// errJustMe is how a Just me turn's notify_user answers: the text stays in the conversation, which the meeting page
// shows; nothing is pushed.
var errJustMe = errors.New("just me")

// justMeNotice is what notify_user says in a Just me turn.
func justMeNotice(l i18n.Lang) string { return i18n.T(l, "assistant-meeting.just_me_notify") }
