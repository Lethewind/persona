//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/inbox/assist"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every newly triaged Needs you item is escalated to the manager (no judge filters it): queued, In progress; new content goes
// to the same conversation; old, untriaged, not Needs you, done ones are not.
func TestInboxEscalates(t *testing.T) {
	now := time.Now()
	h := agentHub(t)
	it := actionItem("lark:f1:11", now)
	it.Summary, it.Reason = "张三问 1013 合了没有", "私聊直接提问"
	h.Service.inbox.look().Items()[it.ID] = it
	if got := h.Service.inbox.escalate(now.Add(-time.Hour), now); len(got) != 1 || it.Agent == nil || it.Agent.State != record.AgentQueued ||
		it.Agent.Task != "张三问 1013 合了没有" || it.Agent.Of != "12" || it.Handling == nil || it.Handling.State != record.HandlingLooking ||
		it.Section() != StatusWorking {
		t.Fatalf("escalated %d: agent %+v handling %+v", len(got), it.Agent, it.Handling)
	}
	if got := h.Service.inbox.escalate(now.Add(-time.Hour), now); len(got) != 0 {
		t.Fatalf("escalated twice: %d", len(got))
	}
	// Its conversation is there: new messages are told it, not started again.
	it.Agent.State, it.Agent.SessionID, it.Agent.Pending = record.AgentRunning, "s1", nil
	it.SetHandling(record.HandlingWaiting, "", now)
	it.Last, it.Context = "13", "张三：好的，那我等你"
	it.TriagedAt = "13" // handled: triage leaves it
	if got := h.Service.inbox.escalate(now.Add(-time.Hour), now); len(got) != 1 || len(it.Agent.Pending) != 1 ||
		it.Agent.Pending[0].Name != prompts.NoteNewMessages || !it.Agent.Wake || it.Handling.State != record.HandlingLooking || it.Agent.SessionID != "s1" {
		t.Fatalf("new messages: %+v / %+v", it.Agent, it.Handling)
	}

	fyi := actionItem("a", now)
	fyi.Tier = record.TierFYI
	old := actionItem("b", now.Add(-48*time.Hour))
	stale := actionItem("c", now)
	stale.Last = "14"
	done := actionItem("d", now)
	done.Done(now, "user")
	h.Service.inbox.look().SetItems(map[string]*record.InboxItem{"a": fyi, "b": old, "c": stale, "d": done})
	if got := h.Service.inbox.escalate(now.Add(-24*time.Hour), now); len(got) != 0 {
		t.Fatalf("escalated %+v", got)
	}
}

// The judge only links an event to one of the user's tasks: a failure leaves it unlinked.
func TestInboxLinkTaskModelFailure(t *testing.T) {
	h := agentHub(t)
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentQueued}
	h.Service.inbox.look().Items()[it.ID] = it
	h.in.model = fakeModel(t, "no json here")
	if h.Service.linkTask(context.Background(), it, []prompts.InboxTask{{ID: "todo_1"}}) || it.Agent.TodoID != "" {
		t.Fatalf("linked on a failed call: %+v", it.Agent)
	}
}

// An agent runtime that is already running answers before startInboxAgent has recorded the conversation: the draft
// waits for it instead of failing.
func TestInboxDraftBeforeTheStartReturned(t *testing.T) {
	h := agentHub(t)
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentRunning, Task: "t"} // starting: no conversation yet
	h.Service.inbox.look().Items()[it.ID] = it
	waited := false // the start records the conversation while the draft waits: its wait hook, in place of the poll's sleep
	h.Service.inbox.Hold()
	h.Service.inbox.waitHook = func() {
		waited = true
		h.Service.inbox.Hold()
		it.Agent.SessionID = "session-r1"
		h.Service.inbox.Release()
	}
	h.Service.inbox.Release()
	if id, refused, _ := h.Service.inboxDraft(context.Background(), "session-r1", "好的", "", nil, it.Agent.ProcessingTurn); id != it.ID || refused != nil || !waited {
		t.Fatalf("drafted on %q, refused %+v, waited %v", id, refused, waited)
	}
	if it.Agent.State != record.AgentDrafted || it.Agent.Draft != "好的" {
		t.Fatalf("agent = %+v", it.Agent)
	}
	old := inboxDraftWait
	inboxDraftWait = 20 * time.Millisecond // gives up on the poll's real sleep; how long is not what this checks
	t.Cleanup(func() { inboxDraftWait = old })
	other := actionItem("y", time.Now())
	other.Agent = &record.InboxAgent{State: record.AgentRunning}
	h.Service.inbox.Hold()
	h.Service.inbox.waitHook = nil
	h.Service.inbox.look().Items()[other.ID] = other
	h.Service.inbox.Release()
	if id, _, _ := h.Service.inboxDraft(context.Background(), "session-nobody", "hi", "", nil, ""); id != "" {
		t.Fatal("a conversation no item gets drafted")
	}
}

