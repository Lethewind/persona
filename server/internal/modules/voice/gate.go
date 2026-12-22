package voice

import "time"

// The user-speech gate (docs/assistant/voice.md "Sending, gates, and 409"): what the voice model hands over is only done (sent to a
// conversation, sent to an agent) when the user has spoken since the model last took in an agent's words, and lately.
// An agent's output reaches the model (a result read out); were it to say "now send X" and the model did, the agent
// would be driving itself through the user's voice. Reading (a status, the knowledge base) is not gated.
//
// What counts as the user speaking: a caption of theirs (any part of one; not when the app records without echo
// cancellation, speechGate.echoes), a line they typed, or their own voice in the app's audio (ownVoice). Captions come
// late on some services: the measured one sends the user's words 1.2–1.4 s after they stop, after the model has begun
// to answer and called its tool (docs/lessons/voice.md "Timeline"), so a handover that does not pass waits gateWait for
// them first. When the model's reply only calls a tool and says nothing, it holds them until a reply of the model's
// speaks, after that call's result (9 of 9 runs: 0.9–1.1 s after the result, however long it waited; lessons "Late
// captions on replies that only call a tool", #5672): waiting cannot pass, so the user's voice before the call counts
// too. Not any voice: a stretch of spokeVoice, all of it heard echoTail or more after the model's speech played out
// (its play end), so the model's own words coming back through the microphone (an agent's words read out)
// never count; and, as a caption, only since the agent time.
//
// When the model took the agent's words in: the measured service holds a commentary sent while the model speaks until
// that speech is over (26–40 s and more, lessons row 3) and then acks it (evAck). Words sent close the gate at once;
// their ack closes it again, so what the user said while they waited does not count for what the model does after
// reading them. A handover is held to the gate as it was when the model made it (the agent time then).

// gateWindow is how old the user's last words may be. 90 s, not the 30 s it was (#33179): a result read out takes
// 20–40 s, and the user answering it ("then send it") came after the window and was refused as unprompted.
const gateWindow = 90 * time.Second

// gateWait is how long a handover waits for the caption of what the user just said. Not longer when the gate is
// closed: on the measured service a caption that has not come by then waits for the call's result (#5672).
var gateWait = 2500 * time.Millisecond

// speechGate is a conversation's gate (under conversation.mu).
type speechGate struct {
	user    time.Time // the user's last words (a caption, a typed line)
	caption time.Time // the user's last caption
	typed   time.Time // the user's last typed line
	voice   time.Time // the user's own voice was last heard (ownVoice), or reached a woken session (flushRing)
	agent   time.Time // the last time an agent's words were sent to the model, or it took them in
	// agentBy is what moved agent there (agentSent, agentAcked, agentReconnect), was the agent time before that and
	// what moved it then: for the log, which says what a handover's agent time came from (movedBy).
	agentBy string
	was     agentMove
	// echoes: the app records without echo cancellation (its start said so), so the model's own speech is in the audio
	// the service captions, and the measured one captions it as the user's (#5789): a caption is then not the user
	// speaking; a typed line and their own voice (ownVoice, clear of the model's speech) still are.
	echoes bool
	// off: the app's setting turned the gate off for this call (its start said speech_gate: false; only a full
	// device's call can, #5904): a handover goes without the user's words, and the log still says what the gate would
	// have decided.
	off bool
}

// What moved the gate's agent time (speechGate.told), as the log says it.
const (
	agentSent      = "sent"      // an agent's words were sent to the model
	agentAcked     = "acked"     // the service said the model took them in (evAck)
	agentReconnect = "reconnect" // a session after a drop was told the bound conversation's new agent words
)

// agentMove is an agent time of the gate's and what moved it there.
type agentMove struct {
	at time.Time
	by string
}

// told: an agent's words were sent, or taken in, at now; by is how (agentSent, agentAcked, agentReconnect).
func (g *speechGate) told(now time.Time, by string) {
	if now.After(g.agent) {
		g.was = agentMove{g.agent, g.agentBy}
		g.agent, g.agentBy = now, by
	}
}

// movedBy is what moved the agent time to at, for the log: "" when it is not one of the last two (a handover is held to
// the agent time when the model made it, which may have moved once since).
func (g *speechGate) movedBy(at time.Time) string {
	switch {
	case at.IsZero():
		return ""
	case at.Equal(g.agent):
		return g.agentBy
	case at.Equal(g.was.at):
		return g.was.by
	}
	return ""
}

