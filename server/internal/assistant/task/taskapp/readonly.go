package taskapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// IsReadonlyTask recognizes persisted read-only work and both launch permission spellings. capability=plan is the
// workspace-plus-initial-plan posture, not readonly; dispatchcap owns that distinction for every entry.
func IsReadonlyTask(readonly bool, permission, capability string) bool {
	return dispatchcap.ReadonlyIntent(readonly, permission, capability)
}

// ReadonlyPermission preserves an explicitly requested plan sandbox in Instructions only mode.
func ReadonlyPermission(promptOnly bool, callerMode *string) string {
	if promptOnly && (callerMode == nil || *callerMode != "plan") {
		return "default"
	}
	return "plan"
}

// CheckReadonlyReuse requires a named writable mode and a continuation reason before asking the owner to widen scope.
func CheckReadonlyReuse(id, continuesWhy string, askedMode *string, capability string) (bool, error) {
	why := strings.TrimSpace(continuesWhy)
	explicit := why != "" && why != "continuation" && (askedMode != nil && strings.TrimSpace(*askedMode) != "" || strings.TrimSpace(capability) != "")
	if !explicit {
		return false, i18n.Err("assistant-tasks.readonly_reuse", i18n.Args{"todo": id})
	}
	return true, nil
}

// OwnerReadonlyApproval returns the time of an effective owner decision made after the read-only dispatch.
// Product policy treats that recorded owner engagement as approval for the supervisor's explicit writable
// continuation. Scoped execution decisions are usable only through the matching scope and target check.
func OwnerReadonlyApproval(rows []db.TodoDecisionRow, readonlyAt time.Time) (time.Time, bool) {
	if readonlyAt.IsZero() {
		return time.Time{}, false
	}
	for _, row := range rows {
		if row.ExecutionMode != "" || row.SupersededBy != "" || !row.CreatedAt.UTC().After(readonlyAt) {
			continue
		}
		switch row.Source {
		case db.DecisionManual, db.DecisionCard, db.DecisionThread:
			return row.CreatedAt, true
		}
	}
	return time.Time{}, false
}

// AdvanceReadonlyFallback tracks the latest non-resume agent link timestamp when
// a task lacks an explicit readonly-start record. Resuming an already-linked session
// on an owner answer must not advance readonlyAt past an owner approval.
func AdvanceReadonlyFallback(readonlyAt time.Time, source string, linkedAt time.Time) time.Time {
	if source == "answer_resume" || !linkedAt.After(readonlyAt) {
		return readonlyAt
	}
	return linkedAt
}

// PermissionRank orders modes by the authority retained across a provider or launcher switch.
func PermissionRank(mode string, readonly bool) int {
	switch m := strings.TrimSpace(mode); m {
	case "plan":
		return 0
	case "":
		if readonly {
			return 0
		}
	case "auto", "acceptEdits":
		return 2
	case "dontAsk", "bypassPermissions":
		return 3
	}
	return 1
}

// CheckPlanBrief validates a task's brief and fills the defaults used in model-led planning.
func CheckPlanBrief(title string, goal, continuesWhy *string, continues bool, doneWhen []string, readonly, modelLed bool) (string, error) {
	if continues {
		if *continuesWhy == "" {
			if modelLed {
				*continuesWhy = "continuation"
				return "", nil
			}
			return "", errors.New("continues needs continues_why: one line on why the earlier task stopped and this one takes over")
		}
		return "", nil
	}
	if modelLed {
		if readonly {
			if *goal == "" {
				*goal = textfmt.Clip(textfmt.OneLine(title), 200)
			}
			return "", nil
		}
		if len(doneWhen) == 0 {
			return fmt.Sprintf("Task %q was planned without done_when criteria (open acceptance); verify results against the prompt before accepting.", title), nil
		}
		return "", nil
	}
	var missing []string
	if readonly {
		if *goal == "" {
			missing = append(missing, "goal (what the owner gets from it, in one sentence)")
		}
	} else if len(doneWhen) == 0 {
		missing = append(missing, "done_when (at least one result that can be checked)")
	}
	if len(missing) == 0 {
		return "", nil
	}
	kind := "a writable task"
	if readonly {
		kind = "a read-only task"
	}
	return "", fmt.Errorf("%s needs %s; nothing was planned. Add them and call task_plan again (a task that takes over from another "+
		"gives continues and continues_why instead and keeps that task's brief)", kind, strings.Join(missing, " and "))
}

// ReadonlyContinuationMode applies only to fresh dispatch. A running sandbox never changes mode.
func ReadonlyContinuationMode(stopped, independent, supervisorWithinCeiling, trusted bool) bool {
	return stopped && independent && supervisorWithinCeiling && trusted
}

type auditedStartKey struct{}

func WithAuditedStart(ctx context.Context, machine string) context.Context {
	return context.WithValue(ctx, auditedStartKey{}, machine)
}
func AuditedStartMachine(ctx context.Context) string {
	m, _ := ctx.Value(auditedStartKey{}).(string)
	return m
}
