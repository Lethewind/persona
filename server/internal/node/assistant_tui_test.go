//go:build !node_shard || node_assistant

package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestTUIQueuedOwnerMessagesSurviveReplacement(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	policy := prompts.RenderSupervisionInstructions()
	for name, st := range map[string]sessionState{
		"code mode": {SupervisionInstructions: prompts.RenderCodeModeGuidance()},
		"main":      {SupervisionInstructions: policy, SupervisionRole: assistantwire.SupervisionRoleMain},
		"leader":    {SupervisionInstructions: prompts.WithCodeModeGuidance(policy), SupervisionRole: assistantwire.SupervisionRoleLeader},
		"side":      {SupervisionInstructions: policy, SupervisionRole: assistantwire.SupervisionRoleSide},
	} {
		t.Run(name, func(t *testing.T) {
			n := &Node{state: &stateFile{Sessions: map[string]sessionState{sidA: st}}}
			tuisubmittest.CheckReplacement(t, func(ctx context.Context, owner, text string) string {
				return n.tuiOwnerInput(context.WithValue(ctx, tuiOwnerInputKey{}, owner), testProc(agentexec.ProcessStart{ID: sidA}), text)
			}, func(ctx context.Context, path string, j *tuisubmit.InputJournal, pane tuisubmit.InputPane, replay [][]byte, lines <-chan []byte, typeText func(string) error) {
				b := &tuiBridge{dir: t.TempDir(), path: path, inputJournal: j, inputPane: pane, replayInputs: replay,
					typeText: func(_ context.Context, text string) error { return typeText(text) }}
				b.submitLoop(ctx, lines)
			})
		})
	}
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nread line\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	tuisubmittest.CheckSenders(t, func(t *testing.T, method, role string, task bool, params map[string]any) string {
		resetTUICooldown(t)
		fakeTUIBridge(t, n)
		origin, _ := params["origin"].(string)
		id, err := n.admitAssistant(t.Context(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"}, modelExecution{Interactive: true, Origin: origin,
			OriginKnown: true, Strict: origin == "task", SupervisionInstructions: policy, SupervisionRole: assistantwire.SupervisionRole(role)})
		if err != nil {
			t.Fatal(err)
		}
		defer n.stopAssistant(id)
		n.state.update(id, func(st *sessionState) bool { st.TaskID = map[bool]string{true: "task"}[task]; return task })
		params["session_id"], params["supervision_instructions"] = id, policy
		raw, _ := json.Marshal(params)
		if _, err := n.handleMethod(t.Context(), method, raw); err != nil {
			t.Fatal(err)
		}
		held := unanswered(n.localSessionProc(id))
		return string(held[len(held)-1].RecoverID)
	})
	// A supervision round's print-mode process replays nothing, so what waits is looked at when it ends.
	n, _, _ = roundTestNode(t, roundStarted("2.1.322", 1), false)
	p := roundThenIdle(t, n)
	tuisubmittest.CheckLookedAt(t, n.tuiInputPath(p.ID()), p.Stop)
}

