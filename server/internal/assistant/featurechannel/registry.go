package featurechannel

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// Entry is one registered feature: which feature it is, its stage, and the features and modules it needs on.
// The zero Entry is no feature; NewEntry never makes one, and Registry.With raises a defect on it.
type Entry struct {
	feature Feature
	stage   Stage
	needs   []Feature
	modules []Module
}

// NewEntry is feature f at stage s, needing nothing else on; a zero part is a defect.
func NewEntry(f Feature, s Stage) Entry {
	var noFeature Feature
	if f == noFeature {
		defect.Raise("featurechannel.NewEntry", "the zero Feature")
	}
	if s == nil {
		defect.Raise("featurechannel.NewEntry", "the zero Stage")
	}
	return Entry{feature: f, stage: s}
}

// Needing is e that also needs feature f on; the zero Feature is a defect.
func (e Entry) Needing(f Feature) Entry {
	var noFeature Feature
	if f == noFeature {
		defect.Raise("featurechannel.Entry.Needing", "the zero Feature")
	}
	e.needs = append(slices.Clone(e.needs), f)
	return e
}

// NeedingModule is e that also needs module m on; the zero Module is a defect.
func (e Entry) NeedingModule(m Module) Entry {
	var noModule Module
	if m == noModule {
		defect.Raise("featurechannel.Entry.NeedingModule", "the zero Module")
	}
	e.modules = append(slices.Clone(e.modules), m)
	return e
}

// Registry is every registered feature, in the order they were added. The zero Registry is a registry of no feature.
type Registry struct{ registry []Entry }

// With is r with e added after the others; the zero Entry, or a feature r already holds, is a defect.
func (r Registry) With(e Entry) Registry {
	var noFeature Feature
	if e.feature == noFeature {
		defect.Raise("featurechannel.Registry.With", "the zero Entry")
	}
	if slices.ContainsFunc(r.registry, func(x Entry) bool { return x.feature == e.feature }) {
		defect.Raise("featurechannel.Registry.With", "a feature the registry already holds: "+e.feature.feature)
	}
	r.registry = append(slices.Clone(r.registry), e)
	return r
}

// entry is the entry for feature f, and whether r holds one.
func (r Registry) entry(f Feature) (Entry, bool) {
	for _, e := range r.registry {
		if e.feature == f {
			return e, true
		}
	}
	return Entry{}, false
}
