package featurechanneladapt

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// managerField is one manager setting that stores the owner's choice for a feature.
type managerField struct {
	name    string
	feature featurechannel.Feature
}

// retiredSettingNames are setting keys this version still decodes from stored profile JSON (and old
// clients may still send) but that no longer back a registered feature choice. Their feature was
// removed, graduated to the default or withdrawn, so the key is ignored by the decision rather than
// reported as settings/spec drift. Keep this set explicit: any other leftover name still means the
// settings and spec/features.yaml disagree (#35466, Phase 3B of #28869; todo_detail_layout #36568).
var retiredSettingNames = map[string]struct{}{
	"hide_leader_view_bar": {},
	"todo_detail_layout":   {},
}

// FromSettings is what every registered feature is for a manager on channel c that runs modules, whose owner chose
// the Labs choices in labs and the settings in r, and which keeps the previous behaviors r lists (an id this version
// does not register is passed over). A field that stores no registered feature's choice, or a feature
// managerFields lists that neither holds, is a defect: the manager's settings and spec/features.yaml disagree.
func FromSettings(c featurechannel.Channel, labs assistantwire.UILabs, r Record,
	modules ...featurechannel.Module) featurechannel.Features {
	all := choicesByName(labs, r)
	choices := featurechannel.NewChoices(c)
	for _, m := range modules {
		choices = choices.WithModule(m)
	}
	for _, id := range r.FeatureKeptPrevious {
		if f, failed := outcome.Unpack(FeatureFromWire(id)); failed == nil {
			choices = choices.WithKeptPrevious(f)
		}
	}
	for _, field := range managerFields() {
		choice, held := all[field.name]
		if !held {
			defect.Raise("featurechanneladapt.FromSettings", "no setting for the feature stored in "+field.name)
		}
		if choice != nil {
			choices = choices.WithOverride(field.feature, toggle(*choice))
		}
		delete(all, field.name)
	}
	// Auxiliary Labs choices refine a registered feature but are not feature choices, so they never drive the registry.
	for name := range auxiliaryLabFields {
		delete(all, name)
	}
	for name := range all {
		if _, retired := retiredSettingNames[name]; retired {
			continue
		}
		defect.Raise("featurechanneladapt.FromSettings", "a setting that stores no registered feature's choice: "+name)
	}
	return featurechannel.Decide(featurechannel.RegistryAll(), choices)
}

// choicesByName is every choice labs and r hold, by the setting's name; a name both hold is a defect.
func choicesByName(labs assistantwire.UILabs, r Record) map[string]*bool {
	all := labsByName(labs)
	for name, choice := range r.fields() {
		if _, twice := all[name]; twice {
			defect.Raise("featurechanneladapt.FromSettings", "a setting given twice: "+name)
		}
		all[name] = choice
	}
	return all
}

// labsByName is every Labs choice in labs, by its name.
func labsByName(labs assistantwire.UILabs) map[string]*bool {
	raw, err := json.Marshal(labs)
	if err != nil {
		defect.Raise("featurechanneladapt.FromSettings", "the Labs choices do not encode: "+err.Error())
	}
	all := map[string]*bool{}
	if err := json.Unmarshal(raw, &all); err != nil {
		defect.Raise("featurechanneladapt.FromSettings", "the Labs choices do not decode: "+err.Error())
	}
	return all
}

// toggle is on for true and off for false.
func toggle(on bool) featurechannel.Toggle {
	if on {
		return featurechannel.ToggleOn()
	}
	return featurechannel.ToggleOff()
}

// auxiliaryLabFields lists UILabs choices that refine a registered feature but are not feature choices; they still
// round-trip through the profile and persona_settings, just not the channel registry.
var auxiliaryLabFields = map[string]struct{}{"sidebar_derived_click_popover": {}}