func TestTUIOwnerInputsAcrossStopExitAndFallback(t *testing.T) {
	setup := func(t *testing.T) (*Node, *tuisubmittest.Session, func(context.Context, *tuisubmittest.Bridge)) {
		n, _ := testNode(t)
		s := tuisubmittest.NewSession(t, sidA, n.tuiInputPath(sidA))
		n.state.put(sidA, sessionState{Launcher: "claude", Cwd: t.TempDir(), RuntimeAssistant: true})
		return n, s, func(ctx context.Context, k *tuisubmittest.Bridge) {
			b := &tuiBridge{spec: tuiSpec{Session: sidA, ConfigDirs: []string{k.Config}}, out: tuisubmit.NewStream(tuisubmittest.Notices(k)), stderr: io.Discard,
				dir: t.TempDir(), tr: tuisubmit.NewTranslator(), inputJournal: k.Journal, inputPane: k.Pane, replayInputs: k.Replay, typeText: k.TypeText}
			b.submitLoop(ctx, k.Lines)
		}
	}
	t.Run("stop", func(t *testing.T) {
		n, s, submit := setup(t)
		s.CheckSendAfterStop(func() { _ = interruptAssistantEntry(n, sidA) }, func() { n.recoverTUIInputs(t.Context(), sidA) }, submit)
	})
	t.Run("exit", func(t *testing.T) { _, s, submit := setup(t); s.CheckWaitingSurvives(submit) })
	t.Run("failed replay", func(t *testing.T) { _, s, submit := setup(t); s.CheckFailedReplay(submit) })
	t.Run("fallback", func(t *testing.T) {
		n, s, _ := setup(t)
		t.Setenv("PATH", t.TempDir()) // no tmux
		s.CheckFallback(func(started time.Time, line []byte) {
			spec, _ := json.Marshal(tuiSpec{Session: sidA, ConfigDirs: []string{s.Config()}, Print: []string{"/bin/sh", "-c", "read -r l"}, InputJournal: n.tuiInputPath(sidA), Started: started})
			AssistantTUI(nil, io.MultiReader(bytes.NewReader(append(spec, '\n')), bytes.NewReader(line), tuisubmittest.Open(t)), io.Discard, io.Discard)
		})
	})
	t.Run("print mode", func(t *testing.T) {
		n, s, _ := setup(t)
		s.CheckPassed(func() {
			n.passTUIInputs(context.WithValue(t.Context(), tuiOwnerInputKey{}, "newer"), testProc(agentexec.ProcessStart{ID: sidA}))
		})
	})
	t.Run("accepted before the send is answered, not after it was given up on", func(t *testing.T) {
		n, s, submit := setup(t)
		in := &struct{ io.WriteCloser }{} // the session gives every message a sink of its own
		p := testProc(agentexec.ProcessStart{ID: sidA, Agent: "claude", Stdin: in, InputJournal: n.tuiInputPath(sidA)})
		s.CheckNodeWrites(&in.WriteCloser, func(id string, content ...map[string]any) error {
			return tellClaude(p, agentexec.ProcessInput{RecoverID: wireids.ClientMsgID(id), Content: contentOf(content)})
		}, func() { _ = interruptAssistantEntry(n, sidA) }, submit)
	})
}

// Mode and effort are fixed at start; a fallen-back process accepts control requests again.
func TestTUIProcessRestartsForModeAndEffort(t *testing.T) {
	p := testProc(agentexec.ProcessStart{Agent: "claude", TUI: true, Mode: "bypassPermissions", Effort: "high", CanBypass: true})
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
	p = startedLike(p, func(v *procNow) { v.TUINote = "tmux is not installed on this computer" })
	if p.NeedsRestartFor("acceptEdits") {
		t.Fatal("a fallen-back process restarts for a mode claude -p sets by control request")
	}
}

// fakeTUIBridge records the spec, reports a missing tmux, then answers print-mode messages.
func fakeTUIBridge(t *testing.T, n *Node) (specFile string) {
	t.Helper()
	dir := t.TempDir()
	specFile = filepath.Join(dir, "spec.json")
	script := "#!/bin/sh\necho \"$@\" > " + filepath.Join(dir, "argv") + "\nIFS= read -r spec\nprintf '%s\\n' \"$spec\" > " + specFile + "\n" +
		`echo '{"type":"system","subtype":"persona_tui_fallback","reason":"tmux is not installed on this computer"}'` + "\n" +
		"while IFS= read -r line; do echo '{\"type\":\"system\",\"subtype\":\"init\"}'; echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}'; done\n"
	bin := filepath.Join(dir, "personad")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	n.bin = bin
	return specFile
}

