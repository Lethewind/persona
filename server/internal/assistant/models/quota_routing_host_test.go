package models

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// quotaDevs is the test device layer with the quota documents its usage sources sent.
type quotaDevs struct {
	*fleetDevsT5
	docs []devices.UsageQuotaDocument
	// later, when set, is what every read after the first returns: a source's document changing between the two
	// reads of one pick. reads counts them.
	later []devices.UsageQuotaDocument
	reads int
}

func (d *quotaDevs) UsageQuotaDocuments() []devices.UsageQuotaDocument {
	d.reads++
	if d.later != nil && d.reads > 1 {
		return d.later
	}
	return d.docs
}

// setQuotaRoutingMode puts quota routing in mode for the test, whatever the store says. edits are further settings
// documents laid over it.
func setQuotaRoutingMode(s *Component, mode string, edits ...string) {
	cfg := quotaroute.DefaultConfig()
	for _, edit := range append([]string{`{"mode":"` + mode + `"}`}, edits...) {
		var err error
		if cfg, err = cfg.Edit([]byte(edit)); err != nil {
			panic(err)
		}
	}
	s.quotaRouting.mu.Lock()
	s.quotaRouting.set(cfg)
	s.quotaRouting.at = time.Now().Add(time.Hour)
	s.quotaRouting.mu.Unlock()
}

// quotaDoc is a quota/1 document read now from source, which reads launcher's gateway.
func quotaDoc(source, launcher, pools string) devices.UsageQuotaDocument {
	return devices.NewUsageQuotaDocument(source, launcher, json.RawMessage(`{"schema":"quota/1","pools":[`+pools+`]}`), time.Now(), false)
}

func rfc(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }

// quotaRoutingService is policyService (machine server with claude and codex, one Claude account a little ahead of
// its weekly pace, the economy profile with an ordered and a pace tier of claude then codex) with a third launcher,
// flat, a judgment tier and the quota documents given.
func quotaRoutingService(t *testing.T, docs ...devices.UsageQuotaDocument) (*Component, *quotaDevs, *serviceHost) {
	t.Helper()
	s, base, f := policyService(t)
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "flat"})
	d := &quotaDevs{fleetDevsT5: base, docs: docs}
	f.setDevsT5(d)
	s.RecordHealth(context.Background(), "server", "flat", HealthResult{Ok: true, Agent: "flat", Source: HealthSourceCheck})
	s.ZshrcLaunchers(context.Background(), true) // the views read the last launcher list seen
	review := policyTier("")
	review.QuotaClass = assistantwire.QuotaClassJudgment
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{
		"ordered": policyTier(CandidatePolicyOrdered), "pace": policyTier(""), "review": review,
	}, nil)
	return s, d, f
}

// A codex pool whose only account is well ahead of its weekly pace: hot.
func hotCodexPool() string {
	return `{"id":"codex-main","provider":"codex","pool_kind":"metered","route_policy":"best_bucket","launchers":["codex"],
		"account_buckets":[{"id":"seat-1","account_id":"private-account","windows":[{"window_minutes":10080,"used_percent":80,"resets_at":"` + rfc(84*time.Hour) + `"}]}]}`
}

// pickLines is what a pick decided and each candidate's line, without the clock readings two picks never share.
func pickLines(p TierPick) string {
	var b strings.Builder
	args, _ := json.Marshal(p.Dispatch().Args)
	fmt.Fprintf(&b, "%d of %d %s blocked=%v note=%q args=%s;", p.Candidate, p.Of, p.Reason, p.QuotaBlocked, p.QuotaNote, args)
	for _, l := range p.Scores {
		score := "none"
		if l.Score != nil {
			score = fmt.Sprintf("%.9f", *l.Score)
		}
		fmt.Fprintf(&b, " %d %s/%s score=%s skip=%q known=%v h=%.6f;", l.Index, l.Launcher, l.Model, score, l.Skip, l.Headroom.Known, l.Headroom.H)
	}
	return b.String()
}

func mustPick(t *testing.T, s *Component, tier string, facts TierFacts) TierPick {
	t.Helper()
	facts.Machine = "server"
	pick, err := s.PickTierCandidate(context.Background(), tier, facts)
	if err != nil {
		t.Fatal(err)
	}
	return pick
}

// off is the earlier chooser alone; shadow is the same decision with quota routing's answer recorded next to it; on
// lets quota routing decide. The earlier chooser passes over the Claude account for running ahead of its pace and
// takes codex, whose quota it cannot see; quota routing reads the codex pool as hot and stays on Claude.
func TestQuotaRoutingModesOffShadowOn(t *testing.T) {
	s, _, _ := quotaRoutingService(t, quotaDoc("s1", "codex", hotCodexPool()))

	setQuotaRoutingMode(s, quotaroute.ModeOff)
	off := mustPick(t, s, "pace", TierFacts{})
	if off.Candidate != 1 || off.Reason != DispatchQuota || off.routing != nil {
		t.Fatalf("off: candidate %d (%s) routing %+v, want the earlier chooser's codex and no routing", off.Candidate, off.Reason, off.routing)
	}
	if detail := string(ModelRoutingOf(off, "server").Detail); strings.Contains(detail, `"routing"`) {
		t.Fatalf("off: the dispatch detail carries routing: %s", detail)
	}

	setQuotaRoutingMode(s, quotaroute.ModeShadow)
	shadow := mustPick(t, s, "pace", TierFacts{})
	if pickLines(shadow) != pickLines(off) || !reflect.DeepEqual(shadow.Tier, off.Tier) {
		t.Fatalf("shadow changed the decision:\n%s\n%s", pickLines(shadow), pickLines(off))
	}
	r := shadow.routing
	if r == nil || r.Mode != quotaroute.ModeShadow || r.Decided || r.Index != 0 || r.EarlierIndex != 1 || r.Class != quotaroute.ClassExecution || len(r.Candidates) != 2 {
		t.Fatalf("shadow routing: %+v", r)
	}
	claude, codex := r.Candidates[0], r.Candidates[1]
	if claude.Source != quotaSourceWindows || claude.State != "ok" || claude.Total == nil || len(claude.Buckets) != 1 || claude.Buckets[0].Bucket != "account-1" ||
		claude.Buckets[0].RemainingPct == nil || *claude.Buckets[0].RemainingPct != 45 || claude.Buckets[0].RemainingDays == nil || claude.Buckets[0].DailyTargetPct == nil {
		t.Fatalf("claude routing: %+v", claude)
	}
	if codex.Source != quotaSourceDocument || codex.Pool != "codex-main" || codex.State != "hot" || len(codex.Buckets) != 1 || codex.Buckets[0].Bucket != "seat-1" ||
		!reflect.DeepEqual(codex.Reasons, []string{quotaroute.ReasonOverburn, quotaroute.ReasonHot}) {
		t.Fatalf("codex routing: %+v", codex)
	}
	var detail ModelRoutingDetail
	raw := ModelRoutingOf(shadow, "server").Detail
	if err := json.Unmarshal(raw, &detail); err != nil || detail.Routing == nil || detail.Routing.Index != 0 {
		t.Fatalf("shadow dispatch detail: %s %v", raw, err)
	}
	// Buckets are named by the ids their source gave them: no account id, of the document or of the hub, leaves.
	for _, private := range []string{"private-account", "claude-policy"} {
		if bytes.Contains(raw, []byte(private)) {
			t.Fatalf("the dispatch detail names an account (%s): %s", private, raw)
		}
	}

	setQuotaRoutingMode(s, quotaroute.ModeOn)
	on := mustPick(t, s, "pace", TierFacts{})
	if on.Candidate != 0 || on.Reason != DispatchFirst || on.routing == nil || !on.routing.Decided || on.routing.EarlierIndex != 1 {
		t.Fatalf("on: candidate %d (%s) routing %+v, want quota routing's Claude", on.Candidate, on.Reason, on.routing)
	}
	if on.Scores[0].Score == nil || *on.Scores[0].Score != *on.routing.Candidates[0].Total || on.Scores[1].Score == nil || on.Scores[1].Skip != "" {
		t.Fatalf("on: the lines carry the totals: %+v", on.Scores)
	}
	if on.Tier.Launcher != "claude" || on.Of != 2 {
		t.Fatalf("on: runs %+v of %d", on.Tier, on.Of)
	}
}

