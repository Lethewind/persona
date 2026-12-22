//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// What /read asks the assistant to run (#11803, modules/lark/read.go, prompts/bot/read_group.md): read a group as
// the user and download its images and files into a directory of their own. lark-cli rates the resource download
// "Risk: write" (it writes a local file), so the gate reads it as a read: none of these may raise a Lark card. Ids are
// placeholders. The listing downloads nothing (no --download-resources: it would skip the size limits); each image or
// file is downloaded on its own, naming its file in lark-im-resources/ with --output (LarkCLISafeDownload).
// A subshell (`( cd … && lark-cli … )`) stays opaque to the gate and asks, so the prompt does not use one.
var larkReadGroupCommands = []struct{ name, command string }{
	{"list after cd", `mkdir -p ~/.persona/lark-read/om_1 && cd ~/.persona/lark-read/om_1 && lark-cli im +chat-messages-list --chat-id oc_1 --page-size 40 --no-reactions`},
	{"a range, to a file", `mkdir -p ~/.persona/lark-read/om_1 && cd ~/.persona/lark-read/om_1 && lark-cli im +chat-messages-list --chat-id oc_1 --start 2026-11-18T00:00:00+08:00 --order asc --page-all --page-limit 10 --page-size 50 --no-reactions > messages.json`},
	{"a topic's messages", `cd ~/.persona/lark-read/om_1 && lark-cli im +threads-messages-list --thread omt_1 --page-size 50 --no-reactions`},
	{"one image", `cd ~/.persona/lark-read/om_1 && lark-cli im +messages-resources-download --message-id om_2 --file-key img_v3_x --type image --output lark-im-resources/img_v3_x`},
	{"one file", `lark-cli im +messages-resources-download --message-id om_3 --file-key file_v3_y --type file --output=lark-im-resources/file_v3_y`},
}

// In the assistant's bypass mode the commands run without a card.

// Outside bypass, with lark-cli rating the download a write, no Lark card is raised either: the gate lets a lone call
// through and leaves a command with cd / mkdir to the conversation's own permission mode.
func TestLarkReadGroupCommandsDefaultMode(t *testing.T) {
	needsLarkGate(t)
	for _, tc := range larkReadGroupCommands {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			cwd := t.TempDir()
			p, c, _ := newFakeCodex(t, n, cwd)
			p.id, c.threadID = testThread, testThread
			n.processes.Register(testThread, "", p)
			n.setPolicy(olCfg(), time.Now().Add(time.Hour))
			n.editPolicy(func(c *proto.AssistantLark) { c.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"} })
			n.larkRisks = map[string]string{"\x00im +messages-resources-download": "write", "\x00im +chat-messages-list": "read",
				"\x00im +threads-messages-list": "read"}
			n.noteModes(testThread, "default", "")
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			raw, _ := json.Marshal(map[string]string{"command": tc.command})
			out, err := n.larkGate(context.Background(), hookInput{SessionID: testThread, Cwd: cwd, ToolInput: raw}, proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			decision := ""
			if out != nil {
				decision, _ = out.(map[string]any)["hookSpecificOutput"].(map[string]any)["permissionDecision"].(string)
			}
			if cards := len(fh.interactions()); cards != 0 || decision == "deny" {
				t.Fatalf("decision=%q cards=%d; want no card", decision, cards)
			}
		})
	}
}
