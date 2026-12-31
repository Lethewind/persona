package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/node/sessionexec/switchflow"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

const modelQueueTestPane = "w1:p1"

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

func modelQueueFixture(t *testing.T, status string, record bool) (*Node, *modelQueueHost, func() []recordtest.Row) {
	t.Helper()
	n, home := testNode(t)
	resetSettingsBook(n)
	n.transcriptMetaCache.ClearMetaAndScans()
	n.hooks = newHookTurns()
	cwd := mkdir(t, filepath.Join(home, "project"))
	f := &modelQueueHost{bareHost: bareHost{kind: host.Herdr}, agent: host.Agent{
		Agent: "claude", AgentStatus: status, AgentSession: &host.AgentSession{Kind: "id", Value: sidA},
		PaneID: modelQueueTestPane, TabID: "w1:t1", WorkspaceID: "w1", Cwd: cwd, ForegroundCwd: cwd,
	}}
	n.hosts = host.NewRegistry(f)
	f.setScreens(screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	n.localTranscripts.Paths().SetNow(sidA, writeTranscript(t, home, cwd, sidA, time.Now().Add(-time.Hour), finishedTurn(cwd)...))
	n.hooks.Agent(sidA, os.Getpid(), procStartMark(os.Getpid()), time.Now())
	saved := recordtest.Saves(n.state, sidA)
	if record {
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, StartedAt: time.Now().Add(-time.Hour).UTC()})
	}
	listSessions(t, n)
	oldLook := modelLook
	modelLook = time.Millisecond
	t.Cleanup(func() { modelLook = oldLook })
	t.Cleanup(func() { n.execution().Writes().Take(sidA)() })
	return n, f, saved
}

func queueTestModel(t *testing.T, n *Node, model string, effort string) map[string]any {
	t.Helper()
	reply, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": model, "effort": effort, "queue": true})
	if err != nil {
		t.Fatal(err)
	}
	return reply
}

func assertPendingModel(t *testing.T, n *Node, want string) *recordwire.QueuedModel {
	t.Helper()
	q := n.switching().QueuedModel(sidA)
	if q == nil || q.Model != want || q.Error != "" {
		t.Fatalf("pending model = %+v, want %q without an error", q, want)
	}
	return q
}

// The testkit observes one actual queue entry, including the process binding
// and confirmation barrier that never leave the node in session.list.
func observedPick(q *recordwire.QueuedModel) *testkit.ModelPick {
	if q == nil {
		return nil
	}
	return &testkit.ModelPick{Effort: q.Effort, PID: q.PID, ConfirmationOffset: q.ConfirmationOffset}
}

func observedModes(row proto.Session) testkit.ClaudeModeRow {
	pending, failed := row.PendingPermission()
	got := testkit.ClaudeModeRow{
		Model: row.Model, Effort: row.Effort, PermissionMode: row.PermissionMode,
		PendingPermission: pending, PermissionFailed: failed, PendingEffort: row.PendingEffort,
	}
	if q := row.PendingModelValue(); q != nil {
		got.PendingModel = &testkit.ModelPick{Effort: q.Effort}
	}
	return got
}

