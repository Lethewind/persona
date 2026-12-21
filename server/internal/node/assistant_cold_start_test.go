//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// A slow shell and a delayed CLI acknowledgment must not trip the startup deadline.
func TestAssistantColdStartSlowShell(t *testing.T) {
	testkit.Slow(t, "a shell that takes 12 s to start and a CLI that takes 4 s to answer")
	f := cliTest(t)
	writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), `if [[ "$ZSH_EXECUTION_STRING" = *'__PERSONA_ASSISTANT_SHELL_READY__'* ]]; then echo 'shell plugin initialization' >&2; sleep 12; fi`+"\n")
	script := strings.Replace(fakeCLI, "while IFS= read -r line; do", "sleep 4\nwhile IFS= read -r line; do", 1)
	fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+script, 0o700)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	start := time.Now()
	id, err := f.n.assistantSend(ctx, "", t.TempDir(), "claude", "hello", nil, "acceptEdits", "high", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 16*time.Second {
		t.Fatal("slow shell/ACK fixture did not delay startup")
	}
	f.idle(t, id)
	controlTranscript(t, f, id)
	checkControlState(t, f, id, "acceptEdits", "high")
	p := f.proc(id)
	p.mu.Lock()
	shellMS := p.shellReadyAt.Sub(p.born).Milliseconds()
	p.mu.Unlock()
	t.Logf("shell initialization elapsed_ms=%d; cold send elapsed_ms=%d; user inputs=1", shellMS, time.Since(start).Milliseconds())
	if shellMS < 12000 {
		t.Fatalf("shell fixture did not delay 12 seconds: %dms", shellMS)
	}
	if got := strings.Count(f.file("stdin.jsonl"), `"type":"user"`); got != 1 {
		t.Fatalf("user inputs = %d", got)
	}
}

func shortControlWaits(t *testing.T) {
	t.Helper()
	control, startup := assistantControlTimeout, assistantStartupTimeout
	assistantControlTimeout, assistantStartupTimeout = time.Second, 2*time.Second
	t.Cleanup(func() { assistantControlTimeout, assistantStartupTimeout = control, startup })
	shortStartRetries(t, time.Millisecond)
}

func TestAssistantColdStartControlTimeoutRetries(t *testing.T) {
	for _, text := range []string{"hello", ""} {
		t.Run(text, func(t *testing.T) { testAssistantColdStartControlTimeoutRetries(t, text) })
	}
}

func testAssistantColdStartControlTimeoutRetries(t *testing.T, text string) {
	f := cliTestBash(t)
	f.fh.setCatalog("retry", nil)
	shortControlWaits(t)
	prefix := `if [ "$PERSONA_ASSISTANT" = 1 ]; then
 echo start >> "$CLI_FAKE_DIR/starts"
if [ ! -e "$CLI_FAKE_DIR/retried" ]; then
 : > "$CLI_FAKE_DIR/retried"
 echo '{"type":"system","subtype":"init"}'
 read line
 printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
 sleep 30
 exit 0
fi
fi
`
	// The new profile's sign-in check runs claude auth status as an assistant (#14458): answer it before counting starts.
	fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLIAuthStatus+prefix+fakeCLI, 0o700)
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", text, nil, "acceptEdits", "high", cliExec())
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if f.proc(id).startupCatalog() != "retry" {
		t.Fatal("retry dropped the startup catalog")
	}
	controlTranscript(t, f, id)
	checkControlState(t, f, id, "acceptEdits", "high")
	if got := strings.Count(f.file("starts"), "start"); got != 2 {
		t.Fatalf("attempts = %d, want 2", got)
	}
	wantInputs := 0
	if text != "" {
		wantInputs = 1
	}
	if got := strings.Count(f.file("stdin.jsonl"), `"type":"user"`); got != wantInputs {
		t.Fatalf("user inputs = %d, want %d", got, wantInputs)
	}
}

