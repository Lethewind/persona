package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func workflowFixture(t *testing.T) (*extensionApp, *fakeEventSender) {
	t.Helper()
	a := newExtensionApp("On-Call")
	a.cfg = defaultExtConfig()
	a.cfg.DataDir = t.TempDir()
	a.cfg.TraceRoot = t.TempDir()
	if err := os.Chmod(a.cfg.TraceRoot, 0700); err != nil {
		t.Fatal(err)
	}
	a.cfg.TestChat = "oc_demo"
	a.cfg.TraceChats = "oc_demo"
	a.cfg.AppID = "cli_demo"
	a.cfg.OwnerUnionID = "on_owner"
	a.cfg.JoinMode = "observe"
	a.cfg.JoinProfile = "listener"
	a.cfg.JoinInviters = "on_operator"
	a.cfg.JoinChats = "oc_demo"
	var err error
	a.store, err = openOncallStore(a.cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.close)
	if err = a.store.RecordChatType("oc_demo", "group"); err != nil {
		t.Fatal(err)
	}
	sender := &fakeEventSender{}
	b := newFeishuBot(a.store, a.cfg, sender)
	a.bot = b
	b.botOpenID = "ou_bot"
	b.customLarkAPI = makeMockBotLarkAPI(nil)
	b.bridge = &fakeFeishuBridge{chatInfos: map[string]*feishuChatInfo{"oc_demo": {ChatID: "oc_demo", Name: "Support", MemberCount: 10}}, chatBots: map[string][]feishuChatBot{"oc_demo": {}}}
	return a, sender
}

func workflowRound(t *testing.T, b *feishuBot, prior *oncallCase, key string, skip bool) (*oncallCase, *oncallPersonaJob, intakeRecord) {
	t.Helper()
	c := oncallCase{Title: "Slow request"}
	if prior != nil {
		c = *prior
	}
	created, r, j, p, err := b.store.createIntakeRun(startRunParams{
		machine: b.cfg.machine(), CaseItem: c, ChatID: "oc_demo", ChatName: "Support", MessageID: "om_" + key,
		TriggerText: "Check trace_example_1000", TriggerType: silentAlertRun, RecentLines: []string{"unrelated private history"},
		callerConversationID: "owner", SkipPersonaEvent: skip, DispatchKey: key, IsFollowup: prior != nil,
	})
	if err != nil || r.ID != j.RunID {
		t.Fatalf("start round: %v", err)
	}
	return created, j, p
}

func completeRound(t *testing.T, b *feishuBot, j *oncallPersonaJob) {
	t.Helper()
	reply := fmt.Sprintf("Queue delay<ONCALL_META>{\"run_id\":%q,\"root_cause\":\"Queue delay\",\"tools\":[{\"name\":\"Read\",\"status\":\"ok\"}]}</ONCALL_META>", j.RunID)
	if _, err := b.CompletePersonaInvestigation(context.Background(), j.CaseID, completeInvestigationInput{RunID: j.RunID, ReplyMarkdown: reply}); err != nil {
		t.Fatal(err)
	}
}

func TestTraceRoundHandoff(t *testing.T) {
	a, _ := workflowFixture(t)
	b := a.bot
	for _, branch := range []string{"main", "delegate"} {
		var c *oncallCase
		for i := 0; i < 2; i++ {
			var j *oncallPersonaJob
			c, j, _ = workflowRound(t, b, c, fmt.Sprintf("%s%d", branch, i), true)
			if branch == "delegate" {
				if _, err := b.BindPersonaSession(c.ID, bindSessionInput{RunID: j.RunID, PersonaSessionID: "session"}); err != nil {
					t.Fatal(err)
				}
			}
			completeRound(t, b, j)
			completeRound(t, b, j)
		}
	}
	b.flushTraces(context.Background())
	b.flushTraces(context.Background())
	dirs, err := os.ReadDir(filepath.Join(b.cfg.TraceRoot, "cases"))
	if err != nil || len(dirs) != 4 {
		t.Fatalf("rounds %v %v", dirs, err)
	}
	cases := map[string]int{}
	for _, d := range dirs {
		dir := filepath.Join(b.cfg.TraceRoot, "cases", d.Name())
		raw, _ := os.ReadFile(filepath.Join(dir, "meta.json"))
		var m map[string]any
		if json.Unmarshal(raw, &m) != nil || m["chat_type"] != "group" || m["status"] != "completed" {
			t.Fatalf("metadata: %s", raw)
		}
		cases[m["case_id"].(string)]++
		text, _ := os.ReadFile(filepath.Join(dir, "messages.jsonl"))
		if !strings.Contains(string(text), "Queue delay") || strings.Contains(string(text), "private history") || strings.Contains(string(text), "ONCALL_META") {
			t.Fatalf("wrong messages: %s", text)
		}
	}
	if len(cases) != 2 {
		t.Fatal(cases)
	}
	for _, n := range cases {
		if n != 2 {
			t.Fatal(cases)
		}
	}
	if traceText("password=synthetic") != "[REDACTED]" {
		t.Fatal("credential exposed")
	}
}

