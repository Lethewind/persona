package quotaroute

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)

const (
	week  = 7 * 24 * 60
	fiveH = 5 * 60
)

func in(d time.Duration) *time.Time { t := now.Add(d); return &t }

func query(model string) Query {
	return Query{now: now, model: model, class: ClassExecution, params: DefaultParams()}
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.011 }

// win is a window of minutes with used percent and the given share of its time left.
func win(minutes int, used, left float64) Window {
	return Window{windowMinutes: minutes, usedPercent: used, resetsAt: in(time.Duration(left * float64(minutes) * float64(time.Minute)))}
}

func bucket(id string, windows ...Window) AccountBucket {
	return AccountBucket{id: id, schedulable: true, windows: windows}
}

func TestWindowPull(t *testing.T) {
	p := DefaultParams()
	for _, c := range []struct {
		name string
		w    Window
		pull float64
	}{
		{"on pace: half the time left, half the allowance left", win(week, 45, 0.5), 1},
		{"underburn: most of the allowance left", win(week, 9, 0.5), 1.8},
		{"overburn: little of the allowance left", win(week, 72, 0.5), 0.4},
		{"short window uses its own reserve", win(fiveH, 42.5, 0.5), 1},
		{"a long window about to reset is floored at 1/28 of its time", win(week, 45, 0.001), 4},
		{"a short window about to reset is floored at a tenth of its time", win(fiveH, 80.75, 0.01), 0.5},
		{"the pull is capped", win(week, 0, 0.1), 4},
		{"not started: nothing used and no reset time", Window{windowMinutes: week}, 1},
		{"the source's protection line replaces the reserve", Window{windowMinutes: week, usedPercent: 30, resetsAt: in(84 * time.Hour), protectPercent: ptr(60.0)}, 1},
	} {
		s, ok := ScoreWindow(c.w, now, p)
		if !ok || !near(s.pull, c.pull) {
			t.Errorf("%s: pull = %v (ok %v), want %v", c.name, s.pull, ok, c.pull)
		}
	}
	for name, w := range map[string]Window{
		"no length":                    {usedPercent: 10, resetsAt: in(time.Hour)},
		"use reported, no reset time":  {windowMinutes: week, usedPercent: 10},
		"the reset has passed":         {windowMinutes: week, usedPercent: 10, resetsAt: in(-time.Minute)},
		"the reset is beyond a window": {windowMinutes: fiveH, usedPercent: 10, resetsAt: in(6 * time.Hour)},
	} {
		if _, ok := ScoreWindow(w, now, p); ok {
			t.Errorf("%s: judged, want not", name)
		}
	}
}

func TestWindowCoolAndState(t *testing.T) {
	p := DefaultParams()
	for _, c := range []struct {
		used, cool   float64
		hot, blocked bool
	}{
		{0, 1, false, false},
		{70, 1, false, false},
		{77.5, 0.8, false, false},
		{85, 0.2, false, false},
		{85.5, 0.2, true, false},
		{89.9, 0.2, true, false},
		{90, 0.2, true, true}, // the weekly reserve line
		{100, 0.2, true, true},
	} {
		s, ok := ScoreWindow(win(week, c.used, 0.5), now, p)
		if !ok || !near(s.cool, c.cool) || s.hot != c.hot || s.blocked != c.blocked {
			t.Errorf("used %v: cool %v hot %v blocked %v, want %v %v %v", c.used, s.cool, s.hot, s.blocked, c.cool, c.hot, c.blocked)
		}
	}
	if s, _ := ScoreWindow(win(fiveH, 85, 0.5), now, p); !s.blocked {
		t.Error("a short window at 85 is at its reserve line: want blocked")
	}
	if s, _ := ScoreWindow(Window{windowMinutes: week, usedPercent: 50, resetsAt: in(time.Hour), protectPercent: ptr(50.0)}, now, p); !s.blocked {
		t.Error("used at the source's protection line: want blocked")
	}
}

func TestWindowDisplayValues(t *testing.T) {
	d, ok := ScoreWindow(Window{windowMinutes: week, usedPercent: 30, resetsAt: in(60 * time.Hour)}, now, DefaultParams())
	// 60 of 90 points left to the line over 2.5 days, spread over the 3 days they touch.
	if !ok || d.RemainingPct() != 70 || *d.RemainingDays() != 2.5 || *d.DailyTargetPct() != 20 {
		t.Errorf("display values = %v %v %v, want 70 2.5 20", d.RemainingPct(), d.RemainingDays(), d.DailyTargetPct())
	}
	last, _ := ScoreWindow(Window{windowMinutes: week, usedPercent: 80, resetsAt: in(6 * time.Hour)}, now, DefaultParams())
	if *last.DailyTargetPct() != 10 {
		t.Errorf("under a day left: daily target = %v, want the whole 10 points", *last.DailyTargetPct())
	}
	if d, ok := ScoreWindow(Window{windowMinutes: week, usedPercent: 0}, now, DefaultParams()); !ok || d.RemainingDays() != nil || d.DailyTargetPct() != nil || d.RemainingPct() != 100 {
		t.Errorf("no reset time: %+v", d)
	}
}

