//go:build !node_shard || node_assistant

package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	testSessionID  = "0d000000-0000-4000-8000-00000000000a"
	testSessionID2 = "0d000000-0000-4000-8000-00000000000b"
	testSessionID3 = "0d000000-0000-4000-8000-00000000000c"
)

func inputProcess() *nodeassistant.Process {
	return nodeassistant.NewProcess(agentexec.ProcessStart{ID: testSessionID}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
}

type unknownNotice struct {
	session       string
	message       string
	proc          *nodeassistant.Process
	lookupCurrent bool
}

// fakeHost records the calls the owner makes and serves a record store.
type fakeHost struct {
	mu                 sync.Mutex
	dir                string
	store              *record.Store
	decided            int
	notified           int
	waitCtxHasDeadline bool
	unknowns           []unknownNotice
	reports            chan devicewire.ModelInputReport
	process            *nodeassistant.Process
	allowed            bool
	onRestart          func(ctx context.Context, id string) (*nodeassistant.Process, bool)
}

func newFakeHost(t *testing.T, rows map[string]recordtest.Row) *fakeHost {
	t.Helper()
	store := recordtest.New(map[string]recordtest.Row{})
	for id, row := range rows {
		recordtest.Put(store, id, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), RuntimeAssistant: true})
		recordtest.Edit(store, id, func(st *recordtest.Row) bool {
			*st = row
			return true
		})
	}
	return &fakeHost{
		dir:     t.TempDir(),
		store:   store,
		allowed: true,
		reports: make(chan devicewire.ModelInputReport, 32),
	}
}

func (h *fakeHost) Logf(string, ...any) {}

func (h *fakeHost) NotifySoon() {
	h.mu.Lock()
	h.notified++
	h.mu.Unlock()
}

func (h *fakeHost) ReportModelInput(_ context.Context, proof devicewire.ModelInputReport) error {
	select {
	case h.reports <- proof:
	default:
	}
	return nil
}

func (h *fakeHost) RememberDeliveryUnknown(session, message string, p *nodeassistant.Process, lookupCurrent bool) {
	h.mu.Lock()
	h.unknowns = append(h.unknowns, unknownNotice{
		session:       session,
		message:       message,
		proc:          p,
		lookupCurrent: lookupCurrent,
	})
	h.mu.Unlock()
}

func (h *fakeHost) WaitReady(ctx context.Context) error {
	_, ok := ctx.Deadline()
	h.mu.Lock()
	h.waitCtxHasDeadline = ok
	h.mu.Unlock()
	return nil
}

func (h *fakeHost) RestartForPendingInput(ctx context.Context, id string) (*nodeassistant.Process, bool) {
	h.mu.Lock()
	h.decided++
	onRestart := h.onRestart
	allowed := h.allowed
	proc := h.process
	h.mu.Unlock()
	if onRestart != nil {
		return onRestart(ctx, id)
	}
	if !allowed {
		return nil, false
	}
	return proc, true
}

func (h *fakeHost) decidedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.decided
}

func (h *fakeHost) notifiedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.notified
}

func (h *fakeHost) unknownNotices() []unknownNotice {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]unknownNotice(nil), h.unknowns...)
}

func newOwner(t *testing.T, rows map[string]recordtest.Row) (*Owner, *fakeHost, *tuisubmit.Cooldown) {
	t.Helper()
	resetCooldown(t)
	h := newFakeHost(t, rows)
	return New(h.dir, h.store, h), h, Cooldown()
}

func resetCooldown(t *testing.T) {
	t.Helper()
	Cooldown().Hold("", time.Time{})
	t.Cleanup(func() { Cooldown().Hold("", time.Time{}) })
}

