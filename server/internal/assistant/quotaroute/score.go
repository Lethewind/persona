package quotaroute

import (
	"math"
	"slices"
	"time"
)

// States: the layer a bucket, a pool or a candidate competes in.
const (
	StateOK      = "ok"      // competes normally
	StateHot     = "hot"     // used only when nothing is ok
	StateBlocked = "blocked" // passed over
)

// Reasons a score carries, a fixed lower-case vocabulary.
const (
	ReasonUnderburn        = "underburn"         // use runs behind an even spread: work is drawn here
	ReasonOnPace           = "on_pace"           // use follows an even spread
	ReasonOverburn         = "overburn"          // use runs ahead of an even spread
	ReasonHot              = "hot"               // a window is nearly used up, or the short window burns too fast
	ReasonProtectLine      = "protect_line"      // a window reached its protection line
	ReasonCooldown         = "cooldown"          // the account is cooling down
	ReasonUnschedulable    = "unschedulable"     // the source does not send work to the account
	ReasonUnhealthy        = "unhealthy"         // the source cannot send work to the pool
	ReasonStale            = "stale"             // the reading is too old to route by
	ReasonQualityHold      = "quality_hold"      // too few first-pass acceptances on this tier lately
	ReasonGuardrailPaused  = "guardrail_paused"  // the pool's guardrail pauses this workload
	ReasonGuardrailWarning = "guardrail_warning" // the pool's guardrail asks for a warning
)

// Params are the scorer's numbers. DefaultParams is what dispatch uses unless the settings say otherwise.
type Params struct {
	// reserveShort and reserveLong are the share of a window kept back when the source gives no protection line: a
	// window shorter than a day, and a longer one.
	reserveShort, reserveLong float64
	// tMinShort and tMinLong floor the remaining share of a window's time, so a window about to reset does not pull
	// without bound.
	tMinShort, tMinLong float64
	// pullMost caps a window's pull.
	pullMost float64
	// coolFrom is the used percentage above which a window's weight falls; hotAbove where it bottoms out at coolFloor
	// and the bucket turns hot.
	coolFrom, hotAbove, coolFloor float64
	// hotPullShort: a bucket whose shortest window pulls less than this is hot.
	hotPullShort float64
	// base is the score of a known window used exactly at an even pace. It is not the score of a missing reading:
	// unknownScore is.
	base float64
	// lambda is how strongly the routing score weighs on a candidate's efficiency.
	lambda float64
	// unlimitedExecution and unlimitedJudgment are an unlimited pool's score for a tier of each class.
	unlimitedExecution, unlimitedJudgment float64
	// tieBand: candidates whose total is within this share of the best go to the higher routing score.
	tieBand float64
	// qualityMinSamples and qualityFirstPass are the quality hold's line: at least that many samples on the tier and
	// a first-pass rate below it. qualityHoldFor is how long a hold lasts.
	qualityMinSamples int
	qualityFirstPass  float64
	qualityHoldFor    time.Duration
}

// DefaultParams are the shipped numbers.
func DefaultParams() Params {
	return Params{
		reserveShort: 0.15, reserveLong: 0.10,
		tMinShort: 0.1, tMinLong: 1.0 / 28,
		pullMost: 4,
		coolFrom: 70, hotAbove: 85, coolFloor: 0.2,
		hotPullShort:       0.5,
		base:               25,
		lambda:             2,
		unlimitedExecution: 60, unlimitedJudgment: 10,
		tieBand:           0.03,
		qualityMinSamples: 8, qualityFirstPass: 0.35, qualityHoldFor: 24 * time.Hour,
	}
}

const (
	dayMinutes     = 24 * 60
	underburnAbove = 1.2
	overburnBelow  = 0.8
	// unknownScore is the routing score of a stale or missing reading. It is deliberately not base: base=25 is the
	// score of a known on-pace window, and giving it to unknown candidates let them outrank healthy pools whose fresh
	// reading scored below 25. Zero is the bottom score; Rank also puts unknown ok candidates in their own layer,
	// after every known ok one and before hot ones.
	unknownScore = 0.0
)

