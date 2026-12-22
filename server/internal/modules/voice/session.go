package voice

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// One voice conversation: the app's WebSocket on one side (docs/extensions/extensions.md "Voice"), a GPT-Live session on the other.
// The upstream session can drop mid-conversation: the app's socket stays open, shows "Reconnecting" and the
// conversation goes on in a new session told what was said so far.

// stableAfter is how long an upstream session holds before a drop of it no longer counts toward maxReconnects.
var stableAfter = time.Minute

// upWriteTimeout bounds one write to the upstream session. A session that stays connected but takes no frame this
// long (a hung service, a stalled jump host, a black-holed connection) counts as dropped: the WebSocket closes itself
// on the deadline, readUpstream sees it and lost reconnects. Without it a write waits on the call's own context,
// which only ends with the call, so the app hanging up was never read and the call never ended.
var upWriteTimeout = 10 * time.Second

const (
	maxReconnects = 3  // in a row: a session that held stableAfter starts the count over
	historyLines  = 40 // what a reconnected session is told was said
	recentLines   = 6  // what a handed-over task is sent with of the conversation
	startTimeout  = 25 * time.Second
	// What was sent with an event id and not acked this long is let go (a service that does not ack after all).
	unackedMost = 5 * time.Minute
	// A delegation the model makes while it also calls a tool for it (live dialect with tools) is only the tool's
	// envelope; one with no tool call this soon is work for the main conversation.
	toolCallWait = 2 * time.Second
	repliedMost  = 8 // the model's replies that were over a later word of them is checked against
)

