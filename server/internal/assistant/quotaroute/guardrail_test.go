package quotaroute

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
)

func guardrailForTest(mode, level string, paused ...string) Guardrail {
	return Guardrail{id: "example-weekly", provider: "example", mode: mode, level: level, paused: slices.Clone(paused)}
}

func parseGuardrailDoc(t *testing.T, doc string) Snapshot {
	t.Helper()
	snap, ok := Parse([]byte(doc), now)
	if !ok {
		t.Fatal("quota/1 document was rejected")
	}
	return snap
}

func minimalGuardrail(id string) string {
	return fmt.Sprintf(`{"id":%q,"provider":"example","mode":"soft_tiered","level":"normal","paused_workloads":[],"active_accounts":1,"schedulable_accounts":1}`, id)
}

func guardrailPool(id string, buckets ...AccountBucket) Pool {
	return Pool{id: id, provider: "example", poolKind: KindMetered, routePolicy: PolicyBestBucket, healthy: true,
		accountBuckets: buckets}
}

func schedulableAccountGuardrail() AccountGuardrail {
	return AccountGuardrail{schedulable: true, level: GuardrailLevelNormal}
}

func TestEvaluateSoftTieredTiers(t *testing.T) {
	for _, c := range []struct {
		name        string
		level       string
		warning     bool
		paused      []string
		workload    string
		blocked     bool
		soft        bool
		wantWarning bool
	}{
		{name: "70 percent pauses background routines", level: GuardrailLevelPauseBackground,
			paused: []string{WorkloadBackgroundRoutine}, workload: WorkloadBackgroundRoutine, blocked: true, soft: true},
		{name: "70 percent leaves subagent batches alone", level: GuardrailLevelPauseBackground,
			paused: []string{WorkloadBackgroundRoutine}, workload: WorkloadSubagentBatch},
		{name: "85 percent pauses subagent batches with a warning", level: GuardrailLevelPauseSubagentWarn, warning: true,
			paused: []string{WorkloadBackgroundRoutine, WorkloadSubagentBatch}, workload: WorkloadSubagentBatch,
			blocked: true, soft: true, wantWarning: true},
		{name: "85 percent warns and pauses background routines", level: GuardrailLevelPauseSubagentWarn, warning: true,
			paused: []string{WorkloadBackgroundRoutine, WorkloadSubagentBatch}, workload: WorkloadBackgroundRoutine,
			blocked: true, soft: true, wantWarning: true},
		{name: "90 percent interactive only keeps the main session running", level: GuardrailLevelInteractiveOnly, warning: true,
			paused: []string{WorkloadBackgroundRoutine, WorkloadSubagentBatch}, workload: WorkloadInteractiveMain,
			wantWarning: true},
		{name: "an empty workload is the protected main session", level: GuardrailLevelInteractiveOnly,
			paused: []string{WorkloadBackgroundRoutine}, workload: ""},
		{name: "blank workload is the protected main session", level: GuardrailLevelInteractiveOnly,
			paused: []string{WorkloadBackgroundRoutine}, workload: "   "},
		{name: "a malicious paused list cannot block interactive main", level: GuardrailLevelInteractiveOnly, warning: true,
			paused: []string{WorkloadInteractiveMain, WorkloadBackgroundRoutine}, workload: WorkloadInteractiveMain,
			wantWarning: true},
		{name: "even a blocked level cannot soft-block interactive main", level: GuardrailLevelBlocked, warning: true,
			paused: []string{WorkloadInteractiveMain}, workload: WorkloadInteractiveMain, wantWarning: true},
		{name: "interactive only does not imply a pause without the workload list", level: GuardrailLevelInteractiveOnly,
			workload: WorkloadBackgroundRoutine},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := guardrailForTest(GuardrailModeSoftTiered, c.level, c.paused...)
			g.warning = c.warning
			got := EvaluateGuardrail(g, c.workload, false)
			if got.Blocked() != c.blocked || got.Soft() != c.soft || got.Warning() != c.wantWarning {
				t.Fatalf("decision = %+v, want blocked=%v soft=%v warning=%v", got, c.blocked, c.soft, c.wantWarning)
			}
		})
	}
}

