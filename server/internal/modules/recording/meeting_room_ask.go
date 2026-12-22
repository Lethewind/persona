package recording

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/turnerr"
)

// Asking the room (docs/assistant/meeting-minutes.md "Asking the room"): in a room meeting POST …/ask is answered by
// the room conversation. A typed or spoken question goes to the room as the owner's own message, the question's text
// only; a heard one as a message with source meeting, the lines before the tap in a context block. Each attempt's
// message has client_msg_id ask-<id>-<k> and is kept with the ask (recordingwire.AskAttempt), so a restart looks for it and its
// turn in the room before it decides anything, and asking a failed ask again reaches the room again. The answer is the
// room's reply to that message, Markdown removed and cut at a sentence end. Which way an ask goes (via) is fixed when
// its first attempt goes out: the room while it is ready; meeting.answer while it is unavailable or once it ended;
// while it is starting the ask waits for it.

// The asks' extra states (the contract's).
const (
	askSpoken         = "spoken"
	askNoAnswer       = "no_answer"
	askRoomUnavailble = "room_unavailable"
)

// How often an ask in the room looks at it, and how long it waits for a turn running there before it goes; tests
// shorten them.
// askMsgID is the client_msg_id of attempt k of ask id.
func askMsgID(id string, k int) string { return fmt.Sprintf("ask-%s-%d", id, k) }

// answerInRoom answers ask a of recording id, a room meeting: it waits for a starting room, fixes its way (via) at
// its first attempt and answers in the room, or from meeting material. resumed: a restart left it pending (its
// attempt, if it has one, may be in the room already).
func (s *Recordings) answerInRoom(ctx context.Context, w *writers.Writers, id string, a recordingwire.LiveAsk) recordingwire.LiveAsk {
	if a.Via == "" {
		via, ok := s.roomVia(ctx, w, id)
		if !ok {
			return failAsk(a, askInterrupted) // the service is stopping: asked again after the restart
		}
		if via == recordingwire.AskViaMaterial {
			a.Via = via
			s.askNote(w, id, a.ID, func(x *recordingwire.LiveAsk) { x.Via = via })
			return s.answerMaterial(ctx, w, id, a)
		}
		a.Via = via
	}
	if a.Via == recordingwire.AskViaMaterial {
		return s.answerMaterial(ctx, w, id, a)
	}
	return s.answerRoomTurn(ctx, w, id, a)
}

// roomVia is the way an ask of recording id goes now: the room once it is ready, meeting.answer once it is
// unavailable or over; while it is starting (or about to) it waits. False when ctx ended first.
func (s *Recordings) roomVia(ctx context.Context, w *writers.Writers, id string) (string, bool) {
	for {
		changed, unwait := s.room.wait(id)
		m, r, err := w.MeetingRead(id)
		if err != nil || m.Room == nil {
			unwait()
			return recordingwire.AskViaMaterial, true
		}
		switch m.Room.State {
		case recordingwire.RoomReady:
			unwait()
			return recordingwire.AskViaRoom, true
		case recordingwire.RoomUnavailable, recordingwire.RoomEnded, recordingwire.RoomDeleted:
			unwait()
			return recordingwire.AskViaMaterial, true
		case "", recordingwire.RoomNone:
			if !r.Attending() {
				unwait()
				return recordingwire.AskViaMaterial, true
			}
			s.meetingKick(id) // its room is about to start
		}
		t := time.NewTimer(s.tm().askRoomPoll * 5)
		select {
		case <-ctx.Done():
			t.Stop()
			unwait()
			return "", false
		case <-changed:
		case <-t.C:
		}
		t.Stop()
		unwait()
	}
}

// answerMaterial is a's answer from meeting material (meeting.answer, as in #2981), within askTimeout.
func (s *Recordings) answerMaterial(ctx context.Context, w *writers.Writers, id string, a recordingwire.LiveAsk) recordingwire.LiveAsk {
	ctx, cancel := context.WithTimeout(ctx, s.tm().askTimeout)
	defer cancel()
	out := s.answerMeetingAsk(ctx, w, id, a)
	out.Via = recordingwire.AskViaMaterial
	return out
}

// askNote changes ask askID of recording id's live log with fn.
func (s *Recordings) askNote(w *writers.Writers, id, askID string, fn func(a *recordingwire.LiveAsk)) {
	if _, err := w.LiveUpdate(id, func(l *recordingwire.Live, _ recordingwire.Recording) error {
		i := slices.IndexFunc(l.Asks, func(x recordingwire.LiveAsk) bool { return x.ID == askID })
		if i < 0 || l.Asks[i].State != askPending {
			return errAskGone
		}
		fn(&l.Asks[i])
		return nil
	}); err != nil && !errors.Is(err, errAskGone) {
		s.logf("recording %s: question %s: %v", short(id), askID, err)
	}
}

