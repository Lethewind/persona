package rig

// Animator turns time, speech analysis and control messages into one State per
// video frame. This combines idle
// breathing/sway/gaze, random blinks, speech bob and targets, expression
// envelopes and looks, and variant cross-fades. All scheduling is indexed by
// Frame (one index per video frame) so a trace is reproducible.

import (
	"math"
	"math/rand"
	"sort"
)

// CONTRACT_EXPRESSIONS are the avatar controls v1 expressions in listed order.
var anContractExpressions = []string{
	"smile", "surprised", "thinking", "blink", "nod", "tilt", "eyes_wide",
}

var anDefaultDurationMS = map[string]int{
	"smile": 2500, "surprised": 1200, "thinking": 3000, "blink": 300,
	"nod": 800, "tilt": 2000, "eyes_wide": 1200,
}

const anHoldMaxS = 30.0

var anAttackS = map[string]float64{"blink": 0.06, "nod": 0.0}
var anReleaseS = map[string]float64{"blink": 0.12, "nod": 0.0}

var anLimits = struct {
	Roll, Pitch, Yaw, Lift float64
}{8.0, 8.0, 0.6, 5.0}

// anMotionPreset is the built-in motion at intensity 1 for one expression.
type anMotionPreset struct {
	Roll    float64
	Pitch   float64
	Yaw     float64
	Lift    float64
	Gaze    [2]float64
	HasGaze bool
}

var anMotion = map[string]anMotionPreset{
	"smile":     {Roll: 1.0, Pitch: 1.0},
	"surprised": {Lift: 3.0, Pitch: -1.5},
	"thinking":  {Roll: -3.5, Yaw: -0.25, Gaze: [2]float64{0.6, -0.7}, HasGaze: true},
	"eyes_wide": {Lift: 1.0},
	"tilt":      {Roll: 6.0},
}

// anDefaultLooks builds a look from the sprites the pack has when the pack
// gives none.
var anDefaultLooks = map[string]Doc{
	"smile": {
		"eyes": "smile", "mouth_rest": "smile",
		"overlays": Doc{"blush": 0.8},
		"deform":   Doc{"smile_corners": 1.0},
	},
	"surprised": {"eyes": "wide", "brows": "up"},
	"thinking":  {"brows": "knit"},
	"eyes_wide": {"eyes": "wide", "brows": "up"},
}

// Blink lid curves: one closure value per frame.
var anBlinkFull = [4]float64{0.55, 1.0, 1.0, 0.55}
var anBlinkSoft = [1]float64{0.55}

func anSmoothStep(x float64) float64 {
	x = anClamp(x, 0.0, 1.0)
	return x * x * (3.0 - 2.0*x)
}

// anRNG is the uniform/random source. *rand.Rand satisfies it; tests may
// inject a scripted source.
type anRNG interface {
	Float64() float64
}

func anUniform(r anRNG, lo, hi float64) float64 {
	return lo + (hi-lo)*r.Float64()
}

// anExpr is one scheduled expression.
type anExpr struct {
	name        string
	intensity   float64
	start       int
	end         int
	attack      int
	release     int
	direction   int
	look        Doc
	releaseFrom int
}

func (e *anExpr) weight(n int) float64 {
	if n < e.start || n >= e.end {
		return 0.0
	}
	w := 1.0
	if e.attack > 0 {
		w = math.Min(w, anSmoothStep(float64(n-e.start+1)/float64(e.attack)))
	}
	relStart := e.end - e.release
	if e.release > 0 && n >= relStart {
		w = math.Min(w, anSmoothStep(float64(e.end-n)/float64(e.release)))
	}
	return w * e.intensity
}

// anSpring is a critically damped follower using the exact solution of
// x” = w^2(target-x) - 2w x' over one step.
type anSpring struct {
	w, x, v float64
}

func anNewSpring(tau, x float64) *anSpring {
	return &anSpring{w: 2.0 / math.Max(1e-3, tau), x: x}
}

