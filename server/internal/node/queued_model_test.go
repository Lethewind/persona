package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

const modelQueueTestPane = "w1:p1"

func TestQueuedModelRestStatuses(t *testing.T) {
	for status, want := range map[string]bool{
		proto.StatusIdle: true, proto.StatusDone: true, proto.StatusInterrupted: true,
		proto.StatusWorking: false, proto.StatusBlocked: false, proto.StatusUnknown: false,
		proto.StatusOffline: false, "needs_you": false, "starting": false, "": false,
	} {
		if got := modelAtRest(status); got != want {
			t.Errorf("modelAtRest(%q) = %v, want %v", status, got, want)
		}
	}
}

type modelQueueHost struct {
	bareHost
	agent       host.Agent
	plain, ansi string
	prompts     []string
	afterPrompt func(string)
	afterKeys   func([]string)
}

func (h *modelQueueHost) Snapshot(context.Context) (*host.Layout, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.agent.AgentStatus == proto.StatusOffline {
		return &host.Layout{}, nil
	}
	return &host.Layout{Agents: []host.Agent{h.agent}, Panes: []host.Agent{h.agent}}, nil
}

func (h *modelQueueHost) Read(_ context.Context, _ host.PaneRef, opts host.ReadOpts) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if opts.ANSI {
		return h.ansi, nil
	}
	return h.plain, nil
}

func (h *modelQueueHost) Prompt(_ context.Context, _ host.PaneRef, text string) error {
	h.mu.Lock()
	h.prompts = append(h.prompts, text)
	after := h.afterPrompt
	h.mu.Unlock()
	if after != nil {
		after(text)
	}
	return nil
}

func (h *modelQueueHost) SendText(ctx context.Context, pane host.PaneRef, text string) error {
	return h.Prompt(ctx, pane, text)
}

func (h *modelQueueHost) SendKeys(ctx context.Context, pane host.PaneRef, keys ...string) error {
	if h.afterKeys != nil {
		h.afterKeys(keys)
	}
	return h.bareHost.SendKeys(ctx, pane, keys...)
}

func (h *modelQueueHost) setScreens(plain, ansi string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.plain, h.ansi = plain, ansi
}

func (h *modelQueueHost) setStatus(status string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.agent.AgentStatus = status
}

func (h *modelQueueHost) typed() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append(slices.Clone(h.prompts), h.keys...)
}

func modelQueueFixture(t *testing.T, status string, record bool) (*Node, *modelQueueHost, func() []sessionState) {
	t.Helper()
	n, home := testNode(t)
	n.modes, n.driving = map[string]sessionModes{}, map[string]bool{}
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{}
	n.hooks = newHookTurns()
	cwd := mkdir(t, filepath.Join(home, "project"))
	f := &modelQueueHost{bareHost: bareHost{kind: host.Herdr}, agent: host.Agent{
		Agent: "claude", AgentStatus: status, AgentSession: &host.AgentSession{Kind: "id", Value: sidA},
		PaneID: modelQueueTestPane, TabID: "w1:t1", WorkspaceID: "w1", Cwd: cwd, ForegroundCwd: cwd,
	}}
	n.hosts = host.NewRegistry(f)
	f.setScreens(screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	n.setPath(sidA, writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), finishedTurn(cwd)...))
	n.hooks.Agent(sidA, os.Getpid(), procStartMark(os.Getpid()), time.Now())
	var mu sync.Mutex
	var puts []sessionState
	n.state.persist = func(_ string, state sessionState) {
		mu.Lock()
		defer mu.Unlock()
		puts = append(puts, state)
	}
	if record {
		n.state.put(sidA, sessionState{Launcher: "claude", Cwd: cwd, StartedAt: time.Now().Add(-time.Hour).UTC()})
	}
	listSessions(t, n)
	oldLook := modelLook
	modelLook = time.Millisecond
	t.Cleanup(func() { modelLook = oldLook })
	t.Cleanup(func() { n.execution().Writes().Take(sidA)() })
	return n, f, func() []sessionState {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(puts)
	}
}

