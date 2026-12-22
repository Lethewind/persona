// Package redact detects and redacts credentials using structured secret prefixes,
// key-value assignment patterns, and Shannon-entropy analysis while avoiding false
// positives on hex digests, UUIDs, commit SHAs, file paths, and short base64 strings.
package redact

import (
	"encoding/base64"
	"math"
	"regexp"
	"strings"
	"unicode"
)

// SecretFound is the rejection code used when an item carries a credential.
const SecretFound = "SECRET"

// Redacted is the placeholder substituted for credentials in kept quotes.
const Redacted = "[secret]"

// Reason codes returned by SecretReason.
const (
	ReasonPattern  = "pattern"
	ReasonKeyValue = "key_value"
	ReasonEntropy  = "entropy"
)

// secretPatterns are specific credential shapes (prefixes, headers, connection strings).
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`\b(AKIA|ASIA)[0-9A-Z]{16}\b`),                                         // AWS access key id
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}\b|\bgithub_pat_[A-Za-z0-9_]{30,}`),       // GitHub
	regexp.MustCompile(`\bsk-(?:ant-|proj-|live-|test-|svcacct-|or-v1-)?[A-Za-z0-9_\-]{20,}`), // OpenAI, Anthropic, Stripe, OpenRouter
	regexp.MustCompile(`\b(?:pk|rk)_(?:live|test)_[A-Za-z0-9]{20,}\b`),                        // Stripe publishable/restricted keys
	regexp.MustCompile(`\bwhsec_[A-Za-z0-9]{24,}\b`),                                          // Webhook signing secrets
	regexp.MustCompile(`\bxox[abprs]-[A-Za-z0-9\-]{10,}`),                                     // Slack
	regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`),                                          // Google API key
	regexp.MustCompile(`\b(?:glpat|glptt|gldt)-[A-Za-z0-9_\-]{20,}`),                          // GitLab tokens
	regexp.MustCompile(`\b(?:hf|gsk|r8|npm)_[A-Za-z0-9]{24,}\b`),                              // HuggingFace, Groq, Replicate, npm
	regexp.MustCompile(`\b(?:xai|pplx)-[A-Za-z0-9_\-]{24,}\b`),                                // xAI, Perplexity
	regexp.MustCompile(`\bpypi-AgEI[A-Za-z0-9_\-]{20,}\b`),                                    // PyPI
	regexp.MustCompile(`\blin_api_[A-Za-z0-9]{24,}\b`),                                        // Linear
	regexp.MustCompile(`\bntn_[A-Za-z0-9]{30,}\b`),                                            // Notion
	regexp.MustCompile(`\bSG\.[A-Za-z0-9_\-]{16,}\.[A-Za-z0-9_\-]{20,}\b`),                    // SendGrid
	regexp.MustCompile(`\bdo[po]_v1_[0-9a-f]{64}\b`),                                          // DigitalOcean
	regexp.MustCompile(`\bsbp_[0-9a-f]{40}\b`),                                                // Supabase
	regexp.MustCompile(`\bvercel_[A-Za-z0-9]{24,}\b`),                                         // Vercel
	regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`),  // JWT
	regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9_\-\.=]{16,}`),                               // Bearer token
	regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.\-]{1,20}://[^\s:/@]*:[^\s@/]{2,}@[^\s]+`),        // URL with embedded password
}

// keyValue matches credential assignments ("password: ...", "api_key=...", etc.).
var keyValue = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:password|passwd|pwd|passphrase|secret|client_secret|app_secret|api[_\-]?key|access[_\-]?key|secret[_\-]?key|private[_\-]?key|auth[_\-]?token|access[_\-]?token|refresh[_\-]?token|token)\b["']?\s*[:=]\s*["']?([\x21-\x7e]{6,})`),
	regexp.MustCompile(`(?i)(?:密码|口令|密钥|令牌|私钥|秘钥|token)\s*(?:是|为|[:：=])\s*["'“]?([\x21-\x7e]{6,})`),
}

// literal reports whether a key-value match carries a literal secret rather than a placeholder or number.
func literal(v string) bool {
	v = strings.Trim(v, `"'“”,;.)`)
	if len(v) < 6 || strings.HasPrefix(v, Redacted) || strings.HasPrefix(v, "$") || strings.HasPrefix(v, "<") || strings.HasPrefix(v, "%") ||
		strings.Trim(v, "*xX.") == "" {
		return false
	}
	digits := 0
	for _, r := range v {
		if unicode.IsDigit(r) {
			digits++
		}
	}
	return digits < len(v)
}

var (
	// paddedBase64 matches standard base64 payloads (>=40 body chars) ending in = or ==, allowing slashes.
	paddedBase64 = regexp.MustCompile(`[A-Za-z0-9+/]{40,}={1,2}`)
	// opaqueSegment matches slash-free opaque tokens so path/URL separators never mask an embedded secret segment.
	opaqueSegment = regexp.MustCompile(`[A-Za-z0-9_\-+]{32,}={0,2}`)
	// opaqueSingleSlash matches unpadded base64-like tokens containing a single slash.
	opaqueSingleSlash = regexp.MustCompile(`[A-Za-z0-9_\-+]{10,}/[A-Za-z0-9_\-+]{10,}={0,2}`)

	hexOnlyRe = regexp.MustCompile(`^[0-9a-fA-F]+$`)
	isoTSRe   = regexp.MustCompile(`^\d{8}(?:T\d{6}Z?)?$`)
	wordRe    = regexp.MustCompile(`^[A-Za-z]+$`)
	digitsRe  = regexp.MustCompile(`^\d+$`)
)

