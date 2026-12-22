package voice

import (
	"context"
	"sync"
	"time"
)

// The boundary between a call's avatar stage (avatar_stage.go) and one avatar session in a LiveKit room
// (avatar_livekit.go; tests put an in-memory one in its place): what the stage asks of the session, and what the
// session reports back from its own goroutines.

// avatarEvents are what an avatar session reports. Each runs on one of the session's goroutines, never with
// conversation.mu held.
type avatarEvents struct {
	started  func()                                         // the avatar's lk.playback_started
	finished func(position time.Duration, interrupted bool) // its lk.playback_finished
	audio    func(pkt []byte, pts, dur time.Duration)       // one Opus packet of its audio, at pts on the session's timeline
	video    func(au []byte, key bool, pts time.Duration)   // one H.264 access unit (accessUnit's form), at pts
	gone     func(why string)                               // the avatar or the room went away
	pushed   func(t *avatarTurn, audio, took time.Duration) // a reply's stream was written and closed: how much in how long
	cleared  func(clear uint64, answered bool)              // the avatar answered lk.clear_buffer clear, or will not
}

// avatarLink is one avatar session in its room. Its calls may block on the network: the stage makes them only from
// the session's sender (avatarSender), never with conversation.mu held.
type avatarLink interface {
	// openStream begins one reply's lk.audio_stream to the avatar: PCM16LE mono at rate.
	openStream(rate int) (avatarStream, error)
	// clearBuffer sends the RPC lk.clear_buffer after what was sent before it and returns without waiting for its
	// answer. answered is called once, on another goroutine: true when the avatar's answer came (it cleared what it
	// had), false when it will not (an error answer, the avatar gone, no answer in time). An error is a request that
	// was not sent, and answered is not called.
	clearBuffer(answered func(ok bool)) error
	// requestKeyframe asks the avatar's video track for a keyframe (PLI).
	requestKeyframe()
	// close ends the session: the dialect's end, the avatar removed from the room, the room deleted, the extension
	// gone from it. Best effort, bounded in time.
	close()
}

// avatarStream is one reply's byte stream to the avatar.
type avatarStream interface {
	write(pcm []byte) error
	close() error
}

// avatarDialer opens an avatar session for a call: it creates the room, signs the tokens, joins it and starts the
// avatar with the dialect, and returns once the extension is in the room and the service was told to join (its media
// comes later, through ev). rate is the PCM the replies will be (the dialect's audio.sample_rate). A failure says
// where it failed (avatarDialError) without addresses or keys.
type avatarDialer func(ctx context.Context, ep AvatarEndpoint, rate int, ev avatarEvents, logf func(string, ...any)) (avatarLink, error)

// avatarDialError is a session that did not start, by the step that failed: avatarStepRoom (creating the room or
// signing its tokens), avatarStepJoin (joining it) or avatarStepCreate (the dialect's start).
type avatarDialError struct {
	step string
	err  error
}

const (
	avatarStepRoom   = "room"
	avatarStepJoin   = "join"
	avatarStepCreate = "create"
)

func (e *avatarDialError) Error() string { return e.step + ": " + e.err.Error() }
func (e *avatarDialError) Unwrap() error { return e.err }

// avatarOp is one thing the sender does, in order.
type avatarOp struct {
	kind int
	turn *avatarTurn
	pcm  []byte
	rate int
	// clear numbers an opClear (avatarStage.clears).
	clear uint64
}

const (
	opOpen  = iota // begin turn's stream
	opWrite        // write pcm to it
	opEnd          // close it
	opClear        // lk.clear_buffer, numbered clear
	opClose        // end the session (the last op; what was queued before it is dropped)
)

// avatarSender does a session's network work in order, off conversation.mu: a reply's stream opened, written and
// closed, a clear's lk.clear_buffer (after the cut replies' streams; sent without waiting for its answer, which comes
// back through ev.cleared), the session's end. Its queue is unbounded: what goes in is a reply's PCM, made as
// fast as the TTS makes it, and the stream writes do not wait for the avatar (avatar_livekit.go "F1").
type avatarSender struct {
	link avatarLink
	ev   avatarEvents
	logf func(string, ...any)
	mu   sync.Mutex
	ops  []avatarOp
	wake chan struct{}
	shut bool
	done chan struct{}
}

func newAvatarSender(link avatarLink, ev avatarEvents, logf func(string, ...any)) *avatarSender {
	s := &avatarSender{link: link, ev: ev, logf: logf, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go s.run()
	return s
}

// add queues op; after opClose nothing more is taken.
func (s *avatarSender) add(op avatarOp) {
	s.mu.Lock()
	if s.shut {
		s.mu.Unlock()
		return
	}
	if op.kind == opClose {
		// The session ends: what waits (a reply's PCM, a clear) has no one to go to. Only the close is left, so a slow
		// write or a long queue never holds back the room's deletion.
		s.shut = true
		s.ops = s.ops[:0]
	}
	s.ops = append(s.ops, op)
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *avatarSender) run() {
	defer close(s.done)
	streams := map[*avatarTurn]*sentStream{}
	for {
		s.mu.Lock()
		ops := s.ops
		s.ops = nil
		s.mu.Unlock()
		if len(ops) == 0 {
			<-s.wake
			continue
		}
		for _, op := range ops {
			if op.kind != opClose && s.closing() {
				continue // the session ends: the rest of this batch has no one to go to
			}
			switch op.kind {
			case opOpen:
				st, err := s.link.openStream(op.rate)
				if err != nil {
					s.logf("avatar turn %d: its stream did not open: %v", op.turn.gen, err)
					st = nil
				}
				streams[op.turn] = &sentStream{s: st, rate: op.rate}
			case opWrite:
				if st := streams[op.turn]; st != nil && st.s != nil {
					if st.first.IsZero() {
						st.first = time.Now()
					}
					if err := st.s.write(op.pcm); err != nil && !st.failed {
						st.failed = true
						s.logf("avatar turn %d: writing its stream failed: %v", op.turn.gen, err)
					}
					st.bytes += len(op.pcm)
				}
			case opEnd:
				if st := streams[op.turn]; st != nil {
					delete(streams, op.turn)
					if st.s != nil {
						_ = st.s.close()
						if !st.first.IsZero() && s.ev.pushed != nil {
							s.ev.pushed(op.turn, pcmDuration(st.bytes, st.rate), time.Since(st.first))
						}
					}
				}
			case opClear:
				k := op.clear
				answered := func(ok bool) {
					if s.ev.cleared != nil {
						s.ev.cleared(k, ok)
					}
				}
				if err := s.link.clearBuffer(answered); err != nil {
					s.logf("avatar: lk.clear_buffer was not sent: %v", err)
					answered(false)
				}
			case opClose:
				for t, st := range streams {
					if st.s != nil {
						_ = st.s.close()
					}
					delete(streams, t)
				}
				s.link.close()
				return
			}
		}
	}
}

// closing: the session's end was asked for.
func (s *avatarSender) closing() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.shut
}

// sentStream is one reply's stream as the sender writes it.
type sentStream struct {
	s      avatarStream
	rate   int
	bytes  int
	first  time.Time
	failed bool
}