type conversation struct {
	pl       *Plugin
	app      *websocket.Conn
	ctx      context.Context
	cancel   context.CancelFunc
	out      chan outFrame // to the app, in order (one writer)
	outSpace chan struct{} // signaled non-blockingly by writeApp when a slot frees up in out
	// role is the caller's (X-Persona-Role: full, extension; "" from a hub that does not say, taken as full) and lang
	// the language the hub answers it in ("" when not said: the hub's own).
	role string
	lang i18n.Lang
	// device is the credential the call came in on (X-Persona-Device; "" for the hub's own token), and live the call's
	// place among the calls going on now, for one bound to a conversation from a device (live_call.go; under mu).
	device string
	live   *liveCall
	runs   *tracker
	// version is the voice wire the app speaks: 1, or 2 when its start says so (docs/assistant/voice.md "Protocol changes"). target is
	// the conversation a protocol 2 call is bound to, fixed before ready; prep its binding, taken while the upstream
	// connects; resume the runs the app handed back (a call picked up again).
	version int
	target  *boundTarget
	prep    chan prepared
	resume  []resumeRun
	resumed bool // the app picked the call up again: its first session is told what was said
	wake    chan struct{}
	// toneConv is the conversation a protocol 2 call is bound to, as its tone card is read (tone.go; "" for protocol
	// 1), and toneLast what its last session read (under mu).
	toneConv string
	toneLast toneStyle
	// meeting: a meeting call (meeting.go), set by negotiate before anything else runs; nil for any other. Its fields
	// are under mu. dictation is an unbound, text-only session (dictation.go): it keeps protocol 1's internal shape so
	// no target, run, observation, suspension or hold path can run, while ready still negotiates protocol 2's features.
	meeting      *meetingCall
	outboundCall *outboundCallState
	dictation    bool
	// dictationPartial: session.started granted interim captions, so standard deltas are ignored in favor of them.
	dictationPartial bool
	// sendsAnyway: the app's start said speech_gate, true or false (#5904): it has Send Anyway for what the
	// user-speech gate held back, so such a handover with a task is kept for its resend and the model is told the
	// screen offers that. An app from before it says nothing and has no such button; a meeting call never has it
	// (meeting.go). Set before ready, under mu.
	sendsAnyway bool

	mu         sync.Mutex
	closed     bool
	closedCh   chan struct{} // closed once under mu when shutdown marks closed=true
	p          *Provider
	w          wire
	model      string // the provider's model id
	modelID    string // <provider>/<model>, what the app knows
	voice      string
	up         upLink
	gen        int // which upstream session: a reconnect makes a new one
	ready      bool
	started    bool // the app got its ready
	outRate    int
	reconnects int
	// wantTextOnly asks the upstream for text-only output (no output voice) when the dialect supports it and the
	// provider has not refused it (set before connect when external TTS speaks the call; unset by default).
	// textOnly records whether the current upstream session actually started with text-only output granted.
	wantTextOnly bool
	textOnly     bool
	// tts is the per-call streaming TTS bridge when the call's provider resolves a TTS endpoint (Config.TTSFor; tts_call.go).
	// ttsOutRate is the fixed output rate (16000 or 24000 Hz) announced in ready.output_rate for the whole call.
	// ttsLastGen / ttsCancelGen gate bridge callbacks under mu; ttsCurGen/ttsCurReply/ttsCurStart/ttsFedText
	// track the upstream reply currently feeding text; ttsDropText/ttsCutReply drop late deltas of a cut reply;
	// ttsTurns tracks active and queued turns in FIFO order for reply boundaries and silent-reply detection.
	tts             *ttsBridge
	ttsOutRate      int
	ttsLastGen      uint64
	ttsCancelGen    uint64
	ttsCurGen       uint64
	ttsReplyHadTurn bool
	ttsCurReply     string
	ttsCurStart     time.Time
	ttsFedText      string
	ttsDropText     bool
	ttsCutReply     string
	ttsCutAt        time.Time
	ttsTurns        []*ttsCallTurn
	ttsDone         *ttsCallTurn // the last turn spoken out, which the app may still be playing (tellHeardLocked)
	// down is the last session the service said it cannot serve (error upstream_unavailable, its model's backend is
	// down) with its words, clipped: it closes that session right after (docs/lessons/voice.md "Errors"), so the
	// session's loss is the service's, not the network's.
	down struct {
		session int // sessionNo; 0 none
		text    string
	}
	// toolless: its sessions declare no function tools, as its provider's service refused them (Provider.Tools unset,
	// #1420). Set once, never cleared; read without mu (toolSet).
	toolless atomic.Bool

	userSeq, asstSeq int
	user, asst       *line
	history          []heardLine // in the order it was said (place)
	sawTranscript    bool        // the service sends the model's speech as transcript deltas (text deltas are then the same words)
	dropAudio        bool        // the app interrupted: drop the rest of the answer
	lastAudio        time.Time
	delegations      map[string]int         // open delegation id -> the session (gen) it belongs to
	pending          map[string]*time.Timer // delegations waiting for their tool call
	tasks            int
	gate             speechGate
	unacked          map[string]*sentWords // what deliver sent with an event id, until the service acks or refuses it
	events           int                   // event ids given
	snap             *prompts.VoiceTarget  // what the voice model is told of the bound conversation
	snapWords        string                // what of the snapshot the session took in came from agents (agentWords)
	open             []openTask            // the runs not over yet (a new session is told what it waits for)
	pace             pacing                // what the insertion gate goes by (gate.go)
	queue            []*sentWords          // what waits for the insertion gate
	userAt           time.Time             // the user's open caption last grew
	connectedAt      time.Time             // the upstream session came up
	// tagCuts cut the expression tag the model's lines open with from their words, by the words' source (avatarTagged).
	tagCuts map[string]*avatarTagCut
	// kept is everything said in the call for its archive (archive.go, #13249), only with archive_machine set;
	// keptDropped counts the lines past archiveLinesMost.
	kept                   []keptLine
	keptDropped, keptBytes int
	// askCur is the card the tracker asks by voice (asks.go), askTold whether the model was told it: from then on what
	// it hands over is the card's answer. askGen is the upstream session (gen) it was last told it in.
	// askConfirmCard / askReadback* bind medium-risk confirmation to this card id and require the owner's speech
	// to start strictly after the read-back reply finishes (reply-end), cleared whenever the card changes.
	askCur             string
	askTold            bool
	askGen             int
	askConfirmCard     string
	askReadbackSentAt  time.Time
	askReadbackReplied bool
	askReadbackDoneAt  time.Time
	// stopAt is when "Stop:" began to interrupt the bound conversation (zero: it did not, or that failed): a card
	// that goes from then on was closed by it (asks.go).
	stopAt time.Time

	barge barge // the user's voice over the model's speech (gate.go, protocol 2)
	// With TTS (gate.go "Barging in"): bargeFrom is when barge's stretch began; bargeHeld is when voice last came in a
	// stretch held back from cutting the speech in its first ttsEchoSettle (zero: none); ttsRunAt is when the app began
	// to play TTS speech with nothing of it left to play before.
	bargeFrom, bargeHeld, ttsRunAt time.Time
	// own is the user's own voice, clear of the model's speech, for the user-speech gate (gate.go).
	own ownVoice
	// cutAt: the energy rule cut the model off then (dropAudio); its reply to the user comes once they are quiet.
	cutAt time.Time
	// signals: the service says when the model's replies start, end and are cut off (the measured one's
	// response.event): a cut-in is its to tell (evInterrupted), not the energy rule's. replied are its last replies
	// that were over (completed) before such a word of theirs came.
	signals bool
	replied []string
	// aec: the app said it records with echo cancellation (echo_cancellation: true at start or in audio_capabilities;
	// absent is not said, and counts as neither this nor gate.echoes): the energy rule cuts in sooner and also on an
	// upstream that signals (gate.go "Barging in", #33179).
	aec bool
	// reply is the model's reply under way (evReply's id) and replyVoiced whether audio of it came; silent are its last
	// replies that were over without any: replies that only called a tool, whose user caption the measured service
	// holds until that call's result (#5790).
	reply        string
	replyVoiced  bool
	silencedTurn bool // current turn chose remain_silent: drop any late audio/text until next turn
	silent       []string
	// replying: a reply is under way (evReply until evTurnEnd). A response.create sent then is refused
	// (conversation_already_has_active_response, realtime dialect): sendUp holds it back as createOwed and sends it once
	// the reply is over. replyOpen tracks whether a protocol 2 reply{start} has been sent without its matching end;
	// replyAudio measures each reply's upstream audio arrival for the call log (reply_audio.go, #14932).
	replying, createOwed bool
	replyOpen            bool
	replyAudio           replyAudio
	// sus is the call's pausing of its upstream while its conversation works (suspend.go, protocol 2).
	sus suspension
	// log is what the call's log counts, and its id (calllog.go).
	log callLog
	// asked is the protocol the app's start asked for (the log: an extension's call gets 1 whatever it asks).
	asked int
	// tail are the model's lines after the user's last line in the app, oldest first (protocol 2): a user's caption
	// that comes after the model began to answer it goes before them (placeUser, #5673).
	tail []shownLine
	// turnsEnd: the service says when the model's turn is over (evTurnEnd, or evReply, whose replies end with one): a
	// line of the model's ends by that, not by a late caption of the user's (#5673).
	turnsEnd bool
	// owed is the answer the model owes the user, and modelAt when it last spoke, wrote a caption, handed something
	// over or called a function (nudge.go).
	owed    owedAnswer
	modelAt time.Time
	// talkIgnored: a talk frame came on a call that is not a meeting call, and was logged (meeting.go).
	talkIgnored bool
	// holdIgnored: a hold frame came on a call that takes none (protocol 1, a meeting call), and was logged (suspend.go).
	holdIgnored bool
	// av is the call's avatar stage when its start asked for one and the extension has one (avatar_stage.go; nil
	// otherwise, and nothing of it then runs). typed: the call negotiated it, so every binary frame to the app starts
	// with its type byte (writeApp); set before ready, never cleared.
	av    *avatarStage
	typed atomic.Bool
	// faceTold is what the current upstream session was told of the avatar's face (avatar_instructions.go); faceTellMu
	// keeps the updates to it one at a time, in order.
	faceTold   avatarTold
	faceTellMu sync.Mutex
	// snapTold is what the current upstream session of a bound call was told as it started, for the snapshot told
	// again after a result (snapshot_refresh.go, #33179); snapOwed: a session whose service takes nothing in quietly
	// (the live dialect) gets the new snapshot with its next commentary.
	snapTold snapTold
	snapOwed bool
	// ls is the call's hybrid listening: its listen-only session and what it counts (avatar_listen.go, #33626).
	ls avatarListen
}

