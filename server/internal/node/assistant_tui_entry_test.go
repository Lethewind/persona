//go:build !node_shard || node_assistant

package node

// Entry-level TUI tests driving the full *Node assembly (fake hub, admission, compact, withdrawal, process
// lineage and stop/send orchestration). Pure bridge and owner rules live in server/internal/node/assistant/tui.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tui"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit/tuisubmittest"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type tuiEntrySpec struct {
	Session      string   `json:"session"`
	Cwd          string   `json:"cwd"`
	ConfigDirs   []string `json:"config_dirs"`
	Resume       bool     `json:"resume"`
	AcceptBypass bool     `json:"accept_bypass"`
	TUI          []string `json:"tui"`
	Print        []string `json:"print"`
}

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

// entrySubmitLoop drives the public tuisubmit submitter for node-entry journal tests without exporting bridge internals.
func entrySubmitLoop(t *testing.T, sessionID string) func(context.Context, *tuisubmittest.Bridge) {
	t.Helper()
	return func(ctx context.Context, k *tuisubmittest.Bridge) {
		out, tr := tuisubmit.NewStream(tuisubmittest.Notices(k)), tuisubmit.NewTranslator()
		emit := func(outcomes []devicewire.ModelInputReport) {
			for _, in := range outcomes {
				out.Emit(map[string]any{"type": "persona_input_delivery", "client_msg_id": in.ClientMsgID, "model_line": in.ModelLine, "state": in.State})
			}
		}
		undelivered := func(err error, count int) {
			for _, ev := range tr.Undelivered(err, count) {
				out.Emit(ev)
			}
		}
		transcript := func() string { return tuisubmit.FindTranscript([]string{k.Config}, sessionID) }
		tuisubmit.NewSubmitter(k.Journal, "", k.Pane).Typing(t.TempDir(), k.TypeText, transcript).Following(tr).Telling(io.Discard, emit, undelivered).Loop(ctx, k.Replay, k.Lines)
	}
}

func TestTUIOwnerInputSendersAndSupervisionRound(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	policy := prompts.RenderSupervisionInstructions()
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
		recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.TaskID = map[bool]string{true: "task"}[task]; return task })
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
	tuisubmittest.CheckLookedAt(t, tui.InputPath(n.dir, p.ID()), p.Stop)
}

func TestTUIOwnerInputsAcrossStopAndNodeWrites(t *testing.T) {
	setup := func(t *testing.T) (*Node, *tuisubmittest.Session, func(context.Context, *tuisubmittest.Bridge)) {
		n, _ := testNode(t)
		s := tuisubmittest.NewSession(t, sidA, tui.InputPath(n.dir, sidA))
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), RuntimeAssistant: true})
		return n, s, entrySubmitLoop(t, sidA)
	}
	t.Run("stop", func(t *testing.T) {
		n, s, submit := setup(t)
		s.CheckSendAfterStop(func() { _ = interruptAssistantEntry(n, sidA) }, func() { n.tuiOwner().Recover(t.Context(), n.firstPromptParent, n.serveCtx, sidA) }, submit)
	})
	t.Run("accepted before the send is answered, not after it was given up on", func(t *testing.T) {
		n, s, submit := setup(t)
		in := &struct{ io.WriteCloser }{} // the session gives every message a sink of its own
		p := testProc(agentexec.ProcessStart{ID: sidA, Agent: "claude", Stdin: in, InputJournal: tui.InputPath(n.dir, sidA)})
		s.CheckNodeWrites(&in.WriteCloser, func(id string, content ...map[string]any) error {
			return tellClaude(p, agentexec.ProcessInput{RecoverID: wireids.ClientMsgID(id), Content: contentOf(content)})
		}, func() { _ = interruptAssistantEntry(n, sidA) }, submit)
	})
}

