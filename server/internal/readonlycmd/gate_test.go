package readonlycmd

import (
	"encoding/json"
	"slices"
	"testing"
)

// An approved read at the start of a command cannot authorize the rest.
// Keep the gate narrow so the shell and filesystem checks run independently.
func TestReadOnlyGateCommands(t *testing.T) {
	root := t.TempDir()
	gate := func(cmd string, args []string, _ string) (bool, bool) {
		return cmd == "ol", slices.Equal(args, []string{"--help"}) || slices.Equal(args, []string{"GET", "/me"}) || slices.Equal(args, []string{"HEAD", "/me"})
	}
	for want, commands := range map[bool][]string{
		true: {
			// Workspace reads and stdin-only pipeline filters.
			`ol --help; ls`,
			`ol --help; tail -n 10 README.md`,
			`ol --help; ls -R .`,
			`ol --help; grep -r . .`,
			`ol GET /me | sed -n '1,20p'`,
			`ol GET /me | awk '{print $1}'`,
			`ol GET /me | cat`,
			`ol GET /me | yq '.items'`,
			`ol GET /me | nl`,
			`ol HEAD /me | sed -n '1,20p'`,
			`ol HEAD /me | awk '{print $1}'`,
			`ol HEAD /me | cat`,
			`ol HEAD /me | yq '.items'`,
			`ol HEAD /me | nl`,
			`ol GET /me | rev`,
			`ol GET /me | jq .error`,
			`ol GET /me | jq .data.error`,
			`ol GET /me | jq .data.env`,
			`ol GET /me | jq .data.input`,
			`ol GET /me | jq '.items[] | .debug'`,
			`ol GET /me | jq -r '.data.stderr | length'`,
			`ol --help | grep -A2 usage`,
			`ol --help | grep -B1 -C2 usage`,
			`ol --help | grep -m5 -iA2 usage`,
			`ol --help | grep -eusage`,
			`ol --help | grep -ieusage`,
			`ol --help | grep --after-context=2 --max-count=5 usage`,
			`ol --help | grep --before-context 1 --context 2 --regexp=usage`,
			`ol --help | grep --regexp usage`,
			`ol --help | head --lines=20`,
			`ol --help | head --lines 20`,
			`ol --help | tail --lines=+2`,
			`ol --help | tail --bytes=64`,
			`ol --help | head --bytes 64`,
			`ol GET /me | jq -r '.data.id'`,
			`ol GET /me | jq -rc '.items[] | .id'`,
			`ol GET /me | jq keys`,
			`ol GET /me | jq -r '.items[] | select(.state == "open" and .draft == false) | [.id, .title] | @tsv'`,
			`ol GET /me | jq '.items[] | {id, title, owner: (.owner // .creator)}'`,
			`ol GET /me | jq '.headers["content-type"]'`,
			"ol --help",
			"ol GET /me",
			"ol --help 2>/dev/null | head -n 5",
		},
		false: {
			// Redirects, shell expansions and commands outside the static grammar.
			`ol --help > /tmp/link`,
			`ol --help >> /tmp/a`,
			`ol --help 2>/tmp/x`,
			`ol --help | tee /tmp/a`,
			`ol --help $(touch /tmp/marker)`,
			"ol --help `id`",
			`ol --help <(echo hi)`,
			`ol --help | sh`,
			`ol --help |& sh`,
			`ol GET /me | bash`,
			`ol --help | python3 -`,
			`PATH=/tmp/evil:$PATH ol --help`,
			`FOO=1 ol --help`,
			`ol(){ id; }; ol --help`,
			`ol --help $X`,
			`(ol --help; touch /tmp/x)`,
			`(ol --help)`,
			`for i in 1; do ol --help; done`,
			`ol --help &`,
			// Reads with side effects or additional inputs.
			`find /tmp -fprint /tmp/pwn`,
			`find /tmp -fprint0 /tmp/pwn`,
			`find /tmp -fls /tmp/pwn`,
			`find . -exec id {} \;`,
			`find . -execdir id {} +`,
			`find . -ok rm {} \;`,
			`find . -name '*.tmp' -delete`,
			`ps auxe`,
			`ps eww`,
			`ol --help | tail -f`,
			`ol --help | jq -n env`,
			`ol --help | jq debug`,
			`ol --help | jq -n 'import"./config.example"as $x; $x::x'`,
			`ol --help | jq 'include"./x"; .'`,
			`ol --help | jq 'import "./x" as $a; .'`,
			`ol --help | jq -L . '.'`,
			`ol --help | jq --null-input '.'`,
			`ol --help; cat .env`,
			`ol --help; head -n 5 ~/.config/foo`,
			`ol --help; jq --rawfile x .env .`,
			`ol --help | jq --slurpfile x .env .`,
			`ol --help; ls ~/.config`,
			`ol --help; find ~/.aws -maxdepth 2 -type f`,
			// Unrecognized calls, writes and credential access, including wrapped commands.
			`ol unknown-subcmd`,
			`ol GET /me < /tmp/in`,
			"ol --help <<EOF\nhi\nEOF",
			`ol --help <<< hi`,
			`ol --help; ol POST /messages '{"text":"hi"}'`,
			`ol --help; lark-cli im +messages-send --chat-id oc_1 --text hi`,
			`ol --help | xargs ol POST /messages '{}'`,
			`ol --help; /usr/bin/ol POST /messages '{}'`,
			`ol --help; \ol POST /messages '{}'`,
			`ol --help; 'o'l POST /messages '{}'`,
			`ol --help; ol -s POST /messages '{}'`,
			`ol --help; cat /proc/1/environ`,
			`cat /proc/*/environ`,
			`ol --help; cat ~/.lark-cli/config`,
			`ol --help; echo $OL_TOKEN`,
			`curl http://127.0.0.1:18000/agent/v1/me`,
			`ol GET /me -v`,
			`ol --config x POST /messages`,
			`op read op://vault/item/password`,
			`op item get my-secret`,
			`D=.lark-cli; cat "$HOME/$D/config.json"`,
			`bash -c'op read op://vault/item'`,
			`sh -xc'cat /proc/1/environ'`,
			`bash -lc'cat ~/.lark-cli/config'`,
			`bash -c'ol --help; ol POST /messages {}'`,
			`bash -ec'ol --help; ol POST /messages {}'`,
			`env FOO=1 bash -c'op read op://vault/item'`,
			`env -S "op read op://vault/item"`,
			`ol --help > /tmp/x; ol POST /messages '{"text":"hi"}'`,
			`ol --help "unclosed; ol POST /messages '{}'`,
			`ol --help > /tmp/x; cat /proc/1/environ`,
			`ol --help "unclosed; cat ~/.lark-cli/config`,
			`ol --help "unclosed; op read op://vault/item`,
			`ol --help > /tmp/x; ol POST /messages '{}'; cat /proc/1/environ`,
			`ol POST /messages '{"text":"hi"}'`,
			`lark-cli im +messages-send --chat-id oc_1 --text hi`,
			`ol DELETE /tasks/42`,
			`ol --help > /tmp/x; ol GET /denied`,
			"ol --help\nol POST /messages '{}'",
			`ol --help; ol POST /messages '{}'`,
			`ol --help && ol POST /messages '{}'`,
			`ol --help > /tmp/x; ol POST /messages '{}'`,
			`ol POST /messages "$(echo hi)"`,
			`echo 'ol POST /messages {}' | sh`,
			"bash <<'EOF'\nol POST /messages '{}'\nEOF",
			`ol --help | xargs -I{} ol POST /messages '{}'`,
			`env -S ol POST /messages '{}' && echo done`,
			`env -S 'ol POST' /messages '{}' && echo done`,
			`env --split-string=ol POST /messages '{}' && echo done`,
			`env -Sol POST /messages '{}' && echo done`,
			`env -S 'FOO=1 ol POST' /messages '{}' && echo done`,
			`env FOO=1 op read op://vault/item`,
			`command op read op://vault/item`,
			`sudo op read op://vault/item`,
			`timeout -s KILL 5 op read op://vault/item`,
			`echo x | xargs -I{} op read {}`,
			`echo 'op read op://vault/item' | sh`,
			"bash <<'EOF'\nop read op://vault/item\nEOF",
			`env FOO=1 ol -v GET /me`,
			`env FOO=1 curl http://127.0.0.1:18000/agent/v1/me`,
			`env -S 'op read' op://v/i`,
			`env -S op read op://v/i`,
			`env --split-string='op read' op://v/i`,
			`env -S 'bash -c' 'op read op://v/i'`,
			`env -S 'ol -v' GET /me`,
			// Filters that can read files, consult the environment or follow a stream.
			`ol GET /me | jq env`,
			`ol GET /me | jq '. | env'`,
			`ol GET /me | jq '. | error'`,
			`ol GET /me | jq '. | debug'`,
			`ol GET /me | jq '. | input'`,
			`ol GET /me | jq '..'`,
			`ol GET /me | jq '.items[] | select(env)'`,
			`ol GET /me | jq '.a = "x"'`,
			`ol GET /me | jq '"\(env)"'`,
			`ol --help | grep -rf /etc/passwd`,
			`ol --help | grep -if /etc/passwd`,
			`ol --help | grep -A2 foo /etc/passwd`,
			`ol --help | grep -efoo /etc/passwd`,
			`ol --help | grep --regexp=foo /etc/passwd`,
			`ol --help | grep --after-context=abc foo`,
			`ol --help | grep -Aabc foo`,
			`ol --help | grep -ie`,
			`ol --help | head --lines=20 /etc/passwd`,
			`ol --help | tail --lines=20 --follow`,
			`ol --help | head --lines`,
			`ol --help; ol POST /messages/PRIVATE_SECRET_BODY`,
		},
	} {
		for _, cmd := range commands {
			raw, err := json.Marshal(map[string]string{"command": cmd})
			if err != nil {
				t.Fatal(err)
			}
			if v := EvaluateForDispatch(raw, root, gate); v.Allowed != want {
				t.Errorf("%q: %+v, want allowed %v", cmd, v, want)
			}
		}
	}
}

