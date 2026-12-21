package devices

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Two accounts used through managed profiles and the built-in agy on three computers are two rows: profile readings
// carry the account key the built-in runtime:agy reading uses (#14585). An older built-in reading of an account that
// another computer still reads does not add a row or displace the newer windows.
func TestUsageAgyProfileAndRuntimeReadingsMergeByAccount(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	agyKey := func(email string) string { // the node's usagequota.AgyAccountKey
		sum := sha256.Sum256([]byte("agy:" + email))
		return hex.EncodeToString(sum[:])
	}
	alice, bob := agyKey("alice@example.com"), agyKey("bob@example.com")
	five, week := now.Add(3*time.Hour), now.Add(5*24*time.Hour)
	windows := func(used float64) []proto.UsageWindow {
		return []proto.UsageWindow{
			{Label: "5h", WindowMinutes: 300, UsedPercent: used, ResetsAt: &five, Model: "Gemini Models"},
			{Label: "7d", WindowMinutes: 10080, UsedPercent: used, ResetsAt: &week, Model: "Gemini Models"},
		}
	}
	profile := func(id, key, email string, used float64, sampled time.Time) proto.UsageNodeAccount {
		return proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "Antigravity", AccountLabel: email, SampledAt: sampled, Windows: windows(used)},
			AccountKey:   key, SourceKey: "agy-profile:" + id, Launchers: []string{"agy@" + id},
		}
	}
	builtin := func(key, email string, used float64, sampled time.Time) proto.UsageNodeAccount {
		return proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{Provider: "agy", Name: "Google AI Ultra", Plan: "Google AI Ultra", AccountLabel: email, SampledAt: sampled, Windows: windows(used)},
			AccountKey:   key, SourceKey: "runtime:agy:" + key,
		}
	}
	stale := now.Add(-26 * time.Hour)
	u := usageWindowsHub{byMachine: map[string]usageAnswer{
		"m1": {at: now, accounts: []proto.UsageNodeAccount{profile("second", bob, "bob@example.com", 9, now.Add(-time.Minute)), builtin(alice, "alice@example.com", 5, now.Add(-time.Minute))}},
		"m2": {at: now, accounts: []proto.UsageNodeAccount{profile("first", alice, "alice@example.com", 5, now.Add(-2*time.Minute)), builtin(bob, "bob@example.com", 24, stale)}},
		"m3": {at: now, accounts: []proto.UsageNodeAccount{profile("first", alice, "alice@example.com", 5, now.Add(-3*time.Minute)), builtin(bob, "bob@example.com", 24, stale)}},
	}}
	got := u.mergeLocked([]usageSource{{id: "m1", name: "One"}, {id: "m2", name: "Two"}, {id: "m3", name: "Three"}}, now)
	if len(got) != 2 {
		t.Fatalf("want one row per account, got %d: %+v", len(got), got)
	}
	byKey := map[string]proto.UsageAccount{}
	for _, a := range got {
		byKey[a.CodexAccountKey] = a
	}
	a, b := byKey[alice], byKey[bob]
	if !slices.Equal(a.MachineIDs, []wireids.MachineID{"m1", "m2", "m3"}) || a.Plan != "Google AI Ultra" || a.AccountLabel != "alice@example.com" || a.Stale {
		t.Errorf("alice = %+v", a)
	}
	if !slices.Equal(b.MachineIDs, []wireids.MachineID{"m1", "m2", "m3"}) || b.Plan != "Google AI Ultra" || b.AccountLabel != "bob@example.com" ||
		!b.SampledAt.Equal(now.Add(-time.Minute)) || b.Stale || len(b.Windows) != 2 || b.Windows[0].UsedPercent != 9 {
		t.Errorf("bob must take the fresh profile reading over the day-old built-in one: %+v", b)
	}

	// Before profiles carried the account key, each computer's sign-in digest made its own row.
	legacy := usageWindowsHub{byMachine: map[string]usageAnswer{
		"m2": {at: now, accounts: []proto.UsageNodeAccount{profile("first", "0123456789abcdef", "", 5, now)}},
		"m3": {at: now, accounts: []proto.UsageNodeAccount{profile("first", "fedcba9876543210", "", 5, now)}},
	}}
	if rows := legacy.mergeLocked([]usageSource{{id: "m2"}, {id: "m3"}}, now); len(rows) != 2 {
		t.Fatalf("distinct sign-in keys must stay apart (no guessing), got %d rows", len(rows))
	}
}
