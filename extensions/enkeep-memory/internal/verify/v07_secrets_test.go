package verify

import (
	"strings"
	"testing"
)

func TestV07SecretsEntropyAndPrefixes(t *testing.T) {
	// Synthetic 86-character high-entropy base64url strings (64 random bytes encoded as 86 chars),
	// including embedded after URL/path slashes so slash separators never mask the token.
	suspicious86Standalone := "aB9kLm2Pq7Rs4Tu8Vw1Xy3Za6Bc0De5Fg9Hi2Jk4Mn7Op1Qr6St8Uv2Wx5Yz0Ab3Cd7Ef9Gh1Ij4Kl6Mn8OpQr"
	suspicious86AfterPath := "https://example.invalid/hooks/v2/aB9kLm2Pq7Rs4Tu8Vw1Xy3Za6Bc0De5Fg9Hi2Jk4Mn7Op1Qr6St8Uv2Wx5Yz0Ab3Cd7Ef9Gh1Ij4Kl6Mn8OpQr"
	suspicious86WithHyphens := "mN4pQ8rS2tU6vW0xY3zA7bC1dE5fG9hI2jK6lM0nO4pQ8rS2tU6vW0xY3zA7bC1-dE5fG9_hI2jK6lM0nO4pQr"
	// Padded base64 secret with multiple slashes (44 chars = 32 random bytes).
	paddedBase64MultiSlash := "7kP9/mN2+qR5/vW8xY1/zA4bC7dE0/fG3hI6jK9lM2nO="
	// Low-uppercase high-entropy token (44 chars, only 1 uppercase letter, mixed lower+digits).
	lowUpperHighEntropy := "a9k2m7p4q8r3s6t1u5v0w2x7y4z8b3c6d1e5f0g2h7A9"

	if len(suspicious86Standalone) != 86 || len(suspicious86WithHyphens) != 86 {
		t.Fatalf("synthetic test fixtures must be 86 chars: got %d and %d", len(suspicious86Standalone), len(suspicious86WithHyphens))
	}

	positives := []struct {
		name   string
		input  string
		reason string
	}{
		{"86char_standalone", suspicious86Standalone, "entropy"},
		{"86char_after_url_slashes", suspicious86AfterPath, "entropy"},
		{"86char_with_url_safe_separators", suspicious86WithHyphens, "entropy"},
		{"padded_base64_multi_slash", paddedBase64MultiSlash, "entropy"},
		{"low_upper_high_entropy", lowUpperHighEntropy, "entropy"},
		{"prefix_huggingface", "export HF_TOKEN=" + "hf_" + "AbCdEfGhIjKlMnOpQrStUvWxYz01234567", "pattern"},
		{"prefix_groq", "key " + "gsk_" + "AbCdEfGhIjKlMnOpQrStUvWxYz01234567", "pattern"},
		{"prefix_xai", "xai-" + "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789", "pattern"},
		{"prefix_webhook", "whsec_" + "AbCdEfGhIjKlMnOpQrStUvWxYz012345", "pattern"},
		{"prefix_npm", "npm_" + "AbCdEfGhIjKlMnOpQrStUvWxYz01234567", "pattern"},
		{"prefix_linear", "lin_api_" + "AbCdEfGhIjKlMnOpQrStUvWxYz012345", "pattern"},
		{"prefix_notion", "ntn_" + "AbCdEfGhIjKlMnOpQrStUvWxYz0123456789", "pattern"},
		{"prefix_sendgrid", "SG." + "abcdefghijklmnop" + ".0123456789abcdefghijkl", "pattern"},
		{"prefix_digitalocean", "dop_v1_" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "pattern"},
		{"prefix_stripe_restricted", "rk_live_" + "AbCdEfGhIjKlMnOpQrStUvWx0123", "pattern"},
		{"prefix_supabase", "sbp_" + "0123456789abcdef0123456789abcdef01234567", "pattern"},
	}
	for _, tc := range positives {
		t.Run("detect_"+tc.name, func(t *testing.T) {
			if got := SecretReason(tc.input); got != tc.reason {
				t.Fatalf("SecretReason(%s) = %q, want %q (H=%.2f)", tc.name, got, tc.reason, ShannonEntropy(tc.input))
			}
			if !Secret(tc.input) {
				t.Fatalf("Secret(%s) = false, want true", tc.name)
			}
			redacted := Redact(tc.input)
			if !strings.Contains(redacted, Redacted) || Secret(redacted) {
				t.Fatalf("Redact(%s) left secret unredacted: %q", tc.name, redacted)
			}
		})
	}

	// Zero false positives on standard 32/40/64-char hex, UUIDs, commit SHAs, short/printable base64,
	// CI run directories, file paths, and CamelCase code identifiers.
	negatives := []struct {
		name  string
		input string
	}{
		{"hex_32_md5", "checksum d41d8cd98f00b204e9800998ecf8427e ok"},
		{"hex_40_commit_sha", "merged commit 0123456789abcdef0123456789abcdef01234567 cleanly"},
		{"hex_64_sha256", "sha256 e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"},
		{"uuid_v4", "session id 550e8400-e29b-41d4-a716-446655440000 finished"},
		{"uuid_uppercase", "trace 6BA7B810-9DAD-11D1-80B4-00C04FD430C8"},
		{"short_base64_16", "sample aGVsbG8gd29ybGQ= encoded"},
		{"short_base64_24", "payload dGVzdC1wYXlsb2FkLTEyMzQ= ready"},
		{"printable_base64_44", "note VGhpcyBpcyBhIHBsYWluIHNlbnRlbmNlIGluIGJhc2U2NA=="},
		{"ci_result_dir_with_sha_and_timestamp", "result build-artifact-0123456789abcdef0123456789abcdef01234567-20260101T000000Z-abcd1234"},
		{"camel_case_identifier", "TestFoldNearDuplicatesAndSupersedeLargePoolParityAndSpeed"},
		{"file_path", "extensions/enkeep-memory/internal/curate/observe_helpers.go"},
		{"ordinary_url", "https://example.com/docs/guides/getting-started/overview"},
		{"placeholder_secret", "api_key=$SERVICE_API_KEY password=<vault-ref>"},
	}
	for _, tc := range negatives {
		t.Run("allow_"+tc.name, func(t *testing.T) {
			if got := SecretReason(tc.input); got != "" {
				t.Fatalf("false positive on %s (%q): reason=%q", tc.name, tc.input, got)
			}
			if Redact(tc.input) != tc.input {
				t.Fatalf("Redact modified benign input %s: got %q", tc.name, Redact(tc.input))
			}
		})
	}
}
