package larkgate

import "testing"

// What lark-cli reports wins over the name: a command it calls a write stays one.
func TestLarkCLIReportedRiskWinsOverName(t *testing.T) {
	v := classifyLark(`lark-cli calendar +agenda --start 2026-11-16`, nil, "", func([]string) string { return "write" })
	if len(v.Calls) != 1 || v.Calls[0].Risk != "write" || !v.CliWrite {
		t.Fatalf("verdict = %+v", v)
	}
	v = classifyLark(`lark-cli calendar +agenda --start 2026-11-16`, nil, "", func([]string) string { return "" })
	if len(v.Calls) != 1 || v.Calls[0].Risk != "read" || v.CliWrite {
		t.Fatalf("verdict = %+v", v)
	}
}
