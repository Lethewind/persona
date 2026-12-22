//go:build !node_shard || node_larkgate

package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Sanitized shapes of the two commands in #15860 that raised a whole-command card in bypass mode although neither
// writes to Lark, and the shapes around them that must still ask. Only the classifier and the approval adapters see
// these strings; nothing runs them. The helper's lark-cli knows `docs +fetch` (read) and `docs +create` (write);
// `im +threads-messages-list` and `im +chat-messages-list` are known reads without metadata (LarkCLIKnownReads).

// The two commands of #15860 outside an assistant conversation in bypass mode (default, plan, a space, another agent)
// are read as before the change: the same decision and the same whole-command card.
func TestLarkFileLoopAndVariableNoteOtherModes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	notes := filepath.Join(home, "notes")
	if err := os.MkdirAll(notes, 0o755); err != nil {
		t.Fatal(err)
	}
	loop := `for t in $(cat threads.txt); do timeout 40 lark-cli im +threads-messages-list --thread "$t" --page-size 50 --as user 2>/dev/null | sed -n '/^{/,$p' > "t_$t.json"; done`
	note := "d=" + notes + "; cat > $d/note.md <<'EOF'\nUse lark-cli `--as user` for reads\nEOF\necho '- avoid loops for lark-cli reads' >> $d/MEMORY.md"
	for _, tc := range []struct {
		name, mode, command string
		assistant, space    bool
		want                string
		cards               int
		title               string
	}{
		{"loop, default", proto.ModeDefault, loop, true, false, "deny", 1, "飞书"},
		{"loop, plan", proto.ModePlan, loop, true, false, "deny", 1, "飞书"},
		{"loop, bypass in a space", proto.ModeBypass, loop, true, true, "deny", 1, "飞书"},
		{"loop, bypass, another agent", proto.ModeBypass, loop, false, false, "deny", 1, "飞书"},
		{"note, default", proto.ModeDefault, note, true, false, "deny", 1, "飞书"},
		{"note, plan", proto.ModePlan, note, true, false, "deny", 1, "飞书"},
		{"note, bypass in a space", proto.ModeBypass, note, true, true, "deny", 1, "飞书"},
		{"note, bypass, another agent", proto.ModeBypass, note, false, false, "deny", 1, "飞书"},
		{"loop, bypass", proto.ModeBypass, loop, true, false, "allow", 0, ""},
		{"note, bypass", proto.ModeBypass, note, true, false, "", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			needsLarkGate(t) // the Lark card and the known reads come from the lark module's gate rules
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			const sid = "11111111-1111-4111-8111-111111111111"
			cfg := olCfg()
			cfg.CLI = &proto.LarkCLI{Bin: "/nonexistent/lark-cli"}
			n.larkRisks = map[string]string{"\x00docs +fetch": "read", "\x00docs +create": "write"}
			n.mu.Lock()
			n.setPolicy(cfg, time.Now().Add(time.Hour))
			if tc.assistant {
				n.processes.Register(sid, "", &assistantProc{id: sid, agent: "claude", exited: make(chan struct{})})
			}
			n.mu.Unlock()
			n.persistModes(sid, tc.mode, "")
			if tc.space {
				n.gates().markSpace(sid)
			}
			fh.mu.Lock()
			fh.answer = func(proto.Interaction) proto.Resolution { no := false; return proto.Resolution{Allow: &no} }
			fh.mu.Unlock()
			decision, reason, err := n.larkCheck(context.Background(), sid, t.TempDir(), tc.command,
				proto.Interaction{SessionID: sid, ExpiresAt: time.Now().Add(time.Minute)})
			cards := fh.interactions()
			if err != nil || decision != tc.want || len(cards) != tc.cards {
				t.Fatalf("decision=%q reason=%q err=%v cards=%d, want %q/%d", decision, reason, err, len(cards), tc.want, tc.cards)
			}
			if len(cards) > 0 && (cards[0].ToolName != tc.title || cards[0].GatedCommand == nil || !cards[0].GatedCommand.Script) {
				t.Fatalf("card %q %q, want the whole command on a %q card", cards[0].ToolName, cards[0].Summary, tc.title)
			}
		})
	}
}
