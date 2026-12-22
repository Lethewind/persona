package recording

import (
	"cmp"
	"context"
	"errors"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/modules/recording/writers"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/recordingwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The meeting's room conversation (docs/assistant/meeting-minutes.md "Meeting conversation (#3862)", "The room
// conversation"): a room meeting (one whose upload carries room, writers/meeting.go) is attended by a conversation of its
// own, a guest of kind meeting on the assistant's computer, limited to meeting material: Claude Code only, no runtime
// tools, its own directory with a meeting CLAUDE.md, none of the owner's Claude Code setup (node/assistant_guest.go),
// and only the meeting tools, bound to its recording (meeting_room_tools.go). It is a side exchange everywhere
// (meeting_turns.go takes its every turn for a meeting turn).
//
// Its state is meeting.json's (recordingwire.MeetingRoom): none until the role is not off, then starting (made once, also across
// a restart: the creation is written as pending, under a session id derived from the recording, before the node is
// asked), ready, or unavailable with a problem (machine_offline and start_failed retried every minute); ended at the
// meeting's end; deleted at the transcript's cut or with the recording (RoomsSweep). The feeder looks at a
// room meeting as it looks at an attended one (attendLook → roomLook): it moves the room along and feeds it batches.

// purposeMeetingRoom is the model purpose a room starts on (#7980, the In-meeting conversation): the main chat's
// launcher, model and effort until it is set apart in Model settings, always on Claude Code's CLI (models_room.go).
const purposeMeetingRoom = recordingwire.PurposeMeetingRoom

// Origins of a meeting's conversations (proto.Session.Origin): the room, and the follow-up made after the meeting.
const (
	OriginMeeting         = "meeting"
	OriginMeetingFollowup = "meeting_followup"
)

// titleMeeting is the kind in a meeting conversation's title, "MMDD | 会议 | <meeting title>".
const titleMeeting = "会议" // i18n-ignore: a title's kind, stored as titleKinds are

// The room's times.
const (
	roomStartWithin = 2 * time.Minute // a start not ready by then failed: start_failed
	roomRetry       = time.Minute     // machine_offline and start_failed are tried again
)

// meetingRoomDir is where the rooms' directories are on the assistant's computer, relative to the home as the node
// names them (node/assistant_guest.go guestMeetingDir).
var meetingRoomDir = compat.StateDir + "/guest-meeting"

// The parts of a meeting a conversation is made for: the session id of each is derived from the recording.
const (
	partRoom     = "room"
	partFollowup = "followup"
)

// meetingSessionID is the session id of recording's conversation part: a UUID derived from both, so a creation asked
// again after a restart asks for the same one. The derivation is livealgo.MeetingSessionID.
func meetingSessionID(recording, part string) string {
	return livealgo.MeetingSessionID(recording, part)
}

// meetingEnd is when recording r's meeting is over for its room ("The meeting's end"): the first upload carrying both
// ended_at and complete, else feedEndWait after the first one carrying ended_at; a meeting no upload ended is over
// feedStale after its last upload, and a trimmed one has ended. Zero while none of these has come; due says it has.
// The rule is livealgo.MeetingEnd; the stored recording/live shapes are mapped onto the pure snapshot.
func meetingEnd(r recordingwire.Recording, l recordingwire.Live, now time.Time) (at time.Time, due bool) {
	return livealgo.MeetingEnd(livealgo.MeetingEndInput{
		Trimmed:     r.Trimmed(),
		EndedAtSet:  r.EndedAt != nil,
		Complete:    r.Complete,
		LiveEndedAt: l.EndedAt,
		Updated:     r.Updated,
	}, now)
}

// A room reads images from the same knowledge base that tracks their delivery.
type roomStore struct {
	writers *writers.Writers
	// photoImage and artifactImage read one whole legacy media asset through
	// KBDocStore.GetAsset (reserved photo-<n> / artifact-<n> ids), preserving
	// the historical not-found/deleted error classifications.
	photoImage, artifactImage func(ctx context.Context, id string, n int) (string, []byte, error)
}

// roomLook is attendLook for a room meeting: it moves the room along (starting it, retrying it, ending it) and feeds
// it what is due; when to look again (zero: when it next changes).
func (s *Recordings) roomLook(ctx context.Context, store roomStore, id string, l recordingwire.Live, r recordingwire.Recording, now time.Time) time.Time {
	w := store.writers
	room := r.Conv.Room
	endAt, ended := meetingEnd(r, l, now)
	var next time.Time
	if !ended {
		next = endAt // the end is looked at when it is due
	}
	switch room.State {
	case "", recordingwire.RoomNone:
		if ended || !r.Attending() {
			return time.Time{} // none: the role has been off from the start, also after the end
		}
		return feedEarliest(s.roomStart(ctx, w, id, now), next)
	case recordingwire.RoomStarting:
		switch {
		case ended:
			s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) { rm.State = recordingwire.RoomEnded })
			return time.Time{}
		case now.Sub(room.StartingAt) >= roomStartWithin:
			s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) {
				rm.State, rm.Problem, rm.Pending, rm.RetryAt = recordingwire.RoomUnavailable, recordingwire.RoomStartFailed, false, now.Add(roomRetry)
			})
			s.roomAsksFallBack(id)
			return feedEarliest(now.Add(roomRetry), next)
		}
		return feedEarliest(s.roomStart(ctx, w, id, now), next)
	case recordingwire.RoomUnavailable:
		if ended {
			s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) { rm.State = recordingwire.RoomEnded })
			return time.Time{}
		}
		if room.Problem != recordingwire.RoomMachineOffline && room.Problem != recordingwire.RoomStartFailed {
			return next // runtime_unsupported and node_too_old are not tried again
		}
		if !r.Attending() {
			return next // nothing to attend: tried again once the role is on
		}
		if now.Before(room.RetryAt) {
			return feedEarliest(room.RetryAt, next)
		}
		return feedEarliest(s.roomStart(ctx, w, id, now), next)
	case recordingwire.RoomReady:
		if ended {
			return s.roomEnding(ctx, store, id, l, r, now)
		}
		return feedEarliest(s.roomFeed(ctx, store, id, l, r, now, false), next)
	}
	return time.Time{} // ended, deleted: nothing more until the sweep deletes it
}