func TestTraceScopeRetryAndExpiry(t *testing.T) {
	a, _ := workflowFixture(t)
	b := a.bot
	root := b.cfg.TraceRoot
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	c, j, _ := workflowRound(t, b, nil, "first", true)
	completeRound(t, b, j)
	b.flushTraces(context.Background())
	if _, err := os.Stat(filepath.Join(root, "cases")); !os.IsNotExist(err) {
		t.Fatal("exported to shared location")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := b.controlRound(context.Background(), c.ID, j.RunID, "export"); err != nil {
		t.Fatal(err)
	}
	b.flushTraces(context.Background())
	if dirs, _ := os.ReadDir(filepath.Join(root, "cases")); len(dirs) != 1 {
		t.Fatal("retry failed")
	}
	future := time.Now().Add(traceTTL + time.Minute)
	b.nowFn = func() time.Time { return future }
	b.flushTraces(context.Background())
	if dirs, _ := os.ReadDir(filepath.Join(root, "cases")); len(dirs) != 0 {
		t.Fatal("expired round left behind")
	}
	b.cfg.TraceChats = ""
	_, j, _ = workflowRound(t, b, nil, "off", true)
	completeRound(t, b, j)
	b.cfg.TraceChats = "oc_demo"
	b.cfg.GroupMessagesOnly = false
	if err := b.store.RecordChatType("oc_demo", "p2p"); err != nil {
		t.Fatal(err)
	}
	_, j, _ = workflowRound(t, b, nil, "private", true)
	completeRound(t, b, j)
	var count int
	if err := b.store.db.QueryRow("SELECT count(*) FROM trace_exports").Scan(&count); err != nil || count != 1 {
		t.Fatalf("unexpected exports %d %v", count, err)
	}
}

func TestMachineWaitReassignAndCancel(t *testing.T) {
	a, sender := workflowFixture(t)
	b := a.bot
	ctx := context.Background()
	b.cfg.Machines = []string{"first"}
	for _, choice := range []string{"cancel", "retry", "move"} {
		b.cfg.Machines = []string{"first"}
		b.nodeCall = nil
		c, j, rec := workflowRound(t, b, nil, choice, false)
		if err := b.deliverIntakeJob(ctx, choice, rec, *j); err != nil {
			t.Fatal(err)
		}
		route, _ := b.store.route(j.RunID)
		if !route.waiting {
			t.Fatal("expected waiting run")
		}
		if choice == "move" {
			b.cfg.Machines = []string{"replacement"}
		}
		b.nodeCall = func(_ context.Context, m wire.HubMachineID, method string, _ any, out any) error {
			if string(m) != b.cfg.machine() || method != "reader.status" {
				t.Fatalf("wrong reader %s %s", m, method)
			}
			out.(*readerStatus).Ready = true
			return nil
		}
		if err := b.controlWaiting(ctx, c.ID, j.RunID, choice); err != nil {
			t.Fatal(err)
		}
		b.retryPendingIntake(ctx)
		job, _ := b.store.GetPersonaJobByRun(j.RunID)
		if choice == "cancel" && job.Status != "cancelled" || choice != "cancel" && job.Status != "dispatched" {
			t.Fatal(job.Status)
		}
	}
	if len(sender.events) != 2 || !strings.Contains(sender.events[1].Body, "replacement") {
		t.Fatalf("unexpected deliveries %v", sender.events)
	}
}

func TestDirectDispatchWaitSurvivesRestart(t *testing.T) {
	a, sender := workflowFixture(t)
	b := a.bot
	b.cfg.Machines = []string{"pinned"}
	ctx := context.Background()
	c, id, _, err := b.startPersonaManagedRun(ctx, startRunParams{CaseItem: oncallCase{Title: "Direct"}, ChatID: "oc_demo", ChatName: "Support", DispatchKey: "direct", MessageID: "om_case", TriggerText: "trace_example_1000", TriggerType: silentAlertRun, callerConversationID: "owner", SkipPersonaEvent: true})
	if err != nil {
		t.Fatal(err)
	}
	if b.acceptedDispatch(c, id, false, nil, nil).Status != "waiting_machine" || len(sender.events) != 0 {
		t.Fatal("direct route did not wait")
	}
	if _, err = b.CompletePersonaInvestigation(ctx, c.ID, completeInvestigationInput{RunID: id, ReplyMarkdown: "done"}); err == nil {
		t.Fatal("completed a queued run")
	}
	b.Stop()
	if err = a.store.Close(); err != nil {
		t.Fatal(err)
	}
	a.store, err = openOncallStore(b.cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	a.bot = newFeishuBot(a.store, b.cfg, sender)
	a.bot.nodeCall = func(_ context.Context, m wire.HubMachineID, _ string, _ any, out any) error {
		if m != "pinned" {
			t.Fatalf("wrong machine %s", m)
		}
		out.(*readerStatus).Ready = true
		return nil
	}
	a.bot.retryPendingIntake(ctx)
	a.bot.retryPendingIntake(ctx)
	if len(sender.events) != 1 || !strings.Contains(sender.events[0].Body, id) {
		t.Fatal("expected one wake-up with original round ID")
	}
}

func TestRemoteReaderScopes(t *testing.T) {
	a, _ := workflowFixture(t)
	b := a.bot
	b.cfg.Machines = []string{"assigned"}
	_, j, _ := workflowRound(t, b, nil, "remote", true)
	if _, err := b.BindPersonaSession(j.CaseID, bindSessionInput{RunID: j.RunID, Machine: "other", PersonaSessionID: "other"}); err == nil {
		t.Fatal("bound a different machine")
	}
	reader := filepath.Join(t.TempDir(), "reader")
	if err := os.WriteFile(reader, []byte("#!/bin/sh\necho '{\"id\":\"trace_example_1000\",\"status\":\"ok\",\"raw\":\"forbidden\"}'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := b.cfg
	cfg.DiagnosticCommands = fmt.Sprintf("{\"trace\":%q}", reader)
	node := diagnosticNode(extID, manifestVersionString())
	config, _ := json.Marshal(cfg)
	ctx := context.Background()
	if _, err := node.Init(ctx, &ext.Init{InitializeParams: wire.InitializeParams{Config: config}}, nil); err != nil {
		t.Fatal(err)
	}
	calls := 0
	b.nodeCall = func(ctx context.Context, m wire.HubMachineID, method string, p, out any) error {
		calls++
		raw, _ := json.Marshal(p)
		if m != "assigned" || method != "reader.query" || strings.Contains(string(raw), "grant") || strings.Contains(string(raw), "case_id") {
			t.Fatalf("wrong RPC %s %s %s", m, method, raw)
		}
		res, err := node.Namespaces["reader"](ctx, "query", raw)
		if err != nil {
			return err
		}
		buf, _ := json.Marshal(res)
		return json.Unmarshal(buf, out)
	}
	args, _ := json.Marshal(diagnosticRequest{CaseID: j.CaseID, RunID: j.RunID, Source: "trace", ID: "trace_example_1000"})
	req := wire.MCPToolCallParams{Args: args, ConversationID: "owner"}
	result, err := b.diagnose(ctx, req)
	if err != nil || calls != 1 || strings.Contains(result, "forbidden") {
		t.Fatalf("query %v %v %d", result, err, calls)
	}
	b.cfg.Machines = nil
	if _, err = b.diagnose(ctx, req); err == nil || calls != 1 {
		t.Fatal("silent reassignment")
	}
}

func (f *fakeFeishuBridge) verifiedOwner(context.Context, string) bool { return true }

func joinEvent() map[string]any {
	var raw map[string]any
	_ = json.Unmarshal([]byte(`{"header":{"event_type":"im.chat.member.user.added_v1","event_id":"event_1","app_id":"cli_listener"},"event":{"chat_id":"oc_demo","name":"Support","external":false,"operator_id":{"union_id":"on_operator"},"users":[{"user_id":{"union_id":"on_owner"}}]}}`), &raw)
	raw["header"].(map[string]any)["create_time"] = fmt.Sprint(time.Now().UnixMilli())
	return raw
}

func TestOwnerJoinGates(t *testing.T) {
	for _, tc := range []string{"off", "observe", "confirm", "auto", "self", "unknown", "other", "external", "oversized", "excluded", "unlisted", "present", "failure", "forged", "stale"} {
		t.Run(tc, func(t *testing.T) {
			a, sender := workflowFixture(t)
			b := a.bot
			b.cfg.JoinMode = "auto"
			bridge := b.bridge.(*fakeFeishuBridge)
			data := joinEvent()
			ev := data["event"].(map[string]any)
			switch tc {
			case "off", "observe", "confirm":
				b.cfg.JoinMode = tc
			case "self":
				ev["operator_id"] = map[string]any{"union_id": "on_owner"}
			case "unknown":
				delete(ev, "operator_id")
			case "other":
				b.cfg.OwnerUnionID = "on_other"
			case "external":
				bridge.chatInfos["oc_demo"].External = true
			case "oversized":
				bridge.chatInfos["oc_demo"].MemberCount = 999
			case "excluded":
				b.blockedChatIDs["oc_demo"] = true
			case "unlisted":
				b.cfg.JoinChats = ""
			case "present":
				bridge.chatBots["oc_demo"] = []feishuChatBot{{AppID: "cli_demo"}}
			case "failure":
				bridge.failInvite = true
			case "stale":
				data["header"].(map[string]any)["create_time"] = "10"
			case "forged":
				delete(data, "header")
			}
			ctx := context.Background()
			b.ownerJoin(ctx, data)
			b.ownerJoin(ctx, data)
			records := b.store.joinRecords("")
			if len(records) > 1 {
				t.Fatal("duplicate records")
			}
			if tc == "confirm" {
				if len(records) != 1 || records[0].State != "review" || bridge.inviteCalls != 0 {
					t.Fatal("missing approval")
				}
				b.processJoin(ctx, records[0].ID, true)
				b.processJoin(ctx, records[0].ID, true)
			}
			want := 0
			if tc == "confirm" || tc == "auto" || tc == "failure" {
				want = 1
			}
			if bridge.inviteCalls != want || len(sender.events) != 0 {
				t.Fatalf("invites %d expected %d, unexpected events %d", bridge.inviteCalls, want, len(sender.events))
			}
			if tc == "observe" && records[0].State != "observe" {
				t.Fatal(records)
			}
			if tc == "auto" && !b.joinSuppressed("oc_demo") {
				t.Fatal("would create a phantom case")
			}
		})
	}
}

func TestSetupIsReadOnly(t *testing.T) {
	a, _ := workflowFixture(t)
	b := a.bot
	reads := 0
	b.customLarkAPI = func(_ context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		reads++
		if method != "GET" {
			return nil, errors.New("unexpected write")
		}
		return map[string]any{"name": "Support", "chat_mode": "group", "is_in_chat": true, "items": []any{}}, nil
	}
	for _, key := range checkOrder {
		b.checkSetup(context.Background(), key)
	}
	if reads != 3 {
		t.Fatalf("got %d reads", reads)
	}
	b.blockedChatIDs["oc_demo"] = true
	b.checkSetup(context.Background(), "group")
	if reads != 3 {
		t.Fatal("read blocked chat")
	}
	if entries, _ := os.ReadDir(b.cfg.TraceRoot); len(entries) != 0 {
		t.Fatal("diagnostics wrote trace")
	}
}

func TestSetupFeedbackAndFailedCheckRetry(t *testing.T) {
	a, _ := workflowFixture(t)
	b := a.bot
	release := make(chan struct{})
	done := make(chan struct{}, 2)
	b.onCaseMutated = func(string) { done <- struct{}{} }
	reads := 0
	b.customLarkAPI = func(ctx context.Context, method, path string, _ map[string]string, _ map[string]any) (map[string]any, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
		}
		reads++
		return map[string]any{"name": "Support", "chat_mode": "group", "is_in_chat": true, "items": []any{}}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	action := func(id string) string {
		r := &ext.UIRequest{UIParams: wire.UIParams{UIVersion: 6, Action: id}}
		result, err := a.handleHomeAction(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if err = wire.CheckView(result.View); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(result.View)
		return string(raw)
	}
	if !strings.Contains(action("setup_check"), "正在检查") {
		t.Fatal("no immediate progress")
	}
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("checks did not finish")
	}
	if reads != 3 {
		t.Fatal(reads)
	}
	if !strings.Contains(action("refresh_checks"), "setup_retry") {
		t.Fatal("no retry action")
	}
	action("setup_retry")
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("retry did not finish")
	}
	if reads != 3 {
		t.Fatal("retried successful group checks")
	}
}

func TestTraceExportRefusesSymlink(t *testing.T) {
	a, _ := workflowFixture(t)
	b := a.bot
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(b.cfg.TraceRoot, "cases")); err != nil {
		t.Fatal(err)
	}
	_, j, _ := workflowRound(t, b, nil, "symlink", true)
	completeRound(t, b, j)
	b.flushTraces(context.Background())
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatal("followed an external link")
	}
	var state string
	if err := b.store.db.QueryRow("SELECT state FROM trace_exports WHERE run_id=?", j.RunID).Scan(&state); err != nil || state != "failed" {
		t.Fatal(err, state)
	}
}

func TestMembershipPolicyRecheckedBeforeApproval(t *testing.T) {
	a, _ := workflowFixture(t)
	b := a.bot
	b.cfg.JoinMode = "confirm"
	b.ownerJoin(context.Background(), joinEvent())
	record := b.store.joinRecords("")[0]
	b.cfg.JoinInviters = ""
	b.processJoin(context.Background(), record.ID, true)
	if b.bridge.(*fakeFeishuBridge).inviteCalls != 0 {
		t.Fatal("stale authorization")
	}
}
