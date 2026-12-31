package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"

	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

// handTypedSession is Claude session startID typed by hand into one of Persona's terminals (herdr pane w1:p1), not started
// by Persona: running and at rest, nothing on record for it, its transcript in profile (its launcher's own
// CLAUDE_CONFIG_DIR) and its claude's environment naming launcher name's gateway, as inferLauncher reads it. The
// first message to a branch of it opens herdr pane w7:p1 showing screen.
func handTypedSession(t *testing.T, name string, screen string) (n *Node, f *fakeHerdr, profile, cwd string) {
	t.Helper()
	n, f, home := herdrNode(t)
	profile = mkdir(t, filepath.Join(home, "claude profile"))
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
	cwd = mkdir(t, filepath.Join(home, "project"))
	project := mkdir(t, filepath.Join(profile, "projects", sessionassistant.ClaudeProjectName(cwd)))
	path := filepath.Join(project, startID+".jsonl")
	writeFile(t, path, strings.ReplaceAll(strings.Replace(forkLines, `"uuid":"u1"`, `"uuid":"u1","cwd":`+strconv.Quote(cwd), 1), `"S"`, strconv.Quote(startID)))
	n.localTranscripts.Paths().SetNow(startID, path)
	n.claudeV.set("2.1.320")
	writeFile(t, filepath.Join(n.hooksPlugin("claude"), "hooks", "hooks.json"), `{"hooks":{}}`)
	seedLiveAgent(n, startID, host.Agent{Agent: "claude", AgentStatus: proto.StatusDone, PaneID: "w1:p1", Cwd: cwd})
	const url = "https://own.example.com"
	shellLaunchersOf(t, proto.Launcher{Name: name, BaseURL: url})
	knownProbes(t, name)
	testSeedBySession(n, map[string]claude.ProcEnv{startID: {BaseURL: url, ConfigDir: profile}})
	testConfigDirs(n, nil)
	f.reply("workspace.list", map[string]any{"workspaces": []any{}})
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w7"},
		"tab": map[string]any{"tab_id": "w7:t1"}, "root_pane": map[string]any{"pane_id": "w7:p1"}})
	startHerdr(f, "w7:p1", proto.StatusIdle)
	f.setScreens("w7:p1", screen, screen)
	return n, f, profile, cwd
}

// A branch of a session started by hand in one of Persona's terminals (#22976) resumes where the original ran: on the
// launcher the node infers for it (the one its row shows), in its transcript's profile, with its permission mode. It
// used to get no launcher, and its first message resumed it on plain claude in the default profile: another account,
// "No conversation found", or Claude Code refusing a root account's bypass without the launcher's IS_SANDBOX.
func TestBranchOfAnOutsideSessionResumesOnItsLauncher(t *testing.T) {
	fakeClaudeHome(t, fakeCLI)
	writeFile(t, filepath.Join(os.Getenv("HOME"), ".zshrc"), "function own { command claude \"$@\"; }\n")
	n, f, profile, cwd := handTypedSession(t, "own", screenFixture(t, "claude-2.1.312-empty-162.txt"))
	if row := n.inferLauncher(startID); row != "own" {
		t.Fatalf("the original's row shows launcher %q, want own", row)
	}
	newID, err := n.fork(context.Background(), startID, "a1#0")
	if err != nil {
		t.Fatal(err)
	}
	st, _ := recordtest.Get(n.state, newID)
	if st.Launcher != "own" || st.ConfigDir != profile || st.Cwd != cwd {
		t.Fatalf("the branch keeps launcher %q, profile %q, directory %q; want own, %s, %s", st.Launcher, st.ConfigDir, st.Cwd, profile, cwd)
	}
	if _, err := request(t, n, "session.send", map[string]any{"session_id": newID, "text": "go on"}); err != nil {
		t.Fatal(err)
	}
	line := startTypedInto(t, f, "w7:p1")
	for _, want := range []string{"CLAUDE_CONFIG_DIR=" + shellQuote(profile) + " own ", "--resume " + newID} {
		if !strings.Contains(line, want) {
			t.Errorf("the branch's first message resumed it without %q: %s", want, line)
		}
	}
	if n.freshFork(newID) {
		t.Error("the branch is still fresh after it ran")
	}
}

