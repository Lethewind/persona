package curate

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// The correction & decision fast path (0.2.0-beta.52, expanded in v0.5, lock-free LiveDelta in v0.7):
// a correction or direct user decision made in today's assistant conversations (S1) or direct-human agent
// sessions (S3 SessionDirectHuman, plus direct non-relayed user corrections in active coding-agent S3 sessions)
// is digested within minutes and appended to live-delta.jsonl WITHOUT acquiring c.runMu or blocking on c.St.Lock(),
// so it reaches Band 0 and local recall immediately even while Daily/Weekly runs. The source cursors are not moved
// and the day is not marked read: the night's pass reads the whole day as always, draining LiveDelta in strict
// order (Drain -> Write Primary -> Publish -> Truncate) with zero double-counting.

// fastCue is what a user's correction of the assistant reads like (base cue tier: always enabled).
var fastCue = regexp.MustCompile(`不是说|说过|说了.{0,6}(遍|次)|又(来|犯|是|这样)|别再|不要再|为什么还|怎么还|怎么又|第[二三四五六]遍|以后(都|一律|别|不要)|一律|直接(做|干|往下)|别(问|来问)我|不用问|搞错|错了|你他妈|脱裤子|(?i)\b(stop|don't|do not) (ask(ing)?|do that)\b|i (already )?told you|again\?`)

// fastDecisionCue detects explicit direct user decisions and durable directives in SessionDirectHuman turns
// (e.g., "就按这个定", "切换到", "设为", "记住以后").
var fastDecisionCue = regexp.MustCompile(`就按(这个|这样|此)定|就这么定|定下来|切换到|切到|改成|改为|设为|设定为|记住(以后|下次)|从(今天|现在)起|以后都按|统一用|默认用|(?i)\b(let's go with|switch to|set it to|remember (this|from now on)|from now on)\b`)

// fastExpandedCue holds the bounded calm-correction cue set governed by the
// 7-day rolling precision circuit breaker: automatically disabled whenever trailing 7-day
// obs_kept / fast_cue_hits < 30% (store.FastCueMinPrecision).
var fastExpandedCue = regexp.MustCompile(`不要这样|下次直接|请改成|注意不要|(?i)\b(please )?(always|never) [a-z]+( [a-z]+){0,5} instead\b|\bplease don't\b|\bnext time,? (always|never|directly)\b`)

// fastFactCue detects fact-class corrections and direct core-slot updates.
// It is consulted ONLY when settle_v2 is shadow/on, so in the
// default off mode non-correction traffic pays no regex cost. The patterns are
// high-precision change/contrast/current-state phrases bound to the locked core
// slot vocabulary (career, identity, location, family, contact…); a hit only
// admits the unit to the existing bounded fast digestion (fastMost/FastSeen
// caps unchanged), and FastFactCorrectionEvents decides whether a durable
// corrections.jsonl event is actually written from the digested entries.
var fastFactCue = regexp.MustCompile(`(?i)` +
	// explicit contrast correction: "不是 A，现在是 B" / "并非 A，而是 B"
	`(不是|并非|再也不是|已经不是)[^。！？!?\n]{0,24}(而是|现在|目前|如今|其实是|是)` +
	// core slot noun + change verb
	`|(职级|级别|职称|岗位|职位|职务|角色|雇主|就职公司|所在公司|任职公司|团队|部门|所在城市|居住城市|现居|城市|老家|家乡|籍贯|出生年份?|出生年月|最高学历|学历|学位|母语|主要语言|婚姻状态|婚姻状况|伴侣状态|子女|孩子|主要项目|核心项目|主项目|联系渠道|联系方式|常用联系方式|姓名|别名|昵称)` +
	`[^。！？!?\n]{0,12}(改成|改为|换成|换了|变更为|调整为|现在是|目前是|如今是|已经是|升到|升为|调到|调去|搬到|搬去|入职|离职|加入)` +
	// direct current self statement that can conflict with a core slot current
	`|(我|本人)[^。！？!?\n]{0,16}(现在|目前|如今|最近)[^。！？!?\n]{0,12}(在|住在|工作于|任职于|担任|入职|加入|搬到|调到|是)` +
	// English equivalents
	`|(level|title|role|employer|company|team|department|city|hometown|birth year|education|degree|native language|primary language|marital status|partner status|dependents|children|primary project|contact channel|phone|email|name|alias|nickname)[^.\n]{0,16}(is now|now (at|in|a)|changed to|switched to|moved to|joined|left|not )`)

