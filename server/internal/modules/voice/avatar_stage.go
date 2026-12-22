package voice

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/coder/websocket"
)

// A call's avatar stage (docs/assistant/voice.md "Avatar", #29340): a live talking-head avatar after the call's speech.
// While the avatar is live each reply's PCM (the TTS bridge's frames, or the upstream's own audio) goes only to the
// avatar, one lk.audio_stream per reply, and what the call counts as played is counted as the avatar's audio is relayed
// to the app (speakOut). Its video goes to the app's video socket (GET /avatar/ws). Whenever the avatar cannot speak a
// reply in time the call speaks it as before: a call without the avatar is the call it always was.
//
// Everything here is under conversation.mu, but the avatar session's network work (avatarSender) and the video
// socket's writes (avatarVideoOut), which never wait on it.

// The stage's timings (variables for tests).
var (
	avatarCreateMost     = 10 * time.Second        // creating the room, joining it and the dialect's start, together
	avatarFirstVideoMost = 5 * time.Second         // from the join to the session's first video frame
	avatarAnswerMost     = 1500 * time.Millisecond // a reply's push (or its turn at the avatar) to its first audio back
	avatarDrain          = 300 * time.Millisecond  // lk.playback_finished to the reply's end: its last audio is on its way
	avatarClearAckMost   = 2 * time.Second         // lk.clear_buffer to its answer: what is begun meanwhile waits at most this
	avatarKeyEvery       = 200 * time.Millisecond  // keyframe requests at most this often
	avatarRetryAfter     = 5 * time.Minute         // a wake this soon after a session that did not start does not try again
)

// The avatar's states (the avatar frame, ready.avatar).
const (
	avatarStarting = "starting"
	avatarLive     = "live"
	avatarOff      = "off"
)

// Why the avatar went off (the avatar frame's reason).
const (
	avatarCreateFailed  = "create_failed"
	avatarCreateTimeout = "create_timeout"
	avatarJoinFailed    = "join_failed"
	avatarNoVideo       = "no_video"
	avatarLost          = "lost"
	avatarPaused        = "paused"
)

// avatarAsk is start.avatar: the codecs the app takes.
type avatarAsk struct {
	Video []string `json:"video"`
	Audio []string `json:"audio"`
}

// takes: the app takes what the extension relays (H.264 video, Opus audio).
func (a *avatarAsk) takes() bool {
	return a != nil && slices.Contains(a.Video, "h264") && slices.Contains(a.Audio, "opus")
}

// avatarStage is a call's avatar (conversation.av, nil unless the call negotiated it).
type avatarStage struct {
	token   string // names the call's video socket (ready.avatar.token)
	state   string
	reason  string
	session int // the current session; a callback of an earlier one is dropped
	dialing bool
	cancel  context.CancelFunc // cancels the dial under way, for an app that stops showing the avatar meanwhile
	link    avatarLink
	send    *avatarSender
	joined  time.Time
	video1  bool // the session's first video frame came
	first   *time.Timer
	// gen is the last reply generation begun; cut the watermark (no audio of a generation ≤ cut is relayed).
	gen, cut uint32
	// clearing is the clear whose answer is awaited (avatarClearSend; 0: none), sent at clearAt, given up on by
	// clearTimer; clears numbers them. Until its answer whatever the avatar says or sends is the cleared replies', and
	// a reply begun meanwhile waits here (avatarTurn.waiting). Video frames carry tail (the cut generation; 0 after a
	// fallback) until the answer and avatarDrain after it (tailUntil): the avatar sends on the media it had queued.
	clearing, clears   uint64
	clearAt, tailUntil time.Time
	clearTimer         *time.Timer
	tail               uint32
	// turns are the replies pushed and not over at the avatar, oldest first; cur is the one whose audio is relayed (its
	// window is open; turns[0]). up is the upstream's reply being pushed (a call without TTS), upRoute where that reply
	// is spoken (avatarRouteAvatar, avatarRouteVoice; "" before it is decided, once per reply), upLast its last audio.
	turns   []*avatarTurn
	cur     *avatarTurn
	up      *avatarTurn
	upRoute string
	upLast  time.Time
	// startedSeen: the avatar sends lk.playback_started (a reply's window then opens only on it).
	startedSeen bool
	// relaying: the open reply is the avatar's (its log line says "avatar audio").
	relaying bool
	view     bool            // the app shows the video (avatar_view)
	out      *avatarVideoOut // the app's video socket
	// viewSaid: an avatar_view came (apps send their first after ready, after the call's first session started);
	// viewWhileOff: the last one came while the avatar was off (apps stop showing an avatar that is off, and say again
	// once it starts), so it says nothing of the page once the avatar is starting again (avatar_instructions.go,
	// avatarHidden).
	viewSaid, viewWhileOff bool
	// lastKey is when a keyframe was last asked for; keyOwed: none came since.
	lastKey time.Time
	keyOwed bool
	// failedAt: the last session that did not start (a wake within avatarRetryAfter does not try again).
	failedAt time.Time
	// poster is the poster's version the app was last told (ready.avatar, the avatar frame; "" none): a new one sends
	// the avatar frame again (avatar_poster.go).
	poster string
	// video is the video's size the app was last told (ready.avatar, the avatar frame; zero: none); said is the size the
	// last session that started said it sends (zero: it did not say); setting is avatar_video's <W>x<H> (zero: none).
	video, said, setting avatarVideoSize
	// ctl is what the current session's service declared it takes (avatar_controls.go; zero: nothing, and nothing is
	// sent); ctlOff: it answered that it takes no controls (RPC error 1400), so none go to it any more; ctlSent: when
	// the control messages of the last second went (at most avatarCtlPerSecond); asked: when the model last sent it an
	// expression the user asked for (avatar_expression; zero: none), which the rule's next one does not replace.
	ctl     avatarControls
	ctlOff  bool
	ctlSent []time.Time
	asked   time.Time
	// listenSent: when the hybrid listener's motions of the last second went, on a quota of their own
	// (listenMotionsPerSecond, avatar_listen.go), so they never take the replies'.
	listenSent []time.Time
	// upLead is the opening of the upstream's reply under way, as its caption says it (a call without TTS whose
	// service marks its replies), and upTag the expression tag its caption opened with ("" none), read for its
	// expression (avatar_expression.go); upLeadDone: enough of it came.
	upLead, upTag string
	upLeadDone    bool
}

