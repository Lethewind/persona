package record

import "testing"

func TestRecoveryDeliveryRules(t *testing.T) {
	next, recovery, pending := ContextCompactedNext(nil, false, "old", false, func() string { return "new" })
	if next == nil || recovery != "new" || pending {
		t.Fatalf("context compacted = %v %q %v", next, recovery, pending)
	}
	_, recovery, pending = ContextCompactedNext(nil, false, "old", true, func() string { return "new" })
	if recovery != "old" || pending {
		t.Fatalf("hook pending must keep the old number: %q %v", recovery, pending)
	}

	r, hook, changed := BeginHookRecovery("", func() string { return "h" })
	if !changed || r != "h" || !hook {
		t.Fatalf("begin hook = %q %v %v", r, hook, changed)
	}
	if _, _, changed := BeginHookRecovery("exists", func() string { return "h" }); changed {
		t.Fatal("existing number must not be replaced")
	}

	if got, ok := DeliverHookRecovery("a", "b"); ok || got != "a" {
		t.Fatalf("mismatched checkpoint cleared: %q ok=%v", got, ok)
	}
	if got, ok := DeliverHookRecovery("a", "a"); !ok || got != "" {
		t.Fatalf("matching checkpoint = %q ok=%v", got, ok)
	}

	nextRec, nextAwait, changed := DeliverContext("a", "block", "a", true)
	if !changed || nextRec != "" || nextAwait {
		t.Fatalf("context delivery = %q %v %v", nextRec, nextAwait, changed)
	}
	// A message that took the records of an earlier compaction along leaves those of a newer one.
	if nextRec, _, _ := DeliverContext("newer", "block", "older", false); nextRec != "newer" {
		t.Fatalf("a stale delivery left %q", nextRec)
	}
}
