package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestManifestModelFallbackSchema verifies that persona-extension.json registers model_fallback with
// empty default and valid item schema, without pinning a specific extension version string.
func TestManifestModelFallbackSchema(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Type     string `json:"type"`
				Default  any    `json:"default"`
				MaxItems int    `json:"maxItems"`
				Items    struct {
					Type      string `json:"type"`
					MaxLength int    `json:"maxLength"`
					Pattern   string `json:"pattern"`
				} `json:"items"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	prop, ok := m.Configuration.Properties["model_fallback"]
	if !ok {
		t.Fatal("manifest missing configuration.properties.model_fallback")
	}
	if prop.Type != "array" || prop.MaxItems != 8 || prop.Items.Type != "string" || prop.Items.MaxLength != 200 || prop.Items.Pattern == "" {
		t.Fatalf("unexpected model_fallback schema: %+v", prop)
	}
	if !reflect.DeepEqual(prop.Default, []any{}) {
		t.Fatalf("model_fallback default = %#v, want []", prop.Default)
	}
	if len(curate.Defaults().ModelFallback) != 0 {
		t.Fatalf("Defaults().ModelFallback = %v, want empty", curate.Defaults().ModelFallback)
	}
}

// TestManifestModelEffortSchema verifies that persona-extension.json registers model_effort with
// empty default and the accepted effort enum aligned with the Hub messages path.
func TestManifestModelEffortSchema(t *testing.T) {
	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Type    string   `json:"type"`
				Default any      `json:"default"`
				Enum    []string `json:"enum"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	prop, ok := m.Configuration.Properties["model_effort"]
	if !ok {
		t.Fatal("manifest missing configuration.properties.model_effort")
	}
	wantEnum := []string{"", "off", "low", "medium", "high", "xhigh", "max"}
	if prop.Type != "string" || prop.Default != "" || !slices.Equal(prop.Enum, wantEnum) {
		t.Fatalf("unexpected model_effort schema: %+v", prop)
	}
	if curate.Defaults().ModelEffort != "" {
		t.Fatalf("Defaults().ModelEffort = %q, want empty", curate.Defaults().ModelEffort)
	}
}

