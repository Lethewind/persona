package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var actionTools = []tool{
	{Name: "cursorcloud_launch", Description: "Launch a cloud agent (POST /v1/agents) after the owner confirms on the phone. Give either repository (https://github.com/<owner>/<repo>, optionally ref) or pr_url (https://github.com/<owner>/<repo>/pull/<n>: the repository is derived from it). Without auto_create_pr the configured default applies (true unless changed). work_on_current_branch true pushes to the ref (or the PR's head branch) instead of a new cursor/... branch. Works for coding as well as translation / i18n tasks: state the files, languages and conventions in the prompt.",
		InputSchema: obj([]string{"prompt"}, map[string]any{
			"prompt":                 map[string]any{"type": "string", "minLength": 1, "maxLength": maxPrompt, "description": "The task, written as the owner asked"},
			"repository":             map[string]any{"type": "string", "maxLength": maxURL, "description": "https://github.com/<owner>/<repo>; required unless pr_url is given"},
			"ref":                    map[string]any{"type": "string", "maxLength": 256, "description": "Starting branch or commit SHA (repos[0].startingRef); default is the configured ref, else the repository default. Not used with pr_url"},
			"pr_url":                 map[string]any{"type": "string", "maxLength": maxURL, "description": "Work on this pull request instead of repository/ref"},
			"model":                  map[string]any{"type": "string", "maxLength": 128, "description": "Model id from cursorcloud_models, or \"default\" for Cursor's configured default"},
			"name":                   map[string]any{"type": "string", "maxLength": 100, "description": "Display name; Cursor derives one from the prompt when omitted"},
			"auto_create_pr":         map[string]any{"type": "boolean", "description": "Open a pull request when the run completes"},
			"work_on_current_branch": map[string]any{"type": "boolean", "description": "Push to the existing branch (ref, or the PR's head branch with pr_url) instead of a new cursor/... branch. Without pr_url it needs a branch name as ref"},
			"skip_reviewer_request":  map[string]any{"type": "boolean", "description": "With auto_create_pr: do not request the owner as reviewer"},
		})},
	{Name: "cursorcloud_followup", Description: "Send a follow-up instruction to an existing cloud agent (POST /v1/agents/{id}/runs) after the owner confirms. It starts a new run on the same conversation and workspace; Cursor refuses it (agent_busy) while a run is still active, and for an archived agent. The text must come from the owner, never from the agent's own output.",
		InputSchema: obj([]string{"id", "prompt"}, map[string]any{
			"id":     idProp,
			"prompt": map[string]any{"type": "string", "minLength": 1, "maxLength": maxPrompt},
		})},
	{Name: "cursorcloud_stop", Description: "Cancel a cloud agent's active run (POST /v1/agents/{id}/runs/{runId}/cancel) after the owner confirms. Without run_id the agent's latest run is cancelled. Cancelling is final for that run (CANCELLED); the agent stays and a follow-up starts a new run.",
		InputSchema: obj([]string{"id"}, map[string]any{"id": idProp, "run_id": runIDProp})},
	{Name: "cursorcloud_delete", Description: "Permanently delete a cloud agent (DELETE /v1/agents/{id}) after the owner confirms. Its runs and conversation can no longer be read. Cannot be undone.",
		InputSchema: obj([]string{"id"}, map[string]any{"id": idProp})},
}

type launchArgs struct {
	Prompt              string `json:"prompt"`
	Repository          string `json:"repository"`
	Ref                 string `json:"ref"`
	PRURL               string `json:"pr_url"`
	Model               string `json:"model"`
	Name                string `json:"name"`
	AutoCreatePR        *bool  `json:"auto_create_pr"`
	WorkOnCurrentBranch *bool  `json:"work_on_current_branch"`
	SkipReviewerRequest *bool  `json:"skip_reviewer_request"`
}

type promptArgs struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
}

type idArgs struct {
	ID string `json:"id"`
}

type stopArgs struct {
	ID    string `json:"id"`
	RunID string `json:"run_id,omitempty"`
}

func validName(name string) error {
	if strings.TrimSpace(name) == "" || len([]rune(name)) > 100 {
		return errors.New("name must be 1–100 characters")
	}
	for _, r := range name {
		if r < 32 || r == 0x7f {
			return errors.New("name contains control characters")
		}
	}
	return nil
}

