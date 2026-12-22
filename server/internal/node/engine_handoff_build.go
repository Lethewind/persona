package node

import (
	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
)

// The handoff-builder pure core moved to agentexec/modelswitch/handoff.go.
// These aliases and wrappers keep the node orchestration (engine_handoff.go,
// fork_side.go) and the white-box tests unchanged.

type (
	handoffNote = modelswitch.HandoffNote
)

const (
	handoffHardCap       = modelswitch.HandoffHardCap
	handoffDigestLineCap = modelswitch.HandoffDigestLineCap
	handoffCommandCap    = modelswitch.HandoffCommandCap
)

func buildHandoff(n handoffNote) string { return modelswitch.BuildHandoff(n) }

func handoffExcerpt(s string, n int) string { return modelswitch.HandoffExcerpt(s, n) }