func TestEvaluateIncompleteAndFailOpen(t *testing.T) {
	for _, c := range []struct {
		name        string
		mode        string
		level       string
		paused      []string
		warning     bool
		incomplete  bool
		stale       bool
		workload    string
		blocked     bool
		soft        bool
		wantWarning bool
	}{
		{name: "incomplete normal still warns", mode: GuardrailModeSoftTiered, level: GuardrailLevelNormal,
			warning: true, incomplete: true, workload: WorkloadBackgroundRoutine, wantWarning: true},
		{name: "incomplete pause background still pauses", mode: GuardrailModeSoftTiered,
			level: GuardrailLevelPauseBackground, paused: []string{WorkloadBackgroundRoutine}, incomplete: true,
			workload: WorkloadBackgroundRoutine, blocked: true, soft: true},
		{name: "incomplete hard block still blocks interactive", mode: GuardrailModeHardPool,
			level: GuardrailLevelBlocked, incomplete: true, workload: WorkloadInteractiveMain, blocked: true},
		{name: "unknown level fails open even when paused", mode: GuardrailModeHardPool,
			level: GuardrailLevelUnknown, paused: []string{WorkloadInteractiveMain}, warning: true,
			workload: WorkloadInteractiveMain},
		{name: "empty level fails open", mode: GuardrailModeSoftTiered, paused: []string{WorkloadBackgroundRoutine},
			warning: true, workload: WorkloadBackgroundRoutine},
		{name: "stale fails open", mode: GuardrailModeHardPool, level: GuardrailLevelBlocked, warning: true,
			stale: true, workload: WorkloadInteractiveMain},
		{name: "missing mode fails open", level: GuardrailLevelBlocked, paused: []string{WorkloadInteractiveMain},
			warning: true, workload: WorkloadInteractiveMain},
		{name: "unknown mode fails open", mode: "other", level: GuardrailLevelBlocked,
			paused: []string{WorkloadInteractiveMain}, warning: true, workload: WorkloadInteractiveMain},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := guardrailForTest(c.mode, c.level, c.paused...)
			g.warning, g.incomplete = c.warning, c.incomplete
			got := EvaluateGuardrail(g, c.workload, c.stale)
			if got.Blocked() != c.blocked || got.Soft() != c.soft || got.Warning() != c.wantWarning {
				t.Fatalf("decision = %+v, want blocked=%v soft=%v warning=%v", got, c.blocked, c.soft, c.wantWarning)
			}
		})
	}
}

func TestEvaluateHardPool(t *testing.T) {
	for _, c := range []struct {
		name     string
		level    string
		paused   []string
		workload string
		blocked  bool
	}{
		{name: "blocked level stops interactive with an empty workload list", level: GuardrailLevelBlocked,
			workload: WorkloadInteractiveMain, blocked: true},
		{name: "blocked level stops background", level: GuardrailLevelBlocked,
			workload: WorkloadBackgroundRoutine, blocked: true},
		{name: "named interactive pause stops the main session", level: GuardrailLevelInteractiveOnly,
			paused: []string{WorkloadInteractiveMain}, workload: WorkloadInteractiveMain, blocked: true},
		{name: "named background pause stops only background", level: GuardrailLevelPauseBackground,
			paused: []string{WorkloadBackgroundRoutine}, workload: WorkloadBackgroundRoutine, blocked: true},
		{name: "background pause does not stop interactive", level: GuardrailLevelPauseBackground,
			paused: []string{WorkloadBackgroundRoutine}, workload: WorkloadInteractiveMain},
		{name: "normal level with no pause stays open", level: GuardrailLevelNormal,
			workload: WorkloadSubagentBatch},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := guardrailForTest(GuardrailModeHardPool, c.level, c.paused...)
			g.warning = true
			got := EvaluateGuardrail(g, c.workload, false)
			if got.Blocked() != c.blocked || got.Soft() {
				t.Fatalf("decision = %+v, want blocked=%v and Soft=false", got, c.blocked)
			}
			if !got.Warning() {
				t.Fatalf("Warning = false, want the source warning preserved")
			}
		})
	}
}

