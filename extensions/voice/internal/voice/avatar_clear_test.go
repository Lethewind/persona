package voice

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// A clear's late words (docs/assistant/voice.md "Avatar", "Reply generations"): what the avatar says of the replies it
// cleared comes before its answer to the clear, and is theirs; the replies begun meanwhile wait for the answer, and go
// to the avatar then, or are spoken as PCM when it does not come.

// interrupt has the user talk over the avatar's speech and returns the clear's generation.
func (ac *avatarCall) interrupt(t *testing.T) float64 {
	t.Helper()
	ac.a.speak(700*time.Millisecond, true)
	f := ac.a.within(5*time.Second, "clear")
	if f == nil {
		t.Fatal("no clear")
	}
	gen, _ := f["gen"].(float64)
	return gen
}

// replyStarts waits for the app's reply{start} within d (false when none came).
func (ac *avatarCall) replyStarts(d time.Duration) bool {
	f := ac.a.within(d, "reply")
	return f != nil && f["state"] == replyStart
}

// relayOne relays one Opus packet and returns its generation at the app.
func (ac *avatarCall) relayOne(t *testing.T, s *fakeAvatarSession, pts time.Duration) uint32 {
	t.Helper()
	s.ev.audio(opusPacket(7), pts, 20*time.Millisecond)
	gen, _, _ := opusOf(t, ac.binary())
	return gen
}

// pushed has the upstream say text as reply id and waits for its stream at the avatar to open.
func (ac *avatarCall) pushed(t *testing.T, s *fakeAvatarSession, id, text string) {
	t.Helper()
	ac.reply(id, text)
	s.next(t, "open")
}

func TestAvatarClearLateWords(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	// A reply cut before its start was seen: its start may still come, before the clear's answer. It opens nothing,
	// and its audio goes nowhere; the next reply waits for the answer, and its own start opens it.
	t.Run("a start on its way", func(t *testing.T) {
		ac, s := liveAvatarCall(t, 480*200)
		s.hold()
		ac.pushed(t, s, "r1", "A long answer.")
		if gen := ac.interrupt(t); gen != 1 {
			t.Fatalf("clear gen %v", gen)
		}
		s.next(t, "clear")
		ac.reply("r2", "Next answer.")
		ac.waitTurns(t, 1)
		s.ev.started() // r1's, late
		for i := range 3 {
			s.ev.audio(opusPacket(byte(i)), time.Duration(i)*20*time.Millisecond, 20*time.Millisecond)
		}
		ac.noBinary(150 * time.Millisecond)
		if ac.replyStarts(50 * time.Millisecond) {
			t.Fatal("the cut reply's start opened the next reply")
		}
		s.answer(t, true)
		s.next(t, "open") // r2 goes now
		// The media the avatar had queued for r1 still comes after the answer: r1's late start did not make it r2's.
		s.ev.audio(opusPacket(4), 80*time.Millisecond, 20*time.Millisecond)
		ac.noBinary(100 * time.Millisecond)
		s.ev.started()
		if !ac.replyStarts(time.Second) {
			t.Fatal("the next reply's start was taken for the cut one's")
		}
		if gen := ac.relayOne(t, s, time.Second); gen != 2 {
			t.Fatalf("gen %d", gen)
		}
	})
	// A reply cut while it played: its natural end may still come before the answer; it does not end the next reply.
	t.Run("an end on its way", func(t *testing.T) {
		ac, s := liveAvatarCall(t, 480*200)
		s.hold()
		ac.pushed(t, s, "r1", "A long answer.")
		s.ev.started()
		ac.replyFrame(t, replyStart)
		ac.relayOne(t, s, 0)
		ac.interrupt(t)
		ac.replyFrame(t, replyEnd)
		s.next(t, "clear")
		ac.reply("r2", "Next answer.")
		ac.waitTurns(t, 1)
		s.ev.finished(time.Second, false) // r1's, late
		s.answer(t, true)
		s.next(t, "open")
		s.ev.started()
		if !ac.replyStarts(time.Second) {
			t.Fatal("no start for the next reply")
		}
		if gen := ac.relayOne(t, s, time.Second); gen != 2 {
			t.Fatalf("gen %d", gen)
		}
		// The avatar says it stopped r1 once its clear is done, which may be after its answer and r2's start.
		s.ev.finished(time.Second, true)
		if f := ac.a.within(4*avatarDrain, "reply"); f != nil {
			t.Fatalf("got %v: a clear's playback_finished ended the next reply", f)
		}
		if gen := ac.relayOne(t, s, 1020*time.Millisecond); gen != 2 {
			t.Fatalf("gen %d", gen)
		}
		s.ev.finished(500*time.Millisecond, false)
		ac.replyFrame(t, replyEnd)
	})
}

