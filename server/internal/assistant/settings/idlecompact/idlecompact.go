// Package idlecompact owns the pure resolution of the assistant idle auto-compaction thresholds and role switches.
// It is a leaf library: it takes the saved *bool/*int fields rather than the root Settings type, so the manager
// package can move this policy here without an import cycle.
//
//persona:layer library
package idlecompact

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// Assistant thresholds (assistant.idle_auto_compact_*).
	DefaultMinutes = assistantwire.DefaultAssistantIdleAutoCompactMinutes
	MinMinutes     = 1
	MaxMinutes     = 1440
	DefaultTokens  = assistantwire.DefaultAssistantIdleAutoCompactTokens
	MinTokens      = 10_000
	MaxTokens      = 10_000_000

	// The main conversation's idle process is let go this long after its last activity (#12008). Unset keeps the
	// node's own 20 minutes; the range stays below the prompt cache's one-hour lifetime (assistantwire).
	DefaultReleaseMinutes = 20
	MinReleaseMinutes     = assistantwire.MinReleaseMinutes
	MaxReleaseMinutes     = assistantwire.MaxReleaseMinutes
)

// AutoEnabled reports assistant.idle_auto_compact: unset means on.
func AutoEnabled(enabled *bool) bool { return enabled == nil || *enabled }

// MainLeadsOnly reports the opt-in main/leads-only scope; unset or false keeps compacting every Assistant chat.
func MainLeadsOnly(on *bool) bool { return on != nil && *on }

// Minutes resolves assistant.idle_auto_compact_minutes with the default and bounds.
func Minutes(v *int) int {
	if v == nil || *v < MinMinutes || *v > MaxMinutes {
		return DefaultMinutes
	}
	return *v
}

// Tokens resolves assistant.idle_auto_compact_tokens with the default and bounds.
func Tokens(v *int) int {
	if v == nil || *v < MinTokens || *v > MaxTokens {
		return DefaultTokens
	}
	return *v
}

// ReleaseMinutes resolves assistant.idle_release_minutes; an unset/out-of-range value keeps the node default.
func ReleaseMinutes(v *int) int {
	if v == nil || *v < MinReleaseMinutes || *v > MaxReleaseMinutes {
		return DefaultReleaseMinutes
	}
	return *v
}

// AgyEnabled reports assistant.agy_idle_auto_compact: unset means on.
func AgyEnabled(enabled *bool) bool { return enabled == nil || *enabled }

// AgyMinutes resolves the task-Agent Antigravity idle minutes via the wire bounds.
func AgyMinutes(v *int) int {
	if v == nil || !assistantwire.AgyIdleMinutesValid(*v) {
		return assistantwire.DefaultAgyIdleAutoCompactMinutes
	}
	return *v
}

// AgyTokens resolves the task-Agent Antigravity idle tokens via the wire bounds.
func AgyTokens(v *int) int {
	if v == nil || !assistantwire.AgyIdleTokensValid(*v) {
		return assistantwire.DefaultAgyIdleAutoCompactTokens
	}
	return *v
}

// ReleaseTokens reports whether a saved token threshold is a valid pre-release compaction size.
func ReleaseTokens(v *int) (int, bool) {
	if v != nil && *v >= MinTokens && *v <= MaxTokens {
		return *v, true
	}
	return 0, false
}
