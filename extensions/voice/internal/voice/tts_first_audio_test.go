package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// Time to first audio with a serial speech endpoint that answers whole pieces, on fake time (testing/synctest): the
// endpoint is an in-process http.RoundTripper, so a 30-second reply runs in an instant and every number is exact.

// serialTTS synthesizes one request at a time: each costs fixed plus perAudio times its audio, and the audio (perUnit
// per speech unit, a steady tone at 24 kHz) comes back whole once done, or in three parts as they are synthesized
// with stream set, or clause by clause with clauses set.
type serialTTS struct {
	fixed    time.Duration
	perAudio float64 // synthesis seconds per second of audio
	perUnit  time.Duration
	stream   bool
	// clauses: the endpoint streams by punctuation. It splits the text after each punctuation mark, synthesizes the
	// clauses in order and sends each as soon as it is done, in chunks of at most 0.5 s of audio; a text of one clause
	// comes whole.
	clauses bool

	mu        sync.Mutex
	busyUntil time.Time
	requests  []serialTTSRequest
}

// serialTTSRequest is one request: its text and when the endpoint started and finished it.
type serialTTSRequest struct {
	text        string
	start, done time.Time
}

func (s *serialTTS) RoundTrip(req *http.Request) (*http.Response, error) {
	var in struct {
		Input string `json:"input"`
	}
	if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
		return nil, err
	}
	audio := time.Duration(ttsSpeechUnits(in.Input)) * s.perUnit
	synth := s.fixed + time.Duration(float64(audio)*s.perAudio)
	s.mu.Lock()
	start := time.Now()
	if s.busyUntil.After(start) {
		start = s.busyUntil
	}
	s.busyUntil = start.Add(synth) // the endpoint finishes a piece even if the caller gives up
	s.requests = append(s.requests, serialTTSRequest{text: in.Input, start: start, done: s.busyUntil})
	s.mu.Unlock()

	pcm := make([]byte, int(audio.Seconds()*24000)*2)
	for i := 0; i+1 < len(pcm); i += 2 {
		pcm[i] = 0xe8 // a steady tone (1000)
		pcm[i+1] = 0x03
	}
	header := http.Header{"Content-Type": {"audio/L16; rate=24000; channels=1"}}
	wait := func(until time.Time) error {
		timer := time.NewTimer(time.Until(until))
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-req.Context().Done():
			return req.Context().Err()
		}
	}
	if s.clauses {
		return s.clauseResponse(req, in.Input, start, header, wait)
	}
	if !s.stream {
		if err := wait(start.Add(synth)); err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(pcm)), Request: req}, nil
	}
	if err := wait(start.Add(s.fixed + (synth-s.fixed)/3)); err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		third := len(pcm) / 6 * 2
		for part := 1; part <= 3; part++ {
			if part > 1 {
				if err := wait(start.Add(s.fixed + (synth-s.fixed)*time.Duration(part)/3)); err != nil {
					pw.CloseWithError(err)
					return
				}
			}
			lo, hi := (part-1)*third, part*third
			if part == 3 {
				hi = len(pcm)
			}
			if _, err := pw.Write(pcm[lo:hi]); err != nil {
				return
			}
		}
		pw.Close()
	}()
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: pr, Request: req}, nil
}

// clauseResponse answers text clause by clause (serialTTS.clauses): the response starts when the first clause is
// done, and each later clause follows when it is.
func (s *serialTTS) clauseResponse(req *http.Request, text string, start time.Time, header http.Header, wait func(time.Time) error) (*http.Response, error) {
	type part struct {
		at  time.Time
		pcm []byte
	}
	var parts []part
	done := start.Add(s.fixed)
	for _, clause := range ttsClauses(text) {
		audio := time.Duration(ttsSpeechUnits(clause)) * s.perUnit
		done = done.Add(time.Duration(float64(audio) * s.perAudio))
		pcm := make([]byte, int(audio.Seconds()*24000)*2)
		for i := 0; i+1 < len(pcm); i += 2 {
			pcm[i], pcm[i+1] = 0xe8, 0x03
		}
		for len(pcm) > 0 {
			n := min(len(pcm), 24000) // 0.5 s at 24 kHz, 16 bits
			parts = append(parts, part{at: done, pcm: pcm[:n]})
			pcm = pcm[n:]
		}
	}
	if len(parts) == 0 {
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(nil)), Request: req}, nil
	}
	if err := wait(parts[0].at); err != nil {
		return nil, err
	}
	pr, pw := io.Pipe()
	go func() {
		for _, p := range parts {
			if err := wait(p.at); err != nil {
				pw.CloseWithError(err)
				return
			}
			if _, err := pw.Write(p.pcm); err != nil {
				return
			}
		}
		pw.Close()
	}()
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: pr, Request: req}, nil
}

