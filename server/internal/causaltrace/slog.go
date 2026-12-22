package causaltrace

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
	"unicode/utf8"
)

const (
	// MaxAttrBytes clamps every structured log attribute string value.
	MaxAttrBytes = 256
	redactedVal  = "[redacted]"
)

var sensitiveKeyParts = []string{
	"token", "secret", "password", "passwd", "passphrase", "authorization",
	"bearer", "cookie", "prompt", "body", "content", "payload",
	"credential", "apikey", "privatekey", "accesskey", "sessionkey",
}

var secretTokenPrefixes = []string{
	"jb_", "jd_", "pext_", "sk-", "sk_", "ghp_", "github_pat_", "AKIA",
}

func isSensitiveKey(key string) bool {
	s := strings.ToLower(strings.TrimSpace(key))
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, "-_") {
		s = strings.NewReplacer("-", "", "_", "").Replace(s)
	}
	for _, part := range sensitiveKeyParts {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}

func anySensitiveGroup(groups []string) bool {
	for _, g := range groups {
		if isSensitiveKey(g) {
			return true
		}
	}
	return false
}

// sanitizeString strips CR/LF, scrubs inline secret values/tokens, and clamps s to at most maxBytes valid UTF-8 bytes.
func sanitizeString(s string, maxBytes int) string {
	if s == "" {
		return ""
	}
	if strings.ContainsAny(s, "\r\n") {
		s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s)
	}
	s = scrubSecrets(s)
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// scrubSecrets performs lightweight stdlib redaction of Bearer/Basic credentials, known secret prefixes,
// JWTs, and inline sensitive key=val / key: val pairs without disturbing trace_id, span_id, or lin_* IDs.
func scrubSecrets(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		// 1. Check Bearer / Basic credential scheme at token boundary.
		if (i == 0 || isTokenSep(s[i-1])) && (hasFoldPrefix(s[i:], "bearer ") || hasFoldPrefix(s[i:], "basic ")) {
			schemeLen := 7
			if hasFoldPrefix(s[i:], "basic ") {
				schemeLen = 6
			}
			b.WriteString(s[i : i+schemeLen])
			j := i + schemeLen
			for j < len(s) && s[j] == ' ' {
				b.WriteByte(' ')
				j++
			}
			end := scanSecretValueEnd(s, j)
			if end > j {
				b.WriteString(redactedVal)
				i = end
				continue
			}
			i = j
			continue
		}

		// 2. Scan an identifier/token run for inline key=val / key:val / "key": val or known secret token prefixes / JWT.
		if !isTokenSep(s[i]) {
			tokEnd := i
			for tokEnd < len(s) && !isTokenSep(s[tokEnd]) {
				tokEnd++
			}
			tok := s[i:tokEnd]

			// Check quoted key followed by ':' (e.g. JSON {"token":"secret"} or {'api_key': 'secret'}).
			if i > 0 && (s[i-1] == '"' || s[i-1] == '\'') && tokEnd < len(s) && s[tokEnd] == s[i-1] && isSensitiveKey(tok) {
				k := tokEnd + 1
				for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
					k++
				}
				if k < len(s) && s[k] == ':' {
					b.WriteString(tok)
					b.WriteString(s[tokEnd : k+1])
					i = redactFollowingValue(&b, s, k+1)
					continue
				}
			}

			eq := strings.IndexByte(tok, '=')
			// Check inline key:value or key: value when ':' precedes '=' (so base64 padding in token:YWJjZA==
			// does not leak the value prefix before '=').
			if col := strings.IndexByte(tok, ':'); col > 0 && (eq < 0 || col < eq) && !strings.HasPrefix(tok[col:], "://") {
				key, val := tok[:col], tok[col+1:]
				if isSensitiveKey(key) {
					b.WriteString(tok[:col+1])
					if val != "" {
						valEnd := tokEnd
						if strings.EqualFold(val, "bearer") || strings.EqualFold(val, "basic") {
							valEnd = extendSchemeValueEnd(s, tokEnd)
						}
						b.WriteString(redactedVal)
						i = valEnd
						continue
					}
					i = redactFollowingValue(&b, s, tokEnd)
					continue
				}
				if val != "" && looksLikeSecretToken(val) {
					b.WriteString(tok[:col+1])
					b.WriteString(redactedVal)
					i = tokEnd
					continue
				}
			}

			// Check inline key=value (sensitive key OR secret-shaped value).
			if eq > 0 {
				if isSensitiveKey(tok[:eq]) {
					b.WriteString(tok[:eq+1])
					valStart := i + eq + 1
					valEnd := scanInlineValEnd(s, valStart, tokEnd)
					b.WriteString(redactedVal)
					i = valEnd
					continue
				}
				if looksLikeSecretToken(tok[eq+1:]) {
					b.WriteString(tok[:eq+1])
					b.WriteString(redactedVal)
					i = tokEnd
					continue
				}
			}

			if looksLikeSecretToken(tok) {
				b.WriteString(redactedVal)
				i = tokEnd
				continue
			}
			b.WriteString(tok)
			i = tokEnd
			continue
		}

		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func redactFollowingValue(b *strings.Builder, s string, start int) int {
	j := start
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		b.WriteByte(s[j])
		j++
	}
	if j < len(s) {
		valEnd := scanInlineValEnd(s, j, j)
		if valEnd > j {
			word := s[j:valEnd]
			if strings.EqualFold(word, "bearer") || strings.EqualFold(word, "basic") {
				valEnd = extendSchemeValueEnd(s, valEnd)
			}
			b.WriteString(redactedVal)
			return valEnd
		}
	}
	return j
}

