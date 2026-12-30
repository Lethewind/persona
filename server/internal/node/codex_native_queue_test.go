//go:build !node_shard || node_codex

package node

import (
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestCodexNativeQueueProjection(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	n := remoteTestNode(t)
	home := t.TempDir()
	path := realPath(writeAppRollout(t, home, remoteRaw, t.TempDir(), time.Now()))
	n.registerCodex(home, remoteRaw, path)
	_, _ = connectRemoteFixture(t, n, home, "queue-owner", remoteRaw)
	db := filepath.Join(home, "queue_1.sqlite")
	sql := func(query string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, query).CombinedOutput(); err != nil {
			t.Fatalf("sqlite: %v: %s", err, out)
		}
	}
	sql(`CREATE TABLE queued_items(id TEXT PRIMARY KEY, thread_id TEXT, payload_json TEXT, queue_order INTEGER, created_at_ms INTEGER);
 INSERT INTO queued_items VALUES ('first','` + remoteRaw + `','{"UserInput":{"client_id":"one","content":[{"type":"text","text":"same follow-up"}]}}',1,1);
 INSERT INTO queued_items VALUES ('second','` + remoteRaw + `','{"UserInput":{"client_id":"two","content":[{"type":"text","text":"same follow-up"}]}}',2,2);
 INSERT INTO queued_items VALUES ('other','` + remoteOther + `','{"UserInput":{"content":[{"type":"text","text":"other thread"}]}}',1,1);`)
	check := func(want []string) {
		t.Helper()
		for _, row := range n.codexSessions(map[string]bool{}) {
			if row.SourceThreadID != remoteRaw {
				continue
			}
			if !reflect.DeepEqual(row.Queued, want) {
				t.Fatalf("queue = %v, want %v", row.Queued, want)
			}
			if caps := row.Capabilities; caps.QueueEdit == nil || !*caps.QueueEdit || (caps.QueueSendNow != nil && *caps.QueueSendNow) {
				t.Fatal("queue controls are not the app-server owner's")
			}
			return
		}
		t.Fatal("missing remote session")
	}
	check([]string{"same follow-up", "same follow-up"})
	sql("DELETE FROM queued_items WHERE id='first'")
	check([]string{"same follow-up"})
	sql("ALTER TABLE queued_items RENAME TO unavailable_items")
	check([]string{"same follow-up"}) // Failed inventory must preserve the last confirmed queue.
	sql("ALTER TABLE unavailable_items RENAME TO queued_items")
	queued, _, _, err := codexNativeQueueItemsIn(home, nil)
	if err != nil || !reflect.DeepEqual(queued[remoteRaw], []string{"same follow-up"}) {
		t.Fatalf("reload = %v, %v", queued, err)
	}
	sql("DELETE FROM queued_items WHERE id='second'")
	check(nil)
}

func TestCodexNativeQueueSurvivesUnavailableHomeAndRefresh(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	n := remoteTestNode(t)
	home := realPath(t.TempDir())
	n.configureCodex(proto.CodexConfig{Homes: []string{home}})
	path := realPath(writeAppRollout(t, home, remoteRaw, t.TempDir(), time.Now()))
	id := n.registerCodex(home, remoteRaw, path)
	_, owner := connectRemoteFixture(t, n, home, "refresh-owner", remoteRaw)
	db := filepath.Join(home, "queue_1.sqlite")
	write := func(query string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, query).CombinedOutput(); err != nil {
			t.Fatalf("native queue: %v: %s", err, out)
		}
	}
	write(`CREATE TABLE queued_items(id TEXT PRIMARY KEY, thread_id TEXT, payload_json TEXT, queue_order INTEGER, created_at_ms INTEGER);
 INSERT INTO queued_items VALUES ('pending','` + remoteRaw + `','{"UserInput":{"client_id":"reload-input","content":[{"type":"text","text":"Keep queued across reload"}]}}',0,1);`)
	unavailable := false
	read := func(want []string) {
		t.Helper()
		pass := newListRound()
		for _, row := range n.codexSessionsIn(map[string]bool{}, pass) {
			if row.SourceThreadID != remoteRaw {
				continue
			}
			if unavailable && !pass.codex.unavailable[row.SessionID] {
				t.Fatal("test did not exercise unavailable-home recovery")
			}
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			var restored proto.Session
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(restored.Queued, want) {
				t.Fatalf("refresh queue = %v, want %v", restored.Queued, want)
			}
			if caps := restored.Capabilities; caps == nil || caps.QueueEdit == nil || !*caps.QueueEdit || caps.QueueSendNow == nil || *caps.QueueSendNow {
				t.Fatal("refresh changed the native queue controls")
			}
			return
		}
		t.Fatal("test thread is missing")
	}
	queued := []string{"Keep queued across reload"}
	read(queued)

	n.codices.index.mu.Lock()
	if n.codices.index.probes == nil {
		n.codices.index.probes = map[string]*codexHomeRun{}
	}
	n.codices.index.probes[home] = &codexHomeRun{started: time.Now().Add(-time.Minute), done: make(chan struct{})}
	n.codices.index.mu.Unlock()
	t.Cleanup(func() {
		n.codices.index.mu.Lock()
		delete(n.codices.index.probes, home)
		n.codices.index.mu.Unlock()
	})
	unavailable = true
	read(queued)
	read(queued)

	write("DELETE FROM queued_items WHERE id='pending'")
	read(queued)
	n.codices.index.mu.Lock()
	delete(n.codices.index.probes, home)
	n.codices.index.homes[home].fresh = time.Time{}
	n.codices.index.mu.Unlock()
	unavailable = false
	read(nil)

	owner.queues.RememberRevision(id, queued, "r1", time.Now())
	read(queued)
	if saved, ok := n.lastCodexRow(id); !ok || len(saved.Queued) != 0 || saved.Capabilities.QueueRevision != "" {
		t.Fatal("a connection's queue escaped into the native fallback")
	}
}