// ttsClauses splits text after each punctuation mark not inside a number or word ("3.14", "1,000"), as an endpoint
// that streams by punctuation does; a clause with nothing to say joins the one before it.
func ttsClauses(text string) []string {
	var out []string
	runes := []rune(text)
	from := 0
	for i, r := range runes {
		if !isStrongPunct(r) && !isWeakPunct(r) {
			continue
		}
		if i+1 < len(runes) && isWordRune(runes[i+1]) && i > 0 && isWordRune(runes[i-1]) {
			continue
		}
		clause := string(runes[from : i+1])
		if ttsSpeechUnits(clause) == 0 && len(out) > 0 {
			out[len(out)-1] += clause
		} else {
			out = append(out, clause)
		}
		from = i + 1
	}
	if rest := string(runes[from:]); rest != "" {
		if ttsSpeechUnits(rest) == 0 && len(out) > 0 {
			out[len(out)-1] += rest
		} else {
			out = append(out, rest)
		}
	}
	return out
}

func (s *serialTTS) take() []serialTTSRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.requests
	s.requests = nil
	return r
}

// ttsTurnRun is one spoken turn on fake time.
type ttsTurnRun struct {
	start     time.Time   // the reply's first text
	frames    []time.Time // when each 20 ms frame was sent to the phone
	requests  []serialTTSRequest
	logs      []string
	cancelled bool
	doneAt    time.Time // when the bridge said the turn was over
}

// firstAudio is the wait from the reply's first text to its first frame.
func (r ttsTurnRun) firstAudio() time.Duration {
	if len(r.frames) == 0 {
		return -1
	}
	return r.frames[0].Sub(r.start)
}

// stalled sums the time playback ran dry after it started (the phone plays each frame as it comes, in real time).
func (r ttsTurnRun) stalled() time.Duration {
	_, stalls := ttsPlayout(r.start, r.frames, 0)
	var sum time.Duration
	for _, s := range stalls {
		sum += s
	}
	return sum
}

func (r ttsTurnRun) pieces() []string {
	out := make([]string, len(r.requests))
	for i, q := range r.requests {
		out[i] = q.text
	}
	return out
}

// ttsSim drives one bridge against s on fake time. Call it inside synctest.Test.
type ttsSim struct {
	t      *testing.T
	s      *serialTTS
	b      *ttsBridge
	mu     sync.Mutex
	frames []time.Time
	logs   []string
	done   chan ttsSimDone
}

// ttsSimDone is the bridge saying a turn is over, and when.
type ttsSimDone struct {
	ttsDoneEvent
	at time.Time
}

func newTTSSim(t *testing.T, s *serialTTS, cfg ttsBridgeConfig) *ttsSim {
	sim := &ttsSim{t: t, s: s, done: make(chan ttsSimDone, 4)}
	cfg.client = newTTSClient(ttsClientConfig{speechURL: "http://tts.invalid/v1/audio/speech", httpClient: &http.Client{Transport: s}})
	cfg.outputRate = 24000
	cfg.onFrame = func(uint64, []byte) {
		sim.mu.Lock()
		sim.frames = append(sim.frames, time.Now())
		sim.mu.Unlock()
	}
	cfg.onDone = func(gen uint64, cancelled bool, err error) {
		sim.done <- ttsSimDone{ttsDoneEvent{gen: gen, cancelled: cancelled, err: err}, time.Now()}
	}
	cfg.logf = func(format string, args ...any) {
		sim.mu.Lock()
		sim.logs = append(sim.logs, fmt.Sprintf(format, args...))
		sim.mu.Unlock()
	}
	sim.b = newTTSBridge(cfg)
	t.Cleanup(sim.b.Close)
	return sim
}

