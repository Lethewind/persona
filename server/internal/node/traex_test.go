package node

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Exercise one host snapshot directly in the read-only adapter tests. The
// fresh-start evidence layer that used to accompany this entry point has been
// retired; owner/foreground identification is all the snapshot now performs.
func (n *Node) traexAgents(ctx context.Context, panes, agents []host.Agent) []host.Agent {
	return n.traexSnapshotAgents(ctx, panes, agents)
}

func TestTraexOwners(t *testing.T) {
	home := t.TempDir()
	n := &Node{home: home}
	dir := filepath.Join(n.traexHome(), "thread-writer-locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(thread string, pid int) {
		b := []byte(`{"pid":` + strconv.Itoa(pid) + `,"process_name":"TRAE CLI"}`)
		if err := os.WriteFile(filepath.Join(dir, thread+".owner.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("0f000000-0000-4000-8000-0000000000a1", os.Getpid())
	write("0f000000-0000-4000-8000-0000000000a2", 1<<30) // no such process
	got := n.traexOwners()
	if len(got) != 1 || got[os.Getpid()] != "0f000000-0000-4000-8000-0000000000a1" {
		t.Fatalf("owners = %v", got)
	}
}

func TestTraexScreenStatus(t *testing.T) {
	rule := strings.Repeat("─", 76)
	markdownReply := "◆ Audit summary:\n\n" +
		"1. Validate configuration defaults\n" +
		"   > Loaded default retry settings from config.yaml.\n" +
		"   >\n" +
		"1. Check backward compatibility\n" +
		"   > 1. Legacy v1 route stays disabled by default\n" +
		"   > 2. Existing v2 clients continue without changes\n\n" +
		"2. Run test suite\n" +
		"   > All 42 unit tests passed.\n\n" +
		"3. Rollout plan\n" +
		"   > Keep staged canary enabled before full rollout.\n"

	negatives := map[string]string{
		"numbered list above short rule": "◆ Build and vet passed.\n\n1. First step\n2. Second step\n─────\n❯ Run /review on my current changes\n",
		"markdown numbered sections and blockquotes with plain Worked for": markdownReply + "\n" +
			"  Worked for 18s • 3:37 PM\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"markdown numbered sections and blockquotes with Worked for rule": markdownReply + "\n" +
			"── Worked for 18s " + strings.Repeat("─", 58) + "\n\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"user numbered prompt in scrollback above idle composer": "❯ 1. Summarize recent commits and list risks\n\n" +
			markdownReply + "\n  Worked for 12s • 3:37 PM\n" + rule + "\n" +
			"❯ Summarize recent commits\n" +
			"  model · ~/demo · Context 12% left\n",
		"numbered draft inside idle composer": markdownReply + "\n" + rule + "\n" +
			"❯ 1. Draft follow-up item\n" +
			"  model · ~/demo · Context 12% left\n",
		"mid-stream markdown blockquote numbered items": markdownReply,
	}
	for name, screen := range negatives {
		t.Run("negative/"+name, func(t *testing.T) {
			if got := traexScreenStatus(screen); got != proto.StatusDone {
				t.Fatalf("traexScreenStatus(%s) = %q, want %q", name, got, proto.StatusDone)
			}
		})
	}

	positives := map[string]string{
		"codex-style command approval": "Would you like to run the following command?\n\n  $ go test ./...\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n",
		"traex command approval under markdown reply": markdownReply + "\n" +
			"  Would you like to run the following command?\n\n  $ go test ./...\n\n" +
			"❯ 1. Yes, proceed (y)\n  2. No, and tell TRAE CLI what to do differently (esc)\n\n" +
			"  Press enter to confirm or esc to cancel\n",
		"folder access prompt": "  Folder access\n  /path/to/workspace\n\n" +
			"  Do you trust the contents of this directory? Working with untrusted contents comes with higher risk of prompt\n" +
			"  injection. Trusting the directory allows project-local config, hooks, and exec policies to load.\n\n" +
			"❯ 1. Yes, continue\n  2. No, quit\n\n  enter continue  |  esc quit\n",
		"folder access cursor on second option": "  Folder access\n  /path/to/workspace\n\n" +
			"  Do you trust the contents of this directory?\n\n" +
			"  1. Yes, continue\n❯ 2. No, quit\n\n  enter continue  |  esc quit\n",
		"multi-select menu": "  Select checks to run\n\n❯ [ ] 1. Unit tests\n  [x] 2. Lint checks\n\n  Enter to select · Esc to cancel\n",
		"question overlay with esc hint": "  Question 1/2 (2 unanswered)\n  Which target environment should we use?\n\n" +
			"  › 1. Staging   isolated validation\n    2. Prod      live rollout\n\n" +
			"  tab to add notes | enter to submit answer | esc to interrupt\n",
		"enter to continue notice": rule + "\n  Configuration notice\n\n  Enter to continue · Esc to cancel\n",
		"arrow-key trust dialog":   "  Accessing workspace:\n  /path/to/workspace\n\n  > Yes, I trust this folder\n    No, exit\n\n  ↑/↓ Navigate · enter Confirm\n",
	}
	for name, screen := range positives {
		t.Run("positive/"+name, func(t *testing.T) {
			if got := traexScreenStatus(screen); got != proto.StatusBlocked {
				t.Fatalf("traexScreenStatus(%s) = %q, want %q:\n%s", name, got, proto.StatusBlocked, screen)
			}
		})
	}
}

// End-to-end node check: a resting TRAE CLI pane in classic herdr (where PaneReportResume claims the pane with
// synthetic agent_status=idle and Source=resumeSource) whose visible output combines Markdown numbered lists and `> `
// blockquotes above the `❯` composer stays Done rather than Blocked, and accepts outgoing sends without dialog_open.
func TestTraexIdleMarkdownReplyDoesNotReportBlockedInHerdr(t *testing.T) {
	n, f, home := herdrNode(t)
	writeTraexOwner(t, home, threadMain, os.Getpid())
	seedTraexPane(os.Getpid(), "w1:p2")
	ageTraexStatus()

	rule := strings.Repeat("─", 76)
	idleScreen := "◆ Summary of findings:\n\n" +
		"1. Configuration check\n" +
		"   > Loaded default retry settings from config.yaml.\n" +
		"   >\n" +
		"1. Compatibility notes\n" +
		"   > 1. Legacy v1 endpoint remains disabled by default\n" +
		"   > 2. Existing v2 tokens validate without changes\n\n" +
		"2. Verification results\n" +
		"   > All unit tests passed.\n\n" +
		"3. Cleanup plan\n" +
		"   > Remove temporary flag after validation.\n\n" +
		"  Worked for 18s • 3:37 PM\n" + rule + "\n" +
		"❯ \x1b[2mSummarize recent commits\x1b[0m\n" +
		"  model · ~/demo · Context 12% left\n"

	claimed := map[string]any{
		"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "cwd": "/work/app",
		"agent": traexAgent, "agent_status": proto.StatusIdle, "terminal_title": "Summary | /work/app",
		"agent_session": map[string]any{"source": resumeSource, "agent": traexAgent, "kind": "id", "value": threadMain},
	}
	f.reply("session.snapshot", snapshot(nil, nil, []any{claimed}, []any{claimed}))
	f.setScreen("w1:p2", idleScreen)

	rows := byID(listSessions(t, n))
	if got := rows[threadMain]; got.Status != proto.StatusDone || got.AttentionReason != "" {
		t.Fatalf("idle TRAE CLI session with Markdown list/blockquote = %+v, want status %q and empty attention", got, proto.StatusDone)
	}
	if err := n.checkPaneFor(context.Background(), "w1:p2", traexAgent, sendOpts{}); err != nil {
		t.Fatalf("checkPaneFor refused idle TRAE CLI composer: %v", err)
	}

	const draft = "1. Draft follow-up item"
	ageTraexStatus()
	f.setScreen("w1:p2", rule+"\n❯ "+draft+"\n  model · ~/demo · Context 12% left\n")
	if got := byID(listSessions(t, n))[threadMain]; got.Status != proto.StatusDone || got.AttentionReason != "" {
		t.Fatalf("numbered draft session = %+v, want Done with no attention", got)
	}
	code, data := refusalOf(t, n.checkPaneFor(context.Background(), "w1:p2", traexAgent, sendOpts{}))
	if code != "input_draft" || data["draft"] != draft || data["delivered"] != "none" {
		t.Fatalf("numbered draft send refusal = %q %+v", code, data)
	}

	// When a real Folder access dialog replaces the composer, the same pane reports Blocked.
	ageTraexStatus()
	f.setScreen("w1:p2", "  Folder access\n  /work/app\n\n  Do you trust the contents of this directory?\n\n❯ 1. Yes, continue\n  2. No, quit\n\n  enter continue  |  esc quit\n")
	rows = byID(listSessions(t, n))
	if got := rows[threadMain]; got.Status != proto.StatusBlocked {
		t.Fatalf("TRAE CLI session on Folder access dialog = %+v, want status %q", got, proto.StatusBlocked)
	}
	if code, _ := refusalOf(t, n.checkPaneFor(context.Background(), "w1:p2", traexAgent, sendOpts{})); code != "dialog_open" {
		t.Fatalf("Folder access send refusal = %q, want dialog_open", code)
	}

	ageTraexStatus()
	f.setScreen("w1:p2", "  Choose a profile\n\n> 1. Default\n  2. Custom\n\nesc quit\n")
	if got := byID(listSessions(t, n))[threadMain]; got.Status != proto.StatusBlocked {
		t.Fatalf("ASCII picker session = %+v, want Blocked", got)
	}
	if code, _ := refusalOf(t, n.checkPaneFor(context.Background(), "w1:p2", traexAgent, sendOpts{})); code != "dialog_open" {
		t.Fatalf("ASCII picker send refusal = %q, want dialog_open", code)
	}
}

func TestPaneOfPIDEnv(t *testing.T) {
	env := []byte("PATH=/bin\x00HERDR_ENV=1\x00HERDR_PANE_ID=w79:p2\x00HERDR_TAB_ID=w79:t2\x00")
	if m := herdrPaneEnvRe.FindSubmatch(env); m == nil || string(m[1]) != "w79:p2" {
		t.Fatalf("linux environ: %q", m)
	}
	ps := []byte("traex HOME=/Users/x HERDR_PANE_ID=w2:p1 TERM=xterm\n")
	if m := herdrPaneEnvRe.FindSubmatch(ps); m == nil || string(m[1]) != "w2:p1" {
		t.Fatalf("ps -E: %q", m)
	}
}

// writeMetaRollout writes a rollout whose first line is a session_meta shaped like a compatible CLI / Codex ones (all values made up).
func writeMetaRollout(t *testing.T, home, id, payload string, mtime time.Time) {
	t.Helper()
	day := filepath.Join(home, "sessions", mtime.Format("2006"), mtime.Format("01"), mtime.Format("02"))
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(day, "rollout-"+mtime.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	line := `{"timestamp":"` + mtime.UTC().Format(time.RFC3339) + `","type":"session_meta","payload":` + payload + "}\n"
	if err := os.WriteFile(p, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func writeOwner(t *testing.T, n *Node, thread string, mtime time.Time) {
	t.Helper()
	dir := filepath.Join(n.traexHome(), "thread-writer-locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, thread+".owner.json")
	if err := os.WriteFile(p, []byte(`{"pid":`+strconv.Itoa(os.Getpid())+`,"process_name":"TRAE CLI"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

const (
	threadMain     = "01a00000-0000-7000-8000-00000000000a"
	threadGuardian = "01a00000-0000-7000-8000-00000000000b"
	threadOld      = "01a00000-0000-7000-8000-00000000000c"
	threadNew      = "01a00000-0000-7000-8000-00000000000d"
)

// The guardian that reviews the compatible CLI's tool calls writes a thread of its own from the same process, with a newer owner
// file than the conversation's; the pane runs the conversation (2026-11-01: the app showed the review).
func TestTraexOwnersPickTheConversation(t *testing.T) {
	now := time.Now()
	setup := func(t *testing.T, owners ...string) *Node {
		n := &Node{home: t.TempDir()}
		writeMetaRollout(t, n.traexHome(), threadMain, `{"id":"`+threadMain+`","session_id":"`+threadMain+`","cwd":"/work/app","source":"cli","thread_source":"user"}`, now.Add(-time.Hour))
		writeMetaRollout(t, n.traexHome(), threadGuardian, `{"id":"`+threadGuardian+`","session_id":"`+threadMain+`","forked_from_id":"`+threadMain+`","cwd":"/work/app","source":{"subagent":{"other":"guardian"}},"thread_source":"subagent"}`, now)
		for i, o := range owners {
			writeOwner(t, n, o, now.Add(time.Duration(i-len(owners))*time.Minute))
		}
		return n
	}
	if got := setup(t, threadMain, threadGuardian).traexOwners()[os.Getpid()]; got != threadMain {
		t.Fatalf("conversation and guardian: got %s", got)
	}
	if got := setup(t, threadGuardian).traexOwners()[os.Getpid()]; got != threadMain {
		t.Fatalf("only the guardian's owner file: got %s, want its conversation", got)
	}

	// a compatible CLI versions whose session_meta says nothing about subagents: the newest thread, as before.
	n := &Node{home: t.TempDir()}
	writeMetaRollout(t, n.traexHome(), threadOld, `{"id":"`+threadOld+`","cwd":"/work/app","source":"exec"}`, now.Add(-time.Hour))
	writeMetaRollout(t, n.traexHome(), threadNew, `{"id":"`+threadNew+`","cwd":"/work/app","source":"exec"}`, now)
	writeOwner(t, n, threadOld, now.Add(-time.Hour))
	writeOwner(t, n, threadNew, now)
	if got := n.traexOwners()[os.Getpid()]; got != threadNew {
		t.Fatalf("legacy threads: got %s", got)
	}
}

// Codex writes its thread_spawn subagents' rollouts next to the conversation, in the same directory and newer.
func TestCodexSessionSkipsSubagents(t *testing.T) {
	now := time.Now()
	n := &Node{home: t.TempDir()}
	writeMetaRollout(t, n.codexHome(), threadMain, `{"id":"`+threadMain+`","session_id":"`+threadMain+`","cwd":"/work/app","source":"cli","thread_source":"user"}`, now.Add(-time.Hour))
	writeMetaRollout(t, n.codexHome(), threadNew, `{"id":"`+threadNew+`","session_id":"`+threadMain+`","parent_thread_id":"`+threadMain+`","cwd":"/work/app","source":{"subagent":{"thread_spawn":{"parent_thread_id":"`+threadMain+`","depth":1}}},"thread_source":"subagent"}`, now)
	if got := n.codexSession(host.Agent{Cwd: "/work/app"}, map[string]host.Agent{}); got != threadMain {
		t.Fatalf("codexSession = %s, want the conversation", got)
	}
	if got := mainThread(n.codexHome(), threadNew); got != threadMain {
		t.Fatalf("a subagent maps to %s", got)
	}
	if got := mainThread(n.codexHome(), threadMain); got != threadMain {
		t.Fatalf("the conversation maps to %s", got)
	}

	// A rollout older than the scan window is still read on demand.
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.Local)
	writeMetaRollout(t, n.codexHome(), threadOld, `{"id":"`+threadOld+`","session_id":"`+threadMain+`","cwd":"/work/app","source":{"subagent":{"other":"guardian"}}}`, old)
	if got := mainThread(n.codexHome(), threadOld); got != threadMain {
		t.Fatalf("an old subagent maps to %s", got)
	}
}
