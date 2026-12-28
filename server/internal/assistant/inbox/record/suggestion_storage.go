package record

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// suggestionData lets the standard codec handle the public fields without
// recursively calling InboxSuggestion's storage methods.
type suggestionData InboxSuggestion

// MarshalJSON keeps the private caller beside the draft metadata, before
// the listed-only offers. Older readers ignore these two keys and continue
// to see an empty publisher on a model draft.
func (g InboxSuggestion) MarshalJSON() ([]byte, error) {
	if g.onDemandExtension == "" && g.onDemandExtensionName == "" {
		return json.Marshal(suggestionData(g))
	}
	offers := g.InboxSuggestionOffers
	g.InboxSuggestionOffers = assistantwire.InboxSuggestionOffers{}
	raw, err := json.Marshal(suggestionData(g))
	if err != nil {
		return nil, err
	}
	caller := make(map[string]string, 2)
	if g.onDemandExtension != "" {
		caller["on_demand_extension"] = g.onDemandExtension
	}
	if g.onDemandExtensionName != "" {
		caller["on_demand_extension_name"] = g.onDemandExtensionName
	}
	// Join only objects produced by json.Marshal. A suggestion always has
	// a version, while the offers object may be empty.
	for _, part := range []any{caller, offers} {
		fields, err := json.Marshal(part)
		if err != nil {
			return nil, err
		}
		if len(fields) > 2 {
			raw[len(raw)-1] = ','
			raw = append(raw, fields[1:]...)
		}
	}
	return raw, nil
}

// UnmarshalJSON restores caller attribution for both the current draft and
// the proposals frozen on previous send attempts.
func (g *InboxSuggestion) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, (*suggestionData)(g)); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if id := fields["on_demand_extension"]; id != nil {
		if err := json.Unmarshal(id, &g.onDemandExtension); err != nil {
			return err
		}
	}
	if name := fields["on_demand_extension_name"]; name != nil {
		return json.Unmarshal(name, &g.onDemandExtensionName)
	}
	return nil
}
