package node

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit"
)

// Starting a Codex from the phone (codex_start.go) against a fake herdr: the launcher runs through codex-start with the
// first message in a file, the start answers with the thread that message began, and the pane lists as that one
// session.

// specialPrompt has what a shell would take apart: quotes, a newline, $, backticks, Chinese, and a lot of it.
var specialPrompt = "fix \"the\" 'build' $HOME `whoami` \\n;\n第二行：中文 && rm -rf / # " + strings.Repeat("长", 3000)

const startThread = "01a19a00-0000-7000-8000-00000000c0de"

var posixCodexStartPathRE = regexp.MustCompile(` codex-start '?([^' ]+?)'?$`)
var powerShellCodexStartPathRE = regexp.MustCompile(`(?:^|\n|; )& ` + powerShellLiteralPattern + ` codex-start (` + powerShellLiteralPattern + `)$`)

// codexStartFilePath finds the JSON argument in a command captured by a fake terminal.
func codexStartFilePath(cmd string) string {
	if match := powerShellCodexStartPathRE.FindStringSubmatch(cmd); match != nil {
		return unquotePowerShellLiteral(match[1])
	}
	if match := posixCodexStartPathRE.FindStringSubmatch(cmd); match != nil {
		return match[1]
	}
	return ""
}

// startRolloutVersion is the Codex version codexStartHerdr's rollouts name.
var startRolloutVersion = "0.169.0"

// ran is the launcher's words the last start's file held, ranAgent its HERDR_AGENT.
var (
	ran            []string
	ranAgent       string
	ranReportToken string
)

// codexStartHerdr is a node on a fake herdr whose new tab's launcher "runs" Codex: once the command comes in, a rollout
// for a new thread with the file's message appears in ~/.codex (after delay).
func codexStartHerdr(t *testing.T, delay time.Duration) (*Node, *fakeHerdr, string, *[]string) {
	t.Helper()
	ensureTestShellLaunchers(t)
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	f.reply("workspace.list", map[string]any{"workspaces": []any{map[string]any{"workspace_id": "w1", "label": "proj"}}})
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusWorking, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	f.reply("tab.create", map[string]any{"tab": map[string]any{"tab_id": "w1:t2"}, "root_pane": map[string]any{"pane_id": "w1:p2"}})
	f.setScreen("w1:p2", "")
	var mu sync.Mutex
	var cmds []string
	ran, ranAgent, ranReportToken = nil, "", ""
	f.after(func(c herdrCall) {
		if c.Method != "pane.send_input" || str(c.Params["pane_id"]) != "w1:p2" {
			return
		}
		cmd := str(c.Params["text"])
		mu.Lock()
		cmds = append(cmds, cmd)
		mu.Unlock()
		path := codexStartFilePath(cmd)
		if path == "" {
			return
		}
		var file codexStartFile
		if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &file) != nil {
			return
		}
		mu.Lock()
		ran, ranAgent, ranReportToken = file.Argv, file.Agent, file.ReadonlyReportToken
		mu.Unlock()
		prompt := file.Prompt
		go func() {
			time.Sleep(delay)
			day := time.Now()
			dir := mkdir(t, filepath.Join(home, ".codex", "sessions", day.Format("2006"), day.Format("01"), day.Format("02")))
			now := time.Now().UTC().Format(time.RFC3339Nano)
			resolved, _ := filepath.EvalSymlinks(cwd) // Codex records the shell's working directory, resolved
			meta, _ := json.Marshal(map[string]any{"timestamp": now, "type": "session_meta", "payload": map[string]any{"id": startThread, "cwd": resolved, "cli_version": startRolloutVersion}})
			user, _ := json.Marshal(map[string]any{"timestamp": now, "type": "event_msg", "payload": map[string]any{"type": "item_completed",
				"item": map[string]any{"type": "UserMessage", "id": "u1", "content": []any{map[string]any{"type": "text", "text": prompt}}}}})
			_ = os.WriteFile(filepath.Join(dir, "rollout-2026-11-02T10-00-00-"+startThread+".jsonl"), []byte(string(meta)+"\n"+string(user)+"\n"), 0o600)
			// The start's first look at the home, before this file, is cached for rolloutScanInterval (5 s): as
			// writeWaitRollout does, let its next look see the rollout instead of waiting the cache out.
			clearRolloutCache(filepath.Join(home, ".codex"))
		}()
	})
	return n, f, cwd, &cmds
}

func withCodexLaunchers(t *testing.T, launchers map[string][]string) {
	t.Helper()
	saveAndRestoreNodeLauncherState(t)
	launcherCache.Lock()
	aliases := make(map[string]bool, len(launchers))
	for name := range launchers {
		aliases[name] = true
	}
	launcherCache.codex, launcherCache.at, launcherCache.rc, launcherCache.list, launcherCache.codexAliases, launcherCache.scripts, launcherCache.codexBin, launcherCache.codexScript, launcherCache.shellPath = launchers, time.Now(), "", nil, aliases, nil, "", "", ""
	launcherCache.Unlock()
}

func TestCodexStartAnswersWithTheThread(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"cx": {"OPENAI_BASE_URL=http://127.0.0.1:9", "codex", "-m", "gpt-6", "-c", "model_reasoning_effort=low"}})
	n, f, cwd, cmds := codexStartHerdr(t, 300*time.Millisecond)
	res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "cx", "prompt": specialPrompt})
	if err != nil {
		t.Fatal(err)
	}
	s := decodeSessions(t, []any{res["session"]})[0]
	if s.SessionID != startThread || s.Agent != "codex" || s.Cwd != cwd {
		t.Fatalf("answered %+v", s)
	}
	if len(*cmds) != 1 {
		t.Fatalf("commands %q", *cmds)
	}
	// The start command invokes codex-start with only the file, which holds the message and launcher words.
	cmd := (*cmds)[0]
	path := codexStartFilePath(cmd)
	invoke := localInvocation(n.bin, shellQuote) + " codex-start " + localShellQuote(path)
	want := inAgentEnv(n.dir, invoke, shellQuote)
	if runtime.GOOS == "windows" {
		want = n.agentStartCommand(invoke, shellQuote, windowsPowerShellPane)
	}
	if path == "" || cmd != want {
		t.Errorf("command %q", cmd)
	} else if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Error("the file's directory outlived the start")
	}
	if want := []string{"OPENAI_BASE_URL=http://127.0.0.1:9", "codex", "-m", "gpt-6", "-c", "model_reasoning_effort=low"}; strings.Join(ran, "\x00") != strings.Join(want, "\x00") {
		t.Errorf("runs %q, want %q", ran, want)
	}
	if ranAgent != "codex" { // herdr told it is Codex, whatever the launcher's binary is called (#3454)
		t.Errorf("HERDR_AGENT %q", ranAgent)
	}
	// One session for the pane, the thread's, and it says why it is on the terminal route.
	f.reply("session.snapshot", snapshot(nil, nil, []any{agentOf("codex", "", proto.StatusIdle, "w1:p2", "w1:t2", "w1", cwd, "")}, nil))
	if rows := rowsIn(t, n, "w1:p2"); len(rows) != 1 || rows[0].SessionID != startThread || rows[0].CodexRoute != codexRouteTerminal ||
		!strings.Contains(rows[0].CodexRouteNote, "「cx」") || !strings.Contains(rows[0].CodexRouteNote, "-c") {
		t.Errorf("sessions for the pane: %+v", rows)
	}
}

