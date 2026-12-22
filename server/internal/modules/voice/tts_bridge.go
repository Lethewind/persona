package voice

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
)

// Streaming TTS bridge for voice calls (issue #17843).
//
// How call code uses ttsBridge:
//   - Create one ttsBridge per call once the output sample rate (16000 or 24000 Hz) is known.
//   - When an assistant reply starts producing text, call gen := bridge.EnqueueTurn(voice) while
//     holding conversation.mu (EnqueueTurn queues consecutive replies so an earlier turn finishes
//     speaking; StartTurn cancels any active/queued turns first).
//   - On each assistant text delta, call bridge.Feed(gen, delta) under conversation.mu.
//   - On evTurnEnd, call bridge.EndText(gen) under conversation.mu.
//   - On any interruption, reconnect, suspend, or hang-up, call bridge.Cancel() under
//     conversation.mu and record the cancelled watermark; StartTurn, EnqueueTurn, Feed, EndText,
//     Cancel, and Active never block and are safe to call while holding conversation.mu.
//   - Callbacks (onStart, onFrame, onDone, onError) run from the bridge's own goroutine with NO
//     bridge lock held, so they may safely acquire conversation.mu. Inside them, check
//     gen > c.ttsCancelGen under conversation.mu to discard any callback that raced with Cancel.
//   - Every delivered frame is an exact 20 ms mono PCM16 LE frame at outputRate (640 B at 16 kHz,
//     960 B at 24 kHz); the turn's last partial frame (< 20 ms) is zero-padded to 20 ms.
//   - When the call ends, call bridge.Close() AFTER releasing conversation.mu (e.g. next to
//     closing the upstream socket in conversation.shutdown) so all bridge goroutines exit cleanly.

// Pacing for slow speech endpoints. A self-hosted voice can synthesize slower than real time, one
// request at a time (a third concurrent request gets HTTP 429), with a fixed cost per request and the
// whole piece answered at once. The bridge therefore keeps at most one piece queued ahead of the one
// being received, starts a piece's first-audio clock only once the piece before it has arrived (time
// queued behind it at the endpoint is not the endpoint failing this piece), sends a piece that produced
// no audio once more instead of skipping it, and holds a turn's audio back until the measured synthesis
// speed says the rest will arrive before playback catches up (pre-roll), judging the hold again as time
// passes (ttsPrerollRecheck), not only when audio arrives: a slow voice starts a little later and then
// plays without stop-start. For a voice measured to answer whole pieces, a turn's first piece is cut
// smaller and its second grows from it (ttsChunker.whole), since nothing plays until a piece is done.
const (
	ttsPieceAttempts     = 2                      // a piece that produced no audio is sent once more
	ttsBusyAttempts      = 3                      // HTTP 429 (endpoint busy) is sent up to this many times
	ttsRetryBackoff      = time.Second            // pause before a resend without Retry-After
	ttsMaxRetryBackoff   = 5 * time.Second        // longest Retry-After honoured
	ttsWaitPerUnit       = 250 * time.Millisecond // first-audio allowance per speech unit on top of the base
	ttsMaxPreroll        = 20 * time.Second       // a turn's holds together never keep ready audio back longer than this
	ttsPrerollMargin     = 300 * time.Millisecond // spare audio kept in hand when releasing
	ttsPrerollRecheck    = 50 * time.Millisecond  // a hold is judged again this often while it keeps audio back
	ttsGiveUpAfterFailed = 2                      // pieces in a row with no audio before the rest of the turn is not sent
	ttsMaxPieceBytes     = 16 << 20               // a piece's audio beyond this is cut off (an endpoint that never stops)
)

// errTTSNoAudio is a piece with speakable text that the endpoint answered without audio.
var errTTSNoAudio = errors.New("tts: the endpoint answered without audio")

// errTTSPieceTooLong is a piece whose audio ran past ttsMaxPieceBytes.
var errTTSPieceTooLong = errors.New("tts: the piece's audio ran past 16 MiB")

type ttsBridgeConfig struct {
	client          *ttsClient
	outputRate      int // 16000 or 24000 (defaults to 24000 if invalid)
	chunker         ttsChunkerConfig
	disablePrefetch bool
	disablePreroll  bool             // send frames as soon as they are ready (no pre-roll)
	sharedSpeed     bool             // remember the endpoint's measured speed across calls (ttsSpeeds)
	maxPreroll      time.Duration    // 0 -> ttsMaxPreroll
	waitPerUnit     time.Duration    // first-audio allowance per speech unit; 0 -> ttsWaitPerUnit, < 0 -> none
	retryBackoff    time.Duration    // 0 -> ttsRetryBackoff
	onStart         func(gen uint64) // called once right before synthesizing the turn's first speakable piece
	onFrame         func(gen uint64, pcm []byte)
	onDone          func(gen uint64, cancelled bool, err error)
	onError         func(gen uint64, err error)                      // called when a piece's text is not (fully) spoken
	onPiece         func(gen uint64, text string, end time.Duration) // a piece spoken whole, its audio ending end into the turn
	logf            func(format string, args ...any)
}

// ttsBridge turns streamed assistant text deltas into ordered 20 ms PCM16 frames at the call's
// output sample rate, with generation-gated barge-in cancellation, FIFO turn queueing, one piece
// requested ahead, resends, and adaptive pre-roll for endpoints slower than real time.
type ttsBridge struct {
	client          *ttsClient
	outputRate      int
	chunkerCfg      ttsChunkerConfig
	disablePrefetch bool
	disablePreroll  bool
	maxPreroll      time.Duration
	waitPerUnit     time.Duration
	retryBackoff    time.Duration
	onStart         func(gen uint64)
	onFrame         func(gen uint64, pcm []byte)
	onDone          func(gen uint64, cancelled bool, err error)
	onError         func(gen uint64, err error)
	onPiece         func(gen uint64, text string, end time.Duration)
	logf            func(format string, args ...any)

	nextGen      atomic.Uint64 // monotonic turn generation allocator (1, 2, ...)
	cancelBefore atomic.Uint64 // every turn with gen <= cancelBefore is cancelled
	active       atomic.Bool   // true while any uncancelled turn is running or queued

	sharedSpeed bool
	speeds      map[string]*ttsSynthStats // the endpoint's speed per voice; touched only by the worker goroutine
	whole       map[string]bool           // per voice: the endpoint was measured to answer whole pieces (mu)

	mu        sync.Mutex
	closed    bool
	lastLang  string     // previous turn's decided ISO 639-1 language in this call ("", "ja", or "zh")
	running   *ttsTurn   // turn currently owned by the worker goroutine
	pending   []*ttsTurn // FIFO queue of turns waiting for the worker goroutine
	cancelled []uint64   // queued turns cancelled before the worker picked them up
	wake      chan struct{}
	wg        sync.WaitGroup
}

