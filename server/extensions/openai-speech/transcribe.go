package openaispeech

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Tunable constants (variables so unit tests can shorten windows and retries).
var (
	preRollDuration  = 200 * time.Millisecond
	minLiveSpeech    = 160 * time.Millisecond
	replayWindow     = 25 * time.Second
	replayWindowMost = 30 * time.Second
	replayPause      = 500 * time.Millisecond
	retryDelays      = []time.Duration{0, time.Second, 2 * time.Second}
	chunkTimeout     = 90 * time.Second
)

const (
	ackEverySamples   = 5 * sampleRate // send ack every 5 s of audio
	liveQueueCap      = 64
	replayQueueCap    = 16
	replayBacklogSoft = 4
	maxConsecFails    = 4
	replayGapTries    = 3
)

func (pl *Plugin) transcriptionCaller(w http.ResponseWriter, r *http.Request) bool {
	if cid := r.PathValue("cid"); cid != TranscriptionContribution || !pl.on("transcription", cid) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "no such transcription contribution", "code": "not_found"})
		return false
	}
	return fullCaller(w, r)
}

func (pl *Plugin) serveTranscriptionInfo(w http.ResponseWriter, r *http.Request) {
	if !pl.transcriptionCaller(w, r) {
		return
	}
	endpoint, err := pl.form.sttEndpoint()
	info := wire.TranscriptionInfo{
		Protocol: wire.TranscriptionProtocol,
		Features: []string{wire.TranscriptionLive, wire.TranscriptionReplay, wire.TranscriptionExactTimes},
	}
	if err != nil || endpoint == "" {
		info.Setup = setupURL
	}
	writeJSON(w, http.StatusOK, info)
}

