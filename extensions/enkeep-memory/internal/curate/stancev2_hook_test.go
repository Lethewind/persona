package curate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/analogy"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memguard"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stancev2"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

type fakeDailyStanceV2Model struct {
	calls        atomic.Int32
	extractReply string
	linkReply    string
	onCall       func(r model.Request)
}

func (f *fakeDailyStanceV2Model) Complete(_ context.Context, r model.Request) (model.Response, error) {
	f.calls.Add(1)
	if f.onCall != nil {
		f.onCall(r)
	}
	if !r.StrictModels {
		return model.Response{}, errors.New("expected StrictModels=true")
	}
	for _, m := range r.Models {
		if !stance.IsAllowedStanceModel(m) {
			return model.Response{}, stance.ErrNoAllowedModel
		}
	}
	if r.Step == "stance_v2_link" {
		rep := f.linkReply
		if rep == "" {
			rep = `{"relation":"new"}`
		}
		return model.Response{Text: rep, Model: "gemini-2.5-flash", InTokens: 60, OutTokens: 25}, nil
	}
	rep := f.extractReply
	if rep == "" {
		rep = `{"candidates":[]}`
	}
	return model.Response{Text: rep, Model: "gemini-2.5-flash", InTokens: 100, OutTokens: 45}, nil
}

func TestStanceV2ConfigDefaultsAndEnvOverride(t *testing.T) {
	t.Setenv(StanceV2Env, "")
	cfg := Defaults()
	if got := cfg.EffectiveStanceV2Mode(); got != StanceV2Shadow {
		t.Fatalf("default EffectiveStanceV2Mode = %q, want %q", got, StanceV2Shadow)
	}
	if cfg.ResolvedStanceV2().Mode != StanceV2Shadow {
		t.Fatalf("default ResolvedStanceV2.Mode = %q, want %q", cfg.ResolvedStanceV2().Mode, StanceV2Shadow)
	}

	parsedOff, err := ParseConfig(json.RawMessage(`{"stance_v2_mode":"off"}`))
	if err != nil {
		t.Fatalf("ParseConfig off err: %v", err)
	}
	if parsedOff.EffectiveStanceV2Mode() != StanceV2Off {
		t.Fatalf("parsed off mode = %q, want off", parsedOff.EffectiveStanceV2Mode())
	}

	parsedNested, err := ParseConfig(json.RawMessage(`{"stance_v2":{"mode":"on"}}`))
	if err != nil {
		t.Fatalf("ParseConfig nested err: %v", err)
	}
	if parsedNested.EffectiveStanceV2Mode() != StanceV2On {
		t.Fatalf("parsed nested on mode = %q, want on", parsedNested.EffectiveStanceV2Mode())
	}

	parsedInvalid, err := ParseConfig(json.RawMessage(`{"stance_v2_mode":"UNKNOWN"}`))
	if err != nil {
		t.Fatalf("ParseConfig invalid err: %v", err)
	}
	if parsedInvalid.EffectiveStanceV2Mode() != StanceV2Shadow {
		t.Fatalf("invalid stance_v2_mode normalized to %q, want shadow", parsedInvalid.EffectiveStanceV2Mode())
	}

	t.Setenv(StanceV2Env, "off")
	if got := parsedNested.EffectiveStanceV2Mode(); got != StanceV2Off {
		t.Fatalf("env override mode = %q, want off", got)
	}
}

