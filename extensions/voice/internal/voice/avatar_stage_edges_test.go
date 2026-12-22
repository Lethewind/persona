package voice

import (
	"bytes"
	"context"
	"encoding/binary"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// The avatar stage's edges: real-time audio and the barge-in rule, a clear's late echoes, replies queued behind one
// another, replies the avatar starts but does not voice, and calls without TTS.

// after waits d of real time: the avatar's audio comes at real time, and that timing is what these tests are about.
func after(d time.Duration) { <-time.After(d) }

// within reads the app's frames for d and returns the first of type typ (nil when none came).
func (a *app) within(d time.Duration, typ string) map[string]any {
	a.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case f, ok := <-a.frames:
			if !ok {
				a.t.Fatal("the plugin closed the conversation")
			}
			if f["type"] == typ {
				return f
			}
		case <-deadline:
			return nil
		}
	}
}

// relayPaced relays n Opus packets of the avatar's as a network brings them: 20 ms apart, every fourth 15 ms late, and
// none for 120 ms half way (the encoder's silence, DTX). It returns when the first went.
func relayPaced(ac *avatarCall, s *fakeAvatarSession, n int) time.Time {
	var first time.Time
	for i := range n {
		if i > 0 {
			d := 20 * time.Millisecond
			if i%4 == 3 {
				d += 15 * time.Millisecond
			}
			if i == n/2 {
				d += 120 * time.Millisecond
			}
			after(d)
		}
		if i == 0 {
			first = time.Now()
		}
		s.ev.audio(opusPacket(byte(i)), time.Duration(i)*20*time.Millisecond, 20*time.Millisecond)
	}
	for range n {
		ac.binary()
	}
	return first
}

// B2: the avatar's speech starts (the barge-in rule's settle window, #29002) at a reply's first relayed audio only.
// Its packets come at real time, so the app having nothing left between two of them (jitter, the encoder's silence)
// is not a new start: voice after the window cuts the speech at once, and voice inside it is still held.
func TestAvatarSpeechStartsAtItsFirstAudio(t *testing.T) {
	setVar(t, &avatarDrain, 50*time.Millisecond)
	t.Run("jitter and silence do not start it again", func(t *testing.T) {
		setVar(t, &ttsEchoSettle, 300*time.Millisecond)
		ac, s := liveAvatarCall(t, 480*200)
		c := ac.conv()
		ac.reply("r1", "A long answer that goes on.")
		s.next(t, "open")
		s.ev.started()
		ac.frame() // reply start
		first := relayPaced(ac, s, 30)
		c.mu.Lock()
		runAt := c.ttsRunAt
		c.mu.Unlock()
		if d := runAt.Sub(first); d < 0 || d > 30*time.Millisecond {
			t.Fatalf("the speech's start moved %v past its first audio", d)
		}
		ac.a.speak(600*time.Millisecond, true)
		if ac.a.within(time.Second, "clear") == nil {
			t.Fatal("voice well past the speech's start was held as its echo")
		}
	})
	t.Run("voice early in the speech is held", func(t *testing.T) {
		setVar(t, &ttsEchoSettle, 3*time.Second)
		ac, s := liveAvatarCall(t, 480*200)
		ac.reply("r1", "A long answer that goes on.")
		s.next(t, "open")
		s.ev.started()
		ac.frame()
		relayPaced(ac, s, 10)
		ac.a.speak(600*time.Millisecond, true)
		if f := ac.a.within(300*time.Millisecond, "clear"); f != nil {
			t.Fatal("voice in the speech's first seconds cut it before the service heard the user")
		}
	})
}

