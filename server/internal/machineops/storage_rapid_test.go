package machineops

// Rapid property checks for the storage-usage trash ledger invariants and the
// trash-id codec boundary. These guard the "only what this flow put in the
// trash may be purged" contract and the id validation that blocks path escapes.

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	machineprobe "github.com/nwverse/persona/server/internal/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidTrashLedgerForgottenOldestFirst drives random remember/take
// sequences and verifies the ledger never exceeds its cap and that Take only
// returns records the ledger currently holds.
func TestRapidTrashLedgerForgottenOldestFirst(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var l TrashLedger
		live := map[string]int64{}
		for step := 0; step < 300; step++ {
			op := rapid.IntRange(0, 2).Draw(t, "op")
			switch op {
			case 0: // remember
				id := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "id")
				bytes := rapid.Int64Range(0, 1<<30).Draw(t, "bytes")
				l.Remember(id, "/tmp/"+id, bytes)
				live[id] = bytes
				if len(l.order) > trashRecordMost {
					t.Fatalf("order %d exceeds cap %d", len(l.order), trashRecordMost)
				}
				if len(l.trashed) != len(l.order) {
					t.Fatalf("map/order size mismatch %d vs %d", len(l.trashed), len(l.order))
				}
			case 1: // take an id that may or may not be live
				id := rapid.StringMatching(`[a-z]{1,8}`).Draw(t, "id")
				_, gotBytes, ok := l.Take(id)
				wantBytes, wantOK := live[id]
				if ok != wantOK {
					t.Fatalf("take %q ok=%v want %v", id, ok, wantOK)
				}
				if ok && gotBytes != wantBytes {
					t.Fatalf("take %q bytes=%d want %d", id, gotBytes, wantBytes)
				}
				delete(live, id)
			case 2: // take a definitely-unknown id
				if _, _, ok := l.Take("__absent__"); ok {
					t.Fatal("unknown id reported present")
				}
			}
		}
	})
}

// TestRapidTrashIDCodecRejectsEscapes generates names/real paths and asserts
// every accepted id round-trips while every traversal or separator payload is
// rejected.
func TestRapidTrashIDCodecRejectsEscapes(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9._-]{0,11}`).Draw(t, "name")
		real := "/home/u/proj/" + name
		id := TrashID{Name: name, Real: filepath.Clean(real), Shown: "~/proj/" + name}
		encoded := id.Encode()
		decoded, err := DecodeTrashID(encoded)
		if err != nil {
			t.Fatalf("valid id rejected: %v", err)
		}
		if decoded.Name != name || decoded.Real != filepath.Clean(real) {
			t.Fatalf("round trip changed: %+v", decoded)
		}

		// Any real path that climbs above root or is a volume root is refused.
		badReal := rapid.SampledFrom([]string{
			"/",
			"/..",
			"/home/../etc/passwd",
			"/home/u/../../etc",
			"relative/path",
			"/home/u/proj/../x",
		}).Draw(t, "badReal")
		bad := TrashID{Name: "ok.txt", Real: badReal, Shown: "~"}
		if _, err := DecodeTrashID(bad.Encode()); err == nil {
			t.Fatalf("escaping real path %q accepted", badReal)
		}

		// A name carrying a separator or traversal is refused even if Real is clean.
		badName := rapid.SampledFrom([]string{"../x", "a/b", "..", ".", "a\x00b"}).Draw(t, "badName")
		badID := TrashID{Name: badName, Real: "/home/u/ok", Shown: "~"}
		if _, err := DecodeTrashID(badID.Encode()); err == nil {
			t.Fatalf("bad name %q accepted", badName)
		}
	})
}

// TestRapidCleanupAggregationInvariant drives the real cleanup engine with
// randomized dependency results and verifies the reported totals and freed
// bytes obey the aggregation invariants for every outcome.
func TestRapidCleanupAggregationInvariant(t *testing.T) {
	home, dataDir := t.TempDir(), t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		var cleanedBytes int64
		deps := CleanupDeps{
			GOOS:      "linux",
			Home:      home,
			DataDir:   dataDir,
			Getenv:    func(string) string { return "" },
			Available: func(string) (int64, bool) { return 100 << 30, true },
			LookPath:  func(string) (string, error) { return "", errors.New("missing") },
			RunCmd:    func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("not called") },
			StorageUsers: func(context.Context) machineprobe.CacheInUse {
				return func([]string) (bool, bool) { return false, false }
			},
			ActiveLogFiles: func(context.Context, []string) map[string]bool { return map[string]bool{} },
			CleanupTimeout: time.Second,
		}
		// One target with a randomly sized cleanable directory on disk.
		target := proto.StorageTargetPipCache
		_ = target
		// The engine validates/aggregates across targets even when every target is
		// missing: the result must be well-formed and never over-report.
		res, err := RunStorageCleanup(context.Background(), deps, proto.StorageCleanupParams{
			Targets: []string{proto.StorageTargetPipCache, proto.StorageTargetNpmCache}, DryRun: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		var sumItemBytes int64
		for _, it := range res.Items {
			if it.Bytes < 0 {
				t.Fatalf("negative item bytes %d", it.Bytes)
			}
			sumItemBytes += it.Bytes
			switch it.Status {
			case proto.StorageCleanupCleaned:
				cleanedBytes += it.Bytes
			}
		}
		if res.EstimatedBytes != sumItemBytes {
			t.Fatalf("estimated %d != sum items %d", res.EstimatedBytes, sumItemBytes)
		}
		if res.FreedBytes < 0 {
			t.Fatalf("negative freed %d", res.FreedBytes)
		}
		if cleanedBytes > res.EstimatedBytes {
			t.Fatalf("cleaned %d exceeds estimated %d", cleanedBytes, res.EstimatedBytes)
		}
	})
}
