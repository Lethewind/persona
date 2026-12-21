//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// A transient failure goes to the manager's durable retry scheduler: the node must not replay the request or retry immediately.
func TestAssistantTransientErrorWaitsForManager(t *testing.T) {
	f := cliTest(t)
	script := `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    count=$(cat "$CLI_FAKE_DIR/refusals" 2>/dev/null || echo 0)
    if [ "$count" -eq 0 ]; then
      echo 1 > "$CLI_FAKE_DIR/refusals"
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 no eligible upstream account is currently available"}'
    else
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered"}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","is_error":false,"result":"answered"}'
    fi ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if got := f.file("user.jsonl"); strings.Count(got, `"type":"user"`) != 1 || strings.Count(got, "original request") != 1 {
		t.Fatalf("node started a retry instead of waiting for the manager: %s", got)
	}
}

// A model that answered moments ago can be transiently missing at the gateway; the real stream-json seam retries it once without repeating the owner's message (#5234).
func TestAssistantTransientErrorRetriesAModelThatJustAnswered(t *testing.T) {
	f := cliTest(t)
	script := `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    count=$(cat "$CLI_FAKE_DIR/failures" 2>/dev/null || echo 0)
    if [ "$count" -eq 0 ]; then
      echo 1 > "$CLI_FAKE_DIR/failures"
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"first answer"}},"parent_tool_use_id":null}'
      printf '{"type":"assistant","uuid":"first","timestamp":"2026-11-10T00:00:00Z","message":{"role":"assistant","model":"primary-model","content":[{"type":"text","text":"first answer"}]}}\n' >> "$CLI_FAKE_DIR/transcript.jsonl"
      echo '{"type":"result","subtype":"success","is_error":false,"result":"first answer"}'
    elif [ "$count" -eq 1 ]; then
      echo 2 > "$CLI_FAKE_DIR/failures"
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
    else
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"recovered answer"}},"parent_tool_use_id":null}'
      printf '{"type":"assistant","uuid":"recovered","timestamp":"2026-11-10T00:01:00Z","message":{"role":"assistant","model":"primary-model","content":[{"type":"text","text":"recovered answer"}]}}\n' >> "$CLI_FAKE_DIR/transcript.jsonl"
      echo '{"type":"result","subtype":"success","is_error":false,"result":"recovered answer"}'
    fi ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	f.n.setPath(id, filepath.Join(f.dir, "transcript.jsonl"))
	if _, err := f.n.assistantSend(context.Background(), id, t.TempDir(), "claude", "next request", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	got := f.file("user.jsonl")
	if strings.Count(got, "next request") != 1 {
		t.Fatalf("the owner's message was not sent exactly once: %s", got)
	}
	var retryText string
	for _, raw := range strings.Split(strings.TrimSpace(got), "\n") {
		var line struct {
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		for _, block := range line.Message.Content {
			if strings.Contains(block.Text, "temporary model-service error") {
				retryText = block.Text
			}
		}
	}
	if retryText != prompts.RenderModelRetry() {
		t.Fatalf("a transient model route did not use the retry prompt: %s", got)
	}
	if p := f.proc(id); p == nil || p.replyModel != "primary-model" || p.repliedAt.IsZero() {
		t.Fatalf("the recovered model did not answer: %+v", p)
	}
}

func TestAssistantServiceFailureDoesNotSwitchLauncher(t *testing.T) {
	f := cliTest(t)
	script := `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"initialize"'*)
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model","displayName":"Primary"},{"value":"fallback-model","resolvedModel":"fallback-model","displayName":"Fallback"}]}}}' ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
      count=$((count+1))
      echo "$count" > "$CLI_FAKE_DIR/attempts"
      if [ "$count" -le 2 ]; then
        if [ "$count" -eq 2 ]; then
          echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
        fi
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 no eligible upstream account is currently available"}'
      else
        printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
        printf '{"type":"assistant","uuid":"final","timestamp":"2026-11-10T00:00:00Z","message":{"role":"assistant","model":"%s","content":[{"type":"text","text":"answered by fallback"}]}}\n' "$model" >> "$CLI_FAKE_DIR/transcript.jsonl"
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by fallback"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by fallback"}'
      fi ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.n.mu.Lock()
	f.n.paths[id] = filepath.Join(f.dir, "transcript.jsonl")
	f.n.mu.Unlock()
	f.idle(t, id)
	if got := f.file("user.jsonl"); strings.Count(got, `"type":"user"`) != 1 {
		t.Fatalf("node replayed an outage instead of awaiting scheduled recovery: %s", got)
	}
	if got := f.file("cli-argv"); strings.Contains(got, "--model fallback-model") {
		t.Fatalf("temporary outage switched models before manager recovery: %s", got)
	}
}

// A recovery resend continues the failed turn, not a user interjection: neither the same-model retry nor the next-model resend carries the mid-turn note or moves foreground work to background even with interject_background and background_tasks (#10178); the fake CLI is the real process/stream-json seam, not a model call.
func TestAssistantRecoveryResendIsNoInterjection(t *testing.T) {
	f := cliTest(t)
	script := `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init","claude_code_version":"2.1.322"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
  case "$line" in
    *'"subtype":"initialize"'*)
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model","displayName":"Primary"},{"value":"fallback-model","resolvedModel":"fallback-model","displayName":"Fallback"}]}}}' ;;
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
      count=$((count+1))
      echo "$count" > "$CLI_FAKE_DIR/attempts"
      if [ "$count" -eq 1 ]; then
        echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
      elif [ "$count" -eq 2 ]; then
        # The same-model retry fails a moment later: any control the node writes after it is in reaches this process.
        echo '{"type":"stream_event","event":{"type":"message_start","message":{"model":"primary-model","usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
        (sleep 0.5; echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}') &
      else
        printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by fallback"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by fallback"}'
      fi ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	// The manager sends every message of a conversation with interject_background while the setting is on.
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "", modelExecution{Fingerprint: "fp", Interject: true})
	if err != nil {
		t.Fatal(err)
	}
	cliWait(t, "the same-model retry, then the next launcher model's resend", func() bool {
		return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 3
	})
	f.idle(t, id)
	if p := f.proc(id); p == nil || p.model.Model != "fallback-model" {
		t.Fatalf("the next model did not answer: %+v", p)
	}
	notes := map[string]bool{prompts.RenderInterject(prompts.Interject{}): true, prompts.RenderInterject(prompts.Interject{Background: true}): true}
	lines := strings.Split(strings.TrimSpace(f.file("user.jsonl")), "\n")
	for i, raw := range lines {
		var line struct {
			Message struct {
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		retry, note := false, false
		for _, block := range line.Message.Content {
			retry = retry || block.Text == prompts.RenderModelRetry()
			note = note || notes[block.Text]
		}
		if i > 0 && !retry {
			t.Fatalf("resend %d is not the model retry prompt: %s", i, raw)
		}
		if note {
			t.Errorf("resend %d (%s) carries the mid-turn interjection note: %s", i, map[int]string{0: "the owner's message", 1: "same-model retry", 2: "next model"}[i], raw)
		}
	}
	if got := f.file("stdin.jsonl"); strings.Contains(got, `"subtype":"background_tasks"`) {
		t.Errorf("a recovery resend moved foreground work to the background:\n%s", got)
	}
}

func TestAssistantCodexStructuredRecoveryClasses(t *testing.T) {
	send := assistantRecoverySend
	t.Cleanup(func() { assistantRecoverySend = send })
	for _, tc := range []struct {
		name string
		info any
		want bool
	}{
		{"internal server error", "internalServerError", true},
		{"server overloaded", "serverOverloaded", true},
		{"rate limit", "rateLimitExceeded", true},
		{"structured 429", map[string]any{"httpConnectionFailed": map[string]any{"httpStatusCode": 429}}, true},
		{"structured 502", map[string]any{"responseTooManyFailedAttempts": map[string]any{"httpStatusCode": 502}}, true},
		{"usage limit", "usageLimitExceeded", false},
		{"stream lost without a status", map[string]any{"responseStreamDisconnected": map[string]any{"httpStatusCode": nil}}, false},
		{"request timeout is not a 429 or 5xx", map[string]any{"httpConnectionFailed": map[string]any{"httpStatusCode": 408}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			p, c, _ := newFakeCodex(t, n, t.TempDir())
			p.id, c.threadID = testThread, testThread
			p.busy = true
			n.processes.Register(testThread, "", p)
			called := make(chan struct{}, 1)
			assistantRecoverySend = func(context.Context, *Node, *assistantProc, string, string, modelExecution) error {
				called <- struct{}{}
				return nil
			}
			params, err := json.Marshal(map[string]any{"threadId": testThread, "turn": map[string]any{
				"id": "structured-error", "status": "failed",
				"error": map[string]any{"message": "Internal server error", "codexErrorInfo": tc.info},
			}})
			if err != nil {
				t.Fatal(err)
			}
			c.notification("turn/completed", params)
			select {
			case <-called:
				t.Fatal("model service error bypassed the durable scheduler")
			default:
			}
			p.mu.Lock()
			busy := p.busy
			p.mu.Unlock()
			if busy {
				t.Fatal("failed turn held the execution process busy")
			}
		})
	}
}

func TestModelRetryPromptGolden(t *testing.T) {
	goldenNode(t, "model_retry", prompts.RenderModelRetry())
}

func TestAssistantFallbackDoesNotRepeatTheResolvedAlias(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "opus"}, replyModel: "resolved-opus", tasksObserved: true}
	n.processes.Register(id, "", p)
	r := &assistantTurnRecovery{retried: map[string]bool{"opus": true}, used: map[string]bool{"opus": true}}
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	models := assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{
			{ID: "opus", Resolved: "resolved-opus"},
			{ID: "resolved-opus", Resolved: "resolved-opus"},
			{ID: "sonnet", Resolved: "resolved-sonnet"},
		}}, nil
	}
	send := assistantRecoverySend
	selected := make(chan string, 1)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		selected <- execution.Model
		return nil
	}
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	if !n.recoverAssistantResult(p, true, "API Error: safeguards flagged") {
		t.Fatal("the failed turn did not enter recovery")
	}
	select {
	case got := <-selected:
		if got != "sonnet" {
			t.Fatalf("the alias and its resolved model were retried as different models: selected %q, want sonnet", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the resolved alias was not followed by a genuinely different model")
	}
}

func TestAssistantRecoveryStopsAfterBothModelsAndTheirRetries(t *testing.T) {
	f := cliTest(t)
	script := `echo '{"type":"system","subtype":"init"}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"initialize"'*)
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"}]}}}' ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: safeguards flagged"}' ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 2 {
		t.Fatalf("two safeguarded models made %d requests, want 2", got)
	}
	if p := f.proc(id); p == nil || p.model.Model != "fallback-model" || p.replyModel != "fallback-model" || p.busy {
		t.Fatalf("the exhausted recovery did not retain the final model and error state: %+v", p)
	}
}

// The switch registers the replacement before marking it busy and sending the retry; the fixture's turn-end wait must not mistake that gap for an idle turn (#3815): busy-only waiting counted requests before the fallback was asked.
func TestCLIFixtureIdleWaitsOutTheModelSwitch(t *testing.T) {
	n := assistantNode(t)
	f := &cliFixture{n: n}
	const id = "11111111-2222-3333-4444-555555555555"
	replacement := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "fallback-model"}, tasksObserved: true}
	n.processes.Register(id, "", replacement)
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {retried: map[string]bool{"primary-model": true}, used: map[string]bool{"primary-model": true, "fallback-model": true}, proc: replacement, running: true}})
	if f.turnOver(id) {
		t.Fatal("the registered replacement, not yet busy, ended a turn its recovery still holds")
	}
	if sessions := n.assistantSessions(); len(sessions) != 1 || sessions[0].Status != proto.StatusWorking {
		t.Fatalf("the node publishes the model switch as %+v, want working", sessions)
	}
	n.mu.Lock()
	n.recoveryReg().Delete(id) // finishAssistantRecovery ends the recovery before it clears busy
	n.mu.Unlock()
	if !f.turnOver(id) {
		t.Fatal("an idle process with no recovery did not end the turn")
	}
}

func TestAssistantStartupRetryKeepsItsRecovery(t *testing.T) {
	fakeClaudeHome(t, "read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nsleep 30\n")
	shortStartRetries(t, 300*time.Millisecond)
	claude := filepath.Join(os.Getenv("HOME"), "bin", "claude")
	moved := claude + ".installing"
	if err := os.Rename(claude, moved); err != nil {
		t.Fatal(err)
	}
	back := make(chan error, 1)
	// the install finishes half a second in, while the start is being retried
	time.AfterFunc(500*time.Millisecond, func() { back <- os.Rename(moved, claude) })
	n := codexTestNode(t)
	withFakeHub(t, n)
	const id = "11111111-2222-3333-4444-555555555555"
	cwd := t.TempDir()
	old := keptProc(t, n, id, "claude")
	old.launcher, old.cwd, old.tasksObserved = "claude", cwd, true
	r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}, running: true}
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	_, err := n.assistantSend(withAssistantRecovery(context.Background(), r, true), id, cwd, "claude", "retry", nil, "", "")
	if err := <-back; err != nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Fatalf("the launcher's internal startup retry failed: %v", err)
	}
	n.mu.Lock()
	current, recovery := n.processes.Session(id), n.recoveryReg().Lookup(id)
	n.mu.Unlock()
	if current == nil || !current.alive() {
		t.Fatal("the launcher retry did not leave a live process")
	}
	if recovery != r {
		n.stopAssistant(id)
		t.Fatal("the failed starter's exit watcher finalized the recovery before its replacement was delivered")
	}
	n.mu.Lock()
	follows := r.proc == current
	n.mu.Unlock()
	if !follows {
		n.stopAssistant(id)
		t.Fatal("the recovery still follows the starter that exited, not its replacement (#3495)")
	}
	n.stopAssistant(id)
}

func TestAssistantProcessExitClearsItsRecovery(t *testing.T) {
	f := cliTest(t)
	script := `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default"},{"value":"fallback-model"}]}}}'
echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
while IFS= read -r line; do
  case "$line" in *'"type":"user"'*)
    printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
    count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
    count=$((count+1))
    echo "$count" > "$CLI_FAKE_DIR/attempts"
    if [ "$count" -eq 1 ]; then
      echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 unavailable"}'
    else
      exit 0 # the recovered turn ends without any result event
    fi ;;
  esac
done
`
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	f.idle(t, id)
	if got := strings.Count(f.file("user.jsonl"), `"type":"user"`); got != 1 {
		t.Fatalf("temporary failure was immediately replayed: %d sends", got)
	}
	f.n.stopAssistant(id)
	cliWait(t, "the exited process to publish its final state", func() bool {
		f.n.mu.Lock()
		defer f.n.mu.Unlock()
		return f.n.processes.Session(id) == nil && f.n.recoveryReg().Lookup(id) == nil
	})
}

func TestAssistantRecoveryKeepsSessionWorkingBetweenProcesses(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "primary-model"}, tasksObserved: true}
	n.processes.Register(id, "", p)
	r := &assistantTurnRecovery{retried: map[string]bool{"primary-model": true}, used: map[string]bool{"primary-model": true}}
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	models := assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
	}
	send := assistantRecoverySend
	gap, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	assistantRecoverySend = func(_ context.Context, n *Node, p *assistantProc, _, _ string, _ modelExecution) error {
		n.mu.Lock()
		n.processes.Forget(p.id, "", n.processes.Session(p.id)) // the old process is gone; the replacement has not finished starting
		n.mu.Unlock()
		close(gap)
		<-release
		close(returned)
		return nil
	}
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	if !n.recoverAssistantResult(p, true, "API Error: safeguards flagged") {
		t.Fatal("the failed turn did not enter recovery")
	}
	select {
	case <-gap:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery did not reach the process replacement gap")
	}
	sessions := n.assistantSessions()
	if len(sessions) != 1 || sessions[0].SessionID != id || sessions[0].Status != proto.StatusWorking {
		close(release)
		<-returned
		t.Fatalf("the recovery gap was published as a final non-working state: %+v", sessions)
	}
	n.mu.Lock()
	n.processes.Register(id, "", &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "fallback-model"}})
	n.mu.Unlock()
	sessions = n.assistantSessions()
	if len(sessions) != 1 || sessions[0].Status != proto.StatusWorking {
		close(release)
		<-returned
		t.Fatalf("the registered replacement published Done before its message was delivered: %+v", sessions)
	}
	close(release)
	<-returned
}

func TestAssistantRecoveryCancelReleasesTheHeldTurn(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	p := &assistantProc{id: id, busy: true}
	n.processes.Register(id, "", p)
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {running: true}})
	n.cancelAssistantRecovery(id)
	p.mu.Lock()
	busy := p.busy
	p.mu.Unlock()
	if busy {
		t.Fatal("a newer message's failed send would leave the cancelled turn working forever")
	}
	if _, ok := n.recoveryReg().Get(id); ok {
		t.Fatal("the newer message did not cancel the old recovery")
	}
}

func TestAssistantRecoveryIgnoresAReplacedProcessCleanup(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	old, current := &assistantProc{id: id}, &assistantProc{id: id}
	n.processes.Register(id, "", current)
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {running: true}})
	n.clearAssistantRecovery(old, true)
	if n.recoveryReg().Lookup(id) == nil {
		t.Fatal("a replaced process cleared its replacement's recovery")
	}
	n.clearAssistantRecovery(current, true)
	if n.recoveryReg().Lookup(id) != nil {
		t.Fatal("the current process did not clear its completed recovery")
	}
}

func TestAssistantInterruptCancelsRecovery(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {running: true}})
	if err := n.assistantInterrupt(id); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.recoveryReg().Get(id); ok {
		t.Fatal("an explicit Stop left a recovery able to restart the conversation")
	}
}

func TestAssistantFallbackNeverKillsUnknownOrRunningBackgroundTasks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		observed bool
		tasks    []string
	}{
		{"unknown inventory", false, nil},
		{"running task", true, []string{"deploy"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := assistantNode(t)
			const id = "11111111-2222-3333-4444-555555555555"
			p := &assistantProc{id: id, agent: "claude", launcher: "claude", tasksObserved: tc.observed, tasks: tc.tasks}
			n.processes.Register(id, "", p)
			r := &assistantTurnRecovery{}
			n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
			_, err := n.assistantSend(withAssistantRecovery(context.Background(), r, true), id, "", "claude", "retry", nil, "", "")
			if !errors.Is(err, errAssistantRecoveryTasks) {
				t.Fatalf("restart error = %v, want %v", err, errAssistantRecoveryTasks)
			}
			if n.processes.Session(id) != p {
				t.Fatal("the old process was stopped without a proven empty background inventory")
			}
		})
	}
}

func TestCodexBackgroundInventoryRequiresAnExplicitDataList(t *testing.T) {
	for _, tc := range []struct {
		name     string
		result   map[string]any
		observed bool
	}{
		{"missing data", map[string]any{}, false},
		{"null data", map[string]any{"data": nil}, false},
		{"explicitly empty", map[string]any{"data": []any{}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := codexTestNode(t)
			p, c, f := newFakeCodex(t, n, t.TempDir())
			p.id, c.threadID = testThread, testThread
			n.processes.Register(p.id, "", p)
			f.results["thread/backgroundTerminals/list"] = tc.result
			c.syncTasks(context.Background())
			p.mu.Lock()
			observed, tasks := p.tasksObserved, len(p.tasks)
			p.mu.Unlock()
			if observed != tc.observed || tasks != 0 {
				t.Fatalf("inventory observed=%v tasks=%d, want observed=%v and no tasks", observed, tasks, tc.observed)
			}
		})
	}
}

func TestAssistantHandoverKeepsTheDeliveredRecoveryTurnWorking(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.busy = true
	r := &assistantTurnRecovery{retried: map[string]bool{"primary-model": true}, used: map[string]bool{"primary-model": true, "resolved-primary": true}}
	a.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	a.handOverAssistants()
	if adopted := k.adopt(b); len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("the running recovery turn was not handed over: %+v", adopted)
	}
	if b.recoveryReg().Lookup(id) != r || !r.retried["primary-model"] || !r.used["resolved-primary"] {
		t.Fatal("handover lost the recovery's per-model retry budget")
	}
	p.mu.Lock()
	busy := p.busy
	p.mu.Unlock()
	if !busy {
		t.Fatal("handover marked a delivered, still-running model turn idle")
	}
}

func TestAssistantHandoverResumesPendingFailureWithTheSameBudget(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.launcher, p.model, p.busy = "claude", modelExecution{Model: "primary-model"}, true
	r := &assistantTurnRecovery{retried: map[string]bool{"primary-model": true}, used: map[string]bool{"primary-model": true}}
	a.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	a.handOverAssistants()
	if !a.recoverAssistantResult(p, true, "API Error: safeguards flagged") {
		t.Fatal("a result in the handover gap was published instead of queued")
	}
	models := assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
	}
	send := assistantRecoverySend
	selected := make(chan string, 1)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		selected <- execution.Model
		return nil
	}
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	if adopted := k.adopt(b); len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("the live conversation was not adopted: %+v", adopted)
	}
	select {
	case got := <-selected:
		t.Fatalf("the carried failure resumed (on %q) before the new connection's session state loaded", got)
	case <-time.After(50 * time.Millisecond):
	}
	b.resumeAdoptedFailures(true) // startState, once the state is in
	select {
	case got := <-selected:
		if got != "fallback-model" {
			t.Fatalf("the queued failure restarted or consumed the wrong budget: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the queued handover failure did not resume on the new Node")
	}
	if b.recoveryReg().Lookup(id) != r || !r.retried["primary-model"] {
		t.Fatal("the pending handover lost its original recovery budget")
	}
}

func TestAssistantSuccessBeforeAdoptionDoesNotMigrateRecovery(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.busy = true
	r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}}
	a.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	a.handOverAssistants()
	a.clearAssistantRecovery(p, true) // success is recorded, but the result handler has not cleared busy yet
	if adopted := k.adopt(b); len(adopted) != 1 {
		t.Fatalf("the live conversation was not adopted: %+v", adopted)
	}
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()
	if b.recoveryReg().Lookup(id) != nil {
		t.Fatal("adoption migrated a recovery whose successful result had already arrived")
	}
}

func TestAssistantSuccessOnTheOldNodeClearsTheAdoptedRecovery(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.busy = true
	r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}}
	a.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	a.handOverAssistants()
	if adopted := k.adopt(b); len(adopted) != 1 {
		t.Fatalf("the live conversation was not adopted: %+v", adopted)
	}
	a.clearAssistantRecovery(p, true) // the result handler read the old owner before adoption
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()
	if b.recoveryReg().Lookup(id) != nil {
		t.Fatal("a successful result on the old owner left the adopted session recovering forever")
	}
}

func TestAssistantResultOnTheOldNodeForwardsAfterAdoption(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.launcher, p.model, p.busy = "claude", modelExecution{Model: "primary-model"}, true
	r := &assistantTurnRecovery{retried: map[string]bool{"primary-model": true}, used: map[string]bool{"primary-model": true}}
	a.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	a.handOverAssistants()
	if adopted := k.adopt(b); len(adopted) != 1 {
		t.Fatalf("the live conversation was not adopted: %+v", adopted)
	}
	models := assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
	}
	send := assistantRecoverySend
	selected := make(chan string, 1)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		selected <- execution.Model
		return nil
	}
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	if !a.recoverAssistantResult(p, true, "API Error: safeguards flagged") {
		t.Fatal("a result that read the old owner was not forwarded after adoption")
	}
	select {
	case got := <-selected:
		if got != "fallback-model" {
			t.Fatalf("the forwarded result lost its recovery budget: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the old owner's delayed result did not resume on the new Node")
	}
}

func TestAssistantRecoveryCannotRestartOnTheOldNodeAfterHandover(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.launcher, p.model = "claude", modelExecution{Model: "primary-model"}
	r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{"primary-model": true}}
	a.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	stubHandoverRecovery(t, a, b)
	entered, release, handed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var released atomic.Bool
	releaseSend := func() {
		if released.CompareAndSwap(false, true) {
			close(release)
		}
	}
	t.Cleanup(releaseSend)
	var spawned atomic.Int32
	assistantRecoverySend = func(_ context.Context, n *Node, p *assistantProc, _, _ string, _ modelExecution) error {
		close(entered)
		<-release // the connection starts handing over before this send enters assistantSend's session lock
		defer n.execution().Writes().Take(p.id)()
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.recoveryReg().Lookup(p.id) == r && n.processes.Session(p.id) == nil {
			n.processes.Register(p.id, "", &assistantProc{id: p.id, agent: "claude", launcher: "claude"})
			spawned.Add(1)
		}
		return nil
	}
	if !a.recoverAssistantResult(p, true, "API Error: safeguards flagged") {
		t.Fatal("the failed turn did not enter recovery")
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("recovery did not reach the send")
	}
	go func() {
		a.handOverAssistants()
		close(handed)
	}()
	select {
	case <-handed: // an implementation that does not wait for the active send
	case <-time.After(50 * time.Millisecond):
	}
	releaseSend()
	select {
	case <-handed:
	case <-time.After(2 * time.Second):
		t.Fatal("handover did not finish after the active send returned")
	}
	// Adoption clears the old recovery map. Join the sender first so it cannot hide an old-node restart.
	waitHandoverRecovery(t, a, r)
	if adopted := k.adopt(b); len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("the live conversation was not handed over: %+v", adopted)
	}
	if spawned.Load() != 0 {
		t.Fatal("the ended connection's Node started a replacement process after the new Node took over")
	}
	a.mu.Lock()
	left := a.processes.Count()
	a.mu.Unlock()
	if left != 0 {
		t.Fatal("the old Node retained a process after handover")
	}
	if b.recoveryReg().Lookup(id) != r {
		t.Fatal("the new Node did not retain the handed-over recovery")
	}
}

func TestAssistantPendingFailureUsesTheReplacementProcess(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	old := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "primary-model"}, tasksObserved: true}
	n.processes.Register(id, "", old)
	r := &assistantTurnRecovery{retried: map[string]bool{"primary-model": true}, used: map[string]bool{"primary-model": true}, running: true}
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	models := assistantRecoveryModels
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}, {ID: "second-fallback"}}}, nil
	}
	send := assistantRecoverySend
	var calls atomic.Int32
	assistantRecoverySend = func(_ context.Context, n *Node, p *assistantProc, _, _ string, execution modelExecution) error {
		call := calls.Add(1)
		if call == 1 {
			replacement := &assistantProc{id: p.id, agent: "claude", launcher: p.launcher, model: execution, busy: true, tasksObserved: true}
			n.mu.Lock()
			n.processes.Register(p.id, "", replacement)
			n.mu.Unlock()
			// The replacement's first result arrives before its recovery send has returned.
			n.recoverAssistantResult(replacement, true, "API Error: safeguards flagged")
		}
		return nil
	}
	t.Cleanup(func() {
		waitWithin(t, 2*time.Second, "recovery workers finish", func() bool {
			n.mu.Lock()
			defer n.mu.Unlock()
			r := n.recoveryReg().Lookup(id)
			return r == nil || !r.running
		})
		assistantRecoveryModels, assistantRecoverySend = models, send
	})
	n.runAssistantRecovery(old, r, "claude", old.cwd, old.model, "primary-model", false)
	waitWithin(t, 2*time.Second, "the replacement's recovery send", func() bool { return calls.Load() >= 2 })
	if got := calls.Load(); got != 2 {
		t.Fatalf("the replacement's pending failure was dropped: %d recovery send(s), want 2", got)
	}
}

// A task's explicit execution choice keeps the same-model retry, then surfaces the error without a model switch.
func TestTaskExecutionEachTurnCanRetryWithoutModelFallback(t *testing.T) {
	f := cliTest(t)
	retryResult := filepath.Join(f.dir, "retry-result")
	t.Setenv("CLI_FAKE_RETRY_RESULT_GATE", retryResult)
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+claudeLikeCLI), 0700); err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	execution := modelExecution{Strict: true}
	var id string
	var process *assistantProc
	for turn := 1; turn <= 3; turn++ {
		// Every turn and its retry receive the same transient failure from the fake process.
		if err := os.WriteFile(filepath.Join(f.dir, "attempts"), []byte("0\n"), 0600); err != nil {
			t.Fatal(err)
		}
		next, err := f.n.assistantSend(t.Context(), id, cwd, "claude", "task request", nil, "", "", execution)
		if err != nil || (id != "" && next != id) {
			t.Fatalf("send turn %d: previous=%q next=%q error=%v", turn, id, next, err)
		}
		id = next
		cliWait(t, "the same-model retry", func() bool {
			return strings.Count(f.file("user.jsonl"), `"type":"user"`) >= 2*turn
		})
		// Exercise result handling after the recovery send returns. Early results take the pending-failure path.
		cliWait(t, "the recovery send to return", func() bool {
			f.n.mu.Lock()
			defer f.n.mu.Unlock()
			recovery := f.n.recoveryReg().Lookup(id)
			return recovery != nil && !recovery.running
		})
		if err := os.WriteFile(retryResult, nil, 0600); err != nil {
			t.Fatal(err)
		}
		f.idle(t, id)
		if err := os.Remove(retryResult); err != nil {
			t.Fatal(err)
		}
		if count := strings.Count(f.file("user.jsonl"), `"type":"user"`); count != 2*turn {
			t.Fatalf("turn %d ended after %d total attempts, want %d", turn, count, 2*turn)
		}
		p := f.proc(id)
		if p == nil {
			t.Fatalf("turn %d lost its process", turn)
		}
		if turn == 1 {
			process = p
		} else if p != process {
			t.Fatalf("turn %d replaced the process", turn)
		}
		p.mu.Lock()
		model, failure, recovery := p.model, p.turnError, p.turnRecovery
		p.mu.Unlock()
		if !model.Strict || model.Model == "fallback-model" || !strings.Contains(failure, "503") {
			t.Errorf("turn %d ended with model %+v and error %q", turn, model, failure)
		}
		if recovery != nil {
			t.Errorf("turn %d left its exhausted recovery on the idle process", turn)
		}
		rows := f.n.assistantSessions()
		if len(rows) != 1 || rows[0].SessionID != id || rows[0].TurnErrorKind != proto.TurnErrorUser || !strings.Contains(rows[0].TurnError, "503") {
			t.Fatalf("turn %d exposed a failure for generic continuation: %+v", turn, rows)
		}
	}
	if strings.Contains(f.file("cli-argv"), "--model fallback-model") {
		t.Fatal("task silently changed models")
	}
	ctx := withClientMsgID(t.Context(), "model-retry:"+id+":1:1")
	if _, err := f.n.assistantSend(ctx, id, "", "", "Continue", nil, "", ""); !errors.Is(err, errAssistantRecoveryCancelled) {
		t.Fatalf("stale manager continuation was not refused: %v", err)
	}
	if count := strings.Count(f.file("user.jsonl"), `"type":"user"`); count != 6 {
		t.Fatalf("stale manager continuation reached the conversation: %d total sends", count)
	}
}

// claudeLikeCLI mirrors Claude Code 2.1.311 on recovery seams: no background_tasks_changed at start, a control response with the request id, the empty task set only after a repeated initialize, and the model list via a separate persona-models request.
const claudeLikeCLI = `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
inits=0
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"initialize"'*)
      rid=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      if [ "$rid" = persona-models ]; then
        echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"}]}}}'
      else
        inits=$((inits+1))
        printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$rid"
        if [ "$inits" -ge 2 ]; then
          echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
        fi
      fi ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
      count=$((count+1))
      echo "$count" > "$CLI_FAKE_DIR/attempts"
      if [ "$count" -eq 2 ] && [ -n "$CLI_FAKE_RETRY_RESULT_GATE" ]; then
        while [ ! -f "$CLI_FAKE_RETRY_RESULT_GATE" ]; do sleep 0.01; done
      fi
      printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
      if [ -n "$CLI_FAKE_RETRY_RESULT_GATE" ] && [ "$count" -le 2 ]; then
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: 503 no eligible upstream account is currently available"}'
      elif [ "$count" -le 1 ]; then
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"API Error: safeguards flagged"}'
      else
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by fallback"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by fallback"}'
      fi ;;
  esac
