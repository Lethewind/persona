package voice

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/livekit/media-sdk/jitter"
	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	protoLogger "github.com/livekit/protocol/logger"
	lksdk "github.com/livekit/server-sdk-go/v2"
	"github.com/livekit/server-sdk-go/v2/pkg/samplebuilder"
	"github.com/livekit/server-sdk-go/v2/pkg/synchronizer"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
)

// An avatar session in a LiveKit room (docs/assistant/voice.md "Avatar"): the LiveKit avatar participant protocol over
// LiveKit's Go SDK. The extension creates the call's room, joins it as the call's agent and has the avatar service join
// it with a token of its own that publishes on the agent's behalf; it sends each reply as an lk.audio_stream byte
// stream, cuts with the RPC lk.clear_buffer (whose answer says the avatar has cleared), hears lk.playback_started /
// lk.playback_finished, and reads the
// avatar's Opus audio and H.264 video, mapped onto one timeline by RTCP sender reports (the SDK's synchronizer).
//
// F1: the SDK's own byte stream writer (LocalParticipant.StreamBytes) waits before every chunk until the reliable data
// channel's buffered amount is at or below its low threshold, which the SDK never sets (0): every chunk waits for the
// one before it to be acknowledged (SCTP's delayed acknowledgement), and a reply's PCM reached the avatar at about 0.1x
// real time. lkStream writes the same packets (header, chunks, trailer) through LocalParticipant.PublishDataPacket,
// which sends a reliable packet exactly as the stream writer does, without that wait: a reply goes as fast as the TTS
// makes it.

// avatarRoomHold is how long a call's room and the tokens in it last: longer than a call. A room that holds only
// agents (the extension and the avatar) is closed by LiveKit once its empty timeout passes (about 5 minutes by
// default), so it is created with this one; it is deleted when the session ends, and a call that outlasts it loses
// its avatar (the voice goes on).
var avatarRoomHold = 4 * time.Hour

// How long a session's end waits: the dialect's end (the avatar service, which may hang), and each of the room's
// calls on its own, so a hung service never keeps the room from being deleted.
var (
	avatarEndMost   = 2 * time.Second
	avatarCloseMost = 5 * time.Second
)

// The avatar participant protocol's names, and the post-join data channel warm-up's.
const (
	lkAudioTopic        = "lk.audio_stream"
	lkClearBuffer       = "lk.clear_buffer"
	lkPlaybackStarted   = "lk.playback_started"
	lkPlaybackFinished  = "lk.playback_finished"
	lkPublishOnBehalf   = "lk.publish_on_behalf"
	lkStreamMime        = "application/octet-stream"
	avatarWarmupTopic   = "persona.warmup" // never lk.*: custom topic ignored by the avatar
	avatarWarmupBytes   = 256_000          // opens pion/sctp cwnd past slow start before reply 1
	avatarWarmupChunk   = 15_000           // at most 15 000 bytes per reliable UserPacket
	avatarVideoMaxLate  = 256              // packets the video's sample builder holds for a late one (room for a large keyframe)
	avatarRoomPrefix    = "persona-call-"
	avatarAgentPrefix   = "persona-voice-"
	avatarServicePrefix = "persona-avatar-"
)

// avatarVideoStall: the sample builder holding packets this long without letting a frame out is waiting for a packet
// that is lost: what came after the hole goes on (the hole's frame dropped), so a loss costs this, not the builder's
// whole buffer (2×avatarVideoMaxLate packets, seconds of video). It is counted from the first packet it held, not from
// its last frame out: a pause in the video is no wait.
var avatarVideoStall = 300 * time.Millisecond

