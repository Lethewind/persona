package bgjob

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/bgjob/model/modeladapt"
	w "github.com/nwverse/persona/server/internal/bgjobwire"
	"github.com/nwverse/persona/server/internal/deeplink"
	"github.com/nwverse/persona/server/internal/prompts"
)

// DigestEntry rechecks a durable wake against the current episode. A read
// failure leaves the wake queued. Recovery or an acknowledgement retires it.
func DigestEntry(ctx context.Context, h Host, wake w.Wake, kind, to, web string) (prompts.SuperviseEntry, bool, bool) {
	var empty prompts.SuperviseEntry
	st := h.JobStore()
	if st == nil {
		return empty, false, true
	}
	j, err := st.SupervisedJob(ctx, wake.JobID)
	if err != nil {
		return empty, false, !errors.Is(err, pgx.ErrNoRows)
	}
	if !j.Enabled || j.Shadow || j.SupervisorID != wake.Supervisor || j.IncidentSeq != wake.IncidentSeq ||
		(j.AlertState != wake.AlertState &&
			!(stallChain(j.AlertState) && stallChain(wake.AlertState))) {
		return empty, false, false
	}
	if muted(ctx, st) {
		return empty, false, true
	}
	j.UpdatedAt = time.Now()
	main, parent, private, _ := h.JobRoute(ctx, string(j.SupervisorID))
	plan := modeladapt.Plan(j, main, parent, private)
	if kind == Completed {
		if j.ObservedState != w.StateCompleted {
			return empty, false, false
		}
	} else if plan.Handled {
		return empty, false, false
	}
	if kind == Escalated {
		if to == "" || plan.Target != to {
			return empty, false, false
		}
		if plan.Hidden {
			return prompts.SuperviseEntry{Kind: kind, Title: "Private background job", Detail: fmt.Sprintf("job_id=%s. Contact the supervisor privately.", j.ID)}, true, false
		}
	} else if to != string(j.SupervisorID) {
		return empty, false, false
	}
	latestReason := j.LatestReasonCode
	if latestReason == "" {
		latestReason = j.ReasonCode
	}
	detail := fmt.Sprintf("job_id=%s incident_seq=%d supervisor=%s state=%s episode_reason=%s latest_reason=%s %s %s", j.ID, j.IncidentSeq, j.SupervisorID, j.AlertState, j.ReasonCode, latestReason, j.Summary, j.ActionHint)
	source := j.ProbeSpec.JobKey
	if source == "" {
		source = j.ProbeSpec.Source
	}
	if source == "" {
		source = j.ProbeTarget
	}
	if source != "" {
		detail += fmt.Sprintf(" source=%s", source)
	}
	if wording, since := incidentDuration(j); since != nil {
		detail += fmt.Sprintf(" %s %d minutes", wording, max(0, int(time.Since(*since).Minutes())))
	}
	switch {
	case j.AlertState == "failed" || j.ObservedState == w.StateFailed:
		detail += " outcome=failed"
	case j.AlertState == "stalled":
		detail += " outcome=stalled"
	}
	if web != "" {
		if j.ProbeKind != "builtin" && j.ProbeTarget != "" {
			detail += " source_link=" + deeplink.Web(web, deeplink.ExtensionSettings(j.ProbeTarget))
		}
		if j.TodoID != "" {
			detail += " task_link=" + deeplink.Web(web, deeplink.Todo(string(j.TodoID)))
		}
	}
	if kind == Escalated {
		detail += fmt.Sprintf(" Open for %d minutes. Supervisor notifications queued: %d.", int(time.Since(*j.IncidentOpenedAt).Minutes()), j.NotifyCount)
	}
	title := j.Title
	if title == "" {
		title = source
	}
	return prompts.SuperviseEntry{Kind: kind, Title: title, Detail: detail, Link: h.JobLink(ctx, web, string(j.SupervisorID))}, true, false
}

func stallChain(state string) bool {
	return state == "stalled" || state == "resting_overdue"
}

// incidentDuration names the interval that the timestamp actually proves.
// Only paused/unavailable observations may say "stopped"; waiting, stalled,
// failed and probe states use their own wording. The raw timestamps stay in
// the structured job model and do not affect notification cadence.
func incidentDuration(j w.Job) (string, *time.Time) {
	wording := "incident open for"
	switch {
	case j.AlertState == string(w.StateWaitingConfirmation) || j.ObservedState == w.StateWaitingConfirmation:
		wording = "waiting for confirmation for"
	case j.AlertState == "failed" || j.ObservedState == w.StateFailed:
		wording = "failed for"
	case j.ObservedState == w.StatePaused || j.ObservedState == w.StateUnavailable:
		wording = "stopped for"
	case j.AlertState == "stalled":
		wording = "stalled for"
	case j.AlertState == "probe_error":
		wording = "failing for"
	case j.AlertState == "resting_overdue":
		wording = "overdue for"
	}
	since := j.IncidentOpenedAt
	if (wording == "stopped for" || wording == "failed for") && j.StoppedAt != nil {
		since = j.StoppedAt
	}
	return wording, since
}
