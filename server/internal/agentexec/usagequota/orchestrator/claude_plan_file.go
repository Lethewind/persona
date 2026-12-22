package orchestrator

import (
	"io"
	"os"
	"sync"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota"
)

// Claude local global config (.claude.json) read with a stat-sensitive cache.
// The implementation is the verbatim node-root state machine moved under
// W10-1b6 (#33387); the pure tier/key parsing stays in usagequota. The byte
// cap is a package var so white-box tests can shrink it.

// claudeLocalPlanMaxBytes caps .claude.json reads (swapped in tests to exercise oversized files).
var claudeLocalPlanMaxBytes int64 = 32 << 20 // .claude.json also stores per-project state and caches

var (
	claudeLocalPlanCacheMu sync.Mutex
	claudeLocalPlanCache   = map[string]claudeLocalPlanEntry{}
)

// claudeLocalPlan is the non-secret subscription tier and hashed account key read from Claude Code's local global
// config (.claude.json).
type claudeLocalPlan struct {
	plan            string
	fromDisplayName bool
	accountKey      string
}

// ClaudeLocalPlan is the exported alias over the unexported record so the
// application exported-record ratchet counts zero new records.
type ClaudeLocalPlan = claudeLocalPlan

// Plan returns the normalized subscription tier.
func (p ClaudeLocalPlan) Plan() string { return p.plan }

// FromDisplayName reports whether the tier came from planDisplayName.
func (p ClaudeLocalPlan) FromDisplayName() bool { return p.fromDisplayName }

// AccountKey returns the opaque hashed account key.
func (p ClaudeLocalPlan) AccountKey() string { return p.accountKey }

type claudeLocalPlanEntry struct {
	info os.FileInfo
	plan claudeLocalPlan
}

// claudeGlobalConfigPath returns the path to Claude Code's non-secret global config (.claude.json) for configDir
// ("" means the default ~/.claude profile, whose global config lives at ~/.claude.json).
func claudeGlobalConfigPath(home, configDir string) string {
	return usagequota.ClaudeGlobalConfigPath(home, configDir)
}

// ReadClaudeLocalPlan reads the cached plan metadata at path.
func ReadClaudeLocalPlan(path string) ClaudeLocalPlan { return readClaudeLocalPlan(path) }

func readClaudeLocalPlan(path string) claudeLocalPlan {
	if path == "" {
		return claudeLocalPlan{}
	}
	maxBytes := claudeLocalPlanMaxBytes
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxBytes {
		return claudeLocalPlan{}
	}
	claudeLocalPlanCacheMu.Lock()
	if cached, ok := claudeLocalPlanCache[path]; ok &&
		os.SameFile(cached.info, st) &&
		cached.info.Size() == st.Size() &&
		cached.info.ModTime().Equal(st.ModTime()) {
		claudeLocalPlanCacheMu.Unlock()
		return cached.plan
	}
	claudeLocalPlanCacheMu.Unlock()

	f, err := os.Open(path)
	if err != nil {
		return claudeLocalPlan{}
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	_ = f.Close()
	if readErr != nil || int64(len(data)) > maxBytes {
		return claudeLocalPlan{}
	}
	plan := parseClaudeLocalPlan(data)

	claudeLocalPlanCacheMu.Lock()
	if len(claudeLocalPlanCache) > 64 {
		clear(claudeLocalPlanCache)
	}
	claudeLocalPlanCache[path] = claudeLocalPlanEntry{info: st, plan: plan}
	claudeLocalPlanCacheMu.Unlock()
	return plan
}

// parseClaudeLocalPlan extracts the non-secret subscription tier and opaque hashed account key from .claude.json bytes.
func parseClaudeLocalPlan(data []byte) claudeLocalPlan {
	p := usagequota.ParseClaudeLocalPlan(data)
	return claudeLocalPlan{plan: p.Plan, fromDisplayName: p.FromDisplayName, accountKey: p.AccountKey}
}
