package askvalidation

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/decisionbrief"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func Check(ctx context.Context, args json.RawMessage, a Call, report *Report, redirect func() error) error {
	// When argument parsing already rejects the call, merge the independent decision-brief findings into the same
	// report so the model gets every missing/conflicting item in one retry. A single finding stays its original error.
	if report.Len() > 0 {
		return Combine(report, checkAskBriefFindings(ctx, args, a))
	}
	// A syntactically complete call keeps the #30819 order: the task-acceptance redirect runs before the brief gate,
	// so an acceptance ask is redirected to task_review with its skeleton instead of being told to add brief fields.
	if err := redirect(); err != nil {
		return err
	}
	briefErrs := checkAskBriefFindings(ctx, args, a)
	if len(briefErrs) > 0 {
		// The brief gate is the only failure left: attach the mode's required-combination list so one retry is enough,
		// while preserving every brief leaf for stale-schema classification.
		return CombineBrief(ModeHint(a), briefErrs)
	}
	return nil
}

// checkAskBriefFindings keeps the full decision-brief gate for irreversible owner decisions while allowing routine
// owner asks to omit bureaucratic prior_decision/new_context fields. Explicit prior_decision/new_context values are
// still validated by decisionbrief (catching repeated question text or placeholders), and any supplied recommend must
// still match an exact option label.
func checkAskBriefFindings(ctx context.Context, args json.RawMessage, a Call) []error {
	if !decisionbrief.AskUserRequired(a.DecisionScope, a.OwnerAction) {
		return nil
	}
	if a.WhyOwner == ownerwait.WhyIrreversible {
		return decisionbrief.ForAsk(ctx).CheckAskUserFindings(args, a.DecisionScope, a.OwnerAction)
	}
	var wire struct {
		PriorDecision string `json:"prior_decision"`
		NewContext    string `json:"new_context"`
		Reason        string `json:"reason"`
		Questions     []struct {
			Recommend string `json:"recommend"`
			Options   []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(args, &wire); err != nil {
		return []error{fmt.Errorf("invalid decision brief: use text for prior_decision, new_context, reason and recommend")}
	}
	hasPrior := strings.TrimSpace(wire.PriorDecision) != ""
	hasNew := strings.TrimSpace(wire.NewContext) != ""
	if hasPrior || hasNew {
		checkArgs := args
		if !hasPrior || !hasNew {
			var obj map[string]json.RawMessage
			if json.Unmarshal(args, &obj) == nil && obj != nil {
				if !hasPrior {
					obj["prior_decision"] = json.RawMessage(`"none"`)
				}
				if !hasNew {
					obj["new_context"] = json.RawMessage(`"routine owner check"`)
				}
				if patched, err := json.Marshal(obj); err == nil {
					checkArgs = patched
				}
			}
		}
		return decisionbrief.ForAsk(ctx).CheckAskUserFindings(checkArgs, a.DecisionScope, a.OwnerAction)
	}
	var errs []error
	for i, q := range wire.Questions {
		rec := strings.TrimSpace(q.Recommend)
		if rec == "" || len(q.Options) == 0 {
			continue
		}
		matched := false
		for _, o := range q.Options {
			if strings.TrimSpace(o.Label) == rec {
				matched = true
				break
			}
		}
		if !matched {
			errs = append(errs, fmt.Errorf("questions[%d].recommend must be the exact label of one of its options, so the card can mark it", i))
		}
	}
	return errs
}

// StoredInput removes previews already carried by the interaction and fixes relative deadlines.
func StoredInput(args json.RawMessage, a Call, deadline Deadline, now time.Time, wait time.Duration) (json.RawMessage, time.Time, error) {
	expires := now.Add(wait)
	if len(a.ContextView) > 0 || a.HasPreview || !deadline.At.IsZero() {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(args, &m); err != nil {
			return nil, time.Time{}, fmt.Errorf("arguments: %v", err)
		}
		maps.DeleteFunc(m, func(key string, _ json.RawMessage) bool {
			return strings.EqualFold(key, "context_view") || a.HasPreview && strings.EqualFold(key, "questions")
		})
		if a.HasPreview {
			// The display preview lives in ix.Questions. Keep the rest of the arguments, including recommendations.
			var raw struct {
				Questions []map[string]json.RawMessage `json:"questions"`
			}
			if err := json.Unmarshal(args, &raw); err != nil {
				return nil, time.Time{}, fmt.Errorf("arguments: %w", err)
			}
			for _, q := range raw.Questions {
				maps.DeleteFunc(q, func(key string, _ json.RawMessage) bool {
					return strings.EqualFold(key, "body") || strings.EqualFold(key, "body_format")
				})
			}
			m["questions"], _ = json.Marshal(raw.Questions)
		}
		if !deadline.At.IsZero() { // askDeadlineOf recovers the absolute deadline at expiry.
			m["deadline"], _ = json.Marshal(deadline.At.Format(time.RFC3339Nano))
			if deadline.At.Before(expires) {
				expires = deadline.At
			}
		}
		if out, err := json.Marshal(m); err != nil {
			return nil, time.Time{}, err
		} else {
			args = out
		}
	}
	return args, expires, nil
}

// Populate binds the explicit task and prepares the display copy of each question.
func Populate(ctx context.Context, ix *proto.Interaction, a Call, da DeadlineArgs, deadline Deadline, lang i18n.Lang, loc *time.Location, bind func(context.Context, string, string, string) (string, bool)) error {
	// An explicit todo_id is validated, not silently dropped: it must name an open task this session may act on.
	// When omitted, askround falls back to the session's active task. A rejected id errors before any card is sent.
	if explicit := strings.TrimSpace(string(a.TodoID)); explicit != "" {
		todoID, ok := bind(ctx, ix.MachineID, ix.SessionID, explicit)
		if !ok {
			return fmt.Errorf("ask_user todo_id %q does not name an open task this session can bind to", explicit)
		}
		ix.TodoID = wireids.TodoID(todoID)
	}
	if len(a.Questions) > 0 {
		a.Questions[0].Body = decisionbrief.WithAskUserContext(lang, a.Questions[0].Body, ix.ToolInput)
	}
	for i, q := range a.Questions {
		ix.Questions = append(ix.Questions, proto.Question{Question: q.Question, Header: q.Header, MultiSelect: q.MultiSelect, Options: q.Options,
			Body: q.Body, BodyFormat: q.BodyFormat,
			Recommend: askRecommend(da, i, q.Options)})
	}
	keepAskDecision(ix, da, deadline)
	markRecommended(lang, loc, ix.Questions, deadline)
	return nil
}

// askRecommend and keepAskDecision live with the deadline arguments in askround.
var askRecommend = askround.Recommend
var keepAskDecision = askround.KeepDecision

// markRecommended notes on each question's recommended option that it is the recommendation and what its deadline
// does, in the owner's language, so the card says it (the label, which is the answer, is untouched).
var markRecommended = askround.MarkRecommended
