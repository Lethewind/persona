package export

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestPreviewReleasesScopedLookupLease(t *testing.T) {
	dir := t.TempDir()
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	asOf := "2026-12-14"
	stFile.Lock()
	for i := 0; i < 6; i++ {
		cid := fmt.Sprintf("cold-prev-%03d", i)
		stFile.S.Entries[cid] = &entry.Entry{
			ID:     cid,
			Text:   fmt.Sprintf("Archived preview backing %03d", i),
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Origin: entry.Behavior,
			Status: entry.Dormant,
			First:  "2026-08-01",
			Last:   "2026-08-05",
			Count:  1,
		}
		hid := fmt.Sprintf("hot-prev-%03d", i)
		stFile.S.Entries[hid] = &entry.Entry{
			ID:      hid,
			Text:    fmt.Sprintf("Prefer concise preview output for area %03d", i),
			Facet:   entry.Workflow,
			Kind:    entry.KindRule,
			Grain:   entry.Class,
			Members: []string{cid},
			Origin:  entry.SelfReport,
			Status:  entry.Stable,
			First:   asOf,
			Last:    asOf,
			Count:   1,
			Vt:      &entry.ValidTime{F: "2020-01-01", T: "2020-06-01"},
		}
	}
	stFile.S.ActiveDays = []string{asOf}
	if err := stFile.Save(); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	if err := stFile.Retier(asOf); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	stFile.Unlock()
	if err := stFile.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if !reopened.S.HasColdStore() {
		t.Fatal("expected cold store after Retier")
	}

	var scans atomic.Int64
	reopened.S.ColdScanHook = func() { scans.Add(1) }

	src := &exitline.ClaimsSource{
		Mode:           exitline.ClaimsReadOn,
		Lookup:         store.EntryLookup(reopened.S),
		LookupUncached: true,
	}
	// 1. Pre-aggregated state after Retier resolves ColdClaims with 0 cold segment scans.
	readyFiles, err := Preview(context.Background(), reopened.S, Options{
		Dir:          dir,
		Lang:         "en",
		Loc:          time.UTC,
		ClaimsSource: src,
	})
	if err != nil {
		t.Fatalf("Preview (pre-aggregated) failed: %v", err)
	}
	if got := scans.Load(); got != 0 {
		t.Fatalf("Preview (pre-aggregated) ColdScanHook = %d, want 0", got)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after pre-aggregated Preview = %d, want 0", refs)
	}

	// 2. Unmigrated ColdClaims (ColdClaimsVersion == 0) with sparse entries_index
	// resolves cold members under a scoped lease with 0 full segment scans, releases
	// the lease on exit, and produces byte-identical Preview files.
	for _, e := range reopened.S.Entries {
		if e != nil {
			e.InvalidateColdClaimsSummary()
		}
	}
	scans.Store(0)
	sparseFiles, err := Preview(context.Background(), reopened.S, Options{
		Dir:          dir,
		Lang:         "en",
		Loc:          time.UTC,
		ClaimsSource: src,
	})
	if err != nil {
		t.Fatalf("Preview (unmigrated with sparse index) failed: %v", err)
	}
	if got := scans.Load(); got != 0 {
		t.Fatalf("Preview (unmigrated with sparse index) ColdScanHook = %d, want 0", got)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(reopened.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after sparse-index Preview = %d, want 0", refs)
	}
	readyJSON, _ := json.Marshal(readyFiles)
	sparseJSON, _ := json.Marshal(sparseFiles)
	if !bytes.Equal(readyJSON, sparseJSON) {
		t.Fatalf("Preview output diverged between ColdClaims summary and sparse-index read:\nready:  %s\nsparse: %s", readyJSON, sparseJSON)
	}

	// 3. Legacy snapshot without entries_index falls back to full cold-segment scan
	// under a scoped lease (1 scan), releases the lease on exit, and stays byte-identical.
	manPath := filepath.Join(dir, "cold", "manifest.json")
	rawMan, err := os.ReadFile(manPath)
	if err != nil {
		t.Fatal(err)
	}
	var man map[string]any
	if err := json.Unmarshal(rawMan, &man); err != nil {
		t.Fatal(err)
	}
	if segs, ok := man["segments"].([]any); ok {
		kept := make([]any, 0, len(segs))
		for _, item := range segs {
			m, _ := item.(map[string]any)
			if m["kind"] == "entries_index" {
				continue
			}
			kept = append(kept, item)
		}
		man["segments"] = kept
	}
	strippedMan, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manPath, strippedMan, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyStore, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = legacyStore.Close() })
	for _, e := range legacyStore.S.Entries {
		if e != nil {
			e.InvalidateColdClaimsSummary()
		}
	}
	var legacyScans atomic.Int64
	legacyStore.S.ColdScanHook = func() { legacyScans.Add(1) }
	legacySrc := &exitline.ClaimsSource{
		Mode:           exitline.ClaimsReadOn,
		Lookup:         store.EntryLookup(legacyStore.S),
		LookupUncached: true,
	}
	legacyFiles, err := Preview(context.Background(), legacyStore.S, Options{
		Dir:          dir,
		Lang:         "en",
		Loc:          time.UTC,
		ClaimsSource: legacySrc,
	})
	if err != nil {
		t.Fatalf("Preview (legacy fallback) failed: %v", err)
	}
	if got := legacyScans.Load(); got != 1 {
		t.Fatalf("Preview (legacy fallback) ColdScanHook = %d, want 1", got)
	}
	if refs := store.ScopedEntryLookupLeaseRefs(legacyStore.S); refs != 0 {
		t.Fatalf("ScopedEntryLookupLeaseRefs after legacy Preview = %d, want 0", refs)
	}
	legacyJSON, _ := json.Marshal(legacyFiles)
	if !bytes.Equal(readyJSON, legacyJSON) {
		t.Fatalf("Preview output diverged between ColdClaims summary and legacy cold-segment read:\nready:  %s\nlegacy: %s", readyJSON, legacyJSON)
	}
}