// answerRoomTurn answers a in recording id's room: one ask at a time per room, after a batch turn running there;
// its latest attempt is sent (again, under the same id, when the room does not have it) and its turn read.
func (s *Recordings) answerRoomTurn(ctx context.Context, w *writers.Writers, id string, a recordingwire.LiveAsk) recordingwire.LiveAsk {
	var release func()
	for {
		rel, busy, ok := s.room.take(id)
		if ok {
			release = rel
			break
		}
		select {
		case <-ctx.Done():
			return failAsk(a, askInterrupted)
		case <-busy:
		}
	}
	defer release()
	m, r, err := w.MeetingRead(id)
	if err != nil || m.Room == nil || m.Room.SessionID == "" {
		return failAsk(a, askRoomUnavailble)
	}
	machine, session := m.Room.MachineID, m.Room.SessionID
	if m.Room.State != recordingwire.RoomReady && len(a.Attempts) == 0 {
		return failAsk(a, askRoomUnavailble)
	}
	var attempt recordingwire.AskAttempt
	if n := len(a.Attempts); n > 0 {
		attempt = a.Attempts[n-1]
	}
	transcript := busTranscript{s: s, machine: machine, session: session}
	if attempt.K == 0 || attempt.SentAt.IsZero() {
		if attempt.K == 0 {
			attempt = recordingwire.AskAttempt{K: 1, MsgID: askMsgID(a.ID, 1)}
		}
		if !s.roomWaitFree(ctx, w, id, machine, session) {
			return failAsk(a, askInterrupted)
		}
		attempt.Base = s.h.LastSeq(ctx, machine, session)
		text, src, failed := s.roomAskMessage(ctx, w, id, r, &a)
		if failed != "" {
			return failAsk(a, failed)
		}
		attempt.SentAt = time.Now().UTC()
		s.askNote(w, id, a.ID, func(x *recordingwire.LiveAsk) {
			x.Via, x.Heard, x.Question = recordingwire.AskViaRoom, a.Heard, a.Question
			x.Attempts = append(slices.DeleteFunc(x.Attempts, func(y recordingwire.AskAttempt) bool { return y.K == attempt.K }), attempt)
		})
		if err := s.roomSendAsk(ctx, machine, session, attempt.MsgID, text, src); err != nil {
			s.logf("recording %s: question %s to its room: %v", short(id), a.ID, err)
			if errors.Is(ctx.Err(), context.Canceled) {
				return failAsk(a, askInterrupted)
			}
			return failAsk(a, askModelError)
		}
	}
	deadline := attempt.SentAt.Add(s.tm().askTimeout)
	run := &channel.Run{MsgIDs: []string{attempt.MsgID}, Base: attempt.Base}
	resent := false
	for {
		row, found, rowErr := s.attendeeRow(ctx, machine, session)
		reading, err := channel.ReadTurn(ctx, transcript, run)
		working := rowErr != nil || found && roomWorking(row)
		switch {
		case err != nil:
		case reading.Found && !working && strings.TrimSpace(reading.Answer) != "" &&
			(!found || !row.UpdatedAt.Before(attempt.SentAt) || time.Since(attempt.SentAt) > 2*s.tm().askRoomPoll):
			// Its row says how the turn ended once it is from after the message (a moment later at most): Claude Code's
			// own words for a failed request ("Not logged in · Please run /login") are no answer.
			if failed := roomTurnError(row, found, attempt.SentAt, reading.Answer); failed != "" {
				s.logf("recording %s: question %s: its room's turn failed: %s", short(id), a.ID, failed)
				if te, _ := latestTurnError(row); te != "" && !turnerr.TurnErrorTransient(row) {
					s.roomCannotAnswer(w, id)
				}
				return failAsk(a, askModelError)
			}
			return roomAnswered(a, reading.Answer, s.room.takeSources(id))
		case reading.Found && !working && reading.Stopped != "":
			return failAsk(a, askNoAnswer)
		case reading.Found && !working && found && !row.UpdatedAt.Before(attempt.SentAt) && time.Since(attempt.SentAt) > 2*s.tm().askRoomPoll:
			return failAsk(a, askNoAnswer) // its turn ended with no text
		case !reading.Found && !working && !resent && time.Since(attempt.SentAt) > 10*s.tm().askRoomPoll:
			// Its message is not in the room (a restart cut its send off): sent again under the same id.
			resent = true
			text, src, failed := s.roomAskMessage(ctx, w, id, r, &a)
			if failed != "" {
				return failAsk(a, failed)
			}
			if err := s.roomSendAsk(ctx, machine, session, attempt.MsgID, text, src); err != nil {
				s.logf("recording %s: question %s to its room again: %v", short(id), a.ID, err)
			}
		}
		if !time.Now().Before(deadline) {
			return failAsk(a, askModelTimeout)
		}
		t := time.NewTimer(s.tm().askRoomPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return failAsk(a, askInterrupted)
		case <-t.C:
		}
	}
}

// roomTurnError is the error the room's turn that answered with answer ended in, as its row says it (found: there is
// one), "" for none: the row's turn error when the row is from after sentAt or the error is the answer itself.
func roomTurnError(row proto.Session, found bool, sentAt time.Time, answer string) string {
	if !found {
		return ""
	}
	te, _ := latestTurnError(row)
	if te == "" || row.UpdatedAt.Before(sentAt) && te != strings.TrimSpace(answer) {
		return ""
	}
	return te
}

