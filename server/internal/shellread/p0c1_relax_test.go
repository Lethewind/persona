package shellread

import (
	"strings"
	"testing"
)

func TestP0C1ShellreadRelaxationsAndRedlines(t *testing.T) {
	// 1. Relaxed jq filters.
	longExpr := ".items[] | select(" + strings.Repeat(".x == 1 and ", 45) + ".y == 2) | .z"
	jqAllowed := []string{
		`if .a > 1 then "yes" else "no" end`,
		`if .a == 1 then .b elif .a == 2 then .c else .d end`,
		`.a + .b * 2 - .c / 3`,
		`.. | objects | select(has("id"))`,
		`"\(.id): \(.name)"`,
		`"prefix \(.a + 1)"`,
		`try .a catch "fallback"`,
		`. as $root | .items[] | {root: $root.id, item: .}`,
		`reduce .[] as $x (0; . + $x)`,
		longExpr,
	}
	for _, expr := range jqAllowed {
		if !isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = false, want true", expr)
		}
	}

	jqDenied := []string{
		`import "foo" as $x; .`,
		`include "foo"; .`,
		`module {}`,
		`env`,
		`$ENV`,
		`env("HOME")`,
		`strenv("HOME")`,
		`envsubst`,
		`"\(env)"`,
		`"\($ENV.TOKEN)"`,
		`load("secret.yaml")`,
		`eval(.x)`,
		`mod::fn`,
	}
	for _, expr := range jqDenied {
		if isSafeJqFilterExpr(expr) {
			t.Errorf("isSafeJqFilterExpr(%q) = true, want false", expr)
		}
	}

	// jq CLI flags: allow -n / --arg, still deny --run-tests / -f / -L / --rawfile.
	if !StreamFilter([]string{"jq", "-n", "1 + 2"}) {
		t.Error("StreamFilter(jq -n '1 + 2') = false, want true")
	}
	if !StreamFilter([]string{"jq", "--arg", "k", "v", `if .a == $k then 1 else 0 end`}) {
		t.Error("StreamFilter(jq --arg k v ...) = false, want true")
	}
	for _, bad := range [][]string{
		{"jq", "--run-tests", "."},
		{"jq", "-f", "script.jq"},
		{"jq", "-L", "/tmp", "."},
		{"jq", "--rawfile", "s", "/etc/passwd", "$s"},
		{"jq", "--slurpfile", "s", "/etc/passwd", "$s"},
	} {
		if StreamFilter(bad) {
			t.Errorf("StreamFilter(%q) = true, want false", bad)
		}
	}

	// 2. Relaxed awk programs.
	awkAllowed := [][]string{
		{"awk", `/ERR/ {print $0}`},
		{"awk", `BEGIN{s=0} /ERR/{s++} END{print s}`},
		{"awk", `BEGIN{FS=","} {sum += $2} END{printf "total=%.2f\n", sum}`},
		{"awk", `NR > 1 && $3 >= 10 {c[$1]++} END {for (k in c) printf "%s %d\n", k, c[k]}`},
		{"awk", `$1 ~ /foo|bar/ {print $2}`},
		{"awk", `END {printf "%.2f\n", sum / count}`},
	}
	for _, w := range awkAllowed {
		if !StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = false, want true", w)
		}
	}

	awkDenied := [][]string{
		{"awk", `{system("id")}`},
		{"awk", `BEGIN{system("rm -rf /tmp/x")}`},
		{"awk", `{getline < "/etc/passwd"; print}`},
		{"awk", `{"id" | getline x; print x}`},
		{"awk", `{print $1 > "out.txt"}`},
		{"awk", `{print $1 >> "out.txt"}`},
		{"awk", `{printf "%s\n", $1 > "/tmp/out"}`},
		{"awk", `{print $1 | "sh"}`},
		{"awk", `{print $1 |& "sh"}`},
		{"awk", `{print ENVIRON["HOME"]}`},
		{"awk", `@load "filefuncs"`},
		{"awk", `@include "evil.awk"`},
		{"awk", `-f`, `evil.awk`},
		{"awk", `-i`, `inplace`, `{print}`},
	}
	for _, w := range awkDenied {
		if StreamFilter(w) {
			t.Errorf("StreamFilter(%q) = true, want false", w)
		}
	}

	// 3. cd prefix followed by pipelines in SequentialChain.
	if !SequentialChain("cd sub && cat deep.txt | head -n 5") {
		t.Error("SequentialChain(cd sub && cat deep.txt | head -n 5) = false, want true")
	}
	if !SequentialChain("cd sub; git status | grep modified | head -n 5") {
		t.Error("SequentialChain(cd sub; git status | grep modified | head -n 5) = false, want true")
	}
	for _, bad := range []string{
		"cd sub | cat",
		"cat f | cd sub",
		"cd sub | cat; cat deep.txt",
		"cd sub || cat deep.txt",
	} {
		if SequentialChain(bad) {
			t.Errorf("SequentialChain(%q) = true, want false", bad)
		}
	}
}
