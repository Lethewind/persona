package transcript

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const supervisionFinishBareTool = "supervision_finish"

// isSilentFinishTailNoise reports trailing empty-reply, generation-error, or
// short-circuit cancel/interrupt errors that runtimes such as Antigravity/Gemini
// emit after a supervision_finish(visibility="silent") tool receipt has already
// settled the round.
func isSilentFinishTailNoise(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return true
	}
	if promptnotice.InterruptedText(trimmed) {
		return true
	}
	lower := strings.ToLower(trimmed)
	lower = strings.TrimSpace(strings.TrimPrefix(lower, "api error:"))
	if strings.Contains(lower, "response encountered a generation error") {
		return true
	}
	return lower == "no response returned. please try again." || lower == "no response returned."
}

// silentFinishDisposition inspects a paired tool call and its GENERIC result to
// report whether it completed a silent or user-visible supervision_finish receipt.
func silentFinishDisposition(toolName string, toolArgs json.RawMessage, output string, isError bool) string {
	if isError {
		return ""
	}
	name, input := agyTool(toolName, toolArgs)
	bare, _ := transcript.PersonaToolCall(proto.Item{ToolName: name, ToolInput: input})
	if bare != supervisionFinishBareTool {
		return ""
	}
	body := strings.TrimSpace(agyToolOutput(output))
	if !strings.HasPrefix(body, "{") {
		return ""
	}
	var receipt struct {
		Visibility string `json:"visibility"`
		Noop       bool   `json:"noop"`
		Downgraded bool   `json:"downgraded"`
	}
	if json.Unmarshal([]byte(body), &receipt) != nil {
		return ""
	}
	if receipt.Visibility == "user" {
		return "user"
	}
	if receipt.Visibility == "silent" && !receipt.Noop && !receipt.Downgraded {
		return "silent"
	}
	return ""
}

type pendingSilentTool struct {
	name      string
	args      json.RawMessage
	expectIdx int
}

// silentFinishTracker tracks whether the current turn has already completed a
// non-promoted supervision_finish(visibility="silent") tool call so trailing
// empty-reply / generation-error / short-circuit noise is folded cleanly.
type silentFinishTracker struct {
	silent   bool
	promoted bool
	pending  []pendingSilentTool
}

func (t *silentFinishTracker) reset() {
	t.silent = false
	t.promoted = false
	t.pending = t.pending[:0]
}

func (t *silentFinishTracker) clearPending() {
	t.pending = t.pending[:0]
}

func (t *silentFinishTracker) observePlanner(step AgyStep) {
	t.clearPending()
	if len(step.toolCalls) == 0 {
		return
	}
	// Starting a new tool call after a silent finish means the round resumed work.
	t.silent = false
	baseIdx := -1
	if step.index != nil {
		baseIdx = *step.index
	}
	for k, call := range step.toolCalls {
		if call == nil {
			continue
		}
		expect := -1
		if baseIdx >= 0 {
			expect = baseIdx + 1 + k
		}
		t.pending = append(t.pending, pendingSilentTool{
			name:      call.name,
			args:      call.args,
			expectIdx: expect,
		})
	}
}

func (t *silentFinishTracker) observeGeneric(step AgyStep) {
	if len(t.pending) == 0 {
		return
	}
	match := 0
	if step.index != nil {
		idx := *step.index
		for i, p := range t.pending {
			if p.expectIdx == idx {
				match = i
				break
			}
		}
	}
	call := t.pending[match]
	t.pending = append(t.pending[:match], t.pending[match+1:]...)
	isErr := step.error != "" || stepStatus(step.status) == "ERROR"
	switch silentFinishDisposition(call.name, call.args, step.content, isErr) {
	case "user":
		t.promoted = true
		t.silent = false
	case "silent":
		if !t.promoted {
			t.silent = true
		}
	}
}

func (t *silentFinishTracker) suppressFailure(kind, text string) bool {
	if !t.silent || t.promoted {
		return false
	}
	if kind == promptnotice.FailureCancelled || kind == promptnotice.FailureInterrupted {
		return true
	}
	return isSilentFinishTailNoise(text)
}
