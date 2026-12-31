//go:build !node_shard || node_codex

package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/codexapptest"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestCodexRemoteChecklistInSessionList(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	_, remote := connectRemoteFixture(t, n, home, "sample", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	send := func(method, params string) {
		t.Helper()
		remote.message(agentexec.CodexMessage{Method: method, Params: agentexec.CodexPayload(json.RawMessage(fmt.Sprintf(params, remoteRaw)))})
	}
	row := func() proto.Session {
		t.Helper()
		for _, session := range n.sessionList(t.Context(), false) {
			if session.SessionID == id {
				return session
			}
		}
		t.Fatalf("Codex thread %s missing from session snapshot", id)
		return proto.Session{}
	}
	send("turn/started", `{"threadId":%q,"turn":{"id":"turn-1","status":"inProgress"}}`)
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"inProgress"},{"step":"Add mapping","status":"pending"},{"step":"Run tests","status":"pending"}]}`)
	initial := row()
	if plan := initial.Plan; plan == nil || plan.Done != 0 || plan.Total != 3 || plan.Current != "Inspect parser" {
		t.Fatalf("initial live checklist = %+v", plan)
	}
	at := initial.Plan.At
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"inProgress"},{"step":"Add mapping","status":"pending"},{"step":"Run tests","status":"pending"}]}`)
	if plan := row().Plan; plan == nil || !plan.At.Equal(at) {
		t.Fatalf("duplicate checklist changed progress time: %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"completed"},{"step":"Add mapping","status":"inProgress"},{"step":"Run tests","status":"pending"}]}`)
	advanced := row()
	if plan := advanced.Plan; plan == nil || plan.Done != 1 || plan.Total != 3 || plan.Current != "Add mapping" ||
		listKey([]proto.Session{initial}) == listKey([]proto.Session{advanced}) {
		t.Fatalf("advanced live checklist = %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"older-turn","plan":[]}`)
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":null}`)
	send("item/completed", `{"threadId":%q,"turnId":"turn-1","item":{"id":"proposal","type":"plan","text":"Proposed changes"}}`)
	if plan := row().Plan; plan == nil || plan.Current != "Add mapping" {
		t.Fatalf("unrelated events changed checklist: %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[
		{"step":"Inspect parser","status":"completed"},{"step":"Add mapping","status":"completed"},{"step":"Run tests","status":"completed"}]}`)
	if plan := row().Plan; plan == nil || plan.Done != 3 || plan.Total != 3 || plan.Current != "" {
		t.Fatalf("completed checklist = %+v", plan)
	}
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[]}`)
	if plan := row().Plan; plan != nil {
		t.Fatalf("explicit clear left a checklist: %+v", plan)
	}
	send("turn/completed", `{"threadId":%q,"turn":{"id":"turn-1","status":"completed"}}`)
	send("turn/plan/updated", `{"threadId":%q,"turnId":"turn-1","plan":[{"step":"Run tests","status":"inProgress"}]}`)
	if plan := row().Plan; plan != nil {
		t.Fatalf("late notification from a closed turn restored the checklist: %+v", plan)
	}
}

func TestCodexChecklistRolloutReconciliation(t *testing.T) {
	var live codexdaemon.Checklist
	if !live.Update(json.RawMessage(`{"plan":[{"step":"Inspect parser","status":"inProgress"}]}`)) {
		t.Fatal("valid live checklist rejected")
	}
	newer := time.Now().Add(time.Second)
	row := proto.Session{}
	live.Apply(&row, newer)
	if row.Plan != nil {
		t.Fatal("older live notification resurrected a rollout clear")
	}
	if !live.Update(json.RawMessage(`{"plan":[]}`)) {
		t.Fatal("valid live clear rejected")
	}
	older := time.Now().Add(-time.Second)
	row.Plan = &proto.PlanInfo{Total: 1, Current: "Inspect parser", At: older}
	live.Apply(&row, older)
	if row.Plan != nil {
		t.Fatal("older rollout resurrected a live clear")
	}
}

func TestCodexRemoteIdentityAndOnlyReadDiscovery(t *testing.T) {
	n := remoteTestNode(t)
	h1, h2 := t.TempDir(), t.TempDir()
	f1, _ := connectRemoteFixture(t, n, h1, "one", remoteRaw, remoteOther)
	f2, _ := connectRemoteFixture(t, n, h2, "two", remoteRaw)
	id1 := n.registerCodex(h1, remoteRaw, "")
	id2 := n.registerCodex(h2, remoteRaw, "")
	if id1 == id2 || !validID(id1) || !validID(id2) {
		t.Fatalf("identity collision: %s %s", id1, id2)
	}
	if n.registerCodex(n.codexHome(), remoteRaw, "") != remoteRaw {
		t.Fatal("legacy identity changed")
	}
	if f1.count("thread/resume") != 0 || f2.count("thread/resume") != 0 || f1.count("turn/start") != 0 {
		t.Fatal("discovery changed runtime")
	}
	if f1.count("thread/loaded/list") < 2 {
		t.Fatal("loaded pagination skipped")
	}
	sessions := n.codexSessions(map[string]bool{})
	// The legacy routing identity has neither a rollout nor a live owner.
	if len(sessions) != 3 {
		t.Fatalf("sessions: %d", len(sessions))
	}
	if _, _, err := n.codexOwner(id1); err != nil {
		t.Fatal(err)
	}
}

func TestCodexSharedOriginKeepsTheLiveOwnerRoute(t *testing.T) {
	n := remoteTestNode(t)
	home, bus := startFakeCodexBus(t, remoteRaw)
	state := fmt.Sprintf(`{"projectless-thread-ids":[%q]}`, remoteRaw)
	if err := os.WriteFile(filepath.Join(home, ".codex-global-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(home, "rollout-"+remoteRaw+".jsonl")
	meta := `{"type":"session_meta","payload":{"originator":"persona","source":"vscode"}}` + "\n"
	if err := os.WriteFile(rollout, []byte(meta), 0o600); err != nil {
		t.Fatal(err)
	}
	id := n.registerCodex(home, remoteRaw, rollout)
	if err := n.send(context.Background(), id, "App fallback", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-bus.turns:
	default:
		t.Fatal("the App window did not take the fallback send")
	}

	remote, _ := connectRemoteFixture(t, n, home, "shared", remoteRaw)
	if err := n.send(context.Background(), id, "Live owner", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	if remote.count("turn/start") != 1 {
		t.Fatal("the live owner did not take the send")
	}
	select {
	case <-bus.turns:
		t.Fatal("a send with a live owner went through the App fallback")
	default:
	}

	other, _ := connectRemoteFixture(t, n, home, "other", remoteRaw)
	if err := modesCall(t, n, id, map[string]any{"model": "gpt-y"}); refusalCode(err) != "codex_read_only" {
		t.Fatalf("settings with conflicting owners = %v, want codex_read_only", err)
	}
	if len(bus.settings) != 0 || remote.count("thread/settings/update") != 0 || other.count("thread/settings/update") != 0 {
		t.Fatal("settings reached an endpoint despite the owner conflict")
	}
}

func TestCodexRemoteQueuesBeforeSteering(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(context.Background(), id, "合成请求", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	if f.count("thread/resume") != 1 || f.count("turn/start") != 1 {
		t.Fatal("first message routing")
	}
	f.responds(func(method string, _ map[string]any) (any, bool) {
		return map[string]any{"queuedSubmission": map[string]any{"id": "accepted"}}, method == "thread/queue/add"
	})
	for i, status := range []string{proto.StatusWorking, proto.StatusBlocked} {
		changeThread(c, func(t *remoteThread) { t.status = status })
		ctx, queued := withSendQueued(sessionexec.WithSendTrace(t.Context(), "message-id"))
		if err := n.send(ctx, id, "follow up", nil, sendOpts{}); err != nil || !*queued {
			t.Fatalf("%s send = %v, queued = %v", status, err, *queued)
		}
		adds := f.sent("thread/queue/add")
		if len(adds) != i+1 || inputText(adds[i]) != "follow up" || adds[i]["threadId"] != remoteRaw ||
			adds[i]["clientUserMessageId"] != "message-id" || f.count("turn/steer") != 0 {
			t.Fatalf("%s queue requests = %v", status, adds)
		}
	}
	f.mu.Lock()
	f.response = nil // older server rejects the queue method
	f.reject = "turn/steer"
	f.mu.Unlock()
	if err := n.send(t.Context(), id, "blocked", nil, sendOpts{Steer: true}); err == nil || f.count("turn/steer") != 0 {
		t.Fatalf("rejected queue crossed a blocked card: %v", err)
	}
	changeThread(c, func(t *remoteThread) { t.status = proto.StatusWorking })
	_, err := nodeCall(t, n, "session.send", map[string]any{"session_id": id, "text": "wait", "steer": false})
	if err == nil || f.count("thread/queue/add") != 4 || f.count("turn/steer") != 0 {
		t.Fatalf("explicit Queue fell through to steer: %v", err)
	}
	err = n.send(context.Background(), id, "合成插话", nil, sendOpts{})
	if err == nil || f.count("thread/queue/add") != 5 || f.count("turn/start") != 1 || f.count("turn/steer") != 1 {
		t.Fatalf("steer fallback: %v", err)
	}
	f.mu.Lock()
	f.rejectMessage = "no active turn to steer"
	f.mu.Unlock()
	if err := n.sendCodexInterjection(t.Context(), id, "an answer"); err == nil || f.count("thread/queue/add") != 5 || f.count("turn/start") != 1 || f.count("turn/steer") != 2 {
		t.Fatalf("an answer went past the turn that asked: %v", err)
	}
	if err := n.interruptCodex(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if f.count("thread/backgroundTerminals/clean") != 0 {
		t.Fatal("stopped external background jobs")
	}
	c.mu.Lock()
	t0 := c.threads[remoteRaw]
	c.mu.Unlock()
	if !t0.joined {
		t.Fatal("not joined")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.got {
		if m.Method == "thread/resume" {
			var p map[string]any
			_ = json.Unmarshal(m.Params, &p)
			if len(p) != 2 {
				t.Fatalf("runtime overrides: %s", m.Params)
			}
		}
	}
}

func TestCodexInterruptFindsTurnAlreadyRunningAtJoin(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f.active = true
	f.response = func(method string, p map[string]any) (any, bool) {
		if method == "thread/read" && p["includeTurns"] == true {
			return map[string]any{"thread": map[string]any{
				"id": remoteRaw, "status": map[string]any{"type": "active", "activeFlags": []string{}},
				"turns": []map[string]any{{"id": "turn-before-join", "status": "inProgress"}},
			}}, true
		}
		return nil, false
	}
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.interruptCodex(context.Background(), id); err != nil {
		t.Fatalf("Stop must interrupt the turn that began before the join: %v", err)
	}
	if got := f.count("turn/interrupt"); got != 1 {
		t.Fatalf("turn/interrupt calls = %d, want 1", got)
	}
	for _, m := range f.got {
		if m.Method != "turn/interrupt" {
			continue
		}
		var p map[string]any
		_ = json.Unmarshal(m.Params, &p)
		if p["turnId"] != "turn-before-join" {
			t.Fatalf("interrupted %v, want the pre-existing turn", p)
		}
	}
}

func TestCodexInterruptStillRefusesWhenNoTurnRuns(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f.active = true
	f.response = func(method string, p map[string]any) (any, bool) {
		if method == "thread/read" && p["includeTurns"] == true {
			return map[string]any{"thread": map[string]any{"id": remoteRaw, "status": map[string]any{"type": "active", "activeFlags": []string{}}, "turns": []map[string]any{}}}, true
		}
		return nil, false
	}
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.interruptCodex(context.Background(), id); err == nil {
		t.Fatal("a thread with no running turn must not be interrupted")
	}
	if got := f.count("turn/interrupt"); got != 0 {
		t.Fatalf("turn/interrupt calls = %d, want 0", got)
	}
}

func TestCodexRemoteOwnerConflictAndStdioRefuse(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f1, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f2, _ := connectRemoteFixture(t, n, home, "two", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.send(context.Background(), id, "不应发送", nil, sendOpts{}); err == nil {
		t.Fatal("ambiguous owner accepted")
	}
	if f1.count("turn/start")+f2.count("turn/start")+f1.count("thread/resume")+f2.count("thread/resume") != 0 {
		t.Fatal("selected an ambiguous owner")
	}
	offline := n.registerCodex(t.TempDir(), remoteOther, "")
	for _, method := range []string{"session.send", "session.keys", "session.close", "session.modes", "session.queue.edit", "terminal.watch", "assistant.send", "session.interrupt"} {
		_, err := n.handle(context.Background(), method, json.RawMessage(`{"session_id":"`+offline+`","text":"must not execute"}`))
		if err == nil {
			t.Fatalf("%s accepted for stdio history", method)
		}
	}
	_, err := n.handle(context.Background(), "session.start", json.RawMessage(`{"resume_session_id":"`+offline+`"}`))
	if err == nil {
		t.Fatal("Claude resume accepted")
	}
	if p := n.transcriptPath("c0de-00000000000000000000000000000000"); p != "" {
		t.Fatal("unknown opaque key fell through")
	}
}

func TestCodexRemoteActiveWriterIsAnUndeliveredConflict(t *testing.T) {
	for _, method := range []string{"thread/resume", "turn/start"} {
		t.Run(method, func(t *testing.T) {
			n := remoteTestNode(t)
			home := t.TempDir()
			owner, _ := connectRemoteFixture(t, n, home, "owner", remoteRaw)
			other, _ := connectRemoteFixture(t, n, home, "other")
			id := n.registerCodex(home, remoteRaw, "")
			owner.mu.Lock()
			owner.reject = method
			owner.rejectMessage = "thread " + remoteRaw + " already has an active writer"
			owner.mu.Unlock()

			err := n.send(context.Background(), id, "follow up once", nil, sendOpts{})
			code, data := refusalOf(t, err)
			if code != "codex_writer_busy" || data["delivered"] != "none" {
				t.Fatalf("active writer refusal = %s %v (%v)", code, data, err)
			}
			if !strings.Contains(err.Error(), "原 Codex") || !strings.Contains(fmt.Sprint(data["detail"]), "active writer") {
				t.Fatalf("conflict does not explain recovery and retain its diagnostic: %v %v", err, data)
			}
			wantStarts := 1
			if method == "thread/resume" {
				wantStarts = 0
			}
			if owner.count(method) != 1 || owner.count("turn/start") != wantStarts {
				t.Fatalf("owning writer calls: resume=%d start=%d", owner.count("thread/resume"), owner.count("turn/start"))
			}
			if other.count("thread/resume")+other.count("turn/start") != 0 {
				t.Fatal("active writer fell back to a competing app-server")
			}
		})
	}
}

func TestCodexRemoteOtherInvalidRequestStaysUnknown(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	f.mu.Lock()
	f.reject = "turn/start"
	f.rejectMessage = "another invalid request"
	f.mu.Unlock()
	_, data := refusalOf(t, n.send(context.Background(), id, "follow up once", nil, sendOpts{}))
	if data["delivered"] != "unknown" {
		t.Fatalf("an unrelated invalid request became safe to retry: %v", data)
	}
}

func TestCodexRemoteUnknownDeliveryNoRetry(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	f.mu.Lock()
	f.drop = "turn/start"
	f.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	err := n.execution().Deliveries().Once("message-one", func() error { return n.send(ctx, id, "合成请求", nil, sendOpts{}) })
	var outcome struct {
		Delivered string `json:"delivered"`
	}
	if err == nil || !strings.Contains(err.Error(), "deadline") {
		t.Fatalf("expected timeout: %v", err)
	}
	_ = json.Unmarshal(errorData(err), &outcome)
	if outcome.Delivered != "unknown" {
		t.Fatalf("unsafe delivery classification: %v", err)
	}
	retry := n.execution().Deliveries().Once("message-one", func() error { t.Fatal("repeated delivery"); return nil })
	if retry == nil || f.count("turn/start") != 1 {
		t.Fatalf("retry: %v", retry)
	}
}
func errorData(err error) []byte {
	if e, ok := err.(*rpc.Error); ok {
		return e.Data
	}
	return nil
}

func TestCodexRemoteApprovalsOnlyExplicitAndResolvedNoReply(t *testing.T) {
	n := remoteTestNode(t)
	fh := withFakeHub(t, n)
	blocker := make(chan struct{})
	fh.mu.Lock()
	fh.answer = func(proto.Interaction) proto.Resolution { <-blocker; yes := true; return proto.Resolution{Allow: &yes} }
	fh.mu.Unlock()
	defer close(blocker)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	if err := n.attachCodex(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.push(map[string]any{"id": 7, "method": "item/commandExecution/requestApproval", "params": map[string]any{"threadId": remoteRaw, "itemId": "x", "command": "printf synthetic"}})
	waitFor(t, "phone approval", func() bool { return len(fh.interactions()) == 1 })
	f.push(map[string]any{"method": "serverRequest/resolved", "params": map[string]any{"threadId": remoteRaw, "requestId": 7}})
	waitFor(t, "approval withdrawn", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.asks) == 0 })
	f.push(map[string]any{"id": 8, "method": "item/tool/call", "params": map[string]any{"threadId": remoteRaw}})
	time.Sleep(80 * time.Millisecond)
	if f.replyCount() != 0 {
		t.Fatal("observer answered without a live user decision")
	}
}

func TestCodexRemoteChildApprovalRequiresSupervisorDecision(t *testing.T) {
	const command = "item/commandExecution/requestApproval"
	const edit = "item/fileChange/requestApproval"
	for _, tc := range []struct {
		name, method, parent, answeredBy string
		rollout, marked, allow, always   bool
		wantParent                       bool
		decision                         string
	}{
		{name: "command", method: command, parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true, wantParent: true, decision: "accept"},
		{name: "file-change", method: edit, parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, wantParent: true, decision: "decline"},
		{name: "rollout-parent", method: command, parent: "parent-managed", answeredBy: proto.AnsweredByAssistant,
			rollout: true, marked: true, allow: true, wantParent: true, decision: "accept"},
		{name: "unmarked", method: command, parent: remoteOther, answeredBy: proto.AnsweredByAssistant, allow: true, wantParent: true},
		{name: "standalone", method: command, answeredBy: proto.AnsweredByAssistant, marked: true, allow: true, decision: "accept"},
		{name: "standalone-deny", method: edit, answeredBy: proto.AnsweredByAssistant, marked: true, decision: "decline"},
		{name: "owner-file-allow", method: edit, allow: true, decision: "accept"},
		{name: "owner-file-deny", method: edit, decision: "decline"},
		{name: "parent-unknown", method: command, parent: "parent-managed", answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true, decision: "accept"},
		{name: "self-parent", method: command, parent: remoteRaw, answeredBy: proto.AnsweredByAssistant, marked: true, allow: true, decision: "accept"},
		{name: "terminal-actor", method: command, parent: remoteOther, answeredBy: proto.AnsweredByTerminal,
			marked: true, allow: true, wantParent: true},
		{name: "no-standing-grant", method: command, parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true, always: true, wantParent: true},
		{name: "extra-permissions", method: "item/permissions/requestApproval", parent: remoteOther, answeredBy: proto.AnsweredByAssistant,
			marked: true, allow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := remoteTestNode(t)
			hub := withFakeHub(t, n)
			home := t.TempDir()
			if tc.rollout {
				payload := fmt.Sprintf(`{"id":%q,"source":{"subagent":{"thread_spawn":{"parent_thread_id":%q}}}}`, remoteRaw, remoteOther)
				writeMetaRollout(t, home, remoteRaw, payload, time.Now())
			}
			f, remote := connectRemoteFixture(t, n, home, "one", remoteRaw)
			childID := n.registerCodex(home, remoteRaw, "")
			parentID := n.registerCodex(home, remoteOther, "")
			otherHomeParent := n.registerCodex(n.codexHome(), remoteOther, "")
			if childID == "" || parentID == "" || parentID == otherHomeParent {
				t.Fatalf("unusable fixture identities: child %q, same-home parent %q, other-home parent %q", childID, parentID, otherHomeParent)
			}
			remote.mu.Lock()
			child := remote.threads[remoteRaw]
			child.parent = tc.parent
			remote.threads[remoteRaw] = child
			remote.mu.Unlock()
			if err := remote.join(t.Context(), childID, false); err != nil {
				t.Fatal(err)
			}
			if tc.parent == "parent-managed" {
				rows := n.codexSessions(map[string]bool{})
				at := slices.IndexFunc(rows, func(row proto.Session) bool { return row.SessionID == childID })
				if at < 0 || !rows[at].IsSubagent {
					t.Fatal("app-server did not publish the managed child")
				}
				wantThread, wantSession := "", ""
				if tc.rollout {
					wantThread, wantSession = remoteOther, parentID
				}
				if row := rows[at]; row.ParentThreadID != wantThread || row.ParentSessionID != wantSession {
					t.Fatalf("child parent = (%q, %q), want (%q, %q)", row.ParentThreadID, row.ParentSessionID, wantThread, wantSession)
				}
			}
			observed := make(chan [2]string, 1)
			hub.mu.Lock()
			hub.onApproval = func(ix proto.Interaction, parent string) any {
				observed <- [2]string{ix.SessionID, parent}
				return struct {
					proto.Resolution
					SupervisorDecision bool `json:"supervisor_decision,omitempty"`
				}{proto.Resolution{Allow: &tc.allow, AnsweredBy: tc.answeredBy, Always: tc.always}, tc.marked}
			}
			hub.mu.Unlock()
			params := map[string]any{"threadId": remoteRaw, "itemId": "change-1", "command": "printf synthetic"}
			f.push(map[string]any{"id": 71, "method": tc.method, "params": params})
			wantParent := ""
			if tc.wantParent {
				wantParent = parentID
			}
			select {
			case got := <-observed:
				if got != [2]string{childID, wantParent} {
					t.Fatalf("approval source = %q, want child %q and parent %q", got, childID, wantParent)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("manager did not receive the approval")
			}
			var finished bool
			key := codex.RequestKey(json.RawMessage("71"))
			waitFor(t, "observer finishes processing the manager response", func() bool {
				remote.mu.Lock()
				defer remote.mu.Unlock()
				finished = remote.finished[key]
				return remote.asks[key] == nil
			})
			if tc.decision == "" {
				if finished || f.replyCount() != 0 {
					t.Fatal("observer answered without a valid owner or supervisor decision")
				}
				return
			}
			waitFor(t, "app-server receives the decision", func() bool { return f.replyCount() == 1 })
			f.mu.Lock()
			result := f.replies[0]
			f.mu.Unlock()
			var replied struct{ Decision string }
			if err := json.Unmarshal(result.Result, &replied); err != nil || string(result.ID) != "71" || replied.Decision != tc.decision {
				t.Fatalf("app-server reply = (%s, %s), want (71, %s)", result.ID, result.Result, tc.decision)
			}
		})
	}
}

func TestCodexRemoteRequestIDsAndRestartGeneration(t *testing.T) {
	a := codexdaemon.InteractionID("machine", "one", "generation1", remoteRaw, json.RawMessage(`7`))
	for _, b := range []string{codexdaemon.InteractionID("machine", "two", "generation1", remoteRaw, json.RawMessage(`7`)), codexdaemon.InteractionID("machine", "one", "generation2", remoteRaw, json.RawMessage(`7`)), codexdaemon.InteractionID("machine", "one", "generation1", remoteRaw, json.RawMessage(`"7"`))} {
		if a == b {
			t.Fatal("request identities collide")
		}
	}
}

func TestCodexDiscoverySpacesAliasesAndRememberedHomes(t *testing.T) {
	n := remoteTestNode(t)
	home := filepath.Join(t.TempDir(), "profile with spaces")
	alias := codexapptest.LinkHome(t, home)
	p, ok := codexProcessArgs(123, []string{"/Applications/Sample App.app/bin/codex", "app-server"}, "CODEX_HOME="+home+" OTHER_VAR=x")
	if !ok || p.home != home {
		t.Fatalf("profile parse: %+v", p)
	}
	p.pid = 0
	n.codices.scan = func() []codexProcess { return []codexProcess{p, {home: alias}} }
	n.discoverCodex()
	cfg := n.codexInventory()
	if len(cfg.Homes) != 2 {
		t.Fatalf("aliases not deduplicated: %v", cfg.Homes)
	}
	n2 := remoteTestNode(t)
	n2.configureCodex(cfg)
	if n.registerCodex(home, remoteRaw, "") != n2.registerCodex(home, remoteRaw, "") {
		t.Fatal("restart changed identity")
	}
}

func socketRegistry(t *testing.T) codexapptest.SocketRegistry {
	n := remoteTestNode(t)
	home := canonicalCodexHome(shortTempDir(t), n.home)
	f := &remoteFixture{home: home, threads: []string{remoteRaw}}
	return codexapptest.SocketRegistry{
		Home: home, Serve: f.serve, Count: f.count, Connections: f.conns, Wait: waitFor,
		Configure: n.configureCodex, Discover: n.discoverCodex, Inventory: n.codexInventory, Attach: n.attachCodexServers,
		Register: func() string { return n.registerCodex(home, remoteRaw, "") },
		Process: func(endpoint string) {
			n.codices.scan = func() []codexProcess { return []codexProcess{{home: home, endpoint: endpoint}} }
		},
		Owner: func(id, endpoint string) bool {
			owner, thread, err := n.codexOwner(id)
			return err == nil && thread.joined && owner == n.readyStartRemote(home, endpoint)
		},
		Remote: func(id string) <-chan struct{} {
			if c := remoteOf(n, id); c != nil {
				return c.done
			}
			return nil
		},
		Ready: func(id, endpoint string) bool {
			c := n.readyStartRemote(home, endpoint)
			return c != nil && c.spec.ID == id
		},
		Close: func(id string) { remoteOf(n, id).close() },
	}
}

func TestCodexRegistryControlSocketAlias(t *testing.T) {
	codexapptest.CheckControlSocketAlias(t, socketRegistry(t))
}

func TestCodexRegistryLateControlAlias(t *testing.T) {
	codexapptest.CheckLateControlAlias(t, socketRegistry(t))
}

func TestCodexRegistrySocketBoundaries(t *testing.T) {
	codexapptest.CheckSocketBoundaries(t, socketRegistry(t))
}

func TestCodexRemotePrivateUnixWebSocket(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f := &remoteFixture{home: home, threads: []string{remoteRaw}}
	codexapptest.CheckPrivateSocket(t, makePrivateDir, f.serve, f.count, func(endpoint string) {
		connectFixtureEndpoint(t, n, home, "unix", endpoint)
		waitFor(t, "Unix WebSocket handshake", func() bool {
			_, _, err := n.codexOwner(n.registerCodex(home, remoteRaw, ""))
			return err == nil
		})
	})
	for _, endpoint := range []string{"ws://example.com:80", "ws://127.0.0.1:80/?token=secret", "ws://user:pass@127.0.0.1:80"} {
		if _, _, err := codexdaemon.ValidateEndpoint(endpoint); err == nil {
			t.Fatalf("accepted unsafe endpoint %q", endpoint)
		}
	}
}

// An ephemeral thread is Codex's own background job, not a conversation: it never becomes a session, even though the
// app-server keeps it loaded and active.
func TestCodexRemoteSkipsEphemeralThreads(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	f.mu.Lock()
	f.threads, f.ephemeral = []string{remoteRaw, remoteOther}, remoteOther
	f.mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept := c.threads[remoteOther]
	c.mu.Unlock()
	if kept {
		t.Fatal("an ephemeral thread was kept as a loaded thread")
	}
	var ids []string
	for _, s := range n.codexSessions(map[string]bool{}) {
		ids = append(ids, s.SourceThreadID)
	}
	if len(ids) != 1 || ids[0] != remoteRaw {
		t.Fatalf("sessions = %v, want only %s", ids, remoteRaw)
	}
}

// A thread/read that fails for a loaded thread keeps the thread: it is still the app-server's, and its session stays
// sendable until a read says it is gone.
func TestCodexRemoteFailedReadKeepsThread(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	waitFor(t, "thread listed", func() bool { _, _, err := n.codexOwner(id); return err == nil })

	f.mu.Lock()
	f.reject = "thread/read"
	f.mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept := c.threads[remoteRaw]
	c.mu.Unlock()
	if !kept {
		t.Fatal("a failed thread/read dropped a loaded thread")
	}
	if _, _, err := n.codexOwner(id); err != nil {
		t.Fatalf("session no longer owned after a failed read: %v", err)
	}

	// Gone from the loaded list: dropped as before.
	f.mu.Lock()
	f.reject, f.threads = "", nil
	f.mu.Unlock()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	_, kept = c.threads[remoteRaw]
	c.mu.Unlock()
	if kept {
		t.Fatal("an unloaded thread was kept")
	}
}

// Threads whose thread/read never answers time out on their own: the other threads are still read and listed, the
// refresh writes one log line, a known thread keeps its last copy, and a timed-out thread is not read again at once.
func TestCodexRemoteSlowReadsTimeOutAlone(t *testing.T) {
	n := remoteTestNode(t)
	logs := &syncBuffer{}
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	n.logger = log.New(logs, "", 0)
	c.mu.Lock()
	c.readWait = time.Second
	c.mu.Unlock()
	const newSlow = "99999999-8888-7777-6666-555555555555"
	fast := []string{remoteOther, "aaaaaaaa-0000-0000-0000-000000000001", "aaaaaaaa-0000-0000-0000-000000000002", "aaaaaaaa-0000-0000-0000-000000000003", "aaaaaaaa-0000-0000-0000-000000000004"}
	f.mu.Lock()
	f.threads = append([]string{remoteRaw, newSlow}, fast...)
	f.slowRead = map[string]bool{remoteRaw: true, newSlow: true}
	f.mu.Unlock()

	start := time.Now()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("refresh took %v", took)
	}
	c.mu.Lock()
	_, kept := c.threads[remoteRaw]
	_, listed := c.threads[newSlow]
	var missing []string
	for _, raw := range fast {
		if _, ok := c.threads[raw]; !ok {
			missing = append(missing, raw)
		}
	}
	c.mu.Unlock()
	if !kept || listed || len(missing) > 0 {
		t.Fatalf("known slow kept %v, new slow listed %v, fast threads missing %v", kept, listed, missing)
	}
	if lines := strings.Count(logs.String(), "\n"); lines != 1 {
		t.Fatalf("log = %q, want one summary line", logs.String())
	}
	c.mu.Lock()
	at := c.slow[remoteRaw].at
	c.mu.Unlock()
	if at.Sub(start) < time.Second {
		t.Fatalf("backoff counted from %v after the refresh started, want from after the read timed out", at.Sub(start))
	}

	// The next refresh, before the backoff is over: the slow threads are not asked again, the others are.
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	if got := f.readCount(remoteRaw) + f.readCount(newSlow); got != 2+1 { // remoteRaw was read once at connect
		t.Fatalf("slow threads read %d times, want 3", got)
	}
	if f.readCount(remoteOther) < 2 {
		t.Fatal("a fast thread was not read again")
	}
	c.mu.Lock()
	_, kept = c.threads[remoteRaw]
	c.mu.Unlock()
	if !kept {
		t.Fatal("a known thread waiting after a timeout was dropped")
	}
	if lines := strings.Count(logs.String(), "\n"); lines != 1 {
		t.Fatalf("log = %q, want nothing new while the slow threads wait", logs.String())
	}
}

// A refresh whose own time runs out stops asking: threads not read in time keep their last copy and are not backed off
// as slow, while those whose own read timed out are. Reads go out never read first (readOrder): the nine new threads
// in list order, then the known one, read when the connection came up.
func TestCodexRemoteRefreshBudgetStopsReads(t *testing.T) {
	n := remoteTestNode(t)
	f, c := connectRemoteFixture(t, n, t.TempDir(), "one", remoteRaw)
	n.logger = log.New(io.Discard, "", 0)
	c.mu.Lock()
	c.readWait, c.refreshWait = time.Second, 1600*time.Millisecond
	c.mu.Unlock()
	slow := []string{remoteRaw}
	for i := range 9 {
		slow = append(slow, fmt.Sprintf("bbbbbbbb-0000-0000-0000-%012d", i))
	}
	f.mu.Lock()
	f.threads = slow
	f.slowRead = map[string]bool{}
	for _, raw := range slow {
		f.slowRead[raw] = true
	}
	f.mu.Unlock()
	order := slices.Concat(slow[1:], slow[:1])

	before := f.readCounts()
	if err := c.refresh(); err != nil {
		t.Fatal(err)
	}
	after := f.readCounts()
	c.mu.Lock()
	_, kept := c.threads[remoteRaw]
	_, knownBackedOff := c.slow[remoteRaw]
	backedOff := len(c.slow)
	_, first := c.slow[order[0]]
	c.mu.Unlock()
	if !kept || knownBackedOff {
		t.Fatalf("known thread not read in time: kept %v, backed off %v", kept, knownBackedOff)
	}
	if backedOff != codexReadWorkers || !first {
		t.Fatalf("%d threads backed off (first %v), want the %d whose own read timed out", backedOff, first, codexReadWorkers)
	}
	for _, raw := range order[2*codexReadWorkers:] {
		if got := after[raw] - before[raw]; got != 0 {
			t.Fatalf("%s asked %d times after the refresh ran out of time", raw, got)
		}
	}
}
