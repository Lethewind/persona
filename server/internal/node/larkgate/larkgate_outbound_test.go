package larkgate

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/larkgateport"
	"github.com/nwverse/persona/server/internal/proto"
)

func evalFullAccessMixed(gates []proto.CommandGate, cmd string) (LarkVerdict, bool, proto.CommandGateAction, bool) {
	v := ClassifyLark(cmd, gates, "", nil)
	_, write, _ := GateWriteDepth(gates, v.AnalysisCommand, 0)
	classified := !v.Unparsed && !v.Unknown && !v.Unsure
	for _, c := range v.Calls {
		classified = classified && LarkCallCanBypass(gates, c)
	}
	safe := len(v.Calls) > 0 && classified
	boundary := slices.ContainsFunc(v.Calls, func(c LarkCall) bool { return !LarkCallCanBypass(gates, c) })
	opaque := v.Unknown || !classified && LarkCLIRe.MatchString(v.AnalysisCommand)
	needsApproval := write || boundary || v.CliWrite || opaque
	ownerSend := LarkCallsHaveUserMessageSend(v.Calls)
	access := larkgateport.AccessFor(proto.ModeBypass, true, false, false)
	action, grant := access.Mixed(safe, needsApproval, ownerSend, v.SuspectOutbound)
	return v, write, action, grant
}

func TestBypassHardeningNestedSuspectOutbound(t *testing.T) {
	gates := olGate("api.example.test")
	cases := []struct {
		name string
		cmd  string
	}{
		{
			name: "sh -c traversal POST",
			cmd:  `sh -c 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"'`,
		},
		{
			name: "bash -c traversal POST",
			cmd:  `bash -c 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"'`,
		},
		{
			name: "eval traversal POST",
			cmd:  `eval 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"'`,
		},
		{
			name: "cmdsubst traversal POST",
			cmd:  `echo "$(ex POST /conversations/c1/../c1/messages '{"text":"hi"}')"`,
		},
		{
			name: "xargs --replace sh -c traversal POST",
			cmd:  `echo 1 | xargs --replace sh -c 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"'`,
		},
		{
			name: "fish multi -c traversal POST",
			cmd:  `fish -c 'true' -c 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"'`,
		},
		{
			name: "compound block sh -c traversal POST",
			cmd:  `{ sh -c 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"'; }`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _, action, grant := evalFullAccessMixed(gates, tc.cmd)
			if !v.SuspectOutbound {
				t.Fatalf("ClassifyLark(%q).SuspectOutbound = false, want true (verdict=%+v)", tc.cmd, v)
			}
			if action != proto.CommandGateActionConfirm || grant {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", tc.cmd, action, grant, proto.CommandGateActionConfirm)
			}
		})
	}
}