// herdr numbers its workspaces again after its server restarts, so a start's new tab can get the pane id of a tab an
// older session ran in, and the hub hands that session's binding back on every connection (#14682). The Codex started
// there is its own session only: until its thread is known the pane is not listed as the older session, which then is
// not left behind in the new folder, and the older session's record no longer names the pane.
func TestCodexStartInAReusedPaneIsNoOlderSession(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, f, cwd, _ := codexStartHerdr(t, time.Second)
	const older = "5b0e9a52-6f3c-4d21-9a7e-2c8b1d4f6e30" // ran in a tab w1:p2 before herdr's restart
	n.state.put(older, sessionState{Launcher: "claude", Cwd: mkdir(t, filepath.Join(n.home, "elsewhere")), Pane: "w1:p2"})
	n.mu.Lock()
	n.panes.AddManualWait(panes.NewWait(codexWaitID(), "w1:p2", cwd, time.Now(), true, "")) // a Codex waited there too
	n.panes.Bind(n.paneGrantsLocked(), "w1:p2", older)                                      // as the hub's stored bindings come back (fetchState)
	n.mu.Unlock()
	typed := make(chan struct{}, 1)
	f.after(func(c herdrCall) {
		if c.Method == "pane.send_input" && str(c.Params["pane_id"]) == "w1:p2" {
			select {
			case typed <- struct{}{}:
			default:
			}
		}
	})
	params, _ := json.Marshal(map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "hello"})
	done := make(chan error, 1)
	go func() {
		_, err := n.handle(context.Background(), "session.start", params)
		done <- err
	}()
	select {
	case <-typed:
	case err := <-done:
		t.Fatalf("the start ended before it typed anything: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the start typed nothing in 10 s")
	}
	// Codex runs in the pane and has written no thread yet: herdr names no session for it.
	for _, s := range listSessions(t, n) {
		if s.SessionID == older && (s.Agent == "codex" || s.PaneID != "" || s.Cwd == cwd) {
			t.Errorf("while the start waits for its thread, the older session is listed as the new tab's: %+v", s)
		}
	}
	mustNoErr(t, <-done)
	for _, s := range listSessions(t, n) {
		if s.SessionID == older && (s.Agent == "codex" || s.PaneID != "" || s.Cwd == cwd) {
			t.Errorf("after the start, the older session is listed as the new tab's: %+v", s)
		}
	}
	if st, _ := n.state.get(older); st.Pane != "" || n.codexWaitOf("w1:p2") != nil {
		t.Errorf("the older session's record %+v still names the pane, or the row that waited there stays: %v", st, n.codexWaitOf("w1:p2"))
	}
}

func TestCodexStartUsesThePurposeModel(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"cx": {"codex", "--model=old", "-c", "model_reasoning_effort=low"}})
	n, _, _, _ := codexStartHerdr(t, 0)
	_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "cx", "prompt": "hello", "model": "purpose-model"})
	mustNoErr(t, err)
	want := []string{"codex", "-c", "model_reasoning_effort=low", "--model", "purpose-model"}
	if strings.Join(ran, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("runs %q, want %q", ran, want)
	}
}

func TestCodexStartKeepsPinWhenLauncherDefaultChanges(t *testing.T) {
	const pin = "gpt-6.2-sol"
	for _, current := range []string{pin, "gpt-6.2-astra"} {
		t.Run(current, func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				model any
				want  []string
			}{
				{"pinned", pin, []string{"codex", "--model", pin}},
				{"follow with null", nil, []string{"codex", "-m", current}},
				{"follow with empty ID", "", []string{"codex", "-m", current}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					withCodexLaunchers(t, map[string][]string{"cx": {"codex", "-m", current}})
					n, _, _, _ := codexStartHerdr(t, 0)
					_, err := request(t, n, "session.start", map[string]any{
						"cwd": "~/proj", "launcher": "cx", "prompt": "hello", "model": tc.model,
					})
					mustNoErr(t, err)
					if !slices.Equal(ran, tc.want) {
						t.Fatalf("runs %q, want %q", ran, tc.want)
					}
				})
			}
		})
	}
}

func TestCodexExecutionArgsBeforePromptSeparator(t *testing.T) {
	got := codexExecutionArgs([]string{"codex", "--"}, modelExecution{Model: "purpose", Effort: "high"})
	want := []string{"codex", "--model", "purpose", "-c", "model_reasoning_effort=high", "--"}
	if !slices.Equal(got, want) {
		t.Fatalf("args = %v, want %v", got, want)
	}
}

func TestCodexStartPreservesLauncherConfig(t *testing.T) {
	if params, _ := codexStartParams([]string{"codex", "--model", "default"}, "/workspace", modelExecution{Model: "default"}); params == nil || params["model"] != nil {
		t.Fatalf("the placeholder of a legacy hub went to the shared daemon: %v", params) // its forms: codexstart, TestPlanArgsDefaultPlaceholder
	}
	for _, argv := range [][]string{
		{"codex", "-c", `model="custom"`, "-c", "model_provider=local"},
		{"codex", "--config=model=custom", "--config", "model_provider=local"},
	} {
		if !codexArgvHasModelOrProfile(argv) || codexOwnProcess(argv) == "" {
			t.Fatalf("launcher configuration not detected: %q", argv)
		}
		if params, _ := codexStartParams(argv, "/workspace", modelExecution{}); params != nil {
			t.Fatalf("provider override must stay with the launcher: %v", params)
		}
		if got := codexExecutionArgs(argv, modelExecution{}); !slices.Equal(got, argv) {
			t.Fatalf("terminal arguments = %q, want %q", got, argv)
		}
	}
}

func TestCodexPromptOnlyTaskKeepsLauncherPermissions(t *testing.T) {
	args := []string{"codex", "-c", `sandbox_mode="danger-full-access"`, "--ask-for-approval", "on-request"}
	withCodexLaunchers(t, map[string][]string{"task-codex": args})
	n, _, _, _ := codexStartHerdr(t, 0)
	_, err := request(t, n, "session.start", map[string]any{
		"cwd": "~/proj", "launcher": "task-codex", "permission_mode": "default",
		"prompt": "Inspect the project. Do not edit files, commit, or make external changes.",
	})
	mustNoErr(t, err)
	if !slices.Equal(ran, args) {
		t.Fatalf("prompt-only launch changed runtime permissions: %q, want %q", ran, args)
	}
}

func TestCodexStartPermissionModes(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		args, want []string
		managed    bool
	}{
		{"bypass", "bypassPermissions", nil, []string{"--dangerously-bypass-approvals-and-sandbox"}, false},
		{"alias bypass", "bypassPermissions", []string{"--model", "sample-model"}, []string{"--model", "sample-model", "--dangerously-bypass-approvals-and-sandbox"}, false},
		{"existing bypass", "bypassPermissions", []string{"--dangerously-bypass-approvals-and-sandbox"}, []string{"--dangerously-bypass-approvals-and-sandbox"}, false},
		{"existing yolo", "bypassPermissions", []string{"--yolo"}, []string{"--yolo"}, false},
		{"managed bypass", "bypassPermissions", nil, []string{"--dangerously-bypass-approvals-and-sandbox"}, true},
		{"managed existing bypass", "bypassPermissions", []string{"--dangerously-bypass-approvals-and-sandbox"}, nil, true},
		{"managed existing yolo", "bypassPermissions", []string{"--yolo"}, nil, true},
		{"plan", "plan", nil, codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs(), false},
		{"managed plan", "plan", nil, codexCapabilitySpecFor(codexCapReadOnly).cliReadOnlyArgs(), true},
		{"default", "default", []string{"--model", "sample-model"}, []string{"--model", "sample-model"}, false},
		{"unspecified", "", nil, nil, false},
		{"other mode", "acceptEdits", []string{"--full-auto"}, []string{"--full-auto"}, false},
		{"managed default", "default", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withCodexLaunchers(t, map[string][]string{})
			n, _, _, _ := codexStartHerdr(t, 0)
			launcher := "code-alias"
			base := []string{"codex"}
			if tc.managed {
				launcher = "managed-codex"
				n.setManaged([]proto.ManagedLauncher{{Name: launcher, Agent: "codex", Args: tc.args}})
				base = []string{n.bin, "launch", launcher}
			} else {
				withCodexLaunchers(t, map[string][]string{launcher: append([]string{"codex"}, tc.args...)})
			}
			_, err := request(t, n, "session.start", map[string]any{
				"cwd": "~/proj", "launcher": launcher, "permission_mode": tc.mode, "prompt": "Inspect the project",
			})
			mustNoErr(t, err)
			want := append(base, tc.want...)
			if tc.mode == "plan" {
				want = wantReadonlyReports(want, n.bin)
			}
			if !slices.Equal(ran, want) {
				t.Fatalf("started with %q, want %q", ran, want)
			}
		})
	}
}

