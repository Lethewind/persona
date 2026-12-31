package sessionops_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

const resumeID = "5d0c1a52-3f0e-4b8a-9a51-6f2b7c9e0d14"

// TestMain dispatches the managed launch through the same CLI as a direct resume.
func runRecoveryLauncher(args []string) int {
	cmd := exec.Command(filepath.Join(os.Getenv("HOME"), ".local", "bin", "claude"), args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if cmd.Run() != nil {
		return 1
	}
	return 0
}

type recoveryCLI struct {
	*testNode
	dir string
}

const recoveryReply = testkit.ClaudeCLIStart + `echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$CLI_FAKE_DIR/stdin.jsonl"
  case "$line" in
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      echo "{\"type\":\"control_response\",\"response\":{\"subtype\":\"success\",\"request_id\":\"$id\"}}" ;;
    *'"type":"user"'*)
      echo '{"type":"stream_event","event":{"type":"message_start","message":{"usage":{"input_tokens":5}}},"parent_tool_use_id":null}'
      echo '{"type":"result","subtype":"success","result":"hello"}' ;;
  esac
done
`

// Ask for a launcher catalog over the same initialize control as a real probe.
const recoveryCatalog = `  case "$line" in
    *'"request_id":"persona-models"'*)
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":%s}}}\n' "$CLI_FAKE_MODELS"
      exit 0 ;;
  esac
`

func startRecoveryCLI(t *testing.T, row recordtest.Row, script string, managed ...proto.ManagedLauncher) *recoveryCLI {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLI_FAKE_DIR", dir)
	saved := map[string]any{}
	if row.Launcher != "" {
		saved[resumeID] = row
	}
	n := startNodeWithPrep(t, nil, saved, func(data string) {
		home := filepath.Dir(data)
		if row.Launcher != "" {
			resumeTranscript(t, resumeID)
		}
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0600); err != nil {
			t.Fatal(err)
		}
		const readLine = "while IFS= read -r line; do\n"
		body := strings.Replace(script, readLine, readLine+recoveryCatalog, 1)
		installStartClaude(t, "#!/bin/sh\ncase \" $* \" in *\" --version \"*) echo '2.1.353 (Claude Code)'; exit 0 ;; esac\n"+fakeexe.ClaudeToolsReady(body))
	})
	configureIsolated(n, managed...)
	return &recoveryCLI{testNode: n, dir: dir}
}

func resumeTranscript(t *testing.T, id string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".claude", "projects", "-assistant")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(`{"type":"user"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *recoveryCLI) send(id, launcher, text string, options ...modelswitch.Execution) string {
	f.t.Helper()
	params := map[string]any{"session_id": id, "launcher": launcher, "text": text, "origin": "user", "origin_known": true}
	if id == "" {
		params["cwd"] = startAssistantDir()
	} else if row, ok := f.saved[id].(recordtest.Row); ok {
		params["cwd"] = row.Cwd
	}
	if len(options) != 0 {
		e := options[0]
		params["model"], params["model_fingerprint"] = e.Model, e.Fingerprint
		// The foreign engine's effort is part of its execution, not a per-message override.
		if e.UseEffort {
			params["exec"] = proto.ExecTurn{WireModel: e.Model, WireEffort: e.Effort}
		}
		params["is_main"], params["follows_setting"], params["task_execution"] = e.IsMain, e.FollowsSetting, e.Strict
	}
	return startAssistantReplyOf(f.t, f.call("assistant.send", params)).SessionID
}

func (f *recoveryCLI) file(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(b)
}

func (f *recoveryCLI) proc(id string) *nodeassistant.Process { return f.node.Assistants().Session(id) }

func (f *recoveryCLI) idle(id string) {
	f.t.Helper()
	f.until("the end of the model recovery turn", func() bool {
		p := f.proc(id)
		if p == nil || p.Turning() {
			return false
		}
		_, _, chain := p.TurnAsked()
		return chain == nil
	})
	f.must("sessions.list", map[string]any{})
}
func recoveryRecord(n *testNode, id string) (recordtest.Row, bool) {
	var put struct {
		Session string         `json:"session_id"`
		State   recordtest.Row `json:"state"`
	}
	all := n.events("state.put")
	for i := len(all) - 1; i >= 0; i-- {
		put.State = recordtest.Row{}
		if json.Unmarshal([]byte(all[i]), &put) == nil && put.Session == id {
			return put.State, true
		}
	}
	row, ok := n.saved[id].(recordtest.Row)
	return row, ok
}

func (f *recoveryCLI) row(id string) (recordtest.Row, bool) { return recoveryRecord(f.testNode, id) }

func TestTaskExecutionSkipsConversationRecoveryAtRPCBoundary(t *testing.T) {
	for _, strict := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary recovery", true: "strict task"}[strict], func(t *testing.T) {
			f := startRecoveryCLI(t, recordtest.Row{
				Launcher: "claude", Cwd: t.TempDir(), Model: "primary-model", FollowsSetting: true,
				ModelRecovery: &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Reason: proto.ModelRecoveryReasonQuota},
			}, recoveryReply)
			id := f.send(resumeID, "claude", "next request", modelswitch.Execution{Model: "primary-model", Strict: strict, FollowsSetting: true})
			f.idle(id)
			if argv := f.file("cli-argv"); !strings.Contains(argv, "--model primary-model") || strings.Contains(argv, "--model fallback-model") {
				t.Fatalf("wrong model reached: %q, want primary model", argv)
			}
		})
	}
}

const recoveryFallbackCLI = testkit.ClaudeCLIAuthStatus + `printf '%s\n' "$*" >> "$CLI_FAKE_DIR/cli-argv"
echo '{"type":"system","subtype":"init"}'
model=primary-model
case "$*" in *'--model fallback-model'*) model=fallback-model ;; esac
inits=0
while IFS= read -r line; do
  case "$line" in
    *'"subtype":"initialize"'*)
      rid=$(printf '%s' "$line" | sed -n 's/.*"request_id":"\([^"]*\)".*/\1/p')
      inits=$((inits+1))
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{}}}\n' "$rid"
      if [ "$inits" -ge 2 ]; then
        echo '{"type":"system","subtype":"background_tasks_changed","tasks":[]}'
      fi ;;
    *'"type":"user"'*)
      printf '%s\n' "$line" >> "$CLI_FAKE_DIR/user.jsonl"
      count=$(cat "$CLI_FAKE_DIR/attempts" 2>/dev/null || echo 0)
      count=$((count+1))
      echo "$count" > "$CLI_FAKE_DIR/attempts"
      printf '{"type":"stream_event","event":{"type":"message_start","message":{"model":"%s","usage":{"input_tokens":5}}},"parent_tool_use_id":null}\n' "$model"
      if [ "$count" -le 2 ]; then
        echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"There is an issue with the selected model (primary-model). It may not exist or you may not have access to it."}'
      else
        echo '{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"answered by fallback"}},"parent_tool_use_id":null}'
        echo '{"type":"result","subtype":"success","is_error":false,"result":"answered by fallback"}'
      fi ;;
  esac