func TestAssistantColdStartTimeoutStages(t *testing.T) {
	testkit.Slow(t, "waits out the start-up and control timeouts twice per stage")
	for _, stage := range []string{"shell_start_timeout", "assistant_ready_timeout", "control_response_timeout"} {
		t.Run(stage, func(t *testing.T) {
			f := cliTest(t)
			shortControlWaits(t)
			assistantStartRetries = 1
			script := "if [ \"$PERSONA_ASSISTANT\" = 1 ]; then echo start >> \"$CLI_FAKE_DIR/starts\"; fi\nread line\nsleep 30\n"
			if stage == "shell_start_timeout" {
				writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), `if [[ "$ZSH_EXECUTION_STRING" = *'__PERSONA_ASSISTANT_SHELL_READY__'* ]]; then echo shell >> "$CLI_FAKE_DIR/shell-starts"; sleep 30; fi`+"\n")
			}
			if stage == "control_response_timeout" {
				script = "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\n" + script
			}
			// As in testAssistantColdStartControlTimeoutRetries: the sign-in check is no start.
			fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+fakeCLIAuthStatus+script, 0o700)
			_, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "hello", nil, "acceptEdits", "high", cliExec())
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "assistant_control_failed" {
				t.Fatalf("error = %v", err)
			}
			for _, want := range []string{"2 次", "共等", "超时", "消息没有送达"} {
				if !strings.Contains(re.Message, want) {
					t.Fatalf("error missing %q: %s", want, re.Message)
				}
			}
			if strings.Contains(re.Message, "后退出") {
				t.Fatalf("wrong cause: %s", re.Message)
			}
			// The refusal names the stage that timed out, in the locale's words (up to how long it waited).
			stageWords, _, _ := strings.Cut(i18n.T(i18n.Default, "node-assistant-start."+stage, i18n.Args{"wait": "\x00"}), "\x00")
			if stageWords == "" || !strings.Contains(re.Message, stageWords) {
				t.Fatalf("error does not name the %s stage (%q): %s", stage, stageWords, re.Message)
			}
			counter := "starts"
			if stage == "shell_start_timeout" {
				counter = "shell-starts"
			}
			if got := len(strings.Fields(f.file(counter))); got != 2 {
				t.Fatalf("attempts = %d", got)
			}
			if stage == "shell_start_timeout" && f.file("starts") != "" {
				t.Fatalf("claude launched after shell_start_timeout: %q", f.file("starts"))
			}
			if strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) {
				t.Fatal("input delivered despite failed preparation")
			}
		})
	}
}

// Stopping an assistant during interactive-shell initialization must kill the shell rather than send SIGTERM alone:
// interactive zsh/bash ignore SIGTERM, so a dying rc-file child would let the shell continue and launch claude after
// stop(). And connection-end / fixture cleanup must wait for already-retired processes too, not only the process directory.
func TestAssistantColdStartStopLeavesNoLateWriter(t *testing.T) {
	t.Run("shell_init_stop_does_not_launch_claude", func(t *testing.T) {
		f := cliTest(t)
		control, startup := assistantControlTimeout, assistantStartupTimeout
		assistantControlTimeout, assistantStartupTimeout = 300*time.Millisecond, 300*time.Millisecond
		t.Cleanup(func() { assistantControlTimeout, assistantStartupTimeout = control, startup })
		shortStartRetries(t, time.Millisecond)
		assistantStartRetries = 1

		writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"),
			`if [[ "$ZSH_EXECUTION_STRING" = *'__PERSONA_ASSISTANT_SHELL_READY__'* ]]; then echo shell >> "$CLI_FAKE_DIR/shell-starts"; sleep 30; fi`+"\n")
		script := fakeCLIAuthStatus +
			"if [ \"$PERSONA_ASSISTANT\" = 1 ]; then echo start >> \"$CLI_FAKE_DIR/starts\"; echo late > late-write; fi\nread line\nsleep 30\n"
		fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+script, 0o700)

		cwd := t.TempDir()
		_, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "hello", nil, "acceptEdits", "high", cliExec())
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "assistant_control_failed" {
			t.Fatalf("error = %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		f.n.reapAssistants(ctx)

		if got := len(strings.Fields(f.file("shell-starts"))); got != 2 {
			t.Fatalf("shell attempts = %d, want 2", got)
		}
		if got := f.file("starts"); got != "" {
			t.Fatalf("claude launched after shell_start_timeout stop: %q", got)
		}
		if entries, err := os.ReadDir(cwd); err != nil || len(entries) != 0 {
			t.Fatalf("conversation dir entries = %v (err=%v), want empty", entries, err)
		}
		var leftover int
		liveAssistants.Range(func(k, _ any) bool {
			p := k.(*assistantProc)
			if p.cwd == cwd {
				leftover++
			}
			return true
		})
		if leftover != 0 {
			t.Fatalf("liveAssistants still holds %d processes for this conversation after shutdown", leftover)
		}
	})

	t.Run("retired_process_exits_before_connection_end", func(t *testing.T) {
		f := cliTest(t)
		lateDir := t.TempDir()
		t.Setenv("LATE_OUT_DIR", lateDir)
		script := fakeCLIAuthStatus + `trap 'sleep 0.15; echo done > "$LATE_OUT_DIR/late-exit"; exit 0' TERM
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
    *'"type":"user"'*)
      echo '{"type":"result","subtype":"success","result":"ok"}' ;;
  esac
done
while :; do sleep 0.05; done
`
		fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+script, 0o700)

		cwd := t.TempDir()
		id, err := f.n.assistantSend(context.Background(), "", cwd, "claude", "hello", nil, "acceptEdits", "high", cliExec())
		if err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		p := f.proc(id)
		if p == nil {
			t.Fatal("missing running process")
		}

		// Retire p via stopAssistantProcess (removes it from the process directory before it exits).
		f.n.stopAssistantProcess(id)

		// Connection-end shutdown must still wait for the retired process to finish exiting.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		f.n.reapAssistants(ctx)

		if p.alive() {
			t.Fatal("reapAssistants returned while retired process was still running")
		}
		if _, err := os.Stat(filepath.Join(lateDir, "late-exit")); err != nil {
			t.Fatalf("expected retired process's exit handler to complete before shutdown returned: %v", err)
		}
		if err := os.RemoveAll(lateDir); err != nil {
			t.Fatalf("RemoveAll after shutdown failed: %v", err)
		}
	})
}

