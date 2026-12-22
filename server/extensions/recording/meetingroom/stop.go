package meetingroom

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
)

// StopOutcome is the idempotent result of Stop.
type stopOutcome struct {
	State   StopState
	Changed bool
	Stopped bool
	Minutes bool
	Titles  bool
}

// StopOutcome is the exported alias.
type StopOutcome = stopOutcome

// endSideEffects makes room cleanup and post-meeting triggers at-most-once
// per recording even when a completion upload races the grace timer and both
// call EndMeeting.
type endSideEffects struct {
	mu      sync.Mutex
	cleaned bool
	event   bool
	minutes bool
	titles  bool
}

type endBook struct {
	mu   sync.Mutex
	byID map[string]*endSideEffects
}

func newEndBook() *endBook { return &endBook{byID: map[string]*endSideEffects{}} }

func (b *endBook) forID(id string) *endSideEffects {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.byID[id]
	if st == nil {
		st = &endSideEffects{}
		b.byID[id] = st
	}
	return st
}

// StopMeeting ends a meeting room. It ports stopMeeting/hubEnd's extension-
// side sequence with the expensive host actions behind ports:
//
//  1. while a delivered stop frame is inside the grace window, answer
//     "stopping" without closing the document;
//  2. ask a live recorder socket to stop itself when one is reachable and
//     ready -> "stopping"; the host's grace timer calls EndMeeting after the
//     grace window;
//  3. otherwise perform the hub end now: close the document at hubEnd, then
//     return "ended";
//  4. drop the real room/guest conversation and coalesce the stop event;
//  5. trigger the post-meeting minutes (silent) and title sweep.
//
// The docwriter stays open until the recorder flushes or hubEnd runs, so an
// incomplete upload cannot make minutesDue fire on a partial record. Stop is
// idempotent: a second call after hubEnd returns ended without repeating
// cleanup or triggers.
func (s *Service) StopMeeting(ctx context.Context, id string, opts StopOptions) (stopOutcome, error) {
	if s.docs == nil {
		return stopOutcome{}, ErrPortMissing
	}
	at := s.now()
	if opts.At != nil {
		at = *opts.At
	}

	// Persisted completion wins over the in-memory grace marker: the recorder
	// may have completed its upload while the stop frame was in flight. Check
	// this before reporting "stopping" or sending another frame.
	closed, err := s.recordingClosed(ctx, id)
	if err != nil {
		return stopOutcome{}, err
	}
	if closed {
		s.rooms.bindings.ClearEnding(id)
		return s.EndMeeting(ctx, id, opts)
	}

	if r := s.rooms.bindings.Get(id); r != nil && !r.EndingAt.IsZero() {
		// The first stop frame is still inside its grace window. The recording
		// has not been hub-ended yet, so this is still "stopping", not "ended".
		return stopOutcome{State: StopStopping}, nil
	}

	// A live recorder socket that is up and ready is told to end itself. The
	// host owns the stopGrace timer and the later hubEnd; the extension only
	// reports stopping when the frame was delivered.
	if s.agents != nil && opts.Machine != "" && opts.Session != "" {
		if s.rooms.bindings.BeginEnding(id, at) {
			return stopOutcome{State: StopStopping}, nil
		}
		if s.agents.SendStopFrame(opts.Machine, opts.Session) {
			// Preserve the real room coordinates for hubEnd cleanup.
			s.markRoomEnding(id, opts.Machine, opts.Session, at)
			s.emit(ctx, meetingEvent{Type: EventMeetingLive, RecordingID: id, Changed: []string{PartRoom}})
			return stopOutcome{State: StopStopping, Changed: true}, nil
		}
		// The frame was not delivered: hubEnd now, so the marker must not make
		// this or a later stop look like a grace-period stop.
		s.rooms.bindings.ClearEnding(id)
	}

	if opts.At == nil {
		opts.At = &at
	}
	return s.EndMeeting(ctx, id, opts)
}

// stopOptions carries the optional live run coordinates and trigger controls.
type stopOptions struct {
	Machine string
	Session string
	At      *time.Time
	// TriggerMinutes asks the summary service for silent minutes after end.
	TriggerMinutes bool
	// TriggerTitles asks the title sweep after end.
	TriggerTitles bool
}

// StopOptions is the exported alias.
type StopOptions = stopOptions

