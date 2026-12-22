package ai

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// ProviderModelCapabilities returns the declared thinking levels (AllEfforts when present, else Efforts) and
// explicit NoEffort flag for model from the provider's catalog. An unlisted model or empty list means unknown.
func ProviderModelCapabilities(models []proto.ProviderModel, model string) (efforts []string, noEffort bool) {
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		if candidate.NoEffort {
			return nil, true
		}
		if len(candidate.AllEfforts) > 0 {
			return slices.Clone(candidate.AllEfforts), false
		}
		if len(candidate.Efforts) > 0 {
			return slices.Clone(candidate.Efforts), false
		}
		return nil, false
	}
	return nil, false
}

// ProviderModelMaxOutputTokens returns the declared maximum output token limit for model from the provider's catalog.
// Returns 0 when the model is unlisted or declares no positive limit.
func ProviderModelMaxOutputTokens(models []proto.ProviderModel, model string) int {
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		if candidate.MaxOutputTokens > 0 {
			return candidate.MaxOutputTokens
		}
		return 0
	}
	return 0
}

// ProviderModelNoImageInput reports whether the provider's catalog explicitly marks model as not accepting image input
// (ImageInput != nil && !*ImageInput). Unlisted models or models with nil ImageInput return false (unknown).
func ProviderModelNoImageInput(models []proto.ProviderModel, model string) bool {
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		return candidate.ImageInput != nil && !*candidate.ImageInput
	}
	return false
}

// MessagesEffortForModel applies the provider's declared model capabilities on the Messages API. Thinking-off is
// kept unless the catalog says the model takes no thinking level (NoEffort): a declared list of levels never carries
// off (Claude Code's levels are low..max), so it is no reason to ask for a thinking level instead. The request then
// sends thinking.disabled, and a gateway that rejects that value for the model gets its lowest declared level
// (messagesEffortForRequest, Client.messages). An unlisted model or an empty list is unknown and keeps the effort.
func MessagesEffortForModel(models []proto.ProviderModel, model, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return ""
	}
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		if candidate.NoEffort {
			return ""
		}
		levels := candidate.Efforts
		if len(candidate.AllEfforts) > 0 {
			levels = candidate.AllEfforts
		}
		if len(levels) == 0 {
			return effort
		}
		if ChatNoThinking(effort) {
			return effort
		}
		if slices.ContainsFunc(levels, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), strings.TrimSpace(effort)) }) {
			return effort
		}
		return ""
	}
	return effort
}

// ChatEffortForModel applies the provider's declared model capabilities without treating an empty list as a
// declaration of "no efforts" (empty currently means unknown). NoEffort is explicit and always wins. AllEfforts is
// the direct API's complete list when present; older Efforts-only entries keep off as a separate control.
func ChatEffortForModel(models []proto.ProviderModel, model, effort string) string {
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return ""
	}
	for _, candidate := range models {
		if candidate.ID != model {
			continue
		}
		if candidate.NoEffort {
			return ""
		}
		levels, direct := candidate.Efforts, len(candidate.AllEfforts) > 0
		if direct {
			levels = candidate.AllEfforts
		}
		if len(levels) == 0 {
			return effort
		}
		if ChatNoThinking(effort) {
			if !direct || slices.ContainsFunc(levels, ChatNoThinking) {
				return effort
			}
			return ""
		}
		if slices.ContainsFunc(levels, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), effort) }) {
			return effort
		}
		return ""
	}
	return effort
}
