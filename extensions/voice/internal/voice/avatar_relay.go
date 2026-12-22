package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// What the extension relays of the avatar to the app (docs/assistant/voice.md "Avatar"): the frames' byte layouts,
// the Opus packets' length, the H.264 access units as the app decodes them, and the video socket's bounded queue.

// The type bytes of the binary frames of a call that negotiated the avatar: 0x01 and 0x02 on /ws (extension → app),
// 0x11 on /avatar/ws. Other values are reserved.
const (
	avatarFramePCM   byte = 0x01
	avatarFrameOpus  byte = 0x02
	avatarFrameVideo byte = 0x11
)

// avatarVideoKey is the video frame's flag for a keyframe (an IDR access unit beginning with its SPS and PPS).
const avatarVideoKey byte = 0x01

// Header sizes: [type][gen u32][pts u64] on /ws, [type][flags][gen u32][pts u64] on /avatar/ws.
const (
	avatarOpusHeader  = 13
	avatarVideoHeader = 14
)

// ptsMicros is pts in microseconds for a frame header (a synchronizer can hand out a slightly negative pts at the
// start: 0 then).
func ptsMicros(pts time.Duration) uint64 {
	if pts < 0 {
		return 0
	}
	return uint64(pts / time.Microsecond)
}

// opusFrame is a /ws frame of one Opus packet of reply gen at pts.
func opusFrame(gen uint32, pts time.Duration, pkt []byte) []byte {
	b := make([]byte, avatarOpusHeader, avatarOpusHeader+len(pkt))
	b[0] = avatarFrameOpus
	binary.BigEndian.PutUint32(b[1:5], gen)
	binary.BigEndian.PutUint64(b[5:13], ptsMicros(pts))
	return append(b, pkt...)
}

// videoFrame is an /avatar/ws frame of one access unit.
func videoFrame(gen uint32, key bool, pts time.Duration, au []byte) []byte {
	b := make([]byte, avatarVideoHeader, avatarVideoHeader+len(au))
	b[0] = avatarFrameVideo
	if key {
		b[1] = avatarVideoKey
	}
	binary.BigEndian.PutUint32(b[2:6], gen)
	binary.BigEndian.PutUint64(b[6:14], ptsMicros(pts))
	return append(b, au...)
}

// opusDuration is how long an Opus packet plays, from its TOC byte (RFC 6716 3.1); 0 for one too short to say.
func opusDuration(pkt []byte) time.Duration {
	if len(pkt) == 0 {
		return 0
	}
	toc := pkt[0]
	config := toc >> 3
	var frame time.Duration
	switch {
	case config < 12: // SILK: 10, 20, 40, 60 ms
		frame = []time.Duration{10, 20, 40, 60}[config%4] * time.Millisecond
	case config < 16: // hybrid: 10, 20 ms
		frame = []time.Duration{10, 20}[config%2] * time.Millisecond
	default: // CELT: 2.5, 5, 10, 20 ms
		frame = []time.Duration{2500, 5000, 10000, 20000}[config%4] * time.Microsecond
	}
	frames := 1
	switch toc & 3 {
	case 1, 2:
		frames = 2
	case 3:
		if len(pkt) < 2 {
			return 0
		}
		frames = int(pkt[1] & 0x3f)
	}
	return time.Duration(frames) * frame
}

// opusSilentMost is the longest packet still taken for the encoder's silence (DTX and comfort noise packets are a
// byte or two; speech at the usual rates is tens of bytes).
const opusSilentMost = 10

// pcmBytes is how many bytes of PCM16 mono at rate d plays as: what a relayed Opus packet counts as (speakOut).
func pcmBytes(d time.Duration, rate int) int {
	if d <= 0 || rate <= 0 {
		return 0
	}
	return int(int64(d)*int64(rate)/int64(time.Second)) * 2
}

// annexBStart is the start code every NAL unit of an access unit the app gets begins with.
var annexBStart = []byte{0, 0, 0, 1}

// splitAnnexB splits an Annex-B byte stream into its NAL units (without start codes); 3- and 4-byte codes are read.
func splitAnnexB(b []byte) [][]byte {
	var out [][]byte
	start := -1
	for i := 0; i+2 < len(b); {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			if start >= 0 {
				end := i
				if end > start && b[end-1] == 0 { // a 4-byte code's leading zero
					end--
				}
				out = append(out, b[start:end])
			}
			i += 3
			start = i
			continue
		}
		i++
	}
	if start >= 0 && start < len(b) {
		out = append(out, b[start:])
	}
	return out
}

// h264Params keeps the last SPS and PPS a track sent, to put in front of an IDR that comes without them.
type h264Params struct{ sps, pps []byte }

