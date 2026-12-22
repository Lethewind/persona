package taskworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// The progress conversation (docs/assistant/owner-utterances.md "Progress", #22923) runs while this module is loaded:
// its loop is this module's background job, its tools are this module's, and the Progress button's route is this
// module's. The core's progress answers unavailable without them.

// ownerWordsProgressJob is the background job that runs the progress conversation's loop.
const ownerWordsProgressJob = "owner-words-progress"

// progressAwayKey is the module's setting: how many hours away count as away, so that coming back starts a run.
const progressAwayKey = modapi.OwnerWordsProgressAwayKey

// progressAwayDefault is the setting's value while nothing is stored; progressAwayMost the most it takes. 0 turns the
// return trigger off.
const (
	progressAwayDefault = 2
	progressAwayMost    = 24
)

// progressAwayHours is the setting in force for what is stored: the default when nothing is, or when what is stored no
// longer reads.
func progressAwayHours(stored json.RawMessage) float64 {
	if len(bytes.TrimSpace(stored)) == 0 {
		return progressAwayDefault
	}
	hours, err := parseProgressAway(stored)
	if err != nil {
		return progressAwayDefault
	}
	return hours
}

// progressAwayAfter is how long away starts a run on return, 0 for never.
func progressAwayAfter(stored json.RawMessage) time.Duration {
	return time.Duration(progressAwayHours(stored) * float64(time.Hour))
}

// parseProgressAway reads a proposed number of hours: 0 (off) or from half an hour to a day.
func parseProgressAway(raw json.RawMessage) (float64, error) {
	var hours *float64
	if err := json.Unmarshal(raw, &hours); err != nil || hours == nil || math.IsNaN(*hours) || math.IsInf(*hours, 0) {
		return 0, errors.New("a number of hours: 0 (off), or 0.5 to 24")
	}
	if *hours != 0 && (*hours < 0.5 || *hours > progressAwayMost) {
		return 0, fmt.Errorf("%v hours: use 0 (off), or 0.5 to 24", *hours)
	}
	return *hours, nil
}

// progressAwaySetting is the setting as the core shows and changes it.
func progressAwaySetting(prompts modapi.PromptPort) modapi.Setting {
	return modapi.Setting{
		Key: progressAwayKey,
		Value: func(stored json.RawMessage) json.RawMessage {
			return json.RawMessage(strconv.FormatFloat(progressAwayHours(stored), 'f', -1, 64))
		},
		Check: func(proposed json.RawMessage) (json.RawMessage, error) {
			if string(bytes.TrimSpace(proposed)) == "null" {
				return nil, nil
			}
			hours, err := parseProgressAway(proposed)
			if err != nil {
				return nil, err
			}
			return json.RawMessage(strconv.FormatFloat(hours, 'f', -1, 64)), nil
		},
		Describe: func(value json.RawMessage, lang string) string {
			hours := progressAwayHours(value)
			if hours == 0 {
				return prompts.Translate(lang, "assistant-settings_tool.progress_away_off", nil)
			}
			return prompts.Translate(lang, "assistant-settings_tool.progress_away_on", map[string]any{"hours": strconv.FormatFloat(hours, 'f', -1, 64)})
		},
	}
}

// progressDoneArgs is workspace_progress_done's input.
type progressDoneArgs struct {
	Note string `json:"note"`
}

