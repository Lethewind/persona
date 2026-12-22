//go:build !hub_shard || hub_push

package hub

import "testing"

// parseGradingTestConfig parses and validates a push-grading config for the hub-root integration
// tests. The pure parse/merge/serialization cases live in hub/pushburst/grading_config_test.go.
func parseGradingTestConfig(t *testing.T, raw string, extension bool) pushGradingConfig {
	t.Helper()
	cfg, err := parsePushGradingConfig([]byte(raw))
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if err := cfg.Validate(extension); err != nil {
		t.Fatalf("validate config: %v", err)
	}
	return cfg
}
