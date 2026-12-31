package sessioncache

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestMergeIncompleteMachineListsPreservesKnownSessionsAndDisjointness(t *testing.T) {
	existing := []proto.Session{
		{SessionID: "s-healthy", Status: proto.StatusUnknown},
		{SessionID: "s-ext", Status: proto.StatusUnknown},
		{SessionID: "s-just-archived", Status: proto.StatusIdle},
	}
	archived := []proto.Session{
		{SessionID: "s-just-archived", Status: proto.StatusIdle, Archived: true},
		{SessionID: "s-restored", Status: proto.StatusIdle, Archived: true},
		{SessionID: "s-old-arch", Status: proto.StatusOffline, Archived: true},
	}
	archivedAt := ArchivedIndex(archived)

	incoming := []proto.Session{
		{SessionID: "s-healthy", Status: proto.StatusIdle},
		{SessionID: "s-new", Status: proto.StatusWorking},
		{SessionID: "s-restored", Status: proto.StatusIdle, Archived: false},
	}
	raws := []string{`{"session_id":"s-healthy"}`, `{"session_id":"s-new"}`, `{"session_id":"s-restored"}`}

	merged, nextRaws, nextArchived, nextArchivedAt := MergeIncompleteMachineLists(incoming, raws, existing, archived, archivedAt)

	if nextRaws != nil {
		t.Fatalf("expected raws cleared when existing rows were retained, got %v", nextRaws)
	}
	gotIDs := make([]string, 0, len(merged))
	gotStatus := map[string]string{}
	for _, s := range merged {
		gotIDs = append(gotIDs, s.SessionID)
		gotStatus[s.SessionID] = s.Status
	}
	wantIDs := []string{"s-healthy", "s-new", "s-restored", "s-ext"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("merged IDs = %v, want %v", gotIDs, wantIDs)
	}
	if gotStatus["s-healthy"] != proto.StatusIdle || gotStatus["s-new"] != proto.StatusWorking || gotStatus["s-ext"] != proto.StatusUnknown {
		t.Fatalf("unexpected merged statuses: %v", gotStatus)
	}
	if _, stillArchived := nextArchivedAt["s-restored"]; stillArchived {
		t.Fatal("restored live session remained in archivedAt")
	}
	if _, ok := nextArchivedAt["s-just-archived"]; !ok {
		t.Fatal("archived session missing from archivedAt")
	}
	if _, ok := nextArchivedAt["s-old-arch"]; !ok {
		t.Fatal("unlisted archived session evicted from archivedAt")
	}
	if len(nextArchived) != 2 {
		t.Fatalf("nextArchived len = %d, want 2", len(nextArchived))
	}
}

func TestMergeIncompleteArchivedPreservesUnlistedArchivedRows(t *testing.T) {
	existing := []proto.Session{
		{SessionID: "a1", Status: proto.StatusUnknown, Archived: true},
		{SessionID: "a2", Status: proto.StatusUnknown, Archived: true},
	}
	incoming := []proto.Session{
		{SessionID: "a1", Status: proto.StatusOffline, Archived: true},
		{SessionID: "a3", Status: proto.StatusOffline, Archived: true},
	}
	merged := MergeIncompleteArchived(incoming, existing)
	got := make(map[string]string, len(merged))
	for _, s := range merged {
		got[s.SessionID] = s.Status
	}
	if len(merged) != 3 || got["a1"] != proto.StatusOffline || got["a2"] != proto.StatusUnknown || got["a3"] != proto.StatusOffline {
		t.Fatalf("merged archived = %+v", merged)
	}
}