func queueTestModel(t *testing.T, n *Node, model string, effort string) map[string]any {
	t.Helper()
	reply, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": model, "effort": effort, "queue": true})
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func assertPendingModel(t *testing.T, n *Node, want string) *queuedModel {
	t.Helper()
	q := n.queuedModelOf(sidA)
	if q == nil || q.Model != want || q.Error != "" {
		t.Fatalf("pending model = %+v, want %q without an error", q, want)
	}
	return q
}

func confirmModelOnScreen(t *testing.T, f *modelQueueHost, output string) {
	t.Helper()
	empty := screenFixture(t, "claude-2.1.312-empty-162.txt")
	ansi := screenFixture(t, "claude-2.1.312-empty-162.ansi")
	f.afterPrompt = func(cmd string) {
		if strings.HasPrefix(cmd, "/model ") {
			f.setScreens(empty+"\n❯ "+cmd+"\n  ⎿  "+output+"\n", ansi)
		}
	}
}

func pickTestLauncher(n *Node) {
	defer n.execution().Writes().Take(sidA)()
	n.putPendingSwitch(sidA, &proto.PendingSwitch{Launcher: "work", At: time.Now()})
}

func TestQueuedModelPickCancelAndLauncherExclusion(t *testing.T) {
	n, f, persisted := modelQueueFixture(t, proto.StatusWorking, true)
	pickTestLauncher(n)
	if reply := queueTestModel(t, n, "opus", "high"); reply["queued"] != true {
		t.Fatal(reply)
	}
	row := rowOf(t, n, sidA)
	if row.PendingSwitchValue() != nil || row.PendingModelValue() == nil || row.PendingModelValue().Effort != "high" ||
		row.Capabilities == nil || !row.Capabilities.ModelQueue {
		t.Fatalf("queued row = %+v, pending=%+v, capabilities=%+v", row, row.PendingModelValue(), row.Capabilities)
	}
	saved := persisted()
	raw, err := json.Marshal(saved[len(saved)-1])
	var restored sessionState
	if err != nil || json.Unmarshal(raw, &restored) != nil || restored.PendingModel == nil ||
		restored.PendingModel.Model != "opus" || restored.PendingModel.PID == 0 || restored.PendingSwitch != nil {
		t.Fatalf("queued record did not round trip: %s, %v", raw, err)
	}
	queueTestModel(t, n, "haiku", "")
	assertPendingModel(t, n, "haiku")
	pickTestLauncher(n)
	if n.queuedModelOf(sidA) != nil || n.pendingSwitch(sidA) == nil {
		t.Fatal("launcher pick did not replace the model queue")
	}
	queueTestModel(t, n, "opus", "")
	reply, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "cancel_queued_model": true})
	if err != nil || reply["cancelled"] != true || n.queuedModelOf(sidA) != nil {
		t.Fatalf("cancel = %v, %v", reply, err)
	}
	n.noteModel(sidA, "sonnet", n.transcriptModel(sidA))
	queueTestModel(t, n, "opus", "")
	if reply := queueTestModel(t, n, "sonnet", ""); reply["cancelled"] != true || n.queuedModelOf(sidA) != nil {
		t.Fatalf("reselecting the running model = %v", reply)
	}
	if got := f.typed(); len(got) != 0 {
		t.Fatalf("touched the working terminal: %v", got)
	}
}

func TestQueuedModelForUnrecordedSession(t *testing.T) {
	n, _, _ := modelQueueFixture(t, proto.StatusWorking, false)
	pickTestLauncher(n)
	queueTestModel(t, n, "opus", "")
	assertPendingModel(t, n, "opus")
	if _, recorded := n.state.get(sidA); recorded || n.pendingSwitch(sidA) != nil {
		t.Fatal("queuing an outside start should only replace its in-memory pick")
	}
	pickTestLauncher(n)
	if n.queuedModelOf(sidA) != nil {
		t.Fatal("launcher pick did not clear the in-memory model")
	}
}

func TestQueuedModelWithoutAProcessID(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, false)
	n.hooks.Forget(sidA)
	confirmModelOnScreen(t, f, "Set model to Opus")
	if got := queueTestModel(t, n, "opus", ""); got["queued"] != true {
		t.Fatalf("queue reply = %v", got)
	}
	if q := assertPendingModel(t, n, "opus"); q.PID != 0 {
		t.Fatalf("unexpected process ID %d", q.PID)
	}
	f.setStatus(proto.StatusInterrupted)
	rowOf(t, n, sidA)
	n.execution().Writes().Take(sidA)()
	if got := f.typed(); !slices.Equal(got, []string{"/model opus"}) || n.queuedModelOf(sidA) != nil {
		t.Fatalf("prompts = %v, pending = %+v", got, n.queuedModelOf(sidA))
	}
}