done
`

func TestAssistantStaysOnTheFallbackThatAnswered(t *testing.T) {
	t.Setenv("CLI_FAKE_MODELS", `[{"value":"default","displayName":"Default"},{"value":"primary-model","resolvedModel":"primary-model"},{"value":"fallback-model","resolvedModel":"fallback-model"}]`)
	f := startRecoveryCLI(t, recordtest.Row{}, recoveryFallbackCLI)
	configured := modelswitch.Execution{Model: "primary-model", Fingerprint: "fp-main"}
	id := f.send("", "claude", "original request", configured)
	f.until("the refusal to move to the fallback", func() bool { return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 3 })
	f.idle(id)
	starts := strings.Count(f.file("cli-argv"), "\n")
	f.send(id, "claude", "next message", configured)
	f.until("the next message to be answered", func() bool { return strings.Count(f.file("user.jsonl"), `"type":"user"`) == 4 })
	f.idle(id)
	if got := strings.Count(f.file("cli-argv"), "\n"); got != starts {
		t.Fatalf("the next message restarted the conversation (%d starts, was %d): %s", got, starts, f.file("cli-argv"))
	}
	if p := f.proc(id); p == nil || p.Runs().Model != "fallback-model" {
		t.Fatalf("the worker's next message left the fallback: %+v", p)
	}
}

// Use the RPC and the actual assistant process to complement the owner tests
// that can distinguish expiry, an explicit reset and a successful probe.
func TestProtectedModelAtDelivery(t *testing.T) {
	for _, tc := range []struct {
		name            string
		legacy, expired bool
	}{
		{"shared availability", false, false}, {"legacy switch", true, false}, {"expired switch", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := recordtest.Row{Launcher: "claude", Cwd: t.TempDir(), Model: "primary-model", IsMain: true}
			if tc.legacy {
				saved.ModelRecovery = &proto.ModelRecovery{From: "primary-model", To: "fallback-model", Returning: !tc.expired, Reason: proto.ModelRecoveryReasonQuota}
			}
			f := startRecoveryCLI(t, saved, recoveryReply)
			o := f.node.Assistants()
			primary := modelswitch.Execution{Model: "primary-model", IsMain: true}
			if tc.legacy {
				at := time.Now()
				if tc.expired {
					at = at.Add(-nodeassistant.HoldDuration - time.Minute)
				}
				o.Hold(resumeID, "claude", primary, modelswitch.Execution{Model: "fallback-model"}, nil, at)
			}
			o.ModelUnavailable("claude", time.Now(), primary.Model)
			id := f.send(resumeID, "claude", "next message", primary)
			f.idle(id)
			if p := f.proc(id); p == nil || p.Runs().Model != primary.Model || o.Holding(id) {
				t.Fatal("the protected message kept a fallback")
			}
			if st, ok := f.row(id); !ok || st.ModelRecovery != nil || st.Model != primary.Model {
				t.Fatalf("the saved model did not return to the setting: %+v", st)
			}
			if o.Unavailable("claude", primary.Model, "") == tc.legacy {
				t.Fatal("only a previous switch can release shared unavailability")
			}
		})
	}
}

func TestFallbackOwnerMessageAtDelivery(t *testing.T) {
	f := startRecoveryCLI(t, recordtest.Row{}, recoveryReply)
	configured := modelswitch.Execution{Model: "primary-model", Fingerprint: "fp-main"}
	id := f.send("", "claude", "original request", configured)
	f.idle(id)
	fallback := modelswitch.Execution{Model: "fallback-model", Supervision: true}
	f.node.Assistants().Hold(id, "claude", f.proc(id).Runs(), fallback, nil, time.Now())
	f.send(id, "claude", "next message", configured)
	f.idle(id)
	if model := f.proc(id).Runs(); model.Model != fallback.Model || model.Supervision {
		t.Fatalf("the owner's message runs on %q, marked as the manager's: %v", model.Model, model.Supervision)
	}
}