// With quota routing on, an ordered tier still goes through the earlier chooser, its declared order and family rules
// untouched; a tier that is not ordered is decided by quota routing, which has no family order: level candidates keep
// the order the owner listed them in.
func TestQuotaRoutingOrderedTierKeepsEarlierChooser(t *testing.T) {
	// A Claude pool that is hot: quota routing would leave Claude, the ordered tier's first candidate.
	hotClaude := `{"id":"claude-main","provider":"claude","pool_kind":"metered","launchers":["claude"],
		"account_buckets":[{"id":"seat-1","windows":[{"window_minutes":10080,"used_percent":80,"resets_at":"` + rfc(84*time.Hour) + `"}]}]}`
	s, _, _ := quotaRoutingService(t, quotaDoc("s1", "claude", hotClaude))
	setQuotaRoutingMode(s, quotaroute.ModeOff)
	off := mustPick(t, s, "ordered", TierFacts{})
	setQuotaRoutingMode(s, quotaroute.ModeOn)
	on := mustPick(t, s, "ordered", TierFacts{})
	if pickLines(on) != pickLines(off) || on.Candidate != 0 {
		t.Fatalf("ordered tier under on:\n%s\noff:\n%s", pickLines(on), pickLines(off))
	}
	if r := on.routing; r == nil || r.Decided || r.Index != 1 {
		t.Fatalf("ordered tier under on records what quota routing would choose without deciding: %+v", r)
	}
	if pace := mustPick(t, s, "pace", TierFacts{}); pace.Candidate != 1 || !pace.routing.Decided {
		t.Fatalf("pace tier under on: %d, want quota routing's codex", pace.Candidate)
	}

	// No quota data at all, codex listed first. The earlier chooser's family order takes Claude over codex; quota
	// routing has no such order and keeps the first listed. The ordered tier keeps its declared order either way.
	s, d, _ := quotaRoutingService(t)
	d.mu.Lock()
	d.accounts = nil
	d.mu.Unlock()
	codexFirst := ModelTier{Launcher: "codex", Model: "m1", Candidates: []TierCandidate{{Launcher: "codex", Model: "m1"}, {Launcher: "claude", Model: "m0"}}}
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{"pace": codexFirst}, nil)
	setQuotaRoutingMode(s, quotaroute.ModeOff)
	if off := mustPick(t, s, "pace", TierFacts{}); off.Candidate != 1 {
		t.Fatalf("earlier chooser: %d (%s), want the non-Codex candidate first", off.Candidate, off.Reason)
	}
	setQuotaRoutingMode(s, quotaroute.ModeOn)
	if on := mustPick(t, s, "pace", TierFacts{}); on.Candidate != 0 || on.Reason != DispatchFirst {
		t.Fatalf("quota routing: %d (%s), want the first listed", on.Candidate, on.Reason)
	}
}

func flatPool(extra string) string {
	return `{"id":"flat-rate","provider":"flat","pool_kind":"unlimited","launchers":["flat","elsewhere"]` + extra + `}`
}

// An execution tier adds a healthy unlimited pool's launcher as a candidate for the pick, marked auto and never
// saved. A judgment tier, an ordered tier, a pool that is stale or unhealthy, a launcher the source is not bound to
// and the setting turned off add none.
func TestQuotaRoutingAutoIncludesUnlimitedPoolsForExecutionTiers(t *testing.T) {
	s, d, _ := quotaRoutingService(t, quotaDoc("s1", "flat", flatPool("")))
	ctx := context.Background()
	stored := func() []byte {
		s.models.Mu.Lock()
		defer s.models.Mu.Unlock()
		ps, err := s.ModelProfilesLocked(ctx)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(ps)
		return raw
	}
	before := stored()

	setQuotaRoutingMode(s, quotaroute.ModeOn)
	pick := mustPick(t, s, "pace", TierFacts{})
	if pick.Of != 3 || pick.Candidate != 2 || pick.Tier.Launcher != "flat" || pick.Args["auto"] != true {
		t.Fatalf("on: %d of %d on %q args %v, want the unlimited pool's launcher as an added third", pick.Candidate, pick.Of, pick.Tier.Launcher, pick.Args)
	}
	if r := pick.routing.Candidates; len(r) != 3 || !r[2].Auto || r[2].Pool != "flat-rate" || r[2].RoutingScore != 60 || r[0].Auto {
		t.Fatalf("on routing: %+v", r)
	}
	if d := pick.Dispatch(); d.Launcher != "flat" || d.Args["auto"] != true {
		t.Fatalf("dispatch: %+v", d)
	}
	for tier, why := range map[string]string{"review": "a judgment tier", "ordered": "an ordered tier"} {
		if got := mustPick(t, s, tier, TierFacts{}); got.Of != 2 || got.Tier.Launcher == "flat" {
			t.Errorf("%s added an unlimited pool: %d of %d on %q", why, got.Candidate, got.Of, got.Tier.Launcher)
		}
	}
	if got := mustPick(t, s, "pace", TierFacts{Launcher: "claude"}); got.Of != 2 {
		t.Errorf("a start that names its launcher added an unlimited pool: of %d", got.Of)
	}

	setQuotaRoutingMode(s, quotaroute.ModeShadow)
	shadow := mustPick(t, s, "pace", TierFacts{})
	if shadow.Of != 2 || shadow.Tier.Launcher == "flat" || shadow.Args["auto"] != nil {
		t.Fatalf("shadow: %d of %d on %q, want the tier's own two", shadow.Candidate, shadow.Of, shadow.Tier.Launcher)
	}
	if r := shadow.routing; len(r.Candidates) != 3 || !r.Candidates[2].Auto || r.Index != 2 || r.Decided {
		t.Fatalf("shadow routing reads what on would add: %+v", r)
	}

	for name, change := range map[string]func(){
		"the setting off": func() {
			setQuotaRoutingMode(s, quotaroute.ModeOn, `{"auto_include_unlimited":false}`)
		},
		"an unhealthy pool": func() { d.docs = []devices.UsageQuotaDocument{quotaDoc("s1", "flat", flatPool(`,"healthy":false`))} },
		"a stale document": func() {
			d.docs = []devices.UsageQuotaDocument{devices.NewUsageQuotaDocument("s1", "flat",
				json.RawMessage(`{"schema":"quota/1","pools":[`+flatPool("")+`]}`), time.Now().Add(-time.Hour), false)}
		},
		"a source bound to another launcher": func() { d.docs = []devices.UsageQuotaDocument{quotaDoc("s1", "codex", flatPool(""))} },
		"a metered pool": func() {
			d.docs = []devices.UsageQuotaDocument{quotaDoc("s1", "flat", strings.Replace(flatPool(""), "unlimited", "metered", 1))}
		},
	} {
		setQuotaRoutingMode(s, quotaroute.ModeOn)
		d.docs = []devices.UsageQuotaDocument{quotaDoc("s1", "flat", flatPool(""))}
		change()
		if got := mustPick(t, s, "pace", TierFacts{}); got.Of != 2 || got.Tier.Launcher == "flat" {
			t.Errorf("%s: %d of %d on %q, want no added candidate", name, got.Candidate, got.Of, got.Tier.Launcher)
		}
	}
	if after := stored(); !bytes.Equal(before, after) {
		t.Fatalf("a pick wrote to the profiles:\n%s\n%s", before, after)
	}
}

// With quota routing on and every usable candidate out of quota, an execution tier queues until the first recovers
// instead of starting over its line; a judgment tier may fall back to a candidate only a protection line holds.
func TestQuotaRoutingWaitsWhenEveryCandidateIsOutOfQuota(t *testing.T) {
	cooling := `{"id":"codex-main","provider":"codex","pool_kind":"metered","launchers":["codex"],
		"account_buckets":[{"id":"seat-1","cooldown_until":"` + rfc(time.Hour) + `"}]}`
	s, d, _ := quotaRoutingService(t, quotaDoc("s1", "codex", cooling))
	now := time.Now().UTC()
	d.mu.Lock()
	d.accounts = []proto.UsageAccount{{ID: "claude-policy", Provider: "claude", SampledAt: now, Windows: []proto.UsageWindow{
		paceAt(now, "7d", 10080, 5*24*time.Hour, 95, ""),
	}}}
	d.mu.Unlock()
	setQuotaRoutingMode(s, quotaroute.ModeOn)

	pick := mustPick(t, s, "pace", TierFacts{TaskDispatch: true})
	if !pick.QuotaBlocked || pick.Reason != DispatchQuota || pick.QuotaNote == "" || pick.Reason == DispatchOverPace {
		t.Fatalf("execution tier: blocked %v reason %s note %q, want it to wait", pick.QuotaBlocked, pick.Reason, pick.QuotaNote)
	}
	recovers, _ := time.Parse(time.RFC3339, fmt.Sprint(pick.Args["recovers_at"]))
	if d := recovers.Sub(now); d < 55*time.Minute || d > 65*time.Minute {
		t.Fatalf("recovers at %v, want the codex cooldown's end in an hour", pick.Args["recovers_at"])
	}
	for _, c := range pick.Checks {
		if c.Available {
			t.Fatalf("a candidate out of quota is still available: %+v", c)
		}
	}

	review := mustPick(t, s, "review", TierFacts{TaskDispatch: true})
	if review.QuotaBlocked || review.Candidate != 0 || review.Reason != DispatchOverPace {
		t.Fatalf("judgment tier: candidate %d (%s) blocked %v, want the fallback to the candidate at its protection line",
			review.Candidate, review.Reason, review.QuotaBlocked)
	}
}