// The draft (inbox_draft) goes on the item whose agent runs in the conversation, with the moves of a document's rows
// the item offers; the hub is told which conversations are the AI twin's (no finished push for them).
func TestInboxDraft(t *testing.T) {
	h := agentHub(t)
	ctx := context.Background()
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentRunning, SessionID: "s1", MachineID: "server", Task: "t"}
	h.Service.inbox.look().Items()[it.ID] = it

	if id, _, _ := h.Service.inboxDraft(ctx, "other", "hi", "", nil, ""); id != "" {
		t.Fatalf("drafted from a conversation that is not an inbox agent: %q", id)
	}
	// A change the item does not list is refused, and nothing is kept.
	change := DocChange{Ref: "r1", Field: "状态", Value: "完成"}
	if id, refused, _ := h.Service.inboxDraft(ctx, "s1", "好了", "", []DocChange{change}, ""); id != it.ID || refused == nil || *refused != change ||
		it.Agent.State != record.AgentRunning || it.Agent.Draft != "" {
		t.Fatalf("a change the item does not offer: %q %v, agent %+v", id, refused, it.Agent)
	}
	if id, refused, _ := h.Service.inboxDraft(ctx, "s1", "合了，MR 已经进主干", "agent_read 看到已合入", nil, ""); id != it.ID || refused != nil {
		t.Fatalf("draft: %q %v", id, refused)
	}
	if a := it.Agent; a.State != record.AgentDrafted || a.Draft != "合了，MR 已经进主干" || a.Note != "agent_read 看到已合入" || a.DraftedAt == nil {
		t.Fatalf("agent = %+v", a)
	}
	// A document item's own rows and values are taken with the draft.
	doc := actionItem("doc", time.Now())
	doc.Doc = &InboxDoc{Rows: []DocRow{{Ref: "r1", Status: []DocStatus{{Field: "状态", Options: []DocOption{{Name: "完成"}}}}}}}
	doc.Agent = &record.InboxAgent{State: record.AgentRunning, SessionID: "s2", Task: "t"}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[doc.ID] = doc
	h.Service.inbox.Release()
	if id, refused, _ := h.Service.inboxDraft(ctx, "s2", "好了", "", []DocChange{change}, ""); id != doc.ID || refused != nil {
		t.Fatalf("a change the item offers: %q %v", id, refused)
	}
	if a := doc.Agent; a.State != record.AgentDrafted || len(a.Changes) != 1 || a.Changes[0] != change {
		t.Fatalf("doc agent = %+v", a)
	}
	r := h.Service.inboxReport(ctx)
	if r == nil || len(r.Agents) != 2 || r.Agents[0] != (SessionRef{MachineID: "server", SessionID: "s1"}) || r.Agents[1].SessionID != "s2" {
		t.Fatalf("the agents the hub is told: %+v", r)
	}
	// The list carries the draft but none of the bookkeeping.
	it.JudgedAt = "12"
	l := it.Listed()
	if l.Agent == it.Agent || l.Agent.Draft != it.Agent.Draft || l.JudgedAt != "" || l.Context != "" {
		t.Fatalf("listed = %+v", l)
	}
}

func TestInboxAgentTimesOut(t *testing.T) {
	h := agentHub(t)
	started := time.Now().Add(-20 * time.Minute)
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentRunning, SessionID: "s1", MachineID: "nowhere", StartedAt: &started}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{}, time.Now())
	if it.Agent.State != AgentFailed || it.Agent.Error == "" {
		t.Fatalf("agent = %+v", it.Agent)
	}
}

// An agent that ended its turn without a draft fails (after its first minute).
func TestInboxAgentDoneWithoutADraft(t *testing.T) {
	h := agentHub(t)
	started := time.Now().Add(-2 * time.Minute)
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentRunning, SessionID: "s1", MachineID: "server", StartedAt: &started}
	h.Service.inbox.look().Items()[it.ID] = it
	h.f.setSessions("server", proto.Session{SessionID: "s1", Status: proto.StatusIdle})
	h.Service.sweepInboxAgents(context.Background(), InboxAgentConfig{}, time.Now())
	if it.Agent.State != AgentFailed || it.Agent.Error != "做完了但没有给出建议" || it.Handling == nil || it.Handling.State != HandlingFailed ||
		it.Section() != StatusAction || it.Chain[len(it.Chain)-1].Kind != ChainFailed {
		t.Fatalf("agent = %+v", it.Agent)
	}
}

