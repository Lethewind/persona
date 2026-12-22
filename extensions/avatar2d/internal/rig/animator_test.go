package rig

import (
	"math"
	"reflect"
	"testing"
)

// anTestPack builds the synthetic 512x512 pack used by the animator tests:
// geometric placeholder sprites only, no character art.
func anTestPack() *Pack {
	eyeStates := Doc{}
	for _, s := range []string{"open", "half", "closed", "smile", "wide"} {
		eyeStates[s] = "eyes/" + s + ".png"
	}
	mouthShapes := Doc{}
	for _, s := range []string{"X", "A", "I", "U", "E", "O", "smile"} {
		mouthShapes[s] = "mouth/" + s + ".png"
	}
	browStates := Doc{"neutral": "brows/neutral.png", "up": "brows/up.png", "knit": "brows/knit.png"}
	spec := Doc{
		"id":   "an-test",
		"size": []any{512, 512},
		"parts": Doc{
			"eyes": []any{Doc{
				"name":   "eyes",
				"rect":   []any{100, 180, 64, 40},
				"states": eyeStates,
				"iris": Doc{
					"image":   "eyes/iris.png",
					"centers": []any{[]any{132, 200}},
					"range":   []any{6, 6},
				},
			}},
			"mouth": Doc{
				"rect":   []any{226, 300, 60, 30},
				"shapes": mouthShapes,
			},
			"brows": Doc{
				"rect":   []any{190, 150, 120, 24},
				"states": browStates,
			},
			"overlays": Doc{
				"blush": Doc{"rect": []any{150, 280, 40, 20}, "image": "ov/blush.png"},
			},
		},
		"rig": Doc{
			"regions": Doc{
				"head": Doc{"ellipse": []any{256, 240, 175, 165}},
				"hair": Doc{"rect": []any{0, 0, 512, 220}},
			},
			"deformers":    Doc{"smile_corners": []any{Doc{"at": []any{220, 320}, "radius": 12, "move": []any{4, -6}}}},
			"motion_scale": 0.5,
		},
		"expressions": Doc{
			"smile": Doc{
				"eyes": "smile", "mouth_rest": "smile",
				"overlays": Doc{"blush": 0.8},
				"deform":   Doc{"smile_corners": 1.0},
			},
			"surprised": Doc{"eyes": "wide", "brows": "up"},
			"thinking":  Doc{"brows": "knit", "gaze": []any{0.6, -0.7}},
			"eyes_wide": Doc{"eyes": "wide", "brows": "up"},
			"tilt":      Doc{"head": Doc{"roll_deg": 3.0}},
		},
		"idle": Doc{"double_blink": 0.2},
	}
	return &Pack{Spec: spec, W: 512, H: 512}
}

func anTestMinimalPack() *Pack {
	spec := Doc{
		"size": []any{512, 512},
		"parts": Doc{
			"eyes": []any{Doc{"states": Doc{"open": "o.png", "half": "h.png", "closed": "c.png"}}},
			"mouth": Doc{"shapes": Doc{
				"X": "x.png", "A": "a.png", "I": "i.png", "U": "u.png", "E": "e.png", "O": "o.png",
			}},
		},
		"rig": Doc{"regions": Doc{"head": Doc{"ellipse": []any{256, 256, 100, 100}}}},
	}
	return &Pack{Spec: spec, W: 512, H: 512}
}

func TestAnSmoothStep(t *testing.T) {
	cases := []struct{ x, want float64 }{
		{-1, 0}, {0, 0}, {0.25, 0.15625}, {0.5, 0.5}, {0.75, 0.84375}, {1, 1}, {2, 1},
	}
	for _, c := range cases {
		if got := anSmoothStep(c.x); math.Abs(got-c.want) > 1e-12 {
			t.Errorf("smoothstep(%v)=%v want %v", c.x, got, c.want)
		}
	}
}

