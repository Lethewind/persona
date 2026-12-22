package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona/sdk/go/wire"
)

// synthMeadowKB is an in-memory English synthetic KB source for checkpoint throttling
// and crash-recovery tests.
type synthMeadowKB struct {
	entries []wire.KBEntry
	details map[string]wire.KBDetail
	days    map[string]wire.KBDayResult
}

func (s *synthMeadowKB) List(_ context.Context, kind string) ([]wire.KBEntry, error) {
	if kind == "chats" {
		return s.entries, nil
	}
	return nil, nil
}

func (s *synthMeadowKB) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if d, ok := s.details[kind+"/"+id]; ok {
		return d, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}

func (s *synthMeadowKB) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if r, ok := s.days[chat+"@"+day]; ok {
		return r, nil
	}
	return wire.KBDayResult{Day: day}, nil
}

func (s *synthMeadowKB) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return s.entries, nil
}

func (s *synthMeadowKB) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}

func (s *synthMeadowKB) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Meadow Keeper"}, nil
}

var meadowUnitTopics = []struct {
	place   string
	subject string
	detail  string
}{
	{"Amber Windmill", "windmill brass gear", "lubricate bronze bearings"},
	{"Cobalt Lighthouse", "lighthouse prism lens", "polish quartz mirrors"},
	{"Cedar Boathouse", "boathouse timber latch", "tighten copper bolts"},
	{"Granite Pier", "granite mooring bollard", "coil hemp hawser"},
	{"Birch Orchard", "orchard trellis wire", "prune apple branches"},
	{"Silver Observatory", "telescope dome shutter", "calibrate star chart"},
	{"Maple Foundry", "foundry clay crucible", "inspect bellows valve"},
	{"Willow Greenhouse", "greenhouse mist nozzle", "measure soil moisture"},
	{"Ochre Belltower", "belltower iron clapper", "check chiming pulley"},
	{"Quartz Quarry", "quarry winch cable", "grease hoist drum"},
	{"Alder Bakery", "bakery brick hearth", "stack seasoned oak"},
	{"Slate Dockyard", "dockyard drydock gate", "drain ballast tank"},
	{"Juniper Apiary", "apiary cedar hive", "scrape honeycomb frame"},
	{"Copper Tannery", "tannery oak vat", "strain bark infusion"},
	{"Pebble Ferry", "ferry rudder chain", "verify lifeboat oar"},
	{"Thistle Loom", "weaving shuttle bobbin", "tension linen warp"},
	{"Basalt Viaduct", "viaduct stone arch", "clear drainage culvert"},
	{"Clover Millpond", "millpond sluice paddle", "oil wooden axle"},
	{"Garnet Glassworks", "glassworks annealing kiln", "sweep silica sand"},
	{"Spruce Shipyard", "shipyard keel block", "caulk pine planking"},
	{"Saffron Spicehouse", "spicehouse mortar pestle", "seal ceramic jar"},
	{"Linden Cistern", "cistern limestone filter", "flush intake screen"},
	{"Flint Forge", "forge anvil hardy", "temper carbon chisel"},
	{"Hazel Smokehouse", "smokehouse alder rack", "regulate flue damper"},
}

func meadowTopic(idx int) struct {
	place   string
	subject string
	detail  string
} {
	return meadowUnitTopics[(idx-1)%len(meadowUnitTopics)]
}

func buildSynthMeadowKB(t *testing.T, day string, count int) *synthMeadowKB {
	t.Helper()
	dayBase, err := time.Parse("2006-01-02", day)
	if err != nil {
		t.Fatal(err)
	}
	dayBase = dayBase.Add(9 * time.Hour)
	kb := &synthMeadowKB{
		entries: make([]wire.KBEntry, 0, count),
		details: make(map[string]wire.KBDetail, count),
		days:    make(map[string]wire.KBDayResult, count),
	}
	for i := 1; i <= count; i++ {
		topic := meadowTopic(i)
		id := fmt.Sprintf("meadow-cove-%03d", i)
		name := fmt.Sprintf("%s %03d", topic.place, i)
		meta, err := json.Marshal(map[string]any{
			"id":     id,
			"source": "synth",
			"kind":   "dm",
			"name":   name,
			"mine":   true,
		})
		if err != nil {
			t.Fatal(err)
		}
		kb.entries = append(kb.entries, wire.KBEntry{
			Kind:    "chats",
			ID:      id,
			Name:    name,
			Updated: dayBase,
			Source:  "synth",
			Extra:   "dm",
		})
		kb.details["chats/"+id] = wire.KBDetail{Kind: "chats", ID: id, Meta: meta}
		kb.days[id+"@"+day] = wire.KBDayResult{
			Day: day,
			Messages: []wire.KBDayMessage{
				{
					N: 1,
					Text: fmt.Sprintf("09:00 %s: Decided to %s for %s at station %03d.",
						norm.Me, topic.detail, topic.subject, i),
				},
				{
					N:    2,
					Text: fmt.Sprintf("09:02 Harbor Scout: Noted %s station %03d note.", topic.place, i),
				},
			},
		}
	}
	return kb
}

type synthClock struct {
	mu  sync.Mutex
	cur time.Time
}

func (sc *synthClock) Now() time.Time {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	return sc.cur
}

func (sc *synthClock) Advance(d time.Duration) {
	sc.mu.Lock()
	sc.cur = sc.cur.Add(d)
	sc.mu.Unlock()
}

// synthMeadowModel emits deterministic English daily answers containing a verified Fact,
// a ledger-eligible workflow guardrail Observation, and optionally a deliberately rejected
// Fact so tests can verify items, entries, ledger sightings, and rejections together.
type synthMeadowModel struct {
	withRejectedFact bool
	clock            *synthClock
	advancePerCall   time.Duration
	onBeforeUnit     func(ctx context.Context, unitIdx int) error

	dailyCalls atomic.Int64
	otherCalls atomic.Int64
}