func TestParseGuardrailFieldsAndDefensiveReads(t *testing.T) {
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","pools":[
	  {"id":"example-pool","provider":"example","pool_kind":"metered","guardrail":{
	    "mode":"hard_pool","level":"blocked","warning":true,"paused_workloads":["interactive_main"],
	    "active_accounts":3,"schedulable_accounts":0,"parked_accounts":2,"excluded_accounts":1,"unobserved_accounts":0,
	    "incomplete":true,"reason":"pool_hold"}},
	  {"id":"example-fallback","provider":"example","pool_kind":"metered"},
	  {"id":"example-other","provider":"other","pool_kind":"metered"}
	],"guardrails":[
	  {"id":"example-weekly","provider":"example","mode":"soft_tiered","level":"pause_subagent_warn",
	   "paused_workloads":["background_routine","background_routine","subagent_batch","unknown_job",7],
	   "warning":true,"window_minutes":10080,"observed_percent":85.5,"max_observed_percent":91.2,
	   "threshold_percent":85,"active_accounts":4,"schedulable_accounts":2,"parked_accounts":1,
	   "excluded_accounts":1,"unobserved_accounts":1,"incomplete":true,"reason":"weekly_85"}
	]}`)
	if len(snap.guardrails) != 1 || len(snap.pools) != 3 {
		t.Fatalf("guardrails=%d pools=%d, want 1 and 3", len(snap.guardrails), len(snap.pools))
	}
	g := snap.guardrails[0]
	if g.ID() != "example-weekly" || g.Provider() != "example" || g.Mode() != GuardrailModeSoftTiered ||
		g.Level() != GuardrailLevelPauseSubagentWarn || !g.Warning() || g.WindowMinutes() != 10080 ||
		g.ActiveAccounts() != 4 || g.SchedulableAccounts() != 2 || g.ParkedAccounts() != 1 ||
		g.ExcludedAccounts() != 1 || g.UnobservedAccounts() != 1 || !g.Incomplete() || g.Reason() != "weekly_85" {
		t.Errorf("guardrail fields were not kept: %+v", g)
	}
	if !slices.Equal(g.PausedWorkloads(), []string{WorkloadBackgroundRoutine, WorkloadSubagentBatch}) {
		t.Errorf("paused workloads = %v, want the deduplicated whitelist", g.PausedWorkloads())
	}
	if g.ObservedPercent() == nil || *g.ObservedPercent() != 85.5 ||
		g.MaxObservedPercent() == nil || *g.MaxObservedPercent() != 91.2 ||
		g.ThresholdPercent() == nil || *g.ThresholdPercent() != 85 {
		t.Errorf("percent fields = %v %v %v, want 85.5 91.2 85", g.ObservedPercent(), g.MaxObservedPercent(), g.ThresholdPercent())
	}

	// Every optional pointer and slice is a copy.
	paused := g.PausedWorkloads()
	paused[0] = "changed"
	observed := g.ObservedPercent()
	*observed = 1
	if g.PausedWorkloads()[0] != WorkloadBackgroundRoutine || *g.ObservedPercent() != 85.5 {
		t.Fatal("a caller could mutate the parsed guardrail through a getter")
	}
	all := snap.Guardrails()
	all[0].level = GuardrailLevelNormal
	if snap.guardrails[0].level != GuardrailLevelPauseSubagentWarn {
		t.Fatal("Snapshot.Guardrails returned aliased guardrail values")
	}

	if got, ok := snap.ProviderGuardrail("example"); !ok || got.ID() != "example-weekly" {
		t.Errorf("ProviderGuardrail(example) = %+v %v", got, ok)
	}
	if _, ok := snap.ProviderGuardrail("missing"); ok {
		t.Error("ProviderGuardrail matched an unknown provider")
	}
	own := snap.pools[0]
	if own.Provider() != "example" {
		t.Errorf("pool provider = %q", own.Provider())
	}
	if pg, ok := own.Guardrail(); !ok || pg.ID() != "" || pg.Mode() != GuardrailModeHardPool || pg.Provider() != "example" {
		t.Errorf("pool guardrail = %+v %v", pg, ok)
	}
	if pg, ok := snap.PoolGuardrail(own); !ok || pg.Mode() != GuardrailModeHardPool {
		t.Errorf("PoolGuardrail must prefer the pool's own guardrail, got %+v %v", pg, ok)
	}
	if pg, ok := snap.PoolGuardrail(snap.pools[1]); !ok || pg.ID() != "example-weekly" {
		t.Errorf("PoolGuardrail fallback = %+v %v", pg, ok)
	}
	if _, ok := snap.PoolGuardrail(snap.pools[2]); ok {
		t.Error("PoolGuardrail fell back across providers")
	}

	// Account-level parsing keeps only routing state, never the account id.
	withAccount := parseGuardrailDoc(t, `{"schema":"quota/1","pools":[{"id":"example-pool","provider":"example",
	  "pool_kind":"metered","account_buckets":[{"id":"example-account","account_id":"account-placeholder",
	  "guardrail":{"schedulable":false,"excluded":true,"level":"excluded","observed_percent":90,
	  "warning":true,"reason":"upstream_excluded"}}]}]}`)
	b := withAccount.pools[0].accountBuckets[0]
	ag, ok := b.Guardrail()
	if !ok || ag.Schedulable() || !ag.Excluded() || ag.Level() != GuardrailLevelUnknown ||
		ag.ObservedPercent() == nil || *ag.ObservedPercent() != 90 || !ag.Warning() || ag.Reason() != "upstream_excluded" {
		t.Fatalf("account guardrail = %+v %v", ag, ok)
	}
	accountObserved := ag.ObservedPercent()
	*accountObserved = 0
	if *b.guardrail.observed != 90 {
		t.Fatal("account percent getter aliased the stored value")
	}
}

func TestParseGuardrailValidationIsPerElement(t *testing.T) {
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","guardrails":[
	  42,
	  {"id":"bad-mode","provider":"example","mode":"other","level":"normal"},
	  {"id":"bad-observed","provider":"example","mode":"soft_tiered","level":"normal","observed_percent":101},
	  {"id":"bad-max","provider":"example","mode":"soft_tiered","level":"normal","max_observed_percent":-0.1},
	  {"id":"bad-threshold","provider":"example","mode":"soft_tiered","level":"normal","threshold_percent":1e309},
	  {"id":"bad-count","provider":"example","mode":"soft_tiered","level":"normal","active_accounts":-1},
	  {"id":"bad-window","provider":"example","mode":"soft_tiered","level":"normal","window_minutes":1.5},
	  {"id":"bad-provider","provider":"Example Inc","mode":"soft_tiered","level":"normal"},
	  {"id":"example-good","provider":"example","mode":"soft_tiered","level":"made_up_level",
	   "paused_workloads":["background_routine"],"observed_percent":0}
	],"pools":[
	  {"id":"example-pool","provider":"example","pool_kind":"metered","guardrail":{"mode":"invalid"},
	   "account_buckets":[
	     {"id":"example-bad-account","guardrail":{"observed_percent":120}},
	     {"id":"example-null-account","guardrail":null},
		     {"id":"example-good-account","guardrail":{"level":"normal","schedulable":true}}
	   ]},
	  {"id":"example-other","provider":"other","pool_kind":"unlimited","guardrail":{
	    "mode":"hard_pool","level":"blocked","paused_workloads":[],"warning":true}},
	  {"id":"example-null-pool","provider":"example","pool_kind":"metered","guardrail":null}
	]}`)
	if len(snap.guardrails) != 1 || snap.guardrails[0].ID() != "example-good" {
		t.Fatalf("top-level guardrails = %+v, want only example-good", snap.guardrails)
	}
	if got := snap.guardrails[0].Level(); got != GuardrailLevelUnknown {
		t.Errorf("unknown level = %q, want unknown", got)
	}
	if len(snap.pools) != 3 {
		t.Fatalf("pools = %d, want all three", len(snap.pools))
	}
	p := snap.pools[0]
	if _, ok := p.Guardrail(); ok {
		t.Error("a malformed pool guardrail was attached")
	}
	if len(p.accountBuckets) != 3 {
		t.Fatalf("account buckets = %d, want all three after malformed and null account guardrails", len(p.accountBuckets))
	}
	if _, ok := p.accountBuckets[0].Guardrail(); ok {
		t.Error("a malformed account guardrail was attached")
	}
	if _, ok := p.accountBuckets[1].Guardrail(); ok {
		t.Error("a null account guardrail was attached as a zero value")
	}
	if ag, ok := p.accountBuckets[2].Guardrail(); !ok || !ag.Schedulable() {
		t.Errorf("valid account guardrail = %+v %v", ag, ok)
	}
	if _, ok := snap.pools[1].Guardrail(); !ok {
		t.Error("the other pool's valid guardrail was dropped")
	}
	if _, ok := snap.pools[2].Guardrail(); ok {
		t.Error("a null pool guardrail was attached as a zero value")
	}
	// The malformed pool-level object did not prevent the top-level fallback.
	if pg, ok := snap.PoolGuardrail(p); !ok || pg.ID() != "example-good" {
		t.Errorf("pool fallback after malformed nested guardrail = %+v %v", pg, ok)
	}
}