// TestAppUpdateConfigModelEffortHotReload verifies that UpdateConfig hot-reloads model_effort
// on the main route without restart and toggles between legacy models and candidate effort forms.
func TestAppUpdateConfigModelEffortHotReload(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.ModelLong = "synth-long"
	cfg.ModelShort = "synth-short"
	a := newApp()
	t.Cleanup(a.Close)
	a.hub = &ext.Hub{}
	a.dataDir = dir
	a.hubLoc = time.UTC
	a.setHubCapabilities([]string{"model_candidate_effort"})
	initialRoute := a.buildRoute(cfg, dir, time.UTC)
	a.route = initialRoute
	a.routeRef = model.NewRouteRef(initialRoute)

	type wireCall struct {
		Models     []string `json:"models"`
		Candidates []struct {
			Model  string `json:"model"`
			Effort string `json:"effort"`
		} `json:"candidates"`
	}
	var got wireCall
	mockCall := func(_ context.Context, params, out any) error {
		b, _ := json.Marshal(params)
		got = wireCall{}
		_ = json.Unmarshal(b, &got)
		respBytes, _ := json.Marshal(map[string]any{
			"text":        `{"ok":true}`,
			"json":        json.RawMessage(`{"ok":true}`),
			"model":       "synth-short",
			"candidate":   "synth-short",
			"stop_reason": "end_turn",
		})
		return json.Unmarshal(respBytes, out)
	}
	a.c = &curate.Curator{
		St:        st,
		Cfg:       cfg,
		Loc:       time.UTC,
		Extension: "enkeep-memory",
		Model: model.Hub{
			Extension:               "enkeep-memory",
			Route:                   initialRoute,
			RouteRef:                a.routeRef,
			SupportsCandidateEffort: model.SupportsCandidateEffort(a.hubCapabilities()),
			TestCall:                mockCall,
		},
		Live: &curate.Live{},
	}

	// Default model_effort == "": legacy models list, no candidates.
	if _, err := a.c.Model.Complete(context.Background(), model.Request{Step: "daily", User: "synth", MaxTokens: 100}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Models, []string{"synth-short"}) || len(got.Candidates) != 0 {
		t.Fatalf("default call = %+v, want models=[synth-short] and no candidates", got)
	}

	// Hot-reload model_effort = "low": switches to per-candidate effort on the next call.
	if err := a.UpdateConfig(json.RawMessage(`{"model_long":"synth-long","model_short":"synth-short","model_effort":"low"}`)); err != nil {
		t.Fatalf("UpdateConfig(low): %v", err)
	}
	if _, err := a.c.Model.Complete(context.Background(), model.Request{Step: "daily", User: "synth", MaxTokens: 100}); err != nil {
		t.Fatal(err)
	}
	if len(got.Models) != 0 || len(got.Candidates) != 1 || got.Candidates[0].Model != "synth-short" || got.Candidates[0].Effort != "low" {
		t.Fatalf("model_effort=low call = %+v, want candidates=[{synth-short low}]", got)
	}

	// Explicit per-request effort still overrides configured model_effort.
	if _, err := a.c.Model.Complete(context.Background(), model.Request{Step: "daily", User: "synth", MaxTokens: 100, Effort: "high"}); err != nil {
		t.Fatal(err)
	}
	if len(got.Candidates) != 1 || got.Candidates[0].Effort != "high" {
		t.Fatalf("explicit override call = %+v, want effort=high", got)
	}

	// Clearing model_effort returns to legacy models list.
	if err := a.UpdateConfig(json.RawMessage(`{"model_long":"synth-long","model_short":"synth-short","model_effort":""}`)); err != nil {
		t.Fatalf("UpdateConfig(empty): %v", err)
	}
	if _, err := a.c.Model.Complete(context.Background(), model.Request{Step: "daily", User: "synth", MaxTokens: 100}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Models, []string{"synth-short"}) || len(got.Candidates) != 0 {
		t.Fatalf("cleared call = %+v, want models=[synth-short] and no candidates", got)
	}

	// Invalid model_effort is rejected without corrupting the active route.
	if err := a.UpdateConfig(json.RawMessage(`{"model_long":"synth-long","model_short":"synth-short","model_effort":"minimal"}`)); err == nil {
		t.Fatal("UpdateConfig(minimal) succeeded, want error")
	}
}