// The bridge gives back a message it has not started typing, by its delivery ID; print mode refuses and preserves queue.
func TestInteractiveQueueWithdrawsOneMessageByID(t *testing.T) {
	tuisubmittest.CheckWithdraw(t, func(t *testing.T, b *tuisubmittest.WithdrawBridge) tuisubmittest.WithdrawNode {
		n, p, _ := queueTestProcAs(t, func(s *procNow) { s.TUI, s.InputJournal, s.Stdin = true, b.Journal, b })
		b.Control = func(line []byte) bool {
			var c struct {
				Type      string         `json:"type"`
				RequestID string         `json:"request_id"`
				Request   map[string]any `json:"request"`
			}
			if json.Unmarshal(line, &c) != nil || c.Type != "control_request" {
				return false
			}
			if subtype, _ := c.Request["subtype"].(string); subtype == tuisubmit.WithdrawRequest {
				token, _ := c.Request["message_uuid"].(string)
				outcomes, withdrawn, err := b.Waiting.Withdraw(token)
				for _, in := range outcomes {
					b.Out.Emit(map[string]any{"type": "persona_input_delivery", "client_msg_id": in.ClientMsgID, "model_line": in.ModelLine, "state": in.State})
				}
				b.Out.AnswerWith(c.RequestID, b.Waiting.Answer(withdrawn), err)
			} else {
				b.Out.Answer(c.RequestID, fmt.Errorf("%s is not available while the assistant runs in interactive Claude Code", subtype))
			}
			return true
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

func requireTmuxForeground(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}
	if out, err := exec.Command(bin, "-V").CombinedOutput(); err == nil {
		ver := strings.TrimSpace(string(out))
		var major, minor int
		if n, _ := fmt.Sscanf(strings.TrimPrefix(strings.TrimPrefix(ver, "tmux "), "next-"), "%d.%d", &major, &minor); n == 2 && (major < 3 || (major == 3 && minor < 2)) {
			t.Skipf("interactive Claude Code requires tmux 3.2 or later (-D); found %s", ver)
		}
	}
	return bin
}

// Claude and its MCP server/hooks must descend from the bridge so mcpAssistantOf sees them, even with a slow tmux server.
func TestInteractiveClaudeCodeDescendsFromTheBridge(t *testing.T) {
	if os.Getenv("GO_WANT_ASSISTANT_TUI_BRIDGE") == "1" {
		os.Exit(tui.AssistantTUI(nil, nil, os.Stdin, os.Stdout, os.Stderr))
	}
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	real := requireTmuxForeground(t)
	slow := t.TempDir() // a tmux whose server listens 300 ms late
	writeExecutable(t, filepath.Join(slow, "tmux"), "#!/bin/sh\n[ \"$1\" = -D ] && /bin/sleep 0.3\nexec "+real+" \"$@\"\n")
	n, origPath := codexTestNode(t), os.Getenv("PATH")
	for _, tc := range []struct{ name, path string }{
		{"direct", origPath},
		{"slow_server", slow + string(os.PathListSeparator) + origPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			dir := t.TempDir()
			child := filepath.Join(dir, "child")
			cmd := exec.Command(os.Args[0], "-test.run=^TestInteractiveClaudeCodeDescendsFromTheBridge$")
			cmd.Env = append(os.Environ(), "GO_WANT_ASSISTANT_TUI_BRIDGE=1")
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr tuisubmittest.Output
			cmd.Stdout, cmd.Stderr = io.Discard, &stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited, stopped := make(chan error, 1), false
			go func() { exited <- cmd.Wait() }()
			defer func() {
				if stopped {
					return
				}
				_ = stdin.Close()
				if cmd.Process != nil {
					_ = cmd.Process.Signal(syscall.SIGTERM)
				}
				select {
				case <-exited:
				case <-time.After(5 * time.Second):
					if cmd.Process != nil {
						_ = cmd.Process.Kill()
					}
					<-exited
				}
			}()
			proc := testProc(agentexec.ProcessStart{ID: "main-chat", Cmd: cmd})
			n.mu.Lock()
			n.processes.Register("main-chat", "", proc)
			n.mu.Unlock()
			t.Cleanup(func() { n.mu.Lock(); n.processes.Forget("main-chat", "", proc); n.mu.Unlock() })
			spec, _ := json.Marshal(tuiEntrySpec{Session: "main-chat", Cwd: dir,
				TUI: []string{"/bin/sh", "-c", `sleep 30 & echo $! > "$1.tmp"; mv "$1.tmp" "$1"; wait`, "sh", child}, Print: []string{"/bin/sh", "-c", "exit 1"}})
			if _, err := stdin.Write(append(spec, '\n')); err != nil {
				t.Fatal(err)
			}
			var pid int
			waitFor(t, "the pane's child", func() bool {
				select {
				case err := <-exited:
					stopped = true
					t.Fatalf("%s: bridge exited early (%v): %s", tc.name, err, stderr.String())
				default:
				}
				raw, err := os.ReadFile(child)
				return err == nil && json.Unmarshal(bytes.TrimSpace(raw), &pid) == nil
			})
			line := lineage(pid, parentPID)
			id, _, ok := n.mcpAssistantOf(pid, nil, parentPID, "main-chat")
			if !slices.Contains(line, cmd.Process.Pid) {
				t.Fatalf("%s: child (pid %d) does not descend from bridge (pid %d): %v (stderr: %s)", tc.name, pid, cmd.Process.Pid, line, stderr.String())
			}
			if !ok || id != "main-chat" {
				t.Fatalf("%s: node did not attribute pane MCP server: %q %v", tc.name, id, ok)
			}
		})
	}
}

// The real tuiRecoveryHost enforces hub origin/interactive/visitor/inbox gates, fails closed on unattested
// categories, and passes OriginDecisionRequired to admitAssistant.
func TestTUIRecoveryHostGatesAndAttestation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	for _, tc := range []struct {
		name  string
		model map[string]any
	}{
		{"model_unavailable", nil},
		{"origin_unknown", map[string]any{"launcher": "claude", "claude_interactive": true}},
		{"not_interactive", map[string]any{"launcher": "claude", "origin_known": true, "claude_interactive": false}},
		{"visitor", map[string]any{"launcher": "claude", "origin_known": true, "claude_interactive": true, "visitor": true}},
		{"inbox", map[string]any{"launcher": "claude", "origin_known": true, "claude_interactive": true, "origin": "inbox"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetTUICooldown(t)
			n := codexTestNode(t)
			fh := withFakeHub(t, n)
			specFile := fakeTUIBridge(t, n)
			recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), RuntimeAssistant: true})
			if err := tuisubmit.AcceptInput(tui.InputPath(n.dir, sidA), tuisubmittest.Line("pending input")); err != nil {
				t.Fatal(err)
			}
			fh.mu.Lock()
			fh.model = tc.model
			fh.mu.Unlock()
			n.tuiOwner().Recover(t.Context(), n.firstPromptParent, n.serveCtx, sidA)
			if p := n.localSessionProc(sidA); p != nil {
				n.stopAssistant(sidA)
				t.Fatalf("%s unexpectedly restarted a process", tc.name)
			}
			if _, err := os.Stat(specFile); err == nil {
				t.Fatalf("%s unexpectedly started the TUI bridge", tc.name)
			}
		})
	}
	t.Run("attested_restart_and_fail_closed_categories", func(t *testing.T) {
		resetTUICooldown(t)
		n := codexTestNode(t)
		fh := withFakeHub(t, n)
		specFile := fakeTUIBridge(t, n)
		cwd := t.TempDir()
		recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: cwd, RuntimeAssistant: true})
		n.mu.Lock()
		if n.assistantPrepared == nil {
			n.assistantPrepared = map[string]assistantPrepareState{}
		}
		n.assistantPrepared[assistantPrepareDir(cwd)] = assistantPrepareState{categories: "cat-default", categoriesKnown: true}
		n.mu.Unlock()
		if err := tuisubmit.AcceptInput(tui.InputPath(n.dir, sidA), tuisubmittest.Line("pending input")); err != nil {
			t.Fatal(err)
		}
		fh.mu.Lock()
		fh.model = map[string]any{"launcher": "claude", "origin_known": true, "claude_interactive": true}
		fh.mu.Unlock()
		n.tuiOwner().Recover(t.Context(), n.firstPromptParent, n.serveCtx, sidA)
		defer n.stopAssistant(sidA)
		if val, known := n.processCategories(cwd, sidA); known || val != "" {
			t.Fatalf("unattested categories not failed closed: val=%q known=%v", val, known)
		}
		var spec tuiEntrySpec
		waitFor(t, "the recovered bridge spec", func() bool {
			raw, _ := os.ReadFile(specFile)
			return json.Unmarshal(bytes.TrimSpace(raw), &spec) == nil
		})
		if spec.Session != sidA {
			t.Fatalf("recovered spec=%+v want session %s", spec, sidA)
		}
	})
}