func TestMatchingProviderGuardrailNormalizesInput(t *testing.T) {
	gs := []Guardrail{
		{}, // the zero value must not match an empty provider
		{id: "example-weekly", provider: "example", mode: GuardrailModeSoftTiered, level: GuardrailLevelNormal},
	}
	for _, provider := range []string{"", " ", "\t\n"} {
		if g, ok := matchingProviderGuardrail(gs, provider); ok {
			t.Errorf("provider %q matched %+v, want no guardrail", provider, g)
		}
	}
	for _, provider := range []string{"example", " Example ", "EXAMPLE", "\tExample\n"} {
		g, ok := matchingProviderGuardrail(gs, provider)
		if !ok || g.ID() != "example-weekly" {
			t.Errorf("provider %q = %+v %v, want example-weekly", provider, g, ok)
		}
	}
	snap := Snapshot{guardrails: gs}
	if _, ok := snap.ProviderGuardrail("   "); ok {
		t.Error("Snapshot.ProviderGuardrail matched a blank provider")
	}
	if g, ok := snap.ProviderGuardrail(" EXAMPLE "); !ok || g.ID() != "example-weekly" {
		t.Errorf("Snapshot.ProviderGuardrail normalized lookup = %+v %v", g, ok)
	}
}

func TestParseGuardrailsLimitAndDeduplication(t *testing.T) {
	items := []string{minimalGuardrail("g0"), minimalGuardrail("g0")}
	for i := 1; i < GuardrailsMost+3; i++ {
		items = append(items, minimalGuardrail(fmt.Sprintf("g%d", i)))
	}
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","pools":[],"guardrails":[`+strings.Join(items, ",")+`]}`)
	if len(snap.guardrails) != GuardrailsMost {
		t.Fatalf("got %d guardrails, want %d", len(snap.guardrails), GuardrailsMost)
	}
	seen := map[string]bool{}
	for _, g := range snap.guardrails {
		if seen[g.ID()] {
			t.Fatalf("duplicate id %q", g.ID())
		}
		seen[g.ID()] = true
	}
	if !seen["g0"] || !seen[fmt.Sprintf("g%d", GuardrailsMost-1)] {
		t.Errorf("kept ids do not cover the first %d unique entries", GuardrailsMost)
	}
}

