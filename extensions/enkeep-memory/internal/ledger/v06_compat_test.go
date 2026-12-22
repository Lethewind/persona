package ledger

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestV06LedgerLegacyJSONCompatibilityAndInvariants(t *testing.T) {
	// Verify status enum stability: no new status enum values; existing HardViolationPromoted remains intact.
	if len(RuleStatuses) != 5 {
		t.Fatalf("RuleStatuses len = %d, want 5 (%v)", len(RuleStatuses), RuleStatuses)
	}
	if HardViolationPromoted != "violation_promoted" {
		t.Fatalf("HardViolationPromoted = %q, want %q", HardViolationPromoted, "violation_promoted")
	}

	// Legacy 0.5.4 ledger-state.json snapshot without any v0.6 fields.
	legacyJSON := `{
		"version": 1,
		"rules": {
			"lr-0123456789": {
				"id": "lr-0123456789",
				"kind": "rule",
				"scope": "global",
				"polarity": "check",
				"text": "Verify soil moisture readings before summarizing beds",
				"compact_text": "Verify soil before summarizing",
				"status": "proposed",
				"origin": "extracted",
				"evidence_ids": ["i-1"],
				"evidence_count": 1,
				"distinct_days": ["2026-11-10"],
				"distinct_scenes": ["chats/demo-1"],
				"violation_count": 0,
				"recent_violations_14d": 0,
				"counter_count": 0,
				"first_seen": "2026-11-10",
				"last_evidence_at": "2026-11-10"
			}
		},
		"updated_at": "2026-11-10T00:00:00Z"
	}`

	var st State
	if err := json.Unmarshal([]byte(legacyJSON), &st); err != nil {
		t.Fatalf("unmarshal legacy 0.5.4 ledger state failed: %v", err)
	}
	r := st.Rules["lr-0123456789"]
	if r == nil {
		t.Fatal("missing decoded rule lr-0123456789")
	}
	if r.Status != StatusProposed || !slices.Equal(r.DistinctDays, []string{"2026-11-10"}) {
		t.Fatalf("unexpected decoded rule: status=%q days=%v", r.Status, r.DistinctDays)
	}
	if len(r.HydratedDays) != 0 || len(r.HydratedWeeks) != 0 || len(r.HydratedSceneTypes) != 0 ||
		r.PromotionBasis != nil || r.PermissionPolarity != "" || r.SupersedesRuleID != "" || r.ReviewBy != "" {
		t.Fatalf("legacy rule unexpectedly populated v0.6 fields: %+v", r)
	}
	if len(st.RejectedLineages) != 0 {
		t.Fatalf("legacy state unexpectedly populated RejectedLineages: %+v", st.RejectedLineages)
	}

	// Re-marshaling legacy state must omit all unset v0.6 omitempty keys.
	out, err := json.Marshal(&st)
	if err != nil {
		t.Fatalf("marshal legacy ledger state failed: %v", err)
	}
	raw := string(out)
	for _, key := range []string{
		"hydrated_days", "hydrated_weeks", "hydrated_scene_types",
		"promotion_basis", "permission_polarity", "supersedes_rule_id",
		"review_by", "rejected_lineages",
	} {
		if strings.Contains(raw, `"`+key+`"`) {
			t.Fatalf("re-marshaled legacy ledger unexpectedly emitted %q: %s", key, raw)
		}
	}
}