func TestBucketScore(t *testing.T) {
	for _, c := range []struct {
		name    string
		b       AccountBucket
		state   string
		r       float64
		reasons string
	}{
		{"one window on pace", bucket("a", win(week, 45, 0.5)), StateOK, 25, "on_pace"},
		{"one window behind pace", bucket("a", win(week, 9, 0.5)), StateOK, 45, "underburn"},
		{"one window far behind pace reaches an unlimited pool's score", bucket("a", win(week, 0, 1/2.4)), StateOK, 60, "underburn"},
		{"one window ahead of pace is hot", bucket("a", win(week, 72, 0.5)), StateHot, 9.86, "overburn,hot"},
		{"long behind pace, short on pace", bucket("a", win(week, 9, 0.5), win(fiveH, 42.5, 0.5)), StateOK, 45, "underburn"},
		{"a short window with room does not raise the score", bucket("a", win(week, 45, 0.5), win(fiveH, 0, 0.5)), StateOK, 25, "on_pace"},
		{"a short window burning fast scales it down", bucket("a", win(week, 45, 0.5), win(fiveH, 59.5, 0.5)), StateOK, 15, "on_pace"},
		{"a short window under half pace is hot", bucket("a", win(week, 45, 0.5), win(fiveH, 68, 0.5)), StateHot, 10, "on_pace,hot"},
		{"the coolest window weighs on the score", bucket("a", win(week, 9, 0.5), win(fiveH, 77.5, 0.05)), StateOK, 31.76, "underburn"},
		{"a window past 85 is hot", bucket("a", win(week, 86, 0.02)), StateHot, 6.22, "underburn,hot"},
		{"a window at its line blocks", bucket("a", win(week, 20, 0.5), win(fiveH, 85, 0.5)), StateBlocked, 0, "protect_line"},
		{"no window: unknown at the bottom score", bucket("a"), StateOK, 0, ""},
		{"only an unreadable window: unknown", bucket("a", Window{windowMinutes: week, usedPercent: 40}), StateOK, 0, ""},
		{"not schedulable", AccountBucket{id: "a", windows: []Window{win(week, 9, 0.5)}}, StateBlocked, 0, "unschedulable"},
		{"cooling down", AccountBucket{id: "a", schedulable: true, cooldownUntil: in(time.Hour), windows: []Window{win(week, 9, 0.5)}}, StateBlocked, 0, "cooldown"},
		{"a cooldown that ended", AccountBucket{id: "a", schedulable: true, cooldownUntil: in(-time.Hour), windows: []Window{win(week, 45, 0.5)}}, StateOK, 25, "on_pace"},
		{"the source's score lowers the hub's", AccountBucket{id: "a", schedulable: true, routingScore: ptr(12.0), windows: []Window{win(week, 9, 0.5)}}, StateOK, 12, "underburn"},
		{"the source's score never raises the hub's", AccountBucket{id: "a", schedulable: true, routingScore: ptr(99.0), windows: []Window{win(week, 45, 0.5)}}, StateOK, 25, "on_pace"},
	} {
		s := ScoreBucket(c.b, query("m"))
		if s.state != c.state || !near(s.r, c.r) || strings.Join(s.reasons, ",") != c.reasons {
			t.Errorf("%s: %s R=%v %v, want %s R=%v [%s]", c.name, s.state, s.r, s.reasons, c.state, c.r, c.reasons)
		}
	}
	unknown := ScoreBucket(bucket("a"), query("m"))
	if !unknown.unknown {
		t.Error("a bucket with no window: want unknown")
	}
	stale := query("m")
	stale.stale = true
	if s := ScoreBucket(bucket("a", win(week, 95, 0.5)), stale); s.state != StateOK || !s.unknown || s.r != 0 || !slices.Equal(s.reasons, []string{ReasonStale}) {
		t.Errorf("stale: %+v, want unknown at 0", s)
	}
	blocked := ScoreBucket(bucket("a", win(week, 95, 0.5), win(fiveH, 90, 0.5)), query("m"))
	if blocked.recoversAt == nil || !blocked.recoversAt.Equal(now.Add(84*time.Hour)) {
		t.Errorf("both windows past their line: recovers at %v, want the later reset", blocked.recoversAt)
	}
}

// The three ways a model bucket relates to its account's windows. Exclusive is only ever what the source declared.
func TestModelBucketSemantics(t *testing.T) {
	account := func(accountUsed, modelUsed float64, exclusive bool) AccountBucket {
		return AccountBucket{id: "a", schedulable: true,
			windows:      []Window{win(week, accountUsed, 0.5), win(fiveH, 10, 0.5)},
			modelBuckets: []ModelBucket{{id: "special", models: []string{"special-*"}, exclusive: exclusive, windows: []Window{win(week, modelUsed, 0.5)}}}}
	}
	state := func(b AccountBucket, model string) string { return ScoreBucket(b, query(model)).state }

	// exclusive: the model bucket replaces the account's weekly window for its models.
	b := account(95, 0, true)
	if got := state(b, "special-large"); got != StateOK {
		t.Errorf("exclusive, account week past its line, model bucket empty: matching model %s, want ok", got)
	}
	if got := state(b, "plain-large"); got != StateBlocked {
		t.Errorf("exclusive, account week past its line: other model %s, want blocked", got)
	}

	// not exclusive: use counts against both, so the account's line holds the matching model back too.
	b = account(90, 0, false)
	if got := state(b, "special-large"); got != StateBlocked {
		t.Errorf("not exclusive, account week at its line, model bucket empty: matching model %s, want blocked", got)
	}

	// not exclusive: a full model bucket holds back its own models only.
	b = account(40, 90, false)
	if got := state(b, "special-large"); got != StateBlocked {
		t.Errorf("not exclusive, model bucket at its line: matching model %s, want blocked", got)
	}
	if got := state(b, "plain-large"); got != StateOK {
		t.Errorf("not exclusive, model bucket at its line, account week at 40: other model %s, want ok", got)
	}

	// An exclusive bucket replaces only the window of its own length: the account's short window still applies.
	b = account(95, 0, true)
	b.windows[1] = win(fiveH, 85, 0.5)
	if got := state(b, "special-large"); got != StateBlocked {
		t.Errorf("exclusive weekly bucket, account 5h at its line: matching model %s, want blocked", got)
	}
	// Without a model no model bucket can be matched.
	if windows, _ := ApplicableWindows(account(40, 90, false), query("")); len(windows) != 2 {
		t.Errorf("no model: %d windows apply, want the account's 2", len(windows))
	}
	// A document that does not say exclusive is not exclusive.
	snap, ok := Parse([]byte(`{"schema":"quota/1","pools":[{"id":"p","provider":"x","pool_kind":"metered","account_buckets":[
		{"id":"a","model_buckets":[{"id":"m","models":["special-*"],"windows":[{"window_minutes":10080,"used_percent":0}]}]}]}]}`), now)
	if !ok || snap.pools[0].accountBuckets[0].modelBuckets[0].exclusive {
		t.Errorf("exclusive left out: %+v, want false", snap)
	}
}