type ttsTurn struct {
	gen       uint64
	voice     string
	ctx       context.Context
	cancel    context.CancelFunc
	chunker   *ttsChunker
	queue     []string // protected by ttsBridge.mu
	textEnded bool     // protected by ttsBridge.mu
	lang      string   // inferred language for this turn ("", "ja", or "zh"); protected by ttsBridge.mu
	hanCount  int      // Han runes received so far in this turn; protected by ttsBridge.mu
	notify    chan struct{}
}

type ttsPrefetchChunk struct {
	pcm  []byte
	rate int
}

func newTTSBridge(cfg ttsBridgeConfig) *ttsBridge {
	rate := cfg.outputRate
	if !validTTSRate(rate) {
		rate = ttsDefaultRate
	}
	maxPreroll := cfg.maxPreroll
	if maxPreroll <= 0 {
		maxPreroll = ttsMaxPreroll
	}
	perUnit := cfg.waitPerUnit
	switch {
	case perUnit == 0:
		perUnit = ttsWaitPerUnit
	case perUnit < 0:
		perUnit = 0
	}
	backoff := cfg.retryBackoff
	if backoff <= 0 {
		backoff = ttsRetryBackoff
	}
	b := &ttsBridge{
		client:          cfg.client,
		outputRate:      rate,
		chunkerCfg:      cfg.chunker.normalized(),
		disablePrefetch: cfg.disablePrefetch,
		disablePreroll:  cfg.disablePreroll,
		sharedSpeed:     cfg.sharedSpeed,
		speeds:          map[string]*ttsSynthStats{},
		whole:           map[string]bool{},
		maxPreroll:      maxPreroll,
		waitPerUnit:     perUnit,
		retryBackoff:    backoff,
		onStart:         cfg.onStart,
		onFrame:         cfg.onFrame,
		onDone:          cfg.onDone,
		onError:         cfg.onError,
		onPiece:         cfg.onPiece,
		logf:            cfg.logf,
		wake:            make(chan struct{}, 1),
	}
	b.wg.Add(1)
	go b.loop()
	return b
}

// StartTurn begins a new turn for voice, cancelling any active or queued turns first, and returns
// its generation number (or 0 if the bridge is closed). Never blocks.
func (b *ttsBridge) StartTurn(voice string) uint64 {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0
	}
	cancelRunning := b.cancelAllLocked()
	gen := b.enqueueLocked(voice)
	b.mu.Unlock()

	if cancelRunning != nil {
		cancelRunning()
	}
	signalChan(b.wake)
	return gen
}

// EnqueueTurn appends a new turn for voice after any currently active or queued turns without
// cancelling them, and returns its generation number (or 0 if the bridge is closed). Never blocks.
func (b *ttsBridge) EnqueueTurn(voice string) uint64 {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0
	}
	gen := b.enqueueLocked(voice)
	b.mu.Unlock()

	signalChan(b.wake)
	return gen
}

func (b *ttsBridge) enqueueLocked(voice string) uint64 {
	gen := b.nextGen.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	chunker := newTTSChunker(b.chunkerCfg)
	chunker.whole = b.answersWholeLocked(voice)
	t := &ttsTurn{
		gen:     gen,
		voice:   voice,
		ctx:     ctx,
		cancel:  cancel,
		chunker: chunker,
		notify:  make(chan struct{}, 1),
	}
	b.pending = append(b.pending, t)
	b.active.Store(true)
	return gen
}

// Feed pushes a streamed text delta to generation gen. Calls for an old or unknown generation
// or after EndText are ignored. Never blocks.
func (b *ttsBridge) Feed(gen uint64, delta string) {
	if delta == "" || gen == 0 {
		return
	}
	b.mu.Lock()
	t := b.turnForGenLocked(gen)
	if t == nil || t.textEnded {
		b.mu.Unlock()
		return
	}
	t.observeText(delta)
	pieces := t.chunker.Push(delta)
	if len(pieces) > 0 {
		t.queue = append(t.queue, pieces...)
	}
	notify := t.notify
	b.mu.Unlock()

	if len(pieces) > 0 {
		signalChan(notify)
	}
}

// EndText marks the end of streamed text for generation gen and flushes any remaining clause
// from the chunker. Never blocks.
func (b *ttsBridge) EndText(gen uint64) {
	if gen == 0 {
		return
	}
	b.mu.Lock()
	t := b.turnForGenLocked(gen)
	if t == nil || t.textEnded {
		b.mu.Unlock()
		return
	}
	if pieces := t.chunker.Flush(); len(pieces) > 0 {
		t.queue = append(t.queue, pieces...)
	}
	t.textEnded = true
	notify := t.notify
	b.mu.Unlock()

	signalChan(notify)
}

// Cancel aborts the active turn and all queued turns immediately: advances the cancel watermark,
// cancels in-flight HTTP requests, and marks the bridge inactive. Never blocks.
func (b *ttsBridge) Cancel() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	cancelRunning := b.cancelAllLocked()
	b.mu.Unlock()

	if cancelRunning != nil {
		cancelRunning()
	}
	signalChan(b.wake)
}

// CancelTurn aborts a single queued or active turn by generation without disturbing other turns.
// Never blocks.
func (b *ttsBridge) CancelTurn(gen uint64) bool {
	if gen == 0 {
		return false
	}
	b.mu.Lock()
	if b.closed || gen <= b.cancelBefore.Load() {
		b.mu.Unlock()
		return false
	}
	if b.running != nil && b.running.gen == gen {
		cancel := b.running.cancel
		b.mu.Unlock()
		cancel()
		b.mu.Lock()
		b.updateActiveLocked()
		b.mu.Unlock()
		signalChan(b.wake)
		return true
	}
	for i, p := range b.pending {
		if p.gen == gen {
			b.pending = append(b.pending[:i], b.pending[i+1:]...)
			b.cancelled = append(b.cancelled, p.gen)
			cancel := p.cancel
			b.updateActiveLocked()
			b.mu.Unlock()
			cancel()
			signalChan(b.wake)
			return true
		}
	}
	b.mu.Unlock()
	return false
}

// Active reports whether any uncancelled turn is currently running or queued. Never blocks.
func (b *ttsBridge) Active() bool {
	return b.active.Load()
}