// claude_interactive starts through the bridge; its fallback appears in the execution report and cooldown.
func TestInteractiveStartGoesThroughTheBridgeAndItsFallbackIsVisible(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	resetTUICooldown(t)
	n := codexTestNode(t)
	withFakeHub(t, n)
	specFile := fakeTUIBridge(t, n)
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"}, modelExecution{Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	var spec tuiSpec
	waitFor(t, "the bridge's spec", func() bool {
		raw, _ := os.ReadFile(specFile)
		return json.Unmarshal(bytes.TrimSpace(raw), &spec) == nil
	})
	if spec.Session != id || len(spec.TUI) == 0 || len(spec.Print) == 0 {
		t.Fatalf("spec %+v", spec)
	}
	joined := func(a []string) string { return " " + strings.Join(a, " ") + " " }
	if strings.Contains(joined(spec.TUI), " -p ") || strings.Contains(joined(spec.TUI), " stream-json ") {
		t.Fatalf("the interactive command keeps print flags: %q", spec.TUI)
	}
	if !strings.Contains(joined(spec.Print), " -p ") || !strings.Contains(joined(spec.TUI), " --session-id "+id+" ") {
		t.Fatalf("commands: tui %q print %q", spec.TUI, spec.Print)
	}
	var exec proto.AssistantExecution
	waitFor(t, "the print-mode execution report", func() bool {
		exec = n.assistantExecution(context.Background(), id)
		return exec.Mode == nodeassistant.ExecutionModePrint
	})
	if exec.Mode != nodeassistant.ExecutionModePrint || !strings.Contains(exec.ModeNote, "tmux is not installed") {
		t.Fatalf("the fallback is not in the execution report: %+v", exec)
	}
	if reason, cooling := tuiCooldown.Reason(time.Now()); !cooling || !strings.Contains(reason, "tmux") {
		t.Fatalf("no cooldown after a fallback: %q %v", reason, cooling)
	}
	if want, why := tuiWanted(modelExecution{Interactive: true}, false, false, spawnRound{}, ""); want || why == "" {
		t.Fatalf("a start during the cooldown: %v %q", want, why)
	}
}

// Without the setting nothing changes: claude -p itself, never the bridge.
func TestPrintModeStartNeverRunsTheBridge(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	resetTUICooldown(t)
	n := codexTestNode(t)
	withFakeHub(t, n)
	specFile := fakeTUIBridge(t, n)
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	if _, err := os.Stat(specFile); err == nil {
		t.Fatal("the bridge ran without claude_interactive")
	}
	if exec := n.assistantExecution(context.Background(), id); exec.Mode != "" {
		t.Fatalf("a print-mode conversation reports a mode: %+v", exec)
	}
}

// A failed interactive start explains itself, then hands input to print mode and inherits its output and status.
func TestBridgeFallsBackToPrintModeVisibly(t *testing.T) {
	testBridgePrintFallback(t, false)
	t.Run("unavailable_journal", func(t *testing.T) { testBridgePrintFallback(t, true) })
}

func testBridgePrintFallback(t *testing.T, unavailableJournal bool) {
	dir, printer, journal := tuisubmittest.PrintCommand(t, unavailableJournal)
	spec, _ := json.Marshal(tuiSpec{Session: "s1", Cwd: dir, TUI: []string{"claude"}, Print: []string{printer}, InputJournal: journal})
	tuisubmittest.CheckPrintFallback(t, unavailableJournal, tuiFallbackSubtype, spec, AssistantTUI)
}

// A message contributes its texts and image files without treating its first character as a mode switch.
// The mode line keeps a process whose shell still runs.
func TestTUIInitializeReportsUnchangedBackgroundTasks(t *testing.T) {
	const screen = "bypass permissions on · 1 shell"
	var out bytes.Buffer
	b := &tuiBridge{out: tuisubmit.NewStream(&out), tr: tuisubmit.NewTranslator()}
	b.screenState(screen)
	out.Reset()
	b.control(context.Background(), []byte(`{"type":"control_request","request_id":"r","request":{"subtype":"initialize"}}`), true)
	b.screenState(screen)
	if !bytes.Contains(out.Bytes(), []byte(`"subtype":"background_tasks_changed"`)) {
		t.Fatalf("initialize did not re-emit the unchanged snapshot: %s", out.Bytes())
	}
}

// An untypeable message fails its turn and the messages behind it; one found during a turn fails that turn at its end.
func TestUndeliveredMessagesFailTheirTurn(t *testing.T) {
	tuisubmittest.CheckUndelivered(t, func(out io.Writer, dir string, typeText func(context.Context, string) error) tuisubmittest.UndeliveredBridge {
		b := &tuiBridge{out: tuisubmit.NewStream(out), stderr: io.Discard, dir: dir, tr: tuisubmit.NewTranslator(), typeText: typeText}
		return tuisubmittest.UndeliveredBridge{Mu: &b.mu, Out: b.out, Tr: b.tr, Loop: b.submitLoop}
	})
}