func (m *synthMeadowModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	if err := ctx.Err(); err != nil {
		return model.Response{}, err
	}
	if req.Step != "daily" {
		m.otherCalls.Add(1)
		// Consolidation / rewrite / other steps return empty valid JSON so Stage 3 stays deterministic.
		return model.Response{Text: `{}`, InTokens: 10, OutTokens: 5}, nil
	}
	var in schema.DailyInput
	if err := json.Unmarshal([]byte(req.User), &in); err != nil {
		return model.Response{}, err
	}
	rawIdx := strings.TrimPrefix(in.Chat, "chats/meadow-cove-")
	idx, _ := strconv.Atoi(rawIdx)
	if m.onBeforeUnit != nil {
		if err := m.onBeforeUnit(ctx, idx); err != nil {
			return model.Response{}, err
		}
	}
	if m.clock != nil && m.advancePerCall > 0 {
		m.clock.Advance(m.advancePerCall)
	}
	m.dailyCalls.Add(1)

	topic := meadowTopic(idx)
	quote := fmt.Sprintf("Decided to %s for %s at station %03d", topic.detail, topic.subject, idx)
	facts := []schema.Item{
		{
			Claim:        quote,
			About:        fmt.Sprintf("%s %03d", topic.place, idx),
			Kind:         "decision",
			Moment:       "task_start",
			Impact:       fmt.Sprintf("Prepare workshop tools for %s maintenance at station %03d", topic.place, idx),
			ImpactObject: fmt.Sprintf("%s %03d", topic.place, idx),
			Domain:       "work",
			Confidence:   "high",
			Evidence:     []schema.Evidence{{N: 1, Quote: quote}},
		},
	}
	if m.withRejectedFact {
		facts = append(facts, schema.Item{
			Claim:        fmt.Sprintf("Fabricated ungrounded claim for %s station %03d", topic.place, idx),
			About:        fmt.Sprintf("%s %03d", topic.place, idx),
			Kind:         "decision",
			Moment:       "task_start",
			Impact:       "Skip ungrounded workshop dispatch step",
			ImpactObject: topic.place,
			Domain:       "work",
			Confidence:   "high",
			Evidence:     []schema.Evidence{{N: 99, Quote: "nonexistent quote for synthetic rejection test"}},
		})
	}
	obs := []schema.Observation{
		{
			Facet:      "workflow",
			Type:       "guardrail",
			Text:       fmt.Sprintf("Always %s for %s at %s station %03d", topic.detail, topic.subject, topic.place, idx),
			Situation:  fmt.Sprintf("Servicing %s at %s station %03d", topic.subject, topic.place, idx),
			Choice:     fmt.Sprintf("%s for %s at %s", topic.detail, topic.subject, topic.place),
			Domain:     "work",
			Scope:      "global",
			Durable:    true,
			Confidence: "high",
			Impact: schema.ObsImpact{
				Moment: "task_start",
				Action: fmt.Sprintf("Remind workshop crew with maintenance checklist for %s unit %03d", topic.place, idx),
				Object: fmt.Sprintf("%s %03d", topic.place, idx),
			},
			Evidence: []schema.Evidence{{N: 1, Quote: quote}},
		},
	}
	out := struct {
		Summary      []schema.Point       `json:"summary"`
		Facts        []schema.Item        `json:"facts"`
		Mentions     []schema.Mention     `json:"mentions"`
		Assertions   []schema.Assertion   `json:"assertions"`
		Observations []schema.Observation `json:"observations"`
	}{
		Summary: []schema.Point{{
			Text:     fmt.Sprintf("Maintenance plan confirmed for %s station %03d", topic.place, idx),
			Evidence: []schema.Evidence{{N: 1, Quote: quote}},
		}},
		Facts:        facts,
		Mentions:     []schema.Mention{},
		Assertions:   []schema.Assertion{},
		Observations: obs,
	}
	b, err := json.Marshal(out)
	if err != nil {
		return model.Response{}, err
	}
	return model.Response{Text: string(b), InTokens: 120, OutTokens: 80}, nil
}

func openTieredMeadowCurator(t *testing.T, dir string, kb kbsrc.Source, m model.Model, clock *synthClock, workers int, compact bool) *Curator {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	st.Now = clock.Now
	if compact && !st.HasDoneIndex() {
		st.Lock()
		st.S.Installed = clock.Now().UTC().Format(time.RFC3339)
		st.S.Done["seed-meadow-done"] = &store.Done{
			Key: "seed-meadow-done", Step: "daily", Chat: "chats/meadow-seed", Day: "2026-11-28",
			At: clock.Now().UTC().Format(time.RFC3339), Raw: "seed-meadow-done.json",
			Prompt: schema.DailyPrompt, Ruleset: schema.Ruleset,
		}
		st.S.Items["i-meadow-seed"] = &store.Item{
			ID: "i-meadow-seed", Class: store.Fact, Claim: "Seed lantern cove item",
			Status: "candidate", FirstSeen: "2026-11-28", LastSeen: "2026-11-28",
		}
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if _, err := st.CompactState("2026-11-30", false); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()
	}
	cfg := Defaults()
	cfg.Mode = "shadow"
	cfg.StanceV2Mode = StanceV2Off
	cfg.Language = "en"
	cfg.Graph = true
	cfg.Tiers = true
	cfg.AdmitAllBelowTokens = 0
	return &Curator{
		Src:     kb,
		Model:   m,
		St:      st,
		Cfg:     cfg,
		Loc:     time.UTC,
		Lang:    "en",
		Now:     clock.Now,
		Workers: workers,
	}
}

func copyDirTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(path string, info os.FileInfo, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err != nil {
		t.Fatal(err)
	}
}

func loadAllSidecarItems(t *testing.T, st *store.Store) map[string]*store.Item {
	t.Helper()
	st.Lock()
	defer st.Unlock()
	rel, err := st.AcquireItems()
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	out := make(map[string]*store.Item, len(st.S.Items))
	for id, it := range st.S.Items {
		if it != nil {
			cp := *it
			out[id] = &cp
		}
	}
	return out
}

