package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestMemprofProdAndOfflineEndToEnd(t *testing.T) {
	if isServeArgs([]string{"memprof"}) {
		t.Fatalf("memprof must be treated as an offline CLI subcommand, not serve")
	}

	snapDir := t.TempDir()
	st := &store.State{
		Version:    store.Version,
		ActiveDays: []string{"2026-10-01", "2026-11-01", "2026-11-15"},
		Entries: map[string]*entry.Entry{
			"i-stable-1": {
				ID:     "i-stable-1",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Text:   "Always verify release checksum before deployment.",
				First:  "2026-10-01",
				Last:   "2026-11-15",
				Count:  4,
				Status: entry.Stable,
				Origin: entry.Behavior,
				Impact: entry.Impact{Moment: "use_object", Action: "verify checksum", Object: "release"},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "assistant/a1", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "check hash first"},
					{Source: entry.SrcAgent, Ref: "agents/host/s1", Day: "2026-11-15", Who: entry.WhoSelf, Role: "user", Quote: "verify checksum"},
				},
			},
			"i-dormant-1": {
				ID:     "i-dormant-1",
				Facet:  entry.World,
				Grain:  entry.Action,
				Text:   "Old server migration note from last quarter.",
				First:  "2026-08-01",
				Last:   "2026-08-01",
				Count:  1,
				Status: entry.Dormant,
				Origin: entry.Behavior,
				Impact: entry.Impact{Moment: "kb_lookup", Action: "recall note", Object: "server"},
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Ref: "chats/c1", Day: "2026-08-01", Who: entry.WhoSelf, Role: "user", Quote: "old note"},
				},
			},
			"i-cand-old": {
				ID:     "i-cand-old",
				Facet:  entry.Workflow,
				Grain:  entry.Action,
				Text:   "Candidate workflow entry older than 30 days.",
				First:  "2026-10-01",
				Last:   "2026-10-02",
				Count:  1,
				Status: entry.Candidate,
				Origin: entry.Behavior,
				Impact: entry.Impact{Moment: "task_start", Action: "confirm plan"},
			},
		},
		Digests: map[string]*store.Digest{
			"chats/c1@2026-10-01": {Chat: "chats/c1", Day: "2026-10-01", Key: "k1", Points: []store.Point{{Text: "historical summary"}}},
			"chats/c1@2026-11-15": {Chat: "chats/c1", Day: "2026-11-15", Key: "k2", Points: []store.Point{{Text: "recent summary"}}},
		},
	}
	mustWriteJSON(t, filepath.Join(snapDir, "state.json"), st)

	ls := &ledger.State{
		Version: ledger.StateVersion,
		Rules: map[string]*ledger.LedgerRule{
			"lr-demo-1": {
				ID:             "lr-demo-1",
				Kind:           ledger.KindRule,
				Text:           "Always water the ferns on the north porch.",
				Scope:          "global",
				Status:         ledger.StatusActive,
				FirstSeen:      "2026-10-01",
				LastEvidenceAt: "2026-11-10",
				DistinctDays:   []string{"2026-10-01", "2026-10-15", "2026-11-01", "2026-11-10"},
			},
		},
	}
	mustWriteJSON(t, filepath.Join(snapDir, "ledger-state.json"), ls)

	casesPath := filepath.Join(t.TempDir(), "collab.json")
	mustWriteJSON(t, casesPath, collabSet{
		Incidents: []collabIncident{
			{ID: "m-demo-1", Source: "memory", Day: "2026-11-16", Kind: "corrected", Situation: "Tidying the porch.", Mistake: "Skipped the ferns", Want: "Water ferns on the north porch"},
		},
	})

	outDir := t.TempDir()
	err := memprofCmd([]string{
		"-state-dir", snapDir,
		"-mode", "all",
		"-memguard", "none",
		"-cases", casesPath,
		"-budgets", "4096,16384",
		"-arms", "resident,decisions-query-sim",
		"-promote-mode", "active",
		"-write-pprof",
		"-out", outDir,
		"-label", "unit",
	})
	if err != nil {
		t.Fatalf("memprofCmd failed: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(outDir, "memprof-unit.json"))
	if err != nil {
		t.Fatalf("read memprof json: %v", err)
	}
	var rep memprofFullReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatalf("unmarshal memprof json: %v", err)
	}
	if rep.Prod == nil || rep.Daily == nil || rep.Offline == nil {
		t.Fatalf("expected prod, daily, and offline sections in memprof report")
	}
	if len(rep.Daily.Stages) < 6 || rep.Daily.FullEntriesAfterCold != 3 {
		t.Fatalf("unexpected daily memprof stages=%d entries=%d", len(rep.Daily.Stages), rep.Daily.FullEntriesAfterCold)
	}
	if len(rep.Prod.Stages) < 7 {
		t.Fatalf("expected >=7 prod stages, got %d", len(rep.Prod.Stages))
	}
	if len(rep.Prod.EntriesBreakdown) != 3 {
		t.Fatalf("expected 3 (status, grain) buckets, got %d", len(rep.Prod.EntriesBreakdown))
	}
	if len(rep.Prod.DropAblation) < 10 {
		t.Fatalf("expected >=10 sequential drop ablation steps, got %d", len(rep.Prod.DropAblation))
	}
	if rep.Prod.CacheClearCheck == nil || rep.Prod.CacheClearCheck.RetainedAfterClear != 0 {
		t.Fatalf("expected ClearPagePoolCache to retain 0 snapshot pointers, got %+v", rep.Prod.CacheClearCheck)
	}
	if len(rep.Prod.ProfileFiles) == 0 {
		t.Fatalf("expected at least one written prod .heap.pprof file")
	}
	for _, pf := range rep.Prod.ProfileFiles {
		fi, err := os.Stat(filepath.Join(outDir, pf))
		if err != nil || fi.Size() == 0 {
			t.Fatalf("expected non-empty profile %s: err=%v", pf, err)
		}
	}
	if len(rep.Offline.Stages) < 5 || rep.Offline.DayCount != 1 {
		t.Fatalf("unexpected offline memprof stages=%d days=%d", len(rep.Offline.Stages), rep.Offline.DayCount)
	}
}
