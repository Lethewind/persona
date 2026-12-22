package models

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ParseModelGroupValue decodes the persona_settings value for a model group that accepts the sparse object form
// (the four background groups, the Lark /agent and private-chat guest purposes). It accepts a bare provider ID
// string, null (clear the override), or one JSON object with only provider/model/effort. label names the purpose in
// error text. The root settings binding forwards the parsed patch to the shared model-group edit path.
func ParseModelGroupValue(v json.RawMessage, label string) (ModelPatch, error) {
	trimmed := bytes.TrimSpace(v)
	if len(trimmed) == 0 {
		return ModelPatch{}, errors.New(`value must be a provider ID, null, or {"provider"?, "model"?, "effort"?}`)
	}
	var patch ModelPatch
	switch trimmed[0] {
	case '"':
		providerID, err := ModelGroupProviderValue(v)
		if err != nil {
			return ModelPatch{}, err
		}
		raw, _ := json.Marshal(providerID)
		patch.Provider = raw
	case '{':
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&patch); err != nil {
			return ModelPatch{}, fmt.Errorf("invalid %s model value: %w", label, err)
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			return ModelPatch{}, errors.New(label + " model value must be one JSON object")
		}
		if patch.Revision != nil {
			return ModelPatch{}, errors.New("revision is read from the current setting; read it again and retry")
		}
		if patch.PermissionMode != nil || patch.ConfigDir != nil || patch.Runtime != nil || patch.Orchestrator != nil || patch.Candidates != nil || patch.Fallbacks != nil {
			return ModelPatch{}, errors.New("only provider, model and effort belong in this value; use Model Settings for permissions and other options")
		}
	case 'n':
		if !bytes.Equal(trimmed, []byte("null")) {
			return ModelPatch{}, errors.New("invalid " + label + " model value")
		}
		patch.Provider, patch.Model, patch.Effort = json.RawMessage("null"), json.RawMessage("null"), json.RawMessage("null")
	default:
		return ModelPatch{}, errors.New(`value must be a provider ID, null, or {"provider"?, "model"?, "effort"?}`)
	}
	return patch, nil
}
