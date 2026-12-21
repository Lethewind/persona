package secgate

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// TestRapidProxyPathNeverSmuggles is an independent oracle over the proxy path
// rule: for every generated raw rest, either validation fails, or the returned
// canonical path is structurally safe (slash-prefixed, no dot segments, no
// reserved/control/separator characters). It is a property test rather than a
// table: a one-line weakening of any fail-closed check produces a counterexample.
func TestRapidProxyPathNeverSmuggles(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// Build raw segments from the character alphabet the proxy must police.
		seg := rapid.StringMatching(`[A-Za-z0-9._%/\\?# -]*`).Draw(rt, "segment")
		raw := seg
		if rapid.Bool().Draw(rt, "leading-slash") {
			raw = "/" + raw
		}
		if rapid.Bool().Draw(rt, "trailing-slash") {
			raw += "/"
		}
		got, err := ValidateProxyPath(strings.TrimPrefix(raw, "/"))
		if err != nil {
			return
		}
		if !strings.HasPrefix(got, "/") {
			rt.Fatalf("accepted path %q is not slash-prefixed", got)
		}
		for _, ch := range got {
			if ch < 0x20 || ch == 0x7f || ch == '\\' || ch == '?' || ch == '#' {
				rt.Fatalf("accepted path %q contains disallowed rune %q", got, ch)
			}
		}
		for _, seg := range strings.Split(got, "/") {
			if seg == "." || seg == ".." {
				rt.Fatalf("accepted path %q contains dot segment %q", got, seg)
			}
		}
	})
}

// TestRapidProxyPathRoundTripInvariant checks that a path the rule accepts is
// idempotent under a second validation: canonical output always re-validates.
func TestRapidProxyPathRoundTripInvariant(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		segments := rapid.SliceOf(rapid.StringMatching(`[A-Za-z0-9_-]+`)).Draw(rt, "segments")
		raw := strings.Join(segments, "/")
		first, err := ValidateProxyPath(raw)
		if err != nil {
			return
		}
		second, err := ValidateProxyPath(strings.TrimPrefix(first, "/"))
		if err != nil {
			rt.Fatalf("canonical path %q failed re-validation: %v", first, err)
		}
		if second != first {
			rt.Fatalf("validation not idempotent: %q -> %q -> %q", raw, first, second)
		}
	})
}
