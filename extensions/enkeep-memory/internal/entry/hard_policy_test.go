package entry

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestIsConfirmedHardLedgerExactBranches(t *testing.T) {
	tests := []struct {
		name        string
		status      string
		origin      string
		confirmedBy string
		hardReason  string
		userEdited  bool
		wantHard    bool
		wantAuto    bool
	}{
		{
			name: "confirmed seed", status: LedgerStatusHard, origin: "seed_confirmed",
			wantHard: true,
		},
		{
			name: "user confirmed hard reason", status: LedgerStatusHard, origin: "extracted",
			hardReason: "user_confirmed", wantHard: true,
		},
		{
			name: "automatic hard reason", status: LedgerStatusHard, origin: "extracted",
			hardReason: "violation_promoted", wantAuto: true,
		},
		{
			name: "exact hypothesis origin wins over every confirmation field", status: LedgerStatusHard,
			origin: "seed_hypothesis", confirmedBy: "user", hardReason: "user_confirmed", userEdited: true,
			wantAuto: true,
		},
		{
			name: "non-hard status", status: LedgerStatusActive, origin: "seed_confirmed",
			confirmedBy: "seed",
		},
		{
			name: "user wording edit", status: LedgerStatusHard, origin: "extracted",
			userEdited: true, wantHard: true,
		},
		{
			name: "confirmed by seed field", status: LedgerStatusHard, origin: "extracted",
			confirmedBy: "seed", wantHard: true,
		},
		{
			name: "seed hard reason", status: LedgerStatusHard, origin: "extracted",
			hardReason: "seed_hard", wantHard: true,
		},
		{
			name: "origin comparison is case sensitive", status: LedgerStatusHard, origin: "User_Authored",
			wantAuto: true,
		},
		{
			name: "confirmed-by comparison rejects surrounding whitespace", status: LedgerStatusHard,
			origin: "extracted", confirmedBy: " user ", wantAuto: true,
		},
		{
			name: "hard-reason comparison rejects case folding", status: LedgerStatusHard,
			origin: "extracted", hardReason: "USER_CONFIRMED", wantAuto: true,
		},
		{
			name: "hypothesis comparison is exact so mixed case falls through", status: LedgerStatusHard,
			origin: "Seed_Hypothesis", confirmedBy: "user", wantHard: true,
		},
		{
			name: "status comparison is exact", status: "HARD", origin: "user_authored",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotHard := IsConfirmedHardLedger(tc.status, tc.origin, tc.confirmedBy, tc.hardReason, tc.userEdited)
			gotAuto := IsAutoHardLedger(tc.status, tc.origin, tc.confirmedBy, tc.hardReason, tc.userEdited)
			if gotHard != tc.wantHard {
				t.Fatalf("IsConfirmedHardLedger = %t, want %t", gotHard, tc.wantHard)
			}
			if gotAuto != tc.wantAuto {
				t.Fatalf("IsAutoHardLedger = %t, want %t", gotAuto, tc.wantAuto)
			}
			item := ResidentLedgerItem{
				Status: tc.status, Origin: tc.origin, ConfirmedBy: tc.confirmedBy,
				HardReason: tc.hardReason, UserEdited: tc.userEdited,
			}
			if item.IsConfirmedHard() != gotHard || item.IsAutoHard() != gotAuto {
				t.Fatalf("item methods disagree: confirmed=%t auto=%t", item.IsConfirmedHard(), item.IsAutoHard())
			}
		})
	}
}

func TestResidentLedgerItemConfirmedByFieldIsHonoredWhenPresent(t *testing.T) {
	// Projection population is intentionally left to a follow-up change; the method
	// must still consume the field as soon as a caller supplies it.
	item := ResidentLedgerItem{Status: LedgerStatusHard, ConfirmedBy: "user"}
	if !item.IsConfirmedHard() || item.IsAutoHard() {
		t.Fatalf("ConfirmedBy-only item = confirmed %t auto %t", item.IsConfirmedHard(), item.IsAutoHard())
	}
}

