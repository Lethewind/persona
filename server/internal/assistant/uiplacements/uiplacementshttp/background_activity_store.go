package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
)

// backgroundActivityProfileKey is the settings row the canonical assistant profile lives in. It mirrors
// settings.ProfileKey ("assistant"); the row value is a flat JSON object (the settings Preserving codec merges unknown
// members at the top level), so the bridge can merge one field without rewriting the profile domain.
const backgroundActivityProfileKey = "assistant"

// NewStoreBackgroundActivityBridge connects the background-activity leaf to the canonical fold bool through the same
// generic settings Store seam the placement rows already use. The read is the fresh stored profile; the write is an
// atomic row-locked JSON merge of only main_background_folded, preserving every sibling and future member.
//
// afterChange is the composition root's settings-changed hook (Service.settingsChanged). It expires the in-process
// profile cache and broadcasts the change, so fold decisions and every client read-back converge immediately after a
// PATCH. The bridge's own mutex serializes concurrent workbench toggles; the store transaction serializes them across
// processes. The function-ported NewBackgroundActivityBridge remains available for tests and alternate compositions.
func NewStoreBackgroundActivityBridge(store func() Store, afterChange func(context.Context)) *BackgroundActivityBridge {
	read := func(ctx context.Context) (bool, error) {
		if store == nil {
			return true, nil
		}
		var raw json.RawMessage
		ok, err := store().Setting(ctx, backgroundActivityProfileKey, &raw)
		if err != nil {
			return true, err
		}
		if !ok {
			return true, nil
		}
		return BackgroundFoldedFromProfileJSON(raw), nil
	}
	write := func(ctx context.Context, folded bool) error {
		if store == nil || store() == nil {
			return errors.New("no settings store for background activity")
		}
		if _, err := store().UpdateSetting(ctx, backgroundActivityProfileKey, func(current json.RawMessage) (json.RawMessage, error) {
			return mergeBackgroundActivityFold(current, folded)
		}); err != nil {
			return err
		}
		if afterChange != nil {
			afterChange(ctx)
		}
		return nil
	}
	return NewBackgroundActivityBridge(read, write)
}

// mergeBackgroundActivityFold returns the profile JSON with main_background_folded set to folded. A missing, null or
// non-object current row starts from an empty object; every other member is preserved byte-for-byte as raw JSON.
func mergeBackgroundActivityFold(current json.RawMessage, folded bool) (json.RawMessage, error) {
	members := map[string]json.RawMessage{}
	if len(current) > 0 {
		if err := json.Unmarshal(current, &members); err != nil {
			return nil, err
		}
	}
	// A literal JSON null unmarshals into a nil map even though it was allocated above; writing a key to it panics.
	// Treat null exactly like a missing row and start from an empty object.
	if members == nil {
		members = map[string]json.RawMessage{}
	}
	value, err := json.Marshal(folded)
	if err != nil {
		return nil, err
	}
	members["main_background_folded"] = value
	return json.Marshal(members)
}