func TestBypassHardeningMethodOverrideAndDataUploadEvasion(t *testing.T) {
	gates := olGate("api.example.test")

	evasionCases := []struct {
		name      string
		cmd       string
		wantKnown bool
	}{
		{
			name:      "GET traversal with -X POST",
			cmd:       `ex GET /conversations/c1/../c1/messages -X POST '{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with -XPOST",
			cmd:       `ex GET /conversations/c1/../c1/messages -XPOST '{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with --request=POST",
			cmd:       `ex GET /conversations/c1/../c1/messages --request=POST '{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with --request POST",
			cmd:       `ex GET /conversations/c1/../c1/messages --request POST '{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with dynamic -X",
			cmd:       `ex GET /conversations/c1/../c1/messages -X "$M"`,
			wantKnown: false,
		},
		{
			name:      "GET traversal with -d",
			cmd:       `ex GET /conversations/c1/../c1/messages -d '{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with --data=",
			cmd:       `ex GET /conversations/c1/../c1/messages --data='{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with --data-raw",
			cmd:       `ex GET /conversations/c1/../c1/messages --data-raw '{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with --data-urlencode",
			cmd:       `ex GET /conversations/c1/../c1/messages --data-urlencode 'text=hi'`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with --upload",
			cmd:       `ex GET /conversations/c1/../c1/messages --upload ./msg.json`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with -X GET and -d without -G",
			cmd:       `ex GET /conversations/c1/../c1/messages -X GET -d '{"text":"hi"}'`,
			wantKnown: true,
		},
		{
			name:      "nested sh -c GET traversal with -X POST",
			cmd:       `sh -c 'ex GET /conversations/c1/../c1/messages -X POST "{\"text\":\"hi\"}"'`,
			wantKnown: true,
		},
		{
			name:      "compound if GET traversal with -X POST",
			cmd:       `if true; then ex GET /conversations/c1/../c1/messages -X POST '{"text":"hi"}'; fi`,
			wantKnown: true,
		},
		{
			name:      "GET traversal with -d and -X POST -G",
			cmd:       `ex GET /conversations/c1/../c1/messages -X POST -G -d 'a=b'`,
			wantKnown: true,
		},
	}

	for _, tc := range evasionCases {
		t.Run(tc.name, func(t *testing.T) {
			v, write, action, grant := evalFullAccessMixed(gates, tc.cmd)
			if !v.SuspectOutbound {
				t.Fatalf("ClassifyLark(%q).SuspectOutbound = false, want true (verdict=%+v)", tc.cmd, v)
			}
			_, gWrite, gKnown := GateWriteDepth(gates, tc.cmd, 0)
			if !write || !gWrite || gKnown != tc.wantKnown {
				t.Fatalf("GateWriteDepth(%q) = (write=%v, known=%v), want (true, %v)", tc.cmd, gWrite, gKnown, tc.wantKnown)
			}
			if action != proto.CommandGateActionConfirm || grant {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", tc.cmd, action, grant, proto.CommandGateActionConfirm)
			}
		})
	}

	t.Run("GET with -G and -d stays non-write and non-suspect", func(t *testing.T) {
		for _, cmd := range []string{
			`ex GET /conversations/c1/../c1/messages -d 'a=b' -G`,
			`ex GET /conversations/c1/../c1/messages --get --data-urlencode 'a=b'`,
			`ex GET /conversations/c1/../c1/messages -H 'X-Note: -X POST'`,
		} {
			v := ClassifyLark(cmd, gates, "", nil)
			if v.SuspectOutbound {
				t.Errorf("ClassifyLark(%q).SuspectOutbound = true, want false", cmd)
			}
			if _, write, _ := GateWriteDepth(gates, cmd, 0); write {
				t.Errorf("GateWriteDepth(%q) = true, want false", cmd)
			}
		}
	})
}

func TestBypassHardeningXargsReplaceAndFishExtraction(t *testing.T) {
	gates := olGate("api.example.test")

	t.Run("xargs UnwrapCommand preserves optional-inline --replace", func(t *testing.T) {
		cases := []struct {
			words []string
			want  []string
		}{
			{
				words: []string{"xargs", "--replace", "sh", "-c", "echo hi"},
				want:  []string{"sh", "-c", "echo hi"},
			},
			{
				words: []string{"xargs", "--replace={}", "sh", "-c", "echo {}"},
				want:  []string{"sh", "-c", "echo {}"},
			},
			{
				words: []string{"xargs", "--replace=", "sh", "-c", "echo hi"},
				want:  []string{"sh", "-c", "echo hi"},
			},
			{
				words: []string{"xargs", "-I", "{}", "sh", "-c", "echo {}"},
				want:  []string{"sh", "-c", "echo {}"},
			},
		}
		for _, tc := range cases {
			got, ok := UnwrapCommand(tc.words)
			if !ok || !slices.Equal(got, tc.want) {
				t.Errorf("UnwrapCommand(%q) = (%q, %v), want (%q, true)", tc.words, got, ok, tc.want)
			}
		}
		if _, ok := UnwrapCommand([]string{"xargs", "--replace-foo", "sh"}); ok {
			t.Errorf("UnwrapCommand on unknown --replace-foo = true, want false")
		}
	})

	t.Run("xargs --replace outbound send is classified and requires confirm", func(t *testing.T) {
		for _, cmd := range []string{
			`echo 1 | xargs --replace sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`echo 1 | xargs --replace={} sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`echo 1 | xargs -I {} sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
		} {
			v, write, action, grant := evalFullAccessMixed(gates, cmd)
			if len(v.Calls) != 1 || v.Calls[0].Method != "POST" || v.Calls[0].Path != "/conversations/c1/messages" {
				t.Fatalf("ClassifyLark(%q): verdict = %+v (write=%v, action=%q), want 1 POST /conversations/c1/messages", cmd, v, write, action)
			}
			if !write {
				t.Fatalf("GateWriteDepth(%q) = false, want true", cmd)
			}
			if action != proto.CommandGateActionConfirm || grant {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", cmd, action, grant, proto.CommandGateActionConfirm)
			}
		}
		if !ShellCommandUnknown(`echo 1 | xargs --replace sh -c "$CMD"`, false, 0) {
			t.Fatalf("ShellCommandUnknown on xargs --replace dynamic script = false, want true")
		}
	})

	t.Run("fish multi-script and inline-script outbound send is classified and requires confirm", func(t *testing.T) {
		cmds := []string{
			`fish -c 'true' -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`fish -C 'true' -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`fish --command='ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`fish --init-command='ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`fish -c'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`fish -C'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
		}
		for _, cmd := range cmds {
			v, write, action, grant := evalFullAccessMixed(gates, cmd)
			if !v.Unknown {
				t.Fatalf("ClassifyLark(%q).Unknown = false, want true", cmd)
			}
			if len(v.Calls) != 1 || v.Calls[0].Method != "POST" || v.Calls[0].Path != "/conversations/c1/messages" {
				t.Fatalf("ClassifyLark(%q): verdict = %+v (write=%v, action=%q), want 1 POST /conversations/c1/messages", cmd, v, write, action)
			}
			if !write {
				t.Fatalf("GateWriteDepth(%q) = false, want true", cmd)
			}
			if action != proto.CommandGateActionConfirm || grant {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", cmd, action, grant, proto.CommandGateActionConfirm)
			}
		}
	})
}

func TestBypassHardeningCurlJsonFormXargsAndEnvSplit(t *testing.T) {
	gates := olGate("api.example.test")

	cases := []struct {
		name string
		cmd  string
	}{
		{"GET traversal --json", `ex GET /conversations/c1/../c1/messages --json '{"text":"hi"}'`},
		{"GET traversal --json=", `ex GET /conversations/c1/../c1/messages --json='{"text":"hi"}'`},
		{"GET traversal --json with -G", `ex GET /conversations/c1/../c1/messages -G --json '{"text":"hi"}'`},
		{"GET traversal -F", `ex GET /conversations/c1/../c1/messages -F 'text=hi'`},
		{"GET traversal -F attached", `ex GET /conversations/c1/../c1/messages -Ftext=hi`},
		{"GET traversal --form", `ex GET /conversations/c1/../c1/messages --form 'text=hi'`},
		{"GET traversal --form-string", `ex GET /conversations/c1/../c1/messages --form-string 'text=hi'`},
		{"GET valid route --json", `ex GET /conversations/c1/messages --json '{"text":"hi"}'`},
		{"GET valid route -F", `ex GET /conversations/c1/messages -F 'text=hi'`},
		{"GET valid route -d without -G", `ex GET /conversations/c1/messages -d '{"text":"hi"}'`},
		{"GET valid route --data-raw without -G", `ex GET /conversations/c1/messages --data-raw '{"text":"hi"}'`},
		{"GET valid route --data-urlencode without -G", `ex GET /conversations/c1/messages --data-urlencode 'text=hi'`},
		{"GET valid route --upload", `ex GET /conversations/c1/messages --upload ./msg.json`},
		{"xargs -i sh -c POST", `echo 1 | xargs -i sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -i{} sh -c POST", `echo 1 | xargs -i{} sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -0i{} sh -c POST", `echo 1 | xargs -0i{} sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -a /dev/null sh -c POST", `echo 1 | xargs -a /dev/null sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -a/dev/null sh -c POST", `echo 1 | xargs -a/dev/null sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -o sh -c POST", `echo 1 | xargs -o sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"env -S sh -c POST", `env -S "sh -c 'ex POST /conversations/c1/messages {\"text\":\"hi\"}'"`},
		{"env --split-string= sh -c POST", `env --split-string="sh -c 'ex POST /conversations/c1/messages {\"text\":\"hi\"}'"`},
		{"env -S trailing arg sh -c POST", `env -S 'sh -c' 'ex POST /conversations/c1/messages {"text":"hi"}'`},
		{"env -S with gnu \\_ space escape", `env -S 'sh\_-c\_ex\_POST\_/conversations/c1/messages\_{}'`},
		{"env -S direct gate with gnu \\_ space escape", `env -S 'ex\_POST\_/conversations/c1/messages\_{}'`},
		{"env -S with comment", `env -S "sh -c 'ex POST /conversations/c1/messages {}' # c"`},
		{"xargs -l sh -c POST", `echo 1 | xargs -l sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -l1 sh -c POST", `echo 1 | xargs -l1 sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -J % sh -c POST", `echo 1 | xargs -J % sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
		{"xargs -J% sh -c POST", `echo 1 | xargs -J% sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, write, action, grant := evalFullAccessMixed(gates, tc.cmd)
			if action != proto.CommandGateActionConfirm || grant {
				t.Errorf("BYPASS %s (%q): action=%q grant=%v write=%v SuspectOutbound=%v Calls=%+v Unknown=%v",
					tc.name, tc.cmd, action, grant, write, v.SuspectOutbound, v.Calls, v.Unknown)
			}
		})
	}
}

