package meetingbook

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/turnerr"
)

// Room-turn reads are deliberately not general transcript queries. The only evidence is created immediately before
// a room send, and the transcript run names that exact client message id. Nothing here survives a Manager restart.
var (
	ErrRoomTurnPending     = errors.New("room turn is still running")
	ErrRoomTurnEvidence    = errors.New("room turn evidence is missing or no longer trustworthy")
	ErrRoomTurnUnavailable = errors.New("room turn state is unavailable")
	ErrRoomTurnSendUnknown = errors.New("room turn send outcome is unknown; refusing to send it again")
	roomTurnSettleGrace    = 2 * time.Second
	roomTurnEvidenceMost   = 64
	roomTurnSourcesMost    = 6
)

type roomTurnRunKey struct{}

// WithRoomTurnRun binds a backend call to the authenticated bridge generation. The Manager puts this value in the
// context; a request body cannot supply or replace it.
func WithRoomTurnRun(ctx context.Context, run string) context.Context {
	return context.WithValue(ctx, roomTurnRunKey{}, run)
}

// RoomTurnRunFrom returns the authenticated bridge generation attached to ctx, or empty for a direct in-process call.
func RoomTurnRunFrom(ctx context.Context) string {
	run, _ := ctx.Value(roomTurnRunKey{}).(string)
	return run
}

const (
	roomTurnSending = "sending"
	roomTurnSent    = "sent"
	roomTurnUnknown = "unknown"
)

type roomTurnEvidence struct {
	run       string
	recording string
	machine   string
	session   string
	msgID     string
	base      int
	sentAt    time.Time
	delivery  string
	sources   []RoomTurnSource
	settled   *RoomTurnResult
}

type roomTurnEvidenceKey struct {
	recording string
	msgID     string
}

// roomTurnEvidenceStore is a small bounded cache. A newer bridge generation may replace the same message id, while
// an older generation's reads no longer match. Retaining a few recent messages lets a delayed read still find the
// first turn after another message arrived without keeping a second ask state machine.
type roomTurnEvidenceStore struct {
	mu    sync.Mutex
	turns map[roomTurnEvidenceKey]*roomTurnEvidence
	order []*roomTurnEvidence
}

func (s *roomTurnEvidenceStore) existing(run, recording, msgID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev := s.turns[roomTurnEvidenceKey{recording: recording, msgID: msgID}]
	if ev == nil || ev.run != run {
		return ""
	}
	if ev.delivery == roomTurnSent {
		return roomTurnSent
	}
	return roomTurnUnknown
}

func (s *roomTurnEvidenceStore) begin(ev *roomTurnEvidence) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turns == nil {
		s.turns = map[roomTurnEvidenceKey]*roomTurnEvidence{}
	}
	key := roomTurnEvidenceKey{recording: ev.recording, msgID: ev.msgID}
	if old := s.turns[key]; old != nil && old.run == ev.run {
		if old.delivery == roomTurnSent {
			return roomTurnSent
		}
		return roomTurnUnknown
	}
	ev.delivery = roomTurnSending
	s.turns[key] = ev
	s.order = append(s.order, ev)
	if len(s.order) > 2*roomTurnEvidenceMost {
		alive := s.order[:0]
		for _, queued := range s.order {
			if s.turns[roomTurnEvidenceKey{recording: queued.recording, msgID: queued.msgID}] == queued {
				alive = append(alive, queued)
			}
		}
		s.order = alive
	}
	for len(s.turns) > roomTurnEvidenceMost && len(s.order) > 0 {
		old := s.order[0]
		s.order = s.order[1:]
		oldKey := roomTurnEvidenceKey{recording: old.recording, msgID: old.msgID}
		if s.turns[oldKey] == old {
			delete(s.turns, oldKey)
		}
	}
	return ""
}

func (s *roomTurnEvidenceStore) finish(ev *roomTurnEvidence, delivery string) {
	if ev == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := roomTurnEvidenceKey{recording: ev.recording, msgID: ev.msgID}
	if s.turns[key] == ev {
		ev.delivery = delivery
	}
}

func (s *roomTurnEvidenceStore) remove(ev *roomTurnEvidence) {
	if ev == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := roomTurnEvidenceKey{recording: ev.recording, msgID: ev.msgID}
	if s.turns[key] == ev {
		delete(s.turns, key)
	}
}

func (s *roomTurnEvidenceStore) get(run, recording, machine, session, msgID string) (roomTurnEvidence, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev := s.turns[roomTurnEvidenceKey{recording: recording, msgID: msgID}]
	if ev == nil || ev.run != run || ev.machine != machine || ev.session != session || ev.delivery != roomTurnSent {
		return roomTurnEvidence{}, ErrRoomTurnEvidence
	}
	out := *ev
	out.sources = append([]RoomTurnSource(nil), ev.sources...)
	if ev.settled != nil {
		settled := cloneRoomTurnResult(*ev.settled)
		out.settled = &settled
	}
	return out, nil
}

