//go:build !node_shard || node_assistant

package node

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A manager paused past its execution lease (a GC pause, a late packet) sends restore and send for an epoch an
// activation already left. The segment's monotonic fence refuses both with conversation_retired, nothing delivered,
// while a legitimate rollback at the retirement's own epoch, a newer epoch and an older manager (no epoch) still pass
// (#18578).
func TestSegmentEpochFenceRefusesLateRestoreAndSend(t *testing.T) {
	n, hub := runtimeNode(t)
	assistantHub(hub)
	host := dialRuntime(t, n, assistantRuntimeHello())
	id := startedAssistant(t, n, host)
	if err := host.peer.Notify("runtime.sessions", map[string]any{"sessions": []proto.Session{{SessionID: id, Status: proto.StatusIdle}}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "runtime idle", func() bool { return listed(t, n)[id].Status == proto.StatusIdle })
	retired := func(err error) bool {
		var refused *rpc.Error
		return errors.As(err, &refused) && refused.Code == "conversation_retired"
	}

	// The switch protocol retires the source at epoch 4, then rolls back: the restore at 4 is legitimate.
	if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": id, "segment_epoch": 4}); err != nil {
		t.Fatal(err)
	}
	if st, _ := n.state.get(id); !st.SegmentRetired || st.RetiredAtEpoch != 4 {
		t.Fatalf("retire did not record its epoch: %+v", st)
	}
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": 3}); !retired(err) {
		t.Fatalf("restore from before the retirement passed: %v", err)
	}
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": 4}); err != nil {
		t.Fatalf("rollback restore at the retirement's epoch: %v", err)
	}

	// The next switch retires it again and activates epoch 5: the activation seals the source.
	if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": id, "segment_epoch": 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": id, "segment_epoch": 5, "superseded_at_epoch": 5}); err != nil {
		t.Fatalf("seal: %v", err)
	}
	if st, _ := n.state.get(id); !st.SegmentRetired || st.MinSegmentEpoch != 5 {
		t.Fatalf("seal did not move the fence: %+v", st)
	}

	// The paused manager wakes and sends restore + send at epoch 4: both refused, nothing delivered.
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": 4}); !retired(err) {
		t.Fatalf("late restore passed the fence: %v", err)
	}
	if st, _ := n.state.get(id); !st.SegmentRetired {
		t.Fatal("late restore lifted the retirement")
	}
	if _, err := nodeCall(t, n, "assistant.send", map[string]any{"session_id": id, "text": "late", "client_msg_id": "late-1", "segment_epoch": 4}); !retired(err) {
		t.Fatalf("late send passed the fence: %v", err)
	}

	// The fence survives a restart: the state the node persists keeps it.
	persisted, _ := n.state.get(id)
	n2, _ := runtimeNode(t)
	n2.state.merge(map[string]sessionState{id: persisted})
	if st, _ := n2.state.get(id); st.MinSegmentEpoch != 5 || st.RetiredAtEpoch != 4 {
		t.Fatalf("restart lost the fence: %+v", st)
	}

	// A stale put never lowers it.
	stale := persisted
	stale.MinSegmentEpoch, stale.RetiredAtEpoch = 0, 0
	n.state.put(id, stale)
	if st, _ := n.state.get(id); st.MinSegmentEpoch != 5 || st.RetiredAtEpoch != 4 {
		t.Fatalf("stale put lowered the fence: %+v", st)
	}

	// A manager from before names no epoch: the fence never refuses it (the retirement mark still decides).
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": id}); err != nil {
		t.Fatalf("epoch-less restore from an older manager: %v", err)
	}
	// A later epoch (the conversation came back to this segment) passes.
	if _, err := nodeCall(t, n, "assistant.segment.retire", map[string]any{"session_id": id, "segment_epoch": 6}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "assistant.segment.restore", map[string]any{"session_id": id, "segment_epoch": 7}); err != nil {
		t.Fatalf("restore at a newer epoch: %v", err)
	}
}