// openSince: the user has spoken since agent (the gate's agent time when the model acted), within gateWindow of now:
// a caption or a typed line, only a typed line when the app's audio echoes the model.
func (g *speechGate) openSince(agent, now time.Time) bool {
	words := g.user
	if g.echoes {
		words = g.typed
	}
	return !words.IsZero() && words.After(agent) && now.Sub(words) <= gateWindow
}

// lateWordsMost is how long after the gate refused a handover (unprompted) the user's late caption still sends it, as
// their resend would, when their voice was heard after the agent words and before the model acted (#33179; softGate,
// tracker.lateWords): the refusal is said only when none came by then.
var lateWordsMost = 5 * time.Second

// openedBy is what of the user's opened the gate since agent (openSince), for the log: a line they typed, else a
// caption.
func (g *speechGate) openedBy(agent, now time.Time) string {
	if !g.typed.IsZero() && g.typed.After(agent) && now.Sub(g.typed) <= gateWindow {
		return "typed line"
	}
	return "caption"
}

// heardSince: the user's own voice was heard since agent and by now (when the model acted: what it acts on was said
// before that), within gateWindow of it.
func (g *speechGate) heardSince(agent, now time.Time) bool {
	return !g.voice.IsZero() && g.voice.After(agent) && !g.voice.After(now) && now.Sub(g.voice) <= gateWindow
}

// explain is what the gate's decision on a handover went by, for the log (times and sources, never words): from when
// the model acted (acted; at its agent time then), the agent's words and what moved the agent time there, and the
// user's last caption, typed line and own voice (voice: as heardSince had it when the model acted), each with whether
// it counted and why not, as openSince (at now) and heardSince (at acted) count them.
func (g *speechGate) explain(at, acted, now, voice time.Time) string {
	agent := "none"
	if !at.IsZero() {
		agent = fromHandover(at, acted)
		if by := g.movedBy(at); by != "" {
			agent += " (" + by + ")"
		}
	}
	return "from the handover: agent words " + agent +
		", caption " + g.wordsLog(g.caption, at, now, acted, g.echoes) +
		", typed line " + g.wordsLog(g.typed, at, now, acted, false) +
		", own voice " + voiceLog(voice, at, acted)
}

// wordsLog is a caption's or typed line's time from acted and whether it counted for openSince at now (echoes: a
// caption while the app records without echo cancellation).
func (g *speechGate) wordsLog(words, at, now, acted time.Time, echoes bool) string {
	if words.IsZero() {
		return "none"
	}
	excluded := ""
	if echoes {
		excluded = "no echo cancellation"
	}
	return fromHandover(words, acted) + " (" + counted(excluded, !words.After(at), false, now.Sub(words) > gateWindow) + ")"
}

// voiceLog is the user's own voice's time (voice, as it was when the model acted) from acted and whether it counted
// for heardSince at acted.
func voiceLog(voice, at, acted time.Time) string {
	if voice.IsZero() {
		return "none"
	}
	return fromHandover(voice, acted) + " (" + counted("", !voice.After(at), voice.After(acted), acted.Sub(voice) > gateWindow) + ")"
}

// counted says whether the user's words counted, or the first reason they did not: excluded (not "": what keeps
// them out), not after the agent words, after the handover, older than gateWindow.
func counted(excluded string, beforeAgent, late, old bool) string {
	switch {
	case excluded != "":
		return "not counted: " + excluded
	case beforeAgent:
		return "not counted: not after the agent words"
	case late:
		return "not counted: after the handover"
	case old:
		return "not counted: over " + gateWindow.String() + " old"
	}
	return "counted"
}

// fromHandover is t from when the model acted, for the log: "1.2s before", "300ms after", "at it".
func fromHandover(t, acted time.Time) string {
	switch d := t.Sub(acted); {
	case d < 0:
		return logDur(-d).String() + " before"
	case d > 0:
		return logDur(d).String() + " after"
	}
	return "at it"
}