// avatarTurn is one reply pushed to the avatar.
type avatarTurn struct {
	gen   uint32
	tts   uint64 // its TTS bridge turn; 0: the upstream's own audio
	rate  int
	first time.Time // its first push
	// pushed is how many bytes went to the avatar; held is what of it the call keeps until its first audio comes back,
	// to play it as PCM if it does not.
	pushed   int
	held     [][]byte
	waiting  bool      // begun while a clear's answer was awaited: none of it went to the avatar yet (held has it all)
	ended    bool      // its stream was closed (all of it was pushed, or a clear)
	done     bool      // its source has no more of it (the TTS turn or the upstream's reply is over)
	started  time.Time // the avatar's lk.playback_started for it
	window   time.Time // its window opened (reply{start}): at its lk.playback_started, or its first audio
	heard    time.Time // its first audio relayed: from then on it is not played as PCM
	finished time.Time // the avatar's lk.playback_finished
	answer   *time.Timer
	drain    *time.Timer
	// expr is the expression chosen for it, sent right before its stream opens (avatarOpenTurn); exprSet: it was chosen
	// (or none was), once.
	expr    string
	exprSet bool
	// For its log line.
	firstVideo            time.Time
	frames, dropped       int
	pushAudio, pushTook   time.Duration
	pushedLogged, settled bool
}

// newAvatarStage is the stage of a call that negotiated the avatar; setting is avatar_video's <W>x<H> (zero: none).
func newAvatarStage(setting avatarVideoSize) *avatarStage {
	return &avatarStage{token: randomHex(16), state: avatarStarting, setting: setting}
}

// expected is the video's size the app lays out by before its first frame: what the last session that started said it
// sends, else the setting's <W>x<H>; zero when neither says (the app then lays out by the decoded frames, and assumes
// a square before the first).
func (a *avatarStage) expected() avatarVideoSize {
	if a.said.known() {
		return a.said
	}
	return a.setting
}

// randomHex is n random bytes in hex.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// readyFrame is ready.avatar, with poster, the poster's version ("" none), and the video's expected size when known.
func (a *avatarStage) readyFrame(poster string) map[string]any {
	f := map[string]any{"state": a.state, "token": a.token}
	if a.state == avatarOff && a.reason != "" {
		f["reason"] = a.reason
	}
	if a.poster = poster; poster != "" {
		f["poster"] = poster
	}
	if a.video = a.expected(); a.video.known() {
		f["video"] = a.video.frame()
	}
	return f
}

// Where the upstream's reply under way is spoken (a call without TTS: avatarStage.upRoute).
const (
	avatarRouteAvatar = "avatar"
	avatarRouteVoice  = "voice"
)

// avatarLive: the avatar's session is live (mu held): a reply pushed to it now is spoken.
func (c *conversation) avatarLive() bool {
	return c.av != nil && c.av.state == avatarLive && c.av.send != nil
}

// avatarRoutes: a reply that begins now is spoken by the avatar (mu held): it is live, and the app shows it or has not
// said it does not (avatarHidden). A hidden avatar still takes a reply while it is speaking one, which queues behind it
// there as before: voice sent now would reach the app ahead of the avatar's audio still to come. The first reply that
// begins once it is quiet is voice, and its session ends then (avatarQuietHidden).
func (c *conversation) avatarRoutes() bool {
	return c.avatarLive() && (!c.avatarHidden() || c.avatarSpeaking())
}

// avatarHidden: the app said it does not show the avatar (mu held): its last avatar_view said off, and not only because
// the avatar itself was off then (apps stop showing an avatar that is off and say again once it starts, so that off says
// nothing of the owner's choice). No avatar_view yet is not hidden: the apps send their first after ready, and the
// iPhone app none until it shows the video, so a call that starts without it cannot be told from one that shows it,
// and goes on as it always did (docs/assistant/voice.md 5.13).
func (c *conversation) avatarHidden() bool {
	a := c.av
	return a != nil && a.viewSaid && !a.view && !a.viewWhileOff
}

// avatarQuietHidden ends the session of an avatar the app does not show once it has nothing more to say (mu held): a dial
// under way is cancelled, and the replies from now on are voice. The app is told the avatar is starting, not off: the
// apps ask for its video only while it is not off, and say avatar_view on when they show it again, which dials a new
// session (avatarView).
func (c *conversation) avatarQuietHidden() {
	a := c.av
	if a == nil || !c.avatarHidden() || (!a.dialing && a.send == nil) || c.avatarSpeaking() {
		return
	}
	if a.dialing {
		c.logf("avatar: session %d stopped while starting: the app does not show the avatar", a.session)
	} else {
		c.logf("avatar: session %d ended: the app does not show the avatar; voice from now on", a.session)
	}
	if a.cancel != nil {
		a.cancel()
	}
	c.avatarStopLocked("", true)
	c.avatarState(avatarStarting, "")
}