func TestRoutePolicies(t *testing.T) {
	pool := func(policy string) Pool {
		return Pool{id: "p", provider: "x", poolKind: KindMetered, routePolicy: policy, healthy: true, accountBuckets: []AccountBucket{
			bucket("behind", win(week, 9, 0.5)),  // ok, 45
			bucket("ahead", win(week, 72, 0.5)),  // hot, 9.86
			bucket("pace", win(week, 45, 0.5)),   // ok, 25
			bucket("gone", win(week, 100, 0.25)), // blocked
		}}
	}
	for _, c := range []struct {
		policy, sticky, bucket string
		state                  string
		r                      float64
	}{
		{PolicyBestBucket, "", "behind", StateOK, 45},
		{PolicyRoundRobin, "", "", StateHot, (45 + 9.86 + 25) / 3},
		{PolicySticky, "pace", "pace", StateOK, 25},
		{PolicySticky, "gone", "gone", StateBlocked, 0},
		{PolicySticky, "", "ahead", StateHot, 9.86}, // not bound: as unknown
		{PolicyUnknown, "", "ahead", StateHot, 9.86},
	} {
		q := query("m")
		q.sticky = c.sticky
		s := ScorePool(pool(c.policy), q)
		if s.state != c.state || !near(s.r, c.r) || s.bucket != c.bucket {
			t.Errorf("%s (sticky %q): %s R=%v bucket %q, want %s R=%v %q", c.policy, c.sticky, s.state, s.r, s.bucket, c.state, c.r, c.bucket)
		}
	}
	// Every bucket blocked: the pool is, and it recovers with the first of them.
	all := Pool{id: "p", poolKind: KindMetered, routePolicy: PolicyBestBucket, healthy: true, accountBuckets: []AccountBucket{
		bucket("a", win(week, 95, 0.5)), bucket("b", win(week, 95, 0.25))}}
	s := ScorePool(all, query("m"))
	if s.state != StateBlocked || !s.protectOnly || s.recoversAt == nil || !s.recoversAt.Equal(now.Add(42*time.Hour)) {
		t.Errorf("all blocked: %+v", s)
	}
	all.accountBuckets[0].schedulable = false
	if s := ScorePool(all, query("m")); s.protectOnly {
		t.Error("a bucket the source does not schedule is not held by a protection line alone")
	}
	// One ok bucket under the unknown policy with an exhausted sibling: the pool is not blocked.
	mixed := Pool{id: "p", poolKind: KindMetered, routePolicy: PolicyUnknown, healthy: true, accountBuckets: []AccountBucket{
		bucket("gone", win(week, 100, 0.5)), bucket("pace", win(week, 45, 0.5))}}
	if s := ScorePool(mixed, query("m")); s.state != StateOK || s.r != 25 {
		t.Errorf("unknown policy with one exhausted bucket: %s R=%v, want ok 25", s.state, s.r)
	}
	unhealthy := pool(PolicyBestBucket)
	unhealthy.healthy = false
	if s := ScorePool(unhealthy, query("m")); s.state != StateBlocked || !slices.Equal(s.reasons, []string{ReasonUnhealthy}) {
		t.Errorf("unhealthy: %+v", s)
	}
	capped := pool(PolicyBestBucket)
	capped.routingScore = ptr(30.0)
	if s := ScorePool(capped, query("m")); s.r != 30 {
		t.Errorf("the pool's own score caps the hub's: R=%v, want 30", s.r)
	}
	if s := ScorePool(Pool{id: "p", poolKind: KindPrepaid, healthy: true}, query("m")); s.state != StateOK || !s.unknown || s.r != 0 || s.autoEligible {
		t.Errorf("a prepaid pool with no bucket: %+v, want unknown at 0", s)
	}
}

func TestUnlimitedPool(t *testing.T) {
	pool := Pool{id: "flat", provider: "x", poolKind: KindUnlimited, healthy: true}
	exec := ScorePool(pool, query("m"))
	if exec.state != StateOK || exec.r != 60 || !exec.autoEligible {
		t.Errorf("execution: %+v, want ok 60 and eligible", exec)
	}
	judge := query("m")
	judge.class = ClassJudgment
	if s := ScorePool(pool, judge); s.r != 10 {
		t.Errorf("judgment: R=%v, want 10", s.r)
	}
	// Above an even pace, below a bucket far enough behind its pace.
	p := DefaultParams()
	if pace, behind := 25.0, ScoreBucket(bucket("a", win(week, 0, 0.4)), query("m")).r; !(pace < exec.r && exec.r < behind) {
		t.Errorf("unlimited %v should sit between pace %v and underburn %v", exec.r, pace, behind)
	}
	if Total(30, exec.r, p) >= Total(30, 25, p) {
		t.Error("an unlimited pool should cost less than a bucket on pace at the same efficiency")
	}
	stale := query("m")
	stale.stale = true
	if s := ScorePool(pool, stale); s.r != 0 || !s.unknown || s.autoEligible || !slices.Equal(s.reasons, []string{ReasonStale}) {
		t.Errorf("stale: %+v, want 0, unknown and not eligible", s)
	}
	pool.healthy = false
	if s := ScorePool(pool, query("m")); s.state != StateBlocked || s.autoEligible {
		t.Errorf("unhealthy: %+v, want blocked", s)
	}
	pool.healthy = true
	pool.accountBuckets = []AccountBucket{{id: "a", cooldownUntil: in(time.Hour), schedulable: true}}
	if s := ScorePool(pool, query("m")); s.state != StateBlocked {
		t.Errorf("its only account cooling down: %s, want blocked", s.state)
	}
	pool.routingScore = ptr(40.0)
	pool.accountBuckets = nil
	if s := ScorePool(pool, query("m")); s.r != 40 {
		t.Errorf("the source's score lowers an unlimited pool's: R=%v, want 40", s.r)
	}
}

func TestSnapshotStale(t *testing.T) {
	for _, c := range []struct {
		ttl, age time.Duration
		stale    bool
	}{
		{5 * time.Minute, 14 * time.Minute, false}, // twice the ttl is 10 minutes, but never under 15
		{5 * time.Minute, 16 * time.Minute, true},
		{time.Hour, 119 * time.Minute, false},
		{time.Hour, 121 * time.Minute, true},
	} {
		s := Snapshot{sampledAt: now.Add(-c.age), ttl: c.ttl}
		if s.Stale(now) != c.stale {
			t.Errorf("ttl %v age %v: stale %v, want %v", c.ttl, c.age, !c.stale, c.stale)
		}
	}
}