type outFrame struct {
	text  []byte
	audio []byte
	// typed: audio already starts with its type byte (the avatar's Opus); otherwise it is PCM, which a call that
	// negotiated the avatar sends after avatarFramePCM.
	typed bool
	close *websocket.StatusCode
	done  bool // the conversation is over: stop after what was queued before
}

func (pl *Plugin) converse(ctx context.Context, app *websocket.Conn, role string, lang i18n.Lang, device string) {
	ctx, cancel := context.WithCancel(ctx)
	c := &conversation{pl: pl, app: app, ctx: ctx, cancel: cancel, out: make(chan outFrame, 2048), outSpace: make(chan struct{}, 1),
		closedCh: make(chan struct{}), role: role, lang: lang, device: device,
		delegations: map[string]int{}, pending: map[string]*time.Timer{}, unacked: map[string]*sentWords{}, version: 1,
		wake: make(chan struct{}, 1)}
	c.log.id, c.log.opened = pl.calls.Add(1), time.Now()
	c.logf("conversation opened (role %q)", role)
	pl.active.Add(1)
	defer pl.active.Add(-1)
	pl.open.Store(c, struct{}{})
	defer pl.open.Delete(c)
	writerDone, loopsDone := make(chan struct{}), make(chan struct{}, 2)
	go c.writeApp(writerDone)
	c.runs = newTracker(c, pl.link.listen())
	go func() { c.runs.loop(ctx); loopsDone <- struct{}{} }()
	go func() { c.speaker(); loopsDone <- struct{}{} }()
	defer func() {
		c.shutdown()
		// What is queued for the app (a fatal error, its close) goes out before the socket is dropped.
		select {
		case c.out <- outFrame{done: true}:
			select {
			case <-writerDone:
			case <-time.After(3 * time.Second):
			}
		case <-writerDone:
		case <-time.After(3 * time.Second):
		}
		cancel()
		<-writerDone
		_ = app.CloseNow()
		<-loopsDone // the conversation is over once its runs and what it says are (GET /health counts it till then)
		<-loopsDone
	}()
	if err := c.begin(); err != nil {
		c.logf("start failed after %v: %s", logDur(time.Since(c.log.opened)), failure(err))
		c.ending("start failed: " + firstNonEmpty(errCode(err), "no code"))
		var ce *codedError
		switch {
		case errors.Is(err, errNoUpstream):
			c.failCode(codeNoUpstream, "还没配实时语音服务：在 设置 › 扩展 › 实时语音 里填服务地址和 Key", true)
		case errors.Is(err, errNoLiveUpstream):
			c.failCode(codeNoUpstream, err.Error(), true)
		case errors.As(err, &ce):
			c.failCode(ce.code, ce.msg, true)
		default:
			code := upstreamCode(err)
			if c.dictation {
				code = firstNonEmpty(code, codeUpstreamFailed)
			}
			c.failCode(code, "语音会话没能建立："+err.Error(), true)
		}
		return
	}
	if c.meeting != nil && !c.meeting.continuous {
		go c.feedSilence(silenceTick) // between Talk spans the upstream hears silence (meeting.go)
	}
	go c.reportLive() // the calls going on now (live_call.go): until ctx ends
	c.readApp()
}