// The bytes of a delayed list, without those of the sessions deleted since: "" for an id given twice, none for a deleted
// one, however often it is named, and nothing at all when the bytes are not the list's.
func TestLiveRawsByID(t *testing.T) {
	list := []proto.Session{{SessionID: "a"}, {SessionID: "gone"}, {SessionID: "b"}, {SessionID: "b"}, {SessionID: "gone"}, {SessionID: "c"}}
	raws := []string{"raw a", "private words", "raw b", "raw b again", "private words again", "raw c"}
	gone := map[string]proto.Session{"gone": {SessionID: "gone"}, "unlisted": {SessionID: "unlisted"}}
	for _, tc := range []struct {
		name    string
		list    []proto.Session
		raws    []string
		deleted map[string]proto.Session
		want    map[string]string
	}{
		{"none deleted", list[:3], raws[:3], nil, map[string]string{"a": "raw a", "gone": "private words", "b": "raw b"}},
		{"named once", list[:3], raws[:3], gone, map[string]string{"a": "raw a", "b": "raw b"}},
		{"named twice", list, raws, gone, map[string]string{"a": "raw a", "b": "", "c": "raw c"}},
		{"not listed", list[2:3], raws[2:3], gone, map[string]string{"b": "raw b"}},
		{"all deleted", list[1:2], raws[1:2], gone, map[string]string{}},
		{"bytes unknown", list, nil, gone, nil},
		{"bytes of a shorter list", list, raws[:5], gone, nil},
		{"bytes of a longer list", list[:1], raws[:3], gone, nil}, // by as many as are deleted
		{"no list", nil, nil, gone, nil},
	} {
		wasList, wasRaws, wasDeleted := slices.Clone(tc.list), slices.Clone(tc.raws), maps.Clone(tc.deleted)
		if got := LiveRawsByID(tc.list, tc.raws, tc.deleted); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if !reflect.DeepEqual(tc.list, wasList) || !slices.Equal(tc.raws, wasRaws) || !reflect.DeepEqual(tc.deleted, wasDeleted) {
			t.Errorf("%s: what it was given has changed", tc.name)
		}
	}
}

// Lists taken one after another while sessions are deleted, each naming deleted ones live with their bytes: the rows
// encoded with LiveRawsByID, tombstones laid over the list, are those of an encoding without bytes; a deleted session
// has none in the index, an unchanged one is the same slice again.
func TestRapidLiveRawsByIDEncodesTombstones(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var book KeptBook
		deleted := map[string]proto.Session{}
		last := map[string]SentRow{} // by id, with the bytes it was encoded from
		lastRaw := map[string]string{}
		for step := range rapid.IntRange(1, 12).Draw(rt, "steps") {
			if rapid.IntRange(0, 2).Draw(rt, "delete") == 0 {
				id := fmt.Sprintf("s%d", rapid.IntRange(0, 7).Draw(rt, "deleted"))
				row := proto.Session{SessionID: id, Title: "deleted"}
				row.SetDeleted(true)
				deleted[id] = row
			}
			var list, shown []proto.Session
			var raws []string
			times := map[string]int{}
			for range rapid.IntRange(1, 10).Draw(rt, "rows") {
				s := proto.Session{SessionID: fmt.Sprintf("s%d", rapid.IntRange(0, 7).Draw(rt, "id")), LastText: fmt.Sprintf("words %d", rapid.IntRange(0, 1).Draw(rt, "text"))}
				raw, err := json.Marshal(s)
				if err != nil {
					rt.Fatal(err)
				}
				list, raws = append(list, s), append(raws, string(raw))
				times[s.SessionID]++
				if row, ok := deleted[s.SessionID]; ok {
					s = row
				}
				shown = append(shown, s)
			}
			byID := LiveRawsByID(list, raws, deleted)
			for i, s := range list {
				raw, has := byID[s.SessionID]
				if _, gone := deleted[s.SessionID]; has == gone {
					rt.Fatalf("step %d: %s deleted %v, in the index %v", step, s.SessionID, gone, has)
				} else if want := raws[i]; has && raw != want && times[s.SessionID] == 1 || times[s.SessionID] > 1 && raw != "" {
					rt.Fatalf("step %d: %s has bytes %q", step, s.SessionID, raw)
				}
			}
			got := book.Encode(shown, "m", byID)
			if want := EncodeStamped(shown, "m"); !SameRows(got, want) {
				rt.Fatalf("step %d: encoded %+v, want %+v", step, got, want)
			}
			for _, sent := range got {
				raw := byID[sent.ID]
				if raw == "" {
					continue
				}
				if was, ok := last[sent.ID]; ok && lastRaw[sent.ID] == raw && &was.Raw[0] != &sent.Raw[0] {
					rt.Fatalf("step %d: %s encoded again from the same bytes", step, sent.ID)
				}
				last[sent.ID], lastRaw[sent.ID] = sent, raw
			}
		}
	})
}