func (s *anSpring) step(target, dt float64) float64 {
	w := s.w
	c1 := s.x - target
	c2 := s.v + w*c1
	e := math.Exp(-w * dt)
	s.x = target + (c1+c2*dt)*e
	s.v = (c2 - w*(c1+c2*dt)) * e
	return s.x
}

type anFade struct {
	from, to, start, frames int
}

type anSwitch struct {
	start, to, frames int
}

type anIdle struct {
	blinkEvery      [2]float64
	doubleBlink     float64
	firstBlink      [2]float64
	blinkAfterReply [2]float64
	breathPeriod    [2]float64
	breathSpeech    float64
	swayRollDeg     float64
	swayPeriods     [2]float64
	driftPx         float64
	driftPeriodS    float64
	yawIdle         float64
	yawSpeech       float64
	rollSpeechDeg   float64
	bobPx           float64
	gazeHold        [2]float64
	gazeIdle        [2]float64
	gazeSpeech      [2]float64
	hairLagFrames   float64
	hairGain        float64
}

func anDefaultIdle() anIdle {
	return anIdle{
		blinkEvery:      [2]float64{3.0, 6.0},
		doubleBlink:     0.15,
		firstBlink:      [2]float64{1.0, 2.5},
		blinkAfterReply: [2]float64{0.4, 1.4},
		breathPeriod:    [2]float64{3.6, 4.8},
		breathSpeech:    0.6,
		swayRollDeg:     0.6,
		swayPeriods:     [2]float64{7.3, 12.1},
		driftPx:         0.8,
		driftPeriodS:    9.7,
		yawIdle:         0.12,
		yawSpeech:       0.35,
		rollSpeechDeg:   1.6,
		bobPx:           2.2,
		gazeHold:        [2]float64{1.2, 3.5},
		gazeIdle:        [2]float64{0.35, 0.25},
		gazeSpeech:      [2]float64{0.15, 0.10},
		hairLagFrames:   5,
		hairGain:        0.6,
	}
}

// Animator produces one State per frame.
type Animator struct {
	pack *Pack
	fps  int
	dt   float64
	rng  anRNG

	// Frame is the render index of the next frame (Python self.n).
	Frame int
	// TopExpression is the strongest running expression name each frame.
	TopExpression string

	p anIdle

	breathPeriod float64
	breathPhase  float64
	swayPhase    [3]float64

	blinkSeq  []float64
	nextBlink int

	yaw   *anSpring
	roll  *anSpring
	pitch *anSpring
	lift  *anSpring
	gx    *anSpring
	gy    *anSpring

	yawTarget      float64
	rollTarget     float64
	nextHeadTarget int
	gazeTarget     [2]float64
	nextGaze       int

	speaking  bool
	levelFast float64
	levelSlow float64

	exprs    []*anExpr
	tiltDir  int
	variant  int
	fade     *anFade
	pending  []anSwitch
	hairHist [][2]float64

	hasIris bool
	hasHair bool
	k       float64
}

// NewAnimator creates an animator for pack. seed drives the per-session
// randomness; variant is the initial appearance variant.
func NewAnimator(p *Pack, fps int, seed int64, variant int) *Animator {
	return anNewAnimator(p, fps, variant, rand.New(rand.NewSource(seed)))
}

