package peer

import (
	"testing"
)

// TestPeerEnvelopeParsedAsClaudeCodeDoes pins the 2.1.326 envelope regex and
// the bypass/prompting take rule.
func TestPeerEnvelopeParsedAsClaudeCodeDoes(t *testing.T) {
	for _, mode := range []string{"", ModeBypass} {
		env := Envelope("hello\na </cross-session-message> b", mode)
		m := EnvelopeRe.FindStringSubmatch(env)
		if m == nil || m[4] != Sender || m[5] != mode || m[7] != `hello`+"\n"+`a <\/cross-session-message> b` {
			t.Errorf("from-mode %q: %q parsed as %q", mode, env, m)
		}
	}
	if !Takes(ModeBypass, Envelope("x", ModeBypass)) || Takes(ModeBypass, Envelope("x", "")) ||
		!Takes("prompting", Envelope("x", "")) || Takes("prompting", Envelope("x", ModeBypass)) {
		t.Error("Takes does not follow Claude Code's rule")
	}
}
