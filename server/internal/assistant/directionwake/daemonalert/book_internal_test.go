package daemonalert

import (
	"testing"
	"time"
)

func TestReserveRefusalsNeverAmplifyWindows(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var b Book
	for i := 0; i < PairMax; i++ {
		if _, _, limited := b.Reserve("noisy", "target", now); limited {
			t.Fatalf("setup reservation %d limited", i)
		}
	}
	for i := 0; i < 12; i++ {
		if _, _, limited := b.Reserve("noisy", "target", now); !limited {
			t.Fatalf("rejected pair call %d was accepted", i)
		}
	}
	b.mu.Lock()
	globalLen, pairLen := len(b.global), len(b.pair[pairKey{"noisy", "target"}])
	b.mu.Unlock()
	if globalLen != PairMax || pairLen != PairMax {
		t.Fatalf("rejected calls amplified windows: global=%d pair=%d, want %d", globalLen, pairLen, PairMax)
	}

	var global Book
	for i := 0; i < GlobalMax; i++ {
		if _, _, limited := global.Reserve("source", "target-"+string(rune('a'+i)), now); limited {
			t.Fatalf("global setup %d limited", i)
		}
	}
	for i := 0; i < 8; i++ {
		if _, _, limited := global.Reserve("fresh", "fresh-target", now); !limited {
			t.Fatalf("global overflow call %d was accepted", i)
		}
	}
	global.mu.Lock()
	_, pairPresent := global.pair[pairKey{"fresh", "fresh-target"}]
	globalLen = len(global.global)
	global.mu.Unlock()
	if globalLen != GlobalMax || pairPresent {
		t.Fatalf("global refusal changed state: global=%d freshPairPresent=%v", globalLen, pairPresent)
	}
}

func TestReserveReapsExpiredPairKeys(t *testing.T) {
	now := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	var b Book
	old := pairKey{source: "old", target: "old-target"}
	if _, _, limited := b.Reserve(old.source, old.target, now); limited {
		t.Fatal("setup limited")
	}
	later := now.Add(RateWindow + time.Second)
	if _, _, limited := b.Reserve("new", "new-target", later); limited {
		t.Fatal("new reservation limited after expiry")
	}
	b.mu.Lock()
	_, oldPresent := b.pair[old]
	newLen := len(b.pair[pairKey{"new", "new-target"}])
	b.mu.Unlock()
	if oldPresent || newLen != 1 || len(b.pair) != 1 {
		t.Fatalf("expired pair key survived: old=%v newLen=%d map=%d", oldPresent, newLen, len(b.pair))
	}
}

func TestReserveAdvanceTimeExpiryThenPairRefusalReusesSliceCleanly(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)
	pk := pairKey{source: "watcher", target: "conv-direction"}
	var b Book
	for i := 0; i < PairMax; i++ {
		if _, _, limited := b.Reserve(pk.source, pk.target, t0.Add(time.Duration(i)*time.Minute)); limited {
			t.Fatalf("setup reservation %d limited", i)
		}
	}
	// Advance past the first reservation's window while keeping the newer two active, refill to PairMax,
	// then immediately trigger a pair refusal to verify in-place pruning, backing-array zeroing, and retryAfter.
	refillAt := t0.Add(RateWindow + 30*time.Second)
	if _, _, limited := b.Reserve(pk.source, pk.target, refillAt); limited {
		t.Fatal("reservation after first timestamp expired was unexpectedly limited")
	}
	refuseAt := refillAt.Add(15 * time.Second)
	_, wait, limited := b.Reserve(pk.source, pk.target, refuseAt)
	if !limited {
		t.Fatal("fourth active reservation within window was accepted")
	}
	if wantWait := int((t0.Add(time.Minute+RateWindow).Sub(refuseAt) + time.Second - 1) / time.Second); wait != wantWait {
		t.Fatalf("retryAfter = %d, want %d", wait, wantWait)
	}
	b.mu.Lock()
	gotPair := append([]time.Time(nil), b.pair[pk]...)
	gotGlobal := append([]time.Time(nil), b.global...)
	pairFull := b.pair[pk][:cap(b.pair[pk])]
	globalFull := b.global[:cap(b.global)]
	b.mu.Unlock()
	want := []time.Time{t0.Add(time.Minute), t0.Add(2 * time.Minute), refillAt}
	if len(gotPair) != PairMax || len(gotGlobal) != PairMax {
		t.Fatalf("lengths after expiry+refusal: pair=%d global=%d, want %d", len(gotPair), len(gotGlobal), PairMax)
	}
	for i := range want {
		if !gotPair[i].Equal(want[i]) || !gotGlobal[i].Equal(want[i]) {
			t.Fatalf("timestamp[%d] pair=%s global=%s, want %s", i, gotPair[i], gotGlobal[i], want[i])
		}
	}
	for i := len(gotPair); i < len(pairFull); i++ {
		if !pairFull[i].IsZero() {
			t.Fatalf("reused pair backing array retained expired slot %d = %s", i, pairFull[i])
		}
	}
	for i := len(gotGlobal); i < len(globalFull); i++ {
		if !globalFull[i].IsZero() {
			t.Fatalf("reused global backing array retained expired slot %d = %s", i, globalFull[i])
		}
	}
}