func TestBuildStanceV2UnitsFromAdmitted_PrivacyDefenseInDepthAndSignalRanking(t *testing.T) {
	private := []string{"secret-payroll-token"}
	uDM := &Unit{
		Ref: "chats/dm-design",
		Day: "2026-12-18",
		Meta: kbsrc.Meta{
			ID:        "dm-design",
			Kind:      "dm",
			Name:      "Direct Design Thread",
			Space:     "secret-payroll-token private space",
			Projects:  []string{"proj-core", "secret-payroll-token-ops"},
			People:    []string{"owner", "partner"},
			BodyState: kbsrc.BodyStateComplete,
			BodyBytes: 512,
		},
		Lines: []norm.Line{
			{N: 1, Time: "10:00", Speaker: "Partner", Body: "Should we share secret-payroll-token in staging?"},
			{N: 2, Time: "10:01", Speaker: "Partner", Body: "Should we ship the cache rewrite without load testing?"},
			{N: 3, Time: "10:02", Speaker: "Owner", Body: "No, never ship without load testing."},
			{N: 4, Time: "10:03", Speaker: "Owner", Body: "Unshown line must stay out."},
		},
		Who: map[int]string{
			1: "person:p1",
			2: "person:p1",
			3: entry.WhoSelf,
			4: entry.WhoSelf,
		},
		WhoAuthority: map[int]entry.SpeakerAuthority{
			3: entry.AuthDirectSelfStatement,
			4: entry.AuthDirectSelfStatement,
		},
	}
	uLargeGroup := &Unit{
		Ref: "chats/group-allhands",
		Day: "2026-12-18",
		Meta: kbsrc.Meta{
			ID:     "group-allhands",
			Kind:   "group",
			Name:   "Company Lounge",
			People: make([]string, 60),
		},
		Lines: []norm.Line{
			{N: 1, Time: "09:00", Speaker: "Someone", Body: "Coffee machine is fixed on floor three."},
		},
		Who: map[int]string{1: "person:p2"},
	}

	admitted := []triage.Decision{
		{Chat: uLargeGroup.Ref, Action: triage.Include, Shown: map[int]bool{1: true}},
		{Chat: uDM.Ref, Action: triage.Include, Shown: map[int]bool{1: true, 2: true, 3: true}},
		{Chat: "chats/dropped-room", Action: triage.Drop, Shown: map[int]bool{1: true}},
	}
	byRef := map[string]*Unit{
		uDM.Ref:         uDM,
		uLargeGroup.Ref: uLargeGroup,
	}

	units := buildStanceV2UnitsFromAdmitted("2026-12-18", admitted, byRef, 1, private)
	if len(units) != 1 {
		t.Fatalf("ranked capped units = %d, want 1", len(units))
	}
	got := units[0]
	if got.Ref != uDM.Ref {
		t.Fatalf("top ranked unit = %q, want %q (DM must outrank noisy large group)", got.Ref, uDM.Ref)
	}
	// Stage 2 snapshot holds only single windowed BodyLines representation
	// (zero duplicate Body / OwnerLines / OtherLines allocations across Stages 3-5).
	if got.Body != "" || len(got.OwnerLines) != 0 || len(got.OtherLines) != 0 {
		t.Fatalf("expected single BodyLines representation, got Body=%q OwnerLines=%d OtherLines=%d",
			got.Body, len(got.OwnerLines), len(got.OtherLines))
	}
	// OriginSpace and Projects must also be filtered against private keywords.
	if got.OriginSpace != "" {
		t.Fatalf("private OriginSpace leaked: %q", got.OriginSpace)
	}
	if len(got.Projects) != 1 || got.Projects[0] != "proj-core" {
		t.Fatalf("Projects after privacy filter = %v, want [proj-core]", got.Projects)
	}
	rendered, _ := stancev2.BuildAnchorWindowedBody(got, stancev2.DefaultMaxBodyRunes)
	if strings.Contains(rendered, "secret-payroll-token") {
		t.Fatalf("privacy-matched line leaked into rendered body: %s", rendered)
	}
	if strings.Contains(rendered, "Unshown line") {
		t.Fatalf("unshown line leaked into rendered body: %s", rendered)
	}
	var ownerBodies, otherBodies []string
	for _, bl := range got.BodyLines {
		if bl.IsOwner {
			ownerBodies = append(ownerBodies, bl.Body)
		} else if bl.IsOther {
			otherBodies = append(otherBodies, bl.Body)
		}
	}
	if len(ownerBodies) != 1 || ownerBodies[0] != "No, never ship without load testing." {
		t.Fatalf("owner BodyLines = %v", ownerBodies)
	}
	if len(otherBodies) != 1 || otherBodies[0] != "Should we ship the cache rewrite without load testing?" {
		t.Fatalf("other BodyLines = %v", otherBodies)
	}
	if got.Meta == nil || len(got.Meta.People) != 0 {
		t.Fatalf("expected slimmed Meta without People slice, got %+v", got.Meta)
	}
}

// TestBuildStanceV2UnitsFromAdmitted_TwoPassWindowingBounded verifies that:
// Even with dozens of large admitted chats (>15,000 runes each), Pass 2 retains
// only top-N units and immediately windows each unit's BodyLines to <= DefaultMaxBodyRunes.
func TestBuildStanceV2UnitsFromAdmitted_TwoPassWindowingBounded(t *testing.T) {
	const totalChats = 60
	const capN = 5
	admitted := make([]triage.Decision, 0, totalChats)
	byRef := make(map[string]*Unit, totalChats)
	filler := strings.Repeat("engineering discussion line with synthetic context ", 8) // ~400 chars
	for i := 0; i < totalChats; i++ {
		ref := fmt.Sprintf("chats/room-%03d", i)
		lines := make([]norm.Line, 0, 50)
		shown := make(map[int]bool, 50)
		who := make(map[int]string, 50)
		auth := make(map[int]entry.SpeakerAuthority, 50)
		for ln := 1; ln <= 50; ln++ {
			body := fmt.Sprintf("turn-%02d %s", ln, filler)
			if i < capN && ln == 25 {
				body = "不行，不要跳过灰度发布检查。"
			}
			lines = append(lines, norm.Line{N: ln, Time: "10:00", Speaker: "Speaker", Body: body})
			shown[ln] = true
			if i < capN && ln == 25 {
				who[ln] = entry.WhoSelf
				auth[ln] = entry.AuthDirectSelfStatement
			} else {
				who[ln] = "person:other"
			}
		}
		kind := "group"
		if i < capN {
			kind = "dm"
		}
		byRef[ref] = &Unit{
			Ref:          ref,
			Day:          "2026-12-18",
			Meta:         kbsrc.Meta{ID: fmt.Sprintf("room-%03d", i), Kind: kind},
			Lines:        lines,
			Who:          who,
			WhoAuthority: auth,
		}
		admitted = append(admitted, triage.Decision{Chat: ref, Action: triage.Include, Shown: shown})
	}

	got := buildStanceV2UnitsFromAdmitted("2026-12-18", admitted, byRef, capN, nil)
	if len(got) != capN {
		t.Fatalf("got %d units, want %d", len(got), capN)
	}
	for _, u := range got {
		if u.Body != "" || len(u.OwnerLines) != 0 || len(u.OtherLines) != 0 {
			t.Fatalf("unit %s retained duplicate body/speaker slices", u.Ref)
		}
		totalRunes := 0
		for _, bl := range u.BodyLines {
			totalRunes += utf8.RuneCountInString(bl.Body)
		}
		// WindowUnitLines caps formatted output at DefaultMaxBodyRunes (plus small header/prefix tolerance).
		if totalRunes > stancev2.DefaultMaxBodyRunes+512 {
			t.Fatalf("unit %s retained %d runes > bounded limit", u.Ref, totalRunes)
		}
	}
}

