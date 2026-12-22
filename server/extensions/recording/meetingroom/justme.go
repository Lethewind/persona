package meetingroom

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// JustMeInput is the owner's private question for a meeting. Text is the
// rendered owner message already (or raw text; the service renders the meeting
// context block around it). Images are the wire images.
type justMeInput struct {
	MeetingID string
	Title     string
	Calendar  string
	At        string
	Text      string
	Images    []imageInput
	ClientID  string
}

// JustMeInput is the exported alias of the Just-me command.
type JustMeInput = justMeInput

// JustMeResult names the main chat the message went to.
type justMeResult struct {
	Machine     string
	Session     string
	ClientMsgID string
}

// JustMeResult is the exported alias of the Just-me result.
type JustMeResult = justMeResult

// JustMeSend sends the owner's private meeting question to the main chat as
// their own message under msgID, with its turn marked private first. It ports
// Recordings.justMeSend and the PR #37338 lease contract.
//
// Lease settlement:
//   - a known undelivered failure runs rollback exactly once;
//   - a successful send, a timeout or an in-flight/unknown result releases the
//     bridge handle without rolling the Core mark back (the turn may still run);
//   - when the node rewrites the session/machine, the provisional mark is
//     rolled back and a mark on the actual session is taken and immediately
//     released after the successful start.
func (s *Service) JustMeSend(ctx context.Context, in justMeInput) (justMeResult, error) {
	if s.sessions == nil {
		return justMeResult{}, ErrPortMissing
	}
	if s.agents == nil {
		return justMeResult{}, ErrPortMissing
	}
	msgID := justMeMsgPrefix + in.ClientID
	text := RenderJustMe(JustMeView{
		Title:       in.Title,
		Calendar:    in.Calendar,
		RecordingID: in.MeetingID,
		At:          in.At,
		Text:        in.Text,
	})

	machine, session, hasMain, err := s.mainChat(ctx)
	if err != nil {
		return justMeResult{}, err
	}

	if !hasMain || machine == "" {
		return s.justMeStart(ctx, in, text, msgID, machine)
	}
	return s.justMeExisting(ctx, machine, session, text, in.Images, msgID)
}

const justMeMsgPrefix = "just-me-"

// mainChat resolves the configured main chat. A missing machine means no main
// chat is configured yet (the send starts one); an empty session with a
// machine is treated as absent too.
func (s *Service) mainChat(ctx context.Context) (machine, session string, has bool, err error) {
	if s.settings == nil {
		return "", "", false, nil
	}
	mc, err := s.settings.MainChat(ctx)
	if err != nil {
		return "", "", false, err
	}
	if mc.Machine == "" || mc.Session == "" {
		return mc.Machine, "", false, nil
	}
	return mc.Machine, mc.Session, true, nil
}

type justMeCheckedPort interface {
	SessionJustMeMarkChecked(ctx context.Context, machine, session string) (string, error)
	SessionJustMeRollbackChecked(ctx context.Context, markID string) error
	SessionJustMeReleaseChecked(ctx context.Context, markID string) error
}

const justMeSettleTimeout = 3 * time.Second

// markLease takes a provisional Just-me lease. The checked bridge surface is
// preferred so a failed mark blocks the send; older in-process fakes retain
// their best-effort lease behavior. The returned handle settles exactly once.
func (s *Service) markLease(ctx context.Context, machine, session string) (*leaseHandle, error) {
	if cp, ok := s.sessions.(justMeCheckedPort); ok {
		markID, err := cp.SessionJustMeMarkChecked(ctx, machine, session)
		if err != nil {
			return nil, err
		}
		rollback := func() {
			settleCtx, cancel := context.WithTimeout(context.Background(), justMeSettleTimeout)
			defer cancel()
			_ = cp.SessionJustMeRollbackChecked(settleCtx, markID)
		}
		release := func() {
			settleCtx, cancel := context.WithTimeout(context.Background(), justMeSettleTimeout)
			defer cancel()
			_ = cp.SessionJustMeReleaseChecked(settleCtx, markID)
		}
		return newLeaseHandle(rollback, release), nil
	}
	if lp, ok := s.sessions.(justMeLeasePort); ok {
		rb, rel := lp.SessionJustMeMarkLease(machine, session)
		if rb == nil {
			rb = func() {}
		}
		if rel == nil {
			rel = func() {}
		}
		return newLeaseHandle(rb, rel), nil
	}
	rb := s.sessions.SessionJustMeMark(machine, session)
	if rb == nil {
		rb = func() {}
	}
	// The legacy Port has no release endpoint: release is the local no-op that
	// still closes the handle for leak accounting.
	return newLeaseHandle(rb, func() {}), nil
}