// speak streams text into a new turn, three characters every 40 ms as a model writes it, and waits for the turn to
// finish. cancelAt, when set, cancels the turn that long after its first text (a barge-in).
func (sim *ttsSim) speak(text string, cancelAt time.Duration) ttsTurnRun {
	sim.t.Helper()
	sim.mu.Lock()
	sim.frames, sim.logs = nil, nil
	sim.mu.Unlock()
	sim.s.take()
	run := ttsTurnRun{start: time.Now()}
	gen := sim.b.StartTurn("voice-a")
	if cancelAt > 0 {
		go func() {
			time.Sleep(cancelAt) // sleep-ok: fake time in a synctest bubble, the user barging in
			sim.b.Cancel()
		}()
	}
	runes := []rune(text)
	for i := 0; i < len(runes); i += 3 {
		if i > 0 {
			time.Sleep(40 * time.Millisecond) // sleep-ok: fake time in a synctest bubble, the model writing
		}
		sim.b.Feed(gen, string(runes[i:min(i+3, len(runes))]))
	}
	sim.b.EndText(gen)
	timer := time.NewTimer(5 * time.Minute)
	defer timer.Stop()
	var ev ttsSimDone
	select {
	case ev = <-sim.done:
		run.doneAt = ev.at // when the bridge said so, even if that was before all text was fed (a barge-in)
	case <-timer.C:
		sim.t.Fatal("the turn never finished")
	}
	synctest.Wait() // the turn's requests have wound down
	sim.mu.Lock()
	run.frames, run.logs = slices.Clone(sim.frames), slices.Clone(sim.logs)
	sim.mu.Unlock()
	run.requests = sim.s.take()
	run.cancelled = ev.cancelled
	return run
}

const (
	ttsSimShortReply = "好的，我已经把会议纪要发到群里了。" // 17 characters
	ttsSimLongReply  = "好的，我查了一下。明天上午十点有一个产品评审会，在三楼的大会议室，大概开一个小时。" +
		"下午两点你约了客户的电话，对方会先发一份报价单过来。晚上没有别的安排，如果你想加一段健身的时间，我可以帮你放在七点到八点。" // 102 characters
	ttsSimWarmUp = "这是这次通话里前面的一段回答。它让桥测出这个语音的速度：每次请求的固定开销，和每秒音频要合成多久。" +
		"后面的回答从第一段起就按测到的速度预缓冲。"
)

// TestTTSFirstAudioSimulation reports, for the measured shape of a self-hosted voice (about 0.27 s of audio per
// Chinese character, 0.1 s per request, whole pieces, one at a time), how long a short and a long reply wait for
// their first audio and whether playback then stalls. The call has spoken one reply before, so the voice's speed is
// known. It asserts only that every reply is spoken whole and plays without stalls; the table is in the log.
func TestTTSFirstAudioSimulation(t *testing.T) {
	type row struct {
		reply    string
		perAudio float64
		first    time.Duration
		stalled  time.Duration
		pieces   []string
	}
	var rows []row
	for _, perAudio := range []float64{0.5, 0.6, 1.2} {
		for _, reply := range []string{ttsSimShortReply, ttsSimLongReply} {
			synctest.Test(t, func(t *testing.T) {
				s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: perAudio, perUnit: 270 * time.Millisecond}
				sim := newTTSSim(t, s, ttsBridgeConfig{})
				sim.speak(ttsSimWarmUp, 0)
				run := sim.speak(reply, 0)
				if run.cancelled || len(run.frames) == 0 {
					t.Fatalf("%.1f s/s: the reply was not spoken: %+v", perAudio, run)
				}
				if got := strings.Join(run.pieces(), ""); got != reply {
					t.Fatalf("%.1f s/s: spoken %q, want %q", perAudio, got, reply)
				}
				if st := run.stalled(); st > 0 {
					t.Errorf("%.1f s/s, %d characters: playback stalled %v after it started; pieces %q, log %q", perAudio, len([]rune(reply)), st, run.pieces(), run.logs)
				}
				rows = append(rows, row{reply: reply, perAudio: perAudio, first: run.firstAudio(), stalled: run.stalled(), pieces: run.pieces()})
			})
		}
	}
	for _, r := range rows {
		units := make([]int, len(r.pieces))
		for i, p := range r.pieces {
			units[i] = ttsSpeechUnits(p)
		}
		t.Logf("%3d characters, %.1f s per audio second: first audio %5dms, stalled %dms, piece units %v", len([]rune(r.reply)), r.perAudio, r.first.Milliseconds(), r.stalled.Milliseconds(), units)
	}
}

