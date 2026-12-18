package featurechannel

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Feature is one feature spec/features.yaml registers; its constructors are generated, one per feature.
// The zero Feature is no feature; ParseFeature never makes one.
type Feature struct{ feature string }

// ParseFeature is the registered feature raw names; empty text, or an id spec/features.yaml does not register, is
// invalid.
func ParseFeature(raw string) (out outcome.Of[Feature, Fail]) {
	if parts := featureRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(Feature{feature: raw})
}

// featureRule adds what is wrong with raw as a feature to parts.
func featureRule(parts []fail.Invalid, raw string) []fail.Invalid {
	if strings.TrimSpace(raw) == "" {
		return wrong(parts, false, "featurechannel.feature.empty", "feature")
	}
	registered := slices.ContainsFunc(RegistryAll().registry, func(e Entry) bool { return e.feature.feature == raw })
	return wrong(parts, registered, "featurechannel.feature.unknown", "feature")
}

// Wire is the feature as the wire carries it. Adapters only.
func (x Feature) Wire() string { return x.feature }

// Module is a module as featurechannel knows it. The zero Module is no module; ParseModule never makes one.
type Module struct{ module string }

// ParseModule is the module raw names; empty text is invalid.
func ParseModule(raw string) (out outcome.Of[Module, Fail]) {
	if parts := moduleRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(Module{module: raw})
}

// moduleRule adds what is wrong with raw as a module to parts.
func moduleRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "featurechannel.module.empty", "module")
}

// Wire is the module as the wire carries it. Adapters only.
func (m Module) Wire() string { return m.module }
