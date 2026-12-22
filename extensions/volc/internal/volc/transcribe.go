package volc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Meeting transcription (docs/assistant/meeting-minutes.md "The `transcription` extension point"; the Volcengine side
// in docs/extensions/volcengine-speech.md "Recognition"): one job per WebSocket from the manager, its audio in and its
// sentences out, in recording seconds. A live job streams to one session at a time of the two-pass endpoint: its
// interim text becomes `interim`, each sentence it marks definite a `sentence`. A session ends at a flush, a hole, a
// pause of a few seconds (the service ends a session that gets no packet for 8 s), after about 20 minutes, and when
// its socket drops (the next one replays the audio since its last sentence from the job's buffer). A replay job (the
// final pass, an extension's own audio) sends windows of about five minutes, cut at a pause, each to one session of
// the streaming-input endpoint, which answers once the window's audio ended; a window that fails is tried once more.
// Sentences go out in order: those of a session wait while an earlier one is still open. A sentence's times are the
// service's own (exact_times): session milliseconds mapped to recording seconds (sess.span), also past audio the
// session skipped.
//
// A replay job the manager asks for speakers (start.speakers, with a 2.0 model) sends the whole recording to one
// session of the streaming-input endpoint with speaker ids, so one set of ids holds for the meeting
// (docs/extensions/volcengine-speech.md "Speakers"). It reads each result as it comes; a definite sentence carries
// its id as speaker "<session>:<id>". A hole jumps ahead in the same session after a moment of silence. Windows are
// the job's own: one closes every five minutes of sentences, a stretch of more than 30 s without one is a window of
// its own, and a drop closes the open window where the next session starts. A session that drops is followed by one
// from the end of its last sentence, with ids of its own. A refused request is asked again without ssd_version, then
// without speakers; a failure with no progress since the last, or no sentence in the first minutes where the
// transcript of record has text, turns speakers off for the rest of the job, which then goes on in windows.

// replayGapTries: a window of a replay job with no transcript of record is tried this often before it is a gap (#8887).
const replayGapTries = 3

// Times a job keeps (variables: tests shorten them).
var (
	liveQuietEnd     = 3 * time.Second  // no audio this long: the session is finished
	liveRollover     = 20 * time.Minute // a session this long rolls over at the next pause
	liveRolloverMost = 25 * time.Minute // and at the latest here
	replayWindow     = 5 * time.Minute  // a final-pass window this long ends at the next pause
	replayWindowMost = 5*time.Minute + 30*time.Second
	readyWait        = 30 * time.Second // the contract's: ready within this of start
	usageEvery       = 30 * time.Second
	retryDelays      = []time.Duration{0, 2 * time.Second, 4 * time.Second}
	jobTick          = 100 * time.Millisecond

	speakerRing      = 15 * time.Minute // the audio a job with speakers holds to start a session again
	speakerGap       = 30 * time.Second // no sentence for longer: a window of its own
	speakerProbe     = 4 * time.Minute  // no sentence after this much audio, where the transcript of record has text: no speakers
	speakerFinalWait = time.Minute      // the final result, waited for while results keep coming
	speakerFinalMost = 3*time.Minute + 30*time.Second
	answerWait       = time.Minute // a session sent audio that answers nothing for this long: dropped
)

// liveSpeed: a burst of audio (the manager's backlog after ready) goes to the service at most this fast (a variable:
// tests send faster).
var liveSpeed = 2.0

const (
	ackEvery     = 5.0 // seconds of audio between acks
	paceAhead    = 1.0 // seconds a session may be sent ahead of its pace
	liveRingSecs = 60
	replayPause  = 0.5 // seconds of quiet a window ends at
	livePause    = 0.3 // seconds of quiet a session rolls over at
	holePad      = 3.0 // seconds of silence a session with speakers is sent before the audio after a hole
	setupKey     = "key"
	// setupKeyRejected: the point's own service refused the saved key (startupTest, a test or real use); another key
	// must be saved.
	setupKeyRejected = "key_rejected"
)

// speakerModel: the recognition model tells speakers apart (2.0; the service does not recommend 1.0 for it).
func speakerModel(model string) bool { return strings.HasPrefix(model, "volc.seedasr.") }

// serveTranscriptionInfo is GET /transcription/{cid}/info: {protocol, features, setup?}; setup "key" until a key is
// saved, "key_rejected" while recognition refuses it.
func (pl *Plugin) serveTranscriptionInfo(w http.ResponseWriter, r *http.Request) {
	if !pl.transcriptionCaller(w, r) {
		return
	}
	info := wire.TranscriptionInfo{Protocol: wire.TranscriptionProtocol,
		Features: []string{wire.TranscriptionLive, wire.TranscriptionReplay, wire.TranscriptionInterim, wire.TranscriptionExactTimes}}
	if speakerModel(pl.form.asrModel()) {
		info.Features = append(info.Features, wire.TranscriptionSpeakers)
	}
	switch {
	case !pl.cred.set():
		info.Setup = setupKey
	case pl.keyRejected(serviceASR):
		info.Setup = setupKeyRejected
	}
	writeJSON(w, http.StatusOK, info)
}

// serveTranscriptionWS is GET /transcription/{cid}/ws: one job per connection.
func (pl *Plugin) serveTranscriptionWS(w http.ResponseWriter, r *http.Request) {
	if !pl.transcriptionCaller(w, r) {
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}) // the extension's own socket
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	j := &job{pl: pl, id: pl.jobs.Add(1), c: c, ctx: ctx, cancel: cancel, began: time.Now(),
		in: make(chan inMsg, 64), evs: make(chan sessEv, 64), ups: make(chan dialed)}
	j.run()
}

// transcriptionCaller answers a request for another contribution (404, also while this one is switched off) or from
// an app (403: only the manager dials it; the apps' forward refuses these paths anyway).
func (pl *Plugin) transcriptionCaller(w http.ResponseWriter, r *http.Request) bool {
	if cid := r.PathValue("cid"); cid != TranscriptionContribution || !pl.on("transcription", cid) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such transcription contribution", "code": "not_found"})
		return false
	}
	return fullCaller(w, r)
}

type inMsg struct {
	text []byte
	bin  []byte
	err  error
}

