package larkgate

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestCommandGatePolicyBypassScriptWireOmitZero(t *testing.T) {
	raw, err := json.Marshal(proto.AssistantLark{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{}" {
		t.Fatalf("zero AssistantLark marshaled as %s, want {}", raw)
	}

	withPolicy := proto.AssistantLark{
		Policy: proto.CommandGatePolicy{RelaxNonGatedBypassScripts: true},
	}
	raw, err = json.Marshal(withPolicy)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"policy":{"relax_non_gated_bypass_scripts":true}}`
	if string(raw) != want {
		t.Fatalf("AssistantLark with switch 2 marshaled as %s, want %s", raw, want)
	}

	var decoded proto.AssistantLark
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if !decoded.Policy.Equal(withPolicy.Policy) {
		t.Fatalf("round-trip policy = %+v, want %+v", decoded.Policy, withPolicy.Policy)
	}
}

func TestGateMentionedAnywhereAndStrippedHeredocs(t *testing.T) {
	gates := []proto.CommandGate{
		{Command: "ol", Script: "example/scripts/ol.sh"},
		{Command: "ex", Script: "example/scripts/ex.sh"},
	}

	// Non-matches: substrings inside ordinary words must not false-positive.
	for _, benign := range []string{
		`ADMIN=~/bin/example-admin; $ADMIN POST /api/items /tmp/item.json | jq .`,
		`for folder in tool control protocol; do CMD=./check.sh; $CMD "$folder"; done`,
		`exit 0; export FOO=bold`,
	} {
		if gateMentionedAnywhere(gates, benign) {
			t.Fatalf("gateMentionedAnywhere(%q) = true, want false", benign)
		}
		if textMentionsGateOrCLI(gates, benign) {
			t.Fatalf("textMentionsGateOrCLI(%q) = true, want false", benign)
		}
	}

	// Matches: command names, script paths, basenames, quote-obfuscated words.
	for _, mentioned := range []string{
		`G=ol; $G POST /items '{}'`,
		`env -S "ol POST /items '{}'"`,
		`python3 -c 'import subprocess; subprocess.run(["ex", "POST", "/items"])'`,
		`bash /tmp/example/scripts/ol.sh GET /me`,
		`./ex.sh POST /items`,
		`L=lark"-"cli; $L im +messages-send`,
		`G=e"x"; $G POST /items`,
	} {
		if !textMentionsGateOrCLI(gates, mentioned) {
			t.Fatalf("textMentionsGateOrCLI(%q) = false, want true", mentioned)
		}
	}

	// Stripped heredoc detection: benign heredoc is false; CLI/gate inside heredoc is true.
	benignHdoc := "cat <<'PY' > /tmp/p.py\nprint('hello tool world')\nPY\npython3 /tmp/p.py"
	if strippedHeredocsMentionGateOrCLI(benignHdoc, gates) {
		t.Fatalf("strippedHeredocsMentionGateOrCLI(benign) = true, want false")
	}
	for _, badHdoc := range []string{
		"cat <<'EOF' > /tmp/s.sh\nlark-cli im +messages-send --text hi\nEOF\nbash /tmp/s.sh",
		"cat <<'EOF' > /tmp/s.sh\nlark\"-\"cli im +messages-send --text hi\nEOF\nbash /tmp/s.sh",
		"cat <<'EOF' > /tmp/s.sh\nol POST /conversations/1/messages '{}'\nEOF\nbash /tmp/s.sh",
		"bash <<< 'lark-cli im +messages-send --text hi'",
	} {
		if !strippedHeredocsMentionGateOrCLI(badHdoc, gates) {
			t.Fatalf("strippedHeredocsMentionGateOrCLI(%q) = false, want true", badHdoc)
		}
	}
}
