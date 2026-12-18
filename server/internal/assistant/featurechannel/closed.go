package featurechannel

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Toggle is a toggle as featurechannel knows it: on or off. The zero Toggle is no toggle; only its constructors make
// one, and Accept raises a defect on it.
type Toggle struct{ toggle uint8 }

// ToggleOn is the on toggle.
func ToggleOn() Toggle { return Toggle{toggle: 1} }

// ToggleOff is the off toggle.
func ToggleOff() Toggle { return Toggle{toggle: 2} }

// ToggleVisitor is told which toggle it is.
type ToggleVisitor interface {
	VisitOn()
	VisitOff()
}

// Accept tells v which toggle it is; the zero Toggle is a defect.
func (x Toggle) Accept(v ToggleVisitor) {
	switch x.toggle {
	case 1:
		v.VisitOn()
	case 2:
		v.VisitOff()
	default:
		defect.Raise("featurechannel.Toggle.Accept", "the zero Toggle")
	}
}

// Channel is a channel as featurechannel knows it: stable, beta or dev. The zero Channel is no channel; only its
// constructors make one, and Accept raises a defect on it.
type Channel struct{ channel uint8 }

// ChannelStable is the stable channel.
func ChannelStable() Channel { return Channel{channel: 1} }

// ChannelBeta is the beta channel.
func ChannelBeta() Channel { return Channel{channel: 2} }

// ChannelDev is the dev channel.
func ChannelDev() Channel { return Channel{channel: 3} }

// ChannelVisitor is told which channel it is.
type ChannelVisitor interface {
	VisitStable()
	VisitBeta()
	VisitDev()
}

// Accept tells v which channel it is; the zero Channel is a defect.
func (c Channel) Accept(v ChannelVisitor) {
	switch c.channel {
	case 1:
		v.VisitStable()
	case 2:
		v.VisitBeta()
	case 3:
		v.VisitDev()
	default:
		defect.Raise("featurechannel.Channel.Accept", "the zero Channel")
	}
}

// Source is a source as featurechannel knows it: lock, dependency, override, filedefault, channel or removed.
// The zero Source is no source; only its constructors make one, and Accept raises a defect on it.
type Source struct{ source uint8 }

// SourceLock is the lock source.
func SourceLock() Source { return Source{source: 1} }

// SourceDependency is the dependency source.
func SourceDependency() Source { return Source{source: 2} }

// SourceOverride is the override source.
func SourceOverride() Source { return Source{source: 3} }

// SourceFiledefault is the filedefault source.
func SourceFiledefault() Source { return Source{source: 4} }

// SourceChannel is the channel source.
func SourceChannel() Source { return Source{source: 5} }

// SourceRemoved is the removed source.
func SourceRemoved() Source { return Source{source: 6} }

// SourceVisitor is told which source it is.
type SourceVisitor interface {
	VisitLock()
	VisitDependency()
	VisitOverride()
	VisitFiledefault()
	VisitChannel()
	VisitRemoved()
}

// Accept tells v which source it is; the zero Source is a defect.
func (x Source) Accept(v SourceVisitor) {
	switch x.source {
	case 1:
		v.VisitLock()
	case 2:
		v.VisitDependency()
	case 3:
		v.VisitOverride()
	case 4:
		v.VisitFiledefault()
	case 5:
		v.VisitChannel()
	case 6:
		v.VisitRemoved()
	default:
		defect.Raise("featurechannel.Source.Accept", "the zero Source")
	}
}

// Stage is a stage as featurechannel knows it: dev, beta, stable, deprecated or removed. The zero Stage is nil; only
// its constructors make one.
type Stage interface {
	Accept(v StageVisitor)
	stage()
}

// StageVisitor is told which stage it is, with what it holds.
type StageVisitor interface {
	VisitDev()
	VisitBeta()
	VisitStable()
	VisitDeprecated()
	VisitRemoved(graduated Toggle)
}

// stageDev is the dev stage.
type stageDev struct{}

// stageBeta is the beta stage.
type stageBeta struct{}

// stageStable is the stable stage.
type stageStable struct{}

// stageDeprecated is the deprecated stage.
type stageDeprecated struct{}

// stageRemoved is the removed stage, with its graduated.
type stageRemoved struct{ graduated Toggle }

// StageDev is the dev stage.
func StageDev() Stage { return stageDev{} }

// StageBeta is the beta stage.
func StageBeta() Stage { return stageBeta{} }

// StageStable is the stable stage.
func StageStable() Stage { return stageStable{} }

// StageDeprecated is the deprecated stage.
func StageDeprecated() Stage { return stageDeprecated{} }

// StageRemoved is the removed stage with its graduated; no graduated is a defect.
func StageRemoved(graduated Toggle) Stage {
	var noToggle Toggle
	if graduated == noToggle {
		defect.Raise("featurechannel.StageRemoved", "the zero Toggle")
	}
	return stageRemoved{graduated: graduated}
}

func (stageDev) Accept(v StageVisitor)        { v.VisitDev() }
func (stageBeta) Accept(v StageVisitor)       { v.VisitBeta() }
func (stageStable) Accept(v StageVisitor)     { v.VisitStable() }
func (stageDeprecated) Accept(v StageVisitor) { v.VisitDeprecated() }
func (x stageRemoved) Accept(v StageVisitor)  { v.VisitRemoved(x.graduated) }
func (stageDev) stage()                       {}
func (stageBeta) stage()                      {}
func (stageStable) stage()                    {}
func (stageDeprecated) stage()                {}
func (stageRemoved) stage()                   {}