// A candidate with enough samples on the tier and too few first-pass acceptances is held: it competes only when
// nothing else is ok, and says why.
func TestQuotaRoutingQualityHold(t *testing.T) {
	s, _, _ := quotaRoutingService(t)
	cfg := quotaroute.DefaultConfig()
	now := time.Now()
	list := policyTier("").List()
	in := TierRankInput{Tier: "pace", Machine: "server", Policy: CandidatePolicyPace, List: list, QuotaClass: quotaroute.ClassExecution,
		Checks: []TierCandidateCheck{{Available: true, agent: "flat"}, {Available: true, agent: "flat"}}}
	poor := CandidateStats{N: 9, MinutesP50: 10, FirstPass: 0.2}
	inputs := []ScoreInput{{Index: 0, Stats: poor}, {Index: 1}}
	routing, ranking := s.routeTier(context.Background(), in, inputs, CandidateStats{}, cfg, now)
	held := routing.Candidates[0]
	if held.State != "hot" || !reflect.DeepEqual(held.Reasons, []string{quotaroute.ReasonQualityHold}) || ranking.Index() != 1 {
		t.Fatalf("held candidate: %+v, chose %d", held, ranking.Index())
	}
	// Nothing else usable: the held candidate is still used.
	in.Checks[1].Available = false
	if _, ranking := s.routeTier(context.Background(), in, inputs, CandidateStats{}, cfg, now); ranking.Index() != 0 {
		t.Fatalf("only the held candidate is usable: chose %d", ranking.Index())
	}
	in.Checks[1].Available = true
	// The hold lasts a day; after it the candidate is tried again until a new sample says otherwise.
	if routing, _ := s.routeTier(context.Background(), in, inputs, CandidateStats{}, cfg, now.Add(25*time.Hour)); routing.Candidates[0].State != "ok" {
		t.Fatalf("after the hold: %+v", routing.Candidates[0])
	}
	// Seven samples are too few, and a view never starts a hold.
	inputs[0].Stats = CandidateStats{N: 7, FirstPass: 0}
	if routing, _ := s.routeTier(context.Background(), in, inputs, CandidateStats{}, cfg, now); routing.Candidates[0].State != "ok" {
		t.Fatalf("seven samples: %+v", routing.Candidates[0])
	}
	other := in
	other.Tier, other.preview = "other", true
	inputs[0].Stats = poor
	if routing, _ := s.routeTier(context.Background(), other, inputs, CandidateStats{}, cfg, now); routing.Candidates[0].State != "hot" {
		t.Fatalf("a view shows the hold: %+v", routing.Candidates[0])
	}
	if s.quotaRouting.quality.Peek("other\x00claude\x00m0", 9, 0.2, now.Add(25*time.Hour), cfg.Params()) != true {
		t.Fatal("a view started a hold")
	}
}

// A known fresh reading competes in the first ok layer even at a low R; a candidate with no reading or a stale one
// is one layer below it, however much cheaper its efficiency would make its total. An unknown ok candidate stays
// above a hot one, and an all-unknown field keeps the efficiency/declared-order degradation.
func TestQuotaRoutingKnownReadingOutranksUnknown(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	cfg := quotaroute.DefaultConfig()
	pool := func(r float64) string {
		return `{"id":"known-main","provider":"claude","pool_kind":"metered","route_policy":"best_bucket","launchers":["known"],` +
			`"routing_score":` + fmt.Sprintf("%g", r) + `,"account_buckets":[{"id":"seat-1","windows":[` +
			`{"window_minutes":10080,"used_percent":45,"resets_at":"` + rfc(84*time.Hour) + `"}]}]}`
	}
	for _, r := range []float64{10.2, 16.5, 21} {
		for _, source := range []string{"none", "stale"} {
			t.Run(fmt.Sprintf("R=%g/%s", r, source), func(t *testing.T) {
				docs := []devices.UsageQuotaDocument{quotaDoc("s1", "known", pool(r))}
				if source == "stale" {
					stalePool := `{"id":"stale-main","provider":"codex","pool_kind":"metered","launchers":["unknown"],` +
						`"account_buckets":[{"id":"seat-1","windows":[{"window_minutes":10080,"used_percent":10,` +
						`"resets_at":"` + rfc(84*time.Hour) + `"}]}]}`
					docs = append(docs, devices.NewUsageQuotaDocument("s2", "unknown",
						json.RawMessage(`{"schema":"quota/1","pools":[`+stalePool+`]}`), now.Add(-time.Hour), false))
				}
				s, _, _ := quotaRoutingService(t, docs...)
				list := []TierCandidate{{Launcher: "unknown"}, {Launcher: "known"}}
				in := TierRankInput{Tier: "pace", Machine: "server", QuotaClass: quotaroute.ClassExecution, List: list,
					Checks: []TierCandidateCheck{{Available: true}, {Available: true}}, preview: true}
				// The known candidate is much more expensive by measured efficiency: only the layer rule keeps it first.
				inputs := []ScoreInput{{Index: 0}, {Index: 1, Stats: CandidateStats{N: 9, MinutesP50: 120, FirstPass: 0.9}}}
				routing, ranking := s.routeTier(ctx, in, inputs, CandidateStats{}, cfg, now)
				if ranking.Index() != 1 {
					t.Fatalf("chose %d (%s), want the known R=%v candidate; candidates %+v totals %v",
						ranking.Index(), ranking.Reason(), r, routing.Candidates, ranking.Totals())
				}
				if got := routing.Candidates[1]; got.State != quotaroute.StateOK || got.RoutingScore != r || got.Source != quotaSourceDocument {
					t.Fatalf("known candidate: %+v, want ok R=%v from quota/1", got, r)
				}
				unknown := routing.Candidates[0]
				if unknown.State != quotaroute.StateOK || unknown.RoutingScore != 0 {
					t.Fatalf("unknown candidate: %+v, want ok R=0", unknown)
				}
				if source == "stale" && !reflect.DeepEqual(unknown.Reasons, []string{quotaroute.ReasonStale}) {
					t.Fatalf("stale reasons = %v, want %q", unknown.Reasons, quotaroute.ReasonStale)
				}
			})
		}
	}
}

func TestQuotaRoutingUnknownOKBeforeHotAndAllUnknownStable(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	cfg := quotaroute.DefaultConfig()
	hot := `{"id":"hot-main","provider":"codex","pool_kind":"metered","launchers":["hot"],` +
		`"account_buckets":[{"id":"seat-1","windows":[{"window_minutes":10080,"used_percent":80,` +
		`"resets_at":"` + rfc(84*time.Hour) + `"}]}]}`
	s, _, _ := quotaRoutingService(t, quotaDoc("s1", "hot", hot))
	list := []TierCandidate{{Launcher: "unknown"}, {Launcher: "hot"}}
	in := TierRankInput{Tier: "pace", Machine: "server", QuotaClass: quotaroute.ClassExecution, List: list,
		Checks: []TierCandidateCheck{{Available: true}, {Available: true}}, preview: true}
	inputs := []ScoreInput{{Index: 0}, {Index: 1}}
	routing, ranking := s.routeTier(ctx, in, inputs, CandidateStats{}, cfg, now)
	if ranking.Index() != 0 || routing.Candidates[1].State != quotaroute.StateHot || routing.Candidates[0].RoutingScore != 0 {
		t.Fatalf("unknown ok vs hot: chose %d, %+v", ranking.Index(), routing.Candidates)
	}

	s, _, _ = quotaRoutingService(t)
	list = []TierCandidate{{Launcher: "unknown-1"}, {Launcher: "unknown-2"}, {Launcher: "unknown-3"}}
	in = TierRankInput{Tier: "pace", Machine: "server", QuotaClass: quotaroute.ClassExecution, List: list,
		Checks: []TierCandidateCheck{{Available: true}, {Available: true}, {Available: true}}, preview: true}
	inputs = []ScoreInput{{Index: 0}, {Index: 1}, {Index: 2}}
	routing, ranking = s.routeTier(ctx, in, inputs, CandidateStats{}, cfg, now)
	if ranking.Index() != 0 || ranking.Reason() != quotaroute.RankChosen {
		t.Fatalf("all unknown: chose %d (%s), want the first declared", ranking.Index(), ranking.Reason())
	}
	for i, c := range routing.Candidates {
		if c.RoutingScore != 0 || c.State != quotaroute.StateOK || math.IsNaN(ranking.Totals()[i]) || ranking.Totals()[i] <= 0 {
			t.Errorf("unknown candidate %d: %+v total %v", i, c, ranking.Totals()[i])
		}
	}
}

