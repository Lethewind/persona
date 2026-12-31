//go:build !node_shard || node_claude

package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func claudeTakeoverFixture(t *testing.T) (*Node, *fakeHerdr, string, string, string) {
	t.Helper()
	n, f, home := herdrNode(t)
	profile := mkdir(t, filepath.Join(home, "claude profile"))
	t.Setenv("CLAUDE_CONFIG_DIR", profile)
	cwd := mkdir(t, filepath.Join(home, "project"))
	project := mkdir(t, filepath.Join(profile, "projects", sessionassistant.ClaudeProjectName(cwd)))
	path := filepath.Join(project, startID+".jsonl")
	writeFile(t, path, strings.ReplaceAll(strings.Replace(forkLines, `"uuid":"u1"`, `"uuid":"u1","cwd":`+strconv.Quote(cwd), 1), `"S"`, strconv.Quote(startID)))
	n.localTranscripts.Paths().SetNow(startID, path)
	n.claudeV.set("2.1.320")
	writeFile(t, filepath.Join(n.hooksPlugin("claude"), "hooks", "hooks.json"), `{"hooks":{}}`)
	setManagedEntries(n, map[string]proto.ManagedLauncher{"work-claude": {Name: "work-claude"}})
	recordtest.Put(n.state, startID, recordtest.Row{Launcher: "work-claude", Model: "claude-sonnet-4-6", AppMode: "acceptEdits", Cwd: cwd})
	f.reply("workspace.list", map[string]any{"workspaces": []any{}})
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w7"},
		"tab": map[string]any{"tab_id": "w7:t1"}, "root_pane": map[string]any{"pane_id": "w7:p1"}})
	startHerdr(f, "w7:p1", proto.StatusDone)
	f.setScreen("w7:p1", screenFixture(t, "claude-2.1.312-empty-162.txt"))
	return n, f, profile, cwd, path
}

func TestClaudeTakeoverConfirmsAndKeepsLaunchSettings(t *testing.T) {
	auth := claudeStartAuthOf
	t.Cleanup(func() { claudeStartAuthOf = auth })
	claudeStartAuthOf = func(n *Node, ctx context.Context, launcher string, o claudeAuthOpts) (proto.ClaudeAuthStatus, error) {
		n.claudeV.set("2.0.9") // a read that ends once the original is stopped: the start keeps the check's answer
		return auth(n, ctx, launcher, o)
	}
	for _, when := range []string{"stopped", "running", "exited during confirmation"} {
		t.Run(when, func(t *testing.T) {
			n, f, profile, cwd, path := claudeTakeoverFixture(t)
			var writer *exec.Cmd
			var exited <-chan error
			if when != "stopped" {
				writer, exited = startClaudeTakeoverWriter(t, profile, startID, cwd, "cli", "interactive", "busy")
			}
			before, _ := os.ReadFile(path)
			plan, err := n.prepareClaudeTakeover(context.Background(), startID)
			if err != nil || !plan.CanResume || plan.Running != (writer != nil) || plan.Token == "" {
				t.Fatalf("prepare = %+v, %v", plan, err)
			}
			if _, err := n.commitClaudeTakeover(context.Background(), startID, plan.Token, false); refusalCode(err) != "claude_takeover_confirmation_required" {
				t.Fatalf("commit without confirmation: %v", err)
			}
			if len(f.trace("pane.send_input")) != 0 {
				t.Fatal("prepare or unconfirmed commit started a terminal")
			}
			if writer != nil && !sameProcess(writer.Process.Pid, "") {
				t.Fatal("the unconfirmed request stopped the original process")
			}
			if when == "exited during confirmation" {
				if err := writer.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				if err := <-exited; err != nil {
					t.Fatal(err)
				}
			}
			s, err := n.commitClaudeTakeover(context.Background(), startID, plan.Token, true)
			if err != nil || s.SessionID != startID || s.PaneID != "w7:p1" {
				t.Fatalf("commit = %+v, %v", s, err)
			}
			if when == "running" {
				if err := <-exited; err != nil {
					t.Fatalf("original did not exit gracefully: %v", err)
				}
			}
			launch := strings.Join(f.trace("pane.send_input"), "\n")
			for _, want := range []string{"CLAUDE_CONFIG_DIR=" + shellQuote(profile), " launch work-claude", "--resume " + startID,
				"--plugin-dir " + shellQuote(n.hooksPlugin("claude")), "--model " + shellQuote("claude-sonnet-4-6"), "--permission-mode acceptEdits"} {
				if !strings.Contains(launch, want) {
					t.Errorf("managed command is missing %q: %s", want, launch)
				}
			}
			if st, _ := recordtest.Get(n.state, startID); st.ConfigDir != profile || st.Launcher != "work-claude" || st.AppMode != "acceptEdits" || st.Cwd != cwd {
				t.Errorf("takeover record = %+v", st)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Fatal("takeover altered the original transcript before Claude resumed")
			}
			if _, err := n.commitClaudeTakeover(context.Background(), startID, plan.Token, true); refusalCode(err) != "claude_takeover_expired" {
				t.Fatalf("confirmation could be replayed: %v", err)
			}
		})
	}
}