func TestRunDailyStanceV2PassUnlocked_ShadowIsolationGuardsAndForgetSources(t *testing.T) {
	// Pin runtime memory budget deterministically (320 MiB soft -> 336 MiB stance yield line)
	// so CI GOMEMLIMIT settings cannot perturb the adaptive threshold.
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	cfg := Defaults()
	cfg.ModelPrimary = []string{"gemini-2.5-flash"}
	c := &Curator{
		St:  st,
		Cfg: cfg,
		Loc: time.UTC,
		Now: func() time.Time { return time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC) },
	}
	rt, err := c.resolveStanceRoute()
	if err != nil {
		t.Fatalf("resolveStanceRoute err: %v", err)
	}

	units := []stancev2.Unit{
		{
			Source:          "S2",
			Ref:             "chats/srcx-dm1",
			Day:             "2026-12-18",
			UnitKind:        "dm",
			SpeakerStatus:   stancev2.AuthVerifiedSelf,
			SpeakerVerified: true,
			OwnerLines:      []string{"No, keep the canary window at 24 hours."},
			OtherLines:      []string{"Can we shrink the canary window to 10 minutes?"},
			Body:            "[OTHER] Pat: Can we shrink the canary window to 10 minutes?\n[OWNER] Owner: No, keep the canary window at 24 hours.",
		},
	}

	// 1) BackgroundPaused yields before any model call.
	c.SetPauseBackground(true)
	c.stanceV2Hook.memSampler = func() int64 { return 64 }
	fm := &fakeDailyStanceV2Model{
		extractReply: `{"candidates":[{
			"domain":"work",
			"topic":"canary window",
			"speech_act":"veto",
			"commitment":"hard_decision",
			"stimulus":{"speaker_role":"other","quote":"Can we shrink the canary window to 10 minutes?"},
			"reaction_quote":"No, keep the canary window at 24 hours.",
			"proposition":"Keep the canary window at 24 hours."
		}]}`,
	}
	repPaused, err := c.runDailyStanceV2PassUnlocked(context.Background(), "2026-12-18", dir, StanceV2Shadow, units, fm, rt, c.Config())
	if err != nil {
		t.Fatalf("paused pass err: %v", err)
	}
	if !repPaused.Yielded || fm.calls.Load() != 0 {
		t.Fatalf("expected immediate yield under BackgroundPaused: yielded=%v calls=%d", repPaused.Yielded, fm.calls.Load())
	}

	// 2) RSS above stance threshold yields without calling model.
	c.SetPauseBackground(false)
	c.stanceV2Hook.memSampler = func() int64 { return 360 }
	repRSS, err := c.runDailyStanceV2PassUnlocked(context.Background(), "2026-12-18", dir, StanceV2Shadow, units, fm, rt, c.Config())
	if err != nil {
		t.Fatalf("rss yield err: %v", err)
	}
	if !repRSS.Yielded || repRSS.UnitsYieldedRSS != 1 || fm.calls.Load() != 0 {
		t.Fatalf("expected memory yield: rep=%+v calls=%d", repRSS, fm.calls.Load())
	}

	// 3) Healthy shadow pass writes ONLY to stance-shadow-v2/, leaves state.json
	//    byte-for-byte unchanged, and never creates stances-state.json.
	c.stanceV2Hook.memSampler = func() int64 { return 120 }
	repOK, err := c.runDailyStanceV2PassUnlocked(context.Background(), "2026-12-18", dir, StanceV2Shadow, units, fm, rt, c.Config())
	if err != nil {
		t.Fatalf("shadow pass err: %v", err)
	}
	if repOK.ExchangeEvents != 1 || fm.calls.Load() != 1 {
		t.Fatalf("unexpected shadow pass report: %+v calls=%d", repOK, fm.calls.Load())
	}
	stateAfter, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stateBefore) != string(stateAfter) {
		t.Fatalf("shadow pass mutated state.json")
	}
	if _, err := os.Stat(filepath.Join(dir, stance.StateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("shadow pass must never touch stances-state.json")
	}

	// 4) Curator.ForgetSources cleans stance-shadow-v2/ entries for forgotten source "srcx"
	//    while keeping the primary removed count strictly unchanged.
	removed, err := c.ForgetSources([]string{"srcx"})
	if err != nil {
		t.Fatalf("ForgetSources err: %v", err)
	}
	if removed != 0 {
		t.Fatalf("expected primary removed count 0 (sidecar count logged separately), got %d", removed)
	}
	evs, _, err := stancev2.LoadEventsReadOnly(dir)
	if err != nil || len(evs) != 0 {
		t.Fatalf("events after ForgetSources = %d (err=%v), want 0", len(evs), err)
	}
	posSnap, err := stancev2.LoadPositions(dir)
	if err != nil || len(posSnap.Positions) != 0 {
		t.Fatalf("positions after ForgetSources = %d (err=%v), want 0", len(posSnap.Positions), err)
	}
}

