package verify

import "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/redact"

// SecretFound rejects an item that would carry a credential: a password, token, API key, private key or a connection
// string with a password in it (design 5.5). The tools facet keeps which script, alias or variable holds a secret,
// never the secret itself.
const SecretFound = redact.SecretFound

// Redacted is what a credential is replaced with in a quote that is kept.
const Redacted = redact.Redacted

// SecretReason returns why s carries a credential ("pattern", "key_value", or "entropy"), or "" if clean.
func SecretReason(s string) string {
	return redact.SecretReason(s)
}

// ShannonEntropy returns the base-2 Shannon entropy (bits per byte) of s.
func ShannonEntropy(s string) float64 {
	return redact.ShannonEntropy(s)
}

// Secret says whether a text carries a credential.
func Secret(s string) bool {
	return redact.Secret(s)
}

// Redact replaces every credential in s with Redacted: evidence keeps pointing at its line without carrying the
// secret.
func Redact(s string) string {
	return redact.Redact(s)
}
