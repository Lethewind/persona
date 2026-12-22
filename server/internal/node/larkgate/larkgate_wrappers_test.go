package larkgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestShellScriptIndexPOSIXAndBundledOptions(t *testing.T) {
	cases := []struct {
		name  string
		words []string
		want  int
	}{
		// Post--c option delimiters and additional flags.
		{name: "bash -c -- script", words: []string{"bash", "-c", "--", "echo hi"}, want: 3},
		{name: "sh -c - script", words: []string{"sh", "-c", "-", "echo hi"}, want: 3},
		{name: "bash -c -e script", words: []string{"bash", "-c", "-e", "echo hi"}, want: 3},
		{name: "bash -c +e script", words: []string{"bash", "-c", "+e", "echo hi"}, want: 3},
		{name: "bash -c -o pipefail script", words: []string{"bash", "-c", "-o", "pipefail", "echo hi"}, want: 4},
		{name: "bash -c -O extglob script", words: []string{"bash", "-c", "-O", "extglob", "echo hi"}, want: 4},
		{name: "bash -c -e -- script", words: []string{"bash", "-c", "-e", "--", "echo hi"}, want: 4},
		{name: "bash -c -- dash-prefixed script", words: []string{"bash", "-c", "--", "-e"}, want: 3},
		{name: "zsh -c -- script", words: []string{"zsh", "-c", "--", "echo hi"}, want: 3},
		{name: "zsh -c -o pipefail script", words: []string{"zsh", "-c", "-o", "pipefail", "echo hi"}, want: 4},
		{name: "zsh -c -opipefail script", words: []string{"zsh", "-c", "-opipefail", "echo hi"}, want: 3},
		{name: "ksh -c -- script", words: []string{"ksh", "-c", "--", "echo hi"}, want: 3},

		// Bundled -o/-O before, after, or combined with -c.
		{name: "bash -eo pipefail -c script", words: []string{"bash", "-eo", "pipefail", "-c", "echo hi"}, want: 4},
		{name: "sh -eo pipefail -c script", words: []string{"sh", "-eo", "pipefail", "-c", "echo hi"}, want: 4},
		{name: "zsh -eo pipefail -c script", words: []string{"zsh", "-eo", "pipefail", "-c", "echo hi"}, want: 4},
		{name: "bash -co pipefail script", words: []string{"bash", "-co", "pipefail", "echo hi"}, want: 3},
		{name: "bash -oc pipefail script", words: []string{"bash", "-oc", "pipefail", "echo hi"}, want: 3},
		{name: "sh -co pipefail script", words: []string{"sh", "-co", "pipefail", "echo hi"}, want: 3},
		{name: "sh -oc pipefail script", words: []string{"sh", "-oc", "pipefail", "echo hi"}, want: 3},
		{name: "bash -cO extglob script", words: []string{"bash", "-cO", "extglob", "echo hi"}, want: 3},
		{name: "bash -c -eo pipefail script", words: []string{"bash", "-c", "-eo", "pipefail", "echo hi"}, want: 4},
		{name: "bash -oo pipefail errexit -c script", words: []string{"bash", "-oo", "pipefail", "errexit", "-c", "echo hi"}, want: 5},
		{name: "zsh -opipefail -c script", words: []string{"zsh", "-opipefail", "-c", "echo hi"}, want: 3},
		{name: "zsh -onoclobber -c script", words: []string{"zsh", "-onoclobber", "-c", "echo hi"}, want: 3},
		{name: "ksh -opipefail -c script", words: []string{"ksh", "-opipefail", "-c", "echo hi"}, want: 3},
		{name: "sh -opipefail -c script", words: []string{"sh", "-opipefail", "-c", "echo hi"}, want: 3},
		{name: "sh -onoclobber -c script", words: []string{"sh", "-onoclobber", "-c", "echo hi"}, want: 3},
		{name: "sh -c -opipefail script", words: []string{"sh", "-c", "-opipefail", "echo hi"}, want: 3},
		{name: "dash -opipefail -c script", words: []string{"dash", "-opipefail", "-c", "echo hi"}, want: 3},

		// Non-regression and negative cases.
		{name: "bash -c script", words: []string{"bash", "-c", "echo hi"}, want: 2},
		{name: "bash -lc script", words: []string{"bash", "-lc", "echo hi"}, want: 2},
		{name: "bash -cl script", words: []string{"bash", "-cl", "echo hi"}, want: 2},
		{name: "bash --rcfile /dev/null -c -- script", words: []string{"bash", "--rcfile", "/dev/null", "-c", "--", "echo hi"}, want: 5},
		{name: "bash -- -c script is file not -c", words: []string{"bash", "--", "-c", "echo hi"}, want: -1},
		{name: "bash - -c script is file not -c", words: []string{"bash", "-", "-c", "echo hi"}, want: -1},
		{name: "bash +c is not -c", words: []string{"bash", "+c", "echo hi"}, want: -1},
		{name: "bash -c -e without script", words: []string{"bash", "-c", "-e"}, want: -1},
		{name: "bash -co pipefail without script", words: []string{"bash", "-co", "pipefail"}, want: -1},
		{name: "tcsh -c takes immediate next word", words: []string{"tcsh", "-c", "--", "echo hi"}, want: 2},
		{name: "tcsh -fc takes immediate next word", words: []string{"tcsh", "-fc", "echo hi"}, want: 2},
		{name: "fish --command takes immediate next word", words: []string{"fish", "--command", "echo hi"}, want: 2},
		{name: "fish -c takes immediate next word", words: []string{"fish", "-c", "echo hi"}, want: 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShellScriptIndex(tc.words); got != tc.want {
				t.Errorf("ShellScriptIndex(%q) = %d, want %d", tc.words, got, tc.want)
			}
		})
	}
}

func TestShellCommandUnknownDetectsPostFlagAndBundledScripts(t *testing.T) {
	dynamicCmds := []string{
		`bash -c -- "$CMD"`,
		`sh -c - "$CMD"`,
		`bash -c -e "$CMD"`,
		`bash -c -o pipefail "$CMD"`,
		`bash -eo pipefail -c "$CMD"`,
		`bash -co pipefail "$CMD"`,
		`zsh -opipefail -c "$CMD"`,
	}
	for _, cmd := range dynamicCmds {
		if !ShellCommandUnknown(cmd, false, 0) {
			t.Errorf("ShellCommandUnknown(%q) = false, want true", cmd)
		}
	}
	if ShellCommandUnknown(`bash -c -- 'echo ok'`, false, 0) {
		t.Errorf("ShellCommandUnknown on literal safe command = true, want false")
	}
}

func TestClassifyLarkDetectsGatedCallBehindPostFlagAndBundledShell(t *testing.T) {
	gates := []proto.CommandGate{{Command: "ex"}}
	cmds := []string{
		`bash -c -- 'ex POST /im/v1/messages'`,
		`sh -c - 'ex POST /im/v1/messages'`,
		`bash -c -e 'ex POST /im/v1/messages'`,
		`bash -eo pipefail -c 'ex POST /im/v1/messages'`,
		`bash -co pipefail 'ex POST /im/v1/messages'`,
		`zsh -opipefail -c 'ex POST /im/v1/messages'`,
	}
	for _, cmd := range cmds {
		v := ClassifyLark(cmd, gates, "", nil)
		if len(v.Calls) != 1 || v.Calls[0].Method != "POST" || v.Calls[0].Path != "/im/v1/messages" {
			t.Errorf("ClassifyLark(%q): Calls = %+v (Unknown=%v), want 1 POST /im/v1/messages call", cmd, v.Calls, v.Unknown)
		}
	}
}
