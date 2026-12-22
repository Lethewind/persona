package curate

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

type synthCurateRaceSource struct{}

func (synthCurateRaceSource) List(context.Context, string) ([]wire.KBEntry, error) { return nil, nil }
func (synthCurateRaceSource) Get(context.Context, string, string) (wire.KBDetail, error) {
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (synthCurateRaceSource) Day(_ context.Context, _, day string) (wire.KBDayResult, error) {
	return wire.KBDayResult{Day: day}, nil
}
func (synthCurateRaceSource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return nil, nil
}
func (synthCurateRaceSource) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (synthCurateRaceSource) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Synth Owner"}, nil
}

// TestCuratorConfigZeroValueOnNil verifies that a nil Curator returns the zero Config{}
// (never Defaults()), treats UpdateConfig as a safe no-op, and preserves the nil-receiver
// environment fallback in applicabilityMergeMode.
func TestCuratorConfigZeroValueOnNil(t *testing.T) {
	var nilC *Curator
	if got := nilC.Config(); !reflect.DeepEqual(got, Config{}) {
		t.Fatalf("nil Curator.Config() = %+v, want zero Config{}", got)
	}
	called := false
	nilC.UpdateConfig(func(cf *Config) {
		called = true
		cf.DailyAt = "04:00"
	})
	if called {
		t.Fatal("nil Curator.UpdateConfig invoked callback")
	}
	t.Setenv(ApplicabilityMergeEnv, ApplicabilityMergeShadow)
	if got := nilC.applicabilityMergeMode(); got != ApplicabilityMergeShadow {
		t.Fatalf("nil Curator.applicabilityMergeMode() with env=shadow = %q, want %q", got, ApplicabilityMergeShadow)
	}
}

