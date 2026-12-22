// Package listen turns the listen.v1 motions a voice call sends while the
// user speaks into animator expressions: it parses and corrects a motion,
// caps it to the character's temperament, filters repeats and, for a quiet
// character, part of them, and compiles what is left to the avatar controls
// v1 expressions the pack supports.
//
// Everything here is pure: the caller passes the time, the pack's
// expressions and its temperament, and Filter takes its random source as a
// field, so the same inputs always give the same answer.
package listen

import (
	"encoding/json"
	"errors"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// Extension is the name an engine declares in its controls to receive
// persona.avatar.motion.
const Extension = "listen.v1"

// Answers to a motion that is not valid. The text is the wire error code.
var (
	ErrBadRequest    = errors.New("bad_request")
	ErrUnknownMotion = errors.New("unknown_motion")
)

// Reasons for a valid motion that is not shown.
const (
	Cooldown    = "cooldown"
	Gated       = "gated"
	Unsupported = "unsupported"
)

const (
	// CooldownPeriod keeps the same motion from repeating in a session.
	CooldownPeriod = 4 * time.Second
	// MinIntensity and the temperament's IntensityMax bound a motion's
	// intensity before the compile table scales it.
	MinIntensity = 0.1
	// DefaultIntensity is used when a motion has none.
	DefaultIntensity = 0.6
	// MinDurationMS and MaxDurationMS bound a motion's duration.
	MinDurationMS = 300
	MaxDurationMS = 5000
	// The second nod of head.double_nod starts this much after the first.
	doubleNodGapMS = 400
	// The animator's own default nod.
	nodDefaultMS = 800
)

// Channels lists the vocabulary: each channel with its actions in order.
var Channels = []struct {
	Name    string
	Actions []string
}{
	{"face", []string{"neutral", "soft_smile", "smile", "surprised", "eyes_wide", "thinking", "concerned", "shy"}},
	{"head", []string{"nod", "double_nod", "shake_soft", "tilt_left", "tilt_right", "lean_in", "pull_back", "look_down"}},
	{"gaze", []string{"center", "avert_up_right", "avert_up_left", "avert_down", "avert_side", "glance_away"}},
	{"blink", []string{"blink", "slow_blink"}},
	{"gesture", []string{"hand_chin", "wave_soft", "hands_clasp", "shrug_soft"}},
}

// aliases fixes known mistakes of the model that picks the motions before
// any other correction, keyed and valued by "channel.action".
var aliases = map[string]string{
	"gaze.look_down":  "gaze.avert_down",
	"gaze.down":       "gaze.avert_down",
	"head.avert_down": "gaze.avert_down",
}

func known(channel, action string) bool {
	for _, c := range Channels {
		if c.Name == channel {
			return slices.Contains(c.Actions, action)
		}
	}
	return false
}

// Correct maps a channel and action, trimmed and lower-cased, onto the
// vocabulary: first through the alias table, then as they are, then by
// moving an action that is not in its channel (or whose channel is unknown)
// to the only channel that has it. ok is false when none of these applies.
func Correct(channel, action string) (string, string, bool) {
	channel = strings.ToLower(strings.TrimSpace(channel))
	action = strings.ToLower(strings.TrimSpace(action))
	if to, found := aliases[channel+"."+action]; found {
		channel, action, _ = strings.Cut(to, ".")
		return channel, action, true
	}
	if known(channel, action) {
		return channel, action, true
	}
	var home []string
	for _, c := range Channels {
		if slices.Contains(c.Actions, action) {
			home = append(home, c.Name)
		}
	}
	if len(home) != 1 {
		return "", "", false
	}
	return home[0], action, true
}

// Motion is one corrected persona.avatar.motion request.
type Motion struct {
	Channel, Action string
	// Intensity as sent (DefaultIntensity when missing); Filter caps it.
	Intensity float64
	// DurationMS within [MinDurationMS, MaxDurationMS], or -1 for the
	// animator's default.
	DurationMS int
}

// Key names the motion for the cooldown.
func (m Motion) Key() string { return m.Channel + "." + m.Action }

// Parse reads a motion payload: {"channel", "action", "intensity",
// "duration_ms", "source"}. A payload that is not an object or has no
// channel or action is ErrBadRequest; a channel and action that cannot be
// corrected onto the vocabulary is ErrUnknownMotion.
func Parse(payload []byte) (Motion, error) {
	var in struct {
		Channel, Action string
		Intensity       *float64
		Duration        *float64 `json:"duration_ms"`
	}
	if json.Unmarshal(payload, &in) != nil || strings.TrimSpace(in.Channel) == "" || strings.TrimSpace(in.Action) == "" {
		return Motion{}, ErrBadRequest
	}
	channel, action, ok := Correct(in.Channel, in.Action)
	if !ok {
		return Motion{}, ErrUnknownMotion
	}
	m := Motion{Channel: channel, Action: action, Intensity: DefaultIntensity, DurationMS: -1}
	if in.Intensity != nil {
		m.Intensity = *in.Intensity
	}
	if in.Duration != nil {
		m.DurationMS = int(min(MaxDurationMS, max(MinDurationMS, math.Round(*in.Duration))))
	}
	return m, nil
}

// Rules is how readily a character reacts, from its pack's temperament.
type Rules struct {
	// React is the chance in [0, 1] that a motion past the cooldown is shown.
	React float64
	// IntensityMax caps a motion's intensity, in [MinIntensity, 1].
	IntensityMax float64
}

// Step is one animator expression of a compiled motion.
type Step struct {
	// Expression is an avatar controls v1 expression, or "neutral", which
	// releases every expression.
	Expression string
	// Direction is "left" or "right" for tilt, otherwise empty.
	Direction string
	Intensity float64
	// DurationMS is -1 for the animator's default.
	DurationMS int
	// OffsetMS delays the step after the frame that receives it.
	OffsetMS int
}

type candidate struct {
	expression, direction string
	scale                 float64
}

// table lists, for each motion, the expressions that can show it, best
// first. Compile takes the first one the pack supports. A motion with no
// entry (gaze.center) has nothing to show.
var table = map[string][]candidate{
	"face.neutral":    {{"neutral", "", 1}},
	"face.soft_smile": {{"smile", "", .55}},
	"face.smile":      {{"smile", "", 1}},
	"face.surprised":  {{"surprised", "", 1}, {"eyes_wide", "", .9}},
	"face.eyes_wide":  {{"eyes_wide", "", 1}, {"surprised", "", .8}},
	"face.thinking":   {{"thinking", "", 1}, {"tilt", "left", .5}},
	"face.concerned":  {{"thinking", "", .5}, {"tilt", "left", .4}},
	"face.shy":        {{"smile", "", .4}, {"tilt", "right", .4}},

	"head.nod":        {{"nod", "", 1}},
	"head.double_nod": {{"nod", "", 1}},
	"head.shake_soft": {{"tilt", "left", .45}},
	"head.tilt_left":  {{"tilt", "left", 1}},
	"head.tilt_right": {{"tilt", "right", 1}},
	"head.lean_in":    {{"nod", "", .45}},
	"head.pull_back":  {{"surprised", "", .45}},
	"head.look_down":  {{"thinking", "", .4}},

	"gaze.avert_up_right": {{"thinking", "", .6}},
	"gaze.avert_up_left":  {{"thinking", "", .6}},
	"gaze.avert_down":     {{"thinking", "", .4}},
	"gaze.avert_side":     {{"thinking", "", .5}},
	"gaze.glance_away":    {{"thinking", "", .45}},

	"blink.blink":      {{"blink", "", 1}},
	"blink.slow_blink": {{"blink", "", 1}},

	"gesture.hand_chin":   {{"thinking", "", .75}},
	"gesture.wave_soft":   {{"smile", "", .7}, {"nod", "", .5}},
	"gesture.hands_clasp": {{"nod", "", .4}},
	"gesture.shrug_soft":  {{"tilt", "right", .65}},
}

// Compile maps a motion to the animator steps that show it with the
// expressions a pack supports ("neutral" always is). intensity is the capped
// intensity, which the chosen expression's scale multiplies. The result is
// nil when the pack can show none of the motion's candidates.
func Compile(m Motion, intensity float64, supported []string) []Step {
	for _, c := range table[m.Key()] {
		if c.expression != "neutral" && !slices.Contains(supported, c.expression) {
			continue
		}
		s := Step{Expression: c.expression, Direction: c.direction, Intensity: intensity * c.scale, DurationMS: m.DurationMS}
		switch {
		case c.expression == "blink":
			s.DurationMS = -1
		case m.Key() == "head.double_nod":
			// The first nod ends as the second starts, so scheduling the
			// second does not cut the first short.
			total := m.DurationMS
			if total < 0 {
				total = nodDefaultMS
			}
			first := s
			first.DurationMS = doubleNodGapMS
			s.OffsetMS = doubleNodGapMS
			s.DurationMS = max(doubleNodGapMS, total-doubleNodGapMS)
			return []Step{first, s}
		}
		return []Step{s}
	}
	return nil
}

// Decision is what Filter decided about one motion.
type Decision struct {
	Shown bool
	// Reason is Cooldown, Gated or Unsupported when not shown.
	Reason string
	// Steps to queue when shown.
	Steps []Step
}

// Filter holds one session's cooldowns. The zero value is ready to use. It
// is not safe for concurrent use: the caller serializes Decide and Commit.
type Filter struct {
	// Rand returns a number in [0, 1) for the gate; nil uses math/rand/v2.
	Rand func() float64
	last map[string]time.Time
}

// Decide filters a corrected motion at now: a motion the pack cannot show at
// all is Unsupported; then the same motion shown less than CooldownPeriod
// ago is on Cooldown; then a motion is shown with probability r.React and
// otherwise Gated. A shown motion carries its steps with the intensity
// capped to [MinIntensity, r.IntensityMax]. Decide changes no cooldown:
// call Commit once the steps are queued.
func (f *Filter) Decide(m Motion, now time.Time, r Rules, supported []string) Decision {
	limit := min(1, max(MinIntensity, r.IntensityMax))
	steps := Compile(m, min(limit, max(MinIntensity, m.Intensity)), supported)
	if steps == nil {
		return Decision{Reason: Unsupported}
	}
	if t, ok := f.last[m.Key()]; ok && now.Sub(t) < CooldownPeriod {
		return Decision{Reason: Cooldown}
	}
	if !f.pass(r.React) {
		return Decision{Reason: Gated}
	}
	return Decision{Shown: true, Steps: steps}
}

func (f *Filter) pass(react float64) bool {
	if react >= 1 {
		return true
	}
	if !(react > 0) {
		return false
	}
	draw := f.Rand
	if draw == nil {
		draw = rand.Float64
	}
	return draw() < react
}

// Commit starts the motion's cooldown at now, once it is shown.
func (f *Filter) Commit(m Motion, now time.Time) {
	if f.last == nil {
		f.last = map[string]time.Time{}
	}
	f.last[m.Key()] = now
}
