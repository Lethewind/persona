package volcvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/i18n"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// generateArgs are the arguments of ToolGenerate. Every one is optional except the prompt; the settings fill the
// rest. Unknown fields are refused, not ignored.
type generateArgs struct {
	Prompt        string `json:"prompt"`
	Model         string `json:"model"`
	Resolution    string `json:"resolution"`
	Ratio         string `json:"ratio"`
	Duration      *int   `json:"duration"`
	FPS           *int   `json:"fps"`
	GenerateAudio *bool  `json:"generate_audio"`
	Seed          *int64 `json:"seed"`
}

// checkArgs are the arguments of ToolCheck.
type checkArgs struct {
	ID string `json:"id"`
}

// mcpTools is the mcp_tools namespace: call reads TaskCheck, describe gives the card text for ToolGenerate, and do
// runs it once the owner approved.
func (p *Plugin) mcpTools(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	switch method {
	case "call":
		var params wire.MCPToolCallParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, coded("invalid_params", err.Error())
		}
		if params.Contribution == ToolCheck {
			return p.checkTask(ctx, json.RawMessage(params.Args))
		}
		if params.Contribution == ToolGenerate {
			return nil, coded("unsupported", ToolGenerate+" is a write tool: describe it, then do")
		}
		return nil, ext.NoContribution(string(params.Contribution))
	case "describe":
		var params wire.MCPToolCallParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, coded("invalid_params", err.Error())
		}
		switch params.Contribution {
		case ToolGenerate:
			return wire.MCPToolDescribeResult{Summary: p.describe(json.RawMessage(params.Args))}, nil
		case ToolCheck:
			return nil, coded("unsupported", ToolCheck+" is a read tool: call it")
		}
		return nil, ext.NoContribution(string(params.Contribution))
	case "do":
		var params wire.MCPToolDoParams
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, coded("invalid_params", err.Error())
		}
		if params.Contribution == ToolGenerate {
			return p.generate(ctx, json.RawMessage(params.Args))
		}
		if params.Contribution == ToolCheck {
			return nil, coded("unsupported", ToolCheck+" is a read tool: call it")
		}
		return nil, ext.NoContribution(string(params.Contribution))
	}
	return nil, ext.UnknownMethod(ext.MCPToolsNamespace + "." + method)
}

// coded is an error the model acts on: a stable code and one sentence in the owner's language.
func coded(code, message string) *ext.Error { return &ext.Error{Code: code, Message: message} }

// decodeArgs decodes a tool's arguments, refusing a field the tool does not declare and trailing JSON.
func decodeArgs(raw json.RawMessage, v any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("the arguments have more than one JSON value")
	}
	return nil
}

// paramsFrom merges the tool's arguments over the saved settings and checks the result.
func (p *Plugin) paramsFrom(a generateArgs) (ark.Params, error) {
	params := ark.Params{
		Model:         p.cfg.Model,
		Prompt:        a.Prompt,
		Resolution:    p.cfg.Resolution,
		Ratio:         p.cfg.Ratio,
		Duration:      p.cfg.Duration,
		FPS:           ark.FPS[0],
		GenerateAudio: p.cfg.GenerateAudio,
		Seed:          a.Seed,
	}
	if strings.TrimSpace(a.Model) != "" {
		params.Model = strings.TrimSpace(a.Model)
	}
	if strings.TrimSpace(a.Resolution) != "" {
		params.Resolution = strings.TrimSpace(a.Resolution)
	}
	if strings.TrimSpace(a.Ratio) != "" {
		params.Ratio = strings.TrimSpace(a.Ratio)
	}
	if a.Duration != nil {
		params.Duration = *a.Duration
	}
	if a.FPS != nil {
		params.FPS = *a.FPS
	}
	if a.GenerateAudio != nil {
		params.GenerateAudio = a.GenerateAudio
	}
	return params, params.Validate()
}

