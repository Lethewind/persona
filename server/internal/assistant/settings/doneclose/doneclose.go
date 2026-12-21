// Package doneclose exposes the completed-Agent close delay to the integer settings binder.
//
//persona:layer library
package doneclose

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/idleclose"
)

// Key is the persona_settings key for the completed-Agent close delay. The value stays on the
// ordinary assistant profile, so HTTP and tool writes share validation and defaults.
const Key = "assistant.done_close_minutes"

// CatalogKey adapts the single setting to intOwnSettings' per-name key function.
func CatalogKey(string) string { return Key }

// Bounds returns the accepted inclusive minute range.
func Bounds(string) (int, int) { return 0, idleclose.MaxDoneCloseMinutes }

// Messages names the localized card and result strings.
func Messages(string) (bad, unchanged, change, saved string) {
	return "assistant-settings_tool.bad_done_close_minutes",
		"assistant-settings_tool.done_close_minutes_unchanged",
		"assistant-settings_tool.change_done_close_minutes",
		"assistant-settings_tool.done_close_minutes_saved"
}

// Value resolves an unset or invalid stored value to the compatible default.
func Value(stored *int) int {
	return int(idleclose.DoneAfter(stored) / time.Minute)
}