// TestForgetSources_PurgesStanceV2SidecarEvenOnPrimarySaveError verifies that:
// Even when the primary store save returns an error during ForgetSources, the
// deferred sidecar purge MUST still execute (after c.St.Unlock()) and clean
// stance-shadow-v2/.
func TestForgetSources_PurgesStanceV2SidecarEvenOnPrimarySaveError(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	cfg := Defaults()
	cfg.ModelPrimary = []string{"gemini-2.5-flash"}
	c := &Curator{
		St:  st,
		Cfg: cfg,
		Loc: time.UTC,
		Now: func() time.Time { return time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC) },
	}
	rt, err := c.resolveStanceRoute()
	if err != nil {
		t.Fatal(err)
	}
	c.stanceV2Hook.memSampler = func() int64 { return 100 }
	fm := &fakeDailyStanceV2Model{
		extractReply: `{"candidates":[{
			"domain":"work",
			"topic":"rollback policy",
			"speech_act":"assert",
			"commitment":"hard_decision",
			"reaction_quote":"Always keep automatic rollback enabled.",
			"proposition":"Keep automatic rollback enabled."
		}]}`,
	}
	units := []stancev2.Unit{{
		Source:          "S2",
		Ref:             "chats/srcerr-dm1",
		Day:             "2026-12-18",
		UnitKind:        "dm",
		SpeakerStatus:   stancev2.AuthVerifiedSelf,
		SpeakerVerified: true,
		OwnerLines:      []string{"Always keep automatic rollback enabled."},
		Body:            "[OWNER] Owner: Always keep automatic rollback enabled.",
	}}
	rep, err := c.runDailyStanceV2PassUnlocked(context.Background(), "2026-12-18", dir, StanceV2Shadow, units, fm, rt, c.Config())
	if err != nil || rep.ExchangeEvents != 1 {
		t.Fatalf("seed sidecar err=%v rep=%+v", err, rep)
	}

	// Seed one primary item referencing srcerr-dm1 so ForgetSources hits primary
	// state and invokes c.St.Save(), then replace state.json with a non-empty
	// directory so primary Save fails (cross-platform, root-safe) while
	// stance-shadow-v2/ remains writable.
	st.MutateItems()["it-srcerr"] = &store.Item{
		ID:       "it-srcerr",
		Claim:    "synthetic primary item",
		Evidence: []store.Evidence{{Chat: "chats/srcerr-dm1", Day: "2026-12-18"}},
	}
	statePath := filepath.Join(dir, "state.json")
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(statePath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(statePath, "blocker"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, ferr := c.ForgetSources([]string{"srcerr"})
	if ferr == nil {
		t.Fatalf("expected primary Save error when state.json is a non-empty directory")
	}
	evs, _, err := stancev2.LoadEventsReadOnly(dir)
	if err != nil || len(evs) != 0 {
		t.Fatalf("sidecar events after primary-error ForgetSources = %d (err=%v), want 0", len(evs), err)
	}
	posSnap, err := stancev2.LoadPositions(dir)
	if err != nil || len(posSnap.Positions) != 0 {
		t.Fatalf("sidecar positions after primary-error ForgetSources = %d (err=%v), want 0", len(posSnap.Positions), err)
	}
}

// TestRunDailyStanceV2PostPass_WallClockBudgetAndGPTMetric verifies wall-clock
// yielding and ErrNoAllowedModel metric attribution.
func TestRunDailyStanceV2PostPass_WallClockBudgetAndGPTMetric(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")

	t.Run("wall_clock_budget_yields_cleanly_between_units", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		var tick atomic.Int64
		base := time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC)
		cfg := Defaults()
		cfg.ModelPrimary = []string{"gemini-2.5-flash"}
		c := &Curator{
			St:  st,
			Cfg: cfg,
			Loc: time.UTC,
			Now: func() time.Time {
				// First few calls are within budget; once unit 1 finishes, clock jumps +30s.
				n := tick.Add(1)
				if n <= 3 {
					return base
				}
				return base.Add(30 * time.Second)
			},
		}
		c.stanceV2Hook.memSampler = func() int64 { return 100 }
		c.stanceV2Hook.wallClockBudgetOverride = 5 * time.Second
		rt, err := c.resolveStanceRoute()
		if err != nil {
			t.Fatal(err)
		}
		fm := &fakeDailyStanceV2Model{extractReply: `{"candidates":[]}`}
		units := []stancev2.Unit{
			{
				Source: "S2", Ref: "chats/dm-wc-1", Day: "2026-12-18", UnitKind: "dm",
				SpeakerStatus: stancev2.AuthVerifiedSelf, SpeakerVerified: true,
				OwnerLines: []string{"Keep unit one short."},
				Body:       "[OWNER] Owner: Keep unit one short.",
			},
			{
				Source: "S2", Ref: "chats/dm-wc-2", Day: "2026-12-18", UnitKind: "dm",
				SpeakerStatus: stancev2.AuthVerifiedSelf, SpeakerVerified: true,
				OwnerLines: []string{"Unit two should yield on wall clock."},
				Body:       "[OWNER] Owner: Unit two should yield on wall clock.",
			},
		}
		rep, err := c.runDailyStanceV2PassUnlocked(context.Background(), "2026-12-18", dir, StanceV2Shadow, units, fm, rt, c.Config())
		if err != nil {
			t.Fatalf("wall clock pass err: %v", err)
		}
		if !rep.Yielded || rep.YieldReason != "wall_clock_budget" {
			t.Fatalf("expected wall_clock_budget yield, got rep=%+v", rep)
		}
		if rep.UnitsAttempted != 1 || fm.calls.Load() != 1 {
			t.Fatalf("expected exactly 1 unit attempted before budget yield, got attempted=%d calls=%d", rep.UnitsAttempted, fm.calls.Load())
		}
	})

	t.Run("gpt_only_route_records_forbidden_gpt_metric", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		cfg := Defaults()
		cfg.ModelPrimary = []string{"gpt-5.4"}
		cfg.ModelFallback = nil
		c := &Curator{
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Model: &fakeDailyStanceV2Model{},
			Now:   func() time.Time { return time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC) },
		}
		units := []stancev2.Unit{{
			Source: "S2", Ref: "chats/dm-gpt", Day: "2026-12-18", UnitKind: "dm",
			SpeakerStatus: stancev2.AuthVerifiedSelf, SpeakerVerified: true,
			OwnerLines: []string{"Never call forbidden models."},
			Body:       "[OWNER] Owner: Never call forbidden models.",
		}}
		c.runDailyStanceV2PostPassUnlocked(context.Background(), "2026-12-18", StanceV2Shadow, units)
		raw, err := os.ReadFile(stancev2.MetricsDailyPath(dir))
		if err != nil {
			t.Fatalf("read metrics.jsonl: %v", err)
		}
		var m stancev2.DailyMetric
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &m); err != nil {
			t.Fatalf("unmarshal metric: %v", err)
		}
		if m.Errors != 1 || m.ForbiddenGPTBlocked != 1 {
			t.Fatalf("metric = %+v, want Errors=1 ForbiddenGPTBlocked=1", m)
		}
	})
}

