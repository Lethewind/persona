// Gateway model discovery rules: which ids an Anthropic Messages gateway's
// /v1/models list can contribute to the Claude Code /model menu, whether a
// base URL is Anthropic's own API, whether a discovery switch is on, and how
// discovered rows merge after the CLI's own list without duplicates. These
// rules used to live in the node root package; the HTTP fetch and the Node
// environment/settings resolution stay there.

package modelswitch

import (
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// GatewayDiscoveryVar turns Claude Code's gateway model discovery on.
const GatewayDiscoveryVar = "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"

// gatewayNonChatModel matches obvious non-chat / non-text-generation models
// (embeddings, TTS/ASR, image/video generation, moderation, rerankers, legacy base
// completions) that multi-model Anthropic Messages gateways may list alongside
// chat models on /v1/models.
var gatewayNonChatModel = lazyre.New(`(?i)(?:^|[-_/.:])(?:text-embedding|embeddings?|embed|tts|whisper|transcribe|transcription|speech|audio|realtime|dall-?e|imagen|image|image-?gen|midjourney|flux|sdxl|stable-?diffusion|sora|veo|video|moderation|rerank(?:er)?|babbage|davinci)(?:$|[-_/.:])`)

// GatewayChatModelID reports whether id from an Anthropic Messages gateway's
// /v1/models list is a usable chat model ID.
func GatewayChatModelID(id string) bool {
	id = strings.TrimSpace(id)
	return id != "" && proto.ValidModelID(id) && !gatewayNonChatModel.MatchString(id)
}

// GatewayEnvOn reports whether an environment switch Claude Code reads as on.
func GatewayEnvOn(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// FirstPartyHost reports whether base is Anthropic's own API host, whose /v1
// /models list Claude Code does not ask for (it is not a gateway).
func FirstPartyHost(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	h := strings.ToLower(u.Hostname())
	return h == "anthropic.com" || strings.HasSuffix(h, ".anthropic.com")
}

// WithGatewayModels adds the gateway's models after the CLI list, leaving out
// those it already has (by id, or as an alias resolves, with or without [1m]):
// the CLI lists them itself when its cache was this gateway's. The input list
// is never mutated.
func WithGatewayModels(list, gateway []proto.AgentModel) []proto.AgentModel {
	if len(gateway) == 0 {
		return list
	}
	offered := make(map[string]bool, len(gateway))
	for _, m := range gateway {
		offered[m.ID] = true
	}
	list = slices.Clone(list)
	seen := map[string]bool{}
	for i, m := range list {
		seen[strings.TrimSuffix(m.ID, oneMillionSuffix)] = true
		if m.Resolved != "" {
			seen[strings.TrimSuffix(m.Resolved, oneMillionSuffix)] = true
			if m.ID != m.Resolved && offered[m.Resolved] {
				list[i].ResolvedOffered = true
			}
		}
	}
	for _, m := range gateway {
		id := strings.TrimSuffix(m.ID, oneMillionSuffix)
		if seen[id] {
			continue
		}
		seen[id] = true
		list = append(list, m)
	}
	return list
}
