package node

import (
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexhistory"
)

// codexTranscriptGlob is the test-injectable rollout glob seam (also used by the home-index helper).
var codexTranscriptGlob = filepath.Glob

const (
	oldCodexLookupFor = codexhistory.OpaqueLookupTTL
	oldCodexLookupMax = codexhistory.OpaqueLookupMax
)

// oldCodexLookup aliases the node-free cache entry shape for node.go's oldCache field.
type oldCodexLookup = codexhistory.OpaqueEntry

// oldCodexTranscript resolves an opaque identity after rollout aging/restart.
// Read-only: do not register the source, which would advertise old conversations.
func (n *Node) oldCodexTranscript(id string) string {
	return n.oldCodexTranscriptIn(id, nil)
}

func (n *Node) oldCodexTranscriptIn(id string, pass *codexListPass) string {
	if n.codices == nil || len(id) != len("c0de-")+32 || !validID(id) {
		return ""
	}
	cfg := n.codexInventory()
	var homes []string
	skippedUnavailable := false
	for _, configured := range cfg.Homes {
		home := canonicalCodexHome(configured, n.home)
		if home == "" || home == cfg.LegacyHome {
			continue
		}
		if pass.homeUnavailable(home) || pass.refreshingRollouts(home) || n.codexHomeStalled(home) {
			skippedUnavailable = true
			continue
		}
		if n.codexHomeKnownAbsent(home) {
			continue
		}
		homes = append(homes, home)
	}
	lookup := n.opaqueTranscriptLookup()
	deadline := time.Now().Add(n.codexHomeListBudget())
	scan := func(home string) ([]string, bool) {
		paths, failure := n.codices.index.probeWithFailure(home, deadline, func() []string {
			return lookup.ScanPatterns(home)
		})
		if failure.reason != "" {
			pass.markHomeUnavailable(home, failure)
			return nil, true
		}
		return paths, false
	}
	return lookup.Resolve(id, cfg.LegacyHome, homes, scan, !skippedUnavailable)
}

// opaqueTranscriptLookup binds the node's shared oldCache map and mutex to the
// node-free state machine. First-use initialization runs under n.mu so concurrent
// callers share one map instead of racing or replacing each other's reference.
func (n *Node) opaqueTranscriptLookup() *codexhistory.OpaqueLookup {
	n.mu.Lock()
	cache := n.oldCache
	if cache == nil {
		cache = map[string]oldCodexLookup{}
		n.oldCache = cache
	}
	n.mu.Unlock()
	return codexhistory.NewOpaqueLookup(cache, &n.mu,
		codexhistory.WithOpaqueGlob(func(pattern string) ([]string, error) { return codexTranscriptGlob(pattern) }),
		codexhistory.WithOpaqueLog(n.logf),
		codexhistory.WithOpaqueThreadID(rolloutThreadID),
	)
}
