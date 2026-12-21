package permconfirm

import (
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// QuotaPreviewNotes renders optional quota routing notes for non-errored tasks without a dispatch yet.
func QuotaPreviewNotes(lang i18n.Lang, count int, item func(i int) (title, route, errStr string, hasDispatch bool)) string {
	var out strings.Builder
	for i := range count {
		title, route, errStr, hasDispatch := item(i)
		if route != "" && errStr == "" && !hasDispatch {
			out.WriteString("\n" + title + ": " + i18n.T(lang, "assistant-tasks.quota_preview", i18n.Args{"route": route}))
		}
	}
	return out.String()
}

// CheckPlanSupervisor validates an optional delegated supervisor assignment.
func CheckPlanSupervisor(self, lead string, supervises bool, isMain func(string) bool, validate func(string) error) (string, error) {
	lead = strings.TrimSpace(lead)
	switch {
	case lead == "" || lead == self:
		return "", nil
	case !supervises:
		return "", errSupervisorOnly
	case isMain(lead):
		return lead, nil
	}
	if err := validate(lead); err != nil {
		return "", err
	}
	return lead, nil
}

// errSupervisorOnly is a task_plan tool error for the calling model, not text the owner reads.
var errSupervisorOnly = errors.New("supervisor: only the main conversation or a supervisor may delegate")