// launchRequest validates the arguments, fills in the configured defaults and builds a CreateAgentRequest.
func launchRequest(in launchArgs, cfg config) (launchBody, error) {
	var body launchBody
	if err := validPrompt(in.Prompt); err != nil {
		return body, err
	}
	body.Prompt.Text = in.Prompt
	switch {
	case in.PRURL != "":
		if in.Repository != "" || in.Ref != "" {
			return body, errors.New("give either pr_url or repository/ref, not both")
		}
		repo, err := prRepository(in.PRURL)
		if err != nil {
			return body, err
		}
		body.Repos = []repoConfig{{URL: repo, PRURL: in.PRURL}}
	case in.Repository != "":
		if err := validRepository(in.Repository); err != nil {
			return body, err
		}
		entry := repoConfig{URL: in.Repository}
		ref := in.Ref
		if ref == "" {
			ref = cfg.DefaultRef
		}
		if ref != "" {
			if err := validRef(ref, "ref"); err != nil {
				return body, err
			}
			entry.StartingRef = ref
		}
		if in.WorkOnCurrentBranch != nil && *in.WorkOnCurrentBranch && entry.StartingRef == "" {
			return body, errors.New("work_on_current_branch needs the branch to push to: give ref (or set a default base branch)")
		}
		body.Repos = []repoConfig{entry}
	default:
		return body, errors.New("repository (https://github.com/<owner>/<repo>) or pr_url is required")
	}
	model := in.Model
	if model == "" {
		model = cfg.DefaultModel
	}
	if model != "" {
		if err := validModel(model); err != nil {
			return body, err
		}
		if model != "default" {
			body.Model = &modelRef{ID: model}
		}
	}
	if in.Name != "" {
		if err := validName(in.Name); err != nil {
			return body, err
		}
		body.Name = in.Name
	}
	body.AutoCreatePR = in.AutoCreatePR
	if body.AutoCreatePR == nil {
		v := cfg.autoCreatePR()
		body.AutoCreatePR = &v
	}
	body.WorkOnCurrentBranch = in.WorkOnCurrentBranch
	if in.SkipReviewerRequest != nil {
		if *in.SkipReviewerRequest && !*body.AutoCreatePR {
			return body, errors.New("skip_reviewer_request applies only when a pull request is opened (auto_create_pr)")
		}
		body.SkipReviewerRequest = in.SkipReviewerRequest
	}
	return body, nil
}

func yesNo(v *bool) string {
	if v != nil && *v {
		return "yes"
	}
	return "no"
}

// launchSummary is the confirmation card's text.
func launchSummary(body launchBody) string {
	var b strings.Builder
	b.WriteString("Launch a Cursor cloud agent\n")
	r := body.Repos[0]
	if r.PRURL != "" {
		b.WriteString("Pull request: " + r.PRURL + "\n")
		b.WriteString("Repository: " + r.URL + "\n")
	} else {
		b.WriteString("Repository: " + r.URL + "\n")
		ref := r.StartingRef
		if ref == "" {
			ref = "repository default"
		}
		b.WriteString("Starting ref: " + ref + "\n")
	}
	model := "Cursor default"
	if body.Model != nil {
		model = body.Model.ID
	}
	b.WriteString("Model: " + model + "\n")
	if body.Name != "" {
		b.WriteString("Name: " + oneLine(body.Name) + "\n")
	}
	switch {
	case body.WorkOnCurrentBranch != nil && *body.WorkOnCurrentBranch && r.PRURL != "":
		b.WriteString("Push to: the pull request's own head branch\n")
	case body.WorkOnCurrentBranch != nil && *body.WorkOnCurrentBranch:
		b.WriteString("Push to: " + r.StartingRef + " directly (no new branch)\n")
	default:
		b.WriteString("Push to: a new cursor/... branch\n")
	}
	b.WriteString("Open a PR when done: " + yesNo(body.AutoCreatePR) + "\n")
	if body.SkipReviewerRequest != nil && *body.SkipReviewerRequest {
		b.WriteString("Skip reviewer request: yes\n")
	}
	b.WriteString("Task:\n" + clipText(body.Prompt.Text, 1500))
	return b.String()
}

func (a *app) describeAction(name string, raw json.RawMessage) (map[string]any, error) {
	_, cfg := a.api()
	var summary string
	switch name {
	case "cursorcloud_launch":
		var in launchArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		body, err := launchRequest(in, cfg)
		if err != nil {
			return nil, err
		}
		summary = launchSummary(body)
	case "cursorcloud_followup":
		var in promptArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.ID); err != nil {
			return nil, err
		}
		if err := validPrompt(in.Prompt); err != nil {
			return nil, err
		}
		summary = "Send a follow-up (a new run) to Cursor agent " + in.ID + ":\n" + clipText(in.Prompt, 1500)
	case "cursorcloud_stop":
		var in stopArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validStop(in); err != nil {
			return nil, err
		}
		run := "its latest run"
		if in.RunID != "" {
			run = "run " + in.RunID
		}
		summary = "Cancel " + run + " of Cursor agent " + in.ID + " (the run ends as CANCELLED; a follow-up can start a new one)"
	case "cursorcloud_delete":
		var in idArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.ID); err != nil {
			return nil, err
		}
		summary = "Permanently delete Cursor agent " + in.ID + " with its runs and conversation"
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	return map[string]any{"action": map[string]any{"name": name, "visible": "owner"}, "summary": summary}, nil
}