// Close cancels any active or queued turns, stops accepting new turns, and waits for all bridge
// goroutines to exit. Call Close without holding any mutex that callbacks acquire.
func (b *ttsBridge) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.wg.Wait()
		return
	}
	b.closed = true
	cancelRunning := b.cancelAllLocked()
	b.mu.Unlock()

	if cancelRunning != nil {
		cancelRunning()
	}
	signalChan(b.wake)
	b.wg.Wait()
	b.client.closeIdle()
}

// cancelAllLocked marks every queued and running turn as cancelled (b.mu held) and returns
// the running turn's cancel func (if any) to call outside the lock.
func (b *ttsBridge) cancelAllLocked() context.CancelFunc {
	b.cancelBefore.Store(b.nextGen.Load())
	for _, p := range b.pending {
		b.cancelled = append(b.cancelled, p.gen)
		p.cancel()
	}
	b.pending = nil
	b.active.Store(false)
	if b.running != nil {
		return b.running.cancel
	}
	return nil
}

func (b *ttsBridge) updateActiveLocked() {
	hasRunning := b.running != nil && b.running.gen > b.cancelBefore.Load() && b.running.ctx.Err() == nil
	b.active.Store(!b.closed && (hasRunning || len(b.pending) > 0))
}

// answersWholeLocked says whether the endpoint was measured to answer voice's pieces whole (b.mu held): in this
// call, else in an earlier one (ttsSpeeds). Nothing measured yet counts as streaming, today's piece shape.
func (b *ttsBridge) answersWholeLocked(voice string) bool {
	if w, ok := b.whole[voice]; ok {
		return w
	}
	if !b.sharedSpeed {
		return false
	}
	ttsSpeeds.Lock()
	s := ttsSpeeds.m[b.speedKey(voice)]
	ttsSpeeds.Unlock()
	return s.answersWhole()
}

func (b *ttsBridge) turnForGenLocked(gen uint64) *ttsTurn {
	if b.closed || gen == 0 || gen <= b.cancelBefore.Load() {
		return nil
	}
	if b.running != nil && b.running.gen == gen && b.running.ctx.Err() == nil {
		return b.running
	}
	for _, p := range b.pending {
		if p.gen == gen {
			return p
		}
	}
	return nil
}

func (b *ttsBridge) loop() {
	defer b.wg.Done()
	for {
		b.mu.Lock()
		cancelled := b.cancelled
		b.cancelled = nil
		var next *ttsTurn
		if len(b.pending) > 0 {
			next = b.pending[0]
			b.pending[0] = nil
			b.pending = b.pending[1:]
			b.running = next
		}
		closed := b.closed
		b.mu.Unlock()

		for _, g := range cancelled {
			b.deliverDone(g, true, nil)
		}
		if next != nil {
			b.runTurn(next)
			b.mu.Lock()
			if b.running == next {
				b.running = nil
				b.updateActiveLocked()
			}
			b.mu.Unlock()
			continue
		}
		if closed {
			return
		}
		<-b.wake
	}
}

// ttsPiece is one piece of a turn's text sent to the speech endpoint.
type ttsPiece struct {
	index int // 1-based within the turn
	text  string
	units int // speech units (ttsSpeechUnits)
}

// ttsFlight is one request for a piece. Its audio is buffered in full, up to ttsMaxPieceBytes (16 MiB;
// a piece is a few hundred KiB), so a piece answered ahead never stalls on the piece being played.
type ttsFlight struct {
	piece     ttsPiece
	send      int // 1-based send of this piece
	ctx       context.Context
	cancel    context.CancelFunc
	clock     chan struct{} // closed when the endpoint can start on this piece; nil: started at send
	clockOnce sync.Once
	busyAt    atomic.Int64 // unix nanos the first-audio clock started
	firstAt   atomic.Int64 // unix nanos of the first audio byte
	more      chan struct{}
	done      chan struct{}

	mu     sync.Mutex
	chunks []ttsPrefetchChunk

	doneAt time.Time // written before done closes
	err    error     // written before done closes
}

func (f *ttsFlight) startClock() {
	f.clockOnce.Do(func() {
		f.busyAt.Store(time.Now().UnixNano())
		if f.clock != nil {
			close(f.clock)
		}
	})
}

func (f *ttsFlight) finished() bool {
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

// take returns the audio buffered so far and whether the request has finished (then nothing follows).
func (f *ttsFlight) take() ([]ttsPrefetchChunk, bool) {
	fin := f.finished()
	f.mu.Lock()
	c := f.chunks
	f.chunks = nil
	f.mu.Unlock()
	return c, fin
}

// busyFor is how long the endpoint has had this piece (0 while it waits behind the piece before it).
func (f *ttsFlight) busyFor(now time.Time) time.Duration {
	at := f.busyAt.Load()
	if at == 0 {
		return 0
	}
	return now.Sub(time.Unix(0, at))
}

// send starts a request for p. With deferClock, its first-audio clock starts only when startClock is
// called (the piece before it has arrived); otherwise at once.
func (b *ttsBridge) send(t *ttsTurn, p ttsPiece, send int, deferClock bool) *ttsFlight {
	ctx, cancel := context.WithCancel(t.ctx)
	f := &ttsFlight{piece: p, send: send, ctx: ctx, cancel: cancel, more: make(chan struct{}, 1), done: make(chan struct{})}
	var clock <-chan struct{}
	if deferClock {
		f.clock = make(chan struct{})
		clock = f.clock
	} else {
		f.startClock()
	}
	wait := b.client.headerTimeout + time.Duration(p.units)*b.waitPerUnit
	lang := b.turnLang(t)
	go func() {
		defer close(f.done)
		total := 0
		err := b.client.streamPiece(ctx, p.text, t.voice, ttsPieceOpts{
			firstAudio:   wait,
			startClock:   clock,
			onFirstAudio: func() { f.firstAt.Store(time.Now().UnixNano()) },
			language:     lang,
		}, func(pcm []byte, rate int) error {
			if total += len(pcm); total > ttsMaxPieceBytes {
				return errTTSPieceTooLong
			}
			f.mu.Lock()
			f.chunks = append(f.chunks, ttsPrefetchChunk{pcm: pcm, rate: rate})
			f.mu.Unlock()
			signalChan(f.more)
			return nil
		})
		f.doneAt = time.Now()
		f.err = err
	}()
	return f
}

// ttsPieceError is a piece whose text was not (fully) spoken. Its message never carries the text,
// the endpoint's address or its key.
type ttsPieceError struct {
	piece ttsPiece
	sends int
	audio time.Duration // audio played before the piece broke off (0: none)
	err   error
}

func (e *ttsPieceError) Error() string {
	if e.audio > 0 {
		return fmt.Sprintf("piece %d (%d units) cut short after %dms of audio: %s", e.piece.index, e.piece.units, e.audio.Milliseconds(), transportError(e.err))
	}
	sends := "send"
	if e.sends != 1 {
		sends = "sends"
	}
	return fmt.Sprintf("piece %d (%d units) not spoken after %d %s: %s", e.piece.index, e.piece.units, e.sends, sends, transportError(e.err))
}

// ttsRetry says whether a piece that produced no audio is sent again, and after what pause.
func (b *ttsBridge) ttsRetry(err error, send int) (bool, time.Duration) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, 0
	}
	var first *ttsFirstAudioError
	if errors.As(err, &first) {
		return send < ttsPieceAttempts, 0
	}
	var status *ttsStatusError
	if errors.As(err, &status) {
		pause := b.retryBackoff
		if status.retryAfter > 0 {
			pause = min(status.retryAfter, ttsMaxRetryBackoff)
		}
		switch {
		case status.status == http.StatusTooManyRequests:
			return send < ttsBusyAttempts, pause
		case status.status == http.StatusRequestTimeout || status.status >= 500:
			return send < ttsPieceAttempts, pause
		}
		return false, 0
	}
	return send < ttsPieceAttempts, b.retryBackoff
}