// A start that names model families it must not run on passes their candidates over, and is refused when no other
// candidate is left: it never falls back to an excluded family.
func TestTierPickExcludeFamilies(t *testing.T) {
	s, _, _ := quotaRoutingService(t)
	for _, mode := range []string{quotaroute.ModeOff, quotaroute.ModeShadow, quotaroute.ModeOn} {
		setQuotaRoutingMode(s, mode)
		pick := mustPick(t, s, "review", TierFacts{ExcludeFamilies: []string{"claude"}})
		if pick.Candidate != 1 || pick.Tier.Launcher != "codex" || !pick.Checks[0].familyExcluded || pick.Checks[0].Available {
			t.Fatalf("%s: excluding the Claude family picked %d on %q: %+v", mode, pick.Candidate, pick.Tier.Launcher, pick.Checks)
		}
		if _, err := s.PickTierCandidate(context.Background(), "review", TierFacts{Machine: "server", ExcludeFamilies: []string{"claude", "gpt"}}); err == nil {
			t.Fatalf("%s: every candidate's family excluded: want the start refused, not a same-family fallback", mode)
		}
		if none := mustPick(t, s, "review", TierFacts{}); none.Checks[0].familyExcluded || none.Checks[1].familyExcluded {
			t.Fatalf("%s: no family excluded: %+v", mode, none.Checks)
		}
	}
	for _, c := range []struct{ agent, model, want string }{
		{"codex", "claude-x", "claude"}, {"claude", "gpt-x", "gpt"}, {"claude", "m0", "claude"}, {"codex", "", "gpt"},
		{"gemini", "", "gemini"}, {"other", "m1", ""},
	} {
		if got := CandidateFamily(c.agent, c.model); got != c.want {
			t.Errorf("CandidateFamily(%q, %q) = %q, want %q", c.agent, c.model, got, c.want)
		}
	}
}

// The candidates view shows each candidate's quota routing, bucket by bucket, while quota routing is not off.
func TestModelProfileCandidatesShowQuotaRouting(t *testing.T) {
	s, _, _ := quotaRoutingService(t, quotaDoc("s1", "codex", hotCodexPool()), quotaDoc("s2", "flat", flatPool("")))
	ctx := context.Background()
	setQuotaRoutingMode(s, quotaroute.ModeOff)
	view, err := s.ModelProfileCandidates(ctx, "economy", "server")
	if err != nil {
		t.Fatal(err)
	}
	if rows := view.Tiers["pace"]; len(rows) != 2 || rows[0].Routing != nil {
		t.Fatalf("off: %+v", rows)
	}
	setQuotaRoutingMode(s, quotaroute.ModeShadow)
	view, err = s.ModelProfileCandidates(ctx, "economy", "server")
	if err != nil {
		t.Fatal(err)
	}
	rows := view.Tiers["pace"]
	if len(rows) != 2 || rows[0].Routing == nil || rows[1].Routing == nil {
		t.Fatalf("shadow: %+v", rows)
	}
	if r := rows[1].Routing; r.Mode != quotaroute.ModeShadow || r.Class != quotaroute.ClassExecution || r.State != "hot" || r.WouldPick || !rows[0].Routing.WouldPick {
		t.Fatalf("shadow codex routing: %+v", r)
	}
	if rows[1].WouldPick != true {
		t.Fatalf("shadow: would_pick is still the earlier chooser's: %+v", rows)
	}
	raw, _ := json.Marshal(rows[1].Routing)
	for _, field := range []string{`"state":"hot"`, `"routing_score":`, `"remaining_pct":20`, `"remaining_days":3.5`, `"daily_target_pct":2.5`, `"reasons":["overburn","hot"]`, `"bucket":"seat-1"`, `"pool":"codex-main"`} {
		if !bytes.Contains(raw, []byte(field)) {
			t.Errorf("routing lacks %s: %s", field, raw)
		}
	}
	if bytes.Contains(raw, []byte("private-account")) {
		t.Errorf("routing names an account: %s", raw)
	}
	if got := view.Tiers["review"][0].Routing; got == nil || got.Class != quotaroute.ClassJudgment {
		t.Fatalf("judgment tier routing: %+v", got)
	}
	setQuotaRoutingMode(s, quotaroute.ModeOn)
	view, err = s.ModelProfileCandidates(ctx, "economy", "server")
	if err != nil {
		t.Fatal(err)
	}
	if rows := view.Tiers["pace"]; len(rows) != 3 || !rows[2].Routing.Auto || rows[2].Launcher != "flat" || !rows[2].WouldPick {
		t.Fatalf("on: the unlimited pool's launcher follows the tier's own: %+v", rows)
	}
	if rows := view.Tiers["review"]; len(rows) != 2 {
		t.Fatalf("on: a judgment tier lists only its own: %+v", rows)
	}
}

// The candidates preview keeps the health boundary: a launcher with no record yet stays usable, while a native
// channel whose explicit sign-in check found it signed out is unavailable. Under quota routing on, the unreported
// launcher is an unknown candidate and cannot take first place from a known fresh reading.
func TestModelProfileCandidatesUnreportedAndSignedOutHealth(t *testing.T) {
	ctx := context.Background()
	s, _, f := quotaRoutingService(t)
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "fresh"})
	tier := ModelTier{Launcher: "claude", Model: "m0", Candidates: []TierCandidate{
		{Launcher: "fresh", Model: "m-f"},
		{Launcher: "codex", Model: "m1"},
		{Launcher: "claude", Model: "m0"},
	}}
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{"pace": tier}, nil)
	s.RecordHealth(ctx, "server", "codex", HealthResult{Agent: "codex", NotLoggedIn: true, Err: "not logged in", Source: HealthSourceCheck})
	setQuotaRoutingMode(s, quotaroute.ModeOn)

	view, err := s.ModelProfileCandidates(ctx, "economy", "server")
	if err != nil {
		t.Fatal(err)
	}
	rows := view.Tiers["pace"]
	if len(rows) != 3 {
		t.Fatalf("candidates = %+v, want 3", rows)
	}
	if rows[0].Skip != "" || rows[0].Score == nil {
		t.Fatalf("a launcher with no health record must stay usable while unreported: %+v", rows[0])
	}
	if rows[1].Skip != DispatchUnavailable {
		t.Fatalf("a confirmed signed-out launcher: skip %q, want %q (%+v)", rows[1].Skip, DispatchUnavailable, rows[1])
	}
	if rows[2].Skip != "" {
		t.Fatalf("the healthy known candidate: %+v", rows[2])
	}
	if rows[0].WouldPick || rows[1].WouldPick || !rows[2].WouldPick {
		t.Fatalf("would_pick = %v, %v, %v; want only the known healthy candidate: %+v",
			rows[0].WouldPick, rows[1].WouldPick, rows[2].WouldPick, rows)
	}
	if r := rows[0].Routing; r == nil || r.Source != quotaSourceNone || r.State != quotaroute.StateOK || r.RoutingScore != 0 {
		t.Fatalf("the unreported launcher's routing: %+v, want source none, ok R=0", r)
	}
}

