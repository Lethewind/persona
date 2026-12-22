package execpolicy

// Property tests for the write-boundary snapshot fence and the node-local
// boundary records. The security contract is fail-closed: an unverified
// boundary refuses protected writes and seeds carry no writable directories.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"pgregory.net/rapid"
)

// TestRapidSnapshotGenerationIsMonotonicAndBumpsOnChange drives random publish
// and invalidate sequences. Generation is the policy fence GrantStore binds
// to, so it must never move backwards and must advance on every real change.
func TestRapidSnapshotGenerationIsMonotonicAndBumpsOnChange(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var store PolicyStore
		now := rapidGrantBase
		// A first verified publish makes the zero snapshot a stale previous.
		cur, _, ok := store.Publish(Snapshot{}, proto.AssistantLark{}, now)
		if !ok || !cur.Verified() {
			t.Fatal("initial publish failed")
		}
		var prevGen uint64

		steps := rapid.IntRange(1, 40).Draw(t, "steps")
		for i := 0; i < steps; i++ {
			op := rapid.IntRange(0, 3).Draw(t, "op")
			before := store.Snapshot()
			beforeGen := before.Generation()
			switch op {
			case 0:
				// Unchanged config refresh while verified: generation preserved.
				next, _, committed := store.Publish(cur, cur.Config(), now.Add(time.Duration(i)*time.Second))
				if !committed {
					t.Fatal("current snapshot publish rejected as stale")
				}
				if cur.Verified() && next.Generation() != cur.Generation() {
					// A verified unchanged publish must keep the generation so
					// in-flight grants survive the TTL refresh.
					t.Fatalf("unchanged verified refresh bumped gen %d -> %d", cur.Generation(), next.Generation())
				}
				cur = next
			case 1:
				// Changed config: generation strictly advances.
				cfg := cur.Config()
				cfg.Gates = append(cfg.Gates, proto.CommandGate{Command: "rapid-gate", Auth: &proto.GateAuth{}})
				next, _, committed := store.Publish(cur, cfg, now.Add(time.Duration(i)*time.Second))
				if !committed {
					t.Fatal("changed publish rejected as stale")
				}
				if next.Generation() <= cur.Generation() {
					t.Fatalf("changed publish did not advance gen: %d -> %d", cur.Generation(), next.Generation())
				}
				cur = next
			case 2:
				store.Invalidate()
				cur = store.Snapshot()
				if cur.Verified() {
					t.Fatal("invalidation left snapshot verified")
				}
				if cur.Generation() <= beforeGen {
					t.Fatalf("invalidation did not advance gen: %d -> %d", beforeGen, cur.Generation())
				}
			default:
				// A publish from the zero snapshot is stale once the store has
				// current state and must be rejected without moving the fence.
				genBefore := store.Snapshot().Generation()
				next, _, committed := store.Publish(Snapshot{}, proto.AssistantLark{}, now)
				if committed {
					t.Fatal("publish from a zero previous snapshot committed over current state")
				}
				if next.Generation() != genBefore {
					t.Fatal("rejected publish returned a snapshot with a moved generation")
				}
				if store.Snapshot().Generation() != genBefore {
					t.Fatal("stale publish moved the current generation")
				}
			}
			got := store.Snapshot()
			if got.Generation() < prevGen {
				t.Fatalf("generation moved backwards %d -> %d", prevGen, got.Generation())
			}
			prevGen = got.Generation()
		}
	})
}

