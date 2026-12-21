//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestLarkFPFixesPermissionModes(t *testing.T) {
	const readInspect = `ls -la /usr/local/bin/lark-cli 2>&1 || true`
	const exportRead = `export G=/tmp/example/scripts/ex.sh; unset OTHER; echo "rc=$?"; $G GET /health`
	const exportWrite = `export G=/tmp/example/scripts/ex.sh; unset OTHER; echo "rc=$?"; $G POST /messages/example/recall`
	for _, tc := range []struct {
		name, origin, mode, command, want string
		health                            bool
		cards                             int
	}{
		// Read-only path check never bypasses default/plan permission flow.
		{name: "default mode keeps normal flow for ls lark-cli", mode: proto.ModeDefault, command: readInspect, want: ""},
		{name: "plan mode keeps normal flow for ls lark-cli", mode: proto.ModePlan, command: readInspect, want: ""},
		// Exported read gate still follows mode rules; writes always confirm or refuse in inbox.
		{name: "default mode keeps normal flow for mixed export read", mode: proto.ModeDefault, command: exportRead, want: ""},
		{name: "plan mode keeps normal flow for mixed export read", mode: proto.ModePlan, command: exportRead, want: ""},
		{name: "default mode confirms export gate write", mode: proto.ModeDefault, command: exportWrite, want: "deny", cards: 1},
		{name: "plan mode confirms export gate write", mode: proto.ModePlan, command: exportWrite, want: "deny", cards: 1},
		{name: "inbox refuses export gate write", origin: originInbox, mode: proto.ModeBypass, command: exportWrite, want: "deny"},
		{name: "health confirms export gate write", mode: proto.ModeBypass, command: exportWrite, health: true, want: "deny", cards: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			cwd := t.TempDir()
			n.setPolicy(olCfg(), time.Now().Add(time.Hour))
			n.editPolicy(func(c *proto.AssistantLark) { c.Gates = []proto.CommandGate{exampleGate("")} })
			n.processes.Register(testThread, "", &assistantProc{id: testThread, agent: "claude", origin: tc.origin, cwd: cwd, exited: make(chan struct{})})
			n.persistModes(testThread, tc.mode, "")
			if tc.health {
				n.gates().markSpace(testThread)
			}
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			decision, reason, err := n.larkCheck(context.Background(), testThread, cwd, tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			if err != nil || decision != tc.want || len(fh.interactions()) != tc.cards {
				t.Fatalf("decision=%q reason=%q cards=%d err=%v; want %q/%d", decision, reason, len(fh.interactions()), err, tc.want, tc.cards)
			}
		})
	}
}