// pieceUnits weighs each piece of a run.
func pieceUnits(pieces []string) []int {
	units := make([]int, len(pieces))
	for i, p := range pieces {
		units[i] = ttsSpeechUnits(p)
	}
	return units
}

// chunkLikeSim cuts text as a turn's chunker would, fed three characters at a time as ttsSim.speak feeds it.
func chunkLikeSim(text string, whole bool) []string {
	c := newTTSChunker(defaultTTSChunkerConfig())
	c.whole = whole
	var out []string
	runes := []rune(text)
	for i := 0; i < len(runes); i += 3 {
		out = append(out, c.Push(string(runes[i:min(i+3, len(runes))]))...)
	}
	return append(out, c.Flush()...)
}

// TestTTSHoldIsJudgedAgainWhileTheNextPieceSynthesizes reproduces the pre-roll cliff: the first piece has arrived and
// is held because the second, still synthesizing, would not quite arrive before playback reaches it. The endpoint
// answers whole pieces, so no audio comes until the second piece is done; a hold judged again only when audio
// arrives lasted exactly the second piece's synthesis time. Judged again on a timer, it ends as soon as the second
// piece is predicted to arrive in time, well before it is done, and playback still never runs dry.
func TestTTSHoldIsJudgedAgainWhileTheNextPieceSynthesizes(t *testing.T) {
	// Two pieces, cut the same for an endpoint that answers whole pieces and one that streams: 7 then 14 units.
	const reply = "好的，我查了一下。明天上午十点有一个产品评审会。"
	for _, perAudio := range []float64{0.5, 0.6, 1.2} {
		t.Run(fmt.Sprintf("%.1f s per audio second", perAudio), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: perAudio, perUnit: 270 * time.Millisecond}
				sim := newTTSSim(t, s, ttsBridgeConfig{})
				sim.speak(ttsSimWarmUp, 0)
				run := sim.speak(reply, 0)
				if got := pieceUnits(run.pieces()); !slices.Equal(got, []int{7, 14}) {
					t.Fatalf("pieces %q (%v units), want 7 and 14 units", run.pieces(), got)
				}
				if len(run.frames) == 0 {
					t.Fatal("nothing was spoken")
				}
				first, second := run.requests[0], run.requests[1]
				hold := run.frames[0].Sub(first.done)
				secondSynth := second.done.Sub(second.start)
				t.Logf("%.1f s/s: the first piece arrived after %v and was held %v; the second synthesized in %v", perAudio, first.done.Sub(run.start), hold, secondSynth)
				if hold <= 0 {
					t.Fatalf("held %v: the first piece should be held while the second synthesizes", hold)
				}
				if hold > secondSynth-500*time.Millisecond {
					t.Fatalf("held %v, the second piece synthesized in %v: the hold lasted until the second piece arrived", hold, secondSynth)
				}
				if st := run.stalled(); st > 0 {
					t.Fatalf("playback ran dry for %v after a hold of %v; log %q", st, hold, run.logs)
				}
			})
		})
	}
}