// Execute the captured start through codex-start and, for managed launchers, the real launch socket path.
// The rule both paths apply, the node to a start's argv and personad launch to a managed launcher's deferred one: the flag
// goes before the first "--" unless the options there already bypass, and a value flag's value is not an option. These
// are the shapes TestCodexStartBypassLauncherArguments starts for real.
func TestCodexBypassArgsShapes(t *testing.T) {
	const bypass = "--dangerously-bypass-approvals-and-sandbox"
	for _, c := range []struct{ args, want []string }{
		{[]string{"codex"}, []string{"codex", bypass}},
		{[]string{"codex", "--yolo"}, []string{"codex", "--yolo"}},
		{[]string{"codex", bypass}, []string{"codex", bypass}},
		{[]string{"codex", "--"}, []string{"codex", bypass, "--"}},
		{[]string{"codex", "--", "--yolo"}, []string{"codex", bypass, "--", "--yolo"}},
		{[]string{"codex", "--", bypass}, []string{"codex", bypass, "--", bypass}},
		{[]string{"codex", "--yolo", "--", "--yolo"}, []string{"codex", "--yolo", "--", "--yolo"}},
		{[]string{"codex", "--model", "sample-model", "--", "--", "--yolo"}, []string{"codex", "--model", "sample-model", bypass, "--", "--", "--yolo"}},
		{[]string{"codex", "--model", "--yolo"}, []string{"codex", "--model", "--yolo", bypass}},
	} {
		args := slices.Clone(c.args)
		if got := codexBypassArgs(args); !slices.Equal(got, c.want) || !slices.Equal(args, c.args) {
			t.Errorf("codexBypassArgs(%q) = %q (argv now %q), want %q", c.args, got, args, c.want)
		}
	}
}

func TestCodexStartBypassLauncherArguments(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("requires a POSIX shell")
	}
	// Each case runs its start for real: the start file in a fresh process, and for a managed launcher personad launch
	// in another, both this test binary started again. One case per path the flag takes runs every time (an alias over a
	// managed launcher, a managed launcher's -- that defers the flag to launch, the default mode); the rest per release.
	// TestCodexBypassArgsShapes checks the insertion rule on every shape here in-process, every time.
	everyday := map[string]bool{"alias shadows managed yolo": true, "managed prompt yolo": true, "managed default separator": true}
	for _, tc := range []struct {
		name, mode string
		alias      bool
		args       []string
		managed    []string
		want       []string
	}{
		{"alias shadows managed yolo", "bypassPermissions", true, nil, []string{"--yolo"}, []string{"--dangerously-bypass-approvals-and-sandbox"}},
		{"alias shadows managed bypass", "bypassPermissions", true, nil, []string{"--dangerously-bypass-approvals-and-sandbox"}, []string{"--dangerously-bypass-approvals-and-sandbox"}},
		{"alias separator", "bypassPermissions", true, []string{"--"}, nil, []string{"--dangerously-bypass-approvals-and-sandbox", "--"}},
		{"alias prompt yolo", "bypassPermissions", true, []string{"--", "--yolo"}, nil, []string{"--dangerously-bypass-approvals-and-sandbox", "--", "--yolo"}},
		{"alias prompt bypass", "bypassPermissions", true, []string{"--", "--dangerously-bypass-approvals-and-sandbox"}, nil, []string{"--dangerously-bypass-approvals-and-sandbox", "--", "--dangerously-bypass-approvals-and-sandbox"}},
		{"alias existing option", "bypassPermissions", true, []string{"--yolo", "--", "--yolo"}, nil, []string{"--yolo", "--", "--yolo"}},
		{"alias first separator", "bypassPermissions", true, []string{"--model", "sample-model", "--", "--", "--yolo"}, nil, []string{"--model", "sample-model", "--dangerously-bypass-approvals-and-sandbox", "--", "--", "--yolo"}},
		{"managed separator", "bypassPermissions", false, nil, []string{"--"}, []string{"--dangerously-bypass-approvals-and-sandbox", "--"}},
		{"managed prompt yolo", "bypassPermissions", false, nil, []string{"--", "--yolo"}, []string{"--dangerously-bypass-approvals-and-sandbox", "--", "--yolo"}},
		{"managed prompt bypass", "bypassPermissions", false, nil, []string{"--", "--dangerously-bypass-approvals-and-sandbox"}, []string{"--dangerously-bypass-approvals-and-sandbox", "--", "--dangerously-bypass-approvals-and-sandbox"}},
		{"managed existing option", "bypassPermissions", false, nil, []string{"--yolo", "--", "--yolo"}, []string{"--yolo", "--", "--yolo"}},
		{"managed first separator", "bypassPermissions", false, nil, []string{"--model", "sample-model", "--", "--", "--yolo"}, []string{"--model", "sample-model", "--dangerously-bypass-approvals-and-sandbox", "--", "--", "--yolo"}},
		{"alias default separator", "default", true, []string{"--", "--yolo"}, nil, []string{"--", "--yolo"}},
		{"managed default separator", "default", false, nil, []string{"--", "--yolo"}, []string{"--", "--yolo"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !everyday[tc.name] {
				testkit.Slow(t, "starts this test binary once or twice per case; three cases run every time")
			}
			withCodexLaunchers(t, map[string][]string{})
			n, _, _, _ := codexStartHerdr(t, 0)
			launchKeyHome(t)
			dir := t.TempDir()
			// Native starts read shell rc files; keep the fake launcher away from the user's rc.
			t.Setenv("ZDOTDIR", dir)
			self, err := os.Executable()
			mustNoErr(t, err)
			n.bin = filepath.Join(dir, "personad")
			writeFile(t, n.bin, "#!/bin/sh\nNODE_TEST_LAUNCH=1 exec "+shellQuote(self)+" \"$@\"\n")
			mustNoErr(t, os.Chmod(n.bin, 0o755))
			program := filepath.Join(dir, "codex")
			writeFile(t, program, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$OUT\"\nprintf '%s' \"${PERSONA_CODEX_BYPASS_PERMISSIONS-unset}\" > \"$OUT_ENV\"\n")
			mustNoErr(t, os.Chmod(program, 0o755))
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("OUT", filepath.Join(dir, "args"))
			t.Setenv("OUT_ENV", filepath.Join(dir, "env"))
			launcher := "code-launcher"
			n.setManaged([]proto.ManagedLauncher{{Name: launcher, Agent: "codex", Args: tc.managed}})
			if tc.alias {
				withCodexLaunchers(t, map[string][]string{launcher: append([]string{"codex"}, tc.args...)})
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			ln, err := n.listenOnce(ctx)
			mustNoErr(t, err)
			defer ln.Close()
			_, err = request(t, n, "session.start", map[string]any{
				"cwd": "~/proj", "launcher": launcher, "permission_mode": tc.mode, "prompt": "Inspect the project",
			})
			mustNoErr(t, err)
			file := filepath.Join(dir, "start.json")
			b, _ := json.Marshal(codexStartFile{Argv: ran, Prompt: "Inspect the project"})
			writeFile(t, file, string(b))
			args, _ := json.Marshal([]string{file})
			cmd := exec.CommandContext(ctx, self, "-test.run=^TestCodexStartHelper$")
			cmd.Env = append(os.Environ(), "PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS="+string(args))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("codex-start: %v: %s", err, out)
			}
			got, err := os.ReadFile(os.Getenv("OUT"))
			mustNoErr(t, err)
			want := append(slices.Clone(tc.want), "--", "Inspect the project")
			if !tc.alias && slices.Contains(tc.managed, "--") {
				want = append(slices.Clone(tc.want), "Inspect the project")
			}
			if string(got) != strings.Join(want, "\n")+"\n" {
				t.Errorf("executed args %q, want %q", strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"), want)
			}
			if got, err := os.ReadFile(os.Getenv("OUT_ENV")); err != nil || string(got) != "unset" {
				t.Errorf("internal permission marker reached Codex: %q, %v", got, err)
			}
		})
	}
}