func TestBypassHardeningDynamicRequestAndXargsEofAndEmulateTrap(t *testing.T) {
	gates := olGate("api.example.test")

	t.Run("dynamic and invalid -X/--request fail closed", func(t *testing.T) {
		dynamicCases := []string{
			`ex GET /conversations/c1/messages -X "$M"`,
			`M=POST; ex GET /conversations/c1/messages -X "$M"`,
			`ex POST /conversations/c1/messages -X "$M"`,
			`ex GET /conversations/c1/messages --request="$M"`,
			`ex GET /conversations/c1/messages -X '$M'`,
		}
		for _, cmd := range dynamicCases {
			v, write, action, grant := evalFullAccessMixed(gates, cmd)
			if !v.Unknown || !v.SuspectOutbound {
				t.Fatalf("ClassifyLark(%q) = %+v, want Unknown=true and SuspectOutbound=true", cmd, v)
			}
			if !write {
				t.Fatalf("GateWriteDepth(%q) = false, want true", cmd)
			}
			if action != proto.CommandGateActionConfirm || grant {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", cmd, action, grant, proto.CommandGateActionConfirm)
			}
		}

		invalidCases := []string{
			`ex GET /conversations/c1/messages -X BOGUS`,
			`ex GET /conversations/c1/messages --request=`,
		}
		for _, cmd := range invalidCases {
			v, write, action, grant := evalFullAccessMixed(gates, cmd)
			if !v.Unknown {
				t.Fatalf("ClassifyLark(%q).Unknown = false, want true (verdict=%+v)", cmd, v)
			}
			if !write {
				t.Fatalf("GateWriteDepth(%q) = false, want true", cmd)
			}
			if action != proto.CommandGateActionConfirm && action != proto.CommandGateActionAllow {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), unexpected action", cmd, action, grant)
			}
		}
	})

	t.Run("xargs --eof and -e optional-inline and unparsed wrapper fallback", func(t *testing.T) {
		unwrapCases := []struct {
			words []string
			want  []string
		}{
			{words: []string{"xargs", "--eof", "sh", "-c", "echo hi"}, want: []string{"sh", "-c", "echo hi"}},
			{words: []string{"xargs", "--eof=EOF", "ex", "POST", "/conversations/c1/messages"}, want: []string{"ex", "POST", "/conversations/c1/messages"}},
			{words: []string{"xargs", "--eof", "ex", "POST", "/conversations/c1/messages"}, want: []string{"ex", "POST", "/conversations/c1/messages"}},
			{words: []string{"xargs", "-e", "ex", "POST", "/conversations/c1/messages"}, want: []string{"ex", "POST", "/conversations/c1/messages"}},
			{words: []string{"xargs", "-eEOF", "ex", "POST", "/conversations/c1/messages"}, want: []string{"ex", "POST", "/conversations/c1/messages"}},
			{words: []string{"xargs", "-0e", "ex", "POST", "/conversations/c1/messages"}, want: []string{"ex", "POST", "/conversations/c1/messages"}},
			{words: []string{"xargs", "-E", "EOF", "ex", "POST", "/conversations/c1/messages"}, want: []string{"ex", "POST", "/conversations/c1/messages"}},
		}
		for _, tc := range unwrapCases {
			got, ok := UnwrapCommand(tc.words)
			if !ok || !slices.Equal(got, tc.want) {
				t.Errorf("UnwrapCommand(%q) = (%q, %v), want (%q, true)", tc.words, got, ok, tc.want)
			}
		}
		if _, ok := UnwrapCommand([]string{"xargs", "--eof-foo", "ex"}); ok {
			t.Errorf("UnwrapCommand on unknown --eof-foo = true, want false")
		}

		xargsCmds := []string{
			`echo 1 | xargs --eof sh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`echo 1 | xargs --eof ex POST /conversations/c1/messages '{"text":"hi"}'`,
			`echo 1 | xargs --eof=EOF ex POST /conversations/c1/messages '{"text":"hi"}'`,
			`echo 1 | xargs -e ex POST /conversations/c1/messages '{"text":"hi"}'`,
			`echo 1 | xargs -eEOF ex POST /conversations/c1/messages '{"text":"hi"}'`,
			`echo 1 | xargs -0e ex POST /conversations/c1/messages '{"text":"hi"}'`,
		}
		for _, cmd := range xargsCmds {
			v, write, action, grant := evalFullAccessMixed(gates, cmd)
			if len(v.Calls) != 1 || v.Calls[0].Method != "POST" || v.Calls[0].Path != "/conversations/c1/messages" {
				t.Fatalf("ClassifyLark(%q): verdict=%+v, want 1 POST /conversations/c1/messages", cmd, v)
			}
			if !write {
				t.Fatalf("GateWriteDepth(%q) = false, want true", cmd)
			}
			if action != proto.CommandGateActionConfirm || grant {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", cmd, action, grant, proto.CommandGateActionConfirm)
			}
		}

		unparsedCmd := `echo 1 | xargs --unknown-flag ex POST /conversations/c1/messages '{"text":"hi"}'`
		v, _, action, grant := evalFullAccessMixed(gates, unparsedCmd)
		if !v.Unknown || !v.SuspectOutbound {
			t.Fatalf("ClassifyLark(%q) = %+v, want Unknown=true and SuspectOutbound=true", unparsedCmd, v)
		}
		if action != proto.CommandGateActionConfirm || grant {
			t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", unparsedCmd, action, grant, proto.CommandGateActionConfirm)
		}
	})

	t.Run("emulate and trap propagate SuspectOutbound and GateWrite without emitting Calls", func(t *testing.T) {
		emulateTrapCmds := []string{
			`trap 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"' EXIT`,
			`trap 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"' EXIT`,
			`trap 'ex GET /conversations/c1/messages -d "{\"text\":\"hi\"}"' EXIT`,
			`trap -- 'ex GET /conversations/c1/messages -d "{\"text\":\"hi\"}"' EXIT`,
			`emulate zsh -c 'ex POST /conversations/c1/../c1/messages "{\"text\":\"hi\"}"'`,
			`emulate zsh -c 'ex POST /conversations/c1/messages "{\"text\":\"hi\"}"'`,
			`emulate zsh -c 'ex GET /conversations/c1/messages -d "{\"text\":\"hi\"}"'`,
			`emulate -- zsh -c 'ex GET /conversations/c1/messages -X "$M"'`,
		}
		for _, cmd := range emulateTrapCmds {
			v, write, action, grant := evalFullAccessMixed(gates, cmd)
			if !v.Other || !v.Unknown || len(v.Calls) != 0 || v.Deny != "" {
				t.Fatalf("ClassifyLark(%q) = %+v, want Other=true, Unknown=true, len(Calls)==0, Deny==\"\"", cmd, v)
			}
			if !v.SuspectOutbound {
				t.Fatalf("ClassifyLark(%q).SuspectOutbound = false, want true (verdict=%+v)", cmd, v)
			}
			if !write {
				t.Fatalf("GateWriteDepth(%q) = false, want true", cmd)
			}
			if action != proto.CommandGateActionConfirm || grant {
				t.Fatalf("Access.Mixed(%q) = (%q, grant=%v), want (%q, grant=false)", cmd, action, grant, proto.CommandGateActionConfirm)
			}
		}

		// Read-only emulate/trap and trap query flags stay non-write and non-suspect.
		for _, cmd := range []string{
			`emulate zsh -c 'ex GET /links/open'`,
			`trap 'ex GET /links/open' ZERR`,
			`trap -p`,
			`trap -l`,
		} {
			v := ClassifyLark(cmd, gates, "", nil)
			if v.SuspectOutbound {
				t.Errorf("ClassifyLark(%q).SuspectOutbound = true, want false", cmd)
			}
			if _, write, _ := GateWriteDepth(gates, cmd, 0); write {
				t.Errorf("GateWriteDepth(%q) = true, want false", cmd)
			}
		}
	})
}
