package memorybridge

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

func digest(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		// Length prefixes keep the hash unambiguous when a value contains the
		// separator or NUL.
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = h.Write([]byte(part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func sessionCoordinate(conversationID string) string {
	if len(conversationID) >= 4 && len(conversationID) <= 128 && !hasControl(conversationID) {
		return conversationID
	}
	return "sess_" + digest("session", conversationID)[:32]
}

func topicSourceRef(topicID string) string {
	ref := "topic:" + topicID
	if len(ref) <= 128 {
		return ref
	}
	return "topic:" + digest("topic", topicID)[:32]
}

func hasControl(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) }) >= 0
}

func oneLine(s string, maxBytes int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	return clipBytes(s, maxBytes)
}

func clipBytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "")
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return strings.TrimSpace(s[:end])
}