func TestClaudeTakeoverDoesNotStopAnUnconfirmedWriter(t *testing.T) {
	n, f, profile, cwd, _ := claudeTakeoverFixture(t)
	p, err := n.prepareClaudeTakeover(context.Background(), startID)
	if err != nil || p.Running || !p.CanResume {
		t.Fatalf("prepare = %+v, %v", p, err)
	}
	w, _ := startClaudeTakeoverWriter(t, profile, startID, cwd, "cli", "interactive", "idle")
	if _, err := n.commitClaudeTakeover(context.Background(), startID, p.Token, true); refusalCode(err) != "claude_takeover_changed" {
		t.Fatalf("commit against a newly started writer: %v", err)
	}
	if !sameProcess(w.Process.Pid, "") || len(f.trace("pane.send_input")) != 0 {
		t.Fatal("commit acted on a writer the user did not see")
	}
	noPaneEnv(t)
	if row := byID(listSessions(t, n))[startID]; row.Capabilities == nil || row.Capabilities.Close == nil || !*row.Capabilities.Close {
		t.Fatalf("verified outside claude_cli close cap = %+v", row.Capabilities)
	}
	if res, err := request(t, n, "session.close", map[string]any{"session_id": startID}); err != nil || res["ok"] != true || sameProcess(w.Process.Pid, "") {
		t.Fatalf("session.close on outside claude_cli = %v, %v", res, err)
	}
}

// The original goes on when it is alive without its registry entry, or when the Claude installed now cannot load the hooks.
func TestClaudeTakeoverKeepsAWriterItCannotReplace(t *testing.T) {
	for _, when := range []string{"unregistered", "downgraded"} {
		t.Run(when, func(t *testing.T) {
			n, f, profile, cwd, _ := claudeTakeoverFixture(t)
			w, _ := startClaudeTakeoverWriter(t, profile, startID, cwd, "cli", "interactive", "idle")
			p, err := n.prepareClaudeTakeover(context.Background(), startID)
			if err != nil || !p.Running || !p.CanResume {
				t.Fatalf("prepare = %+v, %v", p, err)
			}
			if when == "downgraded" { // the version known was read long ago, in synctest's year 2000: the check waits for a current one
				synctest.Test(t, func(*testing.T) { n.claudeV.set("2.1.320") })
				withClaudeVersion(t, "2.0.9")
			} else if err := os.Remove(filepath.Join(profile, "sessions", strconv.Itoa(w.Process.Pid)+".json")); err != nil {
				t.Fatal(err)
			}
			if _, err := n.commitClaudeTakeover(context.Background(), startID, p.Token, true); refusalCode(err) != "claude_takeover_fork_only" {
				t.Fatalf("commit while the writer is still alive: %v", err)
			}
			if !sameProcess(w.Process.Pid, "") || len(f.trace("pane.send_input")) != 0 {
				t.Fatal("commit stopped the writer or started a second one")
			}
		})
	}
}

func TestClaudeDesktopForkStartsInAManagedTerminal(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, profile, cwd, path := claudeTakeoverFixture(t)
	if before, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	} else {
		writeFile(t, path, strings.Replace(string(before), `"uuid":"u1"`, `"uuid":"u1","entrypoint":"claude-desktop"`, 1))
	}
	recordtest.Put(n.state, startID, recordtest.Row{Launcher: claudeDesktopLauncher, Cwd: cwd})
	newID, err := n.fork(context.Background(), startID, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range n.appendOffline(nil, map[string]bool{}) {
		if s.SessionID == newID {
			found = true
			if s.SourceKind != "" || s.AgentSurface != "" {
				t.Fatalf("the new branch still belongs to Desktop: %+v", s)
			}
		}
	}
	if !found {
		t.Fatal("the Desktop fork was not listed")
	}
	if _, err := request(t, n, "session.start", map[string]any{"resume_session_id": newID}); err != nil {
		t.Fatal(err)
	}
	line := strings.Join(f.trace("pane.send_input"), "\n")
	for _, want := range []string{"CLAUDE_CONFIG_DIR=" + shellQuote(profile), "claude --resume " + newID, "--plugin-dir " + shellQuote(n.hooksPlugin("claude"))} {
		if !strings.Contains(line, want) {
			t.Errorf("fork launch is missing %q: %s", want, line)
		}
	}
}