// TestDailyCheckpointThrottleBoundsSaves pins the full-save upper bound during Stage 2
// unit digestion for both sequential (Workers=1) and prefetched (Workers=4) runs, and
// verifies that a rerun of already-completed units performs zero mid-loop checkpoints.
func TestDailyCheckpointThrottleBoundsSaves(t *testing.T) {
	const (
		day   = "2026-12-06"
		units = 20
	)
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
			kb := buildSynthMeadowKB(t, day, units)
			// Advance 10s per daily call -> 200s total across 20 units (~3 throttle windows).
			// For Workers=4, model calls happen concurrently in prefetch; advance clock inside
			// Complete safely under synthClock.mu.
			mdl := &synthMeadowModel{clock: clock, advancePerCall: 10 * time.Second}
			c := openTieredMeadowCurator(t, dir, kb, mdl, clock, workers, true)

			stateBefore := c.St.StateSaveCount()
			itemsBefore := c.St.ItemsSaveCount()
			preCommit := int64(-1)
			c.DailyStageHook = func(stage string) {
				if stage == DailyStageS4c {
					preCommit = c.St.StateSaveCount() - stateBefore
				}
			}

			run, err := c.RunDaily(context.Background(), day, false)
			c.DailyStageHook = nil
			if err != nil {
				t.Fatalf("RunDaily failed: %v", err)
			}
			if run.Counts["digested"] != units {
				t.Fatalf("digested = %d, want %d", run.Counts["digested"], units)
			}

			stateSaves := c.St.StateSaveCount() - stateBefore
			itemsSaves := c.St.ItemsSaveCount() - itemsBefore
			// Stage 2 keeps its progress in the day's checkpoint: state.json is not written before the commit however
			// long the stage runs, and only the commit and the pass's end write it after that, whatever the unit count.
			if preCommit != 0 {
				t.Fatalf("state.json saves before the commit = %d, want 0 for %d units", preCommit, units)
			}
			if stateSaves < 1 || stateSaves > 2 {
				t.Fatalf("state.json saves = %d, want 1..2 (the commit) for %d units", stateSaves, units)
			}
			if itemsSaves < 1 || itemsSaves > 2 {
				t.Fatalf("items-v3.json saves = %d, want 1..2 for %d units", itemsSaves, units)
			}

			// Re-running the completed day must skip all units with zero model calls and zero Stage-2 checkpoints.
			callsBefore := mdl.dailyCalls.Load()
			stateBeforeRerun := c.St.StateSaveCount()
			itemsBeforeRerun := c.St.ItemsSaveCount()
			run2, err := c.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("second RunDaily failed: %v", err)
			}
			if run2.Counts["digest_unchanged"] != units || run2.Counts["digested"] != 0 {
				t.Fatalf("rerun counts = %v, want digest_unchanged=%d digested=0", run2.Counts, units)
			}
			if mdl.dailyCalls.Load() != callsBefore {
				t.Fatalf("rerun issued %d unexpected daily model calls", mdl.dailyCalls.Load()-callsBefore)
			}
			// Only the normal RunDaily final commit (1 state.json write) and releaseItems (1 items write).
			if got := c.St.StateSaveCount() - stateBeforeRerun; got != 1 {
				t.Fatalf("unchanged rerun state saves = %d, want 1 (end-of-daily only)", got)
			}
			if got := c.St.ItemsSaveCount() - itemsBeforeRerun; got > 1 {
				t.Fatalf("unchanged rerun items saves = %d, want <= 1", got)
			}
		})
	}
}