// writeApp is the only writer of the app's socket.
func (c *conversation) writeApp(done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-c.ctx.Done():
			return
		case f := <-c.out:
			if c.outSpace != nil {
				select {
				case c.outSpace <- struct{}{}:
				default:
				}
			}
			var err error
			switch {
			case f.done:
				return
			case f.close != nil:
				_ = c.app.Close(*f.close, "voice session ended")
				return
			case f.audio != nil:
				b := f.audio
				if !f.typed && c.typed.Load() {
					b = append([]byte{avatarFramePCM}, f.audio...)
				}
				err = c.app.Write(c.ctx, websocket.MessageBinary, b)
			default:
				err = c.app.Write(c.ctx, websocket.MessageText, f.text)
			}
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}

// sendApp queues a frame for the app (mu may be held).
func (c *conversation) sendApp(v any) {
	b, _ := json.Marshal(v)
	select {
	case c.out <- outFrame{text: b}:
	case <-c.ctx.Done():
	}
}

// failCode tells the app of an error with its code (docs/assistant/voice.md "Extension → app"), none when code is "".
func (c *conversation) failCode(code, msg string, fatal bool) {
	f := map[string]any{"type": "error", "message": msg, "fatal": fatal}
	if code != "" {
		f["code"] = code
	}
	c.sendApp(f)
	if fatal {
		c.logf("fatal error %s: the call ends", firstNonEmpty(code, "(no code)"))
		c.ending("fatal error " + firstNonEmpty(code, "(no code)"))
	} else {
		c.logf("told the app: error %s", firstNonEmpty(code, "(no code)"))
	}
	if fatal {
		code := websocket.StatusInternalError
		select {
		case c.out <- outFrame{close: &code}:
		case <-c.ctx.Done():
		}
	}
}