// progressTools are the progress conversation's tools: workspace_progress for the main chat (a run now), the run's own,
// which answer only the run's conversation, and a sort's, which answer only the conversation the owner handed it to.
func progressTools(p modapi.OwnerWordsProgressPort, prompts modapi.PromptPort) []modapi.MCPTool {
	return []modapi.MCPTool{
		workspaceTool(prompts, "workspace_progress", func(ctx context.Context, call modapi.ToolCall, _ string, _ struct{}) (modapi.ToolResult, error) {
			out, err := p.Start(ctx, &call)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			if out.Started {
				return modapi.ToolText("A progress summary started: its card appears at the top of the main chat now and fills in as it reads. Tell the owner it is on its way; do not read the tasks yourself."), nil
			}
			return modapi.ToolText(fmt.Sprintf("A progress summary is already reading %d tasks (%d more wait); its card at the top of the main chat fills in as it goes.", out.Tasks, out.Waiting)), nil
		}),
		workspaceTool(prompts, "workspace_progress_read", func(ctx context.Context, call modapi.ToolCall, _ string, in modapi.OwnerWordsProgressRead) (modapi.ToolResult, error) {
			text, err := p.Read(ctx, call, in)
			return modapi.ToolText(text), err
		}),
		workspaceTool(prompts, "workspace_progress_write", func(ctx context.Context, call modapi.ToolCall, _ string, in modapi.OwnerWordsProgressWrite) (modapi.ToolResult, error) {
			text, err := p.Write(ctx, call, in)
			return modapi.ToolText(text), err
		}),
		workspaceTool(prompts, "workspace_progress_done", func(ctx context.Context, call modapi.ToolCall, _ string, in progressDoneArgs) (modapi.ToolResult, error) {
			text, err := p.Finish(ctx, call, in.Note)
			return modapi.ToolText(text), err
		}),
		// A sort the owner handed to the main chat from the card, answered only to the conversation it went to
		// (docs/assistant/owner-utterances.md "Sorting with Persona").
		workspaceTool(prompts, "workspace_sorting_items", func(ctx context.Context, call modapi.ToolCall, _ string, _ struct{}) (modapi.ToolResult, error) {
			text, err := p.SortItems(ctx, call)
			return modapi.ToolText(text), err
		}),
		workspaceTool(prompts, "workspace_sorting_apply", func(ctx context.Context, call modapi.ToolCall, _ string, in modapi.OwnerWordsSortApply) (modapi.ToolResult, error) {
			text, err := p.SortApply(ctx, call, in)
			return modapi.ToolText(text), err
		}),
		workspaceTool(prompts, "workspace_sorting_done", func(ctx context.Context, call modapi.ToolCall, _ string, _ struct{}) (modapi.ToolResult, error) {
			text, err := p.SortDone(ctx, call)
			return modapi.ToolText(text), err
		}),
	}
}

// progressStartResponse is what the Progress route answers: a run started now, or one under way with its counts.
type progressStartResponse struct {
	Started bool `json:"started"`
	Tasks   int  `json:"tasks"`
	Waiting int  `json:"waiting"`
}

// progressRoute starts a run for the Task Workspace's Progress button: 202 with what it did, 503 while the progress is
// not available.
// progressRoute starts a progress run. A request for another manager, or one that names none, is refused before
// anything else (target, 403 / 400), as on every other workspace route; only then does an unavailable progress answer
// 503.
func progressRoute(p modapi.OwnerWordsProgressPort, target workspaceTarget, logf func(string, ...any)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if target != nil && !target.CheckTarget(w, r) {
			return
		}
		if p == nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		out, err := p.Start(r.Context(), nil)
		if err != nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		if err := json.NewEncoder(w).Encode(progressStartResponse{Started: out.Started, Tasks: out.Tasks, Waiting: out.Waiting}); err != nil {
			logf("write progress: %v", err)
		}
	}
}

// registerProgress adds the progress conversation's setting, job, tools and route. Without the owner-words port the
// route answers 503 and there is no job and no tool. target is the workspace's own check of the manager a request names
// (CheckTarget), which the route runs first, as the workspace's other routes do; nil only in a host without the
// workspace's to-dos.
func registerProgress(h modapi.Host, words modapi.OwnerUtterancePort, target workspaceTarget) error {
	if err := h.AddSetting(progressAwaySetting(h.Prompts())); err != nil {
		return err
	}
	var p modapi.OwnerWordsProgressPort
	if words != nil {
		p = words.OwnerWordsProgress()
	}
	if p != nil {
		if err := h.AddBackgroundJob(ownerWordsProgressJob, func(ctx context.Context) error { return p.Run(ctx, progressAwayAfter) }); err != nil {
			return err
		}
		for _, tool := range progressTools(p, h.Prompts()) {
			if err := h.AddMCPTool(tool); err != nil {
				return err
			}
		}
	}
	return h.AddHubRoute("POST "+modapi.TaskWorkspacePath+"/progress", ownerRoute(progressRoute(p, target, h.Logf)))
}
