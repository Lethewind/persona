//go:build !windows && (!node_shard || node_extgate)

package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const externalCancelNative = `#!/bin/sh
printf '%s\n' "$*" >> "$CLI_FAKE_DIR/external-argv"
echo '{"type":"system","subtype":"init","model":"example-model"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/external-stdin"
  case "$line" in
    *'"type":"control_request"'*)
      case "$line" in
        *'"subtype":"initialize"'*)
          printf 'initializing\n' > "$CLI_FAKE_DIR/initializing"
          while [ -f "$CLI_FAKE_DIR/init-hold" ]; do /bin/sleep 0.02; done ;;
      esac
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;
    *'"type":"user"'*) echo '{"type":"result","subtype":"success","model":"example-model","result":"hello"}' ;;
  esac
done
`

func TestExternalCancelInterruptsInventoryAndInitializeBeforeInput(t *testing.T) {
	for _, phase := range []string{"inventory", "initialize"} {
		t.Run(phase, func(t *testing.T) {
			f, launcher, execution, _ := externalAssistantFixture(t)
			id := execution.External.SessionID
			cwd := t.TempDir()
			f.n.state.put(id, sessionState{Launcher: launcher, Cwd: cwd, IsMain: true})
			writeFile(t, filepath.Join(f.dir, "example-native"), externalCancelNative)
			hold, marker := "init-hold", "initializing"
			if phase == "inventory" {
				hold, marker = "inventory-hold", "inventory-waiting"
				body := strings.Replace(externalTestAdapter, "inventory) exec", `inventory)
                  printf 'inventory\n' > "$CLI_FAKE_DIR/inventory-waiting"
                  while [ -f "$CLI_FAKE_DIR/inventory-hold" ]; do /bin/sleep 0.02; done
                  exec`, 1)
				writeFile(t, filepath.Join(f.dir, "example-adapter"), body)
			}
			writeFile(t, filepath.Join(f.dir, hold), "1")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			defer os.Remove(filepath.Join(f.dir, hold))
			params, _ := json.Marshal(externalMergeParams(launcher, execution, "canceled message must never be replayed"))
			sent := make(chan error, 1)
			go func() {
				_, err := f.n.handle(ctx, "assistant.send", params)
				sent <- err
			}()
			cliWait(t, "blocked "+phase, func() bool { return f.file(marker) != "" })
			stop := make(chan error, 1)
			stopParams, _ := json.Marshal(map[string]any{"session_id": id})
			go func() {
				_, err := f.n.handle(t.Context(), "session.interrupt", stopParams)
				stop <- err
			}()
			select {
			case err := <-stop:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("Stop waited behind a forced inventory or initialization")
			}
			select {
			case err := <-sent:
				if err == nil {
					t.Fatal("a canceled initialization reported successful delivery")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("the canceled send remained pending after Stop returned")
			}
			if p := f.proc(id); p != nil && p.alive() {
				t.Fatal("Stop left the uninitialized native process running")
			}
			if phase == "inventory" && f.file("external-argv") != "" {
				t.Fatal("Stop during inventory still started a native process")
			}
			if strings.Contains(f.file("external-stdin"), `"type":"user"`) {
				t.Fatal("Stop delivered user input before initialization was authorized")
			}
			if output := strings.TrimSpace(f.file("external-settings-path")); output != "" {
				cliWait(t, "private settings cleanup", func() bool {
					_, err := os.Stat(output)
					return os.IsNotExist(err)
				})
			}
			if f.n.externalStarts.has(id) {
				t.Fatal("an ended send retained its startup cancellation token")
			}

			// A later user operation is a new generation. It may start after the Stop, and its RPC ending must not
			// kill the established conversation or replay the canceled operation.
			if err := os.Remove(filepath.Join(f.dir, hold)); err != nil {
				t.Fatal(err)
			}
			next, endNext := context.WithCancel(t.Context())
			nextParams, _ := json.Marshal(externalMergeParams(launcher, execution, "new user operation after Stop"))
			if _, err := f.n.handle(next, "assistant.send", nextParams); err != nil {
				endNext()
				t.Fatal(err)
			}
			endNext()
			f.idle(t, id)
			p := f.proc(id)
			if p == nil || !p.alive() || p.model.StartupContext != nil {
				t.Fatal("an established conversation retained or was killed by its completed startup context")
			}
			input := f.file("external-stdin")
			if strings.Contains(input, "canceled message must never be replayed") || strings.Count(input, "new user operation after Stop") != 1 {
				t.Fatal("the canceled startup retried or replayed user input")
			}
		})
	}
}

func TestExternalCancelColdCompactionInitialization(t *testing.T) {
	f, launcher, execution, _ := externalAssistantFixture(t)
	id := execution.External.SessionID
	f.n.state.put(id, sessionState{Launcher: launcher, Cwd: t.TempDir(), IsMain: true, ConfigDir: t.TempDir()})
	controlTranscript(t, f, id)
	externalMergeModelReply(f, launcher, execution)
	writeFile(t, filepath.Join(f.dir, "example-native"), externalCancelNative)
	writeFile(t, filepath.Join(f.dir, "init-hold"), "1")
	defer os.Remove(filepath.Join(f.dir, "init-hold"))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	compacted := make(chan error, 1)
	go func() { compacted <- f.n.assistantCompact(ctx, id, false) }()
	cliWait(t, "cold compaction initialization", func() bool { return f.file("initializing") != "" })
	stopped := make(chan error, 1)
	go func() { stopped <- f.n.assistantInterrupt(id) }()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not cancel a cold compaction's initialization")
	}
	select {
	case err := <-compacted:
		if err == nil {
			t.Fatal("an uninitialized cold compaction was accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the canceled cold compaction remained pending")
	}
	if strings.Contains(f.file("external-stdin"), "/compact") || f.n.externalStarts.has(id) {
		t.Fatal("the canceled cold compaction delivered input or retained its startup token")
	}
	if err := os.Remove(filepath.Join(f.dir, "init-hold")); err != nil {
		t.Fatal(err)
	}
	if err := f.n.assistantCompact(t.Context(), id, false); err != nil {
		t.Fatalf("a later compaction inherited the canceled startup: %v", err)
	}
	cliWait(t, "the later compaction", func() bool { return strings.Contains(f.file("external-stdin"), "/compact") })
	if strings.Count(f.file("external-stdin"), "/compact") != 1 || f.proc(id).model.StartupContext != nil {
		t.Fatal("a canceled compaction replayed or persisted its startup context")
	}
}

// Pruning a refused only turn leaves no transcript to resume. If the process starts but exits before it can accept
// /compact, that failed start must not leave the conversation looking like a new one still within its start bound.
func TestColdCompactionFailureDropsStartOfRefusedOnlyConversation(t *testing.T) {
	f, launcher, execution, _ := externalAssistantFixture(t)
	id := execution.External.SessionID
	cwd := t.TempDir()
	started := time.Now().Add(-time.Hour).UTC()
	f.n.state.put(id, sessionState{Launcher: launcher, Cwd: cwd, IsMain: true, StartedAt: started})
	path := writeTranscript(t, f.n.home, cwd, id, started, refusalTurnLines("one")...)
	f.n.setPath(id, path)
	externalMergeModelReply(f, launcher, execution)

	// initialize is acknowledged only after the native process closed its stdin, so spawn returns to a deterministic
	// /compact write failure. The process then exits without reading any further input.
	body := strings.Replace(externalTestNative,
		`printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;`,
		`exec 0<&-
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id"
      exit 1 ;;`, 1)
	writeFile(t, filepath.Join(f.dir, "example-native"), body)
	if err := f.n.assistantCompact(t.Context(), id, false); err == nil {
		t.Fatal("compaction accepted a process that exited before /compact")
	}
	if got := f.n.transcriptPath(id); got != "" {
		t.Fatalf("the refused only transcript was not pruned: %q", got)
	}
	if input := f.file("external-stdin"); !strings.Contains(input, `"subtype":"initialize"`) || strings.Contains(input, "/compact") {
		t.Fatalf("the process did not reach the intended failure: input %q", input)
	}
	if p := f.proc(id); p != nil {
		select {
		case <-p.exited:
		case <-time.After(10 * time.Second):
			t.Fatal("the failed process did not exit")
		}
	}
	cliWait(t, "the failed process to be forgotten", func() bool { return f.proc(id) == nil })
	if f.n.startsBegun.within(id, f.n.startWait()) {
		t.Error("the failed compaction left a startsBegun note")
	}
	res, err := f.n.handle(context.Background(), "session.items", json.RawMessage(`{"session_id":"`+id+`","turns":2}`))
	if rpcCode(err) != codeNotFound || notFoundReason(err) != proto.NotFoundNoTranscript {
		t.Errorf("after the failed compaction: want not_found no_transcript, got %v %v", res, err)
	}
}

func TestExternalCancelPendingGenerationsAreIndependent(t *testing.T) {
	n := &Node{}
	const id = "11111111-2222-4333-8444-555555555555"
	first, finishFirst := n.beginExternalStartup(t.Context(), id)
	defer finishFirst()
	queued, finishQueued := n.beginExternalStartup(t.Context(), id)
	defer finishQueued()
	n.cancelExternalStartups(id)
	if first.Err() == nil || queued.Err() == nil {
		t.Fatal("Stop did not cancel every already-pending send for the session")
	}
	later, finishLater := n.beginExternalStartup(t.Context(), id)
	defer finishLater()
	finishFirst()
	finishQueued()
	if later.Err() != nil || !n.externalStarts.has(id) {
		t.Fatal("an old cancellation or deferred cleanup canceled/deleted the new operation")
	}
	if err := finishExternalStartup(later); err != nil {
		t.Fatal(err)
	}
	finishLater()
	if n.externalStarts.has(id) {
		t.Fatal("completed startup tokens were not released")
	}
}

// This fixture establishes a lifecycle mechanism, not behavior observed from a real Claude Code process: after
// acknowledging initialize, the leader leaves a TERM-ignoring child in its original process group and exits first.
func TestExternalCancelLeaderExitSweepsGroupBeforeSettingsCleanup(t *testing.T) {
	f, launcher, execution, _ := externalAssistantFixture(t)
	body := strings.Replace(externalTestNative, "#!/bin/sh\n", "#!/bin/sh\ntrap 'exit 0' TERM\n", 1)
	body = strings.Replace(body, `printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;`,
		`printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id"
          case "$line" in
            *'"subtype":"initialize"'*)
              /bin/sh -c 'trap "" TERM; printf "%s\n" "$$" > "$CLI_FAKE_DIR/term-child-ready"; exec /bin/sleep 20' </dev/null >/dev/null 2>&1 &
              while [ ! -f "$CLI_FAKE_DIR/term-child-ready" ]; do /bin/sleep 0.01; done ;;
          esac ;;`, 1)
	writeFile(t, filepath.Join(f.dir, "example-native"), body)
	p := externalMergeStart(t, f, launcher, t.TempDir(), execution)
	pid := p.cmd.Process.Pid
	defer osproc.SweepGroup(pid, time.Second)
	cliWait(t, "the TERM-ignoring child", func() bool { return f.file("term-child-ready") != "" })
	child, err := strconv.Atoi(strings.TrimSpace(f.file("term-child-ready")))
	if err != nil || child <= 0 {
		t.Fatal("the native fixture did not report its child")
	}
	if group, err := syscall.Getpgid(child); err != nil || group != pid || !osproc.Alive(child) {
		t.Fatalf("the ready child does not belong to the native process group: pgid=%d, err=%v", group, err)
	}
	output := strings.TrimSpace(f.file("external-settings-path"))
	if _, err := os.Stat(output); err != nil {
		t.Fatal("the native fixture has no private settings output")
	}
	if err := f.n.assistantInterrupt(p.id); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.exited:
	case <-time.After(2 * time.Second):
		t.Fatal("the native waiter did not finish within its group cleanup budget")
	}
	if osproc.Alive(child) {
		t.Fatal("the leader's Wait published exit/settings cleanup while its TERM-ignoring child still lived")
	}
	if err := syscall.Kill(-pid, 0); err != syscall.ESRCH {
		t.Fatalf("the native fixture's group is not empty after waiter cleanup: %v", err)
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("private settings were not removed after the group ended")
	}
}