// TestRapidUnknownBoundaryAlwaysDeniesProtectedWrites generates arbitrary
// write targets (inside, outside and traversal-shaped) and asserts the unknown
// policy never allows a protected write.
func TestRapidUnknownBoundaryAlwaysDeniesProtectedWrites(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var store PolicyStore
		home := "/home/owner"
		unknown := store.Snapshot()
		paths := []string{
			rapid.StringMatching(`[a-z]{1,8}/[a-z]{1,8}\.txt`).Draw(t, "rel"),
			"/etc/passwd",
			"/home/owner/notes/x.md",
			"/home/owner/../owner/secret",
			"../../etc/shadow",
			"/tmp/" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(t, "tmp"),
		}
		rootsCalled := false
		d := unknown.Check(true, false, home, func(proto.AssistantWriteBoundary) []string {
			rootsCalled = true
			return nil
		}, "policy unknown", func(b writeboundary.Boundary) writeboundary.Decision {
			return b.CheckPaths(home, paths)
		})
		if rootsCalled {
			t.Fatal("unknown policy resolved writable roots")
		}
		if d.Action() != writeboundary.Deny || d.Reason() != "policy unknown" {
			t.Fatalf("unknown protected write decision = action %d reason %q, want Deny/unknown", d.Action(), d.Reason())
		}
		// Without verified policy and OS confinement, shell tools fail closed as unknown.
		shell := unknown.Check(true, false, home, func(proto.AssistantWriteBoundary) []string { return nil },
			"policy unknown", func(b writeboundary.Boundary) writeboundary.Decision {
				return b.CheckTool("Bash", home, []byte(`{"command":"ls"}`))
			})
		if shell.Action() != writeboundary.Deny || shell.Reason() != "policy unknown" {
			t.Fatalf("unknown boundary shell decision = action %d reason %q, want Deny/unknown", shell.Action(), shell.Reason())
		}
	})
}

// TestRapidVerifiedBoundaryWiringMatchesRoots checks that a verified boundary
// hands exactly its roots to the checker and never allows a path outside them.
func TestRapidVerifiedBoundaryWiringMatchesRoots(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		root, err := os.MkdirTemp("", "rapid-root-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(root)
		home, err := os.MkdirTemp("", "rapid-home-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(home)
		root = filepath.Clean(root)
		cfg := proto.AssistantLark{WriteBoundary: proto.AssistantWriteBoundary{
			Mode:          proto.AssistantWriteEnforce,
			WritableRoots: []string{root},
		}}
		var store PolicyStore
		snap, _, ok := store.Publish(store.Snapshot(), cfg, time.Now())
		if !ok {
			t.Fatal("publish failed")
		}
		inside := filepath.Join(root, rapid.StringMatching(`[a-z]{1,6}`).Draw(t, "dir"), "f.txt")
		outside := filepath.Join(home, "outside.txt")
		check := func(path string) writeboundary.Decision {
			return snap.Check(true, false, home, func(b proto.AssistantWriteBoundary) []string {
				return b.WritableRoots
			}, "unknown", func(b writeboundary.Boundary) writeboundary.Decision {
				return b.CheckPaths(home, []string{path})
			})
		}
		if d := check(outside); d.Action() == writeboundary.Allow {
			t.Fatalf("path outside roots allowed: %s", outside)
		}
		// Inside the root the boundary itself recognizes the write (Allow or
		// Confirm depending on mode); it must not be Deny.
		if d := check(inside); d.Action() == writeboundary.Deny {
			t.Fatalf("path inside root denied: %s (%s)", inside, d.Reason())
		}
	})
}

// writeSeedFixture is the on-disk record shape.
type rapidSeedRecord struct {
	ManagerID     string                       `json:"manager_id"`
	WriteBoundary proto.AssistantWriteBoundary `json:"write_boundary"`
	UpdatedAt     time.Time                    `json:"updated_at"`
}

