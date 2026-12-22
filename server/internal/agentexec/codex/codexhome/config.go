package codexhome

import (
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CloneConfig returns a registry inventory whose slices and joined map do not alias the source.
func CloneConfig(c proto.CodexConfig) proto.CodexConfig {
	c.BlockedIDs = slices.Clone(c.BlockedIDs)
	c.Homes = slices.Clone(c.Homes)
	c.Servers = slices.Clone(c.Servers)
	c.Joined = maps.Clone(c.Joined)
	return c
}

// HeldRecently reports whether a held rollout was written or had recorded activity within idle.
func HeldRecently(modTime, activity time.Time, now time.Time, idle time.Duration) bool {
	if activity.After(modTime) {
		modTime = activity
	}
	return now.Sub(modTime) < idle
}

// TurnStalled reports whether an open turn has had no write, turn activity or content update for stale.
func TurnStalled(modTime, turnActivity, contentAt, now time.Time, stale time.Duration) bool {
	if turnActivity.After(modTime) {
		modTime = turnActivity
	}
	if contentAt.After(modTime) {
		modTime = contentAt
	}
	return !modTime.IsZero() && now.Sub(modTime) >= stale
}

// ConfigureDiscovery invalidates in-flight scans under the registry lock.
// A disabled source owes no background sample. Re-enabling it requires a
// new sample. Neither transition can retire evidence of an existing writer
// or satisfy the separate live checks for a planned switch. A true result
// retires the old pane observations, leaving independent bindings intact.
func (s *WriterSnapshot) ConfigureDiscovery(latest *uint64, cfg *proto.CodexConfig, requested *bool, endpoints map[string]string, canQuit map[string]bool) bool {
	if requested == nil {
		return false
	}
	enabled := *requested
	wasEnabled := cfg.Discovery == nil || *cfg.Discovery
	cfg.Discovery = &enabled
	if enabled == wasEnabled {
		return false
	}
	*latest = *latest + 1
	*s = WriterSnapshot{scan: *latest, incomplete: enabled}
	clear(endpoints)
	for id := range canQuit {
		canQuit[id] = false
	}
	return true
}
