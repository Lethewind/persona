package larkgate

import (
	"bytes"
	"encoding/json"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/actionbatch"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
)

var GateAuthRef = lazyre.New(`\$\{([A-Z_][A-Z0-9_]*)\}`)

// The small pure gate helpers below were moved from internal/node/gateproxy.go
// with the Lark gate engine so the package no longer reaches into the node root.

func GateAgentToken(g proto.CommandGate) (string, bool) {
	if execpolicy.GatePathPrefix(g.PathPrefix) != "/agent/v1" || g.Auth == nil || !strings.EqualFold(g.Auth.Header, "Authorization") {
		return "", false
	}
	token, ok := strings.CutPrefix(GateAuthValue(g.Auth.Value, g.Env), "Bearer ")
	token = strings.TrimSpace(token)
	return token, ok && token != ""
}

func NormalizeAgentAccount(account string) string {
	if account == "1" {
		return ""
	}
	return account
}

func GateAgentQueryAccount(raw string) string {
	query, _ := url.ParseQuery(raw)
	return query.Get("ol_account")
}

func GateAgentAccountHeader(g proto.CommandGate) string {
	for i := len(g.Headers) - 1; i >= 0; i-- {
		if strings.HasSuffix(g.Headers[i], "-account") {
			return g.Headers[i]
		}
	}
	return ""
}

func GateAgentAccountEnv(g proto.CommandGate) string {
	for i := len(g.AllowedEnv) - 1; i >= 0; i-- {
		if strings.HasSuffix(strings.ToLower(g.AllowedEnv[i]), "_account") {
			return g.AllowedEnv[i]
		}
	}
	return ""
}

func IsAmbiguousJSONPayload(raw []byte) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	if !utf8.Valid(raw) {
		return true
	}
	trimmed := bytes.TrimLeftFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) })
	if len(trimmed) == 0 {
		return false
	}
	if json.Valid(trimmed) {
		return true
	}
	var first any
	return json.NewDecoder(bytes.NewReader(trimmed)).Decode(&first) == nil
}

func DecodeGateJSON(data []byte) (any, bool) { return actionbatch.DecodeJSON(data) }

func InspectableJSONObject(data []byte) bool {
	v, ok := DecodeGateJSON(data)
	if !ok {
		return false
	}
	_, isObj := v.(map[string]any)
	return isObj
}

func GateJSONEqual(a, b any) bool { return actionbatch.EqualJSON(a, b) }

func GateAuthValue(tmpl string, env map[string]string) string {
	return GateAuthRef.ReplaceAllStringFunc(tmpl, func(m string) string { return env[m[2:len(m)-1]] })
}
