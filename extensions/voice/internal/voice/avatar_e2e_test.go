package voice

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// Opt-in end-to-end test of an avatar session against a real LiveKit server and avatar service (#29340, docs/assistant/voice.md
// "Avatar"). Skipped unless PERSONA_VOICE_AVATAR_E2E_URL is set: the avatar service's start endpoint (a self-hosted
// LiveKit AvatarRunner dispatcher, for example http://127.0.0.1:8790/launch), with PERSONA_VOICE_AVATAR_E2E_ROOM_URL
// (ws://127.0.0.1:7880), PERSONA_VOICE_AVATAR_E2E_API_KEY and PERSONA_VOICE_AVATAR_E2E_API_SECRET (the LiveKit
// server's), and optionally PERSONA_VOICE_AVATAR_E2E_KEY (the service's key).
//
// It opens a session as a call does (the room created, the generic dialect, the join), waits for the first video
// frame, pushes a 3 s reply and waits for its playback and audio, pushes another and interrupts it, and ends the
// session. It logs numbers only: the session's first frame, the reply's latencies, the clear's answer.
func TestAvatarRealSessionE2E(t *testing.T) {
	avatarURL := strings.TrimSpace(os.Getenv("PERSONA_VOICE_AVATAR_E2E_URL"))
	if avatarURL == "" {
		t.Skip("set PERSONA_VOICE_AVATAR_E2E_URL (and _ROOM_URL, _API_KEY, _API_SECRET) to run a real avatar session")
	}
	cfg := Config{Providers: []Provider{{ID: "e2e", URL: "wss://unused.example.com/v1/live", Key: "k"}},
		AvatarURL: avatarURL, AvatarRoomURL: os.Getenv("PERSONA_VOICE_AVATAR_E2E_ROOM_URL"),
		AvatarRoomAPIKey: os.Getenv("PERSONA_VOICE_AVATAR_E2E_API_KEY"), AvatarRoomAPISecret: os.Getenv("PERSONA_VOICE_AVATAR_E2E_API_SECRET"),
		AvatarKey: os.Getenv("PERSONA_VOICE_AVATAR_E2E_KEY")}
	if err := cfg.validate(); err != nil || !cfg.HasAvatar() {
		t.Fatalf("the avatar settings are not usable: %v %v", err, cfg.Warnings)
	}

	var mu sync.Mutex
	var started, finished, interrupted, firstAudio, firstVideo time.Time
	var audioPackets, videoFrames, keyframes int
	events := make(chan string, 64)
	note := func(s string) {
		select {
		case events <- s:
		default:
		}
	}
	ev := avatarEvents{
		started: func() { mu.Lock(); started = time.Now(); mu.Unlock(); note("started") },
		finished: func(_ time.Duration, cut bool) {
			mu.Lock()
			if cut {
				interrupted = time.Now()
			} else {
				finished = time.Now()
			}
			mu.Unlock()
			note("finished")
		},
		audio: func(pkt []byte, _, _ time.Duration) {
			mu.Lock()
			audioPackets++
			if firstAudio.IsZero() && len(pkt) > opusSilentMost {
				firstAudio = time.Now()
			}
			mu.Unlock()
		},
		video: func(_ []byte, key bool, _ time.Duration) {
			mu.Lock()
			videoFrames++
			if key {
				keyframes++
			}
			if firstVideo.IsZero() {
				firstVideo = time.Now()
				note("video")
			}
			mu.Unlock()
		},
		gone:    func(why string) { t.Logf("session gone: %s", why) },
		pushed:  func(t2 *avatarTurn, audio, took time.Duration) { t.Logf("pushed %v of audio in %v", audio, took) },
		cleared: func(uint64, bool) {},
	}
	wait := func(what string, d time.Duration) {
		t.Helper()
		deadline := time.After(d)
		for {
			select {
			case e := <-events:
				if e == what {
					return
				}
			case <-deadline:
				t.Fatalf("no %s within %v", what, d)
			}
		}
	}
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), avatarCreateMost)
	link, err := dialLiveKitAvatar(ctx, cfg.Avatar(), 24000, ev, t.Logf)
	cancel()
	if err != nil {
		t.Fatalf("the session did not start: %v", err)
	}
	defer link.close()
	t.Logf("joined in %v", time.Since(began))
	wait("video", avatarFirstVideoMost)
	t.Logf("first video %v after the start", firstVideo.Sub(began))

	push := func(d time.Duration) (time.Time, avatarStream) {
		st, err := link.openStream(24000)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now()
		for _, frame := range toneFrames(d) {
			if err := st.write(frame); err != nil {
				t.Fatal(err)
			}
		}
		return at, st
	}
	at, st := push(3 * time.Second)
	_ = st.close()
	wait("started", 3*time.Second)
	wait("finished", 10*time.Second)
	mu.Lock()
	t.Logf("reply: playback_started +%v, first audio +%v, finished +%v; %d audio packets, %d video frames (%d keyframes)",
		started.Sub(at), firstAudio.Sub(at), finished.Sub(at), audioPackets, videoFrames, keyframes)
	if firstAudio.IsZero() || firstAudio.Before(at) {
		t.Error("no audio of the reply came back")
	}
	mu.Unlock()

	_, st = push(4 * time.Second)
	_ = st.close()
	wait("started", 3*time.Second)
	cut := time.Now()
	answered := make(chan bool, 1)
	if err := link.clearBuffer(func(ok bool) { answered <- ok }); err != nil {
		t.Fatalf("lk.clear_buffer: %v", err)
	}
	select {
	case ok := <-answered:
		t.Logf("interrupt: clear → its answer (%v) %v", ok, time.Since(cut))
		if !ok {
			t.Error("the avatar answered lk.clear_buffer with an error")
		}
	case <-time.After(avatarClearAckMost + time.Second):
		t.Error("the avatar did not answer lk.clear_buffer")
	}
	wait("finished", avatarClearAckMost+time.Second)
	mu.Lock()
	t.Logf("interrupt: clear → finished{interrupted} %v", interrupted.Sub(cut))
	if interrupted.IsZero() {
		t.Error("the interrupt was not acknowledged as interrupted")
	}
	mu.Unlock()
	link.requestKeyframe()
}

// toneFrames is d of a 220 Hz tone as 20 ms frames of 24 kHz PCM16 (speech-like enough for a lip-sync model to move).
func toneFrames(d time.Duration) [][]byte {
	var out [][]byte
	n := 0
	for range int(d / (20 * time.Millisecond)) {
		f := make([]byte, 960)
		for i := 0; i < 480; i, n = i+1, n+1 {
			v := int16(8000 * math.Sin(2*math.Pi*220*float64(n)/24000))
			binary.LittleEndian.PutUint16(f[2*i:], uint16(v))
		}
		out = append(out, f)
	}
	return out
}
