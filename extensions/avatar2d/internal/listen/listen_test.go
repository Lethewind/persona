package listen

import (
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// Every v1 expression the animator has.
var all = []string{"smile", "surprised", "thinking", "blink", "nod", "tilt", "eyes_wide"}

var (
	quiet  = Rules{React: .5, IntensityMax: .45}
	lively = Rules{React: 1, IntensityMax: .85}
	t0     = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
)

func motion(t *testing.T, payload string) Motion {
	t.Helper()
	m, err := Parse([]byte(payload))
	if err != nil {
		t.Fatalf("%s: %v", payload, err)
	}
	return m
}

// never is a random source a decision must not draw from.
func never(t *testing.T) func() float64 {
	return func() float64 {
		t.Helper()
		t.Fatal("the gate drew a number")
		return 0
	}
}

// always passes any gate above 0.
func always() float64 { return 0 }

// script returns the numbers in order.
func script(t *testing.T, xs ...float64) func() float64 {
	return func() float64 {
		t.Helper()
		if len(xs) == 0 {
			t.Fatal("script exhausted")
		}
		x := xs[0]
		xs = xs[1:]
		return x
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestCorrect(t *testing.T) {
	for _, tc := range []struct{ channel, action, want string }{
		{"face", "smile", "face.smile"},
		{"gaze", "look_down", "gaze.avert_down"},
		{"gaze", "down", "gaze.avert_down"},
		{"head", "avert_down", "gaze.avert_down"},
		{" Gaze ", " LOOK_DOWN ", "gaze.avert_down"},
		{"face", "nod", "head.nod"},
		{"head", "smile", "face.smile"},
		{"gesture", "slow_blink", "blink.slow_blink"},
		{"eyes", "avert_down", "gaze.avert_down"},
		{"body", "shrug_soft", "gesture.shrug_soft"},
		{"face", "look_down", "head.look_down"},
		{"face", "dance", ""},
		{"eyes", "dance", ""},
		{"gaze", "", ""},
	} {
		c, a, ok := Correct(tc.channel, tc.action)
		if got := c + "." + a; ok != (tc.want != "") || ok && got != tc.want {
			t.Errorf("Correct(%q, %q) = %q, %v; want %q", tc.channel, tc.action, got, ok, tc.want)
		}
	}
}

func TestVocabulary(t *testing.T) {
	seen := map[string]string{}
	for _, c := range Channels {
		for _, a := range c.Actions {
			if other, dup := seen[a]; dup {
				t.Errorf("%s is in %s and %s: a channel move would be ambiguous", a, other, c.Name)
			}
			seen[a] = c.Name
			key := c.Name + "." + a
			if _, ok := table[key]; ok == (key == "gaze.center") {
				t.Errorf("%s: compile table entry %v", key, ok)
			}
		}
	}
	for key, cands := range table {
		if c, a, _ := strings.Cut(key, "."); !known(c, a) {
			t.Errorf("table entry %s is not in the vocabulary", key)
		}
		for _, cand := range cands {
			if cand.expression != "neutral" && !slices.Contains(all, cand.expression) {
				t.Errorf("%s: %s is not an animator expression", key, cand.expression)
			}
			if cand.scale <= 0 || cand.scale > 1 {
				t.Errorf("%s: scale %v", key, cand.scale)
			}
		}
	}
	for alias, to := range aliases {
		if c, a, _ := strings.Cut(to, "."); !known(c, a) {
			t.Errorf("alias %s points outside the vocabulary: %s", alias, to)
		}
	}
}

func TestParse(t *testing.T) {
	for _, bad := range []string{
		`not json`, `[]`, `null`, `"face.smile"`, `{}`,
		`{"channel":"face"}`, `{"action":"smile"}`, `{"channel":" ","action":"smile"}`, `{"channel":"face","action":""}`,
		`{"channel":"face","action":"smile","intensity":"high"}`,
		`{"channel":"face","action":"smile","duration_ms":"long"}`,
		`{"channel":1,"action":"smile"}`,
	} {
		if _, err := Parse([]byte(bad)); !errors.Is(err, ErrBadRequest) {
			t.Errorf("%s: %v, want bad_request", bad, err)
		}
	}
	for _, unknown := range []string{`{"channel":"face","action":"dance"}`, `{"channel":"gaze","action":"wink"}`} {
		if _, err := Parse([]byte(unknown)); !errors.Is(err, ErrUnknownMotion) {
			t.Errorf("%s: %v, want unknown_motion", unknown, err)
		}
	}
	if ErrBadRequest.Error() != "bad_request" || ErrUnknownMotion.Error() != "unknown_motion" {
		t.Fatal("wire error codes changed")
	}
	m := motion(t, `{"channel":"gaze","action":"look_down","source":"listener"}`)
	if m != (Motion{Channel: "gaze", Action: "avert_down", Intensity: DefaultIntensity, DurationMS: -1}) {
		t.Fatalf("defaults: %+v", m)
	}
	for _, tc := range []struct {
		payload string
		want    int
	}{
		{`{"channel":"head","action":"nod","duration_ms":100}`, 300},
		{`{"channel":"head","action":"nod","duration_ms":0}`, 300},
		{`{"channel":"head","action":"nod","duration_ms":-5}`, 300},
		{`{"channel":"head","action":"nod","duration_ms":1200}`, 1200},
		{`{"channel":"head","action":"nod","duration_ms":1200.4}`, 1200},
		{`{"channel":"head","action":"nod","duration_ms":9000}`, 5000},
	} {
		if got := motion(t, tc.payload).DurationMS; got != tc.want {
			t.Errorf("%s: duration %d, want %d", tc.payload, got, tc.want)
		}
	}
}

func TestIntensityCap(t *testing.T) {
	for _, tc := range []struct {
		payload string
		rules   Rules
		want    float64
	}{
		{`{"channel":"face","action":"smile","intensity":1}`, quiet, .45},
		{`{"channel":"face","action":"smile","intensity":0.3}`, quiet, .3},
		{`{"channel":"face","action":"smile","intensity":0.01}`, quiet, .1},
		{`{"channel":"face","action":"smile","intensity":-1}`, quiet, .1},
		{`{"channel":"face","action":"smile"}`, quiet, .45},
		{`{"channel":"face","action":"smile","intensity":1}`, lively, .85},
		{`{"channel":"face","action":"smile","intensity":0.7}`, lively, .7},
		{`{"channel":"face","action":"smile"}`, lively, .6},
		{`{"channel":"face","action":"smile","intensity":2}`, Rules{React: 1, IntensityMax: 1}, 1},
		// The compile table scales the capped intensity.
		{`{"channel":"face","action":"soft_smile","intensity":1}`, lively, .85 * .55},
		{`{"channel":"gesture","action":"hand_chin","intensity":1}`, quiet, .45 * .75},
	} {
		d := (&Filter{Rand: always}).Decide(motion(t, tc.payload), t0, tc.rules, all)
		if !d.Shown || !near(d.Steps[0].Intensity, tc.want) {
			t.Errorf("%s %+v: %+v, want intensity %v", tc.payload, tc.rules, d, tc.want)
		}
	}
	// The duration is passed through as parsed.
	d := (&Filter{Rand: never(t)}).Decide(motion(t, `{"channel":"head","action":"tilt_left","duration_ms":7000}`), t0, lively, all)
	if d.Steps[0].DurationMS != 5000 {
		t.Fatalf("duration %+v", d.Steps)
	}
}

func TestCompile(t *testing.T) {
	step := func(e, dir string, i float64, ms, off int) Step {
		return Step{Expression: e, Direction: dir, Intensity: i, DurationMS: ms, OffsetMS: off}
	}
	without := func(names ...string) []string {
		return slices.DeleteFunc(slices.Clone(all), func(s string) bool { return slices.Contains(names, s) })
	}
	for _, tc := range []struct {
		key       string
		supported []string
		ms        int
		want      []Step
	}{
		{"face.smile", all, -1, []Step{step("smile", "", 1, -1, 0)}},
		{"face.soft_smile", all, 900, []Step{step("smile", "", .55, 900, 0)}},
		{"face.surprised", all, -1, []Step{step("surprised", "", 1, -1, 0)}},
		{"face.surprised", without("surprised"), -1, []Step{step("eyes_wide", "", .9, -1, 0)}},
		{"face.eyes_wide", without("eyes_wide"), -1, []Step{step("surprised", "", .8, -1, 0)}},
		{"face.thinking", without("thinking"), -1, []Step{step("tilt", "left", .5, -1, 0)}},
		{"face.concerned", all, -1, []Step{step("thinking", "", .5, -1, 0)}},
		{"face.shy", without("smile"), -1, []Step{step("tilt", "right", .4, -1, 0)}},
		{"face.neutral", nil, -1, []Step{step("neutral", "", 1, -1, 0)}},
		{"head.tilt_left", all, -1, []Step{step("tilt", "left", 1, -1, 0)}},
		{"head.tilt_right", all, 1500, []Step{step("tilt", "right", 1, 1500, 0)}},
		{"head.shake_soft", all, -1, []Step{step("tilt", "left", .45, -1, 0)}},
		{"head.lean_in", all, -1, []Step{step("nod", "", .45, -1, 0)}},
		{"head.pull_back", all, -1, []Step{step("surprised", "", .45, -1, 0)}},
		{"head.double_nod", all, -1, []Step{step("nod", "", 1, 400, 0), step("nod", "", 1, 400, 400)}},
		{"head.double_nod", all, 1200, []Step{step("nod", "", 1, 400, 0), step("nod", "", 1, 800, 400)}},
		{"head.double_nod", all, 300, []Step{step("nod", "", 1, 400, 0), step("nod", "", 1, 400, 400)}},
		{"gaze.avert_up_left", all, -1, []Step{step("thinking", "", .6, -1, 0)}},
		{"gaze.glance_away", all, -1, []Step{step("thinking", "", .45, -1, 0)}},
		{"blink.slow_blink", all, 2000, []Step{step("blink", "", 1, -1, 0)}},
		{"gesture.wave_soft", without("smile"), -1, []Step{step("nod", "", .5, -1, 0)}},
		{"gesture.shrug_soft", all, -1, []Step{step("tilt", "right", .65, -1, 0)}},
		// Nothing the pack has can show these.
		{"gaze.center", all, -1, nil},
		{"face.smile", without("smile"), -1, nil},
		{"face.surprised", without("surprised", "eyes_wide"), -1, nil},
		{"gaze.avert_side", nil, -1, nil},
	} {
		m := Motion{DurationMS: tc.ms}
		m.Channel, m.Action, _ = strings.Cut(tc.key, ".")
		got := Compile(m, 1, tc.supported)
		if len(got) != len(tc.want) {
			t.Errorf("%s: %+v, want %+v", tc.key, got, tc.want)
			continue
		}
		for i := range got {
			g, w := got[i], tc.want[i]
			if g.Expression != w.Expression || g.Direction != w.Direction || !near(g.Intensity, w.Intensity) || g.DurationMS != w.DurationMS || g.OffsetMS != w.OffsetMS {
				t.Errorf("%s step %d: %+v, want %+v", tc.key, i, g, w)
			}
		}
	}
	// Unsupported comes before the cooldown and the gate: it spends no draw.
	f := &Filter{Rand: never(t)}
	center := motion(t, `{"channel":"gaze","action":"center"}`)
	f.Commit(center, t0)
	if d := f.Decide(center, t0, quiet, all); d.Shown || d.Reason != Unsupported {
		t.Fatalf("gaze.center: %+v", d)
	}
}

func TestCooldown(t *testing.T) {
	f := &Filter{Rand: never(t)}
	nod := motion(t, `{"channel":"head","action":"nod"}`)
	show := func(m Motion, at time.Duration) Decision {
		t.Helper()
		d := f.Decide(m, t0.Add(at), lively, all)
		if d.Shown {
			f.Commit(m, t0.Add(at))
		}
		return d
	}
	if d := show(nod, 0); !d.Shown {
		t.Fatal(d)
	}
	if d := show(nod, 3900*time.Millisecond); d.Shown || d.Reason != Cooldown {
		t.Fatalf("3.9 s: %+v", d)
	}
	// Another action has its own cooldown.
	if d := show(motion(t, `{"channel":"head","action":"tilt_left"}`), time.Second); !d.Shown {
		t.Fatalf("other action: %+v", d)
	}
	// The motion filtered at 3.9 s did not restart the cooldown.
	if d := show(nod, 4*time.Second); !d.Shown {
		t.Fatalf("4.0 s: %+v", d)
	}
	// The cooldown follows the corrected motion.
	if d := show(motion(t, `{"channel":"gaze","action":"look_down"}`), 10*time.Second); !d.Shown {
		t.Fatal(d)
	}
	if d := show(motion(t, `{"channel":"gaze","action":"avert_down"}`), 12*time.Second); d.Reason != Cooldown {
		t.Fatalf("corrected key: %+v", d)
	}
	// Decide alone starts no cooldown.
	g := &Filter{Rand: never(t)}
	if g.Decide(nod, t0, lively, all); !g.Decide(nod, t0.Add(time.Second), lively, all).Shown {
		t.Fatal("decided but not committed motion is on cooldown")
	}
	// A gated motion does not start one either.
	g = &Filter{Rand: script(t, .9, .1)}
	if d := g.Decide(nod, t0, quiet, all); d.Reason != Gated {
		t.Fatal(d)
	}
	if d := g.Decide(nod, t0.Add(time.Second), quiet, all); !d.Shown {
		t.Fatalf("gated motion started a cooldown: %+v", d)
	}
}

func TestGate(t *testing.T) {
	nod := motion(t, `{"channel":"head","action":"nod"}`)
	at := func(i int) time.Time { return t0.Add(time.Duration(i) * CooldownPeriod) }
	for i := range 50 {
		if d := (&Filter{Rand: never(t)}).Decide(nod, at(i), Rules{React: 0, IntensityMax: 1}, all); d.Reason != Gated {
			t.Fatalf("react 0: %+v", d)
		}
		if d := (&Filter{Rand: never(t)}).Decide(nod, at(i), Rules{React: 1, IntensityMax: 1}, all); !d.Shown {
			t.Fatalf("react 1: %+v", d)
		}
	}
	// Scripted: shown below react, gated from react on.
	f := &Filter{Rand: script(t, .2, .7, .49, .5, 0)}
	var got []bool
	for i := range 5 {
		got = append(got, f.Decide(nod, at(i), quiet, all).Shown)
	}
	if !slices.Equal(got, []bool{true, false, true, false, true}) {
		t.Fatalf("scripted gate: %v", got)
	}
	// Seeded: a quiet character shows about half of the motions, exactly
	// those whose draw is below react, and the cooldown spends no draws.
	src, ref := rand.New(rand.NewPCG(7, 11)), rand.New(rand.NewPCG(7, 11))
	f = &Filter{Rand: src.Float64}
	shown, want := 0, 0
	for i := range 1000 {
		now := at(i)
		if d := f.Decide(nod, now, quiet, all); d.Shown {
			f.Commit(nod, now)
			shown++
			if d = f.Decide(nod, now.Add(time.Second), quiet, all); d.Reason != Cooldown {
				t.Fatalf("within the cooldown: %+v", d)
			}
		}
		if ref.Float64() < quiet.React {
			want++
		}
	}
	if shown != want || shown < 450 || shown > 550 {
		t.Fatalf("seeded split: %d shown, want %d of 1000", shown, want)
	}
}