// avatarHTTP sends the dialect's requests. It follows no redirect: the key goes to avatar_url only.
var avatarHTTP = &http.Client{Timeout: avatarCreateMost, CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// lkQuiet is the SDK's logger: its lines would carry addresses and are not the call log's words.
var lkQuiet = protoLogger.GetDiscardLogger()

var lkQuietOnce sync.Once

// roomService is the LiveKit server's RoomService as a session uses it (the SDK's RoomServiceClient; tests put a fake
// in its place).
type roomService interface {
	CreateRoom(ctx context.Context, req *livekit.CreateRoomRequest) (*livekit.Room, error)
	RemoveParticipant(ctx context.Context, req *livekit.RoomParticipantIdentity) (*livekit.RemoveParticipantResponse, error)
	DeleteRoom(ctx context.Context, req *livekit.DeleteRoomRequest) (*livekit.DeleteRoomResponse, error)
}

// lkRoom is the SDK's Room as lkLink uses it (tests put a fake in its place).
type lkRoom interface {
	join(ctx context.Context, url, token string) error
	publisher() dataPublisher
	caller() rpcCaller
	requestKeyframe(identity string, ssrc webrtc.SSRC)
	disconnect()
}

type sdkRoom struct{ r *lksdk.Room }

func newSDKRoom(l *lkLink) lkRoom {
	r := lksdk.NewRoom(l.callback())
	_ = r.RegisterRpcMethod(lkPlaybackStarted, l.onStarted)
	_ = r.RegisterRpcMethod(lkPlaybackFinished, l.onFinished)
	return sdkRoom{r: r}
}

func (s sdkRoom) join(ctx context.Context, url, token string) error {
	return s.r.JoinWithContextAndToken(ctx, url, token, lksdk.WithAutoSubscribe(true), lksdk.WithLogger(lkQuiet))
}

func (s sdkRoom) publisher() dataPublisher { return s.r.LocalParticipant }
func (s sdkRoom) caller() rpcCaller        { return s.r.LocalParticipant }

func (s sdkRoom) requestKeyframe(identity string, ssrc webrtc.SSRC) {
	if rp := s.r.GetParticipantByIdentity(identity); rp != nil {
		rp.WritePLI(ssrc)
	}
}

func (s sdkRoom) disconnect() { s.r.Disconnect() }

// Package seams for tests (default to the LiveKit SDK).
var (
	newRoomService = func(ep AvatarEndpoint) roomService {
		return lksdk.NewRoomServiceClient(ep.roomAPIURL(), ep.apiKey, ep.apiSecret)
	}
	newLKRoom = newSDKRoom
)

// dialLiveKitAvatar opens an avatar session (avatarDialer).
func dialLiveKitAvatar(ctx context.Context, ep AvatarEndpoint, rate int, ev avatarEvents, logf func(string, ...any)) (avatarLink, error) {
	lkQuietOnce.Do(func() { lksdk.SetLogger(lkQuiet) })
	suffix := randomHex(6)
	l := &lkLink{room: avatarRoomPrefix + suffix, agent: avatarAgentPrefix + suffix, avatar: avatarServicePrefix + suffix,
		ev: ev, logf: logf, dialect: newAvatarDialect(ep, avatarHTTP), sync: synchronizer.NewSynchronizer(nil),
		rooms: newRoomService(ep), done: make(chan struct{})}
	secs := uint32(avatarRoomHold / time.Second)
	if _, err := l.rooms.CreateRoom(ctx, &livekit.CreateRoomRequest{Name: l.room, EmptyTimeout: secs, DepartureTimeout: secs}); err != nil {
		return nil, &avatarDialError{step: avatarStepRoom, err: avatarRequestError(err)}
	}
	agentToken, err1 := avatarToken(ep, l.room, l.agent, nil)
	avatarTok, err2 := avatarToken(ep, l.room, l.avatar, map[string]string{lkPublishOnBehalf: l.agent})
	if err := errors.Join(err1, err2); err != nil {
		l.close()
		return nil, &avatarDialError{step: avatarStepRoom, err: errors.New("could not sign the room's tokens")}
	}
	r := newLKRoom(l)
	l.mu.Lock()
	l.r, l.pub, l.rpc = r, r.publisher(), r.caller()
	l.mu.Unlock()
	// The join and the dialect's start go in parallel: the avatar's join waits for nothing of the extension's.
	joined := make(chan error, 1)
	go func() {
		joined <- r.join(ctx, ep.roomURL, agentToken)
	}()
	session, cerr := l.dialect.start(ctx, avatarStart{room: l.room, roomURL: ep.roomURL, token: avatarTok,
		agentIdentity: l.agent, avatarID: ep.avatarID, sampleRate: rate, maxSide: ep.maxSide, fps: ep.fps})
	l.session = session
	jerr := <-joined
	switch {
	case jerr != nil:
		l.close()
		return nil, &avatarDialError{step: avatarStepJoin, err: avatarRequestError(jerr)}
	case cerr != nil:
		l.close()
		return nil, &avatarDialError{step: avatarStepCreate, err: cerr}
	case ctx.Err() != nil:
		l.close()
		return nil, &avatarDialError{step: avatarStepJoin, err: avatarRequestError(ctx.Err())}
	}
	l.startWarmup()
	return l, nil
}

// avatarToken signs a participant's token for room: kind agent, may publish, subscribe and send data, valid
// avatarRoomHold, with attrs.
func avatarToken(ep AvatarEndpoint, room, identity string, attrs map[string]string) (string, error) {
	yes := true
	t := auth.NewAccessToken(ep.apiKey, ep.apiSecret).SetIdentity(identity).SetKind(livekit.ParticipantInfo_AGENT).
		SetValidFor(avatarRoomHold).SetVideoGrant(&auth.VideoGrant{RoomJoin: true, Room: room, CanPublish: &yes,
		CanSubscribe: &yes, CanPublishData: &yes})
	if attrs != nil {
		t.SetAttributes(attrs)
	}
	return t.ToJWT()
}

// lkLink is one session (avatarLink).
type lkLink struct {
	room, agent, avatar string
	session             string // the dialect's
	ev                  avatarEvents
	logf                func(string, ...any)
	dialect             avatarDialect
	rooms               roomService
	sync                *synchronizer.Synchronizer
	mu                  sync.Mutex
	r                   lkRoom        // nil until the room is made (and in tests)
	pub                 dataPublisher // r's local participant
	rpc                 rpcCaller     // r's local participant
	videoSSRC           webrtc.SSRC
	done                chan struct{} // closed once the session ends or disconnects (stops warm-up)
	stopOnce            sync.Once
	warmupDone          chan struct{} // closed when the warm-up goroutine returns (nil if not started)
	once                sync.Once
}

// avatarTrackOK: a track of kind whose codec is mime is one the relay takes (H.264 video, Opus audio); docs/assistant/voice.md
// "Avatar" has the app decode only those. A service that publishes another codec shows no video, and the call goes on
// with voice once the first frame does not come.
func avatarTrackOK(kind webrtc.RTPCodecType, mime string) bool {
	switch kind {
	case webrtc.RTPCodecTypeAudio:
		return strings.EqualFold(mime, webrtc.MimeTypeOpus)
	case webrtc.RTPCodecTypeVideo:
		return strings.EqualFold(mime, webrtc.MimeTypeH264)
	}
	return false
}

func (l *lkLink) callback() *lksdk.RoomCallback {
	return &lksdk.RoomCallback{
		ParticipantCallback: lksdk.ParticipantCallback{
			OnTrackSubscribed: func(track *webrtc.TrackRemote, pub *lksdk.RemoteTrackPublication, rp *lksdk.RemoteParticipant) {
				if rp.Identity() != l.avatar {
					return
				}
				if !avatarTrackOK(track.Kind(), track.Codec().MimeType) {
					l.logf("avatar: its %s track is not one the app decodes (H.264, Opus): not relayed", track.Kind())
					return
				}
				ts := l.sync.AddTrack(track, rp.Identity())
				pub.OnRTCP(func(p rtcp.Packet) { l.sync.OnRTCP(p) })
				pts := trackPTS(ts)
				switch track.Kind() {
				case webrtc.RTPCodecTypeAudio:
					go l.readAudio(track, pts)
				case webrtc.RTPCodecTypeVideo:
					l.mu.Lock()
					l.videoSSRC = track.SSRC()
					l.mu.Unlock()
					go l.readVideo(track, pts)
				}
			},
		},
		OnParticipantDisconnected: func(rp *lksdk.RemoteParticipant) {
			if rp.Identity() == l.avatar {
				l.stopWarmup()
				l.ev.gone("the avatar left the room")
			}
		},
		OnDisconnected: func() {
			l.stopWarmup()
			l.ev.gone("the room's connection ended")
		},
	}
}

// onStarted and onFinished are the avatar's RPCs.
func (l *lkLink) onStarted(d lksdk.RpcInvocationData) (string, error) {
	if d.CallerIdentity == l.avatar {
		l.ev.started()
	}
	return "", nil
}

func (l *lkLink) onFinished(d lksdk.RpcInvocationData) (string, error) {
	if d.CallerIdentity != l.avatar {
		return "", nil
	}
	var in struct {
		Position    float64 `json:"playback_position"`
		Interrupted bool    `json:"interrupted"`
	}
	_ = json.Unmarshal([]byte(d.Payload), &in)
	l.ev.finished(time.Duration(in.Position*float64(time.Second)), in.Interrupted)
	return "", nil
}

// ptsSource maps a packet that arrived at at onto the session's timeline (the SDK's synchronizer).
type ptsSource func(pkt *rtp.Packet, at time.Time) (time.Duration, error)

// trackPTS is a track's ptsSource: its synchronizer starts at the first packet it is given.
func trackPTS(ts *synchronizer.TrackSynchronizer) ptsSource {
	started := false
	return func(pkt *rtp.Packet, at time.Time) (time.Duration, error) {
		if !started {
			ts.Initialize(pkt)
			started = true
		}
		return ts.GetPTS(jitter.ExtPacket{ReceivedAt: at, Packet: pkt})
	}
}

// monotonicPTS keeps a track's pts from going back (docs/assistant/voice.md "Avatar": pts only grows): a sender
// report can move the synchronizer's mapping a little.
type monotonicPTS struct {
	last  time.Duration
	valid bool
}

func (m *monotonicPTS) next(pts time.Duration) time.Duration {
	if m.valid && pts < m.last {
		pts = m.last
	}
	m.last, m.valid = pts, true
	return pts
}

// readAudio relays the avatar's Opus packets with their pts.
func (l *lkLink) readAudio(track *webrtc.TrackRemote, pts ptsSource) {
	var mono monotonicPTS
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		if len(pkt.Payload) == 0 {
			continue
		}
		p, err := pts(pkt, time.Now())
		if err != nil {
			continue
		}
		l.ev.audio(pkt.Payload, mono.next(p), opusDuration(pkt.Payload))
	}
}

