package portrait

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestApplicabilityMergePortraitPreservesGuardrailOriginSpace(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"pt-guard-1": {
				ID: "pt-guard-1", Facet: entry.Persona, Grain: entry.Class, Type: "boundary",
				Text:            "Do not bring the compost schedule into seed swap meetings.",
				Status:          entry.Stable,
				Origin:          entry.SelfReport,
				GuardrailExempt: true,
				OriginSpace:     "synth-life",
				Count:           2,
				First:           "2026-11-10",
				Last:            "2026-12-01",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/pt-1", Day: "2026-12-01",
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
					Space: "synth-life",
					Quote: "Keep the compost schedule out of seed swap meetings.",
				}},
			},
		},
	}
	ledgerItems := []entry.ResidentLedgerItem{{
		ID: "lg-synth-1", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive,
		Text: "Keep pruning reminders out of harvest reviews.", GuardrailExempt: true,
		OriginSpace: "synth-life", EvidenceCount: 2, LastEvidenceAt: "2026-12-04",
		CoveredIDs: []string{"pt-guard-1"},
	}}

	// 1. On mode preserves OriginSpace across Build, Normalize, Save/LoadExisting, and ExportView,
	//    while keeping GuardrailExempt=true and Categories empty.
	dir := t.TempDir()
	pOn, err := Refresh(context.Background(), st, dir, RefreshOptions{
		Now:                func() time.Time { return fixedNow },
		Lang:               "en",
		DataThrough:        "2026-12-06",
		LedgerItems:        ledgerItems,
		SkipModel:          true,
		ApplicabilityMerge: ApplicabilityMergeOn,
	})
	if err != nil {
		t.Fatalf("Refresh on: %v", err)
	}
	loaded, err := LoadExisting(dir)
	if err != nil || loaded == nil {
		t.Fatalf("LoadExisting: %v", err)
	}
	if !loaded.PreserveGuardrailOrigin {
		t.Fatal("expected PreserveGuardrailOrigin=true after Save/LoadExisting")
	}
	sec, ok := loaded.Section(entry.PortraitDimGuardrails)
	if !ok || len(sec.Claims) != 1 {
		t.Fatalf("expected 1 guardrail claim, got %+v", sec)
	}
	cl := sec.Claims[0]
	if cl.OriginSpace != "synth-life" || !cl.GuardrailExempt || len(cl.Categories) != 0 {
		t.Fatalf("on-mode guardrail claim mismatch: %+v", cl)
	}
	ev := loaded.ExportView()
	if len(ev.Claims) != 1 || ev.Claims[0].OriginSpace != "synth-life" || !ev.Claims[0].GuardrailExempt || len(ev.Claims[0].Categories) != 0 {
		t.Fatalf("on-mode ExportView guardrail mismatch: %+v", ev.Claims)
	}
	_ = pOn

	// 2. Rollback to off via Refresh clears OriginSpace again cleanly.
	pOff, err := Refresh(context.Background(), st, dir, RefreshOptions{
		Now:                func() time.Time { return fixedNow.Add(time.Hour) },
		Lang:               "en",
		DataThrough:        "2026-12-06",
		LedgerItems:        ledgerItems,
		SkipModel:          true,
		ApplicabilityMerge: ApplicabilityMergeOff,
	})
	if err != nil {
		t.Fatalf("Refresh off rollback: %v", err)
	}
	if pOff.PreserveGuardrailOrigin {
		t.Fatal("rollback to off must clear PreserveGuardrailOrigin")
	}
	if secOff, _ := pOff.Section(entry.PortraitDimGuardrails); secOff.Claims[0].OriginSpace != "" {
		t.Fatalf("off mode must clear guardrail OriginSpace, got %q", secOff.Claims[0].OriginSpace)
	}

	// 3. Shadow keeps off's effective result; only a save appends one snapshot
	//    of claim ids, and an unchanged save appends nothing.
	shadowDir := t.TempDir()
	pSh := Build(st, BuildOptions{
		Now:                fixedNow,
		Lang:               "en",
		DataThrough:        "2026-12-06",
		LedgerItems:        ledgerItems,
		ApplicabilityMerge: ApplicabilityMergeShadow,
	})
	if secSh, _ := pSh.Section(entry.PortraitDimGuardrails); secSh.Claims[0].OriginSpace != "" {
		t.Fatalf("shadow mode must clear guardrail OriginSpace, got %q", secSh.Claims[0].OriginSpace)
	}
	if ents, _ := os.ReadDir(shadowDir); len(ents) != 0 {
		t.Fatal("a build alone must not write anything")
	}
	opts := RefreshOptions{Now: func() time.Time { return fixedNow }, Lang: "en", DataThrough: "2026-12-06",
		LedgerItems: ledgerItems, SkipModel: true, ApplicabilityMerge: ApplicabilityMergeShadow}
	for i := 0; i < 2; i++ {
		if _, err := Refresh(context.Background(), st, shadowDir, opts); err != nil {
			t.Fatalf("Refresh shadow %d: %v", i, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(shadowDir, ShadowFile))
	if err != nil {
		t.Fatalf("read portrait shadow file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 {
		t.Fatalf("want one snapshot line, got %d", len(lines))
	}
	var snap ShadowSnapshot
	if err := json.Unmarshal([]byte(lines[0]), &snap); err != nil {
		t.Fatalf("unmarshal portrait shadow: %v", err)
	}
	secSh, _ := pSh.Section(entry.PortraitDimGuardrails)
	if snap.Counts["guardrail_origin_kept"] != len(snap.GuardrailOriginKept) || !slices.Contains(snap.GuardrailOriginKept, secSh.Claims[0].ID) {
		t.Fatalf("snapshot %+v does not list guardrail claim %s", snap, secSh.Claims[0].ID)
	}
}
