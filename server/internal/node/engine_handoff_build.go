package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
)

// The handoff-builder pure core moved to agentexec/modelswitch/handoff.go.
// These aliases and wrappers keep the node orchestration (engine_handoff.go,
// fork_side.go) and the white-box tests unchanged.

type (
	handoffNote   = modelswitch.HandoffNote
	handoffTurn   = modelswitch.HandoffTurn
	handoffLine   = modelswitch.HandoffLine
	handoffWork   = modelswitch.HandoffWork
	handoffLimits = modelswitch.HandoffLimits
)

const (
	handoffHardCap       = modelswitch.HandoffHardCap
	handoffDigestLineCap = modelswitch.HandoffDigestLineCap
	handoffCommandCap    = modelswitch.HandoffCommandCap
	handoffPathCap       = modelswitch.HandoffPathCap
	handoffHintCap       = modelswitch.HandoffHintCap
	handoffNameCap       = modelswitch.HandoffNameCap
	handoffFilesCap      = modelswitch.HandoffFilesCap
	handoffCommandsCap   = modelswitch.HandoffCommandsCap
	handoffHintsPerCall  = modelswitch.HandoffHintsPerCall
	handoffIndexOverhead = modelswitch.HandoffIndexOverhead
	handoffLineOverhead  = modelswitch.HandoffLineOverhead
)

func buildHandoff(n handoffNote) string { return modelswitch.BuildHandoff(n) }

func handoffExcerpt(s string, n int) string { return modelswitch.HandoffExcerpt(s, n) }