type fakeChainedStanceV2AnalogyModel struct {
	extractCalls atomic.Int32
	frameCalls   atomic.Int32
	rulerCalls   atomic.Int32
}

func (f *fakeChainedStanceV2AnalogyModel) Complete(_ context.Context, r model.Request) (model.Response, error) {
	if !r.StrictModels {
		return model.Response{}, errors.New("StrictModels must be true")
	}
	for _, m := range r.Models {
		if !stance.IsAllowedStanceModel(m) {
			return model.Response{}, stance.ErrNoAllowedModel
		}
	}
	switch r.Step {
	case "stance_v2":
		f.extractCalls.Add(1)
		if strings.Contains(r.User, "chats/srcalpha-dm1") {
			return model.Response{
				Text: `{"candidates":[{
					"domain":"work",
					"topic":"ingestion custody",
					"speech_act":"veto",
					"commitment":"hard_decision",
					"projects":["proj-alpha"],
					"stimulus":{"speaker_role":"other","quote":"Should we move ingestion to an external vendor?"},
					"reaction_quote":"No, keep core ingestion in-house for regulatory auditability.",
					"proposition":"Keep core ingestion in-house for regulatory auditability."
				}]}`,
				Model: "gemini-2.5-flash", InTokens: 100, OutTokens: 50,
			}, nil
		}
		if strings.Contains(r.User, "chats/srcbeta-dm2") {
			return model.Response{
				Text: `{"candidates":[{
					"domain":"work",
					"topic":"ledger custody",
					"speech_act":"decide",
					"commitment":"hard_decision",
					"projects":["proj-beta"],
					"reaction_quote":"Keep audit ledger inside owned boundary for regulatory compliance.",
					"proposition":"Keep audit ledger inside owned boundary for regulatory compliance."
				}]}`,
				Model: "gemini-2.5-flash", InTokens: 100, OutTokens: 50,
			}, nil
		}
		if strings.Contains(r.User, "chats/srcexp-dm3") {
			return model.Response{
				Text: `{"candidates":[{
					"domain":"work",
					"topic":"cache idea",
					"speech_act":"probe",
					"commitment":"exploring",
					"reaction_quote":"Maybe we could evaluate a cache layer later?",
					"proposition":"Evaluate a cache layer later."
				}]}`,
				Model: "gemini-2.5-flash", InTokens: 80, OutTokens: 40,
			}, nil
		}
		return model.Response{Text: `{"candidates":[]}`, Model: "gemini-2.5-flash"}, nil

	case "stance_v2_link":
		return model.Response{Text: `{"relation":"new"}`, Model: "gemini-2.5-flash", InTokens: 50, OutTokens: 20}, nil

	case "analogy_frame_extract":
		n := f.frameCalls.Add(1)
		return model.Response{
			Text: fmt.Sprintf(`{
				"skip": false,
				"frame": {
					"domain": "work",
					"actors": ["service-owner", "external-vendor", "compliance-auditor"],
					"tension_a": "faster delivery via managed vendor",
					"tension_b": "preserving sovereign regulatory auditability",
					"binding_constraint": "regulatory audit trail cannot be delegated to an external vendor",
					"move": "keep regulated core path #%d inside owned rollback boundary",
					"because": "external-vendor custody breaks the regulatory audit trail required by compliance-auditor and leaves service-owner unable to roll back.",
					"would_flip_if": "compliance-auditor certifies sovereign vendor telemetry with deterministic rollback SLA",
					"outcome": "held",
					"soft": {
						"reversibility": "costly",
						"incentive_mismatch": "yes",
						"proxy_metric_risk": "unknown",
						"time_horizon": "long"
					},
					"compact_summary": "Keep regulated path #%d in-house when vendor breaks audit trail"
				}
			}`, n, n),
			Model: "gemini-2.5-flash", InTokens: 110, OutTokens: 70,
		}, nil

	case "analogy_ruler_induce":
		f.rulerCalls.Add(1)
		var in struct {
			Frames []struct {
				FrameID string `json:"frame_id"`
			} `json:"frames"`
		}
		if err := json.Unmarshal([]byte(r.User), &in); err != nil {
			return model.Response{}, err
		}
		var ids []string
		for _, fr := range in.Frames {
			ids = append(ids, fr.FrameID)
		}
		idsJSON, _ := json.Marshal(ids)
		return model.Response{
			Text: fmt.Sprintf(`{"rulers":[{
				"domain":"work",
				"principle":"Keep regulated core data paths inside owned rollback boundaries.",
				"failure_boundary":"Fails when certified sovereign provider delivers verifiable rollback SLA.",
				"supporting_frames":%s
			}]}`, string(idsJSON)),
			Model: "gemini-2.5-flash", InTokens: 120, OutTokens: 60,
		}, nil
	}
	return model.Response{Text: `{}`, Model: "gemini-2.5-flash"}, nil
}

