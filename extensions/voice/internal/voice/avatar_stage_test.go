package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The avatar stage with an in-memory avatar in place of the LiveKit session (avatarLink): what a call sends it and
// what it relays to the app, against docs/assistant/voice.md "Avatar".

// fakeAvatar dials fake sessions; its next dial can fail or wait.
type fakeAvatar struct {
	mu       sync.Mutex
	fail     error
	block    chan struct{}
	dials    int
	sessions chan *fakeAvatarSession
	pl       *Plugin // whose calls dial it (attach)
}

func newFakeAvatar() *fakeAvatar { return &fakeAvatar{sessions: make(chan *fakeAvatarSession, 8)} }

// attach has pl's calls dial their avatar sessions here.
func (f *fakeAvatar) attach(pl *Plugin) {
	f.pl = pl
	pl.avatarDial = f.dial
}

func (f *fakeAvatar) dial(ctx context.Context, ep AvatarEndpoint, rate int, ev avatarEvents, _ func(string, ...any)) (avatarLink, error) {
	f.mu.Lock()
	f.dials++
	fail, block := f.fail, f.block
	f.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if fail != nil {
		return nil, fail
	}
	s := &fakeAvatarSession{ev: ev, rate: rate, ep: ep, ops: make(chan fakeOp, 8192)}
	f.sessions <- s
	return s, nil
}

func (f *fakeAvatar) dialCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials
}

// session waits for the next session the call dials, and for the call to take it: the dial returns before the call
// takes its session (avatarJoined), and what the session says before that is not the call's yet (avatarCurrent): a
// test's one keyframe sent then would be dropped, and the avatar never come up.
func (f *fakeAvatar) session(t *testing.T) *fakeAvatarSession {
	t.Helper()
	select {
	case s := <-f.sessions:
		f.joined(t)
		return s
	case <-time.After(10 * time.Second):
		t.Fatal("no avatar session was dialed")
		return nil
	}
}

// joined waits until no call of the fake's plugin is dialing: the session it dialed is taken, or was stopped meanwhile.
func (f *fakeAvatar) joined(t *testing.T) {
	t.Helper()
	if f.pl == nil {
		t.Fatal("the fake avatar is not attached to a plugin")
	}
	waitForWithin(t, 10*time.Second, "the call took the avatar session it dialed", func() bool {
		dialing := false
		f.pl.open.Range(func(k, _ any) bool {
			c := k.(*conversation)
			c.mu.Lock()
			dialing = dialing || (c.av != nil && c.av.dialing)
			c.mu.Unlock()
			return true
		})
		return !dialing
	})
}

// fakeOp is one thing the call did to its session.
type fakeOp struct {
	kind   string // open, write, end, clear, key, close
	stream int
	rate   int
	pcm    []byte
	at     time.Time
}

type fakeAvatarSession struct {
	ev      avatarEvents
	rate    int
	ep      AvatarEndpoint
	ops     chan fakeOp
	mu      sync.Mutex
	streams int
	// held: the avatar answers lk.clear_buffer only when the test says (answer); else at once, as it clears.
	held    bool
	answers []func(bool)
}

type fakeAvatarStream struct {
	s *fakeAvatarSession
	n int
}

func (s *fakeAvatarSession) openStream(rate int) (avatarStream, error) {
	s.mu.Lock()
	s.streams++
	n := s.streams
	s.mu.Unlock()
	s.ops <- fakeOp{kind: "open", stream: n, rate: rate, at: time.Now()}
	return &fakeAvatarStream{s: s, n: n}, nil
}

func (st *fakeAvatarStream) write(pcm []byte) error {
	st.s.ops <- fakeOp{kind: "write", stream: st.n, pcm: bytes.Clone(pcm), at: time.Now()}
	return nil
}

func (st *fakeAvatarStream) close() error {
	st.s.ops <- fakeOp{kind: "end", stream: st.n, at: time.Now()}
	return nil
}

func (s *fakeAvatarSession) clearBuffer(answered func(bool)) error {
	s.mu.Lock()
	held := s.held
	if held {
		s.answers = append(s.answers, answered)
	}
	s.mu.Unlock()
	s.ops <- fakeOp{kind: "clear", at: time.Now()}
	if !held {
		answered(true)
	}
	return nil
}

