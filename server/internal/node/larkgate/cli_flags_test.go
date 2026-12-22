package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func cliGateTestAction(v larkVerdict) string {
	switch {
	case v.Deny != "":
		return "deny"
	case v.Other:
		return "other"
	}
	got := "allow"
	for _, c := range v.Calls {
		if larkDecision(proto.AssistantLark{}, c) == "confirm" {
			got = "confirm"
		}
	}
	if got == "allow" && v.Unsure {
		return "other"
	}
	return got
}

func TestLarkCLIUnambiguousBoolFlags(t *testing.T) {
	needsLarkGate(t)
	// 1. flagOn recognizes unambiguous boolean flags before --dry-run / --help, while unknown/ambiguous flags stay fail-closed.
	for _, tc := range []struct{ cmd, want string }{
		{`lark-cli im +messages-send --chat-id oc_x --text hi --quiet --dry-run`, "allow"},
		{`lark-cli im +messages-send --chat-id oc_x --text hi --raw --dry-run`, "allow"},
		{`lark-cli im +messages-send --chat-id oc_x --text hi --quiet --help`, "allow"},
		{`lark-cli im +messages-send --chat-id oc_x --text hi --future-flag --dry-run`, "confirm"},
		{`lark-cli im +messages-send --chat-id oc_x --text hi --json --dry-run`, "confirm"},
		{`lark-cli im +messages-send --chat-id oc_x --text --dry-run`, "confirm"},
	} {
		v := classifyLark(tc.cmd, nil, "", fakeRisk)
		if got := cliGateTestAction(v); got != tc.want {
			t.Errorf("%s: got %q, want %q (verdict=%+v)", tc.cmd, got, tc.want, v)
		}
	}

	// 2. flagValue preserves --data / --params alongside unambiguous boolean flags and trailing flags, while keeping unknown/ambiguous-before-flag fail-closed.
	for _, tc := range []struct {
		name, cmd, wantBody, wantQuery string
	}{
		{"trailing raw", `lark-cli api POST /open-apis/docs/v1/x --data '{"status":"draft"}' --raw`, `{"status":"draft"}`, ""},
		{"leading raw", `lark-cli api POST /open-apis/docs/v1/x --raw --data '{"status":"draft"}'`, `{"status":"draft"}`, ""},
		{"trailing quiet on params", `lark-cli api POST /open-apis/docs/v1/x --params '{"page_size":10}' --quiet`, "", `{"page_size":10}`},
		{"trailing ambiguous json", `lark-cli api POST /open-apis/docs/v1/x --data '{"status":"draft"}' --json`, `{"status":"draft"}`, ""},
	} {
		v := classifyLark(tc.cmd, nil, "", fakeRisk)
		if len(v.Calls) != 1 || v.Calls[0].Body != tc.wantBody || v.Calls[0].Query != tc.wantQuery {
			t.Errorf("%s: calls=%+v, want body=%q query=%q", tc.name, v.Calls, tc.wantBody, tc.wantQuery)
		}
	}
	if got := flagValue([]string{"--as", "bot", "--future-flag", "--as", "user"}, "--as"); got != "" {
		t.Errorf("unknown flag before --as: got %q, want empty", got)
	}
	if got := flagValue([]string{"--as", "bot", "--json", "--as", "user"}, "--as"); got != "" {
		t.Errorf("ambiguous --json before --as: got %q, want empty", got)
	}

	// 3. larkLoopCLIArgs recognizes unambiguous boolean flags before valued flags in file-read loops.
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{`for id in $(cat ids.txt); do lark-cli docs +fetch --raw --doc "$id"; done`, true},
		{`for q in $(cat queries.txt); do lark-cli im +messages-search --only-unread --query "$q"; done`, true},
		{`for id in $(cat ids.txt); do lark-cli docs +fetch --plain-text --doc "$id"; done`, true},
		{`for id in $(cat ids.txt); do lark-cli docs +fetch --future-flag --doc "$id"; done`, false},
	} {
		if got := larkFileReadLoops(tc.cmd, fakeRisk); got != tc.want {
			t.Errorf("larkFileReadLoops(%s): got %v, want %v", tc.cmd, got, tc.want)
		}
		v := classifyLarkRelaxed(tc.cmd, nil, "", fakeRisk, nil, true)
		allowed := v.Deny == "" && !v.Unsure && !v.Unknown && !v.Dynamic && !v.CliWrite
		if allowed != tc.want {
			t.Errorf("classifyLarkRelaxed(%s): allowed=%v, want %v (verdict=%+v)", tc.cmd, allowed, tc.want, v)
		}
	}
}

func TestLarkCLIUnambiguousValueFlagsDashValues(t *testing.T) {
	needsLarkGate(t)

	// 1. flagOn consumes dash-prefixed values of unambiguous value flags without losing --dry-run / --help.
	for _, tc := range []struct{ cmd, want string }{
		{`lark-cli im +messages-send --chat-id oc_x --text "- item 1" --dry-run`, "allow"},
		{`lark-cli im +messages-send --dry-run --chat-id oc_x --text "- item 1"`, "allow"},
		{`lark-cli docs +update --doc-id d1 --markdown "---" --dry-run`, "allow"},
		{`lark-cli im +messages-send --chat-id oc_x --text "- item 1" --help`, "allow"},
		{`lark-cli im +messages-send --chat-id oc_x --text --dry-run`, "confirm"},
		{`lark-cli im +messages-send --chat-id oc_x --text hi --future-flag --dry-run`, "confirm"},
		{`lark-cli im +messages-send --chat-id oc_x --text hi --json --dry-run`, "confirm"},
	} {
		v := classifyLark(tc.cmd, nil, "", fakeRisk)
		if got := cliGateTestAction(v); got != tc.want {
			t.Errorf("%s: got %q, want %q (verdict=%+v)", tc.cmd, got, tc.want, v)
		}
	}

	// 2. flagValue consumes dash-prefixed values of unambiguous value flags while keeping unknown/ambiguous flags fail-closed.
	if got := flagValue([]string{"--as", "bot", "--text", "- item 1"}, "--as"); got != "bot" {
		t.Errorf("dash-prefixed --text after --as: got %q, want bot", got)
	}
	if got := flagValue([]string{"--text", "- item 1", "--data", `{"ok":true}`}, "--data"); got != `{"ok":true}` {
		t.Errorf("dash-prefixed --text before --data: got %q, want {\"ok\":true}", got)
	}
	if got := flagValue([]string{"--text", "--data", `{"ok":true}`}, "--data"); got != "" {
		t.Errorf("--data consumed as --text value: got %q, want empty", got)
	}
	if got := flagValue([]string{"--as", "bot", "--future-flag", "--as", "user"}, "--as"); got != "" {
		t.Errorf("unknown flag before --as: got %q, want empty", got)
	}

	// 3. A literal --profile in text or after "--" stays data.
	for _, tc := range []struct{ cmd, want string }{
		{`lark-cli im +messages-search --query "--profile"`, "allow"},
		{`lark-cli im +messages-search --query "--profile=dev"`, "allow"},
		{`lark-cli im +messages-search -- --profile`, "allow"},
		{`lark-cli im +messages-send --chat-id oc_x --text "--profile=dev"`, "confirm"},
	} {
		v := classifyLark(tc.cmd, nil, "", fakeRisk)
		if got := cliGateTestAction(v); got != tc.want {
			t.Errorf("%s: got %q, want %q (verdict=%+v)", tc.cmd, got, tc.want, v)
		}
	}
}
