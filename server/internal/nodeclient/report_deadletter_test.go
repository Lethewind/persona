package nodeclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDeadLetterRefusalTextIsActionable(t *testing.T) {
	original := "criteria[2].artifacts[0] (pr): artifacts: pull-request URL required"
	got := deadLetterRefusalText(original, Request{})
	for _, want := range []string{
		"NOT received",
		"dead-letter",
		"report_to_supervisor",
		"resubmit",
		original,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("guidance missing %q:\n%s", want, got)
		}
	}
}

func TestClassifyDeadLetterRefusal(t *testing.T) {
	cases := map[string]string{
		"delivery_pr needs a bound delivery link":                              deadLetterClassDeliveryPR,
		"runtime delivery association: delivery_pr is recorded as a reference": deadLetterClassDeliveryPR,
		"criteria[1].artifacts[0] (pr): artifacts: pull-request URL required":  deadLetterClassCriterionPR,
		"artifacts: head_oid required when no PR head has been observed":       deadLetterClassCriterionPR,
		"kind must be progress, question, blocked or done":                     deadLetterClassOther,
		// Non-PR artifact kinds must not receive PR-specific guidance (review P2).
		"criteria[1].artifacts[0] (file): absolute file path required":         deadLetterClassOther,
		"criteria[2].artifacts[1] (image): absolute file path required":        deadLetterClassOther,
		"criteria[0].artifacts[0] (url): URL required":                         deadLetterClassOther,
		"criteria[3].artifacts[0] (deploy): checked deployment build required": deadLetterClassOther,
	}
	for reason, want := range cases {
		if got := classifyDeadLetterRefusal(reason); got != want {
			t.Fatalf("classify(%q) = %q, want %q", reason, got, want)
		}
	}
}

func TestDeadLetterNotifyStatus(t *testing.T) {
	cases := []struct {
		rep  NotifyReply
		err  error
		want string
	}{
		{NotifyReply{Sent: true}, nil, deadLetterNotifySent},
		{NotifyReply{Sent: false, Reason: "muted"}, nil, deadLetterNotifySkipped},
		{NotifyReply{Queued: true}, nil, deadLetterNotifyQueued},
		{NotifyReply{Error: "hub down"}, errors.New("hub down"), deadLetterNotifyFailed},
		{NotifyReply{}, errors.New("no node"), deadLetterNotifyFailed},
	}
	for _, c := range cases {
		got, _ := deadLetterNotifyStatus(c.rep, c.err)
		if got != c.want {
			t.Fatalf("status(%+v,%v) = %q, want %q", c.rep, c.err, got, c.want)
		}
	}
}