func anNewAnimator(p *Pack, fps, variant int, r anRNG) *Animator {
	a := &Animator{
		pack:    p,
		fps:     fps,
		dt:      1.0 / float64(fps),
		rng:     r,
		tiltDir: 1,
		variant: max(0, variant),
		p:       anDefaultIdle(),
		yaw:     anNewSpring(0.45, 0),
		roll:    anNewSpring(0.5, 0),
		pitch:   anNewSpring(0.12, 0),
		lift:    anNewSpring(0.15, 0),
		gx:      anNewSpring(0.05, 0),
		gy:      anNewSpring(0.05, 0),
	}
	a.anApplyIdle()
	a.breathPeriod = anUniform(r, a.p.breathPeriod[0], a.p.breathPeriod[1])
	a.breathPhase = anUniform(r, 0, 2*math.Pi)
	a.swayPhase = [3]float64{
		anUniform(r, 0, 2*math.Pi),
		anUniform(r, 0, 2*math.Pi),
		anUniform(r, 0, 2*math.Pi),
	}
	a.nextBlink = a.anFrames(anUniform(r, a.p.firstBlink[0], a.p.firstBlink[1]))
	a.nextGaze = a.anFrames(anUniform(r, a.p.gazeHold[0], a.p.gazeHold[1]))
	a.hasIris = anPackHasIris(p)
	a.hasHair = anPackHasHair(p)
	a.k = anMotionScale(p)
	return a
}

func (a *Animator) anFrames(seconds float64) int {
	return a.Frame + max(1, anRoundInt(seconds*float64(a.fps)))
}

// -- pack spec access ---------------------------------------------------------

func anDoc(v any) Doc {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func anList(v any) []any {
	switch l := v.(type) {
	case []any:
		return l
	case []Doc:
		out := make([]any, len(l))
		for i, d := range l {
			out[i] = d
		}
		return out
	}
	return nil
}

func anNum(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case int32:
		return float64(n)
	}
	return 0
}

func anStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func anPair(v any) [2]float64 {
	l := anList(v)
	if len(l) != 2 {
		return [2]float64{}
	}
	return [2]float64{anNum(l[0]), anNum(l[1])}
}

func anSpecParts(p *Pack) Doc {
	if p == nil {
		return nil
	}
	return anDoc(p.Spec["parts"])
}

func anSpecRig(p *Pack) Doc {
	if p == nil {
		return nil
	}
	return anDoc(p.Spec["rig"])
}

func anEyeStates(p *Pack) map[string]bool {
	parts := anSpecParts(p)
	if parts == nil {
		return nil
	}
	eyes := anList(parts["eyes"])
	if len(eyes) == 0 {
		return nil
	}
	states := anDoc(anList(eyes)[0])["states"]
	out := map[string]bool{}
	for name := range anDoc(states) {
		out[name] = true
	}
	return out
}

func anMouthShapes(p *Pack) map[string]bool {
	mouth := anDoc(anSpecParts(p)["mouth"])
	out := map[string]bool{}
	for name := range anDoc(mouth["shapes"]) {
		out[name] = true
	}
	return out
}

func anBrowStates(p *Pack) map[string]bool {
	brows := anDoc(anSpecParts(p)["brows"])
	if brows == nil {
		return nil
	}
	out := map[string]bool{}
	for name := range anDoc(brows["states"]) {
		out[name] = true
	}
	return out
}

func anOverlayNames(p *Pack) map[string]bool {
	out := map[string]bool{}
	for name := range anDoc(anSpecParts(p)["overlays"]) {
		out[name] = true
	}
	return out
}

func anDeformerNames(p *Pack) map[string]bool {
	out := map[string]bool{}
	for name := range anDoc(anSpecRig(p)["deformers"]) {
		out[name] = true
	}
	return out
}

func anPackHasIris(p *Pack) bool {
	eyes := anList(anSpecParts(p)["eyes"])
	for _, e := range eyes {
		if iris := anDoc(anDoc(e)["iris"]); iris != nil {
			return true
		}
	}
	return false
}

func anPackHasHair(p *Pack) bool {
	regions := anDoc(anSpecRig(p)["regions"])
	_, ok := regions["hair"]
	return ok
}

func anMotionScale(p *Pack) float64 {
	if rig := anSpecRig(p); rig != nil {
		if v, ok := rig["motion_scale"]; ok {
			return anNum(v)
		}
	}
	w, h := p.W, p.H
	if w <= 0 {
		w = 512
	}
	if h <= 0 {
		h = 512
	}
	return float64(min(w, h)) / 512.0
}

