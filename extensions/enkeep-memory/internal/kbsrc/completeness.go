package kbsrc

import (
	"strings"
	"time"
)

// Closed enumeration of KB completeness envelope body_state values.
const (
	BodyStateComplete         = "complete"
	BodyStatePendingSync      = "pending_sync"
	BodyStateTruncated        = "truncated"
	BodyStateDeniedPermission = "denied_permission"
	BodyStateRestrictedL4     = "restricted_l4"
	BodyStateUnsupportedType  = "unsupported_type"
	BodyStateNoMinutes        = "no_minutes"
	BodyStateNotFound         = "not_found"
	BodyStateTooLarge         = "too_large"
)

// IsMetadataOnly reports whether this KB item has no extractable body content
// according to its completeness envelope and rendered body presence.
//
// Semantics:
//   - complete / truncated: body is present -> false (extractable).
//   - pending_sync / denied_permission / restricted_l4 / unsupported_type /
//     not_found / too_large: no usable body -> true (skip extraction, never mark Done).
//   - no_minutes: extractable when a transcript/summary body is present, otherwise skip.
//   - "" (older Hub without body_state): skip only when BodyBytes == 0 and no summary/body exists.
func (m Meta) IsMetadataOnly(hasSummaryOrBody bool) bool {
	switch strings.ToLower(strings.TrimSpace(m.BodyState)) {
	case BodyStateComplete, BodyStateTruncated:
		return false
	case BodyStatePendingSync,
		BodyStateDeniedPermission,
		BodyStateRestrictedL4,
		BodyStateUnsupportedType,
		BodyStateNotFound,
		BodyStateTooLarge:
		return true
	case BodyStateNoMinutes:
		return !hasSummaryOrBody
	case "":
		return m.BodyBytes == 0 && !hasSummaryOrBody
	default:
		// Unknown future body_state: fail open when body content is present.
		return m.BodyBytes == 0 && !hasSummaryOrBody
	}
}

// IsTerminalSkippedBodyState reports whether BodyState is one of the non-transient
// skip states whose skip status should be recorded while remaining re-eligible
// whenever BodyState later becomes complete/truncated or BodyBytes > 0.
func (m Meta) IsTerminalSkippedBodyState() bool {
	switch strings.ToLower(strings.TrimSpace(m.BodyState)) {
	case BodyStateDeniedPermission,
		BodyStateRestrictedL4,
		BodyStateUnsupportedType,
		BodyStateNotFound,
		BodyStateTooLarge:
		return true
	default:
		return false
	}
}

// IsStale reports whether the fetched body snapshot predates the upstream source
// update timestamp (BodySourceUpdatedAt, falling back to ModifiedAt).
func (m Meta) IsStale() bool {
	fetched := strings.TrimSpace(m.BodyFetchedAt)
	srcUpd := strings.TrimSpace(m.BodySourceUpdatedAt)
	if srcUpd == "" {
		srcUpd = strings.TrimSpace(m.ModifiedAt)
	}
	if fetched == "" || srcUpd == "" {
		return false
	}
	tf, err1 := time.Parse(time.RFC3339Nano, fetched)
	tu, err2 := time.Parse(time.RFC3339Nano, srcUpd)
	if err1 != nil || err2 != nil {
		return false
	}
	return tu.After(tf)
}
