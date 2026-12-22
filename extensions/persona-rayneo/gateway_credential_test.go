package main

import (
	"strings"
	"testing"
)

func TestGatewayCredentialRawCompatibility(t *testing.T) {
	tokens := []string{
		"synthetic-placeholder",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJzeW50aGV0aWMifQ.c2lnbmF0dXJl",
		"tok_ABC-123.zy+/=",
		"Bearer",
		"BearerToken",
		"authorization",
		"Authorization:without-space",
		strings.Repeat("a", gatewayTokenMax),
	}
	for _, token := range tokens {
		inputs := []string{token}
		if !strings.EqualFold(token, "bearer") {
			inputs = append(inputs, "  "+token+"\t\n")
		}
		for _, input := range inputs {
			got, state := parseGatewayCredential(input)
			if state != gatewayCredentialOK || got != token {
				t.Fatalf("raw compatibility failed for len=%d: state=%d gotlen=%d", len(token), state, len(got))
			}
		}
	}
	if _, state := parseGatewayCredential("  Bearer  "); state != gatewayCredentialUnsupported {
		t.Fatal("whitespace-padded empty Bearer wrapper accepted")
	}
}

func TestGatewayCredentialSafeWrappers(t *testing.T) {
	const raw = "synthetic-raw-token_123.abc+/="
	cases := []struct {
		name, input string
	}{
		{"bearer", "Bearer " + raw},
		{"bearer-lower", "bearer " + raw},
		{"bearer-tab", "Bearer\t" + raw},
		{"bearer-ows", "  Bearer   " + raw + "  "},
		{"authorization", "Authorization: Bearer " + raw},
		{"authorization-lower", "authorization: bearer " + raw},
		{"authorization-no-space", "Authorization:Bearer " + raw},
		{"authorization-ows", "Authorization : \t Bearer\t" + raw},
		{"json-token", `{"token":"` + raw + `"}`},
		{"json-token-url", `{"token":"` + raw + `","url":"` + gatewayEndpoint + `"}`},
		{"json-token-endpoint", `{"token":"` + raw + `","endpoint":"` + gatewayEndpoint + `"}`},
		{"json-pretty", "{\n  \"token\": \"" + raw + "\",\n  \"url\": \"" + gatewayEndpoint + "\"\n}"},
		{"json-headers", `{"headers":{"Authorization":"Bearer ` + raw + `"},"url":"` + gatewayEndpoint + `"}`},
		{"json-headers-lower", `{"headers":{"authorization":"bearer ` + raw + `"}}`},
		{"json-authorization", `{"authorization":"Bearer ` + raw + `","url":"` + gatewayEndpoint + `"}`},
		{"json-mcp-servers", `{"mcpServers":{"rayneo":{"url":"` + gatewayEndpoint + `","headers":{"Authorization":"Bearer ` + raw + `"}}}}`},
		{"json-mcp-servers-token", `{"mcpServers":{"rayneo":{"url":"` + gatewayEndpoint + `","token":"` + raw + `"}}}`},
		{"json-type-http", `{"type":"http","token":"` + raw + `","url":"` + gatewayEndpoint + `"}`},
		{"json-type-streamable", `{"type":"streamable-http","token":"` + raw + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, state := parseGatewayCredential(tc.input)
			if state != gatewayCredentialOK || got != raw {
				t.Fatalf("state=%d gotmatch=%v", state, got == raw)
			}
		})
	}
	if got, state := parseGatewayCredential("   \t\n"); state != gatewayCredentialMissing || got != "" {
		t.Fatalf("empty input state=%d", state)
	}
}

