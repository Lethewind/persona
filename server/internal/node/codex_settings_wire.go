package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

// codexSettingsWire projects codexhome's setting views onto the shared agent
// settings record the app already decodes for Claude, Codex, Grok and Agy.
func codexSettingsWire(home string) ([]ClaudeSetting, error) {
	views, err := codexhome.ReadSettings(home)
	if err != nil {
		return nil, err
	}
	out := make([]ClaudeSetting, len(views))
	for i, s := range views {
		out[i] = ClaudeSetting{
			Key:          s.Key(),
			Title:        s.Title(),
			Detail:       s.Detail(),
			Type:         s.Type(),
			Options:      s.Options(),
			Default:      s.Default(),
			Value:        s.Value(),
			IgnoredValue: s.IgnoredValue(),
		}
	}
	return out, nil
}
