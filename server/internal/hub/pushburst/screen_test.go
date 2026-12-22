package pushburst

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestScreenCooldownUsesSessionAndPriority(t *testing.T) {
	var l Limiter
	now := time.Now()
	card := proto.Interaction{ID: "scr_first", Kind: proto.IxScreen, MachineID: "machine", SessionID: "session"}
	check := func(at time.Time, manager, level string, want bool) {
		t.Helper()
		claim, ok := l.ReserveScreen(at, manager, card, level)
		if ok != want {
			t.Fatalf("%s %s %s %s: allow = %t, want %t", manager, card.MachineID, card.SessionID, level, ok, want)
		}
		claim.Settle(true)
	}
	check(now, "assistant", "P1", true)
	card.ID = "scr_second"
	check(now.Add(time.Minute), "assistant", "P1", false)
	check(now.Add(time.Minute), "assistant", "P0", true)
	check(now, "assistant", "P0", false) // wall clock went back
	card.DecisionClass = proto.DecisionOutward
	check(now.Add(time.Minute), "assistant", "P0", true)
	card.DecisionClass = proto.DecisionIrreversible
	check(now.Add(time.Minute), "assistant", "P0", true)
	check(now.Add(2*time.Minute), "assistant", "P0", false)
	check(now, "other-manager", "P0", true)
	card.MachineID = "other-machine"
	check(now, "assistant", "P0", true)
	card.MachineID, card.SessionID = "machine", "other-session"
	check(now, "assistant", "P0", true)
	card.Kind, card.SessionID = proto.IxPermission, "session"
	check(now, "assistant", "P0", true)
	card.Kind = proto.IxScreen
	check(now.Add(11*time.Minute), "assistant", "P0", true)
}

func TestScreenCooldownOverTwentyFourMinutes(t *testing.T) {
	var l Limiter
	now := time.Now()
	card := proto.Interaction{Kind: proto.IxScreen, MachineID: "machine", SessionID: "session"}
	var accepted int
	for i := range 24 {
		card.ID = fmt.Sprintf("scr_%d", i)
		if claim, ok := l.ReserveScreen(now.Add(time.Duration(i)*time.Minute), "assistant", card, "P0"); ok {
			accepted++
			claim.Settle(true)
		}
		l.ClearCard(card.ID) // withdrawing the old card does not reset the session's budget
	}
	if accepted != 3 {
		t.Fatalf("24 distinct screens in 24 minutes: admitted %d, want 3", accepted)
	}
}

func TestScreenCooldownConcurrentChurn(t *testing.T) {
	var l Limiter
	now := time.Now()
	var accepted atomic.Int32
	var workers sync.WaitGroup
	for i := range 48 {
		workers.Go(func() {
			card := proto.Interaction{ID: fmt.Sprintf("scr_%d", i), Kind: proto.IxScreen, MachineID: "machine", SessionID: "session"}
			if claim, ok := l.ReserveScreen(now, "assistant", card, "P0"); ok {
				accepted.Add(1)
				claim.Settle(true)
			}
		})
	}
	workers.Wait()
	if got := accepted.Load(); got != 1 {
		t.Fatalf("concurrent screen requests accepted = %d, want 1", got)
	}
}

func TestScreenCooldownUndeliveredUpgradeKeepsEarlierClaim(t *testing.T) {
	var l Limiter
	now := time.Now()
	card := proto.Interaction{ID: "scr_first", Kind: proto.IxScreen, MachineID: "machine", SessionID: "session"}
	first, ok := l.ReserveScreen(now, "assistant", card, "P1")
	if !ok {
		t.Fatal("first screen was held")
	}
	upgrade, ok := l.ReserveScreen(now, "assistant", card, "P0")
	if !ok {
		t.Fatal("upgrade was held")
	}
	first.Settle(true)
	upgrade.Settle(false)
	if _, ok := l.ReserveScreen(now, "assistant", card, "P1"); ok {
		t.Fatal("failed upgrade released the earlier delivered screen")
	}
	retry, ok := l.ReserveScreen(now, "assistant", card, "P0")
	if !ok {
		t.Fatal("failed upgrade consumed the newer route's chance to ring")
	}
	upgrade.Settle(false)
	if _, ok := l.ReserveScreen(now, "assistant", card, "P0"); ok {
		t.Fatal("stale settlement released a newer reservation")
	}
	retry.Settle(true)
}
