package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// The start count either lands before a claim, which then takes it along, or is not written at all. It never makes a
// second marker beside the claim.
func TestSaveExistingNeverRecreatesAClaimedMarker(t *testing.T) {
	t.Parallel()
	// 300 rounds. Nearly all their time goes to flushing the marker to disk, so six markers share them.
	for marker := range 6 {
		t.Run(fmt.Sprint(marker), func(t *testing.T) {
			t.Parallel()
			path := PendingPath(t.TempDir())
			saved, refused := 0, 0
			for i := range 50 {
				if err := Save(path, Pending{ToBuild: 2}); err != nil {
					t.Fatal(err)
				}
				var saveErr, claimErr error
				var wg sync.WaitGroup
				wg.Go(func() { saveErr = SaveExisting(path, Pending{ToBuild: 2, Starts: 1}) })
				wg.Go(func() { claimErr = ClaimPending(path) })
				wg.Wait()
				if claimErr != nil {
					t.Fatalf("round %d: claim: %v", i, claimErr)
				}
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("round %d: the marker is back beside its claim (save: %v)", i, saveErr)
				}
				var got Pending
				if ok, err := Load(claimedPath(path), &got); !ok || err != nil {
					t.Fatalf("round %d: claim unreadable: %t %v", i, ok, err)
				}
				switch {
				case saveErr == nil && got.Starts == 1:
					saved++
				case errors.Is(saveErr, os.ErrNotExist) && got.Starts == 0:
					refused++
				default:
					t.Fatalf("round %d: save %v, but the claim holds %d starts", i, saveErr, got.Starts)
				}
				if err := RetireClaim(path); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("counted before the claim: %d, refused after it: %d", saved, refused)
			if left, _ := filepath.Glob(path + "*"); len(left) != 0 {
				t.Fatalf("left %v behind", left)
			}
		})
	}
}

func TestClaimPendingHasOneWinner(t *testing.T) {
	t.Parallel()
	path := PendingPath(t.TempDir())
	if err := ClaimPending(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claimed a marker that is not there: %v", err)
	}
	if err := Save(path, Pending{ToBuild: 2}); err != nil {
		t.Fatal(err)
	}
	if err := ClaimPending(path); err != nil {
		t.Fatal(err)
	}
	if err := ClaimConfirmation(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a confirmation still found the claimed marker: %v", err)
	}
	if !HasPendingRecovery(filepath.Dir(path)) {
		t.Fatal("a claimed update does not protect its preimages")
	}
	if err := ReturnClaim(path); err != nil {
		t.Fatal(err)
	}
	if ok, err := Load(path, &Pending{}); !ok || err != nil {
		t.Fatalf("the returned marker: %t %v", ok, err)
	}
}
