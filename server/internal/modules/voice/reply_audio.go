package voice

import (
	"fmt"
	"time"
)

// The reply frame's states (docs/assistant/voice.md "Extension → App", protocol 2 feature "reply", #14932).
const (
	replyStart = "start"
	replyEnd   = "end"
)

// replyMeasureSpan is the shortest arrival span over which a reply's upstream audio speed is reported.
// Matches iOS VoiceReply.measureSpan (1.5 s) so hub and phone logs compare like for like: shorter bursts
// reflect initial chunking rather than sustained synthesis rate.
const replyMeasureSpan = 1500 * time.Millisecond

// replyAudio tracks one reply's upstream PCM16 audio as it arrives from the realtime service (under conversation.mu),
// so the call's log can tell an upstream voice generating slower than real time (or with large inter-chunk gaps) apart
// from a slow phone link (#14932). Numbers and ids only, never what was said.
type replyAudio struct {
	startedAt time.Time // when evReply arrived (zero if the upstream sent no evReply)
	firstAt   time.Time
	lastAt    time.Time
	rate      int // output Hz (PCM16 mono = 2 bytes/sample)
	chunks    int
	bytes     int
	lastBytes int
	minBytes  int
	maxBytes  int
	maxGap    time.Duration
}

// start begins tracking a new reply opened by evReply at now.
func (r *replyAudio) start(now time.Time) {
	*r = replyAudio{startedAt: now}
}

// add records one upstream PCM16 audio chunk of n bytes at rate Hz arriving at now.
func (r *replyAudio) add(now time.Time, n, rate int) {
	if n <= 0 || rate <= 0 {
		return
	}
	if r.chunks == 0 {
		r.firstAt, r.lastAt, r.rate, r.minBytes, r.maxBytes = now, now, rate, n, n
	} else {
		r.maxGap = max(r.maxGap, now.Sub(r.lastAt))
		if now.After(r.lastAt) {
			r.lastAt = now
		}
		r.minBytes, r.maxBytes = min(r.minBytes, n), max(r.maxBytes, n)
	}
	r.chunks++
	r.bytes += n
	r.lastBytes = n
}

// speed is the upstream audio's arrival speed relative to real time (1.0 = real time, 4.0 = 4x real time),
// measured up to the last chunk once the arrival span reaches replyMeasureSpan. Matches iOS VoiceReply.speed.
func (r *replyAudio) speed() (float64, bool) {
	span := r.lastAt.Sub(r.firstAt)
	if r.chunks < 2 || span < replyMeasureSpan {
		return 0, false
	}
	lead := pcmDuration(r.bytes-r.lastBytes, r.rate)
	if lead <= 0 {
		return 0, false
	}
	return float64(lead) / float64(span), true
}

// logLine formats the reply's upstream audio pacing for the call log (empty when the reply had no audio).
// Numbers and voice id only, never speech text.
func (r *replyAudio) logLine(voice string, cut bool) string {
	return r.logLineFor("upstream audio", voice, cut)
}

// logLineFor formats the reply's audio pacing with source ("upstream audio" or "tts audio") for the call log.
func (r *replyAudio) logLineFor(source, voice string, cut bool) string {
	if r.chunks == 0 {
		return ""
	}
	audioDur := pcmDuration(r.bytes, r.rate)
	span := r.lastAt.Sub(r.firstAt)
	pace := "too quickly to measure"
	if spd, ok := r.speed(); ok {
		pace = fmt.Sprintf("%.2fx", spd)
	}
	chunkWord := "chunks"
	if r.chunks == 1 {
		chunkWord = "chunk"
	}
	minMS := durMS(pcmDuration(r.minBytes, r.rate))
	maxMS := durMS(pcmDuration(r.maxBytes, r.rate))
	chunksPart := fmt.Sprintf("%d %s of %dms", r.chunks, chunkWord, minMS)
	if minMS != maxMS {
		chunksPart = fmt.Sprintf("%d %s %d-%dms", r.chunks, chunkWord, minMS, maxMS)
	}
	gapPart := ""
	if r.chunks >= 2 {
		gapPart = fmt.Sprintf(", max gap %dms", durMS(r.maxGap))
	}
	ttfaPart := ""
	if !r.startedAt.IsZero() {
		ttfaPart = fmt.Sprintf(", ttfa %dms", durMS(r.firstAt.Sub(r.startedAt))) // durMS counts none below 0
	}
	outcome := "over"
	if cut {
		outcome = "cut off"
	}
	return fmt.Sprintf("%s (voice %q, %d Hz): %dms in %dms (%s), %s%s%s, %s",
		source, firstNonEmpty(voice, "default"), r.rate, durMS(audioDur), durMS(span), pace, chunksPart, gapPart, ttfaPart, outcome)
}

