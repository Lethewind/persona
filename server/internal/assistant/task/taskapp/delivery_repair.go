package taskapp

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Delivery association sentinels shared by the assistant root and the repair hint renderer.
var (
	// ErrDeliveryAssociation marks a delivery_pr value the runtime would not accept as the task's delivery.
	ErrDeliveryAssociation = errors.New("delivery_pr association failed")
	// ErrDeliveryUnbound marks the repairable case: the PR is neither a stored delivery link nor proven
	// from the Agent's checkout, so a direct todo_repository_links_add repair can fix it.
	ErrDeliveryUnbound = errors.New("delivery_pr is not bound as this task's delivery link")
)

// DeliveryPRRepairCommand renders the copyable tool call that binds one PR as this to-do's delivery
// link. It uses the same JSON shape as the supervisor signal detail.
func DeliveryPRRepairCommand(todoID, pr string) string {
	repair, _ := json.Marshal(map[string]any{"id": todoID, "role": "delivery", "urls": []string{pr}})
	return "todo_repository_links_add " + string(repair)
}

// DeliveryPRAgentError enriches the Agent-facing association error with the executable repair command
// and a role check. Non-association errors pass through unchanged. The original error stays in the
// chain so errors.Is and existing message matches keep working. The unbound case gets the copyable
// links_add command; malformed or reference-linked PRs get the role-aware correction without a blind
// registration.
func DeliveryPRAgentError(err error, todoID, pr string) error {
	if err == nil || !errors.Is(err, ErrDeliveryAssociation) {
		return err
	}
	hint := "Use delivery_pr only for the full URL of this task's own delivery PR."
	if errors.Is(err, ErrDeliveryUnbound) && pr != "" {
		hint += " Bind it now with: " + DeliveryPRRepairCommand(todoID, pr)
	}
	hint += " If you are an acceptance or research agent and this PR is a tested, reviewed or referenced PR rather than this task's own delivery PR, omit delivery_pr instead."
	return fmt.Errorf("%w\n%s", err, hint)
}