// sess is one session of the service in a job.
type sess struct {
	s       *asrSession
	n       int
	why     string
	at      float64 // recording second of its first sample
	sentTo  float64 // audio sent up to here
	svc     float64 // seconds of audio the service was sent: its clock
	anchors []anchor
	until   float64 // its audio ends here (negative: the session audio goes to now)
	paceSvc float64 // svc when its pace began
	paceT   time.Time
	pad     float64 // seconds of silence still to send before the audio after a hole (sentTo is already past it)
	lastDef int     // ms: the end of its last sentence handed on
	dur     int     // ms the service says it heard
	sent    bool
	finish  bool
	done    bool
	closed  bool
	failed  bool
	tries   int
	queue   []wire.TranscriptionFrame
	final   *asrResult
	byT     time.Time // a finishing session not closed by then is closed
	byMost  time.Time // and with speakers, however long its results keep coming
	due     time.Time // a session to open again: when
	waitT   time.Time // when it was sent audio the service has not answered since (zero: answered)
	ask     asrAsk    // what it asked the service for besides the text
	said    bool      // with speakers: it handed on a sentence
}

func (ss *sess) end(pos float64) float64 {
	if ss.until >= 0 {
		return ss.until
	}
	return pos
}

// anchor: from the session's second svc on, its audio is recording second rec on. Audio the session skips without
// sending it (fallen out of the ring before it was sent) moves the two clocks apart; each skip adds one.
type anchor struct{ svc, rec float64 }

// moved records that the session was sent sent seconds of audio and its position is now to: a stretch not sent is a
// skip, an anchor.
func (ss *sess) moved(sent, to float64) {
	skipped := to - ss.sentTo - sent
	ss.svc += sent
	ss.sentTo = to
	if skipped > 0.0005 {
		ss.anchors = append(ss.anchors, anchor{svc: ss.svc, rec: to})
	}
}

// rec is the recording second of the session's millisecond ms. An anchor at ms belongs to what follows it, except for
// an end (end: the audio before the skip ends there).
func (ss *sess) rec(ms int, end bool) float64 {
	t := float64(ms) / 1000
	base, from := ss.at, 0.0
	for _, a := range ss.anchors { // within half a millisecond: the service counts whole ones
		if a.svc > t+0.0005 || end && a.svc >= t-0.0005 {
			break
		}
		base, from = a.rec, a.svc
	}
	return base + t - from
}

// span is an utterance's start and end in recording seconds; one that runs across a skip ends where the audio it
// began in does (never over the skipped stretch).
func (ss *sess) span(startMS, endMS int) (float64, float64) {
	start, end := ss.rec(startMS, false), ss.rec(endMS, true)
	t := float64(startMS) / 1000
	for _, a := range ss.anchors {
		if a.svc > t+0.0005 && a.svc < float64(endMS)/1000-0.0005 {
			end = ss.rec(int(math.Round(a.svc*1000)), true)
			break
		}
	}
	return start, max(end, start)
}

type sessEv struct {
	ss     *sess
	ev     asrEvent
	closed bool
}

type dialed struct {
	ss  *sess
	s   *asrSession
	err error
}

type job struct {
	pl     *Plugin
	id     int64
	c      *websocket.Conn
	ctx    context.Context
	cancel context.CancelFunc
	began  time.Time
	in     chan inMsg
	evs    chan sessEv
	ups    chan dialed
	dialWG sync.WaitGroup

	mode  string
	speed float64
	hot   []string
	model string // the recognition model, fixed for the job
	// A replay job with speakers (one session at a time, windows of its own): speakers until it is turned off,
	// ssd while the request carries ssd_version; the window being filled (from, its characters) and the end of the
	// last sentence handed on; why speakers are off, for the log.
	speakers, ssd     bool
	winFrom, prevEnd  float64
	winChars          int
	speakersOff       string
	repeated, noLabel bool // logged once: sentences sent again (result_type full), definite ones with no speaker id
	started           bool
	ready             bool
	ended             bool
	ring              ring
	q                 quiet
	inPos             float64 // where the next audio from the manager goes
	refs              []ref

	sessions  []*sess // open (dialing included), oldest first
	cur       *sess   // the one new audio goes to
	dialing   *sess
	tail      *sess // remaining non-speaker replay range queued after speaker downgrade
	n         int
	fails     int     // dials or drops in a row
	retry     []*sess // sessions to open again (their at, until and tries), each when its due passes, in failure order
	lastAudio time.Time
	lastAck   float64
	flushes   []float64
	usageAt   time.Time
	usedMS    int
	sentences int
	warnings  int
	interim   string
	fatal     *wire.TranscriptionFrame
}

type ref struct {
	from, to float64
	chars    int
}

// run is the job: one loop over the manager's frames, the sessions' results and a ticker. It writes every frame to
// the manager itself.
func (j *job) run() {
	// LIFO: cancel first so any in-flight dial exits, close opened sessions, then wait for dial goroutines.
	defer j.dialWG.Wait()
	defer j.closeAll()
	defer j.cancel()
	go j.read()
	tick := time.NewTicker(jobTick)
	defer tick.Stop()
	for {
		select {
		case m := <-j.in:
			if m.err != nil {
				j.logf("the manager closed the job (%s)", closeWhy(m.err))
				return
			}
			if m.bin != nil {
				j.onAudio(m.bin)
			} else {
				j.onFrame(m.text)
			}
		case e := <-j.evs:
			j.onEvent(e)
		case d := <-j.ups:
			j.onDialed(d)
		case <-tick.C:
			j.onTick()
		case <-j.ctx.Done():
			return
		}
		if j.fatal != nil {
			j.logf("ends: %s %s", j.fatal.Code, j.fatal.Message)
			_ = j.send(*j.fatal)
			j.c.Close(websocket.StatusNormalClosure, "")
			return
		}
		j.advanceTail()
		if j.ended && len(j.sessions) == 0 && j.dialing == nil && len(j.retry) == 0 && j.tail == nil {
			j.release()
			j.sendUsage()
			_ = j.send(wire.TranscriptionFrame{Type: wire.TFDone})
			j.logf("done after %v: %d sessions, %d sentences, %.1f s heard, %d warnings%s", since(j.began), j.n, j.sentences,
				float64(j.usedMS)/1000, j.warnings, j.speakersNote())
			j.c.Close(websocket.StatusNormalClosure, "")
			return
		}
	}
}