// roomSet changes recording id's room with fn (writers.MeetingUpdate); what it is after, false when it could not be written.
func (s *Recordings) roomSet(w *writers.Writers, id string, fn func(rm *recordingwire.MeetingRoom)) (recordingwire.MeetingRoom, bool) {
	m, err := w.MeetingUpdate(id, func(m *recordingwire.Meeting, _ recordingwire.Recording) error {
		if m.Room == nil {
			return errNoRoom
		}
		fn(m.Room)
		return nil
	})
	if err != nil {
		if !errors.Is(err, kbwire.ErrNotFound) && !errors.Is(err, recordingwire.ErrRecordingDeleted) && !errors.Is(err, errNoRoom) {
			s.logf("meeting %s: room: %v", short(id), err)
		}
		return recordingwire.MeetingRoom{}, false
	}
	return *m.Room, true
}

var errNoRoom = errors.New("not a room meeting")

// roomStart starts recording id's room, or settles a start a restart left pending: under the session id derived
// from the recording, written as pending first, so the node makes it once ("Made once"). When to look again.
func (s *Recordings) roomStart(ctx context.Context, w *writers.Writers, id string, now time.Time) time.Time {
	machine := s.settings(ctx).MachineID
	sid := meetingSessionID(id, partRoom)
	room, ok := s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) {
		if rm.State == "" || rm.State == recordingwire.RoomNone {
			rm.Batching = recordingwire.RoomBatchingLean // started by this manager: lean batches (meeting_room_lean.go)
		}
		if rm.State != recordingwire.RoomStarting {
			rm.State, rm.StartingAt = recordingwire.RoomStarting, now
		}
		if !rm.Pending || rm.SessionID == "" {
			if rm.SessionID == "" || rm.MachineID == "" || !s.sameMachine(rm.MachineID, machine) {
				rm.SessionID = sid
			}
			rm.Pending, rm.MachineID = true, machine
		}
	})
	if !ok {
		return time.Time{}
	}
	machine = cmp.Or(room.MachineID, machine)
	unavailable := func(problem string) time.Time {
		s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) {
			rm.State, rm.Problem, rm.Pending, rm.RetryAt = recordingwire.RoomUnavailable, problem, false, now.Add(roomRetry)
		})
		s.roomAsksFallBack(id)
		return now.Add(roomRetry)
	}
	if machine == "" {
		return unavailable(recordingwire.RoomMachineOffline)
	}
	if _, online := s.attendeeMachine(ctx, machine); !online {
		return unavailable(recordingwire.RoomMachineOffline)
	}
	_, r, err := w.MeetingRead(id)
	if err != nil {
		return time.Time{}
	}
	got, problem, err := s.roomCreate(ctx, machine, sid, r)
	switch {
	case problem != "":
		return unavailable(problem)
	case err != nil:
		s.logf("meeting %s: start the room: %v", short(id), err)
		if now.Sub(room.StartingAt) >= roomStartWithin {
			return unavailable(recordingwire.RoomStartFailed)
		}
		return now.Add(feedBusyPoll) // tried again while it may still be ready in time
	}
	s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) {
		rm.State, rm.Problem, rm.Pending, rm.MachineID, rm.SessionID, rm.Started = recordingwire.RoomReady, "", false, machine, got, true
		rm.Told = r.AttendanceRole() // the role its first message named (roomHeader)
	})
	s.meetingKick(id) // the meeting so far, and the asks that waited for it
	return time.Time{}
}