// TestRunDailyStanceV2PostPass_ChainsAnalogyAndForgetSources verifies that the
// post-daily stance_v2 pass chains into analogy Frame + Ruler derivation without
// mutating state.json or Live cache, skips non-held positions, and unconditionally
// purges analogy sidecar state on ForgetSources (retiring under-supported Rulers).
func TestRunDailyStanceV2PostPass_ChainsAnalogyAndForgetSources(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	cfg := Defaults()
	cfg.ModelPrimary = []string{"gemini-2.5-flash"}
	live := &Live{}
	fm := &fakeChainedStanceV2AnalogyModel{}
	c := &Curator{
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Live:  live,
		Model: fm,
		Now:   func() time.Time { return time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC) },
	}
	c.Publish()
	snapBefore := live.Snapshot()
	c.stanceV2Hook.memSampler = func() int64 { return 100 }

	units := []stancev2.Unit{
		{
			Source: "S2", Ref: "chats/srcalpha-dm1", Day: "2026-10-12", UnitKind: "dm",
			SpeakerStatus: stancev2.AuthVerifiedSelf, SpeakerVerified: true,
			Projects:   []string{"proj-alpha"},
			OwnerLines: []string{"No, keep core ingestion in-house for regulatory auditability."},
			OtherLines: []string{"Should we move ingestion to an external vendor?"},
			Body:       "[OTHER] Pat: Should we move ingestion to an external vendor?\n[OWNER] Owner: No, keep core ingestion in-house for regulatory auditability.",
		},
		{
			Source: "S2", Ref: "chats/srcbeta-dm2", Day: "2026-11-18", UnitKind: "dm",
			SpeakerStatus: stancev2.AuthVerifiedSelf, SpeakerVerified: true,
			Projects:   []string{"proj-beta"},
			OwnerLines: []string{"Keep audit ledger inside owned boundary for regulatory compliance."},
			Body:       "[OWNER] Owner: Keep audit ledger inside owned boundary for regulatory compliance.",
		},
		{
			Source: "S2", Ref: "chats/srcexp-dm3", Day: "2026-12-18", UnitKind: "dm",
			SpeakerStatus: stancev2.AuthVerifiedSelf, SpeakerVerified: true,
			OwnerLines: []string{"Maybe we could evaluate a cache layer later?"},
			Body:       "[OWNER] Owner: Maybe we could evaluate a cache layer later?",
		},
	}

	c.runDailyStanceV2PostPassUnlocked(context.Background(), "2026-12-19", StanceV2Shadow, units)

	// Verify 2 held positions derived 2 Frames (exploring skipped) and induced 1 active Ruler.
	if fm.frameCalls.Load() != 2 {
		t.Fatalf("expected exactly 2 frame extraction calls (exploring skipped), got %d", fm.frameCalls.Load())
	}
	if fm.rulerCalls.Load() != 1 {
		t.Fatalf("expected 1 ruler induction call, got %d", fm.rulerCalls.Load())
	}
	frames, _, err := analogy.LoadFramesReadOnly(dir)
	if err != nil || len(frames) != 2 {
		t.Fatalf("expected 2 persisted frames, got %d (err=%v)", len(frames), err)
	}
	rulSnap, err := analogy.LoadRulers(dir)
	if err != nil || rulSnap.Summary.Active != 1 {
		t.Fatalf("expected 1 active ruler, got %+v (err=%v)", rulSnap, err)
	}

	// Zero primary state or Live snapshot side effects.
	stateAfter, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stateBefore) != string(stateAfter) {
		t.Fatalf("post-daily stance_v2+analogy pass mutated state.json")
	}
	if live.Snapshot() != snapBefore {
		t.Fatalf("post-daily stance_v2+analogy pass unexpectedly invalidated Live snapshot")
	}
	if _, err := os.Stat(filepath.Join(dir, stance.StateFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("post-daily stance_v2+analogy pass must never create stances-state.json")
	}

	// Curator.ForgetSources cleans BOTH stance-shadow-v2/ and analogy/,
	// keeping primary removed=0 and retiring the active Ruler whose contexts drop < 2.
	removed, err := c.ForgetSources([]string{"srcalpha"})
	if err != nil {
		t.Fatalf("ForgetSources(srcalpha) err: %v", err)
	}
	if removed != 0 {
		t.Fatalf("expected primary removed=0, got %d", removed)
	}
	framesAfter, _, err := analogy.LoadFramesReadOnly(dir)
	if err != nil || len(framesAfter) != 1 {
		t.Fatalf("expected 1 surviving frame after ForgetSources, got %d (err=%v)", len(framesAfter), err)
	}
	rulAfter, err := analogy.LoadRulers(dir)
	if err != nil || rulAfter.Summary.Active != 0 || rulAfter.Summary.Retired != 1 {
		t.Fatalf("expected active ruler retired when support < 2 after ForgetSources, got %+v (err=%v)", rulAfter, err)
	}
}