// TestRapidSeedRecordNeverGrantsWritableRoots writes randomized seed records and
// asserts Seed takes the boundary without any writable directories and stays
// unverified, including for corrupt records.
func TestRapidSeedRecordNeverGrantsWritableRoots(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "rapid-seed-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)

		corrupt := rapid.Bool().Draw(t, "corrupt")
		if corrupt {
			if err := os.WriteFile(SeedPath(dir), []byte("{not-json"), 0o600); err != nil {
				t.Fatal(err)
			}
		} else {
			rec := rapidSeedRecord{
				ManagerID: "manager-1",
				WriteBoundary: proto.AssistantWriteBoundary{
					Mode:          proto.AssistantWriteEnforce,
					WritableRoots: []string{"/should/never/grant", "/also/secret"},
				},
				UpdatedAt: time.Now().UTC(),
			}
			raw, err := json.Marshal(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(SeedPath(dir), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}

		var store PolicyStore
		OpenRecords(dir, func(string, ...any) {}).Seed(&store)
		snap := store.Snapshot()
		if snap.Verified() {
			t.Fatal("seeded boundary reported as verified/current")
		}
		if !snap.Seeded() {
			t.Fatal("seed not marked active")
		}
		boundary, _, known := snap.Boundary()
		if known {
			t.Fatal("seeded boundary reported known/current")
		}
		if len(boundary.WritableRoots) != 0 {
			t.Fatalf("seed granted writable roots: %v", boundary.WritableRoots)
		}
		if corrupt && boundary.Mode != proto.AssistantWriteEnforce {
			t.Fatalf("corrupt seed mode = %q, want enforce", boundary.Mode)
		}
		// The seeded policy still fails closed for a protected write.
		d := snap.Check(true, false, "/home/owner", func(proto.AssistantWriteBoundary) []string { return nil },
			"unknown", func(b writeboundary.Boundary) writeboundary.Decision {
				return b.CheckPaths("/home/owner", []string{"/etc/hosts"})
			})
		if d.Action() != writeboundary.Deny {
			t.Fatalf("seeded boundary allowed a write: action %d", d.Action())
		}
	})
}

// TestRapidStartsRecordBoundedAndRootsStripped hammers Note with random
// conversations and asserts the persisted record is capped and root-free.
func TestRapidStartsRecordBoundedAndRootsStripped(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dir, err := os.MkdirTemp("", "rapid-starts-*")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		n := OpenRecords(dir, func(string, ...any) {})

		count := rapid.IntRange(0, StartsLimit+20).Draw(t, "notes")
		for i := 0; i < count; i++ {
			id := rapid.SampledFrom([]string{"c0", "c1", "c2", "c3"}).Draw(t, "id")
			if rapid.Bool().Draw(t, "unique") {
				id = "conv-" + rapid.StringMatching(`[0-9a-z]{1,10}`).Draw(t, "uniq")
			}
			policy := proto.AssistantWriteBoundary{
				Mode:          proto.AssistantWriteEnforce,
				WritableRoots: []string{"/granted/root"},
			}
			if rapid.Bool().Draw(t, "emptyPolicy") {
				policy = proto.AssistantWriteBoundary{}
			}
			n.Note(id, policy)
		}

		starts, ok := readWriteBoundaryStarts(dir)
		if !ok {
			t.Fatal("generated starts record unreadable")
		}
		if len(starts) > StartsLimit {
			t.Fatalf("starts record holds %d > limit %d", len(starts), StartsLimit)
		}
		for id, start := range starts {
			if len(start.WriteBoundary.WritableRoots) != 0 {
				t.Fatalf("start %s persisted writable roots %v", id, start.WriteBoundary.WritableRoots)
			}
		}

		// LoadStarts must expose only non-zero boundaries as kept launches.
		var store PolicyStore
		n.LoadStarts(&store)
		for id, start := range starts {
			if start.WriteBoundary.IsZero() {
				if store.HasLaunch(id) {
					t.Fatalf("zero boundary for %s kept as a launch", id)
				}
				continue
			}
			if !store.HasLaunch(id) {
				t.Fatalf("non-zero start %s not loaded as a launch", id)
			}
			b := store.Launch(id)
			if len(b.WritableRoots) != 0 {
				t.Fatalf("loaded launch %s has writable roots %v", id, b.WritableRoots)
			}
		}
	})
}