func pcmDuration(n, rate int) time.Duration {
	if n <= 0 || rate <= 0 {
		return 0
	}
	return time.Duration(int64(n/2)*int64(time.Second)) / time.Duration(rate)
}

func durMS(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return d.Round(time.Millisecond).Milliseconds()
}

// openReply starts tracking an explicit upstream reply (evReply) and tells a protocol 2 client (mu held).
// If an earlier reply stayed open without its end, it is closed first so start and end frames stay paired.
func (c *conversation) openReply(now time.Time) {
	c.finishReplyAudio(false)
	if c.replyOpen {
		c.replyOpen = false
		c.replyFrame(replyEnd)
	}
	c.replyAudio.start(now)
	c.pace.begin(now)
	c.replyOpen = c.version >= 2 && !c.dictation
	c.replyFrame(replyStart)
}

// replyFrame tells a protocol 2 client (not dictation) the current reply's edge, with its id for playout reports.
func (c *conversation) replyFrame(state string) {
	if c.version >= 2 && !c.dictation {
		c.sendApp(map[string]any{"type": "reply", "state": state, "id": c.pace.out.id})
	}
}

// closeReply logs the current reply's upstream audio pacing and, if a reply{start} was sent on protocol 2,
// sends the matching reply{end} (mu held). On cuts and drops, callers send clear first so the client discards
// queued audio before closing the reply boundary.
func (c *conversation) closeReply(cut bool) {
	c.finishReplyAudio(cut)
	if !c.replyOpen {
		return
	}
	c.replyOpen = false
	if !cut {
		c.noteReadbackReplyEndLocked(time.Now())
	}
	c.replyFrame(replyEnd)
}

// finishReplyAudio logs and resets the current reply's audio metrics when any audio arrived (mu held).
func (c *conversation) finishReplyAudio(cut bool) {
	source := "upstream audio"
	if c.tts != nil {
		source = "tts audio"
	}
	if c.av != nil && c.av.relaying {
		source, c.av.relaying = "avatar audio", false
	}
	line := c.replyAudio.logLineFor(source, c.voice, cut)
	c.replyAudio = replyAudio{}
	if line != "" {
		c.logf("%s", line)
	}
}

// speakOut counts n bytes of the model's speech (PCM16 at c.outRate, or what a relayed Opus packet of the avatar's plays
// as) going to the app at now (mu held): the reply's audio for the log, the model acting (it answers what it owed), when
// the app plays it to (the insertion gate's playEnd, the echo tail), and the user's open line closing. Every source of
// the model's speech counts here, as it is sent to the app: the upstream's audio, the TTS bridge's, and the avatar's
// (avatar_stage.go). starts: with TTS, this piece starts the speech again for the barge-in rule's settle window
// (ttsRunAt, gate.go "Barging in"). PCM goes faster than real time, so the app starting again is it having had nothing
// left to play (callers pass !now.Before(c.pace.playEnd)); the avatar's audio comes at real time, so only a reply's
// first relayed packet starts it.
func (c *conversation) speakOut(now time.Time, n int, starts bool) {
	c.speakOutFor(now, n, starts, false)
}

func (c *conversation) speakOutFor(now time.Time, n int, starts, holding bool) {
	c.replyAudio.add(now, n, c.outRate)
	c.logMeetingLatencyLocked(now, holding)
	c.modelActed(now) // before its caption of the user's line closes, if that is still open: this answers it
	if c.tts != nil && starts {
		c.ttsRunAt = now // the app had nothing of it left to play: it starts again, and so does its echo (cutIn)
	}
	c.pace.played(now, n, c.outRate)
	c.listenSpokeLocked(now) // the reply has begun: a listener's motion from now on is late (avatar_listen.go)
	c.closeUser()
}