// Virtual time covers a CLI that has no startup output until it handles a
// control, the readiness transition, and the ordinary warm-control deadline.
func TestAssistantColdStartControlBudgets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &assistantProc{stdin: discardControlWriter{}, exited: make(chan struct{}), ready: make(chan struct{}), born: time.Now()}
		done := make(chan error, 1)
		go func() { done <- p.control(context.Background(), map[string]any{"subtype": "set_permission_mode"}) }()
		synctest.Wait()
		time.Sleep(20 * time.Second) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("startup used normal deadline: %v", err)
		default:
		}
		p.started()
		synctest.Wait()
		time.Sleep(14 * time.Second) // sleep-ok: advances only the synctest virtual clock
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("readiness did not reset deadline: %v", err)
		default:
		}
		p.controlResponse(assistantControlResponse{RequestID: "persona-1", Subtype: "success"})
		synctest.Wait()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		err := p.control(context.Background(), map[string]any{"subtype": "set_permission_mode"})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(began) != assistantControlTimeout {
			t.Fatalf("warm deadline = %v after %v", err, time.Since(began))
		}
	})
}

type discardControlWriter struct{}

func (discardControlWriter) Write(b []byte) (int, error) { return len(b), nil }
func (discardControlWriter) Close() error                { return nil }

func TestAssistantColdStartCancellationDoesNotRetry(t *testing.T) {
	f := cliTest(t)
	controlFile(t, f, "control-hold", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	cwd := t.TempDir()
	go func() {
		_, err := f.n.assistantSend(ctx, "", cwd, "claude", "hello", nil, "acceptEdits", "high", cliExec())
		done <- err
	}()
	cliWait(t, "startup control waiting", func() bool { return f.file("control-waiting") != "" })
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled start did not finish")
	}
	if strings.Contains(f.log.String(), "starting it again") || strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) {
		t.Fatal("canceled start retried or delivered input")
	}
}

func TestAssistantColdStartDormantSpareBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &assistantProc{stdin: discardControlWriter{}, exited: make(chan struct{}), ready: make(chan struct{}), born: time.Now().Add(-2 * time.Minute)}
		done := make(chan error, 1)
		go func() { done <- p.control(context.Background(), map[string]any{"subtype": "set_permission_mode"}) }()
		synctest.Wait()
		select {
		case err := <-done:
			t.Fatalf("dormant spare given no response budget: %v", err)
		default:
		}
		p.controlResponse(assistantControlResponse{RequestID: "persona-1", Subtype: "success"})
		synctest.Wait()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestAssistantColdStartCallerDeadlineKeepsCause(t *testing.T) {
	f := cliTest(t)
	controlFile(t, f, "control-hold", "")
	// The caller's deadline ends while Claude holds the settings request, however long a loaded machine took to get
	// there: a fixed second went on the launcher probe and the process start instead (#27938, the next test).
	ctx, deadline := newManualDeadlineContext(context.Background())
	done := make(chan error, 1)
	cwd := t.TempDir()
	go func() {
		_, err := f.n.assistantSend(ctx, "", cwd, "claude", "hello", nil, "acceptEdits", "high", cliExec())
		done <- err
	}()
	cliWait(t, "the held settings request", func() bool { return f.file("control-waiting") != "" })
	deadline()
	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the send did not end at its deadline")
	}
	var re *rpc.Error
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &re) {
		t.Fatalf("deadline error = %v", err)
	}
	for _, want := range []string{"停止了助手", "确认设置请求超时", "已等"} {
		if !strings.Contains(re.Message, want) {
			t.Fatalf("deadline error missing %q: %s", want, re.Message)
		}
	}
	if strings.Contains(f.log.String(), "starting it again") || strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) {
		t.Fatal("caller deadline retried or delivered input")
	}
}

// A caller deadline during a launcher probe names the failed probe and starts nothing.
func TestAssistantColdStartDeadlineInPreparationNamesTheStage(t *testing.T) {
	f := cliTest(t)
	home := os.Getenv("HOME")
	writeFile(t, filepath.Join(home, ".zshrc"), "function slow { sleep 0.5; command claude \"$@\"; }\n")
	settleFile(t, filepath.Join(home, ".zshrc"))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := f.n.assistantSend(ctx, "", t.TempDir(), "slow", "hello", nil, "acceptEdits", "high", cliExec())
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "probe did not answer") || !strings.Contains(err.Error(), "slow") {
		t.Fatalf("deadline error = %#v", err)
	}
	if f.file("cli-argv") != "" || strings.Contains(f.file("stdin.jsonl"), `"type":"user"`) {
		t.Fatal("the failed probe started a process or delivered input")
	}
	// The probe's shell goes on without the caller: let it finish before the home goes away.
	if _, err := f.n.keptProbe(context.Background(), "slow"); err != nil {
		t.Fatalf("probe: %v", err)
	}
}

func TestAssistantPreStartDeadlineRefusesWithoutStarting(t *testing.T) {
	slowAuth := "case \" $* \" in *\" auth status \"*) echo 1 > \"$CLI_FAKE_DIR/auth-waiting\"; sleep 2; exit 0 ;; esac\n" + fakeCLI
	for _, tc := range []struct {
		name, mode, effort string
		cancelOnly         bool
	}{{"no_settings_deadline", "", "", false}, {"with_settings_deadline", "acceptEdits", "high", false}, {"pre_start_canceled", "", "", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := cliTest(t)
			fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+slowAuth, 0o700)
			if _, err := f.n.keptProbe(context.Background(), "claude"); err != nil {
				t.Fatal(err)
			}
			ctx, trigger := context.WithCancel(context.Background())
			if !tc.cancelOnly {
				ctx, trigger = newManualDeadlineContext(context.Background())
			}
			defer trigger()
			go func() { cliWait(t, "auth probe", func() bool { return f.file("auth-waiting") != "" }); trigger() }()
			_, err := f.n.assistantSend(ctx, "", t.TempDir(), "claude", "hello", nil, tc.mode, tc.effort, cliExec())
			var re *rpc.Error
			var data map[string]any
			if !errors.As(err, &re) || re.Code != "deadline" || json.Unmarshal(re.Data, &data) != nil {
				t.Fatalf("err = %#v, want coded deadline rpc.Error", err)
			}
			wantRetry := !tc.cancelOnly
			if data["delivered"] != "none" || data["retryable"] != wantRetry || (wantRetry && data["stage"] != "preparation_timeout") {
				t.Fatalf("data = %v", data)
			}
			if f.file("cli-argv") != "" || f.file("stdin.jsonl") != "" {
				t.Fatalf("started process or wrote input after ctx ended: argv=%q stdin=%q", f.file("cli-argv"), f.file("stdin.jsonl"))
			}
		})
	}
}

