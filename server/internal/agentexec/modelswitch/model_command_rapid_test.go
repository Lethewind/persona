package modelswitch_test

import (
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/server/internal/agentexec/modelswitch"
	"pgregory.net/rapid"
)

// dangerousModelRunes are the characters that must never survive inside a
// typed model id: whitespace that would split it into another argument,
// control characters, and shell metacharacters that could run something on
// the way (#1644). This is an independent safety specification, not a copy of
// proto.ValidModelID: it only claims the sound direction (a token carrying one
// of these is unsafe and must be refused).
func containsDangerousModelRune(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) || r < 0x20 || r == 0x7f {
			return true
		}
		switch r {
		case ';', '|', '&', '$', '`', '>', '<', '\\', '\'', '"', '*', '?', '(', ')', '{', '}':
			return true
		}
	}
	return false
}

// TestRapidModelCommandIsOneSafeToken is a property/invariant suite for the
// /model injection boundary moved with this B-port: over a broad randomized
// alphabet that mixes legal id characters with shell metacharacters, every
// accepted command is exactly the two-field line "/model <one token>" whose
// token carries no dangerous rune, and every input carrying a dangerous rune
// is refused. The accepted subset is therefore always a safe single argument.
func TestRapidModelCommandIsOneSafeToken(t *testing.T) {
	// Include the legal id punctuation (., /, :, @, ~, [, ], -, _) together
	// with the shell-dangerous set and whitespace so both sides of the
	// boundary are exercised.
	alphabet := "abcXYZ019._/:@~[]-;" + "|&$`><\\'\"*?(){} \t\n"
	var class strings.Builder
	for _, r := range alphabet {
		switch r {
		case '\\', ']', '-', '^':
			class.WriteByte('\\')
		}
		class.WriteRune(r)
	}
	pattern := "[" + class.String() + "]{0,90}"
	rapid.Check(t, func(rt *rapid.T) {
		in := rapid.StringMatching(pattern).Draw(rt, "model")

		line, err := modelswitch.ModelCommand(in)
		if containsDangerousModelRune(strings.TrimSpace(in)) {
			if err == nil {
				rt.Fatalf("dangerous model %q was accepted as %q", in, line)
			}
			return
		}
		if err != nil {
			return // a safe-looking token may still be rejected by length/grammar
		}
		want := "/model " + strings.TrimSpace(in)
		if line != want {
			rt.Fatalf("ModelCommand(%q) = %q, want %q", in, line, want)
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "/model" || fields[1] != strings.TrimSpace(in) {
			rt.Fatalf("command is not exactly /model plus one token: %q (fields=%v)", line, fields)
		}
		if containsDangerousModelRune(fields[1]) {
			rt.Fatalf("accepted token carries a dangerous rune: %q", fields[1])
		}
	})
}