// TestDailyCrashInThrottleWindowRecoversWithoutLossOrModelCalls simulates an abrupt process
// crash inside an uncommitted throttle window (after units 1..4 wrote raw answers and updated
// memory, before any checkpoint Save flushed state.json/done-index.jsonl). Reopening the
// crashed directory must re-process units 1..4 without losing or duplicating any item/entry
// and without calling the model again for those units (under both Workers=1 and Workers=4).
func TestDailyCrashInThrottleWindowRecoversWithoutLossOrModelCalls(t *testing.T) {
	const (
		day       = "2026-12-06"
		totalN    = 8
		crashAtU  = 5 // crash right as unit 5 begins (units 1..4 finished inside throttle window)
		committed = crashAtU - 1
	)
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			liveDir := t.TempDir()
			crashDir := t.TempDir()
			clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
			kb := buildSynthMeadowKB(t, day, totalN)

			// First run uses Workers=1 with a 5s step so units 1..4 stay strictly inside one 60s
			// throttle window (0 mid-loop saves). Right before unit 5 calls the model, snapshot
			// the live directory to crashDir to simulate an abrupt SIGKILL with no shutdown flush.
			var snapOnce sync.Once
			errSimCrash := errors.New("simulated hard crash in throttle window")
			mdl1 := &synthMeadowModel{
				withRejectedFact: true,
				clock:            clock,
				advancePerCall:   5 * time.Second,
				onBeforeUnit: func(_ context.Context, idx int) error {
					if idx == crashAtU {
						snapOnce.Do(func() {
							copyDirTree(t, liveDir, crashDir)
						})
						return errSimCrash
					}
					return nil
				},
			}
			c1 := openTieredMeadowCurator(t, liveDir, kb, mdl1, clock, 1, true)
			_, _ = c1.RunDaily(context.Background(), day, false)

			// Verify the crashed snapshot has raw files for units 1..4, zero committed Done keys
			// for units 1..4, and zero committed meadow entries in state.json.
			crashedSt, err := store.Open(crashDir)
			if err != nil {
				t.Fatal(err)
			}
			rawEntries, err := os.ReadDir(filepath.Join(crashDir, "raw"))
			if err != nil {
				t.Fatal(err)
			}
			if len(rawEntries) != committed {
				t.Fatalf("crashed raw/ count = %d, want %d", len(rawEntries), committed)
			}
			doneCountBefore, err := crashedSt.DoneCount()
			if err != nil {
				t.Fatal(err)
			}
			if doneCountBefore != 1 { // only seed-meadow-done
				t.Fatalf("crashed done count = %d, want 1 (seed only)", doneCountBefore)
			}
			if len(crashedSt.S.Entries) != 0 {
				t.Fatalf("crashed state.json already had %d entries, want 0", len(crashedSt.S.Entries))
			}
			_ = crashedSt.Close()

			// Reopen from the crashed directory and finish the day with the configured Workers count.
			clock2 := &synthClock{cur: time.Date(2026, 12, 7, 4, 10, 0, 0, time.UTC)}
			mdl2 := &synthMeadowModel{withRejectedFact: true, clock: clock2, advancePerCall: 5 * time.Second}
			c2 := openTieredMeadowCurator(t, crashDir, kb, mdl2, clock2, workers, false)

			run2, err := c2.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("recovery RunDaily failed: %v", err)
			}
			if run2.Counts["digested"] != totalN {
				t.Fatalf("recovery digested = %d, want %d", run2.Counts["digested"], totalN)
			}
			if run2.Counts["digest_raw_reused"] != committed {
				t.Fatalf("digest_raw_reused = %d, want %d", run2.Counts["digest_raw_reused"], committed)
			}
			if gotCalls := mdl2.dailyCalls.Load(); gotCalls != int64(totalN-committed) {
				t.Fatalf("recovery daily model calls = %d, want %d (crashed units must reuse raw replies)", gotCalls, totalN-committed)
			}

			// Reopen once more from disk to verify durable state completeness and zero duplication.
			re, err := store.Open(crashDir)
			if err != nil {
				t.Fatal(err)
			}
			defer re.Close()
			if dc, err := re.DoneCount(); err != nil || dc != totalN+1 {
				t.Fatalf("final DoneCount = %d (err=%v), want %d", dc, err, totalN+1)
			}
			if len(re.S.Digests) != totalN {
				t.Fatalf("final Digests = %d, want %d", len(re.S.Digests), totalN)
			}
			if len(re.S.Rejections) != totalN {
				t.Fatalf("final Rejections = %d, want %d", len(re.S.Rejections), totalN)
			}
			items := loadAllSidecarItems(t, re)
			if len(items) != totalN+1 { // totalN meadow facts + 1 seed item
				t.Fatalf("final Items = %d, want %d", len(items), totalN+1)
			}
			for id, it := range items {
				if id == "i-meadow-seed" {
					continue
				}
				if len(it.Evidence) != 1 {
					t.Errorf("item %s evidence count = %d, want 1", id, len(it.Evidence))
				}
			}
			if len(re.S.Entries) != 2*totalN { // 1 world fact entry + 1 workflow guardrail entry per unit
				t.Fatalf("final Entries = %d, want %d", len(re.S.Entries), 2*totalN)
			}
			for id, e := range re.S.Entries {
				if e.Count != 1 || len(e.Evidence) != 1 {
					t.Errorf("entry %s Count=%d len(Evidence)=%d, want 1/1", id, e.Count, len(e.Evidence))
				}
			}
			ls, err := ledger.LoadState(crashDir)
			if err != nil {
				t.Fatalf("load ledger-state.json: %v", err)
			}
			if len(ls.Rules) != totalN {
				t.Fatalf("final ledger rules = %d, want %d", len(ls.Rules), totalN)
			}
			for id, r := range ls.Rules {
				if r.EvidenceCount != 1 || len(r.EvidenceIDs) != 1 {
					t.Errorf("ledger rule %s duplicated: EvidenceCount=%d len(EvidenceIDs)=%d, want 1/1", id, r.EvidenceCount, len(r.EvidenceIDs))
				}
			}
		})
	}
}

