package machineops

import (
	"fmt"
	"sync"
	"testing"
)

// TestTrashLedgerConcurrentRememberTake hammers the ledger from many goroutines
// with a channel barrier and enough unique ids to force eviction past
// trashRecordMost. It is deterministic (no time.Sleep) and must stay race-free.
func TestTrashLedgerConcurrentRememberTake(t *testing.T) {
	const goroutines = 16
	const perG = 300

	var l TrashLedger
	start := make(chan struct{})
	var wg sync.WaitGroup

	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-start
			for i := 0; i < perG; i++ {
				id := fmt.Sprintf("g%d-i%d", g, i)
				l.Remember(id, "/trash/"+id, int64(i))
				if i%5 == 0 {
					l.Take(id)
				}
			}
		}(g)
	}
	close(start)
	wg.Wait()

	if len(l.order) > trashRecordMost {
		t.Fatalf("order %d exceeds cap %d", len(l.order), trashRecordMost)
	}
	if len(l.trashed) != len(l.order) {
		t.Fatalf("map/order size mismatch %d vs %d", len(l.trashed), len(l.order))
	}

	// A second barrier phase takes every id the first phase may still hold.
	startTake := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			<-startTake
			for i := 0; i < perG; i++ {
				l.Take(fmt.Sprintf("g%d-i%d", g, i))
			}
		}(g)
	}
	close(startTake)
	wg.Wait()

	if len(l.order) != 0 || len(l.trashed) != 0 {
		t.Fatalf("ledger not emptied: order=%d map=%d", len(l.order), len(l.trashed))
	}
}

// TestTrashLedgerEvictsOldestUnderPressure fills the ledger past its cap from a
// single goroutine and confirms the oldest ids are forgotten first.
func TestTrashLedgerEvictsOldestUnderPressure(t *testing.T) {
	var l TrashLedger
	for i := 0; i < trashRecordMost+50; i++ {
		id := fmt.Sprintf("id-%04d", i)
		l.Remember(id, "/trash/"+id, 1)
	}
	if len(l.order) != trashRecordMost {
		t.Fatalf("order len %d want %d", len(l.order), trashRecordMost)
	}
	if _, _, ok := l.Take("id-0000"); ok {
		t.Fatal("oldest id was not evicted")
	}
	if _, _, ok := l.Take(fmt.Sprintf("id-%04d", trashRecordMost+49)); !ok {
		t.Fatal("newest id should still be remembered")
	}
}
