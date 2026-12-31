//go:build !node_shard || node_assistant

package node

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestCompactIdleRequiresDiscussionCheckpoint(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555555"
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", CompactProfile: compaction.Discussion(), CompactInstructions: "discussion"})
	proc, in := reapTestProc(id, 2*nodeassistant.IdleTimeout, atCompactSize)
	n.processes.Register(id, "", proc)
	n.compactIdle(proc)
	if closes, writes := in.counts(); closes != 1 || writes != 0 || n.processes.Session(id) != nil || proc.IdleCompactable() {
		t.Fatal("did not release the idle process without compacting")
	}
	buf := &stdinBuf{}
	proc = startedLike(proc, func(v *procNow) { v.Stdin, v.LastActive = buf, time.Now().Add(-2*nodeassistant.IdleTimeout) })
	n.processes.Register(id, "", proc)
	n.dir = t.TempDir()
	n.localTranscripts.Paths().SetNow(id, writeRefusalTranscript(t, n, id, `{"type":"user","sessionId":"`+id+`","message":{"content":"Check guide.md:42?"}}`))
	req := sockRequest{Input: json.RawMessage(`{"hook_event_name":"PreCompact","session_id":"` + id + `"}`)}
	owns := func(session string) bool { return session == id }
	if leaked, _ := n.handleHookWithResult(t.Context(), req, func(string) bool { return false }, nil); leaked != nil || compaction.Load(n.dir, id) != "" {
		t.Fatal("foreign hook accessed discussion")
	}
	out, err := n.handleHookWithResult(t.Context(), req, owns, nil)
	if block, ok := out.(string); err != nil || !ok || !strings.Contains(block, "guide.md:42") || !strings.Contains(compaction.Load(n.dir, id), "guide.md:42") {
		t.Fatal("missing hook output", out, err)
	}
	n.compactIdle(proc)
	if !strings.Contains(buf.String(), "/compact discussion") {
		t.Fatal(buf.String())
	}
	n.contextCompacted(id)
	st, _ := recordtest.Get(n.state, id)
	evidence := compaction.Restore(compaction.Load(n.dir, id), st.CompactProfile)
	recovery := prompts.RenderCompactRecovery(prompts.CompactRecovery{Language: "en", ID: st.RecoveryPending, Evidence: evidence})
	block, _ := n.turnContext(id, contextAnswer{RecoveryID: st.RecoveryPending, Recovery: recovery})
	const user = "<tag> Correction: check next.md:10"
	msg := block + "\n" + user
	if !strings.Contains(block, "guide.md:42") || transcript.DisplayUserPrompt(proto.Item{Text: msg}) != user || strings.TrimSpace(compat.StripContextBlocks(msg, "", true)) != user {
		t.Fatal(msg)
	}
	line, _ := json.Marshal(map[string]any{"type": "user", "sessionId": id, "message": map[string]string{"content": msg}})
	file := writeRefusalTranscript(t, n, id, string(line))
	if !compaction.Capture(t.Context(), n.dir, id, file, st.CompactProfile) {
		t.Fatal("second capture failed")
	}
	if got := compaction.Load(n.dir, id); strings.Contains(got, "guide.md:42") || !strings.Contains(got, "next.md:10") {
		t.Fatal(got)
	}
	n.localTranscripts.Paths().SetNow(id, file)
	out, err = n.handleHookWithResult(t.Context(), req, owns, nil)
	merged, ok := out.(string)
	if !ok || err != nil || strings.Count(merged, "guide.md:42") != 2 || !strings.Contains(merged, "next.md:10") {
		t.Fatal("missing merged discussion", out, err)
	}
	recordtest.Edit(n.state, id, func(v *recordtest.Row) bool { v.CompactInstructions = ""; return true })
	if out, err = n.handleHookWithResult(t.Context(), req, owns, nil); err != nil || out == nil {
		t.Fatal("discussion profile without instructions lost hook ledger", out, err)
	}
	recordtest.Edit(n.state, id, func(v *recordtest.Row) bool {
		v.CompactProfile = compaction.Delivery()
		v.CompactInstructions = "delivery"
		return true
	})
	if out, err = n.handleHookWithResult(t.Context(), req, owns, nil); err != nil || out != nil {
		t.Fatal("delivery emitted discussion data", out, err)
	}
}

func TestDiscussionCompactionWithEmptyInstructions(t *testing.T) {
	n := assistantNode(t)
	const id = "11111111-2222-3333-4444-555555555556"
	n.dir = t.TempDir()
	recordtest.Put(n.state, id, recordtest.Row{Launcher: "claude", CompactProfile: compaction.Discussion(), CompactInstructions: ""})
	n.localTranscripts.Paths().SetNow(id, writeRefusalTranscript(t, n, id, `{"type":"user","sessionId":"`+id+`","message":{"content":"Check guide.md:42?"}}`))
	buf := &stdinBuf{}
	proc := testProc(agentexec.ProcessStart{ID: id, Agent: "claude", Stdin: buf, Cmd: &exec.Cmd{}, LastActive: time.Now().Add(-2 * nodeassistant.IdleTimeout)})
	n.processes.Register(id, "", proc)

	t.Run("preCompact", func(t *testing.T) {
		req := sockRequest{Input: json.RawMessage(`{"hook_event_name":"PreCompact","session_id":"` + id + `"}`)}
		owns := func(session string) bool { return session == id }
		out, err := n.handleHookWithResult(t.Context(), req, owns, nil)
		if block, ok := out.(string); err != nil || !ok || !strings.Contains(block, "guide.md:42") || !strings.Contains(compaction.Load(n.dir, id), "guide.md:42") {
			t.Fatalf("PreCompact with empty instructions lost discussion ledger: out=%#v err=%v", out, err)
		}
	})

	t.Run("compactIdle", func(t *testing.T) {
		n.compactIdle(proc)
		if !strings.Contains(buf.String(), `"content":"/compact"`) {
			t.Fatalf("idle compact with empty instructions did not send bare /compact: %q", buf.String())
		}
	})
}
