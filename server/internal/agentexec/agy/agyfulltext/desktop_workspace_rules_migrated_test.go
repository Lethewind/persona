package agytext_test

import (
	"testing"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
)

func TestAgyWorkspaceCwdAndSystemMessageMeta(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "leading workspace context inside USER_REQUEST",
			raw: "<USER_REQUEST>\nContent of persona-context:///workspace.txt:\n<persona-context>\n" +
				"Working directory: /Users/dev/repos/persona/\n</persona-context>\n\nFix the build\n</USER_REQUEST>",
			want: "/Users/dev/repos/persona",
		},
		{
			name: "workspace after snapshot context block",
			raw: "Content of persona-context:///snapshot.txt:\n<persona-context>\nBranch: main\n</persona-context>\n\n" +
				"Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /workspace/app\n</persona-context>\n\nRun tests",
			want: "/workspace/app",
		},
		{
			name: "spoofed workspace context inside prompt body ignored",
			raw: "<USER_REQUEST>\nPlease check this example:\nContent of persona-context:///workspace.txt:\n" +
				"<persona-context>\nWorking directory: /etc/spoofed\n</persona-context>\n</USER_REQUEST>",
			want: "",
		},
		{
			name: "relative path rejected",
			raw:  "Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: relative/dir\n</persona-context>\n\nhi",
			want: "",
		},
		{
			name: "NUL byte rejected",
			raw:  "Content of persona-context:///workspace.txt:\n<persona-context>\nWorking directory: /tmp/a\x00b\n</persona-context>\n\nhi",
			want: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := agytext.WorkspaceCwd(tc.raw); got != tc.want {
				t.Fatalf("agytext.WorkspaceCwd() = %q, want %q", got, tc.want)
			}
		})
	}

	parentUUID := "aaaa1111-2222-4333-8444-555566667777"
	sysRaw := "The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\n" +
		"[Message] timestamp=2026-11-30T04:37:15Z sender=" + parentUUID + "/task-4 priority=MESSAGE_PRIORITY_HIGH " +
		"content=Audit the payment gateway retry loop\nAdditional detail line\n</SYSTEM_MESSAGE>"
	gotParent, gotPrompt := agytext.SystemMessageMeta(sysRaw)
	if gotParent != parentUUID {
		t.Fatalf("parentID = %q, want %q", gotParent, parentUUID)
	}
	if gotPrompt != "Audit the payment gateway retry loop\nAdditional detail line" {
		t.Fatalf("prompt = %q", gotPrompt)
	}

	// Plain non-[Message] system messages are ignored so generic notices never become titles.
	if p, pr := agytext.SystemMessageMeta("<SYSTEM_MESSAGE>internal reminder</SYSTEM_MESSAGE>"); p != "" || pr != "" {
		t.Fatalf("non-Message system envelope yielded (%q, %q), want empty", p, pr)
	}
}
