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

// This file implements the phone→hub audio WebSocket contract frozen by
// server/internal/modules/recording/wave_c1a_ws_contract_golden_test.go:
//
//   - the first frame after {"type":"start"} is the byte-golden ready frame
//     {"from":0,"gaps":[],"next":0,"type":"ready"} (keys sorted by encoding/json);
//   - binary frames are whole samples and at most 64 KiB; an oversize/odd frame
//     gets {"code":"bad_frame","fatal":true,"type":"error"} then close 1008;
//   - {"type":"end","at":N} flushes and answers the exact
//     {"at":N,"type":"ack"} before closing 1000.
//
// Persistence goes through AudioStore; an ack is sent only after the durable
// append/sync succeeds, so a failed write never forges an ack.

// audioReadyWire is the exact ready envelope. Fields deliberately have no
// omitempty so from/next render 0 and gaps renders [] (initialized non-nil).
type audioReadyWire struct {
	From float64      `json:"from"`
	Gaps [][2]float64 `json:"gaps"`
	Next int          `json:"next"`
	Type string       `json:"type"`
}

type audioAckWire struct {
	At   float64 `json:"at"`
	Type string  `json:"type"`
}

type audioErrorWire struct {
	Code  string `json:"code"`
	Fatal bool   `json:"fatal"`
	Type  string `json:"type"`
}

type audioFrame struct {
	Type       string          `json:"type"`
	At         *float64        `json:"at"`
	Attendance string          `json:"attendance"`
	On         *bool           `json:"on"`
	Text       string          `json:"text"`
	Timeline   json.RawMessage `json:"timeline"`
}

// audioPeer is the write side of one audio socket. Writes are serialized.
type audioPeer struct {
	conn    *websocket.Conn
	ctx     context.Context
	writeMu sync.Mutex
}

func (p *audioPeer) writeJSON(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
	defer cancel()
	return p.conn.Write(ctx, websocket.MessageText, raw)
}

// handleAudioWS serves /capture/audio/{id}. The id is the last path segment;
// the route is registered under /capture/audio/ and parsed here.
func (s *Service) handleAudioWS(w http.ResponseWriter, r *http.Request) {
	id := audioIDFromPath(r.URL.Path)
	if !validID(id) {
		writeError(w, http.StatusNotFound, codeNotFound, "invalid audio id")
		return
	}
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
	conn.SetReadLimit(9 << 20)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	peer := &audioPeer{conn: conn, ctx: ctx}

	// Wait for the start frame before ready, exactly like the legacy socket.
	started := false
	for !started {
		typ, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageText {
			_ = peer.failBadFrame()
			return
		}
		var f audioFrame
		if json.Unmarshal(raw, &f) != nil || f.Type != "start" {
			_ = peer.failBadFrame()
			return
		}
		started = true
	}

	fromSamples, gaps, err := s.audioResume(ctx, id)
	if err != nil {
		// Never advertise offset 0 when the durable state could not be read or
		// synchronized: that would let the phone overwrite/skip unconfirmed
		// coverage. Fail the socket closed before ready instead.
		s.audioWriteFailed(peer, err)
		return
	}
	fromSec := float64(fromSamples) / audioRate
	next := s.audioLiveNext(id)
	ready := audioReadyWire{From: fromSec, Gaps: gaps, Next: next, Type: "ready"}
	if err := peer.writeJSON(ready); err != nil {
		_ = conn.CloseNow()
		return
	}

	pos := fromSamples
	var writeMu sync.Mutex
	for {
		typ, raw, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ == websocket.MessageBinary {
			if len(raw)%2 != 0 || len(raw) > maxAudioFrame {
				_ = peer.failBadFrame()
				return
			}
			if len(raw) == 0 {
				continue
			}
			at := float64(pos) / audioRate
			writeMu.Lock()
			if s.audio != nil {
				if _, err := s.audio.Append(ctx, id, pos, raw); err != nil {
					writeMu.Unlock()
					s.audioWriteFailed(peer, err)
					return
				}
				if _, err := s.audio.Sync(ctx, id); err != nil {
					writeMu.Unlock()
					s.audioWriteFailed(peer, err)
					return
				}
			}
			// The append and sync succeeded, so this exact range is durable.
			// Publish the new offset only after both calls succeed and ack the
			// confirmed end, never an optimistic pre-write position.
			pos += int64(len(raw) / 2)
			at = float64(pos) / audioRate
			s.bumpAudioPos(id, pos)
			s.writeLiveAudio(ctx, id, raw)
			writeMu.Unlock()
			_ = peer.writeJSON(audioAckWire{At: at, Type: "ack"})
			continue
		}

		var f audioFrame
		if json.Unmarshal(raw, &f) != nil {
			_ = peer.failBadFrame()
			return
		}
		switch f.Type {
		case "seek":
			if f.At == nil || !finiteTime(*f.At) {
				_ = peer.failBadFrame()
				return
			}
			pos = int64(math.Round(*f.At * audioRate))
		case "role", "speaking":
			// Control frames update the live projection; no wire reply.
			s.applyAudioControl(id, f)
		case "end":
			at := float64(pos) / audioRate
			if f.At != nil && finiteTime(*f.At) {
				at = *f.At
			}
			// Flush the tail durably before the terminal ack.
			if s.audio != nil {
				if _, err := s.audio.Sync(ctx, id); err != nil {
					s.audioWriteFailed(peer, err)
					return
				}
			}
			// Settle the live draft but deliberately do not MarkFinal here:
			// gap backfill must remain possible until the authoritative final
			// pass/meeting phase calls FinalizeAudio.
			if err := s.settleAudioEnd(ctx, id, at); err != nil {
				s.audioWriteFailed(peer, err)
				return
			}
			if err := peer.writeJSON(audioAckWire{At: at, Type: "ack"}); err != nil {
				_ = conn.CloseNow()
				return
			}
			_ = conn.Close(websocket.StatusNormalClosure, "done")
			return
		default:
			// Unknown text frames are ignored for forward compatibility.
		}
	}
}