// Background damaged-journal recovery warnings must not attach to an already registered replacement process,
// whereas unconfirmed delivery receipts still resolve the current process.
func TestTUIDamagedJournalWarningDoesNotAttachToReplacementProcess(t *testing.T) {
	n, _ := testNode(t)
	recordtest.Put(n.state, sidA, recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), RuntimeAssistant: true})
	replacement := testProc(agentexec.ProcessStart{ID: sidA, Agent: "claude"})
	n.mu.Lock()
	n.processes.Register(sidA, "", replacement)
	n.mu.Unlock()
	t.Cleanup(func() { n.mu.Lock(); n.processes.Forget(sidA, "", replacement); n.mu.Unlock() })
	path := tui.InputPath(n.dir, sidA)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.tuiOwner().Recover(t.Context(), n.firstPromptParent, n.serveCtx, sidA)
	if damaged, err := filepath.Glob(path + ".damaged-*"); err != nil || len(damaged) == 0 {
		t.Fatalf("damaged journal was not quarantined: matches=%v err=%v", damaged, err)
	}
	n.mu.Lock()
	_, attached := n.exitErrors[sidA]
	n.mu.Unlock()
	if attached {
		t.Fatal("background damaged-journal warning attached to the registered replacement process")
	}
	tuiRecoveryHost{n: n}.RememberDeliveryUnknown(sidA, "unconfirmed delivery", nil, true)
	n.mu.Lock()
	exitErr, attached := n.exitErrors[sidA]
	n.mu.Unlock()
	if !attached || exitErr.kind != "delivery_unknown" {
		t.Fatalf("unconfirmed receipt not preserved for current process: attached=%v err=%+v", attached, exitErr)
	}
}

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
	var spec tuiEntrySpec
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
	if reason, cooling := tui.Cooldown().Reason(time.Now()); !cooling || !strings.Contains(reason, "tmux") {
		t.Fatalf("no cooldown after a fallback: %q %v", reason, cooling)
	}
	if want, why := tui.Wanted(true, false, false, "", ""); want || why == "" {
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
	st, _ := recordtest.Get(n.state, id)
	transcript := filepath.Join(n.profiles().ConfigPath(st.ConfigDir), "projects", sessionassistant.ClaudeProjectName(cwd), id+".jsonl")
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
	var spec tuiEntrySpec
	waitFor(t, "the bridge's spec", func() bool {
		raw, _ := os.ReadFile(specFile)
		return json.Unmarshal(bytes.TrimSpace(raw), &spec) == nil
	})
	if spec.Session != id || !spec.Resume || len(spec.TUI) == 0 {
		t.Fatalf("the compaction's start did not go through the bridge: %+v", spec)
	}
}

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
	var spec tuiEntrySpec
	waitFor(t, "the bridge's spec", func() bool {
		raw, _ := os.ReadFile(specFile)
		return json.Unmarshal(bytes.TrimSpace(raw), &spec) == nil
	})
	if spec.Session != id {
		t.Fatalf("spec %+v", spec)
	}
}