// hold makes the avatar answer the clears from now on only when the test says (answer).
func (s *fakeAvatarSession) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
}

// answer has the avatar answer the oldest clear it has not answered: ok, or an error.
func (s *fakeAvatarSession) answer(t *testing.T, ok bool) {
	t.Helper()
	s.mu.Lock()
	if len(s.answers) == 0 {
		s.mu.Unlock()
		t.Fatal("no clear to answer")
	}
	f := s.answers[0]
	s.answers = s.answers[1:]
	s.mu.Unlock()
	f(ok)
}

func (s *fakeAvatarSession) requestKeyframe() { s.ops <- fakeOp{kind: "key", at: time.Now()} }

func (s *fakeAvatarSession) close() { s.ops <- fakeOp{kind: "close", at: time.Now()} }

// next reads the session's ops until one of kind, and returns it with the writes passed on the way.
func (s *fakeAvatarSession) next(t *testing.T, kind string) (fakeOp, []byte) {
	t.Helper()
	var written []byte
	deadline := time.After(10 * time.Second)
	for {
		select {
		case op := <-s.ops:
			if op.kind == "write" {
				written = append(written, op.pcm...)
			}
			if op.kind == kind {
				return op, written
			}
		case <-deadline:
			t.Fatalf("the avatar never got %s", kind)
		}
	}
}

// none: nothing of kind comes within d.
func (s *fakeAvatarSession) none(t *testing.T, kind string, d time.Duration) {
	t.Helper()
	deadline := time.After(d)
	for {
		select {
		case op := <-s.ops:
			if op.kind == kind {
				t.Fatalf("the avatar got %s", kind)
			}
		case <-deadline:
			return
		}
	}
}

// The avatar's media as a session reports it.
var (
	testSPS = []byte{0x67, 0x42, 0xe0, 0x1f}
	testPPS = []byte{0x68, 0xce, 0x3c, 0x80}
)

func keyAU() []byte {
	var b []byte
	for _, n := range [][]byte{testSPS, testPPS, {0x65, 0x88}} {
		b = append(append(b, 0, 0, 0, 1), n...)
	}
	return b
}

func deltaAU() []byte { return []byte{0, 0, 0, 1, 0x41, 0x9a} }

// opusPacket is a 20 ms Opus packet (TOC 0x78) that is not silence.
func opusPacket(tag byte) []byte { return append([]byte{0x78}, bytes.Repeat([]byte{tag}, 40)...) }

// avatarCall is a TTS call with the avatar set up: its app, its upstream socket, its plugin and the fake.
type avatarCall struct {
	t    *testing.T
	a    *app
	up   *fakeUpstream
	conn *websocket.Conn
	pl   *Plugin
	fake *fakeAvatar
	tts  *mockTTSServer
	// conns are the upstream sessions after the first (a wake's).
	conns chan *websocket.Conn
}

// avatarStartMore is start's avatar field.
var avatarStartMore = map[string]any{"avatar": map[string]any{"video": []string{"h264"}, "audio": []string{"opus"}}}

func withAvatar(c *Config) {
	c.AvatarURL, c.AvatarRoomURL = "https://avatar.example.com/launch", "wss://rooms.example.com"
	c.AvatarRoomAPIKey, c.AvatarRoomAPISecret = "lk-key", "lk-secret"
}

// newAvatarCall starts a TTS call whose app asks for the avatar (ask) on a plugin that has one (configured). Each TTS
// piece is speech of samples samples at 24 kHz.
func newAvatarCall(t *testing.T, configured, ask bool, samples int, fake *fakeAvatar) *avatarCall {
	t.Helper()
	return newAvatarCallWith(t, configured, ask, samples, fake, nil)
}