// MatchesFastFactCue reports whether a self line carries a fact-class correction
// or a direct current core-slot statement.
func MatchesFastFactCue(body string) bool {
	return fastFactCue.MatchString(body)
}

func matchesFastCue(body string, includeDecisions bool) bool {
	matched, _ := MatchesFastCue(body, includeDecisions, true)
	return matched
}

// MatchesFastCue reports whether body triggers Fast-Path and whether the match relied solely on fastExpandedCue.
// When expandedEnabled is false (e.g., 7-day rolling precision < 30%), fastExpandedCue is skipped while base cues remain active.
func MatchesFastCue(body string, includeDecisions, expandedEnabled bool) (matched bool, expandedOnly bool) {
	if fastCue.MatchString(body) {
		return true, false
	}
	if includeDecisions && fastDecisionCue.MatchString(body) {
		return true, false
	}
	if expandedEnabled && fastExpandedCue.MatchString(body) {
		return true, true
	}
	return false, false
}

const (
	// FastEvery is how often the fast path looks, when nothing else runs.
	FastEvery = 10 * time.Minute
	// fastMost is how many conversations it reads in a day at most (its cost: one daily call each).
	fastMost = 24
)

// snapshotForFast returns an immutable base State overlaid with LiveDelta without acquiring c.runMu
// or blocking on c.St.Lock() when a published Live snapshot exists.
func (c *Curator) snapshotForFast() *store.State {
	var base *store.State
	if snap := c.Live.Snapshot(); snap != nil && snap.State != nil {
		base = snap.State
	} else if c.St != nil {
		c.St.Lock()
		base = cloneFastBaseStateLocked(c.St.S, c.now())
		c.St.Unlock()
	}
	if base == nil {
		base = &store.State{Version: store.Version}
	}
	eff, _, _ := c.EffectiveState(base)
	return eff
}

func cloneFastBaseStateLocked(s *store.State, now time.Time) *store.State {
	if s == nil {
		return &store.State{Version: store.Version}
	}
	proj := s.ReadProjection(now)
	// When Live is nil (publishedGen==0), Contacts is not CoW-protected against later in-place mutations;
	// shallow-clone the contact entries so staging readers stay 100% race-free.
	if len(s.Contacts) > 0 {
		cts := make(map[string]*entry.Contact, len(s.Contacts))
		for k, ct := range s.Contacts {
			if ct != nil {
				cp := *ct
				cp.Aliases = slices.Clone(ct.Aliases)
				cp.Ties = maps.Clone(ct.Ties)
				cts[k] = &cp
			}
		}
		proj.Contacts = cts
	}
	return proj
}