// Query is what a bucket or a pool is scored for.
type Query struct {
	now time.Time
	// model is the candidate's model; "" matches no model bucket.
	model string
	// class is the tier's quota class (ClassExecution when empty).
	class string
	// stale: the snapshot the pool came from is too old (Snapshot.Stale).
	stale bool
	// sticky names the account bucket the caller is bound to, for a pool with the sticky policy.
	sticky string
	// match checks model globs for buckets and guardrails. It defaults to MatchModel.
	match  func(globs []string, model string) bool
	params Params
	// workload is the kind of work being routed; empty behaves as interactive_main.
	workload string
	// A model match takes precedence over the provider-wide fallback.
	modelGuardrails []Guardrail
	docGuardrails   []Guardrail
}

// NewQuery is the query for a candidate on model in a tier of class, scored at now with p.
func NewQuery(now time.Time, model, class string, p Params) Query {
	return Query{now: now, model: model, class: class, params: p}
}

// Aged is the query for a pool whose snapshot is stale (Snapshot.Stale) or not.
func (q Query) Aged(stale bool) Query {
	q.stale = stale
	return q
}

// MatchedBy uses match for model buckets and top-level guardrail globs in place of MatchModel.
func (q Query) MatchedBy(match func(globs []string, model string) bool) Query {
	q.match = match
	return q
}

// ForWorkload is the query for a kind of work. An empty workload means WorkloadInteractiveMain, so a caller that has
// not stated one retains the strongest protection for the main session.
func (q Query) ForWorkload(workload string) Query {
	q.workload = normalizeWorkload(workload)
	return q
}

// WithGuardrails copies the snapshot's provider-wide guardrails into the query.
func (q Query) WithGuardrails(gs []Guardrail) Query {
	q.docGuardrails = cloneGuardrails(gs)
	return q
}

// WithModelGuardrails copies the snapshot's model-specific guardrails into the query.
func (q Query) WithModelGuardrails(gs []Guardrail) Query {
	q.modelGuardrails = cloneGuardrails(gs)
	return q
}

func (q Query) matches(globs []string) bool {
	if q.match != nil {
		return q.match(globs, q.model)
	}
	return MatchModel(globs, q.model)
}

// WindowScore is one window as the scorer read it.
type WindowScore struct {
	minutes int
	used    float64
	// protect is the used percentage at which no more work is sent: the source's line, else 100 less the reserve.
	protect float64
	// pull is how far behind an even spread the window's use is: 1 on pace, above 1 with room to catch up.
	pull float64
	// cool is the weight left to a window that is nearly used up.
	cool    float64
	blocked bool
	hot     bool
	// What a view shows of the window: the share left, the days to its reset and the daily share that would bring it
	// to its line exactly at the reset (the last two nil when the reset is not known).
	remainingPct   float64
	remainingDays  *float64
	dailyTargetPct *float64
	resetsAt       *time.Time
}

// ScoreWindow reads one window at now. ok is false when the window cannot be judged: no length, a reset time that
// has passed or lies further away than one window, or use reported with no reset time. A window with nothing used and
// no reset time has not started its clock and is judged as one that has just reset.
func ScoreWindow(w Window, now time.Time, p Params) (WindowScore, bool) {
	// Parse lets no such window through; one built another way (a derived pool) is judged here.
	if w.windowMinutes <= 0 || !finite(w.usedPercent) || w.usedPercent < 0 || w.usedPercent > 100 {
		return WindowScore{}, false
	}
	length := time.Duration(w.windowMinutes) * time.Minute
	short := w.windowMinutes < dayMinutes
	out := WindowScore{minutes: w.windowMinutes, used: w.usedPercent, remainingPct: round2(100 - w.usedPercent)}
	if w.protectPercent != nil {
		out.protect = *w.protectPercent
	} else if short {
		out.protect = 100 * (1 - p.reserveShort)
	} else {
		out.protect = 100 * (1 - p.reserveLong)
	}
	t := 1.0
	if w.resetsAt == nil || w.resetsAt.IsZero() {
		if w.usedPercent != 0 {
			return WindowScore{}, false
		}
	} else {
		left := w.resetsAt.Sub(now)
		if left <= 0 || left > length {
			return WindowScore{}, false
		}
		t = clamp(float64(left)/float64(length), 0, 1)
		at := *w.resetsAt
		out.resetsAt = &at
		days := float64(left) / float64(24*time.Hour)
		out.remainingDays = ptr(round2(days))
	}
	rem := max(0, out.protect-w.usedPercent)
	if out.remainingDays != nil {
		out.dailyTargetPct = ptr(round2(rem / max(1, math.Ceil(float64(w.resetsAt.Sub(now))/float64(24*time.Hour)))))
	}
	tMin := p.tMinLong
	if short {
		tMin = p.tMinShort
	}
	if out.protect > 0 {
		out.pull = clamp((rem/out.protect)/max(t, tMin), 0, p.pullMost)
	}
	out.cool = cool(w.usedPercent, p)
	out.blocked = w.usedPercent >= out.protect
	out.hot = w.usedPercent > p.hotAbove
	return out, true
}