func TestGatewayCredentialRejectsAmbiguousInjectedAndUnsupported(t *testing.T) {
	const raw = "synthetic-raw-token_123"
	cases := []string{
		// Duplicate/conflicting auth headers and multiple credentials.
		"Bearer " + raw + " extra",
		"Bearer Bearer " + raw,
		"Bearer " + raw + "\r\nAuthorization: Bearer other",
		"Bearer " + raw + "\nInjected: x",
		"Authorization: Bearer " + raw + "\r\nAuthorization: Bearer other",
		"Authorization: Bearer " + raw + "\r\nX-Injected: 1",
		"Authorization: Bearer " + raw + ", Bearer other",
		"Authorization: Basic " + raw,
		"Authorization: Bearer " + raw + " extra",
		"Authorization: Bearer",
		"Bearer ",
		"Bearer\t" + raw + " with space",
		// Empty, prose, controls, non-ASCII, oversize.
		"raw token with spaces",
		"说明文字不是令牌",
		"Bearer " + raw + "\x00",
		"Bearer " + raw + "\x7f",
		strings.Repeat("a", gatewayTokenMax+1),
		strings.Repeat("a", gatewaySecretMax+1),
		// JSON syntax, ambiguity and injection.
		`{}`,
		`[]`,
		`[{"token":"a"}]`,
		`{"token":"a"`,
		`{"token":"a"}{"token":"b"}`,
		`{"token":"a","token":"b"}`,
		`{"token":"a","headers":{"Authorization":"Bearer b"}}`,
		`{"token":"a","authorization":"Bearer b"}`,
		`{"authorization":"Bearer a","headers":{"Authorization":"Bearer b"}}`,
		`{"authorization":"Basic a"}`,
		`{"authorization":"Bearer a","url":"https://evil.example/mcp"}`,
		`{"headers":{"Authorization":"Bearer ` + raw + `","X-Other":"b"}}`,
		`{"headers":{"Authorization":"Bearer a","Authorization":"Bearer b"}}`,
		`{"headers":{"Authorization":"raw-without-scheme"}}`,
		`{"headers":{"Authorization":"Basic abc"}}`,
		`{"headers":{}}`,
		`{"token":"Bearer abc"}`,
		`{"token":"a b"}`,
		`{"token":"a\nb"}`,
		`{"token":123}`,
		`{"token":"a","command":"npx"}`,
		`{"token":"a","unknown":true}`,
		`{"mcpServers":{}}`,
		`{"mcpServers":{"a":{"url":"` + gatewayEndpoint + `","token":"a"},"b":{"url":"` + gatewayEndpoint + `","token":"b"}}}`,
		`{"mcpServers":{"a":{"url":"` + gatewayEndpoint + `"}}}`,
		`{"mcpServers":{"a":{"token":"a"}}}`,
		`{"mcpServers":{"a":{"headers":{"Authorization":"Bearer a"}}}}`,
		`{"mcpServers":{"a":{"url":"` + gatewayEndpoint + `","token":"a"}},"token":"b"}`,
		`{"mcpServers":{"a":{"url":"` + gatewayEndpoint + `","token":"a","headers":{"Authorization":"Bearer b"}}}}`,
		`{"mcpServers":{"a":{"url":"` + gatewayEndpoint + `","token":"a","type":"stdio"}}}`,
		// Foreign, malformed or multiple endpoints.
		`{"token":"a","url":"https://evil.example/mcp"}`,
		`{"token":"a","url":"https://memory-mcp.rayneo.cn/"}`,
		`{"token":"a","url":"https://memory-mcp.rayneo.cn/mcp/"}`,
		`{"token":"a","url":"http://memory-mcp.rayneo.cn/mcp"}`,
		`{"token":"a","url":"https://memory-mcp.rayneo.cn/mcp?x=1"}`,
		`{"token":"a","url":"https://memory-mcp.rayneo.cn/mcp#frag"}`,
		`{"token":"a","url":"https://user@memory-mcp.rayneo.cn/mcp"}`,
		`{"token":"a","url":"https://MEMORY-MCP.RAYNEO.CN/mcp"}`,
		`{"token":"a","url":"https://memory-mcp.rayneo.cn:443/mcp"}`,
		`{"token":"a","url":123}`,
		`{"token":"a","url":"` + gatewayEndpoint + `","endpoint":"` + gatewayEndpoint + `"}`,
		`{"token":"a","endpoint":"https://evil.example/mcp"}`,
		`{"mcpServers":{"a":{"url":"https://evil.example/mcp","token":"a"}}}`,
		`{"mcpServers":{"a":{"endpoint":"https://memory-mcp.rayneo.cn","token":"a"}}}`,
		// Duplicate keys at nested levels.
		`{"mcpServers":{"a":{"url":"` + gatewayEndpoint + `","url":"` + gatewayEndpoint + `","token":"a"}}}`,
		`{"headers":{"Authorization":"Bearer a","authorization":"Bearer b"}}`,
	}
	for i, input := range cases {
		got, state := parseGatewayCredential(input)
		if state != gatewayCredentialUnsupported || got != "" {
			t.Fatalf("case %d accepted/leaked: state=%d tokenlen=%d input-prefix=%q", i, state, len(got), input[:min(len(input), 24)])
		}
	}
	// A wrapper whose token would exceed the bearer bound is rejected, not truncated.
	for _, prefix := range []string{"Bearer ", "Authorization: Bearer ", `{"token":"`} {
		if _, state := parseGatewayCredential(prefix + strings.Repeat("a", gatewayTokenMax+1)); state != gatewayCredentialUnsupported {
			t.Fatalf("oversize wrapper accepted: %q", prefix)
		}
	}
	// Exactly at the bound is accepted for raw and single wrappers.
	maxToken := strings.Repeat("b", gatewayTokenMax)
	for _, input := range []string{maxToken, "Bearer " + maxToken, "Authorization: Bearer " + maxToken} {
		if got, state := parseGatewayCredential(input); state != gatewayCredentialOK || got != maxToken {
			t.Fatalf("boundary token rejected: state=%d", state)
		}
	}
}

func TestGatewayCredentialErrorNeverEchoesInput(t *testing.T) {
	secret := "Bearer SYNTH_SECRET_9f8e7d6c5b4a"
	if got, state := parseGatewayCredential(secret); state != gatewayCredentialOK || got != "SYNTH_SECRET_9f8e7d6c5b4a" {
		t.Fatalf("supported bearer failed: state=%d", state)
	}
	bad := "Authorization: Basic SYNTH_SECRET_9f8e7d6c5b4a"
	got, state := parseGatewayCredential(bad)
	if state != gatewayCredentialUnsupported || got != "" {
		t.Fatalf("unsupported value accepted: state=%d", state)
	}
	for _, text := range []string{gatewayMissingMessage, gatewayFormatMessage, gatewayGrantMessage, gatewayProxyMessage, previewText(previewCredFormat)} {
		if strings.Contains(text, "SYNTH_SECRET") || strings.Contains(text, "Basic") || strings.Contains(text, "Authorization") {
			t.Fatalf("diagnostic echoed credential detail: %q", text)
		}
	}
}