// generate is ToolGenerate's do: create the task, then wait a bounded while for it, and answer with the video or the
// task the owner can ask about again.
func (p *Plugin) generate(ctx context.Context, raw json.RawMessage) (any, error) {
	var args generateArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, coded("invalid_params", i18n.T(p.lang, "invalid_params", i18n.Args{"why": err.Error()}))
	}
	if p.cfgErr != nil {
		return nil, coded("invalid_config", i18n.T(p.lang, "config_invalid", i18n.Args{"why": p.why(p.cfgErr)}))
	}
	client, err := p.client()
	if err != nil {
		if errors.Is(err, errNoKey) {
			return nil, coded("not_configured", i18n.T(p.lang, "not_configured"))
		}
		return nil, coded("invalid_config", i18n.T(p.lang, "config_invalid", i18n.Args{"why": p.why(err)}))
	}
	params, err := p.paramsFrom(args)
	if err != nil {
		return nil, coded("invalid_params", i18n.T(p.lang, "invalid_params", i18n.Args{"why": p.why(err)}))
	}
	createCtx, cancel := context.WithTimeout(ctx, createMost)
	defer cancel()
	task, err := client.CreateTask(createCtx, params)
	if err != nil {
		return nil, p.toolError(err)
	}
	p.keep(task, params)
	p.logf("task %s created: model %s, %d s, %s, %s", task.ID, params.Model, params.Duration, params.Resolution, params.Ratio)
	if task.State.Terminal() || p.cfg.wait() == 0 {
		return p.taskResult(task, params)
	}
	wait := time.Duration(p.cfg.wait()) * time.Second
	last := task
	pollCtx, pollCancel := context.WithTimeout(ctx, wait)
	defer pollCancel()
	task, err = client.PollTask(pollCtx, task.ID, ark.PollOptions{Interval: pollInterval, Timeout: wait})
	if err == nil {
		p.keep(task, params)
		p.logf("task %s succeeded", task.ID)
		return p.taskResult(task, params)
	}
	if failed, ok := ark.AsTaskFailed(err); ok {
		p.keep(task, params)
		p.logf("task %s failed (%s)", task.ID, failed.Code)
		return nil, coded("task_failed", i18n.T(p.lang, "generate_failed", i18n.Args{"id": task.ID, "why": failureText(p.lang, failed)}))
	}
	// Out of time, or the caller went away: answer with the task as last read and let the owner ask again. A really
	// cancelled call is not an answer.
	if ctx.Err() != nil {
		return nil, coded("timeout", i18n.T(p.lang, "timeout_error"))
	}
	if task == nil {
		task = last // the poll's own context ran out inside a read: the task as it was is all we have
	} else {
		p.keep(task, params)
	}
	task = p.refresh(ctx, client, task)
	p.keep(task, params)
	return p.taskResult(task, params)
}

// taskResult is a task as the model reads it: the video when it is ready, the task's state otherwise.
func (p *Plugin) taskResult(task *ark.Task, params ark.Params) (any, error) {
	switch task.State {
	case ark.StateSucceeded:
		return &wire.MCPToolCallResult{Text: i18n.T(p.lang, "generate_ready", i18n.Args{
			"id": task.ID, "model": task.Model, "duration": params.Duration, "url": task.VideoURL,
		})}, nil
	case ark.StateFailed:
		return nil, coded("task_failed", i18n.T(p.lang, "generate_failed", i18n.Args{
			"id": task.ID, "why": failureText(p.lang, &ark.TaskFailedError{TaskID: task.ID, Code: task.ErrorCode, Message: task.ErrorMessage}),
		}))
	default:
		return &wire.MCPToolCallResult{Text: i18n.T(p.lang, "task_running", i18n.Args{
			"id": task.ID, "state": p.stateWord(task.State),
		})}, nil
	}
}

// refresh reads the task once more, with its own short time; when that fails the task as last read is kept.
func (p *Plugin) refresh(ctx context.Context, client *ark.Client, last *ark.Task) *ark.Task {
	rctx, cancel := context.WithTimeout(ctx, readMost)
	defer cancel()
	task, err := client.GetTask(rctx, last.ID)
	if err != nil {
		return last
	}
	return task
}

// checkTask is ToolCheck's call: one read of a task, answering its state and, when it succeeded, the video.
func (p *Plugin) checkTask(ctx context.Context, raw json.RawMessage) (any, error) {
	var args checkArgs
	if err := decodeArgs(raw, &args); err != nil {
		return nil, coded("invalid_params", i18n.T(p.lang, "invalid_params", i18n.Args{"why": err.Error()}))
	}
	id := strings.TrimSpace(args.ID)
	if id == "" {
		return nil, coded("invalid_params", i18n.T(p.lang, "v_bad_id"))
	}
	client, err := p.client()
	if err != nil {
		if errors.Is(err, errNoKey) {
			return nil, coded("not_configured", i18n.T(p.lang, "not_configured"))
		}
		return nil, coded("invalid_config", i18n.T(p.lang, "config_invalid", i18n.Args{"why": p.why(err)}))
	}
	rctx, cancel := context.WithTimeout(ctx, readMost)
	defer cancel()
	task, err := client.GetTask(rctx, id)
	if err != nil {
		return nil, p.toolError(err)
	}
	p.touch(task)
	switch task.State {
	case ark.StateSucceeded:
		return &wire.MCPToolCallResult{Text: i18n.T(p.lang, "check_ready", i18n.Args{
			"id": task.ID, "model": task.Model, "url": task.VideoURL,
		})}, nil
	case ark.StateFailed:
		return &wire.MCPToolCallResult{Text: i18n.T(p.lang, "check_failed", i18n.Args{
			"id": task.ID, "why": failureText(p.lang, &ark.TaskFailedError{TaskID: task.ID, Code: task.ErrorCode, Message: task.ErrorMessage}),
		})}, nil
	default:
		return &wire.MCPToolCallResult{Text: i18n.T(p.lang, "check_running", i18n.Args{
			"id": task.ID, "model": task.Model, "state": p.stateWord(task.State),
		})}, nil
	}
}