// cool is the weight of a window by how much of it is used: 1 up to CoolFrom, falling on a square curve to CoolFloor
// at HotAbove, CoolFloor beyond.
func cool(used float64, p Params) float64 {
	switch {
	case used <= p.coolFrom:
		return 1
	case used <= p.hotAbove && p.hotAbove > p.coolFrom:
		x := (used - p.coolFrom) / (p.hotAbove - p.coolFrom)
		return 1 - (1-p.coolFloor)*x*x
	}
	return p.coolFloor
}

// BucketScore is one account bucket scored for a query.
type BucketScore struct {
	bucket string
	state  string
	// unknown: no usable reading (stale, or no window that can be judged). r is then unknownScore.
	unknown bool
	// r is the routing score, 0 to 100: the base score on pace, higher with room to catch up, and unknownScore when
	// there is no usable reading.
	r       float64
	reasons []string
	// pullLong, pullShort and cool are the terms r was made of; meaningful when windows is not empty.
	pullLong, pullShort, cool float64
	// windows are the windows that apply to the query's model and could be judged, shortest first.
	windows []WindowScore
	// recoversAt is, for a blocked bucket, when it may take work again; nil when not known.
	recoversAt *time.Time
	// protectOnly: blocked by nothing but a protection line.
	protectOnly bool
}

// ApplicableWindows are the windows of b that measure the query's model: the account's own, and those of each model
// bucket that names the model. A model bucket declared exclusive replaces the account's windows of the same length;
// one that is not adds its windows to them, so both must have room.
func ApplicableWindows(b AccountBucket, q Query) (windows []Window, score *float64) {
	score = b.routingScore
	replaced := map[int]bool{}
	var model []Window
	for _, m := range b.modelBuckets {
		if !q.matches(m.models) {
			continue
		}
		model = append(model, m.windows...)
		if m.exclusive {
			for _, w := range m.windows {
				replaced[w.windowMinutes] = true
			}
		}
		score = lower(score, m.routingScore)
	}
	for _, w := range b.windows {
		if !replaced[w.windowMinutes] {
			windows = append(windows, w)
		}
	}
	return append(windows, model...), score
}

