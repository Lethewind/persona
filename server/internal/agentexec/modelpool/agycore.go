package modelpool

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/aiwire"
)

// AgyNormalStopReason reports whether an ACP session/prompt stopReason is a normal terminal stop.
// Empty/omitted, end_turn, max_tokens, max_turn_requests, and refusal return structured answers (with
// max_tokens setting Truncated and refusal setting Refused and evicting the warm worker); cancelled or
// unknown stop reasons fail closed and destroy the worker.
func AgyNormalStopReason(stopReason string) bool {
	switch stopReason {
	case "", "end_turn", "max_tokens", "max_turn_requests", "refusal":
		return true
	default:
		return false
	}
}

// AgyTimeout reports whether a run ended because its context was cancelled/deadline-exceeded or the OS
// deadline was hit.
func AgyTimeout(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded)
}

// AgyRPCErrorDetail extracts a human-readable detail string from a JSON-RPC error's data payload, accepting
// a plain string, an object with details/message, or a nested error object.
func AgyRPCErrorDetail(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	var obj struct {
		Details string          `json:"details"`
		Message string          `json:"message"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	if s := strings.TrimSpace(cmp.Or(obj.Details, obj.Message)); s != "" {
		return s
	}
	if len(obj.Error) > 0 {
		var errStr string
		if json.Unmarshal(obj.Error, &errStr) == nil {
			return strings.TrimSpace(errStr)
		}
		var nested struct {
			Message string `json:"message"`
			Details string `json:"details"`
		}
		if json.Unmarshal(obj.Error, &nested) == nil {
			return strings.TrimSpace(cmp.Or(nested.Message, nested.Details))
		}
	}
	return ""
}

// AgyAuthError reports whether a JSON-RPC error is an authentication/login failure.
func AgyAuthError(code int, message string, data []byte) bool {
	dataText := string(data)
	if code == -32000 && (IsAgyLoggedOut(message) || IsAgyLoggedOut(dataText)) {
		return true
	}
	return IsAgyLoggedOut(message) || IsAgyLoggedOut(dataText)
}

// AgyPermanentUnsupported distinguishes permanent CLI/protocol incompatibility (no `acp` subcommand,
// missing ACP isolation flags, or JSON-RPC -32601 Method not found) from transient spawn/I/O/auth errors.
func AgyPermanentUnsupported(code int, message, stderr string) bool {
	if code == -32601 || strings.Contains(strings.ToLower(message), "method not found") {
		return true
	}
	if IsIsolationFlagError(stderr) {
		return true
	}
	low := strings.ToLower(stderr)
	for _, needle := range []string{
		"unknown command",
		"unknown subcommand",
		"unrecognized subcommand",
		"invalid subcommand",
		"no such command",
	} {
		if strings.Contains(low, needle) {
			return true
		}
	}
	return false
}

// AgyThoughtLevelUnsupported reports whether a thought_level/effort config rejection is a permanent
// unsupported-option error rather than quota/rate-limit/auth or a transient failure.
func AgyThoughtLevelUnsupported(code int, message string, data []byte) bool {
	combined := message
	if len(data) > 0 {
		combined += " " + string(data)
	}
	if IsAgyLoggedOut(combined) {
		return false
	}
	low := strings.ToLower(combined)
	if strings.Contains(low, "quota") || strings.Contains(low, "rate limit") || strings.Contains(low, "resource_exhausted") || strings.Contains(low, "429") {
		return false
	}
	if code == -32601 || code == -32602 {
		return true
	}
	return strings.Contains(low, "thought_level") ||
		strings.Contains(low, "effort") ||
		strings.Contains(low, "config option") ||
		strings.Contains(low, "config_option") ||
		strings.Contains(low, "invalid option") ||
		strings.Contains(low, "not supported") ||
		strings.Contains(low, "unsupported")
}

// ContainsEffortFold reports whether want matches any value case-insensitively after trimming.
func ContainsEffortFold(values []string, want string) bool {
	for _, v := range values {
		if strings.EqualFold(strings.TrimSpace(v), want) {
			return true
		}
	}
	return false
}

// MapACPUsageValues maps the ACP usage fields to the wire usage shape, preferring the Cached* token names
// when present and falling back to the Cache* aliases.
func MapACPUsageValues(inputTokens, outputTokens, cachedRead, cachedWrite, cacheRead, cacheWrite int) aiwire.Usage {
	if cachedRead == 0 {
		cachedRead = cacheRead
	}
	if cachedWrite == 0 {
		cachedWrite = cacheWrite
	}
	return aiwire.Usage{
		InputTokens:              inputTokens,
		OutputTokens:             outputTokens,
		CacheReadInputTokens:     cachedRead,
		CacheCreationInputTokens: cachedWrite,
	}
}