// TestDailyPostStatePreDoneCrashIsIdempotent pins the narrow crash window where
// items-v3.json and state.json have committed on disk but done-index.jsonl has not yet
// been appended. Re-running the same units (under both Workers=1 and Workers=4) must
// leave item counts, entry observation counts, rule ledger sightings, digests, and
// rejections strictly un-doubled.
func TestDailyPostStatePreDoneCrashIsIdempotent(t *testing.T) {
	const (
		day    = "2026-12-06"
		totalN = 4
	)
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
			kb := buildSynthMeadowKB(t, day, totalN)

			// The first state.json write of the pass is its commit, with every unit in it.
			mdl1 := &synthMeadowModel{withRejectedFact: true, clock: clock, advancePerCall: 35 * time.Second}
			c1 := openTieredMeadowCurator(t, dir, kb, mdl1, clock, 1, true)

			errPreDoneCrash := errors.New("simulated crash after state.json rename and before done-index append")
			c1.St.BeforeDoneFlushHook = func() error {
				return errPreDoneCrash
			}
			_, err := c1.RunDaily(context.Background(), day, false)
			if !errors.Is(err, errPreDoneCrash) {
				t.Fatalf("first RunDaily err = %v, want %v", err, errPreDoneCrash)
			}

			// Verify disk right after the simulated crash: every unit is in state.json & items-v3.json
			// & ledger-state.json, yet absent from done-index.jsonl.
			mid, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(mid.S.Digests) != totalN {
				t.Fatalf("post-crash state.json Digests = %d, want %d", len(mid.S.Digests), totalN)
			}
			if len(mid.S.Rejections) != totalN {
				t.Fatalf("post-crash state.json Rejections = %d, want %d", len(mid.S.Rejections), totalN)
			}
			if dc, derr := mid.DoneCount(); derr != nil || dc != 1 { // only seed-meadow-done
				t.Fatalf("post-crash DoneCount = %d (err=%v), want 1", dc, derr)
			}
			_ = mid.Close()

			// Reopen cleanly and finish the day: every unit is re-processed from raw/<key>.json
			// on top of the already-persisted state.json (skipped by prefetch under Workers=4).
			clock2 := &synthClock{cur: time.Date(2026, 12, 7, 4, 15, 0, 0, time.UTC)}
			mdl2 := &synthMeadowModel{withRejectedFact: true, clock: clock2, advancePerCall: 5 * time.Second}
			c2 := openTieredMeadowCurator(t, dir, kb, mdl2, clock2, workers, false)

			run2, err := c2.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("recovery RunDaily failed: %v", err)
			}
			if run2.Counts["digested"] != totalN || run2.Counts["digest_raw_reused"] != totalN {
				t.Fatalf("recovery counts = %v, want digested=%d digest_raw_reused=%d", run2.Counts, totalN, totalN)
			}
			if got := mdl2.dailyCalls.Load(); got != 0 {
				t.Fatalf("recovery daily model calls = %d, want 0", got)
			}

			// Reopen from disk and check every persisted domain for zero loss and zero duplication.
			re, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer re.Close()

			// 1. Items (items-v3.json): exact count and 1 evidence row per item.
			items := loadAllSidecarItems(t, re)
			if len(items) != totalN+1 {
				t.Fatalf("items count = %d, want %d", len(items), totalN+1)
			}
			for id, it := range items {
				if id == "i-meadow-seed" {
					continue
				}
				if len(it.Evidence) != 1 || len(it.Days) != 1 {
					t.Errorf("item %s duplicated: len(Evidence)=%d len(Days)=%d, want 1/1", id, len(it.Evidence), len(it.Days))
				}
			}

			// 2. Entries (state.json): exact count, observation Count == 1, len(Evidence) == 1.
			if len(re.S.Entries) != 2*totalN {
				t.Fatalf("entries count = %d, want %d", len(re.S.Entries), 2*totalN)
			}
			for id, e := range re.S.Entries {
				if e.Count != 1 || len(e.Evidence) != 1 {
					t.Errorf("entry %s duplicated: Count=%d len(Evidence)=%d, want 1/1", id, e.Count, len(e.Evidence))
				}
			}

			// 3. Rule ledger (ledger-state.json): exact rule count, EvidenceCount == 1, len(EvidenceIDs) == 1.
			ls, err := ledger.LoadState(dir)
			if err != nil {
				t.Fatalf("load ledger-state.json: %v", err)
			}
			if len(ls.Rules) != totalN {
				t.Fatalf("ledger rules count = %d, want %d", len(ls.Rules), totalN)
			}
			for id, r := range ls.Rules {
				if r.EvidenceCount != 1 || len(r.EvidenceIDs) != 1 {
					t.Errorf("ledger rule %s duplicated: EvidenceCount=%d len(EvidenceIDs)=%d, want 1/1", id, r.EvidenceCount, len(r.EvidenceIDs))
				}
			}

			// 4. Rejections (state.json): exactly 1 per unit (not doubled for replayed units 1..2).
			if len(re.S.Rejections) != totalN {
				t.Fatalf("rejections count = %d, want %d (%+v)", len(re.S.Rejections), totalN, re.S.Rejections)
			}

			// 5. Digests and Done index: exact counts.
			if len(re.S.Digests) != totalN {
				t.Fatalf("digests count = %d, want %d", len(re.S.Digests), totalN)
			}
			if dc, derr := re.DoneCount(); derr != nil || dc != totalN+1 {
				t.Fatalf("done count = %d (err=%v), want %d", dc, derr, totalN+1)
			}
		})
	}
}

// TestDailyPostItemsPreStateCrashRecoversWithoutLossOrDuplication pins the crash window where
// items-v3.json has been atomically written on disk but state.json has not yet been written/renamed
// (and done-index.jsonl has not been appended). Restarting and finishing the day (under Workers=1
// and Workers=4) must leave items, item evidence counts, entry counts, ledger sightings, rejections,
// digests, and done records strictly un-doubled and complete.
func TestDailyPostItemsPreStateCrashRecoversWithoutLossOrDuplication(t *testing.T) {
	const (
		day    = "2026-12-06"
		totalN = 4
	)
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprintf("workers_%d", workers), func(t *testing.T) {
			dir := t.TempDir()
			clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
			kb := buildSynthMeadowKB(t, day, totalN)

			// Stage 2 writes items-v3.json when it releases the sidecar; state.json waits for the commit.
			mdl1 := &synthMeadowModel{withRejectedFact: true, clock: clock, advancePerCall: 35 * time.Second}
			c1 := openTieredMeadowCurator(t, dir, kb, mdl1, clock, 1, true)

			errPreStateCrash := errors.New("simulated crash after items-v3.json write and before state.json rename")
			hookCalled := false
			c1.St.BeforeStateWriteHook = func() error {
				hookCalled = true
				return errPreStateCrash
			}
			_, err := c1.RunDaily(context.Background(), day, false)
			if !hookCalled {
				t.Fatal("BeforeStateWriteHook was not called")
			}
			if !errors.Is(err, errPreStateCrash) {
				t.Fatalf("first RunDaily err = %v, want %v", err, errPreStateCrash)
			}

			// Verify disk right after the simulated crash: items-v3.json already contains
			// every unit's items, while state.json and done-index.jsonl have not advanced.
			mid, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			midItems := loadAllSidecarItems(t, mid)
			if len(midItems) != totalN+1 { // seed + every unit
				t.Fatalf("post-crash items-v3.json count = %d, want %d", len(midItems), totalN+1)
			}
			if len(mid.S.Entries) != 0 || len(mid.S.Digests) != 0 || len(mid.S.Rejections) != 0 {
				t.Fatalf("post-crash state.json unexpectedly advanced: entries=%d digests=%d rejections=%d",
					len(mid.S.Entries), len(mid.S.Digests), len(mid.S.Rejections))
			}
			if dc, derr := mid.DoneCount(); derr != nil || dc != 1 { // seed only
				t.Fatalf("post-crash DoneCount = %d (err=%v), want 1", dc, derr)
			}
			_ = mid.Close()

			// Reopen cleanly and finish the day: every unit reuses raw/<key>.json with zero daily
			// model calls on top of the already-written items-v3.json.
			clock2 := &synthClock{cur: time.Date(2026, 12, 7, 4, 15, 0, 0, time.UTC)}
			mdl2 := &synthMeadowModel{withRejectedFact: true, clock: clock2, advancePerCall: 5 * time.Second}
			c2 := openTieredMeadowCurator(t, dir, kb, mdl2, clock2, workers, false)

			run2, err := c2.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("recovery RunDaily failed: %v", err)
			}
			if run2.Counts["digested"] != totalN || run2.Counts["digest_raw_reused"] != totalN {
				t.Fatalf("recovery counts = %v, want digested=%d digest_raw_reused=%d", run2.Counts, totalN, totalN)
			}
			if got := mdl2.dailyCalls.Load(); got != 0 {
				t.Fatalf("recovery daily model calls = %d, want 0", got)
			}

			re, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer re.Close()

			items := loadAllSidecarItems(t, re)
			if len(items) != totalN+1 {
				t.Fatalf("final items count = %d, want %d", len(items), totalN+1)
			}
			for id, it := range items {
				if id == "i-meadow-seed" {
					continue
				}
				if len(it.Evidence) != 1 || len(it.Days) != 1 {
					t.Errorf("item %s duplicated: len(Evidence)=%d len(Days)=%d, want 1/1", id, len(it.Evidence), len(it.Days))
				}
			}
			if len(re.S.Entries) != 2*totalN {
				t.Fatalf("final entries count = %d, want %d", len(re.S.Entries), 2*totalN)
			}
			for id, e := range re.S.Entries {
				if e.Count != 1 || len(e.Evidence) != 1 {
					t.Errorf("entry %s duplicated: Count=%d len(Evidence)=%d, want 1/1", id, e.Count, len(e.Evidence))
				}
			}
			ls, err := ledger.LoadState(dir)
			if err != nil {
				t.Fatalf("load ledger-state.json: %v", err)
			}
			if len(ls.Rules) != totalN {
				t.Fatalf("final ledger rules count = %d, want %d", len(ls.Rules), totalN)
			}
			for id, r := range ls.Rules {
				if r.EvidenceCount != 1 || len(r.EvidenceIDs) != 1 {
					t.Errorf("ledger rule %s duplicated: EvidenceCount=%d len(EvidenceIDs)=%d, want 1/1", id, r.EvidenceCount, len(r.EvidenceIDs))
				}
			}
			if len(re.S.Rejections) != totalN {
				t.Fatalf("final rejections count = %d, want %d (%+v)", len(re.S.Rejections), totalN, re.S.Rejections)
			}
			if len(re.S.Digests) != totalN {
				t.Fatalf("final digests count = %d, want %d", len(re.S.Digests), totalN)
			}
			if dc, derr := re.DoneCount(); derr != nil || dc != totalN+1 {
				t.Fatalf("final done count = %d (err=%v), want %d", dc, derr, totalN+1)
			}
		})
	}
}