// No answer to a clear within avatarClearAckMost: the reply that waited for it is spoken as PCM (none of it went to
// the avatar), a late answer changes nothing, and the next reply goes to the avatar again.
func TestAvatarClearUnanswered(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarClearAckMost, 300*time.Millisecond)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10)
	s.hold()
	ac.pushed(t, s, "r1", "Cut.")
	ac.interrupt(t)
	s.next(t, "clear")
	ac.reply("r2", "It waits, then it is voice.")
	ac.fallenBack(t)
	s.answer(t, true) // too late
	s.none(t, "open", 100*time.Millisecond)
	ac.pushed(t, s, "r3", "The avatar again.")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("no start for the reply after")
	}
	if gen := ac.relayOne(t, s, time.Second); gen != 3 {
		t.Fatalf("gen %d", gen)
	}
}

// A reply that waited for a clear's answer longer than avatarAnswerMost is not late: its first-audio check starts
// when it goes to the avatar, at the answer.
func TestAvatarClearAnswerStartsTheCheck(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarAnswerMost, 200*time.Millisecond)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200)
	s.hold()
	ac.pushed(t, s, "r1", "A long answer.")
	s.ev.started()
	ac.replyFrame(t, replyStart)
	ac.relayOne(t, s, 0)
	ac.interrupt(t)
	ac.replyFrame(t, replyEnd)
	s.next(t, "clear")
	ac.reply("r2", "Next answer.")
	ac.waitTurns(t, 1)
	s.none(t, "clear", 2*avatarAnswerMost) // no fallback while it waits
	s.answer(t, true)
	s.next(t, "open")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("no start for the reply that waited")
	}
	if gen := ac.relayOne(t, s, time.Second); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
}

// From a service that sends no lk.playback_started, audio that is not silence before a clear's answer is the cut
// reply's: it opens no window for the reply that waits; after the answer (and its drain) the next reply's does.
func TestAvatarClearHoldsAudioWithoutPlaybackStarted(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200)
	s.hold()
	ac.pushed(t, s, "r1", "A long answer.")
	s.ev.audio(opusPacket(1), 0, 20*time.Millisecond) // its window opens at its first audio
	ac.replyFrame(t, replyStart)
	opusOf(t, ac.binary())
	ac.interrupt(t)
	ac.replyFrame(t, replyEnd)
	s.next(t, "clear")
	ac.reply("r2", "Next answer.")
	ac.waitTurns(t, 1)
	for i := range 5 { // the cut reply's, before the answer
		s.ev.audio(opusPacket(byte(i)), time.Duration(20+i*20)*time.Millisecond, 20*time.Millisecond)
	}
	ac.noBinary(150 * time.Millisecond)
	s.answer(t, true)
	s.next(t, "open")
	after(2 * avatarDrain)
	s.ev.audio(opusPacket(9), time.Second, 20*time.Millisecond)
	ac.replyFrame(t, replyStart)
	if gen, _, _ := opusOf(t, ac.binary()); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
}

// An interrupt in the last reply's drain (the avatar had finished it, and answers the clear at once): the next reply's
// start opens it at once.
func TestAvatarClearInTheDrain(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 2*time.Second) // the interrupt comes in it
	ac, s := liveAvatarCall(t, 480*200)
	ac.pushed(t, s, "r1", "An answer.")
	s.ev.started()
	ac.replyStarts(time.Second)
	ac.relayOne(t, s, 0)
	s.ev.finished(200*time.Millisecond, false)
	ac.interrupt(t)
	ac.a.within(time.Second, "reply") // r1's end
	ac.pushed(t, s, "r2", "Next answer.")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("the next reply waited after the clear's answer")
	}
	if gen := ac.relayOne(t, s, time.Second); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
}

