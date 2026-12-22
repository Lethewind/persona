package rig

import (
	"math"
	"testing"
)

func TestVaLookaheadSamples(t *testing.T) {
	va := NewVisemeAnalyzer(24000, 25, 20)
	if got := va.LookaheadSamples(); got != 360 {
		t.Fatalf("default lookahead=%d want 360", got)
	}
	// 16 kHz / 25 fps: spf 640, lead 320, half window 240 -> 240.
	va16 := NewVisemeAnalyzer(16000, 25, 20)
	if got := va16.LookaheadSamples(); got != 240 {
		t.Fatalf("16k lookahead=%d want 240", got)
	}
}

func TestVaNewAnalyzerValidation(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("sample rate below 16000 must panic")
		}
	}()
	NewVisemeAnalyzer(8000, 25, 20)
}

func TestVaSilenceClosesImmediately(t *testing.T) {
	va := NewVisemeAnalyzer(24000, 25, 20)
	pcm := make([]int16, 1920)
	for k := 0; k < 4; k++ {
		fr := va.Analyze(pcm, k, false)
		if fr.Shape != "X" {
			t.Fatalf("silence frame %d shape=%q want X", k, fr.Shape)
		}
		if fr.Level != 0 {
			t.Fatalf("silence level=%v want 0", fr.Level)
		}
		if len(fr.Scores) != 6 || fr.Scores["X"] != 1.0 {
			t.Fatalf("silence scores=%v", fr.Scores)
		}
	}
}

func TestVaAnalyzeShortAndFinalFlag(t *testing.T) {
	va := NewVisemeAnalyzer(24000, 25, 20)
	// Very short buffer at a high frame index: zero padding, must not panic.
	short := []int16{1000, -1000, 2000}
	f1 := va.Analyze(short, 30, false)
	va.ResetReply()
	f2 := va.Analyze(short, 30, true)
	if f1.Shape != f2.Shape {
		t.Fatalf("final flag changed result: %q vs %q", f1.Shape, f2.Shape)
	}
	if f1.Shape != "X" {
		t.Fatalf("padding/short frame shape=%q want X", f1.Shape)
	}
}

// vaSyntheticPCM builds a deterministic harmonic stack whose formant peaks
// follow A I U E segments, matching the Python golden generator.
func vaSyntheticPCM() []int16 {
	const sr = 24000
	N := int(3.2 * sr)
	type vowel struct{ t0, t1, f1, f2 float64 }
	vowels := []vowel{
		{0.6, 1.3, 730, 1090},
		{1.3, 2.0, 270, 2290},
		{2.0, 2.7, 300, 870},
		{2.7, 3.2, 530, 1840},
	}
	sig := make([]float64, N)
	for _, v := range vowels {
		var idx []int
		var lt, env []float64
		for n := 0; n < N; n++ {
			tt := float64(n) / sr
			if tt < v.t0 || tt >= v.t1 {
				continue
			}
			l := tt - v.t0
			e := math.Min(1.0, l/0.03) * math.Min(1.0, (v.t1-tt)/0.03)
			idx = append(idx, n)
			lt = append(lt, l)
			env = append(env, e)
		}
		x := make([]float64, len(idx))
		var xmax float64
		for i := range idx {
			for h := 1; h <= 24; h++ {
				f := float64(h) * 120.0
				a := math.Exp(-0.5*math.Pow((f-v.f1)/90.0, 2)) +
					0.8*math.Exp(-0.5*math.Pow((f-v.f2)/140.0, 2)) +
					0.15*math.Exp(-f/900.0)
				x[i] += a * math.Sin(2*math.Pi*f*lt[i]+0.3*float64(h))
			}
			if ax := math.Abs(x[i]); ax > xmax {
				xmax = ax
			}
		}
		for i, n := range idx {
			sig[n] = 0.6 * env[i] * x[i] / math.Max(1e-9, xmax)
		}
	}
	for i := range sig {
		sig[i] += 0.004 * math.Sin(float64(i)*12.9898) * math.Cos(float64(i)*78.233)
	}
	pcm := make([]int16, N)
	for i, v := range sig {
		s := v * 30000
		s = math.Max(-32768, math.Min(32767, s))
		pcm[i] = int16(s)
	}
	return pcm
}

