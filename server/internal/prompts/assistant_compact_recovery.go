package prompts

import "strings"

// Compact instruction delivery modes (#32648, #42266). These are the prompts-layer vocabulary; the assistant settings
// package keeps the persisted keys and validation with the same string values.
const (
	CompactModeDefault = "default" // no additional instruction: each runtime uses its native compaction
	CompactModeCustom  = "custom"  // the owner's own instruction text, verbatim
	CompactModeNone    = "none"    // accepted alias for default
)

// CompactInstructionsConfig selects the additional compaction instruction.
type CompactInstructionsConfig struct {
	Mode   string
	Custom string
}

// RenderConfiguredCompactInstructions renders the owner-selected compact instruction.
//
//   - custom returns the owner text verbatim (it is data, never re-templated);
//   - default and none return "" so runtimes use their own native compaction.
func RenderConfiguredCompactInstructions(c CompactInstructionsConfig) string {
	if NormalizeCompactMode(c.Mode) == CompactModeCustom {
		return c.Custom
	}
	return ""
}

// NormalizeCompactMode resolves stored or input mode values to canonical "default", "custom" or "none".
func NormalizeCompactMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case CompactModeCustom:
		return CompactModeCustom
	case CompactModeNone:
		return CompactModeNone
	default:
		return CompactModeDefault
	}
}

// RecoveryEntry keeps a source reference and its exact text together under one byte budget.
type RecoveryEntry struct{ Source, Text string }
type CompactRecovery struct {
	MainState                              string
	Evidence                               string
	TimedOut                               bool
	WaitCount                              int // Before fitting entries, so truncation never implies an empty ledger.
	Language, ID, About, Unknown, Promises string
	Waits, Active, Legacy                  []RecoveryEntry
	More                                   [7]int
	State, Rules, Decisions, Pins          []RecoveryEntry
}

func RenderCompactRecovery(d CompactRecovery) string { return render("assistant/compact_recovery", d) }

// AutoCompact carries the owner's optional custom compaction instruction for generated instruction files.
type AutoCompact struct{ CompactMode, CompactCustom string }