// A supervision/owner classification decides which messages are the person's own and survive a process replacement.
func TestTUIQueuedOwnerMessagesSurviveReplacement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	for name, st := range map[string]recordtest.Row{
		"code mode": {SupervisionInstructions: "code", SupervisionRole: assistantwire.SupervisionRoleMain},
		"main":      {SupervisionInstructions: "main", SupervisionRole: assistantwire.SupervisionRoleMain},
		"leader":    {SupervisionInstructions: "leader", SupervisionRole: assistantwire.SupervisionRoleLeader},
		"side":      {SupervisionInstructions: "side", SupervisionRole: assistantwire.SupervisionRoleSide},
	} {
		t.Run(name, func(t *testing.T) {
			_, h, _ := newOwner(t, map[string]recordtest.Row{testSessionID: st})
			tuisubmittest.CheckReplacement(t, func(ctx context.Context, owner, text string) string {
				st, _ := h.store.Get(testSessionID)
				return OwnerInput(WithOwnerInput(ctx, owner), inputProcess(), text, st)
			}, func(ctx context.Context, path string, j *tuisubmit.InputJournal, pane tuisubmit.InputPane, replay [][]byte, lines <-chan []byte, typeText func(string) error) {
				b := &bridge{dir: t.TempDir(), path: path, inputJournal: j, inputPane: pane, replayInputs: replay,
					typeText: func(_ context.Context, text string) error { return typeText(text) }}
				b.submitLoop(ctx, lines)
			})
		})
	}
}

// The managed-session classification: only an ordinary owner write is recovered. Full RPC sender checks run at the
// node entry in TestTUIOwnerInputSendersAndSupervisionRound.
func TestTUIOwnerInputSenders(t *testing.T) {
	cases := []struct {
		name string
		row  recordtest.Row
		want bool
	}{
		{"owner main", recordtest.Row{Launcher: "claude", SupervisionRole: assistantwire.SupervisionRoleMain}, true},
		{"owner direction", recordtest.Row{Launcher: "claude", SupervisionRole: assistantwire.SupervisionRoleLeader}, true},
		{"owner side", recordtest.Row{Launcher: "claude", SupervisionRole: assistantwire.SupervisionRoleSide}, true},
		{"unmarked by the hub", recordtest.Row{Launcher: "claude", SupervisionRole: assistantwire.SupervisionRoleMain}, true},
		{"manager once", recordtest.Row{Launcher: "claude", SupervisionRole: assistantwire.SupervisionRoleMain}, true},
		{"background", recordtest.Row{Launcher: "claude", SupervisionRole: assistantwire.SupervisionRoleBackground}, false},
		{"task", recordtest.Row{Launcher: "claude", TaskID: "task"}, false},
		{"task execution", recordtest.Row{Launcher: "claude", TaskExecution: true}, false},
		{"scheduled run", recordtest.Row{Launcher: "claude", Origin: "task", OriginKnown: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := recordtest.New(map[string]recordtest.Row{})
			recordtest.Put(store, testSessionID, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), RuntimeAssistant: true})
			recordtest.Edit(store, testSessionID, func(st *recordtest.Row) bool {
				st.SupervisionRole = tc.row.SupervisionRole
				st.TaskID = tc.row.TaskID
				st.TaskExecution = tc.row.TaskExecution
				st.Origin = tc.row.Origin
				st.OriginKnown = tc.row.OriginKnown
				return true
			})
			fh := &fakeHost{dir: t.TempDir(), store: store}
			ctx := WithOwnerInput(context.Background(), "owner-"+tc.name)
			st, _ := fh.store.Get(testSessionID)
			got := OwnerInput(ctx, inputProcess(), "queued words", st)
			if (got != "") != tc.want {
				t.Fatalf("tracked=%q want tracked=%v", got, tc.want)
			}
		})
	}
}