// readVideo relays the avatar's H.264 as access units (avatarVideoRelay).
func (l *lkLink) readVideo(track *webrtc.TrackRemote, pts ptsSource) {
	r := newAvatarVideoRelay(track.Codec().ClockRate, pts, l.ev.video, l.requestKeyframe)
	for {
		pkt, _, err := track.ReadRTP()
		if err != nil {
			return
		}
		r.push(pkt, time.Now())
	}
}

// avatarVideoRelay assembles the avatar's H.264 RTP into access units in sequence order (the SDK's sample builder,
// whose samples are partitions: an SPS, a PPS and an IDR sent as single packets come out one by one, so they are put
// back together up to the packet with the RTP marker bit, RFC 6184's end of an access unit), maps each onto the
// timeline once it is complete and in order (its first packet and when that came), and hands on only what the app can
// decode. A loss on the way (a packet the builder dropped, or a gap in the sequence between two samples, which it skips
// without a word) damages the access unit it was in: nothing more of that RTP timestamp goes (a keyframe's other
// slices with the last SPS and PPS put in front would be a broken picture), and nothing at all until the next keyframe,
// asked for at once and again every avatarKeyEvery while it waits. The builder waiting for a lost packet is cut short
// after avatarVideoStall.
type avatarVideoRelay struct {
	sb       *samplebuilder.SampleBuilder
	params   h264Params
	pts      ptsSource
	mono     monotonicPTS
	emit     func(au []byte, key bool, pts time.Duration)
	keyframe func()
	arrived  map[uint32]time.Time // when each RTP timestamp's first packet came
	order    []uint32
	dropped  bool // the builder dropped a packet since the last sample
	inDrop   bool // the builder is dropping: the packets it lets go are lost
	damaged  map[uint32]bool
	pending  []*rtp.Packet // the access unit being put together
	lastSeq  uint16
	seqValid bool
	marked   bool // the last packet out ended an access unit (its marker bit)
	broken   bool
	lastKey  time.Time
	// waitSince: the builder has held packets since then without a sample out (zero: it let out what it had).
	waitSince time.Time
}