// buildFastStagingStore creates a fresh ephemeral in-memory *store.Store for isolated Fast-Path digestion.
// Dir is empty and NoEvents is true so Fast-Path never writes state.json, events.jsonl, done, or ledger-state.json
// directly while Daily/Weekly owns primary storage.
func buildFastStagingStore(base *store.State, now time.Time) *store.Store {
	st := &store.State{
		Version:      store.Version,
		Installed:    now.UTC().Format(time.RFC3339),
		Done:         map[string]*store.Done{},
		Items:        map[string]*store.Item{},
		Digests:      map[string]*store.Digest{},
		Triage:       map[string]*store.TriageTag{},
		Funnel:       map[string]store.Funnel{},
		Samples:      map[string][]string{},
		Graph:        &store.Graph{Nodes: map[string]*store.Node{}, Assertions: map[string]*store.Assertion{}},
		Entries:      map[string]*entry.Entry{},
		Types:        map[entry.Facet][]entry.TypeDef{},
		Contacts:     map[string]*entry.Contact{},
		Sources:      map[string]*entry.SourceStatus{},
		Switches:     map[string]entry.SwitchSetting{},
		Cursors:      map[string]string{},
		SeenSessions: map[string]*store.SeenSession{},
		Exits:        &entry.Exits{Files: map[string]*entry.ExitFile{}},
	}
	if base != nil {
		st.Installed = base.Installed
		st.Switches = maps.Clone(base.Switches)
		if st.Switches == nil {
			st.Switches = map[string]entry.SwitchSetting{}
		}
		st.Tombstones = slices.Clone(base.Tombstones)
		if base.Onboarding != nil {
			ob := *base.Onboarding
			ob.Musts = slices.Clone(ob.Musts)
			ob.Focus = slices.Clone(ob.Focus)
			st.Onboarding = &ob
		}
		for f, defs := range base.Types {
			st.Types[f] = slices.Clone(defs)
		}
		for k, ct := range base.Contacts {
			if ct != nil {
				cp := *ct
				st.Contacts[k] = &cp
			}
		}
		for k, ss := range base.SeenSessions {
			if ss != nil {
				cp := *ss
				st.SeenSessions[k] = &cp
			}
		}
		st.ShareQuoteHintsFrom(base)
		for k, src := range base.Sources {
			if src != nil {
				cp := *src
				st.Sources[k] = &cp
			}
		}
		st.Cursors = maps.Clone(base.Cursors)
		if st.Cursors == nil {
			st.Cursors = map[string]string{}
		}
	}
	return &store.Store{
		Dir:      "",
		S:        st,
		Now:      func() time.Time { return now },
		NoEvents: true,
	}
}

// fastLineVisible is the single admission predicate for raw lines read by the
// fast path. Privacy keywords and blocked senders are excluded before cue
// matching and before Shown is built, using the same matchers as regular triage.
// The fast path applies them per line and is intentionally stricter: regular
// triage can still include blocked-sender lines after the owner has spoken,
// while the fast path never sends a blocked sender's line to the model.
func fastLineVisible(body, speaker string, cfg Config) bool {
	if triage.PrivateLine(body, cfg.PrivateKeywords) {
		return false
	}
	return !triage.BlockedSender(speaker, cfg.BlockSenders)
}

type fastUnitScan struct {
	top         int
	hitBase     bool
	hitExpanded bool
	hitFact     bool
	factCueHits int
}

// scanFastUnitCues advances the unit cursor and evaluates cues only on lines
// admitted by fastLineVisible. Keeping the counters here makes the privacy
// gate unconditional for every cue family.
func scanFastUnitCues(u *Unit, last int, chatBlocked, includeDecisions, expandedEnabled, factCueEnabled bool, cfg Config) fastUnitScan {
	scan := fastUnitScan{top: last}
	for _, l := range u.Lines {
		if l.N <= last {
			continue
		}
		scan.top = max(scan.top, l.N)
		// Blocked conversations, private lines and blocked senders may advance
		// the cursor, but they must neither trigger a cue nor become visible
		// to the extraction model.
		if chatBlocked || !fastLineVisible(l.Body, l.Speaker, cfg) {
			continue
		}
		if u.Who[l.N] != entry.WhoSelf || strings.HasPrefix(l.Body, relay.RelayedMark) {
			continue
		}
		if matched, expOnly := MatchesFastCue(l.Body, includeDecisions, expandedEnabled); matched {
			if expOnly {
				scan.hitExpanded = true
			} else {
				scan.hitBase = true
			}
		}
		// Match fact-class correction or direct core-slot statement cues.
		if factCueEnabled && MatchesFastFactCue(l.Body) {
			scan.hitFact = true
			scan.factCueHits++
		}
	}
	return scan
}