// Mode and effort are fixed at start; a fallen-back process accepts control requests again.
func TestTUIProcessRestartsForModeAndEffort(t *testing.T) {
	p := nodeassistant.NewProcess(agentexec.ProcessStart{ID: testSessionID, Agent: "claude", TUI: true, Mode: "bypassPermissions", Effort: "high", CanBypass: true}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	if p.NeedsRestartFor("bypassPermissions") || p.NeedsRestartFor("") {
		t.Fatal("the mode it started in restarts it")
	}
	if !p.NeedsRestartFor("acceptEdits") {
		t.Fatal("another mode does not restart it")
	}
	same, other := p.EditNeedsRestart("", "high"), p.EditNeedsRestart("", "low")
	if same || !other {
		t.Fatalf("effort restart: same %v other %v", same, other)
	}
	fallenBack := nodeassistant.NewProcess(agentexec.ProcessStart{ID: testSessionID, Agent: "claude", TUI: true, Mode: "bypassPermissions", Effort: "high", CanBypass: true, TUINote: "tmux is not installed on this computer"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	if fallenBack.NeedsRestartFor("acceptEdits") {
		t.Fatal("a fallen-back process restarts for a mode claude -p sets by control request")
	}
}

// Wanted applies the setting, guests, spare, rounds, plan mode, Windows and the cooldown.
func TestTUIWantedRulesAndCooldown(t *testing.T) {
	Cooldown().Hold("", time.Time{})
	t.Cleanup(func() { Cooldown().Hold("", time.Time{}) })
	interactiveWant := runtime.GOOS != "windows"
	interactiveReason := runtime.GOOS == "windows"
	cases := []struct {
		name      string
		interact  bool
		guest     bool
		spare     bool
		anchor    string
		mode      string
		want      bool
		reasonSet bool
	}{
		{"plain", false, false, false, "", "", false, false},
		{"interactive", true, false, false, "", "", interactiveWant, interactiveReason},
		{"guest", true, true, false, "", "", false, false},
		{"spare", true, false, true, "", "", false, false},
		{"round", true, false, false, "a1", "", false, false},
		{"plan", true, false, false, "", proto.ModePlan, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, reason := Wanted(tc.interact, tc.guest, tc.spare, tc.anchor, tc.mode)
			if want != tc.want || (reason != "") != tc.reasonSet {
				t.Fatalf("want=%v reason=%q (expected want=%v reasonSet=%v)", want, reason, tc.want, tc.reasonSet)
			}
			if tc.name == "interactive" && runtime.GOOS == "windows" && !strings.Contains(reason, "Windows") {
				t.Fatalf("windows reason=%q, want Windows note", reason)
			}
		})
	}
	Cooldown().Hold("tmux is not installed", time.Now().Add(retryAfter))
	if want, reason := Wanted(true, false, false, "", ""); want || reason == "" {
		t.Fatalf("cooldown: want=%v reason=%q", want, reason)
	}
}

// StartModes normalize the requested mode and keep auto effort.
func TestTUIStartModes(t *testing.T) {
	mode, effort := StartModes("acceptEdits", "auto", "auto", modelswitch.Execution{})
	if mode != "acceptEdits" || effort != "auto" {
		t.Fatalf("modes %q %q", mode, effort)
	}
	mode, effort = StartModes("", "auto", "auto", modelswitch.Execution{UseEffort: true, Effort: "high"})
	if mode != "default" || effort != "high" {
		t.Fatalf("modes %q %q", mode, effort)
	}
}

// Command writes the spec line and builds the bridge command from the print command's directory and environment.
func TestTUICommandSpec(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "personad")
	tuiCmd := exec.Command("claude", "--interactive")
	tuiCmd.Dir = dir
	printCmd := exec.Command("claude", "-p")
	printCmd.Dir, printCmd.Env = dir, []string{"A=1"}
	cmd, line := Command(bin, Spec{specWire: specWire{Session: testSessionID, ConfigDirs: []string{dir}, SubmitConfirm: boolPtr(true)}}, tuiCmd, printCmd)
	if cmd.Path != bin || len(cmd.Args) != 2 || cmd.Args[1] != "assistant-tui" {
		t.Fatalf("command %#v (want path %q)", cmd, bin)
	}
	var spec Spec
	if err := json.Unmarshal(bytes.TrimSpace(line), &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Session != testSessionID || spec.Cwd != dir || len(spec.TUI) != 2 || len(spec.Print) != 2 || spec.Started.IsZero() {
		t.Fatalf("spec %+v", spec)
	}
	if spec.SubmitConfirm == nil || !*spec.SubmitConfirm {
		t.Fatal("submit confirm lost")
	}
}

// FellBack records the reason on the process and holds the cooldown.
func TestTUIFellBackReport(t *testing.T) {
	o, h, cd := newOwner(t, map[string]recordtest.Row{testSessionID: {Launcher: "claude"}})
	p := nodeassistant.NewProcess(agentexec.ProcessStart{ID: testSessionID, Agent: "claude", TUI: true}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	o.FellBack(p, "tmux is not installed on this computer")
	mode, note := p.ExecutionMode()
	if mode != nodeassistant.ExecutionModePrint || !strings.Contains(note, "tmux is not installed") {
		t.Fatalf("execution mode %q note %q", mode, note)
	}
	if h.notifiedCount() == 0 {
		t.Fatal("sessions were not notified")
	}
	if _, cooling := cd.Reason(time.Now()); !cooling {
		t.Fatal("cooldown not held")
	}
}

func TestTUIInputPathAndContext(t *testing.T) {
	o, h, _ := newOwner(t, map[string]recordtest.Row{})
	path := InputPath(o.dir, testSessionID)
	if path != filepath.Join(h.dir, "claude-inputs", testSessionID+".json") {
		t.Fatalf("path %q", path)
	}
	if InputPath(o.dir, "bad id") != "" {
		t.Fatal("invalid id accepted")
	}
	ctx := WithHubTime(WithOwnerInput(context.Background(), "msg-1"), time.Unix(123, 0))
	if id := ctx.Value(ownerInputKey{}).(string); id != "msg-1" {
		t.Fatalf("owner key %q", id)
	}
	if at, ok := HubTime(ctx); !ok || at.Unix() != 123 {
		t.Fatalf("hub time %v %v", at, ok)
	}
}

// Every refusal case and the positive baseline start with the same real pending input on disk so each record gate
// is exercised past the HasInputs check.
func TestTUIInputRecoveryGate(t *testing.T) {
	cases := []struct {
		name        string
		rows        map[string]recordtest.Row
		wantDecided int
	}{
		{"absent", map[string]recordtest.Row{}, 0},
		{"task", map[string]recordtest.Row{testSessionID: {TaskID: "task", Launcher: "claude"}}, 0},
		{"task_execution", map[string]recordtest.Row{testSessionID: {TaskExecution: true, Launcher: "claude"}}, 0},
		{"task_origin", map[string]recordtest.Row{testSessionID: {Origin: "task", Launcher: "claude"}}, 0},
		{"retired", map[string]recordtest.Row{testSessionID: {SegmentRetired: true, Launcher: "claude"}}, 0},
		{"visitor", map[string]recordtest.Row{testSessionID: {Visitor: true, Launcher: "claude"}}, 0},
		{"inbox", map[string]recordtest.Row{testSessionID: {Origin: "inbox", Launcher: "claude"}}, 0},
		{"background", map[string]recordtest.Row{testSessionID: {SupervisionRole: assistantwire.SupervisionRoleBackground, Launcher: "claude"}}, 0},
		{"eligible", map[string]recordtest.Row{testSessionID: {Launcher: "claude"}}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o, h, _ := newOwner(t, tc.rows)
			if err := tuisubmit.AcceptInput(InputPath(o.dir, testSessionID), tuisubmittest.Line("owner words")); err != nil {
				t.Fatal(err)
			}
			o.Recover(t.Context(), t.Context(), t.Context(), testSessionID)
			if got := h.decidedCount(); got != tc.wantDecided {
				t.Fatalf("decided %d times for %s, want %d", got, tc.name, tc.wantDecided)
			}
		})
	}
}

// An eligible journal restarts through the host using a bounded wait/restart context.
func TestTUIInputRecoveryRestart(t *testing.T) {
	o, h, _ := newOwner(t, map[string]recordtest.Row{testSessionID: {Launcher: "claude"}})
	var restartHasDeadline bool
	h.onRestart = func(ctx context.Context, id string) (*nodeassistant.Process, bool) {
		_, restartHasDeadline = ctx.Deadline()
		if id != testSessionID {
			t.Errorf("restart id=%q want %q", id, testSessionID)
		}
		return nil, true
	}
	if err := tuisubmit.AcceptInput(InputPath(o.dir, testSessionID), tuisubmittest.Line("owner words")); err != nil {
		t.Fatal(err)
	}
	o.Recover(t.Context(), t.Context(), t.Context(), testSessionID)
	if h.decidedCount() != 1 {
		t.Fatalf("decided=%d want 1", h.decidedCount())
	}
	if !h.waitCtxHasDeadline || !restartHasDeadline {
		t.Fatalf("wait/restart contexts must carry a deadline: wait=%v restart=%v", h.waitCtxHasDeadline, restartHasDeadline)
	}
}

// Recover bounds waiting and restart with its own timeout context, while asynchronous settlement keeps parentCtx
// so releasing the journal lock after Recover returns still settles and reports the older message.
func TestTUIInputRecoverySettleSurvivesRecoverReturn(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("journal lock contention test uses POSIX advisory file locks")
	}
	o, h, _ := newOwner(t, map[string]recordtest.Row{testSessionID: {Launcher: "claude"}})
	path := InputPath(o.dir, testSessionID)
	if err := tuisubmit.AcceptInput(path, tuisubmittest.Line("before restart")); err != nil {
		t.Fatal(err)
	}

	serveCtx, cancelServe := context.WithCancel(tuisubmit.WithInputReportWake(t.Context()))
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.RetryReports(serveCtx)
	}()
	defer func() { cancelServe(); <-done }()

	var held *tuisubmit.InputJournal
	h.onRestart = func(_ context.Context, id string) (*nodeassistant.Process, bool) {
		j, err := tuisubmit.OpenInputJournal(path)
		if err != nil {
			t.Errorf("hold journal lock: %v", err)
			return nil, false
		}
		held = j
		// Print-mode replacement (InputJournal == "", !Round) triggers PassInputs -> async settleInputs.
		return nodeassistant.NewProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil), true
	}

	// Recover creates its 150s waitCtx and cancels it on return; parentCtx stays live.
	o.Recover(t.Context(), t.Context(), serveCtx, testSessionID)
	if held == nil {
		t.Fatal("restart did not acquire the journal lock")
	}
	// Release the lock only AFTER Recover returned and cancelled waitCtx.
	select {
	case rep := <-h.reports:
		t.Fatalf("unexpected report before journal lock was released: %+v", rep)
	case <-time.After(30 * time.Millisecond):
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case rep := <-h.reports:
		if rep.State != devicewire.ModelInputUnconfirmed {
			t.Fatalf("report state=%q want %q (%+v)", rep.State, devicewire.ModelInputUnconfirmed, rep)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending input did not settle and report after Recover returned")
	}
}

