//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestIdleCompactSettingsToolApprovalAndValidation(t *testing.T) {
	ctx := context.Background()
	s := newTestService(t, newFakeHub().withMachine())
	tool := settingsToolAs(ctx, s, "c1")
	for _, c := range []struct{ key, want string }{
		{"assistant.idle_auto_compact", "true"}, {"assistant.idle_auto_compact_minutes", "30"}, {"assistant.idle_auto_compact_tokens", "300000"},
		{"assistant.agent_notes_dispatch_bytes", "8192"},
	} {
		if got, _ := tool(fmt.Sprintf(`{"action":"get","key":%q}`, c.key)); got != c.want {
			t.Fatalf("%s default: got %q want %q", c.key, got, c.want)
		}
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact","value":null}`); !isErr {
		t.Fatalf("null must not disable compaction: %q", out)
	}
	for _, c := range []struct{ key, value string }{
		{"assistant.idle_auto_compact", `"yes"`}, {"assistant.idle_auto_compact_minutes", "0"}, {"assistant.idle_auto_compact_minutes", "1441"},
		{"assistant.idle_auto_compact_tokens", "9999"}, {"assistant.idle_auto_compact_tokens", "10000001"},
		{"assistant.agent_notes_dispatch_bytes", "1023"}, {"assistant.agent_notes_dispatch_bytes", "32769"},
	} {
		if out, isErr := tool(fmt.Sprintf(`{"action":"set","key":%q,"value":%s}`, c.key, c.value)); !isErr || strings.TrimSpace(out) == "" {
			t.Fatalf("invalid %s=%s: %q error=%v", c.key, c.value, out, isErr)
		}
	}
	if len(s.pendingQuestions()) != 0 {
		t.Fatal("invalid values unexpectedly created approval cards")
	}
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact","value":true}`); isErr || len(s.pendingQuestions()) != 0 || !strings.Contains(out, "unchanged") && !strings.Contains(out, "未变化") {
		t.Fatalf("same value should be a no-op: %q error=%v", out, isErr)
	}
	card := i18n.T(i18n.Default, "assistant-settings_tool.change_idle_auto_compact", i18n.Args{"before": i18n.T(i18n.Default, "assistant-settings_tool.on"), "after": i18n.T(i18n.Default, "assistant-settings_tool.off")})
	testGo(t, func() {
		q, ok := awaitCard(s)
		if !ok {
			return
		}
		allowed := true
		answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
		if cardChange(q.Summary) != card {
			t.Errorf("approval card: %q want %q", q.Summary, card)
		}
		if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
			t.Errorf("approve: %v", err)
		}
	})
	if out, isErr := tool(`{"action":"set","key":"assistant.idle_auto_compact","value":false}`); isErr || !strings.Contains(out, "saved") && !strings.Contains(out, "保存") {
		t.Fatalf("approved change: %q error=%v", out, isErr)
	}
	if got, _ := tool(`{"action":"get","key":"assistant.idle_auto_compact"}`); got != "false" {
		t.Fatalf("approved value was not persisted: %q", got)
	}
	// The card says token counts as every client does (300K, not 300000; docs/design/DESIGN_SYSTEM.md "Token counts").
	for _, c := range []struct{ key, value, want, card string }{
		{"assistant.idle_auto_compact_minutes", "45", "45", "30 → 45"}, {"assistant.idle_auto_compact_tokens", "400000", "400000", "300K → 400K"},
		{"assistant.agent_notes_dispatch_bytes", "1024", "1024", "8192 → 1024"},
		{"assistant.agent_notes_dispatch_bytes", "32768", "32768", "1024 → 32768"},
	} {
		testGo(t, func() {
			q, ok := awaitCard(s)
			if !ok {
				return
			}
			if !strings.Contains(q.Summary, c.card) {
				t.Errorf("%s card: %q, want %q in it", c.key, q.Summary, c.card)
			}
			allowed := true
			answer, _ := json.Marshal(proto.Resolution{Allow: &allowed})
			if _, err := s.Action(ctx, Action{Op: "answer", InteractionID: q.ID, Answer: answer}); err != nil {
				t.Errorf("approve %s: %v", c.key, err)
			}
		})
		out, isErr := tool(fmt.Sprintf(`{"action":"set","key":%q,"value":%s}`, c.key, c.value))
		if isErr {
			t.Fatalf("valid %s: %q", c.key, out)
		}
		if got, _ := tool(fmt.Sprintf(`{"action":"get","key":%q}`, c.key)); got != c.want {
			t.Fatalf("persisted %s: got %q want %q", c.key, got, c.want)
		}
	}
}
