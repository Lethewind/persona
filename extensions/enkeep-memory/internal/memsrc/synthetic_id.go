package memsrc

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	// syntheticIDMaxLen mirrors the Hub memory_extension_wire ID ceiling (128 ASCII chars).
	syntheticIDMaxLen = 128
	// syntheticIDHashPrefix separates the content-free kind prefix from the 64-bit hex digest.
	syntheticIDHashPrefix = ":h-"
	// syntheticIDHashHexLen is 16 lowercase hex chars (64 bits of SHA-256).
	syntheticIDHashHexLen = 16
)

// ValidID reports whether id satisfies the Hub's strict ASCII memory entry ID regex:
// ^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$
func ValidID(id string) bool {
	return idRe.MatchString(id)
}

// SyntheticID is the exported wrapper around syntheticID for cross-package callers.
func SyntheticID(kind, key string) string {
	return syntheticID(kind, key)
}

// syntheticID generates a deterministic, Hub-compliant ASCII ID of the form "<kind>:h-<16-hex>"
// that strictly satisfies ^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$ for arbitrary Unicode, punctuation,
// empty, or overly long kind/key inputs.
func syntheticID(kind, key string) string {
	rawKind := strings.TrimSpace(kind)
	rawKey := strings.TrimSpace(key)
	cleanKind := sanitizeSyntheticKind(rawKind)

	// Cap kind length so cleanKind + ":h-" + 16 hex chars never exceeds 128 bytes.
	maxKindLen := syntheticIDMaxLen - len(syntheticIDHashPrefix) - syntheticIDHashHexLen
	if len(cleanKind) > maxKindLen {
		cleanKind = strings.TrimRight(cleanKind[:maxKindLen], "._:-")
		if cleanKind == "" || !isASCIIAlphaNum(cleanKind[0]) {
			cleanKind = "syn"
		}
	}

	h := sha256.Sum256([]byte(rawKind + "\x00" + rawKey))
	return cleanKind + syntheticIDHashPrefix + hex.EncodeToString(h[:syntheticIDHashHexLen/2])
}

func sanitizeSyntheticKind(raw string) string {
	if raw == "" {
		return "syn"
	}
	parts := strings.Split(strings.ToLower(raw), ":")
	var kept []string
	for _, p := range parts {
		var b strings.Builder
		b.Grow(len(p))
		lastSep := false
		for i := 0; i < len(p); i++ {
			c := p[i]
			switch {
			case (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9'):
				b.WriteByte(c)
				lastSep = false
			case c == '.' || c == '_' || c == '-':
				if b.Len() > 0 && !lastSep {
					b.WriteByte(c)
					lastSep = true
				}
			default:
				if b.Len() > 0 && !lastSep {
					b.WriteByte('-')
					lastSep = true
				}
			}
		}
		seg := strings.Trim(b.String(), "._-")
		if seg != "" {
			kept = append(kept, seg)
		}
	}
	if len(kept) == 0 {
		return "syn"
	}
	out := strings.Join(kept, ":")
	if !isASCIIAlphaNum(out[0]) {
		out = "s-" + out
	}
	return out
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}