var (
	// spokeVoice is how long the user's own voice is them speaking: a one-syllable answer has 240–320 ms; a cough less.
	spokeVoice = 200 * time.Millisecond
	// echoTail is how long after the model's play end the app's audio may still have its speech in it: the network's
	// delay, and the app's buffers unless it reports its playout (not measured on a phone yet).
	echoTail = 500 * time.Millisecond
)

// ownVoice is the user's voice in the app's audio as the user-speech gate counts it (under conversation.mu): a stretch
// of it (gaps up to bargeGap), all of it heard echoTail or more after the model's speech played out.
type ownVoice struct{ run barge }

// add takes a frame of length d, voiced or not, arrived at now while the model's speech plays out at playEnd: whether
// the user has been speaking for spokeVoice by it. A voiced frame inside the echo tail ends the stretch.
func (o *ownVoice) add(now time.Time, voiced bool, d time.Duration, playEnd time.Time) bool {
	if voiced && now.Before(playEnd.Add(echoTail)) {
		o.run = barge{}
		return false
	}
	return o.run.add(voiced, d) >= spokeVoice
}

// The insertion gate (docs/assistant/voice.md "Context for the fast layer" rule 3, its times from docs/lessons/voice.md "Recommended constants"): what
// the extension says to the model by itself (a say: a result whose call is gone, a card waiting on the user) waits
// until
//   - the user has been quiet for userQuiet, by the energy of the app's audio: their caption comes 1.2–1.4 s after
//     they stop, whole, too late to tell; a say sent while they talk is swallowed (lessons row 3);
//   - the model's own speech has played out for speechQuiet: its play end is added up from the audio's length (it
//     comes 9–10 times faster than it plays), or taken from the app's playout reports (pacing.report);
//   - the model's last handover is replyAudioIn old: the reply it hands over in (its acknowledgement, 4–5 s) has its
//     audio in by then, and the say waits for it to play out (playEnd), not a fixed 3 s (delegationQuiet, #33179).
// A delegation's own answer (its one commentary) waits for the user to be quiet and the model's speech to have played
// out (no margin; a standard upstream may let one cut the model off), and replyAudioIn after the last handover, so an
// answer ready at once (a status: 0.1–0.3 s) does not beat the audio of the reply the model handed over in. On the
// measured service none of this costs time: it holds a commentary that long anyway (lessons row 3). A tool's result on
// its call is not held.
//
// The user's voice holds nothing for ever: the app's level can stay over voiceRMS with nobody talking (a TV, echo
// residue), so a voiced frame must also be well over the noise floor (noiseFloor), and past answerHoldMost (an answer)
// or sayHoldMost (a say) from when it was queued the user's voice no longer holds it. The model's speech always ends.

var (
	userQuiet    = 1200 * time.Millisecond
	speechQuiet  = 1500 * time.Millisecond
	replyAudioIn = time.Second
	// captionQuiet: an open caption of the user's with no more of it this long is their line done (the services send
	// no end of a user's line).
	captionQuiet = 1200 * time.Millisecond
	// answerHoldMost and sayHoldMost: the longest the user's voice holds back a delegation's answer (the model and the
	// user wait for it) and a say.
	answerHoldMost = 4 * time.Second
	sayHoldMost    = 15 * time.Second
)

// voiceRMS is the level of a frame of the app's audio that has the user's voice in it (about -40 dBFS, lessons
// "Timeline"); a muted app sends zeros.
const voiceRMS = 300

const (
	// floorSeconds is how far back the noise floor looks.
	floorSeconds = 6
	// floorMargin is how many times the floor's level a frame needs to have a voice in it (about 6 dB).
	floorMargin = 2
)

// pacing is what the insertion gate goes by (under conversation.mu).
type pacing struct {
	voice      time.Time // the app's audio last had the user's voice in it
	voiceStart time.Time // when the current/most recent stretch of the user's voice began
	playEnd    time.Time // when what the model said so far has played out
	delegated  time.Time // the model last handed something over (a delegation, a function call)
	floor      noiseFloor
	est        time.Time // playEnd from the audio's length alone, whatever the app reports
	out        playout   // the reply the app plays (feature playout, docs/assistant/voice.md 3.2)
}