// describe is ToolGenerate's card text: what the task will make and that it is billed. It reads the arguments
// leniently: a card must still say something when the model sent a value the run will refuse.
func (p *Plugin) describe(raw json.RawMessage) string {
	var args generateArgs
	_ = json.Unmarshal(raw, &args)
	prompt := clipText(strings.TrimSpace(args.Prompt), 300)
	if prompt == "" {
		prompt = i18n.T(p.lang, "no_prompt")
	}
	params, err := p.paramsFrom(args)
	if err != nil {
		return i18n.T(p.lang, "describing_plain", i18n.Args{"prompt": prompt})
	}
	return i18n.T(p.lang, "describing", i18n.Args{
		"duration": params.Duration, "model": params.Model, "resolution": params.Resolution, "ratio": params.Ratio, "prompt": prompt,
	})
}

// keep stores a task read from the service.
func (p *Plugin) keep(task *ark.Task, params ark.Params) {
	if task == nil {
		return
	}
	now := time.Now().UTC()
	if !p.hist.update(task.ID, func(r *Record) {
		r.State = task.State
		r.VideoURL = task.VideoURL
		r.Error = failureText(p.lang, &ark.TaskFailedError{TaskID: task.ID, Code: task.ErrorCode, Message: task.ErrorMessage})
		if task.State != ark.StateFailed {
			r.Error = ""
		}
	}) {
		p.hist.add(Record{
			ID: task.ID, Model: firstNonEmpty(task.Model, params.Model), Prompt: clipText(params.Prompt, 500),
			Resolution: params.Resolution, Ratio: params.Ratio, Duration: params.Duration, Seed: params.Seed,
			GenerateAudio: params.GenerateAudio, State: task.State, VideoURL: task.VideoURL,
			Error: func() string {
				if task.State == ark.StateFailed {
					return failureText(p.lang, &ark.TaskFailedError{TaskID: task.ID, Code: task.ErrorCode, Message: task.ErrorMessage})
				}
				return ""
			}(),
			CreatedAt: now, UpdatedAt: now,
		})
	}
}

// touch updates a task the history already keeps (a task started elsewhere is not added to it).
func (p *Plugin) touch(task *ark.Task) {
	if task == nil {
		return
	}
	p.hist.update(task.ID, func(r *Record) {
		r.State = task.State
		r.VideoURL = task.VideoURL
		r.Model = firstNonEmpty(task.Model, r.Model)
		r.Error = ""
		if task.State == ark.StateFailed {
			r.Error = failureText(p.lang, &ark.TaskFailedError{TaskID: task.ID, Code: task.ErrorCode, Message: task.ErrorMessage})
		}
	})
}

// stateWord is a state in the owner's language.
func (p *Plugin) stateWord(s ark.State) string { return i18n.T(p.lang, stateKey(s)) }

// stateKey is a state's catalogue key; an unknown state reads as unknown (the client already refuses those).
func stateKey(s ark.State) string {
	switch s {
	case ark.StateQueued, ark.StateRunning, ark.StateSucceeded, ark.StateFailed:
		return "state_" + string(s)
	}
	return "state_unknown"
}

// failureText is why a task failed: the service's own words (already redacted) or a neutral sentence.
func failureText(l i18n.Lang, e *ark.TaskFailedError) string {
	if e == nil || strings.TrimSpace(e.Message) == "" {
		return i18n.T(l, "state_failed")
	}
	return clipText(e.Message, 400)
}

// toolError is a failed service call as a coded error for the model.
func (p *Plugin) toolError(err error) error {
	if v, ok := ark.AsValidation(err); ok {
		return coded("invalid_params", i18n.T(p.lang, "invalid_params", i18n.Args{"why": p.why(v)}))
	}
	var e *ark.Error
	switch {
	case errors.As(err, &e):
		switch e.Kind {
		case ark.KindAuth:
			return coded("key_rejected", i18n.T(p.lang, "key_rejected"))
		case ark.KindRateLimited:
			return coded("rate_limited", i18n.T(p.lang, "rate_limited"))
		case ark.KindServer:
			return coded("service_unavailable", i18n.T(p.lang, "service_error"))
		case ark.KindNetwork:
			return coded("service_unavailable", i18n.T(p.lang, "network_error", i18n.Args{"host": hostOf(p.base)}))
		case ark.KindTimeout:
			return coded("timeout", i18n.T(p.lang, "timeout_error"))
		case ark.KindMalformed:
			return coded("bad_response", i18n.T(p.lang, "bad_response"))
		default:
			return coded("request_refused", i18n.T(p.lang, "request_error", i18n.Args{"why": e.Message}))
		}
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return coded("timeout", i18n.T(p.lang, "timeout_error"))
	default:
		return coded("failed", i18n.T(p.lang, "create_failed", i18n.Args{"why": err.Error()}))
	}
}

// firstNonEmpty is a, or b when a is empty.
func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// clipText cuts s to at most n characters.
func clipText(s string, n int) string {
	runes := []rune(strings.TrimSpace(s))
	if len(runes) <= n {
		return string(runes)
	}
	return string(runes[:n]) + "…"
}
