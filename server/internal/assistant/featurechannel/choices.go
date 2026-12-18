package featurechannel

import (
	"slices"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
)

// Choices is what one manager says about its features: its channel, the modules it runs, and per feature any lock, the
// owner's explicit choice and a manager.json default. A later word of the same kind about the same feature replaces
// the earlier one. The zero Choices is no channel; NewChoices never makes one, and Decide raises a defect on it.
type Choices struct {
	channel Channel
	modules []Module
	picks   []pick
}

// pick is one word about one feature: a lock, an explicit choice or a manager.json default, and its value.
type pick struct {
	feature Feature
	source  Source
	toggle  Toggle
}

// NewChoices is a manager on channel c that runs no module and has said nothing about any feature; the zero Channel is
// a defect.
func NewChoices(c Channel) Choices {
	if c == (Channel{}) {
		defect.Raise("featurechannel.NewChoices", "the zero Channel")
	}
	return Choices{channel: c}
}

// WithModule is c running module m too; the zero Module is a defect.
func (c Choices) WithModule(m Module) Choices {
	if m == (Module{}) {
		defect.Raise("featurechannel.Choices.WithModule", "the zero Module")
	}
	c.modules = append(slices.Clone(c.modules), m)
	return c
}

// WithLock is c with feature f locked to t, from manager.json or the environment: it wins over everything but removal.
func (c Choices) WithLock(f Feature, t Toggle) Choices {
	return c.with("featurechannel.Choices.WithLock", pick{feature: f, source: SourceLock(), toggle: t})
}

// WithOverride is c with the owner's explicit choice t for feature f.
func (c Choices) WithOverride(f Feature, t Toggle) Choices {
	return c.with("featurechannel.Choices.WithOverride", pick{feature: f, source: SourceOverride(), toggle: t})
}

// WithFileDefault is c with manager.json's value t for feature f, used only while the owner has not chosen.
func (c Choices) WithFileDefault(f Feature, t Toggle) Choices {
	return c.with("featurechannel.Choices.WithFileDefault", pick{feature: f, source: SourceFiledefault(), toggle: t})
}

// with is c with p added; a zero feature or toggle in p is a defect named for op.
func (c Choices) with(op string, p pick) Choices {
	if p.feature == (Feature{}) {
		defect.Raise(op, "the zero Feature")
	}
	if p.toggle == (Toggle{}) {
		defect.Raise(op, "the zero Toggle")
	}
	c.picks = append(slices.Clone(c.picks), p)
	return c
}

// said is the latest word of kind s about feature f, and whether there is one.
func (c Choices) said(f Feature, s Source) (Toggle, bool) {
	for i := len(c.picks) - 1; i >= 0; i-- {
		if p := c.picks[i]; p.feature == f && p.source == s {
			return p.toggle, true
		}
	}
	return Toggle{}, false
}

// runs says whether the manager runs module m.
func (c Choices) runs(m Module) bool { return slices.Contains(c.modules, m) }