// The bridge gives back a message it has not started typing, by its delivery ID.
func TestInteractiveQueueWithdrawsOneMessageByID(t *testing.T) {
	tuisubmittest.CheckWithdraw(t, func(t *testing.T, b *tuisubmittest.WithdrawBridge) tuisubmittest.WithdrawNode {
		n, p, _ := queueTestProcAs(t, func(s *procNow) { s.TUI, s.InputJournal, s.Stdin = true, b.Journal, b })
		b.Control = func(line []byte) bool {
			return (&tuiBridge{out: b.Out, waiting: b.Waiting}).control(t.Context(), line, true)
		}
		return tuisubmittest.WithdrawNode{
			Read: func(printed io.Reader) { n.readAssistant(p, printed) },
			Row:  func() proto.Session { return n.assistantSessionsIn(nil)[0] },
			Write: func(id, text string, midTurn bool, images ...proto.Image) error {
				n.echoes.AppendRecordForTest(p.ID(), &transcriptindex.EchoRecord{ClientMsgID: id})
				if !midTurn {
					p.ReleaseTurn() // so this message starts one
				}
				return tellClaude(p, agentexec.ProcessInput{Text: text, RecoverID: wireids.ClientMsgID(id), Images: images, Content: contentOf([]map[string]any{{"type": "text", "text": text}})})
			},
			Call: func(method string, params map[string]any) (proto.QueueEdit, string, error) {
				params["session_id"] = p.ID()
				raw, _ := json.Marshal(params)
				out, err := n.handleMethod(t.Context(), method, raw)
				edit, _ := out.(proto.QueueEdit)
				return edit, refusalCode(err), err
			},
		}
	})
	n, p, _ := queueTestProc(t, "B", "C") // print mode
	c := n.assistantSessionsIn(nil)[0].Capabilities
	_, err := request(t, n, proto.MethodSessionQueueWithdraw, map[string]any{"session_id": queueTestID, "client_msg_id": "a"})
	if refusalCode(err) != "queue_changed" || c.QueueWithdraw != nil || !slices.Equal(queuedNow(p), []string{"B", "C"}) {
		t.Fatalf("print mode = %v, %+v, left %q", err, c, queuedNow(p))
	}
}

