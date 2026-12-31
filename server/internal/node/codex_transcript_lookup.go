package node

import (
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
)

// codexTranscriptGlob is the test-injectable rollout glob seam (also used by the home-index helper).
var codexTranscriptGlob = filepath.Glob

func (n *Node) oldCodexTranscriptIn(id string, pass *rolloutRound) string {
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
		paths, failure := n.codices.index.ProbeWithFailure(home, deadline, func() []string {
			return lookup.ScanPatterns(home)
		})
		if failure.Reason() != "" {
			pass.markHomeUnavailable(home, failure)
			return nil, true
		}
		return paths, false
	}
	return lookup.Resolve(id, cfg.LegacyHome, homes, scan, !skippedUnavailable)
}

// opaqueTranscriptLookup returns the node's shared opaque-id resolver. First
// use under n.mu builds it once, so concurrent callers share one ledger
// serialized by the lookup's own mutex.
func (n *Node) opaqueTranscriptLookup() *codexhistory.OpaqueLookup {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.opaqueLookup == nil {
		n.opaqueLookup = codexhistory.NewOpaqueLookup(
			codexhistory.WithOpaqueGlob(func(pattern string) ([]string, error) { return codexTranscriptGlob(pattern) }),
			codexhistory.WithOpaqueLog(n.logf),
			codexhistory.WithOpaqueThreadID(rolloutThreadID),
		)
	}
	return n.opaqueLookup
}
