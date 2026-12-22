package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	lk "github.com/livekit/server-sdk-go/v2"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/thesyncim/gopus"
	"golang.org/x/time/rate"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/codec"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/listen"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

const samples = 960 // 40 ms at 24 kHz; two Opus samples per video access unit

type launchRequest struct {
	Room       string `json:"room_name"`
	URL, Token string
	Agent      string `json:"agent_identity"`
	ID         string `json:"avatar_id"`
	Variant    string
	Video      Doc
}
type command struct {
	Name, Direction, Variant string
	Intensity                float64
	Duration                 int `json:"duration_ms"`
	Offset                   int `json:"offset_ms"`
	Transition               int `json:"transition_ms"`
	anchor                   int
}

func parseCommand(payload []byte, variant bool) (command, error) {
	c := command{Intensity: .6, Duration: -1, Transition: 400}
	if json.Unmarshal(payload, &c) != nil || variant && c.Variant == "" || !variant && c.Name == "" {
		return c, errors.New("bad_request")
	}
	if !variant {
		c.Variant = ""
	} else {
		c.Name = ""
	}
	c.Intensity = min(1., max(0., c.Intensity))
	c.Offset = min(30000, max(0, c.Offset))
	c.Transition = min(2000, max(0, c.Transition))
	c.Duration = min(10000, max(-1, c.Duration))
	if c.Duration > 0 && c.Duration < 300 {
		c.Duration = 300
	}
	if c.Name == "blink" {
		c.Duration = -1
	}
	if c.Direction != "left" && c.Direction != "right" {
		c.Direction = ""
	}
	return c, nil
}

type segment struct {
	pcm      []int16
	end      bool
	changed  time.Time
	closedAt time.Time
	controls []command
}
type change struct {
	view    *view
	variant int
}
type session struct {
	ctx       context.Context
	cancel    context.CancelFunc
	request   launchRequest
	metrics   callStats
	agent     atomic.Pointer[string]
	current   atomic.Pointer[view]
	initial   int
	marker    bool
	lib       *codec.Library
	onVariant func(*view, int)
	stats     *counters
	started   time.Time
	swaps     chan change
	limiter   *rate.Limiter
	// the CPU estimate when it was over the budget at launch
	overBudget float64
	listenMu   sync.Mutex // orders listen.v1 motions: their cooldowns and queueing
	listener   listen.Filter
	mu         sync.Mutex // guards the receive timeline; only the media loop owns the animator
	queue      []*segment
	clear      bool
	pending    []command
}

func (s *session) sender() string {
	if id := s.agent.Load(); id != nil {
		return *id
	}
	return ""
}
func (s *session) receive(reader *lk.ByteStreamReader, from string) {
	if from == "" || from != s.sender() {
		return
	}
	attrs := reader.Info.Attributes
	hz, _ := strconv.Atoi(attrs["sample_rate"])
	ch, _ := strconv.Atoi(attrs["num_channels"])
	if hz < 8000 || hz > 96000 || ch < 1 || ch > 2 {
		return
	}
	seg := &segment{changed: time.Now()}
	s.mu.Lock()
	if len(s.queue) >= 16 {
		s.mu.Unlock()
		s.cancel()
		return
	}
	s.queue = append(s.queue, seg)
	s.mu.Unlock()
	defer func() { s.mu.Lock(); seg.end = true; seg.closedAt = time.Now(); s.mu.Unlock() }()
	// Keep partial samples across SDK chunks. The rational accumulator avoids
	// drift when a stream uses a different rate (including 44.1 kHz).
	var buf [4096]byte
	left, phase := 0, 0
	var prev int
	first := true
	for s.ctx.Err() == nil {
		n, err := reader.Read(buf[left:])
		n += left
		stride := 2 * ch
		s.mu.Lock()
		if seg.end {
			s.mu.Unlock()
			return
		}
		seg.changed = time.Now()
		i := 0
		for ; i+stride <= n; i += stride {
			v := int(int16(binary.LittleEndian.Uint16(buf[i:])))
			if ch == 2 {
				v = (v + int(int16(binary.LittleEndian.Uint16(buf[i+2:])))) / 2
			}
			if first {
				prev = v
				first = false
			}
			phase += 24000
			for phase >= hz {
				phase -= hz
				seg.pcm = append(seg.pcm, int16(v+(prev-v)*phase/24000))
			}
			prev = v
		}
		tooLong := len(seg.pcm) > 24000*300
		s.mu.Unlock()
		if tooLong {
			s.cancel()
			return
		}
		if err != nil {
			return
		}
		left = copy(buf[:], buf[i:n])
	}
}
func (s *session) interrupt(d lk.RpcInvocationData) (string, error) {
	if d.CallerIdentity == "" || d.CallerIdentity != s.sender() {
		return "", errors.New("not_allowed")
	}
	s.mu.Lock()
	for _, q := range s.queue {
		q.end = true
	}
	s.queue = nil
	s.pending = nil
	s.clear = true
	s.metrics.clears.Add(1)
	s.mu.Unlock()
	return "", nil
}