func TestQueuedModelAppliesEffortAfterModel(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	confirmModelOnScreen(t, f, "Set model to Opus")
	empty := screenFixture(t, "claude-2.1.312-empty-162.txt")
	ansi := screenFixture(t, "claude-2.1.312-empty-162.ansi")
	f.afterKeys = func(keys []string) {
		switch {
		case slices.Equal(keys, []string{"enter"}):
			f.setScreens(listPicker, ansi)
		case slices.Equal(keys, []string{"s"}):
			f.setScreens(empty+"\n  ⎿  Set effort level to high (this session only)\n", ansi)
		}
	}
	queueTestModel(t, n, "opus", "high")
	f.setStatus(proto.StatusIdle)
	rowOf(t, n, sidA)
	n.execution().Writes().Take(sidA)()
	row := rowOf(t, n, sidA)
	if row.PendingModelValue() != nil || row.Model != "opus" || row.Effort != "high" {
		t.Fatalf("queued model = %+v, model = %q, effort = %q", row.PendingModelValue(), row.Model, row.Effort)
	}
	if got := f.typed(); len(got) < 2 || !slices.Equal(got[:2], []string{"/model opus", "/effort"}) {
		t.Fatalf("commands = %v", got)
	}
}

func TestQueuedModelCancelWhileApplying(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	confirmModelOnScreen(t, f, "Set model to Opus")
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	confirm := f.afterPrompt
	f.afterPrompt = func(text string) {
		confirm(text)
		if text == "/model opus" {
			close(entered)
			<-release
		}
	}
	queueTestModel(t, n, "opus", "")
	f.setStatus(proto.StatusIdle)
	rowOf(t, n, sidA)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("idle list did not start the model change")
	}
	if q := n.queuedModelOf(sidA); q != nil {
		t.Fatalf("model was not claimed before typing: %+v", q)
	}
	type result struct {
		reply map[string]any
		err   error
	}
	cancelled := make(chan result, 1)
	go func() {
		reply, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "cancel_queued_model": true})
		cancelled <- result{reply, err}
	}()
	close(release)
	select {
	case got := <-cancelled:
		if got.err != nil || got.reply["applied"] != true {
			t.Fatalf("late cancel = %v, %v", got.reply, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not finish")
	}
	if got := f.typed(); !reflect.DeepEqual(got, []string{"/model opus"}) {
		t.Fatalf("prompts = %v", got)
	}
}

func TestQueuedModelExpiration(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	queueTestModel(t, n, "opus", "")
	q := *assertPendingModel(t, n, "opus")
	q.At = time.Now().Add(-24*time.Hour - time.Second)
	n.state.setQueuedModel(sidA, &q)
	if row := rowOf(t, n, sidA); row.PendingModelValue() != nil {
		t.Fatal("expired pick still on the row")
	}
	n.execution().Writes().Take(sidA)()
	if n.queuedModelOf(sidA) != nil || len(f.typed()) != 0 {
		t.Fatal("expired pick was retained or typed")
	}
}

func TestQueuedModelBeforeTheFirstRestingMessage(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	confirmModelOnScreen(t, f, "Set model to Opus")
	queueTestModel(t, n, "opus", "")
	if err := tell(t, n, "while working", false); err != nil {
		t.Fatal(err)
	}
	assertPendingModel(t, n, "opus")
	if got := f.typed(); !reflect.DeepEqual(got, []string{"while working"}) {
		t.Fatalf("prompts while working = %v", got)
	}
	f.setStatus(proto.StatusDone)
	// No list refresh between the turn ending and the message arriving.
	if err := tell(t, n, "first resting message", false); err != nil {
		t.Fatal(err)
	}
	want := []string{"while working", "/model opus", "first resting message"}
	if got := f.typed(); !reflect.DeepEqual(got, want) || n.queuedModelOf(sidA) != nil {
		t.Fatalf("prompts = %v, want %v, pending = %+v", got, want, n.queuedModelOf(sidA))
	}
}

func TestQueuedModelRetainsTransientFailures(t *testing.T) {
	for _, reason := range []string{"draft", "dialog", "native queue", "working again"} {
		t.Run(reason, func(t *testing.T) {
			n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
			queueTestModel(t, n, "opus", "")
			switch reason {
			case "draft", "dialog":
				name := "claude-2.1.312-typed-162"
				if reason == "dialog" {
					name = "claude-2.1.312-trust-162"
				}
				f.setScreens(screenFixture(t, name+".txt"), screenFixture(t, name+".ansi"))
			case "native queue":
				f.setScreens("  ⎿  Queued · ctrl+enter to send now\n",
					screenFixture(t, "claude-2.1.312-empty-162.ansi"))
			}
			if reason != "working again" {
				f.setStatus(proto.StatusIdle)
			}
			n.atRest(sidA, proto.StatusIdle)
			n.execution().Writes().Take(sidA)()
			assertPendingModel(t, n, "opus")
			if got := f.typed(); len(got) != 0 {
				t.Fatalf("transient failure touched the terminal: %v", got)
			}
			if reason != "working again" {
				s := n.switches()
				s.mu.Lock()
				retry := s.modelRetries[sidA]
				s.mu.Unlock()
				if retry.delay == 0 {
					t.Fatal("transient failure did not back off")
				}
			}
		})
	}
}

func TestQueuedModelAbandonsRefusedOrOfflinePick(t *testing.T) {
	t.Run("model refused, message still sent", func(t *testing.T) {
		n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
		confirmModelOnScreen(t, f, "Unknown model")
		queueTestModel(t, n, "no-such-model", "")
		f.setStatus(proto.StatusIdle)
		if err := tell(t, n, "send anyway", false); err != nil {
			t.Fatal(err)
		}
		if got := f.typed(); !reflect.DeepEqual(got, []string{"/model no-such-model", "send anyway"}) {
			t.Fatalf("prompts = %v", got)
		}
		if q := rowOf(t, n, sidA).PendingModelValue(); q == nil || q.Error == "" {
			t.Fatalf("refusal missing from the row: %+v", q)
		}
	})
	t.Run("pane disappeared", func(t *testing.T) {
		n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
		queueTestModel(t, n, "opus", "")
		f.setStatus(proto.StatusOffline)
		listSessions(t, n)
		n.execution().Writes().Take(sidA)()
		row := proto.Session{SessionID: sidA, Agent: "claude", Status: proto.StatusOffline}
		n.decorate(&row)
		if q := row.PendingModelValue(); q == nil || q.Error != errQueuedModelGone.Error() {
			t.Fatalf("offline queue = %+v", q)
		}
		if r := n.resumeWith(sidA, sendOpts{}); r.execution.Model == "opus" || r.launcher != "claude" {
			t.Fatalf("resume inherited the queued pick: %+v", r)
		}
	})
}

func TestQueuedModelAppliesImmediatelyAtRest(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusIdle, true)
	confirmModelOnScreen(t, f, "Set model to Opus")
	if got := queueTestModel(t, n, "opus", ""); got["changed"] != true || got["queued"] != nil {
		t.Fatalf("idle reply = %v", got)
	}
	if got := f.typed(); !reflect.DeepEqual(got, []string{"/model opus"}) || n.queuedModelOf(sidA) != nil {
		t.Fatalf("prompts = %v, pending = %+v", got, n.queuedModelOf(sidA))
	}
}

