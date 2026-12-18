package featurechannel

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// Features is what every registered feature is for one manager, in the registry's order.
// The zero Features is no answer at all, and On raises a defect on it.
type Features struct{ features []decided }

// decided is one feature's answer: its stage, whether it is on and where that came from.
type decided struct {
	feature Feature
	stage   Stage
	on      Toggle
	from    Source
}

// FeaturesVisitor is told every feature in the registry's order: which it is, its stage, whether it is on and where
// that came from.
type FeaturesVisitor interface {
	VisitFeature(f Feature, stage Stage, on Toggle, from Source)
}

// Accept tells v every feature, in the registry's order.
func (fs Features) Accept(v FeaturesVisitor) {
	for _, d := range fs.features {
		v.VisitFeature(d.feature, d.stage, d.on, d.from)
	}
}

// On says whether feature f is on; a feature the registry did not hold is a defect.
func (fs Features) On(f Feature) bool {
	if !answered(fs.features, f) {
		defect.Raise("featurechannel.Features.On", "a feature the registry does not hold: "+f.feature)
	}
	return answer(fs.features, f).on == ToggleOn()
}

// Decide is what every feature in r is for a manager that said c. Each feature is decided in this order, the first
// that applies winning: a removed feature keeps the value it graduated with; a lock; a module the manager does not run,
// or a needed feature that is off, turns it off; the owner's explicit choice; a manager.json default; and last the
// channel, which turns on stable and deprecated features on every channel, beta features on beta and dev, and dev
// features on dev only. The zero Choices, a needed feature r does not hold and a cycle of needs are defects.
func Decide(r Registry, c Choices) Features {
	if c.channel == (Channel{}) {
		defect.Raise("featurechannel.Decide", "the zero Choices")
	}
	var done []decided
	for _, e := range r.registry {
		done = settle(r, c, e.feature, done, nil)
	}
	out := make([]decided, 0, len(r.registry))
	for _, e := range r.registry {
		out = append(out, answer(done, e.feature))
	}
	return Features{features: out}
}

// settle is done with feature f decided too, after every feature f needs; chain is the features being settled on the
// way to f, so a cycle of needs is caught.
func settle(r Registry, c Choices, f Feature, done []decided, chain []Feature) []decided {
	if answered(done, f) {
		return done
	}
	if slices.Contains(chain, f) {
		defect.Raise("featurechannel.Decide", "a cycle of needs through "+f.feature)
	}
	e, ok := r.entry(f)
	if !ok {
		defect.Raise("featurechannel.Decide", "a needed feature the registry does not hold: "+f.feature)
	}
	next := append(slices.Clone(chain), f)
	for _, n := range e.needs {
		done = settle(r, c, n, done, next)
	}
	return append(done, decide(e, c, done))
}

// decide is entry e's answer for choices c, once done holds every feature e needs.
func decide(e Entry, c Choices, done []decided) decided {
	d := decided{feature: e.feature, stage: e.stage}
	if removed, ok := e.stage.(stageRemoved); ok {
		d.on, d.from = removed.graduated, SourceRemoved()
		return d
	}
	if t, ok := c.said(e.feature, SourceLock()); ok {
		d.on, d.from = t, SourceLock()
		return d
	}
	if !met(e, c, done) {
		d.on, d.from = ToggleOff(), SourceDependency()
		return d
	}
	for _, s := range []Source{SourceOverride(), SourceFiledefault()} {
		if t, ok := c.said(e.feature, s); ok {
			d.on, d.from = t, s
			return d
		}
	}
	d.on, d.from = ToggleOff(), SourceChannel()
	if opens(c.channel, e.stage) {
		d.on = ToggleOn()
	}
	return d
}

// met says whether the manager runs every module e needs and every feature e needs is on.
func met(e Entry, c Choices, done []decided) bool {
	for _, m := range e.modules {
		if !c.runs(m) {
			return false
		}
	}
	for _, n := range e.needs {
		if answer(done, n).on != ToggleOn() {
			return false
		}
	}
	return true
}

// opens says whether channel c turns on a feature at stage s: stable and deprecated on every channel, beta on beta and
// dev, dev on dev only.
func opens(c Channel, s Stage) bool {
	switch s.(type) {
	case stageDev:
		return c == ChannelDev()
	case stageBeta:
		return c == ChannelBeta() || c == ChannelDev()
	case stageStable, stageDeprecated:
		return true
	}
	defect.Raise("featurechannel.Decide", "a stage the channel rule does not know")
	return false
}

// answered says whether ds holds feature f's answer.
func answered(ds []decided, f Feature) bool {
	return slices.ContainsFunc(ds, func(d decided) bool { return d.feature == f })
}

// answer is feature f's answer in ds; callers ask answered first, or know ds holds it.
func answer(ds []decided, f Feature) decided {
	return ds[slices.IndexFunc(ds, func(d decided) bool { return d.feature == f })]
}
