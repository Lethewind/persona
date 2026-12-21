//go:build !node_shard || node_session

package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// writeSnapshotShadowTranscript writes a realistic offline Claude transcript for id under the node home's
// default projects directory, with a distinctive last assistant reply and enough padding to pass the small-file
// listing filter. It simulates the real JSONL a resend produces after the fileless first-turn heal.
func writeSnapshotShadowTranscript(t *testing.T, n *Node, id, lastReply string) string {
	t.Helper()
	dir := filepath.Join(n.home, ".claude", "projects", "-src-app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ts := "2026-12-07T01:00:00Z"
	body := fmt.Sprintf(
		`{"type":"user","uuid":"u-resend","timestamp":%q,"cwd":"/src/app","message":{"role":"user","content":[{"type":"text","text":"resend the original message"}]}}`+"\n"+
			`{"type":"assistant","uuid":"a-resend","timestamp":%q,"message":{"role":"assistant","model":"primary-model","content":[{"type":"text","text":%q}]}}`+"\n",
		ts, ts, lastReply)
	body += strings.Repeat(" ", 4096) + "\n"
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestCompactDoneSnapshotYieldsToRealOfflineTranscript is the regression for the #24951 final tuning ordering
// defect: the fileless Compaction=Done snapshot used to be inserted before the external-Claude and offline JSONL
// sources and marked the id seen, so when the user resent and a real transcript appeared within the 30-minute
// snapshot TTL, the stale idle snapshot shadowed the real offline row's status, last reply and revision. The
// snapshot is now a last-resort row appended after every real source; the real offline record wins (exactly one
// row for the id) while the settled Compaction=Done state stays attached from the node state.
func TestCompactDoneSnapshotYieldsToRealOfflineTranscript(t *testing.T) {
	n := assistantNode(t)
	withFakeHub(t, n)
	const id = pruneID
	cwd := filepath.Join(n.home, ".persona", "assistant")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	finished := time.Now().UTC()
	n.state.put(id, sessionState{
		Launcher:    "claude",
		Cwd:         cwd,
		OriginKnown: true,
		IsMain:      true,
		Compaction:  &proto.Compaction{State: proto.CompactionDone, StartedAt: finished.Add(-time.Minute), FinishedAt: &finished},
	})
	n.rememberCompactDoneSnapshot(id, cwd)

	rowsFor := func(list []proto.Session) []proto.Session {
		var rows []proto.Session
		for i := range list {
			if list[i].SessionID == id {
				rows = append(rows, list[i])
			}
		}
		return rows
	}

	// Phase 1: no JSONL on disk yet — the fileless snapshot is the only row and carries Compaction=Done.
	forgetOfflineScan()
	snapshotRows := rowsFor(n.sessionList(context.Background(), false))
	if len(snapshotRows) != 1 {
		t.Fatalf("expected exactly the snapshot row before a transcript exists, got %d: %+v", len(snapshotRows), snapshotRows)
	}
	snap := snapshotRows[0]
	if snap.Status != proto.StatusIdle || snap.Rev != 0 {
		t.Fatalf("the snapshot row identity is wrong: status=%q rev=%d", snap.Status, snap.Rev)
	}
	if snap.Compaction == nil || snap.Compaction.State != proto.CompactionDone || snap.Compaction.FinishedAt == nil {
		t.Fatalf("the snapshot row lacks Compaction=Done: %+v", snap.Compaction)
	}

	// Phase 2: inside the 30-minute TTL the user resends; a real Claude process writes a fresh offline JSONL for
	// the same id and exits (the scan cache is forced to rescan as a new file would be picked up after its TTL).
	lastReply := "real offline reply after the resend: the conversation is alive"
	path := writeSnapshotShadowTranscript(t, n, id, lastReply)
	forgetOfflineScan()

	realRows := rowsFor(n.sessionList(context.Background(), false))
	if len(realRows) != 1 {
		t.Fatalf("expected exactly one row for the id after the real transcript appeared, got %d: %+v", len(realRows), realRows)
	}
	real := realRows[0]
	if real.Status != proto.StatusOffline {
		t.Fatalf("the winning row must be the real offline record (status=%q), not the stale idle snapshot", real.Status)
	}
	if !strings.Contains(real.LastText, lastReply) {
		t.Fatalf("the real last reply was shadowed by the snapshot: LastText=%q", real.LastText)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if real.Rev != st.Size() {
		t.Fatalf("the real revision must be the transcript size %d, got %d", st.Size(), real.Rev)
	}
	if real.Compaction == nil || real.Compaction.State != proto.CompactionDone {
		t.Fatalf("the winning real row must still carry the settled Compaction=Done state: %+v", real.Compaction)
	}
}
