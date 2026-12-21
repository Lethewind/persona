package larkgate

import (
	"strings"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

func parseLastWordW10d2(t *testing.T, cmd string) *syntax.Word {
	t.Helper()
	tree, _ := syntax.NewParser().Parse(strings.NewReader(cmd), "")
	if tree == nil || len(tree.Stmts) == 0 {
		t.Fatalf("parser produced no statements for %q", cmd)
	}
	call, ok := tree.Stmts[0].Cmd.(*syntax.CallExpr)
	if !ok || len(call.Args) == 0 {
		t.Fatalf("parser produced no call args for %q", cmd)
	}
	return call.Args[len(call.Args)-1]
}

func TestW10d2ExecutionWordStaticEscapes(t *testing.T) {
	t.Run("static POSIX escapes outside and inside double quotes", func(t *testing.T) {
		cases := []struct {
			name string
			cmd  string
			want string
		}{
			{
				name: "double-quoted special escapes",
				cmd:  `echo "\" \\ \$ \` + "`" + ` "`,
				want: `" \ $ ` + "`" + ` `,
			},
			{
				name: "double-quoted preserved backslashes",
				cmd:  `echo "\n\t\r\'\a"`,
				want: `\n\t\r\'\a`,
			},
			{
				name: "double-quoted line continuation",
				cmd:  "echo \"line1\\\nline2\"",
				want: "line1line2",
			},
			{
				name: "unquoted line continuation",
				cmd:  "echo foo\\\nbar",
				want: "foobar",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				got, dyn := ExecutionWord(parseLastWordW10d2(t, tc.cmd))
				if dyn || got != tc.want {
					t.Fatalf("ExecutionWord(%q) = (%q, %v), want (%q, false)", tc.cmd, got, dyn, tc.want)
				}
			})
		}
	})

}

func TestW10d2ExecutionWordDynamicFailClosed(t *testing.T) {
	t.Run("ANSI-C, locale, nested quotes, and dangling trailing backslash fail closed as dynamic", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			cmd  string
		}{
			{name: "ANSI-C single quote command", cmd: `$'l\x61rk-cli'`},
			{name: "ANSI-C single quote body", cmd: `ex $'{"text":"hi"}'`},
			{name: "locale double quote", cmd: `ex $"{\"text\":\"hi\"}"`},
			{name: "dangling backslash at EOF on command", cmd: `lark-c\li\`},
			{name: "dangling backslash at EOF on arg", cmd: `echo hi\`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, dyn := ExecutionWord(parseLastWordW10d2(t, tc.cmd))
				if !dyn {
					t.Fatalf("ExecutionWord(%q) reported dynamic=false, want true", tc.cmd)
				}
			})
		}

		// Unclosed double quote ending in backslash and programmatically nested quote nodes fail closed as dynamic.
		for _, tc := range []struct {
			name string
			part syntax.WordPart
		}{
			{name: "unclosed double quote ending in backslash", part: &syntax.Lit{Value: `foo\`}},
			{name: "nested SglQuoted inside DblQuoted", part: &syntax.SglQuoted{Value: "x"}},
			{name: "nested DblQuoted inside DblQuoted", part: &syntax.DblQuoted{Parts: []syntax.WordPart{&syntax.Lit{Value: "x"}}}},
		} {
			w := &syntax.Word{Parts: []syntax.WordPart{&syntax.DblQuoted{Parts: []syntax.WordPart{tc.part}}}}
			if _, dyn := ExecutionWord(w); !dyn {
				t.Fatalf("%s reported dynamic=false, want true", tc.name)
			}
		}
	})
}
