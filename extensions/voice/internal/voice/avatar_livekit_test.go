package voice

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// The LiveKit side of an avatar session without a LiveKit server: the video relay over hand-made RTP, the clear's
// request, the session's end, the dialect's HTTP.

// h264Pkt is one RTP packet carrying payload (a single NAL unit, or a fragment).
func h264Pkt(seq uint16, ts uint32, marker bool, payload ...byte) *rtp.Packet {
	return &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: ts, Marker: marker},
		Payload: append([]byte(nil), payload...)}
}

var (
	nalIDR   = []byte{0x65, 0x88, 0x84}
	nalSlice = []byte{0x41, 0x9a, 0x02}
)

// relayed is what a video relay handed on.
type relayed struct {
	au  []byte
	key bool
	pts time.Duration
}

// videoRelay is a relay whose pts is the RTP timestamp at 90 kHz (calls records the timestamps it was asked, in
// order), and which counts its keyframe requests.
type videoRelay struct {
	r     *avatarVideoRelay
	out   []relayed
	calls []uint32
	keys  int
	keyAt []time.Time // the relay's clock at each keyframe request
	now   time.Time
	seq   uint16
}

func newVideoRelay(pts func(ts uint32) time.Duration) *videoRelay {
	v := &videoRelay{now: time.Unix(1000, 0), seq: 1000}
	if pts == nil {
		pts = func(ts uint32) time.Duration { return time.Duration(ts) * time.Second / 90000 }
	}
	v.r = newAvatarVideoRelay(90000, func(pkt *rtp.Packet, _ time.Time) (time.Duration, error) {
		v.calls = append(v.calls, pkt.Timestamp)
		return pts(pkt.Timestamp), nil
	}, func(au []byte, key bool, pts time.Duration) {
		v.out = append(v.out, relayed{bytes.Clone(au), key, pts})
	}, func() { v.keys++; v.keyAt = append(v.keyAt, v.now) })
	return v
}

// push sends packets 40 ms apart (a 25 fps frame each).
func (v *videoRelay) push(pkts ...*rtp.Packet) {
	for _, p := range pkts {
		v.now = v.now.Add(40 * time.Millisecond)
		v.r.push(p, v.now)
	}
}

// key sends a keyframe (SPS, PPS and IDR as single-NAL packets, the IDR marked) at frame f, and delta one slice.
func (v *videoRelay) key(f uint32) {
	v.push(h264Pkt(v.next(), f*3600, false, testSPS...), h264Pkt(v.next(), f*3600, false, testPPS...),
		h264Pkt(v.next(), f*3600, true, nalIDR...))
}

func (v *videoRelay) delta(f uint32) { v.push(h264Pkt(v.next(), f*3600, true, nalSlice...)) }

func (v *videoRelay) next() uint16 { v.seq++; return v.seq - 1 }

// The relay hands on whole access units: an SPS, a PPS and an IDR sent as three packets are one keyframe, which the
// app decodes as such.
func TestAvatarVideoRelayAccessUnits(t *testing.T) {
	v := newVideoRelay(nil)
	v.key(0)
	v.delta(1)
	if len(v.out) != 2 || !v.out[0].key || v.out[1].key || v.out[1].pts != 40*time.Millisecond {
		t.Fatalf("relayed %+v", v.out)
	}
	if want := append(append(append([]byte{0, 0, 0, 1}, testSPS...), append([]byte{0, 0, 0, 1}, testPPS...)...), append([]byte{0, 0, 0, 1}, nalIDR...)...); !bytes.Equal(v.out[0].au, want) {
		t.Fatalf("keyframe % x", v.out[0].au)
	}
}

