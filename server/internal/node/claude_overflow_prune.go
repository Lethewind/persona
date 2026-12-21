package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/claude"
)

// The pure transcript-pruning core lives in agentexec/claude; this file keeps
// the Node heal orchestration (cache invalidation, open-elsewhere guard).

// transcriptHasTrailingClaudeContextOverflow reports whether conversation id's transcript currently ends on a
// trailing synthetic context-overflow turn. The warm compact path uses it to decide whether to stop the poisoned
// warm process before the cold-start heal.
func (n *Node) transcriptHasTrailingClaudeContextOverflow(id string) bool {
	if id == "" {
		return false
	}
	path := n.transcriptPath(id)
	if path == "" {
		return false
	}
	return claude.HasTrailingClaudeContextOverflowFile(path)
}

// healClaudeContextOverflowTranscript prunes a trailing context-overflow turn from conversation id's transcript
// before it is compacted or resumed. A process already warm holds the overflow turn in its own context, so the
// caller stops it first; this only cuts the file. A conversation whose only turn overflowed loses its file (the
// .overflow.bak remains); the caller settles the compaction as done instead of spawning a process that would fail
// with "conversation too short". A Claude session open elsewhere (desktop app or a terminal Persona does not drive)
// owns the same file, so the heal skips entirely.
func (n *Node) healClaudeContextOverflowTranscript(id string) (pruned bool, hasCleanTurns bool) {
	if id == "" {
		return false, true
	}
	path := n.transcriptPath(id)
	if path == "" {
		return false, true
	}
	if _, _, ok := n.claudeOpenElsewhere(id); ok {
		return false, true // the CLI that has it open writes the same file
	}
	pruned, hasCleanTurns, err := claude.PruneClaudeContextOverflowFile(path)
	if err != nil {
		n.logf("claude %s: could not prune a context-overflow turn from the transcript: %v", short(id), err)
		return false, hasCleanTurns
	}
	if !pruned {
		return false, hasCleanTurns
	}
	n.mu.Lock()
	delete(n.metas, path)
	if !hasCleanTurns { // the file is gone: no path to resume or list
		delete(n.paths, id)
		delete(n.pathsAt, id)
	}
	n.mu.Unlock()
	forgetOfflineScan()
	n.logf("claude %s: pruned trailing context-overflow turn from transcript before compaction", short(id))
	return true, hasCleanTurns
}

const overflowBackupSuffix = claude.OverflowBackupSuffix