func cloneRoomTurnResult(in RoomTurnResult) RoomTurnResult {
	in.Sources = append([]RoomTurnSource(nil), in.Sources...)
	return in
}

func (s *roomTurnEvidenceStore) settle(ev roomTurnEvidence, result RoomTurnResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := roomTurnEvidenceKey{recording: ev.recording, msgID: ev.msgID}
	current := s.turns[key]
	if current == nil || current.run != ev.run || current.machine != ev.machine || current.session != ev.session {
		return
	}
	result = cloneRoomTurnResult(result)
	current.settled = &result
}

func (s *roomTurnEvidenceStore) addSources(run, recording, machine, session, msgID string, sources []RoomTurnSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev := s.turns[roomTurnEvidenceKey{recording: recording, msgID: msgID}]
	if ev == nil || ev.run != run || ev.machine != machine || ev.session != session || ev.delivery != roomTurnSent {
		return
	}
	for _, src := range sources {
		if len(ev.sources) >= roomTurnSourcesMost {
			return
		}
		if (src.Kind != "recording" && src.Kind != "project") || strings.TrimSpace(src.ID) == "" ||
			len(src.Kind) > 32 || len(src.ID) > 256 || len(src.Name) > 512 || len(src.When) > 128 {
			continue
		}
		duplicate := false
		for _, have := range ev.sources {
			if have.Kind == src.Kind && have.ID == src.ID {
				duplicate = true
				break
			}
		}
		if !duplicate {
			ev.sources = append(ev.sources, src)
		}
	}
}

// NoteVisibleRoomTurnSources records sources returned by this turn's successful meeting_earlier call. The caller is
// the existing material query, which has already excluded private, deleted and otherwise invisible recordings and
// projects. Repeated reads never consume this list.
func (p *Ports) NoteVisibleRoomTurnSources(ctx context.Context, req RoomTurnRequest, sources []RoomTurnSource) {
	if p == nil {
		return
	}
	p.roomTurns.addSources(RoomTurnRunFrom(ctx), req.DomainRef.RecordingID, req.Target.MachineID,
		req.Target.SessionID, req.ClientMessageID, sources)
}

func (b *c5c2Backend) beginRoomSend(ctx context.Context, a C5c2Assistant, recording string, target SessionRef,
	msgID string) (string, *roomTurnEvidence) {
	run := RoomTurnRunFrom(ctx)
	if state := b.ports.roomTurns.existing(run, recording, msgID); state != "" {
		return state, nil
	}
	ev := &roomTurnEvidence{
		run: run, recording: recording, machine: target.MachineID, session: target.SessionID, msgID: msgID,
		base: a.LastSeq(ctx, target.MachineID, target.SessionID), sentAt: time.Now().UTC(),
	}
	return b.ports.roomTurns.begin(ev), ev
}

// sendBoundOnce records the base immediately before the room send. A definite pre-send failure clears the evidence;
// every other failed outcome is unknown and prevents another SendOnce under the same message id.
func (b *c5c2Backend) sendBoundOnce(ctx context.Context, a C5c2Assistant, recording, mode string, target SessionRef,
	msgID string, params map[string]any, beforeSend func()) error {
	var ev *roomTurnEvidence
	if mode == BoundModeRoom {
		state, started := b.beginRoomSend(ctx, a, recording, target, msgID)
		switch state {
		case roomTurnSent:
			return nil
		case roomTurnUnknown:
			return ErrRoomTurnSendUnknown
		}
		ev = started
	}
	beforeSend()
	err := a.SendOnce(ctx, target.MachineID, params)
	if ev == nil {
		return err
	}
	if err == nil {
		b.ports.roomTurns.finish(ev, roomTurnSent)
	} else if c5c2NotDelivered(err) {
		b.ports.roomTurns.remove(ev)
	} else {
		b.ports.roomTurns.finish(ev, roomTurnUnknown)
	}
	return err
}