// newAvatarCallWith is newAvatarCall with edit applied to the plugin's config after the avatar's settings.
func newAvatarCallWith(t *testing.T, configured, ask bool, samples int, fake *fakeAvatar, edit func(*Config)) *avatarCall {
	t.Helper()
	ttsSrv := newMockTTSServer(t, `{"voices":["af_heart"]}`, func(w http.ResponseWriter, r *http.Request, req ttsSpeechRequest) {
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "24000")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(taggedPCM(samples, 4242))
	})
	conns := make(chan *websocket.Conn, 4)
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{"output_modalities": []string{"text"}}})
			conns <- c
		}
	})
	hub := agentHub(t)
	pl := ttsPlugin(t, up, ttsSrv, hub.server(t), func(c *Config) {
		c.Providers[0].ID = "rt-avatar"
		if configured {
			withAvatar(c)
		}
		if edit != nil {
			edit(c)
		}
	})
	if fake != nil {
		fake.attach(pl)
	}
	more := map[string]any{}
	if ask {
		more = avatarStartMore
	}
	a := dialApp(t, pl, boundStart("a1", more))
	ac := &avatarCall{t: t, a: a, up: up, pl: pl, fake: fake, tts: ttsSrv, conns: conns}
	select {
	case ac.conn = <-conns:
	case <-time.After(10 * time.Second):
		t.Fatal("no upstream session")
	}
	return ac
}

// reply has the upstream say text as reply id (text-only: TTS speaks it).
func (ac *avatarCall) reply(id, text string) {
	ac.up.send(ac.conn, replyLifecycleEvent(id, "response.created"))
	ac.up.send(ac.conn, map[string]any{"type": "response.event", "delegation_id": id, "event": map[string]any{
		"type": "response.output_text.delta", "delta": text}})
	ac.up.send(ac.conn, replyLifecycleEvent(id, "response.completed"))
}

