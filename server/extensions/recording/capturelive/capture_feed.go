package capturelive

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// feedConn is one OpenFeed WebSocket connection: the extension-side server
// counterpart of meetingbook.captureBridgeFeed. It speaks the same JSON event
// frame protocol the Core client's readLoop dispatches.
type feedConn struct {
	s    *Service
	id   string
	conn *websocket.Conn
	ctx  context.Context

	writeMu   sync.Mutex
	closed    chan struct{}
	closeOnce sync.Once

	mu      sync.Mutex
	started bool
	ended   bool
	pos     int64
	// lineCursor is how many projection lines this feed has already received
	// through broadcast; End flushes only the remainder to avoid duplicates.
	lineCursor int
}

// handleFeed implements GET /capture/recordings/{id}/feed.
func (s *Service) handleFeed(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, codeInvalidRequest, "method not allowed")
		return
	}
	// Auth runs in handleRecording before dispatch; keep the token check here
	// for direct mux registration symmetry.
	if !s.checkAuth(w, r) {
		return
	}
	if s.Quiescing() {
		writeError(w, http.StatusServiceUnavailable, codeQuiescing, "capture is draining")
		return
	}
	release, err := s.admit(KindLark, id)
	if err != nil {
		writeWireError(w, err)
		return
	}
	defer release()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	conn.SetReadLimit(maxFeedRead)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	f := &feedConn{
		s:      s,
		id:     id,
		conn:   conn,
		ctx:    ctx,
		closed: make(chan struct{}),
	}
	s.feedMu.Lock()
	s.feeds[f] = struct{}{}
	s.feedMu.Unlock()
	defer func() {
		s.feedMu.Lock()
		delete(s.feeds, f)
		s.feedMu.Unlock()
	}()

	// The feed starts with the ready frame carrying the resume offset. The
	// Core client treats "ready" as the first event and updates its position.
	// Seed pos from the same sample offset so the first resumed binary frame
	// is appended at N rather than at zero. Keeping the sample offset separate
	// avoids a seconds→samples round trip after feedResumePosition divides by
	// audioRate; the Core readLoop rounds ev.From*AudioRate to the same N.
	resumePos, from, gaps, err := s.feedReadyState(ctx, id)
	if err != nil {
		// No ready frame is sent when durable coverage cannot be confirmed.
		_ = f.writeJSONFrame(feedEvent{Type: "error", Code: codeUnavailable, Fatal: true})
		_ = conn.Close(websocket.StatusInternalError, codeUnavailable)
		return
	}
	f.mu.Lock()
	f.pos = resumePos
	f.mu.Unlock()
	if gaps == nil {
		gaps = [][2]float64{}
	}
	next := s.feedNext(id)
	// Ready uses the explicit non-omitempty shape the Core client's fake and
	// the Wave C1a contract freeze (from/gaps/next always present).
	if err := f.writeJSONFrame(feedReadyWire{Type: "ready", From: from, Gaps: gaps, Next: next}); err != nil {
		_ = conn.CloseNow()
		return
	}

	// Read client frames until end/close. Binary audio on the feed is accepted
	// and persisted through AudioStore; the Core bridge's Audio() sends binary.
	for {
		typ, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		switch typ {
		case websocket.MessageBinary:
			if !s.acceptFeedAudio(f, raw) {
				return
			}
		case websocket.MessageText:
			var frame feedFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				_ = f.failBadFrame()
				return
			}
			if !f.handleFrame(frame) {
				return
			}
		}
	}
}

// handleFrame applies one client control frame. It returns false when the
// connection should terminate.
func (f *feedConn) handleFrame(frame feedFrame) bool {
	switch frame.Type {
	case "start":
		f.mu.Lock()
		f.started = true
		f.mu.Unlock()
		// Timeline is accepted but the live runtime applies it through the
		// transcription pipeline; no frame is required in reply beyond ready.
		return true
	case "seek":
		if frame.At == nil || !finiteTime(*frame.At) {
			_ = f.failBadFrame()
			return false
		}
		f.mu.Lock()
		f.pos = int64(mathRound(*frame.At * audioRate))
		f.mu.Unlock()
		return true
	case "role":
		if frame.At != nil && finiteTime(*frame.At) {
			f.s.recMu.Lock()
			if st := f.s.recs[f.id]; st != nil {
				st.attendance = frame.Attendance
			}
			f.s.recMu.Unlock()
		}
		return true
	case "speaking":
		// Speaking spans feed the echo/timeline pipeline; acknowledgement is
		// not part of the feed protocol (the client never waits on it).
		return true
	case "can_speak", "speak_unavailable":
		return true
	case "end":
		return f.handleEnd(frame)
	default:
		// Unknown frame types are ignored for forward compatibility.
		return true
	}
}