// ShannonEntropy returns the base-2 Shannon entropy (bits per byte) of s.
func ShannonEntropy(s string) float64 {
	n := len(s)
	if n == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < n; i++ {
		counts[s[i]]++
	}
	fn := float64(n)
	var h float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / fn
		h -= p * math.Log2(p)
	}
	return h
}

func isHexOrUUID(s string) bool {
	stripped := strings.NewReplacer("-", "", "_", "").Replace(s)
	return len(stripped) > 0 && hexOnlyRe.MatchString(stripped)
}

// isCompoundBenignID detects structured hyphen/underscore identifiers built exclusively from benign parts
// (words, pure hex digests/SHAs, digits, ISO timestamps, or short low-diversity tags) such as CI run directories.
func isCompoundBenignID(s string) bool {
	parts := strings.FieldsFunc(s, func(r rune) bool { return r == '-' || r == '_' })
	if len(parts) < 3 {
		return false
	}
	for _, p := range parts {
		if p == "" {
			continue
		}
		if hexOnlyRe.MatchString(p) || wordRe.MatchString(p) || digitsRe.MatchString(p) || isoTSRe.MatchString(p) {
			continue
		}
		var up, low, dig int
		for _, r := range p {
			switch {
			case unicode.IsUpper(r):
				up++
			case unicode.IsLower(r):
				low++
			case unicode.IsDigit(r):
				dig++
			}
		}
		classes := 0
		if up > 0 {
			classes++
		}
		if low > 0 {
			classes++
		}
		if dig > 0 {
			classes++
		}
		if len(p) < 16 && classes < 3 {
			continue
		}
		return false
	}
	return true
}

// decodesToPrintableText returns true when a padded base64 token decodes almost entirely to printable ASCII text.
func decodesToPrintableText(s string) bool {
	if !strings.HasSuffix(s, "=") {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw) == 0 {
		return false
	}
	printable := 0
	for _, b := range raw {
		if (b >= 32 && b <= 126) || b == '\t' || b == '\n' || b == '\r' {
			printable++
		}
	}
	return float64(printable)/float64(len(raw)) >= 0.90
}

// isHighEntropySecret classifies an opaque candidate token using Shannon entropy and character-class density,
// excluding hex digests, UUIDs, compound benign IDs, ordinary code identifiers, and short/printable base64.
func isHighEntropySecret(s string) bool {
	body := strings.TrimRight(s, "=")
	if len(body) < 32 {
		return false
	}
	if isHexOrUUID(body) || isCompoundBenignID(body) || decodesToPrintableText(s) {
		return false
	}
	var up, low, dig int
	for _, r := range body {
		switch {
		case unicode.IsUpper(r):
			up++
		case unicode.IsLower(r):
			low++
		case unicode.IsDigit(r):
			dig++
		}
	}
	h := ShannonEntropy(body)
	if dig == 0 {
		return len(body) >= 40 && up >= 4 && low >= 4 && h >= 4.8
	}
	if up >= 3 && low >= 3 && dig >= 3 && h >= 4.2 {
		return true
	}
	if len(body) >= 40 && dig >= 4 && (up+low) >= 8 && h >= 4.5 {
		return true
	}
	if len(body) >= 32 && dig >= 4 && (up+low) >= 6 && h >= 4.6 {
		return true
	}
	return false
}

func isSingleSlashSecret(s string) bool {
	if len(strings.TrimRight(s, "=")) < 36 || strings.Count(s, "/") != 1 {
		return false
	}
	left, right, ok := strings.Cut(s, "/")
	if !ok {
		return false
	}
	// Do not join two ordinary path segments (e.g. lowercase directory/file words).
	if wordRe.MatchString(left) || wordRe.MatchString(strings.TrimRight(right, "=")) {
		return false
	}
	return isHighEntropySecret(s)
}

// SecretReason returns why s is classified as carrying a credential ("pattern", "key_value", or "entropy"),
// or "" when no credential is detected.
func SecretReason(s string) string {
	for _, re := range secretPatterns {
		if re.MatchString(s) {
			return ReasonPattern
		}
	}
	for _, re := range keyValue {
		for _, m := range re.FindAllStringSubmatch(s, -1) {
			if literal(m[1]) {
				return ReasonKeyValue
			}
		}
	}
	for _, m := range paddedBase64.FindAllString(s, -1) {
		if isHighEntropySecret(m) {
			return ReasonEntropy
		}
	}
	for _, m := range opaqueSegment.FindAllString(s, -1) {
		if isHighEntropySecret(m) {
			return ReasonEntropy
		}
	}
	for _, m := range opaqueSingleSlash.FindAllString(s, -1) {
		if isSingleSlashSecret(m) {
			return ReasonEntropy
		}
	}
	return ""
}

// Secret reports whether s carries a credential.
func Secret(s string) bool {
	return SecretReason(s) != ""
}

// Redact replaces every credential in s with Redacted.
func Redact(s string) string {
	for _, re := range secretPatterns {
		s = re.ReplaceAllString(s, Redacted)
	}
	for _, re := range keyValue {
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			if sub := re.FindStringSubmatch(m); sub != nil && literal(sub[1]) {
				return strings.Replace(m, sub[1], Redacted, 1)
			}
			return m
		})
	}
	s = paddedBase64.ReplaceAllStringFunc(s, func(m string) string {
		if isHighEntropySecret(m) {
			return Redacted
		}
		return m
	})
	s = opaqueSegment.ReplaceAllStringFunc(s, func(m string) string {
		if isHighEntropySecret(m) {
			return Redacted
		}
		return m
	})
	s = opaqueSingleSlash.ReplaceAllStringFunc(s, func(m string) string {
		if isSingleSlashSecret(m) {
			return Redacted
		}
		return m
	})
	return s
}