func (a *Animator) anApplyIdle() {
	idle := anDoc(a.pack.Spec["idle"])
	if idle == nil {
		return
	}
	if v, ok := idle["blink_every_s"]; ok {
		a.p.blinkEvery = anPair(v)
	}
	if v, ok := idle["double_blink"]; ok {
		a.p.doubleBlink = anNum(v)
	}
	if v, ok := idle["first_blink_s"]; ok {
		a.p.firstBlink = anPair(v)
	}
	if v, ok := idle["blink_after_reply_s"]; ok {
		a.p.blinkAfterReply = anPair(v)
	}
	if v, ok := idle["breath_period_s"]; ok {
		a.p.breathPeriod = anPair(v)
	}
	if v, ok := idle["breath_speech"]; ok {
		a.p.breathSpeech = anNum(v)
	}
	if v, ok := idle["sway_roll_deg"]; ok {
		a.p.swayRollDeg = anNum(v)
	}
	if v, ok := idle["sway_periods_s"]; ok {
		a.p.swayPeriods = anPair(v)
	}
	if v, ok := idle["drift_px"]; ok {
		a.p.driftPx = anNum(v)
	}
	if v, ok := idle["drift_period_s"]; ok {
		a.p.driftPeriodS = anNum(v)
	}
	if v, ok := idle["yaw_idle"]; ok {
		a.p.yawIdle = anNum(v)
	}
	if v, ok := idle["yaw_speech"]; ok {
		a.p.yawSpeech = anNum(v)
	}
	if v, ok := idle["roll_speech_deg"]; ok {
		a.p.rollSpeechDeg = anNum(v)
	}
	if v, ok := idle["bob_px"]; ok {
		a.p.bobPx = anNum(v)
	}
	if v, ok := idle["gaze_hold_s"]; ok {
		a.p.gazeHold = anPair(v)
	}
	if v, ok := idle["gaze_idle"]; ok {
		a.p.gazeIdle = anPair(v)
	}
	if v, ok := idle["gaze_speech"]; ok {
		a.p.gazeSpeech = anPair(v)
	}
	if v, ok := idle["hair_lag_frames"]; ok {
		a.p.hairLagFrames = anNum(v)
	}
	if v, ok := idle["hair_gain"]; ok {
		a.p.hairGain = anNum(v)
	}
}

// anLook returns the pack's look for a name or a default built from the
// sprites the pack has.
func anLook(p *Pack, name string) Doc {
	looks := anDoc(p.Spec["expressions"])
	if l, ok := looks[name]; ok {
		if d := anDoc(l); d != nil {
			out := Doc{}
			for k, v := range d {
				out[k] = v
			}
			return out
		}
	}
	d := anDefaultLooks[name]
	out := Doc{}
	eyeStates := anEyeStates(p)
	mouthShapes := anMouthShapes(p)
	browStates := anBrowStates(p)
	overlayNames := anOverlayNames(p)
	deformerNames := anDeformerNames(p)

	if eye := anStr(d["eyes"]); eye != "" && eyeStates[eye] {
		out["eyes"] = eye
	}
	if m := anStr(d["mouth_rest"]); m != "" && mouthShapes[m] {
		out["mouth_rest"] = m
	}
	if b := anStr(d["brows"]); b != "" && browStates[b] {
		out["brows"] = b
	}
	if ov := anDoc(d["overlays"]); ov != nil {
		filtered := Doc{}
		for k, v := range ov {
			if overlayNames[k] {
				filtered[k] = v
			}
		}
		if len(filtered) > 0 {
			out["overlays"] = filtered
		}
	}
	if de := anDoc(d["deform"]); de != nil {
		filtered := Doc{}
		for k, v := range de {
			if deformerNames[k] {
				filtered[k] = v
			}
		}
		if len(filtered) > 0 {
			out["deform"] = filtered
		}
	}
	return out
}

// Expressions lists what /health and /launch advertise.
func Expressions(p *Pack) []string {
	var out []string
	for _, name := range anContractExpressions {
		switch name {
		case "blink", "nod", "tilt", "thinking":
			out = append(out, name)
		default:
			if len(anLook(p, name)) > 0 {
				out = append(out, name)
			}
		}
	}
	return out
}