func TestCodexStartAsyncRequestReturnsTheRealThread(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, _, cwd, cmds := codexStartHerdr(t, 100*time.Millisecond)
	res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "hi", "async": true})
	if err != nil {
		t.Fatalf("Codex async request: %v", err)
	}
	s := decodeSessions(t, []any{res["session"]})[0]
	if s.SessionID != startThread || s.Agent != "codex" || s.Cwd != cwd || s.Starting {
		t.Fatalf("answered %+v, want the completed Codex thread %s", s, startThread)
	}
	if len(*cmds) != 1 || !slices.Equal(ran, []string{"codex"}) {
		t.Fatalf("Codex commands %q, argv %q", *cmds, ran)
	}
}

func TestCodexStartWaitFromEnv(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 180 * time.Second},
		{" 4m30s ", 270 * time.Second},
		{"invalid", 180 * time.Second},
		{"0s", 180 * time.Second},
		{"-1s", 180 * time.Second},
	} {
		t.Setenv(codexStartWaitEnv, tc.value)
		if got := codexStartWaitFromEnv(); got != tc.want {
			t.Errorf("%s=%q: got %s, want %s", codexStartWaitEnv, tc.value, got, tc.want)
		}
	}
}

// The launcher cannot run (the helper says so on the pane): the start fails at once with that line; nothing comes:
// it fails after codexStartWait saying what to look at.
func TestCodexStartFailures(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"nocodex": {"codex-not-installed"}})
	n, f, _, _ := codexStartHerdr(t, time.Hour)
	f.setScreen("w1:p2", "% personad codex-start: codex-not-installed not found in PATH\n% \n")
	start := time.Now()
	_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "nocodex", "prompt": "hi"})
	if err == nil || !strings.Contains(err.Error(), "codex-not-installed not found in PATH") || time.Since(start) > 5*time.Second {
		t.Errorf("err %v after %s", err, time.Since(start))
	}
	old := codexStartWait
	t.Setenv(codexStartWaitEnv, "1500ms")
	codexStartWait = codexStartWaitFromEnv()
	t.Cleanup(func() { codexStartWait = old })
	f.setScreen("w1:p2", "› Ask Codex to do anything\n")
	_, err = request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "nocodex", "prompt": "hi"})
	if err == nil || !strings.Contains(err.Error(), "1.5 秒内没认出它这次的会话") {
		t.Errorf("timeout: %v", err)
	}
}

// codexTrustDialogs are Codex's folder trust dialogs by version: 0.167's as `herdr pane read --source visible` read it
// off a new tab (Codex 0.167.0 in a fresh git repository, 2026-11-09), 0.163's, and 0.153's as the earlier match knew it.
func codexTrustDialogs(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "codexstart", "trust-0.167.txt"))
	mustNoErr(t, err)
	return map[string]string{
		"0.167": string(b),
		"0.163": "  Trust this folder? Codex can read, edit, and run files here.\n\n› 1. Trust and continue\n  2. Quit\n\n  enter continue · esc quit\n",
		"0.153": "> You are in /tmp/proj\n\n  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt injection.\n\n" +
			"› 1. Yes, continue\n  2. No, quit\n\n  Press enter to continue\n",
	}
}

// tallPane answers pane.read the way herdr does for a pane rows tall whose screen is drawn from its top (fakeHerdr's
// screen): "visible" leaves out the blank rows under it, "recent" counts them, so the last 40 recent rows of a 51-row
// pane showing Codex 0.167's trust dialog are all blank (#2351).
func tallPane(f *fakeHerdr, rows int) {
	f.handle("pane.read", func(p map[string]any) any {
		f.mu.Lock()
		text := f.screen[str(p["pane_id"])]
		f.mu.Unlock()
		all := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
		for len(all) < rows {
			all = append(all, "")
		}
		if p["source"] == "visible" {
			for len(all) > 0 && strings.TrimSpace(all[len(all)-1]) == "" {
				all = all[:len(all)-1]
			}
		}
		if lines, _ := p["lines"].(float64); lines > 0 && int(lines) < len(all) {
			all = all[len(all)-int(lines):]
		}
		return map[string]any{"read": map[string]any{"text": strings.Join(all, "\n") + "\n"}}
	})
}

// Codex's trust dialog for the folder the user chose is answered in a pane taller than the dialog (enter: the selected
// trust option), whatever its other option says.
func TestCodexStartTrustsTheFolder(t *testing.T) {
	for name, dialog := range codexTrustDialogs(t) {
		t.Run(name, func(t *testing.T) {
			withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
			n, f, _, _ := codexStartHerdr(t, 2*time.Second)
			tallPane(f, 51)
			// The rollout only comes 2 s after the command: the start waits on, and the dialog stays until it is answered.
			f.screenSteps("w1:p2", isKeys("enter"), dialog, "› Ask Codex to do anything\n")
			res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "hello"})
			mustNoErr(t, err)
			if s := decodeSessions(t, []any{res["session"]})[0]; s.SessionID != startThread {
				t.Errorf("answered %+v", s)
			}
			if keys := f.trace("pane.send_keys"); len(keys) != 1 || !strings.Contains(keys[0], `["enter"]`) {
				t.Errorf("keys %v", keys)
			}
			if closed := f.trace("tab.close", "pane.close"); len(closed) != 0 {
				t.Fatalf("closed a start whose thread appeared after trusting the folder: %v", closed)
			}
		})
	}
}

// A start that gives up on a dialog drawn from the top of a tall pane says what the tab shows, not its blank bottom rows.
func TestCodexStartFailureShowsATopDialog(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	old := codexStartWait
	codexStartWait = 1500 * time.Millisecond
	t.Cleanup(func() { codexStartWait = old })
	n, f, _, _ := codexStartHerdr(t, time.Hour)
	tallPane(f, 51)
	// A dialog the start does not answer: neither the trust dialog, an update offer nor the sign-in screen, which ends
	// the start at once (TestCodexStartOnSignInScreenFailsAtOnce).
	f.setScreen("w1:p2", "  Pick a color theme\n\n› 1. Dark\n  2. Light\n  3. Match the terminal\n\n  Press enter to continue\n")
	_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "hi"})
	if err == nil || !strings.Contains(err.Error(), "没认出它这次的会话") || !strings.Contains(err.Error(), "Match the terminal") {
		t.Errorf("err %v", err)
	}
	if keys := f.trace("pane.send_keys"); len(keys) != 0 {
		t.Errorf("answered a screen that is not the trust dialog: %v", keys)
	}
}

// codexTrustKeys walks the cursor to the option that trusts the folder, and answers no other dialog.
func TestCodexTrustKeys(t *testing.T) {
	dialogs := codexTrustDialogs(t)
	onSecond := strings.Replace(strings.Replace(dialogs["0.167"], "› 1. Trust", "  1. Trust", 1), "  2. Back", "› 2. Back", 1)
	trustSecond := "  Trust this folder?\n\n› 1. Back to Agent Command Center\n  2. Trust and continue\n\n  enter continue · esc back\n"
	for name, tc := range map[string]struct {
		screen string
		want   []string
	}{
		"0.167":                      {dialogs["0.167"], []string{"enter"}},
		"0.163":                      {dialogs["0.163"], []string{"enter"}},
		"0.153":                      {dialogs["0.153"], []string{"enter"}},
		"cursor on the other option": {onSecond, []string{"up", "enter"}},
		"trust listed second":        {trustSecond, []string{"down", "enter"}},
		"no cursor drawn yet":        {strings.Replace(dialogs["0.167"], "› 1.", "  1.", 1), nil},
		"no trust option":            {"  Trust this folder?\n\n› 1. Back to Agent Command Center\n  2. Quit\n", nil},
		"update prompt":              {"  ✨ Update available! 0.166.0 -> 0.167.0\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  Press enter to continue\n", nil},
		"approval of a command naming trust": {"  Would you like to run the following command?\n\n  $ cat trust.txt\n\n› 1. Yes, proceed (y)\n" +
			"  2. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel\n", nil},
		"composer": {"› Ask Codex to do anything\n\n  gpt-6 default · ~/proj\n", nil},
	} {
		if got := codexTrustKeys(tc.screen); !slices.Equal(got, tc.want) {
			t.Errorf("%s: keys %q, want %q", name, got, tc.want)
		}
	}
}