func claudeQueue(t *testing.T, status string, record bool) testkit.ModelQueue {
	t.Helper()
	n, f, _ := modelQueueFixture(t, status, record)
	return testkit.ModelQueue{
		SessionID:  sidA,
		ListPicker: listPicker,
		Screen:     screenFixture,
		SetScreens: f.setScreens, SetStatus: f.setStatus, Typed: f.typed,
		OnPrompt:        func(fn func(string)) { f.afterPrompt = fn },
		OnKeys:          func(fn func([]string)) { f.afterKeys = fn },
		Request:         func(params map[string]any) (map[string]any, error) { return request(t, n, "session.modes", params) },
		Queue:           func(model, effort string) map[string]any { return queueTestModel(t, n, model, effort) },
		Pending:         func(want string) testkit.ModelPick { return *observedPick(assertPendingModel(t, n, want)) },
		Queued:          func() *testkit.ModelPick { return observedPick(n.switching().QueuedModel(sidA)) },
		PickLauncher:    func() { pickTestLauncher(n) },
		LauncherPending: func() bool { return n.switching().Pending(sidA) != nil },
		Recorded: func() bool {
			_, recorded := recordtest.Get(n.state, sidA)
			return recorded
		},
		ForgetProcess: func() { n.hooks.Forget(sidA) },
		TrackProcess:  func(pid int) { n.hooks.Agent(sidA, pid, procStartMark(pid), time.Now()) },
		NoteModel:     func(model string) { n.noteModel(sidA, model, n.transcriptModel(sidA)) },
		NoteModes:     func(mode, effort string) { n.noteModes(sidA, mode, effort) },
		SetModes:      func(mode, effort string) error { return setModes(t, n, sidA, mode, effort) },
		Tell:          func(text string) error { return tell(t, n, text, false) },
		Row:           func() testkit.ClaudeModeRow { return observedModes(rowOf(t, n, sidA)) },
		Rest:          func(status string) { n.atRest(sidA, status) },
		DrainWrites:   func() { n.execution().Writes().Take(sidA)() },
		RetryDelay: func() time.Duration {
			if _, due := n.books().Picks().ObserveQueued(sidA, n.switching().QueuedModel(sidA).At, proto.StatusIdle); due {
				return 0
			}
			return time.Second
		},
		Apply:       func() error { return n.terminalEdits().ApplyQueuedModelLocked(t.Context(), sidA) },
		PickedModel: func() string { return n.pickedModel(sidA) },
		Permission: func() string {
			mode, _ := n.modesOf(sidA)
			return mode
		},
		ReadLive:          func() { n.readLive(t.Context(), modelQueueTestPane) },
		PermissionFailed:  func() bool { return n.books().Picks().Permission(sidA).Failed() },
		PendingPermission: func() string { return n.books().Picks().Permission(sidA).Mode() },
		RestartMode:       func() string { return n.books().Switches().Restarts().Ticket(sidA).Mode() },
		PendingEffort:     func() string { return n.books().Picks().EffortChange(sidA).Target() },
		MakeReadonly: func() {
			recordtest.Edit(n.state, sidA, func(st *recordtest.Row) bool {
				st.DispatchReadonly = true
				return true
			})
		},
		Code: rpcCode, ModesTUIFailed: proto.CodeModesTUIFailed,
	}
}

// passingLauncher is a session whose launcher checks all pass: its fake host cannot start an agent.
type passingLauncher struct{ switchSessions }

func (s passingLauncher) Site(context.Context, string) (switchflow.Site, error) {
	a, _ := s.n.agent(sidA)
	h, ref, err := s.n.paneHost(a.PaneID)
	return switchflow.NewSite(a, foregroundHost{h}, ref), err
}

// foregroundHost says what runs in front, as a host whose agents switch does.
type foregroundHost struct{ host.Host }

func (foregroundHost) PaneForeground(context.Context, host.PaneRef) ([]string, error) {
	return nil, nil
}

func (passingLauncher) LauncherCLI(context.Context, string) (string, error) { return "claude", nil }
func (s passingLauncher) CLI(string) switchflow.CLI {
	c := claudeCLI{plainCLI{s.n}}
	return switchflow.NewCLI("claude", "Claude Code", c, c, plannedLauncher{c}, c)
}

type plannedLauncher struct{ claudeCLI }

func (plannedLauncher) PlanLauncher(context.Context, string, switchflow.Site, proto.PendingSwitch) (string, switchflow.Relaunch, error) {
	return "/w", claudeRelaunch{}, nil
}

func pickTestLauncher(n *Node) {
	b := n.books()
	flow := switchflow.New(b.Switches(), b.Picks(), n.state, &n.panes, n.execution(), passingLauncher{switchSessions{n}}, switchTerminals{n: n},
		switchConnection{n}, stopWait, n.logf)
	if _, err := flow.Pick(context.Background(), sidA, "work", "", "", ""); err != nil {
		panic(err)
	}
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
	var restored recordtest.Row
	if err != nil || json.Unmarshal(raw, &restored) != nil || restored.PendingModel == nil ||
		restored.PendingModel.Model != "opus" || restored.PendingModel.PID == 0 || restored.PendingSwitch != nil {
		t.Fatalf("queued record did not round trip: %s, %v", raw, err)
	}
	queueTestModel(t, n, "haiku", "")
	assertPendingModel(t, n, "haiku")
	pickTestLauncher(n)
	if n.switching().QueuedModel(sidA) != nil || n.switching().Pending(sidA) == nil {
		t.Fatal("launcher pick did not replace the model queue")
	}
	queueTestModel(t, n, "opus", "")
	reply, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "cancel_queued_model": true})
	if err != nil || reply["cancelled"] != true || n.switching().QueuedModel(sidA) != nil {
		t.Fatalf("cancel = %v, %v", reply, err)
	}
	n.noteModel(sidA, "sonnet", n.transcriptModel(sidA))
	queueTestModel(t, n, "opus", "")
	if reply := queueTestModel(t, n, "sonnet", ""); reply["cancelled"] != true || n.switching().QueuedModel(sidA) != nil {
		t.Fatalf("reselecting the running model = %v", reply)
	}
	if got := f.typed(); len(got) != 0 {
		t.Fatalf("touched the working terminal: %v", got)
	}
}