// push queues commands for the media loop: anchored ones at the end of the
// reply audio received so far, the others for the next frame. It reports
// false, queueing none, when they do not fit.
func (s *session) push(anchor bool, cs ...command) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	dst := &s.pending
	if anchor && len(s.queue) > 0 {
		q := s.queue[len(s.queue)-1]
		for i := range cs {
			cs[i].anchor = len(q.pcm) / samples
		}
		dst = &q.controls
	}
	if len(*dst)+len(cs) > 128 {
		return false
	}
	*dst = append(*dst, cs...)
	return true
}
func (s *session) control(c command, anchor bool) Doc {
	v := s.current.Load()
	i := v.pack.VariantIndex(c.Variant)
	if c.Variant != "" && i < 0 {
		return Doc{"ok": false, "error": "unknown_variant"}
	}
	if c.Variant == "" && c.Name != "neutral" && !slices.Contains(v.expressions, c.Name) {
		return Doc{"ok": false, "error": "unknown_expression"}
	}
	if !s.push(anchor, c) {
		return Doc{"ok": false, "error": "busy"}
	}
	if !anchor {
		s.metrics.api.Add(1)
	} else if c.Variant != "" {
		s.metrics.variants.Add(1)
	} else {
		s.metrics.expressions.Add(1)
	}
	if c.Variant != "" {
		s.onVariant(v, i)
		return Doc{"ok": true, "variant": c.Variant, "poster": v.poster(i).etag}
	}
	return Doc{"ok": true}
}
func (s *session) rpc(variant bool) lk.RpcHandlerFunc {
	return func(d lk.RpcInvocationData) (string, error) {
		if d.CallerIdentity == "" || d.CallerIdentity != s.sender() {
			return `{"ok":false,"error":"not_allowed"}`, nil
		}
		if !s.limiter.Allow() {
			return `{"ok":false,"error":"busy"}`, nil
		}
		c, err := parseCommand([]byte(d.Payload), variant)
		if err != nil {
			return `{"ok":false,"error":"bad_request"}`, nil
		}
		b, _ := json.Marshal(s.control(c, true))
		return string(b), nil
	}
}

// motion answers persona.avatar.motion (avatar controls listen.v1): a
// nonverbal reaction while the user speaks, after the same caller check and
// rate limit as the other controls.
func (s *session) motion(d lk.RpcInvocationData) (string, error) {
	if d.CallerIdentity == "" || d.CallerIdentity != s.sender() {
		return `{"ok":false,"error":"not_allowed"}`, nil
	}
	if !s.limiter.Allow() {
		return `{"ok":false,"error":"busy"}`, nil
	}
	b, _ := json.Marshal(s.react([]byte(d.Payload), time.Now()))
	return string(b), nil
}

