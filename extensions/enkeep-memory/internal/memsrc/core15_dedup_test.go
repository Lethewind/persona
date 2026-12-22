package memsrc

import "testing"

// The same rule carried verbatim by a curated state entry
// and a ledger item must be deduplicated after priority sorting so it cannot
// occupy two of the 15 core-nucleus slots. The higher-priority (pinned /
// earlier-sorted) carrier is kept.
func TestSelectCore15CrossCarrierVerbatimDuplicate(t *testing.T) {
	shared := "[界] Always rinse the jam jars before filling them."
	cands := []Candidate{
		{ID: "lr-dup-rule", Text: shared, Bucket: BucketGuardrail, GuardrailExempt: true, FromLedger: true, LedgerRef: "lr-shared"},
		{ID: "i-dup-state", Text: shared, Bucket: BucketGuardrail, Pinned: true, UserOwned: true},
		{ID: "lr-unique", Text: "[界] Keep secrets out of the public repository.", Bucket: BucketGuardrail},
	}
	chosen := SelectCore15(cands)
	ids := map[string]bool{}
	for _, c := range chosen {
		ids[c.ID] = true
	}
	if len(chosen) != 2 {
		t.Fatalf("chosen %d candidates, want 2 after cross-carrier dedup: %+v", len(chosen), chosen)
	}
	if ids["lr-dup-rule"] && ids["i-dup-state"] {
		t.Fatal("verbatim duplicate carriers were both selected")
	}
	if !ids["i-dup-state"] {
		t.Fatalf("higher-priority pinned state carrier should survive, ids=%v", ids)
	}
	if !ids["lr-unique"] {
		t.Fatal("a distinct rule must survive dedup")
	}
}

// The dedup key normalizes leading tags and full/half-width punctuation so the
// same wording with cosmetic differences still collapses.
func TestCore15DedupBodyKeyNormalization(t *testing.T) {
	a := core15DedupBodyKey("[界] 不要在雨天给番茄浇水。")
	b := core15DedupBodyKey("不要在雨天给番茄浇水.")
	if a != b {
		t.Fatalf("normalized keys differ: %q vs %q", a, b)
	}
	if core15DedupBodyKey("   ") != "" {
		t.Fatal("blank text must produce an empty dedup key")
	}
	// Distinct bodies must not collide.
	if core15DedupBodyKey("[界] rule alpha") == core15DedupBodyKey("[界] rule beta") {
		t.Fatal("distinct rule bodies must have distinct dedup keys")
	}
}

// A shared LedgerRef alone is enough to collapse two carriers even when their
// rendered text differs slightly.
func TestCore15DedupByLedgerRef(t *testing.T) {
	cs := []Candidate{
		{ID: "lr-a", Text: "[界] First wording.", Bucket: BucketGuardrail, LedgerRef: "lr-same"},
		{ID: "i-b", Text: "[界] First wording (curated restatement).", Bucket: BucketGuardrail, LedgerRef: "lr-same"},
		{ID: "lr-c", Text: "[界] Another rule.", Bucket: BucketGuardrail},
	}
	out := core15DedupCarriers(cs)
	if len(out) != 2 {
		t.Fatalf("dedup by LedgerRef gave %d candidates, want 2: %+v", len(out), out)
	}
	if out[0].ID != "lr-a" {
		t.Fatalf("first-priority carrier should be kept, got %s", out[0].ID)
	}
}
