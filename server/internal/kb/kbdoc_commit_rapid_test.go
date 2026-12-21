package kb

// PR-C2a rapid properties for the KBDoc commit semantics: revision
// monotonicity with stale-base rejection, idempotent replay, and delete with no
// resurrection. The checks are deliberately small (bounded draw ranges) and
// contain no time.Sleep; the ordinary fault-injection suite covers the
// deterministic failure paths.

import (
	"context"
	"fmt"
	"os"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// Every accepted commit advances the core revision by exactly one and a commit
// based on the previous revision is rejected as a CAS conflict without moving
// the revision.
func TestKBDocRapidRevisionMonotonicityAndCAS(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := kbdocTestEngine(t)
		c2aSeed(t, e)
		k := e.KBDoc()
		ctx := context.Background()

		n := rapid.IntRange(1, 20).Draw(rt, "commits")
		wantRev := int64(1)
		for i := 0; i < n; i++ {
			wantRev++
			receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     kbdoc.DomainID(recID),
				BaseRevision: wantRev - 1,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON(fmt.Sprintf("rapid segment %d", i))}},
			})
			if err != nil {
				rt.Fatalf("commit %d: %v", i, err)
			}
			if receipt.Revision != wantRev {
				rt.Fatalf("receipt revision = %d, want %d", receipt.Revision, wantRev)
			}
			snap, err := k.ReadSnapshot(ctx, kbdoc.DomainID(recID))
			if err != nil {
				rt.Fatalf("snapshot after commit %d: %v", i, err)
			}
			if snap.Revision != wantRev {
				rt.Fatalf("snapshot revision = %d, want %d", snap.Revision, wantRev)
			}

			// A stale base at the just-advanced revision must conflict and must
			// not advance the revision again.
			_, err = k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     kbdoc.DomainID(recID),
				BaseRevision: wantRev - 1,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("stale")}},
			})
			if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
				rt.Fatalf("stale base after rev %d: want conflict, got %v", wantRev, err)
			}
			r, ok := e.Store.Recording(recID)
			if !ok || r.Revision != wantRev {
				rt.Fatalf("revision moved after rejected CAS: ok=%v rev=%d want %d", ok, r.Revision, wantRev)
			}
		}
	})
}

// Repeated identical commits under one key return the same receipt and never
// change state; a changed payload under the same key conflicts.
func TestKBDocRapidIdempotentReplay(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := kbdocTestEngine(t)
		c2aSeed(t, e)
		k := e.KBDoc()
		ctx := context.Background()

		key := rapid.StringMatching(`[a-z0-9]{4,16}`).Draw(rt, "key")
		text := rapid.StringMatching(`[a-z]{3,12} [a-z]{3,12}`).Draw(rt, "summary")
		repeats := rapid.IntRange(1, 5).Draw(rt, "repeats")

		commit := kbdoc.Commit{
			DomainID:       kbdoc.DomainID(recID),
			BaseRevision:   1,
			IdempotencyKey: key,
			Docs:           []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# " + text + "\n")}},
		}
		first, err := k.CommitDomain(ctx, commit)
		if err != nil {
			rt.Fatalf("first commit: %v", err)
		}
		for i := 0; i < repeats; i++ {
			replay, err := k.CommitDomain(ctx, commit)
			if err != nil {
				rt.Fatalf("replay %d: %v", i, err)
			}
			if replay.Revision != first.Revision || replay.Created != first.Created ||
				replay.Unchanged != first.Unchanged || !replay.CommittedAt.Equal(first.CommittedAt) {
				rt.Fatalf("replay %d receipt %+v differs from %+v", i, replay, first)
			}
		}

		other := commit
		other.Docs = []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("# different " + text + "\n")}}
		if _, err := k.CommitDomain(ctx, other); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
			rt.Fatalf("same key different payload: want conflict, got %v", err)
		}
		if got := c2aSummary(t, e); got != "# "+text+"\n" {
			rt.Fatalf("conflicting payload changed summary to %q", got)
		}
	})
}

// Once DeleteRecording has tombstoned a domain, any number of commits fail
// NotFound and no commit recreates the directory.
func TestKBDocRapidDeleteNoResurrect(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := kbdocTestEngine(t)
		c2aSeed(t, e)
		k := e.KBDoc()
		ctx := context.Background()

		removed, err := e.DeleteRecording(recID, c2aTime())
		if err != nil || !removed {
			rt.Fatalf("first delete removed=%v err=%v", removed, err)
		}
		again, err := e.DeleteRecording(recID, c2aTime())
		if err != nil || again {
			rt.Fatalf("second delete removed=%v err=%v, want false/nil", again, err)
		}

		attempts := rapid.IntRange(1, 8).Draw(rt, "commit attempts")
		for i := 0; i < attempts; i++ {
			_, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     kbdoc.DomainID(recID),
				BaseRevision: 1,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte(fmt.Sprintf("# ghost %d\n", i))}},
			})
			if kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
				rt.Fatalf("post-delete commit %d code=%v err=%v, want NotFound", i, kbdoc.ErrorCodeOf(err), err)
			}
		}
		if _, err := os.Stat(e.Store.Path(KindRecording, recID)); !os.IsNotExist(err) {
			rt.Fatalf("deleted directory resurrected: stat err=%v", err)
		}
	})
}
