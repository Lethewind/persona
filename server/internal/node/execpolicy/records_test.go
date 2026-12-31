package execpolicy

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRefreshOldStart(t *testing.T) {
	n := OpenRecords(t.TempDir(), t.Logf)
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	n.Note("conv", enforced)
	writeStartsRecords.Lock()
	old := writeStartsRecords.byDir[n.dir]["conv"]
	old.StartedAt = old.StartedAt.Add(-2 * writeBoundaryStartRefresh)
	writeStartsRecords.byDir[n.dir]["conv"] = old
	writeStartsRecords.Unlock()
	n.Note("conv", enforced)
	starts, _ := readWriteBoundaryStarts(n.dir)
	if got := starts["conv"]; time.Since(got.StartedAt) > time.Minute {
		t.Fatalf("a start with the same boundary did not refresh an old entry: %v", got.StartedAt)
	}
}

// Records are written in the order the policies were read: an earlier one that lands late replaces nothing.
func TestAnEarlierPolicyDoesNotReplaceTheRecord(t *testing.T) {
	n := OpenRecords(t.TempDir(), t.Logf)
	manager := "m-1"
	earlier, later := writeRecordSequence.Add(1), writeRecordSequence.Add(1)
	n.Record(&manager, proto.AssistantWriteBoundary{}, later)
	n.Record(&manager, proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}, earlier)
	if seed, _, ok := readWriteBoundarySeed(n.dir); !ok || !seed.WriteBoundary.IsZero() {
		t.Fatalf("the record is %+v (%v), want the later policy", seed, ok)
	}
}