func TestAnExprWeightEnvelope(t *testing.T) {
	e := &anExpr{name: "smile", intensity: 0.5, start: 10, end: 20, attack: 4, release: 4}
	// Before start / at end: zero.
	if e.weight(9) != 0 || e.weight(20) != 0 {
		t.Fatal("weight outside [start,end) must be 0")
	}
	// Attack: n=10 -> x=1/4 -> smoothstep .15625, scaled by intensity.
	if got := e.weight(10); math.Abs(got-0.5*0.15625) > 1e-12 {
		t.Errorf("attack weight %v", got)
	}
	// Full weight in the middle.
	if got := e.weight(13); math.Abs(got-0.5) > 1e-12 {
		t.Errorf("middle weight %v want 0.5", got)
	}
	// Release starts at end-release=16; n=16 -> (20-16)/4=1 -> full.
	if got := e.weight(16); math.Abs(got-0.5) > 1e-12 {
		t.Errorf("release start weight %v", got)
	}
	// n=19 -> x=1/4 -> 0.15625.
	if got := e.weight(19); math.Abs(got-0.5*0.15625) > 1e-12 {
		t.Errorf("release tail weight %v", got)
	}
}

func TestAnSpringExact(t *testing.T) {
	s := anNewSpring(0.5, 1.0)
	// w = 4; first step toward target 0 with dt=0.04.
	got := s.step(0, 0.04)
	w := 4.0
	c1 := 1.0
	c2 := 0 + w*c1
	want := 0 + (c1+c2*0.04)*math.Exp(-w*0.04)
	if math.Abs(got-want) > 1e-12 {
		t.Fatalf("spring step %v want %v", got, want)
	}
	if got <= 0 || got >= 1 {
		t.Fatalf("spring should move toward target without overshoot, got %v", got)
	}
	// Converges to target.
	for i := 0; i < 500; i++ {
		got = s.step(0, 0.04)
	}
	if math.Abs(got) > 1e-9 {
		t.Fatalf("spring did not converge: %v", got)
	}
}

func TestAnFrameAdvancesAndDeterministic(t *testing.T) {
	p := anTestPack()
	a1 := NewAnimator(p, 25, 42, 0)
	a2 := NewAnimator(p, 25, 42, 0)
	if a1.Frame != 0 {
		t.Fatal("new animator Frame must be 0")
	}
	var prev State
	for i := 0; i < 60; i++ {
		s1 := a1.Step("A", 0.5)
		s2 := a2.Step("A", 0.5)
		if !reflect.DeepEqual(s1, s2) {
			t.Fatalf("seeded traces differ at frame %d: %+v vs %+v", i, s1, s2)
		}
		prev = s1
	}
	if a1.Frame != 60 {
		t.Fatalf("Frame=%d want 60", a1.Frame)
	}
	if prev.VariantTo != -1 {
		t.Fatal("no variant fade scheduled")
	}
}

func TestAnExpressionEnvelopeAndTop(t *testing.T) {
	a := NewAnimator(anTestPack(), 25, 1, 0)
	a.Expression("smile", 0.8, 1000, 0, "")
	var sawSmileLook bool
	for n := 0; n < 60; n++ {
		st := a.Step("X", 0)
		if a.TopExpression == "smile" {
			if st.EyeOpenState == "smile" && st.Mouth == "smile" {
				sawSmileLook = true
			}
			if ov := st.Overlays["blush"]; ov <= 0 || ov > 0.8 {
				t.Fatalf("blush alpha out of range at %d: %v", n, ov)
			}
		}
	}
	if !sawSmileLook {
		t.Fatal("smile look never applied")
	}
}

func TestAnNeutralAndZeroRelease(t *testing.T) {
	a := NewAnimator(anTestPack(), 25, 1, 0)
	a.Expression("nod", 1, 800, 0, "")
	a.Expression("smile", 1, 2000, 0, "")
	a.Step("X", 0)
	if len(a.exprs) != 2 {
		t.Fatalf("want 2 exprs, got %d", len(a.exprs))
	}
	a.Expression("neutral", 0, -1, 2, "")
	// At frame 2 the release shortens both; they expire well before 60.
	for i := 0; i < 60; i++ {
		a.Step("X", 0)
	}
	if len(a.exprs) != 0 {
		t.Fatalf("neutral should release all, remaining %d", len(a.exprs))
	}

	a2 := NewAnimator(anTestPack(), 25, 1, 0)
	a2.Expression("tilt", 1, 2000, 0, "right")
	a2.Step("X", 0)
	a2.Expression("tilt", 0, -1, 1, "")
	for i := 0; i < 30; i++ {
		a2.Step("X", 0)
	}
	if len(a2.exprs) != 0 {
		t.Fatal("intensity 0 should release the named expression")
	}
}

