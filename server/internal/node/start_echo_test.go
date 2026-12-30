package node

import (
	"github.com/nwverse/persona/server/internal/node/echomatch"
	"github.com/nwverse/persona/server/internal/proto"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStartEchoCorrelatesItsFirstInput(t *testing.T) {
	useSignedInClaudeProbe(t)
	n, f, home := herdrNode(t)
	cwd := mkdir(t, filepath.Join(home, "proj"))
	startPane(t, f, screenFixture(t, "claude-2.1.312-empty-162.txt"), screenFixture(t, "claude-2.1.312-empty-162.ansi"))
	promptLands(t, f, home, cwd)
	const prompt = "fix the \"build\"\nsecond line"
	attachments := strings.Repeat("Review the logs\n", 30)
	_, err := request(t, n, "session.start", map[string]any{"session_id": startID, "cwd": cwd, "workspace_id": "w1", "prompt": prompt, "task_attachments": attachments, "client_msg_id": "inline-first"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(pageItems(t, n, startID), func(it proto.Item) bool { return it.ClientMsgID == "inline-first" && it.Role == "user" }) {
		t.Fatal("first transcript input did not receive the start correlator")
	}
	rec, ok := n.echoes.Record(startID, "inline-first")
	if !ok || !rec.StartInput || rec.Text != echomatch.Clip(prompt+"\n\n"+attachments) || rec.AfterSeq != 0 {
		t.Fatalf("record %+v present=%v", rec, ok)
	}
}
