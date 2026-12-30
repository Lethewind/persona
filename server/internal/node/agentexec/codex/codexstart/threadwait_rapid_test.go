package codexstart

import (
	"testing"

	"pgregory.net/rapid"
)

func TestRapidSameCwdAcceptsEquivalentDirectoryOnly(t *testing.T) {
	const requested, resolved, equivalent = "/w", "/resolved", "/W"
	sameDir := func(left, right string) bool {
		return (left == requested && right == equivalent) || (left == equivalent && right == requested)
	}

	rapid.Check(t, func(t *rapid.T) {
		candidate := rapid.SampledFrom([]string{requested, resolved, equivalent, "/other"}).Draw(t, "candidate")
		got := sameCwd(candidate, requested, resolved, sameDir)
		want := candidate == requested || candidate == resolved || candidate == equivalent
		if got != want {
			t.Fatalf("sameCwd(%q) = %v, want %v", candidate, got, want)
		}
	})
}