// speakersNote is what the job's log says of speakers at the end.
func (j *job) speakersNote() string {
	switch {
	case j.speakers:
		return ", speakers"
	case j.speakersOff != "":
		return ", no speakers (" + j.speakersOff + ")"
	}
	return ""
}

func (j *job) logf(format string, args ...any) {
	j.pl.logf("transcription %d: %s", j.id, fmt.Sprintf(format, args...))
}

func closeWhy(err error) string {
	if s := websocket.CloseStatus(err); s != -1 {
		return fmt.Sprintf("close %d", s)
	}
	return "socket ended"
}

func (j *job) read() {
	for {
		typ, b, err := j.c.Read(j.ctx)
		if err != nil {
			select {
			case j.in <- inMsg{err: err}:
			case <-j.ctx.Done():
			}
			return
		}
		m := inMsg{text: b}
		if typ == websocket.MessageBinary {
			m = inMsg{bin: b}
			if b == nil {
				m.bin = []byte{}
			}
		}
		select {
		case j.in <- m:
		case <-j.ctx.Done():
			return
		}
	}
}

func (j *job) send(f wire.TranscriptionFrame) error {
	b, _ := json.Marshal(f)
	ctx, cancel := context.WithTimeout(j.ctx, 10*time.Second)
	defer cancel()
	return j.c.Write(ctx, websocket.MessageText, b)
}

func (j *job) fail(code, msg string) {
	if j.fatal == nil {
		j.fatal = &wire.TranscriptionFrame{Type: wire.TFError, Code: code, Message: msg, Fatal: true}
	}
}

func (j *job) warn(code, msg string) {
	j.warnings++
	j.logf("warning %s: %s", code, msg)
	_ = j.send(wire.TranscriptionFrame{Type: wire.TFWarning, Code: code, Message: msg})
}

func (j *job) live() bool { return j.mode == wire.TranscriptionLive }

// onFrame handles one text frame of the manager's.
func (j *job) onFrame(raw []byte) {
	var f wire.TranscriptionFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		j.fail(wire.TEBadFrame, "a text frame that is not JSON")
		return
	}
	switch f.Type {
	case wire.TFStart:
		if j.started {
			return
		}
		j.onStart(f)
	case wire.TFSeek:
		if f.At == nil || *f.At < 0 {
			j.fail(wire.TEBadFrame, "a seek without at")
			return
		}
		j.onSeek(*f.At)
	case wire.TFFlush:
		j.flushes = append(j.flushes, j.ring.end())
		j.endCurrent()
		j.release()
	case wire.TFReference:
		if f.From != nil && f.To != nil && f.Text != nil {
			j.refs = append(j.refs, ref{from: *f.From, to: *f.To, chars: len([]rune(strings.TrimSpace(*f.Text)))})
		}
	case wire.TFEnd:
		j.ended = true
		if j.tail != nil && j.tail.until < 0 {
			j.tail.until = j.ring.end()
		}
		j.endCurrent()
		j.release()
	}
}

func (j *job) onStart(f wire.TranscriptionFrame) {
	j.started = true
	j.mode = wire.TranscriptionLive
	if f.Mode == wire.TranscriptionReplay {
		j.mode = wire.TranscriptionReplay
	}
	j.speed = liveSpeed
	if !j.live() {
		j.speed = max(f.Speed, 1)
	}
	at := 0.0
	if f.At != nil && *f.At > 0 {
		at = *f.At
	}
	j.inPos = at
	most := liveRingSecs * bytesPerSec
	if !j.live() {
		most = int(replayWindowMost.Seconds()+30) * bytesPerSec
	}
	j.ring = ring{at: at, most: most}
	j.hot = hotwords(f.Glossary, j.live())
	j.usageAt = time.Now()
	j.model = j.pl.form.asrModel()
	switch {
	case !f.Speakers || j.live():
	case !speakerModel(j.model):
		j.speakersOff = "the model does not tell speakers apart"
	default:
		j.speakers, j.ssd = true, true
		j.ring.most = int(speakerRing.Seconds()) * bytesPerSec
		j.winFrom, j.prevEnd = at, at
	}
	j.logf("%s at %.1f, language %s, %d glossary terms (%d as hotwords), model %s%s", j.mode, at, firstNonEmpty(f.Language, "-"),
		len(f.Glossary), len(j.hot), j.model, map[bool]string{true: ", speakers", false: ""}[j.speakers])
	if !j.pl.cred.set() {
		j.fail(wire.TENoUpstream, "no Volcengine key is saved")
		return
	}
	if !j.live() {
		j.ready = true
		features := []string{wire.TranscriptionReplay, wire.TranscriptionExactTimes}
		if j.speakers {
			features = append(features, wire.TranscriptionSpeakers)
		}
		_ = j.send(wire.TranscriptionFrame{Type: wire.TFReady, Features: features})
		return
	}
	// Live: the first session is opened now, so a refused key or a model not turned on is known before ready.
	j.open(&sess{at: at, until: -1, why: "first"}, true)
}

func (j *job) onSeek(at float64) {
	end := j.ring.end()
	if at <= end+0.001 {
		j.inPos = at // audio we hold already: dropped as it comes again
		return
	}
	// A hole: the session ends where the audio does; the next one starts after the hole. With speakers the session
	// goes on past it (pump).
	if !j.speakers {
		j.endCurrent()
	}
	j.ring.reset(at)
	j.q = quiet{}
	j.inPos = at
}

