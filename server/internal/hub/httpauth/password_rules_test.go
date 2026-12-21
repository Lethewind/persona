package httpauth

import (
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
)

// Fixture-free checks for the password sign-in format/digest rules converged from the hub root
// (#34788 Phase 2a). The full PAKE HTTP flow stays in the root password_login_test.go.

func TestPKCEChallengeMatchesVerifierDigest(t *testing.T) {
	verifier := strings.Repeat("V", 43)
	sum := sha256.Sum256([]byte(verifier))
	want := base64.RawURLEncoding.EncodeToString(sum[:])
	if got := PKCEChallenge(verifier); got != want {
		t.Fatalf("challenge = %q, want %q", got, want)
	}
	if !PKCEChallengePattern.MatchString(want) {
		t.Fatalf("challenge %q does not match the accepted pattern", want)
	}
}

func TestPKCEPatternsBoundInputs(t *testing.T) {
	if !PKCEChallengePattern.MatchString(strings.Repeat("a", 43)) {
		t.Error("43-char challenge must match")
	}
	if PKCEChallengePattern.MatchString(strings.Repeat("a", 42)) {
		t.Error("42-char challenge must not match")
	}
	if PKCEChallengePattern.MatchString(strings.Repeat("a", 44)) {
		t.Error("44-char challenge must not match")
	}
	if PKCEChallengePattern.MatchString("a+b/cd") {
		t.Error("standard base64 padding chars must not match rawurl challenge")
	}
	for _, v := range []string{strings.Repeat("V", 43), strings.Repeat("a", 128), strings.Repeat("a._~-", 10)[:43]} {
		if !PKCEVerifierPattern.MatchString(v) {
			t.Errorf("verifier %q must match", v)
		}
	}
	if PKCEVerifierPattern.MatchString(strings.Repeat("a", 42)) {
		t.Error("42-char verifier must not match")
	}
	if PKCEVerifierPattern.MatchString(strings.Repeat("a", 129)) {
		t.Error("129-char verifier must not match")
	}
}

func TestValidPasswordLoginKind(t *testing.T) {
	for _, kind := range []string{"web", "phone", "desktop"} {
		if !ValidPasswordLoginKind(kind) {
			t.Errorf("%q must be accepted", kind)
		}
	}
	for _, kind := range []string{"", "Web", "tablet", "mobile", "desktop "} {
		if ValidPasswordLoginKind(kind) {
			t.Errorf("%q must be rejected", kind)
		}
	}
}