// TestTTSBargeInDuringAHold: the user speaking while the first piece is held (the hold being judged again on its timer)
// ends the turn at once: no held audio is played, the bridge does not wait for the piece in flight, and the next turn
// speaks as usual.
func TestTTSBargeInDuringAHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 0.6, perUnit: 270 * time.Millisecond}
		sim := newTTSSim(t, s, ttsBridgeConfig{})
		sim.speak(ttsSimWarmUp, 0)
		// The long reply's first piece arrives after about 1.3 s and is held until about 5.4 s.
		const bargeIn = 2 * time.Second
		run := sim.speak(ttsSimLongReply, bargeIn)
		if !run.cancelled {
			t.Fatal("the turn was not cancelled")
		}
		if len(run.requests) < 2 || !run.requests[0].done.Before(run.start.Add(bargeIn)) {
			t.Fatalf("requests %+v: the first piece should have arrived before the barge-in", run.requests)
		}
		if len(run.frames) != 0 {
			t.Fatalf("%d frames played: the held audio must be dropped", len(run.frames))
		}
		if got := run.doneAt.Sub(run.start); got != bargeIn {
			t.Fatalf("the turn ended %v after its start, want at the barge-in (%v)", got, bargeIn)
		}
		if !run.doneAt.Before(run.requests[1].done) {
			t.Fatal("the bridge waited for the piece in flight")
		}
		next := sim.speak(ttsSimShortReply, 0)
		if next.cancelled || len(next.frames) == 0 || strings.Join(next.pieces(), "") != ttsSimShortReply {
			t.Fatalf("the next turn after the barge-in: %+v", next)
		}
	})
}

// TestTTSHoldBudgetWithRecheck: judging the hold again on a timer never lets it run past the turn's budget. An
// endpoint slower than real time would need a far longer hold; the held audio plays exactly when the budget runs out,
// and the turn's line says so.
func TestTTSHoldBudgetWithRecheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const budget = 3 * time.Second // more than the first piece's audio, so time, not held audio, binds
		s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 1.2, perUnit: 270 * time.Millisecond}
		sim := newTTSSim(t, s, ttsBridgeConfig{maxPreroll: budget})
		sim.speak(ttsSimWarmUp, 0)
		run := sim.speak(ttsSimLongReply, 0)
		if run.cancelled || strings.Join(run.pieces(), "") != ttsSimLongReply {
			t.Fatalf("the reply was not spoken whole: %+v", run)
		}
		if hold := run.frames[0].Sub(run.requests[0].done); hold != budget {
			t.Fatalf("held %v after the first piece arrived, want exactly the %v budget", hold, budget)
		}
		if held := heldMS(t, run.logs); len(held) != 1 || held[0] != int(budget.Milliseconds()) {
			t.Fatalf("log %q: want one turn line holding %v", run.logs, budget)
		}
		if !strings.Contains(strings.Join(run.logs, "\n"), "(pre-roll budget used up)") {
			t.Fatalf("log %q: the budget running out is not reported", run.logs)
		}
	})
}

// TestTTSPieceShapeFollowsTheEndpoint: once a voice is measured to answer whole pieces, its replies start with the
// smaller first piece; a voice that streams audio within a piece keeps today's pieces; a new call that knows the
// voice from an earlier one starts with the right shape from its first reply.
func TestTTSPieceShapeFollowsTheEndpoint(t *testing.T) {
	for _, stream := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			clearTTSSpeeds(t) // before the test too: another test may have measured the same address
			s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 0.5, perUnit: 270 * time.Millisecond, stream: stream}
			first := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
			if got, want := first.speak(ttsSimLongReply, 0).pieces(), chunkLikeSim(ttsSimLongReply, false); !slices.Equal(got, want) {
				t.Fatalf("stream %v: nothing measured yet: pieces %q, want today's %q", stream, got, want)
			}
			want := chunkLikeSim(ttsSimLongReply, !stream)
			if got := first.speak(ttsSimLongReply, 0).pieces(); !slices.Equal(got, want) {
				t.Fatalf("stream %v: measured: pieces %q, want %q", stream, got, want)
			}
			next := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
			if got := next.speak(ttsSimLongReply, 0).pieces(); !slices.Equal(got, want) {
				t.Fatalf("stream %v: a new call's first reply: pieces %q, want %q", stream, got, want)
			}
			if stream && slices.Equal(want, chunkLikeSim(ttsSimLongReply, true)) {
				t.Fatal("the two shapes cut this reply the same: the test shows nothing")
			}
		})
	}
}

