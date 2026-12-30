//go:build !node_shard || node_assistant

package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSegmentRestoreActivePassesWhileSendAndLifeHeld(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)

	firstInFlight := make(chan struct{})
	releaseFirst := make(chan struct{})
	var firstOnce sync.Once
	var mu sync.Mutex
	var delivered []string

	host.mu.Lock()
	host.answer = func(method string, params json.RawMessage) (any, error) {
		if method != "session.send" {
			return nil, fmt.Errorf("unexpected runtime method %s", method)
		}
		var req struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, err
		}
		mu.Lock()
		delivered = append(delivered, req.Text)
		mu.Unlock()
		if req.Text == "first" {
			firstOnce.Do(func() { close(firstInFlight) })
			<-releaseFirst
		}
		return map[string]bool{"queued": true}, nil
	}
	host.mu.Unlock()

	// Start the first send so admitAssistant holds n.execution().Writes().Take(sid) across the runtime RPC.
	firstDone := make(chan error, 1)
	go func() {
		_, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "first", "client_msg_id": "active-send-1", "segment_epoch": 2})
		firstDone <- err
	}()
	<-firstInFlight

	// Count state persistence calls to ensure active-segment restore is a pure read-only fast path.
	var persistCalls atomic.Int32
	origPersist := n.state.persist
	n.state.persistMu.Lock()
	n.state.mu.Lock()
	n.state.persist = func(id string, v sessionState) {
		if id == sid {
			persistCalls.Add(1)
		}
		if origPersist != nil {
			origPersist(id, v)
		}
	}
	n.state.mu.Unlock()
	n.state.persistMu.Unlock()

	// Multiple concurrent restores on an active non-retired segment must all succeed while typing is held.
	const restoreConcurrency = 4
	start := make(chan struct{})
	restoreErrs := make(chan error, restoreConcurrency)
	var wg sync.WaitGroup
	for range restoreConcurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": sid, "segment_epoch": 2})
			restoreErrs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(restoreErrs)
	for err := range restoreErrs {
		if err != nil {
			t.Fatalf("active-segment restore failed while send held typing lock: %v", err)
		}
	}
	if got := persistCalls.Load(); got != 0 {
		t.Fatalf("active-segment restore triggered %d state.put persist calls, want 0", got)
	}

	// Follow-up restore + send queues cleanly behind the in-flight send instead of failing busy.
	secondDone := make(chan error, 1)
	go func() {
		if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{
			"session_id":    sid,
			"segment_epoch": 2,
		}); err != nil {
			secondDone <- fmt.Errorf("restore before queued send: %w", err)
			return
		}
		_, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "second", "client_msg_id": "active-send-2", "segment_epoch": 2})
		secondDone <- err
	}()
	waitFor(t, "second send queued behind typing lock", func() bool {
		_, ok := n.echoes.Record(sid, "active-send-2")
		return ok
	})

	close(releaseFirst)
	if err := <-firstDone; err != nil {
		t.Fatalf("first send failed: %v", err)
	}
	if err := <-secondDone; err != nil {
		t.Fatalf("second queued send failed: %v", err)
	}

	mu.Lock()
	gotDelivered := append([]string(nil), delivered...)
	mu.Unlock()
	if len(gotDelivered) != 2 || gotDelivered[0] != "first" || gotDelivered[1] != "second" {
		t.Fatalf("delivered order = %v, want [first second]", gotDelivered)
	}

	// Holding assistantLife alone on an active non-retired segment must also allow restore.
	unlockLife := n.assistantExec().Life().Take(sid)
	defer unlockLife()
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{
		"session_id":    sid,
		"segment_epoch": 2,
	}); err != nil {
		t.Fatalf("active-segment restore failed while assistantLife held: %v", err)
	}
	if got := persistCalls.Load(); got != 0 {
		t.Fatalf("active-segment restore under assistantLife triggered %d persist calls, want 0", got)
	}
}