// ttsTurnStats is what one turn's log line reports (numbers only).
type ttsTurnStats struct {
	pieces, units      int
	audio              time.Duration
	busy               time.Duration
	firstMin, firstMax time.Duration
	whole              int // pieces whose audio arrived in a single burst
	resent             int
	cut                int // pieces cut short after some audio
	unspoken           int // pieces with no audio at all
	unspokenUnits      int
}

// piece counts a piece that produced audio. busy, first and burst are clamped to zero: an endpoint that
// works on the piece sent ahead before the current one is done can answer it before its clock starts.
func (s *ttsTurnStats) piece(units int, audio, busy, first, burst time.Duration) {
	busy, first, burst = max(busy, 0), max(first, 0), max(burst, 0)
	s.pieces++
	s.units += units
	s.audio += audio
	s.busy += busy
	if s.pieces == 1 || first < s.firstMin {
		s.firstMin = first
	}
	if first > s.firstMax {
		s.firstMax = first
	}
	if burst < 50*time.Millisecond {
		s.whole++
	}
}

func (b *ttsBridge) runTurn(t *ttsTurn) {
	defer t.cancel()

	framer := newTTSFramer(b.outputRate)
	var lastErr error
	var head, ahead *ttsFlight
	started := false
	pieceNo := 0
	failedInRow := 0
	skipped, skippedUnits, turnBytes := 0, 0, 0
	var ts ttsTurnStats

	isStale := func() bool {
		return t.ctx.Err() != nil || t.gen <= b.cancelBefore.Load()
	}
	speed := b.speed(t.voice)
	_, measured := speed.model()
	hold := &ttsHold{
		// With nothing measured for this endpoint and voice yet, the first audio plays at once (as a
		// fast endpoint wants); once a piece has been measured the turn pre-rolls from its start.
		on:   !b.disablePreroll && measured,
		rate: b.outputRate,
		max:  b.maxPreroll,
		emit: func(frame []byte) error {
			if isStale() {
				return context.Canceled
			}
			if b.onFrame != nil {
				b.onFrame(t.gen, frame)
			}
			return nil
		},
	}

	defer func() {
		hold.drop()
		for _, f := range []*ttsFlight{head, ahead} {
			if f != nil {
				f.cancel()
				<-f.done
			}
		}
	}()

	cancelled := func() {
		hold.drop()
		b.finishTurn(t, true, nil)
	}

	nextPiece := func(text string) ttsPiece {
		pieceNo++
		return ttsPiece{index: pieceNo, text: text, units: ttsSpeechUnits(text)}
	}

	// popNext returns the next piece to send, skipping (and counting) pieces once the endpoint
	// failed ttsGiveUpAfterFailed pieces in a row.
	popNext := func() (ttsPiece, bool) {
		for {
			text, ok := b.popPiece(t)
			if !ok {
				return ttsPiece{}, false
			}
			p := nextPiece(text)
			if failedInRow >= ttsGiveUpAfterFailed {
				skipped++
				skippedUnits += p.units
				continue
			}
			return p, true
		}
	}

	checkPreroll := func(headAudio time.Duration) error {
		if !hold.holding() {
			return nil
		}
		if hold.due(hold.now()) {
			return hold.releaseCapped(true)
		}
		if b.prerollReady(t, speed, hold, head, ahead, headAudio) {
			return hold.release()
		}
		return nil
	}
	// maybeRehold holds a piece's audio again when playback has already run dry and the rest would
	// not play through: one longer pause instead of a stall before every piece.
	maybeRehold := func() {
		if b.disablePreroll || hold.holding() || !hold.dry() {
			return
		}
		if _, ok := speed.model(); !ok {
			return
		}
		if !b.prerollReady(t, speed, hold, head, ahead, 0) {
			hold.rehold()
		}
	}

	for {
		if isStale() {
			cancelled()
			return
		}

		if head == nil {
			if ahead != nil {
				head, ahead = ahead, nil
				head.startClock()
			} else {
				p, ok := popNext()
				if !ok {
					empty, ended := b.queueState(t)
					if !empty {
						continue
					}
					if ended {
						if err := framer.flush(hold.push); err != nil || isStale() {
							cancelled()
							return
						}
						if err := hold.release(); err != nil || isStale() {
							cancelled()
							return
						}
						b.logTurn(t.gen, &ts, hold, skipped, skippedUnits)
						b.finishTurn(t, false, lastErr)
						return
					}
					if err := checkPreroll(0); err != nil || isStale() {
						cancelled()
						return
					}
					recheckC, stopRecheck := hold.recheckTimer()
					select {
					case <-t.notify:
					case <-recheckC:
					case <-t.ctx.Done():
						stopRecheck()
						cancelled()
						return
					}
					stopRecheck()
					continue
				}
				if !started {
					started = true
					if b.onStart != nil {
						b.onStart(t.gen)
					}
					if isStale() {
						cancelled()
						return
					}
				}
				if b.client == nil {
					continue
				}
				head = b.send(t, p, 1, false)
			}
		}

		var resampler *ttsResampler
		resamplerRate := 0
		var outBytes int
		gotAudio := false
		handleChunk := func(pcm []byte, rate int) error {
			if !gotAudio {
				gotAudio = true
				// Once the current piece is answering, send the next queued piece so it waits in the
				// endpoint's queue instead of after a round trip; never more than one ahead.
				if ahead == nil && !b.disablePrefetch {
					if p, ok := popNext(); ok {
						ahead = b.send(t, p, 1, true)
					}
				}
			}
			if resampler == nil || resamplerRate != rate {
				if resampler != nil {
					if tail := resampler.flush(); len(tail) > 0 {
						outBytes += len(tail)
						if err := framer.push(tail, hold.push); err != nil {
							return err
						}
					}
				}
				resampler = newTTSResampler(rate, b.outputRate)
				resamplerRate = rate
			}
			out := resampler.process(pcm)
			if len(out) == 0 {
				return nil
			}
			outBytes += len(out)
			return framer.push(out, hold.push)
		}

		// Drain the head piece as its audio arrives.
		for {
			chunks, fin := head.take()
			if len(chunks) > 0 && !gotAudio {
				maybeRehold()
			}
			for _, ch := range chunks {
				if isStale() {
					cancelled()
					return
				}
				if err := handleChunk(ch.pcm, ch.rate); err != nil {
					cancelled()
					return
				}
			}
			if len(chunks) > 0 {
				if err := checkPreroll(pcmDuration(outBytes, b.outputRate)); err != nil || isStale() {
					cancelled()
					return
				}
			}
			if fin {
				break
			}
			// While audio is held and this piece has not answered yet, the hold is judged again on a timer, not only
			// when audio arrives: the endpoint keeps working on the pieces in flight, so with time alone the rest is
			// predicted to arrive sooner. An endpoint that answers whole pieces sends nothing until a piece is done,
			// and a hold that only just missed would otherwise last until the whole next piece had been synthesized.
			// Once the piece answers, its arrivals judge the hold: the prediction takes the rest of a piece to come
			// evenly, and an endpoint that streams by punctuation sends it a clause at a time.
			wait := hold.recheckTimer
			if gotAudio {
				wait = hold.capTimer
			}
			recheckC, stopRecheck := wait()
			select {
			case <-head.more:
			case <-head.done:
			case <-recheckC:
				if err := checkPreroll(pcmDuration(outBytes, b.outputRate)); err != nil || isStale() {
					stopRecheck()
					cancelled()
					return
				}
			case <-t.ctx.Done():
				stopRecheck()
				cancelled()
				return
			}
			stopRecheck()
		}
		if isStale() {
			cancelled()
			return
		}
		if ahead != nil {
			ahead.startClock() // the endpoint is free for the piece sent ahead
		}

		err := head.err
		if resampler != nil {
			if tail := resampler.flush(); len(tail) > 0 {
				outBytes += len(tail)
				if perr := framer.push(tail, hold.push); perr != nil || isStale() {
					cancelled()
					return
				}
			}
		}
		audio := pcmDuration(outBytes, b.outputRate)
		if err == nil && !gotAudio && head.piece.units > 0 {
			err = errTTSNoAudio // an answer with no audio is a failed piece, not a spoken one
		}
		if turnBytes += outBytes; err == nil && gotAudio && b.onPiece != nil {
			b.onPiece(t.gen, head.piece.text, pcmDuration(turnBytes, b.outputRate)) // what of the turn was heard (#33179)
		}
		if gotAudio {
			// Measured for pre-roll only when the piece arrived whole; counted for the log either way.
			now := head.doneAt
			busy := head.busyFor(now)
			first := time.Duration(0)
			burst := time.Duration(0)
			if at := head.firstAt.Load(); at != 0 {
				firstAt := time.Unix(0, at)
				if busyAt := head.busyAt.Load(); busyAt != 0 {
					first = firstAt.Sub(time.Unix(0, busyAt))
				}
				burst = now.Sub(firstAt)
			}
			// A piece too short to measure changes nothing: storing the unchanged speed would put this call's
			// (possibly empty) copy over what another call measured in the meantime.
			if err == nil && speed.add(audio, busy, first, head.piece.units) {
				speed.shape(busy, first, ttsHasPause(head.piece.text))
				b.storeSpeed(t.voice, speed)
				b.mu.Lock()
				b.whole[t.voice] = speed.answersWhole()
				b.mu.Unlock()
			}
			ts.piece(head.piece.units, audio, busy, first, burst)
		}
		if err != nil {
			if retry, pause := b.ttsRetry(err, head.send); retry && !gotAudio {
				b.log("tts: piece %d of turn %d (%d units) got no audio (send %d): %s; sending it again", head.piece.index, t.gen, head.piece.units, head.send, transportError(err))
				ts.resent++
				if pause > 0 {
					timer := time.NewTimer(pause)
					for waiting := true; waiting; {
						capC, stopCap := hold.capTimer()
						select {
						case <-timer.C:
							waiting = false
						case <-capC:
							if err := hold.releaseCapped(true); err != nil || isStale() {
								stopCap()
								timer.Stop()
								cancelled()
								return
							}
						case <-t.ctx.Done():
							stopCap()
							timer.Stop()
							cancelled()
							return
						}
						stopCap()
					}
				}
				// No piece is ahead of it: the piece ahead is only sent once the current one answers.
				head.cancel()
				head = b.send(t, head.piece, head.send+1, false)
				continue
			}
			perr := &ttsPieceError{piece: head.piece, sends: head.send, err: err}
			if gotAudio {
				perr.audio = audio
				ts.cut++
			} else {
				failedInRow++
				ts.unspoken++
				ts.unspokenUnits += head.piece.units
			}
			lastErr = perr
			b.reportPieceError(t.gen, perr)
		} else if gotAudio {
			failedInRow = 0
		}
		head.cancel()
		head = nil
		if err := checkPreroll(0); err != nil || isStale() {
			cancelled()
			return
		}
	}
}

