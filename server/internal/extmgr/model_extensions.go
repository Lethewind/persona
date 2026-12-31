package extmgr

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extmgr/xcall"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ModelChoice is one model a voice plugin offers (plugin.<id> in the assistant's model configuration).
type ModelChoice = assistantwire.ModelChoice

type extensionModels = assistantwire.VoiceModels

func (ps *extensions) servesVoice(id string) bool {
	p := ps.reg.SnapshotExact(id)
	return p != nil && p.Record.Enabled && p.Problem == "" && len(p.Manifest.Items("voice")) > 0
}

func (h *Manager) extensionModelChoices(ctx context.Context, id string) (extensionModels, error) {
	if h.extensions == nil {
		return extensionModels{}, i18n.Err("hub-model_extensions.no_extensions")
	}
	extID := strings.TrimPrefix(id, "plugin.")
	p := h.extensions.get(extID)
	if p == nil || p.client == nil || !h.extensions.servesVoice(p.id) {
		return extensionModels{}, i18n.Err("hub-model_extensions.no_voice")
	}
	var gen uint64
	if p.proc != nil {
		gen = p.proc.Generation()
	}
	return h.voiceModels.Get(ctx, extID, xcall.NewPluginRuntimeToken(p, gen), p.client)
}