// EndMeeting performs the authoritative hub-end sequence: it closes the
// document only now (after the recorder stopped or the grace expired), forgets
// the real room conversation, reconciles the turn mark, emits the event and
// arms minutes/title work. It is safe to call directly from the stop-grace
// timer and is idempotent when the document was already closed.
func (s *Service) EndMeeting(ctx context.Context, id string, opts StopOptions) (stopOutcome, error) {
	if s.docs == nil {
		return stopOutcome{}, ErrPortMissing
	}
	at := s.now()
	if opts.At != nil {
		at = *opts.At
	}
	out, err := s.docs.Stop(ctx, docwriter.StopRequest{ID: docwriter.RecordID(id), At: at})
	if err != nil {
		// Allow a later stop/grace retry to attempt hubEnd instead of being
		// stuck in "stopping" behind a marker whose close failed.
		s.rooms.bindings.ClearEnding(id)
		return stopOutcome{}, err
	}
	changed := out == nil || out.Changed

	// A repeated stop must not blindly re-arm model work after a restart. For
	// a recording the recorder itself closed before the first hub end, the
	// persisted minutes/title markers are still untouched; that completion
	// race is the one case where this stop owns the initial trigger.
	var terminal *docwriter.TerminalState
	if !changed && ((opts.TriggerMinutes && s.summaries != nil) || (opts.TriggerTitles && s.titles != nil)) {
		terminal, err = s.readTerminal(ctx, id)
		if err != nil {
			return stopOutcome{}, err
		}
	}
	triggerMinutes := changed || minutesWorkUntouched(terminal)
	// Live title generation only considers incomplete recordings. A repeated
	// stop for an already-complete record therefore has no title work to wake;
	// for a stopped-but-incomplete record, allow one sweep only when no title
	// attempt is persisted.
	triggerTitles := changed || (terminal != nil && !terminal.Complete && titleWorkUntouched(terminal))

	side := s.ends.forID(id)
	side.mu.Lock()
	defer side.mu.Unlock()

	if !side.cleaned {
		if err := s.dropRoomLocal(ctx, id); err != nil {
			return stopOutcome{}, err
		}
		side.cleaned = true
	}
	if changed && !side.event {
		s.guard.MarkStopped()
		s.emit(ctx, meetingEvent{Type: EventMeetingLive, RecordingID: id, Changed: []string{PartRoom}})
		side.event = true
	}

	minutes := false
	if opts.TriggerMinutes && s.summaries != nil && !side.minutes {
		if !triggerMinutes {
			// Minutes work is already persisted (or the terminal reader is
			// unavailable); do not reconsider on every repeated stop.
			side.minutes = true
		} else if _, err := s.summaries.AskMinutesSilent(ctx, id, true); err == nil {
			side.minutes = true
			minutes = true
		}
	}
	titles := false
	if opts.TriggerTitles && s.titles != nil && !side.titles {
		if !triggerTitles {
			side.titles = true
		} else if _, err := s.titles.TitleRecordings(ctx, 1); err == nil {
			side.titles = true
			titles = true
		}
	}
	return stopOutcome{State: StopEnded, Changed: changed, Stopped: true, Minutes: minutes, Titles: titles}, nil
}

// recordingClosed reports the authoritative persisted terminal state. Docks
// that only implement the original two-method Docs seam keep the old in-memory
// behavior; the real docwriter always supplies this reader.
func (s *Service) recordingClosed(ctx context.Context, id string) (bool, error) {
	st, err := s.readTerminal(ctx, id)
	if err != nil || st == nil {
		return false, err
	}
	return st.Complete || !st.EndedAt.IsZero() || st.Stopped, nil
}

// readTerminal returns nil when the docs seam lacks the optional reader.
func (s *Service) readTerminal(ctx context.Context, id string) (*docwriter.TerminalState, error) {
	reader, ok := s.docs.(terminalDocs)
	if !ok {
		return nil, nil
	}
	return reader.RecordingTerminal(ctx, id)
}

// minutesWorkUntouched reports whether no minutes request, attempt or result
// has ever been persisted. Any lifecycle state or version means a previous
// stop/queue owns the next step, so a repeated stop must not arm minutes
// again. A nil state (reader unavailable or no document) is conservative.
func minutesWorkUntouched(st *docwriter.TerminalState) bool {
	if st == nil {
		return false
	}
	return st.MinutesState == "" && !st.MinutesAsked && st.MinutesRev == 0 &&
		st.MinutesVersion == 0 && st.MinutesAsks == 0
}

// titleWorkUntouched is the title-side counterpart: once a title was supplied
// or a live/AI title attempt was persisted, a repeated stop after restart does
// not invoke the global title sweep again.
func titleWorkUntouched(st *docwriter.TerminalState) bool {
	if st == nil {
		return false
	}
	return st.Title == "" && st.Renamed == "" && st.AITitle == "" &&
		st.AITitleFrom == "" && st.LiveTitles == 0 && st.LiveTitleAt.IsZero()
}

func (s *Service) dropRoomLocal(ctx context.Context, id string) error {
	session := s.roomSessionFor(id)
	if s.sessions != nil {
		if err := s.sessions.GuestDrop(ctx, session); err != nil {
			// GuestDrop is idempotent server-side; a missing mapping is fine.
			// The real client classifies not-found; keep going so cleanup is
			// not blocked.
			_ = err
		}
	}
	s.forgetRoom(id, session)
	s.rooms.Wake(id)
	return nil
}

func (s *Service) markRoomEnding(id, machine, session string, at time.Time) {
	s.rooms.bindings.Update(id, func(r *roomBinding) {
		r.EndingAt = at
		if machine != "" {
			r.Machine = machine
		}
		if session != "" {
			r.Session = session
		}
	})
}