// onAudio takes one binary frame.
func (j *job) onAudio(pcm []byte) {
	if !j.started || len(pcm)%2 != 0 {
		j.fail(wire.TEBadFrame, "audio before start, or of an odd length")
		return
	}
	end := j.ring.end()
	if j.inPos < end { // a repeat of audio already held
		skip := min(secToBytes(end-j.inPos), int64(len(pcm)))
		pcm = pcm[skip:]
		j.inPos += bytesToSec(skip)
	} else if j.inPos > end+0.001 { // the manager skipped ahead without a seek: a hole all the same
		j.onSeek(j.inPos)
	}
	if len(pcm) == 0 || j.ended {
		return
	}
	j.lastAudio = time.Now()
	from := j.ring.end()
	j.ring.add(pcm)
	j.q.add(pcm)
	j.inPos = j.ring.end()
	if j.cur == nil && j.dialing == nil && j.tail == nil {
		open := len(j.retry) == 0
		if !j.live() && len(j.retry) > 0 {
			// A pending unbounded retry still owns new audio. Otherwise start after every bounded retry and window,
			// including a window that opened and ended while a retry was waiting.
			open = true
			start := -1.0
			for _, r := range j.retry {
				if r.until < 0 {
					open = false
					break
				}
				start = max(start, r.until)
			}
			for _, ss := range j.sessions {
				if ss.until >= 0 {
					start = max(start, ss.until)
				}
			}
			if open && start <= from+0.001 {
				from = max(start, j.ring.from(start))
			} else {
				open = false
			}
		}
		if open {
			j.open(&sess{at: from, until: -1, why: j.nextWhy()}, false)
		}
	}
	if taking := cmpOr(j.cur, j.dialing); taking != nil && !j.live() && !j.speakers {
		long := j.inPos - taking.at
		if (long >= replayWindow.Seconds() && j.q.run >= replayPause) || long >= replayWindowMost.Seconds() {
			j.endCurrent()
		}
	}
	j.pump()
}

func (j *job) nextWhy() string {
	if j.n == 0 {
		return "first"
	}
	if !j.live() {
		return "window"
	}
	return "next"
}

// open dials ss (in the background: audio keeps coming meanwhile) and puts it in order with the others.
func (j *job) open(ss *sess, first bool) {
	j.n++
	ss.n = j.n
	ss.sentTo = ss.at
	if ss.until < 0 {
		j.dialing = ss
	}
	j.inOrder(ss)
	endpoint := endpointLive
	if !j.live() {
		endpoint = endpointReplay
	}
	ss.ask = asrAsk{speakers: j.speakers, ssd: j.ssd}
	base := asrBase
	cred, model, hot, ask := j.pl.cred, j.model, j.hot, ss.ask
	j.dialWG.Add(1)
	go func() {
		defer j.dialWG.Done()
		s, err := dialASRAt(j.ctx, base, cred, model, endpoint, hot, ask)
		select {
		case j.ups <- dialed{ss: ss, s: s, err: err}:
		case <-j.ctx.Done():
			if s != nil {
				s.close()
			}
		}
	}()
	_ = first
}

func (j *job) onDialed(d dialed) {
	ss := d.ss
	if j.dialing == ss {
		j.dialing = nil
	}
	if d.err != nil {
		j.remove(ss)
		j.logf("session %d (%s) at %.1f did not start: %v", ss.n, ss.why, ss.at, d.err)
		if ss.ask.speakers && j.speakers && refusedAsk(d.err) {
			// What was asked may be what the service refused: at once without ssd_version, then without speakers.
			// Neither counts as a failure; a refusal of the plain request is handled as always.
			if j.ssd {
				j.ssd = false
				j.logf("asking for speakers again without ssd_version")
			} else {
				j.speakersOff = "the service refused speaker ids: " + d.err.Error()
				j.speakers = false
				j.logf("no speakers from here: the service refused them")
			}
			next := &sess{at: ss.at, until: ss.until, why: ss.why, tries: ss.tries}
			j.splitWindow(next)
			j.open(next, false)
			return
		}
		switch kindOf(d.err) {
		case failForbidden, failNotEnabled, failVoice:
			j.pl.board.set(serviceASR, d.err, 0, sourceUse)
			j.fail(wire.TEUpstreamForbidden, d.err.Error())
			return
		}
		j.again(ss, d.err)
		return
	}
	ss.s = d.s
	ss.paceSvc, ss.paceT = ss.svc, time.Now()
	if ss.n == 1 { // the page's word on recognition: it works (once a job: not on every session)
		j.pl.board.set(serviceASR, nil, 0, sourceUse)
	}
	j.logf("session %d (%s) at %.1f%s", ss.n, ss.why, ss.at, logidNote(d.s.logid))
	if ss.until < 0 {
		if j.cur != nil { // cannot happen: one session takes new audio at a time
			j.cur.until = j.ring.end()
		}
		j.cur = ss
	}
	go j.forward(ss)
	if !j.ready {
		j.ready = true
		_ = j.send(wire.TranscriptionFrame{Type: wire.TFReady, Features: []string{wire.TranscriptionLive, wire.TranscriptionInterim,
			wire.TranscriptionExactTimes}})
	}
	j.pump()
}

func logidNote(id string) string {
	if id == "" {
		return ""
	}
	return " (logid " + id + ")"
}

// again opens ss's audio in a new session after a failure: at once, then after 2 and 4 seconds; a third failure in a
// row ends the job (live: the manager opens a new job; replay: the manager tries the pass again). A replay job with no
// transcript of record (an extension's: no `reference` before its audio) gives a window two retries, then sends it as
// a gap and goes on (#8887); failures that run on into the next window still end it. With speakers, the session
// after a drop starts where the last sentence ended, a session that handed on a sentence starts the count again, and
// a failure that would end the job turns speakers off instead (once): the job goes on in windows from there.
func (j *job) again(ss *sess, err error) {
	j.fails++
	gaps := !j.live() && len(j.refs) == 0 && j.ready && !ss.ask.speakers
	if gaps && j.fails < len(retryDelays)+1 && ss.tries >= replayGapTries-1 {
		j.gap(ss, err)
		return
	}
	fatal := j.fails >= len(retryDelays)+1 || (!j.live() && !gaps && ss.tries >= 1)
	if ss.ask.speakers {
		at := ss.rec(ss.lastDef, true)
		if at < j.ring.at-0.001 { // never clipped: the manager tries again from its last window, with the audio it keeps
			j.fail(wire.TEUpstreamFailed, fmt.Sprintf("%v; the audio from %.1f s to start again from is no longer held", err, at))
			return
		}
		next := &sess{at: at, until: ss.until, why: "again", tries: ss.tries + 1}
		if fatal && j.speakers {
			j.speakers, j.speakersOff = false, "no progress after a failure: "+err.Error()
			j.logf("no speakers from here: %v; windows from %.1f", err, at)
			j.fails, next.why, next.tries = 0, "windows", 0
		} else if fatal {
			j.fail(transcriptionCode(err), err.Error())
			return
		}
		if from := j.ring.from(next.at); next.at < from && (next.until < 0 || from <= next.until) { // in a hole: from the audio after it
			next.at = from
		}
		if !j.speakers {
			j.splitWindow(next)
		}
		next.due = time.Now().Add(retryDelays[min(max(j.fails-1, 0), len(retryDelays)-1)])
		j.retry = append(j.retry, next)
		return
	}
	if fatal {
		code := transcriptionCode(err)
		if !j.ready && code == wire.TEUpstreamFailed {
			code = wire.TEUpstreamUnavailable
		}
		j.fail(code, err.Error())
		return
	}
	next := &sess{at: ss.at, until: ss.until, why: "again", tries: ss.tries + 1}
	if j.live() {
		next.at = ss.rec(ss.lastDef, true)
	}
	if at := j.ring.from(next.at); next.at < at { // the ring lost the start of a window: what is left of it
		if next.until >= 0 && at > next.until {
			next.at = next.until
		} else {
			next.at = at
		}
	}
	next.due = time.Now().Add(retryDelays[min(j.fails-1, len(retryDelays)-1)])
	j.retry = append(j.retry, next) // never in place of another: two windows can fail at once
}