// conv is the plugin's one call.
func (ac *avatarCall) conv() *conversation {
	var c *conversation
	deadline := time.After(5 * time.Second)
	for c == nil {
		ac.pl.open.Range(func(k, _ any) bool { c = k.(*conversation); return false })
		if c == nil {
			select {
			case <-deadline:
				ac.t.Fatal("no call")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	return c
}

// frame waits for the app's next frame that is not a caption.
func (ac *avatarCall) frame() map[string]any {
	ac.t.Helper()
	return ac.a.until(func(f map[string]any) bool { return f["type"] != "transcript" })
}

// binary waits for the app's next binary frame.
func (ac *avatarCall) binary() []byte {
	ac.t.Helper()
	select {
	case b := <-ac.a.audio:
		return b
	case <-time.After(10 * time.Second):
		ac.t.Fatal("no binary frame")
		return nil
	}
}

// noBinary: no binary frame comes within d.
func (ac *avatarCall) noBinary(d time.Duration) {
	ac.t.Helper()
	select {
	case b := <-ac.a.audio:
		ac.t.Fatalf("a binary frame reached the app: % x", b[:min(len(b), 16)])
	case <-time.After(d):
	}
}

// live starts a call whose avatar is live: its session dialed and its first video frame in.
func liveAvatarCall(t *testing.T, samples int) (*avatarCall, *fakeAvatarSession) {
	t.Helper()
	fake := newFakeAvatar()
	ac := newAvatarCall(t, true, true, samples, fake)
	ready := ac.a.until(ofType("ready"))
	feats, _ := ready["features"].([]any)
	av, _ := ready["avatar"].(map[string]any)
	if !slices.Contains(feats, any("avatar")) || av == nil || len(fmt.Sprint(av["token"])) != 32 {
		t.Fatalf("ready did not negotiate the avatar: %v", ready)
	}
	s := fake.session(t)
	if s.rate != 24000 || s.ep.url != "https://avatar.example.com/launch" {
		t.Fatalf("dialed at %d Hz, %+v", s.rate, s.ep)
	}
	s.ev.video(keyAU(), true, 0)
	for {
		f := ac.frame()
		if f["type"] == "avatar" && f["state"] == avatarLive {
			break
		}
	}
	return ac, s
}

// opusOf reads the app's Opus frames: type 0x02, its gen and pts.
func opusOf(t *testing.T, b []byte) (gen uint32, pts uint64, pkt []byte) {
	t.Helper()
	if len(b) < avatarOpusHeader || b[0] != avatarFrameOpus {
		t.Fatalf("not an Opus frame: % x", b[:min(len(b), 16)])
	}
	return binary.BigEndian.Uint32(b[1:5]), binary.BigEndian.Uint64(b[5:13]), b[13:]
}

// A live avatar speaks the replies: their PCM goes only to the avatar, one stream per reply at the call's rate, and
// nothing is counted as played until its audio comes back; the app gets the avatar's Opus with the reply's generation
// and pts, inside paired reply frames that follow the avatar's playback, and nothing between replies.
func TestAvatarSpeaksReplies(t *testing.T) {
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10) // 200 ms of speech per piece
	c := ac.conv()

	ac.reply("r1", "Hello there.")
	open, _ := s.next(t, "open")
	end, pushed := s.next(t, "end")
	if open.rate != 24000 || len(pushed) == 0 || end.stream != open.stream {
		t.Fatalf("stream %d at %d Hz, %d bytes", open.stream, open.rate, len(pushed))
	}
	ac.noBinary(150 * time.Millisecond) // no PCM to the app
	c.mu.Lock()
	played, runAt := c.pace.playEnd, c.ttsRunAt
	c.mu.Unlock()
	if played.After(time.Now()) || !runAt.IsZero() {
		t.Fatal("the PCM pushed to the avatar was counted as played")
	}

	s.ev.started()
	if f := ac.frame(); f["type"] != "reply" || f["state"] != replyStart {
		t.Fatalf("got %v, want reply start", f)
	}
	relayedAt := time.Now()
	for i := range 10 {
		s.ev.audio(opusPacket(byte(i)), time.Duration(i)*20*time.Millisecond+5*time.Second, 20*time.Millisecond)
	}
	for i := range 10 {
		gen, pts, pkt := opusOf(t, ac.binary())
		if gen != 1 || pts != uint64(5000000+i*20000) || !bytes.Equal(pkt, opusPacket(byte(i))) {
			t.Fatalf("frame %d: gen %d pts %d", i, gen, pts)
		}
	}
	c.mu.Lock()
	played, runAt = c.pace.playEnd, c.ttsRunAt
	c.mu.Unlock()
	if played.Sub(relayedAt) < 150*time.Millisecond || runAt.Before(relayedAt) {
		t.Fatalf("relayed audio counted: plays to %v after it came, speech started %v after", played.Sub(relayedAt), runAt.Sub(relayedAt))
	}
	s.ev.finished(200*time.Millisecond, false)
	if f := ac.frame(); f["type"] != "reply" || f["state"] != replyEnd {
		t.Fatalf("got %v, want reply end", f)
	}
	s.ev.audio(opusPacket(1), 6*time.Second, 20*time.Millisecond) // between replies: nothing
	ac.noBinary(100 * time.Millisecond)

	ac.reply("r2", "And more.")
	if op, _ := s.next(t, "open"); op.stream != 2 {
		t.Fatalf("second reply on stream %d", op.stream)
	}
	s.next(t, "end")
	s.ev.audio(opusPacket(9), 6500*time.Millisecond, 20*time.Millisecond) // pushed, not begun at the avatar: idle
	ac.noBinary(100 * time.Millisecond)
	s.ev.started()
	if f := ac.frame(); f["type"] != "reply" || f["state"] != replyStart {
		t.Fatalf("got %v", f)
	}
	s.ev.audio(opusPacket(3), 7*time.Second, 20*time.Millisecond)
	if gen, _, _ := opusOf(t, ac.binary()); gen != 2 {
		t.Fatalf("second reply's gen %d", gen)
	}
	s.ev.finished(200*time.Millisecond, false)
	if f := ac.frame(); f["type"] != "reply" || f["state"] != replyEnd {
		t.Fatalf("got %v", f)
	}
}

// The user talking over the avatar's speech: the app gets clear with the cut generation and its reply's end, the
// avatar gets lk.clear_buffer at once, and nothing of the cut reply reaches the app afterwards (the watermark); video
// frames carry the cut generation until the avatar answers the clear and for the drain after it (the media it had
// queued), then 0; the next reply speaks again.
func TestAvatarBargeInClearsAndWatermarks(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 100*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200) // 4 s of speech
	s.hold()
	videoSock := ac.openVideo(t)
	ac.a.send(map[string]any{"type": "avatar_view", "on": true})
	s.next(t, "key")
	s.ev.video(keyAU(), true, 0)
	if flags, gen := videoHead(t, videoSock); flags != avatarVideoKey || gen != 0 {
		t.Fatalf("first video frame flags %d gen %d", flags, gen)
	}

	ac.reply("r1", "A long answer that goes on.")
	s.next(t, "open")
	s.ev.started()
	ac.frame() // reply start
	for i := range 25 {
		s.ev.audio(opusPacket(byte(i)), time.Duration(i)*20*time.Millisecond, 20*time.Millisecond)
	}
	for range 25 {
		ac.binary()
	}
	s.ev.video(deltaAU(), false, 40*time.Millisecond)
	if _, gen := videoHead(t, videoSock); gen != 1 {
		t.Fatalf("speech video gen %d", gen)
	}

	ac.a.speak(700*time.Millisecond, true) // over the avatar's speech
	f := ac.frame()
	cutAt := time.Now()
	if f["type"] != "clear" || f["gen"] != float64(1) {
		t.Fatalf("got %v, want clear gen 1", f)
	}
	if f := ac.frame(); f["type"] != "reply" || f["state"] != replyEnd {
		t.Fatalf("got %v, want reply end after the clear", f)
	}
	clear, _ := s.next(t, "clear")
	if lag := clear.at.Sub(cutAt); lag > 500*time.Millisecond {
		t.Fatalf("lk.clear_buffer went %v after the clear", lag)
	}

	for i := range 10 { // the cut reply's tail
		s.ev.audio(opusPacket(byte(i)), time.Duration(600+i*20)*time.Millisecond, 20*time.Millisecond)
	}
	ac.noBinary(200 * time.Millisecond)
	s.ev.video(deltaAU(), false, 80*time.Millisecond)
	if _, gen := videoHead(t, videoSock); gen != 1 {
		t.Fatalf("tail video gen %d, want the cut generation", gen)
	}
	s.answer(t, true)
	answeredAt := time.Now()
	s.ev.video(deltaAU(), false, 120*time.Millisecond)
	if _, gen := videoHead(t, videoSock); gen != 1 && time.Since(answeredAt) < avatarDrain {
		t.Fatalf("video gen %d in the answer's drain, want the cut generation", gen)
	}
	<-time.After(time.Until(answeredAt.Add(avatarDrain + 20*time.Millisecond)))
	s.ev.video(deltaAU(), false, 160*time.Millisecond)
	if _, gen := videoHead(t, videoSock); gen != 0 {
		t.Fatalf("video gen %d after the answer's drain, want 0", gen)
	}

	ac.reply("r2", "Next answer.")
	s.next(t, "open")
	s.ev.started()
	for {
		if f := ac.frame(); f["type"] == "reply" && f["state"] == replyStart {
			break
		}
	}
	s.ev.audio(opusPacket(5), 2*time.Second, 20*time.Millisecond)
	if gen, _, _ := opusOf(t, ac.binary()); gen != 2 {
		t.Fatalf("next reply gen %d", gen)
	}
}

// openVideo opens the call's video socket.
func (ac *avatarCall) openVideo(t *testing.T) *websocket.Conn { return openAvatarVideo(t, ac.pl) }

// openAvatarVideo opens the video socket of pl's one call.
func openAvatarVideo(t *testing.T, pl *Plugin) *websocket.Conn {
	t.Helper()
	srv := httptest.NewServer(pl.Handler())
	t.Cleanup(srv.Close)
	var c *conversation
	deadline := time.After(5 * time.Second)
	for c == nil {
		pl.open.Range(func(k, _ any) bool { c = k.(*conversation); return false })
		if c == nil {
			select {
			case <-deadline:
				t.Fatal("no call")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	c.mu.Lock()
	token := c.av.token
	c.mu.Unlock()
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/avatar/ws?call="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

// videoHead reads the video socket's next frame: its flags and gen.
func videoHead(t *testing.T, conn *websocket.Conn) (flags byte, gen uint32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	typ, b, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("no video frame: %v", err)
	}
	if typ != websocket.MessageBinary || len(b) < avatarVideoHeader || b[0] != avatarFrameVideo {
		t.Fatalf("not a video frame: % x", b[:min(len(b), 16)])
	}
	return b[1], binary.BigEndian.Uint32(b[2:6])
}

// The video socket: an unknown call (or a ?token=, the hub's credential, which never names one) is 404 before the
// upgrade; nothing goes before avatar_view on; each run starts at
// a keyframe (a PLI asked, deltas dropped until the IDR, which carries its SPS and PPS); a newer socket replaces the
// older (closed 1000 "replaced") and starts its own run; avatar_view off stops the video.
func TestAvatarVideoSocket(t *testing.T) {
	ac, s := liveAvatarCall(t, 480*10)
	srv := httptest.NewServer(ac.pl.Handler())
	t.Cleanup(srv.Close)
	for _, q := range []string{"call=nope", "token=" + ac.conv().avatarToken(), ""} { // an unknown call, or none named
		resp, err := http.Get(srv.URL + "/avatar/ws?" + q)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || body["code"] != codeAvatarNotFound {
			t.Fatalf("?%s: %d %v", q, resp.StatusCode, body)
		}
	}

	first := ac.openVideo(t)
	s.ev.video(keyAU(), true, 0) // not shown yet: nothing goes
	ac.a.send(map[string]any{"type": "avatar_view", "on": true})
	s.next(t, "key")
	s.ev.video(deltaAU(), false, 40*time.Millisecond) // not a keyframe: dropped
	s.ev.video(keyAU(), true, 80*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, b, err := first.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b[1] != avatarVideoKey || binary.BigEndian.Uint64(b[6:14]) != 80000 || !bytes.HasPrefix(b[14:], append([]byte{0, 0, 0, 1}, testSPS...)) {
		t.Fatalf("the run did not start at the keyframe with its SPS: % x", b[:min(len(b), 24)])
	}
	s.ev.video(deltaAU(), false, 120*time.Millisecond)
	if flags, _ := videoHead(t, first); flags != 0 {
		t.Fatal("a delta was flagged a keyframe")
	}

	second := ac.openVideo(t)
	_, _, err = first.Read(ctx)
	if websocket.CloseStatus(err) != websocket.StatusNormalClosure {
		t.Fatalf("the older socket: %v", err)
	}
	s.next(t, "key")
	s.ev.video(deltaAU(), false, 160*time.Millisecond)
	s.ev.video(keyAU(), true, 200*time.Millisecond)
	if flags, _ := videoHead(t, second); flags != avatarVideoKey {
		t.Fatal("the new socket's run did not start at a keyframe")
	}

	ac.a.send(map[string]any{"type": "avatar_view", "on": false})
	ac.a.send(map[string]any{"type": "text", "text": "sync"}) // the view frame is read before this one's caption
	ac.a.until(finalLine("user", "sync"))
	s.ev.video(keyAU(), true, 240*time.Millisecond)
	rctx, rcancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer rcancel()
	if _, b, err := second.Read(rctx); err == nil {
		t.Fatalf("video after avatar_view off: % x", b[:min(len(b), 16)])
	}
}

// A call goes on with voice whenever the avatar cannot speak: a session that does not start (refused, too slow) or
// shows no video says avatar{off} with why and the replies come as typed PCM; a reply the avatar does not answer in
// time is cleared at the avatar and played as PCM from its start, its reply frames paired, and the next reply goes to
// the avatar again.
func TestAvatarFallsBackToVoice(t *testing.T) {
	offAndVoice := func(t *testing.T, ac *avatarCall, reason string) {
		t.Helper()
		ready := ac.a.until(ofType("ready"))
		if av, _ := ready["avatar"].(map[string]any); av["state"] != avatarOff || av["reason"] != reason {
			for {
				if f := ac.frame(); f["type"] == "avatar" {
					if f["state"] != avatarOff || f["reason"] != reason {
						t.Fatalf("avatar %v, want off %s", f, reason)
					}
					break
				}
			}
		}
		ac.reply("r1", "Plain voice.")
		for {
			if f := ac.frame(); f["type"] == "reply" && f["state"] == replyStart {
				break
			}
		}
		if b := ac.binary(); b[0] != avatarFramePCM || len(b) != 1+960 {
			t.Fatalf("voice frame % x (%d bytes)", b[:min(len(b), 4)], len(b))
		}
	}
	t.Run("create refused", func(t *testing.T) {
		fake := newFakeAvatar()
		fake.fail = &avatarDialError{step: avatarStepCreate, err: avatarHTTPError{status: 503}}
		offAndVoice(t, newAvatarCall(t, true, true, 480*10, fake), avatarCreateFailed)
	})
	t.Run("join refused", func(t *testing.T) {
		fake := newFakeAvatar()
		fake.fail = &avatarDialError{step: avatarStepJoin, err: errors.New("could not connect")}
		offAndVoice(t, newAvatarCall(t, true, true, 480*10, fake), avatarJoinFailed)
	})
	t.Run("create too slow", func(t *testing.T) {
		setVar(t, &avatarCreateMost, 200*time.Millisecond)
		fake := newFakeAvatar()
		fake.block = make(chan struct{})
		offAndVoice(t, newAvatarCall(t, true, true, 480*10, fake), avatarCreateTimeout)
	})
	t.Run("no first video", func(t *testing.T) {
		setVar(t, &avatarFirstVideoMost, 200*time.Millisecond)
		fake := newFakeAvatar()
		ac := newAvatarCall(t, true, true, 480*10, fake)
		s := fake.session(t)
		offAndVoice(t, ac, avatarNoVideo)
		s.next(t, "close")
	})
	t.Run("a reply not answered", func(t *testing.T) {
		setVar(t, &avatarAnswerMost, 200*time.Millisecond)
		setVar(t, &avatarDrain, 50*time.Millisecond)
		ac, s := liveAvatarCall(t, 480*10)
		s.hold()
		ac.reply("r1", "Nobody answers this.")
		s.next(t, "open")
		_, pushed := s.next(t, "end")
		s.next(t, "clear")
		if f := ac.frame(); f["type"] != "reply" || f["state"] != replyStart {
			t.Fatalf("got %v, want reply start", f)
		}
		var played []byte
		for len(played) < len(pushed) {
			b := ac.binary()
			if b[0] != avatarFramePCM {
				t.Fatalf("frame type %#x", b[0])
			}
			played = append(played, b[1:]...)
		}
		if !bytes.Equal(played, pushed) {
			t.Fatalf("played %d bytes as voice, the avatar was sent %d", len(played), len(pushed))
		}
		if f := ac.frame(); f["type"] != "reply" || f["state"] != replyEnd {
			t.Fatalf("got %v, want reply end", f)
		}
		s.ev.started() // the avatar wakes up late, before the clear's answer: its audio of the cleared reply is not relayed
		s.ev.audio(opusPacket(1), time.Second, 20*time.Millisecond)
		ac.noBinary(150 * time.Millisecond)
		s.answer(t, true)

		ac.reply("r2", "This one it answers.")
		if op, _ := s.next(t, "open"); op.stream != 2 {
			t.Fatalf("next reply on stream %d", op.stream)
		}
	})
}

// A pause (hold) ends the avatar's session, so a service that bills by the minute bills nothing meanwhile; the wake
// builds a new one.
func TestAvatarPauseEndsAndWakeRebuilds(t *testing.T) {
	ac, s := liveAvatarCall(t, 480*10)
	ac.a.send(map[string]any{"type": "hold", "on": true})
	for {
		if f := ac.frame(); f["type"] == "avatar" {
			if f["state"] != avatarOff || f["reason"] != avatarPaused {
				t.Fatalf("got %v", f)
			}
			break
		}
	}
	s.next(t, "close")
	ac.a.send(map[string]any{"type": "hold", "on": false})
	for {
		if f := ac.frame(); f["type"] == "avatar" {
			if f["state"] != avatarStarting {
				t.Fatalf("got %v", f)
			}
			break
		}
	}
	s2 := ac.fake.session(t)
	s2.ev.video(keyAU(), true, 0)
	for {
		if f := ac.frame(); f["type"] == "avatar" && f["state"] == avatarLive {
			break
		}
	}
	if n := ac.fake.dialCount(); n != 2 {
		t.Fatalf("%d sessions dialed", n)
	}
}

// A call without TTS: the upstream's own audio goes to the avatar, one stream per reply closed at its turn's end.
func TestAvatarSpeaksUpstreamAudio(t *testing.T) {
	setVar(t, &avatarDrain, 50*time.Millisecond)
	conns := make(chan *websocket.Conn, 2)
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
			conns <- c
		}
	})
	cfg := liveProvider(up)
	withAvatar(&cfg)
	pl := testPlugin(t, cfg, agentHub(t).server(t))
	fake := newFakeAvatar()
	fake.attach(pl)
	a := dialApp(t, pl, boundStart("a1", avatarStartMore))
	a.until(ofType("ready"))
	conn := <-conns
	s := fake.session(t)
	s.ev.video(keyAU(), true, 0)
	a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarLive })

	chunk := pcmChunkB64(3200)
	up.send(conn, replyLifecycleEvent("r1", "response.created"))
	up.send(conn, map[string]any{"type": "session.output_audio.delta", "delta": chunk})
	up.send(conn, map[string]any{"type": "session.output_audio.delta", "delta": chunk})
	up.send(conn, replyLifecycleEvent("r1", "response.completed"))
	s.next(t, "open")
	if _, pushed := s.next(t, "end"); len(pushed) != 6400 {
		t.Fatalf("pushed %d bytes", len(pushed))
	}
	select {
	case b := <-a.audio:
		t.Fatalf("upstream audio reached the app: %d bytes", len(b))
	case <-time.After(150 * time.Millisecond):
	}
	s.ev.started()
	a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyStart })
	s.ev.audio(opusPacket(2), 0, 20*time.Millisecond)
	select {
	case b := <-a.audio:
		if b[0] != avatarFrameOpus {
			t.Fatalf("frame % x", b[:4])
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no avatar audio")
	}
	s.ev.finished(200*time.Millisecond, false)
	a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyEnd })
}

