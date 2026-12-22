package redact

import (
	"strings"
	"testing"
)

func TestRedactAndEntropyGuards(t *testing.T) {
	// 86-char high-entropy base64url token inside a URL path must be redacted without wiping surrounding path.
	tok86 := "aB3dE6fG9hI2jK5lM8nO1pQ4rS7tU0vW3xY6zA9bC2dE5fG8hI1jK4lM7nO0pQ3rS6tU9vW2xY5zA8bC1dE4fG"
	if len(tok86) != 86 {
		t.Fatalf("fixture len = %d, want 86", len(tok86))
	}
	if !Secret("https://example.test/api/" + tok86 + "/status") {
		t.Fatalf("expected 86-char high-entropy token in URL path to be detected")
	}
	red := Redact("https://example.test/api/" + tok86 + "/status")
	if strings.Contains(red, tok86) || !strings.Contains(red, Redacted) {
		t.Fatalf("expected 86-char token redacted, got %q", red)
	}
	if !strings.Contains(red, "https://example.test/api/") || !strings.Contains(red, "/status") {
		t.Fatalf("expected surrounding URL preserved, got %q", red)
	}

	// Standard benign identifiers must produce zero false positives.
	benign := []string{
		"d41d8cd98f00b204e9800998ecf8427e",
		"0123456789abcdef0123456789abcdef01234567",
		"e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
		"550e8400-e29b-41d4-a716-446655440000",
		"aGVsbG8td29ybGQtZGVtby0yMDI2",
		"build-artifact-0123456789abcdef0123456789abcdef01234567-20260101T000000Z-abcd1234",
	}
	for _, s := range benign {
		if reason := SecretReason(s); reason != "" {
			t.Errorf("false positive on benign %q: reason=%q H=%.3f", s, reason, ShannonEntropy(s))
		}
	}
}