// The setting is read and written through the component: sparse edits lie over the stored document, a change applies
// to the next read with no restart, and nonsense is refused whole.
func TestQuotaRoutingSettingDocument(t *testing.T) {
	s, _, _ := quotaRoutingService(t)
	ctx := context.Background()
	doc := func() map[string]any {
		raw, err := s.QuotaRoutingDocument(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := doc(); got["mode"] != "shadow" || got["lambda"] != 2.0 || got["auto_include_unlimited"] != true || got["quality_min_samples"] != 8.0 {
		t.Fatalf("defaults: %v", got)
	}
	if cfg := s.quotaRoutingConfig(ctx); cfg.Mode() != quotaroute.ModeShadow {
		t.Fatalf("default mode %q, want shadow", cfg.Mode())
	}
	apply := func(body string) *QuotaRoutingChange {
		t.Helper()
		change, err := s.PrepareQuotaRouting(ctx, json.RawMessage(body))
		if err != nil {
			t.Fatal(err)
		}
		if !change.Unchanged() {
			if _, err := change.Apply(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return change
	}
	change := apply(`{"mode":"on","lambda":1.5}`)
	if change.Unchanged() || !strings.Contains(change.CardText("en"), "mode: shadow → on") || !strings.Contains(change.After(), `"mode":"on"`) {
		t.Fatalf("change: %q %s", change.CardText("en"), change.After())
	}
	if cfg := s.quotaRoutingConfig(ctx); cfg.Mode() != quotaroute.ModeOn || !strings.Contains(string(cfg.Document()), `"lambda":1.5`) {
		t.Fatalf("after the change the next read is %+v, want on at once", cfg)
	}
	apply(`{"mode":"off"}`)
	if got := doc(); got["mode"] != "off" || got["lambda"] != 1.5 {
		t.Fatalf("a sparse edit keeps the other fields: %v", got)
	}
	if cfg := s.quotaRoutingConfig(ctx); cfg.Mode() != quotaroute.ModeOff {
		t.Fatalf("rollback to off: %+v", cfg)
	}
	if same := apply(`{"mode":"off"}`); !same.Unchanged() {
		t.Fatal("an edit that changes nothing: want unchanged")
	}
	for _, bad := range []string{``, `{"mode":"auto"}`, `{"lambda":99}`, `{"unknown":1}`, `"on"`} {
		if _, err := s.PrepareQuotaRouting(ctx, json.RawMessage(bad)); err == nil {
			t.Errorf("%q: accepted", bad)
		}
	}
}

// The main conversation's bindings are a profile's Purposes. Quota routing neither reads nor writes them: after many
// dispatches in every mode, with unlimited pools joining and candidates held back, they are byte for byte what they
// were, and so is the rest of what is stored.
func TestQuotaRoutingLeavesPurposesByteForByte(t *testing.T) {
	s, _, _ := quotaRoutingService(t, quotaDoc("s1", "codex", hotCodexPool()), quotaDoc("s2", "flat", flatPool("")))
	ctx := context.Background()
	purposes := map[string]assistantwire.ModelBinding{}
	if err := json.Unmarshal([]byte(`{"main":{"provider":"claude","model":"m-main","effort":"high"},"translate":{"provider":"codex","model":"m-small"}}`), &purposes); err != nil {
		t.Fatal(err)
	}
	s.models.Mu.Lock()
	ps, err := s.ModelProfilesLocked(ctx)
	if err == nil {
		for i := range ps.Profiles {
			ps.Profiles[i].Purposes = purposes
		}
		err = s.host.Store().PutSetting(ctx, ModelProfilesKey, ps)
	}
	s.models.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() (purposes, all []byte) {
		s.models.Mu.Lock()
		defer s.models.Mu.Unlock()
		ps, err := s.ModelProfilesLocked(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var raw json.RawMessage
		if found, err := s.host.Store().Setting(ctx, ModelProfilesKey, &raw); err != nil || !found {
			t.Fatalf("stored profiles: %v %v", found, err)
		}
		for _, p := range ps.Profiles {
			b, _ := json.Marshal(p.Purposes)
			purposes = append(purposes, b...)
		}
		return purposes, raw
	}
	beforePurposes, beforeAll := snapshot()
	if !bytes.Contains(beforePurposes, []byte("m-main")) {
		t.Fatalf("fixture: the profile has no main binding: %s", beforePurposes)
	}
	picks := 0
	for round := 0; round < 12; round++ {
		for _, mode := range []string{quotaroute.ModeOff, quotaroute.ModeShadow, quotaroute.ModeOn} {
			setQuotaRoutingMode(s, mode)
			for _, tier := range []string{"pace", "ordered", "review"} {
				pick := mustPick(t, s, tier, TierFacts{TaskDispatch: round%2 == 0})
				_ = ModelRoutingOf(pick, "server")
				_ = pick.Dispatch()
				picks++
			}
			if _, err := s.ModelProfileCandidates(ctx, "economy", "server"); err != nil {
				t.Fatal(err)
			}
		}
	}
	afterPurposes, afterAll := snapshot()
	if !bytes.Equal(beforePurposes, afterPurposes) {
		t.Fatalf("after %d dispatches the main conversation's bindings changed:\n%s\n%s", picks, beforePurposes, afterPurposes)
	}
	if !bytes.Equal(beforeAll, afterAll) {
		t.Fatalf("after %d dispatches the stored profiles changed:\n%s\n%s", picks, beforeAll, afterAll)
	}
	// And the code that routes by quota never names them.
	for _, file := range []string{"quota_routing.go", "quota_routing_settings.go", "../quotaroute/score.go", "../quotaroute/rank.go",
		"../quotaroute/parse.go", "../quotaroute/derive.go", "../quotaroute/types.go", "../quotaroute/settings.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(src, []byte("Purposes")) || bytes.Contains(src, []byte("purposes")) {
			t.Errorf("%s refers to a profile's purposes", file)
		}
	}
}

// A candidate whose usage source sends no quota document is read from the same accounts and windows as the earlier
// headroom, and passed over at the same line: the derived pool is blocked exactly when the earlier headroom, under
// the ordered policy (the whole allowance down to the reserve), is known and has none left, unknown exactly when the
// earlier headroom is unknown, and stale exactly when it is.
func TestQuotaDerivedPoolMatchesEarlierHeadroom(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	rng := rand.New(rand.NewSource(7))
	p := quotaroute.DefaultParams()
	used := []float64{0, 10, 60, 84.9, 85, 89.9, 90, 100}
	window := func() proto.UsageWindow {
		minutes, label := 300, "5h"
		if rng.Intn(2) == 0 {
			minutes, label = 10080, "7d"
		}
		w := proto.UsageWindow{Label: label, WindowMinutes: minutes, UsedPercent: used[rng.Intn(len(used))]}
		length := time.Duration(minutes) * time.Minute
		switch rng.Intn(6) {
		case 0: // no reset time
		case 1:
			at := now.Add(-time.Minute)
			w.ResetsAt = &at
		case 2:
			at := now.Add(length + time.Hour)
			w.ResetsAt = &at
		default:
			at := now.Add(time.Duration(1 + rng.Int63n(int64(length)-1)))
			w.ResetsAt = &at
		}
		if rng.Intn(3) == 0 {
			w.Model = []string{"alpha-2", "Alpha and Beta models", "gamma"}[rng.Intn(3)]
		}
		return w
	}
	models := []string{"", "alpha-2-large", "beta-1", "gamma"}
	blocked, unknown, open, stale := 0, 0, 0, 0
	for n := 0; n < 4000; n++ {
		var accounts []proto.UsageAccount
		for a := 0; a < 1+rng.Intn(3); a++ {
			acct := proto.UsageAccount{ID: fmt.Sprintf("a%d", rng.Intn(3)), Provider: "alpha", SampledAt: now}
			for w := 0; w < rng.Intn(4); w++ {
				acct.Windows = append(acct.Windows, window())
			}
			acct.Stale = rng.Intn(8) == 0
			accounts = append(accounts, acct)
		}
		if rng.Intn(5) == 0 {
			accounts = append(accounts, proto.UsageAccount{ID: "other", Provider: "beta", Windows: []proto.UsageWindow{window()}})
		}
		model := models[rng.Intn(len(models))]
		earlier := headroomOfFor(accounts, "alpha", model, now, CandidatePolicyOrdered)
		pool, poolStale := derivedQuotaPool(headroomSelection{accounts: accounts, provider: "alpha", model: model}, now, p)
		score := quotaroute.ScorePool(pool, quotaroute.NewQuery(now, model, "", p).MatchedBy(matchEveryModelBucket))
		wantBlocked := earlier.Known && earlier.H <= 0
		if got := score.State() == quotaroute.StateBlocked; got != wantBlocked {
			t.Fatalf("case %d model %q: derived blocked %v, earlier headroom %+v\naccounts %+v", n, model, got, earlier, accounts)
		}
		if score.Unknown() != !earlier.Known {
			t.Fatalf("case %d model %q: derived unknown %v, earlier known %v\naccounts %+v", n, model, score.Unknown(), earlier.Known, accounts)
		}
		if poolStale != earlier.Stale || pool.Buckets() != earlier.Accounts {
			t.Fatalf("case %d: derived stale %v buckets %d, earlier stale %v accounts %d", n, poolStale, pool.Buckets(), earlier.Stale, earlier.Accounts)
		}
		switch {
		case wantBlocked:
			blocked++
		case !earlier.Known:
			unknown++
		default:
			open++
		}
		if poolStale {
			stale++
		}
	}
	if blocked < 100 || unknown < 100 || open < 100 || stale < 20 {
		t.Fatalf("the cases do not cover the line: %d blocked, %d unknown, %d open, %d stale", blocked, unknown, open, stale)
	}
	// What the derived reading adds to the earlier one: a source's own protection line, and its word that a model's
	// window replaces the account's.
	reset := now.Add(84 * time.Hour)
	line := 50.0
	acct := proto.UsageAccount{ID: "a", Provider: "alpha", Windows: []proto.UsageWindow{
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 60, ResetsAt: &reset, ProtectPercent: &line}}}
	pool, _ := derivedQuotaPool(headroomSelection{accounts: []proto.UsageAccount{acct}, provider: "alpha"}, now, p)
	if s := quotaroute.ScorePool(pool, quotaroute.NewQuery(now, "", "", p).MatchedBy(matchEveryModelBucket)); s.State() != quotaroute.StateBlocked {
		t.Fatalf("past the source's protection line: %s, want blocked", s.State())
	}
	acct.Windows = []proto.UsageWindow{
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 95, ResetsAt: &reset},
		{Label: "7d", WindowMinutes: 10080, UsedPercent: 0, ResetsAt: &reset, Model: "alpha-2", Exclusive: true}}
	for model, want := range map[string]string{"alpha-2": quotaroute.StateOK, "beta-1": quotaroute.StateBlocked} {
		pool, _ := derivedQuotaPool(headroomSelection{accounts: []proto.UsageAccount{acct}, provider: "alpha", model: model}, now, p)
		if s := quotaroute.ScorePool(pool, quotaroute.NewQuery(now, model, "", p).MatchedBy(matchEveryModelBucket)); s.State() != want {
			t.Fatalf("declared exclusive, model %s: %s, want %s", model, s.State(), want)
		}
	}
	acct.Windows[1].Exclusive = false
	pool, _ = derivedQuotaPool(headroomSelection{accounts: []proto.UsageAccount{acct}, provider: "alpha", model: "alpha-2"}, now, p)
	if s := quotaroute.ScorePool(pool, quotaroute.NewQuery(now, "alpha-2", "", p).MatchedBy(matchEveryModelBucket)); s.State() != quotaroute.StateBlocked {
		t.Fatalf("not declared exclusive: %s, want the account's line to hold the model back too", s.State())
	}
}

// A computer's own subscription accounts are kept under the launcher's identity (its quota scope, or the runtime it
// is the assistant of), not its name. Quota routing reads them by the launcher the preflight found, as the earlier
// headroom does: without that identity every such account would go unmatched and the candidate would be read as
// having no quota data at all.
func TestQuotaRoutingReadsLocalSubscriptionByLauncherIdentity(t *testing.T) {
	s, _ := pickerServiceL2(t, nil)
	ctx := context.Background()
	now := time.Now()
	s.RecordHealth(ctx, "server", "work", HealthResult{Ok: true, Agent: "codex", Source: HealthSourceCheck})
	accounts := []proto.UsageAccount{
		{Local: true, Origin: "server/source/first", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 100, "")}},
		{Local: true, Origin: "server/source/second", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 5, "")}},
		{Local: true, Origin: "server/source/runtime:rt", Provider: "codex", Windows: []proto.UsageWindow{paceAt(now, "5h", 300, time.Hour, 40, "")}},
	}
	cfg := quotaroute.DefaultConfig()
	in := TierRankInput{Tier: "dev", Machine: "server", Policy: CandidatePolicyPace, QuotaClass: quotaroute.ClassExecution}
	read := func(launcher string, target proto.Launcher) (quotaroute.PoolScore, string) {
		check := TierCandidateCheck{Launcher: launcher, Available: true, agent: "codex", target: target}
		return s.candidateQuota(ctx, in, TierCandidate{Launcher: launcher}, check, nil, accounts, cfg, now)
	}
	for _, c := range []struct {
		name      string
		launcher  string
		target    proto.Launcher
		source    string
		state     string
		remaining float64
	}{
		{"a profile with room", "work", proto.Launcher{QuotaScope: "codex:second"}, quotaSourceWindows, quotaroute.StateOK, 95},
		{"a profile that is used up", "work", proto.Launcher{QuotaScope: "codex:first"}, quotaSourceWindows, quotaroute.StateBlocked, 0},
		{"the assistant's own runtime", "helper", proto.Launcher{Assistant: true, Source: "rt", QuotaScope: proto.RuntimeQuotaScope("rt", "helper")},
			quotaSourceWindows, quotaroute.StateOK, 60},
	} {
		score, source := read(c.launcher, c.target)
		if source != c.source || score.State() != c.state || len(score.Buckets()) != 1 {
			t.Errorf("%s: source %q state %q with %d buckets, want %q %q and the one account", c.name, source, score.State(), len(score.Buckets()), c.source, c.state)
			continue
		}
		if long, ok := score.Buckets()[0].Longest(); !ok || long.RemainingPct() != c.remaining {
			t.Errorf("%s: remaining %v (%v), want %v", c.name, long.RemainingPct(), ok, c.remaining)
		}
	}
	// A launcher whose identity is not known is not given a sibling profile's quota: it is read as having no data.
	for name, target := range map[string]proto.Launcher{"no identity": {}, "another profile": {QuotaScope: "codex:other"}} {
		if score, source := read("work", target); source != quotaSourceNone || !score.Unknown() {
			t.Errorf("%s: source %q unknown %v, want no quota data", name, source, score.Unknown())
		}
	}

	// A pick carries the launcher it found into the check, so the reading above is what a dispatch gets.
	rs, d, f := quotaRoutingService(t)
	f.launcherList = append(f.launcherList, proto.Launcher{Name: "work", Agent: "codex", QuotaScope: "codex:second"})
	rs.RecordHealth(ctx, "server", "work", HealthResult{Ok: true, Agent: "codex", Source: HealthSourceCheck})
	rs.ZshrcLaunchers(ctx, true)
	d.mu.Lock()
	d.accounts = accounts
	d.mu.Unlock()
	putTierProfilesL3(t, rs, "economy", map[string]ModelTier{"pace": {Launcher: "work", Model: "m1",
		Candidates: []TierCandidate{{Launcher: "work", Model: "m1"}, {Launcher: "claude", Model: "m0"}}}}, nil)
	setQuotaRoutingMode(rs, quotaroute.ModeShadow)
	pick := mustPick(t, rs, "pace", TierFacts{})
	if !pick.Checks[0].Available || pick.Checks[0].target.QuotaScope != "codex:second" || pick.Checks[0].target.Name != "work" {
		t.Fatalf("the check lost the launcher's identity: %+v", pick.Checks[0])
	}
	if pick.routing == nil || len(pick.routing.Candidates) != 2 {
		t.Fatalf("routing: %+v", pick.routing)
	}
}