// -- control API --------------------------------------------------------------

// Expression schedules an expression. durationMS < 0 selects the contract
// default; durationMS == 0 holds until replaced/cancelled/30 s. start < 0
// means the next frame.
func (a *Animator) Expression(name string, intensity float64, durationMS, start int, direction string) {
	if start < 0 {
		start = a.Frame
	} else {
		start = max(a.Frame, start)
	}
	if name == "neutral" {
		for _, e := range a.exprs {
			a.anRelease(e, start)
		}
		return
	}
	if intensity <= 0.0 {
		for _, e := range a.exprs {
			if e.name == name {
				a.anRelease(e, start)
			}
		}
		return
	}
	if name == "blink" {
		a.exprs = append(a.exprs, &anExpr{
			name: "blink", intensity: 1.0, start: start, end: start + len(anBlinkFull),
		})
		return
	}
	if durationMS < 0 {
		var ok bool
		durationMS, ok = anDefaultDurationMS[name]
		if !ok {
			durationMS = 1500
		}
	}
	hold := durationMS == 0
	durS := anHoldMaxS
	if !hold {
		durS = float64(durationMS) / 1000.0
	}
	total := max(2, anRoundInt(durS*float64(a.fps)))

	attackS, ok := anAttackS[name]
	if !ok {
		if hold {
			attackS = 0.25
		} else {
			attackS = math.Min(0.3, math.Max(0.15, 0.2*durS))
		}
	}
	releaseS, ok := anReleaseS[name]
	if !ok {
		if hold {
			releaseS = 0.3
		} else {
			releaseS = math.Min(0.35, math.Max(0.15, 0.25*durS))
		}
	}
	attack := min(anRoundInt(attackS*float64(a.fps)), total/2)
	release := min(anRoundInt(releaseS*float64(a.fps)), total/2)

	d := 1
	if name == "tilt" {
		if direction == "left" || direction == "right" {
			if direction == "right" {
				d = 1
			} else {
				d = -1
			}
		} else {
			d = a.tiltDir
			a.tiltDir = -a.tiltDir
		}
	}
	for _, e := range a.exprs {
		if e.name == name {
			a.anRelease(e, start)
		}
	}
	intensity = anClamp(intensity, 0.0, 1.0)
	a.exprs = append(a.exprs, &anExpr{
		name:      name,
		intensity: intensity,
		start:     start,
		end:       start + total,
		attack:    attack,
		release:   release,
		direction: d,
		look:      anLook(a.pack, name),
	})
}

func (a *Animator) anRelease(e *anExpr, at int) {
	if e.end <= at {
		return
	}
	if at < e.start {
		e.end = e.start
		return
	}
	rel := e.release
	if rel <= 0 {
		rel = max(1, int(0.25*float64(a.fps)))
	}
	e.releaseFrom = at
	e.end = min(e.end, at+rel)
	e.release = min(rel, e.end-e.start)
}

// DropAfter drops unstarted expressions anchored after at and releases the
// rest; returns how many were dropped.
func (a *Animator) DropAfter(at int) int {
	dropped := 0
	keep := a.exprs[:0]
	for _, e := range a.exprs {
		if e.start > at {
			dropped++
			continue
		}
		if e.name != "blink" {
			a.anRelease(e, at)
		}
		keep = append(keep, e)
	}
	a.exprs = keep
	return dropped
}

// SwitchVariant schedules a cross-fade to to starting at start (-1 = now)
// over frames frames (0 = cut).
func (a *Animator) SwitchVariant(to, start, frames int) {
	if start < 0 {
		start = a.Frame
	} else {
		start = max(a.Frame, start)
	}
	a.pending = append(a.pending, anSwitch{start: start, to: to, frames: max(0, frames)})
	sort.SliceStable(a.pending, func(i, j int) bool {
		x, y := a.pending[i], a.pending[j]
		if x.start != y.start {
			return x.start < y.start
		}
		if x.to != y.to {
			return x.to < y.to
		}
		return x.frames < y.frames
	})
}

