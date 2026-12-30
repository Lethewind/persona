//go:build !node_shard || node_session

package node

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

func TestTaskInstructionsCodexStartAndRestore(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, _, cwd, _ := codexStartHerdr(t, 0)
	setupTaskCodexCLI(t, n)
	if err := os.WriteFile(filepath.Join(mkdir(t, n.codexHome()), "config.toml"), []byte(`model = "gpt-6"`), 0600); err != nil {
		t.Fatal(err)
	}
	const rules = "Use one closeout.\nKeep the task's scope."
	res, err := request(t, n, "session.start", map[string]any{"cwd": cwd, "launcher": "codex", "prompt": "Summarize the failed checks", "task_instructions": rules, "task_attachments": "<attached_images>\n/image.png\n</attached_images>"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ran, codexTaskConfig(rules)) {
		t.Fatalf("argv=%q", ran)
	}
	s := decodeSessions(t, []any{res["session"]})[0]
	st, ok := n.state.get(s.SessionID)
	if !ok || st.TaskInstructions != rules || st.TaskInstructionChannel != "codex" {
		t.Fatalf("state=%+v", st)
	}
	argv, ok := n.agentResumeArgv(agentLaunch{Agent: "codex", Launcher: "codex", TaskInstructions: codexKeptTaskInstructions(st)}, s.SessionID)
	if !ok || !strings.Contains(strings.Join(argv, " "), "developer_instructions=") {
		t.Fatalf("restore=%q %v", argv, ok)
	}
	raw, err := os.ReadFile(n.codexPath(s.SessionID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), rules) || !strings.Contains(string(raw), "Summarize the failed checks") || !strings.Contains(string(raw), "attached_images") {
		t.Fatalf("assignment transcript=%s", raw)
	}
}

func TestTaskInstructionsPreserveCodexConfiguration(t *testing.T) {
	n, _, home := herdrNode(t)
	setupTaskCodexCLI(t, n)
	project := mkdir(t, filepath.Join(home, "proj"))
	cwd := mkdir(t, filepath.Join(project, "work"))
	if !n.taskCodexChannel(t.Context(), "codex", cwd, []string{"codex"}, nil) {
		t.Fatal("clean native start lost its channel")
	}
	for _, argv := range [][]string{{"codex", "--remote", "unix:///example.sock"}, {"codex", "--profile", "work"}, {"wrapper"}} {
		if n.taskCodexChannel(t.Context(), "codex", cwd, argv, nil) {
			t.Fatalf("unsafe argv accepted: %q", argv)
		}
	}
	for _, env := range []string{"CODEX_HOME", "CODEX_CONFIG_DIR"} {
		t.Run(env, func(t *testing.T) {
			t.Setenv(env, t.TempDir())
			if n.taskCodexChannel(t.Context(), "codex", cwd, []string{"codex"}, nil) {
				t.Fatalf("accepted a custom %s", env)
			}
		})
	}
	for _, location := range []struct{ name, dir string }{
		{"home", mkdir(t, n.codexHome())},
		{"project ancestor", mkdir(t, filepath.Join(project, ".codex"))},
	} {
		t.Run(location.name, func(t *testing.T) {
			path := filepath.Join(location.dir, "config.toml")
			t.Cleanup(func() { _ = os.Remove(path) })
			for _, tc := range []struct {
				name, config string
				want         bool
			}{
				{"ordinary", `model = "gpt-6"
# developer_instructions = "ignored comment"
[profiles.work]
model = "gpt-6"
[mcp_servers.example]
command = "example"
args = ["model_instructions_file"]
[mcp_servers.example.env]
instructions = '''
developer_instructions = "inside a multiline string"
'''`, true},
				{"developer instructions", `developer_instructions = ""`, false},
				{"instructions", `instructions = "Use my instructions"`, false},
				{"model file", `model_instructions_file = "instructions.md"`, false},
				{"experimental file", `experimental_instructions_file = "instructions.md"`, false},
				{"profile", "[profiles.work]\n\"developer_instructions\" = 'Use my profile'", false},
				{"dotted profile", `profiles.work.model_instructions_file = "instructions.md"`, false},
				{"invalid TOML", `model = [`, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if err := os.WriteFile(path, []byte(tc.config), 0600); err != nil {
						t.Fatal(err)
					}
					if got := n.taskCodexChannel(t.Context(), "codex", cwd, []string{"codex"}, nil); got != tc.want {
						t.Fatalf("channel = %t, want %t", got, tc.want)
					}
				})
			}
		})
	}
	mkdir(t, filepath.Join(project, ".codex", "config.toml"))
	if n.taskCodexChannel(t.Context(), "codex", cwd, []string{"codex"}, nil) {
		t.Fatal("accepted a non-regular config file")
	}
	t.Run("symlinked working directory", func(t *testing.T) {
		alias := filepath.Join(home, "work-link")
		if err := os.Symlink(cwd, alias); err != nil {
			if os.IsPermission(err) {
				t.Skipf("cannot create a symlink: %v", err)
			}
			t.Fatal(err)
		}
		if n.taskCodexChannel(t.Context(), "codex", alias, []string{"codex"}, nil) {
			t.Fatal("missed the project config above the symlink target")
		}
	})
}

func TestTaskInstructionsRejectCodexWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell launcher wrappers")
	}
	n, home := testNode(t)
	wrapper := setupTaskCodexCLI(t, n)
	writeExecutable(t, wrapper, "#!/bin/sh\nexec codex --profile work \"$@\"\n")
	if n.taskCodexChannel(t.Context(), "codex", home, []string{"codex"}, nil) {
		t.Fatal("accepted a wrapper with a custom profile")
	}
}

func TestTaskInstructionsUseCodexStartShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix shell startup files")
	}
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(shell); err != nil {
				t.Skipf("%s is unavailable", shell)
			}
			n, home := testNode(t)
			setupTaskCodexCLI(t, n)
			t.Setenv("SHELL", shell)
			writeFile(t, filepath.Join(home, ".zshrc"), "")
			writeFile(t, filepath.Join(home, ".bashrc"), "")
			writeFile(t, filepath.Join(n.codexHome(), "config.toml"), `model = "gpt-6"`)
			if !n.taskCodexChannel(t.Context(), "codex", home, []string{"codex"}, nil) {
				t.Fatal("clean native launcher was rejected")
			}
			rc := filepath.Join(home, "."+shell+"rc")
			writeFile(t, rc, `codex() { CODEX_HOME="$HOME/other" command codex "$@"; }`+"\n")
			if n.taskCodexChannel(t.Context(), "codex", home, []string{"codex"}, nil) {
				t.Fatal("accepted a same-name shell function that selects another home")
			}
			writeFile(t, rc, `if [ "${HERDR_ENV-}" = 1 ]; then export CODEX_CONFIG_DIR="$HOME/other"; fi`+"\n")
			if n.taskCodexChannel(t.Context(), "codex", home, []string{"codex"}, codexPaneEnv(&herdrHost{})) {
				t.Fatal("accepted a config override selected by the pane's startup files")
			}
		})
	}
}

func TestTaskInstructionsClaudeFileRestoreAndHook(t *testing.T) {
	n, asked := closeoutStartNode(t, func() (string, error) { return "duplicate", nil })
	n.dir = t.TempDir()
	rules := "Keep scope.\n<closeout status=\"done\">\n</closeout>"
	file, err := n.taskInstructionFile(rules)
	if err != nil {
		t.Fatal(err)
	}
	n.state.put(startID, sessionState{TaskInstructions: rules, TaskInstructionFile: file, TaskInstructionChannel: "claude"})
	argv, ok := n.claudeResumeArgv(claudeLaunch{Launcher: "claude", TaskInstructionFile: file}, startID)
	if !ok || !strings.Contains(strings.Join(argv, " "), "--append-system-prompt-file") || strings.Contains(strings.Join(argv, " "), rules) {
		t.Fatalf("restore=%q %v", argv, ok)
	}
	if out := n.closeoutStart(t.Context(), sockRequest{Kind: "hook", Pane: "w1:p1"}, startHook(startID)); out != nil || asked.Load() != 0 {
		t.Fatalf("duplicate guidance=%v asks=%d", out, asked.Load())
	}
}

func TestTaskInstructionsClaudeWrapperChannel(t *testing.T) {
	home := fakeCLIHome(t)
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(`forward() { claude "$@"; }
strip() { claude; }
custom() { claude --append-system-prompt "Existing policy" "$@"; }
`), 0600); err != nil {
		t.Fatal(err)
	}
	n, _, _ := herdrNode(t)
	for name, want := range map[string]bool{"forward": true, "strip": false, "custom": false} {
		if got := n.taskClaudeChannel(t.Context(), name); got != want {
			t.Errorf("%s=%v", name, got)
		}
	}
}