// A directory picked through a symlink: Codex's rollout has where it really is, and that is still this start's.
func TestCodexStartThroughASymlink(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, _, cwd, _ := codexStartHerdr(t, 300*time.Millisecond)
	if err := os.Symlink(cwd, filepath.Join(filepath.Dir(cwd), "link")); err != nil {
		t.Fatal(err)
	}
	res, err := request(t, n, "session.start", map[string]any{"cwd": "~/link", "launcher": "codex", "prompt": "hello", "workspace_id": "w1"})
	mustNoErr(t, err)
	if s := decodeSessions(t, []any{res["session"]})[0]; s.SessionID != startThread {
		t.Errorf("answered %+v", s)
	}
}

// codex-start passes the message on byte for byte, as one argument after "--", with the launcher's variables set.
func TestCodexStartHelper(t *testing.T) {
	if os.Getenv("PERSONA_CODEX_START_HELPER") == "1" {
		var args []string
		_ = json.Unmarshal([]byte(os.Getenv("PERSONA_CODEX_START_ARGS")), &args)
		start := CodexStart
		if i := slices.Index(os.Args, "--"); i >= 0 {
			switch os.Args[i+1] {
			case "codex-start":
			case "tab-start":
				start = TabStart
			default:
				t.Fatalf("unexpected helper command %q", os.Args[i+1])
			}
			args = os.Args[i+2:]
		}
		err := start(args)
		fmt.Println(err)
		exitNodeTest(3)
	}
	dir := t.TempDir()
	file, out := filepath.Join(dir, "start.json"), filepath.Join(dir, "out")
	sh, _ := exec.LookPath("sh")
	b, _ := json.Marshal(codexStartFile{Argv: []string{"OUT=" + out, sh, "-c", `printf '%s|%s' "$1" "$2" > "$OUT"`, "sh"}, Prompt: specialPrompt})
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal([]string{file})
	cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
	cmd.Env = append(os.Environ(), "PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS="+string(args))
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	got, err := os.ReadFile(out)
	mustNoErr(t, err)
	if string(got) != "--|"+specialPrompt {
		t.Errorf("passed %q", got)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Error("the file was left behind")
	}
}

func TestCodexStartScopesOrcaHooksWithoutChangingExplicitLaunchers(t *testing.T) {
	for _, tc := range []struct {
		name, help string
		isolate    bool
		args, want []string
	}{
		{"Orca local", "--no-daemon", true, nil, []string{"--no-daemon"}},
		{"older CLI", "other options", true, nil, nil},
		{"other host", "--no-daemon", false, nil, nil},
		{"explicit remote", "--no-daemon", true, []string{"--remote", "unix:///server"}, []string{"--config=check_for_update_on_startup=false", "--remote", "unix:///server"}},
		{"already isolated", "--no-daemon", true, []string{"-c", "model=example"}, []string{"-c", "model=example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			program, file, out := filepath.Join(dir, "codex"), filepath.Join(dir, "start.json"), filepath.Join(dir, "out")
			script := "#!/bin/sh\nif [ \"$1\" = --help ]; then printf '%s' \"$CLI_HELP\"; exit 0; fi\nprintf '%s\\n' \"$@\" > \"$OUT\"\n"
			if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			words := append([]string{program}, tc.args...)
			b, _ := json.Marshal(codexStartFile{Argv: words, Prompt: "one complete prompt", IsolateHooks: tc.isolate})
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
			args, _ := json.Marshal([]string{file})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
			cmd.Env = append(os.Environ(), "PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS="+string(args), "OUT="+out, "CLI_HELP="+tc.help)
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, b)
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			want := append(append([]string(nil), tc.want...), "--", "one complete prompt")
			if string(got) != strings.Join(want, "\n")+"\n" {
				t.Fatalf("argv: %q, want %q", got, want)
			}
		})
	}
}

func TestCodexStartPreservesNativeShellFunction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows launchers do not use a Unix shell")
	}
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}
	dir := t.TempDir()
	file, out := filepath.Join(dir, "start.json"), filepath.Join(dir, "out")
	program := filepath.Join(dir, "codex")
	script := "#!/bin/sh\nprintf '%s\\n' \"$PERSONA_TEST_LAUNCHER_MARK\" \"$@\" > \"$OUT\"\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	rc := `export PATH="$PERSONA_TEST_CODEX_BIN:$PATH"