// prerollReady says whether a turn's held audio can start playing: with the endpoint's measured
// speed (fixed cost per request, synthesis time per second of audio, how early its first audio comes),
// every piece still to come is predicted to arrive before playback reaches it. Pieces are synthesized
// one after another, as a serial endpoint does. Nothing measured yet (the call's first piece) means
// keep holding until that piece has arrived.
func (b *ttsBridge) prerollReady(t *ttsTurn, speed *ttsSynthStats, h *ttsHold, head, ahead *ttsFlight, headAudio time.Duration) bool {
	b.mu.Lock()
	queued := make([]int, 0, len(t.queue))
	for _, q := range t.queue {
		queued = append(queued, ttsSpeechUnits(q))
	}
	ended := t.textEnded
	b.mu.Unlock()
	if head == nil && ahead == nil && len(queued) == 0 && ended {
		return true
	}
	m, ok := speed.model()
	if !ok {
		return false
	}
	now := time.Now()
	spu := speed.secondsPerUnit()
	margin := ttsPrerollMargin.Seconds()
	play := h.heldFor().Seconds() // when playback needs audio that has not arrived yet (from now)
	t0 := 0.0                     // when the endpoint is free for the next piece (from now)
	// keep is the spare audio wanted in hand when audio due at `at` arrives: the margin, but never
	// more than a quarter of the wait (tiny pieces from a fast endpoint need none).
	keep := func(at float64) float64 { return math.Min(margin, math.Max(at, 0)/4) }
	piece := func(units int, recv, busy float64) bool {
		d := math.Max(float64(units)*spu, recv)
		w := (m.a + m.k*d) * 1.1
		start := t0 - busy
		done := math.Max(start+w, 0)
		rem := math.Max(0, d-recv)
		if first := math.Max(start+m.f*w, 0); recv <= 0 && play < first+keep(first) {
			return false
		}
		if play+rem < done+keep(done) {
			return false
		}
		play += rem
		t0 = done
		return true
	}
	if head != nil && !piece(head.piece.units, headAudio.Seconds(), head.busyFor(now).Seconds()) {
		return false
	}
	if ahead != nil && !piece(ahead.piece.units, 0, ahead.busyFor(now).Seconds()) {
		return false
	}
	for _, u := range queued {
		if !piece(u, 0, 0) {
			return false
		}
	}
	return true
}