func TestParseGuardrailModels(t *testing.T) {
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","model_guardrails":[
		{"id":"missing","provider":"example","mode":"hard_pool"},
		{"id":"empty","provider":"example","mode":"soft_tiered","models":[]},
		{"id":"invalid","provider":"example","mode":"soft_tiered","models":[null,42,""," bad"]},
		{"id":"scalar","provider":"example","mode":"soft_tiered","models":"family-*"},
		{"id":"null","provider":"example","mode":"soft_tiered","models":null},
		{"provider":"example","mode":"hard_pool","models":["*"]},
		{"id":"no-provider","mode":"hard_pool","models":["*"]},
		{"id":"no-mode","provider":"example","models":["*"]},
		{"id":"bad-percent","provider":"example","mode":"hard_pool","models":["*"],"observed_percent":101},
		{"id":"scoped","provider":"example","mode":"hard_pool","level":"blocked","models":[false,"family-*",{},"family-*","variant-?"]},
		{"id":"scoped","provider":"example","mode":"hard_pool","level":"blocked","models":["*"]}
	]}`)
	gs := snap.ModelGuardrails()
	if len(gs) != 1 || gs[0].ID() != "scoped" || len(snap.Guardrails()) != 0 {
		t.Fatalf("unexpected guardrails after filtering invalid scopes: %+v", gs)
	}
	globs := gs[0].Models()
	if !slices.Equal(globs, []string{"family-*", "variant-?"}) {
		t.Fatalf("model globs = %v", globs)
	}
	globs[0] = "*"
	if gs[0].Models()[0] != "family-*" {
		t.Fatal("Models exposed the guardrail's slice")
	}
	q := query("other").WithModelGuardrails(gs)
	gs[0].models[0] = "*"
	if snap.ModelGuardrails()[0].Models()[0] != "family-*" {
		t.Fatal("ModelGuardrails exposed the snapshot's model globs")
	}
	if _, ok := ScorePool(guardrailPool("shared"), q).Guardrail(); ok {
		t.Fatal("WithModelGuardrails retained the caller's slice")
	}
}

func TestModelGuardrailLimitsAreIndependent(t *testing.T) {
	var globs, rules []string
	for i := 0; i <= PoolModelsMost; i++ {
		globs = append(globs, fmt.Sprintf(`"family-%d"`, i))
	}
	for i := 0; i <= GuardrailsMost; i++ {
		rules = append(rules, fmt.Sprintf(`{"id":"g%d","provider":"example","mode":"hard_pool","models":[%s]}`, i, strings.Join(globs, ",")))
	}
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","guardrails":[`+minimalGuardrail("g0")+`],"model_guardrails":[`+strings.Join(rules, ",")+`]}`)
	gs := snap.ModelGuardrails()
	if len(gs) != GuardrailsMost || gs[0].ID() != "g0" || len(gs[0].Models()) != PoolModelsMost || len(snap.Guardrails()) != 1 {
		t.Fatalf("unexpected guardrail limits or shared IDs: %d model rules, %d provider rules", len(gs), len(snap.Guardrails()))
	}
}

func TestAttachedGuardrailIgnoresModelScope(t *testing.T) {
	snap := parseGuardrailDoc(t, `{"schema":"quota/1","pools":[
		{"id":"shared","provider":"example","pool_kind":"unlimited",
		 "guardrail":{"mode":"hard_pool","level":"blocked","models":["large-*"]}}
	]}`)
	pool := snap.Pools()[0]
	if g, ok := pool.Guardrail(); !ok || len(g.Models()) != 0 {
		t.Fatalf("expected an attached guardrail without model globs, got %+v", g)
	}
	for _, model := range []string{"large-one", "other", ""} {
		if got := ScorePool(pool, query(model)); got.State() != StateBlocked {
			t.Errorf("model %q escaped the attached pool limit", model)
		}
	}
}

func TestParse(t *testing.T) {
	for name, raw := range map[string]string{
		"empty": ``, "not JSON": `{`, "an array": `[]`, "no schema": `{"pools":[]}`, "another schema": `{"schema":"quota/2","pools":[]}`,
	} {
		if _, ok := Parse([]byte(raw), now); ok {
			t.Errorf("%s: accepted", name)
		}
	}
	doc := `{"schema":"quota/1","sampled_at":"2026-03-02T11:58:00Z","ttl_seconds":5,"pools":[
	  {"id":"main","provider":"alpha","pool_kind":"metered","route_policy":"best_bucket","launchers":["one","one",""," two",7,"three"],
	   "models":["m-*"],"max_concurrency":4,"routing_score":80,
	   "account_buckets":[
	     {"id":"a1","account_id":"acct","plan":"pro","schedulable":false,"cooldown_until":"2026-03-02T13:00:00Z","routing_score":50,
	      "windows":[{"window_minutes":300,"used_percent":40,"resets_at":"2026-03-02T14:00:00Z","protect_percent":70,
	                  "remaining_pct":1,"remaining_days":1,"daily_target_pct":1},
	                 {"window_minutes":0,"used_percent":1},{"window_minutes":300},{"window_minutes":300,"used_percent":101},
	                 {"window_minutes":300,"used_percent":"x"},{"window_minutes":1.5,"used_percent":1},
	                 {"window_minutes":300,"used_percent":1,"protect_percent":120},"nope"],
	      "model_buckets":[{"id":"mb","models":["m-large*"],"exclusive":true,"windows":[{"window_minutes":10080,"used_percent":3}]},
	                       {"id":"mb","models":["dup"]},{"id":"none","models":[]},{"id":"Bad Id","models":["x"]},
	                       {"id":"over","models":["x"],"routing_score":-1}]},
	     {"id":"a1"},
	     {"id":"A2"},
	     {"id":"a3","routing_score":150},
	     {"id":"a4"},
	     42]},
	  {"id":"main","provider":"alpha","pool_kind":"metered"},
	  {"id":"flat","provider":"beta","pool_kind":"unlimited","healthy":false},
	  {"id":"nokind","provider":"alpha"},
	  {"id":"badkind","provider":"alpha","pool_kind":"free"},
	  {"id":"badpolicy","provider":"alpha","pool_kind":"metered","route_policy":"random"},
	  {"id":"badprovider","provider":"Alpha Inc","pool_kind":"metered"},
	  {"id":"badconc","provider":"alpha","pool_kind":"metered","max_concurrency":0},
	  {"id":"badscore","provider":"alpha","pool_kind":"metered","routing_score":101},
	  {"provider":"alpha","pool_kind":"metered"},
	  "nope", null
	]}`
	snap, ok := Parse([]byte(doc), now)
	if !ok {
		t.Fatal("not accepted")
	}
	if snap.ttl != time.Minute || !snap.sampledAt.Equal(now.Add(-2*time.Minute)) {
		t.Errorf("ttl %v sampled %v, want the ttl raised to 60s and the document's sample time", snap.ttl, snap.sampledAt)
	}
	var ids []string
	for _, p := range snap.pools {
		ids = append(ids, p.id)
	}
	if !slices.Equal(ids, []string{"main", "flat"}) {
		t.Fatalf("pools %v, want main and flat only", ids)
	}
	main, flat := snap.pools[0], snap.pools[1]
	if flat.healthy || flat.routePolicy != PolicyUnknown || !main.healthy || main.routePolicy != PolicyBestBucket {
		t.Errorf("defaults: main %+v flat %+v", main, flat)
	}
	if !slices.Equal(main.launchers, []string{"one", "three"}) || *main.maxConcurrency != 4 || *main.routingScore != 80 {
		t.Errorf("main: %+v", main)
	}
	var buckets []string
	for _, b := range main.accountBuckets {
		buckets = append(buckets, b.id)
	}
	if !slices.Equal(buckets, []string{"a1", "a4"}) {
		t.Fatalf("account buckets %v, want a1 and a4", buckets)
	}
	a1, a4 := main.accountBuckets[0], main.accountBuckets[1]
	if a1.schedulable || !a4.schedulable || a1.cooldownUntil == nil || *a1.routingScore != 50 || a1.accountID != "acct" {
		t.Errorf("a1 %+v a4 %+v", a1, a4)
	}
	if len(a1.windows) != 1 || a1.windows[0].windowMinutes != 300 || *a1.windows[0].protectPercent != 70 {
		t.Errorf("a1 windows %+v, want the one valid window", a1.windows)
	}
	if len(a1.modelBuckets) != 1 || !a1.modelBuckets[0].exclusive || len(a1.modelBuckets[0].windows) != 1 {
		t.Errorf("a1 model buckets %+v, want mb only", a1.modelBuckets)
	}
	if !main.Serves("one", "m-large-2") || main.Serves("one", "other") || main.Serves("two", "m-1") || !main.Serves("three", "M-1") {
		t.Error("Serves: launchers and model globs")
	}

	// A sample time in the future, or none, counts as the read time; a long ttl is cut.
	late, _ := Parse([]byte(`{"schema":"quota/1","sampled_at":"2027-01-01T00:00:00Z","ttl_seconds":99999,"pools":[]}`), now)
	if !late.sampledAt.Equal(now) || late.ttl != time.Hour {
		t.Errorf("future sample: %v ttl %v", late.sampledAt, late.ttl)
	}
	if plain, _ := Parse([]byte(`{"schema":"quota/1"}`), now); !plain.sampledAt.Equal(now) || plain.ttl != 5*time.Minute || len(plain.pools) != 0 {
		t.Errorf("bare document: %+v", plain)
	}
}