// roomCreate makes recording r's room on machine under sid, or finds the one a start left there: its directory with
// the meeting CLAUDE.md, the book's guest and origin noted before the node is asked (its first tool calls come before
// the start answers), then the start with the meeting header. The session id it has; a problem (recordingwire.Room*) when the
// node cannot run a room, an error otherwise.
func (s *Recordings) roomCreate(ctx context.Context, machine, sid string, r recordingwire.Recording) (string, string, error) {
	lang := cmp.Or(strings.TrimSpace(r.Language), string(s.lang(ctx)))
	lean := r.Conv != nil && r.Conv.Room != nil && r.Conv.Room.Batching >= recordingwire.RoomBatchingLean // an older room keeps its own
	wantWebRead := s.meetingPolicy(ctx).RoomWebRead
	owner := s.owner(ctx)
	assistantName := s.hello(ctx).AssistantName
	renderMD := func(webSearch, webRead bool) string {
		return prompts.RenderMeetingRoomClaudeMD(prompts.MeetingRoomClaudeMD{
			Owner: owner, Assistant: assistantName, Language: lang, Lean: lean,
			WebSearch: webSearch, WebRead: webRead,
		})
	}
	md := renderMD(false, false)
	var prep struct {
		Cwd      string `json:"cwd"`
		Kind     string `json:"kind"`
		StartIDs bool   `json:"start_ids"`
		MaxTools int    `json:"max_tools"`
		WebRead  bool   `json:"web_read"`
	}
	dir := path.Join(meetingRoomDir, string(r.ID))
	if err := s.call(ctx, machine, DeviceAssistantGuestPrepare, map[string]any{"dir": dir, "claude_md": md, "kind": guestKindMeeting}, &prep); err != nil {
		if unknownMethod(err) {
			return "", recordingwire.RoomNodeTooOld, nil
		}
		if errors.Is(err, ErrNoDevice) || offlineErr(err) {
			return "", recordingwire.RoomMachineOffline, nil
		}
		return "", "", err
	}
	if prep.Kind != guestKindMeeting || !prep.StartIDs || prep.Cwd == "" {
		return "", recordingwire.RoomNodeTooOld, nil // an older node: it would start an ordinary guest, with the owner's setup
	}
	allowWebRead := wantWebRead && prep.WebRead
	if prep.WebRead {
		var ignored struct{}
		if err := s.call(ctx, machine, DeviceAssistantGuestPrepare, map[string]any{
			"dir":       dir,
			"claude_md": renderMD(prep.WebRead, allowWebRead),
			"kind":      guestKindMeeting,
		}, &ignored); err != nil {
			if errors.Is(err, ErrNoDevice) || offlineErr(err) {
				return "", recordingwire.RoomMachineOffline, nil
			}
			return "", "", err
		}
	}
	roomTools := meetingRoomStartToolNames(prep.MaxTools, s.h.RoomWorkTools())
	if err := s.guestSetRoom(ctx, machine, sid, string(r.ID), roomTools...); err != nil {
		return "", "", err // its tool calls could not be told from an ordinary guest's
	}
	adopted := r.Conv != nil && r.Conv.Room != nil && r.Conv.Room.SessionID != "" && r.Conv.Room.SessionID != sid
	if !adopted {
		s.originSet(ctx, machine, sid, OriginMeeting, string(r.ID), "")
		s.titleFixed(machine, sid, r.StartedAt, titleMeeting, feedMeetingName(r, s.location(ctx)))
	}
	text := prompts.RenderMeetingRoomHeader(roomHeader(r, lang, s.location(ctx)))
	params := map[string]any{"cwd": prep.Cwd, "text": text, "new_session_id": sid, "is_main": false,
		"guest":          map[string]any{"tools": roomTools, "kind": guestKindMeeting, "web_read": allowWebRead},
		"message_source": &proto.MessageSource{Kind: proto.SourceMeeting, Title: feedMeetingName(r, s.location(ctx))},
		"client_msg_id":  "meeting-" + r.ID}
	// The In-meeting conversation's launcher and model (the main chat's while it follows it). A room keeps them until
	// it is deleted.
	if err := s.h.ApplyModel(ctx, purposeMeetingRoom, params); err != nil {
		return "", "", err
	}
	delete(params, "permission_mode")
	finish := s.h.BeginAssistantStart(machine)
	defer finish()
	var res struct {
		SessionID    string `json:"session_id"`
		GuestRuntime bool   `json:"guest_runtime"`
	}
	params["config_dir"] = meetingProfile
	err := s.call(ctx, machine, DeviceAssistantSend, params, &res)
	if nodeOutdated(err) {
		delete(params, "config_dir") // a node too old to be told a profile: its conversations all start in that one
		err = s.call(ctx, machine, DeviceAssistantSend, params, &res)
	}
	if err != nil {
		switch {
		case guestAgentRefused(err):
			return "", recordingwire.RoomRuntimeUnsupported, nil
		case errors.Is(err, ErrNoDevice) || offlineErr(err):
			return "", recordingwire.RoomMachineOffline, nil
		}
		return "", "", err
	}
	if res.SessionID != "" && res.SessionID != sid {
		if !res.GuestRuntime {
			return "", recordingwire.RoomNodeTooOld, nil // it did not start under the id: a node that cannot make a room once
		}
		// A verified guest-isolated runtime uses its own runtime-prefixed session ID; mirror room ownership onto it so
		// follow-up turns, feeds, and teardown address the live runtime session directly (#20011).
		if err := s.guestSetRoom(ctx, machine, res.SessionID, string(r.ID), roomTools...); err != nil {
			return "", "", err
		}
		s.originSet(ctx, machine, res.SessionID, OriginMeeting, string(r.ID), "")
		// Drop the placeholder origin so RoomsSweep tracks only the adopted runtime session and never
		// misclassifies sid as an orphan to delete. Keep the sid guest mapping until roomDelete so node-side
		// GuestRoomID MCP lookups keep resolving for the room's lifetime.
		s.originDrop(ctx, sid)
		s.titleFixed(machine, res.SessionID, r.StartedAt, titleMeeting, feedMeetingName(r, s.location(ctx)))
		return res.SessionID, "", nil
	}
	if adopted {
		s.originSet(ctx, machine, sid, OriginMeeting, string(r.ID), "")
		s.titleFixed(machine, sid, r.StartedAt, titleMeeting, feedMeetingName(r, s.location(ctx)))
	}
	return sid, "", nil
}

