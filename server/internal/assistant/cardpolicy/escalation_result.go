package cardpolicy

import "encoding/json"

// EscalationResult wraps an internal custody-chain ask_escalate climb as structured background JSON (matching
// task_review's internal accepted convention) so transcript folding classifies owner-free climbs without brittle
// prose matching. Moved from the assistant root's card_route.go.
func EscalationResult(message string) (string, error) {
	body, err := json.Marshal(map[string]any{"background": true, "message": message})
	if err != nil {
		return "", err
	}
	return string(body), nil
}
