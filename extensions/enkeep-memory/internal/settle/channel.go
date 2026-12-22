package settle

import "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"

// ChannelOf is the settle package's pure channel derivation.
// It is a thin, explicit pass-through to entry.ChannelOf so callers in this
// package use a consistent entry point while the single implementation and its
// trust/ASR-floor guards live in internal/entry.
// Settle never accepts a caller-supplied trust level as a write channel.
func ChannelOf(ev entry.Evidence, meta entry.UnitMeta) entry.Channel {
	return entry.ChannelOf(ev, meta)
}
