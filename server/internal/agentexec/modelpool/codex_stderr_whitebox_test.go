package modelpool

import (
	"testing"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// TestCodexStderrIgnoresNoTerminalWarnings moved verbatim from the node root
// modelrun_codex_diagnostics_test.go (#33387, W10-1b1). The node checkOutput
// wrapper additionally runs the node secret/URL/IP redaction; these fixtures
// contain none of those shapes, so the exported textfmt pipeline reproduces
// the exact assertions (CodexStderrText already strips terminal escapes).
func TestCodexStderrIgnoresNoTerminalWarnings(t *testing.T) {
	for _, pid := range []string{"-1", "123"} {
		noise := "bash: cannot set terminal process group (" + pid + "): Inappropriate ioctl for device\nbash: no job control in this shell\n"
		for _, failure := range []string{"", "bash: unexpected EOF while looking for matching `\"'", "error: required option unavailable"} {
			got := textfmt.LauncherErrorSummary(CodexStderrText(noise+failure), 400)
			if got != failure {
				t.Errorf("got %q want %q", got, failure)
			}
		}
	}
}