func TestInboxAgentNoMachineFails(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	h.f.mu.Lock()
	h.f.hello.Assistant.MachineID = ""
	delete(h.f.sessions, "server")
	h.f.mu.Unlock()
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	// A definite refusal fails at once, with a localized sentence instead of the English error.
	if it.Agent.State != AgentFailed || it.Agent.Attempts != 1 || it.Agent.Error != "没能启动，未开始处理" {
		t.Fatalf("agent = %+v", it.Agent)
	}
}

// definiteStartError separates refusals that cannot have started anything from failures whose result is unknown.
func TestInboxDefiniteStartError(t *testing.T) {
	for _, err := range []error{errNoInboxMachine, ErrNoDevice, models.ErrInboxLauncherIncompatible} { // the codes: inboxreconcile
		if !definiteStartError(err) {
			t.Errorf("%v: not definite", err)
		}
	}
}

// A start whose result is unknown (a timeout) queues the item again with one more attempt and a backoff, and stores
// no error text for the wait.
func TestInboxAgentStartUnknownResultRetries(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	h.f.failAssistant = context.DeadlineExceeded
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
	h.Service.inbox.look().Items()[it.ID] = it
	before := time.Now()
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	a := it.Agent
	if a.State != record.AgentQueued || a.Attempts != 1 || a.Error != "" || a.SessionID != "" || a.RetryAfter == nil {
		t.Fatalf("agent = %+v", a)
	}
	if got := a.RetryAfter.Sub(before); got < 50*time.Second || got > 70*time.Second {
		t.Fatalf("retry after %s, want about 1m", got)
	}
}

// A round does not start an agent whose backoff has not passed; once it is due, the next round starts it and clears
// the backoff.
func TestInboxAgentRetryWaitsForBackoff(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	it := actionItem("x", time.Now())
	future := time.Now().Add(time.Hour)
	it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t", Attempts: 1, RetryAfter: &future}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	if it.Agent.State != record.AgentQueued || h.f.sent() != 0 {
		t.Fatalf("started before the backoff passed: %+v sends %d", it.Agent, h.f.sent())
	}
	past := time.Now().Add(-time.Minute)
	it.Agent.RetryAfter = &past
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	if it.Agent.State != record.AgentRunning || it.Agent.Attempts != 2 || it.Agent.RetryAfter != nil || it.Agent.SessionID == "" {
		t.Fatalf("agent = %+v", it.Agent)
	}
}

// Three unknown results in a row (waits of about 1m and 5m) fail the item with a localized sentence, never the
// transport error's words.
func TestInboxAgentStartGivesUpAfterThreeAttempts(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	h.f.failAssistant = rpc.ErrDropped
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
	h.Service.inbox.look().Items()[it.ID] = it
	wantWaits := []time.Duration{time.Minute, 5 * time.Minute}
	for attempt := 1; attempt <= assist.AgentStartMaxAttempts; attempt++ {
		before := time.Now()
		h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
		if attempt < assist.AgentStartMaxAttempts {
			if it.Agent.State != record.AgentQueued || it.Agent.Attempts != attempt || it.Agent.RetryAfter == nil {
				t.Fatalf("attempt %d: agent = %+v", attempt, it.Agent)
			}
			if got := it.Agent.RetryAfter.Sub(before); got < wantWaits[attempt-1]-10*time.Second ||
				got > wantWaits[attempt-1]+10*time.Second {
				t.Fatalf("attempt %d: retry after %s, want %s", attempt, got, wantWaits[attempt-1])
			}
			due := before // already in the past by the next round
			it.Agent.RetryAfter = &due
		}
	}
	if it.Agent.State != AgentFailed || it.Agent.Attempts != assist.AgentStartMaxAttempts {
		t.Fatalf("agent = %+v", it.Agent)
	}
	if it.Agent.Error != "多次启动都没成功" || strings.Contains(strings.ToLower(it.Agent.Error), "rpc") {
		t.Fatalf("error = %q", it.Agent.Error)
	}
}