func TestParseLimits(t *testing.T) {
	list := func(n int, item func(i int) string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = item(i)
		}
		return "[" + strings.Join(parts, ",") + "]"
	}
	quoted := func(prefix string) func(int) string {
		return func(i int) string { return fmt.Sprintf("%q", fmt.Sprintf("%s%d", prefix, i)) }
	}
	window := func(i int) string { return fmt.Sprintf(`{"window_minutes":%d,"used_percent":1}`, i+1) }
	modelBucket := func(i int) string {
		return fmt.Sprintf(`{"id":"mb%d","models":%s,"windows":%s}`, i, list(BucketModelsMost+3, quoted("g")), list(WindowsMost+3, window))
	}
	accountBucket := func(i int) string {
		if i > 0 {
			return fmt.Sprintf(`{"id":"a%d"}`, i)
		}
		return fmt.Sprintf(`{"id":"a0","windows":%s,"model_buckets":%s}`, list(WindowsMost+3, window), list(ModelBucketsMost+3, modelBucket))
	}
	pool := func(i int) string {
		if i > 0 {
			return fmt.Sprintf(`{"id":"p%d","provider":"x","pool_kind":"metered"}`, i)
		}
		return fmt.Sprintf(`{"id":"p0","provider":"x","pool_kind":"metered","launchers":%s,"models":%s,"account_buckets":%s}`,
			list(LaunchersMost+3, quoted("l")), list(PoolModelsMost+3, quoted("m")), list(AccountBucketsMost+3, accountBucket))
	}
	snap, ok := Parse([]byte(`{"schema":"quota/1","pools":`+list(PoolsMost+3, pool)+`}`), now)
	if !ok {
		t.Fatal("not accepted")
	}
	p := snap.pools[0]
	a := p.accountBuckets[0]
	got := []int{len(snap.pools), len(p.launchers), len(p.models), len(p.accountBuckets), len(a.windows), len(a.modelBuckets),
		len(a.modelBuckets[0].models), len(a.modelBuckets[0].windows)}
	want := []int{PoolsMost, LaunchersMost, PoolModelsMost, AccountBucketsMost, WindowsMost, ModelBucketsMost, BucketModelsMost, WindowsMost}
	if !slices.Equal(got, want) {
		t.Errorf("sizes %v, want %v", got, want)
	}
	if _, ok := Parse([]byte(`{"schema":"quota/1","pad":"`+strings.Repeat("x", BytesMost)+`"}`), now); ok {
		t.Error("a document over the size limit: accepted")
	}
}

func TestDerive(t *testing.T) {
	pool := Derive("alpha", []SourceAccount{
		{id: "one", plan: "pro", windows: []SourceWindow{
			{windowMinutes: week, usedPercent: 95, resetsAt: in(84 * time.Hour)},
			{windowMinutes: week, usedPercent: 0, resetsAt: in(84 * time.Hour), model: "special-*", exclusive: true},
			{windowMinutes: week, usedPercent: 10, resetsAt: in(84 * time.Hour), model: "shared-*"},
		}},
		{windows: []SourceWindow{{windowMinutes: fiveH, usedPercent: 42.5, resetsAt: in(150 * time.Minute)}}},
	})
	if pool.poolKind != KindMetered || pool.routePolicy != PolicyUnknown || !pool.healthy || pool.id != DerivedPoolID || len(pool.accountBuckets) != 2 {
		t.Fatalf("pool %+v", pool)
	}
	one, two := pool.accountBuckets[0], pool.accountBuckets[1]
	if one.id != "one" || len(one.windows) != 1 || len(one.modelBuckets) != 2 || !one.modelBuckets[0].exclusive || one.modelBuckets[1].exclusive {
		t.Errorf("first account %+v", one)
	}
	if two.id != "account-2" || !two.schedulable {
		t.Errorf("second account %+v", two)
	}
	for model, want := range map[string]string{"special-1": StateOK, "shared-1": StateBlocked, "other": StateBlocked} {
		if got := ScoreBucket(one, query(model)).state; got != want {
			t.Errorf("model %s on the first account: %s, want %s", model, got, want)
		}
	}
	// Unknown policy: the worst schedulable account stands for the pool.
	if s := ScorePool(pool, query("special-1")); s.state != StateOK || s.bucket != "account-2" || s.r != 25 {
		t.Errorf("pool for special-1: %+v", s)
	}
	if s := ScorePool(pool, query("other")); s.state != StateOK || s.bucket != "account-2" {
		t.Errorf("one exhausted account must not block the pool: %+v", s)
	}
}