// gap gives up on ss's window: a kept window over its audio goes out in its turn (the extension's job reads it as a
// gap), and the job goes on. A window that was taking new audio ends where the audio is now; what comes next opens
// the next window.
func (j *job) gap(ss *sess, err error) {
	from, to := ss.at, ss.until
	if to < 0 {
		to = j.ring.end()
	}
	j.logf("window %.1f–%.1f: no session after %d tries (%v), a gap", from, to, ss.tries+1, err)
	j.inOrder(&sess{at: from, until: to, why: "gap", closed: true, failed: true,
		queue: []wire.TranscriptionFrame{{Type: wire.TFWindow, From: wire.F(round3(from)), To: wire.F(round3(to)), Kept: true}}})
	j.release()
}

// inOrder puts ss among the job's sessions by where its audio begins (one that begins where another does, after it).
func (j *job) inOrder(ss *sess) {
	j.sessions = append(j.sessions, ss)
	slices.SortStableFunc(j.sessions, func(a, b *sess) int {
		switch {
		case a.at < b.at:
			return -1
		case a.at > b.at:
			return 1
		}
		return 0
	})
}

// refusedAsk: the service refused a session's request itself (an error frame answering it), not as a busy service
// or one in trouble (its 55xxxxxx codes): what was asked may be what it refused.
func refusedAsk(err error) bool {
	var f *failure
	if !errors.As(err, &f) || !f.request || f.kind == failBusy || f.kind == failNetwork {
		return false
	}
	return f.code < 55000000 || f.code >= 56000000
}

func (j *job) remove(ss *sess) {
	j.sessions = slices.DeleteFunc(j.sessions, func(x *sess) bool { return x == ss })
	if j.cur == ss {
		j.cur = nil
	}
}

func (j *job) forward(ss *sess) {
	for ev := range ss.s.events {
		select {
		case j.evs <- sessEv{ss: ss, ev: ev}:
		case <-j.ctx.Done():
			return
		}
	}
	select {
	case j.evs <- sessEv{ss: ss, closed: true}:
	case <-j.ctx.Done():
	}
}

// splitWindow bounds a non-speaker replay session to replayWindow when its bounded or buffered span exceeds
// replayWindowMost, queuing the rest in j.tail so each window opens in turn without advancing TFAck past the active
// window.
func (j *job) splitWindow(ss *sess) {
	if j.live() || j.speakers {
		return
	}
	stop := ss.end(j.ring.end())
	if ss.until >= 0 && stop-ss.at <= replayWindowMost.Seconds()+0.0001 {
		return
	}
	if ss.until < 0 && stop-ss.at < replayWindowMost.Seconds()-0.0001 {
		return
	}
	cut := ss.at + replayWindow.Seconds()
	j.tail = &sess{at: cut, until: ss.until, why: "window"}
	ss.until = cut
}

// advanceTail opens the next queued non-speaker replay window once earlier windows have finished and released.
func (j *job) advanceTail() {
	if j.tail == nil || len(j.sessions) > 0 || j.dialing != nil || len(j.retry) > 0 {
		return
	}
	next := j.tail
	j.tail = nil
	if from := j.ring.from(next.at); next.at < from {
		if next.until >= 0 && from >= next.until-0.0001 {
			return
		}
		next.at = from
	}
	if next.until >= 0 && next.until <= next.at+0.0001 {
		return
	}
	j.splitWindow(next)
	j.open(next, false)
}

// endCurrent ends the session new audio goes to where the audio ends now: it is sent the rest and finished.
func (j *job) endCurrent() {
	end := j.ring.end()
	switch {
	case j.cur != nil:
		j.cur.until = end
		j.cur = nil
	case j.dialing != nil:
		j.dialing.until = end
		j.dialing = nil
	default:
		if i := slices.IndexFunc(j.retry, func(r *sess) bool { return r.until < 0 }); i >= 0 {
			j.retry[i].until = end
		}
	}
	j.pump()
}