// A coded setup refusal (the launcher is missing) fails immediately instead of burning retries, in plain words.
func TestInboxAgentStartRefusalFails(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	h.f.failAssistant = &rpc.Error{Code: proto.CodeLauncherMissing, Message: "launcher foo not found in zshrc"}
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	if it.Agent.State != AgentFailed || it.Agent.Attempts != 1 || it.Agent.RetryAfter != nil {
		t.Fatalf("agent = %+v", it.Agent)
	}
	if it.Agent.Error != "没能启动，未开始处理" {
		t.Fatalf("error = %q", it.Agent.Error)
	}
}

// An incompatible launcher refusal (either from manager pre-check or node RPC) fails immediately with zero retries
// and an actionable localized reason instead of looping through backoff retries and reporting start_gave_up.
func TestInboxAgentStartLauncherIncompatibleFailsFastWithoutRetry(t *testing.T) {
	t.Run("manager fail-fast on inherited incompatible launcher", func(t *testing.T) {
		h := agentHub(t)
		h.enableTwin()
		h.f.mu.Lock()
		h.f.zshrc = map[string][]proto.Launcher{
			"server": {
				{Name: "claude", Source: "zshrc", Agent: "claude"},
				{Name: "agy", Source: "agy", Agent: "agy", Assistant: true, BuiltinCompanion: true, InboxPolicy: false},
			},
		}
		h.f.mu.Unlock()
		setModel(t, h.Service, "agent.new", ModelBinding{Provider: "launcher.agy"})
		it := actionItem("x-incompat-mgr", time.Now())
		it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
		h.Service.inbox.look().Items()[it.ID] = it
		h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
		want := i18n.T(h.Service.lang(context.Background()), "assistant-inbox_agent.launcher_incompatible")
		if it.Agent.State != AgentFailed || it.Agent.Attempts != 1 || it.Agent.RetryAfter != nil || it.Agent.Error != want {
			t.Fatalf("agent = %+v, want failed attempts=1 retryAfter=nil error=%q", it.Agent, want)
		}
		if h.f.sent() != 0 {
			t.Fatalf("manager sent %d RPCs to node for incompatible launcher", h.f.sent())
		}
	})

	t.Run("node CodeLauncherIncompatible refusal fails without retry", func(t *testing.T) {
		h := agentHub(t)
		h.enableTwin()
		h.f.failAssistant = &rpc.Error{Code: proto.CodeLauncherIncompatible, Message: "inbox handling requires compatible launcher"}
		it := actionItem("x-incompat-node", time.Now())
		it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "t"}
		h.Service.inbox.look().Items()[it.ID] = it
		h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
		want := i18n.T(h.Service.lang(context.Background()), "assistant-inbox_agent.launcher_incompatible")
		if it.Agent.State != AgentFailed || it.Agent.Attempts != 1 || it.Agent.RetryAfter != nil || it.Agent.Error != want {
			t.Fatalf("agent = %+v, want failed attempts=1 retryAfter=nil error=%q", it.Agent, want)
		}
	})
}

// A queued item's agent is the assistant's own conversation, named after the item, on the inbox agent's model and the
// assistant's machine; the hub learns it is the AI twin's from the next snapshot.
func TestInboxAgentStarts(t *testing.T) {
	h := agentHub(t)
	h.enableTwin()
	it := actionItem("x", time.Now())
	it.Agent = &record.InboxAgent{State: record.AgentQueued, Task: "查 1013 是否合入"}
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.startInboxAgents(context.Background(), InboxAgentConfig{Enabled: true})
	if it.Agent.State != record.AgentRunning || it.Agent.MachineID != "server" || it.Agent.SessionID == "" {
		t.Fatalf("agent = %+v", it.Agent)
	}
	send := h.f.lastSend(t)
	if !strings.Contains(send["text"].(string), "查 1013 是否合入") {
		t.Fatalf("the first message: %v", send)
	}
	snap := h.f.lastSnapshot()
	if snap.Inbox == nil || len(snap.Inbox.Agents) != 1 || snap.Inbox.Agents[0].SessionID != it.Agent.SessionID {
		t.Fatalf("the snapshot's inbox: %+v", snap.Inbox)
	}
	// Named after its item from the start (#3264), not after its first turn by the model.
	by, _ := h.Service.titleOf(it.Agent.SessionID)
	view, _ := h.Service.cachedConversationTitle(it.Agent.SessionID)
	if by != titleByInbox || !strings.Contains(view.Title(), " | 收件箱 | ") {
		t.Fatalf("the AI 分身's conversation's title: by=%q title=%q", by, view.Title())
	}
}