// TestCuratorConfigConcurrentAccess exercises every internal/curate config read category
// concurrently with Curator.UpdateConfig using a start barrier to guarantee overlap.
func TestCuratorConfigConcurrentAccess(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	st.Lock()
	st.S.Installed = "2026-04-01T00:00:00Z"
	if st.S.Entries == nil {
		st.S.Entries = map[string]*entry.Entry{}
	}
	st.S.Entries["e-curate-race-1"] = &entry.Entry{
		ID:              "e-curate-race-1",
		Facet:           entry.Interaction,
		Grain:           entry.Action,
		Type:            "guardrail",
		Text:            "Always rinse clay pots before repotting synthetic ferns",
		Status:          entry.Candidate,
		First:           "2026-05-01",
		Last:            "2026-05-01",
		ActiveDays:      []string{"2026-05-01"},
		GuardrailExempt: true,
	}
	st.Unlock()

	c := &Curator{
		Src:  synthCurateRaceSource{},
		St:   st,
		Cfg:  Defaults(),
		Loc:  time.UTC,
		Live: &Live{},
		Now:  func() time.Time { return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC) },
	}
	st.Lock()
	c.Publish()
	st.Unlock()

	start := make(chan struct{})
	var wg sync.WaitGroup

	// Concurrent lock-free / read-only curate paths.
	for g := 0; g < 3; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 150; i++ {
				cfg := c.Config()
				_ = cfg.SettleV2Mode()
				_ = cfg.SettleV2Active()
				_ = cfg.LedgerPolicy()
				_ = cfg.FocusLimit()
				_ = cfg.Shadow("2026-04-01T00:00:00Z", c.now())
				_ = cfg.triage()
				_ = cfg.RerunDays()
				_ = len(cfg.ModelPrimary) + len(cfg.ModelFallback) + len(cfg.HistoryLane.Sources)
				_ = c.applicabilityMergeMode()
				c.noteApplicabilityMergeCoercion(&store.Run{Counts: map[string]int{}})
				_ = c.BackgroundPaused()
				_ = c.language()
				_ = c.CloneForIsolatedRun(st, nil)
			}
		}()
	}

	// Concurrent store-locked curate paths hitting SettleV2, LedgerPolicy, Shadow, FocusLimit, and RerunDays.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		u := &Unit{Ref: "chats/synth-curate-race", Day: "2026-05-01"}
		touched := map[string]bool{"e-curate-race-1": true}
		for i := 0; i < 60; i++ {
			st.Lock()
			_ = c.rerunPlan(st.S)
			_ = c.dailyReport("2026-05-01", &store.Run{ID: "race-report", DryRun: true, Counts: map[string]int{}}, store.Funnel{})
			_ = c.rulesBrief(st.S)
			_, _ = c.RunSettleV2("2026-05-01", &store.Run{ID: "race-settle", Counts: map[string]int{}})
			c.recordFastFactCorrections(st.S, st.S, &store.Run{ID: "race-fast", Counts: map[string]int{}}, "2026-05-01T00:00:00Z")
			c.recordLedgerObservations(u, nil, nil, touched, &store.Run{ID: "race-ledger", DryRun: true, Counts: map[string]int{}})
			_, _ = c.Triage(context.Background(), "2026-05-01")
			st.Unlock()
			_, _, _ = c.SyncPeopleProfiles(context.Background(), "2026-05-01", "")
		}
	}()

	// Concurrent writer cycling every hot-reloaded field with whole-slice replacement.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			step := i % 3
			hl := DefaultHistoryLane()
			hl.Enabled = step == 1
			hl.Sources = []string{"synth-a", "synth-b"}
			n := 1
			if step == 1 {
				n = 2
			}
			nextPrimary := slices.Clone([]string{"synth-p1", "synth-p2"}[:n])
			nextFallback := slices.Clone([]string{"synth-f1", "synth-f2"}[:n])
			c.UpdateConfig(func(cf *Config) {
				switch step {
				case 0:
					cf.DailyAt = "03:30"
					cf.WeeklyAt = "05:30"
					cf.StandingAutoPromote = "shadow"
					cf.OverviewStanding = OverviewStandingShadow
					cf.StandingProfile = "legacy"
					cf.SettleV2 = SettleV2Off
					cf.ApplicabilityMerge = ApplicabilityMergeOff
					cf.ApplicabilityMergeCoercedFromConfig = false
					cf.SelfcardAtlas = false
					cf.ModelRoute = "chain"
					cf.ModelLong = "claude-sonnet-5-5"
					cf.ModelShort = "claude-haiku-5-5"
					cf.ModelLongAbove = 16000
					cf.ModelTimeout = 180
				case 1:
					cf.DailyAt = "04:00"
					cf.WeeklyAt = "06:00"
					cf.StandingAutoPromote = "active"
					cf.OverviewStanding = OverviewStandingSingle
					cf.StandingProfile = "core15"
					cf.SettleV2 = SettleV2Shadow
					cf.ApplicabilityMerge = ApplicabilityMergeShadow
					cf.ApplicabilityMergeCoercedFromConfig = true
					cf.SelfcardAtlas = true
					cf.ModelRoute = "purpose"
					cf.ModelLong = "synth-long-1"
					cf.ModelShort = "synth-short-1"
					cf.ModelLongAbove = 12000
					cf.ModelTimeout = 120
				default:
					cf.DailyAt = "04:15"
					cf.WeeklyAt = "06:15"
					cf.StandingAutoPromote = "shadow"
					cf.OverviewStanding = OverviewStandingDirect
					cf.StandingProfile = "legacy"
					cf.SettleV2 = SettleV2On
					cf.ApplicabilityMerge = ApplicabilityMergeShadow
					cf.ApplicabilityMergeCoercedFromConfig = true
					cf.SelfcardAtlas = false
					cf.ModelRoute = "chain"
					cf.ModelLong = "synth-long-2"
					cf.ModelShort = "synth-short-2"
					cf.ModelLongAbove = 20000
					cf.ModelTimeout = 240
				}
				cf.HistoryLane = hl
				cf.ModelPrimary = nextPrimary
				cf.ModelFallback = nextFallback
			})
		}
	}()

	close(start)
	wg.Wait()

	// Final assertion reads through Config(), never directly through c.Cfg.
	finalCfg := c.Config()
	if finalCfg.DailyAt != "04:00" || finalCfg.SettleV2 != SettleV2Shadow || !finalCfg.SelfcardAtlas {
		t.Fatalf("unexpected final config after 200 iterations (last step=1): %+v", finalCfg)
	}
}