// VariantAtEnd is the variant after every scheduled switch has run.
func (a *Animator) VariantAtEnd() int {
	if len(a.pending) > 0 {
		return a.pending[len(a.pending)-1].to
	}
	if a.fade != nil {
		return a.fade.to
	}
	return a.variant
}

// ApplyPendingVariantsNow anchors every scheduled switch at the current frame
// (used by a clear).
func (a *Animator) ApplyPendingVariantsNow() {
	for i := range a.pending {
		a.pending[i].start = min(a.pending[i].start, a.Frame)
	}
}

// ReplyStarted marks the start of a reply.
func (a *Animator) ReplyStarted() {
	a.speaking = true
	a.gazeTarget = [2]float64{0, 0}
	a.nextHeadTarget = a.Frame
}

// ReplyEnded marks the end of a reply and schedules a soon blink.
func (a *Animator) ReplyEnded() {
	if a.speaking {
		a.speaking = false
		a.nextBlink = min(a.nextBlink,
			a.anFrames(anUniform(a.rng, a.p.blinkAfterReply[0], a.p.blinkAfterReply[1])))
	}
}

// -- per frame ----------------------------------------------------------------

// Step builds the State for Frame, then advances Frame.
func (a *Animator) Step(mouth string, level float64) State {
	n := a.Frame
	dt := a.dt
	p := &a.p
	r := a.rng
	t := float64(n) * dt

	st := State{
		EyeOpenState: "open",
		Mouth:        "X",
		Overlays:     map[string]float64{},
		Deform:       map[string]float64{},
		Variant:      a.variant,
		VariantTo:    -1,
	}
	speaking := a.speaking

	// Expressions: weights now; drop finished ones.
	alive := a.exprs[:0]
	for _, e := range a.exprs {
		if e.end > n {
			alive = append(alive, e)
		}
	}
	a.exprs = alive

	type weighted struct {
		e *anExpr
		w float64
	}
	var weights []weighted
	for _, e := range a.exprs {
		w := e.weight(n)
		if w > 0.0 {
			weights = append(weights, weighted{e, w})
		}
	}
	topName := ""
	bestW := 0.0
	for _, x := range weights {
		if x.w > bestW {
			bestW = x.w
			topName = x.e.name
		}
	}
	a.TopExpression = topName

	// Head motion targets.
	if n >= a.nextHeadTarget {
		amp := p.yawIdle
		if speaking {
			amp = p.yawSpeech
		}
		a.yawTarget = anUniform(r, -amp, amp)
		rollAmp := 0.0
		if speaking {
			rollAmp = p.rollSpeechDeg
		}
		a.rollTarget = anUniform(r, -1.0, 1.0) * rollAmp
		if speaking {
			a.nextHeadTarget = a.anFrames(anUniform(r, 1.5, 3.5))
		} else {
			a.nextHeadTarget = a.anFrames(anUniform(r, 3.0, 6.0))
		}
	}
	rollT := a.rollTarget
	yawT := a.yawTarget
	pitchT := 0.0
	liftT := 0.0
	var gazeAdd [2]float64
	overlays := st.Overlays
	deform := st.Deform
	var bestEyes, bestBrows, bestMouth string
	var bwEyes, bwBrows, bwMouth float64
	blinkSoft := false

	for _, x := range weights {
		e, w := x.e, x.w
		m := anMotion[e.name]
		dir := 1.0
		if e.name == "tilt" {
			dir = float64(e.direction)
		}
		rollT += m.Roll * w * dir
		pitchT += m.Pitch * w * a.k
		yawT += m.Yaw * w
		liftT += m.Lift * w * a.k
		if m.HasGaze {
			gazeAdd[0] += m.Gaze[0] * w
			gazeAdd[1] += m.Gaze[1] * w
		}
		if e.name == "nod" {
			u := float64(n-e.start) / math.Max(1, float64(e.end-e.start))
			pitchT += 5.0 * a.k * e.intensity * math.Sin(2*math.Pi*u) * math.Sin(2*math.Pi*u)
		}
		if e.name == "blink" {
			k := n - e.start
			if speaking {
				blinkSoft = true
			} else if k < len(anBlinkFull) && len(a.blinkSeq) == 0 {
				a.blinkSeq = append([]float64(nil), anBlinkFull[k:]...)
			}
			continue
		}
		look := e.look
		if g := anPair(look["gaze"]); look["gaze"] != nil {
			gazeAdd[0] += g[0] * w
			gazeAdd[1] += g[1] * w
		}
		if ov := anDoc(look["overlays"]); ov != nil {
			for k, v := range ov {
				overlays[k] = math.Min(1.0, overlays[k]+anNum(v)*w)
			}
		}
		if de := anDoc(look["deform"]); de != nil {
			for k, v := range de {
				deform[k] = math.Min(1.5, deform[k]+anNum(v)*w)
			}
		}
		if hd := anDoc(look["head"]); hd != nil {
			rollT += anNum(hd["roll_deg"]) * w
			pitchT += anNum(hd["pitch_px"]) * w
			yawT += anNum(hd["yaw"]) * w
			liftT += anNum(hd["lift_px"]) * w
		}
		if eyes := anStr(look["eyes"]); eyes != "" && w > bwEyes {
			bestEyes, bwEyes = eyes, w
		}
		if brows := anStr(look["brows"]); brows != "" && w > bwBrows {
			bestBrows, bwBrows = brows, w
		}
		if mouthRest := anStr(look["mouth_rest"]); mouthRest != "" && w > bwMouth {
			bestMouth, bwMouth = mouthRest, w
		}
	}

	// Speech emphasis bob from the loudness envelope.
	if speaking {
		lv := anClamp(level, 0.0, 1.0)
		a.levelFast += (lv - a.levelFast) * 0.5
		a.levelSlow += (lv - a.levelSlow) * 0.08
		pitchT += p.bobPx * a.k * math.Max(0.0, a.levelFast-a.levelSlow) * 2.5
	} else {
		a.levelFast *= 0.8
		a.levelSlow *= 0.95
	}

	// Idle sway: two incommensurate sines on roll, a slow drift.
	s1, s2 := p.swayPeriods[0], p.swayPeriods[1]
	rollSway := p.swayRollDeg * (0.6*math.Sin(2*math.Pi*t/s1+a.swayPhase[0]) +
		0.4*math.Sin(2*math.Pi*t/s2+a.swayPhase[1]))
	st.HeadRoll = anClamp(a.roll.step(rollT, dt)+rollSway, -anLimits.Roll, anLimits.Roll)
	st.HeadYaw = anClamp(a.yaw.step(yawT, dt), -anLimits.Yaw, anLimits.Yaw)
	lp := anLimits.Pitch * a.k
	ll := anLimits.Lift * a.k
	st.HeadPitch = anClamp(a.pitch.step(pitchT, dt), -lp, lp)
	st.HeadLift = anClamp(a.lift.step(liftT, dt), -ll, ll)
	dx := p.driftPx * a.k * math.Sin(2*math.Pi*t/p.driftPeriodS+a.swayPhase[2])
	st.Shift = [2]float64{dx, 0.0}
	breathAmp := 1.0
	if speaking {
		breathAmp = p.breathSpeech
	}
	st.Breath = math.Sin(2*math.Pi*t/a.breathPeriod+a.breathPhase) * breathAmp

	// Gaze saccades.
	if a.hasIris {
		if n >= a.nextGaze {
			gr0, gr1 := p.gazeIdle[0], p.gazeIdle[1]
			if speaking {
				gr0, gr1 = p.gazeSpeech[0], p.gazeSpeech[1]
			}
			a.gazeTarget = [2]float64{
				anUniform(r, -gr0, gr0),
				anUniform(r, -gr1, gr1),
			}
			a.nextGaze = a.anFrames(anUniform(r, p.gazeHold[0], p.gazeHold[1]))
		}
		gx := anClamp(a.gazeTarget[0]+gazeAdd[0], -1.0, 1.0)
		gy := anClamp(a.gazeTarget[1]+gazeAdd[1], -1.0, 1.0)
		st.Gaze = [2]float64{a.gx.step(gx, dt), a.gy.step(gy, dt)}
	}

	// Blinks.
	if len(a.blinkSeq) == 0 && n >= a.nextBlink {
		a.blinkSeq = []float64{anBlinkFull[0], anBlinkFull[1], anBlinkFull[2], anBlinkFull[3]}
		if r.Float64() < p.doubleBlink {
			a.blinkSeq = append(a.blinkSeq, 0.0, 0.0)
			a.blinkSeq = append(a.blinkSeq, anBlinkFull[0], anBlinkFull[1], anBlinkFull[2], anBlinkFull[3])
		}
		a.nextBlink = a.anFrames(anUniform(r, p.blinkEvery[0], p.blinkEvery[1]))
	}
	lid := 0.0
	if len(a.blinkSeq) > 0 {
		lid = a.blinkSeq[0]
		a.blinkSeq = a.blinkSeq[1:]
	}
	if blinkSoft {
		lid = math.Max(lid, anBlinkSoft[0])
	}
	st.Eyes = lid
	if bestEyes != "" && bwEyes >= 0.3 {
		st.EyeOpenState = bestEyes
	}
	if bestBrows != "" && bwBrows >= 0.3 {
		st.Brows = bestBrows
	}

	// Mouth: audio while speaking; the expression rest shape otherwise.
	rest := "X"
	if bestMouth != "" && bwMouth >= 0.35 {
		rest = bestMouth
	}
	if speaking {
		if mouth != "X" {
			st.Mouth = mouth
		} else {
			st.Mouth = rest
		}
	} else {
		st.Mouth = rest
	}

	// Secondary hair motion.
	if a.hasHair {
		hx := (st.HeadYaw*6.0 + st.HeadRoll*(math.Pi/180.0)*120.0) * a.k
		hy := st.HeadPitch - st.HeadLift
		a.hairHist = append(a.hairHist, [2]float64{hx, hy})
		lag := int(p.hairLagFrames)
		if len(a.hairHist) > lag+1 {
			a.hairHist = a.hairHist[1:]
		}
		ox, oy := a.hairHist[0][0], a.hairHist[0][1]
		g := p.hairGain
		st.HairLag = [2]float64{g * (ox - hx), g * (oy - hy)}
	}

	// Variant switch / cross-fade.
	for len(a.pending) > 0 && a.pending[0].start <= n {
		s := a.pending[0]
		a.pending = a.pending[1:]
		to, frames := s.to, s.frames
		cur := a.variant
		if a.fade != nil {
			cur = a.fade.to
		}
		if a.fade != nil {
			a.variant = a.fade.to
			a.fade = nil
		}
		if to != cur {
			if frames <= 0 {
				a.variant = to
			} else {
				a.fade = &anFade{from: cur, to: to, start: n, frames: frames}
			}
		}
	}
	if a.fade != nil {
		f := a.fade
		u := float64(n-f.start+1) / float64(f.frames)
		if u >= 1.0 {
			a.variant = f.to
			a.fade = nil
			st.Variant = f.to
		} else {
			st.Variant = f.from
			st.VariantTo = f.to
			st.VariantMix = anSmoothStep(u)
		}
	} else {
		st.Variant = a.variant
	}

	a.Frame++
	return st
}

// -- helpers ------------------------------------------------------------------

func anClamp(x, lo, hi float64) float64 {
	if x < lo {
		return lo
	}
	if x > hi {
		return hi
	}
	return x
}

func anRoundInt(x float64) int { return int(math.RoundToEven(x)) }