// avatarUpGap: with no turn-end signal from the service, this long without its audio ends a reply (a call without TTS).
var avatarUpGap = 1500 * time.Millisecond

// avatarUpReply: the upstream begins a reply (evReply, a call without TTS; mu held). The reply before it is all pushed;
// this one is spoken by the avatar if it is live now, else as PCM in its reply frames as before. Decided once: a reply
// does not move to the avatar half way.
func (c *conversation) avatarUpReply(now time.Time) {
	a := c.av
	c.avatarEnd(0)
	a.upLead, a.upTag, a.upLeadDone = "", "", false
	if c.avatarRoutes() {
		a.upRoute = avatarRouteAvatar
		return
	}
	a.upRoute = avatarRouteVoice
	c.openReply(now)
}

// avatarUpAudio takes a piece of the upstream's own audio (a call without TTS; mu held): true when it went to the
// avatar. A reply's route is decided at its evReply or its first audio; with no turn-end signal from the service a
// quiet gap of avatarUpGap ends a reply. The avatar going away mid-reply sends the rest as PCM, inside a reply frame
// when the service marks its replies.
func (c *conversation) avatarUpAudio(now time.Time, pcm []byte) bool {
	a := c.av
	if !c.turnsEnd && a.upRoute != "" && now.Sub(a.upLast) > avatarUpGap {
		c.avatarEnd(0)
		a.upRoute = ""
	}
	a.upLast = now
	if a.upRoute == "" {
		a.upRoute = avatarRouteVoice
		if c.avatarRoutes() {
			a.upRoute = avatarRouteAvatar
		}
	}
	if a.upRoute == avatarRouteAvatar {
		if c.avatarPush(0, pcm, now) {
			return true
		}
		a.upRoute = avatarRouteVoice
	}
	if c.turnsEnd && c.replying && !c.replyOpen {
		c.openReply(now)
	}
	return false
}

// avatarSpeaking: a reply pushed to the avatar is not over yet (mu held): the barge-in rule stays armed for it.
func (c *conversation) avatarSpeaking() bool {
	return c.av != nil && (c.av.cur != nil || len(c.av.turns) > 0)
}

// avatarHeard: the reply the avatar is speaking has had audio relayed (mu held).
func (c *conversation) avatarHeard() bool {
	return c.av != nil && c.av.cur != nil && !c.av.cur.heard.IsZero()
}

// avatarState sets the avatar's state and, once the app has its ready, tells it (mu held).
func (c *conversation) avatarState(state, reason string) {
	a := c.av
	if state != avatarOff {
		reason = ""
	}
	if a.state == state && a.reason == reason {
		return
	}
	a.state, a.reason = state, reason
	c.avatarTellLocked() // the upstream session is told whether its face is seen (avatar_instructions.go)
	if !c.started {
		return // ready says it
	}
	c.sendApp(c.avatarFrame())
}

// avatarFrame is the avatar frame of the state as it is, with the poster's version as it is now and the video's
// expected size when known (mu held).
func (c *conversation) avatarFrame() map[string]any {
	a := c.av
	f := map[string]any{"type": "avatar", "state": a.state}
	if a.reason != "" {
		f["reason"] = a.reason
	}
	if a.poster = c.pl.posters.version(); a.poster != "" {
		f["poster"] = a.poster
	}
	if a.video = a.expected(); a.video.known() {
		f["video"] = a.video.frame()
	}
	return f
}

// avatarBeginLocked starts an avatar session in the background (mu held): at the call's start, in parallel with the
// upstream's connect, again at a wake, and when the app shows the avatar again after it said it did not (avatarView).
// A wake while the app does not show it dials nothing: the avatar is starting as far as the app knows, so that the app
// says when it shows it.
func (c *conversation) avatarBeginLocked() {
	a := c.av
	if a == nil || c.closed || a.dialing || a.send != nil || (!a.failedAt.IsZero() && time.Since(a.failedAt) < avatarRetryAfter) {
		return
	}
	if c.avatarHidden() {
		c.avatarState(avatarStarting, "")
		return
	}
	a.session++
	s := a.session
	a.dialing, a.video1, a.startedSeen = true, false, false
	c.avatarState(avatarStarting, "")
	ep := c.pl.cfg.Avatar()
	rate := ttsDefaultRate // the upstream's own speech: its rate is not known before its first session
	switch {
	case c.tts != nil:
		rate = c.ttsOutRate
	case c.outRate > 0:
		rate = c.outRate // a wake: the app has played the upstream's rate since the call's ready
	}
	ev := c.avatarEventsFor(s)
	dial := c.pl.avatarDial
	ctx, cancel := context.WithTimeout(c.ctx, avatarCreateMost)
	a.cancel = cancel
	go func() {
		defer cancel()
		began := time.Now()
		link, err := dial(ctx, ep, rate, ev, c.logf)
		if err != nil && ctx.Err() == context.DeadlineExceeded {
			err = &avatarDialError{step: avatarStepCreate, err: context.DeadlineExceeded}
		}
		c.avatarJoined(s, began, link, ev, err)
	}()
}