// accessUnit makes one access unit as the app gets it from a depacketized one: its NAL units each after a 4-byte
// start code, and whether it is a keyframe (it holds an IDR slice, NAL type 5). A keyframe always begins with an SPS and
// a PPS (its own, else the last ones the track sent), then the rest in order; access unit delimiters (NAL type 9) are
// left out, since nothing may come before one. A keyframe with no SPS and PPS known yet is not one the app can start at,
// and one with no slice has nothing to decode (ok false either way; a keyframe's run waits for the next). Empty NAL
// units are dropped.
func (p *h264Params) accessUnit(raw []byte) (au []byte, key, ok bool) {
	var nalus [][]byte
	var sps, pps []byte
	for _, n := range splitAnnexB(raw) {
		if len(n) == 0 {
			continue
		}
		switch n[0] & 0x1f {
		case 5:
			key = true
		case 7:
			sps = n
			p.sps = bytes.Clone(n)
			continue
		case 8:
			pps = n
			p.pps = bytes.Clone(n)
			continue
		case 9:
			continue
		}
		nalus = append(nalus, n)
	}
	var out bytes.Buffer
	if key {
		sps, pps = firstNonEmptyBytes(sps, p.sps), firstNonEmptyBytes(pps, p.pps)
		if sps == nil || pps == nil {
			return nil, true, false
		}
		nalus = append([][]byte{sps, pps}, nalus...)
	} else {
		// A delta keeps parameter sets it carries, where they were (ahead of its slices).
		var ps [][]byte
		if sps != nil {
			ps = append(ps, sps)
		}
		if pps != nil {
			ps = append(ps, pps)
		}
		nalus = append(ps, nalus...)
	}
	if !slices.ContainsFunc(nalus, isSlice) {
		return nil, key, false // parameter sets or SEI only: nothing to decode
	}
	for _, n := range nalus {
		out.Write(annexBStart)
		out.Write(n)
	}
	return out.Bytes(), key, true
}

// isSlice: n is a coded slice (NAL types 1–5), what an access unit needs to have a picture.
func isSlice(n []byte) bool { return len(n) > 0 && n[0]&0x1f >= 1 && n[0]&0x1f <= 5 }

func firstNonEmptyBytes(a, b []byte) []byte {
	if len(a) > 0 {
		return a
	}
	if len(b) > 0 {
		return b
	}
	return nil
}

// The video socket's queue (docs/assistant/voice.md "Avatar", "Bounded queue"): about avatarVideoQueue of video waits
// for the app at most; past it the queue is emptied and a new run starts at the next keyframe.
var (
	avatarVideoQueue      = 300 * time.Millisecond
	avatarVideoQueueBytes = 4 << 20
	avatarVideoQueueMost  = 24 // frames, whatever their pts say
	avatarVideoWrite      = 5 * time.Second
)

// avatarVideoOut is one video socket of a call: its queue and its run (under its own mu, never conversation.mu's
// holder's wait: the stage only offers frames to it). Its writer goroutine (run) is the socket's only writer.
type avatarVideoOut struct {
	conn *websocket.Conn
	mu   sync.Mutex
	q    []avatarVideoQueued
	size int
	// needKey: the run starts at the next keyframe (a new socket, avatar_view on, an overflow).
	needKey bool
	wake    chan struct{}
	done    chan struct{}
	once    sync.Once
	// sent and dropped count frames, for the call's log.
	sent, dropped int
}

type avatarVideoQueued struct {
	pts   time.Duration
	frame []byte
}

func newAvatarVideoOut(conn *websocket.Conn) *avatarVideoOut {
	return &avatarVideoOut{conn: conn, needKey: true, wake: make(chan struct{}, 1), done: make(chan struct{})}
}

// restart begins a new run: what waits is dropped and the next frame sent is a keyframe. The caller asks the avatar
// for one (PLI).
func (v *avatarVideoOut) restart() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.dropped += len(v.q)
	v.q, v.size, v.needKey = nil, 0, true
}

// offer queues one frame (gen, key, pts, the access unit) for the app; it reports whether the run had to start again
// at the next keyframe (an overflow), when the caller asks the avatar for one.
func (v *avatarVideoOut) offer(gen uint32, key bool, pts time.Duration, au []byte) (restarted bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	select {
	case <-v.done:
		return false
	default:
	}
	if v.needKey && !key {
		v.dropped++
		return false
	}
	if len(v.q) > 0 && (pts-v.q[0].pts > avatarVideoQueue || len(v.q) >= avatarVideoQueueMost || v.size+len(au) > avatarVideoQueueBytes) {
		// The app takes video slower than it comes: what waits goes, and the run starts again at a keyframe (this one,
		// if it is one).
		v.dropped += len(v.q)
		v.q, v.size = nil, 0
		if !key {
			v.needKey = true
			v.dropped++
			return true
		}
	}
	v.needKey = false
	f := videoFrame(gen, key, pts, au)
	v.q = append(v.q, avatarVideoQueued{pts: pts, frame: f})
	v.size += len(f)
	select {
	case v.wake <- struct{}{}:
	default:
	}
	return false
}

// run writes the queue to the socket until ctx ends, the socket fails or close.
func (v *avatarVideoOut) run(ctx context.Context) {
	for {
		v.mu.Lock()
		var next []byte
		if len(v.q) > 0 {
			next = v.q[0].frame
			v.q[0] = avatarVideoQueued{} // the frame is the writer's now: the queue's array keeps no hold on it
			v.q = v.q[1:]
			v.size -= len(next)
			v.sent++
		}
		v.mu.Unlock()
		if next == nil {
			select {
			case <-v.wake:
				continue
			case <-v.done:
				return
			case <-ctx.Done():
				return
			}
		}
		wctx, cancel := context.WithTimeout(ctx, avatarVideoWrite)
		err := v.conn.Write(wctx, websocket.MessageBinary, next)
		cancel()
		if err != nil {
			v.close(websocket.StatusGoingAway, "")
			return
		}
	}
}

// close ends the socket (once): status and reason are what the app reads.
func (v *avatarVideoOut) close(status websocket.StatusCode, reason string) {
	v.once.Do(func() {
		v.mu.Lock()
		close(v.done)
		v.q, v.size = nil, 0
		v.mu.Unlock()
		go func() { _ = v.conn.Close(status, reason) }()
	})
}

// counts are the frames sent and dropped so far.
func (v *avatarVideoOut) counts() (sent, dropped int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.sent, v.dropped
}