// pump sends each open session the audio it is due, at its pace (in the service's seconds), and finishes those whose
// audio is all sent. A session with speakers sends each stretch of audio the ring holds and jumps the holes between
// them: a moment of silence, then the audio after the hole, an anchor where it starts.
func (j *job) pump() {
	now := time.Now()
	end := j.ring.end()
	for _, ss := range slices.Clone(j.sessions) {
		if ss.s == nil || ss.finish || ss.failed {
			continue
		}
		stop := ss.end(end)
		if ss.sentTo < stop {
			at := min(j.ring.at, j.ring.from(ss.sentTo)) // a hole is held: only audio dropped from the ring is lost
			if ss.sentTo < at {                          // fell further behind than the ring holds: that audio is lost to this session
				if lost := min(at, stop) - ss.sentTo; lost > 0 {
					j.warn(wire.TWBehind, fmt.Sprintf("session %d skipped %.1f s it could not be sent in time", ss.n, lost))
				}
				ss.moved(0, min(at, stop))
			}
		}
		pace := ss.paceSvc + j.speed*now.Sub(ss.paceT).Seconds() + paceAhead
		writeFailed := false
		for ss.sentTo < stop || ss.pad > 0 {
			if ss.pad > 0 {
				n := min(bytesToSec(packetBytes), ss.pad)
				if ss.svc+n > pace {
					break
				}
				if err := ss.s.send(j.ctx, make([]byte, secToBytes(n))); err != nil {
					writeFailed = true
					if j.ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
						j.sessionErr(ss, err)
					}
					break // otherwise the session's reader says how it ended
				}
				if ss.waitT.IsZero() {
					ss.waitT = now
				}
				ss.svc, ss.pad = ss.svc+n, ss.pad-n
				if ss.pad < 0.0005 {
					ss.pad = 0
					ss.anchors = append(ss.anchors, anchor{svc: ss.svc, rec: ss.sentTo})
				}
				continue
			}
			next := ss.sentTo + bytesToSec(packetBytes)
			if after := min(j.ring.from(ss.sentTo), stop); after > ss.sentTo+0.0005 { // a hole
				j.logf("session %d goes on past a hole %.1f–%.1f", ss.n, ss.sentTo, after)
				if ss.sent && (after < stop || ss.until < 0) {
					ss.sentTo, ss.pad = after, holePad
				} else {
					ss.moved(0, after)
				}
				continue
			}
			if spEnd := j.ring.spanEnd(ss.sentTo); ss.ask.speakers || spEnd < end-0.0005 {
				if next = min(next, spEnd); next <= ss.sentTo {
					break
				}
			}
			if next > stop {
				if ss.until < 0 {
					break // a part of a packet: wait for the rest
				}
				next = stop
			}
			if ss.svc+(next-ss.sentTo) > pace {
				break
			}
			pcm := j.ring.slice(ss.sentTo, next)
			if len(pcm) > 0 {
				if err := ss.s.send(j.ctx, pcm); err != nil {
					writeFailed = true
					if j.ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
						j.sessionErr(ss, err)
					}
					break // otherwise the session's reader says how it ended
				}
				ss.sent = true
				if ss.waitT.IsZero() {
					ss.waitT = now
				}
			}
			ss.moved(bytesToSec(int64(len(pcm))), next)
		}
		if j.fatal != nil {
			return
		}
		if writeFailed {
			continue
		}
		if ss.until >= 0 && ss.sentTo >= ss.until-0.0001 && ss.pad == 0 {
			ss.finish = true
			if !ss.sent || ss.sentTo-ss.at < 0.05 { // it was sent no audio: closed, not finished (nothing to hear, nothing billed)
				ss.failed = true
				ss.s.close()
				if ss.ask.speakers {
					j.closeWindows(ss, ss.until)
				}
				continue
			}
			ss.byT = now.Add(asrFinalWait)
			if ss.ask.speakers {
				ss.byT, ss.byMost = now.Add(speakerFinalWait), now.Add(speakerFinalMost)
			}
			if err := ss.s.finish(j.ctx); err != nil && j.ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
				j.sessionErr(ss, err)
				if j.fatal != nil {
					return
				}
			}
		}
	}
	// ack: what the current session (or, with none, the last one) has been sent.
	acked := j.lastAck
	for _, ss := range j.sessions {
		if ss.s != nil {
			acked = max(acked, ss.sentTo)
		}
	}
	if acked-j.lastAck >= ackEvery || (j.ended && acked > j.lastAck) {
		j.lastAck = acked
		_ = j.send(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(round3(acked))})
	}
}

func (j *job) onEvent(e sessEv) {
	ss := e.ss
	if e.closed {
		ss.closed = true
		j.usedMS += ss.dur
		if ss == j.cur { // its socket ended without a final result: dropped
			j.cur = nil
			if !ss.failed {
				j.dropped(ss, errors.New("the session ended without its final result"))
			}
		} else if !ss.done && !ss.failed && ss.until >= 0 {
			if ss.finish && j.live() {
				j.warn(wire.TWSessionDropped, fmt.Sprintf("session %d dropped while finishing", ss.n))
			} else if ss.finish {
				j.dropped(ss, errors.New("the session ended without its final result"))
			} else {
				j.dropped(ss, errors.New("the session ended before its audio was sent"))
			}
		}
		j.release()
		return
	}
	if e.ev.err != nil {
		j.sessionErr(ss, e.ev.err)
		return
	}
	r := e.ev.res
	ss.dur = max(ss.dur, r.AudioInfo.Duration)
	ss.waitT = time.Time{}
	if e.ev.last {
		ss.done = true
	}
	// A write timeout can overtake results already queued by the reader. When a replacement replays the audio, late text
	// must stay with that retry. A finishing live session has no replacement, so its late text is still handed on below.
	if ss.failed && !(ss.finish && j.live()) {
		return
	}
	if ss.ask.speakers {
		j.takeStream(ss, r, e.ev.last)
	} else if j.live() {
		if !ss.failed {
			j.fails = 0
		}
		j.takeLive(ss, r, e.ev.last)
	} else if e.ev.last {
		ss.final = r
		j.takeWindow(ss)
	}
	j.release()
	if j.live() && ss == j.cur && time.Since(ss.paceT) >= liveRollover && j.q.run >= livePause {
		j.endCurrent()
	}
}

// sessionErr ends ss on a session-level error (from its reader or a timed-out write) and either warns or retries.
func (j *job) sessionErr(ss *sess, err error) {
	if ss.failed { // already given up on (closed by the job): nothing more to say
		return
	}
	ss.failed = true
	ss.s.close()
	if ss.finish && j.live() {
		// The service dropped a session being finished: its last sentences are lost; the phone's text fills.
		j.warn(wire.TWSessionDropped, fmt.Sprintf("session %d dropped while finishing: %v", ss.n, err))
		return
	}
	switch kindOf(err) {
	case failForbidden, failNotEnabled, failVoice:
		j.fail(wire.TEUpstreamForbidden, err.Error())
		return
	}
	j.dropped(ss, err)
}