// avatarJoined takes the session the dialer opened (or why it did not).
func (c *conversation) avatarJoined(s int, began time.Time, link avatarLink, ev avatarEvents, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.av
	if c.closed || a.session != s { // the call ended, or its avatar was stopped meanwhile
		if link != nil {
			go link.close()
		}
		return
	}
	a.dialing, a.cancel = false, nil
	took := logDur(time.Since(began))
	if err != nil {
		reason := avatarCreateFailed
		var de *avatarDialError
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			reason = avatarCreateTimeout
		case errors.As(err, &de) && de.step != avatarStepCreate:
			reason = avatarJoinFailed
		}
		c.logf("avatar: session %d did not start after %v (%s): %v", s, took, reason, err)
		a.failedAt = time.Now()
		if link != nil {
			go link.close()
		}
		c.avatarState(avatarOff, reason)
		return
	}
	a.link, a.send, a.joined = link, newAvatarSender(link, ev, c.logf), time.Now()
	a.first = time.AfterFunc(avatarFirstVideoMost, func() { c.avatarNoVideo(s) })
	sends := ""
	if a.said = link.videoSize(); a.said.known() {
		sends = ", video " + a.said.String()
	}
	c.logf("avatar: session %d joined in %v%s", s, took, sends)
	c.avatarCtlJoined(s, link)
	c.listenMaybeOpenLocked("the avatar's session is up") // hybrid listening, when the call may have it (avatar_listen.go)
	if c.started && a.expected() != a.video {
		c.sendApp(c.avatarFrame()) // the size the app lays out by, before the session's first frame: the state is unchanged
	}
}

// avatarEventsFor are session s's callbacks.
func (c *conversation) avatarEventsFor(s int) avatarEvents {
	return avatarEvents{
		started:  func() { c.avatarStarted(s) },
		finished: func(pos time.Duration, interrupted bool) { c.avatarFinished(s, pos, interrupted) },
		audio:    func(pkt []byte, pts, dur time.Duration) { c.avatarAudio(s, pkt, pts, dur) },
		video:    func(au []byte, key bool, pts time.Duration) { c.avatarVideo(s, au, key, pts) },
		gone:     func(why string) { c.avatarGone(s, why) },
		pushed:   func(t *avatarTurn, audio, took time.Duration) { c.avatarPushed(t, audio, took) },
		cleared:  func(k uint64, answered bool) { c.avatarCleared(s, k, answered) },
	}
}

// avatarCurrent: session s is the call's current one, up (mu held).
func (c *conversation) avatarCurrent(s int) bool {
	return !c.closed && c.av != nil && c.av.session == s && c.av.send != nil
}

// avatarStopLocked ends the current session (mu held), saying why to the app unless reason is "" (the call ends).
// flush: the replies it had not begun to play are played as PCM, and a reply's TTS turn still going is spoken as
// before from now on (the avatar went away mid-call); without it they are dropped (the call pauses or ends, and its
// TTS was cancelled).
func (c *conversation) avatarStopLocked(reason string, flush bool) {
	a := c.av
	if a == nil {
		return
	}
	// Nothing would show a listener's motions (avatar_listen.go).
	c.listenCloseLocked("the avatar's session ended")
	a.session++ // its callbacks are stale from now
	a.dialing, a.video1, a.cancel = false, false, nil
	if a.first != nil {
		a.first.Stop()
		a.first = nil
	}
	now := time.Now()
	turns := a.turns
	cur := a.cur
	a.turns, a.cur, a.up, a.upRoute = nil, nil, nil, ""
	// What the clear and the video waited for was this session's.
	if a.clearTimer != nil {
		a.clearTimer.Stop()
	}
	a.clearing, a.clearTimer, a.tail, a.tailUntil, a.clearAt = 0, nil, 0, time.Time{}, time.Time{}
	a.keyOwed, a.lastKey = false, time.Time{}
	// The next session declares its own controls.
	a.ctl, a.ctlOff, a.ctlSent, a.listenSent, a.asked = avatarControls{}, false, nil, nil, time.Time{}
	outcome := "dropped" // the call pauses or ends
	if flush {
		outcome = "the avatar went away"
	}
	for _, t := range turns {
		t.stopTimers()
		if t == cur && (!flush || !t.heard.IsZero()) { // one begun and not heard yet is spoken as PCM, below
			c.avatarTurnLog(t, now, outcome)
			if flush {
				if tt := c.ttsTurnLocked(t.tts); tt != nil && t.tts != 0 {
					tt.avatar, tt.opened = false, false // the rest of it is spoken as before, in a reply of its own
				} else if t.tts == 0 && !t.done {
					a.upRoute = avatarRouteVoice // as is the rest of the upstream's reply
				}
			}
			c.closeReply(true)
			continue
		}
		if flush {
			c.avatarFallBack(now, t, outcome)
		} else {
			c.avatarTurnLog(t, now, outcome)
		}
	}
	if a.send != nil {
		a.send.add(avatarOp{kind: opClose})
		a.send, a.link = nil, nil
	}
	if reason != "" {
		c.avatarState(avatarOff, reason)
	}
}

// avatarNoVideo: session s has shown no video avatarFirstVideoMost after its join.
func (c *conversation) avatarNoVideo(s int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.avatarCurrent(s) || c.av.video1 {
		return
	}
	c.logf("avatar: session %d sent no video %v after its join: voice only", s, avatarFirstVideoMost)
	c.av.failedAt = time.Now()
	c.avatarStopLocked(avatarNoVideo, true)
}

// avatarGone: session s's avatar or room went away.
func (c *conversation) avatarGone(s int, why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.avatarCurrent(s) {
		return
	}
	c.logf("avatar: session %d ended: %s; voice only", s, why)
	c.avatarStopLocked(avatarLost, true)
}