// Passing serveCtx separately from parentCtx (background/detached in production) wakes RetryReports immediately
// after the initial scan completes, for both ordinary PassInputs sends and post-exit Recover settlements.
func TestTUIInputReportWakeAfterSendAndExit(t *testing.T) {
	o, h, _ := newOwner(t, map[string]recordtest.Row{
		testSessionID:  {Launcher: "claude"},
		testSessionID2: {Launcher: "claude"},
		testSessionID3: {Launcher: "claude"},
	})
	// Seed an initial settled journal so we know RetryReports completed its startup scan.
	initPath := InputPath(o.dir, testSessionID)
	if err := tuisubmit.AcceptInput(initPath, tuisubmittest.Line("startup")); err != nil {
		t.Fatal(err)
	}
	if err := tuisubmit.StopInputs(initPath, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, settled, _, ok := tuisubmit.RecoverSession(t.Context(), initPath); !ok || !settled {
		t.Fatalf("seed startup journal: settled=%v ok=%v", settled, ok)
	}

	serveCtx, cancelServe := context.WithCancel(tuisubmit.WithInputReportWake(t.Context()))
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.RetryReports(serveCtx)
	}()
	defer func() { cancelServe(); <-done }()

	awaitReport := func(label string, wantState devicewire.ModelInputState) {
		t.Helper()
		select {
		case rep := <-h.reports:
			if rep.State != wantState {
				t.Fatalf("%s: report state=%q want %q (%+v)", label, rep.State, wantState, rep)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: did not wake reporter before periodic scan", label)
		}
	}
	awaitReport("startup scan", devicewire.ModelInputCancelled)

	// 1. Ordinary print-mode send (PassInputs) with detached parentCtx (no wake channel) and active serveCtx.
	if err := tuisubmit.AcceptInput(InputPath(o.dir, testSessionID2), tuisubmittest.Line("queued before print send")); err != nil {
		t.Fatal(err)
	}
	printProc := nodeassistant.NewProcess(agentexec.ProcessStart{ID: testSessionID2, Agent: "claude"}, agentexec.ProcessRun{}, modelswitch.Execution{}, nil)
	o.PassInputs(WithOwnerInput(t.Context(), "newer"), context.Background(), serveCtx, printProc)
	awaitReport("PassInputs after send", devicewire.ModelInputUnconfirmed)

	// 2. Post-exit recovery (Recover) with detached parentCtx (no wake channel) and active serveCtx.
	exitPath := InputPath(o.dir, testSessionID3)
	if err := tuisubmit.AcceptInput(exitPath, tuisubmittest.Line("queued before stop+exit")); err != nil {
		t.Fatal(err)
	}
	if err := tuisubmit.StopInputs(exitPath, time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	o.Recover(context.Background(), context.Background(), serveCtx, testSessionID3)
	awaitReport("Recover after exit", devicewire.ModelInputCancelled)
}

// Unconfirmed delivery reports resolve the session's current process (lookupCurrent=true), whereas damaged-journal
// recovery warnings forward p as-is (lookupCurrent=false) so background warnings never attach to a replacement.
func TestTUIWarningLookupCurrentDistinguishesUnconfirmedFromDamaged(t *testing.T) {
	o, h, _ := newOwner(t, map[string]recordtest.Row{testSessionID: {Launcher: "claude"}})
	o.noteReport(testSessionID, true, nil)

	path := InputPath(o.dir, testSessionID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	o.Recover(t.Context(), t.Context(), t.Context(), testSessionID)

	proc := inputProcess()
	o.WarnRecovery(testSessionID, proc)

	got := h.unknownNotices()
	if len(got) != 3 {
		t.Fatalf("got %d notices (%+v), want 3", len(got), got)
	}
	if got[0].proc != nil || !got[0].lookupCurrent {
		t.Fatalf("unconfirmed receipt: proc=%v lookupCurrent=%v, want nil/true", got[0].proc, got[0].lookupCurrent)
	}
	if got[1].proc != nil || got[1].lookupCurrent {
		t.Fatalf("background damaged journal: proc=%v lookupCurrent=%v, want nil/false", got[1].proc, got[1].lookupCurrent)
	}
	if got[2].proc != proc || got[2].lookupCurrent {
		t.Fatalf("live bridge warning: proc=%v lookupCurrent=%v, want %v/false", got[2].proc, got[2].lookupCurrent, proc)
	}
}

func boolPtr(v bool) *bool { return &v }