// RunFast looks at today's assistant conversations (S1) and direct-human/coding-agent sessions (S3)
// past where it last stopped and digests those where the user corrected or directed the assistant.
//
// Concurrency: RunFast NEVER acquires c.runMu and NEVER blocks on c.St.Lock().
// All extracted observations, Band 0 hot-slot tags (filtered by entry.PassesBand0SecondaryGate),
// FastSeen cursors, and daily fast_cue_hits -> obs_kept telemetry are durably appended to
// live-delta.jsonl so they are immediately visible on local exits even while Daily/Weekly holds runMu.
// When idle (TryLockPrimary succeeds), RunFast opportunistically drains LiveDelta into primary state.
func (c *Curator) RunFast(ctx context.Context) (int, error) {
	if c.Model == nil {
		return 0, nil
	}
	c.fastMu.Lock()

	now := c.now()
	day := now.In(c.loc()).Format("2006-01-02")
	nowRFC := now.UTC().Format(time.RFC3339)

	base := c.snapshotForFast()
	baseForgetEpoch := base.ForgetEpoch
	effectiveSeen := maps.Clone(base.FastSeen)
	if effectiveSeen == nil {
		effectiveSeen = map[string]int{}
	}
	fsSeen, fsCue := c.St.FastSeenOverlay()
	for k, v := range fsSeen {
		if v > effectiveSeen[k] {
			effectiveSeen[k] = v
		}
	}
	staleFastSeen := false
	for k := range effectiveSeen {
		if !strings.HasSuffix(k, "@"+day) {
			delete(effectiveSeen, k)
			staleFastSeen = true
		}
	}
	reads := effectiveSeen["@reads@"+day]
	if reads >= fastMost {
		if staleFastSeen {
			if err := c.St.RecordFastSeen(day, nil, nil); err != nil {
				c.fastMu.Unlock()
				return 0, err
			}
		}
		c.fastMu.Unlock()
		return 0, nil
	}

	// Evaluate the 7-day rolling precision gate (< 30% auto-disables expanded cues).
	telemetry := mergeFastCueTelemetry(base.FastCueTelemetry, fsCue)
	precReport := store.EvaluateFastCuePrecision(telemetry, day)
	expandedEnabled := !precReport.ExpandedDisabled

	// Build an isolated staging store + curator so RunFast NEVER contends on c.St.S or RunDaily's sources.Source.
	stageSt := buildFastStagingStore(base, now)
	stageSrc := c.Src
	var stageCollect Collector
	if wrapped, ok := c.Src.(*srcs.Source); ok {
		cloned := wrapped.CloneForFast()
		stageSrc = cloned
		stageCollect = cloned
	}
	stageC := c.CloneForIsolatedRun(stageSt, stageSrc)
	stageC.Collect = stageCollect
	stageC.collectBegin(day)

	units, refusedSkipped, err := stageC.unitsWhereForKindsWithStats(ctx, day, []string{"chats", srcs.KindAgents}, func(kind, id string) bool {
		return (kind == "chats" && strings.HasPrefix(id, "persona-")) || kind == srcs.KindAgents
	})
	if err != nil {
		c.fastMu.Unlock()
		return 0, err
	}
	c.Live.SetReadRefused("fast", day, refusedSkipped)

	owner := stageC.ownerNames(ctx)
	known := stageC.knownEntities(ctx)
	b := stageC.builder(day, owner)
	usage := &bufferedUsage{}
	metered := &model.Metered{Model: c.Model, Usage: usage, Day: day}
	run := &store.Run{
		ID:      fmt.Sprintf("fast-%s-%d", day, now.Unix()),
		Kind:    "fast",
		Period:  day,
		Started: nowRFC,
		Counts:  map[string]int{},
	}
	if !expandedEnabled {
		run.Counts["fast_cue_expanded_disabled"] = 1
	}

	var (
		n               int
		cueHits         int
		obsKeptTotal    int
		expCueHits      int
		expObsKeptTotal int
		seenUpdates     = map[string]int{}
		deltaBatch      []store.LiveDeltaEvent
	)

	// The fact-class cue expansion and corrections.jsonl writing are
	// active only under settle_v2 shadow/on. In off mode the per-line fact
	// matcher is never consulted (short-circuit) and no correction events are
	// derived, so regular non-correction traffic has zero added cost.
	cfg := c.Config()
	factCueEnabled := cfg.SettleV2Active()
	factCueHits := 0

	for i := range units {
		if ctx.Err() != nil {
			break
		}
		u := &units[i]
		code := unitCode(u)
		if code != entry.SrcAssistant && code != entry.SrcAgent {
			continue
		}
		sessionCls := UnitSessionClass(u, stageSt.S)
		if sessionCls == entry.SessionScheduled {
			continue
		}
		if code == entry.SrcAgent && sessionCls == entry.SessionDispatchedTask {
			continue
		}
		setSessionClassTag(u, sessionCls)
		includeDecisions := sessionCls == entry.SessionDirectHuman
		key := u.Ref + "@" + day
		last := effectiveSeen[key]
		chatBlocked := triage.BlockedChat(cfg.BlockChats, u.Meta.ID, u.Meta.Name)
		scan := scanFastUnitCues(u, last, chatBlocked, includeDecisions, expandedEnabled, factCueEnabled, cfg)
		top := scan.top
		factCueHits += scan.factCueHits
		hit := scan.hitBase || scan.hitExpanded || scan.hitFact
		expandedOnly := scan.hitExpanded && !scan.hitBase
		if !hit || reads+n >= fastMost {
			if ctx.Err() == nil && top != last {
				effectiveSeen[key] = top
				seenUpdates[key] = top
			}
			continue
		}
		d := triage.Decision{
			Chat: u.Ref, Name: u.Meta.Name, Kind: u.Meta.Kind, Rule: "fast",
			Action: triage.Include, Tier: triage.TierOwn, Shown: map[int]bool{},
		}
		for _, l := range u.Lines {
			if !fastLineVisible(l.Body, l.Speaker, cfg) {
				continue
			}
			d.Shown[l.N] = true
		}
		if len(d.Shown) == 0 {
			// Defensive fail-closed check: never digest an empty or fully private unit.
			continue
		}
		prevUpdated := make(map[string]string, len(stageSt.S.Entries))
		for id, e := range stageSt.S.Entries {
			prevUpdated[id] = e.Updated
		}
		stageC.fastObsSink = map[string][]entry.ClaimObs{}
		obsBefore := run.Counts["obs_kept"]
		for _, p := range dailyParts(u, d) {
			if ctx.Err() != nil {
				break
			}
			if err := stageC.batch("daily", u, p.d, p.part, 0, run, func(d triage.Decision, part string) error {
				return stageC.digest(ctx, metered, b, u, d, part, owner, known, run)
			}); err != nil {
				c.logf("fast path: %s: %v", u.Meta.Name, err)
				break
			}
		}
		if ctx.Err() != nil {
			// The digest did not finish: do not advance this unit's cursor or count it as a completed cue.
			break
		}
		if top != last {
			effectiveSeen[key] = top
			seenUpdates[key] = top
		}
		obsDelta := run.Counts["obs_kept"] - obsBefore
		cueHits++
		obsKeptTotal += obsDelta
		if expandedOnly {
			expCueHits++
			expObsKeptTotal += obsDelta
		}

		// Apply the Band 0 secondary gate: ONLY direct self-correction or durable=true
		// excluding one_off, ephemeral, adhoc_shell, and grant_or_relax may receive fast_hot:<day>.
		// Entries failing the gate still enter LiveDelta for recall visibility without taking a Band 0 slot.
		touchedIDs := make([]string, 0, len(stageSt.S.Entries))
		for id, e := range stageSt.S.Entries {
			if e == nil || prevUpdated[id] == e.Updated || !e.Live() {
				continue
			}
			touchedIDs = append(touchedIDs, id)
		}
		slices.Sort(touchedIDs)
		for _, id := range touchedIDs {
			e := stageSt.S.Entries[id].Clone()
			isFastHot := false
			if entry.KindOf(e) == entry.KindRules {
				if entry.PassesBand0SecondaryGate(e) {
					entry.SetFastHot(e, day)
					isFastHot = true
					run.Counts["fast_hot_marked"]++
				} else {
					run.Counts["fast_hot_gated_out"]++
				}
			}
			deltaBatch = append(deltaBatch, store.LiveDeltaEvent{
				Kind:            store.LiveDeltaFastObserve,
				At:              nowRFC,
				Day:             day,
				RunID:           run.ID,
				Entry:           e,
				FastHot:         isFastHot,
				BaseForgetEpoch: baseForgetEpoch,
				ClaimObs:        stageC.fastObsSink[id],
			})
		}
		n++
	}

	// Fact-class correction derivation and mode gate (see
	// recordFastFactCorrections): only "on" persists to corrections.jsonl;
	// shadow records the derived count as telemetry and never writes the
	// authoritative log. The explicit mark-wrong/page verdict tombstones in
	// marks.go are independent and persist in every mode.
	if factCueEnabled {
		c.recordFastFactCorrections(base, stageSt.S, run, nowRFC)
		if factCueHits > 0 {
			run.Counts["fast_fact_cue_hits"] = factCueHits
		}
	}

	if refusedSkipped > 0 {
		run.Counts["read_refused_skipped"] = refusedSkipped
	}
	if n > 0 {
		seenUpdates["@reads@"+day] = reads + n
		run.Counts["fast_units"] = n
		run.Counts["fast_cue_hits"] = cueHits
		run.Counts["fast_cue_obs_kept"] = obsKeptTotal
		if expCueHits > 0 {
			run.Counts["fast_cue_expanded_hits"] = expCueHits
			run.Counts["fast_cue_expanded_kept"] = expObsKeptTotal
		}
		run.Counts["model_calls"] = metered.CallsCount()
		run.Finished = c.now().UTC().Format(time.RFC3339)
		if refusedSkipped > 0 {
			c.logf("fast path %s: read %d conversation(s) with a correction, %d call(s), skipped %d refused", day, n, metered.CallsCount(), refusedSkipped)
		} else {
			c.logf("fast path %s: read %d conversation(s) with a correction, %d call(s)", day, n, metered.CallsCount())
		}
	} else if refusedSkipped > 0 {
		c.logf("fast path %s: 0 correction(s), skipped %d refused conversation(s)", day, refusedSkipped)
	}
	if len(seenUpdates) > 0 {
		deltaBatch = append(deltaBatch, store.LiveDeltaEvent{
			Kind:     store.LiveDeltaFastSeen,
			At:       nowRFC,
			Day:      day,
			RunID:    run.ID,
			FastSeen: seenUpdates,
		})
	}
	if cueHits > 0 {
		deltaBatch = append(deltaBatch, store.LiveDeltaEvent{
			Kind:            store.LiveDeltaFastCueStat,
			At:              nowRFC,
			Day:             day,
			RunID:           run.ID,
			CueDay:          day,
			CueHits:         cueHits,
			ObsKept:         obsKeptTotal,
			ExpandedCueHits: expCueHits,
			ExpandedObsKept: expObsKeptTotal,
		})
	}

	hasObserve := false
	for _, ev := range deltaBatch {
		if ev.Kind == store.LiveDeltaFastObserve {
			hasObserve = true
			break
		}
	}

	// Pure cursor / cue-stat updates (0 substantive LiveDeltaFastObserve entries) NEVER touch
	// live-delta.jsonl, liveDeltaChangeHook() (invalidateMemoryCaches), state.json, Publish, or Reclaim.
	// Cursors are atomically persisted to the lightweight fast-seen.json sidecar and synced on the next
	// substantive write or daily pass.
	stopped := ctx.Err() != nil
	if !hasObserve {
		if len(seenUpdates) > 0 || cueHits > 0 || staleFastSeen {
			var cueDelta *store.FastCueDelta
			if cueHits > 0 {
				cueDelta = &store.FastCueDelta{
					Day:             day,
					CueHits:         cueHits,
					ObsKept:         obsKeptTotal,
					ExpandedCueHits: expCueHits,
					ExpandedObsKept: expObsKeptTotal,
				}
			}
			if err := c.St.RecordFastSeen(day, seenUpdates, cueDelta); err != nil {
				c.fastMu.Unlock()
				return n, err
			}
		}
		c.fastMu.Unlock()
		if stopped {
			return n, ctx.Err()
		}
		return n, nil
	}

	// Step A: Durably append substantive observations (plus cursors/telemetry) to live-delta.jsonl
	// WITHOUT acquiring c.runMu or c.St.Lock().
	if _, _, err := c.St.LiveDelta().AppendBatch(deltaBatch); err != nil {
		c.fastMu.Unlock()
		return n, err
	}
	if len(seenUpdates) > 0 || staleFastSeen {
		_ = c.St.RecordFastSeen(day, seenUpdates, nil)
	}
	if fn := c.liveDeltaChangeHook(); fn != nil {
		fn()
	}
	c.fastMu.Unlock()

	// Step B: Opportunistic non-blocking drain ONLY when idle (both runMu and St.Lock immediately free).
	// If Daily/Weekly holds runMu, return immediately; LiveDelta already serves all exits and will be
	// drained atomically on the next primary commit. A cancelled shutdown never starts a state save/publish.
	if stopped || ctx.Err() != nil {
		return n, ctx.Err()
	}
	if err := c.tryDrainFastRun(day, run, usage, n > 0, staleFastSeen); err != nil {
		return n, err
	}
	return n, nil
}

