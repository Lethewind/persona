package assistant_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/rpc"
)

// openGates lets a restore through every gate of the node. It asks for nothing else.
type openGates struct {
	assistant.W122SegmentRetireDeps
}

func (openGates) W122SegmentsRestore(string) (func(), bool) { return func() {}, true }
func (openGates) W122WritesTryTake(string) (func(), bool)   { return func() {}, true }
func (openGates) W122LifeTryTake(string) (func(), bool)     { return func() {}, true }

// sealsFirst is the records with a seal placed right before a restore's commit.
type sealsFirst struct {
	*record.Store
	seal func()
}

func (s sealsFirst) RestoreSegment(id string, epoch int64) bool {
	s.seal()
	return s.Store.RestoreSegment(id, epoch)
}

// A newer epoch seals the segment after a restore's last look and before its commit: the restore is refused and the
// seal stands.
func TestASealOvertakesARestore(t *testing.T) {
	const id = "session-a1"
	rows := recordtest.New(map[string]recordtest.Row{id: {Launcher: "claude", SegmentRetired: true, RetiredAtEpoch: 4}})
	_, err := assistant.W122SegmentRestore(openGates{}, sealsFirst{rows, func() { rows.SealSegment(id, 5) }}, t.Context(), id, 4)
	if refused, ok := errors.AsType[*rpc.Error](err); !ok || refused.Code != "conversation_retired" {
		t.Fatalf("stale restore = %v, want conversation_retired", err)
	}
	if st, _ := recordtest.Get(rows, id); !st.SegmentRetired || st.MinSegmentEpoch != 5 || st.RetiredAtEpoch != 4 {
		t.Fatalf("the restore undid the seal: %+v", st)
	}
}