// ScoreBucket scores one account bucket.
func ScoreBucket(b AccountBucket, q Query) BucketScore {
	p := q.params
	out := BucketScore{bucket: b.id, state: StateOK}
	if q.stale {
		out.unknown, out.r, out.reasons = true, unknownScore, []string{ReasonStale}
		return out
	}
	if !b.schedulable || b.hasGuardrail && (b.guardrail.excluded || !b.guardrail.schedulable) {
		out.state, out.reasons = StateBlocked, append(out.reasons, ReasonUnschedulable)
	}
	if b.cooldownUntil != nil && b.cooldownUntil.After(q.now) {
		at := *b.cooldownUntil
		out.state, out.reasons, out.recoversAt = StateBlocked, append(out.reasons, ReasonCooldown), &at
	}
	windows, ext := ApplicableWindows(b, q)
	for _, w := range windows {
		if s, ok := ScoreWindow(w, q.now, p); ok {
			out.windows = append(out.windows, s)
		}
	}
	slices.SortStableFunc(out.windows, func(a, b WindowScore) int { return a.minutes - b.minutes })
	if len(out.windows) == 0 {
		if out.state != StateBlocked {
			out.unknown, out.r = true, unknownScore
		}
		return out
	}
	shortest, longest := out.windows[0].minutes, out.windows[len(out.windows)-1].minutes
	out.pullLong, out.pullShort, out.cool = math.Inf(1), math.Inf(1), 1
	var latest *time.Time
	protected, resetUnknown, hot := false, false, false
	for _, s := range out.windows {
		if s.minutes == longest {
			out.pullLong = min(out.pullLong, s.pull)
		}
		if s.minutes == shortest {
			out.pullShort = min(out.pullShort, s.pull)
		}
		out.cool = min(out.cool, s.cool)
		hot = hot || s.hot
		if !s.blocked {
			continue
		}
		// Every window past its line has to reset before the bucket takes work again.
		protected = true
		if s.resetsAt == nil {
			resetUnknown = true
		} else if latest == nil || s.resetsAt.After(*latest) {
			latest = s.resetsAt
		}
	}
	if protected {
		if b.creditsAvailable && out.state != StateBlocked {
			// Spendable credits back this subscription account past its window limit: keep it schedulable behind any
			// ok candidate instead of hard-blocking the tier on a protection line.
			out.state, out.reasons = StateHot, append(out.reasons, ReasonHot)
			return out
		}
		out.protectOnly = out.state != StateBlocked
		out.state, out.reasons = StateBlocked, append(out.reasons, ReasonProtectLine)
		switch {
		case resetUnknown:
			out.recoversAt = nil
		case out.recoversAt == nil || latest.After(*out.recoversAt):
			at := *latest
			out.recoversAt = &at
		}
	}
	if out.state == StateBlocked {
		return out
	}
	r := p.base * out.pullLong * out.cool
	if longest != shortest {
		r *= min(1, out.pullShort)
	}
	out.r = capScore(clamp(r, 0, 100), ext)
	switch {
	case out.pullLong >= underburnAbove:
		out.reasons = append(out.reasons, ReasonUnderburn)
	case out.pullLong <= overburnBelow:
		out.reasons = append(out.reasons, ReasonOverburn)
	default:
		out.reasons = append(out.reasons, ReasonOnPace)
	}
	if hot || out.pullShort < p.hotPullShort {
		out.state, out.reasons = StateHot, append(out.reasons, ReasonHot)
	}
	return out
}

// PoolScore is a pool scored for a query: what its route policy makes of its buckets.
type PoolScore struct {
	pool    string
	kind    string
	state   string
	unknown bool
	r       float64
	reasons []string
	// bucket is the account bucket the score was taken from, when the policy names one.
	bucket     string
	recoversAt *time.Time
	buckets    []BucketScore
	// protectOnly: the pool is blocked by protection lines alone (a judgment tier may still fall back to it).
	protectOnly bool
	// autoEligible: an unlimited pool that is healthy and fresh, which an execution tier may add as a candidate.
	autoEligible bool
	// guardrail is the decision for the query's workload, when the pool or document supplied a guardrail.
	guardrail    GuardrailDecision
	hasGuardrail bool
}