// B1: a loss on the way ends the run there: nothing more is relayed until the next keyframe, which is asked for at
// once and again while it does not come. A whole frame lost (a gap the sample builder skips without a word) counts as
// much as one it drops.
func TestAvatarVideoRelayLoss(t *testing.T) {
	t.Run("a whole frame lost", func(t *testing.T) {
		v := newVideoRelay(nil)
		v.key(0)
		v.delta(1)
		v.next() // frame 2's one packet never comes
		for f := uint32(3); f < 3+avatarVideoMaxLate+40; f++ {
			v.delta(f) // the builder lets the gap go once it is maxLate packets old
		}
		if len(v.out) != 2 {
			t.Fatalf("%d access units after the loss, want none (the decoder cannot use them)", len(v.out)-2)
		}
		if v.keys < 2 {
			t.Fatalf("%d keyframe requests while the run waited for one", v.keys)
		}
		v.key(400)
		v.delta(401)
		if len(v.out) != 4 || !v.out[2].key || v.out[3].key {
			t.Fatalf("after the keyframe: %+v", v.out[2:])
		}
	})
	t.Run("a frame the builder drops", func(t *testing.T) {
		v := newVideoRelay(nil)
		// A fragmented IDR whose middle never comes, first of all (no sequence to compare with): only the builder's
		// drop says it.
		v.push(h264Pkt(v.next(), 0, false, 0x7c, 0x85, 1, 2))
		v.next()
		v.push(h264Pkt(v.next(), 0, true, 0x7c, 0x45, 5, 6))
		for f := uint32(1); f < 2*avatarVideoMaxLate+20; f++ {
			v.delta(f)
		}
		if len(v.out) != 0 || v.keys == 0 {
			t.Fatalf("relayed %d after a dropped frame, %d keyframe requests", len(v.out), v.keys)
		}
		v.key(1000)
		if len(v.out) != 1 || !v.out[0].key {
			t.Fatalf("relayed %+v", v.out)
		}
	})
}

// S6: an access unit's pts is read once it is complete and in order, never before an earlier one's; and a pts the
// synchronizer moves back does not go back on the wire.
func TestAvatarVideoRelayPTSOrder(t *testing.T) {
	v := newVideoRelay(nil)
	v.key(0)
	late, early := h264Pkt(v.seq+1, 2*3600, true, nalSlice...), h264Pkt(v.seq, 3600, true, nalSlice...)
	v.seq += 2
	v.push(late, early) // frame 2 arrives before frame 1
	if want := []uint32{0, 3600, 7200}; len(v.calls) != 3 || v.calls[1] != want[1] || v.calls[2] != want[2] {
		t.Fatalf("pts read for %v, want %v", v.calls, want)
	}
	back := newVideoRelay(func(ts uint32) time.Duration {
		if ts == 2*3600 {
			return 10 * time.Millisecond // a sender report moved the mapping back
		}
		return time.Duration(ts) * time.Second / 90000
	})
	back.key(0)
	back.delta(1)
	back.delta(2)
	if len(back.out) != 3 || back.out[2].pts < back.out[1].pts {
		t.Fatalf("pts went back: %+v", back.out)
	}
}

// S6: only H.264 video and Opus audio are relayed.
func TestAvatarTrackCodecs(t *testing.T) {
	for _, tc := range []struct {
		kind webrtc.RTPCodecType
		mime string
		ok   bool
	}{
		{webrtc.RTPCodecTypeVideo, "video/H264", true},
		{webrtc.RTPCodecTypeVideo, "video/h264", true},
		{webrtc.RTPCodecTypeVideo, "video/VP8", false},
		{webrtc.RTPCodecTypeAudio, "audio/opus", true},
		{webrtc.RTPCodecTypeAudio, "audio/PCMU", false},
		{webrtc.RTPCodecTypeVideo, "audio/opus", false},
	} {
		if got := avatarTrackOK(tc.kind, tc.mime); got != tc.ok {
			t.Errorf("%s %s: %v", tc.kind, tc.mime, got)
		}
	}
}

// packetLog records what a session publishes.
type packetLog struct {
	mu   sync.Mutex
	pkts []*livekit.DataPacket
}

