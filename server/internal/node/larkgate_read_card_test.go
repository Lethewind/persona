//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func readScriptCommand(t *testing.T) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "parse_rx.py")
	if err := os.WriteFile(script, []byte("import json, sys\nwith open(sys.argv[1]) as f:\n    print(len(json.load(f)))\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return "cd /tmp && lark-cli im +chat-messages-list --as user --chat-id oc_example --start 2026-01-01 --end 2026-01-02 --page-all 2>/dev/null > /tmp/c10.json; python3 " + script + " /tmp/c10.json"
}

func TestLarkWholeCommandCardDistinguishesKnownWritesFromUnknownCalls(t *testing.T) {
	needsLarkGate(t)
	for _, tc := range []struct {
		name, command string
		risk          proto.GatedCommandRisk
	}{
		{"mixed read and send", readScriptCommand(t) + `; lark-cli im +messages-send --text hello`, proto.GatedCommandWrite},
		{"no identified call", `python3 /tmp/parse_rx.py lark-cli`, proto.GatedCommandUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := olCfg()
			cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
			n, fh := readCardBypassNode(t, cfg)
			n.larkRisks = map[string]string{"\x00im +chat-messages-list": "read"}
			n.persistModes(testThread, proto.ModeDefault, "") // the card is the point: Full access lets it through (#25228)
			_, _, _ = n.larkCheck(context.Background(), testThread, t.TempDir(), tc.command,
				proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
			cards := fh.interactions()
			if len(cards) != 1 || cards[0].GatedCommand == nil || cards[0].GatedCommand.Risk != tc.risk {
				t.Fatalf("whole-command cards = %+v, want %q risk", cards, tc.risk)
			}
		})
	}
}

func TestLarkWholeCommandCardDoesNotInferScriptRiskFromOneRead(t *testing.T) {
	needsLarkGate(t)
	cfg := olCfg()
	cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
	n, fh := readCardBypassNode(t, cfg)
	n.larkRisks = map[string]string{"\x00im +chat-messages-list": "read"}
	n.persistModes(testThread, proto.ModeDefault, "") // the card is the point: Full access lets it through (#25228)
	_, _, _ = n.larkCheck(context.Background(), testThread, t.TempDir(), readScriptCommand(t),
		proto.Interaction{SessionID: testThread, ExpiresAt: time.Now().Add(time.Minute)})
	cards := fh.interactions()
	if len(cards) != 1 || cards[0].GatedCommand == nil || cards[0].GatedCommand.Risk != proto.GatedCommandUnknown ||
		!strings.Contains(cards[0].Summary, "无法从脚本确认") {
		t.Fatalf("whole-command cards = %+v, want unverified script wording", cards)
	}
}