done
`

// A Claude conversation that never ran a background task still moves to the next model: Claude Code reports its task set only on change, so the node asks before restart (#3495).
func TestAssistantFallbackAsksClaudeForItsTasks(t *testing.T) {
	f := cliTest(t)
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "bin", "claude"), []byte("#!/bin/sh\n"+claudeLikeCLI), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := f.n.assistantSend(context.Background(), "", t.TempDir(), "claude", "original request", nil, "", "")
	if err != nil {
		t.Fatal(err)
	}
	cliWait(t, "the second refusal to resume on the next launcher model", func() bool {
		return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 2
	})
	f.idle(t, id)
	if p := f.proc(id); p == nil || p.model.Model != "fallback-model" {
		t.Fatalf("the next model did not take the turn: %+v", p)
	}
	if got := f.file("cli-argv"); !strings.Contains(got, "--model fallback-model") {
		t.Fatalf("no process was started on the fallback model: %s", got)
	}
}

// A user message while a delivered recovery turn answers must not find the process idle (it would restart mid-answer); only a recovery still holding the failed turn gives its busy back (#3495).
func TestAssistantRecoveryCancelKeepsADeliveredTurnBusy(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, tc := range []struct {
		name     string
		recovery *assistantTurnRecovery
		busy     bool
	}{
		{"delivered and answering", &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}}, true},
		{"still sending", &assistantTurnRecovery{running: true}, false},
		{"carried, not resumed yet", &assistantTurnRecovery{pending: &assistantPendingFailure{text: "API Error: 503"}}, false},
	} {
		n := assistantNode(t)
		p := &assistantProc{id: id, busy: true}
		n.processes.Register(id, "", p)
		n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: tc.recovery})
		n.cancelAssistantRecovery(id)
		p.mu.Lock()
		busy := p.busy
		p.mu.Unlock()
		if busy != tc.busy {
			t.Errorf("%s: busy %v after a newer message, want %v", tc.name, busy, tc.busy)
		}
		if n.recoveryReg().Lookup(id) != nil {
			t.Errorf("%s: the newer message did not cancel the recovery", tc.name)
		}
	}
}

// A handover-carried failure goes on only once session state is in; one that cannot go on, or lands on a connection whose state did not load, ends idle instead of keeping the conversation Working (#3495).
func TestAssistantAdoptedFailureEndsWhenItCannotResume(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	for _, tc := range []struct {
		name   string
		loaded bool
		manual bool
	}{
		{"state not loaded", false, false},
		{"refused (a manual compaction)", true, true},
	} {
		n := assistantNode(t)
		p := &assistantProc{id: id, agent: "claude", busy: true, manual: tc.manual}
		n.processes.Register(id, "", p)
		failure := &assistantPendingFailure{text: "API Error: 503 no eligible upstream account is currently available"}
		r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}, pending: failure, proc: p}
		n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
		n.adoptedFailures = []adoptedFailure{{p, r, failure}}
		n.resumeAdoptedFailures(tc.loaded)
		p.mu.Lock()
		busy := p.busy
		p.mu.Unlock()
		if busy || n.recoveryReg().Lookup(id) != nil {
			t.Errorf("%s: the conversation stays Working (busy %v, recovery %v)", tc.name, busy, n.recoveryReg().Lookup(id) != nil)
		}
	}
}

// A model switch whose new start is refused leaves the conversation its live process: it stops only once the new start is checked (#3495).
func TestAssistantFallbackRefusedKeepsTheProcess(t *testing.T) {
	n := codexTestNode(t)
	withFakeHub(t, n)
	const id = "11111111-2222-3333-4444-555555555555"
	cwd := t.TempDir()
	old := keptProc(t, n, id, "claude")
	old.launcher, old.cwd, old.tasksObserved = "claude", cwd, true
	r := &assistantTurnRecovery{retried: map[string]bool{}, used: map[string]bool{}, running: true}
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	_, err := n.assistantSend(withAssistantRecovery(context.Background(), r, true), id, cwd, "claude", "retry", nil, "not-a-mode", "",
		modelExecution{Model: "fallback-model"})
	if err == nil {
		t.Fatal("an invalid start was accepted")
	}
	n.mu.Lock()
	current := n.processes.Session(id)
	n.mu.Unlock()
	if current != old || !old.alive() {
		t.Fatal("the refused switch stopped the conversation's process")
	}
}

// The structured kind wins over the words and a non-429 4xx is never replayed; a Claude usage limit is read from the transcript, not the result's words (#3495).
func TestClaudeResultKindsReadTheTranscript(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	line := func(extra string) string {
		return `{"type":"assistant","uuid":"e","timestamp":"2026-01-01T12:00:00Z","isSidechain":false,"isApiErrorMessage":true,` + extra +
			`"message":{"id":"m-e","model":"<synthetic>","role":"assistant","usage":{"input_tokens":0,"output_tokens":0},` +
			`"content":[{"type":"text","text":"API Error: Rate limit reached"}]}}` + "\n"
	}
	for _, tc := range []struct {
		name, extra, want string
	}{
		{"subscription limit", `"error":"rate_limit","apiErrorStatus":429,"quotaLimits":{"status":"rejected","resetsAt":1767284400},`, proto.TurnErrorUsageLimit},
		{"authentication", `"error":"authentication_failed","apiErrorStatus":401,`, proto.TurnErrorUser},
		{"throttled", `"error":"rate_limit","apiErrorStatus":429,`, ""},
	} {
		n := assistantNode(t)
		path := filepath.Join(t.TempDir(), id+".jsonl")
		if err := os.WriteFile(path, []byte(line(tc.extra)), 0o600); err != nil {
			t.Fatal(err)
		}
		n.paths[id] = path
		got := ""
		if kinds := n.claudeResultKinds(id); len(kinds) > 0 {
			got = kinds[0]
		}
		if got != tc.want {
			t.Errorf("%s: kind %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A default that failed before naming its model is never selected again under another alias (#3495).
func TestAssistantFallbackMarksTheResolvedDefaultUsed(t *testing.T) {
	list := proto.LauncherModels{Models: []proto.AgentModel{{ID: "default", Default: true, Resolved: "sonnet-x"}, {ID: "opus"},
		{ID: "sonnet", Resolved: "sonnet-x"}}}
	models, send := assistantRecoveryModels, assistantRecoverySend
	selected := ""
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) { return list, nil }
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		selected = execution.Model
		return nil
	}
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	p := &assistantProc{id: id, agent: "claude"}
	n.processes.Register(id, "", p)
	r := &assistantTurnRecovery{retried: map[string]bool{"": true}, used: map[string]bool{}, running: true}
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: r})
	n.runAssistantRecovery(p, r, "claude", "", modelExecution{}, "", false)
	if selected != "opus" {
		t.Fatalf("selected %q, want opus", selected)
	}
	if next, ok := nextAssistantModel(list, "opus", r.used, assistantFit{}); ok {
		t.Fatalf("the failed default is selected again as %q", next)
	}
}

// Stop cancels a recovery that has not started sending at once, not after the send in flight (#3495).
func TestAssistantInterruptCancelsBeforeWaiting(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {running: true}})
	unlock := n.execution().Writes().Take(id) // another send holds the conversation
	done := make(chan struct{})
	go func() {
		_ = n.assistantInterrupt(id)
		close(done)
	}()
	waitWithin(t, time.Second, "Stop cancels the recovery before the send lock is released", func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		return n.recoveryReg().Lookup(id) == nil
	})
	unlock()
	<-done
}

// A turn's first failure while the connection hands over is carried to the next one, not published as final (#3495).
func TestAssistantFirstFailureInTheHandoverGapIsCarried(t *testing.T) {
	k := newAssistantKeeper()
	a, b := assistantNode(t), assistantNode(t)
	a.keeperState, b.keeperState = k, k
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude")
	p.launcher, p.model, p.busy = "claude", modelExecution{Model: "primary-model"}, true
	a.handOverAssistants()
	if !a.recoverAssistantResult(p, true, "API Error: safeguards flagged") {
		t.Fatal("the first failure in the handover gap was published as final")
	}
	stubHandoverRecovery(t, a, b)
	selected := make(chan string, 1)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		selected <- execution.Model
		return nil
	}
	if adopted := k.adopt(b); len(adopted) != 1 || adopted[0] != p {
		t.Fatalf("the live conversation was not adopted: %+v", adopted)
	}
	b.resumeAdoptedFailures(true)
	select {
	case got := <-selected:
		if got != "fallback-model" {
			t.Fatalf("the carried safeguards failure did not select the fixture's fallback: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the carried first failure did not resume on the new Node")
	}
}

// A Claude safeguards refusal goes straight to the next model because Claude Code already continued once on the same one; a Codex refusal still gets its same-model retry (#4283).
func TestAssistantClaudeRefusalSwitchesAtOnce(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	models, send := assistantRecoveryModels, assistantRecoverySend
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
	}
	for _, agent := range []string{"claude", "codex"} {
		type sent struct {
			model   string
			restart bool
		}
		got := make(chan sent, 1)
		assistantRecoverySend = func(ctx context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
			_, restart := assistantRecoveryOf(ctx)
			got <- sent{execution.Model, restart}
			return nil
		}
		n := assistantNode(t)
		p := &assistantProc{id: id, agent: agent, launcher: agent, model: modelExecution{Model: "primary-model"}}
		n.processes.Register(id, "", p)
		if !n.recoverAssistantResult(p, true, "API Error: Opus 5.5's safeguards flagged this message") {
			t.Fatalf("%s: the refusal was not recovered", agent)
		}
		select {
		case s := <-got:
			if switched := agent == "claude"; s.restart != switched || switched && s.model != "fallback-model" {
				t.Errorf("%s: recovery sent on %q (restart %v)", agent, s.model, s.restart)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: no recovery send", agent)
		}
	}
}

// A fallback the gateway does not have is the recovery's own pick: spent, the next model takes the turn; the same failure on the model the user asked for stays theirs (#4283).
func TestAssistantUnavailableFallbackMovesOn(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	const missing = "There's an issue with the selected model (ccone/claude-fable-5-2). It may not exist or you may not have access to it."
	models, send := assistantRecoveryModels, assistantRecoverySend
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "default", Default: true, Resolved: "claude-opus-5-5"},
			{ID: "fable", Resolved: "ccone/claude-fable-5-2"}, {ID: "haiku", Resolved: "gemini-3.8-flash-tiered"}}}, nil
	}
	got := make(chan string, 1)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		got <- execution.Model
		return nil
	}
	n := assistantNode(t)
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "fable"}}
	n.processes.Register(id, "", p)
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {retried: map[string]bool{"": true}, switched: true,
		used: map[string]bool{"claude-opus-5-5": true, "fable": true}}})
	if !n.recoverAssistantResult(p, true, missing, proto.TurnErrorUser, assistantRecordKind) {
		t.Fatal("an unavailable fallback ended the recovery")
	}
	select {
	case m := <-got:
		if m != "haiku" {
			t.Fatalf("the chain went on to %q, want haiku", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no recovery send after the unavailable fallback")
	}
	own := assistantNode(t)
	q := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "fable"}}
	own.processes.Register(id, "", q)
	if own.recoverAssistantResult(q, true, missing, proto.TurnErrorUser, assistantRecordKind) {
		t.Fatal("a model the user asked for that does not exist was replayed")
	}
}

// A fallback the gateway does not serve is remembered for its launcher, so no chain in this or another conversation picks it again until it expires (#5234).
func TestAssistantUnavailableFallbackIsRemembered(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	const missing = "There's an issue with the selected model (ccone/claude-fable-5-2). It may not exist or you may not have access to it."
	list := proto.LauncherModels{Models: []proto.AgentModel{{ID: "default", Default: true, Resolved: "claude-opus-5-5"},
		{ID: "fable", Resolved: "ccone/claude-fable-5-2"}, {ID: "haiku", Resolved: "gemini-3.8-flash-tiered"}}}
	models, send := assistantRecoveryModels, assistantRecoverySend
	t.Cleanup(func() { assistantRecoveryModels, assistantRecoverySend = models, send })
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) { return list, nil }
	got := make(chan string, 4)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		got <- execution.Model
		return nil
	}
	n := assistantNode(t)
	p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "fable"}}
	n.processes.Register(id, "", p)
	n.recoveryReg().Replace(map[string]*assistantTurnRecovery{id: {retried: map[string]bool{"": true}, switched: true, launcher: "claude",
		used: map[string]bool{"claude-opus-5-5": true, "fable": true}}})
	if !n.recoverAssistantResult(p, true, missing, proto.TurnErrorUser, assistantRecordKind) {
		t.Fatal("an unavailable fallback ended the recovery")
	}
	if m := <-got; m != "haiku" {
		t.Fatalf("went on to %q, want haiku", m)
	}
	// The next message's chain, from the configured model: refused on it, it must not offer fable again.
	const other = "22222222-3333-4444-5555-666666666666"
	q := &assistantProc{id: other, agent: "claude", launcher: "claude", model: modelExecution{}}
	n.mu.Lock()
	n.processes.Register(other, "", q)
	n.mu.Unlock()
	if !n.recoverAssistantResult(q, true, "API Error: Opus 5.5's safeguards flagged this message") {
		t.Fatal("the refusal was not recovered")
	}
	if m := <-got; m != "haiku" {
		t.Fatalf("a later chain picked %q, want haiku (fable is unavailable)", m)
	}
	// Once it expires the model is offered again.
	n.mu.Lock()
	for k := range n.unavailable {
		n.unavailable[k] = time.Now().Add(-time.Minute)
	}
	used := map[string]bool{}
	n.markUnavailableUsed("claude", used)
	n.mu.Unlock()
	if len(used) != 0 {
		t.Fatalf("an expired unavailable model is still skipped: %v", used)
	}
}

// A model that answered here within the hour and now "does not exist" is the gateway's passing failure and is recovered; one that never answered here stays the user's to fix (#5234).
func TestAssistantTransient404OnAModelThatJustAnswered(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	const gone = "There's an issue with the selected model (claude-opus-5-5). It may not exist or you may not have access to it."
	send := assistantRecoverySend
	t.Cleanup(func() { assistantRecoverySend = send })
	got := make(chan string, 1)
	assistantRecoverySend = func(_ context.Context, _ *Node, _ *assistantProc, _, _ string, execution modelExecution) error {
		got <- execution.Model
		return nil
	}
	for _, c := range []struct {
		name      string
		repliedAt time.Time
		want      bool
	}{
		{"answered two minutes ago", time.Now().Add(-2 * time.Minute), true},
		{"answered yesterday", time.Now().Add(-26 * time.Hour), false},
		{"never answered here", time.Time{}, false},
	} {
		n := assistantNode(t)
		p := &assistantProc{id: id, agent: "claude", launcher: "claude", model: modelExecution{Model: "claude-opus-5-5"}}
		if !c.repliedAt.IsZero() {
			p.replyModel, p.repliedAt = "claude-opus-5-5", c.repliedAt
		}
		n.processes.Register(id, "", p)
		if got := n.recoverAssistantResult(p, true, gone, proto.TurnErrorUser, assistantRecordKind); got != c.want {
			t.Errorf("%s: recovered %v, want %v", c.name, got, c.want)
			continue
		}
		if c.want {
			select {
			case m := <-got:
				if m != "claude-opus-5-5" {
					t.Errorf("%s: retried on %q, want the same model first", c.name, m)
				}
			case <-time.After(2 * time.Second):
				t.Errorf("%s: no retry", c.name)
			}
		}
	}
}