func newAvatarVideoRelay(clockRate uint32, pts ptsSource, emit func([]byte, bool, time.Duration), keyframe func()) *avatarVideoRelay {
	r := &avatarVideoRelay{pts: pts, emit: emit, keyframe: keyframe, arrived: map[uint32]time.Time{}, damaged: map[uint32]bool{}}
	r.sb = samplebuilder.New(avatarVideoMaxLate, &codecs.H264Packet{}, clockRate,
		samplebuilder.WithPacketDroppedHandler(func() { r.dropped, r.inDrop = true, true }),
		samplebuilder.WithPacketReleaseHandler(func(p *rtp.Packet) {
			if r.inDrop {
				r.damaged[p.Timestamp] = true
			}
		}))
	return r
}

// push takes one RTP packet that arrived at now.
func (r *avatarVideoRelay) push(pkt *rtp.Packet, now time.Time) {
	if _, ok := r.arrived[pkt.Timestamp]; !ok {
		r.arrived[pkt.Timestamp] = now
		if r.order = append(r.order, pkt.Timestamp); len(r.order) > 4*avatarVideoMaxLate {
			delete(r.arrived, r.order[0])
			r.order = r.order[1:]
		}
	}
	r.sb.Push(pkt)
	r.inDrop = false
	out := false
	for {
		pkts := r.sb.PopPackets()
		r.inDrop = false
		if len(pkts) == 0 {
			break
		}
		out = true
		r.take(pkts, now)
	}
	switch {
	case out:
		r.waitSince = time.Time{}
		return
	case r.waitSince.IsZero():
		r.waitSince = now // it holds this packet: the wait starts here
		return
	case now.Sub(r.waitSince) < avatarVideoStall:
		return
	}
	// The builder waits for a packet that does not come: what came after the hole goes on, the hole's frame dropped.
	for {
		pkts := r.sb.ForcePopPackets()
		r.inDrop = false
		if len(pkts) == 0 {
			break
		}
		r.take(pkts, now)
	}
	r.waitSince = time.Time{}
}