// roomHeader is recording r's room header: its upload's title and calendar hint, when it started, its language and
// the room's role.
func roomHeader(r recordingwire.Recording, lang string, loc *time.Location) prompts.MeetingRoomHeader {
	h := prompts.MeetingRoomHeader{Title: feedMeetingName(r, loc), Started: r.StartedAt.In(loc).Format("2006-01-02 15:04 MST"),
		Language: lang, Role: r.AttendanceRole()}
	if c := r.Calendar; c != nil {
		h.Calendar = &prompts.MeetingCalendar{Title: oneLine(c.Title), Location: oneLine(c.Location)}
		for _, a := range c.Attendees {
			if a = oneLine(a); a != "" {
				h.Calendar.Attendees = append(h.Calendar.Attendees, a)
			}
		}
	}
	return h
}

// offlineErr: the call did not reach the machine (its node is not connected).
func offlineErr(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == CodeMachineOffline || re.Code == CodeNodeClosed) {
		return true
	}
	return errors.Is(err, rpc.ErrClosed)
}

// guestAgentRefused: the node will not run a room on what it has (not Claude Code, or a Claude Code it cannot start
// that way, or none).
func guestAgentRefused(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "guest conversation runs on Claude Code only") || strings.Contains(msg, proto.CodeClaudeMissing)
}

