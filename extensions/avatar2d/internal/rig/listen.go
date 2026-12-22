package rig

// Listen is how readily a character reacts with a motion while the user
// speaks (avatar controls listen.v1), from the pack's optional listen object.
type Listen struct {
	// Temperament is "quiet" or "lively".
	Temperament string
	// React is the chance in [0, 1] that a motion is shown.
	React float64
	// IntensityMax in [0.1, 1] caps a motion's intensity.
	IntensityMax float64
}

// listenTemperaments are the defaults of each temperament. A pack without a
// listen object is quiet: a character that reacts to every sentence looks
// restless, one that reacts to half of them attentive.
var listenTemperaments = map[string]Listen{
	"quiet":  {Temperament: "quiet", React: 0.5, IntensityMax: 0.45},
	"lively": {Temperament: "lively", React: 1, IntensityMax: 0.85},
}

// Listen returns the pack's listening temperament with its defaults filled
// in.
func (p *Pack) Listen() Listen {
	l := listenTemperaments["quiet"]
	d, _ := p.Spec["listen"].(Doc)
	if t, ok := listenTemperaments[anStr(d["temperament"])]; ok {
		l = t
	}
	if r, ok := d["react"].(float64); ok {
		l.React = r
	}
	if c, ok := d["intensity_max"].(float64); ok {
		l.IntensityMax = c
	}
	return l
}