// ScorePool scores a pool by its route policy:
//
//   - best_bucket: the best schedulable bucket (an ok one before a hot one, then the higher score);
//   - round_robin: the mean of the schedulable buckets, hot as soon as one of them is;
//   - sticky: the bucket the query is bound to (Query.Sticky), else as unknown;
//   - unknown: the worst schedulable bucket.
//
// A pool is blocked when the source reports it unhealthy or when none of its buckets can be scheduled. An unlimited
// pool has a fixed score by the tier's class. A stale snapshot makes every pool unknown at unknownScore, an unlimited
// one too, and stops it from being added automatically.
func ScorePool(pool Pool, q Query) PoolScore {
	p := q.params
	out := PoolScore{pool: pool.id, kind: pool.poolKind, state: StateOK}
	for _, b := range pool.accountBuckets {
		out.buckets = append(out.buckets, ScoreBucket(b, q))
	}
	if q.stale {
		out.unknown, out.r, out.reasons = true, unknownScore, []string{ReasonStale}
		return out
	}
	g, hasGuardrail := q.poolGuardrail(pool)
	decision := GuardrailDecision{}
	if hasGuardrail {
		decision = EvaluateGuardrail(g, q.workload, false)
		out.guardrail, out.hasGuardrail = decision, true
	}
	// finish applies the guardrail after the ordinary pool path has established its state and reasons. A guardrail
	// block clears protectOnly so a judgment tier cannot treat it as a protection-line-only hold and fall back to it.
	finish := func() PoolScore {
		if !hasGuardrail {
			return out
		}
		if decision.Blocked() {
			out.state, out.protectOnly, out.autoEligible = StateBlocked, false, false
			if !slices.Contains(out.reasons, ReasonGuardrailPaused) {
				out.reasons = append(out.reasons, ReasonGuardrailPaused)
			}
			return out
		}
		if decision.Warning() && !slices.Contains(out.reasons, ReasonGuardrailWarning) {
			out.reasons = append(out.reasons, ReasonGuardrailWarning)
		}
		return out
	}
	if !pool.healthy {
		out.state, out.reasons = StateBlocked, []string{ReasonUnhealthy}
		return finish()
	}
	var sched []BucketScore
	for _, b := range out.buckets {
		if b.state != StateBlocked {
			sched = append(sched, b)
		}
	}
	if len(out.buckets) > 0 && len(sched) == 0 {
		out.state, out.protectOnly = StateBlocked, true
		for _, b := range out.buckets {
			out.protectOnly = out.protectOnly && b.protectOnly
			for _, r := range b.reasons {
				if !slices.Contains(out.reasons, r) {
					out.reasons = append(out.reasons, r)
				}
			}
			if b.recoversAt != nil && (out.recoversAt == nil || b.recoversAt.Before(*out.recoversAt)) {
				at := *b.recoversAt
				out.recoversAt = &at
			}
		}
		return finish()
	}
	if pool.poolKind == KindUnlimited {
		out.r = p.unlimitedExecution
		if q.class == ClassJudgment {
			out.r = p.unlimitedJudgment
		}
		out.r, out.autoEligible = capScore(out.r, pool.routingScore), true
		return finish()
	}
	if len(sched) == 0 { // a pool that lists no bucket: nothing to read
		out.unknown, out.r = true, unknownScore
		return finish()
	}
	policy := pool.routePolicy
	var taken *BucketScore
	if policy == PolicySticky {
		policy = PolicyUnknown
		for i := range out.buckets {
			if q.sticky != "" && out.buckets[i].bucket == q.sticky {
				taken = &out.buckets[i]
			}
		}
	}
	switch {
	case taken != nil:
	case policy == PolicyRoundRobin:
		sum, unknown := 0.0, true
		for _, b := range sched {
			sum += b.r
			unknown = unknown && b.unknown
			if b.state == StateHot {
				out.state = StateHot
			}
			for _, r := range b.reasons {
				if !slices.Contains(out.reasons, r) {
					out.reasons = append(out.reasons, r)
				}
			}
		}
		out.r, out.unknown = capScore(sum/float64(len(sched)), pool.routingScore), unknown
		return finish()
	default:
		taken = &sched[0]
		for i := range sched[1:] {
			b := &sched[i+1]
			if policy == PolicyBestBucket && better(*b, *taken) || policy != PolicyBestBucket && better(*taken, *b) {
				taken = b
			}
		}
	}
	out.bucket, out.state, out.unknown, out.reasons = taken.bucket, taken.state, taken.unknown, slices.Clone(taken.reasons)
	out.r, out.recoversAt, out.protectOnly = capScore(taken.r, pool.routingScore), taken.recoversAt, taken.state == StateBlocked && taken.protectOnly
	return finish()
}

