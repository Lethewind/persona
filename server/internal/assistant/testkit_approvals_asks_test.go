package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// Test helpers of the approvals_asks tests that tests in other files also use. A testkit_*_test.go file
// holds helpers only (no Test, Benchmark, Fuzz or Example functions) and carries no shard
// build tag, so every shard build of this package compiles it.

func answerOutboundSettingsCard(s *Service, id string, owner bool, answer string) *httptest.ResponseRecorder {
	ctx := context.Background()
	if owner {
		ctx = devicewire.WithOwnerAnswer(ctx)
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/interactions/"+id+"/resolve", strings.NewReader(answer))
	w := httptest.NewRecorder()
	s.fleetHandler(s).ServeHTTP(w, r)
	return w
}

// answerEnded reports whether err answers an owner answer as want: no error for "", else the 410 code (#35410) of
// an approval that ended without applying (approval_stale, approval_not_applied, approval_cancelled).
func answerEnded(err error, want string) bool {
	var ended *answeredJustNow
	return want == "" && err == nil || want != "" && errors.As(err, &ended) && ended.code == want
}

type preparedTestResult struct {
	out approvalops.Outcome
	err error
}

func preparedTestConversation(ft *fleetTest) {
	sess := proto.Session{MachineID: "mac", SessionID: "s1", Assistant: true,
		Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle}
	ft.f.setSessions("mac", sess)
	ft.d.setSessions("mac", []proto.Session{sess})
	ft.f.mu.Lock()
	if ft.f.known == nil {
		ft.f.known = map[string]bool{}
	}
	ft.f.known["s1"] = true // the listed conversation also accepts resume_only delivery
	ft.f.mu.Unlock()
}

func startPreparedTest(t *testing.T, ft *fleetTest, id, replacement string, apply func(context.Context, proto.Resolution) (string, error)) <-chan preparedTestResult {
	t.Helper()
	if apply == nil {
		apply = func(context.Context, proto.Resolution) (string, error) { return "applied", nil }
	}
	ix := proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission,
		ToolName: "persona_settings", Summary: "Change the example setting", ExpiresAt: time.Now().Add(time.Hour)}
	done := make(chan preparedTestResult, 1)
	go func() {
		out, err := ft.s.waitPreparedCard(context.Background(), ix, approvalops.Operation{Replacement: replacement, Apply: apply})
		done <- preparedTestResult{out: out, err: err}
	}()
	ft.waitPending(1)
	t.Cleanup(func() {
		ft.s.fleet.mu.Lock()
		p := ft.s.fleet.interactions[id]
		ft.s.fleet.mu.Unlock()
		if p != nil {
			ft.s.endPrepared(p, "cancelled", "test cleanup")
		}
	})
	return done
}

func awaitPreparedTest(t *testing.T, done <-chan preparedTestResult) preparedTestResult {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("the original prepared tool call did not return")
		return preparedTestResult{}
	}
}

func ownerQuestionSends(ft *fleetTest) []map[string]any {
	ft.f.mu.Lock()
	defer ft.f.mu.Unlock()
	out := make([]map[string]any, len(ft.f.sentOnce))
	copy(out, ft.f.sentOnce)
	return out
}

func waitApprovalResult(t *testing.T, ft *fleetTest, id string) string {
	t.Helper()
	return waitFakeApprovalResult(t, ft.f, id)
}

func waitFakeApprovalResult(t *testing.T, f *fakeHub, id string) string {
	t.Helper()
	var result string
	waitFor(t, "approval "+id+" terminal result", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		var found []string
		for _, p := range f.sends {
			text, _ := p["text"].(string)
			if strings.Contains(text, "Approval "+id+" ") {
				found = append(found, text)
			}
		}
		if len(found) > 1 {
			t.Fatalf("approval %s delivered %d terminal results: %q", id, len(found), found)
		}
		if len(found) == 1 {
			result = found[0]
			return true
		}
		return false
	})
	return result
}

type detachedTestResult struct {
	res proto.Resolution
	err error
}

// settingWriteFail is m whose writes of setting failKey fail (errors.New(msg)) while the flag is set.
func settingWriteFail(m *fleetMem, failKey, msg string) (*fleetOver, *atomic.Bool) {
	fail := new(atomic.Bool)
	return &fleetOver{fleetMem: m, putSetting: func(ctx context.Context, key string, value any) error {
		if key == failKey && fail.Load() {
			return errors.New(msg)
		}
		return m.PutSetting(ctx, key, value)
	}}, fail
}

