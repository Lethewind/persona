package integration_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// persona_settings exposes the new key through allOwnSettings: get reads the default off, an invalid value is
// refused, and an approved set persists and is read back. This is the tool read/write binding the task requires.
func TestIdleCompactMainLeadsOnlyPersonaSettingsTool(t *testing.T) {
	hub := newBatchTestHub("en", false)
	s := newBatchService(t, hub, &platformtest.MemStore{})
	ctx := t.Context()
	const key = "assistant.idle_auto_compact_main_leads_only"
	get := func() string {
		t.Helper()
		res := callSettingsTool(ctx, s, "main-1", map[string]any{"action": "get", "key": key})
		if res.IsError {
			t.Fatalf("get: %s", toolText(res))
		}
		return strings.TrimSpace(toolText(res))
	}
	if got := get(); got != "false" {
		t.Fatalf("default tool value = %q, want false", got)
	}
	for _, value := range []string{`"yes"`, `null`} {
		res := callSettingsTool(ctx, s, "main-1", map[string]any{
			"action": "set", "key": key, "value": json.RawMessage(value),
		})
		if !res.IsError {
			t.Fatalf("invalid value %s must be refused: %q", value, toolText(res))
		}
	}

	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- callSettingsTool(ctx, s, "main-1", map[string]any{"action": "set", "key": key, "value": true})
	}()
	card := awaitBatchCard(t, hub)
	answerCard(t, ctx, s, card.ID, true)
	select {
	case res := <-done:
		if res.IsError {
			t.Fatalf("approved set: %s", toolText(res))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for persona_settings set")
	}
	if got := get(); got != "true" {
		t.Fatalf("persisted tool value = %q, want true", got)
	}
}
