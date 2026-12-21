package kb

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// OpaqueEntityHandle derives the short public alias component for a raw KB entity key without embedding that key.
func OpaqueEntityHandle(rawKey string) string {
	sum := sha256.Sum256([]byte(rawKey))
	return hex.EncodeToString(sum[:4])
}

// SelectDisplayURL returns the first safe HTTP(S) display URL among candidates. Control characters and explicitly
// unsafe schemes fail closed; benign non-HTTP(S) URIs are simply omitted.
func SelectDisplayURL(candidates []string) (string, error) {
	selected := ""
	for _, raw := range candidates {
		for _, r := range raw {
			if unicode.IsControl(r) {
				return "", errors.New("knowledge: stored entity URL contains control characters")
			}
		}
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		switch extractURIScheme(trimmed) {
		case "javascript", "data", "vbscript":
			return "", fmt.Errorf("knowledge: stored entity URL uses unsafe scheme %q", extractURIScheme(trimmed))
		case "http", "https":
			if selected == "" {
				selected = trimmed
			}
		}
	}
	return selected, nil
}

func extractURIScheme(s string) string {
	colon := strings.IndexByte(s, ':')
	if colon <= 0 {
		return ""
	}
	cand := s[:colon]
	for i := 0; i < len(cand); i++ {
		c := cand[i]
		isAlpha := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isAlpha {
				return ""
			}
		} else if !isAlpha && !isDigit && c != '+' && c != '-' && c != '.' {
			return ""
		}
	}
	return strings.ToLower(cand)
}
