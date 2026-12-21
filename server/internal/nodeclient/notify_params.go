package nodeclient

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// BuildNotifyRPCParams validates a local notify request and builds the node->hub
// "notify" RPC parameter map. Valid structured dead-letter localization metadata
// is forwarded; malformed metadata is omitted so older or strict hubs fall back
// cleanly to the pre-rendered title and body.
func BuildNotifyRPCParams(nr NotifyRequest, cut func(string, int) string, titleMost, bodyMost int) (map[string]any, error) {
	pushLevel := strings.TrimSpace(nr.PushLevel)
	switch pushLevel {
	case "", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2:
	default:
		return nil, errors.New("push_level must be P0, P1 or P2")
	}
	level := "active"
	title := nr.Title
	if nr.Error {
		level = "time-sensitive"
		title = "⚠️ " + title
		if pushLevel == "" {
			pushLevel = assistantwire.LevelP0
		}
	}
	params := map[string]any{
		"title":  cut(strings.TrimSpace(title), titleMost),
		"body":   cut(nr.Body, bodyMost),
		"level":  level,
		"silent": nr.Silent,
	}
	if pushLevel != "" {
		params["push_level"] = pushLevel
	}
	if nr.DeadLetter != nil && nr.DeadLetter.Valid() {
		params["dead_letter"] = nr.DeadLetter
	}
	return params, nil
}