// logTurn writes one numbers-only line per spoken turn: how the endpoint answered and what pre-roll did.
func (b *ttsBridge) logTurn(gen uint64, s *ttsTurnStats, h *ttsHold, skipped, skippedUnits int) {
	if s.pieces == 0 && s.unspoken == 0 && s.cut == 0 && skipped == 0 {
		return
	}
	speed := "-"
	if s.audio > 0 {
		speed = fmt.Sprintf("%.2fx", s.busy.Seconds()/s.audio.Seconds())
	}
	line := fmt.Sprintf("tts pieces (turn %d): %d pieces %d units, %dms of audio, first audio %d-%dms after the endpoint could start, %d of %d in one burst, synthesis time %s of audio time, held %dms for pre-roll",
		gen, s.pieces, s.units, s.audio.Milliseconds(), s.firstMin.Milliseconds(), s.firstMax.Milliseconds(), s.whole, s.pieces, speed, h.heldWall().Milliseconds())
	if h.capped {
		line += " (pre-roll budget used up)"
	}
	if s.resent > 0 {
		line += fmt.Sprintf(", resent %d", s.resent)
	}
	if s.cut > 0 {
		line += fmt.Sprintf(", cut short %d", s.cut)
	}
	if s.unspoken > 0 {
		line += fmt.Sprintf(", not spoken %d (%d units)", s.unspoken, s.unspokenUnits)
	}
	if skipped > 0 {
		line += fmt.Sprintf(", %d more pieces (%d units) not sent after %d failed in a row", skipped, skippedUnits, ttsGiveUpAfterFailed)
	}
	b.log("%s", line)
}

// queueState reports whether the turn has no piece waiting and whether its text has ended.
func (b *ttsBridge) queueState(t *ttsTurn) (empty, ended bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(t.queue) == 0, t.textEnded
}

// ttsHold keeps a turn's ready frames back until pre-roll says playback will not catch up with
// synthesis, then sends them and lets every later frame through at once. The turn's holds together
// last at most max (the budget), and never more audio than max is kept back. Used only by the bridge's
// worker goroutine (runTurn), so frames always reach onFrame from there; runTurn's waits include the
// hold's deadline (capTimer), or the deadline and a re-check every ttsPrerollRecheck (recheckTimer), and
// release it when due or ready.
type ttsHold struct {
	on      bool
	rate    int
	max     time.Duration
	emit    func(frame []byte) error
	frames  [][]byte
	bytes   int
	since   time.Time        // when the current hold first kept audio back (zero: nothing held yet)
	waited  time.Duration    // ready audio kept back in this turn's finished holds
	capped  bool             // a hold ran out of budget; no further hold this turn
	playEnd time.Time        // when the audio sent so far finishes playing, in real time
	clock   func() time.Time // nil: time.Now (tests set their own)
}

func (h *ttsHold) now() time.Time {
	if h.clock != nil {
		return h.clock()
	}
	return time.Now()
}

// send emits a frame and advances the estimate of when playback runs out.
func (h *ttsHold) send(frame []byte) error {
	if err := h.emit(frame); err != nil {
		return err
	}
	now := h.now()
	if h.playEnd.Before(now) {
		h.playEnd = now
	}
	h.playEnd = h.playEnd.Add(pcmDuration(len(frame), h.rate))
	return nil
}

// dry says whether everything sent so far has played out.
func (h *ttsHold) dry() bool { return !h.now().Before(h.playEnd) }

// left is the turn's hold budget still unspent at now.
func (h *ttsHold) left(now time.Time) time.Duration {
	spent := h.waited
	if !h.since.IsZero() {
		spent += now.Sub(h.since)
	}
	return h.max - spent
}

// rehold starts holding frames again, if the turn has budget left; it reports whether it did.
func (h *ttsHold) rehold() bool {
	if h.on || h.capped || h.left(h.now()) <= 0 {
		return false
	}
	h.on = true
	return true
}

// push holds frame while holding, else sends it. Holding more audio than the budget releases the hold.
func (h *ttsHold) push(frame []byte) error {
	if !h.on {
		return h.send(frame)
	}
	if h.since.IsZero() {
		h.since = h.now()
	}
	h.frames = append(h.frames, frame)
	h.bytes += len(frame)
	if pcmDuration(h.bytes, h.rate) >= h.max {
		return h.releaseCapped(true)
	}
	return nil
}

// due says whether the current hold has used up the turn's budget.
func (h *ttsHold) due(now time.Time) bool { return h.on && !h.since.IsZero() && h.left(now) <= 0 }

// capTimer returns a channel that fires when the current hold's budget runs out (nil when nothing is
// held), and the function that stops it.
func (h *ttsHold) capTimer() (<-chan time.Time, func()) {
	if !h.on || h.since.IsZero() {
		return nil, func() {}
	}
	t := time.NewTimer(max(h.left(h.now()), 0))
	return t.C, func() { t.Stop() }
}

