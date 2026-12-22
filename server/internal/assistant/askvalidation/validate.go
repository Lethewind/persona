package askvalidation

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Parse runs every independent ask_user argument check and collects all problems in one Report. It never panics on
// malformed input and never relaxes a gate: each check is the same predicate the old fail-fast parser used, only the
// early returns become collected findings. The returned Call/Deadline are the normalized values the hub renders with;
// when the report has findings they must not be used to send a card.
func Parse(args json.RawMessage, now time.Time) (Call, DeadlineArgs, Deadline, *Report) {
	r := NewReport("")
	var a Call
	if err := json.Unmarshal(args, &a); err != nil {
		r.Add(fmt.Errorf("ask_user arguments: %w", err))
		return a, DeadlineArgs{}, Deadline{}, r
	}

	if len(a.Questions) == 0 {
		r.AddText("questions are required")
	}
	if a.WhyOwner != "" && !slices.Contains(WhyOwners, a.WhyOwner) {
		r.AddText(fmt.Sprintf("why_owner is one of %s", strings.Join(WhyOwners, ", ")))
	}
	if a.OwnerAction != "" && !slices.Contains(OwnerActions, a.OwnerAction) {
		r.AddText("owner_action must name a personal unlock, login, second factor, experience check or spending")
	}

	var da DeadlineArgs
	deadlineDecodeOK := true
	if err := json.Unmarshal(args, &da); err != nil {
		// A deadline or reversible of the wrong type is no deadline to ignore; keep the exact decode text.
		r.Add(fmt.Errorf("arguments: %v", err))
		deadlineDecodeOK = false
	}

	var deadline Deadline
	if deadlineDecodeOK {
		var err error
		deadline, err = askround.ReadDeadline(da, now)
		if err != nil {
			r.Add(err)
		}
	}

	if a.DecisionScope != "" && a.DecisionScope != "internal" && a.DecisionScope != "owner" {
		r.AddText("decision_scope must be internal or owner")
	}
	if a.WhyOwner == "" && a.OwnerAction == "" {
		switch a.DecisionScope {
		case "":
			if hasPersonalUnlockCue(args) {
				r.AddText("personal unlocks must use owner_action=personal_unlock, never provide a private key")
			} else {
				a.DecisionScope = "internal"
			}
		case "owner":
			a.WhyOwner = "only_owner_knows"
		}
	}
	if a.DecisionScope == "internal" && (a.WhyOwner != "" || a.OwnerAction != "") {
		if isRedlineOwnerAsk(a.OwnerAction, a.WhyOwner) || !slices.Contains(WhyOwners, a.WhyOwner) {
			r.AddText("an owner reason or personal action cannot be labelled internal")
		} else {
			a.DecisionScope = "owner"
		}
	}

	// grants_execute only unlocks a read-only task's writable continuation; the component owns the safety rule that it
	// must not launder a spending/personal/outward/irreversible or internal owner gate. Distinct reasons are reported
	// once even when several options carry the flag.
	grantReasons := map[string]bool{}
	for qi := range a.Questions {
		for _, o := range a.Questions[qi].Options {
			if o.GrantsExecute {
				if reason := ownerwait.GrantRejection(a.OwnerAction, a.WhyOwner, a.DecisionScope); reason != "" {
					grantReasons[reason] = true
				}
			}
		}
	}
	for reason := range grantReasons {
		r.AddText(reason)
	}

	// Hard redlines (personal unlocks, 2FA, logins, spending, and irreversible decisions) can never auto-execute
	// a deadline default. Reversible visible_to_others collaboration with an explicit recommendation may take a default.
	if at, atErr := askround.ParseDeadline(da.Deadline, now); atErr == nil && !at.IsZero() && da.Reversible.Known() && da.Reversible.Bool() &&
		(a.OwnerAction != "" || a.WhyOwner == ownerwait.WhyIrreversible) {
		r.AddText("personal actions, spending and irreversible decisions cannot take a default")
	}

	// Answers come back keyed by question text: two questions with the same text would lose one answer.
	asked := make([]proto.Question, len(a.Questions))
	for i, q := range a.Questions {
		if len(q.Body) > proto.QuestionBodyMaxBytes {
			r.AddText(fmt.Sprintf("questions[%d].body: at most %d UTF-8 bytes", i, proto.QuestionBodyMaxBytes))
		}
		a.HasPreview = a.HasPreview || q.Body != "" || q.BodyFormat != ""
		a.Questions[i].BodyFormat = proto.NormalizeQuestionBodyFormat(q.BodyFormat)
		asked[i].Question = q.Question
	}
	if proto.HasDuplicateQuestionText(asked) {
		r.Add(i18n.Err("hub-hub.duplicate_question"))
	}

	if string(a.ContextView) == "null" {
		a.ContextView = nil
	} else if len(a.ContextView) != 0 {
		if _, parsed, err := wire.ParseContextView(a.ContextView); err != nil {
			r.Add(fmt.Errorf("context_view: %w", err))
		} else {
			a.ContextView = parsed
		}
	}
	// The original arguments go to JSONB. Go's decoder replaces malformed UTF-8 and unpaired surrogates.
	if err := wire.CheckJSONBStringEncoding(args); err != nil {
		r.Add(fmt.Errorf("ask_user arguments: %w", err))
	}

	r.SetHint(ModeHint(a))
	return a, da, deadline, r
}

// SetHint sets the closing required-combination line.
func (r *Report) SetHint(hint string) { r.hint = hint }

// ModeHint states the one required combination for the call's current decision mode in a single sentence. It is
// appended only when the call has several findings (or the brief-only gate), so a single already-specific refusal
// keeps its exact text.
func ModeHint(a Call) string {
	switch {
	case a.OwnerAction != "":
		return "Required combo for a personal action: owner_action in personal_unlock/login/second_factor/experience_check/spending, no decision_scope=internal, no grants_execute option and no reversible default."
	case a.DecisionScope == "internal":
		return "Required combo for execution: omit owner_action/redline why_owner and omit grants_execute."
	case a.WhyOwner == ownerwait.WhyIrreversible:
		return "Required combo for an irreversible owner decision: why_owner=\"irreversible\", plus prior_decision, new_context and each questions[i].recommend equal to an exact option label (no grants_execute and no reversible default)."
	default:
		return "Required combo for an owner decision: why_owner in irreversible/visible_to_others/priority/acceptance/only_owner_knows, and any questions[i].recommend must equal an exact option label."
	}
}

func isRedlineOwnerAsk(ownerAction, whyOwner string) bool {
	return ownerAction != "" || whyOwner == ownerwait.WhyIrreversible || whyOwner == ownerwait.WhyVisibleOthers
}

func hasPersonalUnlockCue(raw json.RawMessage) bool {
	text := strings.ToLower(string(raw))
	return strings.Contains(text, "1password") || strings.Contains(text, "private key") || strings.Contains(text, "私钥") || strings.Contains(text, "personal_unlock") // i18n-ignore: personal unlock safety boundary
}