// turnFor is the reply pushed for TTS turn tts, or the upstream's reply being pushed (tts 0).
func (a *avatarStage) turnFor(tts uint64) *avatarTurn {
	if tts == 0 {
		return a.up
	}
	for _, t := range a.turns {
		if t.tts == tts {
			return t
		}
	}
	return nil
}

// avatarPush sends a reply's PCM (of TTS turn tts, or the upstream's reply: 0) to the avatar (mu held); false when
// the avatar is not live, and the PCM is to be played as before.
func (c *conversation) avatarPush(tts uint64, pcm []byte, now time.Time) bool {
	if !c.avatarLive() || len(pcm) == 0 {
		return false
	}
	a := c.av
	t := a.turnFor(tts)
	if t != nil && t.ended {
		return false // its stream is closed: nothing more goes to it
	}
	if t == nil {
		a.gen++
		t = &avatarTurn{gen: a.gen, tts: tts, rate: c.outRate, first: now, waiting: a.clearing != 0}
		a.turns = append(a.turns, t)
		if tts == 0 {
			a.up = t
		}
		c.avatarExpressNew(t)
		if !t.waiting {
			c.avatarOpenTurn(t)
		}
	}
	b := bytes.Clone(pcm)
	t.held = append(t.held, b)
	t.pushed += len(b)
	if !t.waiting {
		a.send.add(avatarOp{kind: opWrite, turn: t, pcm: b})
	}
	c.avatarArm()
	return true
}

// avatarEnd: all of the reply's PCM (TTS turn tts, or the upstream's reply: 0) was pushed (mu held): its stream closes,
// and the avatar plays it out.
func (c *conversation) avatarEnd(tts uint64) {
	a := c.av
	if a == nil {
		return
	}
	t := a.turnFor(tts)
	if tts == 0 {
		a.up = nil
	}
	if t == nil || t.done {
		return
	}
	t.done = true
	if t.ended {
		return
	}
	t.ended = true
	if a.send != nil && !t.waiting {
		a.send.add(avatarOp{kind: opEnd, turn: t})
	}
}

// avatarArm starts the first-audio check of the reply that is next at the avatar, once it has audio and nothing plays
// before it (mu held): a reply queued behind a long one is not late while that one plays, nor one waiting for a
// clear's answer (its check starts when it goes, at the answer). Its window may be open already
// (lk.playback_started came): the check is for its audio.
func (c *conversation) avatarArm() {
	a := c.av
	if len(a.turns) == 0 || a.clearing != 0 {
		return
	}
	h := a.turns[0]
	if (a.cur != nil && a.cur != h) || h.answer != nil || !h.heard.IsZero() || h.pushed == 0 {
		return
	}
	s := a.session
	h.answer = time.AfterFunc(avatarAnswerMost, func() { c.avatarUnanswered(s, h) })
}

// avatarUnanswered: reply t had no audio back avatarAnswerMost after it could start: it, and what was pushed after it,
// is cleared at the avatar and played as PCM. The next reply goes to the avatar again.
func (c *conversation) avatarUnanswered(s int, t *avatarTurn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.av
	if !c.avatarCurrent(s) || len(a.turns) == 0 || a.turns[0] != t || (a.cur != nil && a.cur != t) || !t.heard.IsZero() {
		return
	}
	c.logf("avatar turn %d: no audio back %v after it could start: voice for it", t.gen, avatarAnswerMost)
	c.avatarClear(time.Now(), true)
}

// avatarClear cuts every reply not over at the avatar (mu held): the watermark goes up to the last generation begun,
// their streams close and lk.clear_buffer follows them (avatarClearSend). fallback (a reply the avatar did not answer):
// they are played as PCM; otherwise (an interrupt: the app drops what it has) they are dropped, and video frames carry
// the cut generation until the clear is over. Replies that waited for an earlier clear's answer never reached the
// avatar: they need no clear of their own.
func (c *conversation) avatarClear(now time.Time, fallback bool) {
	a := c.av
	turns := a.turns
	a.turns, a.cur, a.up = nil, nil, nil
	if !fallback {
		a.upRoute = "" // the next reply decides again (the rest of this one is dropped)
	}
	if len(turns) == 0 {
		c.avatarQuietHidden()
		return
	}
	a.cut = a.gen
	sent := false
	for _, t := range turns {
		t.stopTimers()
		if t.waiting {
			continue
		}
		sent = true
		if !t.ended {
			t.ended = true
			if a.send != nil {
				a.send.add(avatarOp{kind: opEnd, turn: t})
			}
		}
	}
	switch {
	case !fallback:
		a.tail = a.gen
	case sent:
		a.tail = 0 // a fallback's replies played nothing the app shows; an earlier interrupt's tail ends here too
	}
	if sent {
		c.avatarClearSend(now)
	}
	for _, t := range turns {
		t.waiting = false
		if fallback {
			c.avatarFallBack(now, t, "voice instead")
		} else {
			c.avatarTurnLog(t, now, "cut")
		}
	}
	c.avatarQuietHidden()
}

// avatarClearSend sends lk.clear_buffer after the cut replies' streams (mu held) and waits for its answer, which the
// avatar sends once it has cleared, after everything it said of the cut replies: until it comes, what the avatar says
// and sends is theirs, and a reply begun meanwhile waits here, so that nothing of it is taken for theirs.
func (c *conversation) avatarClearSend(now time.Time) {
	a := c.av
	if a.send == nil {
		return
	}
	a.clears++
	a.clearing, a.clearAt, a.tailUntil = a.clears, now, time.Time{}
	if a.clearTimer != nil {
		a.clearTimer.Stop()
	}
	s, k := a.session, a.clearing
	a.clearTimer = time.AfterFunc(avatarClearAckMost, func() { c.avatarCleared(s, k, false) })
	a.send.add(avatarOp{kind: opClear, clear: k})
}