func TestExternalCancelCompletedStartupDoesNotOwnProcessLifetime(t *testing.T) {
	f, launcher, execution, _ := externalAssistantFixture(t)
	ctx, finish := f.n.beginExternalStartup(t.Context(), execution.External.SessionID)
	defer finish()
	// The shared startup lifecycle (launch under the startup lock, kill until detached) is what the hosted
	// external path uses too; drive it with a real short-lived command here instead of the removed direct wrapper.
	startup := externalStartupOf(ctx)
	cmd := exec.Command("/bin/sh", "-c", "/bin/sleep 0.1")
	kill := func() { _ = osproc.StopGroup(cmd.Process.Pid, true) }
	if err := startup.launch(cmd.Start, kill); err != nil {
		t.Fatal(err)
	}
	if err := finishExternalStartup(ctx); err != nil {
		t.Fatal(err)
	}
	finish()
	if err := cmd.Wait(); err != nil {
		t.Fatal("a successfully detached process was killed when the startup context ended")
	}
	if f.n.executionFingerprint(launcher, execution) != f.n.executionFingerprint(launcher, modelExecution{
		Model: execution.Model, Fingerprint: execution.Fingerprint, IsMain: execution.IsMain,
		External: execution.External, StartupContext: ctx,
	}) {
		t.Fatal("a one-shot startup context changed the effective execution fingerprint")
	}
}