// begin reads the app's start and opens the upstream session.
func (c *conversation) begin() error {
	rctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
	typ, b, err := c.app.Read(rctx)
	cancel()
	if err != nil {
		return err
	}
	var start startFrame
	if typ != websocket.MessageText || json.Unmarshal(b, &start) != nil || start.Type != "start" {
		return errors.New("the first frame must be start")
	}
	if err := c.negotiate(&start); err != nil {
		return err
	}
	p, model, err := c.pl.cat.resolve(c.ctx, start.Model)
	gone := errors.Is(err, errNoProvider)
	if gone {
		// The app's model is of an upstream no longer configured (its address cleared, hub.json changed): the default
		// one, rather than no conversation.
		p, model, err = c.pl.cat.resolve(c.ctx, "")
	}
	if err != nil {
		return err
	}
	w := newWire(p.Dialect)
	if c.dictation {
		if _, ok := w.(liveWire); !ok {
			return errNoLiveUpstream // dictation uses the existing live-dialect text-only negotiation, not another protocol
		}
	}
	var ttsBridgeInst *ttsBridge
	var ttsOutRate int
	var resolvedVoice string
	var tts TTSEndpoint
	if !c.dictation {
		tts, err = c.pl.cfg.TTSFor(c.ctx, p)
		if err != nil {
			return err
		}
	}
	useTTS := tts.Configured()
	if useTTS {
		ttsOutRate = ttsCallOutputRate(tts)
		resolvedVoice = c.resolveTTSVoice(c.ctx, start.Voice, tts)
		ttsBridgeInst = c.newCallTTSBridge(tts, ttsOutRate)
	}
	c.mu.Lock()
	c.p, c.w, c.model, c.modelID = p, w, model, p.ID+"/"+model
	c.gate.echoes = start.EchoCancellation != nil && !*start.EchoCancellation
	c.aec = start.EchoCancellation != nil && *start.EchoCancellation
	// Only a full device's call turns the user-speech gate off: another extension's call is held to it (docs/assistant/voice.md "Permissions").
	// A meeting call keeps it on and has no Send Anyway (meeting.go): what it hands the room goes as the owner's words,
	// so only what the owner just said in Talk (or typed) does, never anything kept for a later tap.
	c.gate.off = start.SpeechGate != nil && !*start.SpeechGate && (c.role == "" || c.role == roleFull) && c.meeting == nil
	c.sendsAnyway = start.SpeechGate != nil && c.meeting == nil
	if useTTS {
		c.wantTextOnly = true
		c.tts = ttsBridgeInst
		c.ttsOutRate = ttsOutRate
		c.voice = resolvedVoice
	} else if voicePattern.MatchString(start.Voice) && !gone { // a voice of the other upstream's may not exist here
		c.voice = start.Voice
	}
	c.avatarBeginLocked() // in parallel with the upstream's connect (avatar_stage.go)
	c.mu.Unlock()
	c.logStart(&start, p)
	if err := c.connect(false); err != nil {
		return err
	}
	if gone {
		c.logf("model %q is gone: %s instead", start.Model, c.modelID)
		c.failCode(codeModelUnavailable, "选的模型 "+start.Model+" 已经不在了，这次用默认模型 "+c.modelID, false)
	}
	return nil
}

