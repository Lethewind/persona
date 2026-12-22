package voice

import (
	"testing"
	"time"
)

// The clear's answer as the one sync point (docs/assistant/voice.md "Avatar", "Reply generations"): the avatar answers
// lk.clear_buffer after everything it said of the replies it cleared, whether it was playing them or not. Until the
// answer what it says and sends is theirs and the next reply waits; from the answer on, its words are the next reply's.
// Each case is one way the earlier guesses at the avatar's late words went wrong.

// waitTurns waits until the stage holds n replies (pushed, or waiting for a clear's answer).
func (ac *avatarCall) waitTurns(t *testing.T, n int) {
	t.Helper()
	c := ac.conv()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		k := len(c.av.turns)
		c.mu.Unlock()
		if k >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d replies at the stage, want %d", k, n)
		}
		after(5 * time.Millisecond)
	}
}

// replyFrame waits for the app's next reply frame and checks its state.
func (ac *avatarCall) replyFrame(t *testing.T, state string) {
	t.Helper()
	if f := ac.a.within(5*time.Second, "reply"); f == nil || f["state"] != state {
		t.Fatalf("got %v, want reply %s", f, state)
	}
}

// fallenBack waits for a reply spoken as PCM: its start, its PCM, its end; then empties the app's audio.
func (ac *avatarCall) fallenBack(t *testing.T) {
	t.Helper()
	ac.replyFrame(t, replyStart)
	ac.replyFrame(t, replyEnd)
	for len(ac.a.audio) > 0 {
		if b := <-ac.a.audio; b[0] != avatarFramePCM {
			t.Fatalf("frame %#x in a reply spoken as PCM", b[0])
		}
	}
}

// POC1: the clear reaches the avatar before it began the cut reply, so it says nothing of it (no
// lk.playback_started, no lk.playback_finished{interrupted}). The next reply's start is that reply's.
func TestAvatarClearBeforeTheCutReplyBegan(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*200)
	ac.pushed(t, s, "r1", "A long answer.")
	if gen := ac.interrupt(t); gen != 1 {
		t.Fatalf("clear gen %v", gen)
	}
	s.next(t, "clear")
	ac.pushed(t, s, "r2", "Next answer.")
	s.ev.started() // r2's
	if !ac.replyStarts(time.Second) {
		t.Fatal("the next reply's start was taken for the cut reply's")
	}
	if gen := ac.relayOne(t, s, time.Second); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
}

// POC2: a reply the avatar did not answer is cleared (a fallback) and the avatar says nothing of it; a later
// interrupt's clear, and the avatar's lk.playback_finished{interrupted} after its answer, leave nothing that eats the
// reply after them.
func TestAvatarClearAfterAFallback(t *testing.T) {
	setVar(t, &ttsEchoSettle, 0)
	setVar(t, &avatarAnswerMost, time.Second)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10)
	ac.pushed(t, s, "r1", "Nobody answers this.")
	s.next(t, "clear") // its fallback
	ac.fallenBack(t)
	ac.pushed(t, s, "r2", "Cut before its start came.")
	if gen := ac.interrupt(t); gen != 2 {
		t.Fatalf("clear gen %v", gen)
	}
	s.next(t, "clear")
	s.ev.finished(100*time.Millisecond, true) // the avatar had begun r2: it says it stopped it
	ac.pushed(t, s, "r3", "The third.")
	s.ev.started() // r3's
	if !ac.replyStarts(time.Second) {
		t.Fatal("the third reply's start was taken for a cut reply's")
	}
	if gen := ac.relayOne(t, s, 2*time.Second); gen != 3 {
		t.Fatalf("gen %d", gen)
	}
}

// POC3: a service that sends no lk.playback_started (a reply's window opens at its first audio that is not silence).
// After a fallback's clear the next reply's audio opens its window before that reply's first-audio check runs out:
// no cascade of replies spoken as PCM.
func TestAvatarClearWithoutPlaybackStarted(t *testing.T) {
	setVar(t, &avatarAnswerMost, 300*time.Millisecond)
	setVar(t, &avatarClearAckMost, 500*time.Millisecond) // longer than the first-audio check, as 2 s is than 1.5 s
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10)
	ac.pushed(t, s, "r1", "Nobody answers this.")
	s.next(t, "clear")
	ac.fallenBack(t)
	ac.pushed(t, s, "r2", "This one it answers.")
	after(80 * time.Millisecond) // the avatar takes a moment
	for i := range 40 {
		s.ev.audio(opusPacket(byte(i)), time.Duration(i)*20*time.Millisecond, 20*time.Millisecond)
		select {
		case b := <-ac.a.audio:
			if b[0] != avatarFrameOpus {
				t.Fatalf("the next reply was spoken as PCM (frame %#x)", b[0])
			}
			if gen, _, _ := opusOf(t, b); gen != 2 {
				t.Fatalf("gen %d", gen)
			}
			ac.replyFrame(t, replyStart)
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatal("the next reply's audio was not relayed")
}

// POC4: a slow reply falls back; the avatar begins it late and its lk.playback_started and audio come before the
// clear's answer. They are the cut reply's: the next reply waits for the answer, and its own start opens it.
func TestAvatarClearSlowReplyLateWords(t *testing.T) {
	setVar(t, &avatarAnswerMost, 300*time.Millisecond)
	setVar(t, &avatarDrain, 50*time.Millisecond)
	ac, s := liveAvatarCall(t, 480*10)
	s.hold()
	ac.pushed(t, s, "r1", "Slow.")
	s.next(t, "clear")
	ac.fallenBack(t)
	ac.reply("r2", "Next.")
	ac.waitTurns(t, 1)
	s.ev.started() // r1's, late
	s.ev.audio(opusPacket(1), time.Second, 20*time.Millisecond)
	ac.noBinary(150 * time.Millisecond)
	if ac.replyStarts(50 * time.Millisecond) {
		t.Fatal("the cut reply's start opened the next reply")
	}
	s.none(t, "open", 50*time.Millisecond) // the next reply waits for the answer
	s.answer(t, true)
	s.next(t, "open")
	s.ev.started() // r2's
	if !ac.replyStarts(time.Second) {
		t.Fatal("no start for the next reply")
	}
	if gen := ac.relayOne(t, s, 2*time.Second); gen != 2 {
		t.Fatalf("gen %d", gen)
	}
}