// handleEnd flushes final lines and closes with 1000 after the end ack. The
// Core End() waits for the server close after writing the end frame.
func (f *feedConn) handleEnd(frame feedFrame) bool {
	at := 0.0
	if frame.At != nil && finiteTime(*frame.At) {
		at = *frame.At
	} else {
		f.mu.Lock()
		at = float64(f.pos) / audioRate
		f.mu.Unlock()
	}
	f.mu.Lock()
	f.ended = true
	f.mu.Unlock()

	if err := f.s.persistLiveProjectionAtEnd(f.ctx, f.id); err != nil {
		code := codeUnavailable
		if we, ok := asWireError(err); ok {
			code = we.Code()
		}
		_ = f.writeEvent(feedEvent{Type: "error", Code: code, Fatal: true})
		_ = f.conn.Close(websocket.StatusInternalError, code)
		return false
	}

	// Flush only lines this feed has not already streamed (broadcast lines
	// advance lineCursor), so End never duplicates an earlier line.
	f.mu.Lock()
	cursor := f.lineCursor
	f.mu.Unlock()
	f.s.recMu.RLock()
	st := f.s.recs[f.id]
	var finalLines []liveSegment
	if st != nil && cursor < len(st.live) {
		finalLines = append([]liveSegment(nil), st.live[cursor:]...)
	}
	f.s.recMu.RUnlock()
	for i, line := range finalLines {
		ev := feedEvent{Type: "line", N: cursor + i + 1, Start: line.Start, End: line.End, Text: line.Text}
		if err := f.writeEvent(ev); err != nil {
			return false
		}
	}
	// Terminal end ack carries the end timestamp (Wave C1a ordering).
	if err := f.writeEvent(feedEvent{Type: "ack", At: at}); err != nil {
		return false
	}
	_ = f.conn.Close(websocket.StatusNormalClosure, "done")
	f.closeOnce.Do(func() { close(f.closed) })
	return false
}

// acceptFeedAudio validates and persists one binary PCM frame. It acks only
// after a successful durable append/sync through AudioStore.
func (s *Service) acceptFeedAudio(f *feedConn, pcm []byte) bool {
	if len(pcm)%2 != 0 || len(pcm) > maxAudioFrame {
		_ = f.failBadFrame()
		return false
	}
	if len(pcm) == 0 {
		return true
	}
	f.mu.Lock()
	from := f.pos
	f.mu.Unlock()
	if s.audio != nil {
		if _, err := s.audio.Append(f.ctx, f.id, from, pcm); err != nil {
			we, ok := asWireError(err)
			if !ok {
				we = classify(err)
			}
			code := codeBadAudio
			if we != nil {
				code = we.Code()
			}
			_ = f.writeEvent(feedEvent{Type: "error", Code: code, Fatal: true})
			_ = f.conn.Close(websocket.StatusPolicyViolation, code)
			return false
		}
		if _, err := s.audio.Sync(f.ctx, f.id); err != nil {
			_ = f.writeEvent(feedEvent{Type: "error", Code: codeUnavailable, Fatal: true})
			_ = f.conn.Close(websocket.StatusInternalError, "sync failed")
			return false
		}
	}
	f.mu.Lock()
	f.pos += int64(len(pcm) / 2)
	pos := f.pos
	f.mu.Unlock()
	s.bumpAudioPos(f.id, pos)
	s.writeLiveAudio(f.ctx, f.id, pcm)
	_ = f.writeEvent(feedEvent{Type: "ack", At: float64(pos) / audioRate})
	return true
}

func (f *feedConn) failBadFrame() error {
	_ = f.writeEvent(feedEvent{Type: "error", Code: codeBadFrame, Fatal: true})
	return f.conn.Close(websocket.StatusPolicyViolation, codeBadFrame)
}

func (f *feedConn) writeJSONFrame(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	if err := f.conn.Write(ctx, websocket.MessageText, raw); err != nil {
		return err
	}
	if ev, ok := v.(feedEvent); ok && ev.Type == "line" {
		f.mu.Lock()
		f.lineCursor++
		f.mu.Unlock()
	}
	return nil
}

// writeEvent sends one unicast feed event and reports it exactly once to the
// sink. Broadcasts write through writeJSONFrame directly and emit once for the
// whole fan-out, so k connections never cause k+1 sink callbacks.
func (f *feedConn) writeEvent(ev feedEvent) error {
	if err := f.writeJSONFrame(ev); err != nil {
		return err
	}
	f.s.emitEventSink(f.id, ev)
	return nil
}

func (s *Service) emitEventSink(id string, ev feedEvent) {
	if s.eventSink != nil {
		s.eventSink(id, ev)
	}
}

// hasActiveFeed reports whether id has an open feed connection.
func (s *Service) hasActiveFeed(id string) bool {
	s.feedMu.Lock()
	defer s.feedMu.Unlock()
	for f := range s.feeds {
		if f.id == id {
			return true
		}
	}
	return false
}

// feedReadyState durably confirms and returns the next sample offset, its
// seconds representation and known gaps. Like the phone path, a real store is
// synced before ready and any state/sync error fails closed instead of
// resuming at zero. Without a store the in-memory projection is authoritative.
func (s *Service) feedReadyState(ctx context.Context, id string) (int64, float64, [][2]float64, error) {
	pos, gapPairs, err := s.audioResume(ctx, id)
	if err != nil {
		return 0, 0, nil, err
	}
	return pos, float64(pos) / audioRate, gapPairs, nil
}

func (s *Service) feedNext(id string) int {
	s.recMu.RLock()
	defer s.recMu.RUnlock()
	if st := s.recs[id]; st != nil {
		return st.liveNext
	}
	return 0
}

// mathRound rounds seconds to whole samples.
func mathRound(v float64) int64 { return int64(math.Round(v)) }