// S4: a reply queued behind another gets its first-audio check when the one before it ends, whichever ends it: the
// drain's timer or, as here, the next packet after the drain.
func TestAvatarQueuedReplyCheckedWhenAudioEndsTheOneBefore(t *testing.T) {
	setVar(t, &avatarDrain, 10*time.Second) // only the audio path ends the first reply here
	setVar(t, &avatarAnswerMost, 200*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10)
	ac.reply("r1", "First.")
	s.next(t, "open")
	s.next(t, "end")
	s.ev.started()
	ac.frame()
	s.ev.audio(opusPacket(1), 0, 20*time.Millisecond)
	ac.binary()
	ac.reply("r2", "Second.")
	s.next(t, "open")
	s.ev.finished(200*time.Millisecond, false)
	c := ac.conv()
	c.mu.Lock()
	c.av.cur.finished = time.Now().Add(-11 * time.Second) // its drain is over
	c.mu.Unlock()
	s.ev.audio(opusPacket(2), 20*time.Millisecond, 20*time.Millisecond)
	if f := ac.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyEnd {
		t.Fatalf("got %v, want the first reply's end", f)
	}
	began := time.Now()
	s.next(t, "clear") // the second has no audio back: it is cleared and spoken as before
	if waited := time.Since(began); waited > 3*time.Second {
		t.Fatalf("the second reply's check came %v late", waited)
	}
	if b := ac.binary(); b[0] != avatarFramePCM {
		t.Fatalf("frame type %#x", b[0])
	}
}

// S5: a fallback's clear does not stretch an earlier interrupt's tail: idle video goes on with generation 0, even in
// the drain after that interrupt's answer.
func TestAvatarFallbackLeavesNoStaleTail(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarAnswerMost, 200*time.Millisecond)
	setVar(t, &avatarDrain, time.Second) // the fallback comes in the interrupt's drain
	ac, s := liveAvatarCall(t, 480*200)
	s.hold()
	sock := ac.openVideo(t)
	ac.a.send(map[string]any{"type": "avatar_view", "on": true})
	s.next(t, "key")
	s.ev.video(keyAU(), true, 0)
	videoHead(t, sock)

	ac.reply("r1", "A long answer that goes on.")
	s.next(t, "open")
	s.ev.started()
	ac.frame()
	s.ev.audio(opusPacket(1), 0, 20*time.Millisecond)
	ac.binary()
	ac.a.speak(700*time.Millisecond, true)
	if f := ac.frame(); f["type"] != "clear" {
		t.Fatalf("got %v", f)
	}
	s.next(t, "clear") // not answered yet: its tail carries gen 1
	s.ev.video(deltaAU(), false, 40*time.Millisecond)
	if _, gen := videoHead(t, sock); gen != 1 {
		t.Fatalf("tail gen %d", gen)
	}
	s.answer(t, true)

	ac.reply("r2", "Nobody answers this.")
	s.next(t, "open")
	s.next(t, "clear") // r2's fallback
	s.ev.video(deltaAU(), false, 80*time.Millisecond)
	if _, gen := videoHead(t, sock); gen != 0 {
		t.Fatalf("idle video after a fallback carries gen %d", gen)
	}
}

// S7: a reply whose window opened (lk.playback_started) but whose audio never comes is spoken as PCM inside the reply
// already begun: when its first-audio check runs out, or when the avatar says it finished it and nothing came.
func TestAvatarStartedButSilentFallsBack(t *testing.T) {
	setVar(t, &avatarDrain, 50*time.Millisecond)
	check := func(t *testing.T, ac *avatarCall, s *fakeAvatarSession, pushed []byte) {
		t.Helper()
		s.next(t, "clear")
		var played []byte
		for len(played) < len(pushed) {
			b := ac.binary()
			if b[0] != avatarFramePCM {
				t.Fatalf("frame type %#x", b[0])
			}
			played = append(played, b[1:]...)
		}
		if !bytes.Equal(played, pushed) {
			t.Fatalf("played %d bytes, pushed %d", len(played), len(pushed))
		}
		if f := ac.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyEnd {
			t.Fatalf("got %v, want the reply's end (one reply, begun at playback_started)", f)
		}
	}
	t.Run("no audio after playback_started", func(t *testing.T) {
		setVar(t, &avatarAnswerMost, 200*time.Millisecond)
		ac, s := liveAvatarCall(t, 480*10)
		logs := captureLog(t, ac.pl)
		ac.reply("r1", "Started, never heard.")
		s.next(t, "open")
		_, pushed := s.next(t, "end")
		s.ev.started()
		if f := ac.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyStart {
			t.Fatalf("got %v", f)
		}
		check(t, ac, s, pushed)
		logs.wait("avatar turn 1:", "playback_started +", "first audio relayed -", "voice instead")
	})
	t.Run("finished with no audio", func(t *testing.T) {
		setVar(t, &avatarAnswerMost, 10*time.Second) // only the finish says it
		ac, s := liveAvatarCall(t, 480*10)
		ac.reply("r1", "Finished, never heard.")
		s.next(t, "open")
		_, pushed := s.next(t, "end")
		s.ev.started()
		ac.a.within(5*time.Second, "reply")
		s.ev.finished(200*time.Millisecond, false)
		check(t, ac, s, pushed)
	})
}