// TestTTSSynthStatsAnswersWhole: the measured speed says a voice answers whole pieces only once the fixed cost per
// request is known (pieces of different lengths), a piece with a pause inside it came whole, and net of that cost the
// first audio waited on most of a slow enough synthesis. A fast endpoint whose round trip dwarfs its synthesis never
// counts, and once a piece streamed the voice never counts again.
func TestTTSSynthStatsAnswersWhole(t *testing.T) {
	type piece struct {
		audio, first float64 // seconds of audio; share of synthesis (net of the fixed cost) before the first audio
		paused       bool    // a pause inside the piece
	}
	measure := func(s *ttsSynthStats, fixed, perAudio float64, pieces ...piece) {
		for _, p := range pieces {
			synth := perAudio * p.audio
			busy := time.Duration((fixed + synth) * float64(time.Second))
			first := time.Duration((fixed + p.first*synth) * float64(time.Second))
			if s.add(time.Duration(p.audio*float64(time.Second)), busy, first, int(p.audio/0.27)) {
				s.shape(busy, first, p.paused)
			}
		}
	}
	var none ttsSynthStats
	if none.answersWhole() {
		t.Fatal("nothing measured counts as whole pieces")
	}

	var whole ttsSynthStats
	measure(&whole, 0.1, 0.5, piece{4, 1, true})
	if whole.answersWhole() {
		t.Fatal("one piece: the fixed cost is not known yet")
	}
	measure(&whole, 0.1, 0.5, piece{2, 1, true}, piece{8, 1, true})
	if !whole.answersWhole() {
		t.Fatal("a slow endpoint whose pieces come whole")
	}

	var oneClause ttsSynthStats // an endpoint that streams by clause answers a piece of one clause whole
	measure(&oneClause, 0.1, 0.45, piece{4, 1, false}, piece{2, 1, false}, piece{3, 1, false})
	if oneClause.answersWhole() {
		t.Fatal("only pieces without a pause came whole")
	}

	for _, fixed := range []float64{0.25, 0.3} { // a fast cloud voice that streams in three parts, a long round trip
		var fast ttsSynthStats
		measure(&fast, fixed, 0.05, piece{1.89, 1.0 / 3, true})
		if fast.answersWhole() {
			t.Fatalf("fixed %v: one short piece of a fast streaming endpoint counted as whole", fixed)
		}
		measure(&fast, fixed, 0.05, piece{4, 1.0 / 3, true}, piece{1.35, 1.0 / 3, true}, piece{8, 1.0 / 3, true})
		if fast.answersWhole() {
			t.Fatalf("fixed %v: a fast streaming endpoint counted as whole", fixed)
		}
	}

	var fastWhole ttsSynthStats // whole, but synthesis is quick: a smaller first piece would barely be heard sooner
	measure(&fastWhole, 0.3, 0.08, piece{2, 1, true}, piece{8, 1, true}, piece{4, 1, true})
	if fastWhole.answersWhole() {
		t.Fatal("a fast whole-piece endpoint counted as whole")
	}

	// A voice measured whole that starts to stream goes back for good, however many pieces then come whole.
	measure(&whole, 0.1, 0.5, piece{6, 0.3, true})
	for range 20 {
		if measure(&whole, 0.1, 0.5, piece{3, 1, true}, piece{5, 1, true}); whole.answersWhole() {
			t.Fatal("a voice that streamed counted as whole again")
		}
	}
}

