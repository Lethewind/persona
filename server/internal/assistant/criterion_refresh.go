package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Only task-bound forge links can be refreshed; arbitrary provider URLs are never fetched.
func (s *Service) criterionEvidenceRefreshRoutes() {
	taskRoutesOf(s).HandleTask(assistantwire.RouteTaskEvidenceRefresh, func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("full device role required"))
			return
		}
		var in struct {
			URL string `json:"url"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&in) != nil {
			apierr.Write(w, http.StatusBadRequest, errors.New("PR URL required"))
			return
		}
		task, ok, err := s.todo(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("to-do not found"))
			return
		}
		urls := criterionPRs(task)
		urls = append(urls, task.PRs...)
		urls = append(urls, task.PRURL)
		if !slices.ContainsFunc(urls, func(url string) bool { return triageNormalizePRURL(url) == triageNormalizePRURL(in.URL) }) {
			apierr.Write(w, http.StatusBadRequest, errors.New("PR is not linked to this task"))
			return
		}
		match := todobook.CiPRURL.FindStringSubmatch(in.URL)
		forge, supported := s.forge().(prStatusForge)
		if match == nil || !supported {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("PR status provider unavailable"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		number, _ := strconv.Atoi(match[2])
		status, err := forge.PRStatus(ctx, match[1], number)
		if err != nil {
			s.logf("task %s: evidence refresh: %v", task.ID, err)
			apierr.Write(w, http.StatusBadGateway, errors.New("PR provider could not be reached or did not authorize the read; retry later"))
			return
		}
		status.URL, status.CheckedAt = in.URL, time.Now().UTC()
		s.observeCriterionPR(ctx, task.ID, status)
		if err = s.applyPRStatus(ctx, task, status); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("PR observation could not be saved"))
			return
		}
		current, exists := s.todoNow(task.ID)
		if !exists {
			apierr.Write(w, http.StatusNotFound, errors.New("to-do not found"))
			return
		}
		apierr.WriteJSON(w, map[string]any{"todo": s.withBrief(formatTodo(*current.Told(r.Context(), s.taskRunLinks)))})
	})
}