// dropped: ss failed on its way; its audio goes to a new session (again). ss stays in order, failed, so the sentences
// it gave go out in their turn; the one that takes over comes after it.
func (j *job) dropped(ss *sess, err error) {
	j.logf("session %d dropped: %v", ss.n, err)
	ss.failed = true
	until := ss.until
	if j.cur == ss {
		j.cur, until = nil, -1
	}
	j.warn(wire.TWSessionDropped, fmt.Sprintf("session %d dropped", ss.n))
	if ss.ask.speakers { // its windows end where the next session starts: every window after it starts there too
		j.closeWindows(ss, ss.rec(ss.lastDef, true))
	}
	j.again(&sess{at: ss.at, until: until, lastDef: ss.lastDef, anchors: ss.anchors, tries: ss.tries, ask: ss.ask}, err)
	j.release() // what it handed on goes out, also before an error that ends the job
}

// takeLive reads a live session's result: each definite utterance not handed on yet is a sentence; the last one not
// definite is the caption, while the session takes new audio. The final result hands on what is left as sentences.
func (j *job) takeLive(ss *sess, r *asrResult, last bool) {
	for _, u := range r.Result.Utterances {
		if u.End <= ss.lastDef && ss.lastDef > 0 {
			continue
		}
		text := strings.TrimSpace(u.Text)
		if !u.Definite && !last {
			continue
		}
		ss.lastDef = max(ss.lastDef, u.End)
		if text == "" {
			continue
		}
		start, end := ss.span(u.Start, u.End)
		ss.queue = append(ss.queue, wire.TranscriptionFrame{Type: wire.TFSentence,
			Start: wire.F(round3(start)), End: wire.F(round3(end)), Text: wire.F(text)})
		j.interim = ""
	}
	if ss != j.cur || last {
		return
	}
	for i := len(r.Result.Utterances) - 1; i >= 0; i-- {
		u := r.Result.Utterances[i]
		if u.Definite {
			break
		}
		if text := strings.TrimSpace(u.Text); text != "" && text != j.interim {
			j.interim = text
			_ = j.send(wire.TranscriptionFrame{Type: wire.TFInterim, Start: wire.F(round3(ss.rec(u.Start, false))), Text: wire.F(text)})
		}
		break
	}
}

// takeStream reads a result of a session with speakers as it comes: each definite sentence not handed on yet (by its
// end, against what was handed on before this result: right whether the service sends only new sentences or all of
// them) goes out with its speaker; the final result hands on the rest and closes the windows at the session's end.
func (j *job) takeStream(ss *sess, r *asrResult, last bool) {
	if ss.failed { // given up on: its replacement hears this audio again
		return
	}
	before, moved := ss.lastDef, false
	for _, u := range r.Result.Utterances {
		if !u.Definite && !last {
			continue
		}
		if u.End <= before && before > 0 {
			if !j.repeated {
				j.repeated = true
				j.logf("session %d sends sentences it sent before: they are read by their end", ss.n)
			}
			continue
		}
		ss.lastDef, moved = max(ss.lastDef, u.End), true
		text := strings.TrimSpace(u.Text)
		if text == "" {
			continue
		}
		label := u.speaker()
		if label != "" {
			label = fmt.Sprintf("%d:%s", ss.n, label)
		} else if !j.noLabel {
			j.noLabel = true
			j.logf("session %d: a sentence without a speaker id%s", ss.n, logidNote(ss.s.logid))
		}
		start, end := ss.span(u.Start, u.End)
		j.say(ss, start, end, text, label)
	}
	if moved && ss.finish && !last {
		ss.byT = time.Now().Add(speakerFinalWait)
		if ss.byT.After(ss.byMost) {
			ss.byT = ss.byMost
		}
	}
	if last {
		j.closeWindows(ss, ss.end(ss.sentTo))
	}
}

// say queues a sentence of a session with speakers, closing windows as they come due: a stretch longer than
// speakerGap without a sentence first (a window of its own, judged as one without text), then the window, once it
// spans replayWindow.
func (j *job) say(ss *sess, start, end float64, text, label string) {
	j.quietTo(ss, start)
	ss.queue = append(ss.queue, wire.TranscriptionFrame{Type: wire.TFSentence, Start: wire.F(round3(start)), End: wire.F(round3(end)),
		Text: wire.F(text), Speaker: label})
	j.winChars += len([]rune(text))
	j.prevEnd = max(j.prevEnd, end)
	j.fails, ss.tries, ss.said = 0, 0, true
	if j.prevEnd-j.winFrom >= replayWindow.Seconds() {
		j.window(ss, j.prevEnd)
	}
}

// quietTo: nothing was said from the last sentence (or the window's start) to at. Longer than speakerGap, the window
// with text ends at its last sentence and the stretch is a window of its own.
func (j *job) quietTo(ss *sess, at float64) {
	from := j.winFrom
	if j.winChars > 0 {
		from = j.prevEnd
	}
	if at-from <= speakerGap.Seconds() {
		return
	}
	if j.winChars > 0 {
		j.window(ss, j.prevEnd)
	}
	j.window(ss, at)
}

// closeWindows closes what is left at to, the end of a session's audio.
func (j *job) closeWindows(ss *sess, to float64) {
	j.quietTo(ss, to)
	j.window(ss, to)
}

// window queues the window from where the last one ended to to, after its sentences; with no text in it where the
// transcript of record has some, it is kept.
func (j *job) window(ss *sess, to float64) {
	from := j.winFrom
	if to <= from+0.0005 {
		return
	}
	kept := j.winChars == 0 && j.keep(from, to)
	ss.queue = append(ss.queue, wire.TranscriptionFrame{Type: wire.TFWindow, From: wire.F(round3(from)), To: wire.F(round3(to)), Kept: kept})
	j.logf("window %.1f–%.1f (session %d): %d characters%s", from, to, ss.n, j.winChars, map[bool]string{true: ", kept", false: ""}[kept])
	j.winFrom, j.winChars = to, 0
}

// keep: the transcript of record has text from from to to, enough that a window with none there keeps it.
func (j *job) keep(from, to float64) bool {
	refChars := 0
	for _, r := range j.refs {
		if r.to > from && r.from < to {
			refChars += r.chars
		}
	}
	return refChars >= 6 && float64(refChars) >= (to-from)/5
}