// TestAppUpdateConfigModelRouteHotReload verifies that UpdateConfig rebuilds the model route
// without restart, leaves in-flight calls undisturbed, applies immediately on the next call,
// updates modelText(), overviewRunner(), and History Lane bundle cache, preserves routeStats,
// and is race-safe under concurrent readers.
func TestAppUpdateConfigModelRouteHotReload(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := curate.Defaults()
	cfg.ModelLong = "synth-long"
	cfg.ModelShort = "synth-short"
	a := newApp()
	t.Cleanup(a.Close)
	a.hub = &ext.Hub{}
	a.dataDir = dir
	a.hubLoc = time.UTC
	a.routeStats = model.OpenStats(dir, time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC))
	a.routeStats.Loc = time.UTC
	initialRoute := a.buildRoute(cfg, dir, time.UTC)
	a.route = initialRoute
	a.routeRef = model.NewRouteRef(initialRoute)

	var (
		mu        sync.Mutex
		wireCalls = map[string][]string{}
		inFlight  = make(chan struct{})
		release   = make(chan struct{})
	)
	mockCall := func(_ context.Context, params, out any) error {
		b, _ := json.Marshal(params)
		var p struct {
			Label  string   `json:"label"`
			Models []string `json:"models"`
		}
		_ = json.Unmarshal(b, &p)
		mu.Lock()
		wireCalls[p.Label] = append([]string(nil), p.Models...)
		mu.Unlock()
		if p.Label == "inflight" {
			close(inFlight)
			<-release
		}
		cand := ""
		if len(p.Models) > 0 {
			cand = p.Models[0]
		}
		text := `{"ok":true}`
		if p.Label == "daily" {
			text = `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[{"facet":"interaction","type":"guardrail","text":"Always check soil moisture before watering synthetic plants","domain":"life","scope":"global","durable":true,"guardrail_exempt":true,"impact":{"moment":"every_turn","action":"check soil moisture before watering"},"evidence":[{"n":1,"quote":"Always check soil moisture before watering synthetic plants."}],"confidence":"high"}]}`
		}
		res := struct {
			wire.ModelCompleteResult
			Candidate string `json:"candidate,omitempty"`
		}{
			ModelCompleteResult: wire.ModelCompleteResult{
				Text:       text,
				Model:      cand,
				StopReason: "end_turn",
			},
			Candidate: cand,
		}
		if res.Model == "" {
			res.Model = "purpose-model"
		}
		rb, _ := json.Marshal(res)
		return json.Unmarshal(rb, out)
	}
	a.c = &curate.Curator{
		St:        st,
		Cfg:       cfg,
		Loc:       time.UTC,
		Live:      &curate.Live{},
		Now:       func() time.Time { return time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC) },
		Extension: "enkeep-memory",
		Model:     model.Hub{Extension: "enkeep-memory", Route: initialRoute, RouteRef: a.routeRef, TestCall: mockCall},
	}

	// Prime History Lane bundle with empty dedicated model (inherits main route) before UpdateConfig.
	hlInherit := curate.DefaultHistoryLane()
	hlInherit.Enabled = true
	laneCallerBefore := a.historyLaneCaller(hlInherit)
	if mc, ok := laneCallerBefore.(*history.ModelContractCaller); !ok {
		t.Fatalf("lane caller type = %T", laneCallerBefore)
	} else if lh, ok := mc.Model.(model.Hub); !ok || lh.Route != initialRoute {
		t.Fatalf("initial lane Hub route = %+v, want initialRoute", mc.Model)
	}

	// Copy model value as rulebook/overview/Metered callers do: hot reload must apply to copies too.
	copiedModel := a.c.Model

	// Start an in-flight call on the initial default route (empty model_fallback).
	var wg sync.WaitGroup
	wg.Add(1)
	var inflightErr error
	go func() {
		defer wg.Done()
		_, inflightErr = copiedModel.Complete(context.Background(), model.Request{Step: "inflight", User: "synth"})
	}()
	<-inFlight

	// Hot-update config to add model_fallback while the first call is still in flight.
	if err := a.UpdateConfig(json.RawMessage(`{"model_long":"synth-long","model_short":"synth-short","model_fallback":["synth-fb-1","synth-fb-2"]}`)); err != nil {
		t.Fatalf("UpdateConfig fallback: %v", err)
	}

	// Next call immediately sees the updated chain (including through copiedModel).
	if _, err := copiedModel.Complete(context.Background(), model.Request{Step: "after-fb", User: "synth"}); err != nil {
		t.Fatalf("Complete after-fb: %v", err)
	}
	close(release)
	wg.Wait()
	if inflightErr != nil {
		t.Fatalf("inflight err: %v", inflightErr)
	}

	mu.Lock()
	gotInflight := slices.Clone(wireCalls["inflight"])
	gotAfterFB := slices.Clone(wireCalls["after-fb"])
	mu.Unlock()
	if !slices.Equal(gotInflight, []string{"synth-short"}) {
		t.Fatalf("inflight models = %v, want [synth-short]", gotInflight)
	}
	if !slices.Equal(gotAfterFB, []string{"synth-short", "synth-fb-1", "synth-fb-2"}) {
		t.Fatalf("after-fb models = %v, want [synth-short synth-fb-1 synth-fb-2]", gotAfterFB)
	}
	if txt := a.modelText(); !strings.Contains(txt, "; then synth-fb-1 → synth-fb-2.") {
		t.Fatalf("modelText missing fallback after UpdateConfig:\n%s", txt)
	}
	// History Lane bundle cache invalidates on route generation change and picks up the new main route.
	laneCallerAfter := a.historyLaneCaller(hlInherit)
	if laneCallerAfter == laneCallerBefore {
		t.Fatal("History Lane bundle was not rebuilt after main route UpdateConfig")
	}
	if mc, ok := laneCallerAfter.(*history.ModelContractCaller); !ok {
		t.Fatalf("rebuilt lane caller type = %T", laneCallerAfter)
	} else if lh, ok := mc.Model.(model.Hub); !ok || lh.Route == nil || !slices.Equal(lh.Route.Fallback, []string{"synth-fb-1", "synth-fb-2"}) {
		t.Fatalf("rebuilt lane Hub route = %+v, want fallback [synth-fb-1 synth-fb-2]", mc.Model)
	}
	// Stats preserved across hot reload (both calls counted on the same Stats instance).
	if snap := a.currentRoute().Stats.Snapshot(); snap.Calls != 2 {
		t.Fatalf("route stats calls = %d, want 2", snap.Calls)
	}

	// Hot-switch to purpose mode and back to chain mode.
	if err := a.UpdateConfig(json.RawMessage(`{"model_route":"purpose"}`)); err != nil {
		t.Fatalf("UpdateConfig purpose: %v", err)
	}
	if _, err := copiedModel.Complete(context.Background(), model.Request{Step: "purpose-call", User: "synth"}); err != nil {
		t.Fatalf("purpose-call: %v", err)
	}
	mu.Lock()
	gotPurpose := slices.Clone(wireCalls["purpose-call"])
	mu.Unlock()
	if len(gotPurpose) != 0 {
		t.Fatalf("purpose mode should omit models, got %v", gotPurpose)
	}
	if txt := a.modelText(); !strings.Contains(txt, "Model route: off") {
		t.Fatalf("modelText in purpose mode:\n%s", txt)
	}

	if err := a.UpdateConfig(json.RawMessage(`{"model_route":"chain","model_long":"synth-long","model_short":"synth-short","model_fallback":["synth-fb-3"]}`)); err != nil {
		t.Fatalf("UpdateConfig back to chain: %v", err)
	}
	if _, err := copiedModel.Complete(context.Background(), model.Request{Step: "back-to-chain", User: "synth"}); err != nil {
		t.Fatalf("back-to-chain: %v", err)
	}
	mu.Lock()
	gotBack := slices.Clone(wireCalls["back-to-chain"])
	mu.Unlock()
	if !slices.Equal(gotBack, []string{"synth-short", "synth-fb-3"}) {
		t.Fatalf("back-to-chain models = %v, want [synth-short synth-fb-3]", gotBack)
	}
	if snap := a.currentRoute().Stats.Snapshot(); snap.Calls != 3 {
		t.Fatalf("route stats calls after purpose->chain = %d, want 3", snap.Calls)
	}

	// Seed synthetic source, live entry, overview handle, and initial snapshot for concurrent readers.
	raceUpdated := time.Date(2026, 5, 1, 18, 0, 0, 0, time.UTC)
	raceEntry, raceDetail := appSynthEntry("persona-synth-race", "Synth Race Chat", raceUpdated)
	a.c.Src = &synthPriorPromptSource{
		updated: raceUpdated,
		entry:   raceEntry,
		detail:  raceDetail,
		dayRes: wire.KBDayResult{
			Day: "2026-05-01",
			Messages: []wire.KBDayMessage{
				{N: 1, Text: "10:00 Me: Always check soil moisture before watering synthetic plants."},
				{N: 2, Text: "10:01 Assistant: Noted, I will check soil moisture first."},
			},
		},
	}
	a.openOverview(dir)
	st.Lock()
	if st.S.Entries == nil {
		st.S.Entries = map[string]*entry.Entry{}
	}
	st.S.Entries["e-synth-race-1"] = &entry.Entry{
		ID:         "e-synth-race-1",
		Facet:      entry.Interaction,
		Grain:      entry.Action,
		Type:       "guardrail",
		Text:       "Always check soil moisture before watering synthetic plants",
		Status:     entry.Candidate,
		First:      "2026-05-01",
		Last:       "2026-05-01",
		ActiveDays: []string{"2026-05-01"},
	}
	a.c.Publish()
	st.Unlock()
	snap, err := a.snapshotState()
	if err != nil {
		t.Fatalf("snapshotState before race loop: %v", err)
	}

	// Concurrent UpdateConfig + main-package and internal/curate readers race test.
	start := make(chan struct{})
	var rwg sync.WaitGroup
	for g := 0; g < 4; g++ {
		rwg.Add(1)
		go func(id int) {
			defer rwg.Done()
			<-start
			for i := 0; i < 80; i++ {
				_, _ = copiedModel.Complete(context.Background(), model.Request{Step: fmt.Sprintf("race-%d", id), User: "synth"})
				_ = a.modelText()
				_ = a.overviewRunner()
				a.overviewRefresh(snap)
				_ = a.standingProfile()
				_ = a.selfcardAtlasEnabled()
				_ = a.ledgerPolicy()
				_ = a.overviewStandingMode()
				_, _ = a.scheduleTimes()
				_ = a.prefLang()
				_ = a.portraitSnapshot(snap)
				_ = a.historyLaneCaller(hlInherit)
				a.noteHistoryDirty(wire.KBChangedEvent{Kind: "chats", ID: "synth-chat", What: "messages"}, "synth")
				_ = a.c.CloneForIsolatedRun(st, nil)
			}
		}(g)
	}
	rwg.Add(1)
	go func() {
		defer rwg.Done()
		<-start
		for i := 0; i < 20; i++ {
			a.overviewPortrait(context.Background(), snap)
		}
	}()
	rwg.Add(1)
	go func() {
		defer rwg.Done()
		<-start
		for i := 0; i < 15; i++ {
			_, _ = a.c.RunFast(context.Background())
		}
	}()
	rwg.Add(1)
	go func() {
		defer rwg.Done()
		<-start
		for i := 0; i < 10; i++ {
			day := fmt.Sprintf("2026-05-%02d", (i%5)+1)
			_, _ = a.c.RunDaily(context.Background(), day, false)
			_, _, _ = a.c.SyncPeopleProfiles(context.Background(), day, "")
			st.Lock()
			_ = a.c.RerunPlan()
			_, _ = a.c.RunSettleV2(day, nil)
			st.Unlock()
		}
	}()
	rwg.Add(1)
	go func() {
		defer rwg.Done()
		<-start
		configs := []string{
			`{"daily_at":"03:30","weekly_at":"05:30","standing_auto_promote":"shadow","overview_standing":"shadow","standing_profile":"legacy","settle_v2":"off","applicability_merge":"off","selfcard_atlas":false,"model_route":"chain","model_long":"claude-sonnet-5-5","model_short":"claude-haiku-5-5","model_fallback":["synth-r1"],"model_long_above":16000,"model_timeout":180,"history_lane":{"enabled":false,"mode":"shadow"}}`,
			`{"daily_at":"04:00","weekly_at":"06:00","standing_auto_promote":"active","overview_standing":"single","standing_profile":"core15","settle_v2":"shadow","applicability_merge":"shadow","selfcard_atlas":true,"model_route":"purpose","history_lane":{"enabled":true,"mode":"shadow","sources":["synth"]}}`,
			`{"daily_at":"04:15","weekly_at":"06:15","standing_auto_promote":"shadow","overview_standing":"direct","standing_profile":"legacy","settle_v2":"on","applicability_merge":"on","selfcard_atlas":false,"model_route":"chain","model_long":"synth-long-alt","model_short":"synth-short-alt","model_fallback":["synth-r2"],"model_long_above":12000,"model_timeout":120,"history_lane":{"enabled":false,"mode":"off"}}`,
		}
		for i := 0; i < 120; i++ {
			if err := a.UpdateConfig(json.RawMessage(configs[i%len(configs)])); err != nil {
				t.Errorf("concurrent UpdateConfig: %v", err)
				return
			}
		}
	}()
	close(start)
	rwg.Wait()
	a.DrainPublish()
	// After concurrent updates settle, historyLaneCaller must never retain a stale route paired with
	// the latest generation: the mounted lane route must match the final currentRouteSnapshot().
	finalRt, finalGen := a.currentRouteSnapshot()
	finalCaller := a.historyLaneCaller(hlInherit)
	mcFinal, ok := finalCaller.(*history.ModelContractCaller)
	if !ok {
		t.Fatalf("final lane caller type = %T", finalCaller)
	}
	lhFinal, ok := mcFinal.Model.(model.Hub)
	if !ok || lhFinal.Route != finalRt {
		t.Fatalf("final lane Hub route = %p (%+v), want exact finalRoute %p at gen %d", lhFinal.Route, lhFinal.Route, finalRt, finalGen)
	}
	if a.histBundle == nil || !strings.HasSuffix(a.histBundle.sig, fmt.Sprintf("|route_gen=%d", finalGen)) {
		t.Fatalf("final histBundle sig = %+v, want route_gen=%d", a.histBundle, finalGen)
	}
	// Verify final config via a.cfg() (never direct a.c.Cfg) and nil-receiver zero Config{}.
	finalCfg := a.cfg()
	if finalCfg.DailyAt != "04:15" || finalCfg.SettleV2 != curate.SettleV2On ||
		finalCfg.ApplicabilityMerge != curate.ApplicabilityMergeShadow || !finalCfg.ApplicabilityMergeCoercedFromConfig {
		t.Fatalf("unexpected final cfg after 120 updates: %+v", finalCfg)
	}
	if got := (*app)(nil).cfg(); !reflect.DeepEqual(got, curate.Config{}) {
		t.Fatalf("(*app)(nil).cfg() = %+v, want zero curate.Config{}", got)
	}
	if got := (&app{}).cfg(); !reflect.DeepEqual(got, curate.Config{}) {
		t.Fatalf("(&app{}).cfg() = %+v, want zero curate.Config{}", got)
	}
}