// negotiate reads what the app's start asks for: the protocol, the conversation to bind (protocol 2: its binding starts
// now, while the upstream connects), what it hands back of a call it picks up again. Another extension calling has
// protocol 1 only (docs/assistant/voice.md "Permissions"): the main conversation, never a target of its choosing.
func (c *conversation) negotiate(s *startFrame) error {
	c.asked = s.Protocol
	full := c.role == "" || c.role == roleFull
	if s.Target != nil && !full {
		return &codedError{code: codeTargetForbidden, msg: "别的扩展调来的语音只能交给 Persona 主对话，不能绑定对话"}
	}
	if s.Mode == modeDictation {
		if s.Protocol < 2 {
			return errors.New("dictation starts with protocol 2")
		}
		c.mu.Lock()
		c.dictation = true
		c.mu.Unlock()
		return nil // one unbound session: no target preparation, history, resume, meeting or call features
	}
	meeting := s.Mode == modeMeeting
	if meeting && (!full || s.Protocol < 2 || s.Target == nil || s.Target.MachineID == "" || s.Target.SessionID == "" ||
		s.RecordingID == "") {
		// A meeting call is protocol 2, bound to a recording's room: without them it cannot be checked to be one.
		return &codedError{code: codeNotMeetingRoom, msg: i18n.T(c.language(), "voice-meeting.not_meeting_room")}
	}
	if s.Mode == modeCall {
		if !full || s.Protocol < 2 || s.Target == nil || s.Target.MachineID == "" || s.Target.SessionID == "" || strings.TrimSpace(s.CallRef) == "" {
			return errors.New("outbound call mode starts with protocol 2, target, and call_id")
		}
		var pkt *outboundCallPacket
		if s.ContextPacket != nil {
			cp := *s.ContextPacket
			if cp.Call == "" {
				cp.Call = strings.TrimSpace(s.CallRef)
			}
			pkt = &cp
		}
		c.outboundCall = &outboundCallState{callRef: strings.TrimSpace(s.CallRef), packet: pkt}
	}
	if s.Protocol < 2 || !full {
		return nil // protocol 1: its frames, the main conversation
	}
	if s.Target == nil || s.Target.MachineID == "" || s.Target.SessionID == "" {
		return errors.New("protocol 2 starts with the conversation to bind (target)")
	}
	c.version = 2
	if !meeting && s.Avatar.takes() && c.pl.cfg.HasAvatar() {
		// The avatar stage (avatar_stage.go): from here on every binary frame to the app is typed.
		c.av = newAvatarStage(c.pl.cfg.Avatar().size)
		c.typed.Store(true)
		c.pl.avatarCalls.Store(c.av.token, c)
		c.pl.posters.refresh() // the avatar's poster as the service has it now, in the background (avatar_poster.go)
	}
	machine, session, recent := s.Target.MachineID, s.Target.SessionID, appRecent(c.language(), s.Recent)
	c.toneConv = session
	recording := ""
	if meeting {
		// The snapshot is the room's own turns, read from it: the app's recent may hold lines the room must not know
		// (the meeting page shows Just me beside the room).
		c.meeting, recording, recent = &meetingCall{
			recording:  s.RecordingID,
			continuous: s.Continuous,
			wakeNames:  cleanWakeNames(s.WakeNames),
		}, s.RecordingID, nil
	}
	c.prep = make(chan prepared, 1)
	go func() { c.prep <- c.prepare(c.ctx, machine, session, recent, recording) }()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.device != "" { // a call on one of the owner's devices: reported among the calls going on now (live_call.go)
		c.live = &liveCall{id: "voice-" + randomID(), device: c.device, machine: machine, session: session, started: c.log.opened}
	}
	for _, l := range historyOf(s.History) {
		c.history = append(c.history, heardLine{VoiceLine: l})
	}
	if s.Resume != nil {
		for _, r := range s.Resume.Runs {
			if r.ID == "" || !openState(r.State) || len(c.resume) == resumeMost {
				continue
			}
			c.resume = append(c.resume, r)
			c.open = append(c.open, openTask{id: r.ID, task: clipRunes(r.Task, taskMost), state: r.State})
		}
	}
	c.resumed = len(c.history) > 0 || len(c.resume) > 0
	return nil
}

// bind starts reading the bound conversation for a new upstream session, and returns what waits for it: the binding
// negotiate started (the first session), or a new snapshot of it (a new session after a drop or a pause: the last one
// is told again when it cannot be read). It is read while the upstream's socket connects (about 0.4 s on the measured
// service, docs/lessons/voice.md "Instructions size"), not after. online: its machine is connected, as far as the hub
// said.
func (c *conversation) bind(ctx context.Context) func() (online bool, err error) {
	if c.version < 2 {
		return func() (bool, error) { return true, nil }
	}
	if c.prep != nil {
		return func() (bool, error) {
			var p prepared
			select {
			case p = <-c.prep:
			case <-ctx.Done():
				return false, ctx.Err()
			}
			c.prep = nil
			if p.err != nil {
				return false, p.err
			}
			c.mu.Lock()
			c.target, c.snap = p.target, p.snap
			if c.meeting != nil && len(p.artifacts) > 0 && len(c.meeting.artifacts) == 0 {
				c.meeting.artifacts = p.artifacts
			}
			if c.outboundCall != nil && c.outboundCall.packet == nil && p.packet != nil {
				c.outboundCall.packet = p.packet
			}
			c.mu.Unlock()
			online := "online"
			if !p.online {
				online = "offline"
			}
			c.logf("bound: %s %s/%s, its machine %s", p.target.Kind, p.target.MachineID, p.target.SessionID, online)
			return p.online, nil
		}
	}
	snaps := make(chan *prompts.VoiceTarget, 1)
	go func() { snaps <- c.refreshSnapshot(ctx, c.target) }()
	return func() (bool, error) {
		select {
		case snap := <-snaps:
			if snap != nil {
				c.mu.Lock()
				c.snap = snap
				c.mu.Unlock()
			}
		case <-ctx.Done():
			return false, ctx.Err()
		}
		return true, nil
	}
}

