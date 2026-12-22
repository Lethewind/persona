package main

import (
	"encoding/json"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	// gatewayTokenMax mirrors the transport bearer header bound locally; the
	// transport package itself is not changed.
	gatewayTokenMax = 8 << 10
	// gatewaySecretMax mirrors the host's secret size bound (16 KiB).
	gatewaySecretMax = 16 << 10
	// gatewayEndpoint is the fixed destination transport already uses. It is
	// only compared with optional endpoint fields in JSON configs; it is never
	// assigned from a credential and never changes the connection target.
	gatewayEndpoint = "https://memory-mcp.rayneo.cn/mcp"
)

type gatewayCredentialState uint8

const (
	// Zero value: direct tests may populate portal fields without setupGateway.
	gatewayCredentialUnknown gatewayCredentialState = iota
	gatewayCredentialOK
	gatewayCredentialMissing
	gatewayCredentialUnsupported
)

// validGatewayToken keeps the exact visible-ASCII bearer bound transport.New
// enforces. Only the extracted raw token reaches transport.New.
func validGatewayToken(s string) bool {
	if len(s) == 0 || len(s) > gatewayTokenMax {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// parseGatewayCredential accepts only an existing raw token, one single
// Bearer / Authorization: Bearer wrapper, or one strict JSON config object
// with a single unambiguous token and, when present, only the exact official
// endpoint. It never returns or logs input-derived details; only a fixed state
// is exposed for diagnostics, and the destination always remains transport's
// fixed endpoint.
func parseGatewayCredential(raw string) (string, gatewayCredentialState) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", gatewayCredentialMissing
	}
	if len(raw) > gatewaySecretMax || len(trimmed) > gatewaySecretMax || !utf8.ValidString(trimmed) {
		return "", gatewayCredentialUnsupported
	}
	// A bare "Bearer" with surrounding whitespace is a malformed empty
	// wrapper, not an opaque raw token. The exact word remains raw-compatible.
	if strings.EqualFold(trimmed, "bearer") && raw != trimmed {
		return "", gatewayCredentialUnsupported
	}
	if trimmed[0] == '{' || trimmed[0] == '[' {
		return parseGatewayCredentialJSON(trimmed)
	}
	if token, matched, ok := parseTopLevelBearer(trimmed); matched {
		if !ok {
			return "", gatewayCredentialUnsupported
		}
		return token, gatewayCredentialOK
	}
	if value, matched := cutAuthorizationHeader(trimmed); matched {
		if token, ok := parseAuthorizationBearer(value); ok {
			return token, gatewayCredentialOK
		}
		// Preserve legacy raw compatibility for opaque visible-ASCII values
		// containing a colon unless they begin a Bearer header attempt.
		if !looksLikeBearerPrefix(value) && validGatewayToken(trimmed) {
			return trimmed, gatewayCredentialOK
		}
		return "", gatewayCredentialUnsupported
	}
	if validGatewayToken(trimmed) {
		return trimmed, gatewayCredentialOK
	}
	return "", gatewayCredentialUnsupported
}

func looksLikeBearerPrefix(value string) bool {
	v := strings.TrimLeft(value, " \t")
	return len(v) >= 6 && strings.EqualFold(v[:6], "bearer")
}

// parseTopLevelBearer distinguishes a wrapper ("Bearer <token>") from an
// opaque raw token such as "Bearer" or "BearerToken". Only a following ASCII
// space or tab marks the wrapper; any other separator falls back to raw token
// validation and therefore fails closed for controls or spaces.
func parseTopLevelBearer(s string) (token string, matched, ok bool) {
	if len(s) <= 6 || !strings.EqualFold(s[:6], "bearer") {
		return "", false, false
	}
	if s[6] != ' ' && s[6] != '\t' {
		return "", false, false
	}
	token, ok = parseAuthorizationBearer(s)
	return token, true, ok
}

// cutAuthorizationHeader matches only "Authorization:" (ASCII case-insensitive,
// optional OWS before the colon). It requires a colon, so a raw token merely
// starting with "authorization" still falls through to raw validation.
func cutAuthorizationHeader(s string) (string, bool) {
	const name = "authorization"
	if len(s) <= len(name) || !strings.EqualFold(s[:len(name)], name) {
		return "", false
	}
	i := len(name)
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	if i >= len(s) || s[i] != ':' {
		return "", false
	}
	return s[i+1:], true
}

// parseAuthorizationBearer accepts one Bearer scheme and one raw token. It
// rejects any control byte (including CR/LF injection), other schemes, extra
// words, multiple headers, and non-ASCII/token whitespace.
func parseAuthorizationBearer(value string) (string, bool) {
	for i := 0; i < len(value); i++ {
		if (value[i] < 0x20 && value[i] != '\t') || value[i] == 0x7f {
			return "", false
		}
	}
	v := strings.TrimLeft(value, " \t")
	v = strings.TrimRight(v, " \t")
	if len(v) < 7 || !strings.EqualFold(v[:6], "bearer") || (v[6] != ' ' && v[6] != '\t') {
		return "", false
	}
	token := strings.TrimLeft(v[6:], " \t")
	if !validGatewayToken(token) {
		return "", false
	}
	return token, true
}

