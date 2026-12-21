// Package modelprose renders the catalog description shared by model-group settings.
//
//persona:layer library
package modelprose

// CatalogProse is the catalog description of a model group setting named label: what get, set and test do
// and the values set takes. larkStyle groups take an object and inherit the conversation defaults; canFollow groups
// accept null to follow their default.
func CatalogProse(label string, larkStyle, canFollow bool) (about, value string) {
	value = "provider ID string from get's purpose.provider_ids (set and test)"
	if larkStyle {
		about = "model and thinking effort for " + label + " conversations; get returns the effective binding, override, revision and valid provider IDs; set waits for phone approval and writes the same record as Settings › Model configuration › " + label + "; empty provider/model/effort inherit the conversation defaults; test makes one bounded connection request and saves nothing"
		value = `{"provider": provider ID from purpose.provider_ids, "model": model id or null, "effort": effort or null}; only fields to change, or null to clear the whole override and inherit; a provider ID string is also accepted and clears that provider's old model/effort/permission mode`
		return about, value
	}
	about = "provider, model and thinking effort for this background model group; get returns the effective provider, model, effort and revision plus valid provider IDs and advertised models/efforts; set waits for phone approval, a provider change clears the old provider's model, effort and permission mode, and an object tunes model/effort on the current provider; test makes one bounded connection request and saves no model-group setting"
	value += ", or " + `{"provider"?: provider ID from purpose.provider_ids, "model"?: model id from the provider's models list, "effort"?: effort supported by that model}` + "; only fields to change; a provider ID string clears that provider's old model/effort/permission mode"
	if canFollow {
		value += "; set also accepts null to clear this group's override and follow its default"
	}
	return about, value
}