// The book lets go of the rows LiveRawsByID does not name once they are many: those of deleted sessions among them.
func TestKeptBookDropsDeletedRows(t *testing.T) {
	var book KeptBook
	var list []proto.Session
	var raws []string
	for i := range 40 {
		list, raws = append(list, proto.Session{SessionID: fmt.Sprintf("s%02d", i)}), append(raws, fmt.Sprintf("raw %d", i))
	}
	book.Encode(list, "m", LiveRawsByID(list, raws, nil))
	deleted := map[string]proto.Session{}
	for _, s := range list[:20] {
		deleted[s.SessionID] = s
	}
	book.Encode(list, "m", LiveRawsByID(list, raws, deleted))
	if _, kept := book.rows["s00"]; kept || len(book.rows) != 20 {
		t.Errorf("the book keeps %d rows, of a deleted session %v", len(book.rows), kept)
	}
}

func TestFleetListTakeIncompleteClearsPatchBase(t *testing.T) {
	epoch := new(byte)
	var fl FleetList
	complete := assistantwire.FleetSessions{
		MachineID: "box",
		Sessions:  []proto.Session{{SessionID: "s1"}},
	}
	fl.Take(epoch, complete, []string{`{"session_id":"s1"}`}, 0)
	base0 := 0
	if full, _, _ := fl.Apply(epoch, assistantwire.FleetSessionsPatch{
		MachineID: "box",
		Base:      &base0,
		Rows:      map[wireids.SessionID]assistantwire.FleetSessionRow{"s1": assistantwire.FleetSessionRow(`{"session_id":"s1","title":"x"}`)},
	}, 1<<20); full == nil {
		t.Fatal("complete base should accept patch")
	}

	incomplete := assistantwire.FleetSessions{
		MachineID:  "box",
		Sessions:   []proto.Session{{SessionID: "s1"}},
		Incomplete: true,
	}
	fl.Take(epoch, incomplete, []string{`{"session_id":"s1"}`}, 0)
	if full, _, _ := fl.Apply(epoch, assistantwire.FleetSessionsPatch{
		MachineID: "box",
		Base:      &base0,
		Rows:      map[wireids.SessionID]assistantwire.FleetSessionRow{"s1": assistantwire.FleetSessionRow(`{"session_id":"s1","title":"y"}`)},
	}, 1<<20); full != nil {
		t.Fatal("incomplete snapshot must not establish a patch base")
	}
}

func TestRapidMergeIncompleteMachineListsInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		pool := []string{"s0", "s1", "s2", "s3", "s4", "s5", "s6", "s7"}
		statuses := []string{proto.StatusWorking, proto.StatusIdle, proto.StatusDone, proto.StatusUnknown, proto.StatusOffline}

		drawUnique := func(label string, archivedFlag bool) []proto.Session {
			n := rapid.IntRange(0, len(pool)).Draw(rt, label+"_n")
			used := map[string]bool{}
			out := make([]proto.Session, 0, n)
			for i := 0; i < n; i++ {
				id := pool[rapid.IntRange(0, len(pool)-1).Draw(rt, fmt.Sprintf("%s_id_%d", label, i))]
				if used[id] {
					continue
				}
				used[id] = true
				st := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, fmt.Sprintf("%s_st_%d", label, i))]
				s := proto.Session{MachineID: "m", SessionID: id, Status: st, Archived: archivedFlag}
				if !archivedFlag && rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("%s_del_%d", label, i)) == 0 {
					s.SetDeleted(true)
				}
				out = append(out, s)
			}
			return out
		}

		existing := drawUnique("existing", false)
		archived := drawUnique("archived", true)
		incoming := drawUnique("incoming", false)
		archivedAt := ArchivedIndex(archived)
		raws := make([]string, len(incoming))
		for i, s := range incoming {
			raws[i] = fmt.Sprintf(`{"session_id":%q}`, s.SessionID)
		}

		merged, nextRaws, nextArchived, nextArchivedAt := MergeIncompleteMachineLists(incoming, raws, existing, archived, archivedAt)

		// 1. No duplicate session IDs in merged or nextArchived.
		mergedByID := make(map[string]proto.Session, len(merged))
		for _, s := range merged {
			if _, dup := mergedByID[s.SessionID]; dup {
				rt.Fatalf("duplicate session ID %q in merged list", s.SessionID)
			}
			mergedByID[s.SessionID] = s
		}
		archByID := make(map[string]proto.Session, len(nextArchived))
		for i, s := range nextArchived {
			if _, dup := archByID[s.SessionID]; dup {
				rt.Fatalf("duplicate session ID %q in archived list", s.SessionID)
			}
			archByID[s.SessionID] = s
			if nextArchivedAt[s.SessionID] != i {
				rt.Fatalf("archivedAt mismatch for %q: got %d want %d", s.SessionID, nextArchivedAt[s.SessionID], i)
			}
		}

		// 2. Every incoming row is present with exact incoming values.
		for _, s := range incoming {
			got, ok := mergedByID[s.SessionID]
			if !ok {
				rt.Fatalf("incoming session %q missing from merged", s.SessionID)
			}
			if got.Status != s.Status || got.IsDeleted() != s.IsDeleted() {
				rt.Fatalf("incoming session %q altered: got %+v want %+v", s.SessionID, got, s)
			}
			if (!s.Archived || s.IsDeleted()) && nextArchivedAt != nil {
				if _, stillArch := nextArchivedAt[s.SessionID]; stillArch {
					rt.Fatalf("incoming unarchived/deleted session %q remained in archived", s.SessionID)
				}
			}
		}

		// 3. Every non-deleted existing row absent from incoming and not archived is preserved.
		retainedCount := 0
		inByID := make(map[string]bool, len(incoming))
		for _, s := range incoming {
			inByID[s.SessionID] = true
		}
		for _, old := range existing {
			if old.IsDeleted() {
				continue
			}
			if inByID[old.SessionID] {
				continue
			}
			if _, isArch := nextArchivedAt[old.SessionID]; isArch {
				if _, inLive := mergedByID[old.SessionID]; inLive {
					rt.Fatalf("archived existing session %q leaked into live merged list", old.SessionID)
				}
				continue
			}
			retainedCount++
			got, ok := mergedByID[old.SessionID]
			if !ok {
				rt.Fatalf("existing session %q evicted by incomplete merge", old.SessionID)
			}
			if got.Status != old.Status {
				rt.Fatalf("retained session %q status changed: %q -> %q", old.SessionID, old.Status, got.Status)
			}
		}

		// 4. Raws cleared iff rows were retained.
		if retainedCount > 0 && nextRaws != nil {
			rt.Fatalf("raws must be cleared when %d rows were retained", retainedCount)
		}
		if retainedCount == 0 && len(nextRaws) != len(raws) {
			rt.Fatalf("raws unexpectedly changed when no rows retained: %d -> %d", len(raws), len(nextRaws))
		}
	})
}