func TestRank(t *testing.T) {
	p := DefaultParams()
	c := func(i int, e, r float64, s string) Candidate {
		return Candidate{index: i, usable: true, e: e, r: r, state: s}
	}
	u := func(i int, e float64) Candidate {
		return Candidate{index: i, usable: true, e: e, r: unknownScore, state: StateOK, unknown: true}
	}
	if got := NewCandidate(0, true, 30, UnreadScore(p, false)); !got.unknown || got.r != 0 {
		t.Errorf("NewCandidate did not carry the unknown reading: %+v", got)
	}
	if s := UnreadScore(p, true); !s.Unknown() || s.R() != 0 || !slices.Equal(s.Reasons(), []string{ReasonStale}) {
		t.Errorf("stale unread score: %+v", s)
	}
	if got := Total(30, 100, p); got != 30 {
		t.Errorf("Total at R=100: %v, want the efficiency alone", got)
	}
	if got := Total(30, 25, p); got != 75 {
		t.Errorf("Total at R=25: %v, want 30 × (1 + 2 × 0.75)", got)
	}
	for _, tc := range []struct {
		name   string
		cands  []Candidate
		class  string
		index  int
		reason string
	}{
		{"the lower total wins", []Candidate{c(0, 30, 25, StateOK), c(1, 30, 60, StateOK)}, ClassExecution, 1, RankChosen},
		{"efficiency can outweigh quota", []Candidate{c(0, 10, 25, StateOK), c(1, 30, 60, StateOK)}, ClassExecution, 0, RankChosen},
		{"an ok candidate before a hot one, whatever the totals", []Candidate{c(0, 5, 90, StateHot), c(1, 60, 5, StateOK)}, ClassExecution, 1, RankChosen},
		{"a known ok candidate before an unknown one, whatever the totals", []Candidate{u(0, 1), c(1, 1000, 10.2, StateOK)}, ClassExecution, 1, RankChosen},
		{"a known ok candidate at R=0 before an unknown one", []Candidate{u(0, 1), c(1, 1000, 0, StateOK)}, ClassExecution, 1, RankChosen},
		{"an unknown ok candidate before a hot one, whatever the totals", []Candidate{u(0, 1000), c(1, 1, 90, StateHot)}, ClassExecution, 0, RankChosen},
		{"all unknown: the efficiency cost decides", []Candidate{u(0, 30), u(1, 10)}, ClassExecution, 1, RankChosen},
		{"all unknown and level: the declared order decides", []Candidate{u(0, 30), u(1, 30)}, ClassExecution, 0, RankChosen},
		{"hot when nothing is ok", []Candidate{c(0, 30, 5, StateHot), c(1, 30, 9, StateHot), c(2, 30, 0, StateBlocked)}, ClassExecution, 1, RankChosen},
		{"within 3% the higher routing score wins", []Candidate{c(0, 30, 50, StateOK), c(1, 30.5, 51, StateOK)}, ClassExecution, 1, RankChosen},
		{"level candidates keep the declared order", []Candidate{c(0, 30, 25, StateOK), c(1, 30, 25, StateOK)}, ClassExecution, 0, RankChosen},
		{"beyond 3% the total decides", []Candidate{c(0, 30, 50, StateOK), c(1, 33, 55, StateOK)}, ClassExecution, 0, RankChosen},
		{"an unusable candidate is not ranked", []Candidate{{index: 0, e: 1, r: 100, state: StateOK}, c(1, 30, 25, StateOK)}, ClassExecution, 1, RankChosen},
		{"none usable", []Candidate{{index: 0, e: 1, r: 100, state: StateOK}}, ClassExecution, -1, RankUnavailable},
		{"all blocked: an execution tier waits", []Candidate{{index: 0, usable: true, e: 30, state: StateBlocked, protectOnly: true}}, ClassExecution, -1, RankWait},
		{"all blocked: a judgment tier falls back to one held by a protection line",
			[]Candidate{{index: 0, usable: true, e: 30, state: StateBlocked}, {index: 1, usable: true, e: 30, state: StateBlocked, protectOnly: true}}, ClassJudgment, 1, RankFallback},
		{"all blocked, none by a protection line alone: a judgment tier waits too",
			[]Candidate{{index: 0, usable: true, e: 30, state: StateBlocked}}, ClassJudgment, -1, RankWait},
	} {
		got := Rank(tc.cands, tc.class, p)
		if got.index != tc.index || got.reason != tc.reason {
			t.Errorf("%s: index %d (%s), want %d (%s); totals %v", tc.name, got.index, got.reason, tc.index, tc.reason, got.totals)
		}
	}
}

func TestQualityHold(t *testing.T) {
	p := DefaultParams()
	for _, c := range []struct {
		n    int
		fp   float64
		held bool
	}{{7, 0, false}, {8, 0.34, true}, {8, 0.35, false}, {40, 0.1, true}, {40, 0.9, false}} {
		if QualityHeld(c.n, c.fp, p) != c.held {
			t.Errorf("n=%d fp=%v: held %v, want %v", c.n, c.fp, !c.held, c.held)
		}
	}
	var book QualityBook
	if !book.Held("k", 8, 0.25, now, p) || !book.Held("k", 8, 0.25, now.Add(23*time.Hour), p) {
		t.Fatal("below the line: want a hold that lasts the day")
	}
	if !book.Peek("k", 8, 0.25, now.Add(23*time.Hour), p) {
		t.Error("Peek during the hold: want held")
	}
	after := now.Add(25 * time.Hour)
	if book.Peek("k", 8, 0.25, after, p) || book.Held("k", 8, 0.25, after, p) {
		t.Error("the hold ran out with nothing new measured: want the candidate tried again")
	}
	if !book.Held("k", 9, 0.22, after, p) || !book.Held("k", 9, 0.22, after.Add(23*time.Hour), p) {
		t.Error("a new sample still below the line: want a new hold")
	}
	if book.Held("k", 10, 0.4, after, p) || book.Held("other", 3, 0, now, p) {
		t.Error("above the line, or too few samples: want no hold")
	}
	if book.Peek("new", 8, 0, now, p) != true {
		t.Error("Peek on a record below the line with no hold yet: want held")
	}
}