// ReadRoomTurn returns only the answer belonging to req.ClientMessageID. Pending is a private UDS classification;
// missing evidence, rebinding and unreadable authoritative state fail closed rather than becoming an empty answer.
func (b *c5c2Backend) ReadRoomTurn(ctx context.Context, req RoomTurnRequest) (out RoomTurnResult, err error) {
	a, err := b.assistant()
	if err != nil {
		return RoomTurnResult{}, err
	}
	adapter, ok := a.(*c5c2Assistant)
	if !ok || adapter.deps.ReadTurn == nil {
		return RoomTurnResult{}, ErrHostPortUnavailable
	}
	roomOf, guestOf := adapter.deps.RoomOf, adapter.deps.GuestOf
	if roomOf == nil || guestOf == nil {
		// recordingHost already embeds the resident meeting-session Port, so production needs no additional root
		// closure (and no second meeting book). Test adapters may inject either read directly.
		binder, ok := a.(interface {
			RoomOf(context.Context, string, string) (string, bool, error)
			GuestOf(context.Context, string, string) ([]string, bool, error)
		})
		if !ok {
			return RoomTurnResult{}, ErrHostPortUnavailable
		}
		roomOf, guestOf = binder.RoomOf, binder.GuestOf
	}
	run := RoomTurnRunFrom(ctx)
	if !b.boundTargetAllowed(ctx, a, req.DomainRef.RecordingID, BoundModeRoom, req.Target) {
		return RoomTurnResult{}, fmt.Errorf("%w: origin", ErrBoundTargetForbidden)
	}
	room, found, err := roomOf(ctx, req.Target.MachineID, req.Target.SessionID)
	if err != nil {
		return RoomTurnResult{}, fmt.Errorf("%w: room binding: %v", ErrRoomTurnUnavailable, err)
	}
	if !found || room != req.DomainRef.RecordingID {
		return RoomTurnResult{}, fmt.Errorf("%w: room", ErrBoundTargetForbidden)
	}
	if _, guest, err := guestOf(ctx, req.Target.MachineID, req.Target.SessionID); err != nil {
		return RoomTurnResult{}, fmt.Errorf("%w: guest binding: %v", ErrRoomTurnUnavailable, err)
	} else if !guest {
		return RoomTurnResult{}, fmt.Errorf("%w: guest", ErrBoundTargetForbidden)
	}
	ev, err := b.ports.roomTurns.get(run, req.DomainRef.RecordingID, req.Target.MachineID, req.Target.SessionID,
		req.ClientMessageID)
	if err != nil {
		return RoomTurnResult{}, err
	}
	if ev.settled != nil {
		return cloneRoomTurnResult(*ev.settled), nil
	}
	defer func() {
		if err == nil {
			b.ports.roomTurns.settle(ev, out)
		}
	}()

	row, rowFound, rowErr := a.AttendeeRow(ctx, req.Target.MachineID, req.Target.SessionID)
	if rowErr != nil {
		return RoomTurnResult{}, fmt.Errorf("%w: session row: %v", ErrRoomTurnUnavailable, rowErr)
	}
	reading, err := adapter.deps.ReadTurn(ctx, &channel.Run{
		MachineID: req.Target.MachineID, SessionID: req.Target.SessionID,
		MsgIDs: []string{req.ClientMessageID}, Base: ev.base, Started: ev.sentAt,
	})
	if err != nil {
		return RoomTurnResult{}, fmt.Errorf("%w: transcript: %v", ErrRoomTurnUnavailable, err)
	}
	working := rowFound && roomTurnWorking(row)
	rowSettled := rowFound && !row.UpdatedAt.Before(ev.sentAt)
	if !reading.Found {
		// A history renumber/shrink was already rescanned without the exact id. Once an idle row postdates the send,
		// later items with no matching input likewise mean the original turn cannot be proven to own the tail. While
		// the turn is working, an echoed input without answer can also report Found=false from channel.ReadTurn.
		if reading.Rescanned || reading.Last > ev.base && !working && rowSettled {
			return RoomTurnResult{}, ErrRoomTurnEvidence
		}
		return RoomTurnResult{}, ErrRoomTurnPending
	}
	if working || reading.InFlight {
		return RoomTurnResult{}, ErrRoomTurnPending
	}

	turnText, turnKind := latestRoomTurnError(row)
	currentError := turnText != "" && (!row.UpdatedAt.Before(ev.sentAt) ||
		turnText == strings.TrimSpace(reading.Answer))
	settledWithoutRow := reading.Completed || reading.Stopped != ""
	graceElapsed := time.Since(ev.sentAt) > roomTurnSettleGrace
	if reading.Answer != "" && !settledWithoutRow && !rowSettled && !graceElapsed {
		return RoomTurnResult{}, ErrRoomTurnPending
	}
	if currentError {
		classificationRow := row
		if classificationRow.TurnError == "" {
			classificationRow.TurnError = turnText
			classificationRow.TurnErrorKind = turnKind
		}
		return RoomTurnResult{
			TurnError:       turnText,
			OwnerActionable: !turnerr.TurnErrorTransient(classificationRow),
		}, nil
	}
	if strings.TrimSpace(reading.Answer) != "" {
		return RoomTurnResult{Text: reading.Answer, Sources: append([]RoomTurnSource(nil), ev.sources...)}, nil
	}
	if settledWithoutRow || rowSettled {
		return RoomTurnResult{}, nil
	}
	return RoomTurnResult{}, ErrRoomTurnPending
}

func latestRoomTurnError(sess proto.Session) (text, kind string) {
	if text = strings.TrimSpace(sess.TurnError); text != "" {
		return text, sess.TurnErrorKind
	}
	if text = strings.TrimSpace(sess.LastText); text != "" && assistantwire.CutOff(text) {
		return text, ""
	}
	return "", ""
}

func roomTurnWorking(row proto.Session) bool {
	return row.Status == proto.StatusWorking || row.Starting || row.State == proto.StateWorking ||
		(row.Compaction != nil && row.Compaction.State == proto.CompactionRunning)
}