// Claude Code's own default profile is not named for a branch: CLAUDE_CONFIG_DIR=~/.claude is a second .claude.json
// inside ~/.claude (and, on a Mac, another keychain login), so the branch would start signed out or at the first-run
// screens. A profile the original's start named stays named.
func TestBranchProfileLeavesTheDefaultUnnamed(t *testing.T) {
	n, home := testNode(t)
	def := filepath.Join(home, ".claude")
	other := filepath.Join(home, ".config", "claude-code", "profiles", "work")
	for _, c := range []struct {
		profile, recorded, want string
	}{
		{def, "", ""},
		{def, def, def},
		{other, "", other},
	} {
		if got := n.branchProfile(c.profile, c.recorded); got != c.want {
			t.Errorf("branchProfile(%q, %q) = %q, want %q", c.profile, c.recorded, got, c.want)
		}
	}
}

// A branch whose first message cannot start it says why in its chat (#22976): the message is refused
// fork_resume_failed with Claude Code's own words as the detail (the shell's echo of Persona's start command left
// out), and nothing is typed. It used to come back as a bare failure the apps showed as "the computer could not do it".
func TestBranchThatCannotResumeSaysWhy(t *testing.T) {
	const branch = "0e000000-0000-4000-8000-0000000000bb"
	screen := "➜  project . /home/me/.persona/agent-start-1.sh && true " + branch[:24] + "\n" + branch[24:] + "\n" +
		"No conversation found with session ID: " + branch + "\n➜  project "
	n, f, _, cwd := handTypedSession(t, "own", screen)
	recordtest.Put(n.state, branch, recordtest.Row{Launcher: "own", Cwd: cwd})
	n.freshForks = map[string]bool{branch: true}
	_, err := request(t, n, "session.send", map[string]any{"session_id": branch, "text": "go on"})
	code, data := refusalOf(t, err)
	if code != proto.CodeForkResumeFailed || data["delivered"] != deliveredNone {
		t.Fatalf("a branch that could not start: %v (data %v)", err, data)
	}
	detail, _ := data["detail"].(string)
	if !strings.Contains(detail, "No conversation found with session ID: "+branch) || strings.Contains(detail, startScriptPrefix) {
		t.Errorf("detail %q: want Claude Code's words without the start command's echo", detail)
	}
	if !strings.Contains(err.Error(), detail) {
		t.Errorf("the refusal's words leave the reason out: %v", err)
	}
	for _, c := range callsOf(f, "agent.prompt") {
		if strings.Contains(str(c.Params["text"]), "go on") {
			t.Fatalf("the message was typed: %v", c.Params)
		}
	}
	if !n.freshFork(branch) {
		t.Error("a branch that never ran is no longer fresh: its next message would be refused as a stopped agent")
	}
}

// What a failed start said, without the shell's echo of the start command (the start file, the session id it is
// anchored by, wrapped across lines) and repeated lines.
func TestStartFailureReason(t *testing.T) {
	const id = "4ef75eb5-0000-4000-8000-2d1e00a95ab3"
	text := "Claude Code exited during startup\n(base) root@box:/work# . /root/.persona/agent-start-657990120.sh && true 4ef75eb5-0000-4000-8000\n" +
		"-2d1e00a95ab3 --dangerously-skip-permissions cannot be used with root/sudo privileges for security reasons\n" +
		"-2d1e00a95ab3\n(base) root@box:/work#\n(base) root@box:/work#"
	want := "Claude Code exited during startup\n-2d1e00a95ab3 --dangerously-skip-permissions cannot be used with root/sudo privileges for security reasons\n(base) root@box:/work#"
	if got := startFailureReason(text, id); got != want {
		t.Errorf("startFailureReason =\n%s\nwant\n%s", got, want)
	}
	if got := []rune(startFailureReason(strings.Repeat("x", 2*forkResumeReasonMax), id)); len(got) != forkResumeReasonMax+1 {
		t.Errorf("a long reason keeps %d runes, want %d", len(got), forkResumeReasonMax+1)
	}
}
