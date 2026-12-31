package transcript

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

const (
	supervisionFinishBareTool = "supervision_finish"
	interactionAnswerBareTool = "interaction_answer"
)

// isSilentFinishTailNoise reports only the known Gemini trailing empty-reply
// / generation-error shapes that a completed silent supervision_finish round can
// emit. Cancels, interruptions and disconnects are deliberately excluded: they stay
// visible so a real user stop or connection failure is never folded away.
func isSilentFinishTailNoise(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	lower = strings.TrimSpace(strings.TrimPrefix(lower, "api error:"))
	if strings.Contains(lower, "response encountered a generation error") {
		return true
	}
	return lower == "no response returned. please try again." || lower == "no response returned."
}

// mayFinishSilently reports whether a call can stand for one of the Persona tools silentFinishDisposition reads. The
// name of an ordinary call rules it out without its arguments being decoded.
func mayFinishSilently(toolName string) bool {
	if strings.TrimPrefix(strings.TrimSpace(toolName), "default_api:") == "call_mcp_tool" || compat.IsFoldMetaTool(toolName) {
		return true // the arguments name the tool
	}
	switch transcript.PersonaToolName(toolName) {
	case "message_react", supervisionFinishBareTool, interactionAnswerBareTool:
		return true
	}
	return false
}

// silentFinishDisposition inspects a paired tool call and its GENERIC result to
// report whether it completed a silent or user-visible supervision_finish receipt.
func silentFinishDisposition(toolName string, toolArgs json.RawMessage, output string, isError bool, reactionID string) string {
	if isError || !mayFinishSilently(toolName) {
		return ""
	}
	name, input := agyTool(toolName, toolArgs)
	bare, _ := transcript.PersonaToolCall(proto.Item{ToolName: name, ToolInput: input})
	if bare == "message_react" {
		if id := transcript.SilentReactionID(bare, proto.Item{Text: agyToolOutput(output)}); id != "" && reactionID == id {
			return "silent"
		}
		return "invalid"
	}
	if bare != supervisionFinishBareTool && bare != interactionAnswerBareTool {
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
	if receipt.Noop || receipt.Downgraded {
		return "invalid"
	}
	if receipt.Visibility == "silent" {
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
// non-promoted, non-invalid supervision_finish(visibility="silent") tool call so
// trailing empty-reply / generation-error noise is folded cleanly. Any tool error
// or a user interjection (including a mid-turn steer) blocks suppression for the
// rest of the turn.
type silentFinishTracker struct {
	silent      bool
	promoted    bool
	toolError   bool
	invalid     bool
	interjected bool
	pending     []pendingSilentTool
	reactionID  string
}

func (t *silentFinishTracker) reset(text, clientID string) {
	t.reactionID = transcript.ReactionWakeID(proto.Item{Role: "user", Kind: proto.KindText, Text: text, ClientMsgID: clientID})
	t.silent = false
	t.promoted = false
	t.toolError = false
	t.invalid = false
	t.interjected = false
	t.pending = t.pending[:0]
}

func (t *silentFinishTracker) clearPending() {
	if len(t.pending) > 0 {
		// Leaving a sibling tool unresolved breaks the clean silent boundary.
		t.silent = false
		t.pending = t.pending[:0]
	}
}

// noteSteeredInput records a user interjection delivered into the live turn. It
// invalidates any earlier silent receipt: errors after the interjection belong to
// the user's new request and must stay visible.
func (t *silentFinishTracker) noteSteeredInput() {
	t.interjected = true
	t.silent = false
	t.clearPending()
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
		if t.reactionID != "" {
			name, input := agyTool(call.name, call.args)
			if transcript.HasOwnerAlertAttempt([]proto.Item{{Kind: proto.KindToolUse, ToolName: name, ToolInput: input}}) {
				t.promoted = true
			}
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
	if isErr {
		t.toolError = true
	}
	switch silentFinishDisposition(call.name, call.args, step.content, isErr, t.reactionID) {
	case "user":
		t.promoted = true
		t.silent = false
	case "invalid":
		t.invalid = true
		t.silent = false
	case "silent":
		if !t.promoted && !t.interjected && !t.invalid {
			t.silent = true
		}
	}
}

func (t *silentFinishTracker) suppressFailure(kind, text string) bool {
	if kind != promptnotice.FailureError || !t.silent || t.promoted || t.toolError || t.invalid || t.interjected || len(t.pending) > 0 {
		return false
	}
	return isSilentFinishTailNoise(text)
}
