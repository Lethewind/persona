package sessioncache

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// TestCollectArchiveRowsCompositeMachineSessionKey pins the hub's session identity for archived rows to the
// composite (machine_id, session_id) key. PR #35646 moved archive collection into this package but de-duplicated by
// session id across every source, which swallowed a row when two machines archived the same session id.
func TestCollectArchiveRowsCompositeMachineSessionKey(t *testing.T) {
	type pair struct{ machine, session string }
	archived := func(id string) proto.Session {
		return proto.Session{SessionID: id, Archived: true}
	}
	notHidden := func(proto.Session) bool { return false }
	rows := func(archived, kept []proto.Session) func() ([]proto.Session, []proto.Session, func(proto.Session) bool) {
		return func() ([]proto.Session, []proto.Session, func(proto.Session) bool) { return archived, kept, notHidden }
	}
	sources := []ArchiveSource{
		{
			MachineID: "machine-a",
			Owner:     "mgr-a",
			// The kept list re-names the archived row on the same machine: it must collapse to one row.
			Rows: rows([]proto.Session{archived("shared-sess")}, []proto.Session{archived("shared-sess"), archived("a-only")}),
		},
		{
			MachineID: "machine-b",
			Owner:     "mgr-b",
			Rows:      rows([]proto.Session{archived("shared-sess")}, []proto.Session{archived("b-only")}),
		},
	}

	got := CollectArchiveRows(sources, "", nil)
	gotPairs := make([]pair, 0, len(got))
	for _, row := range got {
		gotPairs = append(gotPairs, pair{row.MachineID, row.SessionID})
	}

	// Visit order: machine-a archived, then kept, then machine-b archived, then kept.
	want := []pair{
		{"machine-a", "shared-sess"},
		{"machine-a", "a-only"},
		{"machine-b", "shared-sess"},
		{"machine-b", "b-only"},
	}
	if len(got) != len(want) {
		t.Fatalf("CollectArchiveRows returned %v, want %v", gotPairs, want)
	}
	for i, w := range want {
		if got[i].MachineID != w.machine || got[i].SessionID != w.session {
			t.Fatalf("row %d = (%q, %q), want (%q, %q); got pairs=%v",
				i, got[i].MachineID, got[i].SessionID, w.machine, w.session, gotPairs)
		}
	}

	// Explicit membership assertion: the same session id must survive once per machine.
	byKey := map[pair]int{}
	for _, p := range gotPairs {
		byKey[p]++
	}
	if byKey[pair{"machine-a", "shared-sess"}] != 1 {
		t.Fatalf("machine-a shared-sess count = %d, want exactly 1 (archived/kept duplicate)", byKey[pair{"machine-a", "shared-sess"}])
	}
	if byKey[pair{"machine-b", "shared-sess"}] != 1 {
		t.Fatalf("machine-b shared-sess missing or duplicated: %v", byKey)
	}
}

// A machine outside the caller's scope (another manager's, or not among the allowed machines) is never read: neither
// its rows nor its deletion ledger, as before #35646 moved the collection here.
func TestCollectArchiveRowsReadsOnlyMachinesInScope(t *testing.T) {
	read := map[string]int{}
	source := func(machine, owner string) ArchiveSource {
		return ArchiveSource{MachineID: machine, Owner: owner, Rows: func() ([]proto.Session, []proto.Session, func(proto.Session) bool) {
			read[machine]++
			return []proto.Session{{SessionID: machine + "-s", Archived: true}}, nil, func(proto.Session) bool { return false }
		}}
	}
	sources := []ArchiveSource{source("machine-a", "mgr-a"), source("machine-b", "mgr-b"), source("machine-c", "mgr-a")}
	got := CollectArchiveRows(sources, "mgr-a", []string{"machine-a", "machine-b"})
	if len(got) != 1 || got[0].MachineID != "machine-a" {
		t.Fatalf("rows %+v, want machine-a's only", got)
	}
	if read["machine-a"] != 1 || read["machine-b"] != 0 || read["machine-c"] != 0 {
		t.Fatalf("machines read %v, want machine-a once and nothing else", read)
	}
}