// avatarCleared: the avatar answered clear k of session s (answered), or its answer did not come in avatarClearAckMost
// or will not come. Answered, the replies that waited go to the avatar now, their first-audio check from now; else
// they are played as PCM (none of them reached the avatar) and the next reply tries the avatar again.
func (c *conversation) avatarCleared(s int, k uint64, answered bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.av
	if !c.avatarCurrent(s) || a.clearing != k {
		return
	}
	now := time.Now()
	waited := logDur(now.Sub(a.clearAt))
	a.clearing = 0
	if a.clearTimer != nil {
		a.clearTimer.Stop()
		a.clearTimer = nil
	}
	turns := a.turns
	if !answered {
		c.logf("avatar: lk.clear_buffer had no answer after %v: voice for the %d replies after it", waited, len(turns))
		a.tail, a.tailUntil = 0, time.Time{}
		a.turns, a.up = nil, nil
		for _, t := range turns {
			t.waiting, t.ended = false, true
			c.avatarFallBack(now, t, "voice instead")
		}
		c.avatarQuietHidden()
		return
	}
	c.logf("avatar: lk.clear_buffer answered in %v", waited)
	a.tailUntil = now.Add(avatarDrain) // the media the avatar had queued for the cut replies is still on its way
	for _, t := range turns {
		if !t.waiting {
			continue // they all waited; one that went already must not go twice
		}
		t.waiting, t.first = false, now
		c.avatarOpenTurn(t)
		for _, b := range t.held {
			a.send.add(avatarOp{kind: opWrite, turn: t, pcm: b})
		}
		if t.ended {
			a.send.add(avatarOp{kind: opEnd, turn: t})
		}
	}
	c.avatarArm()
}

// avatarFallBack plays reply t's PCM held so far as before, and makes the rest of it go the same way (mu held). A reply
// whose window opened (its lk.playback_started came, no audio after it) goes on as PCM inside the reply already begun.
func (c *conversation) avatarFallBack(now time.Time, t *avatarTurn, why string) {
	var tt *ttsCallTurn
	inWindow := !t.window.IsZero() && c.replyOpen // its reply{start} went: it goes on as PCM in that reply
	if inWindow {
		c.av.relaying = false
	}
	if t.tts != 0 {
		if tt = c.ttsTurnLocked(t.tts); tt != nil {
			tt.avatar = false // its next frames are spoken as before
			if inWindow {
				tt.opened = true
			}
		}
	} else if !t.done {
		c.av.upRoute = avatarRouteVoice
	}
	for _, pcm := range t.held {
		c.speakDirectLocked(tt, pcm, now)
	}
	t.held = nil
	if (t.tts != 0 && tt == nil) || (t.tts == 0 && (t.done || !c.turnsEnd)) {
		// The reply had all its audio: its end is now. So is one begun on an upstream that marks no turn ends: the rest
		// of it comes as PCM without reply frames, and nothing else would end it.
		c.closeReply(false)
	}
	c.avatarTurnLog(t, now, why)
}

// speakDirectLocked plays one piece of PCM of a reply the avatar did not speak (mu held), as a TTS frame or the
// upstream's audio would have been, without waiting for room in the app's queue (a full one drops it).
func (c *conversation) speakDirectLocked(tt *ttsCallTurn, pcm []byte, now time.Time) {
	if tt != nil {
		if !tt.opened {
			tt.opened = true
			c.openReply(firstNonZero(tt.startedAt, now))
		}
		tt.voiced = true
		c.ttsCutAt = time.Time{}
	} else if !c.replyOpen && (c.tts != nil || c.turnsEnd) {
		c.openReply(now) // an upstream that marks no replies gets no reply frames for its audio, as before
	}
	c.speakOut(now, len(pcm), !now.Before(c.pace.playEnd))
	select {
	case c.out <- outFrame{audio: pcm}:
	default:
		c.logf("avatar: the app's queue is full: %v of voice dropped", logDur(pcmDuration(len(pcm), c.outRate)))
	}
}

func firstNonZero(t, or time.Time) time.Time {
	if t.IsZero() {
		return or
	}
	return t
}

// clearApp tells the app to drop the speech it has not played (mu held). On a call that negotiated the avatar the
// avatar is cut first, and the frame says the last generation begun (docs/assistant/voice.md "Avatar").
func (c *conversation) clearApp() {
	c.pace.out.cut = true // a playout report of it says only what was heard
	if c.av == nil {
		c.sendApp(map[string]any{"type": "clear"})
		return
	}
	c.avatarClear(time.Now(), false)
	c.sendApp(map[string]any{"type": "clear", "gen": c.av.gen})
}

// avatarStarted is the avatar's lk.playback_started: the reply next in line began to play.
func (c *conversation) avatarStarted(s int) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.avatarCurrent(s) {
		return
	}
	a := c.av
	first := !a.startedSeen
	a.startedSeen = true
	if a.clearing != 0 {
		return // a cleared reply's: the clear's answer has not come
	}
	if first && a.cur != nil && a.cur.started.IsZero() {
		a.cur.started = now // the reply whose window its audio opened
		return
	}
	for _, t := range a.turns {
		if t.started.IsZero() {
			t.started = now
			break
		}
	}
	if a.cur == nil {
		c.avatarWindowOpen(now, false)
	}
}