// If an external launcher send's context cancels while joining mode sync (controlErr == nil, ctx.Err() != nil),
// assistantSend must return before setting p.busy = true so an idle conversation is not stranded as working.
func TestExternalCancelAfterModeSyncDoesNotLeakBusy(t *testing.T) {
	f, launcher, execution, _ := externalAssistantFixture(t)
	id := execution.External.SessionID
	cwd := t.TempDir()
	f.n.state.put(id, sessionState{Launcher: launcher, Cwd: cwd, IsMain: true})
	writeFile(t, filepath.Join(f.dir, "example-native"), externalCancelNative)

	firstParams, _ := json.Marshal(externalMergeParams(launcher, execution, "warm existing process"))
	if _, err := f.n.handle(t.Context(), "assistant.send", firstParams); err != nil {
		t.Fatalf("first assistant.send: %v", err)
	}
	p := f.proc(id)
	if p == nil {
		t.Fatal("missing running external process")
	}
	cliWait(t, "first turn settled idle", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.busy
	})

	// Hold settingsMu so syncAssistantModes blocks without touching ctx, allowing assistantSend to pass its pre-join
	// ctx.Err() check and block on <-modec before ctx is canceled.
	p.settingsMu.Lock()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	secondParams, _ := json.Marshal(externalMergeParams(launcher, execution, "canceled before writeInput"))
	done := make(chan error, 1)
	go func() {
		_, err := f.n.handle(ctx, "assistant.send", secondParams)
		done <- err
	}()
	// Wait until assistantSend has entered the send critical section and reached <-modec.
	time.Sleep(100 * time.Millisecond) // sleep-ok: let the goroutine block on modec before the test cancels it
	cancel()
	p.settingsMu.Unlock()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled external send unexpectedly succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled external send did not return")
	}
	p.mu.Lock()
	busy := p.busy
	p.mu.Unlock()
	if busy {
		t.Fatal("canceled external send leaked p.busy = true on an idle process")
	}
}