// A pool whose models are the glob "*" serves every model, a launcher's default one included: a candidate that names
// no model is read from it, and a flat-rate pool that says "*" joins an execution tier like one that names no model.
// A pool that names particular models is not applied to a candidate whose model is not stated.
func TestQuotaRoutingWildcardPoolServesDefaultModel(t *testing.T) {
	anyModel := func(pool, launcher, models string) string {
		return strings.Replace(pool, `"launchers":["`+launcher+`"`, `"models":[`+models+`],"launchers":["`+launcher+`"`, 1)
	}
	hot := hotCodexPool()
	if anyModel(hot, "codex", `"*"`) == hot || anyModel(flatPool(""), "flat", `"*"`) == flatPool("") {
		t.Fatal("fixture: the pools did not take the models list")
	}
	s, d, _ := quotaRoutingService(t, quotaDoc("s1", "codex", anyModel(hot, "codex", `"*"`)), quotaDoc("s2", "flat", anyModel(flatPool(""), "flat", `"*"`)))
	bare := ModelTier{Launcher: "claude", Model: "m0", Candidates: []TierCandidate{{Launcher: "claude", Model: "m0"}, {Launcher: "codex"}}}
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{"pace": bare}, nil)

	setQuotaRoutingMode(s, quotaroute.ModeShadow)
	shadow := mustPick(t, s, "pace", TierFacts{})
	if r := shadow.routing; r == nil || len(r.Candidates) < 2 || r.Candidates[1].Source != quotaSourceDocument || r.Candidates[1].Pool != "codex-main" {
		t.Fatalf("a candidate with no model against a pool of every model: %+v", shadow.routing)
	}
	setQuotaRoutingMode(s, quotaroute.ModeOn)
	if on := mustPick(t, s, "pace", TierFacts{}); on.Of != 3 || on.auto[2] != "flat-rate" {
		t.Fatalf("a flat-rate pool of every model was not added: of %d, added %v", on.Of, on.auto)
	}

	d.docs = []devices.UsageQuotaDocument{quotaDoc("s1", "codex", anyModel(hot, "codex", `"m9-*"`)), quotaDoc("s2", "flat", anyModel(flatPool(""), "flat", `"m9-*"`))}
	named := mustPick(t, s, "pace", TierFacts{})
	if named.Of != 2 || len(named.auto) != 0 {
		t.Fatalf("a flat-rate pool that names its models was added for a launcher's default model: of %d, added %v", named.Of, named.auto)
	}
	if r := named.routing; r == nil || len(r.Candidates) != 2 || r.Candidates[1].Source == quotaSourceDocument {
		t.Fatalf("a pool that names its models was applied to a candidate with no model: %+v", named.routing)
	}
}