// upCall is a call without TTS (the upstream's own audio) on a plugin that has the avatar set up (configured), whose
// app asks for it (ask).
type upCall struct {
	a     *app
	up    *fakeUpstream
	conn  *websocket.Conn
	pl    *Plugin
	fake  *fakeAvatar
	ready map[string]any
}

func newUpAvatarCall(t *testing.T, configured, ask bool) *upCall {
	t.Helper()
	conns := make(chan *websocket.Conn, 4)
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{}})
			conns <- c
		}
	})
	cfg := liveProvider(up)
	if configured {
		withAvatar(&cfg)
	}
	pl := testPlugin(t, cfg, agentHub(t).server(t))
	fake := newFakeAvatar()
	fake.attach(pl)
	more := map[string]any{}
	if ask {
		more = avatarStartMore
	}
	uc := &upCall{up: up, pl: pl, fake: fake}
	uc.a = dialApp(t, pl, boundStart("a1", more))
	uc.ready = uc.a.until(ofType("ready"))
	select {
	case uc.conn = <-conns:
	case <-time.After(10 * time.Second):
		t.Fatal("no upstream session")
	}
	return uc
}

func (uc *upCall) send(v any) { uc.up.send(uc.conn, v) }

func (uc *upCall) audio(bytes int) {
	uc.send(map[string]any{"type": "session.output_audio.delta", "delta": pcmChunkB64(bytes)})
}

// pcm waits for the app's next binary frame and says it is typed PCM of n bytes.
func (uc *upCall) pcm(t *testing.T, n int) {
	t.Helper()
	select {
	case b := <-uc.a.audio:
		if b[0] != avatarFramePCM || len(b) != 1+n {
			t.Fatalf("frame % x… (%d bytes), want typed PCM of %d", b[:min(len(b), 4)], len(b), n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no audio")
	}
}

// liveUp is uc's avatar made live.
func (uc *upCall) live(t *testing.T) *fakeAvatarSession {
	t.Helper()
	s := uc.fake.session(t)
	s.ev.video(keyAU(), true, 0)
	uc.a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarLive })
	return s
}