// take is one sample (a partition) out of the builder, in sequence order.
func (r *avatarVideoRelay) take(pkts []*rtp.Packet, now time.Time) {
	first, last := pkts[0], pkts[len(pkts)-1]
	if r.dropped || (r.seqValid && first.SequenceNumber != r.lastSeq+1) {
		// A loss: the access unit being put together lost a part, and so may this one, unless it begins one after a
		// whole access unit (its SPS, as a keyframe begins).
		if len(r.pending) > 0 {
			r.damaged[r.pending[0].Timestamp] = true
		}
		if !(r.marked && startsWithSPS(first)) {
			r.damaged[first.Timestamp] = true
		}
		r.pending, r.broken = nil, true
		r.askKey(now)
	}
	r.dropped = false
	r.lastSeq, r.seqValid, r.marked = last.SequenceNumber, true, last.Marker
	if len(r.pending) > 0 && r.pending[0].Timestamp != first.Timestamp {
		r.flush(now) // a sender that marks no end: the next frame ends it
	}
	r.pending = append(r.pending, pkts...)
	if last.Marker {
		r.flush(now)
	}
	for ts := range r.damaged { // what is older than this sample is behind us
		if int32(first.Timestamp-ts) > 0 {
			delete(r.damaged, ts)
		}
	}
}

// startsWithSPS: p's payload begins with an SPS, alone or first in an aggregation packet (STAP-A).
func startsWithSPS(p *rtp.Packet) bool {
	b := p.Payload
	if len(b) > 0 && b[0]&0x1f == 24 && len(b) > 3 { // STAP-A: a 2-byte size, then the first NAL unit
		b = b[3:]
	}
	return len(b) > 0 && b[0]&0x1f == 7
}