func (p *audioPeer) failBadFrame() error {
	_ = p.writeJSON(audioErrorWire{Code: codeBadFrame, Fatal: true, Type: "error"})
	return p.conn.Close(websocket.StatusPolicyViolation, codeBadFrame)
}

func (s *Service) audioWriteFailed(peer *audioPeer, err error) {
	we, ok := asWireError(err)
	if !ok {
		we = classify(err)
	}
	code := codeUnavailable
	if we != nil {
		code = we.Code()
	}
	// Mirror phoneSocket.fail: classified refusals close 1008, the hub's own
	// unclassified failure closes 1011.
	status := websocket.StatusPolicyViolation
	if code == codeUnavailable {
		status = websocket.StatusInternalError
	}
	_ = peer.writeJSON(audioErrorWire{Code: code, Fatal: true, Type: "error"})
	_ = peer.conn.Close(status, code)
}

func audioIDFromPath(path string) string {
	const prefix = "/capture/audio/"
	if len(path) <= len(prefix) {
		return ""
	}
	rest := path[len(prefix):]
	if i := indexByte(rest, '/'); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

// audioResume returns the durable resume offset and known gaps. With a real
// store it first synchronizes pending appends: the returned state then refers
// to ranges confirmed by a successful sync, not merely bytes handed to Append.
// A state/sync error is returned to the caller; it is never collapsed to offset
// zero. Without a store (pure projection tests) the in-memory position is the
// only available truth.
func (s *Service) audioResume(ctx context.Context, id string) (int64, [][2]float64, error) {
	if s.audio == nil {
		s.recMu.RLock()
		pos := int64(0)
		if st := s.recs[id]; st != nil {
			pos = st.audioPos
		}
		s.recMu.RUnlock()
		return pos, [][2]float64{}, nil
	}
	st, err := s.audio.Sync(ctx, id)
	if err != nil {
		return 0, nil, err
	}
	gaps := make([][2]float64, 0, len(st.gaps))
	for _, g := range st.gaps {
		gaps = append(gaps, [2]float64{float64(g[0]) / audioRate, float64(g[1]) / audioRate})
	}
	return st.confirmedTo, gaps, nil
}

func (s *Service) audioLiveNext(id string) int {
	s.recMu.RLock()
	defer s.recMu.RUnlock()
	if st := s.recs[id]; st != nil {
		return st.liveNext
	}
	return 0
}

func (s *Service) bumpAudioPos(id string, pos int64) {
	s.recMu.Lock()
	st := s.getLocked(id, true, time.Now().UTC())
	st.audioPos = pos
	s.recMu.Unlock()
}

func (s *Service) applyAudioControl(id string, f audioFrame) {
	s.recMu.Lock()
	st := s.getLocked(id, true, time.Now().UTC())
	if f.Type == "role" {
		st.attendance = f.Attendance
	}
	s.recMu.Unlock()
}

// settleAudioEnd persists the current live draft and records the phone's end
// position. It intentionally does not finalize audio: later gap backfill and
// reconnects remain writable until FinalizeAudio runs after the authoritative
// final pass.
func (s *Service) settleAudioEnd(ctx context.Context, id string, at float64) error {
	unlock := s.lockRecording(id)
	defer unlock()
	if err := s.persistLiveProjection(ctx, id); err != nil {
		return err
	}
	s.recMu.Lock()
	st := s.getLocked(id, true, time.Now().UTC())
	st.audioPos = int64(math.Round(at * audioRate))
	st.stopped = true
	st.updatedAt = time.Now().UTC()
	s.recMu.Unlock()
	return nil
}