// A flat-rate pool none of whose accounts can take work is not added to a tier. And should a pool turn that way
// between the moment it is added and the moment it is ranked, the pick never starts on it: with the tier's own
// candidates unable to start, the start is refused rather than sent to an added candidate that only waits.
func TestQuotaRoutingNeverStartsOnAnAddedCandidateThatWaits(t *testing.T) {
	spent := flatPool(`,"account_buckets":[{"id":"seat-1","cooldown_until":"` + rfc(time.Hour) + `"},{"id":"seat-2","schedulable":false}]`)
	half := flatPool(`,"account_buckets":[{"id":"seat-1","cooldown_until":"` + rfc(time.Hour) + `"},{"id":"seat-2"}]`)
	s, d, _ := quotaRoutingService(t, quotaDoc("s1", "flat", spent))
	setQuotaRoutingMode(s, quotaroute.ModeOn)
	if pick := mustPick(t, s, "pace", TierFacts{}); pick.Of != 2 || len(pick.auto) != 0 || pick.Tier.Launcher == "flat" {
		t.Fatalf("a pool with every account out was added: of %d, added %v, on %q", pick.Of, pick.auto, pick.Tier.Launcher)
	}
	d.docs = []devices.UsageQuotaDocument{quotaDoc("s1", "flat", half)}
	if pick := mustPick(t, s, "pace", TierFacts{}); pick.Of != 3 || pick.auto[2] != "flat-rate" {
		t.Fatalf("a pool with one account that takes work was not added: of %d, added %v", pick.Of, pick.auto)
	}

	// The tier's own candidates cannot start (their family is excluded), the pool is healthy when it is added and
	// every account of it is out by the time it is ranked.
	solo := ModelTier{Launcher: "codex", Model: "m1", Candidates: []TierCandidate{{Launcher: "codex", Model: "m1"}, {Launcher: "codex", Model: "m3"}}}
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{"pace": solo}, nil)
	d.docs = []devices.UsageQuotaDocument{quotaDoc("s1", "flat", flatPool(""))}
	facts := TierFacts{Machine: "server", TaskDispatch: true, ExcludeFamilies: []string{"gpt"}}
	d.reads, d.later = 0, nil
	added, err := s.PickTierCandidate(context.Background(), "pace", facts)
	if err != nil || added.Tier.Launcher != "flat" || added.Args["auto"] != true {
		t.Fatalf("fixture: with the pool healthy the added candidate should start: %+v %v", added.Tier, err)
	}
	d.reads, d.later = 0, []devices.UsageQuotaDocument{quotaDoc("s1", "flat", spent)}
	pick, err := s.PickTierCandidate(context.Background(), "pace", facts)
	if d.reads < 2 {
		t.Fatalf("fixture: the documents were read %d times, want once to add and once to rank", d.reads)
	}
	if err == nil {
		at := pick.Candidate
		if pick.Tier.Launcher == "flat" || pick.auto[at] != "" || pick.Args["auto"] != nil || (at >= 0 && at < len(pick.Checks) && pick.Checks[at].Available) {
			t.Fatalf("the pick starts on a candidate that waits: candidate %d on %q, checks %+v", at, pick.Tier.Launcher, pick.Checks)
		}
		if !pick.QuotaBlocked {
			t.Fatalf("a pick with nothing to start on is neither refused nor waiting: %+v", pick)
		}
	}
}

