package assistant

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type standingCardAssessment struct {
	WithinTask bool              `json:"within_task"`
	Complete   bool              `json:"complete"`
	Proceed    bool              `json:"proceed"`
	Actions    []string          `json:"actions"`
	Answers    map[string]string `json:"answers"`
	Reason     string            `json:"reason"`
}

func assessStandingWith(ctx context.Context, m jsonModel, ix proto.Interaction, task string, directory ...string) (standingCardAssessment, error) {
	if !standingCardCandidate(ix) {
		return standingCardAssessment{}, nil
	}
	cwd := ""
	if len(directory) > 0 {
		cwd = strings.Join(directory, ", ")
	}
	var out struct {
		WithinTask bool                       `json:"within_task"`
		Complete   bool                       `json:"complete"`
		Proceed    bool                       `json:"proceed"`
		Actions    []string                   `json:"actions"`
		Answers    map[string]json.RawMessage `json:"answers"`
		Reason     string                     `json:"reason"`
	}
	if err := m.JSON(ctx, prompts.RenderStandingActions(), prompts.RenderStandingActionsInput(prompts.StandingActionsInput{Task: task, Card: cardpolicy.StandingCardText(ix), Directory: cwd}), &out); err != nil {
		return standingCardAssessment{}, err
	}
	a := standingCardAssessment{WithinTask: out.WithinTask, Complete: out.Complete, Proceed: out.Proceed, Actions: out.Actions, Reason: out.Reason}
	if !a.WithinTask || !a.Complete || !a.Proceed {
		return a, nil
	}
	actions, err := cardpolicy.StandingValidateAssessment(ix, a.Reason, a.Actions)
	if err != nil {
		return standingCardAssessment{}, err
	}
	a.Actions = actions
	if ix.Kind == proto.IxQuestion {
		if cardpolicy.StandingAllQuestionsHaveOptions(ix) {
			raw, _ := json.Marshal(out.Answers)
			answers, err := interactionAnswers(ix, raw)
			if err != nil {
				return standingCardAssessment{}, err
			}
			a.Answers = answers
		} else {
			answers, err := cardpolicy.StandingDecodeFreeformAnswers(ix, out.Answers, checkOptions)
			if err != nil {
				return standingCardAssessment{}, err
			}
			a.Answers = answers
		}
		if err := cardpolicy.StandingValidateAnswers(ix, a.Answers); err != nil {
			return standingCardAssessment{}, err
		}
	}
	return a, nil
}

func standingAssessmentAllowed(grant StandingAuthorization, a standingCardAssessment, ix proto.Interaction) bool {
	return a.WithinTask && a.Complete && a.Proceed && cardpolicy.StandingActionsAllowed(grant.Actions, grant.Reversible, a.Actions, ix)
}

func (s *Service) assessStandingInteraction(ctx context.Context, ix proto.Interaction, task string, directory ...string) (standingCardAssessment, error) {
	if action, answers, ok, err := cardpolicy.StandingPlainConfirmation(ix); ok {
		if err != nil {
			return standingCardAssessment{}, err
		}
		return standingCardAssessment{WithinTask: true, Complete: true, Proceed: true, Actions: []string{action}, Answers: answers, Reason: "Plain action confirmation"}, nil
	}
	m := s.standingJudgeModel
	if m == nil {
		m = s.models().PurposeModel("agent.delegate")
	}
	return assessStandingWith(ctx, m, ix, task, directory...)
}
