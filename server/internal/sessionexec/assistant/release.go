package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReleaseWindow parses the main conversation's idle-release fields with the
// shared range rules. A value outside its range is left at zero, exactly as
// when the manager did not send it; the caller keeps the node's own 20-minute
// rule / window threshold. It returns two scalars rather than an exported
// record so the application package adds no domain record.
func ReleaseWindow(c assistantwire.IdleCompaction) (after time.Duration, compactAt int) {
	if assistantwire.ReleaseMinutesValid(c.ReleaseMinutes) {
		after = time.Duration(c.ReleaseMinutes) * time.Minute
	}
	if assistantwire.ReleaseTokensValid(c.ReleaseTokens) {
		compactAt = c.ReleaseTokens
	}
	return after, compactAt
}

// ReleaseReapable reports whether idle has strictly passed the release
// window. A zero after means the caller keeps its own default timeout.
func ReleaseReapable(after, idle time.Duration) bool {
	return after > 0 && idle > after
}

// ReleaseCompactable reports whether contextTokens is at or above the release
// token threshold. A zero threshold never qualifies.
func ReleaseCompactable(compactAt, contextTokens int) bool {
	return compactAt > 0 && contextTokens >= compactAt
}