func TestAnalogyHook_ReconcilesWhenStanceV2YieldsAndGuardsMissingPositions(t *testing.T) {
	t.Setenv(memguard.EnvMemoryLimitMiB, "320")
	t.Setenv(memguard.EnvStanceMemoryYieldMiB, "")
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	seedFrame := func(t *testing.T, dir, fid, pid string) {
		t.Helper()
		rel, err := analogy.AcquireFileLock(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer rel()
		fr := analogy.Frame{
			FrameID:           fid,
			PositionID:        pid,
			Domain:            analogy.DomainWork,
			OriginSpace:       "space-eng",
			OriginProjects:    []string{"proj-alpha"},
			OriginMonth:       "2026-12",
			Actors:            []string{"service-owner", "external-vendor", "compliance-auditor"},
			TensionA:          "delivery speed",
			TensionB:          "vendor lock-in",
			BindingConstraint: "regulatory audit trail retention",
			Move:              "keep core pipeline in-house",
			Because:           "external-vendor optimizes short-term billing while compliance-auditor binds service-owner to audit retention",
			WouldFlipIf:       "export SLA is verified",
			Outcome:           analogy.OutcomeHeld,
			Soft:              analogy.NormalizeSoftFeatures(analogy.SoftFeatures{}),
			CompactSummary:    "In-house core vs vendor lock-in",
			SourceRefs:        []string{"chats/dm-1"},
			Status:            analogy.FrameStatusActive,
			CreatedAt:         now.Format(time.RFC3339),
			UpdatedAt:         now.Format(time.RFC3339),
		}
		if err := analogy.AppendFrameAndSaveLocked(dir, fr, pid, "fp-"+pid, now); err != nil {
			t.Fatal(err)
		}
	}

	// N-2 + N-5: When stance-v2 yields immediately on RSS, deterministic lifecycle
	// reconciliation MUST still run and log frames_retired.
	t.Run("reconciles_even_when_stancev2_yields", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		seedFrame(t, dir, "frm-yield-1", "pos2-yield-1")

		if err := os.MkdirAll(stancev2.StoreDir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		posSnap := &stancev2.PositionsSnapshot{
			Version:   stancev2.StateVersion,
			UpdatedAt: now.Format(time.RFC3339),
			Positions: map[string]*stancev2.Position{
				"pos2-yield-1": {
					PositionID:    "pos2-yield-1",
					Domain:        analogy.DomainWork,
					Proposition:   "Keep core pipeline in-house.",
					EpistemicAuth: stancev2.AuthVerifiedSelf,
					Commitment:    stancev2.CommitHardDecision,
					Status:        stancev2.PosSuperseded,
				},
			},
		}
		rawPos, _ := json.Marshal(posSnap)
		if err := os.WriteFile(stancev2.PositionsPath(dir), rawPos, 0o600); err != nil {
			t.Fatal(err)
		}

		cfg := Defaults()
		cfg.ModelPrimary = []string{"gemini-2.5-flash"}
		var logs []string
		c := &Curator{
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Model: &fakeDailyStanceV2Model{},
			Now:   func() time.Time { return now },
			Logf: func(format string, args ...any) {
				logs = append(logs, fmt.Sprintf(format, args...))
			},
		}
		// Force stance-v2 pass to yield immediately on memory RSS.
		c.stanceV2Hook.memSampler = func() int64 { return 512 }
		units := []stancev2.Unit{{
			Source: "S2", Ref: "chats/dm-yield", Day: "2026-12-19", UnitKind: "dm",
			SpeakerStatus: stancev2.AuthVerifiedSelf, SpeakerVerified: true,
			OwnerLines: []string{"Never skip audit checks."},
			Body:       "[OWNER] Owner: Never skip audit checks.",
		}}
		c.runDailyStanceV2PostPassUnlocked(context.Background(), "2026-12-19", StanceV2Shadow, units)

		frames, _, err := analogy.LoadFramesReadOnly(dir)
		if err != nil || len(frames) != 1 || frames[0].Status != analogy.FrameStatusRetired {
			t.Fatalf("expected frame retired despite stance-v2 yield, got %+v err=%v", frames, err)
		}
		loggedRetire := false
		for _, l := range logs {
			if strings.Contains(l, "frames_retired=1") {
				loggedRetire = true
			}
		}
		if !loggedRetire {
			t.Fatalf("expected frames_retired=1 in hook logs, got %v", logs)
		}
	})

	// N-5 + N-6: Physically missing positions.json skips retirement (protects against
	// accidental file removal), whereas an existing empty positions.json DOES retire dangling frames.
	t.Run("missing_positions_file_skips_reconcile_empty_snapshot_retires", func(t *testing.T) {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		seedFrame(t, dir, "frm-miss-1", "pos2-miss-1")

		cfg := Defaults()
		cfg.ModelPrimary = []string{"gemini-2.5-flash"}
		c := &Curator{
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Model: &fakeDailyStanceV2Model{},
			Now:   func() time.Time { return now },
		}

		// 1. positions.json does NOT exist -> MUST skip retirement, active Frame stays active!
		retF, retR := c.reconcileAnalogyLifecycleUnlocked("2026-12-19", dir, StanceV2Shadow)
		if retF != 0 || retR != 0 {
			t.Fatalf("missing positions.json unexpectedly retired (%d, %d)", retF, retR)
		}
		frames, _, err := analogy.LoadFramesReadOnly(dir)
		if err != nil || len(frames) != 1 || frames[0].Status != analogy.FrameStatusActive {
			t.Fatalf("frame must stay active when positions.json is missing, got %+v err=%v", frames, err)
		}

		// 2. Write a valid empty positions.json -> hook MUST reconcile and retire dangling Frame!
		if err := os.MkdirAll(stancev2.StoreDir(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		emptyPos, _ := json.Marshal(&stancev2.PositionsSnapshot{
			Version:   stancev2.StateVersion,
			UpdatedAt: now.Format(time.RFC3339),
			Positions: map[string]*stancev2.Position{},
		})
		if err := os.WriteFile(stancev2.PositionsPath(dir), emptyPos, 0o600); err != nil {
			t.Fatal(err)
		}

		retF2, _ := c.reconcileAnalogyLifecycleUnlocked("2026-12-19", dir, StanceV2Shadow)
		if retF2 != 1 {
			t.Fatalf("empty existing positions.json expected frames_retired=1, got %d", retF2)
		}
		frames2, _, err := analogy.LoadFramesReadOnly(dir)
		if err != nil || len(frames2) != 1 || frames2[0].Status != analogy.FrameStatusRetired {
			t.Fatalf("frame should be retired on existing empty positions snapshot, got %+v err=%v", frames2, err)
		}
	})
}