// roomFeed feeds recording id's room what is due (a batch, or with end the end batch), as the feeder feeds an
// attending session ("Feeding"), but with no meeting-turn mark, and held while an ask waits for the room or runs in
// it. The photos go before a batch, one a look (meeting_photos.go roomPhotos): none after the meeting's end, and only
// their withdrawals while the role is off; one whose sends keep failing lets the batch go and is looked at again
// soon. A room started with lean batches gets one at most every two minutes, the lists only at the boundaries, and its
// scheduled compaction (meeting_room_lean.go), which holds the photos and the batch while it may run. When to look
// again; with end, zero once the end batch went (or there was none to send) and no photo message is left failing.
func (s *Recordings) roomFeed(ctx context.Context, store roomStore, id string, l recordingwire.Live, r recordingwire.Recording, now time.Time, end bool) (next time.Time) {
	w := store.writers
	room := r.Conv.Room
	lean := room.Batching >= recordingwire.RoomBatchingLean
	if !r.Attending() {
		s.attendNote(w, id, func(l *recordingwire.Live) { l.FedTo, l.Problem = nil, "" }) // turned on again: the meeting so far
		_, withdraw := w.PhotosForRoom(id)
		if lean && !room.Lean.CompactStartedAt.IsZero() && len(withdraw) > 0 {
			// A compaction asked of the node holds the withdrawals too: settled here, none is started.
			if at, held, _ := s.roomCompaction(ctx, w, id, l, r, now, false, true, s.roomRowRead(ctx, room)); held {
				return at
			}
		}
		next, _ = s.roomPhotos(ctx, store, id, r, now, nil, withdraw, nil)
		return next
	}
	if roomAskWaiting(l) {
		// An ask a restart left pending is taken up again here too (settleAsksLocked), not only when the asks are
		// read: a phone that only streams lines reads none, and the batches, the end batch too, would wait for it.
		if fresh, _, err := s.asksRead(w, id); err == nil {
			l = fresh
		}
	}
	if roomAskWaiting(l) {
		return now.Add(feedBusyPoll) // an ask goes first; the batch after it
	}
	queued, withdraw := w.PhotosForRoom(id)
	artQueuedAll := w.ArtifactsForRoom(id)
	var artQueued []recordingwire.RoomArtifact
	var artNext time.Time
	if end {
		queued = nil // none after the meeting's end
	} else {
		for _, a := range artQueuedAll {
			if !a.NotBefore.IsZero() && now.Before(a.NotBefore) {
				artNext = feedEarliest(artNext, a.NotBefore)
				continue
			}
			artQueued = append(artQueued, a)
		}
	}
	if !artNext.IsZero() {
		defer func() { next = feedEarliest(next, artNext) }()
	}
	every, ln := feedBatchEvery, room.Lean
	var rd *roomRead      // a lean room's row, read once for the look's checks
	var compact time.Time // a look for the compaction before the next batch's
	if lean {
		every = roomLeanEvery
		read := s.roomRowRead(ctx, room)
		var held bool
		if compact, held, ln = s.roomCompaction(ctx, w, id, l, r, now, !end, len(queued) > 0 || len(withdraw) > 0 || len(artQueued) > 0, read); held {
			return compact // the photos, artifacts and batch wait for the compaction, as for a turn
		}
		defer func() { next = feedEarliest(next, compact) }()
		rd = &read
	}
	// A role changed since the room was last told goes first: the photos, artifacts and batch after its turn (#28665).
	if at, held := s.roomRole(ctx, w, id, r, now, rd); held {
		return at
	}
	photos, held := s.roomPhotos(ctx, store, id, r, now, queued, withdraw, rd)
	if held {
		return photos // the batch waits for the photo's turn
	}
	defer func() { next = feedEarliest(next, photos) }() // a photo message failing: tried again first at the next look
	if len(queued) > 0 || len(withdraw) > 0 {
		rd = nil // a photo message may have gone: the next send reads the room's row again
	}
	artifacts, artHeld := s.roomArtifacts(ctx, store, id, r, now, artQueued, rd)
	if artHeld {
		return artifacts // the batch waits for the shared artifact's turn
	}
	defer func() { next = feedEarliest(next, artifacts) }()
	if len(artQueued) > 0 {
		rd = nil // an artifact message may have gone: the batch reads the room's row again
	}
	if !end && !l.FedAt.IsZero() && now.Before(l.FedAt.Add(every)) {
		return l.FedAt.Add(every)
	}
	ref := recordingwire.SessionRef{MachineID: room.MachineID, SessionID: room.SessionID}
	fresh := l.FedTo == nil || !s.sameMachine(l.FedTo.MachineID, ref.MachineID) || l.FedTo.SessionID != ref.SessionID
	b := feedBatchOf(l, fresh, end)
	b.room, b.lists = true, true
	// The topics and the highlights so far, each to a room that has the tool to update them (one started before it
	// keeps its tools).
	if allowed, guest, err := s.guestOf(ctx, ref.MachineID, ref.SessionID); err == nil && guest {
		if slices.Contains(allowed, toolTopicsSet) {
			b.topics, b.topicsSoFar = true, l.Topics
		}
		if slices.Contains(allowed, toolHighlightsSet) {
			b.highlights, b.highlightsSoFar = true, l.Highlights
		}
	}
	// A lean room (both tools, their rules in its CLAUDE.md) sees the lists only at the boundaries: a batch with the
	// meeting so far (its first, or after its role was off), after its conversation was compacted, and every half hour.
	if lean && b.topics && b.highlights {
		b.lean, b.lists = true, fresh || roomListsDue(ln, now)
	}
	// The room answered its own asks: they are in its thread already, only the ones meeting.answer took are told.
	b.answers = slices.DeleteFunc(b.answers, func(a recordingwire.LiveAsk) bool { return a.Via == recordingwire.AskViaRoom })
	if b.empty() {
		if end && l.FedTo == nil {
			s.attendNote(w, id, func(l *recordingwire.Live) { l.EndFed = true })
			return time.Time{}
		}
		if !end {
			if !fresh && b.upto > l.Fed {
				s.attendNote(w, id, func(l *recordingwire.Live) { l.Fed = max(l.Fed, b.upto) })
			}
			return time.Time{}
		}
	}
	target, verdict := s.attendeeCheckRead(ctx, ref, now, id, rd)
	switch verdict {
	case "":
	case attendeeBusy:
		return now.Add(feedBusyPoll)
	default:
		return now.Add(feedRetry) // its computer away: the room is told what it missed once back
	}
	sent, err := s.feedSend(ctx, target, r, b)
	switch {
	case feedRefused(err):
		return now.Add(feedBusyPoll)
	case err != nil:
		s.logf("meeting %s: batch to its room: %v", short(id), err)
		return now.Add(feedRetry)
	}
	fedTo := target.ref
	s.attendNote(w, id, func(l *recordingwire.Live) {
		if fresh {
			l.Fed = b.upto
		} else {
			l.Fed = max(l.Fed, b.upto)
		}
		l.FedTo, l.FedAt, l.Problem = &fedTo, sent, ""
		for i := range l.Asks {
			if b.asks[l.Asks[i].ID] {
				l.Asks[i].Fed = true
			}
		}
		if end {
			l.EndFed = true
		}
	})
	if lean {
		ln = s.roomBatchNote(w, id, b, sent, ln)
		if fresh { // the feed position after it, as noted above: the span is read up to it
			l.Fed = b.upto
		} else {
			l.Fed = max(l.Fed, b.upto)
		}
		if roomCompactDue(l, ln) && !ln.Never && ln.CompactStartedAt.IsZero() {
			compact = feedEarliest(compact, feedLatest(now.Add(feedBusyPoll), ln.RetryAt)) // once the batch's turn ended
		}
	}
	if end {
		return now.Add(feedBusyPoll) // its turn ends, then the room
	}
	return sent.Add(every)
}