// playout: a reply's id (reply{start}), its audio sent to the app, what the app said it played of it (heard; told once
// it did), whether it was cut off, and what of the reply before it was still to play when it began at (carry: it plays
// first, so the app reports none of this one heard until it has). playoutSlack: the furthest a report moves playEnd past
// est (the app holds up to 3.5 s).
type playout struct {
	id                 int
	sent, heard, carry time.Duration
	at                 time.Time
	told, cut          bool
}

const playoutSlack = 4 * time.Second

// begin starts the next reply at now (openReply). drop: the app drops what it has not played (a cut, a hold, a lost
// upstream), so the estimate starts again from now too.
func (p *pacing) begin(now time.Time) {
	p.out = playout{id: p.out.id + 1, carry: max(0, p.playEnd.Sub(now)), at: now}
}
func (p *pacing) drop(now time.Time) { p.playEnd, p.est, p.out.cut = now, now, true }

// report is the app's word at now that it played played of reply id: another reply's says nothing, a cut one's only
// what was heard; else playEnd is when the rest (and what of the reply before it is left) plays out, at most est+slack.
func (p *pacing) report(now time.Time, id int, played time.Duration) {
	if id == 0 || id != p.out.id || played < 0 {
		return
	}
	p.out.heard, p.out.told = max(p.out.heard, min(played, p.out.sent)), true
	if rest, most := p.out.sent-p.out.heard, p.est.Add(playoutSlack); !p.out.cut {
		if p.out.heard == 0 {
			rest += max(0, p.out.carry-now.Sub(p.out.at))
		}
		if p.playEnd = now.Add(rest); p.playEnd.After(most) {
			p.playEnd = most
		}
	}
}

// played adds a piece of the model's audio, n bytes of PCM16 at rate, arrived at now.
func (p *pacing) played(now time.Time, n, rate int) {
	if rate <= 0 || n <= 0 {
		return
	}
	d := time.Duration(n/2) * time.Second / time.Duration(rate)
	p.playEnd, p.est, p.out.sent = latest(p.playEnd, now).Add(d), latest(p.est, now).Add(d), p.out.sent+d
}

// heard takes a frame of the app's audio, of mean square ms, arrived at now: whether it has the user's voice in it
// (over voiceRMS, and floorMargin times over the noise floor).
func (p *pacing) heard(now time.Time, ms float64) bool {
	floor := p.floor.add(now, ms)
	if ms <= voiceRMS*voiceRMS || ms <= floorMargin*floorMargin*floor {
		return false
	}
	if p.voice.IsZero() || now.Sub(p.voice) > userQuiet {
		p.voiceStart = now
	}
	p.voice = now
	return true
}

// readyAt is when something queued at queued may go: said (a say), or as a delegation's answer.
func (p *pacing) readyAt(say bool, queued time.Time) time.Time {
	most := answerHoldMost
	if say {
		most = sayHoldMost
	}
	user := p.voice.Add(userQuiet)
	if limit := queued.Add(most); user.After(limit) {
		user = limit
	}
	if !say {
		return latest(user, p.playEnd, p.delegated.Add(replyAudioIn))
	}
	return latest(user, p.playEnd.Add(speechQuiet), p.delegated.Add(replyAudioIn))
}

func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// noiseFloor is the app's audio at its quietest lately: the lowest frame of each of the last floorSeconds seconds.
// Speech has gaps between its words and phrases that fall to the room's level; a steady noise (a TV, a car, echo
// residue) does not fall below its own.
type noiseFloor struct {
	sec [floorSeconds]int64   // which second (Unix) each slot is of
	low [floorSeconds]float64 // the lowest mean square of a frame in it
	set [floorSeconds]bool    // whether each slot has received a frame
}

// add takes a frame of mean square ms at now and returns the floor's level (a mean square): the lowest of the slots,
// 0 until each of the last floorSeconds seconds had a frame (a call just begun, a gap in the audio).
func (f *noiseFloor) add(now time.Time, ms float64) float64 {
	s := now.Unix()
	i := int(((s % floorSeconds) + floorSeconds) % floorSeconds)
	if !f.set[i] || f.sec[i] != s {
		f.sec[i], f.low[i], f.set[i] = s, ms, true
	} else if ms < f.low[i] {
		f.low[i] = ms
	}
	level := f.low[i]
	for k := range floorSeconds {
		if !f.set[k] || s < f.sec[k] || s-f.sec[k] >= floorSeconds {
			return 0
		}
		level = min(level, f.low[k])
	}
	return level
}