// An app that does not ask for the avatar gets byte for byte what it got before, whether or not the extension has one
// set up: the same ready, frames and PCM (no type byte), a clear without gen, and no avatar session is started.
func TestAvatarOldAppUnchanged(t *testing.T) {
	run := func(configured bool) (texts []string, pcm []byte, fake *fakeAvatar) {
		fake = newFakeAvatar()
		ac := newAvatarCall(t, configured, false, 480*10, fake)
		texts = append(texts, mustRaw(t, ac.a.until(ofType("ready"))))
		ac.reply("r1", "Same as ever.")
		for len(pcm) < 960*10 { // the reply's 200 ms
			pcm = append(pcm, ac.binary()...)
		}
		ac.a.until(func(f map[string]any) bool { // its end, then an interrupt: everything up to the clear
			texts = append(texts, mustRaw(t, f))
			return f["type"] == "reply" && f["state"] == replyEnd
		})
		ac.a.send(map[string]any{"type": "interrupt"})
		ac.a.until(func(f map[string]any) bool {
			texts = append(texts, mustRaw(t, f))
			return f["type"] == "clear"
		})
		return texts, pcm, fake
	}
	plainTexts, plainPCM, _ := run(false)
	texts, pcm, fake := run(true)
	slices.Sort(plainTexts[1 : len(plainTexts)-1]) // captions and reply frames may interleave either way
	slices.Sort(texts[1 : len(texts)-1])
	if !slices.Equal(plainTexts, texts) {
		t.Fatalf("frames differ:\n%q\n%q", plainTexts, texts)
	}
	if !bytes.Equal(plainPCM, pcm) {
		t.Fatal("the PCM differs")
	}
	if texts[len(texts)-1] != `{"type":"clear"}` || strings.Contains(texts[0], `"avatar"`) {
		t.Fatalf("ready %s, clear %s", texts[0], texts[len(texts)-1])
	}
	if fake.dialCount() != 0 {
		t.Fatal("an avatar session was started for an app that did not ask")
	}
}

// mustRaw is a frame as the extension writes it: JSON of a map, keys sorted.
func mustRaw(t *testing.T, f map[string]any) string {
	t.Helper()
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// avatarToken is the call's ready.avatar.token.
func (c *conversation) avatarToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.av.token
}
