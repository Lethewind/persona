package larkgate

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// fakeRisk stands in for lark-cli's --help: the risk levels of a few commands,
// "" for the rest. It is the same deterministic table the node tests use.
func fakeRisk(words []string) string {
	if strings.HasPrefix(strings.Join(words, " "), "event consume ") {
		return "read"
	}
	switch strings.Join(words, " ") {
	case "im +chat-list", "im +messages-search", "im +chat-messages-list", "docs +fetch", "calendar +agenda", "calendar events get", "event consume":
		return "read"
	case "im +messages-send", "im +messages-reply", "im reactions create":
		return "write"
	case "im messages delete":
		return "high-risk-write"
	case "im messages get":
		return LarkCLIMissing
	}
	return ""
}

// Pure command-gate fixtures shared by the relocated engine tests. They are
// the same builders the node package uses (gate_fixture_test.go), kept here so
// the classification/parsing tests run against the engine without a *Node.

// exampleGate is a command gate the way a plugin's assistant.gate makes one:
// `ex METHOD PATH [BODY]` against an example API at base.
func exampleGate(base string, user ...proto.LarkRule) proto.CommandGate {
	return proto.CommandGate{Command: "ex", Script: "example/scripts/ex.sh", Title: "示例",
		Env: map[string]string{"EXAMPLE_BASE": base, "EXAMPLE_TOKEN": "test-token"}, BaseEnv: "EXAMPLE_BASE",
		Secret: []string{"EXAMPLE_TOKEN"}, AllowedEnv: []string{"EXAMPLE_ACCOUNT", "EX_TIMEOUT"},
		Headers: []string{"content-type", "accept", "x-example-account"}, PathPrefix: "/api/v1",
		Rules: append(append([]proto.LarkRule(nil), user...), exampleRules...),
		Actions: []proto.GateAction{
			{Pattern: `^POST /conversations/[^/]+/(messages|files)`, What: "发消息"},
			{Pattern: `^(POST|DELETE) /messages/[^/]+/reactions`, What: "表情回复"},
			{Pattern: `^POST /messages/[^/]+/recall`, What: "撤回消息"},
		}}
}

var exampleRules = []proto.LarkRule{
	{Method: "GET", Path: "/links/open", Action: "confirm"},
	{Method: "GET", Path: "**", Action: "allow"},
	{Method: "HEAD", Path: "**", Action: "allow"},
	{Method: "POST", Path: "/context/harvest", Action: "allow"},
	{Method: "POST", Path: "/search/page", Action: "allow"},
	{Method: "POST", Path: "/conversations", Body: map[string]any{"type": "p2p"}, Action: "allow"},
	{Method: "POST", Path: "/conversations/*/read-position", Action: "allow"},
	{Method: "POST", Path: "/todos/*/complete", Body: map[string]any{"scope": "self"}, Action: "allow"},
	{Method: "*", Path: "**", Action: "confirm"},
}

// olGate is the example gate with its API on host.
func olGate(host string) []proto.CommandGate {
	return []proto.CommandGate{exampleGate("https://" + host)}
}

// olCfg is the example policy configuration.
func olCfg(user ...proto.LarkRule) proto.AssistantLark {
	return proto.AssistantLark{Gates: []proto.CommandGate{exampleGate("", user...)}}
}

// proxiedGate is the example gate as the hub hands it over: its credentials go
// on the requests at the proxy rather than into the assistant environment.
func proxiedGate(base string, user ...proto.LarkRule) proto.CommandGate {
	g := exampleGate(base, user...)
	g.Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer ${EXAMPLE_TOKEN}"}
	return g
}