func TestSegmentRestoreRefusedDuringConcurrentRetireProbe(t *testing.T) {
	n, c, f := clearSegmentCodex(t)
	// The stale task has retire run refreshIdleCodexTasks -> thread/backgroundTerminals/list.
	endTurnLeavingAStaleTask(t, n, c, f)

	inProbe := make(chan struct{})
	releaseProbe := make(chan struct{})
	var probeOnce sync.Once
	f.beforeAnswer(func(call agentexec.CodexMessage) {
		if call.Method == "thread/backgroundTerminals/list" {
			probeOnce.Do(func() { close(inProbe) })
			<-releaseProbe
		}
	})

	retireDone := make(chan error, 1)
	go func() {
		_, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": testThread, "segment_epoch": 4})
		retireDone <- err
	}()
	<-inProbe

	// Retire is mid-probe and has not yet persisted SegmentRetired=true.
	if st, _ := n.state.get(testThread); st.SegmentRetired {
		t.Fatal("segment already retired before probe completed")
	}

	// Concurrent restore must NOT observe !SegmentRetired and return ok while retire is in flight.
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{
		"session_id":    testThread,
		"segment_epoch": 4,
	}); rpcCode(err) != assistantwire.CodeConversationBusy {
		t.Fatalf("restore during retire probe = %v, want code %q", err, assistantwire.CodeConversationBusy)
	}

	// A second concurrent retire is also refused busy.
	if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{
		"session_id":    testThread,
		"segment_epoch": 4,
	}); rpcCode(err) != assistantwire.CodeConversationBusy {
		t.Fatalf("concurrent retire during retire probe = %v, want code %q", err, assistantwire.CodeConversationBusy)
	}

	close(releaseProbe)
	if err := <-retireDone; err != nil {
		t.Fatalf("retire failed: %v", err)
	}
	if st, _ := n.state.get(testThread); !st.SegmentRetired || st.RetiredAtEpoch != 4 {
		t.Fatalf("post-retire state = %+v, want SegmentRetired=true RetiredAtEpoch=4", st)
	}

	// Once retire completes, a rollback restore at epoch 4 succeeds cleanly.
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{
		"session_id":    testThread,
		"segment_epoch": 4,
	}); err != nil {
		t.Fatalf("post-retire rollback restore failed: %v", err)
	}
	if st, _ := n.state.get(testThread); st.SegmentRetired {
		t.Fatal("SegmentRetired remained true after rollback restore")
	}
}

func TestWithIdleProcessRejectsReplacedGeneration(t *testing.T) {
	n := codexTestNode(t)
	old := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(testThread), Agent: "codex"})
	n.mu.Lock()
	n.processes.Register(testThread, "", old)
	n.mu.Unlock()

	var commits int
	commit := func() { commits++ }
	d := w122SegmentDeps{n}

	// The same generation commits once.
	if !d.WithIdleProcess(testThread, old, commit) {
		t.Fatal("idle owning process rejected")
	}
	if commits != 1 {
		t.Fatalf("commits = %d, want 1", commits)
	}

	// A replacement under the same id makes the held pointer stale: no second commit.
	replacement := testProc(agentexec.ProcessStart{ID: agentexec.SessionID(testThread), Agent: "codex"})
	n.mu.Lock()
	n.processes.Register(testThread, "", replacement)
	n.mu.Unlock()
	if d.WithIdleProcess(testThread, old, commit) {
		t.Fatal("replaced generation still committed")
	}
	if commits != 1 {
		t.Fatalf("commit ran %d times after replacement, want 1", commits)
	}
}

// sealBeforeRestore is the record store with a seal placed right before a restore's commit.
type sealBeforeRestore struct {
	*stateFile
	seal func()
}

func (s sealBeforeRestore) RestoreSegment(id string, epoch int64) bool {
	s.seal()
	return s.stateFile.RestoreSegment(id, epoch)
}

