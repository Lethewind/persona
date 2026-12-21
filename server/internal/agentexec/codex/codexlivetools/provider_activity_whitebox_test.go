package codexlivetools

import (
	"testing"
	"time"
)

// TestProviderRetryModelActivityClock moved from the node root
// codex_provider_retry_test.go (#33387, W10-1a2). It drives the same
// node-free Reader.Apply event stream and asserts the model-activity clock
// that supersedes stale provider-retry diagnostics; assertions are unchanged.
func TestProviderRetryModelActivityClock(t *testing.T) {
	r := Reader{}
	for _, event := range []string{
		`{"type":"event_msg","timestamp":"2026-11-23T03:30:01Z","payload":{"type":"task_started","turn_id":"abcd1234"}}`,
		`{"type":"response_item","timestamp":"2026-11-23T03:30:02Z","payload":{"type":"function_call","name":"Read","call_id":"c"}}`,
		`{"type":"response_item","timestamp":"2026-11-23T03:30:03Z","payload":{"type":"function_call_output","call_id":"c"}}`,
		`{"type":"event_msg","timestamp":"2026-11-23T03:30:04Z","payload":{"type":"token_count"}}`,
	} {
		r.Apply([]byte(event))
	}
	if got := r.LastModelActivity().UTC().Format(time.RFC3339); got != "2026-11-23T03:30:02Z" {
		t.Fatalf("local activity superseded the retry: %s", got)
	}
	r.Apply([]byte(`{"type":"event_msg","timestamp":"2026-11-23T03:30:05Z","payload":{"type":"item_completed","item":{"type":"Reasoning","id":"r"}}}`))
	if got := r.LastModelActivity().UTC().Format(time.RFC3339); got != "2026-11-23T03:30:05Z" {
		t.Fatal(got)
	}
}