func TestCodexQueueExternalDeleteMarksWithdrawnAndFreesEcho(t *testing.T) {
	sqlite := sqlite3WithJSON(t)
	origLooks := codexWithdrawLooks
	codexWithdrawLooks = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { codexWithdrawLooks = origLooks })
	n := remoteTestNode(t)
	home := realPath(t.TempDir())
	rollout := realPath(writeAppRollout(t, home, remoteRaw, t.TempDir(), time.Now()))
	sid := n.registerCodex(home, remoteRaw, rollout)
	connectRemoteFixture(t, n, home, "withdraw-owner", remoteRaw)
	db := filepath.Join(home, "queue_1.sqlite")
	sql := func(q string) {
		t.Helper()
		if out, err := exec.Command(sqlite, db, q).CombinedOutput(); err != nil {
			t.Fatalf("sqlite: %v: %s", err, out)
		}
	}
	const cidDeleted, cidConsumed = "cid-del-1", "cid-run-1"
	sql(`CREATE TABLE queued_items(id TEXT PRIMARY KEY, thread_id TEXT, payload_json TEXT, queue_order INTEGER, created_at_ms INTEGER);
 INSERT INTO queued_items VALUES ('q1','` + remoteRaw + `','{"UserInput":{"client_id":"` + cidDeleted + `","content":[{"type":"text","text":"delete me"}]}}',1,1);
 INSERT INTO queued_items VALUES ('q2','` + remoteRaw + `','{"UserInput":{"client_id":"` + cidConsumed + `","content":[{"type":"text","text":"run me"}]}}',2,2);`)
	sentAt := time.Now()
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: sid, ClientMsgID: cidDeleted, Text: "delete me", SentAt: sentAt, Accepted: true, In: transcriptindex.EchoInTranscript})
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: sid, ClientMsgID: cidConsumed, Text: "run me", SentAt: sentAt, Accepted: true, In: transcriptindex.EchoInTranscript})
	n.noteCodexQueued(sid, home, remoteRaw, cidDeleted, codexqueue.SourceSQLite)
	n.noteCodexQueued(sid, home, remoteRaw, cidConsumed, codexqueue.SourceSQLite)
	_ = n.codexSessions(map[string]bool{})
	// Delete q1 in Codex App without ever writing it to the rollout, while q2 runs into the rollout.
	f, err := os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"timestamp":"` + sentAt.Add(time.Second).UTC().Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"user-msg-1","content":[{"type":"text","text":"run me"}]}}}` + "\n")
	_ = f.Close()
	sql("DELETE FROM queued_items")
	_ = n.codexSessions(map[string]bool{})
	waitFor(t, "deleted queued ID withdrawn", func() bool {
		return reflect.DeepEqual(n.withdrawnQueuedIDs(sid), []wireids.ClientMsgID{cidDeleted})
	})
	// Verify session projection carries withdrawn_queued_ids and skips withdrawn echo on a later same-text send.
	var found bool
	for _, row := range n.codexSessions(map[string]bool{}) {
		if row.SessionID == sid {
			found = true
			if !reflect.DeepEqual(row.WithdrawnQueuedIDs(), []wireids.ClientMsgID{cidDeleted}) {
				t.Fatalf("row.WithdrawnQueuedIDs() = %v", row.WithdrawnQueuedIDs())
			}
		}
	}
	if !found {
		t.Fatal("session missing")
	}
	sentAt2 := time.Now()
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: sid, ClientMsgID: "cid-new", Text: "delete me", SentAt: sentAt2, Accepted: true, In: transcriptindex.EchoInTranscript})
	f, err = os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"timestamp":"` + sentAt2.Add(time.Second).UTC().Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"user-msg-2","content":[{"type":"text","text":"delete me"}]}}}` + "\n")
	_ = f.Close()
	tf, err := n.file(sid)
	if err != nil || n.refresh(sid, tf) != nil {
		t.Fatalf("refresh: %v", err)
	}
	n.echoed(sid, tf, nil)
	if rec, ok := n.echoes.Record(sid, cidDeleted); !ok || rec.Line != "" || rec.Withdrawn.IsZero() {
		t.Fatalf("withdrawn record must stay unmatched: %+v", rec)
	}
	if rec, ok := n.echoes.Record(sid, "cid-new"); !ok || rec.Line == "" {
		t.Fatalf("new send must match transcript line: %+v", rec)
	}

	// Matched transcript lines are never marked withdrawn, and restored withdrawn echoes survive restart.
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: sid, ClientMsgID: "cid-matched", Text: "already ran", SentAt: time.Now(), Accepted: true, Line: "line-1"})
	if n.markCodexQueuedWithdrawn(sid, "cid-matched", nil) {
		t.Fatal("matched line must never be marked withdrawn")
	}
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: sid, ClientMsgID: "cid-restored", Text: "restored", SentAt: time.Now(), Withdrawn: time.Now()})
	if ids := n.withdrawnQueuedIDs(sid); len(ids) != 2 || ids[1] != "cid-restored" {
		t.Fatalf("restored withdrawn ids = %v, want [%s cid-restored]", ids, cidDeleted)
	}
	// A late Codex rollout flush repairs a premature withdrawal through readEcho / echoed and drops it from withdrawn_queued_ids.
	lateAt := time.Now()
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: sid, ClientMsgID: "cid-late", Text: "slow flush", SentAt: lateAt, Accepted: true, In: transcriptindex.EchoInTranscript})
	if !n.markCodexQueuedWithdrawn(sid, "cid-late", nil) {
		t.Fatal("expected cid-late to be marked withdrawn")
	}
	f, err = os.OpenFile(rollout, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"timestamp":"` + lateAt.Add(time.Second).UTC().Format(time.RFC3339Nano) + `","type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","id":"user-msg-3","content":[{"type":"text","text":"slow flush"}]}}}` + "\n")
	_ = f.Close()
	if got := n.readEcho(t.Context(), sid, "cid-late").state; got != proto.EchoSeen {
		t.Fatalf("late rollout readEcho = %q, want %q", got, proto.EchoSeen)
	}
	if rec, ok := n.echoes.Record(sid, "cid-late"); !ok || rec.Line == "" || !rec.Withdrawn.IsZero() {
		t.Fatalf("late rollout did not self-repair echo: %+v", rec)
	}
	if ids := n.withdrawnQueuedIDs(sid); len(ids) != 2 || ids[0] != cidDeleted || ids[1] != "cid-restored" {
		t.Fatalf("repaired id remained in withdrawnQueuedIDs: %v", ids)
	}
}

// afterRestart is a node that knows only what the hub kept of rec.
func afterRestart(t interface{ Fatal(...any) }, rec transcriptindex.EchoRecord) *Node {
	kept, err := json.Marshal([]transcriptindex.EchoRecord{rec})
	if err != nil {
		t.Fatal(err)
	}
	var back []transcriptindex.EchoRecord
	if err := json.Unmarshal(kept, &back); err != nil {
		t.Fatal(err)
	}
	n := &Node{}
	n.restoreEchoes(back)
	return n
}

func TestMarkCodexQueuedConsumedClearsDurableEchoWithdrawal(t *testing.T) {
	n := remoteTestNode(t)
	hub := withEchoHub(t, n)
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: "s1", ClientMsgID: "cid-steered", SentAt: time.Now()})

	// The departure check wins the race and has a withdrawal kept first.
	if !n.markCodexQueuedWithdrawn("s1", "cid-steered", nil) {
		t.Fatal("expected initial withdrawal to record")
	}
	if got := n.echoes.WithdrawnQueuedMap("s1", time.Now(), 20*time.Minute); len(got) != 1 {
		t.Fatalf("expected echo withdrawal before Send-now, got %v", got)
	}

	// Send now supersedes it, in the record and at the hub.
	n.markCodexQueuedConsumed("s1", "cid-steered")
	rec, ok := n.echoes.Record("s1", "cid-steered")
	if !ok || !rec.Withdrawn.IsZero() || rec.Consumed.IsZero() {
		t.Fatalf("echo record after Send now = %+v (ok=%v), want zero withdrawn + non-zero consumed", rec, ok)
	}
	if got := n.echoes.WithdrawnQueuedMap("s1", time.Now(), 20*time.Minute); len(got) != 0 {
		t.Fatalf("withdrawnQueuedMap leaked consumed item: %v", got)
	}
	waitFor(t, "both echo notifications", func() bool { return len(hub.got()) == 2 })
	last := hub.got()[1]
	if !last.Withdrawn.IsZero() || last.Consumed.IsZero() {
		t.Fatalf("last echo notification = %+v, want consumed superseding withdrawal", last)
	}

	restarted := afterRestart(t, last)
	if got := restarted.withdrawnQueuedIDs("s1"); len(got) != 0 {
		t.Fatalf("restarted node re-projected consumed message as withdrawn: %v", got)
	}
	if n.echoes.HasExpected("s1", "cid-steered") || restarted.echoes.HasExpected("s1", "cid-steered") {
		t.Fatal("consumed echo must not be re-tracked as a pending queued withdrawal candidate")
	}
	if inT, alreadyW, readable := restarted.codexQueuedInTranscript("s1", "cid-steered"); !inT || alreadyW || !readable {
		t.Fatalf("codexQueuedInTranscript(consumed) = (%v,%v,%v), want (true,false,true)", inT, alreadyW, readable)
	}
}

// A claim that fails (the message was queued again meanwhile) touches no record and tells nobody.
func TestMarkCodexQueuedWithdrawnFencedByCommitCallback(t *testing.T) {
	n := remoteTestNode(t)
	hub := withEchoHub(t, n)
	n.echoes.Expect(transcriptindex.EchoRecord{SessionID: "s1", ClientMsgID: "cid-requeued", SentAt: time.Now()})
	if n.markCodexQueuedWithdrawn("s1", "cid-requeued", func(time.Time) bool { return false }) {
		t.Fatal("rejected commit callback reported withdrawal")
	}
	if rec, ok := n.echoes.Record("s1", "cid-requeued"); !ok || !rec.Withdrawn.IsZero() {
		t.Fatalf("rejected commit polluted echo record: %+v", rec)
	}
	n.notifyEcho(transcriptindex.EchoRecord{SessionID: "s1", ClientMsgID: "after"}) // in order: whatever came before it has arrived too
	waitFor(t, "the later notification", func() bool { return len(hub.got()) > 0 })
	if got := hub.got(); len(got) != 1 || got[0].ClientMsgID != "after" {
		t.Fatalf("rejected commit emitted echo notifications: %+v", got)
	}
}

func TestRapidCodexQueuedConsumedVsWithdrawnEchoInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := &Node{}
		n.echoes.Expect(transcriptindex.EchoRecord{SessionID: "s1", ClientMsgID: "cid", SentAt: time.Now()})
		consumedEver := false
		for range rapid.IntRange(1, 15).Draw(rt, "steps") {
			switch rapid.IntRange(0, 3).Draw(rt, "op") {
			case 0:
				n.markCodexQueuedWithdrawn("s1", "cid", nil)
			case 1:
				n.markCodexQueuedConsumed("s1", "cid")
				consumedEver = true
			case 2:
				n.markCodexQueuedWithdrawn("s1", "cid", func(time.Time) bool { return false })
			case 3:
				n.markCodexQueuedWithdrawn("s1", "cid", func(now time.Time) bool {
					return n.codexWithdrawals.MarkWithdrawn("s1", "cid", now)
				})
			}
			if !consumedEver {
				continue
			}
			rec, _ := n.echoes.Record("s1", "cid")
			if got := afterRestart(rt, rec).withdrawnQueuedIDs("s1"); len(got) != 0 {
				rt.Fatalf("after consumption, restarted node projected withdrawn IDs %v", got)
			}
		}
	})
}