// A read of the setting that fails keeps the mode the owner set. After a switch to off, a cancelled request or a
// store that cannot be read still answers off, and the failure is not remembered, so the next dispatch reads again.
// A read that began before a write never brings the older value back. Only with nothing ever read is the answer the
// default.
func TestQuotaRoutingSettingSurvivesFailedReads(t *testing.T) {
	s, _, _ := quotaRoutingService(t)
	ctx := context.Background()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	st := &s.quotaRouting
	apply := func(body string) {
		t.Helper()
		change, err := s.PrepareQuotaRouting(ctx, json.RawMessage(body))
		if err != nil {
			t.Fatal(err)
		}
		if !change.Unchanged() {
			if _, err := change.Apply(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	expire := func() {
		st.mu.Lock()
		st.at = time.Now().Add(-time.Hour)
		st.mu.Unlock()
	}
	expired := func() bool {
		st.mu.Lock()
		defer st.mu.Unlock()
		return time.Since(st.at) >= quotaRoutingConfigTTL
	}

	// Nothing read yet and the read fails: the default, and nothing is remembered.
	if got := s.quotaRoutingConfig(cancelled).Mode(); got != quotaroute.ModeShadow {
		t.Fatalf("no read yet, cancelled request: mode %q, want the default", got)
	}
	st.mu.Lock()
	loaded := st.loaded
	st.mu.Unlock()
	if loaded {
		t.Fatal("a failed read was remembered as the configuration")
	}

	apply(`{"mode":"off"}`)
	if got := s.quotaRoutingConfig(cancelled).Mode(); got != quotaroute.ModeOff {
		t.Fatalf("right after the switch: mode %q, want off", got)
	}
	expire()
	if got := s.quotaRoutingConfig(cancelled).Mode(); got != quotaroute.ModeOff {
		t.Fatalf("a cancelled request after the term: mode %q, want the owner's off", got)
	}
	if !expired() {
		t.Fatal("a failed read was remembered for the term: the next dispatch would not read again")
	}
	if got := s.quotaRoutingConfig(ctx).Mode(); got != quotaroute.ModeOff || expired() {
		t.Fatalf("the next good read: mode %q, remembered %v", got, !expired())
	}
	if _, err := s.PrepareQuotaRouting(cancelled, json.RawMessage(`{"lambda":1}`)); err == nil {
		t.Fatal("an edit was prepared over a store that could not be read: it would drop what is stored")
	}

	// A read that began while the mode was on, and ends after the owner's switch to off, is discarded.
	apply(`{"mode":"on"}`)
	st.mu.Lock()
	began := st.gen
	st.mu.Unlock()
	readOn := s.quotaRoutingConfig(ctx)
	apply(`{"mode":"off"}`)
	if got := st.settle(began, readOn, nil).Mode(); got != quotaroute.ModeOff {
		t.Fatalf("a read from before the switch brought %q back", got)
	}
	if got := s.quotaRoutingConfig(ctx).Mode(); got != quotaroute.ModeOff {
		t.Fatalf("after the late read: mode %q, want off", got)
	}

	// What is stored stops reading: the last good configuration stands, and a new write replaces it.
	if err := s.host.Store().PutSetting(ctx, quotaroute.SettingKey, json.RawMessage(`{"mode":"sideways"}`)); err != nil {
		t.Fatal(err)
	}
	expire()
	if got := s.quotaRoutingConfig(ctx).Mode(); got != quotaroute.ModeOff {
		t.Fatalf("a stored document that does not read: mode %q, want the last good off", got)
	}
	apply(`{"mode":"shadow"}`)
	expire()
	if got := s.quotaRoutingConfig(ctx).Mode(); got != quotaroute.ModeShadow {
		t.Fatalf("after a write over the unreadable document: mode %q, want shadow", got)
	}
}

// Excluded families hold for a tier with a single candidate, which is otherwise not chosen among, and for a
// continuation, which otherwise keeps the candidate the previous Agent ran on.
func TestTierPickExcludeFamiliesOnASingleCandidateAndAKeptOne(t *testing.T) {
	s, _, _ := quotaRoutingService(t)
	ctx := context.Background()
	putTierProfilesL3(t, s, "economy", map[string]ModelTier{
		"one":     {Launcher: "claude", Model: "m0", Candidates: []TierCandidate{{Launcher: "claude", Model: "m0"}}},
		"ordered": policyTier(CandidatePolicyOrdered),
	}, nil)
	keep := &TierKeep{Prev: TaskDispatch{Tier: "ordered", Candidate: 0, Launcher: "claude", Model: "m0"}}
	for _, mode := range []string{quotaroute.ModeOff, quotaroute.ModeShadow, quotaroute.ModeOn} {
		setQuotaRoutingMode(s, mode)
		if pick, err := s.PickTierCandidate(ctx, "one", TierFacts{Machine: "server", ExcludeFamilies: []string{"claude"}}); err == nil {
			t.Fatalf("%s: the only candidate's family is excluded and the pick ran on %q", mode, pick.Tier.Launcher)
		}
		if pick := mustPick(t, s, "one", TierFacts{ExcludeFamilies: []string{"gpt"}}); pick.Candidate != 0 || pick.Tier.Launcher != "claude" {
			t.Fatalf("%s: another family excluded: candidate %d on %q", mode, pick.Candidate, pick.Tier.Launcher)
		}
		if pick := mustPick(t, s, "one", TierFacts{}); pick.Candidate != 0 || pick.Tier.Launcher != "claude" {
			t.Fatalf("%s: no family excluded: candidate %d on %q", mode, pick.Candidate, pick.Tier.Launcher)
		}

		kept := mustPick(t, s, "ordered", TierFacts{Keep: keep})
		if kept.Candidate != 0 || kept.Reason != DispatchKept {
			t.Fatalf("%s: fixture: a continuation should keep its candidate: %d (%s)", mode, kept.Candidate, kept.Reason)
		}
		moved := mustPick(t, s, "ordered", TierFacts{Keep: keep, ExcludeFamilies: []string{"claude"}})
		if moved.Candidate != 1 || moved.Tier.Launcher != "codex" || moved.Reason == DispatchKept {
			t.Fatalf("%s: a continuation kept a candidate of an excluded family: %d on %q (%s)", mode, moved.Candidate, moved.Tier.Launcher, moved.Reason)
		}
	}
}

// A document speaks for a launcher only when its source is the launcher's own or its gateway pool's. A source with no
// name and a launcher with no gateway pool are not a match: the document is not believed.
func TestQuotaRoutingIgnoresADocumentOfAnUnnamedSource(t *testing.T) {
	s, d, _ := quotaRoutingService(t, quotaDoc("", "elsewhere", hotCodexPool()))
	setQuotaRoutingMode(s, quotaroute.ModeShadow)
	pick := mustPick(t, s, "pace", TierFacts{})
	if r := pick.routing; r == nil || len(r.Candidates) != 2 || r.Candidates[1].Source == quotaSourceDocument || r.Candidates[1].Pool == "codex-main" {
		t.Fatalf("a document from an unnamed source bound elsewhere was applied: %+v", pick.routing)
	}
	d.docs = []devices.UsageQuotaDocument{quotaDoc("named", "elsewhere", hotCodexPool())}
	if r := mustPick(t, s, "pace", TierFacts{}).routing; r == nil || r.Candidates[1].Source == quotaSourceDocument {
		t.Fatalf("a document from a source bound elsewhere was applied: %+v", r)
	}
	d.docs = []devices.UsageQuotaDocument{quotaDoc("named", "codex", hotCodexPool())}
	if r := mustPick(t, s, "pace", TierFacts{}).routing; r == nil || r.Candidates[1].Source != quotaSourceDocument || r.Candidates[1].Pool != "codex-main" {
		t.Fatalf("a document from the launcher's own source was not applied: %+v", r)
	}
}

// A usage window that reads past the end of its scale is used up, as the earlier headroom takes it; one below zero is
// unused; one that is no number is not read at all.
func TestQuotaDerivedPoolReadsOutOfScaleUse(t *testing.T) {
	now := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	p := quotaroute.DefaultParams()
	reset := now.Add(84 * time.Hour)
	score := func(used float64) quotaroute.PoolScore {
		acct := proto.UsageAccount{ID: "a", Provider: "alpha", SampledAt: now, Windows: []proto.UsageWindow{
			{Label: "7d", WindowMinutes: 10080, UsedPercent: used, ResetsAt: &reset}}}
		pool, _ := derivedQuotaPool(headroomSelection{accounts: []proto.UsageAccount{acct}, provider: "alpha"}, now, p)
		return quotaroute.ScorePool(pool, quotaroute.NewQuery(now, "", "", p).MatchedBy(matchEveryModelBucket))
	}
	if s := score(130); s.State() != quotaroute.StateBlocked || s.Unknown() {
		t.Errorf("130 percent used: %s unknown %v, want blocked", s.State(), s.Unknown())
	}
	if s := score(-5); s.State() != quotaroute.StateOK || s.Unknown() {
		t.Errorf("below zero: %s unknown %v, want an unused window", s.State(), s.Unknown())
	}
	if s := score(math.NaN()); !s.Unknown() || s.State() == quotaroute.StateBlocked {
		t.Errorf("no number: %s unknown %v, want no reading", s.State(), s.Unknown())
	}
}

func TestQuotaRoutingAllowsCodexWithCreditsAt100Percent(t *testing.T) {
	now := time.Now().UTC()
	weekReset := now.Add(48 * time.Hour)

	run := func(used float64, creditsAvailable bool) TierPick {
		s, f := pickerServiceL2(t, map[string]ModelTier{
			"exec": {
				QuotaClass: quotaroute.ClassExecution,
				Candidates: []TierCandidate{{Launcher: "codex"}, {Launcher: "codex-b"}},
			},
		})
		f.launcherList = append(f.launcherList,
			proto.Launcher{Name: "codex", Agent: "codex", QuotaScope: "codex:home-a"},
			proto.Launcher{Name: "codex-b", Agent: "codex", QuotaScope: "codex:home-b"},
		)
		d := newFleetDevsT5()
		d.add("server", "server")
		d.accounts = []proto.UsageAccount{
			{
				ID: "codex-a", Provider: "codex", Name: "Codex Pro", Plan: "pro", Local: true,
				Origin: "server/source/home-a", CreditsAvailable: creditsAvailable, SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: used, ResetsAt: &weekReset}},
			},
			{
				ID: "codex-b", Provider: "codex", Name: "Codex Pro", Plan: "pro", Local: true,
				Origin: "server/source/home-b", CreditsAvailable: false, SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: used, ResetsAt: &weekReset}},
			},
		}
		f.setDevsT5(d)
		setQuotaRoutingMode(s, quotaroute.ModeOn)
		pick, err := s.PickTierCandidate(t.Context(), "exec", TierFacts{Machine: "server", TaskDispatch: true})
		if err != nil {
			t.Fatalf("PickTierCandidate(used=%g, credits=%v): %v", used, creditsAvailable, err)
		}
		return pick
	}

	allowed := run(100, true)
	if allowed.QuotaBlocked || allowed.Tier.Launcher != "codex" || allowed.routing == nil || allowed.routing.Index != 0 || allowed.routing.Candidates[0].State != quotaroute.StateHot {
		t.Fatalf("credit-backed codex at 100%% should be routed as hot and not blocked: pick=%+v routing=%+v", allowed, allowed.routing)
	}

	blocked100 := run(100, false)
	if !blocked100.QuotaBlocked || blocked100.QuotaNote == "" {
		t.Fatalf("plain 100%% codex accounts should still be hard-blocked: pick=%+v", blocked100)
	}

	// Past the 90% protection line (below 100%), plain accounts still wait under quota routing while credit-backed accounts run.
	blocked95 := run(95, false)
	if !blocked95.QuotaBlocked || blocked95.routing == nil || blocked95.routing.Reason != quotaroute.RankWait {
		t.Fatalf("plain 95%% codex accounts should wait under quota routing: pick=%+v routing=%+v", blocked95, blocked95.routing)
	}
}
