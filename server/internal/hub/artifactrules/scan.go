package artifactrules

import (
	"bytes"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// File is one uploaded or extracted artifact file the content rules inspect. Its fields stay unexported so a new
// library package introduces no exported-field record; NewFile builds it and the accessors read it.
type File struct {
	path        string
	contentType string
	bytes       []byte
}

// NewFile builds a scan input from a file's path, declared content type and bytes.
func NewFile(path, contentType string, data []byte) File {
	return File{path: path, contentType: contentType, bytes: data}
}

// Path is the file's archive-relative path.
func (f File) Path() string { return f.path }

// ContentType is the declared content type, when known.
func (f File) ContentType() string { return f.contentType }

// Bytes are the file's raw contents.
func (f File) Bytes() []byte { return f.bytes }

type secretRule struct {
	name string
	re   *lazyre.Regexp
}

// Linear-time RE2 rules for secret-looking content.
// On first publish/manual upload these produce confirm-card warnings only;
// on auto-update any match forces fallback to owner confirmation.
var secretRules = []secretRule{
	{name: "pem_private_key", re: lazyre.New(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)},
	{name: "persona_token", re: lazyre.New(`\b(?:jd|pe|pl|ps)_[A-Za-z0-9_-]{20,}\b`)},
	{name: "cloud_access_key", re: lazyre.New(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{name: "git_token", re: lazyre.New(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{30,})\b`)},
	{name: "api_key_sk_ant", re: lazyre.New(`\bsk-ant-[A-Za-z0-9_-]{20,}\b`)},
	{name: "api_key_sk", re: lazyre.New(`\bsk-(?:proj-)?[A-Za-z0-9_-]{24,}\b`)},
	{name: "payment_live_key", re: lazyre.New(`\b(?:sk|rk)_live_[A-Za-z0-9]{16,}\b`)},
	{name: "chat_token", re: lazyre.New(`\bxox[baprs]-[A-Za-z0-9-]{16,}\b`)},
	{name: "api_key_aiza", re: lazyre.New(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{name: "bearer_header", re: lazyre.New(`(?i)\bAuthorization\s*[:=]\s*["']?Bearer\s+[A-Za-z0-9._~+/=-]{20,}`)},
	{name: "jwt_token", re: lazyre.New(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
	{name: "secret_assignment", re: lazyre.New(`(?i)\b(?:api_?key|secret_?key|access_?token|private_?key|client_?secret)\s*[:=]\s*["']([A-Za-z0-9._/+=-]{20,})["']`)},
}

// IsTextFile reports whether a file is text-like by content type or extension and therefore worth scanning/injecting.
func IsTextFile(relPath, contentType string) bool {
	if strings.HasPrefix(contentType, "text/") ||
		strings.Contains(contentType, "json") ||
		strings.Contains(contentType, "xml") ||
		strings.Contains(contentType, "javascript") {
		return true
	}
	switch strings.ToLower(path.Ext(relPath)) {
	case ".html", ".htm", ".js", ".mjs", ".css", ".json", ".webmanifest", ".map", ".svg", ".xml", ".txt", ".md", ".csv", ".vtt":
		return true
	}
	return false
}

// PlaceholderSecret reports whether a matched string is an obvious placeholder rather than a real secret.
func PlaceholderSecret(val string) bool {
	low := strings.ToLower(val)
	for _, needle := range []string{"example", "placeholder", "changeme", "your_", "your-", "replace_me", "xxxxxxx", "00000000", "11111111", "dummy", "sample"} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// MaskSnippet returns a non-reversible preview of a matched secret.
func MaskSnippet(match string) string {
	s := strings.TrimSpace(match)
	if len(s) <= 8 {
		return "***"
	}
	if len(s) <= 16 {
		return s[:3] + "..." + s[len(s)-2:]
	}
	return s[:6] + "..." + s[len(s)-4:]
}

// ScanSecrets scans text-like files for secret-looking content and returns masked warnings, at most 20.
func ScanSecrets(files []File) []assistantwire.ArtifactWarning {
	var out []assistantwire.ArtifactWarning
	const maxFindings = 20
	for _, f := range files {
		if !IsTextFile(f.path, f.contentType) || len(f.bytes) == 0 {
			continue
		}
		// Skip files with NUL bytes (binary content misnamed).
		if bytes.IndexByte(f.bytes, 0) >= 0 {
			continue
		}
		lines := strings.Split(string(f.bytes), "\n")
		for idx, line := range lines {
			if len(line) == 0 {
				continue
			}
			// Bound per-line scan window for giant minified bundles.
			scanLine := line
			if len(scanLine) > 64<<10 {
				scanLine = scanLine[:64<<10]
			}
			for _, rule := range secretRules {
				var matched string
				for _, candidate := range rule.re.FindAllString(scanLine, -1) {
					if !PlaceholderSecret(candidate) {
						matched = candidate
						break
					}
				}
				if matched == "" {
					continue
				}
				out = append(out, assistantwire.ArtifactWarning{
					Kind:    assistantwire.ArtifactWarningSecretSuspected,
					Rule:    rule.name,
					File:    f.path,
					Line:    idx + 1,
					Snippet: MaskSnippet(matched),
				})
				if len(out) >= maxFindings {
					return out
				}
				break // one warning per line is sufficient
			}
		}
	}
	return out
}