// roomCannotAnswer makes recording id's ready room unavailable after a turn that failed on what the owner must fix
// (the sign-in, a key, the model, a usage limit): the asks after it are answered from meeting material, and the room
// is started again after roomRetry.
func (s *Recordings) roomCannotAnswer(w *writers.Writers, id string) {
	now := time.Now().UTC()
	s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) {
		if rm.State == recordingwire.RoomReady {
			rm.State, rm.Problem, rm.RetryAt = recordingwire.RoomUnavailable, recordingwire.RoomStartFailed, now.Add(roomRetry)
		}
	})
	s.roomAsksFallBack(id)
}

// roomWaitFree waits while recording id's room on machine runs a turn (a batch), at most askRoomWait; a room started
// with lean batches also while its conversation is being compacted (#8253): its row shows it running, or the manager
// asked for one that has not ended (roomCompactPending), as long as a compaction may run (roomCompactLost, the node's
// own limit). An ask goes after it, never into a compaction. False when ctx ended.
func (s *Recordings) roomWaitFree(ctx context.Context, w *writers.Writers, id, machine, session string) bool {
	began := time.Now()
	lean := false
	for first := true; ; first = false {
		row, found, err := s.attendeeRow(ctx, machine, session)
		var ln recordingwire.MeetingRoomLean
		if first || lean { // an older room's record is not read again
			if m, _, merr := w.MeetingRead(id); merr == nil && m.Room != nil && m.Room.Batching >= recordingwire.RoomBatchingLean {
				lean, ln = true, m.Room.Lean
			}
		}
		switch {
		case lean && (found && roomCompacting(row) || roomCompactPending(ln, row, found && err == nil, s.attendNow())):
			if time.Since(began) >= roomCompactLost {
				return true
			}
		case err == nil && (!found || !roomWorking(row)):
			return true
		case time.Since(began) >= s.tm().askRoomWait:
			return true
		}
		t := time.NewTimer(s.tm().askRoomPoll)
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
	}
}

// roomAskMessage is the message ask a sends recording r's room: a typed or spoken question as it is (the owner's
// own, no message source), a heard one the lines before the tap (message source meeting); a.Heard is set for it. A
// failure (nothing_heard, model_error) when there is nothing to send.
func (s *Recordings) roomAskMessage(ctx context.Context, reader liveReader, id string, r recordingwire.Recording, a *recordingwire.LiveAsk) (string, *proto.MessageSource, string) {
	if a.QuestionSource != askHeard {
		return a.Question, nil, ""
	}
	l, err := s.awaitHeard(ctx, reader, id, *a)
	if err != nil {
		return "", nil, askModelError
	}
	heard := heardLines(l.Segments, *a.At)
	if len(heard) == 0 {
		return "", nil, askNothingHeard
	}
	a.Heard = heard
	d := prompts.MeetingRoomHeard{Owner: s.owner(ctx), At: meetingClock(*a.At), Captions: a.Captions}
	for _, sg := range heard {
		d.Lines = append(d.Lines, prompts.MeetingLine{At: meetingClock(sg.Start), Text: oneLine(sg.Text)})
	}
	return prompts.RenderMeetingRoomHeard(d), &proto.MessageSource{Kind: proto.SourceMeeting, Title: feedMeetingName(r, s.location(ctx))}, ""
}

// roomSendAsk sends an ask's message into the room under the hub's once-only guard: a message id already delivered is
// not sent again.
func (s *Recordings) roomSendAsk(ctx context.Context, machine, session, msgID, text string, src *proto.MessageSource) error {
	p := map[string]any{"session_id": session, "text": text, "client_msg_id": msgID, "resume_only": true}
	if src != nil {
		p["message_source"] = src
		p["text"] = prompts.MessageSourceText(text, src)
	}
	sctx, cancel := context.WithTimeout(ctx, feedSendWait)
	defer cancel()
	return s.sendOnce(sctx, machine, p)
}

// roomAnswered is a, answered with the room's reply: Markdown removed, cut at a sentence end to maxAnswerRunes.
func roomAnswered(a recordingwire.LiveAsk, reply string, sources []recordingwire.AskSource) recordingwire.LiveAsk {
	answer := plainAnswer(stripMarkdown(reply))
	if answer == "" || a.Captions && strings.Trim(answer, " .。") == prompts.MeetingNoAnswer {
		return failAsk(a, askNoAnswer) // a caption question that was not for Persona ends here: nobody is told
	}
	now := time.Now().UTC().Truncate(time.Second)
	if sources == nil {
		sources = []recordingwire.AskSource{}
	}
	a.State, a.Answer, a.Error, a.Sources, a.AnsweredAt, a.Via = askAnswered, answer, "", sources, &now, recordingwire.AskViaRoom
	return a
}

// stripMarkdown is a reply without Markdown: links as their text, no headings, list marks or quotes. The rule is
// livealgo.StripMarkdown (its patterns are precompiled with the standard library).
func stripMarkdown(s string) string { return livealgo.StripMarkdown(s) }