// avatarFinished is the avatar's lk.playback_finished.
func (c *conversation) avatarFinished(s int, _ time.Duration, interrupted bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.avatarCurrent(s) {
		return
	}
	a := c.av
	if interrupted || a.clearing != 0 {
		// A clear's (the avatar stopped a reply it cleared; it may say so after its answer), or a cleared reply's end
		// on its way before the answer: never the end of a reply after them.
		return
	}
	t := a.cur
	if t == nil || !t.finished.IsZero() {
		t = nil
		for _, x := range a.turns {
			if !x.started.IsZero() && x.finished.IsZero() {
				t = x
				break
			}
		}
	}
	if t == nil {
		return
	}
	t.finished = now
	if t != a.cur {
		if a.cur != nil {
			return // a short one behind the reply still draining: its own drain starts as its window opens
		}
		// It played nothing that came here: the user heard none of it. It and what follows it are spoken as before.
		c.logf("avatar turn %d: finished with no audio relayed: voice for it", t.gen)
		c.avatarClear(now, true)
		return
	}
	t.drain = time.AfterFunc(avatarDrain, func() { c.avatarDrained(s, t) })
}

// avatarDrained: reply t's last audio has passed (avatarDrain after lk.playback_finished). One whose audio never came
// (the avatar says it played it, the user heard nothing) is spoken as before, with the replies after it.
func (c *conversation) avatarDrained(s int, t *avatarTurn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.avatarCurrent(s) || c.av.cur != t {
		return
	}
	now := time.Now()
	if t.heard.IsZero() {
		c.logf("avatar turn %d: finished with no audio relayed: voice for it", t.gen)
		c.avatarClear(now, true)
		return
	}
	c.avatarWindowEnd(now)
	c.avatarWindowOpen(now, false)
	c.avatarArm()
}

// avatarWindowOpen opens the relay window of the reply next at the avatar when it began to play (its
// lk.playback_started), or, from a service that does not send that, when audio that is not silence comes for it after
// a clear's tail (mu held). It sends reply{start}.
func (c *conversation) avatarWindowOpen(now time.Time, voiced bool) *avatarTurn {
	a := c.av
	if a.cur != nil || len(a.turns) == 0 {
		return a.cur
	}
	h := a.turns[0]
	if a.clearing != 0 || (h.started.IsZero() && (a.startedSeen || !voiced || h.pushed == 0 || now.Before(a.tailUntil))) {
		return nil // what comes before a clear's answer, and the media it had queued, is the cleared replies'
	}
	a.cur = h
	h.window = now
	c.openReply(now)
	a.relaying = true
	if !h.finished.IsZero() {
		s := a.session
		h.drain = time.AfterFunc(avatarDrain, func() { c.avatarDrained(s, h) })
	}
	return h
}

// avatarWindowEnd closes the open window (mu held): reply{end}.
func (c *conversation) avatarWindowEnd(now time.Time) {
	a := c.av
	t := a.cur
	if t == nil {
		return
	}
	a.cur = nil
	a.turns = slices.DeleteFunc(a.turns, func(x *avatarTurn) bool { return x == t })
	t.stopTimers()
	c.avatarTurnLog(t, now, "over")
	c.closeReply(false)
	c.avatarQuietHidden()
}

// avatarAudio relays one Opus packet of the avatar's audio: inside a reply's window only.
func (c *conversation) avatarAudio(s int, pkt []byte, pts, dur time.Duration) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.avatarCurrent(s) {
		return
	}
	a := c.av
	t := a.cur
	if t != nil && !t.finished.IsZero() && now.Sub(t.finished) >= avatarDrain {
		if t.heard.IsZero() {
			c.logf("avatar turn %d: finished with no audio relayed: voice for it", t.gen)
			c.avatarClear(now, true)
			return
		}
		c.avatarWindowEnd(now)
		c.avatarArm() // the next reply's first-audio check, as avatarDrained would start it
		t = nil
	}
	if t == nil {
		if t = c.avatarWindowOpen(now, len(pkt) > opusSilentMost); t == nil {
			return // between replies: nothing (no idle or comfort noise)
		}
	}
	if t.gen <= a.cut {
		return
	}
	first := t.heard.IsZero()
	if first {
		t.heard = now
		if t.answer != nil {
			t.answer.Stop()
			t.answer = nil
		}
		t.held = nil
	}
	// The speech starts (the barge-in rule's settle window) at the reply's first audio only: its packets come at real
	// time, and a gap between them (jitter, the encoder's silence) is not a new start (gate.go "Barging in").
	c.speakOut(now, pcmBytes(dur, c.outRate), first)
	select {
	case c.out <- outFrame{audio: opusFrame(t.gen, pts, pkt), typed: true}:
	default:
		t.dropped++ // the app's socket is stuck: audio is not queued without bound
	}
}

