//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// claudeRewindTestNode sets up an offline Claude assistant whose transcript lives under the node's assistant project folder and whose record.View.Cwd is the real assistant directory (so isAssistantSession recognizes it without a live process or restart); fakeClaudeHomeBash runs under zsh when installed and the production bash fallback on CI.
func claudeRewindTestNode(t *testing.T, lines *roundLines, failRound bool) (n *Node, argv, input string) {
	t.Helper()
	dir := t.TempDir()
	argv, input = filepath.Join(dir, "argv"), filepath.Join(dir, "input")
	refuse := ""
	if failRound {
		refuse = "case \" $* \" in *' --resume-session-at '*) echo '" + roundRefusal + "'; " +
			"echo 'No message found with message.uuid of: x' >&2; exit 1;; esac\n"
	}
	fakeClaudeHomeBash(t, "printf '%s\\n' \"$@\" >> "+argv+"\necho ---- >> "+argv+"\n"+refuse+
		"first=1\nwhile IFS= read -r line; do\n  printf '%s\\n' \"$line\" >> "+input+"\n"+
		"  if [ $first = 1 ]; then echo '{\"type\":\"system\",\"subtype\":\"init\"}'; first=0; fi\ndone\nsleep 30\n")
	n = kindTestNode(t)
	withFakeHub(t, n)
	asstDir := identity.AssistantDir(n.home)
	if err := os.MkdirAll(asstDir, 0o700); err != nil {
		t.Fatal(err)
	}
	lines.write(t, filepath.Join(n.home, ".claude", "projects", n.assistantProject(), roundConversation+".jsonl"))
	recordtest.Put(n.state, roundConversation, recordtest.Row{Launcher: "claude", Cwd: asstDir, OriginKnown: true})
	t.Cleanup(n.stopAllAssistants)
	return n, argv, input
}

func rewindAssistantTranscript(version string) *roundLines {
	l := &roundLines{version: version}
	l.user("u1", "", "first question").
		reply("a1", "u1", "end_turn").
		turnEnd("t1", "a1").
		user("u2", "t1", "second question").
		reply("a2", "u2", "end_turn").
		turnEnd("t2", "a2").
		user("u3", "t2", "third question").
		reply("a3", "u3", "end_turn").
		turnEnd("t3", "a3")
	return l
}

// cancelsEverything is the input of a Claude Code that answers every cancel with yes, and never exits.
type cancelsEverything struct{ p *nodeassistant.Process }

func (c *cancelsEverything) Close() error { return nil }
func (c *cancelsEverything) Write(b []byte) (int, error) {
	var r agentexec.ControlResponse
	if json.Unmarshal(b, &r) == nil && r.RequestID != "" {
		go c.p.ControlResponse(agentexec.ControlResponse{RequestID: agentexec.ControlRequestID(r.RequestID), Subtype: "success", Response: agentexec.ControlPayload(json.RawMessage(`{"cancelled":true}`))})
	}
	return len(b), nil
}

// A process that does not exit in time could still write and answer: nothing is rewound, it stays the conversation's process, and
// the messages already taken back from it are kept.
func TestRewindRefusesWhenTheTurnDoesNotStop(t *testing.T) {
	grace, kill := keeperStopGrace, keeperKillWait
	keeperStopGrace, keeperKillWait = 20*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { keeperStopGrace, keeperKillWait = grace, kill })
	n, _, input := claudeRewindTestNode(t, rewindAssistantTranscript("2.1.353"), false)
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = osproc.GroupAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	st, _ := recordtest.Get(n.state, roundConversation)
	in := &cancelsEverything{}
	p := testProcAt(agentexec.ProcessStart{ID: roundConversation, Agent: "claude", Launcher: "claude", Cwd: st.Cwd, Cmd: cmd, Stdin: in}, agentexec.ProcessRun{ClaudeVersion: "2.1.353", Busy: true, Lifecycle: true}, modelExecution{})
	in.p = p
	exitWatched(p)
	holdsInput(t, p, true, agentexec.ProcessInput{Text: "KEPT"})
	n.publishSession(p)
	_, err := n.rewind(context.Background(), roundConversation, rewindOpts{TargetItemID: "u2#0", Restore: RestoreConversation, Reason: proto.RewindReasonRewind, Stop: true})
	if re, ok := errors.AsType[*rpc.Error](err); !ok || re.Code != rewindBusy || !strings.Contains(string(re.Data), `"reason":"not_stopped"`) {
		t.Fatalf("refused with %+v", err)
	}
	st, _ = recordtest.Get(n.state, roundConversation)
	if n.processes.Session(roundConversation) != p || st.PendingRewindCutUUID != "" || len(st.RewindCuts) != 0 || st.PendingRewindAnchor != "" || len(st.RewindHeld) != 1 {
		t.Fatalf("something was rewound or lost: %+v", st)
	}
	_ = cmd.Wait()
	exits(p)
	waitFor(t, "the message taken back to go in", func() bool { b, _ := os.ReadFile(input); return strings.Contains(string(b), "KEPT") })
}