func TestTombstoneBlocksConfirmedHard(t *testing.T) {
	ts1 := LineageTombstone{MarkedBy: "portrait_reject", LedgerRef: "lr-aaaaaaaaaa", EvidenceIDs: []string{"i-aaaaaaaaaa"}}
	ts2 := LineageTombstone{MarkedBy: "ledger_retire", LedgerRef: "lr-bbbbbbbbbb"}
	ts3 := LineageTombstone{MarkedBy: "ledger_retire", LedgerRef: "lr-aaaaaaaaaa"}
	if TombstoneBlocksConfirmedHard(ts1, "lr-aaaaaaaaaa") {
		t.Fatal("portrait rejection must not block a confirmed-hard rule")
	}
	if TombstoneBlocksConfirmedHard(ts2, "lr-aaaaaaaaaa") {
		t.Fatal("a retirement targeting another rule must not block this one")
	}
	if !TombstoneBlocksConfirmedHard(ts3, "lr-aaaaaaaaaa") {
		t.Fatal("an explicit retirement targeting this rule must block it")
	}
	if TombstoneBlocksConfirmedHard(ts3, "  ") {
		t.Fatal("an empty rule ID must never be blocked")
	}
}

func TestFormatHardAuditLogIsTextFree(t *testing.T) {
	ev := HardAuditEvent{
		TS: "2026-12-11T00:00:00Z", Layer: "overview", ID: "ov:aaaaaaaaaa", Op: "era_close",
		From: "core_stable", To: "era_closed", HardBefore: false, HardAfter: false,
		Reason: "quiet_window_elapsed", CoveredBy: "lr-aaaaaaaaaa",
	}
	line := FormatHardAuditLog(ev)
	if !strings.HasPrefix(line, HardAuditLogPrefix) {
		t.Fatalf("audit line lacks prefix: %q", line)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(line, HardAuditLogPrefix)), &payload); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"ts": true, "layer": true, "id": true, "op": true, "from": true, "to": true,
		"hard_before": true, "hard_after": true, "reason": true, "covered_by": true,
	}
	for key := range payload {
		if !allowed[key] {
			t.Fatalf("unexpected audit JSON key %q", key)
		}
	}
	if len(payload) != len(allowed) {
		t.Fatalf("populated audit event wrote %d keys, want %d: %v", len(payload), len(allowed), payload)
	}
	assertNoFreeFormFields(t, reflect.TypeOf(HardAuditEvent{}))
}

func TestFormatHardAuditLogFillsTimestampAndAcceptsNewOp(t *testing.T) {
	line := FormatHardAuditLog(HardAuditEvent{
		Layer: "ledger", ID: "lr-aaaaaaaaaa", Op: "explicit_user_update",
	})
	raw := strings.TrimPrefix(line, HardAuditLogPrefix)
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if ts, _ := payload["ts"].(string); ts == "" {
		t.Fatalf("empty timestamp was not filled: %v", payload)
	}
	if op, _ := payload["op"].(string); op != "explicit_user_update" {
		t.Fatalf("new op = %v, want explicit_user_update", payload["op"])
	}
}

func assertNoFreeFormFields(t *testing.T, typ reflect.Type) {
	t.Helper()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		t.Fatalf("%s is not a struct", typ)
	}
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		jsonName := strings.Split(f.Tag.Get("json"), ",")[0]
		for _, name := range []string{f.Name, jsonName} {
			lower := strings.ToLower(name)
			for _, banned := range []string{"text", "quote", "summary", "title", "body", "preview", "wording", "content"} {
				if strings.Contains(lower, banned) {
					t.Fatalf("%s.%s (json %q) contains forbidden free-form field token %q", typ.Name(), f.Name, jsonName, banned)
				}
			}
		}
	}
}