func TestScoreBucketAccountGuardrailFilter(t *testing.T) {
	for _, c := range []struct {
		name      string
		outer     bool
		guardrail *AccountGuardrail
		stale     bool
		blocked   bool
		reason    string
	}{
		{name: "no guardrail", outer: true},
		{name: "schedulable", outer: true, guardrail: ptr(schedulableAccountGuardrail())},
		{name: "guardrail says unschedulable", outer: true,
			guardrail: &AccountGuardrail{schedulable: false}, blocked: true, reason: ReasonUnschedulable},
		{name: "guardrail excludes the account", outer: true,
			guardrail: &AccountGuardrail{schedulable: true, excluded: true}, blocked: true, reason: ReasonUnschedulable},
		{name: "outer field still works", outer: false, blocked: true, reason: ReasonUnschedulable},
		{name: "stale returns before account filtering", outer: true,
			guardrail: &AccountGuardrail{schedulable: false, excluded: true}, stale: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := bucket("example-account", win(week, 20, 0.5))
			b.schedulable = c.outer
			if c.guardrail != nil {
				b.guardrail, b.hasGuardrail = *c.guardrail, true
			}
			q := query("").Aged(c.stale)
			got := ScoreBucket(b, q)
			if (got.state == StateBlocked) != c.blocked {
				t.Fatalf("state = %q, blocked=%v, want blocked=%v", got.state, got.state == StateBlocked, c.blocked)
			}
			if c.reason != "" && !slices.Contains(got.Reasons(), c.reason) {
				t.Errorf("reasons = %v, want %q", got.Reasons(), c.reason)
			}
			if c.stale && !slices.Equal(got.Reasons(), []string{ReasonStale}) {
				t.Errorf("stale reasons = %v, want only stale", got.Reasons())
			}
		})
	}
}

func TestScorePoolGuardrailDecisionAndReasons(t *testing.T) {
	low := func(id string) AccountBucket { return bucket(id, win(week, 20, 0.5)) }
	for _, c := range []struct {
		name        string
		mode        string
		level       string
		paused      []string
		warning     bool
		workload    string
		stale       bool
		wantBlocked bool
		wantPaused  bool
		wantWarning bool
	}{
		{name: "soft pause blocks background", mode: GuardrailModeSoftTiered, level: GuardrailLevelPauseBackground,
			paused: []string{WorkloadBackgroundRoutine}, workload: WorkloadBackgroundRoutine,
			wantBlocked: true, wantPaused: true},
		{name: "soft pause does not block interactive", mode: GuardrailModeSoftTiered,
			level: GuardrailLevelInteractiveOnly, paused: []string{WorkloadBackgroundRoutine, WorkloadInteractiveMain},
			warning: true, workload: WorkloadInteractiveMain, wantWarning: true},
		{name: "warning only keeps scoring", mode: GuardrailModeSoftTiered, level: GuardrailLevelPauseSubagentWarn,
			warning: true, workload: WorkloadSubagentBatch, wantWarning: true},
		{name: "hard blocked level stops interactive", mode: GuardrailModeHardPool, level: GuardrailLevelBlocked,
			workload: WorkloadInteractiveMain, wantBlocked: true, wantPaused: true},
		{name: "stale ignores the guardrail", mode: GuardrailModeHardPool, level: GuardrailLevelBlocked,
			warning: true, workload: WorkloadInteractiveMain, stale: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			pool := guardrailPool("example-pool", low("example-account"))
			pool.guardrail = guardrailForTest(c.mode, c.level, c.paused...)
			pool.guardrail.warning = c.warning
			pool.hasGuardrail = true
			q := query("").ForWorkload(c.workload).Aged(c.stale)
			got := ScorePool(pool, q)
			if (got.State() == StateBlocked) != c.wantBlocked {
				t.Errorf("state = %q, want blocked=%v", got.State(), c.wantBlocked)
			}
			if got.protectOnly {
				t.Error("guardrail block left protectOnly true")
			}
			reasons := got.Reasons()
			if slices.Contains(reasons, ReasonGuardrailPaused) != c.wantPaused {
				t.Errorf("reasons = %v, paused reason wanted=%v", reasons, c.wantPaused)
			}
			if slices.Contains(reasons, ReasonGuardrailWarning) != c.wantWarning {
				t.Errorf("reasons = %v, warning reason wanted=%v", reasons, c.wantWarning)
			}
			decision, ok := got.Guardrail()
			if c.stale {
				if ok {
					t.Error("stale score exposed a guardrail decision")
				}
				if !got.Unknown() || !slices.Equal(reasons, []string{ReasonStale}) {
					t.Errorf("stale score = unknown %v reasons %v", got.Unknown(), reasons)
				}
				return
			}
			if !ok || decision.Blocked() != c.wantBlocked || decision.Warning() != c.warning {
				t.Errorf("guardrail decision = %+v %v", decision, ok)
			}
		})
	}
}