// TestTTSFastStreamingEndpointKeepsItsPieces: a fast cloud voice that streams audio within a piece, with a round trip
// longer than its synthesis, keeps today's piece shape over a call and into the next call, however short its first
// reply was. Measured by the whole share of each piece's time, the round trip made it look whole after one short reply,
// and its replies were then cut mid-clause.
func TestTTSFastStreamingEndpointKeepsItsPieces(t *testing.T) {
	for _, ep := range []struct {
		fixed    time.Duration
		perAudio float64
	}{{300 * time.Millisecond, 0.05}, {250 * time.Millisecond, 0.05}, {300 * time.Millisecond, 0.08}} {
		t.Run(fmt.Sprintf("%v per request, %.2f s per audio second", ep.fixed, ep.perAudio), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clearTTSSpeeds(t)
				s := &serialTTS{fixed: ep.fixed, perAudio: ep.perAudio, perUnit: 270 * time.Millisecond, stream: true}
				for call := 1; call <= 2; call++ {
					sim := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
					for _, reply := range []string{"好的，我查了一下。", ttsSimShortReply, ttsSimShortReply, ttsSimLongReply} {
						if got, want := sim.speak(reply, 0).pieces(), chunkLikeSim(reply, false); !slices.Equal(got, want) {
							t.Fatalf("call %d: pieces %q, want today's %q", call, got, want)
						}
					}
				}
			})
		})
	}
}

// TestTTSUnmeasuredPieceKeepsTheSharedSpeed: a piece too short to measure (under 100 ms of audio) changes nothing. A
// call that started before another one measured the voice used to store its own empty copy over that measurement when
// such a piece ended, and to stop taking the voice's shape from it for the rest of the call.
func TestTTSUnmeasuredPieceKeepsTheSharedSpeed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clearTTSSpeeds(t)
		tiny := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 0.5, perUnit: 40 * time.Millisecond}
		late := newTTSSim(t, tiny, ttsBridgeConfig{sharedSpeed: true})
		late.speak("好", 0) // its copy of the voice's speed is taken now, empty
		measured := newTTSSim(t, &serialTTS{fixed: 100 * time.Millisecond, perAudio: 0.5, perUnit: 270 * time.Millisecond}, ttsBridgeConfig{sharedSpeed: true})
		measured.speak(ttsSimWarmUp, 0)
		key := measured.b.speedKey("voice-a")
		ttsSpeeds.Lock()
		before := ttsSpeeds.m[key]
		ttsSpeeds.Unlock()
		if !before.answersWhole() {
			t.Fatal("the warm-up should have measured a whole-piece voice")
		}
		late.speak("好", 0)
		ttsSpeeds.Lock()
		after := ttsSpeeds.m[key]
		ttsSpeeds.Unlock()
		if after != before {
			t.Fatalf("a 40 ms piece changed the shared speed: %+v, was %+v", after, before)
		}
		late.b.mu.Lock()
		whole := late.b.answersWholeLocked("voice-a")
		late.b.mu.Unlock()
		if !whole {
			t.Fatal("the call no longer takes the voice's shape from the shared speed")
		}
	})
}

// ttsSimSequence is a call's replies, short and long, many of one clause, for a voice that streams by punctuation.
var ttsSimSequence = []string{
	"我已经把会议纪要发到群里了。", "好。", "嗯，好的。", "明白。", "没问题。", "我已经把会议纪要发到群里了。",
	ttsSimShortReply, ttsSimLongReply, "好的，我记下了。", "收到。",
	"Sure, I sent the meeting notes to the group, and the review starts at ten tomorrow.",
	"I sent the meeting notes to the whole group this morning.", ttsSimLongReply, ttsSimShortReply,
}