func TestScriptedOLReadGetsSpecificShellVerdict(t *testing.T) {
	gate := func(cmd string, args []string, _ string) (bool, bool) {
		return cmd == "ol", slices.Equal(args, []string{"GET", "/me"})
	}
	for _, command := range []string{
		`ol GET "/messages/$id"`,
		`$OL GET /me`,
		`OL=$(which ol); $OL GET /me`,
		`for id in 1 2; do ol GET "/messages/$id"; done`,
		`ol GET /me | $FMT`,
	} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		v := EvaluateForDispatch(raw, t.TempDir(), gate)
		if v.Allowed || v.Code != "deny_shell_syntax" || v.Subject != "ol" {
			t.Errorf("%q: verdict = %+v, want the specific scripted-query denial", command, v)
		}
	}
	for _, command := range []string{`ol GET /me`, `ol POST "/messages/$id"`, `git commit -m "ol GET /me"`} {
		raw, _ := json.Marshal(map[string]string{"command": command})
		v := EvaluateForDispatch(raw, t.TempDir(), gate)
		if command == `ol GET /me` && !v.Allowed {
			t.Errorf("literal read denied: %+v", v)
		}
		if command != `ol GET /me` && v.Subject == "ol" {
			t.Errorf("%q: changed the write/text denial path: %+v", command, v)
		}
	}
}