func TestTUIStopBeforeNodeWrite(t *testing.T) { checkStopBeforeWrite(t, false) }

func TestTUICooldownStop(t *testing.T) { checkStopBeforeWrite(t, true) }

func checkStopBeforeWrite(t *testing.T, cooldown bool) {
	if runtime.GOOS == "windows" {
		t.Skip("interactive Claude Code uses a Unix terminal")
	}
	dest := filepath.Join(t.TempDir(), "received")
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho \"$line\" > "+dest+"\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nwhile read line; do :; done\n")
	resetTUICooldown(t)
	n := codexTestNode(t)
	withFakeHub(t, n)
	fakeTUIBridge(t, n)
	id, err := n.admitAssistant(t.Context(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"}, modelExecution{Interactive: true, OriginKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	tuisubmittest.CheckStopBeforeWrite(t, id, tui.InputPath(n.dir, id), dest, cooldown, func() int64 {
		p, path := n.localSessionProc(id), tui.InputPath(n.dir, id)
		if p.StartedWith().InputJournal != path {
			t.Errorf("the bridge of an interactive start tracks %q, want %q", p.StartedWith().InputJournal, path)
		}
		at, _ := n.state.Stopped(id, proto.StopUser)
		return at
	}, func(method string, raw []byte) error {
		if method == "session.send" && !cooldown {
			resetTUICooldown(t)
		}
		_, err := n.handleMethod(t.Context(), method, raw)
		if method == "session.interrupt" {
			resetTUICooldown(t)
			if cooldown {
				tui.Cooldown().Hold("no tmux", time.Now().Add(10*time.Minute))
			}
			recordtest.Edit(n.state, id, func(st *recordtest.Row) bool { st.RuntimeAssistant = true; return true })
		}
		return err
	}, func() string {
		row := proto.Session{SessionID: id, Status: proto.StatusIdle}
		n.decorateAssistantExitError(&row)
		if st, _ := recordtest.Get(n.state, id); !st.StopCause.UserStopped() {
			return "it no longer counts as stopped"
		}
		return row.TurnError
	}, func(w io.WriteCloser) error {
		p := n.localSessionProc(id)
		if p == nil {
			return os.ErrProcessDone
		}
		held := unanswered(p)
		return tellClaude(testProc(agentexec.ProcessStart{InputJournal: tui.InputPath(n.dir, id), Stdin: w}), held[len(held)-1])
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
