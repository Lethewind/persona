package larkgate

import "strings"

// Command family grants generalize the exact-route "Always allow" key to the binary plus its top-level
// command domain (for example every `lark-cli base ...` call is the family "lark-cli:base"). A family key is
// coarse and carries no record id, token or body, so it is safe to persist as a long-term, cross-conversation
// grant. The message-send boundary below stays outside every family grant.

// familyCLIVersionSegment matches an OpenAPI version segment such as "v1" or "v2".
func familyCLIVersionSegment(s string) bool {
	if len(s) < 2 || s[0] != 'v' && s[0] != 'V' {
		return false
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// CommandFamily returns the stable binary-plus-domain family key for one parsed lark call.
//
// For a lark-cli shortcut/generated command (Method == "CLI") the first command word is the domain:
// "/base/+record-batch-create" -> "lark-cli:base", "/im/+chat-search" -> "lark-cli:im". For the raw
// `lark-cli api METHOD /open-apis/<domain>/...` escape hatch the domain is the first OpenAPI segment after the
// optional "open-apis" prefix and version, so a raw IM call lands in the same "lark-cli:im" family as the
// shortcut. An unparseable route is the explicit "lark-cli:unknown" family, which callers must not grant.
func (g Classifier) CommandFamily(method, path string) string {
	segments := strings.Split(strings.Trim(path, "/"), "/")
	if method == "CLI" {
		if len(segments) == 0 || segments[0] == "" {
			return "lark-cli:unknown"
		}
		return "lark-cli:" + segments[0]
	}
	for len(segments) > 0 && (segments[0] == "open-apis" || familyCLIVersionSegment(segments[0])) {
		segments = segments[1:]
	}
	if len(segments) == 0 || segments[0] == "" {
		return "lark-cli:unknown"
	}
	return "lark-cli:" + segments[0]
}

// messageSendCLIPatterns match lark-cli routes that emit an IM message. They are route-only: flags (including
// --data, --text and --json) never participate, so a send cannot hide inside a parameter or a body. Matching is
// intentionally broad on the im domain; an ambiguous name fails closed and stays behind confirmation.
var messageSendCLIPatterns = []func(string) bool{
	// Shortcut form: `im +messages-send`, `im +messages-reply`, `im +send-dm`, ...
	routePattern(`^CLI /im/\+[^/]*(?:send|reply|forward)[^/]*(?:/|$)`),
	// Generated resource form: `im messages create|reply|send|forward|merge_forward|urgent`. The urgent action has
	// identity-specific suffixes (`urgent_app`, `urgent_phone`, `urgent_sms`), so allow one `_<verb>` suffix.
	routePattern(`^CLI /im/messages/(?:create|reply|send|forward|merge_forward)(?:/|$)`),
	routePattern(`^CLI /im/messages/urgent(?:[_-][a-z]+)?(?:/|$)`),
	// A message id as a positional segment followed by an action: `im messages <id> reply`.
	routePattern(`^CLI /im/messages/[^/]+/(?:reply|forward|send)(?:/|$)`),
	// Thread forwarding and any `<resource>/<send|reply|forward>` action under im.
	routePattern(`^CLI /im/threads/forward(?:/|$)`),
	routePattern(`^CLI /im/[^/]+/(?:send|reply|forward)(?:/|$)`),
}

// messageSendHTTPPatterns match the raw OpenAPI routes the `lark-cli api` escape hatch can reach.
var messageSendHTTPPatterns = []func(string) bool{
	routePattern(`^(?:POST|PUT|PATCH) /(?:open-apis/)?im/(?:v[0-9]+/)?(?:messages|batch_messages)(?:/|$)`),
	routePattern(`^POST /(?:open-apis/)?im/(?:v[0-9]+/)?messages/[^/]+/(?:reply|forward)(?:/|$)`),
	routePattern(`^POST /(?:open-apis/)?im/(?:v[0-9]+/)?threads/[^/]+/(?:reply|messages|forward)(?:/|$)`),
	routePattern(`^POST /(?:open-apis/)?message/(?:v[0-9]+/)?(?:send|batch_send)(?:/|$)`),
}

// IsMessageSend reports whether the parsed call sends, replies to or forwards an IM message. It is the hard
// boundary a command-family grant can never cross. It classifies the canonical route only; shell aliases and
// wrappers are resolved before this point by the node's shell-aware parser, and dynamic/unparseable calls never
// produce a family key in the first place.
func (g Classifier) IsMessageSend(method, path string) bool {
	if i := strings.IndexAny(path, "?#"); i >= 0 {
		path = path[:i]
	}
	target := method + " " + path
	patterns := messageSendCLIPatterns
	if method != "CLI" {
		patterns = messageSendHTTPPatterns
	}
	for _, matches := range patterns {
		if matches(target) {
			return true
		}
	}
	return false
}
