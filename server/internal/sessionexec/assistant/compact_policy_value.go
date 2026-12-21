package assistant

import "strconv"

// CompactPolicy is the node-free compaction declaration a conversation's
// launcher carries: the declared auto-compact window and context capacity
// (0 when undeclared), and whether Persona pins the launcher's values
// (pin for a managed launcher, pinWindow for the manager window capped onto an
// unmanaged native Claude launcher).
//
// The carrier is unexported with an exported alias so the application package
// adds no exported-record count; white-box tests in this package build it
// directly and the node root keeps its richer assistantCompaction shell.
type CompactPolicy = compactPolicy

type compactPolicy struct {
	Window, Capacity int
	Pin, PinWindow   bool
}

// DeclaredWindow is the smaller of the declared window and capacity: the
// window the launcher holds the conversation to, 0 when it declares none.
func (p compactPolicy) DeclaredWindow() int { return SmallerCapacity(p.Window, p.Capacity) }

// CodexLimit is the model_auto_compact_token_limit a Codex start passes: a
// managed launcher's declared window, else none (the launcher's own -c and
// config.toml reach Codex as they are).
func (p compactPolicy) CodexLimit() int {
	if !p.Pin {
		return 0
	}
	return p.Window
}

// IdleThreshold is Persona's idle /compact threshold before the agent reports
// its model's window: 75% of the declared window, else the standard default.
func (p compactPolicy) IdleThreshold() int {
	if d := p.DeclaredWindow(); d > 0 {
		return IdleThreshold(d)
	}
	return DefaultIdleCompact
}

// Env returns the compaction/context window variables written into the
// process and settings: both for a managed launcher (pin), or
// CLAUDE_CODE_AUTO_COMPACT_WINDOW alone when the manager window capped an
// unmanaged Claude launcher (pinWindow).
func (p compactPolicy) Env() []string {
	var env []string
	if (p.Pin || p.PinWindow) && p.Window > 0 {
		env = append(env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW="+strconv.Itoa(p.Window))
	}
	if p.Pin && p.Capacity > 0 {
		env = append(env, "CLAUDE_CODE_MAX_CONTEXT_TOKENS="+strconv.Itoa(p.Capacity))
	}
	return env
}