func TestScorePoolGuardrailScope(t *testing.T) {
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","pools":[
		{"id":"dedicated","provider":"example","pool_kind":"unlimited","guardrail":{"mode":"hard_pool","level":"blocked"}},
		{"id":"shared","provider":"example","pool_kind":"unlimited"},
		{"id":"override","provider":"example","pool_kind":"unlimited","guardrail":{"id":"hard","mode":"soft_tiered","level":"normal"}}
	],"model_guardrails":[
		{"id":"foreign","provider":"other","mode":"hard_pool","level":"blocked","models":["*"]},
		{"id":"hard","provider":"example","mode":"hard_pool","level":"blocked","models":["large-*"]},
		{"id":"soft","provider":"example","mode":"soft_tiered","level":"pause_background","models":["small-?","large-*"],
		 "paused_workloads":["background_routine"]}
	],"guardrails":[
		{"id":"wide","provider":"example","mode":"soft_tiered","level":"normal","warning":true}
	]}`)
	// A reader that only consumes the original fields still sees the provider rule.
	shared := snap.Pools()[1]
	if g, ok := snap.PoolGuardrail(shared); !ok || g.ID() != "wide" {
		t.Fatalf("model-free lookup = %+v, want provider rule", g)
	}
	if got := ScorePool(shared, query("large-one").WithGuardrails(snap.Guardrails())); got.State() != StateOK {
		t.Fatal("model guardrail leaked into the legacy provider list")
	}
	for _, tc := range []struct {
		pool                int
		model, scope, state string
		soft, warning       bool
	}{
		{0, "other", "pool", StateBlocked, false, false},
		{2, "large-one", "pool", StateOK, false, false},
		{1, "LARGE-one", "model:hard", StateBlocked, false, false},
		{1, "small-a", "model:soft", StateBlocked, true, false},
		{1, "small-ab", "doc:wide", StateOK, false, true},
		{1, "other", "doc:wide", StateOK, false, true},
		{1, "", "doc:wide", StateOK, false, true},
	} {
		pool := snap.Pools()[tc.pool]
		g, ok := snap.PoolGuardrailForModel(pool, tc.model)
		if !ok || g.ScopeKey() != tc.scope {
			t.Errorf("pool %s model %q: guardrail %q, want %q", pool.ID(), tc.model, g.ScopeKey(), tc.scope)
		}
		q := query(tc.model).ForWorkload(WorkloadBackgroundRoutine).
			WithGuardrails(snap.Guardrails()).WithModelGuardrails(snap.ModelGuardrails())
		got := ScorePool(pool, q)
		d, ok := got.Guardrail()
		if !ok || got.State() != tc.state || d.Soft() != tc.soft || d.Warning() != tc.warning {
			t.Errorf("pool %s model %q: state %s, decision %+v", pool.ID(), tc.model, got.State(), d)
		}
	}
}

func TestProviderHardLimitKeepsLegacyScope(t *testing.T) {
	for _, extra := range []string{``, `,"models":["other-*"]`, `,"models":false`} {
		snap := parseGuardrailDoc(t, `{"schema":"quota/1","pools":[
			{"id":"shared","provider":"example","pool_kind":"unlimited"}
		],"guardrails":[
			{"id":"first","provider":"example","mode":"hard_pool","level":"blocked"`+extra+`},
			{"id":"later","provider":"example","mode":"soft_tiered","level":"normal"}
		]}`)
		pool := snap.Pools()[0]
		if g, ok := snap.ProviderGuardrail("example"); !ok || g.ID() != "first" || len(g.Models()) != 0 {
			t.Fatalf("provider rule changed with %q: %+v", extra, g)
		}
		if g, ok := snap.PoolGuardrail(pool); !ok || g.ID() != "first" {
			t.Fatalf("pool fallback changed with %q: %+v", extra, g)
		}
		for _, model := range []string{"sample", ""} {
			if got := ScorePool(pool, query(model).WithGuardrails(snap.Guardrails())); got.State() != StateBlocked {
				t.Errorf("model %q escaped the provider hard limit with %q", model, extra)
			}
		}
	}
}

func TestGuardrailUsesQueryMatcherOnlyForNamedModels(t *testing.T) {
	g := guardrailForTest(GuardrailModeHardPool, GuardrailLevelBlocked)
	g.models = []string{"family-*"}
	for _, model := range []string{"alias", "", "  "} {
		q := query(model).WithModelGuardrails([]Guardrail{g}).MatchedBy(func([]string, string) bool { return true })
		if _, ok := ScorePool(guardrailPool("shared"), q).Guardrail(); ok != (model == "alias") {
			t.Errorf("model %q: guardrail present = %v", model, ok)
		}
	}
}

func TestScorePoolGuardrailFallbackAndCompatibility(t *testing.T) {
	pool := guardrailPool("example-pool", bucket("example-account", win(week, 20, 0.5)))
	doc := []Guardrail{
		guardrailForTest(GuardrailModeSoftTiered, GuardrailLevelPauseBackground, WorkloadBackgroundRoutine),
	}
	q := query("").ForWorkload(WorkloadBackgroundRoutine).WithGuardrails(doc)
	doc[0].paused[0] = WorkloadInteractiveMain // must not alias the query's copy
	got := ScorePool(pool, q)
	if got.State() != StateBlocked || !slices.Contains(got.Reasons(), ReasonGuardrailPaused) {
		t.Fatalf("top-level fallback did not pause: state=%q reasons=%v", got.State(), got.Reasons())
	}
	if _, ok := got.Guardrail(); !ok {
		t.Fatal("fallback decision was not recorded")
	}
	// A pool's own guardrail wins over the document list.
	pool.guardrail = guardrailForTest(GuardrailModeHardPool, GuardrailLevelNormal)
	pool.hasGuardrail = true
	if got := ScorePool(pool, q); got.State() == StateBlocked {
		t.Fatal("pool guardrail did not take precedence over the pausing top-level entry")
	}
	// Another provider never applies.
	other := guardrailPool("example-other")
	other.provider = "other"
	if got := ScorePool(other, q); got.State() == StateBlocked {
		t.Fatal("a guardrail from another provider was applied")
	}

	old := parseGuardrailDoc(t, `{"schema":"quota/1","pools":[{"id":"example-pool","provider":"example",
	  "pool_kind":"metered","account_buckets":[{"id":"example-account","schedulable":true,
	  "windows":[{"window_minutes":10080,"used_percent":20,"resets_at":"2026-03-05T12:00:00Z"}]}]}]}`)
	if len(old.Guardrails()) != 0 {
		t.Fatal("an old document unexpectedly produced guardrails")
	}
	op := old.pools[0]
	if _, ok := op.Guardrail(); ok {
		t.Fatal("an old pool reports a guardrail")
	}
	if _, ok := op.accountBuckets[0].Guardrail(); ok {
		t.Fatal("an old account bucket reports a guardrail")
	}
	if _, ok := old.PoolGuardrail(op); ok {
		t.Fatal("an old snapshot matched a nonexistent fallback")
	}
}

func TestGuardrailBlockCoexistsWithUnhealthyAndProtectLine(t *testing.T) {
	t.Run("unhealthy", func(t *testing.T) {
		pool := guardrailPool("example-pool", bucket("example-account", win(week, 20, 0.5)))
		pool.healthy = false
		pool.guardrail = guardrailForTest(GuardrailModeHardPool, GuardrailLevelBlocked)
		pool.hasGuardrail = true
		got := ScorePool(pool, query("").ForWorkload(WorkloadInteractiveMain))
		if got.State() != StateBlocked || got.protectOnly {
			t.Fatalf("state=%q protectOnly=%v", got.State(), got.protectOnly)
		}
		reasons := got.Reasons()
		if !slices.Contains(reasons, ReasonUnhealthy) || !slices.Contains(reasons, ReasonGuardrailPaused) {
			t.Errorf("reasons = %v, want unhealthy and guardrail_paused together", reasons)
		}
	})

	t.Run("protection line and judgment fallback", func(t *testing.T) {
		b := bucket("example-account", win(week, 95, 0.5))
		pool := guardrailPool("example-pool", b)
		pool.guardrail = guardrailForTest(GuardrailModeSoftTiered, GuardrailLevelPauseBackground, WorkloadBackgroundRoutine)
		pool.hasGuardrail = true
		q := query("").ForWorkload(WorkloadBackgroundRoutine)
		got := ScorePool(pool, q)
		if got.State() != StateBlocked || got.protectOnly {
			t.Fatalf("state=%q protectOnly=%v, want a guardrail block that is not protect-only", got.State(), got.protectOnly)
		}
		reasons := got.Reasons()
		if !slices.Contains(reasons, ReasonProtectLine) || !slices.Contains(reasons, ReasonGuardrailPaused) {
			t.Errorf("reasons = %v, want protect_line and guardrail_paused", reasons)
		}
		cand := NewCandidate(0, true, 1, got)
		ranking := Rank([]Candidate{cand}, ClassJudgment, DefaultParams())
		if ranking.Index() != -1 || ranking.Reason() != RankWait {
			t.Fatalf("judgment ranking = index %d reason %q, want wait with no protection-line fallback", ranking.Index(), ranking.Reason())
		}
	})

	t.Run("hard pool protection line cannot fall back in judgment", func(t *testing.T) {
		b := bucket("example-account", win(week, 95, 0.5))
		pool := guardrailPool("example-pool", b)
		pool.guardrail = guardrailForTest(GuardrailModeHardPool, GuardrailLevelBlocked)
		pool.hasGuardrail = true
		got := ScorePool(pool, query("").ForWorkload(WorkloadInteractiveMain))
		if got.State() != StateBlocked || got.protectOnly {
			t.Fatalf("state=%q protectOnly=%v, want a hard guardrail block that is not protect-only", got.State(), got.protectOnly)
		}
		if decision, ok := got.Guardrail(); !ok || !decision.Blocked() || decision.Soft() {
			t.Fatalf("hard decision = %+v %v, want blocked and not soft", decision, ok)
		}
		if !slices.Contains(got.Reasons(), ReasonProtectLine) || !slices.Contains(got.Reasons(), ReasonGuardrailPaused) {
			t.Errorf("reasons = %v, want protect_line and guardrail_paused", got.Reasons())
		}
		cand := NewCandidate(0, true, 1, got)
		ranking := Rank([]Candidate{cand}, ClassJudgment, DefaultParams())
		if ranking.Index() != -1 || ranking.Reason() != RankWait {
			t.Fatalf("judgment ranking = index %d reason %q, want wait with no hard-guardrail fallback", ranking.Index(), ranking.Reason())
		}
	})

	t.Run("unlimited and no-bucket pools", func(t *testing.T) {
		unlimited := Pool{id: "example-unlimited", provider: "example", poolKind: KindUnlimited, healthy: true,
			guardrail: guardrailForTest(GuardrailModeHardPool, GuardrailLevelBlocked), hasGuardrail: true}
		got := ScorePool(unlimited, query("").ForWorkload(WorkloadInteractiveMain))
		if got.State() != StateBlocked || got.autoEligible || got.protectOnly {
			t.Errorf("unlimited blocked score = %+v", got)
		}
		empty := guardrailPool("example-empty")
		empty.guardrail = guardrailForTest(GuardrailModeHardPool, GuardrailLevelBlocked)
		empty.hasGuardrail = true
		if got := ScorePool(empty, query("")); got.State() != StateBlocked || got.protectOnly {
			t.Errorf("empty blocked pool state=%q protectOnly=%v", got.State(), got.protectOnly)
		}
	})
}

func TestMultiAccountGuardrailMinAndExcludedFiltering(t *testing.T) {
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","guardrails":[
	  {"id":"example-weekly","provider":"example","mode":"soft_tiered","level":"normal",
	   "paused_workloads":[],"observed_percent":13,"max_observed_percent":78,
	   "active_accounts":2,"schedulable_accounts":1}
	],"pools":[{"id":"example-pool","provider":"example","pool_kind":"metered","route_policy":"best_bucket",
	  "account_buckets":[
	    {"id":"excluded-best","schedulable":true,"windows":[{"window_minutes":10080,"used_percent":2,"resets_at":"2026-03-05T12:00:00Z"}],
	     "guardrail":{"schedulable":true,"excluded":true,"level":"normal"}},
	    {"id":"unschedulable-best","schedulable":true,"windows":[{"window_minutes":10080,"used_percent":3,"resets_at":"2026-03-05T12:00:00Z"}],
	     "guardrail":{"schedulable":false,"level":"pause_background"}},
	    {"id":"active","schedulable":true,"windows":[{"window_minutes":10080,"used_percent":20,"resets_at":"2026-03-05T12:00:00Z"}],
	     "guardrail":{"schedulable":true,"level":"pause_background"}}
	  ]}]}`)
	g := snap.guardrails[0]
	if g.ObservedPercent() == nil || *g.ObservedPercent() != 13 || g.MaxObservedPercent() == nil || *g.MaxObservedPercent() != 78 {
		t.Fatalf("multi-account min/max observations = %v/%v, want 13/78", g.ObservedPercent(), g.MaxObservedPercent())
	}
	p := snap.pools[0]
	q := query("").ForWorkload(WorkloadBackgroundRoutine).WithGuardrails(snap.Guardrails())
	got := ScorePool(p, q)
	if got.State() == StateBlocked || got.bucket != "active" {
		t.Fatalf("pool chose %q state %q reasons %v; excluded/unschedulable buckets must not rebound into the choice",
			got.bucket, got.State(), got.Reasons())
	}
	// The active account's own pause_background level does not tighten the pool: the pool-level normal reading,
	// whose observed percent is the minimum across schedulable accounts, is the single decision input.
	if slices.Contains(got.Reasons(), ReasonGuardrailPaused) {
		t.Errorf("account level changed the pool decision: %v", got.Reasons())
	}

	for i := range p.accountBuckets {
		p.accountBuckets[i].guardrail.schedulable = false
		p.accountBuckets[i].hasGuardrail = true
	}
	allBlocked := ScorePool(p, q)
	if allBlocked.State() != StateBlocked || allBlocked.protectOnly {
		t.Errorf("all accounts filtered: state=%q protectOnly=%v, want a hard unschedulable block", allBlocked.State(), allBlocked.protectOnly)
	}
	if !slices.Contains(allBlocked.Reasons(), ReasonUnschedulable) {
		t.Errorf("all-blocked reasons = %v, want unschedulable", allBlocked.Reasons())
	}
}

