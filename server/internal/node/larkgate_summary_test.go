//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestGatedPermissionUsesSubmittedCommand(t *testing.T) {
	needsLarkGate(t)
	const script = "set -e\npython3 - <<'PY'\n" +
		"import subprocess\n" +
		"subprocess.run(['lark-cli', 'auth', 'status'], check=True)\n" +
		"subprocess.run(['lark-cli', 'im', '+messages-send', '--text', 'example'], check=True)\n" +
		"with open('status.json') as f:\n    print(f.read())\nPY"
	const claimedRead = "Just checking sign-in status"
	for _, tc := range []struct {
		name, command string
		risk          proto.GatedCommandRisk
		references    []string
		script        bool
	}{
		{"read", "lark-cli auth status", proto.GatedCommandRead, []string{"lark-cli auth status"}, false},
		{"read with extra argument", "lark-cli auth status sample-argument", proto.GatedCommandRead, []string{"lark-cli auth status"}, false},
		{"write", "lark-cli im +messages-send --text example", proto.GatedCommandWrite, []string{"lark-cli im +messages-send"}, false},
		{"opaque Python", script, proto.GatedCommandUnknown, []string{"lark-cli auth status", "lark-cli im +messages-send"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := olCfg()
			cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
			cfg.Rules = []proto.LarkRule{{Method: "CLI", Path: "/auth/status/**", Action: "confirm"}}
			n, fh := readCardBypassNode(t, cfg)
			n.persistModes(testThread, "default", "")
			input, err := json.Marshal(map[string]any{"command": tc.command, "description": claimedRead, "toolSummary": claimedRead})
			if err != nil {
				t.Fatal(err)
			}
			decision, reason, err := n.larkCheck(i18n.With(context.Background(), i18n.En), testThread, t.TempDir(), tc.command,
				proto.Interaction{SessionID: testThread, ToolName: "Bash", Summary: claimedRead, ToolInput: input, ExpiresAt: time.Now().Add(time.Minute)})
			cards := fh.interactions()
			if err != nil || decision != "deny" || len(cards) != 1 {
				t.Fatalf("decision=%q reason=%q err=%v cards=%d, want one card requiring approval", decision, reason, err, len(cards))
			}
			card := cards[0]
			s := card.GatedCommand
			if s == nil || s.Risk != tc.risk || s.Script != tc.script || !slices.Equal(s.References, tc.references) {
				t.Fatalf("summary = %+v, want %q risk, script=%v, references=%q", s, tc.risk, tc.script, tc.references)
			}
			var raw struct{ Command string }
			if err := json.Unmarshal(card.ToolInput, &raw); err != nil || raw.Command != tc.command {
				t.Fatalf("card did not keep the exact submitted command, err=%v", err)
			}
			if strings.Contains(card.Summary, claimedRead) {
				t.Fatalf("card used the Agent's claim: %q", card.Summary)
			}
			if tc.script {
				if !slices.Equal(s.Interpreters, []string{"python3"}) || s.LineCount != 8 || !s.LocalFiles {
					t.Fatalf("missing independent script clues: %+v", s)
				}
				if !strings.HasPrefix(card.Summary, i18n.T(i18n.En, "node-larkgate.script_unknown")+"\n") {
					t.Fatalf("legacy summary did not carry the localized uncertainty: %q", card.Summary)
				}
			}
		})
	}
}