// flush hands on the access unit put together so far.
func (r *avatarVideoRelay) flush(now time.Time) {
	pkts := r.pending
	r.pending = nil
	if len(pkts) == 0 {
		return
	}
	first := pkts[0]
	at, known := r.arrived[first.Timestamp]
	if !known {
		at = now
	}
	delete(r.arrived, first.Timestamp)
	if r.damaged[first.Timestamp] {
		r.broken = true
		r.askKey(now)
		return
	}
	raw, derr := depacketizeH264(pkts)
	pts, perr := r.pts(first, at)
	au, key, ok := r.params.accessUnit(raw)
	if derr == nil && perr == nil && !ok && !key {
		return // nothing to decode (parameter sets only, kept for the next keyframe): no picture is missing
	}
	bad := derr != nil || perr != nil || !ok
	if bad {
		r.broken = true
	}
	if r.broken && (bad || !key) {
		r.askKey(now)
		return
	}
	r.broken = false
	r.emit(au, key, r.mono.next(pts))
}

// askKey asks for a keyframe, at most every avatarKeyEvery.
func (r *avatarVideoRelay) askKey(now time.Time) {
	if !r.lastKey.IsZero() && now.Sub(r.lastKey) < avatarKeyEvery {
		return
	}
	r.lastKey = now
	r.keyframe()
}

// depacketizeH264 is one access unit's RTP packets as Annex-B.
func depacketizeH264(pkts []*rtp.Packet) ([]byte, error) {
	var d codecs.H264Packet
	var out []byte
	for _, p := range pkts {
		b, err := d.Unmarshal(p.Payload)
		if err != nil {
			return nil, err
		}
		out = append(out, b...)
	}
	return out, nil
}

func (l *lkLink) publisher() dataPublisher {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pub
}

func (l *lkLink) openStream(rate int) (avatarStream, error) {
	s := &lkStream{pub: l.publisher(), id: randomHex(16), dest: []string{l.avatar}}
	return s, s.open(rate)
}

// rpcCaller makes an RPC to a participant and waits for its answer: the SDK's LocalParticipant (tests put their own).
type rpcCaller interface {
	PerformRpc(params lksdk.PerformRpcParams) (*string, error)
}

func (l *lkLink) caller() rpcCaller {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rpc
}

// clearBuffer sends the RPC lk.clear_buffer to the avatar with the SDK's PerformRpc, the one way to see its answer (the
// SDK takes the answers to its own requests only), on a goroutine of its own: PerformRpc waits for the answer, up to
// its own limit (its documentation says at least 8 s), and the session's sender does not wait with it. The stage waits
// at most avatarClearAckMost and sends nothing to the avatar meanwhile, so nothing overtakes the request; what went
// before it (the cut replies' streams) was sent already. The avatar answers once it has cleared what it had, playing
// or not, on the same channel as its lk.playback_started and lk.playback_finished: every word it said before the clear
// comes before the answer.
func (l *lkLink) clearBuffer(answered func(bool)) error {
	rpc := l.caller()
	if rpc == nil {
		return errors.New("not in the room")
	}
	wait := avatarClearAckMost
	go func() {
		_, err := rpc.PerformRpc(lksdk.PerformRpcParams{DestinationIdentity: l.avatar, Method: lkClearBuffer, ResponseTimeout: &wait})
		answered(err == nil)
	}()
	return nil
}

func (l *lkLink) stopWarmup() {
	if l.done != nil {
		l.stopOnce.Do(func() { close(l.done) })
	}
}

func (l *lkLink) warmupFinished() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.warmupDone
}

// startWarmup opens the hub-to-SFU reliable data channel's SCTP congestion window in the background so reply 1's
// lk.audio_stream does not crawl through slow start (pion/sctp starts cwnd at 4380 B). The first PublishDataPacket
// also connects the SDK's publisher PeerConnection, so this runs on its own goroutine and never delays the dial.
func (l *lkLink) startWarmup() {
	pub := l.publisher()
	if pub == nil {
		return
	}
	select {
	case <-l.done:
		return
	default:
	}
	finished := make(chan struct{})
	l.mu.Lock()
	l.warmupDone = finished
	l.mu.Unlock()
	go func() {
		defer close(finished)
		l.warmup(pub)
	}()
}

func (l *lkLink) warmup(pub dataPublisher) {
	dest := []string{l.avatar}
	buf := make([]byte, min(avatarWarmupChunk, avatarWarmupBytes))
	for left := avatarWarmupBytes; left > 0; {
		select {
		case <-l.done:
			return
		default:
		}
		n := min(left, len(buf))
		if err := pub.PublishDataPacket(
			&lksdk.UserDataPacket{Payload: buf[:n], Topic: avatarWarmupTopic},
			lksdk.WithDataPublishReliable(true),
			lksdk.WithDataPublishDestination(dest),
		); err != nil {
			// Best effort: the room may have closed or disconnected; never log loudly for it.
			return
		}
		left -= n
	}
}

