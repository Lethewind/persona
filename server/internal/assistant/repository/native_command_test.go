package repository

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestNativeCommandReadsOnlyDirectPublishingCommands(t *testing.T) {
	for _, tc := range []struct{ tool, input, op, cwd string }{
		{"Bash", `{"command":"gh pr create --fill"}`, "create", ""},
		{"exec_command", `{"cmd":"git push -u origin task/x","workdir":"/code/app"}`, "push", "/code/app"},
		{"Bash", `{"command":"git push --dry-run origin task/x"}`, "", ""},
		{"Bash", `{"command":"git push origin :old"}`, "", ""},
		{"Bash", `{"command":"echo git push origin task/x"}`, "", ""},
		{"Bash", `{"command":"git push origin task/x && gh pr create --fill"}`, "", ""},
		{"Bash", `{"command":"gh pr create --web"}`, "", ""},
		{"Read", `{"command":"git push origin task/x"}`, "", ""},
	} {
		if op, cwd := NativeCommand(tc.tool, json.RawMessage(tc.input)); op != tc.op || cwd != tc.cwd {
			t.Errorf("NativeCommand(%s, %s) = %q, %q; want %q, %q", tc.tool, tc.input, op, cwd, tc.op, tc.cwd)
		}
	}
	out := "To example.test:o/r.git\n * [new branch]      task/x -> task/x\n   1a2b3c4..5d6e7f8  main -> refs/heads/main\n"
	if got := PushedBranches(out); !slices.Equal(got, []string{"task/x", "main"}) {
		t.Fatalf("PushedBranches = %q", got)
	}
}
