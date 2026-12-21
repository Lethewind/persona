package compactbeforeinput

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReleaseWindow parses the main conversation's idle-release fields. A value outside its range is left at zero,
// exactly as when the manager did not send it; the caller keeps the node's own 20-minute rule / window threshold.
// It returns two scalars rather than an exported record so the policy package stays free of a new domain record.
func ReleaseWindow(c assistantwire.IdleCompaction) (after time.Duration, compactAt int) {
	if assistantwire.ReleaseMinutesValid(c.ReleaseMinutes) {
		after = time.Duration(c.ReleaseMinutes) * time.Minute
	}
	if assistantwire.ReleaseTokensValid(c.ReleaseTokens) {
		compactAt = c.ReleaseTokens
	}
	return after, compactAt
}
