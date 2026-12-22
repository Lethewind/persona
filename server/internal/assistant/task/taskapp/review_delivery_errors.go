package taskapp

import (
	"errors"
	"fmt"
	"strings"
)

// CollectDeliveryPRs deduplicates candidate PR URLs in order using keyFn (empty keys fall back to the trimmed URL).
func CollectDeliveryPRs(candidates []string, keyFn func(string) string) []string {
	prs := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, u := range candidates {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		key := u
		if keyFn != nil {
			if k := keyFn(u); k != "" {
				key = k
			}
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		prs = append(prs, u)
	}
	return prs
}

// EarlierPRReferenceError refuses legacy non-PR cleanup when older unowned PR references remain on the task.
func EarlierPRReferenceError(taskID string) error {
	return fmt.Errorf("task %s: earlier PR references have no delivery ownership evidence; "+
		"report this task's explicit delivery artifact or completed non-PR closeout before accepting", taskID)
}

// NotMergedError refuses acceptance under delivery_gate=merged while pr is not merged yet.
func NotMergedError(taskID, pr string) error {
	return fmt.Errorf("task %s is not accepted: %s is not merged yet, and this task's delivery gate "+
		"keeps PR/Issue tasks open until the PR is merged and linked issues are closed. Keep it open: park it with "+
		"waiting_on external_event (evidence.kind=external_event, url=%s, pr_event=terminal) or waiting_on someone_else "+
		"(evidence.kind=merge_review) until merge, send what is missing to its agent (rework / agent_send), or cancel it "+
		"if the work is dropped. If nothing could be delivered at all, accept it with outcome cannot", taskID, pr, pr)
}

// SupersededClosedPRGuidance tells a supervisor how to unblock acceptance when
// the failing PR is a closed, unmerged redundant follow-up while the same task
// already has a merged delivery PR. The link tool re-checks these facts live
// before allowing the demotion, so the hint never bypasses the safety rule.
func SupersededClosedPRGuidance(taskID, pr string) string {
	return fmt.Sprintf("task %s: %s is closed without merging and this task already has a merged delivery PR; if it is a superseded duplicate or follow-up, demote that one link with todo_repository_links_add (role \"reference\", urls [%s]; the tool verifies the closed state and merged sibling live) and retry task_review", taskID, pr, pr)
}

// IssueOpenError refuses acceptance while a linked issue is still open.
func IssueOpenError(taskID, issueURL, state string) error {
	st := strings.TrimSpace(state)
	if st == "" {
		st = "open"
	}
	return fmt.Errorf("task %s is not accepted: linked issue %s is still %s, and the delivery gate keeps PR/Issue "+
		"tasks open until linked issues are closed. Keep it open: park it with waiting_on external_event or someone_else "+
		"until the PR merges and closes the issue (or close the issue once verified), send what is missing to its agent "+
		"(rework / agent_send), or ask its maintainer to verify closure and retry task_review", taskID, issueURL, st)
}

// notLiveRejection is the typed form of the delivery gate's "not live" refusal,
// carrying the machine-readable deploy state for gate policy (owner
// attestation may only lift the unverified-target state).
type notLiveRejection struct {
	taskID string
	pr     string
	state  string
	cause  error
	why    string
}

func (e *notLiveRejection) Error() string {
	why := map[string]string{
		"unmerged":   "the PR is not merged",
		"out":        "the PR is merged but the running hub does not contain it yet",
		"not_in":     "the running hub's deployed commits do not name the PR",
		"unknown":    "whether the PR is merged and live could not be checked",
		"unverified": "no applicable deployment target proves it contains this delivery",
	}[e.state]
	if e.why != "" {
		why = e.why
	}
	if e.cause != nil {
		why += " (" + e.cause.Error() + ")"
	}
	return fmt.Sprintf("task %s is not accepted: %s is not live: %s. This task's delivery gate requires a live result. "+
		"Keep it open: send what is missing to its agent (rework, or agent_send to merge and "+
		"deploy), park it with waiting_on external_event until the merge or deploy, or cancel it if the work is dropped. "+
		"If nothing could be delivered at all, accept it with outcome cannot", e.taskID, e.pr, why)
}

func (e *notLiveRejection) Unwrap() error { return e.cause }

// NotLiveState reports the gate state of a not-live rejection ("unverified",
// "unmerged", ...), or "" when err is not such a rejection.
func NotLiveState(err error) string {
	var nl *notLiveRejection
	if errors.As(err, &nl) {
		return nl.state
	}
	return ""
}

// NotLiveError refuses acceptance while pr is held at a deploy state.
func NotLiveError(taskID, pr, state string, cause error) error {
	return &notLiveRejection{taskID: taskID, pr: pr, state: state, cause: cause}
}