// roomAskWaiting: an ask of the meeting waits for the room or runs in it (pending, and not answered from material).
func roomAskWaiting(l recordingwire.Live) bool {
	for _, a := range l.Asks {
		if a.State == askPending && a.Via != recordingwire.AskViaMaterial {
			return true
		}
	}
	return false
}

// roomEnding ends a ready room at the meeting's end: with the role on, it gets the end batch and turns ended once
// that turn ends, feedEndWait after the end at the latest (an end batch not delivered by then is dropped); with the
// role off at once.
func (s *Recordings) roomEnding(ctx context.Context, store roomStore, id string, l recordingwire.Live, r recordingwire.Recording, now time.Time) time.Time {
	w := store.writers
	room := r.Conv.Room
	if room.EndingAt.IsZero() {
		if rm, ok := s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) { rm.EndingAt = now }); ok {
			room = &rm
		}
	}
	deadline := room.EndingAt.Add(feedEndWait)
	done := func() time.Time {
		s.roomSet(w, id, func(rm *recordingwire.MeetingRoom) { rm.State = recordingwire.RoomEnded })
		s.roomAsksFallBack(id)
		return time.Time{}
	}
	if !r.Attending() || !now.Before(deadline) {
		return done()
	}
	if l.EndFed {
		row, found, err := s.attendeeRow(ctx, room.MachineID, room.SessionID)
		if err == nil && (!found || !roomWorking(row) && !row.UpdatedAt.Before(l.FedAt)) {
			return done() // the end batch's turn ended
		}
		return feedEarliest(now.Add(feedBusyPoll), deadline)
	}
	next := s.roomFeed(ctx, store, id, l, r, now, true)
	if l2, _, err := w.LiveRead(id); err == nil && l2.EndFed && l2.FedTo == nil {
		return done() // nothing was ever said to it: no end to tell
	}
	return feedEarliest(cmp.Or(next, now.Add(feedBusyPoll)), deadline)
}