func TestMergeIncompleteMetadataPreservesRetainedMutedAndSpaces(t *testing.T) {
	// Incoming partial snapshot has s-healthy (unmuted, updated space key) and s-new (newly muted, new space).
	// Retained omitted rows keep:
	// - s-ext (muted, sole agent in w-ext, pinned later)
	// - org/sub/s-slash (sole agent in w-slash, pinned with slash-bearing ID)
	// - s-multi-a (pinned) + s-multi-b (unpinned) both in w-multi -> w-multi stays
	// - s-wk (WorkspaceID fallback wk-ext), s-loose (no space "")
	// - s-folded (folded under running s-healthy on m1 -> does not keep w-folded alive)
	// - s-worker (folded as worker under s-healthy -> keeps w-worker alive)
	// - s-stopped (offline), s-asst (assistant), s-hidden (hidden), s-del (deleted) -> none keep spaces alive
	incoming := []proto.Session{
		{MachineID: "m1", SessionID: "s-healthy", SpaceID: "w-shared", State: proto.StateWorking},
		{MachineID: "m1", SessionID: "s-new", SpaceID: "w-new", State: proto.StateNeedsYou},
	}
	deleted := proto.Session{MachineID: "m1", SessionID: "s-del", SpaceID: "w-del", State: proto.StateIdle}
	deleted.SetDeleted(true)
	hidden := proto.Session{MachineID: "m1", SessionID: "s-hidden", SpaceID: "w-hidden", State: proto.StateIdle}
	hidden.SetHiddenByDirectory(true)
	folded := proto.Session{MachineID: "m1", SessionID: "s-folded", SpaceID: "w-folded", State: proto.StateIdle}
	folded.SetFold("s-healthy", "", "", nil)
	worker := proto.Session{MachineID: "m1", SessionID: "s-worker", SpaceID: "w-worker", State: proto.StateIdle}
	worker.SetFold("s-healthy", proto.FoldedAsWorker, "", nil)

	kept := []proto.Session{
		incoming[0],
		incoming[1],
		{MachineID: "m1", SessionID: "s-ext", SpaceID: "w-ext", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "org/sub/s-slash", SpaceID: "w-slash", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "s-multi-a", SpaceID: "w-multi", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "s-multi-b", SpaceID: "w-multi", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "s-wk", WorkspaceID: "wk-ext", State: proto.StateIdle, Status: proto.StatusUnknown},
		{MachineID: "m1", SessionID: "s-loose", State: proto.StateIdle, Status: proto.StatusUnknown},
		folded,
		worker,
		{MachineID: "m1", SessionID: "s-stopped", SpaceID: "w-stopped", State: proto.StateOffline},
		{MachineID: "m1", SessionID: "s-asst", SpaceID: "w-asst", Assistant: true, State: proto.StateIdle},
		hidden,
		deleted,
	}

	prevMuted := []string{"s-healthy", "s-ext", "org/sub/s-slash", "s-archived", "s-del"}
	incomingMuted := []string{"s-new"}

	prevSpaces := []assistantwire.FleetSpace{
		{Group: "w-shared", Key: "05"},
		{Group: "w-ext", Key: "01"},
		{Group: "w-slash", Key: "01b"},
		{Group: "w-multi", Key: "02b"},
		{Group: "w-worker", Key: "02c"},
		{Group: "w-folded", Key: "02d"},
		{Group: "wk-ext", Key: "03"},
		{Group: "", Key: "04"},
		{Group: "w-stopped", Key: "02"},
		{Group: "w-asst", Key: "02"},
		{Group: "w-hidden", Key: "02"},
		{Group: "w-del", Key: "02"},
		{Group: "w-archived", Key: "02"},
	}
	incomingSpaces := []assistantwire.FleetSpace{
		{Group: "w-new", Key: "00"},
		{Group: "w-shared", Key: "02"},
	}

	// Pin org/sub/s-slash, one of w-multi's two agents (s-multi-a), and a decoy on another machine (m2/s-ext).
	pinned := []string{"m1/org/sub/s-slash", "m1/s-multi-a", "m2/s-ext"}
	var retained RetainedSpaces
	mutedByMachine := map[string][]string{"m1": prevMuted}
	spacesByMachine := map[string][]assistantwire.FleetSpace{"m1": prevSpaces}

	var changed bool
	mutedByMachine, spacesByMachine, changed = KeepFleetMetadata(
		&retained, mutedByMachine, spacesByMachine, "m1", incoming, kept, incomingMuted, incomingSpaces, pinned, true,
	)
	if !changed {
		t.Fatal("expected space order change on partial merge with new space and pinned exclusion")
	}
	// Pinning org/sub/s-slash excludes w-slash from spaces, while keeping org/sub/s-slash muted.
	if got := mutedByMachine["m1"]; !slices.Equal(got, []string{"s-new", "s-ext", "org/sub/s-slash"}) {
		t.Fatalf("merged muted = %v, want [s-new s-ext org/sub/s-slash]", got)
	}
	wantSpaces := []assistantwire.FleetSpace{
		{Group: "w-new", Key: "00"},
		{Group: "w-ext", Key: "01"},
		{Group: "w-shared", Key: "02"},
		{Group: "w-multi", Key: "02b"},
		{Group: "w-worker", Key: "02c"},
		{Group: "wk-ext", Key: "03"},
		{Group: "", Key: "04"},
	}
	if got := spacesByMachine["m1"]; !slices.Equal(got, wantSpaces) {
		t.Fatalf("merged spaces = %+v, want %+v", got, wantSpaces)
	}

	// Repeating the same partial snapshot keeps metadata stable and reports changed=false.
	mutedByMachine, spacesByMachine, changed = KeepFleetMetadata(
		&retained, mutedByMachine, spacesByMachine, "m1", incoming, kept, incomingMuted, incomingSpaces, pinned, true,
	)
	if changed {
		t.Fatal("identical repeated partial snapshot must report changed=false")
	}
	if !slices.Equal(spacesByMachine["m1"], wantSpaces) {
		t.Fatalf("repeated partial snapshot drifted: %+v", spacesByMachine["m1"])
	}

	// Pinning s-ext and s-multi-b via ReconcilePins immediately drops w-ext and w-multi without a new fleet.sessions.
	if !retained.ReconcilePins(spacesByMachine, []string{"m1/org/sub/s-slash", "m1/s-ext", "m1/s-multi-a", "m1/s-multi-b"}) {
		t.Fatal("ReconcilePins should report changed=true when sole retained agents are pinned")
	}
	wantAfterPin := []assistantwire.FleetSpace{
		{Group: "w-new", Key: "00"},
		{Group: "w-shared", Key: "02"},
		{Group: "w-worker", Key: "02c"},
		{Group: "wk-ext", Key: "03"},
		{Group: "", Key: "04"},
	}
	if got := spacesByMachine["m1"]; !slices.Equal(got, wantAfterPin) {
		t.Fatalf("spaces after ReconcilePins pin = %+v, want %+v", got, wantAfterPin)
	}
	if retained.ReconcilePins(spacesByMachine, []string{"m1/org/sub/s-slash", "m1/s-ext", "m1/s-multi-a", "m1/s-multi-b"}) {
		t.Fatal("unchanged ReconcilePins must report changed=false")
	}

	// Unpinning s-ext and org/sub/s-slash while still partial restores both spaces with their original keys.
	if !retained.ReconcilePins(spacesByMachine, []string{"m1/s-multi-a", "m1/s-multi-b"}) {
		t.Fatal("ReconcilePins should report changed=true when unpinning restores spaces")
	}
	wantAfterUnpin := []assistantwire.FleetSpace{
		{Group: "w-new", Key: "00"},
		{Group: "w-ext", Key: "01"},
		{Group: "w-slash", Key: "01b"},
		{Group: "w-shared", Key: "02"},
		{Group: "w-worker", Key: "02c"},
		{Group: "wk-ext", Key: "03"},
		{Group: "", Key: "04"},
	}
	if got := spacesByMachine["m1"]; !slices.Equal(got, wantAfterUnpin) {
		t.Fatalf("spaces after ReconcilePins unpin = %+v, want %+v", got, wantAfterUnpin)
	}

	// Complete snapshot converges directly to incoming values and clears retained pin tracking.
	mutedByMachine, spacesByMachine, changed = KeepFleetMetadata(
		&retained, mutedByMachine, spacesByMachine, "m1", incoming, incoming, incomingMuted, incomingSpaces, nil, false,
	)
	if !changed {
		t.Fatal("complete convergence dropping retained spaces should report changed=true")
	}
	if !slices.Equal(mutedByMachine["m1"], incomingMuted) || !slices.Equal(spacesByMachine["m1"], incomingSpaces) {
		t.Fatalf("complete convergence mismatch: muted=%v spaces=%+v", mutedByMachine["m1"], spacesByMachine["m1"])
	}
	if retained.ReconcilePins(spacesByMachine, []string{"m1/s-ext"}) {
		t.Fatal("ReconcilePins must not alter spaces after a complete snapshot")
	}
}

func TestRapidMergeIncompleteMetadataInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		idPool := []string{"s0", "s1", "s2", "org/s3", "s4", "s5"}
		groupPool := []string{"", "w0", "w1", "w2", "w3"}
		states := []string{proto.StateWorking, proto.StateIdle, proto.StateNeedsYou, proto.StateOffline}

		drawSessions := func(label string, archivedFlag bool) []proto.Session {
			n := rapid.IntRange(0, len(idPool)).Draw(rt, label+"_n")
			used := map[string]bool{}
			out := make([]proto.Session, 0, n)
			for i := 0; i < n; i++ {
				id := idPool[rapid.IntRange(0, len(idPool)-1).Draw(rt, fmt.Sprintf("%s_id_%d", label, i))]
				if used[id] {
					continue
				}
				used[id] = true
				grp := groupPool[rapid.IntRange(0, len(groupPool)-1).Draw(rt, fmt.Sprintf("%s_grp_%d", label, i))]
				useWorkspace := rapid.Bool().Draw(rt, fmt.Sprintf("%s_ws_%d", label, i))
				st := states[rapid.IntRange(0, len(states)-1).Draw(rt, fmt.Sprintf("%s_st_%d", label, i))]
				row := proto.Session{
					MachineID: "m1",
					SessionID: id,
					State:     st,
					Archived:  archivedFlag,
					Assistant: !archivedFlag && rapid.IntRange(0, 7).Draw(rt, fmt.Sprintf("%s_asst_%d", label, i)) == 0,
				}
				if useWorkspace {
					row.WorkspaceID = grp
				} else {
					row.SpaceID = grp
				}
				if !archivedFlag && rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("%s_del_%d", label, i)) == 0 {
					row.SetDeleted(true)
				}
				if !archivedFlag && rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("%s_hid_%d", label, i)) == 0 {
					row.SetHiddenByDirectory(true)
				}
				if !archivedFlag && rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("%s_fold_%d", label, i)) == 0 {
					parent := idPool[rapid.IntRange(0, len(idPool)-1).Draw(rt, fmt.Sprintf("%s_parent_%d", label, i))]
					if parent != id {
						as := ""
						if rapid.Bool().Draw(rt, fmt.Sprintf("%s_worker_%d", label, i)) {
							as = proto.FoldedAsWorker
						}
						row.SetFold(parent, as, "", nil)
					}
				}
				out = append(out, row)
			}
			return out
		}

		drawMuted := func(label string) []string {
			var out []string
			for _, id := range idPool {
				if rapid.Bool().Draw(rt, label+"_"+id) {
					out = append(out, id)
				}
			}
			return out
		}

		drawPins := func(label string) []string {
			var out []string
			for _, id := range idPool {
				if rapid.Bool().Draw(rt, label+"_m1_"+id) {
					out = append(out, "m1/"+id)
				}
				if rapid.IntRange(0, 4).Draw(rt, label+"_m2_"+id) == 0 {
					out = append(out, "m2/"+id)
				}
			}
			return out
		}

		drawSpaces := func(label string) []assistantwire.FleetSpace {
			var out []assistantwire.FleetSpace
			for _, g := range groupPool {
				if rapid.Bool().Draw(rt, label+"_has_"+g) {
					key := fmt.Sprintf("%02d_%s", rapid.IntRange(0, 9).Draw(rt, label+"_k_"+g), g)
					out = append(out, assistantwire.FleetSpace{Group: g, Key: key})
				}
			}
			slices.SortFunc(out, func(a, b assistantwire.FleetSpace) int {
				return cmp.Or(strings.Compare(a.Key, b.Key), strings.Compare(a.Group, b.Group))
			})
			return out
		}

		existing := drawSessions("existing", false)
		archived := drawSessions("archived", true)
		incoming := drawSessions("incoming", false)
		prevMuted := drawMuted("prevMuted")
		incomingMuted := drawMuted("inMuted")
		prevSpaces := drawSpaces("prevSpaces")
		incomingSpaces := drawSpaces("inSpaces")
		initialPins := drawPins("pins0")

		kept, _, _, _ := MergeIncompleteMachineLists(incoming, nil, existing, archived, ArchivedIndex(archived))
		var retained RetainedSpaces
		mutedMap, spacesMap, _ := KeepFleetMetadata(
			&retained,
			map[string][]string{"m1": prevMuted},
			map[string][]assistantwire.FleetSpace{"m1": prevSpaces},
			"m1", incoming, kept, incomingMuted, incomingSpaces, initialPins, true,
		)

		checkInvariants := func(label string, gotMuted []string, gotSpaces []assistantwire.FleetSpace, pins []string) {
			incomingIDs := map[string]bool{}
			for _, r := range incoming {
				incomingIDs[r.SessionID] = true
			}
			running := map[string]bool{}
			for _, r := range kept {
				if r.State != proto.StateOffline {
					running[r.SessionID] = true
				}
			}
			pinnedSet := map[string]bool{}
			for _, key := range pins {
				if sid, ok := strings.CutPrefix(key, "m1/"); ok && sid != "" {
					pinnedSet[sid] = true
				}
			}
			retainedIDs := map[string]bool{}
			retainedGroups := map[string]bool{}
			for _, r := range kept {
				if r.SessionID == "" || r.IsDeleted() || incomingIDs[r.SessionID] {
					continue
				}
				retainedIDs[r.SessionID] = true
				folded := r.FoldedUnder() != "" && (r.FoldedUnderMachineID() == "" || r.FoldedUnderMachineID() == "m1") &&
					r.FoldedAs() != proto.FoldedAsWorker && running[r.FoldedUnder()]
				if !r.Assistant && !r.Archived && !r.HiddenByDirectory() && r.State != proto.StateOffline && !pinnedSet[r.SessionID] && !folded {
					retainedGroups[cmp.Or(r.SpaceID, r.WorkspaceID)] = true
				}
			}

			// 1. Muted invariants: unique, contains incomingMuted, carries forward all retained omitted IDs (regardless of pins).
			gotMutedSet := map[string]bool{}
			for _, id := range gotMuted {
				if gotMutedSet[id] {
					rt.Fatalf("%s: duplicate muted session %q in %v", label, id, gotMuted)
				}
				gotMutedSet[id] = true
			}
			inMutedSet := map[string]bool{}
			for _, id := range incomingMuted {
				inMutedSet[id] = true
				if !gotMutedSet[id] {
					rt.Fatalf("%s: incoming muted %q missing from %v", label, id, gotMuted)
				}
			}
			prevMutedSet := map[string]bool{}
			for _, id := range prevMuted {
				prevMutedSet[id] = true
				if retainedIDs[id] && !gotMutedSet[id] {
					rt.Fatalf("%s: retained muted %q dropped from %v", label, id, gotMuted)
				}
				if !retainedIDs[id] && !inMutedSet[id] && gotMutedSet[id] {
					rt.Fatalf("%s: non-retained session %q carried forward into %v", label, id, gotMuted)
				}
			}
			for id := range gotMutedSet {
				if !inMutedSet[id] && !(prevMutedSet[id] && retainedIDs[id]) {
					rt.Fatalf("%s: unexpected muted session %q in %v", label, id, gotMuted)
				}
			}

			// 2. Space invariants: unique groups, incoming keys win, only retained unpinned eligible spaces carried forward.
			gotSpaceByGroup := map[string]string{}
			for _, sp := range gotSpaces {
				if _, dup := gotSpaceByGroup[sp.Group]; dup {
					rt.Fatalf("%s: duplicate space group %q in %+v", label, sp.Group, gotSpaces)
				}
				gotSpaceByGroup[sp.Group] = sp.Key
			}
			inSpaceByGroup := map[string]string{}
			for _, sp := range incomingSpaces {
				inSpaceByGroup[sp.Group] = sp.Key
				if gotKey, ok := gotSpaceByGroup[sp.Group]; !ok || gotKey != sp.Key {
					rt.Fatalf("%s: incoming space %+v not preserved: got ok=%v key=%q", label, sp, ok, gotKey)
				}
			}
			prevSpaceByGroup := map[string]string{}
			for _, sp := range prevSpaces {
				prevSpaceByGroup[sp.Group] = sp.Key
				if _, inIncoming := inSpaceByGroup[sp.Group]; inIncoming {
					continue
				}
				if retainedGroups[sp.Group] {
					if gotKey, ok := gotSpaceByGroup[sp.Group]; !ok || gotKey != sp.Key {
						rt.Fatalf("%s: retained eligible space %+v dropped or altered: ok=%v key=%q", label, sp, ok, gotKey)
					}
				} else if _, ok := gotSpaceByGroup[sp.Group]; ok {
					rt.Fatalf("%s: ineligible/pinned space %+v carried forward into %+v", label, sp, gotSpaces)
				}
			}
			for g := range gotSpaceByGroup {
				if _, ok := inSpaceByGroup[g]; !ok {
					if _, prevOK := prevSpaceByGroup[g]; !prevOK || !retainedGroups[g] {
						rt.Fatalf("%s: unexpected space group %q in %+v", label, g, gotSpaces)
					}
				}
			}
			ordered := OrderSpaces(CollectSpaces(map[string][]assistantwire.FleetSpace{"m1": gotSpaces}), func(mid string) bool { return mid == "m1" })
			if len(ordered) != len(gotSpaces) {
				rt.Fatalf("%s: OrderSpaces len=%d != gotSpaces len=%d", label, len(ordered), len(gotSpaces))
			}
		}

		checkInvariants("initial", mutedMap["m1"], spacesMap["m1"], initialPins)

		// Exercise dynamic pin/unpin transitions while staying incomplete.
		for step := range 3 {
			nextPins := drawPins(fmt.Sprintf("pins_%d", step+1))
			before := slices.Clone(spacesMap["m1"])
			changed := retained.ReconcilePins(spacesMap, nextPins)
			if changed != !slices.Equal(before, spacesMap["m1"]) {
				rt.Fatalf("step %d: ReconcilePins changed=%v disagrees with slice diff (%+v -> %+v)", step, changed, before, spacesMap["m1"])
			}
			checkInvariants(fmt.Sprintf("reconcile_%d", step), mutedMap["m1"], spacesMap["m1"], nextPins)
		}

		// Complete snapshot always converges directly to incoming metadata and clears retained tracking.
		mutedMap, spacesMap, _ = KeepFleetMetadata(&retained, mutedMap, spacesMap, "m1", incoming, incoming, incomingMuted, incomingSpaces, nil, false)
		if !slices.Equal(mutedMap["m1"], incomingMuted) || !slices.Equal(spacesMap["m1"], incomingSpaces) {
			rt.Fatalf("complete snapshot did not converge metadata: muted=%v spaces=%+v", mutedMap["m1"], spacesMap["m1"])
		}
		if retained.ReconcilePins(spacesMap, initialPins) {
			rt.Fatal("ReconcilePins mutated spaces after complete convergence")
		}
	})
}