func extendSchemeValueEnd(s string, afterScheme int) int {
	k := afterScheme
	for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
		k++
	}
	if nextEnd := scanInlineValEnd(s, k, k); nextEnd > k {
		return nextEnd
	}
	return afterScheme
}

func hasFoldPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func isTokenSep(c byte) bool {
	switch c {
	case ' ', '\t', '"', '\'', ',', ';', '&', '?', '(', ')', '[', ']', '{', '}':
		return true
	}
	return false
}

func scanSecretValueEnd(s string, start int) int {
	j := start
	for j < len(s) && !isTokenSep(s[j]) {
		j++
	}
	return j
}

func scanInlineValEnd(s string, start, fallback int) int {
	if start >= len(s) {
		return fallback
	}
	if s[start] == '"' || s[start] == '\'' {
		quote := s[start]
		for j := start + 1; j < len(s); j++ {
			if s[j] == '\\' && j+1 < len(s) {
				j++
				continue
			}
			if s[j] == quote {
				return j + 1
			}
		}
		return len(s)
	}
	j := start
	for j < len(s) && !isTokenSep(s[j]) {
		j++
	}
	return j
}

func looksLikeSecretToken(tok string) bool {
	if tok == redactedVal {
		return false
	}
	for _, p := range secretTokenPrefixes {
		if strings.HasPrefix(tok, p) && len(tok) > len(p)+3 {
			return true
		}
	}
	// JWT: eyJ<header>.<payload>.<sig>
	if strings.HasPrefix(tok, "eyJ") && len(tok) >= 24 && strings.Count(tok, ".") == 2 {
		parts := strings.Split(tok, ".")
		return len(parts[0]) >= 6 && len(parts[1]) >= 6 && len(parts[2]) >= 6
	}
	return false
}

// sanitizeAttr redacts sensitive keys/groups and clamps string/any values for single-line logfmt hygiene.
func sanitizeAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		if a.Key == slog.TimeKey || a.Key == slog.LevelKey {
			return a
		}
		if a.Key == slog.MessageKey {
			return slog.String(a.Key, sanitizeString(a.Value.String(), MaxAttrBytes))
		}
	}
	if anySensitiveGroup(groups) || isSensitiveKey(a.Key) {
		return slog.String(a.Key, redactedVal)
	}
	a.Value = a.Value.Resolve()
	switch a.Value.Kind() {
	case slog.KindString:
		return slog.String(a.Key, sanitizeString(a.Value.String(), MaxAttrBytes))
	case slog.KindGroup:
		src := a.Value.Group()
		nextGroups := make([]string, len(groups)+1)
		copy(nextGroups, groups)
		nextGroups[len(groups)] = a.Key
		out := make([]slog.Attr, len(src))
		for i, child := range src {
			out[i] = sanitizeAttr(nextGroups, child)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	case slog.KindAny:
		v := a.Value.Any()
		if v == nil {
			return a
		}
		return slog.String(a.Key, sanitizeString(fmt.Sprint(v), MaxAttrBytes))
	default:
		return a
	}
}

func sanitizeAttrNoTime(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey {
		return slog.Attr{}
	}
	return sanitizeAttr(groups, a)
}

// NewLogger constructs a sanitized log/slog TextHandler logger tagged with component.
// Its output is compatible with errreport.IsErrorLine (explicit level=INFO/WARN/ERROR).
func NewLogger(w io.Writer, component string) *slog.Logger {
	if w == nil {
		w = io.Discard
	}
	h := slog.NewTextHandler(w, &slog.HandlerOptions{
		Level:       slog.LevelInfo,
		ReplaceAttr: sanitizeAttr,
	})
	if component != "" {
		return slog.New(h).With(slog.String("component", sanitizeString(component, 64)))
	}
	return slog.New(h)
}

type logfWriter struct {
	logf func(string, ...any)
}

func (w logfWriter) Write(p []byte) (int, error) {
	if w.logf == nil {
		return len(p), nil
	}
	line := strings.TrimRight(string(p), "\r\n")
	if line != "" {
		// Pass the formatted line directly (escaping '%') so logf adapters that inspect format stay compatible.
		w.logf(strings.ReplaceAll(line, "%", "%%"))
	}
	return len(p), nil
}

// NewLogfAdapter wraps an existing logf callback in a sanitized slog.TextHandler logger.
// Time is omitted because the underlying log.Logger already emits timestamps, leaving
// "level=INFO|WARN|ERROR msg=... component=..." directly parseable by errreport.IsErrorLine.
func NewLogfAdapter(logf func(string, ...any), component string) *slog.Logger {
	if logf == nil {
		return slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	h := slog.NewTextHandler(logfWriter{logf: logf}, &slog.HandlerOptions{
		Level:       slog.LevelInfo,
		ReplaceAttr: sanitizeAttrNoTime,
	})
	if component != "" {
		return slog.New(h).With(slog.String("component", sanitizeString(component, 64)))
	}
	return slog.New(h)
}
