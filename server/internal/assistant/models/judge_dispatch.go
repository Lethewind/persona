package models

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"github.com/nwverse/persona/server/internal/prompts"
)

// JudgeDispatch keeps resolution inside the existing end-to-end deadline.
func (s *Component) JudgeDispatch(ctx context.Context, proposed string, candidates []dispatchmatch.SimilarityCandidate, background bool, resolveTimeout time.Duration, budget func(bool, string) time.Duration, maxTokens int) (string, bool, error) {
	start := time.Now()
	ctx, j := s.BeginJudge(ctx, "dispatch_reuse", "first")
	j.asked = true
	resolveCtx, resolveCancel := context.WithTimeout(ctx, resolveTimeout)
	model, cfg, err := s.ResolvePurposeClient(resolveCtx, judgePurpose, j.sample.Operation)
	resolveCancel()
	if err != nil {
		j.Finish(err, "unjudged", false)
		return "", false, err
	}
	judgeCtx, cancel := context.WithDeadline(ctx, start.Add(budget(background, cfg.RunLauncher)))
	defer cancel()
	model = j.observe(model)
	payload := dispatchmatch.MarshalSimilarityInput(proposed, candidates)
	var result struct {
		Candidate        int    `json:"candidate"`
		ProposedEvidence string `json:"proposed_evidence"`
		ExistingEvidence string `json:"existing_evidence"`
	}
	if cfg.RunLauncher != "" {
		err = model.JSONMaxNoThinking(judgeCtx, prompts.RenderDispatchReuse(), string(payload), maxTokens, &result)
	} else {
		err = model.JSON(judgeCtx, prompts.RenderDispatchReuse(), string(payload), &result)
	}
	if err != nil {
		j.Finish(err, "unjudged", false)
		return "", false, err
	}
	matchedID, matched := dispatchmatch.VerifySimilarityMatch(proposed, candidates, result.Candidate, result.ProposedEvidence, result.ExistingEvidence)
	j.Finish(nil, "judged", result.Candidate != 0 && !matched)
	return matchedID, matched, nil
}