// S3: on a call without TTS each reply is spoken by the avatar or as PCM, decided once for the whole reply, and its
// reply frames stay paired: one begun as PCM stays PCM when the avatar comes up half way; one the avatar stops
// speaking goes on as PCM inside a reply; with no reply marks from the service, a quiet gap starts a new reply that
// tries the avatar again.
func TestAvatarUpstreamRepliesRoutedOnce(t *testing.T) {
	setVar(t, &avatarDrain, 50*time.Millisecond)
	t.Run("begun as PCM, the avatar comes up", func(t *testing.T) {
		uc := newUpAvatarCall(t, true, true)
		s := uc.fake.session(t) // dialed, not live yet
		uc.send(replyLifecycleEvent("r1", "response.created"))
		uc.a.until(func(f map[string]any) bool { return f["type"] == "reply" && f["state"] == replyStart })
		uc.audio(3200)
		uc.pcm(t, 3200)
		s.ev.video(keyAU(), true, 0)
		uc.a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarLive })
		uc.audio(3200)
		uc.pcm(t, 3200)
		s.none(t, "open", 150*time.Millisecond)
		uc.send(replyLifecycleEvent("r1", "response.completed"))
		if f := uc.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyEnd {
			t.Fatalf("got %v, want the reply's end", f)
		}
		uc.send(replyLifecycleEvent("r2", "response.created"))
		uc.audio(3200)
		s.next(t, "open") // the next reply is the avatar's
	})
	t.Run("the avatar goes away half way", func(t *testing.T) {
		uc := newUpAvatarCall(t, true, true)
		s := uc.live(t)
		uc.send(replyLifecycleEvent("r1", "response.created"))
		uc.audio(3200)
		s.next(t, "open")
		s.ev.gone("left")
		if f := uc.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyStart {
			t.Fatalf("got %v, want a reply start for the rest as PCM", f)
		}
		uc.pcm(t, 3200) // what the avatar had of it
		uc.audio(3200)
		uc.pcm(t, 3200)
		uc.send(replyLifecycleEvent("r1", "response.completed"))
		if f := uc.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyEnd {
			t.Fatalf("got %v, want the reply's end", f)
		}
	})
	t.Run("the avatar goes away before the reply's audio", func(t *testing.T) {
		uc := newUpAvatarCall(t, true, true)
		s := uc.live(t)
		uc.send(replyLifecycleEvent("r1", "response.created")) // the avatar's: no reply frame yet
		uc.send(map[string]any{"type": "session.output_transcript.delta", "delta": "marker"})
		uc.a.until(func(f map[string]any) bool { return f["type"] == "transcript" && f["role"] == "assistant" }) // read in order
		s.ev.gone("left")
		uc.a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarOff })
		uc.audio(3200)
		if f := uc.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyStart {
			t.Fatalf("got %v, want a reply start before the PCM", f)
		}
		uc.pcm(t, 3200)
		uc.send(replyLifecycleEvent("r1", "response.completed"))
		if f := uc.a.within(5*time.Second, "reply"); f == nil || f["state"] != replyEnd {
			t.Fatalf("got %v, want the reply's end", f)
		}
	})
	t.Run("a quiet gap without reply marks", func(t *testing.T) {
		setVar(t, &avatarUpGap, 100*time.Millisecond)
		setVar(t, &avatarAnswerMost, 200*time.Millisecond)
		uc := newUpAvatarCall(t, true, true)
		s := uc.live(t)
		uc.audio(3200)
		s.next(t, "open")
		s.next(t, "clear") // not answered: spoken as PCM
		uc.pcm(t, 3200)
		after(200 * time.Millisecond)
		uc.audio(3200)
		if op, _ := s.next(t, "open"); op.stream != 2 {
			t.Fatalf("stream %d", op.stream)
		}
		if f := uc.a.within(100*time.Millisecond, "reply"); f != nil {
			t.Fatalf("a reply frame from a service that marks none: %v", f)
		}
	})
}

