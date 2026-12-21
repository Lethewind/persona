package runtimereg_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/runtimereg"
)

// TestPaseoPromptTitle is the moved pure table from the node root package
// (runtimetitle_test.go). What Paseo 0.15.4 titles an agent with from its
// first prompt, as its create-agent-title.js answers for each (a lone surrogate
// half, which JavaScript keeps when its cut splits a pair, reaches Go as
// U+FFFD).
func TestPaseoPromptTitle(t *testing.T) {
	a := strings.Repeat
	for _, c := range []struct{ prompt, want string }{
		{"fix the build", "fix the build"},
		{"  \n\n  fix  the\tbuild  \n second line", "fix the build"},
		{`<persona-context kind="context" title="Project · App &quot;1.3&quot; · Background" url="">` + "\nbody\n</persona-context>\n\nfix it",
			`<persona-context kind="context" title="Project · App &quot;1`},
		{a("a", 59) + " b", a("a", 59)},
		{a("a", 60) + " b", a("a", 60)},
		{a("a", 59) + "\U0001F600tail", a("a", 59) + "\uFFFD"},
		{a("a", 58) + " \U0001F600b", a("a", 58) + " \uFFFD"},
		{a("修", 70), a("修", 60)},
		{"x\u3000 y\u0085z", "x y\u0085z"}, // JavaScript's white space is Go's but U+0085, with U+FEFF
		{"\uFEFFhello", "hello"},
		{"\r\n\r\nwindows line\r\nnext", "windows line"},
		{"   ", ""},
		{"", ""},
	} {
		if got := runtimereg.PaseoPromptTitle(c.prompt); got != c.want {
			t.Errorf("%q: %q, want %q", c.prompt, got, c.want)
		}
	}
}