func TestSettings(t *testing.T) {
	def := DefaultConfig()
	if def.Mode() != ModeShadow || !def.AutoIncludeUnlimited() || def.Params().lambda != 2 {
		t.Errorf("defaults: %+v", def)
	}
	if got := string(def.Document()); got != `{"mode":"shadow","lambda":2,"unlimited_execution_score":60,"unlimited_judgment_score":10,`+
		`"quality_min_samples":8,"quality_first_pass":0.35,"quality_hold_hours":24,"auto_include_unlimited":true}` {
		t.Errorf("default document: %s", got)
	}
	c, err := def.Edit([]byte(`{"mode":"on","lambda":1.5,"unlimited_execution_score":55,"unlimited_judgment_score":5,
		"quality_min_samples":12,"quality_first_pass":0.4,"quality_hold_hours":48,"auto_include_unlimited":false}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.mode != ModeOn || c.autoIncludeUnlimited || c.params.lambda != 1.5 || c.params.unlimitedExecution != 55 || c.params.unlimitedJudgment != 5 ||
		c.params.qualityMinSamples != 12 || c.params.qualityFirstPass != 0.4 || c.params.qualityHoldFor != 48*time.Hour {
		t.Errorf("edited: %+v", c)
	}
	// What a write stores reads back as the same configuration, and auto_include_unlimited false is not lost.
	if back, err := DefaultConfig().Edit(c.Document()); err != nil || back != c {
		t.Errorf("round trip: %+v %v", back, err)
	}
	// A sparse edit keeps every field it does not name.
	off, err := c.Edit([]byte(`{"mode":"off"}`))
	if err != nil || off.Mode() != ModeOff || off.params != c.params || off.autoIncludeUnlimited {
		t.Errorf("sparse edit: %+v %v", off, err)
	}
	if got := c.Changes(off); got != "mode: on → off" {
		t.Errorf("changes = %q", got)
	}
	if got := def.Changes(c); got != "mode: shadow → on; lambda: 2 → 1.5; unlimited_execution_score: 60 → 55; unlimited_judgment_score: 10 → 5; "+
		"quality_min_samples: 8 → 12; quality_first_pass: 0.35 → 0.4; quality_hold_hours: 24 → 48; auto_include_unlimited: true → false" {
		t.Errorf("changes = %q", got)
	}
	if same, err := def.Edit([]byte(`{}`)); err != nil || same != def || def.Changes(same) != "" {
		t.Errorf("an empty document keeps everything: %+v %v", same, err)
	}
	for _, bad := range []string{``, `[]`, `{"mode":"auto"}`, `{"lambda":-1}`, `{"lambda":11}`, `{"unlimited_execution_score":101}`,
		`{"quality_first_pass":2}`, `{"quality_min_samples":0}`, `{"quality_hold_hours":0}`, `{"surprise":1}`} {
		if got, err := c.Edit([]byte(bad)); err == nil || got != c {
			t.Errorf("%s: accepted, or the configuration changed: %+v", bad, got)
		}
	}
}

func TestMatchModel(t *testing.T) {
	for _, c := range []struct {
		glob, model string
		want        bool
	}{
		{"m-*", "m-large", true}, {"m-*", "M-Large", true}, {"m-?", "m-1", true}, {"m-?", "m-12", false}, {"*", "anything", true},
		{"*large*", "vendor/m-large-2", true}, {"m-large", "m-large-2", false}, {"a*b*c", "a-b-b-c", true}, {"a*b*c", "a-b-b", false},
		{"*", "", false}, {"", "m", false},
	} {
		if MatchModel([]string{c.glob}, c.model) != c.want {
			t.Errorf("%q against %q: %v, want %v", c.glob, c.model, !c.want, c.want)
		}
	}
}

// A pool that lists no model, or the glob "*", serves every model and a launcher's default one (no model named); a
// pool that names its models serves only a model that is stated and matches. A launcher it does not list is never
// served.
func TestPoolServes(t *testing.T) {
	snap, ok := Parse([]byte(`{"schema":"quota/1","pools":[
		{"id":"every","provider":"p","pool_kind":"unlimited","launchers":["a"],"models":["*"]},
		{"id":"unnamed","provider":"p","pool_kind":"unlimited","launchers":["a"]},
		{"id":"named","provider":"p","pool_kind":"unlimited","launchers":["a"],"models":["big-*"]},
		{"id":"mixed","provider":"p","pool_kind":"unlimited","launchers":["a"],"models":["big-*","*"]}]}`), now)
	if !ok || len(snap.Pools()) != 4 {
		t.Fatalf("fixture: %+v %v", snap, ok)
	}
	want := map[string]map[string]bool{
		"every":   {"": true, "big-1": true, "small": true},
		"unnamed": {"": true, "big-1": true, "small": true},
		"named":   {"": false, "big-1": true, "BIG-2": true, "small": false},
		"mixed":   {"": true, "big-1": true, "small": true},
	}
	for _, pool := range snap.Pools() {
		for model, serves := range want[pool.ID()] {
			if got := pool.Serves("a", model); got != serves {
				t.Errorf("pool %s, model %q: serves %v, want %v", pool.ID(), model, got, serves)
			}
			if pool.Serves("b", model) {
				t.Errorf("pool %s serves a launcher it does not list", pool.ID())
			}
		}
	}
}

// A ttl far out of range is brought into it before it becomes a duration, a model bucket with no valid window is
// left out and takes no place among the sixteen, and a window whose use is no percentage is not judged.
func TestParseAndScoreHardening(t *testing.T) {
	for body, want := range map[string]time.Duration{"1e20": time.Hour, "-1e20": time.Minute, "1e308": time.Hour, "59.9": time.Minute, "90.5": 90500 * time.Millisecond} {
		snap, ok := Parse([]byte(`{"schema":"quota/1","ttl_seconds":`+body+`,"pools":[]}`), now)
		if !ok || snap.ttl != want {
			t.Errorf("ttl_seconds %s: %v (%v), want %v", body, snap.ttl, ok, want)
		}
	}

	var buckets []string
	for i := 0; i < ModelBucketsMost; i++ {
		buckets = append(buckets, fmt.Sprintf(`{"id":"empty%d","models":["a"]}`, i))
	}
	buckets = append(buckets, `{"id":"bad","models":["a"],"windows":[{"window_minutes":0,"used_percent":1}]}`,
		`{"id":"kept","models":["a"],"windows":[{"window_minutes":300,"used_percent":1}]}`)
	snap, ok := Parse([]byte(`{"schema":"quota/1","pools":[{"id":"p","provider":"p","pool_kind":"metered","launchers":["a"],
		"account_buckets":[{"id":"acct","model_buckets":[`+strings.Join(buckets, ",")+`]}]}]}`), now)
	if !ok || len(snap.pools) != 1 || len(snap.pools[0].accountBuckets) != 1 {
		t.Fatalf("fixture: %+v %v", snap, ok)
	}
	if got := snap.pools[0].accountBuckets[0].modelBuckets; len(got) != 1 || got[0].id != "kept" {
		t.Errorf("model buckets %+v, want only the one with a valid window", got)
	}

	p := DefaultParams()
	for _, used := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), -0.01, 100.01} {
		if _, ok := ScoreWindow(Window{windowMinutes: week, usedPercent: used, resetsAt: in(time.Hour)}, now, p); ok {
			t.Errorf("a window %v percent used was judged", used)
		}
	}
	for _, used := range []float64{0, 100} {
		if _, ok := ScoreWindow(Window{windowMinutes: week, usedPercent: used, resetsAt: in(time.Hour)}, now, p); !ok {
			t.Errorf("a window %v percent used was not judged", used)
		}
	}
	if s := ScoreBucket(bucket("a", Window{windowMinutes: week, usedPercent: math.NaN(), resetsAt: in(time.Hour)}), query("")); !s.unknown || s.state != StateOK {
		t.Errorf("a bucket with only an unreadable window: %+v, want unknown and not blocked", s)
	}
}

// A hold that ran out starts again only on a new sample. Samples are counted over a sliding window, so the count also
// falls when an old one leaves it: that is no new sample, and the count is followed down so the next one is seen.
func TestQualityHoldIgnoresSamplesLeavingTheWindow(t *testing.T) {
	p := DefaultParams()
	var book QualityBook
	if !book.Held("k", 9, 0.2, now, p) {
		t.Fatal("below the line: want a hold")
	}
	after := now.Add(25 * time.Hour)
	if book.Peek("k", 8, 0.2, after, p) || book.Held("k", 8, 0.2, after, p) {
		t.Error("an old sample left the window and nothing new was measured: want the candidate tried, not held again")
	}
	if book.Held("k", 8, 0.2, after.Add(24*time.Hour), p) {
		t.Error("still nothing new a day later: want no hold")
	}
	next := after.Add(25 * time.Hour)
	if !book.Peek("k", 9, 0.2, next, p) || !book.Held("k", 9, 0.2, next, p) || !book.Held("k", 9, 0.2, next.Add(23*time.Hour), p) {
		t.Error("a new sample, still below the line: want a new hold that lasts the day")
	}
}

// The book remembers a bounded number of candidates, dropping the hold that ended first, and forgets a hold some
// time after it ended.
func TestQualityBookIsBounded(t *testing.T) {
	p := DefaultParams()
	var book QualityBook
	last := ""
	for i := 0; i < qualityHoldsMost+50; i++ {
		last = fmt.Sprintf("k%d", i)
		if !book.Held(last, 9, 0.2, now.Add(time.Duration(i)*time.Second), p) {
			t.Fatalf("%s: want a hold", last)
		}
	}
	if n := len(book.holds); n != qualityHoldsMost {
		t.Fatalf("the book holds %d candidates, want at most %d", n, qualityHoldsMost)
	}
	if _, kept := book.holds["k0"]; kept {
		t.Error("the hold that ends first was kept over a newer one")
	}
	if _, kept := book.holds[last]; !kept {
		t.Error("the newest hold was dropped")
	}
	late := now.Add(p.qualityHoldFor + qualityHoldKeep + 2*time.Hour)
	if !book.Held("fresh", 9, 0.2, late, p) {
		t.Fatal("fresh: want a hold")
	}
	if n := len(book.holds); n != 1 {
		t.Errorf("long after they ended the book still remembers %d holds, want only the new one", n)
	}
}

func TestDerivedBucketWithCreditsAvailableStaysHotInsteadOfBlocked(t *testing.T) {
	p := DefaultParams()
	reset := now.Add(48 * time.Hour)
	fullWin := NewSourceWindow(10080, 100, &reset, nil, "", false)
	q := NewQuery(now, "", ClassExecution, p)

	withCredits := Derive("codex", []SourceAccount{NewSourceAccount("pro", []SourceWindow{fullWin}).WithCreditsAvailable(true)})
	scoreCredits := ScorePool(withCredits, q)
	if scoreCredits.State() != StateHot || scoreCredits.RecoversAt() != nil {
		t.Fatalf("credit-backed 100%% bucket = state %q recoversAt %v, want hot and nil", scoreCredits.State(), scoreCredits.RecoversAt())
	}
	if b := scoreCredits.Buckets(); len(b) != 1 {
		t.Fatalf("expected 1 bucket, got %d", len(b))
	} else if long, ok := b[0].Longest(); !ok || long.RemainingPct() != 0 {
		t.Fatalf("expected truthful 0%% remaining on subscription window, got %+v (%v)", long, ok)
	}

	withoutCredits := Derive("codex", []SourceAccount{NewSourceAccount("pro", []SourceWindow{fullWin})})
	scorePlain := ScorePool(withoutCredits, q)
	if scorePlain.State() != StateBlocked {
		t.Fatalf("plain 100%% bucket = state %q, want blocked", scorePlain.State())
	}

	// Execution tier chooses the credit-backed hot candidate instead of waiting.
	solo := Rank([]Candidate{NewCandidate(0, true, 10, scoreCredits)}, ClassExecution, p)
	if solo.Reason() != RankChosen || solo.Index() != 0 {
		t.Fatalf("solo credit-backed execution rank = %+v, want chosen index 0", solo)
	}
	// Plain 100% execution tier still waits.
	soloPlain := Rank([]Candidate{NewCandidate(0, true, 10, scorePlain)}, ClassExecution, p)
	if soloPlain.Reason() != RankWait || soloPlain.Index() != -1 {
		t.Fatalf("solo plain 100%% execution rank = %+v, want wait", soloPlain)
	}
	// When an ok subscription candidate exists, Rank prefers it over spending credits.
	okPool := Derive("claude", []SourceAccount{NewSourceAccount("max", []SourceWindow{NewSourceWindow(10080, 20, &reset, nil, "", false)})})
	scoreOK := ScorePool(okPool, q)
	both := Rank([]Candidate{NewCandidate(0, true, 10, scoreCredits), NewCandidate(1, true, 10, scoreOK)}, ClassExecution, p)
	if both.Reason() != RankChosen || both.Index() != 1 {
		t.Fatalf("rank with ok sibling = %+v, want ok sibling index 1", both)
	}
	// Cooldown / unschedulable still blocks even with creditsAvailable.
	cool := now.Add(time.Hour)
	cooled := withCredits
	cooled.accountBuckets[0].cooldownUntil = &cool
	if s := ScorePool(cooled, q); s.State() != StateBlocked {
		t.Fatalf("cooled credit-backed bucket = %q, want blocked", s.State())
	}
	unsched := withCredits
	unsched.accountBuckets = []AccountBucket{withCredits.accountBuckets[0]}
	unsched.accountBuckets[0].schedulable = false
	if s := ScorePool(unsched, q); s.State() != StateBlocked {
		t.Fatalf("unschedulable credit-backed bucket = %q, want blocked", s.State())
	}
}