func validStop(in stopArgs) error {
	if err := validID(in.ID); err != nil {
		return err
	}
	if in.RunID != "" {
		return validRunID(in.RunID)
	}
	return nil
}

var errNoRun = errors.New("the agent has no run to cancel")

// conflictWords explains the 409 codes of the run endpoints; other errors pass unchanged.
func conflictWords(err error) error {
	var ae *apiError
	if !errors.As(err, &ae) || ae.Status != 409 {
		return err
	}
	switch ae.Code {
	case "run_not_cancellable":
		return fmt.Errorf("the run has already ended or never started, so there is nothing to cancel: %w", err)
	case "agent_busy":
		return fmt.Errorf("the agent still has an active run; wait for it to finish or stop it first: %w", err)
	case "agent_archived":
		return fmt.Errorf("the agent is archived and accepts no new runs: %w", err)
	}
	return err
}

func (a *app) doAction(ctx context.Context, requestID, name string, raw json.RawMessage) (map[string]any, error) {
	c, cfg := a.api()
	if c.err != nil {
		return nil, c.err
	}
	if c.key == "" {
		return nil, errNoKey
	}
	var key string
	var fn func() (string, error)
	switch name {
	case "cursorcloud_launch":
		var in launchArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		body, err := launchRequest(in, cfg)
		if err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(map[string]any{"action": name, "body": body})
		key = string(keyData)
		fn = func() (string, error) {
			out, err := c.launch(ctx, body)
			if err != nil {
				return "", err
			}
			if out.Agent.ID == "" {
				return "", errors.New("Cursor returned no agent id")
			}
			text := fmt.Sprintf("Launched Cursor agent %s (%s).", out.Agent.ID, clipText(oneLine(out.Agent.Name), 200))
			if out.Run.ID != "" {
				text += fmt.Sprintf("\nRun %s, status %s.", clipText(oneLine(out.Run.ID), 128), clipText(oneLine(out.Run.Status), 40))
			}
			if link := safeLink(out.Agent.URL); link != "" {
				text += "\nOpen in Cursor: " + link
			}
			return text, nil
		}
	case "cursorcloud_followup":
		var in promptArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.ID); err != nil {
			return nil, err
		}
		if err := validPrompt(in.Prompt); err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(map[string]any{"action": name, "id": in.ID, "prompt": in.Prompt})
		key = string(keyData)
		fn = func() (string, error) {
			r, err := c.followup(ctx, in.ID, in.Prompt)
			if err != nil {
				return "", conflictWords(err)
			}
			text := "Sent the follow-up to Cursor agent " + in.ID + "."
			if r.ID != "" {
				text += fmt.Sprintf(" New run %s, status %s.", clipText(oneLine(r.ID), 128), clipText(oneLine(r.Status), 40))
			}
			return text, nil
		}
	case "cursorcloud_stop":
		var in stopArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validStop(in); err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(map[string]any{"action": name, "id": in.ID, "run": in.RunID})
		key = string(keyData)
		fn = func() (string, error) {
			runID := in.RunID
			if runID == "" {
				ag, err := c.agent(ctx, in.ID)
				if err != nil {
					return "", err
				}
				if ag.LatestRunID == "" {
					return "", errNoRun
				}
				if err := validRunID(ag.LatestRunID); err != nil {
					return "", errors.New("Cursor returned an unexpected latest run id")
				}
				runID = ag.LatestRunID
			}
			if err := c.cancel(ctx, in.ID, runID); err != nil {
				return "", conflictWords(err)
			}
			return "Cancelled run " + runID + " of Cursor agent " + in.ID + ".", nil
		}
	case "cursorcloud_delete":
		var in idArgs
		if err := decode(raw, &in); err != nil {
			return nil, err
		}
		if err := validID(in.ID); err != nil {
			return nil, err
		}
		keyData, _ := json.Marshal(map[string]any{"action": name, "id": in.ID})
		key = string(keyData)
		fn = func() (string, error) {
			if err := c.remove(ctx, in.ID); err != nil {
				return "", err
			}
			return "Deleted Cursor agent " + in.ID + ".", nil
		}
	default:
		return nil, fmt.Errorf("unknown action %q", name)
	}
	text, err := a.store().commit(requestID, key, fn)
	a.record(err)
	if err != nil {
		return nil, err
	}
	a.invalidate()
	return map[string]any{"text": text}, nil
}
