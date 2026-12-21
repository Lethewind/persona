package codexmodel_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/proto"
)

// Codex's refusals as 0.169 to 0.171 print them, each only when it is new on the screen (one more copy than before
// counts), at the start of its line and about what was typed.
func TestCodexModelArgsOutcome(t *testing.T) {
	box := "\n› Ask Codex to do anything\n\n  GPT-6.2-Astra medium · ~/project\n"
	for _, c := range []struct {
		name, before, after, model, effort string
		code, words                        string
	}{
		{"model", box, "■ Model 'gpt-9' is unavailable. Use /model to see available models." + box, "gpt-9", "", proto.CodeModesCodexRefused, "Model 'gpt-9' is unavailable. Use /model to see available models."},
		{"level", box, "■ Reasoning level 'ultra' is unavailable for gpt-6.2-sol. Available: low, medium." + box, "gpt-6.2-sol", "ultra", proto.CodeModesCodexRefused, "Reasoning level 'ultra' is unavailable for gpt-6.2-sol. Available: low, medium."},
		{"account list", box, "■ Your ChatGPT model list doesn't include `gpt-9`. Check the spelling or use /model to choose another model." + box, "gpt-9", "", proto.CodeModesCodexRefused, "Your ChatGPT model list doesn't include `gpt-9`. Check the spelling or use /model to choose another model."},
		{"reserve", box, "■ Model arguments are unavailable while using Reserve. Use /model to adjust effort." + box, "", "high", proto.CodeModesCodexRefused, "Model arguments are unavailable while using Reserve. Use /model to adjust effort."},
		{"starting", box, "■ Session is still starting; try /model again in a moment." + box, "", "high", "", "Session is still starting; try /model again in a moment."},
		{"changed", box, "• Model changed to gpt-6.2-astra high for this session only" + box, "", "high", "", ""},
		{"an earlier answer", "■ Model 'gpt-9' is unavailable. Use /model to see available models." + box, "■ Model 'gpt-9' is unavailable. Use /model to see available models." + box, "gpt-9", "", "", ""},
		{"busy", box, "■ '/model' is disabled while a task is in progress." + box, "", "high", proto.CodeModesCodexRefused, "'/model' is disabled while a task is in progress."},
		{"the same answer again", "■ Model 'gpt-9' is unavailable. Use /model to see available models." + box, "■ Model 'gpt-9' is unavailable. Use /model to see available models.\n\n■ Model 'gpt-9' is unavailable. Use /model to see available models." + box, "gpt-9", "", proto.CodeModesCodexRefused, "Model 'gpt-9' is unavailable. Use /model to see available models."},
		{"quoted mid-line", box, "• The tool said: Unexpected argument 'x'. Use '--reasoning=<level>' or '--speed=<tier>'." + box, "", "high", "", ""},
		{"another model", box, "■ Model 'gpt-8' is unavailable. Use /model to see available models." + box, "gpt-9", "", "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := codexmodel.ClassifyOutcome(c.before, c.after, codexmodel.TerminalSettings{Model: c.model, Effort: c.effort})
			switch {
			case c.words == "" && out.Kind != codexmodel.OutcomeNone:
				t.Fatalf("expected no outcome, got %+v", out)
			case c.words != "" && out.Words != c.words:
				t.Fatalf("words %q, want %q", out.Words, c.words)
			}
			if c.code != "" && out.Kind != codexmodel.OutcomeRefused {
				t.Fatalf("want refused kind, got %d", out.Kind)
			}
			if c.words != "" && c.code == "" {
				if out.Kind != codexmodel.OutcomeStarting {
					t.Fatalf("want starting retry, got %d", out.Kind)
				}
				var starting codexmodel.StartingError
				if !errors.As(startingErr(out), &starting) {
					t.Fatalf("not a StartingError: %v", out.Words)
				}
				if starting.Error() != c.words {
					t.Fatalf("starting words %q", starting.Error())
				}
			}
		})
	}
}

// startingErr rebuilds the same typed error the node adapter produces from a
// starting classification; StartingError is the exported alias the root shim
// returns.
func startingErr(out codexmodel.Outcome) error {
	if out.Kind == codexmodel.OutcomeStarting {
		return codexmodel.StartingError{Words: out.Words}
	}
	return nil
}