func TestAnDropAfter(t *testing.T) {
	a := NewAnimator(anTestPack(), 25, 1, 0)
	a.Expression("nod", 1, 800, 0, "")        // running
	a.Expression("thinking", 1, 3000, 40, "") // not started
	a.Expression("blink", 1, 300, 50, "")     // not started
	a.Frame = 30
	a.Step("X", 0)
	dropped := a.DropAfter(30)
	if dropped != 2 {
		t.Fatalf("dropped=%d want 2", dropped)
	}
	for _, e := range a.exprs {
		if e.name != "nod" {
			t.Fatalf("unexpected kept expr %s", e.name)
		}
	}
}

func TestAnVariantCutFadeAndEnd(t *testing.T) {
	a := NewAnimator(anTestPack(), 25, 1, 0)
	// Cut with frames 0.
	a.SwitchVariant(1, 0, 0)
	st := a.Step("X", 0)
	if st.Variant != 1 || st.VariantTo != -1 {
		t.Fatalf("cut failed: %+v", st)
	}
	if a.VariantAtEnd() != 1 {
		t.Fatal("VariantAtEnd after cut")
	}

	a2 := NewAnimator(anTestPack(), 25, 1, 0)
	a2.SwitchVariant(1, 0, 10)
	st0 := a2.Step("X", 0) // u = 1/10
	if st0.Variant != 0 || st0.VariantTo != 1 {
		t.Fatalf("fade start: %+v", st0)
	}
	if math.Abs(st0.VariantMix-anSmoothStep(0.1)) > 1e-12 {
		t.Fatalf("mix=%v want %v", st0.VariantMix, anSmoothStep(0.1))
	}
	for i := 1; i < 10; i++ {
		st0 = a2.Step("X", 0)
	}
	if st0.Variant != 1 || st0.VariantTo != -1 {
		t.Fatalf("fade did not complete: %+v", st0)
	}
	if a2.VariantAtEnd() != 1 {
		t.Fatal("VariantAtEnd after fade")
	}
}

func TestAnReplyMouthAndLevel(t *testing.T) {
	a := NewAnimator(anTestPack(), 25, 1, 0)
	a.ReplyStarted()
	if !a.speaking {
		t.Fatal("ReplyStarted did not set speaking")
	}
	st := a.Step("I", 0.9)
	if st.Mouth != "I" {
		t.Fatalf("speaking mouth=%s want I", st.Mouth)
	}
	a.ReplyEnded()
	if a.speaking {
		t.Fatal("ReplyEnded did not clear speaking")
	}
	st = a.Step("I", 0.9)
	if st.Mouth != "X" {
		t.Fatalf("rest mouth must be X without a rest look, got %s", st.Mouth)
	}
}

func TestAnTiltDirectionAlternates(t *testing.T) {
	a := NewAnimator(anTestPack(), 25, 1, 0)
	a.Expression("tilt", 1, 1000, 0, "")
	if a.exprs[0].direction != 1 {
		t.Fatal("first default tilt should be right (+1)")
	}
	a.Expression("tilt", 1, 1000, 1, "")
	if a.exprs[len(a.exprs)-1].direction != -1 {
		t.Fatal("second default tilt should alternate to left (-1)")
	}
	a.Expression("tilt", 1, 1000, 2, "left")
	if a.exprs[len(a.exprs)-1].direction != -1 {
		t.Fatal("explicit left must be -1")
	}
}

