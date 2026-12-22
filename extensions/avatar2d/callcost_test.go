package main

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/thesyncim/gopus"
	"golang.org/x/time/rate"

	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/codec"
	"github.com/nwverse/persona-extensions/extensions/avatar2d/internal/rig"
)

// TestCallCost replays a voice call offline and reports what one session
// costs: speech-driven animation with replies, pauses and expressions, the
// render and colour conversion, both Opus slots and the H.264 encode, paced on
// the same 20 ms clock as the media loop. Only the network is left out.
//
//	AVATAR2D_BENCH_SECONDS=180 \
//	AVATAR2D_BENCH_OPENH264=/abs/libopenh264-2.7.0-linux64.8.so \
//	AVATAR2D_BENCH_PACK=/abs/pack/dir \
//	go test -run '^TestCallCost$' -count=1 -v -timeout 30m .
//
// Without AVATAR2D_BENCH_PACK it uses the built-in placeholder pack.
// AVATAR2D_BENCH_SIZE picks the size (default 448x768); AVATAR2D_BENCH_PACE=0
// renders back to back instead of in real time.
func TestCallCost(t *testing.T) {
	seconds, _ := strconv.Atoi(os.Getenv("AVATAR2D_BENCH_SECONDS"))
	if seconds <= 0 {
		t.Skip("set AVATAR2D_BENCH_SECONDS to run the offline call benchmark")
	}
	w, h := 448, 768
	if size := os.Getenv("AVATAR2D_BENCH_SIZE"); size != "" {
		if _, err := fmt.Sscanf(size, "%dx%d", &w, &h); err != nil {
			t.Fatal("AVATAR2D_BENCH_SIZE must look like 448x768")
		}
	}
	paced := os.Getenv("AVATAR2D_BENCH_PACE") != "0"
	svc := testService(t)
	lib, err := codec.Load(t.Context(), filepath.Join(t.TempDir(), "codec"), os.Getenv("AVATAR2D_BENCH_OPENH264"), true)
	if err != nil {
		t.Fatal(err)
	}
	// Measure with the start-up self-test as shipped, codec included.
	defer func(n int, d time.Duration) { selfTestFrames, selfTestPace = n, d }(selfTestFrames, selfTestPace)
	selfTestFrames, selfTestPace = 16, 40*time.Millisecond
	svc.lib = lib
	dir, meta, err := svc.store.Active()
	if p := os.Getenv("AVATAR2D_BENCH_PACK"); p != "" {
		dir, meta = p, Doc{"source": "local"}
	}
	if err != nil {
		t.Fatal(err)
	}
	c, err := svc.load(dir, meta)
	if err != nil {
		t.Fatal(err)
	}
	v, err := c.view(w, h)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &session{ctx: ctx, cancel: cancel, stats: &svc.stats, started: time.Now(), onVariant: func(*view, int) {}, limiter: rate.NewLimiter(10, 10), swaps: make(chan change, 1)}
	s.current.Store(v)
	agent := "agent"
	s.agent.Store(&agent)
	enc, err := lib.New(w, h, 25)
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	op, err := gopus.NewEncoder(gopus.EncoderConfig{SampleRate: 24000, Channels: 1, Application: gopus.ApplicationRestrictedCelt})
	if err != nil || op.SetComplexity(1) != nil || op.SetBitrate(40000) != nil {
		t.Fatal("opus", err)
	}
	script := callScript(seconds*25, v.expressions)
	p := newPlayer(s, func(string, string) {})
	var buf [1500]byte
	frames := seconds * 25
	render, total := make([]float64, 0, frames), make([]float64, 0, frames)
	var bytes int
	exprs, mouths := map[string]int{}, map[string]int{}
	va := rig.NewVisemeAnalyzer(24000, 25, 20)
	for k := range len(script.pcm[0]) / samples {
		mouths[va.Analyze(script.pcm[0], k, true).Shape]++
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cpu0, thread0 := rusage(syscall.RUSAGE_SELF), rusage(1) // RUSAGE_THREAD
	epoch := time.Now()
	for tick := 0; tick < 2*frames; tick++ {
		if paced {
			time.Sleep(time.Until(epoch.Add(time.Duration(tick) * 20 * time.Millisecond)))
		}
		start := time.Now()
		if tick%2 == 0 {
			script.feed(s, tick/2)
			before := svc.stats.render.Load()
			p.frame()
			render = append(render, float64(svc.stats.render.Load()-before)/1e6)
			exprs[p.anim.TopExpression]++
		}
		k := tick % 2 * 480
		if _, err = op.EncodeInt16(p.pcm[k:k+480], buf[:]); err != nil {
			t.Fatal(err)
		}
		if tick%2 == 0 {
			raw, err := enc.Encode(p.yuv)
			if err != nil {
				t.Fatal(err)
			}
			bytes += len(raw)
			total = append(total, float64(time.Since(start))/1e6)
		} else {
			total[len(total)-1] += float64(time.Since(start)) / 1e6
		}
	}
	wall := time.Since(epoch).Seconds()
	cpu, thread := rusage(syscall.RUSAGE_SELF)-cpu0, rusage(1)-thread0
	q := c.quality["sizes"].(Doc)["448x768"].(Doc)
	t.Logf("pack %s %dx%d@25 paced=%v: %d frames in %.1f s, %d replies, %.0f kbit/s", c.pack.ID, w, h, paced, frames, wall, script.replies, float64(bytes)*8/float64(seconds)/1000)
	t.Logf("cores per call (process, incl. H.264): %.3f   media thread: %.3f", cpu/wall, thread/wall)
	t.Logf("per frame animate+render+convert: P50 %.2f ms  P95 %.2f ms  mean %.2f ms", percentile(render, 50), percentile(render, 95), mean(render))
	t.Logf("per frame incl. Opus and H.264:   P50 %.2f ms  P95 %.2f ms  mean %.2f ms", percentile(total, 50), percentile(total, 95), mean(total))
	t.Logf("self-test at 448x768: %v; measured here %.2f ms CPU a frame (estimate/measured %.2f)", q, cpu/wall*40, q["estimate_ms"].(float64)/(cpu/wall*40))
	t.Logf("self-test square sizes: %v, auto picks %v", c.quality["sides"], c.quality["pick"])
	t.Logf("frames by expression: %v; mouth shapes in the first reply: %v", exprs, mouths)
}

// A call alternates listening and replies. Each reply streams speech and,
// like voice, may open with an expression.
type callPlan struct {
	at      []int
	replies int
	pcm     [][]int16
	expr    []string
}

func callScript(frames int, expressions []string) *callPlan {
	r := rand.New(rand.NewSource(7))
	var cue []string
	for _, e := range []string{"nod", "smile", "thinking", "tilt", ""} {
		if e == "" || slices.Contains(expressions, e) {
			cue = append(cue, e)
		}
	}
	c := &callPlan{}
	for f := 75; f < frames; {
		speech := synthSpeech(r, 5+r.Float64()*10)
		c.at = append(c.at, f)
		c.pcm = append(c.pcm, speech)
		c.expr = append(c.expr, cue[len(c.at)%len(cue)])
		f += len(speech)/samples + 50 + r.Intn(50)
	}
	return c
}
func (c *callPlan) feed(s *session, frame int) {
	for i, at := range c.at {
		if at != frame {
			continue
		}
		c.replies++
		s.mu.Lock()
		s.queue = append(s.queue, &segment{pcm: c.pcm[i], end: true, changed: time.Now(), closedAt: time.Now()})
		s.mu.Unlock()
		if c.expr[i] != "" {
			s.control(command{Name: c.expr[i], Intensity: .6, Duration: -1, Transition: 400}, false)
		}
	}
}

// synthSpeech makes deterministic vowel-consonant syllables at 24 kHz: a
// glottal pulse train through three formant resonators, with closures,
// fricatives and phrase pauses, so the viseme analyzer sees speech.
func synthSpeech(r *rand.Rand, seconds float64) []int16 {
	formants := [][3]float64{{800, 1200, 2500}, {300, 2300, 3000}, {350, 1300, 2400}, {500, 1900, 2500}, {500, 900, 2400}}
	out := make([]int16, 0, int(seconds*24000))
	var phase, pitch float64 = 0, 210
	var state [3][2]float64
	n := 0
	for len(out) < int(seconds*24000) {
		n++
		if n%(6+r.Intn(4)) == 0 {
			out = append(out, make([]int16, 6000+r.Intn(6000))...) // phrase pause
		}
		switch r.Intn(3) {
		case 0:
			out = append(out, make([]int16, 700+r.Intn(800))...) // closure
		case 1:
			for range 900 + r.Intn(1000) {
				out = append(out, int16((r.Float64()-.5)*2400))
			}
		}
		f := formants[r.Intn(len(formants))]
		length := 2600 + r.Intn(3600)
		pitch = max(160, min(260, pitch+(r.Float64()-.5)*30))
		peak := 6000 + r.Float64()*8000
		for i := range length {
			phase += pitch / 24000
			x := 0.
			if phase >= 1 {
				phase--
				x = 1
			}
			for k, fk := range f {
				bw := 80. + 30*float64(k)
				rr := math.Exp(-math.Pi * bw / 24000)
				a1, a2 := 2*rr*math.Cos(2*math.Pi*fk/24000), -rr*rr
				y := x*(1-rr) + a1*state[k][0] + a2*state[k][1]
				state[k][1], state[k][0] = state[k][0], y
				x = y
			}
			env := math.Min(1, math.Min(float64(i)/600, float64(length-i)/900))
			out = append(out, int16(max(-32000, min(32000, x*peak*env*40))))
		}
	}
	return out
}
func rusage(who int) float64 {
	var u syscall.Rusage
	if syscall.Getrusage(who, &u) != nil {
		return 0
	}
	return float64(u.Utime.Nano()+u.Stime.Nano()) / 1e9
}
func percentile(v []float64, p float64) float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	return s[min(len(s)-1, int(math.Ceil(p/100*float64(len(s))))-1)]
}
func mean(v []float64) float64 {
	sum := 0.
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}