func (p *packetLog) PublishDataPacket(pck lksdk.DataPacket, _ ...lksdk.DataPublishOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pkts = append(p.pkts, pck.ToProto())
	return nil
}

// fakeRPC is a participant's PerformRpc that answers when the test says.
type fakeRPC struct {
	params chan lksdk.PerformRpcParams
	answer chan error
}

func (f *fakeRPC) PerformRpc(p lksdk.PerformRpcParams) (*string, error) {
	f.params <- p
	if err := <-f.answer; err != nil {
		return nil, err
	}
	ok := "ok"
	return &ok, nil
}

// lk.clear_buffer goes with PerformRpc, the one way to see its answer, and the session's sender does not wait for that
// answer; only the avatar's answer is one (an error, its own or the SDK's, is not).
func TestAvatarClearWaitsForItsAnswerOffTheSender(t *testing.T) {
	rpc := &fakeRPC{params: make(chan lksdk.PerformRpcParams, 1), answer: make(chan error, 1)}
	l := &lkLink{avatar: "persona-avatar-x", rpc: rpc}
	answered := make(chan bool, 1)
	began := time.Now()
	if err := l.clearBuffer(func(ok bool) { answered <- ok }); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took > 100*time.Millisecond {
		t.Fatalf("the clear waited %v", took)
	}
	p := <-rpc.params
	if p.DestinationIdentity != l.avatar || p.Method != lkClearBuffer || p.ResponseTimeout == nil || *p.ResponseTimeout != avatarClearAckMost {
		t.Fatalf("PerformRpc %+v", p)
	}
	select {
	case ok := <-answered:
		t.Fatalf("answered (%v) before the avatar did", ok)
	case <-time.After(50 * time.Millisecond):
	}
	rpc.answer <- nil
	if ok := <-answered; !ok {
		t.Fatal("the avatar's answer was not taken")
	}
	for _, code := range []lksdk.RpcErrorCode{lksdk.RpcResponseTimeout, lksdk.RpcRecipientDisconnected, lksdk.RpcUnsupportedMethod} {
		if err := l.clearBuffer(func(ok bool) { answered <- ok }); err != nil {
			t.Fatal(err)
		}
		<-rpc.params
		rpc.answer <- lksdk.NewRpcError(code, "", nil)
		if ok := <-answered; ok {
			t.Fatalf("error %d taken for an answer", code)
		}
	}
	if err := (&lkLink{avatar: "x"}).clearBuffer(func(bool) { t.Error("answered a clear that was not sent") }); err == nil {
		t.Fatal("a clear sent outside the room")
	}
}

