package featurechanneladapt

import (
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// FeatureFromWire is the registered feature a wire or settings id names; one spec/features.yaml does not register
// fails with featurechannel's failure.
func FeatureFromWire(id string) outcome.Of[featurechannel.Feature, featurechannel.Fail] {
	return featurechannel.ParseFeature(id)
}

// ModuleFromWire is the module a module id names; an empty id fails with featurechannel's failure.
func ModuleFromWire(id string) outcome.Of[featurechannel.Module, featurechannel.Fail] {
	return featurechannel.ParseModule(id)
}

// ChannelFromWire is the channel a wire or settings value names: "stable", "beta" or "dev". Anything else, such as a
// channel a newer version wrote, is none, and the caller decides what that means.
func ChannelFromWire(value string) opt.Option[featurechannel.Channel] {
	switch value {
	case "stable":
		return opt.Some(featurechannel.ChannelStable())
	case "beta":
		return opt.Some(featurechannel.ChannelBeta())
	case "dev":
		return opt.Some(featurechannel.ChannelDev())
	}
	return opt.None[featurechannel.Channel]()
}

// Log is f for a log line, and only for one.
func Log(f featurechannel.Feature) string { return f.Wire() }