// react corrects, filters and compiles a motion at now and queues what is
// shown for the next frame. A motion belongs to no reply, so it is not
// anchored to the reply audio.
func (s *session) react(payload []byte, now time.Time) Doc {
	m, err := listen.Parse(payload)
	if err != nil {
		return Doc{"ok": false, "error": err.Error()}
	}
	v := s.current.Load()
	s.listenMu.Lock()
	defer s.listenMu.Unlock()
	d := s.listener.Decide(m, now, v.listen, v.expressions)
	if !d.Shown {
		s.metrics.motions.filtered(d.Reason)
		return Doc{"ok": true, "shown": false, "reason": d.Reason}
	}
	cs := make([]command, len(d.Steps))
	for i, st := range d.Steps {
		cs[i] = command{Name: st.Expression, Direction: st.Direction, Intensity: st.Intensity, Duration: st.DurationMS, Offset: st.OffsetMS}
	}
	if !s.push(false, cs...) {
		return Doc{"ok": false, "error": "busy"}
	}
	s.listener.Commit(m, now)
	s.metrics.motions.shown.Add(1)
	return Doc{"ok": true, "shown": true, "channel": m.Channel, "action": m.Action}
}
func (s *session) run() error {
	quiet := logger.GetDiscardLogger()
	if s.request.Agent != "" {
		s.agent.Store(&s.request.Agent)
	}
	// The generic dialect normally names the sender. When omitted, bind to
	// the grant, or the first agent participant, never an arbitrary peer.
	candidates := make(chan string, 1)
	observe := func(p *lk.RemoteParticipant) {
		if p.Kind() == lk.ParticipantAgent {
			select {
			case candidates <- p.Identity():
			default:
			}
		}
	}
	room := lk.NewRoom(&lk.RoomCallback{OnDisconnected: s.cancel, OnParticipantConnected: observe, OnParticipantDisconnected: func(p *lk.RemoteParticipant) {
		if p.Identity() == s.sender() {
			s.cancel()
		}
	}})
	defer room.Disconnect()
	if err := room.RegisterByteStreamHandler("lk.audio_stream", s.receive); err != nil {
		return err
	}
	for name, fn := range map[string]lk.RpcHandlerFunc{"lk.clear_buffer": s.interrupt, "persona.avatar.expression": s.rpc(false), "persona.avatar.variant": s.rpc(true), "persona.avatar.motion": s.motion} {
		if err := room.RegisterRpcMethod(name, fn); err != nil {
			return err
		}
	}
	join, cancel := context.WithTimeout(s.ctx, 15*time.Second)
	defer cancel()
	if err := room.JoinWithContextAndToken(join, s.request.URL, s.request.Token, lk.WithAutoSubscribe(false), lk.WithLogger(quiet)); err != nil {
		return err
	}
	grant := room.LocalParticipant.Attributes()["lk.publish_on_behalf"]
	if s.sender() == "" {
		if grant == "" {
			for _, p := range room.GetRemoteParticipants() {
				observe(p)
			}
			select {
			case grant = <-candidates:
			case <-join.Done():
				return join.Err()
			}
		}
		s.agent.Store(&grant)
	}
	if grant != s.sender() {
		return errors.New("invalid publish-on-behalf identity")
	}
	var pli atomic.Bool
	publish := func(c webrtc.RTPCodecCapability, opts *lk.TrackPublicationOptions) (*lk.LocalTrack, error) {
		t, err := lk.NewLocalTrack(c, lk.WithRTCPHandler(func(p rtcp.Packet) {
			switch p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				pli.Store(true)
			}
		}))
		if err != nil {
			return nil, err
		}
		_, err = room.LocalParticipant.PublishTrack(t, opts)
		return t, err
	}
	p := s.current.Load().pack
	audio, err := publish(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		&lk.TrackPublicationOptions{Source: livekit.TrackSource_MICROPHONE, Name: "avatar_audio", DisableDTX: true, Stream: "avatar"},
	)
	if err != nil {
		return err
	}
	video, err := publish(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"},
		&lk.TrackPublicationOptions{Source: livekit.TrackSource_CAMERA, VideoWidth: p.W, VideoHeight: p.H, Name: "avatar_video", Stream: "avatar"},
	)
	if err != nil {
		return err
	}
	video.OnBind(func() { pli.Store(true) })
	enc, err := s.lib.New(p.W, p.H, 25)
	if err != nil {
		return err
	}
	defer enc.Close()
	op, err := gopus.NewEncoder(gopus.EncoderConfig{SampleRate: 24000, Channels: 1, Application: gopus.ApplicationRestrictedCelt})
	if err != nil {
		return err
	}
	if err = op.SetComplexity(1); err != nil {
		return err
	}
	if err = op.SetBitrate(40000); err != nil {
		return err
	}
	notify := func(method, payload string) {
		go func() {
			_, _ = room.LocalParticipant.PerformRpc(lk.PerformRpcParams{DestinationIdentity: s.sender(), Method: method, Payload: payload})
		}()
	}
	// Keep the per-frame buffers and the native encoder on one OS thread.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	player := newPlayer(s, notify)
	var buf [1500]byte
	// Absolute deadlines keep both RTP clocks advancing at the same rate,
	// even when a keyframe takes more than one audio slot to produce.
	epoch := time.Now()
	timer := time.NewTimer(20 * time.Millisecond)
	defer timer.Stop()
	for tick := 0; ; tick++ {
		select {
		case <-s.ctx.Done():
			return nil
		case <-timer.C:
		}
		if tick%2 == 0 {
			player.frame()
		}
		k := tick % 2 * 480
		n, err := op.EncodeInt16(player.pcm[k:k+480], buf[:])
		if err != nil {
			return err
		}
		if err = audio.WriteSample(media.Sample{Data: buf[:n], Duration: 20 * time.Millisecond}, nil); err != nil {
			return err
		}
		if tick%2 == 0 {
			if pli.Swap(false) {
				if err = enc.ForceKeyFrame(); err != nil {
					return err
				}
			}
			raw, err := enc.Encode(player.yuv)
			if err != nil {
				return err
			}
			if err = video.WriteSample(media.Sample{Data: raw, Duration: 40 * time.Millisecond}, nil); err != nil {
				return err
			}
		}
		next := epoch.Add(time.Duration(tick+2) * 20 * time.Millisecond)
		if time.Since(next) > time.Second {
			return errors.New("media loop overloaded")
		}
		timer.Reset(time.Until(next))
	}
}

