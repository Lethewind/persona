package sessionsearch

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionexec"
)

// ItemText is the node-package name for the sessionexec hit-text rule; the
// matching/redaction logic lives in the execution-domain core.
func ItemText(it proto.Item, includeTools bool) (text, role string, ok bool) {
	return sessionexec.SearchItemText(it, includeTools)
}

// HitFor is the node-package name for the sessionexec redacted-snippet rule.
func HitFor(text string, words []string) (snippet string, ranges [][2]int, ok bool) {
	return sessionexec.SearchHitFor(text, words)
}