func TestTaskInstructionsClaudeStartKeepsFirstMessage(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	path := writeExecutable(t, filepath.Join(home, "bin", "forward"), "#!/bin/sh\nexec claude \"$@\"\n")
	withScripts(t, map[string]string{"forward": fakeexe.Script(path)})
	cwd := mkdir(t, filepath.Join(home, "proj"))
	startPane(t, f, screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	promptLands(t, f, home, cwd)
	const rules = "Keep this assignment's scope.\nUse one closeout."
	_, err := request(t, n, "session.start", map[string]any{"session_id": startID, "workspace_id": "w1", "async": true, "client_msg_id": "rules-echo", "cwd": cwd, "launcher": "forward", "prompt": "fix the build", "task_instructions": rules})
	if err == nil {
		err = n.starts.wait(t.Context(), startID)
	}
	if err != nil {
		t.Fatal(err)
	}
	n.firstWait.Wait()
	if rec, ok := n.echoes.Record(startID, "rules-echo"); !ok || rec.Text != "fix the build" {
		t.Fatalf("dedicated instructions entered echo: %+v", rec)
	}
	raw, readErr := os.ReadFile(n.transcriptPath(startID))
	if readErr != nil || !strings.Contains(string(raw), "fix the build") || strings.Contains(string(raw), rules) {
		t.Fatalf("first message=%s %v", raw, readErr)
	}
	st, _ := n.state.get(startID)
	if st.TaskInstructions != rules || st.TaskInstructionFile == "" || st.TaskInstructionChannel != "claude" {
		t.Fatalf("state=%+v", st)
	}
	trace := strings.Join(f.trace(), "\n")
	if !strings.Contains(trace, "--append-system-prompt-file") || strings.Contains(trace, rules) {
		t.Fatalf("trace=%s", trace)
	}
}

func TestTaskInstructionsFollowAnEngineSwitch(t *testing.T) {
	n, f, home, cwd, _ := switchNode(t, "idle", longTurn)
	const rules = "Keep the accepted task's scope. Use one closeout."
	n.state.update(sidA, func(st *sessionState) bool {
		st.TaskInstructions = rules
		st.TaskInstructionChannel = "claude"
		return true
	})
	if err := pick(t, n, map[string]any{"launcher": "cx", "model": "gpt-6"}); err != nil {
		t.Fatal(err)
	}
	f.reset()
	quitsToShell(f, cwd)
	files := codexComesUp(t, f, home, "w1:p1", true)
	if err := tell(t, n, "Continue the assignment", true); err != nil {
		t.Fatal(err)
	}
	got := files()
	if len(got) != 1 || strings.Count(got[0].Prompt, rules) != 1 {
		t.Fatalf("switched first message=%+v", got)
	}
	st, _ := n.state.get(switchedThread)
	if st.TaskInstructions != rules {
		t.Fatalf("switched state=%+v", st)
	}
}

func TestTaskInstructionsResumeFallbackDoesNotDropPolicy(t *testing.T) {
	const rules = "Keep the task's rules."
	got, err := nodekit.TaskResumeFallback(t.Context(), "Continue the assignment", rules, true, "claude")
	if err != nil || got != "Continue the assignment\n\n"+rules {
		t.Fatalf("continuation=%q %v", got, err)
	}
	if _, err = nodekit.TaskResumeFallback(t.Context(), "", rules, true, "claude"); rpcCode(err) != "task_instructions_resume" {
		t.Fatalf("bare Resume=%v", err)
	}
	if got, err = nodekit.TaskResumeFallback(t.Context(), "Continue", rules, true, ""); err != nil || got != "Continue" {
		t.Fatalf("history policy repeated: %q %v", got, err)
	}
}

func TestTaskInstructionsBareResumeRefusesBeforeCreatingATerminal(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	path := writeExecutable(t, filepath.Join(home, "bin", "fallback"), "#!/bin/sh\nexec claude --append-system-prompt \"Existing policy\" \"$@\"\n")
	withScripts(t, map[string]string{"fallback": fakeexe.Script(path)})
	cwd := mkdir(t, filepath.Join(home, "proj"))
	writeUserLine(t, home, cwd, startID, "Original assignment")
	n.state.put(startID, sessionState{Launcher: "fallback", Cwd: cwd, TaskInstructions: "Keep the scope", TaskInstructionChannel: "claude"})
	_, err := request(t, n, "session.start", map[string]any{"resume_session_id": startID, "launcher": "fallback"})
	if rpcCode(err) != "task_instructions_resume" {
		t.Fatalf("resume=%v", err)
	}
	if calls := f.trace("tab.create", "workspace.create", "pane.send_input"); len(calls) != 0 {
		t.Fatalf("resume created a terminal: %q", calls)
	}
	startPane(t, f, screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	_, err = request(t, n, "session.start", map[string]any{"resume_session_id": startID, "workspace_id": "w1", "launcher": "fallback", "client_msg_id": "resume-echo", "prompt": "Continue"})
	if rec, ok := n.echoes.Record(startID, "resume-echo"); err != nil || !ok || rec.Text != "Continue\n\nKeep the scope" {
		t.Fatalf("resume echo=%+v err=%v", rec, err)
	}
}

// A family without a Claude owner has no instruction file: its rules go in with the first message.
func TestTaskInstructionsWorkAgentFirstMessage(t *testing.T) {
	for _, kind := range []string{agyAgent, cursorAgent} {
		t.Run(kind, func(t *testing.T) {
			x := newWorkFirstFixture(t, kind, agentWithStatus(kind, proto.StatusWorking))
			const rules = "Keep the scope of this task."
			if _, err := x.n.startOnce(t.Context(), x.home, kind, agyFirstMessage, "", "w1", "", "", "", "", "", modelExecution{TaskInstructions: rules}); err != nil {
				t.Fatalf("start: %v", err)
			}
			x.n.firstWait.Wait()
			if got := strings.Join(x.f.trace("agent.prompt"), "\n"); !strings.Contains(got, agyFirstMessage) || !strings.Contains(got, rules) {
				t.Fatalf("the first message lost its rules: %s", got)
			}
		})
	}
}