// An app that does not ask for the avatar on a call without TTS gets byte for byte what it got before, as on a TTS
// call (TestAvatarOldAppUnchanged), and no session starts.
func TestAvatarOldAppUnchangedWithoutTTS(t *testing.T) {
	run := func(configured bool) (texts []string, pcm []byte, dials int) {
		uc := newUpAvatarCall(t, configured, false)
		texts = append(texts, mustRaw(t, uc.ready))
		uc.send(replyLifecycleEvent("r1", "response.created"))
		uc.audio(3200)
		uc.audio(3200)
		uc.send(replyLifecycleEvent("r1", "response.completed"))
		for len(pcm) < 6400 {
			select {
			case b := <-uc.a.audio:
				pcm = append(pcm, b...)
			case <-time.After(10 * time.Second):
				t.Fatal("no audio")
			}
		}
		uc.a.until(func(f map[string]any) bool {
			texts = append(texts, mustRaw(t, f))
			return f["type"] == "reply" && f["state"] == replyEnd
		})
		uc.a.send(map[string]any{"type": "interrupt"})
		uc.a.until(func(f map[string]any) bool {
			texts = append(texts, mustRaw(t, f))
			return f["type"] == "clear"
		})
		return texts, pcm, uc.fake.dialCount()
	}
	plainTexts, plainPCM, _ := run(false)
	texts, pcm, dials := run(true)
	slices.Sort(plainTexts[1 : len(plainTexts)-1])
	slices.Sort(texts[1 : len(texts)-1])
	if !slices.Equal(plainTexts, texts) || !bytes.Equal(plainPCM, pcm) || dials != 0 {
		t.Fatalf("frames differ (%d dials):\n%q\n%q", dials, plainTexts, texts)
	}
	if strings.Contains(texts[0], `"avatar"`) || texts[len(texts)-1] != `{"type":"clear"}` {
		t.Fatalf("ready %s, clear %s", texts[0], texts[len(texts)-1])
	}
}

// The video socket on a call without TTS: a run starts at a keyframe once the app shows the video.
func TestAvatarVideoSocketWithoutTTS(t *testing.T) {
	uc := newUpAvatarCall(t, true, true)
	s := uc.live(t)
	sock := openAvatarVideo(t, uc.pl)
	uc.a.send(map[string]any{"type": "avatar_view", "on": true})
	s.next(t, "key")
	s.ev.video(deltaAU(), false, 40*time.Millisecond)
	s.ev.video(keyAU(), true, 80*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, b, err := sock.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if b[0] != avatarFrameVideo || b[1] != avatarVideoKey || binary.BigEndian.Uint64(b[6:14]) != 80000 {
		t.Fatalf("frame % x", b[:14])
	}
}

// A call without TTS speaks at the upstream's rate: a wake's session is started at it. (The first one is dialed
// before the upstream has said its rate, at the default.)
func TestAvatarWakeDialsAtTheUpstreamRate(t *testing.T) {
	up := newFakeUpstream(t, func(u *fakeUpstream, c *websocket.Conn, f map[string]any) {
		if f["type"] == "session.start" {
			u.send(c, map[string]any{"type": "session.started", "session": map[string]any{
				"audio": map[string]any{"format": map[string]any{"rate": 16000}}}})
		}
	})
	cfg := liveProvider(up)
	withAvatar(&cfg)
	pl := testPlugin(t, cfg, agentHub(t).server(t))
	fake := newFakeAvatar()
	fake.attach(pl)
	a := dialApp(t, pl, boundStart("a1", avatarStartMore))
	if ready := a.until(ofType("ready")); ready["output_rate"] != float64(16000) {
		t.Fatalf("ready %v", ready)
	}
	s := fake.session(t)
	s.ev.video(keyAU(), true, 0)
	a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarLive })
	a.send(map[string]any{"type": "hold", "on": true})
	a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarOff })
	a.send(map[string]any{"type": "hold", "on": false})
	if s2 := fake.session(t); s2.rate != 16000 {
		t.Fatalf("the woken session was started at %d Hz, the call speaks 16000", s2.rate)
	}
}

// The user cutting in while the app has none of the avatar's audio queued (its next packet is late: jitter): the log
// says how far into its speech, not "before its audio".
func TestAvatarCutInLogBetweenPackets(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	ac, s := liveAvatarCall(t, 480*200)
	logs := captureLog(t, ac.pl)
	ac.pushed(t, s, "r1", "A long answer.")
	s.ev.started()
	ac.replyFrame(t, replyStart)
	ac.relayOne(t, s, 0)
	after(100 * time.Millisecond) // its next packet is late
	ac.interrupt(t)
	logs.wait("the user cut in on the model (", " into its speech): TTS speech is dropped")
}