// better: a is the bucket to prefer over b (a known ok one before an unknown ok one, an ok one before a hot one, then
// the higher score).
func better(a, b BucketScore) bool {
	if (a.state == StateOK) != (b.state == StateOK) {
		return a.state == StateOK
	}
	if a.state == StateOK && a.unknown != b.unknown {
		return !a.unknown
	}
	return a.r > b.r
}

// capScore is the hub's score lowered to the source's own when that is lower: a source can only lower a score.
func capScore(r float64, ext *float64) float64 {
	if ext != nil && *ext < r {
		r = *ext
	}
	return round2(r)
}

func lower(a, b *float64) *float64 {
	if a == nil || b != nil && *b < *a {
		return b
	}
	return a
}

func clamp(v, lo, hi float64) float64 { return min(max(v, lo), hi) }

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func ptr[T any](v T) *T { return &v }

// RemainingPct is 100 less the share used.
func (w WindowScore) RemainingPct() float64 { return w.remainingPct }

// RemainingDays is the days until the window resets, nil when that is not known.
func (w WindowScore) RemainingDays() *float64 { return w.remainingDays }

// DailyTargetPct is the share a day that brings the window to its protection line exactly at its reset, nil when
// the reset is not known.
func (w WindowScore) DailyTargetPct() *float64 { return w.dailyTargetPct }

// Bucket is the bucket's id.
func (b BucketScore) Bucket() string { return b.bucket }

// State is StateOK, StateHot or StateBlocked.
func (b BucketScore) State() string { return b.state }

// R is the bucket's routing score, 0 to 100.
func (b BucketScore) R() float64 { return b.r }

// Reasons name what made the state and the score.
func (b BucketScore) Reasons() []string { return slices.Clone(b.reasons) }

// Longest is the longest window that applies to the query's model and could be judged.
func (b BucketScore) Longest() (WindowScore, bool) {
	if len(b.windows) == 0 {
		return WindowScore{}, false
	}
	return b.windows[len(b.windows)-1], true
}

// Pool is the scored pool's id.
func (s PoolScore) Pool() string { return s.pool }

// State is StateOK, StateHot or StateBlocked.
func (s PoolScore) State() string { return s.state }

// Unknown reports whether the score stands on no usable reading.
func (s PoolScore) Unknown() bool { return s.unknown }

// R is the pool's routing score, 0 to 100.
func (s PoolScore) R() float64 { return s.r }

// Reasons name what made the state and the score.
func (s PoolScore) Reasons() []string { return slices.Clone(s.reasons) }

// Guardrail is the decision for the query's workload, and whether a guardrail applied. A stale snapshot deliberately
// returns false: stale pools are unknown rather than paused or warned.
func (s PoolScore) Guardrail() (GuardrailDecision, bool) { return s.guardrail, s.hasGuardrail }

// RecoversAt is, for a blocked pool, when it may take work again; nil when not known.
func (s PoolScore) RecoversAt() *time.Time { return s.recoversAt }

// Buckets are the pool's account buckets as scored, in the pool's order.
func (s PoolScore) Buckets() []BucketScore { return s.buckets }

// Held is the score on a quality hold (QualityBook): an ok score turns hot and says why; any other stays as it is.
func (s PoolScore) Held() PoolScore {
	if s.state == StateOK {
		s.state, s.reasons = StateHot, append(slices.Clone(s.reasons), ReasonQualityHold)
	}
	return s
}

// UnreadScore is the score of a candidate with no pool to read: unknown at unknownScore. stale says that readings
// exist and are too old.
func UnreadScore(_ Params, stale bool) PoolScore {
	s := PoolScore{state: StateOK, unknown: true, r: unknownScore}
	if stale {
		s.reasons = []string{ReasonStale}
	}
	return s
}

// SpentScore is the score of a candidate known to have no quota left until recoversAt (nil: not known), where no
// pool says which line holds it.
func SpentScore(recoversAt *time.Time) PoolScore {
	return PoolScore{state: StateBlocked, reasons: []string{ReasonUnschedulable}, recoversAt: recoversAt}
}