func TestVaSyntheticVowelSequence(t *testing.T) {
	pcm := vaSyntheticPCM()
	va := NewVisemeAnalyzer(24000, 25, 20)
	look := va.LookaheadSamples()
	spf := 960
	var shapes string
	var last vaLevelCheck
	for k := 0; k < 80; k++ {
		need := (k+1)*spf + look
		p := pcm
		if need < len(pcm) {
			p = pcm[:need]
		}
		fr := va.Analyze(p, k, false)
		shapes += fr.Shape
		var sum float64
		for _, v := range fr.Scores {
			sum += v
		}
		if math.Abs(sum-1) > 1e-6 {
			t.Fatalf("k=%d scores sum=%v", k, sum)
		}
		if fr.Openness < 0 || fr.Openness > 1 || fr.Level < 0 || fr.Level > 1 {
			t.Fatalf("k=%d out of range open=%v level=%v", k, fr.Openness, fr.Level)
		}
		last = vaLevelCheck{fr.Level, fr.Openness}
	}
	// Golden shape sequence produced by the Python reference on the same
	// synthetic vowels (the Go port matches every frame).
	want := "XXXXXXXXXXXXXXX" +
		"AAAAAAAAAAAAAAAAA" +
		"IIIIIIIIIIIIIIIIII" +
		"OOOOOOOOOOOOOOOOO" +
		"EEEEEEEEEEEEE"
	if shapes != want {
		t.Fatalf("shape sequence:\n got %s\nwant %s", shapes, want)
	}
	if last.Level <= 0.5 {
		t.Fatalf("final vowel level=%v should be high", last.Level)
	}
}

type vaLevelCheck struct{ Level, Open float64 }

func TestVaResetReplyKeepsAdaptation(t *testing.T) {
	pcm := vaSyntheticPCM()
	va := NewVisemeAnalyzer(24000, 25, 20)
	look := va.LookaheadSamples()
	for k := 0; k < 40; k++ {
		need := (k+1)*960 + look
		p := pcm
		if need < len(pcm) {
			p = pcm[:need]
		}
		va.Analyze(p, k, false)
	}
	if va.shape == "X" {
		t.Fatal("expected voiced frames to learn a non-X shape")
	}
	peakBefore := va.peakDB
	floorBefore := va.floorDB
	va.ResetReply()
	if va.shape != "X" || va.held != vaMinHold {
		t.Fatalf("reset did not clear fast state: shape=%q held=%d", va.shape, va.held)
	}
	if va.peakDB != peakBefore || va.floorDB != floorBefore {
		t.Fatal("ResetReply must keep slow adaptation")
	}
	// After reset, silence closes immediately.
	fr := va.Analyze(make([]int16, 4000), 0, true)
	if fr.Shape != "X" {
		t.Fatalf("post-reset silence shape=%q", fr.Shape)
	}
}

func TestVaEasingAndHold(t *testing.T) {
	// A loud steady vowel should drive openness/level upward and keep the
	// shape stable once settled (no single-frame flicker).
	pcm := vaSyntheticPCM()
	va := NewVisemeAnalyzer(24000, 25, 20)
	look := va.LookaheadSamples()
	shapes := map[string]int{}
	var prev string
	changes := 0
	for k := 15; k < 31; k++ {
		need := (k+1)*960 + look
		fr := va.Analyze(pcm[:need], k, false)
		shapes[fr.Shape]++
		if prev != "" && fr.Shape != prev {
			changes++
		}
		prev = fr.Shape
	}
	if shapes["A"] < 10 {
		t.Fatalf("A segment shapes=%v", shapes)
	}
	if changes > 2 {
		t.Fatalf("too many shape changes in A segment: %d", changes)
	}
}