// TestTTSPunctuationStreamingVoice: a voice that streams by punctuation (it splits a text at punctuation, synthesizes
// clause by clause and sends each clause as soon as it is done; one clause comes whole) keeps today's piece shape for
// every reply of two calls: it never flips to the whole-piece shape and back. At the measured speed of such a voice
// (0.1 s per request, 0.45 s per audio second) the bridge adds no wait before the first audio either: the first frame
// plays the moment the endpoint sends the first clause of the first piece. A voice slower than real time is held for
// pre-roll, and the hold is not released on the timer once the piece answers: the rest comes a clause at a time, not
// evenly as the prediction takes it, and a release on the timer then stalled after the first clause.
func TestTTSPunctuationStreamingVoice(t *testing.T) {
	for _, perAudio := range []float64{0.45, 1.2} {
		t.Run(fmt.Sprintf("%.2f s per audio second", perAudio), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				clearTTSSpeeds(t)
				s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: perAudio, perUnit: 270 * time.Millisecond, clauses: true}
				for call := 1; call <= 2; call++ {
					sim := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
					for i, reply := range ttsSimSequence {
						sim.b.mu.Lock()
						whole := sim.b.answersWholeLocked("voice-a")
						sim.b.mu.Unlock()
						run := sim.speak(reply, 0)
						if whole {
							t.Fatalf("call %d, reply %d %q: the voice counted as whole pieces", call, i+1, reply)
						}
						if got, want := run.pieces(), chunkLikeSim(reply, false); !slices.Equal(got, want) {
							t.Fatalf("call %d, reply %d: pieces %q, want today's %q", call, i+1, got, want)
						}
						q := run.requests[0]
						clause := time.Duration(ttsSpeechUnits(ttsClauses(q.text)[0])) * s.perUnit
						sent := q.start.Add(s.fixed + time.Duration(float64(clause)*perAudio))
						if len(run.frames) == 0 || perAudio < 1 && !run.frames[0].Equal(sent) {
							t.Fatalf("call %d, reply %d %q: first audio %v after the text, the endpoint sent it %v after", call, i+1, reply, run.firstAudio(), sent.Sub(run.start))
						}
						if st := run.stalled(); perAudio > 1 && st > 0 {
							t.Fatalf("call %d, reply %d %q: first audio after %v, then playback stalled %v", call, i+1, reply, run.firstAudio(), st)
						}
						t.Logf("%.2f s/s, call %d, reply %2d (%3d characters): first audio %5dms, stalled %5dms, piece units %v", perAudio, call, i+1, len([]rune(reply)), run.firstAudio().Milliseconds(), run.stalled().Milliseconds(), pieceUnits(run.pieces()))
					}
				}
			})
		})
	}
}

// TestTTSVoiceGoesBackToStreaming: a voice measured to answer whole pieces whose endpoint starts to stream by
// punctuation (the same address now serves a streaming voice) goes back to today's shape after one reply, and stays
// there through replies of one clause, which such an endpoint answers whole.
func TestTTSVoiceGoesBackToStreaming(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		clearTTSSpeeds(t)
		s := &serialTTS{fixed: 100 * time.Millisecond, perAudio: 0.5, perUnit: 270 * time.Millisecond}
		sim := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
		sim.speak(ttsSimWarmUp, 0)
		if got, want := sim.speak(ttsSimLongReply, 0).pieces(), chunkLikeSim(ttsSimLongReply, true); !slices.Equal(got, want) {
			t.Fatalf("measured whole: pieces %q, want %q", got, want)
		}
		s.mu.Lock()
		s.clauses = true
		s.mu.Unlock()
		sim.speak(ttsSimLongReply, 0) // still cut for whole pieces; its pieces stream
		for i, reply := range []string{ttsSimLongReply, "我已经把会议纪要发到群里了。", "明白。", "我已经把会议纪要发到群里了。", ttsSimShortReply, ttsSimLongReply} {
			if got, want := sim.speak(reply, 0).pieces(), chunkLikeSim(reply, false); !slices.Equal(got, want) {
				t.Fatalf("reply %d after it streamed: pieces %q, want today's %q", i+1, got, want)
			}
		}
		next := newTTSSim(t, s, ttsBridgeConfig{sharedSpeed: true})
		if got, want := next.speak(ttsSimLongReply, 0).pieces(), chunkLikeSim(ttsSimLongReply, false); !slices.Equal(got, want) {
			t.Fatalf("the next call: pieces %q, want today's %q", got, want)
		}
	})
}
