package artifactrules

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Page-storage and guest-append caps (#26565, #27556; docs/server/web-publishing.md "Page storage" and
// "Guest entries"). The root applies the effective configuration limits; these are the protocol-level caps
// that never change.
const (
	// StateMaxBody is the largest owner state value request body accepted.
	StateMaxBody = 300 << 10
	// StateBatchMax is the largest batch-get key count.
	StateBatchMax = 50

	// GuestAppendMaxValue is the compacted JSON size of one guest-append entry.
	GuestAppendMaxValue = 4 << 10
	// GuestAppendMaxBody is the largest append request body (value plus prefix).
	GuestAppendMaxBody = 16 << 10
	// GuestAppendMaxKeys is the page's entry count cap.
	GuestAppendMaxKeys = 1000
	// GuestAppendMaxBytes is the page's total guest-entry byte cap.
	GuestAppendMaxBytes = 1 << 20
)

// GuestAppendWireLimits projects the immutable guest-append caps onto the assistant bus wire shape.
func GuestAppendWireLimits() assistantwire.ArtifactGuestAppendLimits {
	return assistantwire.ArtifactGuestAppendLimits{
		MaxValueBytes: GuestAppendMaxValue,
		MaxEntries:    GuestAppendMaxKeys,
		MaxBytes:      GuestAppendMaxBytes,
	}
}

// Agent list/read limits for the assistant bus surface: state_list defaults to 50 items and clamps at 100;
// returned values are truncated to StateAgentMaxReadBytes. Confirmation cards preview at StateCardPreviewBytes.
const (
	AgentListDefaultLimit  = 50
	AgentListMaxLimit      = 100
	StateAgentMaxReadBytes = 64 << 10 // 64 KiB max returned values for state_list and state_get truncation
	StateCardPreviewBytes  = 512      // compact value preview shown on owner confirmation cards
)

// ClampAgentListLimit resolves the assistant state_list limit: zero means the default, and the result never
// exceeds the maximum. Negative limits are rejected by the caller before this clamp.
func ClampAgentListLimit(limit int) int {
	if limit == 0 {
		return AgentListDefaultLimit
	}
	if limit > AgentListMaxLimit {
		return AgentListMaxLimit
	}
	return limit
}
