package secgate

import (
	"strings"
	"testing"
)

// TestValidateProxyPathRules carries the ambiguous/traversal path table from
// the node-root gate suite's parse-level cases, asserted against the secgate
// rule the root proxy delegates to.
func TestValidateProxyPathRules(t *testing.T) {
	bad := []string{
		"/agent/v1//maintenance/export",
		"/agent/v1/./maintenance/export",
		"/agent/v1/chats/../maintenance/export",
		"/agent/v1/chats/%2e%2e/maintenance/export",
		"/agent/v1/maintenance%2fexport",
		"/agent/v1/maintenance%5cexport",
		"/agent/v1/maintenance/export%23/safe",
		"/agent/v1/maintenance/export%3f/safe",
		"//secrets/key",
		"/../admin/secret",
		"/agent/v1/%2e/maintenance/export",
		"/agent/v1/chats/.%2E/maintenance/export",
		"/agent/v1/maintenance/export%00",
	}
	for _, raw := range bad {
		if _, err := ValidateProxyPath(strings.TrimPrefix(raw, "/")); err == nil {
			t.Errorf("ValidateProxyPath accepted ambiguous/traversal path %q", raw)
		}
	}
	good := map[string]string{
		"":                                       "/",
		"/agent/v1/me":                           "/agent/v1/me",
		"/agent/v1/conversations/a%20b/messages": "/agent/v1/conversations/a b/messages",
		"/agent/v1/conversations/caf%C3%A9/messages": "/agent/v1/conversations/café/messages",
		"/agent/v1/conversations/feed-1/messages/":   "/agent/v1/conversations/feed-1/messages/",
	}
	for raw, want := range good {
		got, err := ValidateProxyPath(strings.TrimPrefix(raw, "/"))
		if err != nil {
			t.Errorf("ValidateProxyPath(%q) error: %v", raw, err)
			continue
		}
		if got != want {
			t.Errorf("ValidateProxyPath(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestGateEncodingAndContentTypeRules(t *testing.T) {
	if !HasNonIdentityContentEncoding([]string{"gzip"}) {
		t.Error("gzip encoding must be flagged non-identity")
	}
	if HasNonIdentityContentEncoding([]string{"identity"}) {
		t.Error("identity encoding must pass")
	}
	if HasNonIdentityContentEncoding([]string{""}) {
		t.Error("an empty header value is not an encoding")
	}
	if !HasNonIdentityContentEncoding([]string{","}) {
		t.Error("comma-only encoding must fail closed")
	}
	if !HasNonIdentityContentEncoding([]string{"identity, br"}) {
		t.Error("identity plus br must be flagged")
	}
	for _, ct := range []string{"application/json", "application/vnd.api+json", "application/json; charset=utf-8"} {
		if !GateJSONContentType(ct) {
			t.Errorf("GateJSONContentType(%q) = false, want true", ct)
		}
	}
	for _, ct := range []string{"text/plain", "application/xml", ""} {
		if GateJSONContentType(ct) {
			t.Errorf("GateJSONContentType(%q) = true, want false", ct)
		}
	}
	if PassHeader("Authorization", nil) {
		t.Error("authorization must never pass without an explicit allow")
	}
	if !PassHeader("Content-Type", nil) || !PassHeader("X-Custom", []string{"x-custom"}) {
		t.Error("safe/allowed headers must pass")
	}
}