func TestAnExpressionsAdvertise(t *testing.T) {
	full := Expressions(anTestPack())
	want := []string{"smile", "surprised", "thinking", "blink", "nod", "tilt", "eyes_wide"}
	if len(full) != len(want) {
		t.Fatalf("full pack expressions=%v", full)
	}
	for i := range want {
		if full[i] != want[i] {
			t.Fatalf("order/content %v want %v", full, want)
		}
	}
	minimal := Expressions(anTestMinimalPack())
	wantMin := []string{"thinking", "blink", "nod", "tilt"}
	// Contract order: blink/nod/tilt/thinking are always offered.
	if len(minimal) != 4 {
		t.Fatalf("minimal expressions=%v want %v", minimal, wantMin)
	}
}

// anLCG is the shared deterministic LCG used by the cross-language golden
// check. The same generator is used for each reference checkpoint.
type anLCG struct{ s uint32 }

func (l *anLCG) Float64() float64 {
	l.s = 1664525*l.s + 1013904223
	return float64(l.s) / 4294967296.0
}

// TestAnGoldenCheckpoints replays the scripted scenario that was traced with
// the Python animator under the same LCG and checks exact checkpoint states.
func TestAnGoldenCheckpoints(t *testing.T) {
	p := anTestPack()
	a := anNewAnimator(p, 25, 0, &anLCG{s: 7})

	type action struct {
		at        int
		op        string
		name      string
		intensity float64
		dur       int
		start     int
		dir       string
		to        int
		frames    int
		atArg     int
	}
	expr := func(at int, name string, intensity float64, dur, start int, dir string) action {
		return action{at: at, op: "expr", name: name, intensity: intensity, dur: dur, start: start, dir: dir}
	}
	sw := func(at, start, to, frames int) action {
		return action{at: at, op: "switch", start: start, to: to, frames: frames}
	}
	actions := []action{
		expr(3, "smile", 0.8, 1000, 5, ""),
		expr(8, "blink", 1, -1, -1, ""),
		expr(12, "nod", 1, 800, 12, ""),
		expr(15, "tilt", 0.9, 2000, 15, "right"),
		expr(18, "tilt", 0.9, 2000, 18, ""),
		{at: 20, op: "reply_started"},
		expr(22, "tilt", 0.9, -1, 22, ""),
		expr(26, "thinking", 1, 3000, 26, ""),
		expr(30, "surprised", 0.6, 1200, 30, ""),
		expr(34, "eyes_wide", 0.7, 1200, 34, ""),
		sw(40, 40, 1, 10),
		expr(44, "smile", 1, 1500, 44, ""),
		sw(48, 48, 0, 0),
		{at: 55, op: "reply_ended"},
		expr(60, "blink", 1, -1, 60, ""),
		expr(65, "neutral", 0.6, -1, 65, ""),
		expr(70, "nod", 1, 800, 70, ""),
		expr(71, "thinking", 1, 3000, 85, ""),
		expr(72, "blink", 1, -1, 90, ""),
		{at: 76, op: "drop", atArg: 80},
		expr(88, "surprised", 0.5, 1200, 88, ""),
		expr(92, "surprised", 0, -1, 92, ""),
		sw(100, 100, 1, 12),
		sw(106, 106, 0, 5),
		sw(108, 130, 2, 8),
		{at: 112, op: "apply_now"},
		{at: 120, op: "reply_started"},
		{at: 135, op: "reply_ended"},
		expr(140, "unknown_expr", 0.5, -1, 140, ""),
		expr(150, "tilt", 0.8, 0, 150, "right"),
		expr(160, "neutral", 0.6, -1, 160, ""),
	}
	byAt := map[int][]action{}
	for _, ac := range actions {
		byAt[ac.at] = append(byAt[ac.at], ac)
	}

	want := map[int]struct {
		roll, pitch, yaw, lift float64
		eyes                   float64
		mouth, eyeState, brows string
		variant, to            int
		mix                    float64
		top                    string
	}{
		0:   {-0.3400740070795355, 0, -0.0015067898901643118, 0, 0, "X", "open", "", 0, -1, 0, ""},
		9:   {-0.29870477792903266, 0.2236137570467369, -0.05690049216355554, 0, 1.0, "smile", "smile", "", 0, -1, 0, "blink"},
		20:  {0.8804274740570739, 2.194108863914705, -0.0889581312299575, 0, 0, "U", "smile", "", 0, -1, 0, "nod"},
		40:  {-1.5092618857871631, 0.051679166402581966, 0.13221877024883139, 1.0677479745200225, 0, "O", "wide", "knit", 0, 1, 0.028, "thinking"},
		45:  {-3.4887358391702885, 0.007271590159945801, 0.11068392016090456, 1.2274005766049114, 0, "E", "wide", "knit", 0, 1, 0.648, "thinking"},
		77:  {-2.6382299030943837, 1.4723538092172685, 0.1836935576025935, 0.0006268652907932879, 0, "X", "open", "", 0, -1, 0, "nod"},
		100: {0.36121104156933054, -0.0965205682557756, 0.10553626730634177, 0.24931049363586402, 0, "X", "open", "", 0, 1, 0.019675925925925927, ""},
		106: {0.4929157034506044, -0.004395084171614021, 0.09351709622846861, 0.02347537946641428, 0, "X", "open", "", 1, 0, 0.104, ""},
		113: {0.5550688384945159, -7.015252492133092e-05, 0.08770233871646066, 0.000932777367535042, 0, "X", "open", "", 0, 2, 0.15625, ""},
		150: {1.0259520108851545, 0.000157427739668655, -0.27589152908252795, 7.793150848647175e-12, 1.0, "X", "open", "", 2, -1, 0, "unknown_expr"},
	}

	const N = 175
	for n := 0; n < N; n++ {
		for _, ac := range byAt[n] {
			switch ac.op {
			case "expr":
				a.Expression(ac.name, ac.intensity, ac.dur, ac.start, ac.dir)
			case "reply_started":
				a.ReplyStarted()
			case "reply_ended":
				a.ReplyEnded()
			case "switch":
				a.SwitchVariant(ac.to, ac.start, ac.frames)
			case "drop":
				if d := a.DropAfter(ac.atArg); d != 2 {
					t.Fatalf("drop at %d returned %d want 2", n, d)
				}
			case "apply_now":
				a.ApplyPendingVariantsNow()
			}
		}
		mouth, level := "X", 0.0
		if (20 <= n && n < 55) || (120 <= n && n < 135) {
			mouth = []string{"A", "I", "U", "E", "O", "X"}[n%6]
			level = 0.25 + 0.75*(0.5+0.5*math.Sin(float64(n)*0.9))
		}
		st := a.Step(mouth, level)
		if w, ok := want[n]; ok {
			check := func(label string, got, exp float64) {
				if math.Abs(got-exp) > 1e-9 {
					t.Errorf("frame %d %s=%v want %v", n, label, got, exp)
				}
			}
			check("roll", st.HeadRoll, w.roll)
			check("pitch", st.HeadPitch, w.pitch)
			check("yaw", st.HeadYaw, w.yaw)
			check("lift", st.HeadLift, w.lift)
			check("eyes", st.Eyes, w.eyes)
			check("mix", st.VariantMix, w.mix)
			if st.Mouth != w.mouth || st.EyeOpenState != w.eyeState || st.Brows != w.brows {
				t.Errorf("frame %d looks: mouth=%s/%s eye=%s/%s brows=%s/%s",
					n, st.Mouth, w.mouth, st.EyeOpenState, w.eyeState, st.Brows, w.brows)
			}
			if st.Variant != w.variant || st.VariantTo != w.to {
				t.Errorf("frame %d variant=%d,%d want %d,%d", n, st.Variant, st.VariantTo, w.variant, w.to)
			}
			if a.TopExpression != w.top {
				t.Errorf("frame %d top=%q want %q", n, a.TopExpression, w.top)
			}
		}
	}
	if a.VariantAtEnd() != 2 {
		t.Fatalf("VariantAtEnd=%d want 2", a.VariantAtEnd())
	}
}
