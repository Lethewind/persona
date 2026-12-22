package execpolicy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func readWriteBoundaryStartsRecord(t *testing.T, dir string) map[string]writeBoundaryStart {
	t.Helper()
	info, err := os.Stat(StartsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	if osproc.PosixFileMode && info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode %v, want 0600", info.Mode().Perm())
	}
	var record writeBoundaryStartsRecord
	raw, err := os.ReadFile(StartsPath(dir))
	if err != nil || json.Unmarshal(raw, &record) != nil {
		t.Fatal("the record cannot be read back")
	}
	return record.Conversations
}

// A conversation's new process started as the main conversation with the write boundary is recorded in the node's
// directory, with its boundary and without writable directories. An Inbox turn, a start that is not the main
// conversation's, and a main start without a policy to go by leave the record as it is; a main start with the boundary
// off under a fetched policy and the manager's word in a cold start forget it. A recorded start is recorded again once
// it is an hour old.
func TestWriteBoundaryStartsRecorded(t *testing.T) {
	n := OpenRecords(t.TempDir(), t.Logf)
	var store PolicyStore
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, WritableRoots: []string{"/srv/notes"}}
	recorded := func() (writeBoundaryStart, bool) {
		start, ok := readWriteBoundaryStartsRecord(t, n.dir)["conv"]
		return start, ok
	}
	n.RecordStart(store.Snapshot(), "conv", true, false, enforced)
	if got, ok := recorded(); !ok || got.WriteBoundary.Mode != proto.AssistantWriteEnforce || len(got.WriteBoundary.WritableRoots) != 0 {
		t.Fatalf("recorded %+v (%v), want the enforced boundary without its directories", got, ok)
	}
	n.RecordStart(store.Snapshot(), "conv", true, true, proto.AssistantWriteBoundary{}) // an Inbox turn
	if _, ok := recorded(); !ok {
		t.Fatal("an Inbox turn dropped the entry")
	}
	n.RecordStart(store.Snapshot(), "conv", false, false, proto.AssistantWriteBoundary{}) // a start that is not the main one's
	if _, ok := recorded(); !ok {
		t.Fatal("a start that is not the main conversation's dropped the entry")
	}
	n.RecordStart(store.Snapshot(), "conv", true, false, enforced)
	n.RecordStart(store.Snapshot(), "conv", true, false, proto.AssistantWriteBoundary{}) // no policy to go by
	if _, ok := recorded(); !ok {
		t.Fatal("a main start without a policy dropped the entry: no policy is not the boundary off")
	}
	store.Publish(store.Snapshot(), proto.AssistantLark{}, time.Now()) // a policy fetched, with the boundary off

	n.RecordStart(store.Snapshot(), "conv", true, false, proto.AssistantWriteBoundary{}) // a main start, boundary off
	if _, ok := recorded(); ok {
		t.Fatal("a main start with the boundary off kept the entry")
	}
	n.RecordStart(store.Snapshot(), "conv", true, false, enforced)
	n.Note("conv", proto.AssistantWriteBoundary{}) // a cold start: the manager says it is not the main conversation
	if _, ok := recorded(); ok {
		t.Fatal("the manager's word that it is not the main conversation kept the entry")
	}

	n.RecordStart(store.Snapshot(), "conv", true, false, enforced)

}

// A record that cannot be read names no conversation and is replaced at once by a clean, empty one; the record keeps
// the most recently started conversations only.
func TestWriteBoundaryStartsUnreadableAndBounded(t *testing.T) {
	n := OpenRecords(t.TempDir(), t.Logf)
	var store PolicyStore
	if err := os.WriteFile(StartsPath(n.dir), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.LoadStarts(&store)
	if store.HasLaunch("conv") {
		t.Fatal("an unreadable record named a conversation")
	}
	if starts := readWriteBoundaryStartsRecord(t, n.dir); starts == nil || len(starts) != 0 {
		t.Fatalf("the damaged record was left as it was: %v", starts)
	}
	enforced := proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce}
	for i := range StartsLimit + 6 {
		n.Note(fmt.Sprintf("conv-%02d", i), enforced)
	}
	starts := readWriteBoundaryStartsRecord(t, n.dir)
	if len(starts) != StartsLimit {
		t.Fatalf("the record keeps %d conversations, want %d", len(starts), StartsLimit)
	}
	if _, ok := starts[fmt.Sprintf("conv-%02d", StartsLimit+5)]; !ok {
		t.Fatal("the most recent start was dropped")
	}
}