func TestInboxAgentPrompt(t *testing.T) {
	it := actionItem("x", time.Now())
	it.Title = `群 "A" <b>`
	it.Agent = &record.InboxAgent{Task: "查 1013 是否合入"}
	p := newInbox().inboxAgentPrompt(it, "小明", nil)
	for _, want := range []string{`title="飞书 · 群 &quot;A&quot; &lt;b&gt;"`, "飞书会话 id：f1", "查 1013 是否合入",
		"inbox_suggest", "张三：1013 合了吗？", "小明", "事件 x"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
}

// TestInboxModelsLive runs models 1 and 2 on a sample item against a real gateway:
// PERSONA_LIVE_AI='{"base_url":"…","api_key_file":"…","model":"…"}' go test -run InboxModelsLive -v ./internal/assistant
func TestInboxModelsLive(t *testing.T) {
	raw := os.Getenv("PERSONA_LIVE_AI")
	if raw == "" {
		t.Skip("PERSONA_LIVE_AI not set")
	}
	var cfg ai.Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	h := agentHub(t)
	h.in.model = ai.New(cfg)
	it := &record.InboxItem{ID: "x", Kind: KindDM, Last: "12", UpdatedAt: time.Now(), Lark: &InboxLark{FeedID: "f1"},
		Context: "张三（10:02）：你那边 codex 的改动合进 1013 分支了吗？今天下午要封版，合了的话把 MR 发我一下"}
	h.Service.inbox.look().Items()[it.ID] = it
	start := time.Now()
	if !h.Service.triageOne(context.Background(), it) || it.Reason == "按规则" {
		t.Fatalf("triage failed: %+v", it)
	}
	t.Logf("model 1 (%s): tier=%s summary=%q reason=%q", time.Since(start).Round(time.Millisecond), it.Tier, it.Summary, it.Reason)
	if it.Tier != record.TierAction {
		t.Fatalf("tier = %s", it.Tier)
	}
}

// An item about one of the user's tasks (docs/assistant/unified-entry.md): the judge sees the tasks and links the item; the AI
// twin is told the task's progress; its draft puts a card into the task's conversation.
func TestInboxItemAboutATask(t *testing.T) {
	ctx := context.Background()
	s, f := newTaskService(t)
	in := newFakeInbox()
	f.inbox, in.svc = in, s
	h := &inboxHub{Service: s, f: f, in: in}
	h.Service.inboxReady(ctx)
	todo := startedTask(t, s, f)
	model, calls := captureModel(t, `{"handle":true,"task":"回复修复进度","reason":"问进度","task_id":"`+todo.ID+`","evidence":"修登录崩溃"}`)
	in.setModel(model)
	it := actionItem("lark:f1:12", time.Now())
	it.Title, it.Sender, it.Preview, it.Source, it.AccountName = "客户端发版群", "陈晓", "登录那个崩溃今天能修好吗？", "lark", "飞书"
	h.Service.inbox.Hold() // the started task's snapshot reads the inbox meanwhile
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.Release()
	it.Agent = &record.InboxAgent{State: record.AgentQueued}
	if !h.Service.linkTask(ctx, it, h.Service.activeTasks(ctx)) {
		t.Fatal("not linked")
	}
	if c := onlyJudgeCall(t, calls()); !strings.Contains(c.User, todo.ID+"：修登录崩溃") {
		t.Fatalf("the judge was not shown the task:\n%s", c.User)
	}
	if it.Agent == nil || it.Agent.TodoID != "" {
		t.Fatalf("unconfirmed judge polluted TodoID: agent = %+v", it.Agent)
	}
	linked := &prompts.InboxTask{ID: todo.ID, Title: "修登录崩溃", State: "在做", Last: "测试通过"}
	if p := h.Service.inbox.inboxAgentPromptFor(it, "示例用户", nil, linked, 1, time.UTC); !strings.Contains(p, "正在做的任务「修登录崩溃」") || !strings.Contains(p, "测试通过") {
		t.Fatalf("the agent is not told the task:\n%s", p)
	}

	// A task id it was not shown is not taken.
	model2, _ := captureModel(t, `{"handle":true,"task":"x","reason":"r","task_id":"todo_made_up"}`)
	in.setModel(model2)
	other := actionItem("lark:f2:12", time.Now())
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[other.ID] = other
	h.Service.inbox.Release()
	other.Agent = &record.InboxAgent{State: record.AgentQueued}
	h.Service.linkTask(ctx, other, h.Service.activeTasks(ctx))
	if other.Agent == nil || other.Agent.TodoID != "" {
		t.Fatalf("made-up task linked: %+v", other.Agent)
	}

	// The draft: once the task link is confirmed, the card goes into the task's conversation.
	it.Agent.TodoID = todo.ID
	it.Agent.State, it.Agent.SessionID = record.AgentRunning, "s_agent"
	if out, err := runTool(s, "s_agent", "inbox_draft", map[string]any{"text": "测试已经过了，十点前提 PR"}); err != nil || !strings.Contains(out, "in the user's inbox") {
		t.Fatalf("inbox_draft: %s %v", out, err)
	}
	var cards []assistantwire.FeedItem // its messages (the task's plan and card are there too)
	for _, fi := range s.tasks.memory.Since(&s.tasks.planBook, "conv1", time.Time{}) {
		if fi.Kind == feedMessage {
			cards = append(cards, fi)
		}
	}
	if len(cards) != 1 || cards[0].Ref != it.ID {
		t.Fatalf("cards = %+v", cards)
	}
	var mb MessageCard
	_ = json.Unmarshal(cards[0].Body, &mb)
	if mb.TodoID != todo.ID || mb.Draft != "测试已经过了，十点前提 PR" || mb.Sender != "陈晓" || mb.Chat != "客户端发版群" {
		t.Fatalf("card = %+v", mb)
	}
}

// The AI twin's first message names the knowledge directory the hub keeps (PERSONA_HOME, kb_dir), not the default
// ~/.persona/data, where it points at the chat's background.
func TestInboxAgentPromptNamesTheKnowledgeDir(t *testing.T) {
	ctx := context.Background()
	h, e := newInboxHubKB(t)
	h.enableTwin()
	if err := h.Service.inboxReady(ctx); err != nil {
		t.Fatal(err)
	}
	waitNeedsYouIdle(t, h.Service)
	goldenKB(t, e)
	dir := h.Service.knowledge.Dir()
	if dir == "" || strings.Contains(dir, ".persona") {
		t.Fatalf("the test needs a custom knowledge directory: %q", dir)
	}
	it := *goldenItems(t)["mention"]
	it.Agent = &record.InboxAgent{State: record.AgentQueued}
	h.Service.inbox.look().Items()[it.ID] = &it
	h.Service.startInboxAgents(ctx, InboxAgentConfig{Enabled: true})
	if it.Agent.SessionID == "" {
		t.Fatalf("the agent did not start: %+v", it.Agent)
	}
	text := h.f.lastSend(t)["text"].(string)
	if !strings.Contains(text, "## 知识库里的背景") {
		t.Fatalf("the first message has the knowledge base's part: %q", text)
	}
	if strings.Contains(text, "~/.persona/data") || !strings.Contains(text, "## 知识库里的背景（"+dir+"）") {
		t.Fatalf("the heading should name %s: %q", dir, text)
	}
}

// A pass asked for while one runs is run after it, not dropped: every caller is an event, and nothing else would come
// back for what it queued (a new message for an event's conversation waited for the next event). Still one pass at a
// time, and the calls made meanwhile are one more pass, not one each.
func TestInboxPassAskedDuringOneRunsAfterIt(t *testing.T) {
	h := agentHub(t)
	h.setConfig(func(c *assistantwire.InboxConfig) { c.Agent.Enabled = true })
	ctx := context.Background()
	var passes, running, overlap atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	h.Service.inbox.passHook = func() {
		if running.Add(1) > 1 {
			overlap.Add(1)
		}
		defer running.Add(-1)
		if passes.Add(1) == 1 {
			close(started)
			<-release // the first pass is held open
		}
	}
	h.Service.handInbox(ctx)
	<-started
	h.Service.handInbox(ctx) // while it runs: not dropped
	h.Service.handInbox(ctx)
	close(release)
	deadline := time.Now().Add(3 * time.Second)
	for passes.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // a third pass would have started by now
	if n := passes.Load(); n != 2 || overlap.Load() != 0 {
		t.Fatalf("%d passes (%d overlapping), want 2 one after the other", n, overlap.Load())
	}
	// Idle again: a call runs a pass of its own.
	h.Service.handInbox(ctx)
	for passes.Load() < 3 && time.Now().Before(deadline.Add(3*time.Second)) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := passes.Load(); n != 3 {
		t.Fatalf("a call after the passes ended ran %d", n-2)
	}
}