type player struct {
	s                         *session
	notify                    func(string, string)
	va                        *rig.VisemeAnalyzer
	anim                      *rig.Animator
	renderer                  *rig.Renderer
	pcm                       [samples]int16
	yuv, previous             []byte
	fade, turn, index, played int
	active                    bool
}

func newPlayer(s *session, notify func(string, string)) *player {
	p := s.current.Load().pack
	return &player{
		s:        s,
		notify:   notify,
		va:       rig.NewVisemeAnalyzer(24000, 25, 20),
		anim:     rig.NewAnimator(p, 25, time.Now().UnixNano(), s.initial),
		renderer: rig.NewRenderer(p),
		yuv:      make([]byte, p.W*p.H*3/2),
	}
}
func (p *player) finish(cut bool) {
	if p.active {
		p.notify("lk.playback_finished", fmt.Sprintf(`{"playback_position":%.5f,"interrupted":%v}`, float64(p.played)/24000, cut))
		p.active = false
		p.anim.ReplyEnded()
	}
	p.index, p.played = 0, 0
}
func (p *player) frame() {
	s := p.s
	select {
	case ch := <-s.swaps:
		s.metrics.swaps++
		p.previous = slices.Clone(p.yuv)
		p.fade = 8
		s.current.Store(ch.view)
		p.anim = rig.NewAnimator(ch.view.pack, 25, time.Now().UnixNano(), ch.variant)
		if p.active {
			p.anim.ReplyStarted()
		}
		p.renderer = rig.NewRenderer(ch.view.pack)
	default:
	}
	s.mu.Lock()
	cut := s.clear
	s.clear = false
	idx := p.index
	if cut {
		idx = 0
	}
	cmds := s.pending
	s.pending = nil
	var data []int16
	var final, ended, draining bool
	if len(s.queue) > 0 {
		q := s.queue[0]
		if time.Since(q.changed) > 10*time.Second {
			q.end = true
		}
		final = q.end
		off := idx * samples
		if final && len(q.pcm) <= off {
			// The sender closes the data stream before sending clear_buffer.
			// A paced tail may already be drained when its trailer arrives. Allow
			// the interrupt RPC to win without adding delay to speech onset or
			// to a reply whose trailer arrived while audio was still queued.
			draining = p.active && len(s.queue) == 1 && time.Since(q.closedAt) < 100*time.Millisecond
			if !draining {
				ended = true
				s.queue = s.queue[1:]
				cmds = append(cmds, q.controls...)
			}
		} else if final || len(q.pcm) >= off+samples {
			// Do not wait for an extra packet to satisfy lookahead. Analyze uses
			// all available future samples and pads a short tail with silence.
			data = q.pcm
			for len(q.controls) > 0 && q.controls[0].anchor <= idx {
				cmds = append(cmds, q.controls[0])
				q.controls = q.controls[1:]
			}
		}
	}
	s.mu.Unlock()
	if cut {
		p.anim.DropAfter(p.anim.Frame)
		p.finish(true)
	}
	if ended {
		p.finish(false)
	}
	pack := s.current.Load().pack
	for _, c := range cmds {
		start := p.anim.Frame + int(math.RoundToEven(float64(c.Offset)/40))
		if c.Variant != "" {
			if i := pack.VariantIndex(c.Variant); i >= 0 {
				p.anim.SwitchVariant(i, start, int(math.RoundToEven(float64(c.Transition)/40)))
			}
		} else {
			p.anim.Expression(c.Name, c.Intensity, c.Duration, start, c.Direction)
		}
	}
	begin := time.Now()
	mouth, level := "X", 0.
	clear(p.pcm[:])
	speaking := 0
	if data != nil {
		if !p.active {
			p.active = true
			p.turn++
			s.metrics.replies++
			p.va.ResetReply()
			p.anim.ReplyStarted()
			p.notify("lk.playback_started", "")
		}
		speaking = 1
		p.played += copy(p.pcm[:], data[p.index*samples:])
		f := p.va.Analyze(data, p.index, final)
		mouth, level = f.Shape, f.Level
	}
	now := time.Now()
	s.stats.analysis.Add(int64(now.Sub(begin)))
	st := p.anim.Step(mouth, level)
	img := p.renderer.Render(st)
	i420(p.yuv, img.Pix, pack.W, pack.H)
	if p.fade > 0 {
		for i, c := range p.yuv {
			p.yuv[i] = byte((int(c)*(8-p.fade) + int(p.previous[i])*p.fade + 4) / 8)
		}
		p.fade--
		if p.fade == 0 {
			p.previous = nil
		}
	}
	if s.marker {
		mark(p.yuv, pack.W, pack.H, speaking, p.turn, p.index, st.Mouth, p.anim.TopExpression)
	}
	if speaking != 0 {
		p.index++
	}
	if p.active && data == nil && !draining {
		s.metrics.underruns++
	}
	s.metrics.frame(now, speaking != 0)
	s.stats.frames.Add(1)
	s.stats.render.Add(int64(time.Since(now)))
}