// A settings request asked when the caller's deadline has already passed names its stage and wait like one whose
// deadline passes while it waits, not a bare context error (#27938). A cancellation stays the context's error.
func TestAssistantControlPastDeadlineKeepsStage(t *testing.T) {
	p := &assistantProc{stdin: discardControlWriter{}, exited: make(chan struct{}), ready: make(chan struct{})}
	past, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := p.controlAnswer(past, map[string]any{"subtype": "set_permission_mode"})
	var timeout *assistantControlTimeoutError
	if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &timeout) || timeout.stage != "control_write_timeout" {
		t.Fatalf("past deadline = %#v", err)
	}
	if !strings.Contains(err.Error(), "已等") {
		t.Fatalf("past deadline names no wait: %v", err)
	}
	// The send's settings requests after a preparation that used the deadline up name the preparation instead.
	_, err = p.controlAnswer(preparationSpent(past, time.Now().Add(-1500*time.Millisecond)), map[string]any{"subtype": "set_permission_mode"})
	if !errors.As(err, &timeout) || timeout.stage != "preparation_timeout" || timeout.wait < time.Second || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("past deadline after preparation = %#v", err)
	}
	if live := context.Background(); preparationSpent(live, time.Now()) != live {
		t.Fatal("a live context was marked as spent in preparation")
	}
	cancelled, stop := context.WithCancel(context.Background())
	stop()
	if _, err := p.controlAnswer(cancelled, map[string]any{"subtype": "set_permission_mode"}); err != context.Canceled {
		t.Fatalf("cancelled = %#v", err)
	}
	n := codexTestNode(t)
	if _, err := n.spawnClaudeWith("conv-cancel", t.TempDir(), "claude", false, false, spawnRound{}, modelExecution{StartupContext: cancelled}); !errors.Is(err, context.Canceled) {
		t.Fatalf("spawnClaudeWith with canceled StartupContext = %v, want context.Canceled", err)
	}
}

func TestAssistantColdStartRoundFallbackKeepsRequestedSettings(t *testing.T) {
	n, argv, _ := roundTestNode(t, roundStarted("2.1.322", 1), false)
	shortControlWaits(t)
	n.noteModes(roundConversation, "acceptEdits", "high")
	n.persistModes(roundConversation, "acceptEdits", "high")
	dir := t.TempDir()
	t.Setenv("CLI_FAKE_DIR", dir)
	script := "printf '%s\\n' \"$@\" >> " + shellQuote(argv) + "\necho ---- >> " + shellQuote(argv) + "\n" + `case " $* " in
 *' --resume-session-at '*)
  echo '{"type":"system","subtype":"init"}'
  read line
  sleep 30
  exit 0 ;;
esac
` + fakeCLI
	fakeexe.WriteMode(t, filepath.Join(os.Getenv("HOME"), "bin", "claude"), "#!/bin/sh\n"+script, 0o700)
	out := sendRound(t, n, "timeout-round")
	if out["context"] != roundKept || out["why"] != roundWhyStartFailed {
		t.Fatalf("round fallback = %v", out)
	}
	starts := roundStarts(t, argv)
	if len(starts) != 2 || !hasArg(starts[0], "--resume-session-at") || hasArg(starts[1], "--resume-session-at") {
		t.Fatalf("starts = %q", starts)
	}
	p := idleRound(n)
	p.mu.Lock()
	mode, effort := p.mode, p.effort
	p.mu.Unlock()
	if mode != "acceptEdits" || effort != "high" {
		t.Fatalf("fallback changed settings: %q %q", mode, effort)
	}
	waitFor(t, "the fallback's single user input", func() bool {
		raw, _ := os.ReadFile(filepath.Join(dir, "stdin.jsonl"))
		return strings.Count(string(raw), `"type":"user"`) == 1
	})
	st, _ := n.state.get(roundConversation)
	if st.AppMode != "acceptEdits" || st.AppEffort != "high" {
		t.Fatalf("fallback saved settings: %q %q", st.AppMode, st.AppEffort)
	}
}

// External adapters invoke their CLI directly, without interactive-shell init.
func TestAssistantColdStartDirectAdapterReportsAssistantStage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &assistantProc{stdin: discardControlWriter{}, exited: make(chan struct{}), ready: make(chan struct{}), born: time.Now(), launcher: proto.ExternalLauncherName("adapter", "target")}
		err := p.control(context.Background(), map[string]any{"subtype": "set_permission_mode"})
		var timeout *assistantControlTimeoutError
		if !errors.As(err, &timeout) || timeout.stage != "assistant_ready_timeout" {
			t.Fatalf("direct adapter timeout = %v", err)
		}
	})
}
