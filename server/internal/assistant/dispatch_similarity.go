package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
)

const (
	// A just-closed task may still have its Agent. Keep immediate follow-ups on that conversation while it remains linked.
	dispatchRecentClose = 15 * time.Minute

	// Synchronous callers (task_plan, agent_start, plan Start) keep 18 s so interactive requests stay within client
	// timeouts; background open-plan overlap refresh gives CLI launchers 50 s while direct API and fallback calls keep 18 s.
	dispatchSimilarityTimeout         = 18 * time.Second
	dispatchSimilarityLauncherTimeout = 50 * time.Second
	dispatchSimilarityMaxTokens       = 1024
)

func dispatchSimilarityBudget(background bool, runLauncher string) time.Duration {
	if background && runLauncher != "" {
		return dispatchSimilarityLauncherTimeout
	}
	return dispatchSimilarityTimeout
}

func (s *Service) similarDispatch(ctx context.Context, task PlanTask, request *BriefRequest, todos []Todo, background bool) (Todo, bool) {
	proposed := clip(task.Title, 160) + "\n" + clip(task.Goal, 400) + "\n" + clip(stripContext(task.Prompt), 1200)
	if request != nil {
		proposed += "\n" + clip(request.Text, 400)
	}
	now := time.Now()
	byID := make(map[string]Todo, len(todos))
	var raw []dispatchmatch.SimilarityCandidate
	for _, todo := range todos {
		if todo.Cancelled() || todo.DoneAt != nil && now.Sub(*todo.DoneAt) > dispatchRecentClose || !slices.ContainsFunc(todo.Agents, func(agent TodoAgent) bool {
			return agent.DismissedAt == nil && (agent.active() || todo.DoneAt != nil) && agent.SessionID != ""
		}) {
			continue
		}
		brief, _ := s.briefOfTodo(todo.ID)
		byID[todo.ID] = todo
		raw = append(raw, dispatchmatch.NewSimilarityCandidate(
			todo.ID,
			clip(todo.Title, 160)+"\n"+clip(brief.Goal, 400),
			clip(stripContext(todo.Notes), 900),
		))
	}
	candidates := dispatchmatch.RankSimilarityCandidates(proposed, raw)
	if len(candidates) == 0 {
		return Todo{}, false
	}
	id, matched, err := s.models().JudgeDispatch(ctx, proposed, candidates, background, dispatchSimilarityTimeout, dispatchSimilarityBudget, dispatchSimilarityMaxTokens)
	if err != nil {
		s.logf("dispatch reuse: similarity check unavailable: %v", err)
	}
	if !matched {
		return Todo{}, false
	}
	return byID[id], true
}