func TestV06LedgerForwardCompatibleFieldIsolation(t *testing.T) {
	// Forward compatibility: Hydrated* fields stay isolated from 0.5.4 DistinctDays so rolling back to 0.5.4
	// never triggers wider auto-promotion on subsequent Record() calls.
	st := NewState()
	st.Rules["lr-0123456789"] = &LedgerRule{
		ID:                 "lr-0123456789",
		Kind:               KindRule,
		Scope:              "global",
		Text:               "Check release checklist before deploying",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		ConfirmedBy:        "evidence_auto",
		EvidenceIDs:        []string{"i-1"},
		EvidenceCount:      1,
		DistinctDays:       []string{"2026-11-10"},
		FirstSeen:          "2026-11-10",
		LastEvidenceAt:     "2026-11-10",
		HydratedDays:       []string{"2026-11-01", "2026-11-10", "2026-11-20"},
		HydratedWeeks:      []string{"2026-W44", "2026-W46", "2026-W47"},
		HydratedSceneTypes: []string{"assistant_chat", "human_session"},
		PromotionBasis: &PromotionBasis{
			ISOWeeks:   3,
			SceneTypes: []string{"assistant_chat", "human_session"},
			QuoteIDs:   []string{"i-1"},
			Method:     PromotionMethod1107Strict,
		},
		PermissionPolarity: PermissionRestrictOrVerify,
		SupersedesRuleID:   "lr-old0000001",
		ReviewBy:           "2027-01-31",
	}
	st.RejectedLineages = []entry.LineageTombstone{
		entry.NewLineageTombstone("lg-9999999999", []string{"i-z", "i-a"}, "2026-12-01", "user_rejected"),
	}

	if NormalizePermissionPolarity(" GRANT_OR_RELAX ") != PermissionGrantOrRelax ||
		NormalizePermissionPolarity("restrict_or_verify") != PermissionRestrictOrVerify ||
		NormalizePermissionPolarity("neutral") != PermissionNeutral ||
		NormalizePermissionPolarity("invalid") != "" {
		t.Fatal("NormalizePermissionPolarity mismatch")
	}

	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal v0.6 ledger state failed: %v", err)
	}

	// Simulate a 0.5.4 reader decoding only legacy fields.
	var legacyState struct {
		Version int `json:"version"`
		Rules   map[string]struct {
			ID           string     `json:"id"`
			Status       RuleStatus `json:"status"`
			ConfirmedBy  string     `json:"confirmed_by"`
			DistinctDays []string   `json:"distinct_days"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &legacyState); err != nil {
		t.Fatalf("0.5.4 reader failed to decode v0.6 ledger: %v", err)
	}
	lr := legacyState.Rules["lr-0123456789"]
	if lr.Status != StatusActive || lr.ConfirmedBy != "evidence_auto" {
		t.Fatalf("0.5.4 reader saw status=%q confirmed_by=%q", lr.Status, lr.ConfirmedBy)
	}
	if !slices.Equal(lr.DistinctDays, []string{"2026-11-10"}) {
		t.Fatalf("0.5.4 DistinctDays polluted: %v", lr.DistinctDays)
	}

	// Deep Clone preserves all v0.6 fields with slice isolation.
	cp := st.Clone()
	cpr := cp.Rules["lr-0123456789"]
	if cpr == nil || cpr.PromotionBasis == nil || cpr.PromotionBasis.ISOWeeks != 3 ||
		cpr.PromotionBasis.Method != PromotionMethod1107Strict ||
		cpr.PermissionPolarity != PermissionRestrictOrVerify ||
		cpr.SupersedesRuleID != "lr-old0000001" || cpr.ReviewBy != "2027-01-31" ||
		!slices.Equal(cpr.HydratedDays, []string{"2026-11-01", "2026-11-10", "2026-11-20"}) ||
		!slices.Equal(cpr.HydratedWeeks, []string{"2026-W44", "2026-W46", "2026-W47"}) ||
		!slices.Equal(cpr.HydratedSceneTypes, []string{"assistant_chat", "human_session"}) ||
		len(cp.RejectedLineages) != 1 || !slices.Equal(cp.RejectedLineages[0].EvidenceIDs, []string{"i-a", "i-z"}) {
		t.Fatalf("cloned v0.6 ledger mismatch: %+v", cpr)
	}
	cpr.HydratedDays[0] = "2099-01-01"
	if st.Rules["lr-0123456789"].HydratedDays[0] != "2026-11-01" {
		t.Fatal("mutating cloned HydratedDays mutated original")
	}
}

// TestLedgerResidualTriggersLoadSaveRoundtrip verifies legacy triggers compatibility:
// an older ledger-state.json carrying a residual "triggers" key loads cleanly via LoadState,
// preserves every other rule field across SaveState/LoadState roundtrip with 0 loss, and omits "triggers".
func TestLedgerResidualTriggersLoadSaveRoundtrip(t *testing.T) {
	dir := t.TempDir()
	clean := NewState()
	clean.UpdatedAt = "2026-11-20T00:00:00Z"
	clean.Rules["lr-legacy-1"] = &LedgerRule{
		ID:                 "lr-legacy-1",
		Kind:               KindRule,
		Scope:              "project:amber-kiln",
		Polarity:           "check",
		Text:               "Check amber-kiln pyrometer zero-point before firing.",
		CompactText:        "Check pyrometer zero-point before firing",
		Status:             StatusActive,
		Origin:             OriginExtracted,
		ConfirmedBy:        "evidence_auto",
		EvidenceIDs:        []string{"t-1", "t-2"},
		EvidenceCount:      2,
		DistinctDays:       []string{"2026-11-10", "2026-11-20"},
		DistinctScenes:     []string{"chats/kiln-1"},
		Subjects:           []string{"amber-kiln", "pyrometer"},
		FirstSeen:          "2026-11-10",
		LastEvidenceAt:     "2026-11-20",
		HydratedDays:       []string{"2026-11-10", "2026-11-20"},
		HydratedWeeks:      []string{"2026-W46", "2026-W47"},
		HydratedSceneTypes: []string{"assistant_chat"},
		PermissionPolarity: PermissionRestrictOrVerify,
	}
	cleanBytes, err := json.Marshal(clean)
	if err != nil {
		t.Fatalf("marshal clean ledger: %v", err)
	}

	// Inject residual "triggers" key onto lr-legacy-1 as an older snapshot might contain.
	var doc map[string]any
	if err := json.Unmarshal(cleanBytes, &doc); err != nil {
		t.Fatalf("unmarshal to map: %v", err)
	}
	rulesMap := doc["rules"].(map[string]any)
	ruleObj := rulesMap["lr-legacy-1"].(map[string]any)
	ruleObj["triggers"] = map[string]any{
		"v":        1,
		"priority": 850,
		"basis":    "legacy-ledger-basis",
		"source":   "model",
		"clauses":  []map[string]any{{"all": []string{"pyrometer", "firing"}}},
	}
	legacyBytes, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal legacy ledger: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, File), legacyBytes, 0o600); err != nil {
		t.Fatalf("write legacy ledger: %v", err)
	}

	loaded, err := LoadState(dir)
	if err != nil {
		t.Fatalf("LoadState with residual triggers failed: %v", err)
	}
	if err := SaveState(dir, loaded); err != nil {
		t.Fatalf("SaveState roundtrip failed: %v", err)
	}
	savedRaw, err := os.ReadFile(filepath.Join(dir, File))
	if err != nil {
		t.Fatalf("read saved ledger: %v", err)
	}
	if strings.Contains(string(savedRaw), `"triggers"`) {
		t.Fatalf("saved ledger must drop residual triggers key: %s", savedRaw)
	}
	reloaded, err := LoadState(dir)
	if err != nil {
		t.Fatalf("reload saved ledger: %v", err)
	}
	reloadedBytes, err := json.Marshal(reloaded)
	if err != nil {
		t.Fatalf("marshal reloaded ledger: %v", err)
	}
	if string(reloadedBytes) != string(cleanBytes) {
		t.Fatalf("ledger roundtrip loss detected:\ngot:  %s\nwant: %s", reloadedBytes, cleanBytes)
	}
}
