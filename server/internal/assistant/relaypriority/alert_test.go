package relaypriority

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestRelayAndA2AAlertDue(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	th := 5 * time.Minute

	if RelayAlertDue("conversation_send", "a", "b", false, false, false, t0, t0.Add(th), 0) {
		t.Fatal("zero threshold must never trigger alert")
	}
	if RelayAlertDue("supervise", "a", "b", false, false, false, t0, t0.Add(th), th) {
		t.Fatal("non-conversation_send must not trigger relay queue alert")
	}
	if RelayAlertDue("conversation_send", "a", "b", true, false, false, t0, t0.Add(th), th) {
		t.Fatal("wake:false (noWake) must not trigger alert")
	}
	if RelayAlertDue("conversation_send", "a", "b", false, true, false, t0, t0.Add(th), th) {
		t.Fatal("withdrawn message must not trigger alert")
	}
	if RelayAlertDue("conversation_send", "a", "b", false, false, true, t0, t0.Add(th), th) {
		t.Fatal("already alerted message must not trigger a second time")
	}
	if RelayAlertDue("conversation_send", "a", "a", false, false, false, t0, t0.Add(th), th) {
		t.Fatal("self-send must not trigger alert")
	}
	if RelayAlertDue("conversation_send", "a", "b", false, false, false, t0, t0.Add(th-time.Second), th) {
		t.Fatal("must not fire before threshold")
	}
	if !RelayAlertDue("conversation_send", "a", "b", false, false, false, t0, t0.Add(th), th) {
		t.Fatal("expected alert at exact threshold")
	}

	if A2AAlertDue(false, "src", false, t0, t0.Add(th), th) {
		t.Fatal("wake=false A2A must not alert")
	}
	if A2AAlertDue(true, "", false, t0, t0.Add(th), th) {
		t.Fatal("empty sourceSession A2A must not alert")
	}
	if A2AAlertDue(true, "src", true, t0, t0.Add(th), th) {
		t.Fatal("already alerted A2A must not alert again")
	}
	if A2AAlertDue(true, "src", false, t0, t0.Add(th-time.Millisecond), th) {
		t.Fatal("A2A must not alert before threshold")
	}
	if !A2AAlertDue(true, "src", false, t0, t0.Add(th), th) {
		t.Fatal("expected A2A alert at exact threshold")
	}
}

func TestLocalizedWaitAndAlerts(t *testing.T) {
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	for _, lang := range langs {
		for _, d := range []time.Duration{45 * time.Second, 7 * time.Minute, 2 * time.Hour, 95 * time.Minute} {
			got := FormatWait(d, lang)
			if strings.TrimSpace(got) == "" || strings.Contains(got, "assistant-conversations.") {
				t.Fatalf("FormatWait(%v, %s) returned unresolved/empty string: %q", d, lang, got)
			}
		}
		reasons := []string{
			DescribeRelayWait(lang, false, false, false, false, true, 1, 1),
			DescribeRelayWait(lang, false, false, false, true, false, 1, 1),
			DescribeRelayWait(lang, false, false, true, false, false, 1, 1),
			DescribeRelayWait(lang, true, false, false, false, false, 2, 4),
			DescribeRelayWait(lang, true, false, false, false, false, 1, 1),
			DescribeRelayWait(lang, false, false, false, false, false, 3, 5),
			DescribeRelayWait(lang, false, false, false, false, false, 1, 1),
		}
		for idx, r := range reasons {
			if strings.TrimSpace(r) == "" || strings.Contains(r, "assistant-conversations.") {
				t.Fatalf("DescribeRelayWait[%d](%s) unresolved: %q", idx, lang, r)
			}
		}
		for _, behind := range []bool{false, true} {
			msg := FormatA2AQueueAlert(lang, "task-123", "box/worker", 12*time.Minute, "", behind)
			if !strings.Contains(msg, "task-123") || !strings.Contains(msg, "box/worker") || strings.Contains(msg, "assistant-conversations.") {
				t.Fatalf("FormatA2AQueueAlert(%s, behind=%v) = %q", lang, behind, msg)
			}
		}
	}
}