// avatarVideo takes one access unit of the avatar's video: its first makes the avatar live; it goes to the app's
// video socket while the app shows it.
func (c *conversation) avatarVideo(s int, au []byte, key bool, pts time.Duration) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.avatarCurrent(s) {
		return
	}
	a := c.av
	if !a.video1 {
		a.video1 = true
		if a.first != nil {
			a.first.Stop()
			a.first = nil
		}
		c.logf("avatar: session %d first video %v after its join", s, logDur(now.Sub(a.joined)))
		c.avatarState(avatarLive, "")
		c.avatarRun(now)
	}
	if key {
		a.keyOwed = false
	}
	var gen uint32
	switch {
	case a.cur != nil:
		gen = a.cur.gen
		a.cur.frames++
		if a.cur.firstVideo.IsZero() {
			a.cur.firstVideo = now
		}
	case a.tail != 0 && (a.clearing != 0 || now.Before(a.tailUntil)):
		gen = a.tail
	}
	if a.out == nil || !a.view {
		return
	}
	if a.out.offer(gen, key, pts, au) {
		c.avatarKeyframe(now)
	}
}

// avatarRun starts a video run at the next keyframe when the app is to get video (mu held): a new socket, avatar_view
// on, the avatar live.
func (c *conversation) avatarRun(now time.Time) {
	a := c.av
	if a.out == nil || !a.view || a.state != avatarLive {
		return
	}
	a.out.restart()
	c.avatarKeyframe(now)
}

// avatarKeyframe asks the avatar's video for a keyframe (mu held): not again within avatarKeyEvery while the one
// asked for has not come (it serves every run waiting for it).
func (c *conversation) avatarKeyframe(now time.Time) {
	a := c.av
	if a.link == nil || (a.keyOwed && now.Sub(a.lastKey) < avatarKeyEvery) {
		return
	}
	a.lastKey, a.keyOwed = now, true
	go a.link.requestKeyframe()
}

// avatarView takes the app's avatar_view frame. The app stopping showing the avatar (avatarHidden) makes the next reply
// voice, and ends its session once it is quiet (avatarQuietHidden); showing it again dials a new one, which speaks from
// the first reply that begins once it is live. An off while the avatar is off keeps what the app said before it: it
// says nothing of the owner's choice.
func (c *conversation) avatarView(on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.av
	if a == nil {
		return
	}
	was := c.avatarHidden()
	a.viewSaid, a.viewWhileOff = true, a.state == avatarOff && !was
	if a.view != on {
		a.view = on
		c.avatarTellLocked()
		switch {
		case on:
			c.avatarRun(time.Now())
		case a.out != nil:
			a.out.restart() // what waits for the socket is not sent once the app stops showing the video
		}
	}
	if on {
		c.listenMaybeOpenLocked("the app shows the avatar") // hybrid listening (avatar_listen.go)
	} else {
		c.listenCloseLocked("the app stopped showing the avatar")
	}
	switch hidden := c.avatarHidden(); {
	case hidden && !was:
		c.avatarQuietHidden()
	case !hidden && was && a.state == avatarStarting && !a.dialing && a.send == nil:
		c.logf("avatar: the app shows the avatar again: a new session")
		c.avatarBeginLocked()
	}
}

// avatarAttach makes out the call's video socket (a newer one replaces the older); false when the call is over.
func (c *conversation) avatarAttach(out *avatarVideoOut) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	a := c.av
	if c.closed || a == nil {
		return false
	}
	if old := a.out; old != nil {
		old.close(websocket.StatusNormalClosure, "replaced")
	}
	a.out = out
	c.avatarRun(time.Now())
	return true
}

// avatarDetach: out, the call's video socket, closed.
func (c *conversation) avatarDetach(out *avatarVideoOut) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.av != nil && c.av.out == out {
		c.av.out = nil
	}
}

// avatarPushed: reply t's stream was written and closed, audio of it in took.
func (c *conversation) avatarPushed(t *avatarTurn, audio, took time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t.pushAudio, t.pushTook = audio, took
	if t.settled && !t.pushedLogged { // its line went before the sender had closed its stream
		t.pushedLogged = true
		c.logf("avatar turn %d: pushed %dms of audio in %dms", t.gen, durMS(audio), durMS(took))
	}
}

// avatarShutdown ends the stage with the call (mu held).
func (c *conversation) avatarShutdown() {
	a := c.av
	if a == nil {
		return
	}
	c.avatarStopLocked("", false)
	if a.out != nil {
		a.out.close(websocket.StatusNormalClosure, "voice session ended")
		a.out = nil
	}
	c.pl.avatarCalls.Delete(a.token)
}

func (t *avatarTurn) stopTimers() {
	if t.answer != nil {
		t.answer.Stop()
		t.answer = nil
	}
	if t.drain != nil {
		t.drain.Stop()
		t.drain = nil
	}
}

// avatarTurnLog is reply t's one line (docs/assistant/voice.md "Avatar", "Log"): numbers only, from its first push.
func (c *conversation) avatarTurnLog(t *avatarTurn, now time.Time, outcome string) {
	if t.settled {
		return
	}
	t.settled = true
	since := func(at time.Time) string {
		if at.IsZero() {
			return "-"
		}
		return fmt.Sprintf("+%dms", durMS(at.Sub(t.first)))
	}
	pushed := "-"
	if t.pushTook > 0 || t.pushAudio > 0 {
		t.pushedLogged = true
		pushed = fmt.Sprintf("%dms in %dms", durMS(t.pushAudio), durMS(t.pushTook))
	}
	videoDropped := 0
	if c.av != nil && c.av.out != nil {
		_, videoDropped = c.av.out.counts()
	}
	c.logf("avatar turn %d: first audio pushed 0, playback_started %s, first video %s, first audio relayed %s, "+
		"frames %d, dropped %d audio/%d video so far, pushed %s, lasted %dms, %s",
		t.gen, since(t.started), since(t.firstVideo), since(t.heard), t.frames, t.dropped, videoDropped, pushed,
		durMS(now.Sub(t.first)), outcome)
}