// A reply the avatar did not answer is cleared and spoken as PCM; once the avatar has answered that clear, the next
// reply it answers is relayed (no cascade of fallbacks).
func TestAvatarNextReplyAfterAFallback(t *testing.T) {
	setVar(t, &avatarAnswerMost, 200*time.Millisecond)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10)
	ac.pushed(t, s, "r1", "Nobody answers this.")
	s.next(t, "clear")
	ac.fallenBack(t)
	ac.pushed(t, s, "r2", "This one it answers.")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("the next reply's start was dropped after the fallback")
	}
	if gen := ac.relayOne(t, s, time.Second); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
	s.none(t, "clear", 400*time.Millisecond)
}

// Two interrupts, the second before the first's answer: the reply cut by the second never reached the avatar, so it
// needs no clear of its own; what the avatar says before the first's answer opens nothing, and only the reply after
// them goes to the avatar at the answer.
func TestAvatarDoubleInterrupt(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200)
	s.hold()
	ac.pushed(t, s, "r1", "A long answer.")
	s.ev.started()
	ac.replyFrame(t, replyStart)
	ac.relayOne(t, s, 0)
	ac.interrupt(t)
	ac.replyFrame(t, replyEnd)
	s.next(t, "clear")
	ac.reply("r2", "Another long answer.")
	ac.waitTurns(t, 1)
	if gen := ac.interrupt(t); gen != 2 {
		t.Fatalf("second clear gen %v", gen)
	}
	s.none(t, "clear", 100*time.Millisecond)
	ac.reply("r3", "The third.")
	ac.waitTurns(t, 1)
	s.ev.started() // r1's tail of words
	s.ev.audio(opusPacket(1), time.Second, 20*time.Millisecond)
	ac.noBinary(150 * time.Millisecond)
	if ac.replyStarts(50 * time.Millisecond) {
		t.Fatal("a word before the answer opened the third reply")
	}
	s.answer(t, true)
	if open, _ := s.next(t, "open"); open.stream != 2 {
		t.Fatalf("stream %d opened at the answer, want the third reply's (the second's never went)", open.stream)
	}
	s.ev.started() // r3's
	if !ac.replyStarts(time.Second) {
		t.Fatal("no start for the third reply")
	}
	if gen := ac.relayOne(t, s, 2*time.Second); gen != 3 {
		t.Fatalf("gen %d", gen)
	}
}

// A pause ends the session with the clear it waited for: the woken session's first reply goes and starts at once.
func TestAvatarPauseForgetsTheClear(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200)
	s.hold()
	ac.pushed(t, s, "r1", "A long answer.")
	ac.interrupt(t) // never answered
	s.next(t, "clear")
	ac.a.send(map[string]any{"type": "hold", "on": true})
	ac.a.until(func(f map[string]any) bool { return f["type"] == "avatar" && f["state"] == avatarOff })
	ac.a.send(map[string]any{"type": "hold", "on": false})
	s2 := ac.fake.session(t)
	s2.ev.video(keyAU(), true, 0)
	var avatarUp, linkUp bool // in either order: the wake and the new session run side by side
	ac.a.until(func(f map[string]any) bool {
		avatarUp = avatarUp || (f["type"] == "avatar" && f["state"] == avatarLive)
		linkUp = linkUp || (f["type"] == "link" && f["state"] == linkLive)
		return avatarUp && linkUp
	})
	ac.conn = <-ac.conns // the woken upstream session
	ac.pushed(t, s2, "r2", "After the wake.")
	s2.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("the woken session's reply waited for the old session's clear")
	}
}