func (l *lkLink) requestKeyframe() {
	l.mu.Lock()
	ssrc, r := l.videoSSRC, l.r
	l.mu.Unlock()
	if ssrc == 0 || r == nil {
		return
	}
	r.requestKeyframe(l.avatar, ssrc)
}

// close ends the session: the dialect's end (in parallel, with its own shorter limit), the avatar removed and the
// room deleted (each with its own limit, so a hung avatar service never keeps the room alive), the extension out of
// it.
func (l *lkLink) close() {
	l.once.Do(func() {
		l.stopWarmup()
		ended := make(chan struct{})
		go func() {
			defer close(ended)
			ctx, cancel := context.WithTimeout(context.Background(), avatarEndMost)
			defer cancel()
			l.dialect.end(ctx, l.session)
		}()
		ctx, cancel := context.WithTimeout(context.Background(), avatarCloseMost)
		_, _ = l.rooms.RemoveParticipant(ctx, &livekit.RoomParticipantIdentity{Room: l.room, Identity: l.avatar})
		cancel()
		ctx, cancel = context.WithTimeout(context.Background(), avatarCloseMost)
		_, _ = l.rooms.DeleteRoom(ctx, &livekit.DeleteRoomRequest{Room: l.room})
		cancel()
		l.mu.Lock()
		r := l.r
		l.mu.Unlock()
		if r != nil {
			r.disconnect()
		}
		if l.sync != nil {
			l.sync.End()
		}
		<-ended
	})
}

// dataPublisher sends a data packet into the room: the SDK's LocalParticipant (tests put a data channel of their own
// in its place).
type dataPublisher interface {
	PublishDataPacket(pck lksdk.DataPacket, opts ...lksdk.DataPublishOption) error
}

// lkPacket is a data packet of the LiveKit protocol as the SDK's PublishDataPacket takes it.
type lkPacket struct{ p *livekit.DataPacket }

func (p lkPacket) ToProto() *livekit.DataPacket { return p.p }

// lkStream is one reply's lk.audio_stream: the header, the chunks (at most the SDK's chunk size each) and the trailer,
// each a reliable packet to the avatar only, sent without waiting (F1 above).
type lkStream struct {
	pub  dataPublisher
	id   string
	dest []string
	next uint64
}

func (s *lkStream) send(p *livekit.DataPacket) error {
	return s.pub.PublishDataPacket(lkPacket{p}, lksdk.WithDataPublishReliable(true), lksdk.WithDataPublishDestination(s.dest))
}

func (s *lkStream) open(rate int) error {
	return s.send(&livekit.DataPacket{Value: &livekit.DataPacket_StreamHeader{StreamHeader: &livekit.DataStream_Header{
		StreamId: s.id, Timestamp: time.Now().UnixMilli(), Topic: lkAudioTopic, MimeType: lkStreamMime,
		Attributes:    map[string]string{"sample_rate": strconv.Itoa(rate), "num_channels": "1"},
		ContentHeader: &livekit.DataStream_Header_ByteHeader{ByteHeader: &livekit.DataStream_ByteHeader{}},
	}}})
}

func (s *lkStream) write(pcm []byte) error {
	for len(pcm) > 0 {
		n := min(len(pcm), lksdk.STREAM_CHUNK_SIZE)
		err := s.send(&livekit.DataPacket{Value: &livekit.DataPacket_StreamChunk{StreamChunk: &livekit.DataStream_Chunk{
			StreamId: s.id, ChunkIndex: s.next, Content: pcm[:n]}}})
		if err != nil {
			return err
		}
		s.next++
		pcm = pcm[n:]
	}
	return nil
}

func (s *lkStream) close() error {
	return s.send(&livekit.DataPacket{Value: &livekit.DataPacket_StreamTrailer{StreamTrailer: &livekit.DataStream_Trailer{StreamId: s.id}}})
}