function codex { PERSONA_TEST_LAUNCHER_MARK=from-function command codex --function-flag "$@"; }
alias codex='codex --alias-already-expanded'
`
	if err := os.WriteFile(filepath.Join(dir, ".zshrc"), []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, prompt string }{
		{"with_first_message", specialPrompt},
		{"without_first_message", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b, _ := json.Marshal(codexStartFile{Argv: []string{"codex", "--alias-already-expanded"}, Prompt: tt.prompt})
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
			args, _ := json.Marshal([]string{file})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
			cmd.Env = append(os.Environ(), "HOME="+dir, "ZDOTDIR="+dir, "SHELL=/bin/zsh",
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "OUT="+out, "PERSONA_TEST_CODEX_BIN="+dir,
				"PERSONA_HOME="+filepath.Join(dir, "state"), "PERSONA_AGENT_SANDBOX=off",
				"PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS="+string(args))
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, b)
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			want := "from-function\n--function-flag\n--alias-already-expanded\n"
			if tt.prompt != "" {
				want += "--\n" + tt.prompt + "\n"
			}
			if string(got) != want {
				t.Fatalf("launcher environment/flags or literal prompt lost: got %d bytes, want %d; prefix %q",
					len(got), len(want), got[:min(100, len(got))])
			}
		})
	}
}

func TestCodexStartHonorsLoginShellWithBothRCFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows launchers do not use a Unix shell")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	for _, shell := range []struct {
		name, path, marker, flag string
	}{
		{"bash", bash, "from-bash", "--from-bash"},
		{"zsh", zsh, "from-zsh", "--from-zsh"},
	} {
		for _, prompt := range []struct {
			name  string
			value string
		}{
			{"with_first_message", specialPrompt},
			{"without_first_message", ""},
		} {
			for _, lookup := range []string{"inherited_path", "rc_path", "function_only"} {
				t.Run(shell.name+"/"+prompt.name+"/"+lookup, func(t *testing.T) {
					root := t.TempDir()
					home := filepath.Join(root, "home")
					bin := filepath.Join(root, "bin")
					if err := os.MkdirAll(home, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(bin, 0o700); err != nil {
						t.Fatal(err)
					}
					for name, path := range map[string]string{"bash": bash, "zsh": zsh} {
						if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
							t.Fatal(err)
						}
					}
					out := filepath.Join(root, "fake-codex.out")
					launcherBin := bin
					if lookup != "inherited_path" {
						launcherBin = filepath.Join(root, "launchers")
						if err := os.MkdirAll(launcherBin, 0o700); err != nil {
							t.Fatal(err)
						}
					}
					program := filepath.Join(launcherBin, "codex")
					script := "#!/bin/sh\n{\nprintf 'RC=%s\\n' \"$PERSONA_TEST_RC\"\nprintf 'FUNCTION=%s\\n' \"$PERSONA_TEST_FUNCTION\"\nfor arg do printf 'arg=%s\\n' \"$arg\"; done\n} > \"$OUT\"\n"
					if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
						t.Fatal(err)
					}
					rcPath, command := "", "command codex"
					if lookup == "rc_path" {
						rcPath = "export PATH=" + shellQuote(launcherBin) + ":\"$PATH\"\n"
					} else if lookup == "function_only" {
						command = "command " + shellQuote(program)
					}
					bashRC := rcPath + "export PERSONA_TEST_RC=from-bash\n" +
						"codex() { export PERSONA_TEST_FUNCTION=from-bash; " + command + " --from-bash \"$@\"; }\n"
					zshRC := rcPath + "export PERSONA_TEST_RC=from-zsh\n" +
						"codex() { export PERSONA_TEST_FUNCTION=from-zsh; " + command + " --from-zsh \"$@\"; }\n"
					if err := os.WriteFile(filepath.Join(home, ".bashrc"), []byte(bashRC), 0o600); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(zshRC), 0o600); err != nil {
						t.Fatal(err)
					}
					file := filepath.Join(root, "start.json")
					b, err := json.Marshal(codexStartFile{
						Argv:   []string{"codex", "--launcher-flag", "argument with spaces"},
						Prompt: prompt.value,
					})
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(file, b, 0o600); err != nil {
						t.Fatal(err)
					}
					args, err := json.Marshal([]string{file})
					if err != nil {
						t.Fatal(err)
					}
					cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
					cmd.Dir = root
					cmd.Env = []string{
						"HOME=" + home,
						// The marker keeps the helper's TestMain from replacing HOME with a fresh throw-away one
						// (isolateNodeTestHome): bash reads its .bashrc from HOME.
						nodeTestHomeMarker + "=" + home,
						"ZDOTDIR=" + home,
						"SHELL=" + shell.path,
						"PATH=" + bin,
						"PWD=" + root,
						"OUT=" + out,
						"PERSONA_HOME=" + filepath.Join(home, "persona"),
						"PERSONA_AGENT_SANDBOX=off",
						"PERSONA_CODEX_START_HELPER=1",
						"PERSONA_CODEX_START_ARGS=" + string(args),
					}
					if b, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("CodexStart helper: %v: %s", err, b)
					}
					got, err := os.ReadFile(out)
					if err != nil {
						t.Fatal(err)
					}
					want := "RC=" + shell.marker + "\nFUNCTION=" + shell.marker + "\n"
					want += "arg=" + shell.flag + "\narg=--launcher-flag\narg=argument with spaces\n"
					if prompt.value != "" {
						want += "arg=--\narg=" + prompt.value + "\n"
					}
					if string(got) != want {
						t.Fatalf("launcher shell, arguments, or literal prompt differ: got %q, want %q", got, want)
					}
				})
			}
		}
	}
}

func TestCodexStartDefersLookupOnlyWithASupportedShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows launchers do not use a Unix shell")
	}
	for _, explicit := range []bool{false, true} {
		t.Run(fmt.Sprintf("explicit_path=%t", explicit), func(t *testing.T) {
			root := t.TempDir()
			bin := mkdir(t, filepath.Join(root, "empty-path"))
			out := filepath.Join(root, "out")
			program := filepath.Join(root, "codex")
			if err := os.WriteFile(program, []byte("#!/bin/sh\nprintf executed > \"$OUT\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			command := "codex"
			if explicit {
				command = program
			}
			file := filepath.Join(root, "start.json")
			b, _ := json.Marshal(codexStartFile{Argv: []string{command}})
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
			args, _ := json.Marshal([]string{file})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
			cmd.Dir = root
			cmd.Env = []string{
				"HOME=" + root, "ZDOTDIR=" + root, "SHELL=/bin/sh", "PATH=" + bin, "OUT=" + out,
				"PERSONA_HOME=" + filepath.Join(root, "persona"), "PERSONA_AGENT_SANDBOX=off",
				"PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS=" + string(args),
			}
			output, err := cmd.CombinedOutput()
			if explicit {
				if err != nil {
					t.Fatalf("explicit launcher without a supported shell: %v: %s", err, output)
				}
				if got, err := os.ReadFile(out); err != nil || string(got) != "executed" {
					t.Fatalf("explicit launcher output %q: %v", got, err)
				}
			} else {
				if err == nil || !strings.Contains(string(output), "codex not found in PATH") {
					t.Fatalf("native lookup without a supported shell: %v: %s", err, output)
				}
				if _, err := os.Stat(out); !os.IsNotExist(err) {
					t.Fatalf("a relative codex outside PATH was executed, or stat failed: %v", err)
				}
			}
		})
	}
}

func TestCodexStartRestoresShellContextAfterRC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows launchers do not use a Unix shell")
	}
	root := t.TempDir()
	dir := filepath.Join(root, `project with "quotes"`)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	physicalDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	linkedDir := filepath.Join(root, "linked project")
	if err := os.Symlink(dir, linkedDir); err != nil {
		t.Fatal(err)
	}
	// noPWD starts codex-start with no PWD in its environment (go test gives the test one, which the helper would
	// inherit): its shell must still end in the folder as opened, not the physical one (#27954).
	for _, tc := range []struct {
		name, shell, prompt string
		symlink, noPWD      bool
	}{
		{"zsh with prompt", "zsh", specialPrompt, false, false},
		{"zsh without prompt", "zsh", "", false, false},
		{"bash with prompt", "bash", specialPrompt, false, false},
		{"bash without prompt", "bash", "", false, false},
		{"zsh symlink with prompt", "zsh", specialPrompt, true, false},
		{"zsh symlink without prompt", "zsh", "", true, false},
		{"bash symlink with prompt", "bash", specialPrompt, true, false},
		{"bash symlink without prompt", "bash", "", true, false},
		{"zsh symlink without inherited PWD", "zsh", specialPrompt, true, true},
		{"bash symlink without inherited PWD", "bash", specialPrompt, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requestedDir := dir
			if tc.symlink {
				requestedDir = linkedDir
			}
			shell, err := exec.LookPath(tc.shell)
			if err != nil {
				t.Skipf("%s not installed", tc.shell)
			}
			home := filepath.Join(root, tc.shell+"-home")
			bin := filepath.Join(root, tc.shell+"-bin")
			caseName := strings.ReplaceAll(tc.name, " ", "-")
			marker := filepath.Join(root, caseName+"-injected")
			literal := "value with spaces;$(touch " + marker + ")"
			if err := os.MkdirAll(home, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(root, caseName+".out")
			program := filepath.Join(bin, "codex")
			script := `#!/bin/sh
{
printf 'cwd=%s\n' "$(pwd -P)"
printf 'PWD=%s\n' "$PWD"
printf 'CODEX_HOME=%s\n' "${CODEX_HOME-unset}"
printf 'PERSONA_TEST_LITERAL=%s\n' "${PERSONA_TEST_LITERAL-unset}"
printf 'HERDR_AGENT=%s\n' "${HERDR_AGENT-unset}"
printf 'PERSONA_TEST_FUNCTION=%s\n' "${PERSONA_TEST_FUNCTION-unset}"
if env | grep -q '^__PERSONA_CODEX_START_'; then printf 'carrier=leaked\n'; else printf 'carrier=clear\n'; fi
for arg do printf 'arg=%s\n' "$arg"; done
} > "$OUT"
`
			if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			rc := "export PATH=" + shellQuote(bin) + `:"$PATH"