// TestDailyClearRejectionsScopedToReprocessedUnit verifies that unconditionally clearing
// prior rejections for the re-ingested part's key removes only stale rejections belonging
// to that exact part key and never touches rejections belonging to other units or days.
func TestDailyClearRejectionsScopedToReprocessedUnit(t *testing.T) {
	const day = "2026-12-06"
	dir := t.TempDir()
	clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
	kb := buildSynthMeadowKB(t, day, 2)
	mdl := &synthMeadowModel{withRejectedFact: true, clock: clock}
	c := openTieredMeadowCurator(t, dir, kb, mdl, clock, 1, true)

	// Run once to get unit 1's exact Done key, then simulate a stale rejection for unit 1's key
	// alongside unrelated rejections for unit 2 and another day.
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("initial RunDaily failed: %v", err)
	}
	var unit1Key, unit2Key string
	if err := c.St.RangeDone(func(d *store.Done) error {
		switch d.Chat {
		case "chats/meadow-cove-001":
			unit1Key = d.Key
		case "chats/meadow-cove-002":
			unit2Key = d.Key
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if unit1Key == "" || unit2Key == "" || unit1Key == unit2Key {
		t.Fatalf("unexpected unit keys: unit1=%q unit2=%q", unit1Key, unit2Key)
	}

	// Start a fresh non-tiered store with pre-existing rejections for unit1Key, unit2Key, and another day,
	// and with unit 2 already Done while unit 1 is NOT Done (forcing unit 1 to re-ingest).
	dir2 := t.TempDir()
	c2 := openTieredMeadowCurator(t, dir2, kb, &synthMeadowModel{withRejectedFact: true, clock: clock}, clock, 1, false)
	c2.St.Lock()
	c2.St.S.Done[unit2Key] = &store.Done{
		Key: unit2Key, Step: "daily", Chat: "chats/meadow-cove-002", Day: day,
		At: clock.Now().UTC().Format(time.RFC3339), Raw: unit2Key + ".json",
		Prompt: schema.DailyPrompt, Ruleset: schema.Ruleset,
	}
	c2.St.S.Rejections = []store.Rejection{
		{Key: unit1Key, Class: "fact", Code: "STALE_PRE_CRASH", Claim: "old unit 1 rejection", Day: day},
		{Key: unit2Key, Class: "fact", Code: "KEEP_UNIT_2", Claim: "unit 2 rejection must stay", Day: day},
		{Key: "other-day-foreign-key", Class: "fact", Code: "KEEP_OTHER_DAY", Claim: "other day rejection must stay", Day: "2026-12-05"},
	}
	if err := c2.St.Save(); err != nil {
		c2.St.Unlock()
		t.Fatal(err)
	}
	c2.St.Unlock()

	if _, err := c2.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("RunDaily failed: %v", err)
	}

	var unit1Count, unit2Kept, otherDayKept int
	for _, r := range c2.St.S.Rejections {
		switch r.Key {
		case unit1Key:
			unit1Count++
			if r.Code == "STALE_PRE_CRASH" {
				t.Errorf("stale rejection for reprocessed unit 1 was not cleared: %+v", r)
			}
		case unit2Key:
			if r.Code == "KEEP_UNIT_2" {
				unit2Kept++
			}
		case "other-day-foreign-key":
			if r.Code == "KEEP_OTHER_DAY" {
				otherDayKept++
			}
		}
	}
	if unit1Count != 1 {
		t.Errorf("unit 1 rejection count = %d, want 1", unit1Count)
	}
	if unit2Kept != 1 {
		t.Errorf("unit 2 rejection preserved = %d, want 1", unit2Kept)
	}
	if otherDayKept != 1 {
		t.Errorf("other-day rejection preserved = %d, want 1", otherDayKept)
	}
}

// TestDailyContextCancelKeepsCheckpointWithoutStateWrite verifies that context cancellation
// (both between units at loop top and mid-unit during a model call) writes nothing to
// state.json, records the finished units in the day's checkpoint as a graceful stop, does
// not record a bogus ModelPause, and lets the next run reuse the finished units' answers
// without a model call and finish cleanly.
func TestDailyContextCancelKeepsCheckpointWithoutStateWrite(t *testing.T) {
	const (
		day       = "2026-12-06"
		totalN    = 6
		cancelAtU = 4 // units 1..3 finish; unit 4 triggers cancellation
	)
	for _, mode := range []string{"mid_unit_error", "loop_top"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
			kb := buildSynthMeadowKB(t, day, totalN)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			mdl1 := &synthMeadowModel{
				clock:          clock,
				advancePerCall: 5 * time.Second, // stays strictly under 60s throttle window
				onBeforeUnit: func(_ context.Context, idx int) error {
					if mode == "mid_unit_error" && idx == cancelAtU {
						cancel()
						return context.Canceled
					}
					if mode == "loop_top" && idx == cancelAtU-1 {
						// Cancel right before returning unit 3's response so unit 3 finishes
						// and loop top observes ctx.Err() before starting unit 4.
						cancel()
					}
					return nil
				},
			}
			c1 := openTieredMeadowCurator(t, dir, kb, mdl1, clock, 1, true)
			stateBefore := c1.St.StateSaveCount()

			_, err := c1.RunDaily(ctx, day, false)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("RunDaily err = %v, want context.Canceled", err)
			}
			if c1.St.S.ModelPause != nil {
				t.Fatalf("unexpected ModelPause on context cancellation: %+v", c1.St.S.ModelPause)
			}
			if got := c1.St.StateSaveCount() - stateBefore; got != 0 {
				t.Fatalf("shutdown state saves = %d, want 0", got)
			}
			meta, err := readDailyMeta(DailyCheckpointDir(dir, day))
			if err != nil {
				t.Fatalf("checkpoint meta after cancel: %v", err)
			}
			if !meta.GracefulStop || meta.Running || meta.Done != cancelAtU-1 || !meta.HasCompleted(DailyStageS1) {
				t.Fatalf("checkpoint meta after cancel = %+v, want a graceful stop with %d unit(s) done", meta, cancelAtU-1)
			}

			// Reopen from disk: nothing reached state.json or done-index.jsonl before the commit.
			re, err := store.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			if re.S.ModelPause != nil {
				t.Fatalf("persisted ModelPause on disk after cancel: %+v", re.S.ModelPause)
			}
			if len(re.S.Digests) != 0 {
				t.Fatalf("persisted Digests = %d, want 0", len(re.S.Digests))
			}
			if dc, derr := re.DoneCount(); derr != nil || dc != 1 {
				t.Fatalf("persisted DoneCount = %d (err=%v), want 1 (seed only)", dc, derr)
			}
			_ = re.Close()

			// Resume with fresh curator: units 1..3 reuse their raw answers, units 4..6 run cleanly.
			clock2 := &synthClock{cur: time.Date(2026, 12, 7, 4, 20, 0, 0, time.UTC)}
			mdl2 := &synthMeadowModel{clock: clock2, advancePerCall: 5 * time.Second}
			c2 := openTieredMeadowCurator(t, dir, kb, mdl2, clock2, 1, false)
			run2, err := c2.RunDaily(context.Background(), day, false)
			if err != nil {
				t.Fatalf("resume RunDaily failed: %v", err)
			}
			if run2.Counts["digest_raw_reused"] != cancelAtU-1 {
				t.Fatalf("resume digest_raw_reused = %d, want %d", run2.Counts["digest_raw_reused"], cancelAtU-1)
			}
			if run2.Counts["digested"] != totalN {
				t.Fatalf("resume digested = %d, want %d", run2.Counts["digested"], totalN)
			}
			if _, err := os.Stat(DailyCheckpointDir(dir, day)); !os.IsNotExist(err) {
				t.Fatalf("checkpoint left after the completed day: %v", err)
			}
			if mdl2.dailyCalls.Load() != int64(totalN-(cancelAtU-1)) {
				t.Fatalf("resume daily calls = %d, want %d", mdl2.dailyCalls.Load(), totalN-(cancelAtU-1))
			}
		})
	}
}