func (pl *Plugin) serveTranscriptionWS(w http.ResponseWriter, r *http.Request) {
	if !pl.transcriptionCaller(w, r) {
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	c.SetReadLimit(1 << 20)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	j := &transcriptionJob{
		pl:     pl,
		id:     pl.jobs.Add(1),
		c:      c,
		ctx:    ctx,
		cancel: cancel,
		began:  time.Now(),
		in:     make(chan inMsg, 64),
	}
	j.run()
}

type inMsg struct {
	text []byte
	bin  []byte
}

type refSegment struct {
	from, to float64
	chars    int
}

const (
	workChunk = iota
	workEmptyWindow
	workAck
	workFlush
	workEnd
)

type workItem struct {
	kind int
	from float64
	to   float64
	at   float64
	pcm  []byte
	refs []refSegment
}

type transcriptionJob struct {
	pl       *Plugin
	id       int64
	c        *websocket.Conn
	ctx      context.Context
	cancel   context.CancelFunc
	began    time.Time
	in       chan inMsg
	work     chan workItem
	workDone chan struct{}
	writeMu  sync.Mutex

	endpoint string
	model    string
	langHint string
	prompt   string
	mode     string
	started  bool
	ended    bool

	vadSilenceSamples int64
	liveWindowSamples int64
	preRollBytes      int

	inPos     int64
	bufStart  int64
	lastAck   int64
	buf       []byte
	vad       energyVAD
	refs      []refSegment
	oddCarry  []byte
	workerOn  bool
	fatalSent atomic.Bool
}

func (j *transcriptionJob) live() bool { return j.mode != wire.TranscriptionReplay }

func (j *transcriptionJob) logf(format string, args ...any) {
	j.pl.logf("transcription %d: %s", j.id, fmt.Sprintf(format, args...))
}

func (j *transcriptionJob) send(f wire.TranscriptionFrame) error {
	b, _ := json.Marshal(f)
	j.writeMu.Lock()
	defer j.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(j.ctx, 10*time.Second)
	defer cancel()
	return j.c.Write(ctx, websocket.MessageText, b)
}

func (j *transcriptionJob) sendFatal(code, msg string) {
	if !j.fatalSent.CompareAndSwap(false, true) {
		return
	}
	j.logf("ends: %s %s", code, msg)
	_ = j.send(wire.TranscriptionFrame{Type: wire.TFError, Code: code, Message: msg, Fatal: true})
	_ = j.c.Close(websocket.StatusNormalClosure, "")
	j.cancel()
}

func (j *transcriptionJob) readLoop() {
	for {
		typ, b, err := j.c.Read(j.ctx)
		if err != nil {
			if j.ctx.Err() == nil && !j.fatalSent.Load() {
				j.logf("the manager closed the job (%s)", closeWhy(err))
			}
			j.cancel()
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

func (j *transcriptionJob) run() {
	defer func() {
		j.cancel()
		if j.workerOn {
			close(j.work)
			<-j.workDone
		}
		_ = j.c.Close(websocket.StatusNormalClosure, "")
	}()
	go j.readLoop()

	for {
		select {
		case m := <-j.in:
			if m.bin != nil {
				if j.started && !j.ended {
					j.onAudio(m.bin)
				}
			} else {
				j.onFrame(m.text)
			}
		case <-j.ctx.Done():
			return
		}
		if j.fatalSent.Load() {
			return
		}
		if j.ended {
			if j.workerOn {
				// Wait for the worker to drain queued chunks, emit usage/done, or abort.
				close(j.work)
				j.workerOn = false
				<-j.workDone
			}
			return
		}
	}
}

func closeWhy(err error) string {
	if s := websocket.CloseStatus(err); s != -1 {
		return fmt.Sprintf("close %d", s)
	}
	return "socket ended"
}

func (j *transcriptionJob) onFrame(raw []byte) {
	var f wire.TranscriptionFrame
	if err := json.Unmarshal(raw, &f); err != nil {
		j.sendFatal(wire.TEBadFrame, "a text frame that is not JSON")
		return
	}
	switch f.Type {
	case wire.TFStart:
		if j.started {
			return
		}
		j.onStart(f)
	case wire.TFSeek:
		if !j.started || j.ended {
			return
		}
		if f.At == nil || *f.At < 0 {
			j.sendFatal(wire.TEBadFrame, "a seek without at")
			return
		}
		j.onSeek(*f.At)
	case wire.TFFlush:
		if !j.started || j.ended {
			return
		}
		j.onFlush()
	case wire.TFReference:
		if !j.started || j.ended {
			return
		}
		if f.From != nil && f.To != nil && f.Text != nil {
			j.refs = append(j.refs, refSegment{
				from:  *f.From,
				to:    *f.To,
				chars: utf8.RuneCountInString(strings.TrimSpace(*f.Text)),
			})
		}
	case wire.TFEnd:
		if !j.started {
			j.ended = true
			return
		}
		j.onEnd()
	}
}

func (j *transcriptionJob) onStart(f wire.TranscriptionFrame) {
	j.started = true
	j.mode = wire.TranscriptionLive
	if f.Mode == wire.TranscriptionReplay {
		j.mode = wire.TranscriptionReplay
	}
	endpoint, err := j.pl.form.sttEndpoint()
	if err != nil || endpoint == "" {
		j.sendFatal(wire.TENoUpstream, "no transcription server URL is configured")
		return
	}
	j.endpoint = endpoint
	j.model = j.pl.form.sttModel()
	j.langHint = j.pl.form.languageHint()
	j.prompt = glossaryPrompt(f.Glossary)
	j.vadSilenceSamples = durationToSamples(j.pl.form.vadSilence())
	j.liveWindowSamples = durationToSamples(j.pl.form.liveWindow())
	j.preRollBytes = int(durationToSamples(preRollDuration)) * 2

	at := 0.0
	if f.At != nil && *f.At > 0 {
		at = *f.At
	}
	j.inPos = secToSamples(at)
	j.bufStart = j.inPos
	j.lastAck = j.inPos

	features := []string{wire.TranscriptionLive, wire.TranscriptionExactTimes}
	queueCap := liveQueueCap
	if !j.live() {
		features = []string{wire.TranscriptionReplay, wire.TranscriptionExactTimes}
		queueCap = replayQueueCap
	}
	if err := j.send(wire.TranscriptionFrame{Type: wire.TFReady, Features: features}); err != nil {
		j.cancel()
		return
	}

	j.work = make(chan workItem, queueCap)
	j.workDone = make(chan struct{})
	j.workerOn = true
	go j.worker()
}

func (j *transcriptionJob) enqueue(item workItem) bool {
	if !j.workerOn {
		return false
	}
	select {
	case j.work <- item:
		return true
	case <-j.ctx.Done():
		return false
	}
}

const audioStepBytes = sampleRate / 5 * 2 // 200 ms steps so pauses/windows inside large bursts split accurately

func (j *transcriptionJob) onAudio(raw []byte) {
	if len(raw) == 0 {
		return
	}
	if len(j.oddCarry) > 0 {
		merged := make([]byte, len(j.oddCarry)+len(raw))
		copy(merged, j.oddCarry)
		copy(merged[len(j.oddCarry):], raw)
		raw = merged
		j.oddCarry = nil
	}
	if len(raw)%2 == 1 {
		j.oddCarry = []byte{raw[len(raw)-1]}
		raw = raw[:len(raw)-1]
	}
	for len(raw) > 0 {
		n := min(len(raw), audioStepBytes)
		chunk := raw[:n]
		raw = raw[n:]

		startPos := j.inPos
		_, quietSamples := j.vad.feed(startPos, chunk)
		j.buf = append(j.buf, chunk...)
		j.inPos += int64(len(chunk) / 2)

		if j.live() {
			j.stepLive(quietSamples)
		} else {
			j.stepReplay(quietSamples)
		}
	}
}

func (j *transcriptionJob) trimLiveSilence() {
	if len(j.buf) > j.preRollBytes {
		drop := (len(j.buf) - j.preRollBytes) &^ 1
		j.buf = append(j.buf[:0:0], j.buf[drop:]...)
		j.bufStart += int64(drop / 2)
	}
	if j.inPos-j.lastAck >= ackEverySamples {
		j.lastAck = j.inPos
		j.enqueue(workItem{kind: workAck, at: samplesToSec(j.inPos)})
	}
}

func (j *transcriptionJob) stepLive(quietSamples int64) {
	if j.vad.utterSpeech == 0 {
		// Pure silence before speech onset: retain only preRollBytes so Whisper never
		// receives long silent stretches and live ack keeps advancing.
		j.trimLiveSilence()
		return
	}

	minSpeechSamples := durationToSamples(minLiveSpeech)
	if j.vad.utterSpeech < minSpeechSamples && quietSamples >= j.vadSilenceSamples {
		// Brief non-speech transient (click/tap/cough) followed by a full pause:
		// discard it instead of buffering silence until live_window_s expires.
		j.vad.clearUtterance()
		j.trimLiveSilence()
		return
	}

	bufSamples := int64(len(j.buf) / 2)
	shouldSplit := bufSamples >= j.liveWindowSamples ||
		(j.vad.utterSpeech >= minSpeechSamples && quietSamples >= j.vadSilenceSamples)
	if shouldSplit {
		j.emitLiveChunk()
	}
}

func (j *transcriptionJob) emitLiveChunk() {
	if len(j.buf) == 0 || j.vad.utterSpeech == 0 {
		j.buf = nil
		j.bufStart = j.inPos
		j.vad.clearUtterance()
		return
	}
	pcm := j.buf
	from := samplesToSec(j.bufStart)
	to := samplesToSec(j.inPos)
	j.buf = nil
	j.bufStart = j.inPos
	j.lastAck = j.inPos
	j.vad.clearUtterance()
	j.enqueue(workItem{kind: workChunk, from: from, to: to, pcm: pcm})
}

func (j *transcriptionJob) stepReplay(quietSamples int64) {
	bufSamples := int64(len(j.buf) / 2)
	target := durationToSamples(replayWindow)
	most := durationToSamples(replayWindowMost)
	pause := durationToSamples(replayPause)

	if (bufSamples >= target && quietSamples >= pause) || bufSamples >= most {
		j.emitReplayWindow()
		return
	}
	if j.inPos-j.lastAck >= ackEverySamples && len(j.work) < replayBacklogSoft {
		j.lastAck = j.inPos
		j.enqueue(workItem{kind: workAck, at: samplesToSec(j.inPos)})
	}
}

func (j *transcriptionJob) emitReplayWindow() {
	if len(j.buf) == 0 {
		j.bufStart = j.inPos
		j.vad.clearUtterance()
		return
	}
	from := samplesToSec(j.bufStart)
	to := samplesToSec(j.inPos)
	pcm := j.buf
	hasSpeech := j.vad.utterSpeech > 0
	j.buf = nil
	j.bufStart = j.inPos
	j.lastAck = j.inPos
	j.vad.clearUtterance()

	refs := slices.Clone(j.refs)
	if !hasSpeech {
		j.enqueue(workItem{kind: workEmptyWindow, from: from, to: to, refs: refs})
		return
	}
	j.enqueue(workItem{kind: workChunk, from: from, to: to, pcm: pcm, refs: refs})
}

func (j *transcriptionJob) onSeek(at float64) {
	if j.live() {
		j.emitLiveChunk()
	} else {
		j.emitReplayWindow()
	}
	j.oddCarry = nil
	j.inPos = secToSamples(at)
	j.bufStart = j.inPos
	j.lastAck = max(j.lastAck, j.inPos)
	j.buf = nil
	j.vad.reset()
}

func (j *transcriptionJob) onFlush() {
	if j.live() {
		j.emitLiveChunk()
	} else {
		j.emitReplayWindow()
	}
	j.enqueue(workItem{kind: workFlush, at: samplesToSec(j.inPos)})
}

func (j *transcriptionJob) onEnd() {
	if j.live() {
		j.emitLiveChunk()
	} else {
		j.emitReplayWindow()
	}
	j.ended = true
	j.enqueue(workItem{kind: workEnd})
}

func (j *transcriptionJob) worker() {
	defer close(j.workDone)

	var (
		totalSeconds float64
		sessions     int
		succeeded    int
		consecFails  int
	)

	for item := range j.work {
		if j.ctx.Err() != nil {
			return
		}
		switch item.kind {
		case workAck:
			_ = j.send(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(item.at)})

		case workFlush:
			_ = j.send(wire.TranscriptionFrame{Type: wire.TFFlushed, At: wire.F(item.at)})

		case workEmptyWindow:
			kept := keepRef(item.refs, item.from, item.to)
			_ = j.send(wire.TranscriptionFrame{
				Type: wire.TFWindow,
				From: wire.F(item.from),
				To:   wire.F(item.to),
				Kept: kept,
			})
			_ = j.send(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(item.to)})

		case workChunk:
			hasRefs := len(item.refs) > 0
			res, lat, err := j.transcribeWithRetries(item.pcm, item.from, hasRefs)
			if err != nil {
				if j.ctx.Err() != nil {
					return
				}
				j.pl.board.set(serviceASR, err, 0, sourceUse)
				consecFails++
				code := transcriptionCode(err)
				if !isTransient(err) || consecFails >= maxConsecFails {
					j.sendFatal(code, err.Error())
					return
				}
				if !j.live() {
					if hasRefs {
						j.sendFatal(code, err.Error())
						return
					}
					// Extension replay job: record a gap and continue unless maxConsecFails hit.
					_ = j.send(wire.TranscriptionFrame{Type: wire.TFWarning, Code: code, Message: err.Error()})
					_ = j.send(wire.TranscriptionFrame{
						Type: wire.TFWindow,
						From: wire.F(item.from),
						To:   wire.F(item.to),
						Kept: true,
					})
					_ = j.send(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(item.to)})
					continue
				}
				if succeeded == 0 {
					j.sendFatal(code, err.Error())
					return
				}
				_ = j.send(wire.TranscriptionFrame{Type: wire.TFWarning, Code: code, Message: err.Error()})
				_ = j.send(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(item.to)})
				continue
			}

			consecFails = 0
			succeeded++
			sessions++
			totalSeconds += res.duration
			if sessions == 1 {
				j.pl.board.set(serviceASR, nil, lat, sourceUse)
			}
			for _, seg := range res.sentences {
				_ = j.send(wire.TranscriptionFrame{
					Type:  wire.TFSentence,
					Start: wire.F(seg.start),
					End:   wire.F(seg.end),
					Text:  wire.F(seg.text),
				})
			}
			if !j.live() {
				kept := len(res.sentences) == 0 && keepRef(item.refs, item.from, item.to)
				_ = j.send(wire.TranscriptionFrame{
					Type: wire.TFWindow,
					From: wire.F(item.from),
					To:   wire.F(item.to),
					Kept: kept,
				})
			}
			_ = j.send(wire.TranscriptionFrame{Type: wire.TFAck, At: wire.F(item.to)})

		case workEnd:
			if totalSeconds > 0 || sessions > 0 {
				_ = j.send(wire.TranscriptionFrame{
					Type:     wire.TFUsage,
					Seconds:  totalSeconds,
					Sessions: sessions,
				})
			}
			_ = j.send(wire.TranscriptionFrame{Type: wire.TFDone})
			j.logf("done after %v: %d chunks, %.1f s audio", since(j.began), sessions, totalSeconds)
			return
		}
	}
}