// TestDeadLetterPermanentRefusalIsVisible is the F3 regression: a permanently
// refused worker report must (1) tell the worker plainly it never reached the
// supervisor with a correction path, (2) raise exactly one hub notification,
// and (3) leave a privacy-minimal ledger entry. Replay must not alert again.
func TestDeadLetterPermanentRefusalIsVisible(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())

	var alerts []deadLetterAlert
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(a deadLetterAlert) (string, error) {
		alerts = append(alerts, a)
		return deadLetterNotifySent, nil
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	reason := "criteria[2].artifacts[0] (pr): artifacts: pull-request URL required"
	refusal, _ := json.Marshal(proto.TextResult(reason, true))
	req := Request{
		Name:          "report_to_supervisor",
		CodexThreadID: "thread",
		Pane:          "pane-1",
		Args:          json.RawMessage(`{"kind":"done","text":"SECRET-REPORT-BODY-XYZ","report_todo_id":"todo_123"}`),
	}
	line, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) {
		return refusal, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ToolResult
	if json.Unmarshal(line, &res) != nil || !res.IsError || len(res.Content) == 0 {
		t.Fatalf("expected permanent error result, got %s", line)
	}
	text := res.Content[0].Text
	for _, want := range []string{"NOT received by your supervisor", "dead-letter queue", "report_to_supervisor", reason} {
		if !strings.Contains(text, want) {
			t.Fatalf("worker result missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "SECRET-REPORT-BODY-XYZ") {
		t.Fatal("worker result must not fabricate the report body")
	}

	entries, err := os.ReadDir(filepath.Join(ReportQueuePath(), "dead-letter"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("dead-letter entries = %v, err = %v", entries, err)
	}
	if len(alerts) != 1 {
		t.Fatalf("alerts = %d, want 1", len(alerts))
	}
	alert := alerts[0]
	if alert.Class != deadLetterClassCriterionPR || alert.Pane != "pane-1" {
		t.Fatalf("unexpected alert: %+v", alert)
	}
	if alert.PushLevel != assistantwire.LevelP1 || !alert.Error || alert.Silent {
		t.Fatalf("PR-artifact refusal must remain urgent P1: %+v", alert)
	}
	if alert.Template == nil || alert.Template.Class != deadLetterClassCriterionPR || alert.Template.TodoID != "todo_123" || alert.Template.ReportID == "" {
		t.Fatalf("unexpected alert template: %+v", alert.Template)
	}
	for _, leak := range []string{"SECRET-REPORT-BODY-XYZ", reason} {
		if strings.Contains(alert.Body, leak) || strings.Contains(alert.Title, leak) {
			t.Fatalf("alert leaks detail %q: %+v", leak, alert)
		}
	}

	ledgerRaw, err := os.ReadFile(deadLetterLedgerPath())
	if err != nil {
		t.Fatalf("ledger missing: %v", err)
	}
	var ev deadLetterEvent
	if err := json.Unmarshal(bytes.TrimSpace(ledgerRaw), &ev); err != nil {
		t.Fatalf("ledger entry not JSON: %v", err)
	}
	if ev.Class != deadLetterClassCriterionPR || ev.TodoID != "todo_123" || ev.Notify != "sent" || ev.PushLevel != assistantwire.LevelP1 {
		t.Fatalf("unexpected ledger event: %+v", ev)
	}

	// The ledger is an index: a URL inside the rejection must be redacted so a
	// private code host never lands in the diagnostic log.
	redacted := clipDeadLetterReason("rejected https://code.example.test/team/repo/mr/9 and more")
	if strings.Contains(redacted, "code.example.test") || !strings.Contains(redacted, "<url>") {
		t.Fatalf("ledger reason not URL-redacted: %q", redacted)
	}

	// The record is already out of the pending directory: replay must not move
	// or alert it a second time.
	if err := ReplayReports(t.Context(), func(context.Context, any) ([]byte, error) {
		t.Fatal("replay must not deliver a dead-lettered report")
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 {
		t.Fatalf("replay raised %d alerts, want exactly 1", len(alerts))
	}
}

// TestDeadLetterAlertFailureDoesNotChangeResult keeps the worker result intact
// when the hub notification cannot be sent.
func TestDeadLetterAlertLocalizedByTerminalLanguage(t *testing.T) {
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		t.Run(lang, func(t *testing.T) {
			t.Setenv("PERSONA_LANG", lang)
			m := deadLetterReportMeta{ReportID: "r1", TodoID: "todo_1", Kind: "done"}
			a := buildDeadLetterAlert(Request{Pane: "p"}, m, deadLetterClassDeliveryPR, "r1")
			if a.Title == "" || strings.Contains(a.Title, "node-report-deadletter") {
				t.Fatalf("title not localized (%s): %q", lang, a.Title)
			}
			if !strings.Contains(a.Body, "todo_1") || !strings.Contains(a.Body, "r1") {
				t.Fatalf("body missing IDs: %q", a.Body)
			}
			switch lang {
			case "zh-Hans":
				if !strings.Contains(a.Title, "主管") {
					t.Fatalf("zh title not translated: %q", a.Title)
				}
			case "ja":
				if !strings.Contains(a.Title, "監督者") {
					t.Fatalf("ja title not translated: %q", a.Title)
				}
			}
		})
	}
}

// TestDeadLetterSkippedAlertIsLedgeredNotSent covers review P2: a hub reply
// with Sent=false (muted/held/no device) must be recorded as skipped.
func TestDeadLetterSkippedAlertIsLedgeredNotSent(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(deadLetterAlert) (string, error) { return deadLetterNotifySkipped, nil }
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	refusal, _ := json.Marshal(proto.TextResult("kind must be progress", true))
	req := Request{Name: "report_to_supervisor", CodexThreadID: "thread",
		Args: json.RawMessage(`{"kind":"progress","text":"x"}`)}
	if _, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return refusal, nil }); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(deadLetterLedgerPath())
	if err != nil {
		t.Fatal(err)
	}
	var ev deadLetterEvent
	if err := json.Unmarshal(bytes.TrimSpace(raw), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Notify != deadLetterNotifySkipped {
		t.Fatalf("Notify = %q, want %q", ev.Notify, deadLetterNotifySkipped)
	}
}

func TestDeadLetterAlertFailureDoesNotChangeResult(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(deadLetterAlert) (string, error) {
		return deadLetterNotifyFailed, errors.New("node gone")
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	refusal, _ := json.Marshal(proto.TextResult("delivery_pr needs a bound delivery link", true))
	req := Request{Name: "report_to_supervisor", CodexThreadID: "thread",
		Args: json.RawMessage(`{"kind":"progress","text":"x","delivery_pr":"https://example.invalid/mr/1"}`)}
	line, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return refusal, nil })
	if err != nil {
		t.Fatal(err)
	}
	var res proto.ToolResult
	if json.Unmarshal(line, &res) != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "NOT received") {
		t.Fatalf("result lost actionable refusal after alert failure: %s", line)
	}
	if _, err := os.Stat(filepath.Join(ReportQueuePath(), "dead-letter")); err != nil {
		t.Fatalf("dead-letter move must still happen: %v", err)
	}
}

func TestDeadLetterArgumentNoiseSuppressionAndEscalation(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	var alerts []deadLetterAlert
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(a deadLetterAlert) (string, error) {
		alerts = append(alerts, a)
		return deadLetterNotifySent, nil
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	refusal, _ := json.Marshal(proto.TextResult("report_to_supervisor findings require a task started with multi_issue_report: true", true))
	reject := func(context.Context, any) ([]byte, error) { return refusal, nil }

	call := func(pane, todoID string) {
		t.Helper()
		args := map[string]any{"kind": "done", "text": "body"}
		if todoID != "" {
			args["report_todo_id"] = todoID
		}
		raw, _ := json.Marshal(args)
		req := Request{Name: "report_to_supervisor", Pane: pane, CodexThreadID: pane + "-thread", Args: raw}
		line, err := DurableReportCall(t.Context(), req, reject)
		if err != nil {
			t.Fatal(err)
		}
		var res proto.ToolResult
		if json.Unmarshal(line, &res) != nil || !res.IsError || !strings.Contains(res.Content[0].Text, "NOT received") {
			t.Fatalf("expected actionable refusal for %s/%s: %s", pane, todoID, line)
		}
	}

	// Independent workers in a fan-out batch each hit a first argument error: all stay quiet P2.
	call("pane-1", "todo_a")
	call("pane-2", "todo_b")
	// Second permanent refusal for todo_a within the escalation window escalates to P1.
	call("pane-1", "todo_a")
	// Without report_todo_id (direct CLI call), escalation keys on the opaque worker binding.
	call("pane-cli-1", "")
	call("pane-cli-2", "")
	call("pane-cli-1", "")

	if len(alerts) != 6 {
		t.Fatalf("alerts = %d, want 6", len(alerts))
	}
	want := []struct {
		level  string
		errLvl bool
		silent bool
	}{
		{assistantwire.LevelP2, false, true}, // first todo_a
		{assistantwire.LevelP2, false, true}, // first todo_b
		{assistantwire.LevelP1, true, false}, // repeat todo_a
		{assistantwire.LevelP2, false, true}, // first pane-cli-1
		{assistantwire.LevelP2, false, true}, // first pane-cli-2
		{assistantwire.LevelP1, true, false}, // repeat pane-cli-1
	}
	for i, w := range want {
		a := alerts[i]
		if a.PushLevel != w.level || a.Error != w.errLvl || a.Silent != w.silent {
			t.Fatalf("alert[%d] = (level=%s error=%v silent=%v), want %+v", i, a.PushLevel, a.Error, a.Silent, w)
		}
		if a.Template == nil || a.Template.Class != nodeproto.DeadLetterClassOther {
			t.Fatalf("alert[%d] missing structured template: %+v", i, a.Template)
		}
	}

	// Verify ledger recorded push_level honestly on every entry.
	raw, err := os.ReadFile(deadLetterLedgerPath())
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 6 {
		t.Fatalf("ledger lines = %d, want 6", len(lines))
	}
	for i, line := range lines {
		var ev deadLetterEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("ledger[%d] invalid JSON: %v", i, err)
		}
		if ev.PushLevel != want[i].level {
			t.Fatalf("ledger[%d].PushLevel = %q, want %q", i, ev.PushLevel, want[i].level)
		}
	}
}

func TestDeadLetterEscalationWindowAndReplayUrgency(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	var alerts []deadLetterAlert
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(a deadLetterAlert) (string, error) {
		alerts = append(alerts, a)
		return deadLetterNotifySent, nil
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	// Seed an expired ledger entry for todo_old (>15m ago): next live refusal stays P2.
	if err := os.MkdirAll(ReportQueuePath(), 0700); err != nil {
		t.Fatal(err)
	}
	appendDeadLetterLedger(deadLetterEvent{
		At:     time.Now().UTC().Add(-deadLetterEscalationWindow - time.Minute),
		TodoID: "todo_old",
		Class:  deadLetterClassOther,
		Notify: deadLetterNotifySent,
	})
	refusal, _ := json.Marshal(proto.TextResult("invalid report argument", true))
	req := Request{Name: "report_to_supervisor", CodexThreadID: "thread-old",
		Args: json.RawMessage(`{"kind":"done","text":"x","report_todo_id":"todo_old"}`)}
	if _, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return refusal, nil }); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].PushLevel != assistantwire.LevelP2 || alerts[0].Error || !alerts[0].Silent {
		t.Fatalf("expired prior refusal must not escalate: %+v", alerts)
	}

	// Background replay of a queued argument-validation refusal cannot self-recover: always P1.
	queuedReq := Request{Kind: "cli.call", Name: "report_to_supervisor", CodexThreadID: "thread-replay",
		Args: json.RawMessage(`{"kind":"done","text":"x","report_todo_id":"todo_replay"}`)}
	if _, err := DurableReportCall(t.Context(), queuedReq, func(context.Context, any) ([]byte, error) { return nil, ErrNoNode }); err != nil {
		t.Fatal(err)
	}
	if err := ReplayReports(t.Context(), func(context.Context, any) ([]byte, error) { return refusal, nil }); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 2 || alerts[1].PushLevel != assistantwire.LevelP1 || !alerts[1].Error || alerts[1].Silent {
		t.Fatalf("replay refusal must alert at P1: %+v", alerts)
	}
}