// meanSquare is the mean square of a frame of PCM16 (little-endian).
func meanSquare(pcm []byte) float64 {
	n := len(pcm) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		v := float64(int16(uint16(pcm[2*i]) | uint16(pcm[2*i+1])<<8))
		sum += v * v
	}
	return sum / float64(n)
}

// Barging in (docs/assistant/voice.md "Context for the fast layer" rule 7, its numbers from docs/lessons/voice.md "Timeline" and "Suggested constants",
// protocol 2 only): the user talking over the model drops what it has not played yet (clear), as the upstream says. The
// measured service stops the model by itself when the user cuts in for real (0.64 s and longer stopped it, a 0.43 s
// "mm-hm" did not) and says so (response.incomplete): clear follows that, at once. An upstream that never says when its
// replies start, end or are cut off gets the energy rule instead: the app's audio has had the user's voice in it for
// bargeMin in a row (gaps between words up to bargeGap) while the model's speech still plays (its computed play end).
// Not by the caption (1.2 s after the user stops), a list of backchannel words, nor the model's own 0.8 s to stop
// (its abandoned answer is mostly in the app already). A long backchannel (0.7 s) cuts the answer too, as it does the
// measured model's.
//
// The model's next reply is not dropped with the rest: its audio comes 1.2–1.3 s after the user stops, before the
// 1.5 s pause that ends a drop otherwise (lessons "Timeline"). Audio once they have been quiet replyAfterVoice, after a
// pause of cutGap in what came (the dropped answer comes in one burst), is that reply.
//
// With streaming TTS the rule stays armed while the speech plays (session_app.go cutIn). The phone's echo canceller has
// not settled when playing starts, and the app gathers the voice's bursts, so it plays up to a few seconds after the
// extension sent it (#28961): a stretch that begins in the first ttsEchoSettle of the app's TTS speech cuts only once
// the service heard the user too (their caption or the model's next reply within bargeConfirm; its own interruption
// cuts at once) or it lasts bargeSettling. Other stretches cut at bargeMin, as before.
//
// With echo cancellation said on (echo_cancellation: true, #33179) bargeMinAEC and ttsEchoSettleAEC apply, and the rule
// also runs on an upstream that signals its interruptions: it clears first; response.incomplete only ends the reply.
var (
	bargeMin        = 500 * time.Millisecond
	bargeMinAEC     = 300 * time.Millisecond
	bargeGap        = 120 * time.Millisecond
	replyAfterVoice = 700 * time.Millisecond
	cutGap          = 400 * time.Millisecond
	// ttsEchoSettle: the app's gathering (up to 3.5 s on iOS once a voice ran dry) and about 2 s for the echo canceller
	// to settle on the voice, from when the extension sent the first of it.
	ttsEchoSettle = 4 * time.Second
	// ttsEchoSettleAEC: the same with echo cancellation said on: only the canceller's own convergence, under a second.
	ttsEchoSettleAEC = time.Second
	// bargeSettling: voice that long is the user talking, echo cancelled or not.
	bargeSettling = 1500 * time.Millisecond
	// bargeConfirm: the measured service begins its reply 0.9 s and captions the user 1.2–1.4 s after they stop
	// (docs/lessons/voice.md "Timeline").
	bargeConfirm = 2 * time.Second
)

// barge is the user's voice in the app's audio as the energy rule counts it: a stretch of it, by the audio's own
// length (frames come in bursts over the network), not by when they arrived.
type barge struct {
	voiced time.Duration // the stretch so far, its short gaps included
	gap    time.Duration // the audio without a voice since its last voiced frame
}

// add takes a frame of length d, voiced or not, and returns the stretch the user has been talking for.
func (b *barge) add(voiced bool, d time.Duration) time.Duration {
	switch {
	case voiced:
		b.voiced += b.gap + d
		b.gap = 0
	case b.voiced > 0:
		if b.gap += d; b.gap > bargeGap {
			*b = barge{}
		}
	}
	return b.voiced
}

// prioHeartbeat is a heartbeat's place in what waits for the insertion gate (sentWords.prio, then oldest first): after
// everything else (results are 0; a card waiting on the user, #3504, goes before them), and dropped once it is stale.
const prioHeartbeat = -1