// recheckTimer is capTimer that also fires ttsPrerollRecheck from now, so the hold is judged again (and released
// when due or ready) while it keeps audio back.
func (h *ttsHold) recheckTimer() (<-chan time.Time, func()) {
	if !h.on || h.since.IsZero() {
		return nil, func() {}
	}
	t := time.NewTimer(min(max(h.left(h.now()), 0), ttsPrerollRecheck))
	return t.C, func() { t.Stop() }
}

func (h *ttsHold) release() error { return h.releaseCapped(false) }

func (h *ttsHold) releaseCapped(capped bool) error {
	if !h.on {
		return nil
	}
	h.on = false
	if !h.since.IsZero() {
		h.waited += h.now().Sub(h.since)
		h.since = time.Time{}
		h.capped = h.capped || capped
	}
	frames := h.frames
	h.frames, h.bytes = nil, 0
	for _, f := range frames {
		if err := h.send(f); err != nil {
			return err
		}
	}
	return nil
}

// drop discards held frames without sending them (the turn was cancelled).
func (h *ttsHold) drop() {
	h.on = false
	h.frames, h.bytes = nil, 0
}

func (h *ttsHold) holding() bool { return h.on }

// heldFor is how much audio is held.
func (h *ttsHold) heldFor() time.Duration { return pcmDuration(h.bytes, h.rate) }

// heldWall is how long ready audio was kept back this turn, summed over holds.
func (h *ttsHold) heldWall() time.Duration {
	if h.since.IsZero() {
		return h.waited
	}
	return h.waited + h.now().Sub(h.since)
}

// ttsSynthStats measures the endpoint over a call, recent pieces weighing more: a fixed cost per
// request plus synthesis time per second of audio (a + k*d, least squares over pieces of different
// lengths, else the plain ratio), the share of that time before the first audio comes (f: about 1 for
// an endpoint that answers whole pieces, small for one that streams), and audio seconds per speech unit.
// One odd piece cannot poison it: pieces under ttsMinSampleAudio are ignored, each piece's synthesis time
// is kept within [ttsMinK*d, ttsMaxK*d + ttsMaxA] and its audio per unit within [ttsMinSPU, ttsMaxSPU],
// and the model's k and the audio per unit stay within the same bounds.
type ttsSynthStats struct {
	w, x, y, xx, xy float64 // weighted sums over pieces of audio seconds (x) and synthesis seconds (y)
	first, units    float64
	// How pieces' audio came (shape), for answersWhole. streamed: a piece's audio began well before the piece was done
	// (ttsStreamedEarly), which an endpoint that answers whole pieces never does; kept for good. wholePaused: a piece with
	// a pause inside it came whole, which an endpoint that streams clause by clause would not have done.
	streamed, wholePaused bool
}

// ttsSynthModel is a + k*d per piece of d audio seconds, f of it before the first audio; fit says a and k come
// from pieces of different lengths (else a is 0 and k the plain ratio, the fixed cost folded into it).
type ttsSynthModel struct {
	a, k, f float64
	fit     bool
}

const (
	ttsStatsDecay     = 0.7
	ttsMinSampleAudio = 100 * time.Millisecond
	ttsMinK, ttsMaxK  = 0.05, 10.0 // synthesis seconds per audio second
	ttsMaxA           = 5.0        // fixed seconds per request
	ttsMinSPU         = 0.05       // audio seconds per speech unit
	ttsMaxSPU         = 1.0
	ttsDefaultSPU     = 0.2
	ttsWholeShare     = 0.75 // net of the fixed cost, the share of synthesis before the first audio of whole pieces
	ttsWholeMinK      = 0.25 // and the least synthesis per audio second (ttsSynthStats.answersWhole)
)

// ttsStreamedEarly: a piece whose audio began this long (and a quarter of its time) before it was done streamed.
const ttsStreamedEarly = 300 * time.Millisecond

func clampFloat(v, lo, hi float64) float64 { return math.Min(math.Max(v, lo), hi) }

// add measures one piece; it says false, changing nothing, for a piece too short to measure.
func (s *ttsSynthStats) add(audio, busy, first time.Duration, units int) bool {
	if audio < ttsMinSampleAudio || busy <= 0 || units <= 0 {
		return false
	}
	x := audio.Seconds()
	y := clampFloat(busy.Seconds(), ttsMinK*x, ttsMaxK*x+ttsMaxA)
	u := x / clampFloat(x/float64(units), ttsMinSPU, ttsMaxSPU)
	s.w = s.w*ttsStatsDecay + 1
	s.x = s.x*ttsStatsDecay + x
	s.y = s.y*ttsStatsDecay + y
	s.xx = s.xx*ttsStatsDecay + x*x
	s.xy = s.xy*ttsStatsDecay + x*y
	s.first = s.first*ttsStatsDecay + clampFloat(first.Seconds(), 0, y)
	s.units = s.units*ttsStatsDecay + u
	return true
}

// shape records how a measured piece's audio came: paused says the piece had a pause inside it (ttsHasPause).
func (s *ttsSynthStats) shape(busy, first time.Duration, paused bool) {
	if first <= 0 || busy <= 0 {
		return
	}
	switch early := busy - first; {
	case early >= ttsStreamedEarly && early >= busy/4:
		s.streamed = true
	case paused && first.Seconds() >= ttsWholeShare*busy.Seconds():
		s.wholePaused = true
	}
}

func (s *ttsSynthStats) model() (ttsSynthModel, bool) {
	if s.w == 0 || s.x <= 0 || s.y <= 0 {
		return ttsSynthModel{}, false
	}
	m := ttsSynthModel{k: clampFloat(s.y/s.x, ttsMinK, ttsMaxK), f: clampFloat(s.first/s.y, 0, 1)}
	if den := s.w*s.xx - s.x*s.x; den > 0.05*s.w*s.xx {
		k := clampFloat((s.w*s.xy-s.x*s.y)/den, ttsMinK, ttsMaxK)
		if a := (s.y - k*s.x) / s.w; a >= 0 && a <= ttsMaxA {
			m.a, m.k, m.fit = a, k, true
		}
	}
	return m, true
}

