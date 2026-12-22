package kbhistory

import (
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// How fast the history import reads a source (docs/assistant/knowledge.md "History import", "Pacing"): every wait is
// drawn afresh so nothing about it is regular, calls come in batches with rests between them, and a source that
// slows down is read more slowly in turn. Each source keeps two independent pacing tracks:
//
//   - remote (configured per source in kb.history.sources, defaulting to careful): governs history_anchors,
//     archive_media, history_chats, and every history page read whose fill mode is not "local".
//   - local: governs history page reads only while the connector's active fill mode is confirmed "local", even when
//     the source configures a remote profile to protect remote calls.
//
// Four generic profiles:
//
//   - standard: 3–8 s between calls, a 2–10 minute rest every 50–150 calls (and whatever retry_after a source asks).
//   - careful (the remote default): 2–6 s skewed to the short end with an occasional 10–20 s, batches of 40–120 calls,
//     3–15 minute rests, a 30–90 minute rest every 2–4 hours, one or two quiet periods of 1–3 hours a day drawn
//     afresh each day, and 6–15 s between images.
//   - steady: 1.5–3.5 s with occasional 6–12 s gaps, 100–200 calls per batch, 1.5–4.5 minute rests,
//     larger directional pages and gradual backoff after repeated slow calls.
//   - local: a faster bounded read for local-only history pages that do not hit a remote rate-limited API: 0.08–0.22 s
//     skewed to the short end, batches of 500–1000 calls, 3–9 s rests, no long rest or quiet period, default page
//     limit of 200 (history.HistoryMost), and bounded local slow-response backoff (5 s slow floor, 15 s
//     very-slow threshold, 2 s interval cap, 10–30 s repeated-slow rest, 30 s very-slow rest, and no very_slow_twice
//     STOP). STOP, source pace hints, and the disk gate still apply unchanged.
//
// All profiles move to another chat every 20–200 pages. Only one request is ever in flight.

const (
	historyProfileStandard = "standard"
	historyProfileCareful  = "careful"
	historyProfileSteady   = "steady"
	historyProfileLocal    = "local"

	historySlowFloor = 2 * time.Second // remote default: a call is slow above max(3 × its baseline, this)
	// VerySlow: remote default: a call is very slow above this, whatever its baseline (kept well under the 8 s a
	// source's own main-queue timeout trips at); an image download above max(3 × its baseline, this), since an image's
	// baseline is higher by nature.
	VerySlow             = 5 * time.Second
	historyIntervalCap   = time.Minute // remote default: slowing down never waits longer than this between calls
	historyBaselineCalls = 20          // the baseline is the median of a day's first 20 successful calls of a method
	historySlowWindow    = 20          // three slow calls among the last 20: a rest and further backoff
	historySlowRest      = 3           // (that three)
	// historyDeferredGlobalChats is how many distinct chats must return slow empty deferred history pages within
	// historySlowWindow calls before treating deferred tail latency as a source-wide slowdown rather than an
	// isolated per-chat tail. Matches historySlowRest.
	historyDeferredGlobalChats = 3
	historyNormalRun           = 25 // consecutive normal calls per remote recovery step
	historyIdleRecovery        = 2 * time.Hour
	historyRecoverFactor       = 0.8              // remote recovery step
	historyVerySlowRest        = 30 * time.Minute // remote default: a very slow call rests this long
	historyVerySlowWatch       = 30 * time.Minute // remote default: a second very slow call this soon after the rest stops
	historySlowStart           = 2 * time.Hour    // kb_history_resume with slow: the slowest pace this long, from its first call
	historyImageMethod         = "archive_media"

	historyLocalSlowFloor     = 5 * time.Second  // local default: slow above max(3 × baseline, this)
	historyLocalVerySlow      = 15 * time.Second // local default: very slow above this
	historyLocalIntervalCap   = 2 * time.Second  // local default: slowing down never waits longer than this between calls
	historyLocalNormalRun     = 10
	historyLocalRecoverFactor = 0.5
	historyLocalVerySlowRest  = 30 * time.Second // local default: a very slow call rests this long (no very_slow_twice STOP)
)

// historyPace is a profile with a source's overrides.
type historyPace struct {
	Profile       string
	Interval      history.KBRange // seconds
	Skew          float64         // >1 draws the interval towards its short end
	LongInterval  history.KBRange // seconds, now and then instead of Interval
	LongChance    float64
	Batch         history.KBRange // calls
	Rest          history.KBRange // minutes
	LongRestEvery history.KBRange // hours; 0: none
	LongRest      history.KBRange // minutes
	QuietPerDay   history.KBRange // periods
	QuietHours    history.KBRange // hours each
	SwitchPages   history.KBRange // pages in a chat before another
	ImageInterval history.KBRange // seconds
	PageLimit     int
	NormalRun     int             // consecutive normal calls per recovery step
	RecoverFactor float64         // interval multiplier decay per step
	IntervalCap   time.Duration   // slowest interval cap when slowing down (unless the drawn base interval is larger)
	SlowFloor     time.Duration   // a call is slow above max(3 × baseline, SlowFloor)
	VerySlow      time.Duration   // a non-image call is very slow above this; images above max(3 × baseline, VerySlow)
	SlowRest      history.KBRange // seconds; rest after repeated slow calls
	VerySlowRest  time.Duration   // rest after one very slow call
	VerySlowWatch time.Duration   // watch window after VerySlowRest before a second very slow call stops (0: disabled)
}

// historyPageLimit is the page size asked for on remote reads unless a source's settings say (a hint: sources cap it,
// one at 5). historyLocalPageLimit is the default for local-only archive.history reads (bounded by history.HistoryMost).
const (
	historyPageLimit      = 50
	historyLocalPageLimit = history.HistoryMost
)

func historyProfile(name string) historyPace {
	if name == historyProfileStandard {
		return historyPace{Profile: name, Interval: historyRange(3, 8), Skew: 1, Batch: historyRange(50, 150), Rest: historyRange(2, 10),
			SwitchPages: historyRange(20, 200), ImageInterval: historyRange(3, 8), PageLimit: historyPageLimit,
			NormalRun: historyNormalRun, RecoverFactor: historyRecoverFactor,
			IntervalCap: historyIntervalCap, SlowFloor: historySlowFloor, VerySlow: VerySlow,
			SlowRest: historyRange(600, 1200), VerySlowRest: historyVerySlowRest, VerySlowWatch: historyVerySlowWatch}
	}
	if name == historyProfileSteady {
		return historyPace{Profile: name, Interval: historyRange(1.5, 3.5), Skew: 1.5, LongInterval: historyRange(6, 12), LongChance: 0.03,
			Batch: historyRange(100, 200), Rest: historyRange(1.5, 4.5),
			SwitchPages: historyRange(20, 200), ImageInterval: historyRange(3, 8), PageLimit: 90,
			NormalRun: 15, RecoverFactor: historyRecoverFactor,
			IntervalCap: historyIntervalCap, SlowFloor: 4 * time.Second, VerySlow: 10 * time.Second,
			SlowRest: historyRange(300, 600), VerySlowRest: 15 * time.Minute, VerySlowWatch: historyVerySlowWatch}
	}
	if name == historyProfileLocal {
		return historyPace{Profile: name, Interval: historyRange(0.08, 0.22), Skew: 1.5, Batch: historyRange(500, 1000), Rest: historyRange(0.05, 0.15),
			SwitchPages: historyRange(20, 200), ImageInterval: historyRange(1, 3), PageLimit: historyLocalPageLimit,
			NormalRun: historyLocalNormalRun, RecoverFactor: historyLocalRecoverFactor,
			IntervalCap: historyLocalIntervalCap, SlowFloor: historyLocalSlowFloor, VerySlow: historyLocalVerySlow,
			SlowRest: historyRange(10, 30), VerySlowRest: historyLocalVerySlowRest, VerySlowWatch: 0}
	}
	return historyPace{Profile: historyProfileCareful, Interval: historyRange(2, 6), Skew: 2, LongInterval: historyRange(10, 20), LongChance: 0.05,
		Batch: historyRange(40, 120), Rest: historyRange(3, 15), LongRestEvery: historyRange(2, 4), LongRest: historyRange(30, 90), QuietPerDay: historyRange(1, 2), QuietHours: historyRange(1, 3),
		SwitchPages: historyRange(20, 200), ImageInterval: historyRange(6, 15), PageLimit: historyPageLimit,
		NormalRun: historyNormalRun, RecoverFactor: historyRecoverFactor,
		IntervalCap: historyIntervalCap, SlowFloor: historySlowFloor, VerySlow: VerySlow,
		SlowRest: historyRange(600, 1200), VerySlowRest: historyVerySlowRest, VerySlowWatch: historyVerySlowWatch}
}

func historyRange(a, b float64) history.KBRange { return history.KBRange{a, b} }

// normalizeHistoryPace fills unset slow-backoff fields on hand-constructed historyPace literals with the legacy remote
// defaults. Once any slow-backoff field is populated, VerySlowWatch == 0 explicitly disables very_slow_twice stops.
func normalizeHistoryPace(p historyPace) historyPace {
	legacyDefaults := p.IntervalCap == 0 && p.SlowFloor == 0 && p.VerySlow == 0 &&
		p.SlowRest == (history.KBRange{}) && p.VerySlowRest == 0 && p.VerySlowWatch == 0
	if p.NormalRun <= 0 {
		p.NormalRun = historyNormalRun
	}
	if p.RecoverFactor <= 0 || p.RecoverFactor >= 1 {
		p.RecoverFactor = historyRecoverFactor
	}
	if p.IntervalCap <= 0 {
		p.IntervalCap = historyIntervalCap
	}
	if p.SlowFloor <= 0 {
		p.SlowFloor = historySlowFloor
	}
	if p.VerySlow <= 0 {
		p.VerySlow = VerySlow
	}
	if p.SlowRest[1] <= 0 {
		p.SlowRest = historyRange(600, 1200)
	}
	if p.VerySlowRest <= 0 {
		p.VerySlowRest = historyVerySlowRest
	}
	if legacyDefaults {
		p.VerySlowWatch = historyVerySlowWatch
	} else if p.VerySlowWatch < 0 {
		p.VerySlowWatch = 0
	}
	return p
}

// historyRestArg formats a rest or watch duration for historyReason args: minutes when at least one minute, or
// whole seconds (at least 1) for sub-minute rests so logs never report "0" minutes.
func historyRestArg(d time.Duration) (string, string) {
	if d >= time.Minute {
		return "minutes", strconv.Itoa(int(d.Minutes()))
	}
	return "seconds", strconv.Itoa(max(1, int(math.Round(d.Seconds()))))
}

// Remote page sizes and waits do not restrict local reads. Only an explicit local profile
// shares all overrides across tracks.
func localPaceFor(src history.KBHistorySource) historyPace {
	if src.Profile == historyProfileLocal {
		return PaceFor(src)
	}
	p := historyProfile(historyProfileLocal)
	if src.SwitchChatPages != nil {
		p.SwitchPages = *src.SwitchChatPages
	}
	if f := src.SlowFactor; f > 1 {
		for _, r := range []*history.KBRange{&p.Interval, &p.Rest} {
			*r = history.KBRange{r[0] * f, r[1] * f}
		}
	}
	return p
}

func historyThreshold(ms int64, fallback time.Duration) time.Duration {
	if ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return fallback
}

func historyLimit(override, fallback int) int {
	if override > 0 {
		return min(override, history.HistoryMost)
	}
	return fallback
}

// PaceFor is src's profile with its overrides.
func PaceFor(src history.KBHistorySource) historyPace {
	p := historyProfile(src.Profile)
	p.SlowFloor = historyThreshold(src.SlowFloorMS, p.SlowFloor)
	p.VerySlow = historyThreshold(src.VerySlowMS, p.VerySlow)
	set := func(dst *history.KBRange, v *history.KBRange) {
		if v != nil {
			*dst = *v
		}
	}
	set(&p.Interval, src.IntervalSeconds)
	set(&p.Batch, src.BatchCalls)
	set(&p.Rest, src.RestMinutes)
	set(&p.LongRestEvery, src.LongRestEveryHours)
	set(&p.LongRest, src.LongRestMinutes)
	set(&p.QuietPerDay, src.QuietPeriodsPerDay)
	set(&p.QuietHours, src.QuietHours)
	set(&p.SwitchPages, src.SwitchChatPages)
	set(&p.ImageInterval, src.ImageIntervalSeconds)
	p.PageLimit = historyLimit(src.PageLimit, p.PageLimit)
	// slow_factor stretches every interval and rest (after a stop the import caused, "all intervals and rests ×2").
	if f := src.SlowFactor; f > 1 {
		for _, r := range []*history.KBRange{&p.Interval, &p.LongInterval, &p.Rest, &p.LongRest, &p.ImageInterval} {
			*r = history.KBRange{r[0] * f, r[1] * f}
		}
	}
	return p
}

// historyPacer draws the waits and watches how long calls take.
type historyPacer struct {
	pace historyPace
	rng  *rand.Rand
	zone *time.Location

	lastCall    time.Time
	mult        float64   // the interval is multiplied by it (1: the profile's), at most maxMult
	slowUntil   time.Time // the slowest pace until then (kb_history_resume with slow)
	slowPending bool      // a slow start asked for, its two hours from the next call
	// notBefore: no call before then (a rest or a pause under way, waiting is which), kept across a restart.
	// notBeforeLogged and nextCall are in-memory only and never persisted.
	notBefore          time.Time
	waiting            string
	notBeforeLogged    bool
	nextCall           time.Time
	ready              bool // the initial or post-call interval has already elapsed
	callsSinceLongRest int

	batchLeft    int       // calls before the next rest
	nextLongRest time.Time // zero: none
	quietDay     string
	quiet        [][2]time.Time

	// How long calls take: a day's first calls of each method make its baseline.
	day            string
	samples        map[string][]time.Duration
	baseline       map[string]time.Duration
	recent         []bool   // whether each of the last calls was slow (excluding isolated single-chat empty deferred tails)
	recentDeferred []string // chat hash for each slow empty deferred history call in the last historySlowWindow calls
	normal         int      // normal calls in a row
	// watchUntil: a very slow call before then stops the import (the second within the watch).
	watchUntil time.Time
}

func newHistoryPacer(p historyPace, rng *rand.Rand, zone *time.Location, now, slowUntil time.Time) *historyPacer {
	if zone == nil {
		zone = time.UTC
	}
	p = normalizeHistoryPace(p)
	pc := &historyPacer{pace: p, rng: rng, zone: zone, mult: 1, samples: map[string][]time.Duration{}, baseline: map[string]time.Duration{}}
	pc.batchLeft = pc.drawInt(p.Batch)
	pc.scheduleLongRest(now)
	if slowUntil.After(now) {
		pc.slowUntil = slowUntil
		pc.mult = pc.maxMult()
	}
	return pc
}

func (pc *historyPacer) draw(rg history.KBRange) float64 {
	return rg[0] + (rg[1]-rg[0])*pc.rng.Float64()
}

func (pc *historyPacer) drawInt(rg history.KBRange) int {
	lo, hi := int(math.Round(rg[0])), int(math.Round(rg[1]))
	if hi <= lo {
		return lo
	}
	return lo + pc.rng.IntN(hi-lo+1)
}

func historySeconds(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// maxMult is the multiplier that makes the longest interval the cap: the slowest pace.
func (pc *historyPacer) maxMult() float64 {
	if most := pc.pace.Interval[1]; most > 0 {
		return max(1, pc.pace.IntervalCap.Seconds()/most)
	}
	return 1
}

// floor is the least multiplier now: the slowest pace while a slow start lasts (or is still to start).
func (pc *historyPacer) floor(now time.Time) float64 {
	if pc.slowPending || now.Before(pc.slowUntil) {
		return pc.maxMult()
	}
	return 1
}

// interval is the wait before the next call: drawn from the profile (skewed, now and then a long one), times the
// multiplier, never longer than the cap unless the profile's own is.
func (pc *historyPacer) interval(image bool, now time.Time) time.Duration {
	p := pc.pace
	var base float64
	switch {
	case image:
		base = pc.draw(p.ImageInterval)
	case p.LongChance > 0 && pc.rng.Float64() < p.LongChance:
		base = pc.draw(p.LongInterval)
	default:
		u := pc.rng.Float64()
		if p.Skew > 1 {
			u = math.Pow(u, p.Skew)
		}
		base = p.Interval[0] + (p.Interval[1]-p.Interval[0])*u
	}
	m := max(pc.mult, pc.floor(now))
	limit := max(pc.pace.IntervalCap, historySeconds(base))
	return min(historySeconds(base*m), limit)
}

func (pc *historyPacer) armNextCall(now time.Time) {
	pc.nextCall = now.Add(pc.interval(false, now))
	pc.ready = false
}

func (pc *historyPacer) longRestDue(now time.Time) bool {
	return pc.callsSinceLongRest > 0 && !pc.nextLongRest.IsZero() && !now.Before(pc.nextLongRest)
}

// rest is the wait before the next call for a rest that is due (batch done, long rest), zero when none; a long rest
// counts as the batch's rest as well.
func (pc *historyPacer) rest(now time.Time) (time.Duration, string) {
	if pc.longRestDue(now) {
		pc.callsSinceLongRest = 0
		pc.scheduleLongRest(now)
		pc.batchLeft = pc.drawInt(pc.pace.Batch)
		return time.Duration(pc.draw(pc.pace.LongRest) * float64(time.Minute)), "long_rest"
	}
	if pc.batchLeft <= 0 {
		pc.batchLeft = pc.drawInt(pc.pace.Batch)
		return time.Duration(pc.draw(pc.pace.Rest) * float64(time.Minute)), "rest"
	}
	return 0, ""
}

func (pc *historyPacer) scheduleLongRest(now time.Time) {
	pc.nextLongRest = time.Time{}
	if pc.pace.LongRestEvery[1] > 0 {
		pc.nextLongRest = now.Add(time.Duration(pc.draw(pc.pace.LongRestEvery) * float64(time.Hour)))
	}
}

// quietUntil is the end of the quiet period now is in (zero: none). Each day (in the user's zone) gets its own
// periods, drawn when the day is first seen.
func (pc *historyPacer) quietUntil(now time.Time) time.Time {
	local := now.In(pc.zone)
	day := local.Format("2006-01-02")
	if day != pc.quietDay {
		pc.quietDay, pc.quiet = day, nil
		start := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, pc.zone)
		for n := pc.drawInt(pc.pace.QuietPerDay); n > 0; n-- {
			length := time.Duration(pc.draw(pc.pace.QuietHours) * float64(time.Hour))
			if length <= 0 {
				continue
			}
			from := start.Add(time.Duration(pc.rng.Float64() * float64(24*time.Hour-length)))
			pc.quiet = append(pc.quiet, [2]time.Time{from, from.Add(length)})
		}
	}
	for _, q := range pc.quiet {
		if !now.Before(q[0]) && now.Before(q[1]) {
			return q[1]
		}
	}
	return time.Time{}
}

// switchPages is how many pages to read in a chat before moving to another.
func (pc *historyPacer) switchPages() int { return max(1, pc.drawInt(pc.pace.SwitchPages)) }

// historyVerdict is what a call's duration means.
type historyVerdict struct {
	slow, verySlow       bool
	isolatedDeferredSlow bool          // slow empty deferred page isolated to < historyDeferredGlobalChats chats
	rest                 time.Duration // rest this long before the next call
	stop                 historyReason // stop the import, for this reason (no code: go on)
	note                 historyReason // what changed, for the log and the status (no code: nothing)
}

// observeCall takes a call of method that took d (counted towards the batch) and says what follows.
func (pc *historyPacer) observeCall(method, result string, items int, singlePoint bool, d time.Duration, now time.Time) historyVerdict {
	return pc.observeCallForChat("", method, result, items, singlePoint, d, now)
}

// observeCallForChat records a call's duration for a specific chat hash. Callers pass a non-empty
// chat only when an empty deferred history response (err == nil) will actually enter the per-chat
// deferred/retry cooldown path; slow (non-very_slow) responses from fewer than
// historyDeferredGlobalChats distinct chats within the sliding window back off per chat instead of
// locking the global pacer multiplier. Advancing cursor-unknown pages, around-proof pages,
// cross-chat slowness, normal slow calls, errors, source pace hints and every very_slow call keep
// full global protection.
func (pc *historyPacer) observeCallForChat(chat, method, result string, items int, singlePoint bool, d time.Duration, now time.Time) historyVerdict {
	pc.lastCall = now
	pc.batchLeft--
	pc.callsSinceLongRest++
	day := now.In(pc.zone).Format("2006-01-02")
	if day != pc.day { // a new day: a new baseline from its first calls (yesterday's until then)
		pc.day, pc.samples = day, map[string][]time.Duration{}
	}
	// Compare successful history pages in units of 50 messages. A point probe
	// still counts for the batch and backoff, but cannot lower the page baseline.
	scale := 1.0
	if method == "history" && result == "ok" && items > historyPageLimit {
		scale = min(float64(items)/historyPageLimit, 2.5)
	}
	if s := pc.samples[method]; result == "ok" && !singlePoint && len(s) < historyBaselineCalls {
		s = append(s, time.Duration(float64(d)/scale))
		pc.samples[method] = s
		if len(s) == historyBaselineCalls {
			pc.baseline[method] = durationMedian(s)
		}
	}
	base := pc.baseline[method]
	slowAt := max(3*base, pc.pace.SlowFloor)
	verySlowAt := pc.pace.VerySlow
	if scale > 1 {
		slowAt = time.Duration(float64(slowAt) * scale)
		verySlowAt = min(time.Duration(float64(verySlowAt)*scale), max(30*time.Second, pc.pace.VerySlow))
	}
	if method == historyImageMethod {
		verySlowAt = max(3*base, pc.pace.VerySlow)
	}
	ms := func(d time.Duration) string { return strconv.FormatInt(d.Milliseconds(), 10) }
	var v historyVerdict
	v.slow = d > slowAt
	v.verySlow = d > verySlowAt
	deferredChat := ""
	if chat != "" && method == "history" && result == "deferred" && items == 0 && v.slow && !v.verySlow {
		deferredChat = chat
	}
	pc.recentDeferred = append(pc.recentDeferred, deferredChat)
	if len(pc.recentDeferred) > historySlowWindow {
		pc.recentDeferred = pc.recentDeferred[len(pc.recentDeferred)-historySlowWindow:]
	}
	isolatedDeferred := deferredChat != "" && distinctNonEmpty(pc.recentDeferred) < historyDeferredGlobalChats
	pc.recent = append(pc.recent, v.slow && !isolatedDeferred)
	if len(pc.recent) > historySlowWindow {
		pc.recent = pc.recent[len(pc.recent)-historySlowWindow:]
	}
	floor := pc.floor(now)
	switch {
	case v.verySlow:
		pc.normal = 0
		if pc.pace.VerySlowWatch > 0 && now.Before(pc.watchUntil) {
			unit, val := historyRestArg(pc.pace.VerySlowWatch)
			v.stop = NewReason("very_slow_twice", unit, val, "method", method, "ms", ms(d))
			return v
		}
		v.rest = pc.pace.VerySlowRest
		if pc.pace.VerySlowWatch > 0 {
			pc.watchUntil = now.Add(pc.pace.VerySlowRest + pc.pace.VerySlowWatch)
		} else {
			pc.watchUntil = time.Time{}
		}
		pc.mult = max(pc.mult*2, floor)
		pc.mult = min(pc.mult, pc.maxMult())
		unit, val := historyRestArg(v.rest)
		v.note = NewReason("very_slow", "method", method, "ms", ms(d), "limit", ms(verySlowAt), unit, val)
	case isolatedDeferred:
		v.isolatedDeferredSlow = true
		v.note = NewReason("slow_deferred_chat", "method", method, "ms", ms(d), "limit", ms(slowAt))
	case v.slow:
		pc.normal = 0
		if countTrue(pc.recent) >= historySlowRest {
			v.rest = historySeconds(pc.draw(pc.pace.SlowRest))
			if pc.pace.Profile == historyProfileSteady {
				pc.mult = min(max(pc.mult*2, 4), pc.maxMult())
			} else {
				pc.mult = pc.maxMult()
			}
			pc.recent = nil
			pc.recentDeferred = nil
			unit, val := historyRestArg(v.rest)
			v.note = NewReason("slow_repeated", "count", strconv.Itoa(historySlowRest), "of", strconv.Itoa(historySlowWindow), "method", method,
				"ms", ms(d), unit, val)
		} else {
			pc.mult = min(max(pc.mult*2, floor), pc.maxMult())
			v.note = NewReason("slow", "method", method, "ms", ms(d), "limit", ms(slowAt), "mult", strconv.FormatFloat(pc.mult, 'f', 1, 64))
		}
	default:
		pc.normal++
		if pc.normal >= pc.pace.NormalRun && pc.mult > floor {
			pc.normal = 0
			pc.mult = max(pc.mult*pc.pace.RecoverFactor, floor, 1)
		}
	}
	return v
}

// historyReadTimeoutReason is the deferred reason a connector gives for one chat's read that timed out.
const historyReadTimeoutReason = "read_timeout"

// restInsteadOfStop is the verdict for a second very slow call inside the watch window when that call was a
// connector's coded single-chat read timeout: another very-slow rest of the longest existing length (the pacer's
// own or the remote default, whichever is longer), a new watch window after it, and the same backoff multiplier
// step as a first very slow call. No threshold, rest or window length changes.
func (pc *historyPacer) restInsteadOfStop(method string, d time.Duration, now time.Time) historyVerdict {
	rest := max(pc.pace.VerySlowRest, historyVerySlowRest)
	var v historyVerdict
	v.slow, v.verySlow, v.rest = true, true, rest
	pc.normal = 0
	if pc.pace.VerySlowWatch > 0 {
		pc.watchUntil = now.Add(rest + pc.pace.VerySlowWatch)
	}
	pc.mult = min(max(pc.mult*2, pc.floor(now)), pc.maxMult())
	unit, val := historyRestArg(rest)
	v.note = NewReason("very_slow_timeout", "method", method, "ms", strconv.FormatInt(d.Milliseconds(), 10), unit, val)
	return v
}

// historyPaceState is what a pacer keeps across a restart (status.json): a rest or pause under way, how slowly it
// reads and why, what it watches for, its batch and long rest, today's quiet periods and baseline.
type historyPaceState struct {
	NotBefore      time.Time          `json:"not_before,omitzero"`
	Waiting        string             `json:"waiting,omitempty"` // resting, paused, quiet: what NotBefore ends
	PausedSince    time.Time          `json:"paused_since,omitzero"`
	LastCall       time.Time          `json:"last_call,omitzero"`
	Mult           float64            `json:"mult"`
	Recent         []bool             `json:"recent,omitempty"`
	RecentDeferred []string           `json:"recent_deferred,omitempty"`
	Normal         int                `json:"normal,omitempty"`
	WatchUntil     time.Time          `json:"watch_until,omitzero"`
	BatchLeft      int                `json:"batch_left"`
	NextLongRest   time.Time          `json:"next_long_rest,omitzero"`
	QuietDay       string             `json:"quiet_day,omitempty"`
	Quiet          [][2]time.Time     `json:"quiet,omitempty"`
	Day            string             `json:"day,omitempty"`
	Samples        map[string][]int64 `json:"samples,omitempty"`  // ms, a day's first calls by method
	Baseline       map[string]int64   `json:"baseline,omitempty"` // ms, by method
}

func (pc *historyPacer) snapshot() historyPaceState {
	ps := historyPaceState{NotBefore: pc.notBefore, Waiting: pc.waiting, LastCall: pc.lastCall, Mult: pc.mult, Recent: slices.Clone(pc.recent), Normal: pc.normal,
		WatchUntil: pc.watchUntil, BatchLeft: pc.batchLeft, NextLongRest: pc.nextLongRest, QuietDay: pc.quietDay, Quiet: slices.Clone(pc.quiet),
		Day: pc.day, Samples: map[string][]int64{}, Baseline: map[string]int64{}}
	if hasNonEmpty(pc.recentDeferred) {
		ps.RecentDeferred = slices.Clone(pc.recentDeferred)
	}
	for m, s := range pc.samples {
		for _, d := range s {
			ps.Samples[m] = append(ps.Samples[m], d.Milliseconds())
		}
	}
	for m, d := range pc.baseline {
		ps.Baseline[m] = d.Milliseconds()
	}
	return ps
}

// restore preserves rests and watches. A long idle period earns one recovery step.
func (pc *historyPacer) restore(ps historyPaceState, now time.Time) {
	pc.notBefore, pc.waiting, pc.notBeforeLogged = ps.NotBefore, ps.Waiting, false
	pc.nextCall = time.Time{}
	pc.lastCall = ps.LastCall
	if ps.Mult > 0 {
		pc.mult = min(max(ps.Mult, pc.mult), pc.maxMult())
		if pc.mult > pc.floor(now) && !pc.lastCall.IsZero() && now.Sub(pc.lastCall) >= historyIdleRecovery {
			pc.mult = max(1, pc.mult*pc.pace.RecoverFactor)
			pc.lastCall = time.Time{} // Do not count the same idle period again before another call.
		}
	}
	pc.recent, pc.normal = slices.Clone(ps.Recent), ps.Normal
	pc.recentDeferred = slices.Clone(ps.RecentDeferred)
	if len(pc.recentDeferred) > historySlowWindow {
		pc.recentDeferred = pc.recentDeferred[len(pc.recentDeferred)-historySlowWindow:]
	}
	if pc.pace.VerySlowWatch > 0 {
		pc.watchUntil = ps.WatchUntil
	} else {
		pc.watchUntil = time.Time{}
	}
	pc.batchLeft = ps.BatchLeft
	if ps.NextLongRest.After(now) {
		pc.nextLongRest = ps.NextLongRest
	}
	if ps.QuietDay == now.In(pc.zone).Format("2006-01-02") {
		pc.quietDay, pc.quiet = ps.QuietDay, slices.Clone(ps.Quiet)
	}
	pc.day = ps.Day
	for m, s := range ps.Samples {
		for _, ms := range s {
			pc.samples[m] = append(pc.samples[m], time.Duration(ms)*time.Millisecond)
		}
	}
	for m, ms := range ps.Baseline {
		pc.baseline[m] = time.Duration(ms) * time.Millisecond
	}
}

func durationMedian(d []time.Duration) time.Duration {
	s := slices.Clone(d)
	slices.Sort(s)
	return s[len(s)/2]
}

func countTrue(b []bool) int {
	n := 0
	for _, x := range b {
		if x {
			n++
		}
	}
	return n
}

func distinctNonEmpty(s []string) int {
	if len(s) == 0 {
		return 0
	}
	seen := make(map[string]struct{}, len(s))
	for _, x := range s {
		if x != "" {
			seen[x] = struct{}{}
		}
	}
	return len(seen)
}

func hasNonEmpty(s []string) bool {
	for _, x := range s {
		if x != "" {
			return true
		}
	}
	return false
}
