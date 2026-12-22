package transport

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Never wrap transport, decoder or remote errors. They may include secrets.
type failure string

type delayed struct {
	failure
	wait time.Duration
}

// RetryDelay exposes only a validated delay, never raw response metadata.
func RetryDelay(err error) time.Duration {
	var d delayed
	if errors.As(err, &d) {
		return d.wait
	}
	return 0
}
func withDelay(f failure, value string) error {
	var wait time.Duration
	if n, e := strconv.ParseUint(value, 10, 32); e == nil {
		wait = time.Duration(n) * time.Second
	} else if d, e := http.ParseTime(value); e == nil {
		wait = time.Until(d)
	}
	if wait > 0 {
		return delayed{f, min(24*time.Hour, wait)}
	}
	return f
}

func (f failure) Error() string { return string(f) }

// Code returns "" on success, a stable local code for a List or New failure,
// or "unknown" for an unrelated error. It works through %w wrappers.
func Code(err error) string {
	if err == nil {
		return ""
	}
	var d delayed
	if errors.As(err, &d) {
		return string(d.failure)
	}
	var f failure
	if errors.As(err, &f) {
		return string(f)
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	default:
		return "unknown"
	}
}

func safeIOError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	var networkError net.Error
	var dns *net.DNSError
	switch {
	case errors.Is(err, context.Canceled):
		return failure("canceled")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &networkError) && networkError.Timeout():
		return failure("timeout")
	case errors.As(err, &dns):
		return failure("dns_error")
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return failure("tls_eof")
	case isTLSError(err):
		return failure("tls_error")
	default:
		return failure("transport_error")
	}
}

// isTLSError recognizes handshake and certificate failures without retaining
// their raw message. go/types are not required; errors.As covers wrapped errors.
func isTLSError(err error) bool {
	var cert *tls.CertificateVerificationError
	var alert tls.AlertError
	var record tls.RecordHeaderError
	var unknown x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	return errors.As(err, &cert) || errors.As(err, &alert) || errors.As(err, &record) ||
		errors.As(err, &unknown) || errors.As(err, &hostname) || errors.As(err, &invalid)
}

// Match only a leading code or an explicit JSON code. Never echo an arbitrary
// identifier, even one that looks like a well-formed machine-readable code.
func toolError(raw json.RawMessage) error {
	var content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &content) != nil {
		return failure("tool_error")
	}
	for _, block := range content {
		if block.Type != "text" {
			continue
		}
		var retry struct {
			Seconds uint32 `json:"retry_after_seconds"`
		}
		_ = json.Unmarshal([]byte(block.Text), &retry)
		delay := strconv.FormatUint(uint64(retry.Seconds), 10)
		switch textCode(block.Text) {
		case "UNAUTHORIZED", "UNAUTHENTICATED", "401":
			return failure("tool_unauthorized")
		case "SCOPE_DENIED":
			return failure("tool_scope_denied")
		case "ITEM_TOO_LARGE":
			return failure("tool_too_large")
		case "SOURCE_UNAVAILABLE":
			return withDelay("tool_unavailable", delay)
		case "FORBIDDEN", "PERMISSION_DENIED", "403":
			return failure("tool_forbidden")
		case "INVALID_TOKEN", "TOKEN_INVALID":
			return failure("tool_invalid_token")
		case "TOKEN_EXPIRED", "EXPIRED_TOKEN":
			return failure("tool_token_expired")
		case "INVALID_CURSOR", "CURSOR_INVALID":
			return failure("tool_invalid_cursor")
		case "CURSOR_EXPIRED", "EXPIRED_CURSOR":
			return failure("tool_cursor_expired")
		case "INVALID_PARAMS", "INVALID_ARGUMENT", "INVALID_ARGUMENTS":
			return failure("tool_invalid_params")
		case "RATE_LIMITED", "RATE_LIMIT_EXCEEDED", "TOO_MANY_REQUESTS", "429":
			return withDelay("tool_rate_limited", delay)
		case "NOT_FOUND":
			return failure("tool_not_found")
		case "INTERNAL_ERROR", "INTERNAL_SERVER_ERROR":
			return failure("tool_internal_error")
		}
	}
	return failure("tool_error")
}

func textCode(text string) string {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "{") {
		s = jsonCode([]byte(s))
	} else {
		// Plain text forms include [CODE] ..., CODE: ... and code=CODE.
		const separators = "[]:=： \t\n\r"
		s = strings.TrimLeft(s, "[")
		if i := strings.IndexAny(s, separators); i >= 0 &&
			(strings.EqualFold(s[:i], "code") || strings.EqualFold(s[:i], "error")) {
			s = strings.TrimLeft(s[i:], separators)
		}
		if i := strings.IndexAny(s, separators); i >= 0 {
			s = s[:i]
		}
	}
	if len(s) > 64 {
		return ""
	}
	return strings.ToUpper(s)
}

func jsonCode(raw []byte) string {
	type payload struct {
		Code      json.RawMessage `json:"code"`
		Error     json.RawMessage `json:"error"`
		ErrorCode json.RawMessage `json:"error_code"`
	}
	var obj payload
	if json.Unmarshal(raw, &obj) != nil {
		return ""
	}
	if len(obj.Code) == 0 && len(obj.ErrorCode) == 0 && len(obj.Error) > 0 && obj.Error[0] == '{' {
		var nested payload
		if json.Unmarshal(obj.Error, &nested) != nil {
			return ""
		}
		obj = nested
	}
	if len(obj.Code) == 0 {
		obj.Code = obj.ErrorCode
	}
	if len(obj.Code) == 0 {
		obj.Code = obj.Error
	}
	if len(obj.Code) > 0 && obj.Code[0] == '"' {
		var code string
		if json.Unmarshal(obj.Code, &code) != nil {
			return ""
		}
		return code
	}
	return string(obj.Code)
}
