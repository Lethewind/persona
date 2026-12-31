package voice

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Review r1 of the slow-endpoint TTS change (#28839): pre-roll budget, bounded speed model, retries,
// stop after failures, cancellation while holding or backing off, empty answers and log numbers.

var ttsHeldRe = regexp.MustCompile(`held (\d+)ms for pre-roll`)

// heldMS returns every turn's pre-roll from the bridge's log lines.
func heldMS(t *testing.T, logs []string) []int {
	t.Helper()
	var out []int
	for _, l := range logs {
		if m := ttsHeldRe.FindStringSubmatch(l); m != nil {
			n, _ := strconv.Atoi(m[1])
			out = append(out, n)
		}
	}
	return out
}

func clearTTSSpeeds(t *testing.T) {
	forget := func() {
		ttsSpeeds.Lock()
		clear(ttsSpeeds.m)
		ttsSpeeds.Unlock()
	}
	forget()
	t.Cleanup(forget)
}

func TestTTSBridgePrerollNeverExceedsItsBudget(t *testing.T) {
	// An endpoint 3x slower than real time needs far more pre-roll than 400 ms: every turn must still keep
	// audio back for at most 400 ms in all, across the first hold and the holds after playback runs dry.
	// Pieces are short (5 ms of audio per character) so the time budget binds, not the cap on held audio.
	const budget = 400 * time.Millisecond
	text := slowTTSReply + slowTTSReply
	s := &slowTTS{ratio: 3, perRune: 5 * time.Millisecond, whole: true}
	srv := httptest.NewServer(s.handler(t))
	defer srv.Close()
	clearTTSSpeeds(t)
	for call := 1; call <= 3; call++ {
		_, _, errs, logs := runSlowTTSText(t, srv, ttsBridgeConfig{
			client:      newTTSClient(ttsClientConfig{speechURL: srv.URL + "/v1/audio/speech", httpClient: srv.Client()}),
			sharedSpeed: true,
			maxPreroll:  budget,
		}, text)
		if len(errs) != 0 {
			t.Fatalf("call %d: piece errors %v", call, errs)
		}
		held := heldMS(t, logs)
		if len(held) != 1 {
			t.Fatalf("call %d: log %q, want one turn line", call, logs)
		}
		// 40 ms for scheduling: the hold ends on a timer in the bridge's own wait.
		if held[0] > int((budget + 40*time.Millisecond).Milliseconds()) {
			t.Fatalf("call %d: held %d ms, budget %v; log %q", call, held[0], budget, logs)
		}
		t.Logf("call %d: held %d ms; log %q", call, held[0], logs)
	}
}

func TestTTSHoldBudgetIsPerTurn(t *testing.T) {
	now := time.Unix(1000, 0)
	clock := func() time.Time { return now }
	var sent int
	h := &ttsHold{on: true, rate: 24000, max: 80 * time.Millisecond, clock: clock, emit: func([]byte) error { sent++; return nil }}
	frame := make([]byte, 960)
	if err := h.push(frame); err != nil || sent != 0 {
		t.Fatalf("push while holding: err %v, sent %d", err, sent)
	}
	now = now.Add(50 * time.Millisecond)
	if err := h.release(); err != nil || sent != 1 {
		t.Fatalf("release: err %v, sent %d", err, sent)
	}
	if !h.rehold() {
		t.Fatal("rehold refused with 30 ms of budget left")
	}
	_ = h.push(frame)
	if c, stop := h.capTimer(); c == nil {
		t.Fatal("no deadline for a hold that keeps audio back")
	} else {
		stop()
	}
	now = now.Add(29 * time.Millisecond)
	if h.due(now) {
		t.Fatal("due with 1 ms of budget left")
	}
	now = now.Add(time.Millisecond)
	if !h.due(now) {
		t.Fatal("not due once the turn's 80 ms were used up across both holds")
	}
	_ = h.releaseCapped(true)
	if h.rehold() {
		t.Fatal("rehold after the budget was used up")
	}
	if w := h.heldWall(); w != 80*time.Millisecond {
		t.Fatalf("held %v in all, want exactly the 80 ms budget", w)
	}

	// Never more audio than the budget is kept back, however fast it arrives.
	sent = 0
	h = &ttsHold{on: true, rate: 24000, max: 100 * time.Millisecond, clock: clock, emit: func([]byte) error { sent++; return nil }}
	for range 5 { // 5 x 20 ms reaches the 100 ms budget
		_ = h.push(frame)
	}
	if h.holding() || sent != 5 || !h.capped {
		t.Fatalf("holding %v, sent %d, capped %v: 100 ms of audio held under a 100 ms budget", h.holding(), sent, h.capped)
	}
}

func TestTTSSynthStatsStayBounded(t *testing.T) {
	ms := time.Millisecond
	t.Run("pieces under 100 ms are ignored", func(t *testing.T) {
		var s ttsSynthStats
		s.add(20*ms, 10*time.Second, 10*time.Second, 1)
		if _, ok := s.model(); ok {
			t.Fatal("a 20 ms piece measured the endpoint")
		}
	})
	t.Run("non-positive samples are ignored", func(t *testing.T) {
		var s ttsSynthStats
		s.add(0, time.Second, 0, 3)
		s.add(time.Second, 0, 0, 3)
		s.add(time.Second, -time.Second, 0, 3)
		s.add(time.Second, time.Second, 0, 0)
		s.add(-time.Second, time.Second, 0, 3)
		if _, ok := s.model(); ok || s.secondsPerUnit() != ttsDefaultSPU {
			t.Fatalf("model measured from non-positive samples: %+v", s)
		}
	})
	t.Run("a slow outlier cannot make k huge", func(t *testing.T) {
		var s ttsSynthStats
		s.add(150*ms, 30*time.Second, 30*time.Second, 1)
		m, ok := s.model()
		if !ok || m.k > ttsMaxK || m.a > ttsMaxA {
			t.Fatalf("model %+v, want k <= %v", m, ttsMaxK)
		}
	})
	t.Run("a steep pair cannot make k huge", func(t *testing.T) {
		var s ttsSynthStats
		s.add(120*ms, 3*time.Second, 3*time.Second, 1)
		s.add(500*ms, 25*time.Second, 25*time.Second, 3)
		m, _ := s.model()
		if m.k > ttsMaxK || m.k < ttsMinK || m.a < 0 || m.a > ttsMaxA {
			t.Fatalf("model %+v out of bounds", m)
		}
	})
	t.Run("pieces of one length fall back to the plain ratio", func(t *testing.T) {
		var s ttsSynthStats
		for range 3 {
			s.add(2*time.Second, 3*time.Second, time.Second, 10)
		}
		m, _ := s.model()
		if m.a != 0 || m.k < 1.49 || m.k > 1.51 || m.f < 0.33 || m.f > 0.34 {
			t.Fatalf("model %+v, want a 0, k 1.5, f 1/3", m)
		}
	})
	t.Run("a fast endpoint keeps a small k", func(t *testing.T) {
		var s ttsSynthStats
		s.add(2*time.Second, 10*ms, 0, 10)
		if m, _ := s.model(); m.k < ttsMinK {
			t.Fatalf("model %+v, want k >= %v", m, ttsMinK)
		}
	})
	t.Run("audio per unit stays within bounds", func(t *testing.T) {
		var s ttsSynthStats
		s.add(10*time.Second, 12*time.Second, 12*time.Second, 1) // a long silence for one unit
		if spu := s.secondsPerUnit(); spu > ttsMaxSPU {
			t.Fatalf("seconds per unit %v, want <= %v", spu, ttsMaxSPU)
		}
		var f ttsSynthStats
		f.add(time.Second, time.Second, 0, 1000)
		if spu := f.secondsPerUnit(); spu < ttsMinSPU {
			t.Fatalf("seconds per unit %v, want >= %v", spu, ttsMinSPU)
		}
	})
}

func TestTTSRetryPolicy(t *testing.T) {
	b := &ttsBridge{retryBackoff: time.Second}
	cases := []struct {
		name      string
		err       error
		send      int
		wantRetry bool
		wantPause time.Duration
	}{
		{"429 first send", &ttsStatusError{status: 429}, 1, true, time.Second},
		{"429 second send", &ttsStatusError{status: 429}, 2, true, time.Second},
		{"429 third send", &ttsStatusError{status: 429}, 3, false, time.Second},
		{"Retry-After capped at 5 s", &ttsStatusError{status: 429, retryAfter: parseRetryAfter("99999999999")}, 1, true, ttsMaxRetryBackoff},
		{"Retry-After 2 s", &ttsStatusError{status: 429, retryAfter: 2 * time.Second}, 1, true, 2 * time.Second},
		{"503 once", &ttsStatusError{status: 503}, 1, true, time.Second},
		{"503 twice", &ttsStatusError{status: 503}, 2, false, 0},
		{"400", &ttsStatusError{status: 400}, 1, false, 0},
		{"first-audio timeout", &ttsFirstAudioError{after: time.Second}, 1, true, 0},
		{"no audio", errTTSNoAudio, 1, true, time.Second},
		{"cancelled", context.Canceled, 1, false, 0},
	}
	for _, tc := range cases {
		retry, pause := b.ttsRetry(tc.err, tc.send)
		if retry != tc.wantRetry || (retry && pause != tc.wantPause) {
			t.Errorf("%s: retry %v pause %v, want %v %v", tc.name, retry, pause, tc.wantRetry, tc.wantPause)
		}
	}
	if d := parseRetryAfter("99999999999"); d != time.Hour {
		t.Errorf("parseRetryAfter(huge) = %v, want 1h", d)
	}
}

// scriptedTTS answers each piece by its text: fn returns the status to send (0 for 16 kHz audio).
func scriptedTTS(t *testing.T, fn func(input string, send int) (status int, retryAfter string)) (*httptest.Server, func() map[string]int) {
	var mu sync.Mutex
	sends := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/speech" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		sends[req.Input]++
		n := sends[req.Input]
		mu.Unlock()
		status, retryAfter := fn(req.Input, n)
		switch {
		case status == http.StatusOK: // OK with no audio
			w.Header().Set("Content-Type", "audio/pcm")
			w.WriteHeader(http.StatusOK)
		case status != 0:
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			http.Error(w, `{"error":"scripted"}`, status)
		default:
			w.Header().Set("Content-Type", "audio/pcm")
			w.Header().Set("X-Audio-Sample-Rate", "16000")
			_, _ = w.Write(buildTestPCM(3200, 500)) // 200 ms
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() map[string]int {
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(sends)
	}
}

// runScripted speaks text through a bridge with one piece per sentence and returns errors and logs.
func runScripted(t *testing.T, srv *httptest.Server, text string) (errs []error, logs []string, done ttsDoneEvent) {
	t.Helper()
	var mu sync.Mutex
	doneCh := make(chan ttsDoneEvent, 1)
	b := newTTSBridge(ttsBridgeConfig{
		client:          newTTSClient(ttsClientConfig{speechURL: srv.URL + "/v1/audio/speech", httpClient: srv.Client(), noStream: true}),
		outputRate:      24000,
		chunker:         ttsChunkerConfig{secondMinUnits: 1, laterMinUnits: 1},
		disablePrefetch: true,
		retryBackoff:    10 * time.Millisecond,
		onError: func(_ uint64, err error) {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		},
		onDone: func(gen uint64, cancelled bool, err error) {
			doneCh <- ttsDoneEvent{gen: gen, cancelled: cancelled, err: err}
		},
		logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	defer b.Close()
	gen := b.StartTurn("voice-a")
	b.Feed(gen, text)
	b.EndText(gen)
	done = waitDone(t, doneCh, 10*time.Second)
	mu.Lock()
	defer mu.Unlock()
	return slices.Clone(errs), slices.Clone(logs), done
}

func TestTTSBridgeBusyEndpointIsSentAPieceUpToThreeTimes(t *testing.T) {
	srv, sends := scriptedTTS(t, func(in string, n int) (int, string) {
		switch {
		case strings.HasPrefix(in, "Busy twice") && n <= 2:
			return http.StatusTooManyRequests, "0"
		case strings.HasPrefix(in, "Always busy"):
			return http.StatusTooManyRequests, "0"
		}
		return 0, ""
	})
	errs, _, _ := runScripted(t, srv, "Busy twice then fine. Always busy here. Last one plays.")
	got := sends()
	if got["Busy twice then fine."] != 3 || got["Always busy here."] != 3 || got["Last one plays."] != 1 {
		t.Fatalf("sends %v, want 3, 3 and 1", got)
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "not spoken after 3 sends") || !strings.Contains(errs[0].Error(), "HTTP 429") {
		t.Fatalf("errors %v, want the always-busy piece not spoken after 3 sends", errs)
	}
}

func TestTTSBridgeStopsAReplyAfterTwoUnspokenPiecesInARow(t *testing.T) {
	srv, sends := scriptedTTS(t, func(in string, _ int) (int, string) {
		if strings.HasPrefix(in, "Broken") {
			return http.StatusBadRequest, ""
		}
		return 0, ""
	})
	errs, logs, done := runScripted(t, srv, "First plays. Broken one. Broken two. Never sent three. Never sent four.")
	got := sends()
	if got["First plays."] != 1 || got["Broken one."] != 1 || got["Broken two."] != 1 {
		t.Fatalf("sends %v", got)
	}
	if got["Never sent three."] != 0 || got["Never sent four."] != 0 {
		t.Fatalf("sends %v: pieces after two failures in a row were sent", got)
	}
	if len(errs) != 2 || done.err == nil {
		t.Fatalf("errors %v, done %+v: want two unspoken pieces", errs, done)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "2 more pieces") || !strings.Contains(joined, "not sent after 2 failed in a row") {
		t.Fatalf("log %q does not say what was not sent", logs)
	}
}

func TestTTSBridgeEmptyAnswerIsANotSpokenPiece(t *testing.T) {
	srv, sends := scriptedTTS(t, func(in string, _ int) (int, string) {
		if strings.HasPrefix(in, "Empty") {
			return http.StatusOK, ""
		}
		return 0, ""
	})
	errs, _, _ := runScripted(t, srv, "First plays. Empty answer here. Last one plays.")
	got := sends()
	if got["Empty answer here."] != 2 || got["Last one plays."] != 1 {
		t.Fatalf("sends %v, want the empty piece sent twice and the next once", got)
	}
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "not spoken after 2 sends") || !strings.Contains(errs[0].Error(), "without audio") {
		t.Fatalf("errors %v, want the empty piece reported", errs)
	}
}

func TestTTSBridgeCancelWhileHoldingOrBackingOff(t *testing.T) {
	t.Run("while holding", func(t *testing.T) {
		s := &slowTTS{ratio: 2.5, perRune: 15 * time.Millisecond, whole: true}
		srv := httptest.NewServer(s.handler(t))
		defer srv.Close()
		var frames atomic.Int64
		doneCh := make(chan ttsDoneEvent, 4)
		b := newTTSBridge(ttsBridgeConfig{
			client:     newTTSClient(ttsClientConfig{speechURL: srv.URL + "/v1/audio/speech", httpClient: srv.Client()}),
			outputRate: 24000,
			onFrame:    func(uint64, []byte) { frames.Add(1) },
			onDone: func(gen uint64, cancelled bool, err error) {
				doneCh <- ttsDoneEvent{gen: gen, cancelled: cancelled, err: err}
			},
		})
		defer b.Close()
		// Turn 1, two sentences, measures the endpoint; turn 2 then holds its first piece.
		g1 := b.StartTurn("voice-a")
		b.Feed(g1, "好的，我来看一下。这个任务刚才已经交给另一台电脑上的助手了。")
		b.EndText(g1)
		waitDone(t, doneCh, 30*time.Second)
		before := frames.Load()
		s.mu.Lock()
		answered := len(s.answered)
		s.mu.Unlock()
		g2 := b.StartTurn("voice-a")
		b.Feed(g2, slowTTSReply)
		b.EndText(g2)
		// Turn 2's second piece is answered only after its first reached the bridge, which holds it: the
		// measured endpoint is far too slow to start playing.
		waitForWithin(t, 10*time.Second, "turn 2's second piece answered", func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return len(s.answered) >= answered+2
		})
		if frames.Load() != before {
			t.Fatal("turn 2 played at once: the test needs it holding")
		}
		start := time.Now()
		b.Cancel()
		ev := waitDone(t, doneCh, time.Second)
		if ev.gen != g2 || !ev.cancelled || time.Since(start) > 500*time.Millisecond {
			t.Fatalf("done %+v after %v, want turn 2 cancelled at once", ev, time.Since(start))
		}
		// The turn is over once onDone ran: a frame sent from now on would come after it.
		if frames.Load() != before {
			t.Fatalf("%d held frames were sent for the cancelled turn", frames.Load()-before)
		}
	})
	t.Run("while backing off", func(t *testing.T) {
		var sent atomic.Int32
		srv, _ := scriptedTTS(t, func(string, int) (int, string) {
			sent.Add(1)
			return http.StatusTooManyRequests, "5"
		})
		doneCh := make(chan ttsDoneEvent, 1)
		pausing := make(chan struct{}, 1)
		b := newTTSBridge(ttsBridgeConfig{
			client:     newTTSClient(ttsClientConfig{speechURL: srv.URL + "/v1/audio/speech", httpClient: srv.Client(), noStream: true}),
			outputRate: 24000,
			onDone: func(gen uint64, cancelled bool, err error) {
				doneCh <- ttsDoneEvent{gen: gen, cancelled: cancelled, err: err}
			},
			logf: func(format string, args ...any) {
				if strings.Contains(fmt.Sprintf(format, args...), "sending it again") {
					signalChan(pausing) // logged right before the 5 s Retry-After pause
				}
			},
		})
		defer b.Close()
		gen := b.StartTurn("voice-a")
		b.Feed(gen, "Busy for a while.")
		b.EndText(gen)
		select {
		case <-pausing:
		case <-time.After(5 * time.Second):
			t.Fatal("no resend after the 429")
		}
		start := time.Now()
		b.Cancel()
		ev := waitDone(t, doneCh, time.Second)
		if ev.gen != gen || !ev.cancelled || time.Since(start) > 500*time.Millisecond {
			t.Fatalf("done %+v after %v, want cancelled during the backoff", ev, time.Since(start))
		}
		if n := sent.Load(); n != 1 {
			t.Fatalf("%d sends, want 1 (the resend was still waiting)", n)
		}
	})
}

func TestTTSBridgeLogNeverShowsNegativeTimes(t *testing.T) {
	// A concurrent endpoint answers the piece sent ahead before the current one finishes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "16000")
		if strings.HasPrefix(req.Input, "第一") {
			fl := w.(http.Flusher)
			for range 3 {
				_, _ = w.Write(buildTestPCM(1600, 1))
				fl.Flush()
				select {
				case <-time.After(100 * time.Millisecond): // the next clause's synthesis
				case <-r.Context().Done():
					return
				}
			}
			return
		}
		_, _ = w.Write(buildTestPCM(3200, 2))
	}))
	defer srv.Close()
	var mu sync.Mutex
	var logs []string
	doneCh := make(chan ttsDoneEvent, 1)
	b := newTTSBridge(ttsBridgeConfig{
		client:     newTTSClient(ttsClientConfig{speechURL: srv.URL + "/v1/audio/speech", httpClient: srv.Client()}),
		outputRate: 24000,
		onDone: func(gen uint64, cancelled bool, err error) {
			doneCh <- ttsDoneEvent{gen: gen, cancelled: cancelled, err: err}
		},
		logf: func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		},
	})
	defer b.Close()
	gen := b.StartTurn("voice-a")
	b.Feed(gen, "第一段话说得比较长一些。第二段话很快就回来了，比第一段先到。")
	b.EndText(gen)
	waitDone(t, doneCh, 10*time.Second)
	mu.Lock()
	defer mu.Unlock()
	line := strings.Join(logs, "\n")
	if !strings.Contains(line, "tts pieces (turn 1): 2 pieces") {
		t.Fatalf("log %q, want one turn line with both pieces", logs)
	}
	m := regexp.MustCompile(`first audio (-?\d+)-(-?\d+)ms after .* synthesis time (-?[\d.]+)x`).FindStringSubmatch(line)
	if m == nil || strings.HasPrefix(m[1], "-") || strings.HasPrefix(m[2], "-") || strings.HasPrefix(m[3], "-") {
		t.Fatalf("negative or missing times in the log: %q", logs)
	}
}

func TestTTSBridgeCutsOffAPieceThatNeverEnds(t *testing.T) {
	var endlessSends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Input string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "audio/pcm")
		w.Header().Set("X-Audio-Sample-Rate", "24000")
		if !strings.HasPrefix(req.Input, "Endless") {
			_, _ = w.Write(buildTestPCM(4800, 7)) // 200 ms
			return
		}
		endlessSends.Add(1)
		chunk := buildTestPCM(32768, 1) // 64 KiB
		for r.Context().Err() == nil {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	errs, logs, _ := runScripted(t, srv, "Endless audio here. Next one plays.")
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "cut short") || !strings.Contains(errs[0].Error(), "16 MiB") {
		t.Fatalf("errors %v, want the endless piece cut short at 16 MiB", errs)
	}
	if n := endlessSends.Load(); n != 1 {
		t.Fatalf("the endless piece was sent %d times, want once (its audio already played)", n)
	}
	if line := strings.Join(logs, "\n"); !strings.Contains(line, "2 pieces") || !strings.Contains(line, "cut short 1") {
		t.Fatalf("log %q, want both pieces counted and one cut short", logs)
	}
}