// TestDailyCancelThenResumeClearsRejectionsAndClaimsMarker verifies that a cancelled pass
// writes nothing to state.json even when a unit only cleared a claims reread backup or a
// stale unparsed rejection, and that the pass resuming it clears both on disk with its commit.
func TestDailyCancelThenResumeClearsRejectionsAndClaimsMarker(t *testing.T) {
	const day = "2026-12-06"

	t.Run("claims_backup_cleared_on_unchanged_unit", func(t *testing.T) {
		dir := t.TempDir()
		clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}

		// Seed unit 1 as completed so the next pass hits digest_unchanged (0 digested, 0 dirty Done).
		kb1 := buildSynthMeadowKB(t, day, 1)
		cSeed := openTieredMeadowCurator(t, dir, kb1, &synthMeadowModel{clock: clock}, clock, 1, true)
		if _, err := cSeed.RunDaily(context.Background(), day, false); err != nil {
			t.Fatalf("seed RunDaily failed: %v", err)
		}

		// Plant a pre-existing claims reread backup for unit 1 under the exact daily round key.
		roundKey := claimsDailyRoundKey(day, schema.DailyPrompt, schema.Ruleset, false)
		tok := claimRereadToken("chats/meadow-cove-001", day)
		cSeed.St.Lock()
		cSeed.St.S.ClaimsRereadBackups = map[string]map[string]map[string]*entry.Claims{
			roundKey: {
				tok: {"e-synth-backup": entry.NewClaims()},
			},
		}
		if err := cSeed.St.Save(); err != nil {
			cSeed.St.Unlock()
			t.Fatal(err)
		}
		cSeed.St.Unlock()

		// Run a 2-unit pass: unit 1 is unchanged except CommitUnit clears its claims backup;
		// unit 2 cancels immediately inside the 60s throttle window.
		kb2 := buildSynthMeadowKB(t, day, 2)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mdl := &synthMeadowModel{
			clock:          clock,
			advancePerCall: 5 * time.Second,
			onBeforeUnit: func(_ context.Context, idx int) error {
				if idx == 2 {
					cancel()
					return context.Canceled
				}
				return nil
			},
		}
		c := openTieredMeadowCurator(t, dir, kb2, mdl, clock, 1, false)
		stateBefore := c.St.StateSaveCount()

		_, err := c.RunDaily(ctx, day, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunDaily err = %v, want context.Canceled", err)
		}
		if got := c.St.StateSaveCount() - stateBefore; got != 0 {
			t.Fatalf("shutdown state saves after claims backup change = %d, want 0", got)
		}
		resume := openTieredMeadowCurator(t, dir, kb2, &synthMeadowModel{clock: clock}, clock, 1, false)
		if _, err := resume.RunDaily(context.Background(), day, false); err != nil {
			t.Fatalf("resume RunDaily failed: %v", err)
		}

		re, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer re.Close()
		if claimsRereadBackupHas(re.S, roundKey, "chats/meadow-cove-001", day) {
			t.Fatal("stale claims reread backup remained on disk after the resumed commit")
		}
	})

	t.Run("cleared_unparsed_rejection", func(t *testing.T) {
		dir := t.TempDir()
		clock := &synthClock{cur: time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC)}
		kb := buildSynthMeadowKB(t, day, 2)
		c := openTieredMeadowCurator(t, dir, kb, &synthMeadowModel{clock: clock}, clock, 1, true)

		// Unit check: clearUnparsedRejectionsForKeys returns the exact count of removed rows.
		c.St.Lock()
		c.St.S.Rejections = []store.Rejection{
			{Key: "stale-unparsed-k1", Class: "answer", Code: verify.Schema, Claim: "bad json", Day: day},
			{Key: "keep-fact-k1", Class: "fact", Code: verify.QuoteNotFound, Claim: "keep me", Day: day},
		}
		if removed := c.clearUnparsedRejectionsForKeys([]string{"no-match"}); removed != 0 {
			c.St.Unlock()
			t.Fatalf("clearUnparsedRejectionsForKeys(no-match) = %d, want 0", removed)
		}
		if removed := c.clearUnparsedRejectionsForKeys([]string{"stale-unparsed-k1"}); removed != 1 {
			c.St.Unlock()
			t.Fatalf("clearUnparsedRejectionsForKeys(stale-unparsed-k1) = %d, want 1", removed)
		}
		if len(c.St.S.Rejections) != 1 || c.St.S.Rejections[0].Key != "keep-fact-k1" {
			c.St.Unlock()
			t.Fatalf("unexpected remaining rejections: %+v", c.St.S.Rejections)
		}
		c.St.S.Rejections = nil
		c.St.Unlock()

		// End-to-end check: forced rerun clears a prior-prompt unparseable rejection on unit 1,
		// then unit 2 cancels inside the 60s window; reopened disk state must not retain it.
		u1 := Unit{
			Ref:  "chats/meadow-cove-001",
			Day:  day,
			Meta: kbsrc.Meta{Kind: "dm"},
			Lines: []norm.Line{
				norm.Parse(1, kb.days["meadow-cove-001@"+day].Messages[0].Text),
				norm.Parse(2, kb.days["meadow-cove-001@"+day].Messages[1].Text),
			},
		}
		sig1 := dailyLineSignature(&u1, triage.Decision{Shown: map[int]bool{1: true, 2: true}}, nil, dailyKind(&u1))
		priorKey := hash("daily", u1.Ref, day, sig1, "daily/21", "en")[:20]

		c.St.Lock()
		relDone, err := c.St.AcquireDone()
		if err != nil {
			c.St.Unlock()
			t.Fatal(err)
		}
		rawName, err := c.St.PutRaw(priorKey, []byte("not-valid-json"))
		if err != nil {
			relDone()
			c.St.Unlock()
			t.Fatal(err)
		}
		c.St.PutDone(&store.Done{
			Key: priorKey, Step: "daily", Chat: u1.Ref, Day: day,
			At: clock.Now().UTC().Format(time.RFC3339), Raw: rawName,
			Prompt: "daily/21", Ruleset: schema.Ruleset,
		})
		c.St.S.ForceReruns = []string{day}
		c.St.S.Rejections = []store.Rejection{
			{Key: priorKey, Class: "answer", Code: verify.Schema, Claim: "truncated prior answer", Day: day},
		}
		if err := c.St.Save(); err != nil {
			relDone()
			c.St.Unlock()
			t.Fatal(err)
		}
		relDone()
		c.St.Unlock()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		mdl := &synthMeadowModel{
			clock:          clock,
			advancePerCall: 5 * time.Second,
			onBeforeUnit: func(_ context.Context, idx int) error {
				if idx == 2 {
					cancel()
					return context.Canceled
				}
				return nil
			},
		}
		c2 := openTieredMeadowCurator(t, dir, kb, mdl, clock, 1, false)
		_, err = c2.RunDaily(ctx, day, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunDaily err = %v, want context.Canceled", err)
		}
		c3 := openTieredMeadowCurator(t, dir, kb, &synthMeadowModel{clock: clock}, clock, 1, false)
		if _, err := c3.RunDaily(context.Background(), day, false); err != nil {
			t.Fatalf("resume RunDaily failed: %v", err)
		}

		re, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer re.Close()
		for _, r := range re.S.Rejections {
			if r.Key == priorKey {
				t.Fatalf("stale unparsed rejection %+v remained on disk after the resumed commit", r)
			}
		}
	})
}