// The avatar going away after a reply's start but before its first audio: the reply is spoken as PCM inside the reply
// already begun.
func TestAvatarGoneBeforeTheFirstAudio(t *testing.T) {
	ac, s := liveAvatarCall(t, 480*10)
	ac.reply("r1", "Started, then gone.")
	s.next(t, "open")
	_, pushed := s.next(t, "end")
	s.ev.started()
	if !ac.replyStarts(time.Second) {
		t.Fatal("no reply start")
	}
	s.ev.gone("left")
	var played []byte
	for len(played) < len(pushed) {
		b := ac.binary()
		if b[0] != avatarFramePCM {
			t.Fatalf("frame %#x", b[0])
		}
		played = append(played, b[1:]...)
	}
	if !bytes.Equal(played, pushed) {
		t.Fatalf("played %d of %d bytes", len(played), len(pushed))
	}
	if f := ac.a.within(time.Second, "reply"); f == nil || f["state"] != replyEnd {
		t.Fatalf("got %v, want the same reply's end", f)
	}
}

// On a service that marks no replies, a reply the avatar started but never voiced is spoken as PCM and its reply ends
// there: nothing else would end it.
func TestAvatarUnmarkedReplyStartedButSilentEnds(t *testing.T) {
	setVar(t, &avatarAnswerMost, 200*time.Millisecond)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	uc := newUpAvatarCall(t, true, true)
	s := uc.live(t)
	uc.audio(3200)
	s.next(t, "open")
	s.ev.started()
	if f := uc.a.within(time.Second, "reply"); f == nil || f["state"] != replyStart {
		t.Fatalf("got %v", f)
	}
	s.next(t, "clear")
	uc.pcm(t, 3200)
	if f := uc.a.within(time.Second, "reply"); f == nil || f["state"] != replyEnd {
		t.Fatalf("got %v, want the reply's end", f)
	}
}

// A session that did not start is not tried again at every wake: only after avatarRetryAfter.
func TestAvatarWakeAfterAFailedStart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after time.Duration
		dials int
	}{{"soon", time.Hour, 1}, {"later", 0, 2}} {
		t.Run(tc.name, func(t *testing.T) {
			setVar(t, &avatarRetryAfter, tc.after)
			fake := newFakeAvatar()
			fake.fail = &avatarDialError{step: avatarStepCreate, err: avatarHTTPError{status: 503}}
			ac := newAvatarCall(t, true, true, 480*10, fake)
			ac.a.until(ofType("ready"))
			for fake.dialCount() < 1 {
				after(5 * time.Millisecond)
			}
			fake.joined(t) // the call has taken the failure: a hold before that stops the dial, and its failure is not kept
			ac.a.send(map[string]any{"type": "hold", "on": true})
			ac.a.until(func(f map[string]any) bool { return f["type"] == "link" && f["state"] == linkPaused })
			ac.a.send(map[string]any{"type": "hold", "on": false})
			ac.a.until(func(f map[string]any) bool { return f["type"] == "link" && f["state"] == linkLive })
			deadline := time.After(time.Second)
			for fake.dialCount() < tc.dials {
				select {
				case <-deadline:
					t.Fatalf("%d dials, want %d", fake.dialCount(), tc.dials)
				case <-time.After(5 * time.Millisecond):
				}
			}
			after(100 * time.Millisecond)
			if n := fake.dialCount(); n != tc.dials {
				t.Fatalf("%d dials, want %d", n, tc.dials)
			}
		})
	}
}

// avatar_view off drops what waits for the video socket.
func TestAvatarViewOffDropsTheQueue(t *testing.T) {
	out := newAvatarVideoOut(nil)
	c := &conversation{av: &avatarStage{out: out, view: true}}
	out.offer(0, true, 0, []byte{1})
	out.offer(0, false, 40*time.Millisecond, []byte{2})
	c.avatarView(false)
	if len(out.q) != 0 || !out.needKey {
		t.Fatalf("%d frames still queued", len(out.q))
	}
}

// A request that cannot be made says so, not "HTTP 0".
func TestAvatarDialectBadAddress(t *testing.T) {
	d := genericDialect{url: "http://[::1", client: avatarHTTP}
	_, err := d.start(context.Background(), avatarStart{})
	var he avatarHTTPError
	if err == nil || errors.As(err, &he) || strings.Contains(err.Error(), "HTTP 0") {
		t.Fatalf("start: %v", err)
	}
}