// Control requests during startup are answered by the bridge; only queued messages reach the print-mode fallback.
func TestFallbackForwardsOnlyMessages(t *testing.T) {
	dir, printer, _ := tuisubmittest.PrintCommand(t, false)
	// This tmux -D exits after 1s and other commands fail at once; slower failures made retries race the 10s wait.
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\n[ \"$1\" = -D ] && /bin/sleep 1\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	spec, _ := json.Marshal(tuiSpec{Session: "s1", Cwd: dir, TUI: []string{"claude"}, Print: []string{printer}})
	control := `{"type":"control_request","request_id":"r1","request":{"subtype":"set_permission_mode","mode":"acceptEdits"}}`
	message := `{"type":"user","message":{"content":[{"type":"text","text":"hi"}]}}`
	r, w := io.Pipe()
	out, errb := tuisubmittest.Output{CloseAt: "got ", Closer: w}, tuisubmittest.Output{}
	defer time.AfterFunc(10*time.Second, func() { _ = w.Close() }).Stop()
	go func() { _, _ = io.WriteString(w, string(spec)+"\n"+control+"\n"+message+"\n") }()
	if status := AssistantTUI(nil, r, &out, &errb); status != 7 {
		t.Fatalf("status %d, stderr %s", status, errb.String())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"request_id":"r1"`) || !strings.Contains(lines[1], tuiFallbackSubtype) ||
		lines[2] != "got "+message {
		t.Fatalf("output:\n%s", out.String())
	}
}

// Compacting a stopped conversation starts through the bridge when claude_interactive is set, not print mode.
func TestCompactingAStoppedConversationKeepsInteractive(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	resetTUICooldown(t)
	n := codexTestNode(t)
	fh := withFakeHub(t, n)
	cwd := t.TempDir()
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "claude", text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.stopAssistant(id) })
	st, _ := n.state.get(id)
	transcript := filepath.Join(n.assistantConfigPath(st.ConfigDir), "projects", nodeassistant.W122GuestClaudeProjectName(cwd), id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user","message":{"role":"user","content":"hello"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.localTranscripts.Paths().SetNow(id, transcript)
	n.stopAssistant(id)
	specFile := fakeTUIBridge(t, n)
	fh.mu.Lock()
	fh.model = map[string]any{"launcher": "claude", "claude_interactive": true}
	fh.mu.Unlock()
	if err := n.assistantCompact(context.Background(), id, false); err != nil {
		t.Fatal(err)
	}
	var spec tuiSpec
	waitFor(t, "the bridge's spec", func() bool {
		raw, _ := os.ReadFile(specFile)
		return json.Unmarshal(bytes.TrimSpace(raw), &spec) == nil
	})
	if spec.Session != id || !spec.Resume || len(spec.TUI) == 0 {
		t.Fatalf("the compaction's start did not go through the bridge: %+v", spec)
	}
}

// A print-mode fallback that prints nothing and exits is a failed start, so the send is refused.
func TestFallbackThatDiesIsAFailedStart(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	resetTUICooldown(t)
	n := codexTestNode(t)
	withFakeHub(t, n)
	dir := t.TempDir()
	bin := filepath.Join(dir, "personad")
	script := "#!/bin/sh\nIFS= read -r spec\n" +
		`echo '{"reason":"tmux is not installed on this computer","subtype":"persona_tui_fallback","type":"system"}'` + "\n" +
		"echo 'the launcher refused to start' >&2\nexit 1\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	n.bin = bin
	if id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"}, modelExecution{Interactive: true}); err == nil {
		n.stopAssistant(id)
		t.Fatal("a fallback that exited at once was taken as a start")
	} else if !strings.Contains(err.Error(), "the launcher refused to start") {
		t.Fatalf("the start error does not say why: %v", err)
	}
}

// A print-mode command that cannot even be run gets no fallback notice: the bridge exits 1 having printed nothing.
func TestFallbackThatCannotRunSaysNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir) // no tmux
	spec, _ := json.Marshal(tuiSpec{Session: "s1", Cwd: dir, TUI: []string{"claude"}, Print: []string{filepath.Join(dir, "missing")}})
	r, w := io.Pipe()
	defer w.Close() // stdin stays open while the start fails, as the node's does
	go func() { _, _ = io.WriteString(w, string(spec)+"\n") }()
	var out, errb tuisubmittest.Output
	if status := AssistantTUI(nil, r, &out, &errb); status != 1 || out.Len() != 0 {
		t.Fatalf("status %d, output %q", status, out.String())
	}
	if !strings.Contains(errb.String(), "start claude -p") {
		t.Fatalf("stderr: %s", errb.String())
	}
}

// A start command over tmux's 16 KB limit must still run in tmux instead of falling back.
func TestALongInteractiveCommandStartsInTmux(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	long := strings.Repeat("a'b ", 10000) // 40 KB, quotes included
	b := &tuiBridge{spec: tuiSpec{Cwd: t.TempDir(),
		TUI: []string{"/bin/sh", "-c", `printf 'persona-long-ok %s\n' "${#1}"; exec sleep 30`, "sh", long}}}
	if err := b.launch(); err != nil {
		t.Fatal(err)
	}
	defer b.shutdown()
	var plain string
	defer func() {
		if t.Failed() {
			t.Logf("screen %q, tmux printed %q", plain, b.clientOut.lines(3))
		}
	}()
	waitWithin(t, 10*time.Second, "the long command to run in tmux", func() bool {
		plain, _, _ = b.screens(context.Background())
		return strings.Contains(plain, "persona-long-ok 40000")
	})
}

// A tmux start failure reports its own output in the node log and execution report.
func TestATmuxThatRefusesToStartSaysWhy(t *testing.T) {
	dir := t.TempDir()
	fake := "#!/bin/sh\ncase \"$1\" in\n-D) echo 'tmux: unknown option -- D' >&2; exit 1;;\n" +
		"*) echo \"no server running on $2\" >&2; exit 1;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	b := &tuiBridge{spec: tuiSpec{Cwd: dir, TUI: []string{"claude"}}}
	defer b.shutdown()
	err := b.launch()
	if err == nil || !strings.Contains(err.Error(), "tmux exited before Claude Code was ready (status 1): tmux: unknown option -- D") {
		t.Fatalf("start failed with %v", err)
	}
}

// A message with no model pick keeps the conversation's launcher and claude_interactive switch.
func TestAMessageWithNoModelPickKeepsInteractive(t *testing.T) {
	fakeClaudeHome(t, "while read line; do echo '{\"type\":\"system\",\"subtype\":\"init\"}'; done\n")
	resetTUICooldown(t)
	n := codexTestNode(t)
	withFakeHub(t, n)
	cwd := t.TempDir()
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: cwd, launcher: "claude", text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	n.stopAssistant(id)
	specFile := fakeTUIBridge(t, n)
	if _, err := n.admitAssistant(context.Background(), assistantMessage{id: id, cwd: cwd, text: "a supervision message"}, modelExecution{Interactive: true}); err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	var spec tuiSpec
	waitFor(t, "the bridge's spec", func() bool {
		raw, _ := os.ReadFile(specFile)
		return json.Unmarshal(bytes.TrimSpace(raw), &spec) == nil
	})
	if spec.Session != id {
		t.Fatalf("spec %+v", spec)
	}
}

// Claude and its MCP server/hooks must descend from the bridge so mcpAssistantOf sees them, even with a slow tmux server.
func TestInteractiveClaudeCodeDescendsFromTheBridge(t *testing.T) {
	real, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}
	slow := t.TempDir() // a tmux whose server listens 300 ms late
	if err := os.WriteFile(filepath.Join(slow, "tmux"), []byte("#!/bin/sh\n[ \"$1\" = -D ] && /bin/sleep 0.3\nexec "+real+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	n := codexTestNode(t)
	n.mu.Lock()
	n.processes.Register("main-chat", "", testProc(agentexec.ProcessStart{ID: "main-chat", Cmd: &exec.Cmd{Process: self}}))
	n.mu.Unlock()
	for _, path := range []string{os.Getenv("PATH"), slow + string(os.PathListSeparator) + os.Getenv("PATH")} {
		t.Setenv("PATH", path)
		dir := t.TempDir()
		child := filepath.Join(dir, "child")
		b := &tuiBridge{spec: tuiSpec{Cwd: dir, TUI: []string{"/bin/sh", "-c", `sleep 30 & echo $! > "$1.tmp"; mv "$1.tmp" "$1"; wait`, "sh", child}}}
		if err := b.launch(); err != nil {
			b.shutdown()
			t.Fatal(err)
		}
		var pid int
		waitFor(t, "the pane's child", func() bool {
			raw, err := os.ReadFile(child)
			return err == nil && json.Unmarshal(bytes.TrimSpace(raw), &pid) == nil
		})
		line := lineage(pid, parentPID)
		id, _, ok := n.mcpAssistantOf(pid, nil, parentPID, "main-chat")
		b.shutdown()
		if !slices.Contains(line, os.Getpid()) {
			t.Fatalf("tmux %s: the pane's child (pid %d) does not descend from the bridge (pid %d): %v", b.tm.Bin, pid, os.Getpid(), line)
		}
		if !ok || id != "main-chat" {
			t.Fatalf("tmux %s: the node does not take the pane's MCP server for the assistant's: %q %v", b.tm.Bin, id, ok)
		}
	}
}

// The pane gets claude -p's PWD, not the symlinked folder tmux was told to use.
func TestTheInteractivePaneGetsThePrintModePWD(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not installed")
	}
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pwd  string
		set  bool
		want string
	}{{"", false, physical}, {link, true, link}} {
		t.Setenv("PWD", c.pwd)
		if !c.set {
			os.Unsetenv("PWD") // claude -p from a node with no PWD: its shell takes the folder's real path
		}
		got := filepath.Join(real, "pwd")
		b := &tuiBridge{spec: tuiSpec{Cwd: link, TUI: []string{"/bin/sh", "-c", `printf '%s' "$PWD" > "$1.tmp"; mv "$1.tmp" "$1"; exec sleep 30`, "sh", got}}}
		if err := b.launch(); err != nil {
			t.Fatal(err)
		}
		var raw []byte
		waitFor(t, "the pane's PWD", func() bool { raw, err = os.ReadFile(got); return err == nil })
		b.shutdown()
		if string(raw) != c.want {
			t.Fatalf("PWD set %v (%q): the pane has %q, claude -p %q", c.set, c.pwd, raw, c.want)
		}
		os.Remove(got)
	}
}

// The fallback gets the node's claude -p environment (PWD here), not exec's folder-derived PWD.
func TestFallbackGetsThePrintModePWD(t *testing.T) {
	dir := t.TempDir()
	real := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	printer := filepath.Join(dir, "print")
	if err := os.WriteFile(printer, []byte("#!/bin/sh\nprintf 'pwd %s\\n' \"$PWD\"\nwhile IFS= read -r l; do :; done\nexit 7\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir) // no tmux
	t.Setenv("PWD", "")
	os.Unsetenv("PWD")
	spec, _ := json.Marshal(tuiSpec{Session: "s1", Cwd: link, TUI: []string{"claude"}, Print: []string{printer}})
	r, w := io.Pipe()
	out, errb := tuisubmittest.Output{CloseAt: "pwd ", Closer: w}, tuisubmittest.Output{}
	defer time.AfterFunc(10*time.Second, func() { _ = w.Close() }).Stop()
	go func() { _, _ = io.WriteString(w, string(spec)+"\n"+`{"type":"user","message":{"content":"hi"}}`+"\n") }()
	if status := AssistantTUI(nil, r, &out, &errb); status != 7 {
		t.Fatalf("status %d, stderr %s", status, errb.String())
	}
	if !strings.Contains(out.String(), "pwd "+physical+"\n") {
		t.Fatalf("the fallback's PWD, want %q:\n%s", physical, out.String())
	}
}

func TestTUIStopBeforeNodeWrite(t *testing.T) { checkStopBeforeWrite(t, false) }

func TestTUICooldownStop(t *testing.T) { checkStopBeforeWrite(t, true) }

func checkStopBeforeWrite(t *testing.T, cooldown bool) {
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	dest := filepath.Join(t.TempDir(), "received")
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho \"$line\" > "+dest+"\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do :; done\n") // reads on: a later message still finds it
	resetTUICooldown(t)
	n := codexTestNode(t)
	withFakeHub(t, n)
	fakeTUIBridge(t, n)
	id, err := n.admitAssistant(t.Context(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"}, modelExecution{Interactive: true, OriginKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	tuisubmittest.CheckStopBeforeWrite(t, id, n.tuiInputPath(id), dest, cooldown, func() int64 { // the stand-in tracks no input: from here on its bridge would
		p, path := n.localSessionProc(id), n.tuiInputPath(id)
		if p.StartedWith().InputJournal != path {
			t.Errorf("the bridge of an interactive start tracks %q, want %q", p.StartedWith().InputJournal, path)
		}
		at, _ := n.state.stopped(id, proto.StopUser)
		return at
	}, func(method string, raw []byte) error {
		if method == "session.send" && !cooldown {
			resetTUICooldown(t) // the stand-in of the message before fell back: this one is asked to run interactively too
		}
		_, err := n.handleMethod(t.Context(), method, raw)
		if method == "session.interrupt" {
			resetTUICooldown(t)
			if cooldown {
				tuiCooldown.Hold("no tmux", time.Now().Add(tuiRetryAfter))
			}
			n.state.update(id, func(st *sessionState) bool { st.RuntimeAssistant = true; return true })
		}
		return err
	}, func() string {
		row := proto.Session{SessionID: id, Status: proto.StatusIdle}
		n.decorateAssistantExitError(&row)
		if st, _ := n.state.get(id); !st.StopCause.UserStopped() {
			return "it no longer counts as stopped"
		}
		return row.TurnError
	}, func(w io.WriteCloser) error {
		p := n.localSessionProc(id)
		if p == nil {
			return os.ErrProcessDone
		}
		held := unanswered(p)
		return tellClaude(testProc(agentexec.ProcessStart{InputJournal: n.tuiInputPath(id), Stdin: w}), held[len(held)-1])
	})
}

func TestRunnerInputLaunchHandover(t *testing.T) {
	tuisubmittest.CheckRunnerInput(t, func(s agentexec.ProcessStart) *nodeassistant.Process {
		p := testProc(s)
		p.WatchedOn(&nodeassistant.Runner{}, nil, false)
		raw, err := json.Marshal(recordOf(p, 0))
		var rec runnerRecord
		if err != nil || json.Unmarshal(raw, &rec) != nil {
			t.Fatalf("runner record: %s, %v", raw, err)
		}
		start := rec.start("claude", false, nil, s.Stdin, "")
		start.TUI = rec.TUI
		return testProc(start)
	}, func(p *nodeassistant.Process, in agentexec.ProcessInput) error { return tellClaude(p, in) })
}
