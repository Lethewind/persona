package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
)

// A runtime's session listed under an id of its own whose conversation is a
// Claude transcript here went by other ids on this machine: the transcript's
// and the sessions Paseo forked it from. The fork-line reader and alias merge
// rules live in runtimereg; this file keeps the node transcript-path wiring.

// forkLineCache caches each transcript's line (forkLine), by its path.
var forkLineCache = runtimereg.NewForkLineCache(4000)

func (n *Node) aliasesOf(id, t string, earlier []string, listed func(string) bool) []string {
	return runtimereg.AliasesOf(id, t, earlier, listed, n.forkLine(t))
}

// forkLine is the sessions Claude transcript t was forked from, newest first.
func (n *Node) forkLine(t string) []string {
	p := n.ownTranscriptPath(t)
	if p == "" {
		return nil
	}
	return forkLineCache.Line(p, n.ownTranscriptPath, validID)
}

// forkedFrom is the session the transcript at path was forked from.
func forkedFrom(path string) (parent string, whole bool) {
	return runtimereg.ForkedFrom(path, validID)
}