func TestQueuedModelDoesNotApplyWhileDriving(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	queueTestModel(t, n, "opus", "")
	events := newWatcherSignals()
	n.hostSig = map[string]*watcherSignals{host.Herdr: events}
	stopDriving := n.driveModes(sidA)
	defer stopDriving()
	f.setStatus(proto.StatusIdle)
	rowOf(t, n, sidA)
	if !events.Urgent() || !events.Drained() {
		t.Fatal("the turn ending did not request an immediate refresh")
	}
	n.execution().Writes().Take(sidA)()
	assertPendingModel(t, n, "opus")
	if got := f.typed(); len(got) != 0 {
		t.Fatalf("drove while another control was active: %v", got)
	}
}

func TestQueuedModelRefusesGuestSessions(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	if n.state.revokedGuests == nil {
		n.state.revokedGuests = map[string]revokedGuest{}
	}
	n.state.revokedGuests[sidA] = revokedGuest{kind: "meeting"}
	if _, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "opus", "effort": "high", "queue": true}); err == nil {
		t.Fatal("queued a model change for a guest session")
	}
	if n.queuedModelOf(sidA) != nil {
		t.Fatal("a guest pick was queued")
	}
	row := rowOf(t, n, sidA)
	if row.Capabilities != nil && row.Capabilities.ModelQueue {
		t.Fatal("a guest row advertises model_queue")
	}
	if got := f.typed(); len(got) != 0 {
		t.Fatalf("touched the guest terminal: %v", got)
	}
}