func TestQueuedFailedPickKeepsLauncherSwitch(t *testing.T) {
	n, _, persisted := modelQueueFixture(t, proto.StatusWorking, true)
	pickTestLauncher(n)
	writes := len(persisted())
	failed := (&recordwire.QueuedModel{Model: "opus", At: time.Now()}).Failed("unknown model")
	n.switching().QueueModel(sidA, failed)
	if n.switching().Pending(sidA) == nil {
		t.Fatal("a failed model pick cleared the launcher switch")
	}
	st, ok := recordtest.Get(n.state, sidA)
	if !ok || st.PendingSwitch == nil || st.PendingModel == nil || st.PendingModel.Error == "" {
		t.Fatalf("record after failed pick = %+v ok=%v", st, ok)
	}
	if got := len(persisted()); got != writes+1 {
		t.Fatalf("record writes after a failed pick = %d, want %d", got, writes+1)
	}
}

func TestQueuedModelSameInstanceDoesNotWrite(t *testing.T) {
	n, _, persisted := modelQueueFixture(t, proto.StatusWorking, true)
	q := &recordwire.QueuedModel{Model: "opus", At: time.Now()}
	n.switching().QueueModel(sidA, q)
	writes := len(persisted())
	n.switching().QueueModel(sidA, q)
	if got := len(persisted()); got != writes {
		t.Fatalf("same queued instance wrote again: %d vs %d", got, writes)
	}
}

func TestQueuedModelForUnrecordedSession(t *testing.T) {
	testkit.CheckQueuedModelForUnrecordedSession(t, claudeQueue)
}

func TestQueuedModelWithoutAProcessID(t *testing.T) {
	testkit.CheckQueuedModelWithoutAProcessID(t, claudeQueue)
}

func TestQueuedModelAppliesEffortAfterModel(t *testing.T) {
	testkit.CheckQueuedModelAppliesEffortAfterModel(t, claudeQueue)
}

func TestQueuedModelCancelWhileApplying(t *testing.T) {
	testkit.CheckQueuedModelCancelWhileApplying(t, claudeQueue)
}

func TestQueuedModelExpiration(t *testing.T) {
	n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
	queueTestModel(t, n, "opus", "")
	q := *assertPendingModel(t, n, "opus")
	q.At = time.Now().Add(-24*time.Hour - time.Second)
	n.state.QueueModel(sidA, &q)
	if row := rowOf(t, n, sidA); row.PendingModelValue() != nil {
		t.Fatal("expired pick still on the row")
	}
	n.execution().Writes().Take(sidA)()
	if n.switching().QueuedModel(sidA) != nil || len(f.typed()) != 0 {
		t.Fatal("expired pick was retained or typed")
	}
}

func TestQueuedModelBeforeTheFirstRestingMessage(t *testing.T) {
	testkit.CheckQueuedModelBeforeTheFirstRestingMessage(t, claudeQueue)
}

func TestQueuedModelRetainsTransientFailures(t *testing.T) {
	testkit.CheckQueuedModelRetainsTransientFailures(t, claudeQueue)
}

func TestQueuedModelAbandonsRefusedOrOfflinePick(t *testing.T) {
	t.Run("model refused, message still sent", func(t *testing.T) {
		n, f, _ := modelQueueFixture(t, proto.StatusWorking, true)
		f.afterPrompt = testkit.ModelConfirmation(t, screenFixture, f.setScreens, "Unknown model")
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
		n.decorateIn(&row, nil)
		if q := row.PendingModelValue(); q == nil || q.Error != modelpool.ErrQueuedModelGone.Error() {
			t.Fatalf("offline queue = %+v", q)
		}
		if r := n.resumeWith(sidA, sendOpts{}); r.execution.Model == "opus" || r.launcher != "claude" {
			t.Fatalf("resume inherited the queued pick: %+v", r)
		}
	})
}

func TestQueuedModelAppliesImmediatelyAtRest(t *testing.T) {
	testkit.CheckQueuedModelAppliesImmediatelyAtRest(t, claudeQueue)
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
	n.state.RevokeGuest(sidA, sessionassistant.GuestMeeting, "")
	if _, err := request(t, n, "session.modes", map[string]any{"session_id": sidA, "model": "opus", "effort": "high", "queue": true}); err == nil {
		t.Fatal("queued a model change for a guest session")
	}
	if n.switching().QueuedModel(sidA) != nil {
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