// roomWorking: the room's row says a turn runs (or is about to), or its conversation is being compacted (#8253): asks,
// batches and photos wait for that as for a turn.
func roomWorking(row proto.Session) bool {
	return row.Status == proto.StatusWorking || row.Starting || row.State == proto.StateWorking || roomCompacting(row)
}

// roomCompacting: the room's row says its conversation is being compacted.
func roomCompacting(row proto.Session) bool {
	return row.Compaction != nil && row.Compaction.State == proto.CompactionRunning
}

// roomAsksFallBack wakes the asks of recording id waiting for its room: it turned unavailable or ended, so they go to
// meeting.answer (meeting_room_ask.go).
func (s *Recordings) roomAsksFallBack(id string) {
	s.room.wake(id)
}

// RoomsSweep deletes the rooms whose transcript is cut ("Deletion"), at every retention pass: a room of a
// trimmed recording, and one its origin record names for a recording that is gone, trimmed, or whose meeting.json does
// not name it (an older manager's trim or delete after a rollback removed the file). A node offline or too old for
// assistant.guest_delete is asked again at the next pass; the room stays ended meanwhile.
func (s *Recordings) RoomsSweep(ctx context.Context, p recordingwire.Provider) {
	w := writers.Of(p)
	if w == nil {
		return
	}
	type room struct{ recording, machine, session string }
	var rooms []room
	seen := map[string]bool{}
	for _, r := range w.RoomMeetings() {
		rm := r.Conv.Room
		if r.Trimmed() && rm.SessionID != "" && rm.State != recordingwire.RoomDeleted {
			rooms = append(rooms, room{string(r.ID), rm.MachineID, rm.SessionID})
			seen[rm.SessionID] = true
		}
	}
	for _, o := range s.originsOf(ctx, OriginMeeting) {
		if seen[o.session] {
			continue
		}
		m, r, err := w.MeetingRead(o.ref)
		switch {
		case errors.Is(err, kbwire.ErrNotFound), errors.Is(err, recordingwire.ErrRecordingDeleted):
		case err != nil:
			continue
		case r.Trimmed(), m.Room == nil, m.Room.SessionID != o.session:
		default:
			continue // its meeting's room, still within its recording's days
		}
		rooms = append(rooms, room{o.ref, o.machine, o.session})
	}
	for _, rm := range rooms {
		s.roomDelete(ctx, w, rm.recording, rm.machine, rm.session)
	}
}