type synthPriorPromptSource struct {
	day     string
	updated time.Time
	entry   wire.KBEntry
	detail  wire.KBDetail
	dayRes  wire.KBDayResult
}

func (s *synthPriorPromptSource) List(context.Context, string) ([]wire.KBEntry, error) {
	return nil, nil
}
func (s *synthPriorPromptSource) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if kind == "chats" && id == s.entry.ID {
		return s.detail, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}
func (s *synthPriorPromptSource) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if chat == s.entry.ID && (s.day == "" || day == s.day) {
		res := s.dayRes
		res.Day = day
		return res, nil
	}
	return wire.KBDayResult{Day: day}, nil
}
func (s *synthPriorPromptSource) Recent(context.Context, time.Time, time.Time) ([]wire.KBEntry, error) {
	return []wire.KBEntry{s.entry}, nil
}
func (s *synthPriorPromptSource) Update(context.Context, wire.KBUpdateParams) (map[string]json.RawMessage, error) {
	return nil, nil
}
func (s *synthPriorPromptSource) Owner(context.Context) (wire.KBOwner, error) {
	return wire.KBOwner{Name: "Synth Owner"}, nil
}

// TestAppForcedRerunPriorPromptDoesNotStampNewPromptMarker verifies that completing a forced rerun
// which replayed earlier-prompt Done answers removes the day from ForceReruns without stamping
// day@schema.DailyPrompt into State.Reruns, so a later non-forced prompt-upgrade rerun still queues it.
func TestAppForcedRerunPriorPromptDoesNotStampNewPromptMarker(t *testing.T) {
	const rerunDay = "2026-05-15"
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	updated := time.Date(2026, 5, 15, 18, 0, 0, 0, time.UTC)
	e, d := appSynthEntry("persona-synth-prior", "Synth Prior Chat", updated)
	src := &synthPriorPromptSource{
		day:     rerunDay,
		updated: updated,
		entry:   e,
		detail:  d,
		dayRes: wire.KBDayResult{
			Day: rerunDay,
			Messages: []wire.KBDayMessage{
				{N: 1, Text: "10:00 我: 浇水前先检查土壤湿度。"},
				{N: 2, Text: "10:01 助手: 好的，先检查湿度。"},
			},
		},
	}

	// Seed a daily/20 Done record whose key matches this exact synthetic unit under daily/20.
	cfg := curate.Defaults()
	cfg.Mode = "shadow"
	cfg.Language = "zh-Hans"
	cfg.AdmitAllBelowTokens = 0
	now := time.Date(2026, 5, 20, 5, 0, 0, 0, time.UTC)
	c := &curate.Curator{
		Src: src,
		St:  st,
		Cfg: cfg,
		Loc: time.UTC,
		Now: func() time.Time { return now },
	}
	var sig strings.Builder
	for _, m := range src.dayRes.Messages {
		l := voice.Relabel(norm.Parse(m.N, m.Text))
		who := ""
		if voice.Role(l, "assistant") == voice.RoleUser {
			who = entry.WhoSelf
		}
		fmt.Fprintf(&sig, "%d\x00%s\x00%s\x00%s\n", l.N, l.Speaker, l.Body, who)
	}
	sum := sha1.Sum([]byte(strings.Join([]string{"daily", "chats/" + e.ID, rerunDay, sig.String(), "daily/20", "zh-Hans"}, "\x1f")))
	priorKey := hex.EncodeToString(sum[:])[:20]
	rawPath, err := st.PutRaw(priorKey, []byte(`{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	st.PutDone(&store.Done{
		Key:     priorKey,
		Step:    "daily",
		Chat:    "chats/" + e.ID,
		Day:     rerunDay,
		At:      "2026-05-16T03:30:00Z",
		Raw:     rawPath,
		Shown:   []int{1, 2},
		Prompt:  "daily/20",
		Ruleset: schema.Ruleset,
		Tier:    "own",
	})
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}

	var dailyCalls atomic.Int32
	a := newApp()
	a.dataDir = dir
	a.hubLoc = time.UTC
	c.Live = &curate.Live{}
	c.Model = model.Hub{
		TestCall: func(_ context.Context, params, out any) error {
			b, _ := json.Marshal(params)
			var p struct {
				Label string `json:"label"`
			}
			_ = json.Unmarshal(b, &p)
			if p.Label == "daily" {
				dailyCalls.Add(1)
			}
			res := wire.ModelCompleteResult{Text: `{"summary":[],"facts":[],"mentions":[],"assertions":[],"observations":[]}`, Model: "synth-m", StopReason: "end_turn"}
			rb, _ := json.Marshal(res)
			return json.Unmarshal(rb, out)
		},
	}
	a.c = c
	st.Lock()
	a.c.Publish()
	st.Unlock()

	if _, err := a.c.QueueRerun(rerunDay, rerunDay, "2026-05-20", true); err != nil {
		t.Fatalf("QueueRerun force: %v", err)
	}
	if !a.start(context.Background(), "daily", rerunDay) {
		t.Fatal("start returned false")
	}
	for i := 0; i < 600; i++ {
		if a.runningNow() == "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.runningNow() != "" {
		t.Fatal("forced rerun did not finish in time")
	}
	if got := dailyCalls.Load(); got != 0 {
		t.Fatalf("daily model calls = %d, want 0 (prior daily/20 answer must be replayed)", got)
	}
	if slices.Contains(st.S.ForceReruns, rerunDay) {
		t.Fatalf("ForceReruns still contains %s: %v", rerunDay, st.S.ForceReruns)
	}
	if slices.Contains(st.S.Reruns, rerunDay+"@"+schema.DailyPrompt) {
		t.Fatalf("Reruns must not stamp %s@%s after prior-prompt replay: %v", rerunDay, schema.DailyPrompt, st.S.Reruns)
	}
	// A subsequent non-forced rerun must still be accepted for upgrading to schema.DailyPrompt.
	req, err := a.c.QueueRerun(rerunDay, rerunDay, "2026-05-20", false)
	if err != nil || !slices.Equal(req.Queued, []string{rerunDay}) {
		t.Fatalf("subsequent non-forced QueueRerun = %+v err=%v, want [%s]", req, err, rerunDay)
	}
}
