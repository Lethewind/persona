package handover_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sessionhost"
	"github.com/nwverse/persona/server/internal/sessionhost/handover"
)

func findHosted(list []sessionhost.Hosted, conv sessionhost.ConvID, companion bool) (sessionhost.Hosted, bool) {
	i := slices.IndexFunc(list, func(h sessionhost.Hosted) bool {
		return h.Conv == conv && h.Companion == companion
	})
	if i < 0 {
		return sessionhost.Hosted{}, false
	}
	return list[i], true
}

func TestReservedDoesNotRevertNewerProcessIdentityFromUnsaved(t *testing.T) {
	t.Run("higher_outseq_and_restarted_pids", func(t *testing.T) {
		dir := t.TempDir()
		st := handover.NewStore(dir)

		gen1, err := st.Write(snapshotAt(1))
		if err != nil {
			t.Fatal(err)
		}

		newer := gen1
		newer.CreatedAt = gen1.CreatedAt.Add(time.Second)

		c1New := gen1.Entries[0]
		c1New.HostPID = 200
		c1New.HostStart = "h200"
		c1New.ChildPID = 201
		c1New.ChildStart = "c201"
		c1New.OutSeq = 99
		c1New.InSeq = 11
		c1New.AdapterBlob = []byte(`{"updated":true}`)

		c3New := sessionhost.Hosted{
			Conv:       "c3",
			Runtime:    "claude",
			HostImpl:   sessionhost.ImplNodeRunner,
			HostPID:    202,
			HostStart:  "h202",
			ChildPID:   203,
			ChildStart: "c203",
			OutSeq:     3,
			Phase:      sessionhost.PhaseRunning,
		}

		compNew := gen1.Companions[0]
		compNew.HostPID = 400
		compNew.HostStart = "h400"
		compNew.ChildPID = 401
		compNew.ChildStart = "c401"
		compNew.OutSeq = 15

		// Newer snapshot omits c2 and t1, which are still in gen-1.json.
		newer.Entries = []sessionhost.Hosted{c1New, c3New}
		newer.Companions = []sessionhost.Hosted{compNew}
		unsaved(t, dir, "newer-ids", &newer)

		got, err := st.Reserved(0)
		if err != nil {
			t.Fatalf("Reserved(0) err = %v", err)
		}
		if got.Generation != 1 {
			t.Fatalf("Generation = %d, want 1", got.Generation)
		}
		if got.Digest != got.ComputeDigest() {
			t.Fatalf("Digest mismatch: %s != %s", got.Digest, got.ComputeDigest())
		}
		if len(got.Entries) != 4 || len(got.Companions) != 1 {
			t.Fatalf("got %d entries and %d companions, want 4 and 1", len(got.Entries), len(got.Companions))
		}

		gotC1, ok := findHosted(got.Entries, "c1", false)
		if !ok {
			t.Fatal("c1 missing from Reserved result")
		}
		if gotC1.HostPID != 200 || gotC1.HostStart != "h200" || gotC1.ChildPID != 201 || gotC1.ChildStart != "c201" ||
			gotC1.OutSeq != 99 || gotC1.InSeq != 11 || string(gotC1.AdapterBlob) != `{"updated":true}` {
			t.Fatalf("c1 reverted or altered: %+v, want %+v", gotC1, c1New)
		}
		if _, ok := findHosted(got.Entries, "c2", false); !ok {
			t.Fatal("c2 from gen-1.json was not preserved")
		}
		if _, ok := findHosted(got.Entries, "t1", false); !ok {
			t.Fatal("t1 from gen-1.json was not preserved")
		}
		if _, ok := findHosted(got.Entries, "c3", false); !ok {
			t.Fatal("c3 from unsaved snapshot was not preserved")
		}

		gotComp, ok := findHosted(got.Companions, "agy-1", true)
		if !ok {
			t.Fatal("agy-1 missing from Reserved companions")
		}
		if gotComp.HostPID != 400 || gotComp.HostStart != "h400" || gotComp.ChildPID != 401 || gotComp.ChildStart != "c401" || gotComp.OutSeq != 15 {
			t.Fatalf("agy-1 reverted or altered: %+v, want %+v", gotComp, compNew)
		}

		persisted, err := st.Read(1)
		if err != nil {
			t.Fatalf("Read(1) err = %v", err)
		}
		persistedC1, ok := findHosted(persisted.Entries, "c1", false)
		if !ok || persistedC1.ChildPID != 201 || persistedC1.HostPID != 200 {
			t.Fatalf("persisted gen-1.json did not keep newer identity: %+v", persistedC1)
		}
	})

	t.Run("restarted_process_with_lower_outseq", func(t *testing.T) {
		dir := t.TempDir()
		st := handover.NewStore(dir)

		gen1, err := st.Write(snapshotAt(1))
		if err != nil {
			t.Fatal(err)
		}

		newer := gen1
		newer.CreatedAt = gen1.CreatedAt.Add(time.Second)

		// Process restarted with new PIDs and reset OutSeq (1 < 40).
		c1Restarted := gen1.Entries[0]
		c1Restarted.HostPID = 500
		c1Restarted.HostStart = "h500"
		c1Restarted.ChildPID = 501
		c1Restarted.ChildStart = "c501"
		c1Restarted.OutSeq = 1
		c1Restarted.InSeq = 0

		newer.Entries = []sessionhost.Hosted{c1Restarted}
		newer.Companions = nil
		unsaved(t, dir, "restarted", &newer)

		got, err := st.Reserved(0)
		if err != nil {
			t.Fatalf("Reserved(0) err = %v", err)
		}
		gotC1, ok := findHosted(got.Entries, "c1", false)
		if !ok {
			t.Fatal("c1 missing")
		}
		if gotC1.HostPID != 500 || gotC1.ChildPID != 501 || gotC1.OutSeq != 1 {
			t.Fatalf("c1 reverted to older generation: %+v", gotC1)
		}
	})

	t.Run("coordinator_reattaches_newer_pid_after_reserved", func(t *testing.T) {
		dir := t.TempDir()
		st := handover.NewStore(dir)

		stdio := newFakeHost(sessionhost.KindStdio, sessionhost.ImplNodeRunner, 100)
		stdio.add("conv-a", "claude", false)

		listed, err := stdio.List(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		// Write gen-1.json with stale PIDs for conv-a.
		stale := listed[0]
		stale.HostPID = 10
		stale.HostStart = "stale-host"
		stale.ChildPID = 11
		stale.ChildStart = "stale-child"
		stale.OutSeq = 1
		gen1, err := st.Write(sessionhost.Snapshot{
			Update:     "u-1",
			Generation: 1,
			CreatedAt:  clock,
			Entries:    []sessionhost.Hosted{stale},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Retain newer unsaved copy matching the live host's PIDs.
		liveSnap := gen1
		liveSnap.CreatedAt = clock.Add(time.Second)
		liveSnap.Entries = []sessionhost.Hosted{listed[0]}
		unsaved(t, dir, "live", &liveSnap)

		if _, err := st.Reserved(0); err != nil {
			t.Fatalf("Reserved(0) err = %v", err)
		}

		c, err := handover.New(st, []sessionhost.Host{stdio}, &fakeSpawner{}, &fakeLocker{})
		if err != nil {
			t.Fatal(err)
		}
		report, attached, err := c.TakeBack(context.Background(), 1)
		if err != nil || report.Reattached != 1 || len(attached) != 1 {
			t.Fatalf("TakeBack failed with reserved newer identity: report=%+v len=%d err=%v", report, len(attached), err)
		}
	})
}

func TestMergeRecordsAndReservedDistinctCompanionWithSameConv(t *testing.T) {
	t.Run("merge_records_keys_by_conv_and_companion", func(t *testing.T) {
		st := handover.NewStore(t.TempDir())
		snap := sessionhost.Snapshot{
			Update:     "u-shared",
			Generation: 1,
			CreatedAt:  clock,
			Entries: []sessionhost.Hosted{
				{
					Conv: "shared", Runtime: "claude", HostImpl: sessionhost.ImplNodeRunner,
					HostPID: 10, HostStart: "h10", ChildPID: 11, ChildStart: "c11",
					OutSeq: 5, Phase: sessionhost.PhaseRunning, Companion: false,
				},
			},
			Companions: []sessionhost.Hosted{
				{
					Conv: "shared", Runtime: "agy", HostImpl: sessionhost.ImplNodeRunner,
					HostPID: 20, HostStart: "h20", ChildPID: 21, ChildStart: "c21",
					OutSeq: 8, Phase: sessionhost.PhaseRunning, Companion: true,
				},
			},
		}

		// Older OutSeq with identical PIDs does not overwrite; updated companion and session update independently.
		staleSession := snap.Entries[0]
		staleSession.OutSeq = 2

		updatedCompanion := snap.Companions[0]
		updatedCompanion.ChildPID = 222
		updatedCompanion.ChildStart = "c222"
		updatedCompanion.OutSeq = 9

		merged, err := st.MergeRecords(snap, []sessionhost.Hosted{staleSession}, []sessionhost.Hosted{updatedCompanion})
		if err != nil {
			t.Fatalf("MergeRecords err = %v", err)
		}
		sess, ok := findHosted(merged.Entries, "shared", false)
		if !ok || sess.ChildPID != 11 || sess.OutSeq != 5 {
			t.Fatalf("session unexpectedly modified: %+v", sess)
		}
		comp, ok := findHosted(merged.Companions, "shared", true)
		if !ok || comp.ChildPID != 222 || comp.OutSeq != 9 {
			t.Fatalf("companion not updated independently: %+v", comp)
		}

		// Now update the non-companion session without touching the companion.
		updatedSession := sess
		updatedSession.HostPID = 110
		updatedSession.HostStart = "h110"
		updatedSession.ChildPID = 111
		updatedSession.ChildStart = "c111"
		updatedSession.OutSeq = 12

		merged2, err := st.MergeRecords(merged, []sessionhost.Hosted{updatedSession}, nil)
		if err != nil {
			t.Fatalf("MergeRecords second pass err = %v", err)
		}
		sess2, ok := findHosted(merged2.Entries, "shared", false)
		if !ok || sess2.ChildPID != 111 || sess2.HostPID != 110 {
			t.Fatalf("session not updated: %+v", sess2)
		}
		comp2, ok := findHosted(merged2.Companions, "shared", true)
		if !ok || comp2.ChildPID != 222 || comp2.OutSeq != 9 {
			t.Fatalf("companion collided with session update: %+v", comp2)
		}
	})

	t.Run("reserved_keys_by_conv_and_companion", func(t *testing.T) {
		dir := t.TempDir()
		st := handover.NewStore(dir)
		base := sessionhost.Snapshot{
			Update:     "u-shared",
			Generation: 1,
			CreatedAt:  clock,
			Entries: []sessionhost.Hosted{
				{
					Conv: "shared", Runtime: "claude", HostImpl: sessionhost.ImplNodeRunner,
					HostPID: 10, HostStart: "h10", ChildPID: 11, ChildStart: "c11",
					OutSeq: 5, Phase: sessionhost.PhaseRunning, Companion: false,
				},
			},
			Companions: []sessionhost.Hosted{
				{
					Conv: "shared", Runtime: "agy", HostImpl: sessionhost.ImplNodeRunner,
					HostPID: 20, HostStart: "h20", ChildPID: 21, ChildStart: "c21",
					OutSeq: 8, Phase: sessionhost.PhaseRunning, Companion: true,
				},
			},
		}
		if _, err := st.Write(base); err != nil {
			t.Fatal(err)
		}

		// Newer unsaved updates the non-companion "shared" and omits the companion "shared".
		newer := base
		newer.CreatedAt = clock.Add(time.Second)
		updatedSess := base.Entries[0]
		updatedSess.HostPID = 110
		updatedSess.HostStart = "h110"
		updatedSess.ChildPID = 111
		updatedSess.ChildStart = "c111"
		updatedSess.OutSeq = 12
		newer.Entries = []sessionhost.Hosted{updatedSess}
		newer.Companions = nil
		unsaved(t, dir, "shared", &newer)

		got, err := st.Reserved(0)
		if err != nil {
			t.Fatalf("Reserved(0) err = %v", err)
		}
		if len(got.Entries) != 1 || len(got.Companions) != 1 {
			t.Fatalf("got %d entries, %d companions; want 1, 1", len(got.Entries), len(got.Companions))
		}
		sess, ok := findHosted(got.Entries, "shared", false)
		if !ok || sess.HostPID != 110 || sess.ChildPID != 111 || sess.OutSeq != 12 {
			t.Fatalf("non-companion shared = %+v, want updated PIDs", sess)
		}
		comp, ok := findHosted(got.Companions, "shared", true)
		if !ok || comp.HostPID != 20 || comp.ChildPID != 21 || comp.OutSeq != 8 {
			t.Fatalf("companion shared = %+v, want preserved from gen-1.json", comp)
		}
	})
}