// roomDelete deletes recording's room session on machine: the node removes its transcript and files, the hub forgets
// it, and meeting.json says deleted (while the recording keeps one). False when the node could not be asked.
func (s *Recordings) roomDelete(ctx context.Context, w *writers.Writers, recording, machine, session string) bool {
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := s.call(dctx, machine, DeviceAssistantGuestDelete, map[string]any{"dir": path.Join(meetingRoomDir, recording), "session_id": session}, nil)
	if err != nil {
		s.logf("meeting %s: delete its room: %v", short(recording), err)
		s.roomSet(w, recording, func(rm *recordingwire.MeetingRoom) {
			if rm.SessionID == session && rm.State != recordingwire.RoomDeleted {
				rm.State = recordingwire.RoomEnded // a copy is still on the assistant's computer
			}
		})
		return false
	}
	s.roomSet(w, recording, func(rm *recordingwire.MeetingRoom) {
		if rm.SessionID == session {
			rm.State, rm.Problem, rm.MachineID, rm.SessionID, rm.Pending = recordingwire.RoomDeleted, "", "", "", false
		}
	})
	if err := s.guestDrop(ctx, session); err != nil {
		s.logf("meeting %s: forget its room: %v", short(recording), err)
	}
	s.originDrop(ctx, session)
	if placeholder := meetingSessionID(recording, partRoom); placeholder != "" && placeholder != session {
		if err := s.guestDrop(ctx, placeholder); err != nil {
			s.logf("meeting %s: forget room placeholder: %v", short(recording), err)
		}
		s.originDrop(ctx, placeholder)
	}
	s.sessionsChanged(machine)
	return true
}

// roomRefusesSend refuses a message into a room that ended (POST /api/v1/sessions/{mid}/{sid}/messages): 409
// meeting_ended, the apps write in the follow-up instead. Nil for any other conversation.
func (s *Recordings) roomRefusesSend(ctx context.Context, machine, session, lang string) error {
	rec, ok, err := s.roomOf(ctx, machine, session)
	if err != nil || !ok {
		return nil
	}
	e, err := s.kbGet(ctx)
	if err != nil {
		return nil
	}
	m, _, err := writersOf(e).MeetingRead(rec)
	if err == nil && m.Room != nil && m.Room.SessionID == session && m.Room.State != recordingwire.RoomEnded && m.Room.State != recordingwire.RoomDeleted {
		return nil
	}
	return &rpc.Error{Code: CodeMeetingEnded, Message: i18n.T(s.h.AppLang(ctx, lang), "assistant-meeting.meeting_ended")}
}
