package larkgate

import (
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
)

func TestLarkGateZshPrecommandModifiersAndCodeBuiltins(t *testing.T) {
	gates := olGate("")
	for _, tc := range []struct {
		name, command string
		method        string
		unknown       bool
	}{
		{"noglob read", `noglob ex GET /links/open`, "GET", false},
		{"nocorrect read", `nocorrect ex GET /links/open`, "GET", false},
		{"dash read", `- ex GET /links/open`, "GET", false},
		{"noglob write", `noglob ex POST /conversations/7123/messages '{"text":"hi"}'`, "POST", false},
		{"nocorrect write", `nocorrect ex POST /messages/99/recall`, "POST", false},
		{"dash write", `- ex POST /conversations/7123/messages '{"text":"hi"}'`, "POST", false},
		{"emulate read", `emulate zsh -c 'ex GET /links/open'`, "", true},
		{"emulate write", `emulate sh -c 'ex POST /conversations/7123/messages'`, "", true},
		{"emulate -- read", `emulate -- zsh -c 'ex GET /links/open'`, "", true},
		{"emulate -- write", `emulate -- sh -c 'ex POST /messages/99/recall'`, "", true},
		{"trap read", `trap 'ex GET /links/open' ZERR`, "", true},
		{"trap write", `trap 'ex POST /messages/99/recall' ZERR`, "", true},
		{"trap shell action", `trap 'sh -c "ex POST /messages/99/recall"' EXIT`, "", true},
		{"trap -- action", `trap -- 'ex POST /messages/99/recall' EXIT`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := classifyLark(tc.command, gates, "", nil)
			if tc.unknown {
				if !v.Other || !v.Unknown || len(v.Calls) != 0 || v.Deny != "" {
					t.Fatalf("%s: got %+v, want an opaque whole command", tc.command, v)
				}
				return
			}
			if v.Other || v.Unknown || v.Unparsed || v.Unsure || v.Deny != "" || len(v.Calls) != 1 {
				t.Fatalf("%s: got %+v, want one classified call", tc.command, v)
			}
			if v.Calls[0].Method != tc.method {
				t.Fatalf("%s: method %q, want %q", tc.command, v.Calls[0].Method, tc.method)
			}
			if got := larkDecision(olCfg(), v.Calls[0]); got != "confirm" {
				t.Fatalf("%s: decision %q, want confirm", tc.command, got)
			}
			if tc.method == "POST" {
				if _, write := gateWrite(gates, tc.command); !write {
					t.Fatalf("%s: write was not classified as a write", tc.command)
				}
			}
		})
	}
}

func TestGatedWriteInComplexCommands(t *testing.T) {
	for cmd, want := range map[string]bool{
		`for i in 1 2; do ex POST /messages/$i/recall; done`:               true,
		`X=$(date); ex post /conversations/1/messages "{\"text\":\"$X\"}"`: true,
		`bash ~/.claude/skills/example/scripts/ex.sh DELETE /x`:            true,
		`M=POST; ex "$M" /x`:                         true,
		`for i in 1 2; do ex GET /messages/$i; done`: false,
		`echo hello`:                                 false,
		`cat tool.go | grep "ex POST"`:               false,
	} {
		v := classifyLark(cmd, olGate(""), "", nil)
		_, write := gateWrite(olGate(""), cmd)
		got := v.Other && write // followed or not, a write is confirmed
		for _, c := range v.Calls {
			if !v.Other && larkDecision(olCfg(), c) == "confirm" {
				got = true
			}
		}
		if got != want {
			t.Errorf("%s: write caught %v, want %v (other %v)", cmd, got, want, v.Other)
		}
	}
}

func TestLarkCallHasVoiceHardBlocksRespectsGateMode(t *testing.T) {
	gate := exampleGate("https://api.example.test")
	gate.Auth = &proto.GateAuth{Header: "Authorization", Value: "Bearer test-token"}
	call := larkCall{
		Gate:   0,
		Method: "POST",
		Path:   "/conversations/oc_1/messages",
		Body:   `{"text":"我直接帮你把配置改掉"}`, // i18n-ignore: Chinese unprompted-commitment fixture
	}
	for _, tc := range []struct {
		mode proto.OutboundVoiceGateMode
		want bool
	}{
		{"", false},
		{proto.OutboundVoiceGateModeOff, false},
		{proto.OutboundVoiceGateModeAdvisory, false},
		{proto.OutboundVoiceGateModeStrict, true},
	} {
		cfg := proto.AssistantLark{
			Gates:             []proto.CommandGate{gate},
			OutboundVoiceGate: tc.mode,
		}
		if got := larkCallHasVoiceHardBlocks(cfg, call); got != tc.want {
			t.Errorf("mode=%q: larkCallHasVoiceHardBlocks = %v, want %v", tc.mode, got, tc.want)
		}
	}
}