func TestSegmentSealAtomicAgainstConcurrentRetireAndRestore(t *testing.T) {
	retiredErr := func(err error) bool {
		var re *rpc.Error
		return errors.As(err, &re) && re.Code == "conversation_retired"
	}

	t.Run("seal during retire probe", func(t *testing.T) {
		n, c, f := clearSegmentCodex(t)
		endTurnLeavingAStaleTask(t, n, c, f)

		inProbe := make(chan struct{})
		releaseProbe := make(chan struct{})
		var probeOnce sync.Once
		f.beforeAnswer(func(call agentexec.CodexMessage) {
			if call.Method == "thread/backgroundTerminals/list" {
				probeOnce.Do(func() { close(inProbe) })
				<-releaseProbe
			}
		})

		retireDone := make(chan error, 1)
		go func() {
			_, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": testThread, "segment_epoch": 4})
			retireDone <- err
		}()
		<-inProbe

		// Superseded seal moves the fence without waiting on retire's locks.
		if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{
			"session_id":          testThread,
			"segment_epoch":       5,
			"superseded_at_epoch": 5,
		}); err != nil {
			t.Fatalf("seal during retire probe failed: %v", err)
		}
		if st, _ := n.state.get(testThread); !st.SegmentRetired || st.MinSegmentEpoch != 5 {
			t.Fatalf("after seal state = %+v, want SegmentRetired=true MinSegmentEpoch=5", st)
		}

		close(releaseProbe)
		if err := <-retireDone; !retiredErr(err) {
			t.Fatalf("stale retire after seal = %v, want conversation_retired", err)
		}
		if st, _ := n.state.get(testThread); !st.SegmentRetired || st.MinSegmentEpoch != 5 {
			t.Fatalf("final state = %+v, want SegmentRetired=true MinSegmentEpoch=5", st)
		}
	})

	t.Run("seal races restore on retired segment", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		host := dialRuntime(t, n, assistantRuntimeHello())
		sid := startedAssistant(t, n, host)
		if err := host.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []proto.Session{{SessionID: sid, Status: proto.StatusIdle}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "runtime idle", func() bool { return listed(t, n)[sid].Status == proto.StatusIdle })

		if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": sid, "segment_epoch": 4}); err != nil {
			t.Fatalf("retire: %v", err)
		}
		// The seal lands after the restore's last read and before its commit.
		rows := sealBeforeRestore{n.state, func() {
			if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{
				"session_id": sid, "segment_epoch": 5, "superseded_at_epoch": 5,
			}); err != nil {
				t.Errorf("seal: %v", err)
			}
		}}
		if _, err := nodeassistant.W122SegmentRestore(w122SegmentDeps{n}, rows, context.Background(), sid, 4); !retiredErr(err) {
			t.Fatalf("stale restore = %v, want conversation_retired", err)
		}
		if st, _ := n.state.get(sid); !st.SegmentRetired || st.MinSegmentEpoch != 5 || st.RetiredAtEpoch != 4 {
			t.Fatalf("stale restore clobbered the seal: %+v", st)
		}
	})

	t.Run("stale epoch restore refused even when active and typing held", func(t *testing.T) {
		n, hub := runtimeNode(t)
		assistantHub(hub)
		host := dialRuntime(t, n, assistantRuntimeHello())
		sid := startedAssistant(t, n, host)
		if err := host.peer.Notify("runtime.sessions", map[string]any{
			"sessions": []proto.Session{{SessionID: sid, Status: proto.StatusIdle}},
		}); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "runtime idle", func() bool { return listed(t, n)[sid].Status == proto.StatusIdle })

		if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": sid, "segment_epoch": 4}); err != nil {
			t.Fatal(err)
		}
		if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": sid, "segment_epoch": 4}); err != nil {
			t.Fatal(err)
		}

		unlock := n.execution().Writes().Take(sid)
		defer unlock()
		if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": sid, "segment_epoch": 3}); !retiredErr(err) {
			t.Fatalf("stale restore below RetiredAtEpoch while active = %v, want conversation_retired", err)
		}
	})
}

func TestSegmentRestoreOnRetiredSegmentStillProtectedBySessionLocks(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, assistantRuntimeHello())
	sid := startedAssistant(t, n, host)
	if err := host.peer.Notify("runtime.sessions", map[string]any{
		"sessions": []proto.Session{{SessionID: sid, Status: proto.StatusIdle}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime idle", func() bool { return listed(t, n)[sid].Status == proto.StatusIdle })

	if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{
		"session_id":    sid,
		"segment_epoch": 4,
	}); err != nil {
		t.Fatal(err)
	}

	unlockTyping := n.execution().Writes().Take(sid)
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{
		"session_id":    sid,
		"segment_epoch": 4,
	}); rpcCode(err) != assistantwire.CodeConversationBusy {
		unlockTyping()
		t.Fatalf("restore of retired segment under typing lock = %v, want code %q", err, assistantwire.CodeConversationBusy)
	}
	unlockTyping()
	if st, _ := n.state.get(sid); !st.SegmentRetired {
		t.Fatal("refused restore under typing lock lifted retirement")
	}

	unlockLife := n.assistantExec().Life().Take(sid)
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{
		"session_id":    sid,
		"segment_epoch": 4,
	}); rpcCode(err) != assistantwire.CodeConversationBusy {
		unlockLife()
		t.Fatalf("restore of retired segment under assistantLife lock = %v, want code %q", err, assistantwire.CodeConversationBusy)
	}
	unlockLife()
	if st, _ := n.state.get(sid); !st.SegmentRetired {
		t.Fatal("refused restore under assistantLife lock lifted retirement")
	}

	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{
		"session_id":    sid,
		"segment_epoch": 4,
	}); err != nil {
		t.Fatalf("restore of retired segment once locks released failed: %v", err)
	}
	if st, _ := n.state.get(sid); st.SegmentRetired {
		t.Fatal("legitimate restore did not clear SegmentRetired")
	}
}