// takeWindow reads a final-pass window's final result: its sentences, then the window. With no text where the
// transcript of record had some, the window is kept (the hub's text stays).
func (j *job) takeWindow(ss *sess) {
	from, to := ss.at, ss.end(ss.sentTo)
	chars := 0
	for _, u := range ss.final.Result.Utterances {
		text := strings.TrimSpace(u.Text)
		if text == "" {
			continue
		}
		chars += len([]rune(text))
		start, end := ss.span(u.Start, u.End)
		ss.queue = append(ss.queue, wire.TranscriptionFrame{Type: wire.TFSentence,
			Start: wire.F(round3(start)), End: wire.F(round3(max(min(end, to), start))), Text: wire.F(text)})
	}
	if chars == 0 { // no utterances: the result's whole text, over the window
		if text := strings.TrimSpace(ss.final.Result.Text); text != "" {
			chars = len([]rune(text))
			ss.queue = append(ss.queue, wire.TranscriptionFrame{Type: wire.TFSentence, Start: wire.F(round3(from)), End: wire.F(round3(to)), Text: wire.F(text)})
		}
	}
	kept := chars == 0 && j.keep(from, to)
	ss.queue = append(ss.queue, wire.TranscriptionFrame{Type: wire.TFWindow, From: wire.F(round3(from)), To: wire.F(round3(to)), Kept: kept})
	j.fails = 0
	j.logf("window %.1f–%.1f (session %d): %d characters%s", from, to, ss.n, chars, map[bool]string{true: ", kept", false: ""}[kept])
}

// release hands on the sentences of the oldest open session, and of each after it once the one before is closed;
// then each flushed whose sessions are all done.
func (j *job) release() {
	for len(j.sessions) > 0 {
		head := j.sessions[0]
		if j.retried(head.at) { // an earlier one waits to be opened again: its turn comes first
			break
		}
		for _, f := range head.queue {
			j.emit(f)
		}
		head.queue = nil
		// A failed live-finishing session has no replacement. Keep it until its reader has forwarded every queued result
		// and closed, so late text and usage are not detached before they reach the manager.
		if !head.closed && (!head.failed || (head.finish && j.live())) {
			break
		}
		j.sessions = j.sessions[1:]
	}
	for len(j.flushes) > 0 {
		at := j.flushes[0]
		if len(j.sessions) > 0 && j.sessions[0].at < at-0.0001 {
			break
		}
		if j.dialing != nil && j.dialing.at < at-0.0001 || j.tail != nil && j.tail.at < at-0.0001 || j.retried(at) {
			break
		}
		j.flushes = j.flushes[1:]
		_ = j.send(wire.TranscriptionFrame{Type: wire.TFFlushed, At: wire.F(round3(at))})
	}
}

// retried: a session whose audio begins before at waits to be opened again.
func (j *job) retried(at float64) bool {
	return slices.ContainsFunc(j.retry, func(r *sess) bool { return r.at < at-0.0001 })
}

func (j *job) emit(f wire.TranscriptionFrame) {
	if f.Type == wire.TFSentence {
		j.sentences++
	}
	_ = j.send(f)
}

func (j *job) onTick() {
	now := time.Now()
	for _, ss := range slices.Clone(j.retry) {
		if !now.Before(ss.due) {
			j.retry = slices.DeleteFunc(j.retry, func(r *sess) bool { return r == ss })
			j.open(ss, false)
		}
	}
	j.pump()
	for _, ss := range slices.Clone(j.sessions) {
		if !ss.ask.speakers || ss.s == nil || ss.failed || ss.finish {
			continue
		}
		switch {
		case !ss.said && j.speakers && ss.svc >= speakerProbe.Seconds() && j.keep(ss.at, ss.sentTo):
			// No sentence where the transcript of record has text: this audio again, in windows without speakers.
			j.logf("session %d: no sentence in %.0f s of audio; no speakers from here, windows from %.1f", ss.n, ss.svc, ss.at)
			ss.failed = true
			ss.s.close()
			if j.cur == ss {
				j.cur = nil
			}
			j.speakers, j.speakersOff = false, "no sentence in the first minutes"
			j.fails = 0
			next := &sess{at: ss.at, until: ss.until, why: "windows"}
			j.splitWindow(next)
			j.open(next, false)
		case !ss.waitT.IsZero() && now.Sub(ss.waitT) > answerWait:
			ss.failed = true
			ss.s.close()
			j.dropped(ss, errors.New("the service stopped answering"))
		}
	}
	if j.live() && j.cur != nil {
		last := j.lastAudio
		if last.Before(j.cur.paceT) {
			last = j.cur.paceT
		}
		if now.Sub(last) > liveQuietEnd {
			j.endCurrent() // a pause: the service would end the session after 8 s with no packet
		}
	}
	if j.live() && j.cur != nil && now.Sub(j.cur.paceT) > liveRolloverMost {
		j.endCurrent()
	}
	for _, ss := range slices.Clone(j.sessions) {
		if ss.finish && !ss.closed && !ss.failed && now.After(ss.byT) {
			ss.failed = true
			ss.s.close()
			if j.live() {
				j.warn(wire.TWSessionDropped, fmt.Sprintf("session %d gave no final result in time", ss.n))
			} else {
				j.dropped(ss, errors.New("no final result in time"))
			}
		}
	}
	j.release()
	if j.live() && !j.ready && j.started && now.Sub(j.began) > readyWait && j.fatal == nil {
		j.fail(wire.TEUpstreamUnavailable, "no session of the service started in time")
	}
	if now.Sub(j.usageAt) >= usageEvery && j.ready {
		j.sendUsage()
	}
}

func (j *job) sendUsage() {
	j.usageAt = time.Now()
	ms := j.usedMS
	for _, ss := range j.sessions {
		if !ss.closed {
			ms += ss.dur
		}
	}
	if j.n == 0 {
		return
	}
	_ = j.send(wire.TranscriptionFrame{Type: wire.TFUsage, Seconds: float64(ms) / 1000, Sessions: j.n})
}

func (j *job) closeAll() {
	for _, ss := range j.sessions {
		if ss.s != nil {
			ss.s.close()
		}
	}
	j.c.CloseNow()
}

func cmpOr(a, b *sess) *sess {
	if a != nil {
		return a
	}
	return b
}

func round3(v float64) float64 { return float64(int64(v*1000+0.5)) / 1000 }

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