// A clear the sender could not send has no answer to wait for: the stage hears so at once.
func TestAvatarSenderClearNotSent(t *testing.T) {
	l := &blockingLink{release: make(chan struct{}), writing: make(chan struct{}), closed: make(chan struct{}), clearErr: true}
	got := make(chan [2]any, 1)
	s := newAvatarSender(l, avatarEvents{cleared: func(k uint64, ok bool) { got <- [2]any{k, ok} }}, t.Logf)
	s.add(avatarOp{kind: opClear, clear: 7})
	select {
	case g := <-got:
		if g[0] != uint64(7) || g[1] != false {
			t.Fatalf("cleared %v", g)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stage was not told")
	}
	s.add(avatarOp{kind: opClose})
	<-l.closed
}

// blockingLink is an avatarLink whose first write waits for release (clearErr: its clears are not sent).
type blockingLink struct {
	release  chan struct{}
	writing  chan struct{}
	writes   atomic.Int32
	closed   chan struct{}
	once     sync.Once
	clearErr bool
}

type blockingStream struct{ l *blockingLink }

func (l *blockingLink) openStream(int) (avatarStream, error) { return blockingStream{l}, nil }
func (l *blockingLink) requestKeyframe()                     {}
func (l *blockingLink) close()                               { close(l.closed) }

func (l *blockingLink) clearBuffer(func(bool)) error {
	if l.clearErr {
		return errors.New("not in the room")
	}
	return nil
}

func (s blockingStream) write([]byte) error {
	if s.l.writes.Add(1) == 1 {
		close(s.l.writing)
		<-s.l.release
	}
	return nil
}
func (s blockingStream) close() error { return nil }

// S1: a session's end drops what is still queued for it: a stalled write and a long queue never hold back the room's
// deletion with work that has no one to go to.
func TestAvatarSenderCloseDropsTheQueue(t *testing.T) {
	l := &blockingLink{release: make(chan struct{}), writing: make(chan struct{}), closed: make(chan struct{})}
	s := newAvatarSender(l, avatarEvents{}, t.Logf)
	turn := &avatarTurn{gen: 1}
	s.add(avatarOp{kind: opOpen, turn: turn, rate: 24000})
	s.add(avatarOp{kind: opWrite, turn: turn, pcm: []byte{1}})
	<-l.writing
	for range 100 {
		s.add(avatarOp{kind: opWrite, turn: turn, pcm: []byte{1}})
	}
	s.add(avatarOp{kind: opClose})
	close(l.release)
	select {
	case <-l.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the session never closed")
	}
	if n := l.writes.Load(); n != 1 {
		t.Fatalf("%d writes after the close was asked for", n-1)
	}
}

// fakeRooms is a RoomService that records when its calls came and whether their context was still live.
type fakeRooms struct {
	mu      sync.Mutex
	deleted time.Time
	live    bool
}

func (f *fakeRooms) CreateRoom(context.Context, *livekit.CreateRoomRequest) (*livekit.Room, error) {
	return &livekit.Room{}, nil
}
func (f *fakeRooms) RemoveParticipant(context.Context, *livekit.RoomParticipantIdentity) (*livekit.RemoveParticipantResponse, error) {
	return &livekit.RemoveParticipantResponse{}, nil
}
func (f *fakeRooms) DeleteRoom(ctx context.Context, _ *livekit.DeleteRoomRequest) (*livekit.DeleteRoomResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted, f.live = time.Now(), ctx.Err() == nil
	return &livekit.DeleteRoomResponse{}, nil
}

// hangingDialect never answers the session's end.
type hangingDialect struct{}

func (hangingDialect) start(context.Context, avatarStart) (string, error) { return "s1", nil }
func (hangingDialect) end(ctx context.Context, _ string)                  { <-ctx.Done() }

// S2: a hung avatar service does not keep the room alive: the room is deleted at once, with its own time, while the
// dialect's end waits out its shorter limit beside it.
func TestAvatarCloseDeletesTheRoomWhateverTheService(t *testing.T) {
	setVar(t, &avatarEndMost, 300*time.Millisecond)
	setVar(t, &avatarCloseMost, 2*time.Second)
	rooms := &fakeRooms{}
	l := &lkLink{room: "persona-call-x", avatar: "persona-avatar-x", session: "s1", dialect: hangingDialect{}, rooms: rooms}
	began := time.Now()
	l.close()
	rooms.mu.Lock()
	defer rooms.mu.Unlock()
	if rooms.deleted.IsZero() || !rooms.live || rooms.deleted.Sub(began) > 200*time.Millisecond {
		t.Fatalf("the room was deleted %v after the close began, its request live: %v", rooms.deleted.Sub(began), rooms.live)
	}
}

// The dialect's key goes to avatar_url only: a redirect is not followed.
func TestAvatarDialectFollowsNoRedirect(t *testing.T) {
	var elsewhere atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /launch", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/elsewhere", func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	d := newAvatarDialect(AvatarEndpoint{url: srv.URL + "/launch", key: "av-key", dialect: AvatarDialectGeneric}, avatarHTTP)
	_, err := d.start(context.Background(), avatarStart{room: "r", sampleRate: 24000})
	if err == nil || err.Error() != "HTTP 307" || elsewhere.Load() != 0 {
		t.Fatalf("start: %v, the redirect's target hit %d times", err, elsewhere.Load())
	}
}

// A fragment of a keyframe lost (two IDR slices, the first one's middle missing): nothing of that keyframe goes (its
// second slice with the last SPS and PPS in front would be a broken picture), and the keyframe asked for in its place
// is asked within avatarVideoStall of the loss, not after the sample builder's whole buffer.
func TestAvatarVideoRelayDamagedKeyframe(t *testing.T) {
	v := newVideoRelay(nil)
	v.key(0)
	v.delta(1)
	v.push(h264Pkt(v.next(), 2*3600, false, testSPS...), h264Pkt(v.next(), 2*3600, false, testPPS...),
		h264Pkt(v.next(), 2*3600, false, 0x7c, 0x85, 1, 2)) // slice 1's first fragment
	v.next()                                                   // its middle: lost
	v.push(h264Pkt(v.next(), 2*3600, false, 0x7c, 0x45, 5, 6)) // its last: the builder waits from here
	heldAt := v.now
	v.push(h264Pkt(v.next(), 2*3600, false, 0x7c, 0x85, 7, 8), // slice 2
		h264Pkt(v.next(), 2*3600, true, 0x7c, 0x45, 9, 10))
	for f := uint32(3); f < 16; f++ {
		v.delta(f)
	}
	if len(v.out) != 2 {
		t.Fatalf("%d access units after the damaged keyframe (key %v), want none", len(v.out)-2, v.out[len(v.out)-1].key)
	}
	// Asked at the first packet avatarVideoStall after the builder began to wait (packets come every 40 ms).
	if len(v.keyAt) == 0 {
		t.Fatal("no keyframe asked for")
	}
	if d := v.keyAt[0].Sub(heldAt); d < avatarVideoStall || d >= avatarVideoStall+40*time.Millisecond {
		t.Fatalf("keyframe asked for %v after the builder began to wait, want within 40 ms after %v", d, avatarVideoStall)
	}
	v.key(20)
	v.delta(21)
	if len(v.out) != 4 || !v.out[2].key || v.out[3].key {
		t.Fatalf("after the next keyframe: %d access units", len(v.out))
	}
}

// An access unit of parameter sets only has nothing to decode: it is not sent, and it is no loss (they are kept for
// the next keyframe).
func TestAvatarVideoRelaySkipsParameterSetsOnly(t *testing.T) {
	v := newVideoRelay(nil)
	v.key(0)
	v.push(h264Pkt(v.next(), 3600, false, testSPS...), h264Pkt(v.next(), 3600, true, testPPS...))
	v.delta(2)
	if len(v.out) != 2 || v.out[1].key || v.keys != 0 {
		t.Fatalf("relayed %d, %d keyframe requests", len(v.out), v.keys)
	}
}

// POC5: the stall is counted from the first packet the builder held, not from its last frame out: after a pause in
// the video longer than avatarVideoStall, two packets of the next frame 1 ms out of order are put back together, not
// taken for a loss.
func TestAvatarVideoRelayPauseIsNoWait(t *testing.T) {
	v := newVideoRelay(nil)
	v.key(0)
	v.delta(1)
	first := h264Pkt(v.next(), 2*3600, false, 0x7c, 0x81, 1, 2) // a fragmented slice: its start
	last := h264Pkt(v.next(), 2*3600, true, 0x7c, 0x41, 3, 4)   // and its end
	v.now = v.now.Add(avatarVideoStall + 100*time.Millisecond)
	v.r.push(last, v.now)
	v.now = v.now.Add(time.Millisecond)
	v.r.push(first, v.now)
	v.delta(3)
	if len(v.out) != 4 || v.keys != 0 {
		t.Fatalf("relayed %d of 4 access units, %d keyframe requests", len(v.out), v.keys)
	}
	if want := []byte{0, 0, 0, 1, 0x61, 1, 2, 3, 4}; !bytes.Equal(v.out[2].au, want) {
		t.Fatalf("frame 2: % x", v.out[2].au)
	}
}