// Detached transport fixtures exercise owner-only approval; internal command
// routing has separate source and supervisor lifecycle regressions.
func detachedTestCard(id string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: "s1", Cwd: "/home/u/.persona/assistant",
		ExecutionCwd: "/home/u/.persona/assistant", Kind: proto.IxPermission, OutwardWrite: true,
		ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"printf approved"}`), Detachable: true, Resumable: true,
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

func startDetachedTest(t *testing.T, ft *fleetTest, ix proto.Interaction) <-chan detachedTestResult {
	t.Helper()
	done := make(chan detachedTestResult, 1)
	go func() {
		res, err := ft.s.nodeInteraction(context.Background(), ix)
		done <- detachedTestResult{res: res, err: err}
	}()
	ft.waitPending(1)
	return done
}

func awaitDetachedTest(t *testing.T, done <-chan detachedTestResult) detachedTestResult {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(5 * time.Second):
		t.Fatal("the detached command call did not return")
		return detachedTestResult{}
	}
}

const mirrorTestAssistantDir = "/home/u/.persona/assistant"

func newMirrorFleetTest(t *testing.T) *fleetTest {
	t.Helper()
	ft := newFleetTest(t)
	ft.f.mu.Lock()
	ft.f.hello.ApprovalMirrors = true
	ft.f.mu.Unlock()
	setSettings(t, ft.s, func(v *Settings) {
		v.MachineID, v.Main, v.MainMachineID = "mac", "main", "mac"
	})
	ft.sessions("mac",
		proto.Session{SessionID: "main", Cwd: mirrorTestAssistantDir, Assistant: true},
		proto.Session{SessionID: "side", Cwd: mirrorTestAssistantDir, Assistant: true},
		proto.Session{SessionID: "agent", Cwd: "/work/example", Agent: "claude"},
		proto.Session{SessionID: "health", Cwd: "/home/u/.persona/health"},
	)
	return ft
}

func mirrorTestCard(id string) proto.Interaction {
	ix := resumable(id)
	ix.SessionID = "side"
	ix.Cwd = mirrorTestAssistantDir
	ix.SessionTitle = "Originating conversation"
	ix.ToolName = "Bash"
	ix.ToolInput = json.RawMessage(`{"command":"printf ok"}`)
	ix.WriteOperation = true // a command-gate write fixture, not an unknown Bash confirmation
	return ix
}

func startPreparedInteraction(t *testing.T, ft *fleetTest, ix proto.Interaction, op approvalops.Operation) <-chan preparedTestResult {
	t.Helper()
	if ix.ExpiresAt.IsZero() {
		ix.ExpiresAt = time.Now().Add(time.Hour)
	}
	if op.Apply == nil {
		op.Apply = func(context.Context, proto.Resolution) (string, error) { return "applied", nil }
	}
	done := make(chan preparedTestResult, 1)
	go func() {
		out, err := ft.s.waitPreparedCard(context.Background(), ix, op)
		done <- preparedTestResult{out: out, err: err}
	}()
	ft.waitPending(1)
	t.Cleanup(func() {
		ft.s.fleet.mu.Lock()
		p := ft.s.fleet.interactions[ix.ID]
		ft.s.fleet.mu.Unlock()
		if p != nil {
			ft.s.endPrepared(p, "cancelled", "test cleanup")
		}
	})
	return done
}

// toldCard is the last card told to the hub (fleet.interaction) under id.
func toldCard(ft *fleetTest, id string) (proto.Interaction, int) {
	ft.f.mu.Lock()
	defer ft.f.mu.Unlock()
	var last proto.Interaction
	n := 0
	for _, e := range ft.f.told {
		if e.event != assistantwire.EventFleetInteraction {
			continue
		}
		var p assistantwire.FleetInteraction
		if json.Unmarshal(e.params, &p) == nil && p.Interaction.ID == id {
			last, n = p.Interaction, n+1
		}
	}
	return last, n
}

const askLaterArgs = `{"why_owner":"priority","prior_decision":"none","new_context":"new fixture context","wait":false,"questions":[{"question":"Merge the release PR now?","header":"Merge","recommend":"Merge (Recommended)","options":[` +
	`{"label":"Merge (Recommended)","description":"CI is green"},{"label":"Wait","description":"until the review is in"}]}]}`

// askLater has c1x1x1 ask without waiting and returns the card it put up and what the tool said. The call must not
// block: it runs on the test's own goroutine.
func (e *askTodoEnv) askLater(args string) (proto.Interaction, string) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	before := map[string]bool{}
	for _, q := range e.s.pendingQuestions() {
		before[q.ID] = true
	}
	text, err := e.s.toolAskUser(ctx, "server", "c1x1x1", json.RawMessage(args))
	if err != nil {
		e.t.Fatalf("ask_user: %v", err)
	}
	for _, q := range e.s.pendingQuestions() {
		if !before[q.ID] {
			return q, text
		}
	}
	e.t.Fatal("ask_user with wait false put up no card")
	return proto.Interaction{}, ""
}

// end hands the question's card its end, as askOnPhone (or a hub that keeps the cards) does.
func (e *askTodoEnv) end(id, answer string) error {
	_, err := e.s.Action(context.Background(), Action{Op: "answer", InteractionID: id, Answer: json.RawMessage(answer)})
	return err
}

func (e *askTodoEnv) mustEnd(id, answer string) {
	e.t.Helper()
	if err := e.end(id, answer); err != nil {
		e.t.Fatal(err)
	}
}

// askLater has s1 ask without waiting on s and waits until its card is on the queue.
func (a *askRig) askLater(t *testing.T, s *Service, input string) proto.Interaction {
	t.Helper()
	args := strings.Replace(input, `{"why_owner"`, `{"wait":false,"why_owner"`, 1)
	if _, err := s.toolAskUser(context.Background(), "mac", "s1", json.RawMessage(args)); err != nil {
		t.Fatal(err)
	}
	var ix proto.Interaction
	waitFor(t, "the card on the queue", func() bool {
		for _, q := range s.pendingQuestions() {
			if _, up := s.pendingIx(q.ID); up {
				ix = q
				return true
			}
		}
		return false
	})
	return ix
}

// heldBySupervisor reports whether card id is on its way to a supervising conversation (a route on the pending card).
func heldBySupervisor(s *Service, id string) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	return p != nil && p.route != nil
}

func cardsToOwner(t *testing.T, s *Service, on bool) {
	t.Helper()
	setSettings(t, s, func(v *Settings) {
		v.AgentCardSupervision = ""
		v.AgentCardsToOwner = &on
	})
}

func releaseAfter(t *testing.T, d time.Duration) {
	t.Helper()
	old := askReleaseAfter
	askReleaseAfter = d
	t.Cleanup(func() { askReleaseAfter = old })
}

// goroutineStacks is every goroutine's stack (runtime.Stack), the calling goroutine's first.
func goroutineStacks() []string {
	buf := make([]byte, 1<<16)
	for {
		if n := runtime.Stack(buf, true); n < len(buf) {
			return strings.Split(string(buf[:n]), "\n\n")
		}
		buf = make([]byte, 2*len(buf))
	}
}

// goroutineID is the id a goroutine's stack starts with ("goroutine 7 [running]:").
func goroutineID(stack string) string {
	id, _, _ := strings.Cut(strings.TrimPrefix(stack, "goroutine "), " ")
	return id
}

// commandScreen is the terminal dialog Claude Code asked on its own screen in the case this follows (11-23): a command
// approval with a warning and a countdown, which no PermissionRequest hook sees and bypassPermissions does not skip.
func commandScreen(id, session string) proto.Interaction {
	ix := askQuestion(id, session)
	ix.Kind, ix.Questions = proto.IxScreen, nil
	ix.Dialog = &screen.Dialog{Question: "Do you want to proceed?", Command: "rmdir ~/work/pext && echo removed",
		Warning:        "Dangerous rmdir operation on working directory or its ancestor",
		Deadline:       "Claude Code will automatically block this request in 1:29, to avoid holding up an unattended session",
		DeadlineAction: screen.DeadlineDeny, Rev: "r1",
		Options: []screen.Option{{Key: "1", Label: "Yes", Keys: []string{"1"}}, {Key: "2", Label: "No", Keys: []string{"2"}}}}
	return ix
}

// assistantHome is where the node's sessions are the assistant's conversations.
const assistantHome = "/home/u/.persona/assistant"

// routeEnv is a manager with one task, "修登录崩溃", handed out by leader conversation lead1 (unless leaders is false: then
// the main conversation conv1 supervises it and no leader is configured), its agents s1 and s2 on mac.
type routeEnv struct {
	*fleetTest
	todo        Todo
	agents      []proto.Session // mac's sessions
	raiseCtx    context.Context
	raiseCancel context.CancelFunc
	raiseWG     sync.WaitGroup
}

func newRouteEnv(t *testing.T, st Store, leaders bool) *routeEnv {
	t.Helper()
	return newRouteEnvWith(t, st, leaders, nil)
}

func newRouteEnvWithAgentDirs(t *testing.T, st Store, leaders bool, agentDirs *memAgentDirs) *routeEnv {
	t.Helper()
	return newRouteEnvBuilt(t, st, leaders, nil, agentDirs)
}

// newRouteEnvWith is newRouteEnv with server's first session list (conv1, lead1) changed by server before anything
// reads it: a background sessions pass can read the list, then act on it after the test has moved on (#18868).
func newRouteEnvWith(t *testing.T, st Store, leaders bool, server func(convs []proto.Session)) *routeEnv {
	t.Helper()
	return newRouteEnvBuilt(t, st, leaders, server, nil)
}

func newRouteEnvBuilt(t *testing.T, st Store, leaders bool, server func(convs []proto.Session), agentDirs *memAgentDirs) *routeEnv {
	t.Helper()
	old := askHoldFor
	t.Cleanup(func() { askHoldFor = old }) // after the fleet drains below (Cleanup is LIFO), never beside a late digest
	var ft *fleetTest
	if st == nil {
		ft = newFleetTest(t)
		if agentDirs != nil {
			ft.s.agentDirs = agentDirs
		}
	} else {
		var mutate func(*Options)
		if agentDirs != nil {
			mutate = func(o *Options) { o.AgentDirs = agentDirs }
		}
		ft = newFleetTestOn(t, st, mutate)
	}
	if agentDirs != nil {
		agentDirs.bind(ft.s)
	}
	s, f := ft.s, ft.f
	shortSupervise(t, s)
	stopHolds(t, s)
	noDirectionsTimers(s)
	askHoldFor = time.Hour // tests move cards up by hand (askTick)
	ctx := context.Background()
	f.hello.Assistant.MachineID = "server"
	f.known["conv1"], f.known["lead1"] = true, true
	ft.d.add("server", "Server")
	convs := []proto.Session{{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle}}
	if server != nil {
		server(convs)
	}
	ft.listed("server", convs...)
	agents := []proto.Session{
		{SessionID: "worker-1", MachineID: "mac", Title: "修登录", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()},
		{SessionID: "worker-2", MachineID: "mac", Title: "补测试", Cwd: "/code/app", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()}}
	ft.listed("mac", agents...)
	supervisor := "conv1"
	setSettings(t, s, func(v *Settings) {
		v.Main, v.MachineID = "conv1", "server"
		// Exercise the full supervisor routing paths (leader, side and standalone Agents);
		// ask_owner_test.go clears this field to verify the production default (main_only).
		v.AgentCardSupervision = agentCardSupervisionAll
		if leaders {
			v.Leaders, supervisor = []string{"lead1"}, "lead1"
		} else {
			off := false
			v.MainTasksQuiet = &off // its card is pushed, as any non-quiet task's
		}
	})
	todo, err := s.createTodo(ctx, "修登录崩溃", "iPad 横屏时登录页崩溃", supervisor, "")
	if err != nil {
		t.Fatal(err)
	}
	s.superviseTodo(ctx, todo.ID, supervisor, []string{"PR 合并到 main"}, 30)
	for _, a := range agents {
		if err := s.linkTodoAgent(ctx, todo.ID, "mac", a.SessionID, a.Title, a.Cwd, "claude"); err != nil {
			t.Fatal(err)
		}
	}
	raiseCtx, raiseCancel := context.WithCancel(context.Background())
	env := &routeEnv{fleetTest: ft, todo: todoNow(s, todo.ID), agents: agents, raiseCtx: raiseCtx, raiseCancel: raiseCancel}
	t.Cleanup(func() {
		env.raiseCancel()
		env.raiseWG.Wait()
		s.fleet.mu.Lock()
		for _, p := range s.fleet.interactions {
			if p.orphaned != nil {
				p.orphaned.Stop()
				p.orphaned = nil
			}
		}
		s.fleet.mu.Unlock()
		waitAnsweredCardHooks(t, s)
	})
	return env
}

func askQuestion(id, session string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxQuestion,
		Questions: []proto.Question{{Question: "用哪个分支？", Options: []proto.QuestionOption{{Label: "main"}, {Label: "feat/x"}}}},
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

func askPermission(id, session string) proto.Interaction {
	return proto.Interaction{ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: []byte(`{"command":"git push origin feat/x"}`), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour).UTC()}
}

// raise asks ix as a hook would; the channel has its answer once it has one. It waits for registration and
// announcement to finish (or an early return) so callers see the settled initial route before asserting or exiting.
func (e *routeEnv) raise(ix proto.Interaction) <-chan proto.Resolution {
	e.t.Helper()
	out := make(chan proto.Resolution, 1)
	ready := make(chan struct{})
	done := make(chan struct{})
	ctx := e.raiseCtx
	if ctx == nil {
		ctx = context.Background()
	}
	e.raiseWG.Add(1)
	go func() {
		defer e.raiseWG.Done()
		defer close(done)
		res, _ := e.s.waitInteractionReady(ctx, ix, nil, ready)
		out <- res
	}()
	select {
	case <-ready:
	case <-done:
	case <-time.After(5 * time.Second):
		e.t.Fatalf("timed out waiting for card %s", ix.ID)
	}
	return out
}

func (e *routeEnv) waitPendingID(id string) {
	e.t.Helper()
	waitFor(e.t, "card "+id, func() bool { _, ok := e.s.pendingIx(id); return ok })
}

// pushesOf counts the pushes of the cards ids.
func (e *routeEnv) pushesOf(ids ...string) int {
	n := 0
	for _, p := range e.f.pushed() {
		for _, id := range ids {
			if p.Interaction != nil && p.Interaction.ID == id {
				n++
			}
		}
	}
	return n
}

// shown is the card id as the apps were told of it last, and whether they were told of it at all: a waitFor check
// asks this one, as a card not shown yet is "not yet" there, not a failure (#4407).
func (e *routeEnv) shown(id string) (proto.Interaction, bool) {
	df := &delegateFleet{fleetTest: e.fleetTest}
	list := df.shownAs(id)
	if len(list) == 0 {
		return proto.Interaction{}, false
	}
	return list[len(list)-1], true
}

// lastShown is the card id as the apps were told of it last, for a card that must have been shown by now.
func (e *routeEnv) lastShown(id string) proto.Interaction {
	e.t.Helper()
	ix, ok := e.shown(id)
	if !ok {
		e.t.Fatalf("card %s was never shown", id)
	}
	return ix
}

// noticeWith waits for a message into conversation to that says want, and answers it.
func (e *routeEnv) noticeWith(to, want string) string {
	e.t.Helper()
	var got string
	waitFor(e.t, to+" told "+want, func() bool {
		for _, n := range e.f.noticesTo(to) {
			if strings.Contains(n, want) {
				got = n
				return true
			}
		}
		return false
	})
	return got
}

// settleService waits until s's supervision messages due have gone out. Taking the digest lock for each observation
// covers restoration as well as delivery and closes the window where a finishing delivery arms its retry.
func settleService(t *testing.T, s *Service) {
	t.Helper()
	b := &s.supervise
	waitFor(t, "the supervision messages due to go out", func() bool {
		b.digestMu.Lock()
		defer b.digestMu.Unlock()
		b.mu.Lock()
		defer b.mu.Unlock()
		return len(b.pending) == 0 && b.timer == nil
	})
}

// settle is settleService for e's own manager.
func (e *routeEnv) settle() {
	e.t.Helper()
	settleService(e.t, e.s)
}

// noDirectionsTimers keeps s's directions comparisons from running at all: they are timers of their own, and one left armed
// past its test logs through that test's T (a database already closed) after it ended. The route tests do not read
// what they compare.
func noDirectionsTimers(s *Service) {
	s.directions.after = func(time.Duration, func()) {}
	s.dtree.after = func(time.Duration, func()) {}
}

// supervisorState says what the apps see the two assistant conversations in: the main conversation and the leader in
// their statuses (working while on a turn).
func (e *routeEnv) supervisorState(main, lead string) {
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: main},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: lead}}
	e.listed("server", convs...)
}

const askUserArgs = `{"why_owner":"priority","prior_decision":"none","new_context":"new fixture context","questions":[{"question":"Push it to beta?","recommend":"Yes","options":[{"label":"Yes"},{"label":"No"}]}]}`

// askRig is a manager with the Lark bot paired and its interaction history kept (fleetMem), as nudgeRig sets up
// the rest. closed() is what the bot's card updates said so far.
type askRig struct {
	*nudgeRig
	s      *Service
	mem    *fleetMem
	closed func() string
}

func newAskRig(t *testing.T) *askRig {
	t.Helper()
	r := newNudgeRig(t)
	mem := newFleetMem()
	s := withSettings(t, r.f, New(Options{Hub: r.f, Store: func() Store { return mem }, Logf: testLogf(t), Devices: hookDevs(r.d, r)}))
	s.fleet.interactions = map[string]*pending{}
	s.setLarkNow(func() time.Time { return r.now })
	var mu sync.Mutex
	updates := []string{}
	r.f.answerApp(AppFeishu, FeishuUpdateCard, func(p json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		updates = append(updates, string(p))
		return map[string]any{}, nil
	})
	return &askRig{nudgeRig: r, s: s, mem: mem, closed: func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(updates, "\n")
	}}
}

// ask has the conversation ask with ask_user and waits until its card is on the queue, with its Lark card posted in
// the owner's DM (the bot's record is kept as postInteractionCard would). The result of the tool call comes on done.
func (a *askRig) ask(t *testing.T) (ix proto.Interaction, done chan string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan string, 1)
	t.Cleanup(cancel)
	go func() {
		text, err := a.s.toolAskUser(ctx, "mac", "s1", json.RawMessage(askUserArgs))
		if err != nil {
			text = "error: " + err.Error()
		}
		done <- text
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if qs := a.s.pendingQuestions(); len(qs) == 1 {
			ix = qs[0]
			if _, up := a.s.pendingIx(ix.ID); up {
				keepChatCard(a.s, ix.ID, &botCard{MessageID: "om_" + ix.ID, Thread: "om_run", Ix: ix, At: a.now})
				return ix, done
			}
		}
		time.Sleep(time.Millisecond) // sleep-ok: poll interval of a deadline loop; moved unchanged from ask_user_expiry_test.go (#22704)
	}
	t.Fatal("ask_user put up no card on the queue")
	return ix, done
}

func (a *askRig) result(t *testing.T, done chan string) string {
	t.Helper()
	select {
	case text := <-done:
		return text
	case <-time.After(5 * time.Second):
		t.Fatal("the ask_user call did not return")
		return ""
	}
}

// Use existing send/watch entry points and JSON, not new production symbols:
// restoring the base implementation still compiles and fails these assertions.
type outwardReceipt struct {
	Reply struct {
		ID     string
		Topic  string
		URL    string
		Text   string
		TodoID string `json:"todo_id"`
	}
	Promise     bool
	PreparedAt  time.Time `json:"prepared_at"`
	SentAt      time.Time `json:"sent_at"`
	DueAt       time.Time `json:"due_at"`
	FulfilledAt time.Time `json:"fulfilled_at"`
}

func outwardReceipts(t *testing.T, st Store) []outwardReceipt {
	t.Helper()
	var out []outwardReceipt
	if _, err := st.Setting(context.Background(), "assistant.outbound_commitments", &out); err != nil {
		t.Fatal(err)
	}
	return out
}

type outboundMemoryStore struct {
	*inboxMemStore
	auditMu      sync.Mutex
	audit        []db.SentAsUser
	failAudit    bool
	failOutcome  bool
	claims       map[string]string
	identityRead chan struct{}
	afterRecord  func() error // runs after RecordSentAsUser records a row, outside auditMu; its error fails the call
}

func (st *outboundMemoryStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	found, err := st.inboxMemStore.Setting(ctx, key, out)
	if key == outboundIdentityKey && st.identityRead != nil {
		select {
		case st.identityRead <- struct{}{}:
		default:
		}
	}
	return found, err
}

func (st *outboundMemoryStore) ClaimSend(_ context.Context, id, _, _ string) (string, error) {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.claims == nil {
		st.claims = map[string]string{}
	}
	before := st.claims[id]
	if before == "" {
		st.claims[id] = "sending"
	}
	return before, nil
}

func (st *outboundMemoryStore) SendState(_ context.Context, id string) (string, error) {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.claims == nil {
		return "", nil
	}
	return st.claims[id], nil
}

func (st *outboundMemoryStore) SettleSend(_ context.Context, id, state string) error {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.claims == nil {
		st.claims = map[string]string{}
	}
	if state == "" {
		delete(st.claims, id)
		return nil
	}
	st.claims[id] = state
	return nil
}

func (st *outboundMemoryStore) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	var before StandingAuthorizations
	_, err := st.Setting(ctx, key, &before)
	if err != nil || before.Revision != revision {
		return false, err
	}
	return true, st.PutSetting(ctx, key, value)
}

func (st *outboundMemoryStore) RecordSentAsUser(_ context.Context, row db.SentAsUser) (id int64, err error) {
	defer func() {
		if err == nil && st.afterRecord != nil {
			err = st.afterRecord()
		}
	}()
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.failAudit {
		return 0, errors.New("audit unavailable")
	}
	row.ID = int64(len(st.audit) + 1)
	st.audit = append(st.audit, row)
	return row.ID, nil
}

func (st *outboundMemoryStore) SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error {
	return st.SetSentAsUserResult(ctx, id, outcome, "")
}

func (st *outboundMemoryStore) SetSentAsUserResult(ctx context.Context, id int64, outcome, messageRef string) error {
	return st.SetSentAsUserSettlement(ctx, id, outcome, messageRef, "", nil)
}

func (st *outboundMemoryStore) SetSentAsUserSettlement(_ context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) error {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	if st.failOutcome {
		return errors.New("outcome write failed")
	}
	through := map[string]any{}
	_ = json.Unmarshal(st.audit[id-1].LetThrough, &through)
	wasPending := through["outcome"] == nil || through["outcome"] == "" || through["outcome"] == "pending"
	through["outcome"] = outcome
	st.audit[id-1].LetThrough, _ = json.Marshal(through)
	if ref := proto.CleanMessageRef(messageRef); ref != "" && st.audit[id-1].MessageRef == "" {
		st.audit[id-1].MessageRef = ref
	}
	if act := strings.TrimSpace(action); act != "" && wasPending {
		st.audit[id-1].Action = act
	}
	if len(targetMerge) > 0 {
		existing := map[string]string{}
		_ = json.Unmarshal(st.audit[id-1].Target, &existing)
		merged := map[string]string{}
		for k, v := range targetMerge {
			merged[k] = v
		}
		for k, v := range existing {
			merged[k] = v
		}
		st.audit[id-1].Target, _ = json.Marshal(merged)
	}
	return nil
}

type outboundConnector struct {
	extensionLark
	identities  []string
	fail        error
	nextRef     string
	beforeReply func()
}

func (*outboundConnector) ID() string { return "larkcli" }

func (c *outboundConnector) Reply(ctx context.Context, reply connector.InboxReply) error {
	_, err := c.ReplyRef(ctx, reply)
	return err
}

func (c *outboundConnector) ReplyRef(ctx context.Context, reply connector.InboxReply) (string, error) {
	if c.beforeReply != nil {
		c.beforeReply()
	}
	c.identities = append(c.identities, connectorwire.SendIdentity(ctx))
	if c.fail != nil {
		return "", c.fail
	}
	if err := c.extensionLark.Reply(ctx, reply); err != nil {
		return "", err
	}
	if c.nextRef != "" {
		return c.nextRef, nil
	}
	return fmt.Sprintf("om_example_sent_%d", len(c.got)), nil
}

func outboundTestHub(t *testing.T) (*inboxHub, *outboundMemoryStore, *outboundConnector, *InboxItem) {
	t.Helper()
	h, _, it := handledHub(t)
	st := &outboundMemoryStore{inboxMemStore: h.st}
	h.Service.setStore(func() Store { return st })
	c := &outboundConnector{}
	h.in.conns = []connector.Connector{c}
	it.Source, it.Lark = "larkcli", nil
	it.Connector = &InboxConnector{Thread: "larkcli:chat:oc_example_group:thread:omt_example", CanReply: true}
	return h, st, c, it
}

type stubSenderConnector struct {
	id           string
	name         string
	prepareFn    func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error)
	sendFn       func(context.Context, connector.OutboundSend) (connector.OutboundSendResult, error)
	mu           sync.Mutex
	prepareCalls int
	sent         []connector.OutboundSend
}

func (s *stubSenderConnector) ID() string { return s.id }

func (s *stubSenderConnector) Name() string { return s.name }

func (s *stubSenderConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapOutboundSend}}
}

func (s *stubSenderConnector) PrepareOutbound(ctx context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
	s.mu.Lock()
	s.prepareCalls++
	s.mu.Unlock()
	if s.prepareFn != nil {
		return s.prepareFn(ctx, req)
	}
	return connector.OutboundPrepareResult{Supported: false}, nil
}

func (s *stubSenderConnector) SendOutbound(ctx context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
	s.mu.Lock()
	s.sent = append(s.sent, req)
	s.mu.Unlock()
	if s.sendFn != nil {
		return s.sendFn(ctx, req)
	}
	return connector.OutboundSendResult{Outcome: connector.OutboundOutcomeSent}, nil
}

func (s *stubSenderConnector) sentList() []connector.OutboundSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]connector.OutboundSend(nil), s.sent...)
}

func (s *stubSenderConnector) prepares() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prepareCalls
}

// Verify connectorwire.OutboundMention helper stays aligned with prepared bindings.
var _ = connectorwire.OutboundMention{}

const outboundSettingsPath = "/api/v1/assistant/outbound-messages"

const outboundScopeRequest = `{"revision":0,"scope":{"channel":"larkcli","target":"oc_example_group","scenario":"inbox_reply","identity":"bot"}}`

func postOutboundSettingsCard(t *testing.T, s *Service, body string) proto.Interaction {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, "POST", outboundSettingsPath, strings.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	var receipt struct {
		ID     string `json:"approval_id"`
		Status string `json:"status"`
	}
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &receipt) != nil || receipt.Status != "pending" {
		t.Fatalf("POST must return a pending receipt before any approval: %d %s", w.Code, w.Body)
	}
	card, ok := s.pendingIx(receipt.ID)
	if !ok || card.Kind != proto.IxPermission || !card.Resumable || card.CanClarify ||
		card.MachineID != "" || card.SessionID != "" || card.ExpiresAt.Sub(card.CreatedAt) <= 5*time.Minute {
		t.Fatalf("missing durable settings card: %+v", card)
	}
	t.Cleanup(func() {
		s.fleet.mu.Lock()
		defer s.fleet.mu.Unlock()
		if p := s.fleet.interactions[card.ID]; p != nil && p.orphaned != nil {
			p.orphaned.Stop()
		}
	})
	return card
}

var errQuestionWrite = errors.New("question storage unavailable")

// questionFaults are the faults of the question stores (store): failed or skipped interaction writes, and an outcome
// write held from entered until release.
type questionFaults struct {
	mu                                 sync.Mutex
	failInsert, failFinish, skipFinish bool
	entered, release                   chan struct{}
	finishCount                        int
}

// store is m with q's faults.
func (q *questionFaults) store(m *fleetMem) *fleetOver {
	return &fleetOver{fleetMem: m, insertInteraction: func(ctx context.Context, ix proto.Interaction) error {
		q.mu.Lock()
		fail := q.failInsert
		q.mu.Unlock()
		if fail {
			return errQuestionWrite
		}
		return m.InsertInteraction(ctx, ix)
	}, finishInteraction: func(ctx context.Context, id, status string, r *proto.Resolution) error {
		q.mu.Lock()
		fail, skip, entered, release := q.failFinish, q.skipFinish, q.entered, q.release
		q.entered, q.release = nil, nil
		q.finishCount++
		q.mu.Unlock()
		if entered != nil {
			close(entered)
			<-release
		}
		if fail {
			return errQuestionWrite
		}
		if skip {
			return nil
		}
		return m.FinishInteraction(ctx, id, status, r)
	}}
}

func requestTestPiece(t *testing.T, service *Service, root Todo, title string, after ...string) Todo {
	t.Helper()
	pieceTool(t, service, "conv1", "todo_create", map[string]any{"title": title, "part_of": root.ID, "after": after})
	return mustTodo(t, service, title)
}

func requestTestPlan(t *testing.T, service *Service, pieces ...Todo) *TaskPlan {
	t.Helper()
	var tasks []PlanTask
	for _, piece := range pieces {
		task := readonlyTestTask("")
		task.Machine, task.Title, task.ReuseTodo = "server", piece.Title, piece.ID
		tasks = append(tasks, task)
	}
	ctx := context.Background()
	output, err := service.toolTaskPlan(ctx, "conv1", readonlyTaskArgs(t, tasks...))
	if err != nil {
		t.Fatal(err)
	}
	if id := regexp.MustCompile(`plan_[0-9a-f]+`).FindString(output); id != "" {
		plan, err := service.loadPlan(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	return readonlyFeedPlan(t, service, "conv1")
}

func requestTestSetup(t *testing.T, env *todoEnv) Todo {
	t.Helper()
	env.f.launcherList = []proto.Launcher{{Name: "claude", Agent: "claude"}}
	setSettings(t, env.s, func(settings *Settings) { settings.Main = "conv1" })
	return env.create("Search")
}

type toolSendResult struct {
	out string
	err error
}

func startMessageSendCard(t *testing.T, s *Service, machine, session, raw string) (proto.Interaction, <-chan toolSendResult) {
	t.Helper()
	done := make(chan toolSendResult, 1)
	go func() {
		out, err := s.runTool(context.Background(), machine, session, "message_send", json.RawMessage(raw))
		done <- toolSendResult{out, err}
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("missing message_send card")
	}
	return card, done
}

// lastAudit is the last sent-as-user row the store kept, with its let_through.
func (st *outboundMemoryStore) lastAudit() (db.SentAsUser, map[string]string) {
	st.auditMu.Lock()
	defer st.auditMu.Unlock()
	var lt map[string]string
	_ = json.Unmarshal(st.audit[len(st.audit)-1].LetThrough, &lt)
	return st.audit[len(st.audit)-1], lt
}
