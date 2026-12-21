package codexdiscovery

import (
	"strings"
	"testing"
)

// Moved verbatim from server/internal/node/codex_takeover_activate_test.go
// (#33387, W10-1a3): the argv/environment classification rule already lives
// in this node-free package; only the receiver type changes from the node
// codexProcess DTO to the core Process.
func TestCodexProcessArgsExtractsTerminalEnvs(t *testing.T) {
	t.Run("nul separated linux environ", func(t *testing.T) {
		env := strings.Join([]string{
			"CODEX_HOME=/opt/codex",
			"HERDR_PANE_ID=w2:p3",
			"HERDR_SESSION=dev",
			"TMUX_PANE=%17",
			"TMUX=/tmp/tmux-501/work,1234,0",
			"HC_TERMINAL_ID=term-9",
			"TERN_PANE=42",
			"ORCA_TERMINAL_HANDLE=handle-7",
			"ORCA_PANE_KEY=tab1:leaf2",
		}, "\x00") + "\x00"
		p, ok := ParseArgs(101, []string{"codex"}, env)
		if !ok {
			t.Fatal("expected codex process")
		}
		if p.Home != "/opt/codex" || p.Pane != "w2:p3" || p.HerdrSession != "dev" ||
			p.TmuxPane != "%17" || p.TmuxSocket != "/tmp/tmux-501/work" ||
			p.HerdrCore != "term-9" || p.TernPane != "42" ||
			p.OrcaHandle != "handle-7" || p.OrcaPane != "tab1:leaf2" || !p.HasTakeoverTerminal() {
			t.Fatalf("parsed = %+v", p)
		}
	})

	t.Run("space separated macos ps environ", func(t *testing.T) {
		env := "codex TMUX_PANE=%3 TMUX=/private/tmp/tmux-501/default,4242,0 HC_TERMINAL_ID=hc-1 TERN_PANE=88 ORCA_TERMINAL_HANDLE=h-1"
		p, ok := ParseArgs(202, []string{"codex"}, env)
		if !ok {
			t.Fatal("expected codex process")
		}
		if p.TmuxPane != "%3" || p.TmuxSocket != "" || p.HerdrCore != "hc-1" || p.TernPane != "88" || p.OrcaHandle != "h-1" || !p.HasTakeoverTerminal() {
			t.Fatalf("parsed = %+v", p)
		}
	})

	t.Run("plain external terminal has no takeover terminal", func(t *testing.T) {
		p, ok := ParseArgs(303, []string{"codex"}, "TERM_PROGRAM=ghostty\x00CODEX_HOME=/h/.codex\x00")
		if !ok || p.HasTakeoverTerminal() {
			t.Fatalf("expected plain terminal without takeover env, got %+v (ok=%v)", p, ok)
		}
	})
}