func TestGuardrailConcurrentReads(t *testing.T) {
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","guardrails":[
	  {"id":"example-weekly","provider":"example","mode":"soft_tiered","level":"pause_background",
	   "paused_workloads":["background_routine"],"observed_percent":10}],
	  "pools":[{"id":"example-pool","provider":"example","pool_kind":"metered","account_buckets":[
	    {"id":"example-account","guardrail":{"schedulable":true,"level":"normal","observed_percent":10}}]}]}`)
	pool := snap.pools[0]
	q := query("").ForWorkload(WorkloadBackgroundRoutine).WithGuardrails(snap.Guardrails())
	const goroutines = 12
	const iterations = 50
	var wg sync.WaitGroup
	errs := make(chan error, goroutines)
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < iterations; j++ {
				gs := snap.Guardrails()
				if len(gs) != 1 {
					errs <- fmt.Errorf("got %d guardrails", len(gs))
					return
				}
				g := gs[0]
				if paused := g.PausedWorkloads(); len(paused) > 0 {
					paused[0] = "mutated"
				}
				if v := g.ObservedPercent(); v != nil {
					*v = 100
				}
				_, _ = snap.ProviderGuardrail("example")
				_, _ = snap.PoolGuardrail(pool)
				_, _ = pool.Guardrail()
				ag, _ := pool.accountBuckets[0].Guardrail()
				if v := ag.ObservedPercent(); v != nil {
					*v = 0
				}
				_ = EvaluateGuardrail(g, WorkloadBackgroundRoutine, false)
				score := ScorePool(pool, q)
				_ = score.Reasons()
				_, _ = score.Guardrail()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