// BT.601 limited range. Chroma is averaged over each 2x2 luma block.
func i420(dst, src []byte, w, h int) {
	n := w * h
	half := w / 2
	// Adjacent flat blocks share luma and chroma. Reuse the conversion
	// only when all four RGBA pixels are bit-for-bit equal.
	var last uint64
	var luma, cb, cr byte
	valid := false
	for y := 0; y+1 < h; y += 2 {
		s0, s1 := src[y*w*4:][:w*4], src[(y+1)*w*4:][:w*4]
		y0, y1 := dst[y*w:][:w], dst[(y+1)*w:][:w]
		u, v := dst[n+y/2*half:][:half], dst[n+n/4+y/2*half:][:half]
		for x := 0; x+1 < w; x += 2 {
			top := binary.LittleEndian.Uint64(s0[x*4:])
			bottom := binary.LittleEndian.Uint64(s1[x*4:])
			if top == bottom && uint32(top) == uint32(top>>32) {
				if !valid || top != last {
					r, g, b := int(byte(top)), int(byte(top>>8)), int(byte(top>>16))
					luma = byte(16 + ((66*r + 129*g + 25*b + 128) >> 8))
					cb = byte(128 + ((-38*r - 74*g + 112*b + 128) >> 8))
					cr = byte(128 + ((112*r - 94*g - 18*b + 128) >> 8))
					last = top
					valid = true
				}
				y0[x], y0[x+1], y1[x], y1[x+1] = luma, luma, luma, luma
				u[x/2], v[x/2] = cb, cr
				continue
			}
			r0, g0, b0 := int(byte(top)), int(byte(top>>8)), int(byte(top>>16))
			r1, g1, b1 := int(byte(top>>32)), int(byte(top>>40)), int(byte(top>>48))
			r2, g2, b2 := int(byte(bottom)), int(byte(bottom>>8)), int(byte(bottom>>16))
			r3, g3, b3 := int(byte(bottom>>32)), int(byte(bottom>>40)), int(byte(bottom>>48))
			y0[x] = byte(16 + ((66*r0 + 129*g0 + 25*b0 + 128) >> 8))
			y0[x+1] = byte(16 + ((66*r1 + 129*g1 + 25*b1 + 128) >> 8))
			y1[x] = byte(16 + ((66*r2 + 129*g2 + 25*b2 + 128) >> 8))
			y1[x+1] = byte(16 + ((66*r3 + 129*g3 + 25*b3 + 128) >> 8))
			r, g, b := r0+r1+r2+r3, g0+g1+g2+g3, b0+b1+b2+b3
			u[x/2] = byte(128 + ((-38*r - 74*g + 112*b + 512) >> 10))
			v[x/2] = byte(128 + ((112*r - 94*g - 18*b + 512) >> 10))
		}
	}
}
func mark(p []byte, w, h, sp, turn, i int, mouth, expr string) {
	m := slices.Index([]string{"X", "A", "I", "U", "E", "O", "smile"}, mouth)
	if m < 0 {
		m = 7
	}
	e := max(0, slices.Index([]string{"", "smile", "surprised", "thinking", "blink", "nod", "tilt", "eyes_wide"}, expr))
	turn &= 255
	i &= 4095
	bits := uint32(1<<31 | sp<<29 | turn<<21 | i<<9 | m<<6 | e<<3 | (sp+turn+i+m+e)%8)
	for x := 0; x < w/32*32; x++ {
		c := byte(16 + 219*((bits>>(31-x/(w/32)))&1))
		for y := h - 16; y < h; y++ {
			p[y*w+x] = c
		}
	}
}
