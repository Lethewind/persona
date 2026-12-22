package larkgate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestScriptedQueryDenialScope(t *testing.T) {
	cfg := olCfg(proto.LarkRule{Method: "GET", Path: "/denied", Action: "deny"})
	cfg.Gates[0].Command = "ol"
	for _, tc := range []struct {
		name, command string
		want          bool
		preserve      bool
		write         bool
	}{
		{name: "variable path", command: `ol GET "/items/$id"`, want: true},
		{name: "variable executable", command: `$OL GET /items/1`, want: true},
		{name: "loop", command: `for id in 1 2; do ol GET "/items/$id"; done`, want: true},
		{name: "literal", command: `ol GET /items/1 | jq .data`, want: false},
		{name: "write", command: `ol POST /items '{}'`, write: true, want: false},
		{name: "explicit confirm read", command: `ol GET /links/open | $FMT`, want: false},
		{name: "explicit deny read", command: `ol GET /denied | $FMT`, want: false},
		{name: "preserved flow", command: `ol GET "/items/$id"`, preserve: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := ClassifyLarkRelaxed(tc.command, cfg.Gates, "", nil, nil, false)
			reason := ScriptedQueryDenial(tc.command, v, cfg, tc.write, tc.preserve, i18n.En)
			if got := reason != ""; got != tc.want {
				t.Fatalf("denial = %v (%q), want %v; verdict=%+v", got, reason, tc.want, v)
			}
			if tc.want && (!strings.Contains(reason, "literal-path") || !strings.Contains(reason, "command substitution")) {
				t.Fatalf("reason lacks the rewrite correction: %q", reason)
			}
		})
	}
}

func TestLiteralQueryPipelinesKeepReadDecision(t *testing.T) {
	if IsLarkFilter([]string{"nl", "input.txt"}) {
		t.Fatal("nl with a file operand is not a stdin filter")
	}
	cfg := olCfg()
	cfg.Gates[0].Command = "ol"
	for _, method := range []string{"GET", "HEAD"} {
		for _, filter := range []string{`sed -n '1,20p'`, `awk '{print $1}'`, "cat", `yq '.items'`, "nl"} {
			command := "ol " + method + " /me | " + filter
			v := ClassifyLarkRelaxed(command, cfg.Gates, "", nil, nil, false)
			if v.Other || v.Unknown || v.Unsure || v.Unparsed || v.Deny != "" || len(v.Unread) != 0 ||
				len(v.Calls) != 1 || LarkDecision(cfg, v.Calls[0]) != "allow" ||
				ScriptedQueryDenial(command, v, cfg, false, false, i18n.En) != "" {
				t.Errorf("%s lost its static read decision: %+v", command, v)
			}
		}
	}
}

func TestScriptedQueryRespectsCompleteVerdict(t *testing.T) {
	cfg := olCfg()
	cfg.Gates[0].Command = "ol"
	v := ClassifyLarkRelaxed("ol GET /me", cfg.Gates, "", nil, nil, false)
	if reason := ScriptedQueryDenial(`bash -c 'ol GET /me'`, v, cfg, false, false, i18n.En); reason != "" {
		t.Fatalf("overrode a complete classification: %s", reason)
	}
}
