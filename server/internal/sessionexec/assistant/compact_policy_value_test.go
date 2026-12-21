package assistant

import (
	"strings"
	"testing"
)

// TestAssistantCompactionDeclared is the root policy table's pure half,
// moved verbatim in semantics (W10-1d3): a launcher's declaration decides the
// env lines, the idle threshold and the Codex limit without a Node.
func TestCompactPolicyDeclaredTable(t *testing.T) {
	for _, tt := range []struct {
		name  string
		c     compactPolicy
		env   []string
		idle  int
		codex int
	}{
		{"nothing declared", compactPolicy{}, nil, 150_000, 0},
		{"managed, nothing declared", compactPolicy{Pin: true}, nil, 150_000, 0},
		{"shell launcher's own values are not written", compactPolicy{Window: 200_000, Capacity: 1_000_000}, nil, 150_000, 0},
		{"managed 200K", compactPolicy{Window: 200_000, Capacity: 200_000, Pin: true},
			[]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW=200000", "CLAUDE_CODE_MAX_CONTEXT_TOKENS=200000"}, 150_000, 200_000},
		{"managed 1M model", compactPolicy{Window: 1_000_000, Capacity: 1_000_000, Pin: true},
			[]string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW=1000000", "CLAUDE_CODE_MAX_CONTEXT_TOKENS=1000000"}, 750_000, 1_000_000},
		{"managed capacity only", compactPolicy{Capacity: 128_000, Pin: true},
			[]string{"CLAUDE_CODE_MAX_CONTEXT_TOKENS=128000"}, 96_000, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.c.Env(); strings.Join(got, " ") != strings.Join(tt.env, " ") {
				t.Fatalf("env %q, want %q", got, tt.env)
			}
			if got := tt.c.IdleThreshold(); got != tt.idle {
				t.Fatalf("idle %d, want %d", got, tt.idle)
			}
			if got := tt.c.CodexLimit(); got != tt.codex {
				t.Fatalf("codex limit %d, want %d", got, tt.codex)
			}
		})
	}
}

func TestCompactPolicyPinWindowEnv(t *testing.T) {
	c := compactPolicy{Window: 300_000, PinWindow: true}
	got := c.Env()
	if len(got) != 1 || got[0] != "CLAUDE_CODE_AUTO_COMPACT_WINDOW=300000" {
		t.Fatalf("pinWindow env = %v", got)
	}
	if c.CodexLimit() != 0 {
		t.Fatal("a capped unmanaged launcher is not a pinned Codex limit")
	}
}
