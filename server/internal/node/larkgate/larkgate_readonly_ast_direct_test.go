package larkgate

import "testing"

func TestLarkReadOnlyNodeAndSedUnbufferedFalsePositives(t *testing.T) {

	for _, tc := range []struct {
		name  string
		words []string
		want  bool
	}{
		// Positive regressions: node inline eval/print flags and sed -u/--unbuffered.
		{name: "node -pe", words: []string{"node", "-pe", "1 + 2"}, want: true},
		{name: "node --eval=", words: []string{"node", "--eval=console.log(1 + 2)"}, want: true},
		{name: "node --no-warnings -pe", words: []string{"node", "--no-warnings", "-pe", "1 + 2"}, want: true},
		{name: "node --no-deprecation --eval=", words: []string{"node", "--no-deprecation", "--eval=1 + 2"}, want: true},
		{name: "sed -u", words: []string{"sed", "-u", "s/foo/bar/g"}, want: true},
		{name: "sed -nu", words: []string{"sed", "-nu", "1,10p"}, want: true},
		{name: "sed --unbuffered", words: []string{"sed", "--unbuffered", "s/foo/bar/g"}, want: true},

		// Adversarial controls stay rejected.
		{name: "node -pe require rejected", words: []string{"node", "-pe", `require("child_process")`}, want: false},
		{name: "node --eval= eval rejected", words: []string{"node", `--eval=eval("x")`}, want: false},
		{name: "node -r preload with -pe rejected", words: []string{"node", "-r", "preload.js", "-pe", "1 + 2"}, want: false},
		{name: "node -pe missing code rejected", words: []string{"node", "-pe"}, want: false},
		{name: "node -ep invalid cluster rejected", words: []string{"node", "-ep", "1 + 2"}, want: false},
		{name: "node --eval= after operand rejected", words: []string{"node", "script.js", "--eval=1"}, want: false},
		{name: "sed -ui in-place rejected", words: []string{"sed", "-ui", "s/a/b/"}, want: false},
		{name: "sed --unbuffered=1 rejected", words: []string{"sed", "--unbuffered=1", "s/a/b/"}, want: false},
		{name: "sed -u exec flag rejected", words: []string{"sed", "-u", "s/a/b/e"}, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := selfContainedCode(tc.words); got != tc.want {
				t.Errorf("selfContainedCode(%q) = %v, want %v", tc.words, got, tc.want)
			}
		})
	}

	risk := larkRisk(func(cmd []string) string {
		if len(cmd) >= 2 && cmd[0] == "docs" && cmd[1] == "+fetch" {
			return "read"
		}
		return ""
	})
	cwd := t.TempDir()
	for _, tc := range []struct {
		name, command          string
		wantUnknown, wantOther bool
	}{
		{name: "node -pe pipeline", command: `lark-cli docs +fetch --doc-id example | node -pe '1 + 2'`, wantUnknown: false, wantOther: true},
		{name: "node --eval= pipeline", command: `lark-cli docs +fetch --doc-id example | node --eval='console.log(1)'`, wantUnknown: false, wantOther: true},
		{name: "sed -u pipeline", command: `lark-cli docs +fetch --doc-id example | sed -u 's/foo/bar/g'`, wantUnknown: false, wantOther: false},
		{name: "sed --unbuffered pipeline", command: `lark-cli docs +fetch --doc-id example | sed --unbuffered -n '1,10p'`, wantUnknown: false, wantOther: false},
		{name: "fgrep pipeline", command: `lark-cli docs +fetch --doc-id example | fgrep -i 'hello'`, wantUnknown: false, wantOther: false},
		{name: "yq pipeline", command: `lark-cli docs +fetch --doc-id example | yq '.data.items'`, wantUnknown: false, wantOther: false},
		{name: "yq eval pipeline", command: `lark-cli docs +fetch --doc-id example | yq eval '.data.items'`, wantUnknown: false, wantOther: false},
		{name: "fgrep file operand stays other", command: `lark-cli docs +fetch --doc-id example | fgrep 'hello' /etc/passwd`, wantUnknown: false, wantOther: true},
		{name: "yq file operand stays other", command: `lark-cli docs +fetch --doc-id example | yq '.data' secret.yaml`, wantUnknown: false, wantOther: true},
		{name: "node --no-warnings heredoc pipeline", command: "lark-cli docs +fetch --doc-id example | node --no-warnings <<'EOF'\nconsole.log(1 + 2)\nEOF", wantUnknown: false, wantOther: true},
		{name: "node --no-warnings dash heredoc pipeline", command: "lark-cli docs +fetch --doc-id example | node --no-warnings - <<'EOF'\nconsole.log(1 + 2)\nEOF", wantUnknown: false, wantOther: true},
		{name: "node --no-deprecation heredoc pipeline", command: "lark-cli docs +fetch --doc-id example | node --no-deprecation <<'EOF'\nconsole.log(1 + 2)\nEOF", wantUnknown: false, wantOther: true},
		{name: "node --no-warnings heredoc require blocked", command: "lark-cli docs +fetch --doc-id example | node --no-warnings <<'EOF'\nrequire('child_process').execSync('id')\nEOF", wantUnknown: true, wantOther: true},
		{name: "node --require heredoc blocked", command: "lark-cli docs +fetch --doc-id example | node --require ./evil.js <<'EOF'\nconsole.log(1)\nEOF", wantUnknown: true, wantOther: true},
		{name: "node --input-type=module heredoc blocked", command: "lark-cli docs +fetch --doc-id example | node --input-type=module <<'EOF'\nimport cp from 'child_process'\nEOF", wantUnknown: true, wantOther: true},
		{name: "node -pe require blocked", command: `lark-cli docs +fetch --doc-id example | node -pe 'require("child_process")'`, wantUnknown: true, wantOther: true},
		{name: "node --eval= eval blocked", command: `lark-cli docs +fetch --doc-id example | node --eval='eval("x")'`, wantUnknown: true, wantOther: true},
		{name: "sed -ui blocked", command: `lark-cli docs +fetch --doc-id example | sed -ui 's/a/b/' /tmp/x`, wantUnknown: true, wantOther: true},
	} {
		t.Run("classify/"+tc.name, func(t *testing.T) {
			v := classifyLark(tc.command, nil, cwd, risk)
			if v.Unknown != tc.wantUnknown || v.Other != tc.wantOther {
				t.Errorf("classifyLark(%q) unknown=%v other=%v, want unknown=%v other=%v (verdict=%+v)", tc.command, v.Unknown, v.Other, tc.wantUnknown, tc.wantOther, v)
			}
		})
	}
}