cd /
export CODEX_HOME=/from-rc
export PERSONA_TEST_LITERAL=from-rc
export HERDR_AGENT=from-rc
function codex {
  if env | grep -q '^__PERSONA_CODEX_START_'; then
    printf 'carrier leaked into launcher function\n' > "$OUT"
    return 1
  fi
  PERSONA_TEST_FUNCTION=from-function command codex --function-flag "$@"
}
alias codex='codex --alias-already-expanded'
`
			rcName := ".zshrc"
			if tc.shell == "bash" {
				rcName = ".bashrc"
			}
			if err := os.WriteFile(filepath.Join(home, rcName), []byte(rc), 0o600); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, caseName+"-start.json")
			b, _ := json.Marshal(codexStartFile{
				Argv:   []string{"CODEX_HOME=/from-launcher", "PERSONA_TEST_LITERAL=" + literal, "PERSONA_TEST_FUNCTION=from-launcher", "codex", "--launcher-flag", "argument with spaces"},
				Prompt: tc.prompt,
				Dir:    requestedDir,
				Agent:  "codex",
			})
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
			args, _ := json.Marshal([]string{file})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
			env := os.Environ()
			if tc.noPWD {
				env = withoutEnv(env, []string{"PWD"})
			}
			cmd.Env = append(env, "HOME="+home, "ZDOTDIR="+home, "SHELL="+shell,
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "OUT="+out,
				"PERSONA_HOME="+filepath.Join(root, "persona-home"), "PERSONA_AGENT_SANDBOX=off",
				"PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS="+string(args))
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("CodexStart helper: %v: %s", err, b)
			}
			got, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			want := "cwd=" + physicalDir + "\nPWD=" + requestedDir + "\nCODEX_HOME=/from-launcher\nPERSONA_TEST_LITERAL=" + literal + "\nHERDR_AGENT=codex\nPERSONA_TEST_FUNCTION=from-function\ncarrier=clear\n"
			want += "arg=--function-flag\narg=--launcher-flag\narg=argument with spaces\n"
			if tc.prompt != "" {
				want += "arg=--\narg=" + tc.prompt + "\n"
			}
			if string(got) != want {
				t.Errorf("Codex context/args = %q, want %q", got, want)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Errorf("launcher assignment was evaluated as shell code; created %s", marker)
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
		})
	}
}

func TestCodexStartExecKeepsExplicitAssignmentsOutOfArgv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Windows launchers do not use a Unix shell")
	}
	t.Setenv("PERSONA_AGENT_SANDBOX", "off")
	secretValue := "private value with spaces"
	secretAssignment := "CODEX_HOME=" + secretValue
	_, argv, env, _ := codexStartExec("/opt/bin/codex", []string{"codex", "--flag"}, nil, []string{secretAssignment})
	joinedArgv := strings.Join(argv, "\x00")
	if strings.Contains(joinedArgv, secretAssignment) || strings.Contains(joinedArgv, secretValue) {
		t.Fatalf("explicit launcher secret appeared in helper argv: %q", argv)
	}
	var carrier string
	for _, entry := range env {
		name, value, ok := strings.Cut(entry, "=")
		if ok && strings.HasPrefix(name, "__PERSONA_CODEX_START_") && value == secretAssignment {
			carrier = name
		}
	}
	if carrier == "" {
		t.Fatalf("explicit assignment was not preserved in an environment carrier")
	}
	if !slices.Contains(argv, carrier) {
		t.Fatalf("helper argv does not refer to its environment carrier %q: %q", carrier, argv)
	}
}

// codex-start's environment: the file's agent replaces a HERDR_AGENT the shell had (appended, the inherited one would
// come first, the one getenv and herdr read); no agent (tab-start) leaves HERDR_AGENT as it was. The launcher's own
// words go in after what the shell had, as before. `env` prints the environment exactly as it was exec'd.
func TestCodexStartReplacesAnInheritedHerdrAgent(t *testing.T) {
	envBin, err := exec.LookPath("env")
	if err != nil {
		t.Skip("no env(1)")
	}
	for _, tc := range []struct{ name, agent, want, marker string }{
		{"codex-start", "codex", "HERDR_AGENT=codex", codexStartMarker},
		{"tab-start", "", "HERDR_AGENT=inherited", "PERSONA_CODEX_START=inherited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "start.json")
			b, _ := json.Marshal(codexStartFile{Argv: []string{"CODEX_MARK=launcher", envBin}, Agent: tc.agent})
			if err := os.WriteFile(file, b, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$", "--", tc.name, file)
			cmd.Env = append(os.Environ(), "HERDR_AGENT=inherited", "PERSONA_CODEX_START=inherited", "PERSONA_CODEX_START_HELPER=1")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			var agents, markers []string
			mark := false
			for _, kv := range strings.Split(string(out), "\n") {
				if strings.HasPrefix(kv, "HERDR_AGENT=") {
					agents = append(agents, kv)
				}
				if strings.HasPrefix(kv, "PERSONA_CODEX_START=") {
					markers = append(markers, kv)
				}
				mark = mark || kv == "CODEX_MARK=launcher"
			}
			if !slices.Equal(markers, []string{tc.marker}) {
				t.Errorf("start markers %q, want %q", markers, tc.marker)
			}
			if !slices.Equal(agents, []string{tc.want}) || !mark {
				t.Errorf("environment has %q (launcher's variable: %v), want %s", agents, mark, tc.want)
			}
		})
	}
}

// Codex's launchers from ~/.zshrc: aliases whose one command is codex, with their words; one that does more is not.
func TestCodexAliasLaunchers(t *testing.T) {
	out := asNode(t, `alias cx='codex -m gpt-6 -c model_reasoning_effort=low'