func TestClaudeTakeoverOffersForkForDesktopAndBackground(t *testing.T) {
	for _, c := range []struct {
		entrypoint, kind, source string
		reason                   proto.ClaudeTakeoverReason
	}{
		{"claude-desktop", "interactive", proto.SourceClaudeDesktop, proto.ClaudeTakeoverDesktop},
		{"cli", "bg", proto.SourceClaudeBg, proto.ClaudeTakeoverWriterBusy},
		{"cli", "interactive", proto.SourceClaudeTerminal, proto.ClaudeTakeoverWriterBusy},
	} {
		t.Run(c.source, func(t *testing.T) {
			n, _, profile, cwd, path := claudeTakeoverFixture(t)
			w, _ := startClaudeTakeoverWriter(t, profile, startID, cwd, c.entrypoint, c.kind, "busy")
			if c.source == proto.SourceClaudeTerminal {
				// The live registry names the session, but there is no trustworthy start identity to signal.
				writeClaudeTakeoverRegistry(t, profile, w.Process.Pid, startID, cwd, c.entrypoint, c.kind, "busy", false)
			}
			noPaneEnv(t)
			if row := byID(listSessions(t, n))[startID]; row.Capabilities != nil && row.Capabilities.Close != nil && *row.Capabilities.Close {
				t.Fatalf("%s unexpectedly advertised close: %+v", c.source, row.Capabilities)
			}
			if _, err := request(t, n, "session.close", map[string]any{"session_id": startID}); refusalCode(err) != "close_not_in_terminal" {
				t.Fatalf("session.close on %s = %v, want close_not_in_terminal", c.source, err)
			}
			plan, err := n.prepareClaudeTakeover(context.Background(), startID)
			if err != nil || plan.CanResume || !plan.Running || plan.Token != "" || plan.Reason != c.reason {
				t.Fatalf("prepare = %+v, %v", plan, err)
			}
			row := proto.Session{SessionID: startID, Agent: "claude", SourceKind: c.source}
			if !n.forkableIn(row, nil) {
				t.Fatal("external row omitted Fork despite its transcript")
			}
			// The original remains open. The incomplete third turn is excluded, including its tool call.
			tail := `{"type":"user","uuid":"u3","message":{"content":"unfinished"}}` + "\n" +
				`{"type":"assistant","uuid":"a5","message":{"content":[{"type":"tool_use","id":"t2","name":"Bash"}]}}` + "\n" + `{"type":`
			before, _ := os.ReadFile(path)
			writeFile(t, path, string(before)+tail)
			newID, err := n.fork(context.Background(), startID, "")
			if err != nil {
				t.Fatal(err)
			}
			want := []string{"u1", "a1", "a2", "r1", "a3", "u2", "a4", "custom-title"}
			if got := readUUIDs(t, filepath.Join(filepath.Dir(path), newID+".jsonl"), newID); !slices.Equal(got, want) {
				t.Errorf("forked entries = %v, want %v", got, want)
			}
			if st, _ := recordtest.Get(n.state, newID); st.ConfigDir != profile || st.Cwd != cwd || st.AppMode != "acceptEdits" {
				t.Errorf("fork launch record = %+v", st)
			}
			if got, _ := os.ReadFile(path); string(got) != string(before)+tail || !sameProcess(w.Process.Pid, "") {
				t.Fatal("fork touched the source transcript or writer")
			}
		})
	}
}

func startClaudeTakeoverWriter(t *testing.T, profile, id, cwd, entrypoint, kind, status string) (*exec.Cmd, <-chan error) {
	t.Helper()
	if !claude.TakeoverStopSupported {
		t.Skip("test needs a POSIX Claude process")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, ready := filepath.Join(t.TempDir(), "claude"), filepath.Join(t.TempDir(), "ready")
	if err := os.Symlink(exe, bin); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "-test.run=^TestClaudeTakeoverWriterHelper$")
	if cmd.Env = append(os.Environ(), "PERSONA_TEST_CLAUDE_TAKEOVER_WRITER="+ready); cmd.Start() != nil {
		t.Fatal("start failed")
	}
	exited, done := make(chan error, 1), make(chan struct{})
	go func() { exited <- cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	waitFor(t, "test Claude signal handler", func() bool { return fileExists(ready) })
	writeClaudeTakeoverRegistry(t, profile, cmd.Process.Pid, id, cwd, entrypoint, kind, status, true)
	return cmd, exited
}

func TestClaudeTakeoverWriterHelper(t *testing.T) {
	if ready := os.Getenv("PERSONA_TEST_CLAUDE_TAKEOVER_WRITER"); ready != "" {
		term := make(chan os.Signal, 1)
		signal.Notify(term, syscall.SIGTERM)
		defer signal.Stop(term)
		writeFile(t, ready, "ready")
		<-term
	}
}

func writeClaudeTakeoverRegistry(t *testing.T, profile string, pid int, id, cwd, entrypoint, kind, status string, identity bool) {
	t.Helper()
	c := claudeProc{SessionID: id, Cwd: cwd, Entrypoint: entrypoint, Kind: kind, Status: status}
	if identity {
		c.ProcStart, _ = strings.CutPrefix(procStartMark(pid), "linux:")
		c.StartedAt = time.Now().UnixMilli()
	}
	b, _ := json.Marshal(c)
	writeFile(t, filepath.Join(profile, "sessions", strconv.Itoa(pid)+".json"), string(b))
}