func TestDeadLetterDeliveryPRAlwaysAlertsP1(t *testing.T) {
	t.Setenv("PERSONA_HOME", t.TempDir())
	var alerts []deadLetterAlert
	oldAlert := deadLetterAlertFunc
	deadLetterAlertFunc = func(a deadLetterAlert) (string, error) {
		alerts = append(alerts, a)
		return deadLetterNotifySent, nil
	}
	t.Cleanup(func() { deadLetterAlertFunc = oldAlert })

	refusal, _ := json.Marshal(proto.TextResult("delivery_pr needs a bound delivery link", true))
	req := Request{Name: "report_to_supervisor", CodexThreadID: "thread-pr",
		Args: json.RawMessage(`{"kind":"done","text":"x","report_todo_id":"todo_pr"}`)}
	if _, err := DurableReportCall(t.Context(), req, func(context.Context, any) ([]byte, error) { return refusal, nil }); err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 1 || alerts[0].PushLevel != assistantwire.LevelP1 || !alerts[0].Error || alerts[0].Silent {
		t.Fatalf("delivery_pr refusal must alert at P1: %+v", alerts)
	}
}

func TestDeadLetterNotifyTemplateValid(t *testing.T) {
	var nilDL *nodeproto.DeadLetterNotify
	if nilDL.Valid() {
		t.Fatal("nil DeadLetterNotify must be invalid")
	}
	valid := []nodeproto.DeadLetterNotify{
		{Class: nodeproto.DeadLetterClassDeliveryPR},
		{Class: nodeproto.DeadLetterClassCriterionPR, TodoID: "todo_123", ReportID: "rep_456"},
		{Class: nodeproto.DeadLetterClassOther, TodoID: nodeproto.DeadLetterTodoID(strings.Repeat("a", 128))},
	}
	for _, tc := range valid {
		if !tc.Valid() {
			t.Fatalf("expected valid: %+v", tc)
		}
	}
	invalid := []nodeproto.DeadLetterNotify{
		{Class: ""},
		{Class: "unknown"},
		{Class: nodeproto.DeadLetterClassOther, TodoID: " todo_1"},
		{Class: nodeproto.DeadLetterClassOther, ReportID: "rep\n1"},
		{Class: nodeproto.DeadLetterClassOther, TodoID: "a\x00b"},
		{Class: nodeproto.DeadLetterClassOther, ReportID: nodeproto.DeadLetterReportID(strings.Repeat("x", 129))},
	}
	for _, tc := range invalid {
		if tc.Valid() {
			t.Fatalf("expected invalid: %+v", tc)
		}
	}
}