func mergeFastCueTelemetry(base, extra map[string]*store.FastCueDayStats) map[string]*store.FastCueDayStats {
	if len(extra) == 0 {
		return base
	}
	out := make(map[string]*store.FastCueDayStats, len(base)+len(extra))
	for d, st := range base {
		if st != nil {
			cp := *st
			out[d] = &cp
		}
	}
	for d, st := range extra {
		if st != nil {
			out = store.RecordFastCueDayStats(out, d, st.CueHits, st.ObsKept, st.ExpandedCueHits, st.ExpandedObsKept)
		}
	}
	return out
}

func (c *Curator) tryDrainFastRun(day string, run *store.Run, usage *bufferedUsage, recordRun, pruneStale bool) error {
	unlock, ok := c.TryLockPrimary()
	if !ok {
		return nil
	}
	defer unlock()
	c.St.BeginEventBatch()
	defer func() { _ = c.St.EndEventBatch() }()

	drainSeq, applied, err := c.drainLiveDeltaKeepEpochsLocked()
	if err != nil {
		return err
	}
	dirty := applied > 0
	if pruneStale && len(c.St.S.FastSeen) > 0 {
		for k := range c.St.S.FastSeen {
			if !strings.HasSuffix(k, "@"+day) {
				delete(c.St.S.FastSeen, k)
				dirty = true
			}
		}
	}
	if usage != nil {
		usage.Flush(c.St)
	}
	if recordRun && run != nil {
		c.St.S.Runs = append(c.St.S.Runs, run)
		dirty = true
	}
	var stage1 func() error
	if dirty || drainSeq > 0 {
		stage1 = c.St.Save
	}
	_, err = c.commitTwoPhaseLocked(stage1, drainSeq)
	return err
}

// fastReads is how many conversations the fast path read today.
func (c *Curator) fastReads(day string) int {
	n := c.St.S.FastSeen["@reads@"+day]
	if fsSeen, _ := c.St.FastSeenOverlay(); fsSeen != nil {
		if v := fsSeen["@reads@"+day]; v > n {
			n = v
		}
	}
	return n
}