// justMeStart handles a meeting with no main chat: the session id is derived
// before the start so the mark can be taken before the turn may end.
func (s *Service) justMeStart(ctx context.Context, in justMeInput, text, msgID, cfgMachine string) (justMeResult, error) {
	want := livealgo.MeetingSessionID(msgID+":"+randomHex(8), "main")
	// The mark is taken under the configured machine when known; with no
	// machine at all the old code skipped the mark until the start answered.
	var provisional *leaseHandle
	if cfgMachine != "" {
		var markErr error
		provisional, markErr = s.markLease(ctx, cfgMachine, want)
		if markErr != nil {
			return justMeResult{}, markErr
		}
	}

	res, err := s.agents.StartAgent(ctx, startRequest{
		Main:         true,
		Text:         text,
		Images:       in.Images,
		NewSessionID: want,
		ClientMsgID:  msgID,
		Machine:      cfgMachine,
	})
	if err != nil {
		if provisional != nil {
			if sendNotDelivered(err, s.classifyDelivery) {
				provisional.Rollback()
			} else {
				provisional.Release()
			}
		}
		return justMeResult{}, err
	}

	actualMachine, actualSession := res.Machine, res.Session
	if actualMachine == "" {
		actualMachine = cfgMachine
	}
	if actualSession == "" {
		actualSession = want
	}

	rewritten := actualSession != want || !s.sameMachine(actualMachine, cfgMachine)
	if rewritten {
		// The node picked its own id/machine: undo the provisional mark for the
		// wanted session and mark the actual one. The start already succeeded,
		// so the new lease is released (bridge handle only; the Core mark
		// persists for the turn lifecycle).
		if provisional != nil {
			provisional.Rollback()
		}
		actual, markErr := s.markLease(ctx, actualMachine, actualSession)
		if markErr != nil {
			return justMeResult{Machine: actualMachine, Session: actualSession, ClientMsgID: msgID}, markErr
		}
		actual.Release()
	} else if provisional != nil {
		provisional.Release()
	}

	return justMeResult{Machine: actualMachine, Session: actualSession, ClientMsgID: msgID}, nil
}

// justMeExisting sends into the configured main chat: mark, tell the book the
// owner spoke, then send. Only a known undelivered failure rolls back.
func (s *Service) justMeExisting(ctx context.Context, machine, session, text string, images []imageInput, msgID string) (justMeResult, error) {
	handle, err := s.markLease(ctx, machine, session)
	if err != nil {
		return justMeResult{}, err
	}
	s.agents.UserSpoke(machine, session)
	err = s.agents.SendTurn(ctx, sendRequest{
		Machine:     machine,
		Session:     session,
		Text:        text,
		Images:      images,
		ClientMsgID: msgID,
	})
	if err != nil {
		if sendNotDelivered(err, s.classifyDelivery) {
			handle.Rollback()
		} else {
			handle.Release()
		}
		return justMeResult{}, err
	}
	handle.Release()
	return justMeResult{Machine: machine, Session: session, ClientMsgID: msgID}, nil
}

// leaseHandle is the at-most-once settlement guard for one mark. Rollback and
// release share one gate so whichever settles first wins and the other is a
// no-op, matching sessionport.Client's shared sync.Once contract.
type leaseHandle struct {
	settleOnce sync.Once
	mu         sync.Mutex
	settled    bool
	rollback   func()
	release    func()
}

func newLeaseHandle(rollback, release func()) *leaseHandle {
	return &leaseHandle{rollback: rollback, release: release}
}

// Rollback runs the rollback closure at most once.
func (h *leaseHandle) Rollback() {
	h.settleOnce.Do(func() {
		h.mu.Lock()
		h.settled = true
		h.mu.Unlock()
		h.rollback()
	})
}

// Release runs the release closure at most once.
func (h *leaseHandle) Release() {
	h.settleOnce.Do(func() {
		h.mu.Lock()
		h.settled = true
		h.mu.Unlock()
		h.release()
	})
}

// Settled reports whether either closure ran.
func (h *leaseHandle) Settled() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.settled
}