func (j *transcriptionJob) transcribeWithRetries(pcm []byte, chunkStart float64, hasRefs bool) (sttResult, time.Duration, error) {
	maxTries := 2
	if !j.live() && !hasRefs {
		maxTries = replayGapTries
	}
	var lastErr error
	for attempt := 0; attempt < maxTries; attempt++ {
		if attempt > 0 {
			delay := retryDelays[min(attempt, len(retryDelays)-1)]
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-j.ctx.Done():
					timer.Stop()
					return sttResult{}, 0, &failure{service: serviceASR, kind: failNetwork, err: j.ctx.Err()}
				}
			}
		}
		began := time.Now()
		callCtx, cancel := context.WithTimeout(j.ctx, chunkTimeout)
		res, err := transcribeWAV(callCtx, j.pl.client, j.endpoint, j.pl.key, j.model, j.langHint, j.prompt, pcm, chunkStart)
		cancel()
		if err == nil {
			return res, time.Since(began), nil
		}
		lastErr = err
		if !isTransient(err) || j.ctx.Err() != nil {
			return sttResult{}, 0, err
		}
	}
	return sttResult{}, 0, lastErr
}

// keepRef mirrors volc's heuristic: when a replay window yields no text but the live
// transcript of record had substantial text there, mark kept=true so live text stays.
func keepRef(refs []refSegment, from, to float64) bool {
	if len(refs) == 0 || to <= from {
		return false
	}
	chars := 0
	for _, r := range refs {
		if r.to <= from || r.from >= to {
			continue
		}
		chars += r.chars
	}
	return chars >= 6 && float64(chars) >= (to-from)/5.0
}