// answersWhole says whether the endpoint was measured to answer pieces whole, so a smaller first piece is heard
// sooner (ttsChunker.whole): net of the fixed cost per request, its first audio comes after at least ttsWholeShare of a
// piece's synthesis, and that synthesis takes at least ttsWholeMinK per audio second. The fixed cost is known only from
// pieces of different lengths (m.fit); until then the answer is no, since a round trip would look like synthesis
// before the first audio and a fast endpoint that streams would count as whole. An endpoint that streams clause by
// clause answers a one-clause piece whole, so the answer also waits for a piece with a pause inside it to come whole
// (s.wholePaused), and once any piece has streamed (s.streamed) it is no for good: the shape never flips back and forth
// with the replies.
func (s *ttsSynthStats) answersWhole() bool {
	m, ok := s.model()
	if s.streamed || !s.wholePaused || !ok || !m.fit || m.k < ttsWholeMinK {
		return false
	}
	synth := s.y - m.a*s.w
	return synth > 0 && s.first-m.a*s.w >= ttsWholeShare*synth
}

// secondsPerUnit is audio seconds per speech unit (ttsDefaultSPU before anything is measured).
func (s *ttsSynthStats) secondsPerUnit() float64 {
	if s.units <= 0 || s.x <= 0 {
		return ttsDefaultSPU
	}
	return clampFloat(s.x/s.units, ttsMinSPU, ttsMaxSPU)
}

// ttsSpeeds remembers each endpoint's measured speed (by speech URL, model and voice; never a key)
// across calls, so a call's first reply pre-rolls from its first piece.
var ttsSpeeds = struct {
	sync.Mutex
	m map[string]ttsSynthStats
}{m: map[string]ttsSynthStats{}}

const ttsSpeedsMax = 64

func (b *ttsBridge) speedKey(voice string) string {
	if b.client == nil {
		return ""
	}
	return b.client.speechURL + "\x00" + b.client.model + "\x00" + voice
}

// speed returns the measured speed for voice, starting from what earlier calls measured.
func (b *ttsBridge) speed(voice string) *ttsSynthStats {
	if s := b.speeds[voice]; s != nil {
		return s
	}
	s := &ttsSynthStats{}
	if b.sharedSpeed {
		ttsSpeeds.Lock()
		*s = ttsSpeeds.m[b.speedKey(voice)]
		ttsSpeeds.Unlock()
	}
	b.speeds[voice] = s
	return s
}

func (b *ttsBridge) storeSpeed(voice string, s *ttsSynthStats) {
	if !b.sharedSpeed {
		return
	}
	key := b.speedKey(voice)
	ttsSpeeds.Lock()
	defer ttsSpeeds.Unlock()
	old, ok := ttsSpeeds.m[key]
	if !ok && len(ttsSpeeds.m) >= ttsSpeedsMax {
		for k := range ttsSpeeds.m {
			delete(ttsSpeeds.m, k)
			break
		}
	}
	stored := *s // another call may have seen how pieces come since this one started
	stored.streamed = stored.streamed || old.streamed
	stored.wholePaused = stored.wholePaused || old.wholePaused
	ttsSpeeds.m[key] = stored
}

// ttsHasPause says whether text has a pause inside it: a sentence end or weak pause with more to say after it (not one
// inside a number or word, such as "3.14" or "1,000").
func ttsHasPause(text string) bool {
	runes := []rune(text)
	for i, r := range runes {
		if !isStrongPunct(r) && !isWeakPunct(r) {
			continue
		}
		if i > 0 && i+1 < len(runes) && isWordRune(runes[i-1]) && isWordRune(runes[i+1]) {
			continue
		}
		if hasTTSSpeakableRune(string(runes[i+1:])) {
			return true
		}
	}
	return false
}

// ttsSpeechUnits weighs text as the chunker does: 1 per CJK character, 2 per other word.
func ttsSpeechUnits(s string) int {
	units := 0
	inWord := false
	for _, r := range s {
		switch {
		case isCJK(r):
			units++
			inWord = false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if !inWord {
				units += 2
				inWord = true
			}
		default:
			inWord = false
		}
	}
	return units
}

func (b *ttsBridge) popPiece(t *ttsTurn) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(t.queue) == 0 {
		return "", false
	}
	piece := t.queue[0]
	t.queue[0] = "" // clear reference for GC
	t.queue = t.queue[1:]
	return piece, true
}

const ttsChineseHanThreshold = 8

// isTTSJapaneseMarker reports whether r is a hiragana, katakana, prolonged sound mark (U+30FC), or
// ideographic iteration mark (U+3005) indicating a Japanese reply.
func isTTSJapaneseMarker(r rune) bool {
	return (r >= 0x3041 && r <= 0x3096) ||
		(r >= 0x30A1 && r <= 0x30FA) ||
		r == 0x30FC ||
		r == 0x3005
}

// observeText updates the turn's inferred language from newly arrived text (ttsBridge.mu held).
// Any kana or U+3005 locks the turn to "ja" for the rest of the turn; otherwise >= 8 Han runes
// without kana infers "zh". Turns with neither kana nor Han characters (such as English-only or
// symbol-only replies) stay undecided ("") with hanCount == 0 and omit language.
func (t *ttsTurn) observeText(delta string) {
	if t.lang == "ja" {
		return
	}
	for _, r := range delta {
		if isTTSJapaneseMarker(r) {
			t.lang = "ja"
			return
		}
		if unicode.Is(unicode.Han, r) {
			t.hanCount++
		}
	}
	if t.lang == "" && t.hanCount >= ttsChineseHanThreshold {
		t.lang = "zh"
	}
}

// turnLang returns the language hint to send for a piece of turn t: the turn's own decided
// language if known; else the previous turn's language in this call only when the turn has
// received at least one Han character (so English-only or symbol-only turns do not inherit
// "ja"/"zh"); else "".
func (b *ttsBridge) turnLang(t *ttsTurn) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if t.lang != "" {
		return t.lang
	}
	if t.hanCount > 0 {
		return b.lastLang
	}
	return ""
}

func (b *ttsBridge) finishTurn(t *ttsTurn, cancelled bool, err error) {
	b.mu.Lock()
	if t.lang != "" {
		b.lastLang = t.lang
	}
	if b.running == t {
		b.running = nil
	}
	b.updateActiveLocked()
	b.mu.Unlock()
	b.deliverDone(t.gen, cancelled, err)
}

func (b *ttsBridge) deliverDone(gen uint64, cancelled bool, err error) {
	if b.onDone != nil {
		b.onDone(gen, cancelled, err)
	}
}

func (b *ttsBridge) reportPieceError(gen uint64, err error) {
	if b.onError != nil {
		b.onError(gen, err)
		return
	}
	b.log("tts: piece failed (gen %d): %v", gen, err)
}

func (b *ttsBridge) log(format string, args ...any) {
	if b.logf != nil {
		b.logf(format, args...)
	}
}

func signalChan(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
