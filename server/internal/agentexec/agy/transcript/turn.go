package transcript

import (
	"slices"
	"strings"
	"time"

	agytext "github.com/nwverse/persona/server/internal/agentexec/agy/agyfulltext"
	"github.com/nwverse/persona/server/internal/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/agentexec/agy/promptnotice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hooks"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// ScreenErrorGap is how many steps after the input a screen error index may be.
const ScreenErrorGap = 32

// Preview remembers when a pane row's last text changed.
type AgyPreview struct {
	text string
	at   time.Time
}

// NextPreviews carries forward previews whose text is unchanged and whose time
// only moved forward, mirroring the companion's snapshot behavior.
func NextPreviews(previous map[string]AgyPreview, rows []proto.Session) map[string]AgyPreview {
	current := make(map[string]AgyPreview, len(rows))
	for i := range rows {
		row := &rows[i]
		if row.LastText == "" {
			continue
		}
		preview := AgyPreview{text: row.LastText, at: row.UpdatedAt}
		if old := previous[row.SessionID]; old.text == preview.text && old.at.Before(preview.at) {
			preview.at = old.at
		}
		current[row.SessionID] = preview
	}
	return current
}

// TurnEvidence is the summarized terminal state of one AGY turn.
type AgyTurnEvidence struct {
	inputDigest  string
	inputAt      time.Time
	inputSeq     int
	lastSeq      int
	replyAt      time.Time
	lastTextAt   time.Time
	finalSeq     int
	cancelledSeq int
	lastText     string
	// Activity / ActivityAt / ActivityWords describe the newest landed tool call
	// no assistant text or new prompt came after.
	activity           string
	activityAt         time.Time
	activityWords      string
	turnError          string
	turnErrorKind      string
	turnErrorCode      string
	turnErrorResetsAt  *time.Time
	turnErrorAfterWork bool
	turnErrorResumes   bool
}

// ClassifyTurnErrorKind classifies a turn error into a product error category.
func ClassifyTurnErrorKind(text string) string {
	if assistantwire.UsageLimitText(text) {
		return proto.TurnErrorUsageLimit
	}
	switch kind, _ := proto.CLIErrorKind(text); kind {
	case proto.CLIErrorQuota:
		return proto.TurnErrorUsageLimit
	case proto.CLIErrorSignedOut:
		return proto.TurnErrorUser
	}
	switch {
	case modelretry.Temporary(text):
		return proto.TurnErrorTransient
	case assistantwire.UserTurnErrorText(text):
		return proto.TurnErrorUser
	case modelretry.Permanent(text):
		lower := strings.ToLower(text)
		if strings.Contains(lower, "usage limit") || strings.Contains(lower, "usage_limit") ||
			strings.Contains(lower, "quota_exhausted") || strings.Contains(lower, "insufficient_quota") {
			return proto.TurnErrorUsageLimit
		}
		return proto.TurnErrorUser
	default:
		return ""
	}
}

func snippet(s string) string { return hooks.Snippet(s, 200) }

func userText(text string) string { return cleanUserText(text) }

// SummarizeTurn uses the same explicit inputs, visible assistant text, and
// trailing error steps as the pane history.
func SummarizeTurn(steps []AgyStep) AgyTurnEvidence {
	steps = PrepareInputs(steps, nil, nil)
	var input, reply, final, turnErrStep, promptErrStep *AgyStep
	var afterWork, turnErrAfterWork, inCompactTurn bool
	var cancelledSeq int
	var out AgyTurnEvidence
	var actStep *AgyStep
	var actCall *AgyToolCall
	var silentFinish silentFinishTracker
	clearActivity := func() { actStep, actCall = nil, nil }
	for i := range steps {
		step := &steps[i]
		out.lastSeq = step.seq
		switch step.typ {
		case "USER_INPUT":
			text := userText(step.content)
			explicit := step.source == "" || step.source == "USER_EXPLICIT"
			if explicit && step.steered && !agytext.IsCompactCommand(text) {
				inCompactTurn, final = false, nil
				if step.promptNotice != nil && step.promptNotice.Err() != nil && strings.TrimSpace(step.promptNotice.Err().TurnError()) != "" {
					promptErrStep = step
				}
				continue
			}
			if explicit && agytext.IsCompactCommand(text) {
				inCompactTurn = true
				input, final, turnErrStep, promptErrStep, cancelledSeq = step, nil, nil, nil, 0
				afterWork, turnErrAfterWork = false, false
				silentFinish.reset()
				clearActivity()
				continue
			}
			inCompactTurn = false
			input, reply, final, turnErrStep, promptErrStep, cancelledSeq = nil, nil, nil, nil, nil, 0
			afterWork, turnErrAfterWork = false, false
			silentFinish.reset()
			clearActivity()
			if explicit {
				input = step
				if step.promptNotice != nil && step.promptNotice.Err() != nil && strings.TrimSpace(step.promptNotice.Err().TurnError()) != "" {
					promptErrStep = step
				}
			}
		case "PLANNER_RESPONSE":
			final, turnErrStep, turnErrAfterWork, cancelledSeq = nil, nil, false, 0
			if failure := promptnotice.PlannerFailure(step.status, step.error, step.content); failure.Kind() != "" {
				clearActivity()
				silentFinish.clearPending()
				if silentFinish.suppressFailure(failure.Kind(), failure.Text()) {
					continue
				}
				if failure.Kind() == promptnotice.FailureError {
					turnErrStep, turnErrAfterWork = step, afterWork
				} else {
					cancelledSeq = step.seq
				}
				continue
			}
			silentFinish.observePlanner(*step)
			if strings.TrimSpace(step.content) != "" {
				if !inCompactTurn {
					reply = step
				}
				afterWork = true
				clearActivity()
				if !inCompactTurn && stepIsDone(step.status) && len(step.toolCalls) == 0 {
					final = step
				}
			}
			if len(step.toolCalls) != 0 {
				afterWork = true
			}
			for _, call := range step.toolCalls {
				if call == nil {
					continue
				}
				actStep, actCall = step, call
			}
		case "GENERIC":
			final, cancelledSeq = nil, 0
			afterWork = true
			silentFinish.observeGeneric(*step)
		case "ERROR_MESSAGE":
			final = nil
			clearActivity()
			silentFinish.clearPending()
			errText := step.error
			if errText == "" {
				errText = step.content
			}
			if CancelledErrorStep(*step) || InterruptedErrorStep(*step) {
				if !silentFinish.suppressFailure(promptnotice.FailureInterrupted, errText) {
					cancelledSeq = step.seq
				}
				continue
			}
			if silentFinish.suppressFailure(promptnotice.FailureError, errText) {
				continue
			}
			turnErrStep = step
			turnErrAfterWork = afterWork
		case "SYSTEM_MESSAGE", "CORTEX_STEP_TYPE_SYSTEM_MESSAGE":
			final = nil
		case "CHECKPOINT":
			if final != nil {
				inCompactTurn = true
			}
			final = nil
		}
	}
	if actCall != nil {
		actName, actArgs := agyinput.ToolInput(actCall.name, actCall.args, slices.Contains(actStep.truncatedFields, "tool_calls"))
		out.activity, out.activityWords = transcript.ActivityWords(actName, actArgs)
		out.activityAt, _ = time.Parse(time.RFC3339Nano, actStep.createdAt)
	}
	if reply != nil {
		out.lastText = snippet(agytext.AssistantText(reply.content))
		out.lastTextAt, _ = time.Parse(time.RFC3339Nano, reply.createdAt)
		if edited, err := time.Parse(time.RFC3339Nano, reply.updatedAt); err == nil && edited.After(out.lastTextAt) {
			out.lastTextAt = edited
		}
	}
	if turnErrStep == nil && promptErrStep != nil {
		e := promptErrStep.promptNotice.Err()
		if !silentFinish.suppressFailure(promptnotice.FailureError, e.TurnError()) {
			turnErrStep = &AgyStep{error: e.TurnError(), turnError: &AgyStepTurnError{turnError: e.TurnError(),
				turnErrorKind: e.TurnErrorKind(), turnErrorCode: e.TurnErrorCode(), turnErrorResetsAt: e.TurnErrorResetsAt(),
				turnErrorAfterWork: e.TurnErrorAfterWork(), turnErrorResumes: e.TurnErrorResumes()}}
			turnErrAfterWork = afterWork
		}
	}
	if turnErrStep != nil {
		out.NoteTurnError(turnErrStep, turnErrAfterWork)
	}
	if input != nil && input.index != nil {
		out.inputAt, _ = time.Parse(time.RFC3339Nano, input.createdAt)
		out.inputDigest = nodeclient.AgyPromptDigest(userText(input.content))
		out.inputSeq = input.seq
	}
	if final != nil && final.index != nil && out.lastText != "" {
		out.replyAt, _ = time.Parse(time.RFC3339Nano, final.createdAt)
		out.finalSeq = final.seq
	}
	out.cancelledSeq = cancelledSeq
	return out
}

// NoteTurnError records the error step that ended the turn.
func (out *AgyTurnEvidence) NoteTurnError(step *AgyStep, afterWork bool) {
	text := strings.TrimSpace(step.error)
	if text == "" {
		text = strings.TrimSpace(step.content)
	}
	if step.turnError != nil && strings.TrimSpace(step.turnError.turnError) != "" {
		text = strings.TrimSpace(step.turnError.turnError)
	}
	if text == "" {
		text = "Error"
	}
	out.turnError = text
	out.turnErrorAfterWork = afterWork
	if step.turnError != nil {
		out.turnErrorKind = strings.TrimSpace(step.turnError.turnErrorKind)
		out.turnErrorCode = strings.TrimSpace(step.turnError.turnErrorCode)
		if step.turnError.turnErrorAfterWork {
			out.turnErrorAfterWork = true
		}
		out.turnErrorResumes = step.turnError.turnErrorResumes
		if ts, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(step.turnError.turnErrorResetsAt)); err == nil {
			out.turnErrorResetsAt = &ts
		}
	}
	if out.turnErrorKind == "" {
		out.turnErrorKind = ClassifyTurnErrorKind(text)
	}
	if out.turnErrorCode == "" && assistantwire.InlineMediaBudgetErrorText(text) {
		out.turnErrorKind, out.turnErrorCode = proto.TurnErrorUser, proto.TurnErrorMediaBudgetExceeded
	}
	if out.turnErrorCode == "" && out.turnErrorKind == proto.TurnErrorTransient && modelretry.CapacityUnavailable(text) {
		out.turnErrorCode = proto.TurnErrorCapacityUnavailable
	}
}

// WithScreenError applies a screen-only error as the turn's last step when it
// lands within the allowed gap and no other error is recorded.
func (out AgyTurnEvidence) WithScreenError(step AgyStep) AgyTurnEvidence {
	if out.inputSeq == 0 || out.lastSeq != out.inputSeq || step.seq <= out.inputSeq || step.seq-out.inputSeq > ScreenErrorGap || out.turnError != "" {
		return out
	}
	out.lastSeq = step.seq
	out.NoteTurnError(&step, false)
	return out
}