// openTask is a run not over yet, as a new upstream session is told (instructions' Waiting), and its run frame's state.
type openTask struct{ id, task, state string }

// waiting are the tasks of the runs not over yet, oldest first (mu held).
func (c *conversation) waiting() []string {
	var out []string
	for _, o := range c.open {
		out = append(out, o.task)
	}
	return out
}

// setOpen records run id's task as not over yet, in state (task "": over).
func (c *conversation) setOpen(id, task, state string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.open = slices.DeleteFunc(c.open, func(o openTask) bool { return o.id == id })
	if task != "" {
		c.open = append(c.open, openTask{id: id, task: task, state: state})
	}
}

// roleFull is X-Persona-Role of a full device (and of the hub's own token).
const roleFull = "full"

// language is what the voice turn's prompts are written in: the caller's, else the hub's, else Chinese.
func (c *conversation) language() i18n.Lang {
	if c.lang != "" {
		return c.lang
	}
	if l := c.pl.link.language(); l != "" {
		return l
	}
	return i18n.ZhHans
}

// heard is when the call was last not quiet: the model's speech played out, the user's voice, a caption or a line of
// theirs (a heartbeat goes after a long quiet, docs/assistant/voice.md "Announcements").
func (c *conversation) heard() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return latest(c.pace.playEnd, c.pace.voice, c.gate.user, c.userAt)
}

// closedSignalLocked returns a channel closed once when shutdown marks the conversation closed (mu held).
func (c *conversation) closedSignalLocked() <-chan struct{} {
	if c.closedCh == nil {
		c.closedCh = make(chan struct{})
		if c.closed {
			close(c.closedCh)
		}
	}
	return c.closedCh
}

func (c *conversation) shutdown() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if c.closedCh != nil {
		close(c.closedCh)
	}
	tts := c.tts
	if tts != nil {
		c.cancelTTSLocked(false)
	}
	listened := c.listenEndLocked()
	c.avatarShutdown()
	c.cancelMeetingHoldingLocked()
	c.finishReplyAudio(true)
	up, w := c.up, c.w
	lines := callLines{user: c.userSeq, model: c.asstSeq, pauses: c.sus.pauses, holds: c.sus.holds, meeting: c.meeting.meetingLog()}
	for id, t := range c.pending {
		t.Stop()
		delete(c.pending, id)
	}
	archive := c.archive()
	c.mu.Unlock()
	if tts != nil {
		tts.Close()
	}
	if listened != "" {
		c.logf("%s", listened)
	}
	c.logf("conversation closed %s", c.summary(lines))
	if archive != nil {
		c.pl.startArchive(archive)
	}
	if up != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = writeJSON(ctx, up, w.close())
		cancel()
		_ = up.Close(websocket.StatusNormalClosure, "bye")
	}
}

// writeUp writes v to the upstream session up, waiting at most upWriteTimeout.
func (c *conversation) writeUp(up upLink, v any) error {
	ctx, cancel := context.WithTimeout(c.ctx, upWriteTimeout)
	defer cancel()
	return writeJSON(ctx, up, v)
}

func writeJSON(ctx context.Context, c interface {
	Write(context.Context, websocket.MessageType, []byte) error
}, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Write(ctx, websocket.MessageText, b)
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// originDevice returns the paired user device ID to attribute a live user-spoken delegation to,
// or "" when the call must not be attributed to an attended user device (another extension's call,
// dictation, master-token call without a device, pairing code, or a continuous meeting call that
// hears non-owner participants).
func (c *conversation) originDevice() string {
	if c == nil || c.role == roleExtension || c.dictation {
		return ""
	}
	if c.meeting != nil && c.meeting.continuous {
		return ""
	}
	dev := strings.TrimSpace(c.device)
	if dev == "" || strings.HasPrefix(dev, "pair_") || strings.HasPrefix(dev, "extension:") {
		return ""
	}
	return dev
}