alias cxr="CODEX_HOME=/tmp/codex-two codex --remote unix:///tmp/s.sock"
alias cxe='export OPENAI_BASE_URL=http://127.0.0.1:9; codex -c model="gpt-6-mini"'
alias cdcx='cd /tmp && codex'
alias dmcc='ANTHROPIC_BASE_URL=http://127.0.0.1:8 claude'
`, launcherScript)
	list, codex, _, _ := mergeLaunchers(out)
	got := map[string]proto.Launcher{}
	for _, l := range list {
		got[l.Name] = l
	}
	if got["cx"].Agent != "codex" || got["cx"].Model != "gpt-6" || got["cxe"].Model != "gpt-6-mini" || got["dmcc"].Agent != "" {
		t.Errorf("launchers %+v", list)
	}
	if _, ok := got["cdcx"]; ok {
		t.Error("an alias that does more than run codex became a launcher")
	}
	want := map[string][]string{
		"cx":  {"codex", "-m", "gpt-6", "-c", "model_reasoning_effort=low"},
		"cxr": {"CODEX_HOME=/tmp/codex-two", "codex", "--remote", "unix:///tmp/s.sock"},
		"cxe": {"OPENAI_BASE_URL=http://127.0.0.1:9", "codex", "-c", "model=gpt-6-mini"},
	}
	for name, w := range want {
		if strings.Join(codex[name], "\x00") != strings.Join(w, "\x00") {
			t.Errorf("%s runs as %q, want %q", name, codex[name], w)
		}
	}
	if codexOwnProcess(codex["cx"]) != "-c" || codexOwnProcess(codex["cxr"]) != "" || codexOwnProcess([]string{"codex", "-c", "a=1", "--remote", "unix:///s"}) != "" {
		t.Errorf("own process: %q %q", codexOwnProcess(codex["cx"]), codexOwnProcess(codex["cxr"]))
	}
	// Plain codex on the PATH is a launcher of its own.
	list, codex, _, _ = mergeLaunchers(launcherBegin + "\x1d\x1d/usr/local/bin/codex\n" + launcherEnd)
	if len(list) != 1 || list[0].Name != "codex" || list[0].Agent != "codex" || len(codex["codex"]) != 1 {
		t.Errorf("plain codex: %+v %v", list, codex)
	}
}

func TestCodexStartUsesSupportedNativeShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Codex starts do not use a Unix shell")
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not installed")
	}
	zsh, zerr := exec.LookPath("zsh")
	for _, mode := range []struct {
		name string
		zsh  bool
	}{{"zsh", true}, {"bash-fallback", false}} {
		for _, userShell := range []string{"sh", "dash", "fish", "ksh"} {
			t.Run(mode.name+"/SHELL-"+userShell, func(t *testing.T) {
				if mode.zsh && zerr != nil {
					t.Skip("zsh not installed")
				}
				root := t.TempDir()
				home := filepath.Join(root, "home")
				bin := filepath.Join(root, "bin")
				traps := filepath.Join(root, "traps")
				dir := filepath.Join(root, `project with "quotes"`)
				for _, d := range []string{home, bin, traps, dir} {
					if err := os.MkdirAll(d, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				physicalDir, err := filepath.EvalSymlinks(dir)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(bash, filepath.Join(bin, "bash")); err != nil {
					t.Fatal(err)
				}
				if mode.zsh {
					if err := os.Symlink(zsh, filepath.Join(bin, "zsh")); err != nil {
						t.Fatal(err)
					}
				}
				out := filepath.Join(root, "fake-codex.out")
				literalMarker := filepath.Join(root, "literal-was-executed")
				literal := "value with spaces;$(printf injected > " + shellQuote(literalMarker) + ")"
				fake := `
{
printf 'cwd=%s\n' "$(pwd -P)"
printf 'PWD=%s\n' "$PWD"
if [[ ${CODEX_HOME+x} == x ]]; then printf 'CODEX_HOME=set:<%s>\n' "$CODEX_HOME"; else printf 'CODEX_HOME=unset\n'; fi
printf 'PERSONA_TEST_LITERAL=%s\n' "$PERSONA_TEST_LITERAL"
printf 'HERDR_AGENT=%s\n' "$HERDR_AGENT"
printf 'FUNCTION=%s\n' "$PERSONA_TEST_FUNCTION"
carrier=clear
for name in $(compgen -e); do case "$name" in __PERSONA_CODEX_START_*) carrier=leaked;; esac; done
printf 'carrier=%s\n' "$carrier"
for arg do printf 'arg=%s\n' "$arg"; done
} > "$OUT"
`
				if err := os.WriteFile(filepath.Join(bin, "codex"), []byte("#!"+bash+"\n"+fake), 0o700); err != nil {
					t.Fatal(err)
				}
				trapMarker := filepath.Join(root, "unsupported-shell-ran")
				for _, name := range []string{"sh", "dash", "fish", "ksh"} {
					trap := "#!/bin/sh\nprintf 'executed\\n' > " + shellQuote(trapMarker) + "\nexit 0\n"
					if err := os.WriteFile(filepath.Join(traps, name), []byte(trap), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				rc := "export PATH=" + shellQuote(bin) + "\ncd /\nexport CODEX_HOME=from-rc HERDR_AGENT=from-rc PERSONA_TEST_LITERAL=from-rc\n" +
					"codex() { export PERSONA_TEST_FUNCTION=from-function; command codex --function-flag \"$@\"; }\n"
				rcName := ".zshrc"
				if !mode.zsh {
					rcName = ".bashrc"
				}
				if err := os.WriteFile(filepath.Join(home, rcName), []byte(rc), 0o600); err != nil {
					t.Fatal(err)
				}
				startFile := filepath.Join(root, "start.json")
				b, err := json.Marshal(codexStartFile{Argv: []string{"CODEX_HOME=", "PERSONA_TEST_LITERAL=" + literal, "codex", "argument with spaces"}, Dir: dir, Agent: "codex"})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(startFile, b, 0o600); err != nil {
					t.Fatal(err)
				}
				args, _ := json.Marshal([]string{startFile})
				cmd := exec.Command(os.Args[0], "-test.run=^TestCodexStartHelper$")
				cmd.Dir = root
				env := withoutEnv(os.Environ(), []string{"HOME", "ZDOTDIR", "SHELL", "PATH", "PWD", "OUT", "CODEX_HOME", "HERDR_AGENT", "PERSONA_TEST_LITERAL", "PERSONA_TEST_FUNCTION", "PERSONA_HOME", "PERSONA_AGENT_SANDBOX", "PERSONA_CODEX_START_HELPER", "PERSONA_CODEX_START_ARGS"})
				cmd.Env = append(env, "HOME="+home, "ZDOTDIR="+home, "SHELL="+filepath.Join(traps, userShell), "PATH="+bin, "PWD="+root,
					"OUT="+out, "CODEX_HOME=outer", "HERDR_AGENT=inherited", "PERSONA_TEST_LITERAL=outer", "PERSONA_HOME="+filepath.Join(root, "persona-home"),
					"PERSONA_AGENT_SANDBOX=off", "PERSONA_CODEX_START_HELPER=1", "PERSONA_CODEX_START_ARGS="+string(args))
				if b, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("CodexStart: %v: %s", err, b)
				}
				got, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				want := "cwd=" + physicalDir + "\nPWD=" + dir + "\nCODEX_HOME=set:<>\nPERSONA_TEST_LITERAL=" + literal + "\nHERDR_AGENT=codex\nFUNCTION=from-function\ncarrier=clear\narg=--function-flag\narg=argument with spaces\n"
				if string(got) != want {
					t.Errorf("fake Codex observation = %q, want %q", got, want)
				}
				for _, marker := range []string{literalMarker, trapMarker} {
					if _, err := os.Stat(marker); err == nil {
						t.Errorf("unexpected shell execution marker: %s", marker)
					} else if !os.IsNotExist(err) {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

func TestStartCodexRejectsInvalidConfigModelWhenUnset(t *testing.T) {
	t.Run("unset model fails fast before opening tab", func(t *testing.T) {
		n, f, cwd, _ := codexStartHerdr(t, 0)
		if err := os.MkdirAll(n.codexHome(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(n.codexHome(), "config.toml"), []byte("model = \"GPT-6.2 Sol\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{}, "hello", "w1", "", "")
		if err == nil || refusalCode(err) != "codex_invalid_config_model" || !strings.Contains(err.Error(), "gpt-6.2-sol") {
			t.Fatalf("got err=%v (code=%q), want codex_invalid_config_model suggesting gpt-6.2-sol", err, refusalCode(err))
		}
		if len(f.trace("tab.create")) != 0 {
			t.Fatalf("expected fail-fast before tab.create, got %v", f.trace("tab.create"))
		}
	})

	t.Run("explicit model bypasses invalid config.toml model", func(t *testing.T) {
		n, _, cwd, _ := codexStartHerdr(t, 5*time.Millisecond)
		if err := os.MkdirAll(n.codexHome(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(n.codexHome(), "config.toml"), []byte("model = \"GPT-6.2 Sol\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := n.startCodex(t.Context(), n.defaultHost().(host.Launcher), cwd, "codex", []string{"codex"}, modelExecution{Model: "gpt-6.2-sol"}, "hello", "w1", "", "")
		if err != nil {
			t.Fatalf("explicit model startCodex failed: %v", err)
		}
		if s == nil {
			t.Fatal("expected session")
		}
	})
}

func TestCodexExecutionDefaultPlaceholder(t *testing.T) {
	for _, argv := range [][]string{{"codex", "exec"}, {"codex", "--model", "default", "exec"}, {"codex", "--model=default", "exec", "--"}} {
		for _, model := range []string{"", "default"} {
			got := codexExecutionArgs(argv, modelExecution{Model: model})
			for _, arg := range got {
				if arg == "default" || arg == "--model=default" {
					t.Fatalf("placeholder reached Codex: %v", got)
				}
			}
		}
	}
}

func TestCodexPlaceholderKeepsLauncherDefault(t *testing.T) {
	got := codexExecutionArgs([]string{"codex", "--model", "configured-model", "exec"}, modelExecution{Model: "default"})
	if !slices.Contains(got, "configured-model") {
		t.Fatalf("lost target launcher default: %v", got)
	}
}

func TestVisitorCodexAgentBindsBeforeFirstInput(t *testing.T) {
	n, _, _, _ := codexStartHerdr(t, 200*time.Millisecond)
	const given = "00000000-0000-4000-8000-000000000011"
	res, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "visitor": true, "session_id": given, "prompt": "Review the summary"})
	if err != nil {
		t.Fatal(err)
	}
	s := decodeSessions(t, []any{res["session"]})[0]
	if s.SessionID != startThread || !n.isVisitorSession(startThread) {
		t.Fatalf("unmarked thread: %q", s.SessionID)
	}
	args := strings.Join(ran, " ")
	if !strings.Contains(args, given) || !strings.Contains(args, "shell_tool") || !strings.Contains(args, "memories") {
		t.Error("unbound or unrestricted terminal start")
	}
}