func parseGatewayCredentialJSON(s string) (string, gatewayCredentialState) {
	obj, ok := decodeStrictJSONObject(s)
	if !ok {
		return "", gatewayCredentialUnsupported
	}
	if token, ok := gatewayJSONConfig(obj); ok {
		return token, gatewayCredentialOK
	}
	return "", gatewayCredentialUnsupported
}

// decodeStrictJSONObject parses one JSON object, rejects duplicate keys at
// every depth, rejects trailing data, and caps nesting.
func decodeStrictJSONObject(s string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	value, ok := readStrictJSONValue(dec, 0)
	if !ok {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	obj, ok := value.(map[string]any)
	if !ok || len(obj) == 0 {
		return nil, false
	}
	return obj, true
}

func readStrictJSONValue(dec *json.Decoder, depth int) (any, bool) {
	if depth > 8 {
		return nil, false
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, false
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		switch tok.(type) {
		case string, bool, nil, json.Number:
			return tok, true
		default:
			return nil, false
		}
	}
	switch delim {
	case '{':
		obj := map[string]any{}
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, false
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, false
			}
			if _, duplicate := obj[key]; duplicate {
				return nil, false
			}
			value, ok := readStrictJSONValue(dec, depth+1)
			if !ok {
				return nil, false
			}
			obj[key] = value
		}
		end, err := dec.Token()
		if err != nil {
			return nil, false
		}
		if d, ok := end.(json.Delim); !ok || d != '}' {
			return nil, false
		}
		return obj, true
	case '[':
		var list []any
		for dec.More() {
			value, ok := readStrictJSONValue(dec, depth+1)
			if !ok {
				return nil, false
			}
			list = append(list, value)
		}
		end, err := dec.Token()
		if err != nil {
			return nil, false
		}
		if d, ok := end.(json.Delim); !ok || d != ']' {
			return nil, false
		}
		return list, true
	default:
		return nil, false
	}
}

func gatewayJSONConfig(obj map[string]any) (string, bool) {
	if serversRaw, present := obj["mcpServers"]; present {
		if len(obj) != 1 {
			return "", false
		}
		servers, ok := serversRaw.(map[string]any)
		if !ok || len(servers) != 1 {
			return "", false
		}
		for _, rawServer := range servers {
			server, ok := rawServer.(map[string]any)
			if !ok {
				return "", false
			}
			return gatewayJSONServer(server, true)
		}
		return "", false
	}
	return gatewayJSONServer(obj, false)
}

// gatewayJSONServer supports one flat token/server object. Unknown fields are
// rejected. At most one token source (token or headers.Authorization) and at
// most one endpoint field (url or endpoint) are accepted; an endpoint must
// equal the exact official URL. The MCP single-server form requires endpoint.
func gatewayJSONServer(obj map[string]any, requireEndpoint bool) (string, bool) {
	for key := range obj {
		switch key {
		case "token", "authorization", "headers", "url", "endpoint", "type":
		default:
			return "", false
		}
	}
	if rawType, present := obj["type"]; present {
		kind, ok := rawType.(string)
		if !ok || (kind != "http" && kind != "streamable-http") {
			return "", false
		}
	}
	endpointCount := 0
	for _, key := range []string{"url", "endpoint"} {
		rawEndpoint, present := obj[key]
		if !present {
			continue
		}
		endpointCount++
		value, ok := rawEndpoint.(string)
		if !ok || value != gatewayEndpoint {
			return "", false
		}
	}
	if endpointCount > 1 || (requireEndpoint && endpointCount != 1) {
		return "", false
	}
	token := ""
	tokenSeen := false
	if rawToken, present := obj["token"]; present {
		value, ok := rawToken.(string)
		if !ok || !validGatewayToken(value) {
			return "", false
		}
		token, tokenSeen = value, true
	}
	if rawAuth, present := obj["authorization"]; present {
		if tokenSeen {
			return "", false
		}
		value, ok := rawAuth.(string)
		if !ok {
			return "", false
		}
		parsed, ok := parseAuthorizationBearer(value)
		if !ok {
			return "", false
		}
		token, tokenSeen = parsed, true
	}
	if rawHeaders, present := obj["headers"]; present {
		if tokenSeen {
			return "", false
		}
		headers, ok := rawHeaders.(map[string]any)
		if !ok || len(headers) == 0 {
			return "", false
		}
		authCount := 0
		for key, rawValue := range headers {
			if !strings.EqualFold(key, "authorization") {
				return "", false
			}
			value, ok := rawValue.(string)
			if !ok {
				return "", false
			}
			parsed, ok := parseAuthorizationBearer(value)
			if !ok {
				return "", false
			}
			token, tokenSeen = parsed, true
			authCount++
		}
		if authCount != 1 {
			return "", false
		}
	}
	if !tokenSeen {
		return "", false
	}
	return token, true
}
