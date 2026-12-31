package notifygate

// Randomized rapid property tests for the notify gate: low-distraction grading,
// the decision-rights gate (escalation, suppression and gating monotonicity),
// the one-time owner_quote verification, phone_notify grading and attention
// modes, attention decay storage bounds/idempotency, park-watch authority and
// track push caps.
//
// Every expected value comes from an independent declarative oracle in this
// file that restates the documented contract; no oracle calls the production
// helper it checks. Deterministic witnesses cover every branch first, then
// rapid.Check explores bounded random inputs against the same assertions and
// branch hit counters fail closed if any witness branch is never reached.
//
// Pure and deterministic: no sleeps, no skips, no goroutines.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/attentiondecay"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/urgentcall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const (
	rapidNGScheduledCard  = "test_scheduled"
	rapidNGOwnerAskedCard = "test_owner_asked"
)

// rapidNGHits counts reached branches and fails closed when a required branch
// was never exercised.
type rapidNGHits map[string]int

func (h rapidNGHits) hit(name string) { h[name]++ }

func (h rapidNGHits) require(tb rapidNGTB, names ...string) {
	tb.Helper()
	for _, name := range names {
		if h[name] == 0 {
			tb.Fatalf("branch %q was never reached (hits=%v)", name, map[string]int(h))
		}
	}
}

// rapidNGPushLevelRank restates trackdispatch.PushLevelRank: P1 is 1, P2 is
// 2, and every other value (P0, empty, unknown) ranks 0.
func rapidNGPushLevelRank(level string) int {
	switch level {
	case assistantwire.LevelP1:
		return 1
	case assistantwire.LevelP2:
		return 2
	default:
		return 0
	}
}

// rapidNGLoudnessRank orders levels by how much they interrupt: P0 is 0, P1
// (and the empty/unknown level that implies P1) is 1, P2 is 2.
func rapidNGLoudnessRank(level string) int {
	switch level {
	case assistantwire.LevelP0:
		return 0
	case assistantwire.LevelP2:
		return 2
	default:
		return 1
	}
}

func rapidNGImpliedLevel(kind, level string) string {
	if level != "" {
		return level
	}
	if kind == assistantwire.NotifyDone {
		return assistantwire.LevelP2
	}
	return assistantwire.LevelP1
}

// rapidNGCappedLevel restates trackdispatch.CappedLevel: a limit of P0 or none
// leaves the level alone; otherwise a louder implied level is lowered to limit.
func rapidNGCappedLevel(kind, level, limit string) string {
	if rapidNGPushLevelRank(limit) == 0 || rapidNGPushLevelRank(rapidNGImpliedLevel(kind, level)) >= rapidNGPushLevelRank(limit) {
		return level
	}
	return limit
}

func rapidNGCardPush(n assistantwire.Notification) bool {
	return n.Interaction != nil || n.Todo != nil || n.Kind == assistantwire.NotifyInput || n.Kind == assistantwire.NotifyDecide
}

func rapidNGSetForce(h *fakeHost, force *bool) {
	h.quiet.mu.Lock()
	h.quiet.force = force
	h.quiet.mu.Unlock()
}

func rapidNGSetAttention(h *fakeHost, a assistantwire.Attention) {
	h.mu.Lock()
	h.attention = a
	h.mu.Unlock()
}

// rapidNGQuietOracle restates QuietModeOn and LeaderReportLevel.
func rapidNGQuietOracle(force *bool, helloQuiet bool, attn assistantwire.Attention, kind string) (bool, string) {
	on := false
	if force != nil {
		on = *force
	} else {
		on = helloQuiet || (attn.Mode != "" && attn.Mode != assistantwire.AttentionNormal)
	}
	if !on {
		return false, ""
	}
	if kind == assistantwire.LeaderDecision {
		return true, assistantwire.LevelP0
	}
	return true, assistantwire.LevelP1
}

func rapidNGCheckQuiet(tb rapidNGTB, h *fakeHost, g *Component, force *bool, helloQuiet bool, attn assistantwire.Attention, kind string, hits rapidNGHits) {
	tb.Helper()
	wantOn, wantLevel := rapidNGQuietOracle(force, helloQuiet, attn, kind)
	gotOn := g.QuietModeOn(context.Background())
	if gotOn != wantOn {
		tb.Fatalf("QuietModeOn = %v, want %v (force=%v hello=%v attention=%+v)", gotOn, wantOn, force, helloQuiet, attn)
	}
	gotLevel := g.LeaderReportLevel(context.Background(), kind)
	if gotLevel != wantLevel {
		tb.Fatalf("LeaderReportLevel(%q) = %q, want %q (force=%v hello=%v attention=%+v)", kind, gotLevel, wantLevel, force, helloQuiet, attn)
	}
	if force != nil {
		hits.hit("force_override")
	} else {
		hits.hit("no_force")
		if helloQuiet {
			hits.hit("hello_quiet")
		}
		if attn.Mode != "" && attn.Mode != assistantwire.AttentionNormal {
			hits.hit("attention_active")
		}
	}
	if wantOn {
		hits.hit("quiet_on")
	} else {
		hits.hit("quiet_off")
	}
	if kind == assistantwire.LeaderDecision {
		hits.hit("kind_decision")
	} else {
		hits.hit("kind_other")
	}
}

// TestRapidQuietModeAndLeaderGrading covers QuietModeOn and LeaderReportLevel
// across the force override, hub switch, attention modes and leader kinds.
func TestRapidQuietModeAndLeaderGrading(t *testing.T) {
	hits := rapidNGHits{}
	helloKinds := []string{assistantwire.LeaderProgress, assistantwire.LeaderReached, assistantwire.LeaderDecision, assistantwire.LeaderStuck, "unknown"}
	attnModes := []assistantwire.Attention{
		{}, {Mode: assistantwire.AttentionNormal}, {Mode: assistantwire.AttentionFragment},
		{Mode: assistantwire.AttentionImmersive}, {Mode: assistantwire.AttentionQuiet}, {Mode: "custom"},
	}

	// Deterministic witnesses: override true/false/unset over quiet on/off and active modes.
	for _, force := range []*bool{nil, ptrBool(true), ptrBool(false)} {
		for _, quiet := range []bool{false, true} {
			for _, attn := range attnModes {
				h := newFakeHost(t)
				rapidNGSetForce(h, force)
				h.SetHello(assistantwire.Hello{QuietPush: quiet})
				rapidNGSetAttention(h, attn)
				g := h.gate()
				for _, kind := range helloKinds {
					rapidNGCheckQuiet(t, h, g, force, quiet, attn, kind, hits)
				}
			}
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		h := newFakeHost(t)
		forceKind := rapid.IntRange(0, 2).Draw(rt, "forceKind")
		var force *bool
		switch forceKind {
		case 1:
			v := true
			force = &v
			hits.hit("witness_force_true")
		case 2:
			v := false
			force = &v
			hits.hit("witness_force_false")
		}
		quiet := rapid.Bool().Draw(rt, "helloQuiet")
		attn := attnModes[rapid.IntRange(0, len(attnModes)-1).Draw(rt, "attentionMode")]
		kind := helloKinds[rapid.IntRange(0, len(helloKinds)-1).Draw(rt, "leaderKind")]
		rapidNGSetForce(h, force)
		h.SetHello(assistantwire.Hello{QuietPush: quiet})
		rapidNGSetAttention(h, attn)
		rapidNGCheckQuiet(rt, h, h.gate(), force, quiet, attn, kind, hits)
	})
	hits.require(t, "force_override", "no_force", "hello_quiet", "attention_active", "quiet_on", "quiet_off", "kind_decision", "kind_other", "witness_force_true", "witness_force_false")
}

type rapidNGTB interface {
	Helper()
	Fatalf(string, ...any)
}

func ptrBool(v bool) *bool { return &v }

// rapidNGTrack is one generated registered track.
type rapidNGTrack struct {
	slug     string
	cap      string
	archived bool
}

// rapidNGScenario is a declarative notify-gate input scenario. Fixed host facts
// are shared by every scenario: main conversation "main-chat", background
// supervisor "sup-chat", and Inbox twin "twin-chat".
type rapidNGScenario struct {
	machine    string
	session    string
	rawLevel   string
	ownerQuote string
	tasks      []schedule.Task
	originFor  string // task id recorded as origin-chat's origin task
	watching   bool   // watch-chat is running an external watch wake
	briefing   bool   // brief-chat is a verified scheduled briefing turn
	parkKind   int    // 0 no port, 1 hit, 2 miss, 3 error
	tracks     []rapidNGTrack
	space      string // scenario session's space: "", "t0", "t1", "unknown", "missing"
}

const (
	rapidNGMainChat = "main-chat"
	rapidNGSupChat  = "sup-chat"
	rapidNGTwinChat = "twin-chat"
)

func rapidNGOwnerSubscribed(t schedule.Task) bool {
	if t.PageID != "" || t.TodoID != "" || t.WorkoutID != "" || t.Internal || t.Visitor || t.DMVisitor != "" {
		return false
	}
	return t.CreatedBy != "device"
}

func (sc rapidNGScenario) internalCaller(session string) bool {
	if session == "" {
		return false
	}
	if session == rapidNGTwinChat {
		return true
	}
	return rapidNGSupChat != "" && session == rapidNGSupChat && session != rapidNGMainChat
}

func (sc rapidNGScenario) anyCapped() bool {
	for _, t := range sc.tracks {
		if !t.archived && rapidNGPushLevelRank(t.cap) > 0 {
			return true
		}
	}
	return false
}

func (sc rapidNGScenario) trackCap() string {
	if sc.session == "" || !sc.anyCapped() {
		return ""
	}
	if sc.space == "" || sc.space == "unknown" {
		return ""
	}
	space := sc.space
	if space == "missing" {
		space = "zz"
	}
	for _, t := range sc.tracks {
		if t.slug == space {
			return t.cap
		}
	}
	return ""
}

func (sc rapidNGScenario) cappedLevel() string {
	cap := sc.trackCap()
	if cap == "" {
		return sc.rawLevel
	}
	return rapidNGCappedLevel(assistantwire.NotifyPush, sc.rawLevel, cap)
}

func (sc rapidNGScenario) ownerSubscribedScheduled() bool {
	if sc.session == "" {
		return false
	}
	for _, t := range sc.tasks {
		if t.RunSessionID == sc.session && (sc.machine == "" || t.RunMachineID == "" || t.RunMachineID == sc.machine) {
			return rapidNGOwnerSubscribed(t)
		}
	}
	if sc.session == "origin-chat" && sc.originFor != "" {
		for _, t := range sc.tasks {
			if t.ID == sc.originFor {
				return rapidNGOwnerSubscribed(t)
			}
		}
	}
	return false
}

func (sc rapidNGScenario) externalWatch() bool {
	return sc.session == "watch-chat" && sc.watching
}

// parkWatch returns the expected authority and the expected store call count.
func (sc rapidNGScenario) parkWatch(alreadySubscribed bool) (bool, int) {
	if alreadySubscribed || sc.session == "" || sc.internalCaller(sc.session) || sc.parkKind == 0 {
		return false, 0
	}
	return sc.parkKind == 1, 1
}

func (sc rapidNGScenario) classify(includeBriefing bool, defaultSource string, hits rapidNGHits) (Decision, int) {
	capped := sc.cappedLevel()
	if capped != sc.rawLevel {
		hits.hit("capped_lowered")
	} else {
		hits.hit("capped_unchanged")
	}
	switch sc.rawLevel {
	case assistantwire.LevelP0:
		hits.hit("raw_p0")
	case assistantwire.LevelP1:
		hits.hit("raw_p1")
	case assistantwire.LevelP2:
		hits.hit("raw_p2")
	default:
		hits.hit("raw_empty")
	}
	briefing := includeBriefing && sc.session == "brief-chat" && sc.briefing && sc.machine == "box"
	if briefing {
		hits.hit("briefing_on")
		return Decision{GateClass: assistantwire.PushGateSubscribed, CardSource: rapidNGScheduledCard, CappedLevel: capped, ScheduledBriefing: true}, 0
	}
	hits.hit("briefing_off")
	unverifiedP0 := sc.rawLevel == assistantwire.LevelP0
	if capped == assistantwire.LevelP2 {
		hits.hit("p2_cap_silent")
		if unverifiedP0 {
			hits.hit("unverified_p0_held")
		}
		return Decision{GateClass: assistantwire.PushGateSilent, CardSource: defaultSource, CappedLevel: capped, HeldReason: assistantwire.PushHeldDecisionGate, UnverifiedP0: unverifiedP0}, 0
	}
	sub := sc.ownerSubscribedScheduled()
	if sub {
		hits.hit("subscribed_task")
	}
	ext := sc.externalWatch()
	if ext {
		hits.hit("subscribed_watch")
	}
	park, parkCalls := sc.parkWatch(sub || ext)
	if park {
		hits.hit("subscribed_park")
	}
	if !sub && !ext && !park && sc.parkKind == 1 && sc.internalCaller(sc.session) {
		hits.hit("internal_park_excluded")
	}
	if sub || ext || park {
		return Decision{GateClass: assistantwire.PushGateSubscribed, CardSource: rapidNGScheduledCard, CappedLevel: capped}, parkCalls
	}
	hits.hit("not_subscribed")
	reason := assistantwire.PushHeldDecisionGate
	if strings.TrimSpace(sc.ownerQuote) != "" {
		hits.hit("quote_unverified_hold")
		reason = assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	level := capped
	if level == assistantwire.LevelP0 {
		level = assistantwire.LevelP1
	}
	if unverifiedP0 {
		hits.hit("unverified_p0_held")
	}
	hits.hit("silent_plain")
	return Decision{GateClass: assistantwire.PushGateSilent, CardSource: defaultSource, CappedLevel: level, HeldReason: reason, UnverifiedP0: unverifiedP0}, parkCalls
}

func (sc rapidNGScenario) build(tb rapidNGTB, t *testing.T) (*fakeHost, *Component, *parkHitStore) {
	tb.Helper()
	h := newFakeHost(t)
	h.mu.Lock()
	h.main, h.supervisor = rapidNGMainChat, rapidNGSupChat
	h.inbox[rapidNGTwinChat] = true
	h.mu.Unlock()
	if sc.watching {
		h.mu.Lock()
		h.watching["watch-chat"] = true
		h.mu.Unlock()
	}
	h.setTasks(t, sc.tasks, nil)
	if sc.originFor != "" {
		h.mu.Lock()
		h.taskOrigins["origin-chat"] = sc.originFor
		h.mu.Unlock()
	}
	h.mu.Lock()
	for _, tr := range sc.tracks {
		h.tracks = append(h.tracks, fakeTrack{slug: tr.slug, archived: tr.archived, pushCap: tr.cap})
	}
	if sc.session != "" {
		switch sc.space {
		case "unknown":
			h.spaceUnknown[sc.session] = true
		case "missing":
			h.spaces[sc.session] = "zz"
		case "t0", "t1":
			h.spaces[sc.session] = sc.space
		}
	}
	h.mu.Unlock()
	if sc.session == "brief-chat" && sc.briefing && sc.machine == "box" {
		h.setBriefingTurn("box", "brief-chat", time.Now().UTC(), "Morning briefing", true)
	}
	var store *parkHitStore
	if sc.parkKind != 0 {
		store = &parkHitStore{MemStore: &platformtest.MemStore{}, hit: sc.parkKind == 1}
		if sc.parkKind == 3 {
			store.err = errors.New("db down")
		}
		h.SetStore(store)
	}
	return h, h.gate(), store
}

func rapidNGCompareDecision(tb rapidNGTB, got, want Decision) {
	tb.Helper()
	if got.GateClass != want.GateClass || got.CardSource != want.CardSource || got.CappedLevel != want.CappedLevel ||
		got.HeldReason != want.HeldReason || got.ConsumeQuoteKey != want.ConsumeQuoteKey ||
		got.ScheduledBriefing != want.ScheduledBriefing || got.UnverifiedP0 != want.UnverifiedP0 ||
		got.Hush != want.Hush || got.Decay != nil || got.Quote != nil {
		tb.Fatalf("Decision = %+v, want %+v", got, want)
	}
}

func rapidNGCheckClassify(tb rapidNGTB, t *testing.T, sc rapidNGScenario, hits rapidNGHits, now time.Time) {
	tb.Helper()
	_, g, store := sc.build(tb, t)
	want, parkCalls := sc.classify(true, "notify_user", hits)
	got := g.Classify(context.Background(), sc.machine, sc.session, sc.rawLevel, sc.ownerQuote, "notify_user", now)
	rapidNGCompareDecision(tb, got, want)
	if store != nil {
		if store.calls != parkCalls {
			tb.Fatalf("park-watch store calls = %d, want %d (session=%q machine=%q)", store.calls, parkCalls, sc.session, sc.machine)
		}
		if parkCalls == 1 {
			if store.gotM != sc.machine || store.gotS != sc.session || store.gotAge != parkWatchHitWindow {
				tb.Fatalf("park-watch store args = %q/%q age %v, want %q/%q age %v", store.gotM, store.gotS, store.gotAge, sc.machine, sc.session, parkWatchHitWindow)
			}
		}
	}
	// Independent monotonicity invariants on the gate result.
	if rapidNGLoudnessRank(got.CappedLevel) < rapidNGLoudnessRank(want.CappedLevel) {
		tb.Fatalf("capped level %q is louder than %q", got.CappedLevel, want.CappedLevel)
	}
	if got.CappedLevel != sc.rawLevel && rapidNGLoudnessRank(got.CappedLevel) < rapidNGLoudnessRank(sc.rawLevel) {
		tb.Fatalf("capped level %q is louder than raw level %q", got.CappedLevel, sc.rawLevel)
	}
	if got.GateClass == assistantwire.PushGateSubscribed && got.HeldReason != "" {
		tb.Fatalf("subscribed decision carries held reason %q", got.HeldReason)
	}
	if got.UnverifiedP0 && got.GateClass == assistantwire.PushGateSubscribed {
		tb.Fatalf("unverified P0 was treated as subscribed: %+v", got)
	}
	if got.GateClass == assistantwire.PushGateSilent && got.UnverifiedP0 && got.CappedLevel == assistantwire.LevelP0 {
		tb.Fatalf("unverified P0 kept P0 level: %+v", got)
	}
	if sc.rawLevel == assistantwire.LevelP0 && got.GateClass == assistantwire.PushGateSubscribed {
		// Only a verified source may lift P0 to subscribed.
		sub := sc.ownerSubscribedScheduled() || sc.externalWatch()
		brief := sc.session == "brief-chat" && sc.briefing && sc.machine == "box"
		if !sub && !brief && sc.parkKind != 1 {
			tb.Fatalf("unreferenced P0 became subscribed: %+v", got)
		}
	}
}

func rapidNGWitnessScenarios() []rapidNGScenario {
	owner := schedule.Task{ID: "rt_a", Title: "A", Repeat: schedule.RepeatDaily, Enabled: true, RunMachineID: "box", RunSessionID: "task-chat"}
	internal := schedule.Task{ID: "rt_a", Title: "A", Repeat: schedule.RepeatDaily, Enabled: true, Internal: true, RunMachineID: "box", RunSessionID: "task-chat"}
	device := schedule.Task{ID: "rt_a", Title: "A", Repeat: schedule.RepeatDaily, Enabled: true, CreatedBy: "device", RunMachineID: "box", RunSessionID: "task-chat"}
	return []rapidNGScenario{
		{machine: "box", session: "side-chat"},
		{machine: "box", session: "task-chat", tasks: []schedule.Task{owner}},
		{machine: "box", session: "task-chat", tasks: []schedule.Task{internal}, rawLevel: assistantwire.LevelP0},
		{machine: "box", session: "task-chat", tasks: []schedule.Task{device}},
		{machine: "box", session: "origin-chat", tasks: []schedule.Task{owner}, originFor: "rt_a"},
		{machine: "box", session: "watch-chat", watching: true},
		{machine: "box", session: "park-chat", parkKind: 1},
		{machine: "box", session: "twin-chat", parkKind: 1},
		{machine: "box", session: "park-chat", parkKind: 2},
		{machine: "box", session: "park-chat", parkKind: 3},
		{machine: "box", session: "task-chat", tasks: []schedule.Task{owner}, tracks: []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2}}, space: "t0"},
		{machine: "box", session: "brief-chat", briefing: true, tracks: []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2}}, space: "t0"},
		{machine: "box", session: "task-chat", tasks: []schedule.Task{owner}, tracks: []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP1}}, space: "t0", rawLevel: assistantwire.LevelP0},
		{machine: "box", session: "side-chat", tracks: []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP1, archived: true}}, space: "t0", rawLevel: assistantwire.LevelP0},
		{machine: "box", session: "side-chat", tracks: []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2, archived: true}, {slug: "t1", cap: assistantwire.LevelP1}}, space: "t0"},
		{machine: "box", session: "side-chat", tracks: []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2}}, space: "unknown"},
		{machine: "box", session: "side-chat", tracks: []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2}}, space: "missing"},
		{machine: "", session: "task-chat", tasks: []schedule.Task{{ID: "rt_a", Title: "A", Repeat: schedule.RepeatDaily, Enabled: true, RunMachineID: "other", RunSessionID: "task-chat"}}},
		{machine: "box", session: "task-chat", tasks: []schedule.Task{owner, {ID: "rt_b", Title: "B", Repeat: schedule.RepeatDaily, Enabled: true, RunMachineID: "other", RunSessionID: "task-chat"}}},
		{machine: "box", session: "side-chat", ownerQuote: "nobody wrote this"},
		{machine: "box", session: "task-chat", tasks: []schedule.Task{owner}, ownerQuote: "nobody wrote this"},
		{machine: "box", session: "origin-chat", tasks: []schedule.Task{internal, owner}, originFor: "rt_a"},
		{machine: "box", session: "main-chat"},
		{machine: "box", session: "sup-chat"},
		{machine: "box", session: "watch-chat", watching: true, parkKind: 1, rawLevel: assistantwire.LevelP2},
	}
}

// TestRapidClassifyDecisionGateMonotonicity covers Classify across randomized
// multi-source scenarios (tasks, origins, external watches, park-watch hits,
// tracks and push caps, briefings, quotes) with an independent oracle.
func TestRapidClassifyDecisionGateMonotonicity(t *testing.T) {
	now := time.Now().UTC()
	hits := rapidNGHits{}
	for _, sc := range rapidNGWitnessScenarios() {
		rapidNGCheckClassify(t, t, sc, hits, now)
	}

	sessions := []string{"", "task-chat", "origin-chat", "brief-chat", "side-chat", "watch-chat", "park-chat", rapidNGTwinChat, rapidNGSupChat, rapidNGMainChat}
	levels := []string{"", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2}
	caps := []string{"", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2}
	spaces := []string{"", "t0", "t1", "unknown", "missing"}

	rapid.Check(t, func(rt *rapid.T) {
		sc := rapidNGScenario{
			machine:  []string{"box", "other", ""}[rapid.IntRange(0, 2).Draw(rt, "machine")],
			session:  sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "session")],
			rawLevel: levels[rapid.IntRange(0, len(levels)-1).Draw(rt, "rawLevel")],
		}
		if rapid.Bool().Draw(rt, "hasQuote") {
			sc.ownerQuote = []string{"nobody wrote this", "   "}[rapid.IntRange(0, 1).Draw(rt, "quoteKind")]
		}
		nTasks := rapid.IntRange(0, 2).Draw(rt, "nTasks")
		runSessions := []string{"", "task-chat", "origin-chat"}
		runMachines := []string{"", "box", "other"}
		creators := []string{"", "user", "device"}
		dmVisitors := []string{"", "visitor-session", "   "}
		for i := range nTasks {
			sc.tasks = append(sc.tasks, schedule.Task{
				ID: fmt.Sprintf("rt_%c", 'a'+i), Title: "Task", Repeat: schedule.RepeatDaily, Enabled: true,
				RunSessionID: runSessions[rapid.IntRange(0, len(runSessions)-1).Draw(rt, fmt.Sprintf("runSession%d", i))],
				RunMachineID: runMachines[rapid.IntRange(0, len(runMachines)-1).Draw(rt, fmt.Sprintf("runMachine%d", i))],
				Internal:     rapid.Bool().Draw(rt, fmt.Sprintf("internal%d", i)),
				CreatedBy:    creators[rapid.IntRange(0, len(creators)-1).Draw(rt, fmt.Sprintf("creator%d", i))],
				Visitor:      rapid.Bool().Draw(rt, fmt.Sprintf("visitor%d", i)),
				DMVisitor:    dmVisitors[rapid.IntRange(0, len(dmVisitors)-1).Draw(rt, fmt.Sprintf("dmVisitor%d", i))],
			})
		}
		if len(sc.tasks) > 0 && rapid.Bool().Draw(rt, "hasOrigin") {
			sc.originFor = sc.tasks[rapid.IntRange(0, len(sc.tasks)-1).Draw(rt, "originPick")].ID
		}
		sc.watching = rapid.Bool().Draw(rt, "watching")
		sc.briefing = rapid.Bool().Draw(rt, "briefing")
		sc.parkKind = rapid.IntRange(0, 3).Draw(rt, "parkKind")
		nTracks := rapid.IntRange(0, 2).Draw(rt, "nTracks")
		for i := range nTracks {
			sc.tracks = append(sc.tracks, rapidNGTrack{
				slug:     fmt.Sprintf("t%d", i),
				cap:      caps[rapid.IntRange(0, len(caps)-1).Draw(rt, fmt.Sprintf("cap%d", i))],
				archived: rapid.Bool().Draw(rt, fmt.Sprintf("archived%d", i)),
			})
		}
		sc.space = spaces[rapid.IntRange(0, len(spaces)-1).Draw(rt, "space")]
		rapidNGCheckClassify(rt, t, sc, hits, now)
	})
	hits.require(t, "capped_lowered", "capped_unchanged", "raw_p0", "raw_p1", "raw_p2", "raw_empty",
		"briefing_on", "briefing_off", "p2_cap_silent", "unverified_p0_held", "subscribed_task",
		"subscribed_watch", "subscribed_park", "internal_park_excluded", "not_subscribed", "silent_plain", "quote_unverified_hold")
}

// rapidNGQuoteToken restates the documented owner-quote token hash.
func rapidNGQuoteToken(machine, session string, seq int, ts time.Time, zeroOcc int, norm string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%d\x00%d\x00%d\x00%s", machine, session, seq, ts.UTC().UnixNano(), zeroOcc, norm)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

type rapidNGQuoteItem struct {
	seq    int
	role   string
	kind   string
	from   string
	text   string
	ts     time.Time
	source bool
}

func rapidNGQuoteNorm(text string) string { return strings.Join(strings.Fields(text), " ") }

// rapidNGQuoteOracle models verifyOwnerNotifyQuote against the generated items
// with no card-answer store: eligibility, window, last-to-first search and the
// zero-seq occurrence index.
func rapidNGQuoteOracle(machine, session, quote string, items []rapidNGQuoteItem, now time.Time, used map[string]bool) (token, reason string) {
	quote = rapidNGQuoteNorm(quote)
	if utf8.RuneCountInString(quote) < urgentcall.QuoteMin {
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	if machine == "" || session == "" {
		return "", assistantwire.PushHeldDecisionGateQuoteUnverified
	}
	eligible := func(it rapidNGQuoteItem) bool {
		return it.role == "user" && it.kind == proto.KindText && it.from == "" && !it.source
	}
	zeroOcc := make([]int, len(items))
	seen := map[string]int{}
	for i, it := range items {
		if !eligible(it) || it.seq != 0 || !it.ts.IsZero() {
			continue
		}
		norm := rapidNGQuoteNorm(it.text)
		seen[norm]++
		zeroOcc[i] = seen[norm]
	}
	matched := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if !eligible(it) {
			continue
		}
		if !it.ts.IsZero() && now.Sub(it.ts) > urgentcall.QuoteWindow {
			continue
		}
		norm := rapidNGQuoteNorm(it.text)
		if !strings.Contains(norm, quote) {
			continue
		}
		matched = true
		tok := rapidNGQuoteToken(machine, session, it.seq, it.ts, zeroOcc[i], norm)
		if !used[tok] {
			return tok, ""
		}
	}
	if matched {
		return "", assistantwire.PushHeldDecisionGateQuoteUsed
	}
	return "", assistantwire.PushHeldDecisionGateQuoteUnverified
}

func rapidNGQuoteItemsToProto(items []rapidNGQuoteItem) []proto.Item {
	out := make([]proto.Item, 0, len(items))
	for _, it := range items {
		p := proto.Item{Seq: it.seq, Role: it.role, Kind: it.kind, From: it.from, Text: it.text, TS: it.ts}
		if it.source {
			p.Source = &proto.MessageSource{Kind: proto.SourceNotice, Title: "system"}
		}
		out = append(out, p)
	}
	return out
}

// TestRapidOwnerQuoteOnceAndToken verifies the one-time owner quote contract:
// eligibility, seven-day window, last-to-first match, deterministic token
// identity, reservation hold/release and permanent consumption.
func TestRapidOwnerQuoteOnceAndToken(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	texts := []string{
		"deploy the release",
		"tell me when the build is ready",
		"ping me when the report is out",
		"remind me about the release",
		"check the logs now",
	}
	quotes := []string{"", "tell me when", "build is ready", "release", "nobody wrote this", "go", "  tell   me   when  "}
	roles := []string{"user", "assistant"}
	kinds := []string{proto.KindText, "image"}
	froms := []string{"", "a colleague"}

	hits := rapidNGHits{}
	newQuoteHost := func(tb rapidNGTB, items []rapidNGQuoteItem) *fakeHost {
		tb.Helper()
		h := newFakeHost(t)
		protoItems := rapidNGQuoteItemsToProto(items)
		h.HandleCalls(func(_ context.Context, target, method string, _ any) (any, error) {
			if target != "box" || method != assistantwire.DeviceSessionItems {
				tb.Fatalf("call %s %s, want box %s", target, method, assistantwire.DeviceSessionItems)
			}
			return map[string]any{"items": protoItems}, nil
		})
		return h
	}
	checkQuote := func(tb rapidNGTB, h *fakeHost, items []rapidNGQuoteItem, machine, session, quote string, used map[string]bool) Decision {
		tb.Helper()
		g := h.gate()
		got := g.Classify(context.Background(), machine, session, "", quote, "notify_user", now)
		if strings.TrimSpace(quote) == "" {
			if got.GateClass != assistantwire.PushGateSilent || got.CardSource != "notify_user" || got.ConsumeQuoteKey != "" || got.HeldReason != assistantwire.PushHeldDecisionGate {
				tb.Fatalf("absent quote decision = %+v, want silent decision gate", got)
			}
			hits.hit("quote_absent")
			return got
		}
		wantTok, wantReason := rapidNGQuoteOracle(machine, session, quote, items, now, used)
		if wantReason == "" {
			if got.GateClass != assistantwire.PushGateSubscribed || got.CardSource != rapidNGOwnerAskedCard || got.ConsumeQuoteKey != wantTok || got.HeldReason != "" {
				tb.Fatalf("verified quote decision = %+v, want subscribed token %q", got, wantTok)
			}
			hits.hit("quote_verified")
		} else {
			if got.GateClass != assistantwire.PushGateSilent || got.CardSource != "notify_user" || got.ConsumeQuoteKey != "" || got.HeldReason != wantReason {
				tb.Fatalf("rejected quote decision = %+v, want silent %q", got, wantReason)
			}
			if wantReason == assistantwire.PushHeldDecisionGateQuoteUsed {
				hits.hit("quote_used")
			} else {
				hits.hit("quote_unverified")
			}
		}
		return got
	}

	// Deterministic witnesses: one match per eligible kind, forwarded/source/old
	// rows skipped, too-short quote, empty machine, and zero-seq duplicate tokens.
	witnessItems := []rapidNGQuoteItem{
		{seq: 1, role: "user", kind: proto.KindText, text: "tell me when the build is ready", ts: now.Add(-5 * time.Minute)},
		{seq: 2, role: "user", kind: proto.KindText, from: "a colleague", text: "ping me when the report is out", ts: now.Add(-4 * time.Minute)},
		{seq: 3, role: "user", kind: proto.KindText, source: true, text: "remind me about the release", ts: now.Add(-3 * time.Minute)},
		{seq: 4, role: "user", kind: proto.KindText, text: "check the logs now", ts: now.Add(-8 * 24 * time.Hour)},
		{seq: 0, role: "user", kind: proto.KindText, text: "deploy the release", ts: time.Time{}},
		{seq: 0, role: "user", kind: proto.KindText, text: "deploy the release", ts: time.Time{}},
	}
	for _, q := range []string{"tell me when", "ping me when", "remind me about", "check the logs", "deploy the release", "go", "nobody wrote this", "  tell   me   when  "} {
		h := newQuoteHost(t, witnessItems)
		used := map[string]bool{}
		got := checkQuote(t, h, witnessItems, "box", "dot-chat", q, used)
		if got.ConsumeQuoteKey == "" {
			continue
		}
		// The same unconsumed request returns the same token.
		same := checkQuote(t, h, witnessItems, "box", "dot-chat", q, used)
		if same.ConsumeQuoteKey != got.ConsumeQuoteKey {
			t.Fatalf("same request gave token %q then %q", got.ConsumeQuoteKey, same.ConsumeQuoteKey)
		}
		h.consume(got.ConsumeQuoteKey)
		used[got.ConsumeQuoteKey] = true
		// After consumption the oracle decides whether another matching row
		// carries a distinct token or the request is now held as used.
		checkQuote(t, h, witnessItems, "box", "dot-chat", q, used)
	}
	// Zero-seq duplicate fixture: the last identical row (occurrence 2) matches
	// first; after consuming it the earlier occurrence (occurrence 1) matches.
	hZero := newQuoteHost(t, witnessItems[4:])
	usedZero := map[string]bool{}
	d1 := checkQuote(t, hZero, witnessItems[4:], "box", "dot-chat", "deploy the release", usedZero)
	if d1.ConsumeQuoteKey == "" {
		t.Fatalf("zero-seq duplicate quote did not verify: %+v", d1)
	}
	hZero.consume(d1.ConsumeQuoteKey)
	usedZero[d1.ConsumeQuoteKey] = true
	d2 := checkQuote(t, hZero, witnessItems[4:], "box", "dot-chat", "deploy the release", usedZero)
	if d2.ConsumeQuoteKey == "" || d2.ConsumeQuoteKey == d1.ConsumeQuoteKey {
		t.Fatalf("second zero-seq occurrence token = %q, want distinct from %q", d2.ConsumeQuoteKey, d1.ConsumeQuoteKey)
	}
	hits.hit("zero_seq_occurrences")
	// Empty machine and session reject.
	hEmpty := newQuoteHost(t, witnessItems)
	if d := checkQuote(t, hEmpty, witnessItems, "", "dot-chat", "tell me when", map[string]bool{}); d.HeldReason != assistantwire.PushHeldDecisionGateQuoteUnverified {
		t.Fatalf("empty machine: %+v", d)
	}

	// Reservation hold, release and permanent use.
	resItems := []rapidNGQuoteItem{{seq: 7, role: "user", kind: proto.KindText, text: "tell me when the build is ready", ts: now.Add(-time.Minute)}}
	h := newQuoteHost(t, resItems)
	resG := h.gate().Reserving()
	d := resG.Classify(context.Background(), "box", "dot-chat", "", "tell me when", "notify_user", now)
	if d.ConsumeQuoteKey == "" || d.Quote == nil {
		t.Fatalf("reserving gate did not hold the quote: %+v", d)
	}
	tok := d.ConsumeQuoteKey
	if held := h.gate().Classify(context.Background(), "box", "dot-chat", "", "tell me when", "notify_user", now); held.HeldReason != assistantwire.PushHeldDecisionGateQuoteUsed {
		t.Fatalf("held quote was offered twice: %+v", held)
	}
	hits.hit("quote_held")
	d.Quote.Release()
	if again := h.gate().Classify(context.Background(), "box", "dot-chat", "", "tell me when", "notify_user", now); again.ConsumeQuoteKey != tok {
		t.Fatalf("released quote = %+v, want token %q", again, tok)
	}
	hits.hit("quote_released")
	d.Quote.Use(context.Background())
	if usedDec := h.gate().Classify(context.Background(), "box", "dot-chat", "", "tell me when", "notify_user", now); usedDec.HeldReason != assistantwire.PushHeldDecisionGateQuoteUsed {
		t.Fatalf("used quote was offered again: %+v", usedDec)
	}
	hits.hit("quote_used")

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(rt, "nItems")
		items := make([]rapidNGQuoteItem, 0, n)
		tsChoices := []time.Time{
			now.Add(-5 * time.Minute),
			now.Add(-2 * time.Hour),
			now.Add(-8 * 24 * time.Hour),
			time.Time{},
			now.Add(time.Hour),
		}
		for i := range n {
			seq := rapid.IntRange(0, 6).Draw(rt, fmt.Sprintf("seq%d", i))
			items = append(items, rapidNGQuoteItem{
				seq:    seq,
				role:   roles[rapid.IntRange(0, len(roles)-1).Draw(rt, fmt.Sprintf("role%d", i))],
				kind:   kinds[rapid.IntRange(0, len(kinds)-1).Draw(rt, fmt.Sprintf("kind%d", i))],
				from:   froms[rapid.IntRange(0, len(froms)-1).Draw(rt, fmt.Sprintf("from%d", i))],
				text:   texts[rapid.IntRange(0, len(texts)-1).Draw(rt, fmt.Sprintf("text%d", i))],
				ts:     tsChoices[rapid.IntRange(0, len(tsChoices)-1).Draw(rt, fmt.Sprintf("ts%d", i))],
				source: rapid.Bool().Draw(rt, fmt.Sprintf("source%d", i)),
			})
		}
		quote := quotes[rapid.IntRange(0, len(quotes)-1).Draw(rt, "quote")]
		machine := []string{"box", ""}[rapid.IntRange(0, 1).Draw(rt, "machine")]
		session := []string{"dot-chat", ""}[rapid.IntRange(0, 1).Draw(rt, "session")]
		h := newQuoteHost(rt, items)
		used := map[string]bool{}
		d1 := checkQuote(rt, h, items, machine, session, quote, used)
		if d1.ConsumeQuoteKey == "" {
			return
		}
		h.consume(d1.ConsumeQuoteKey)
		used[d1.ConsumeQuoteKey] = true
		checkQuote(rt, h, items, machine, session, quote, used)
	})
	hits.require(t, "quote_verified", "quote_used", "quote_unverified", "quote_held", "quote_released", "zero_seq_occurrences", "quote_absent")
}

// rapidNGGradingNormalize restates the level normalization for owner grading.
func rapidNGGradingNormalize(level string) string {
	switch level {
	case assistantwire.LevelP0, assistantwire.LevelP2:
		return level
	default:
		return assistantwire.LevelP1
	}
}

// rapidNGGradingRank orders normalized grading levels.
func rapidNGGradingRank(level string) int {
	switch level {
	case assistantwire.LevelP0:
		return 0
	case assistantwire.LevelP2:
		return 2
	default:
		return 1
	}
}

// rapidNGApplyLevel restates ApplyPushGradingNotifyUserLevel.
func rapidNGApplyLevel(cfg assistantwire.PushGradingEffective, attnActive, isMain bool, explicitLevel, derivedLevel string, gateClass assistantwire.PushGateClass) string {
	if !cfg.Enabled {
		if !attnActive {
			return derivedLevel
		}
		if explicitLevel == "" {
			if gateClass == assistantwire.PushGateSubscribed {
				return assistantwire.LevelP0
			}
			return assistantwire.LevelP1
		}
		return derivedLevel
	}
	level := derivedLevel
	if explicitLevel == "" {
		field, cfgLevel := "notify_user.others", cfg.NotifyUser.Others
		if isMain {
			field, cfgLevel = "notify_user.main", cfg.NotifyUser.Main
		}
		by := cfg.By[field]
		if gateClass == assistantwire.PushGateSubscribed && (by == "" || by == "default") {
			level = assistantwire.LevelP0
		} else {
			level = rapidNGGradingNormalize(cfgLevel)
		}
	}
	if !isMain && cfg.NotifyUser.OthersMax != "" {
		maxLevel := rapidNGGradingNormalize(cfg.NotifyUser.OthersMax)
		if rapidNGGradingRank(level) < rapidNGGradingRank(maxLevel) {
			level = maxLevel
		}
	}
	return level
}

// rapidNGAttentionOracle restates DecideAttention for the phone_notify push
// shape (level, track, machine, session; no depth, done or system flags).
func rapidNGAttentionOracle(attn assistantwire.Attention, level, track, machine, session string) (hold bool, reason string, hush bool) {
	if !attn.Active() {
		return false, "", false
	}
	lvl := level
	switch lvl {
	case assistantwire.LevelP0, assistantwire.LevelP2:
	default:
		lvl = assistantwire.LevelP1
	}
	if lvl == assistantwire.LevelP2 {
		return true, assistantwire.AttentionReasonSilent, false
	}
	inFocus := func() bool {
		f := attn.Focus
		if f == nil {
			return false
		}
		if t := strings.TrimSpace(f.Track); t != "" && t == strings.TrimSpace(track) {
			return true
		}
		return f.SessionID != "" && f.SessionID == session && (f.MachineID == "" || f.MachineID == machine)
	}
	switch attn.Mode {
	case assistantwire.AttentionFragment:
		if lvl == assistantwire.LevelP1 {
			return true, assistantwire.AttentionReasonFragmentBatch, false
		}
	case assistantwire.AttentionImmersive:
		if lvl == assistantwire.LevelP1 {
			return true, assistantwire.AttentionReasonImmersiveHeld, false
		}
		if !inFocus() {
			return true, assistantwire.AttentionReasonImmersiveHeld, false
		}
	case assistantwire.AttentionQuiet:
		if lvl == assistantwire.LevelP1 {
			return true, assistantwire.AttentionReasonQuietHeld, false
		}
		return false, "", true
	}
	return false, "", false
}

// rapidNGPhoneOracle computes EvaluatePhoneNotify's outcome from the gate
// oracle and the hello/attention configuration.
func rapidNGPhoneOracle(sc rapidNGScenario, hello assistantwire.Hello, attn assistantwire.Attention, space string, hits rapidNGHits) (allow bool, held string, want Decision) {
	gate, _ := sc.classify(false, "phone_notify", rapidNGHits{})
	if !hello.QuietPush && !attn.Active() {
		hits.hit("grading_off_baseline")
		if gate.GateClass == assistantwire.PushGateSilent {
			return false, gate.HeldReason, gate
		}
		return true, "", gate
	}
	cfg := assistantwire.DefaultPushGradingEffective()
	baseCfg := assistantwire.DefaultPushGradingEffective()
	if hello.PushGrading != nil {
		hits.hit("grading_snapshot")
		cfg, baseCfg = hello.PushGrading.Effective, hello.PushGrading.Base
	} else {
		hits.hit("grading_legacy")
		cfg.Enabled, baseCfg.Enabled = hello.QuietPush, hello.QuietPush
	}
	derived := gate.CappedLevel
	if derived == "" {
		derived = assistantwire.LevelP1
	}
	isMain := sc.session != "" && sc.session == rapidNGMainChat
	baseLevel := rapidNGApplyLevel(baseCfg, attn.Active(), isMain, gate.CappedLevel, derived, gate.GateClass)
	effectiveLevel := rapidNGApplyLevel(cfg, attn.Active(), isMain, gate.CappedLevel, derived, gate.GateClass)
	out := gate
	out.CappedLevel = effectiveLevel
	if gate.UnverifiedP0 {
		hits.hit("unverified_p0_hard_held")
		held = gate.HeldReason
		if held == "" {
			held = assistantwire.PushHeldDecisionGate
		}
		return false, held, out
	}
	hush := false
	if attn.Active() {
		baseHold, baseReason, baseHush := rapidNGAttentionOracle(attn, baseLevel, space, sc.machine, sc.session)
		if baseHold {
			hits.hit("attention_base_hold")
			return false, baseReason, out
		}
		verdictHold, verdictReason, verdictHush := rapidNGAttentionOracle(attn, effectiveLevel, space, sc.machine, sc.session)
		if verdictHold {
			hits.hit("attention_effective_hold")
			return false, verdictReason, out
		}
		hush = baseHush || verdictHush
		if hush {
			hits.hit("attention_hush")
		}
	}
	if !cfg.Enabled {
		hits.hit("grading_disabled")
		if gate.GateClass == assistantwire.PushGateSilent {
			return false, gate.HeldReason, out
		}
		out.Hush = hush
		return true, "", out
	}
	action := cfg.Actions.P1
	switch rapidNGGradingNormalize(effectiveLevel) {
	case assistantwire.LevelP0:
		action = cfg.Actions.P0
	case assistantwire.LevelP2:
		action = cfg.Actions.P2
	}
	switch action {
	case assistantwire.PushGradingActionPush:
		hits.hit("action_push")
		out.Hush = hush
		return true, "", out
	case assistantwire.PushGradingActionSilence:
		hits.hit("action_silence")
		return false, assistantwire.AttentionReasonSilent, out
	default:
		hits.hit("action_hold")
		held = "ln_p1_held"
		if gate.HeldReason == assistantwire.PushHeldDecisionGateQuoteUnverified || gate.HeldReason == assistantwire.PushHeldDecisionGateQuoteUsed {
			held = gate.HeldReason
		}
		return false, held, out
	}
}

func rapidNGDrawGrading(rt *rapid.T, prefix string) assistantwire.PushGradingEffective {
	actions := []assistantwire.PushGradingAction{
		assistantwire.PushGradingActionPush, assistantwire.PushGradingActionHold,
		assistantwire.PushGradingActionSilence, "bogus", "",
	}
	levels := []string{"", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2, "bogus"}
	byVals := []string{"", "default", "user"}
	cfg := assistantwire.PushGradingEffective{
		Enabled: rapid.Bool().Draw(rt, prefix+"Enabled"),
		Actions: assistantwire.PushGradingActions{
			P0: actions[rapid.IntRange(0, len(actions)-1).Draw(rt, prefix+"ActionP0")],
			P1: actions[rapid.IntRange(0, len(actions)-1).Draw(rt, prefix+"ActionP1")],
			P2: actions[rapid.IntRange(0, len(actions)-1).Draw(rt, prefix+"ActionP2")],
		},
		NotifyUser: assistantwire.PushGradingNotifyUser{
			Main:      levels[rapid.IntRange(0, len(levels)-1).Draw(rt, prefix+"Main")],
			Others:    levels[rapid.IntRange(0, len(levels)-1).Draw(rt, prefix+"Others")],
			OthersMax: levels[rapid.IntRange(0, len(levels)-1).Draw(rt, prefix+"OthersMax")],
		},
		By: map[string]string{},
	}
	for _, field := range []string{"notify_user.main", "notify_user.others", "notify_user.others_max"} {
		if rapid.Bool().Draw(rt, prefix+"HasBy"+field) {
			cfg.By[field] = byVals[rapid.IntRange(0, len(byVals)-1).Draw(rt, prefix+"By"+field)]
		}
	}
	return cfg
}

func rapidNGEmptyDecayCtx(t *testing.T) context.Context {
	t.Helper()
	path := filepath.Join(t.TempDir(), "manager.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return withDecayConfigFile(context.Background(), path)
}

func rapidNGCheckPhone(tb rapidNGTB, t *testing.T, ctx context.Context, sc rapidNGScenario, hello assistantwire.Hello, attn assistantwire.Attention, space string, now time.Time, hits rapidNGHits) {
	tb.Helper()
	h, g, _ := sc.build(tb, t)
	h.SetHello(hello)
	rapidNGSetAttention(h, attn)
	wantAllow, wantHeld, wantDecision := rapidNGPhoneOracle(sc, hello, attn, space, hits)
	allow, held, got := g.EvaluatePhoneNotify(ctx, sc.machine, sc.session, space, sc.rawLevel, sc.ownerQuote, now)
	if allow != wantAllow || held != wantHeld {
		tb.Fatalf("EvaluatePhoneNotify allow=%v held=%q, want allow=%v held=%q (session=%q level=%q quote=%q hello=%+v attn=%+v space=%q tracks=%+v)",
			allow, held, wantAllow, wantHeld, sc.session, sc.rawLevel, sc.ownerQuote, hello, attn, space, sc.tracks)
	}
	if got.Hush != wantDecision.Hush || got.CappedLevel != wantDecision.CappedLevel {
		snap := "nil"
		if hello.PushGrading != nil {
			snap = fmt.Sprintf("eff=%+v base=%+v", hello.PushGrading.Effective, hello.PushGrading.Base)
		}
		tb.Fatalf("Decision = %+v, want %+v (session=%q level=%q quote=%q quiet=%v snap=%s attn=%+v space=%q tracks=%+v)",
			got, wantDecision, sc.session, sc.rawLevel, sc.ownerQuote, hello.QuietPush, snap, attn, space, sc.tracks)
	}
	if allow && held != "" {
		tb.Fatalf("allowed decision carries held reason %q", held)
	}
	if !allow && held == "" {
		tb.Fatalf("held decision has empty reason: %+v", got)
	}
	if allow {
		hits.hit("phone_allow")
	} else {
		hits.hit("phone_held")
	}
}

// TestRapidEvaluatePhoneNotifyGrading covers phone_notify grading: gate class,
// legacy and snapshot push grading, owner level overrides, attention modes and
// the unverified-P0 hard hold, with metamorphic stricter-action monotonicity.
func TestRapidEvaluatePhoneNotifyGrading(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ctx := rapidNGEmptyDecayCtx(t)
	hits := rapidNGHits{}
	ownerTask := schedule.Task{ID: "rt_a", Title: "A", Repeat: schedule.RepeatDaily, Enabled: true, RunSessionID: "task-chat"}
	side := rapidNGScenario{machine: "box", session: "side-chat", rawLevel: assistantwire.LevelP1}
	subscribed := rapidNGScenario{machine: "box", session: "task-chat", rawLevel: "", tasks: []schedule.Task{ownerTask}}
	p0 := rapidNGScenario{machine: "box", session: "side-chat", rawLevel: assistantwire.LevelP0}
	quote := rapidNGScenario{machine: "box", session: "side-chat", rawLevel: assistantwire.LevelP1, ownerQuote: "nobody wrote this"}
	ringP1 := assistantwire.DefaultPushGradingEffective()
	ringP1.Actions.P1 = assistantwire.PushGradingActionPush
	ringP1Snapshot := assistantwire.Hello{QuietPush: true, PushGrading: &assistantwire.PushGradingSnapshot{Effective: ringP1, Base: ringP1}}
	quiet := assistantwire.Attention{Mode: assistantwire.AttentionQuiet}
	immersive := assistantwire.Attention{Mode: assistantwire.AttentionImmersive}
	immersiveFocus := assistantwire.Attention{Mode: assistantwire.AttentionImmersive, Focus: &assistantwire.AttentionFocus{Track: "t0"}}

	// Deterministic witnesses for each branch family.
	witnesses := []struct {
		sc    rapidNGScenario
		hello assistantwire.Hello
		attn  assistantwire.Attention
		space string
	}{
		{side, assistantwire.Hello{}, assistantwire.Attention{}, ""},
		{subscribed, assistantwire.Hello{}, assistantwire.Attention{}, ""},
		{subscribed, assistantwire.Hello{QuietPush: true}, assistantwire.Attention{}, ""},
		{side, ringP1Snapshot, assistantwire.Attention{}, ""},
		{side, assistantwire.Hello{QuietPush: true}, assistantwire.Attention{}, ""},
		{p0, ringP1Snapshot, assistantwire.Attention{}, ""},
		{quote, ringP1Snapshot, assistantwire.Attention{}, ""},
		{quote, assistantwire.Hello{QuietPush: true}, assistantwire.Attention{}, ""},
		{side, assistantwire.Hello{}, quiet, ""},
		{side, assistantwire.Hello{QuietPush: true}, quiet, ""},
		{subscribed, assistantwire.Hello{QuietPush: true}, quiet, ""},
		{side, assistantwire.Hello{QuietPush: true}, immersiveFocus, "t0"},
		{side, assistantwire.Hello{QuietPush: true}, immersive, "t0"},
		{side, assistantwire.Hello{}, assistantwire.Attention{Mode: assistantwire.AttentionFragment}, ""},
		{subscribed, assistantwire.Hello{QuietPush: true}, assistantwire.Attention{Mode: assistantwire.AttentionFragment}, ""},
		{subscribed, assistantwire.Hello{QuietPush: true, PushGrading: &assistantwire.PushGradingSnapshot{
			Base: assistantwire.DefaultPushGradingEffective(),
			Effective: func() assistantwire.PushGradingEffective {
				cfg := assistantwire.DefaultPushGradingEffective()
				cfg.NotifyUser.Others = assistantwire.LevelP1
				cfg.By["notify_user.others"] = "user"
				return cfg
			}(),
		}}, quiet, ""},
		{side, ringP1Snapshot, assistantwire.Attention{}, ""},
		{rapidNGScenario{machine: "box", session: "side-chat", rawLevel: assistantwire.LevelP2}, assistantwire.Hello{QuietPush: true}, assistantwire.Attention{}, ""},
		{side, assistantwire.Hello{QuietPush: true}, assistantwire.Attention{}, ""},
		{side, assistantwire.Hello{QuietPush: true, PushGrading: &assistantwire.PushGradingSnapshot{
			Effective: func() assistantwire.PushGradingEffective {
				cfg := assistantwire.DefaultPushGradingEffective()
				cfg.Enabled = false
				return cfg
			}(),
			Base: func() assistantwire.PushGradingEffective {
				cfg := assistantwire.DefaultPushGradingEffective()
				cfg.Enabled = false
				return cfg
			}(),
		}}, assistantwire.Attention{}, ""},
	}
	for _, w := range witnesses {
		rapidNGCheckPhone(t, t, ctx, w.sc, w.hello, w.attn, w.space, now, hits)
	}

	// Metamorphic: replacing any action with a stricter one never turns a held
	// notice into an allowed one.
	strictness := map[assistantwire.PushGradingAction]int{
		assistantwire.PushGradingActionPush: 0, assistantwire.PushGradingActionHold: 1, assistantwire.PushGradingActionSilence: 2,
	}
	actionOf := func(cfg assistantwire.PushGradingEffective, level string) assistantwire.PushGradingAction {
		switch rapidNGGradingNormalize(level) {
		case assistantwire.LevelP0:
			return cfg.Actions.P0
		case assistantwire.LevelP2:
			return cfg.Actions.P2
		default:
			return cfg.Actions.P1
		}
	}
	setAction := func(cfg assistantwire.PushGradingEffective, level string, a assistantwire.PushGradingAction) assistantwire.PushGradingEffective {
		switch rapidNGGradingNormalize(level) {
		case assistantwire.LevelP0:
			cfg.Actions.P0 = a
		case assistantwire.LevelP2:
			cfg.Actions.P2 = a
		default:
			cfg.Actions.P1 = a
		}
		return cfg
	}

	sessions := []string{"side-chat", "task-chat", "main-chat", "park-chat", "brief-chat"}
	levels := []string{"", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2}
	attns := []assistantwire.Attention{
		{}, {Mode: assistantwire.AttentionNormal}, {Mode: assistantwire.AttentionFragment},
		{Mode: assistantwire.AttentionImmersive}, {Mode: assistantwire.AttentionImmersive, Focus: &assistantwire.AttentionFocus{Track: "t0"}},
		{Mode: assistantwire.AttentionImmersive, Focus: &assistantwire.AttentionFocus{MachineID: "box", SessionID: "task-chat"}},
		{Mode: assistantwire.AttentionImmersive, Focus: &assistantwire.AttentionFocus{SessionID: "task-chat"}},
		{Mode: assistantwire.AttentionQuiet}, {Mode: "custom"},
	}
	spaces := []string{"", "t0", "other"}

	rapid.Check(t, func(rt *rapid.T) {
		sc := rapidNGScenario{
			machine:  "box",
			session:  sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "session")],
			rawLevel: levels[rapid.IntRange(0, len(levels)-1).Draw(rt, "rawLevel")],
		}
		if rapid.Bool().Draw(rt, "hasQuote") {
			sc.ownerQuote = "nobody wrote this"
		}
		if sc.session == "task-chat" && rapid.Bool().Draw(rt, "taskSubscribed") {
			sc.tasks = []schedule.Task{{ID: "rt_a", Title: "A", Repeat: schedule.RepeatDaily, Enabled: true, RunSessionID: "task-chat"}}
		}
		if sc.session == "brief-chat" && rapid.Bool().Draw(rt, "briefing") {
			sc.briefing = true
		}
		if sc.session == "park-chat" && rapid.Bool().Draw(rt, "parkHit") {
			sc.parkKind = 1
		}
		if rapid.Bool().Draw(rt, "hasTrack") {
			cap := []string{assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2}[rapid.IntRange(0, 2).Draw(rt, "trackCap")]
			sc.tracks = []rapidNGTrack{{slug: "t0", cap: cap}}
			sc.space = "t0"
		}
		hello := assistantwire.Hello{QuietPush: rapid.Bool().Draw(rt, "quietPush")}
		if rapid.Bool().Draw(rt, "hasSnapshot") {
			hello.PushGrading = &assistantwire.PushGradingSnapshot{
				Effective: rapidNGDrawGrading(rt, "eff"),
				Base:      rapidNGDrawGrading(rt, "base"),
			}
		}
		attn := attns[rapid.IntRange(0, len(attns)-1).Draw(rt, "attention")]
		space := spaces[rapid.IntRange(0, len(spaces)-1).Draw(rt, "space")]
		rapidNGCheckPhone(rt, t, ctx, sc, hello, attn, space, now, hits)

		// Metamorphic stricter-action monotonicity on the same scenario and hello.
		if hello.PushGrading != nil && hello.PushGrading.Effective.Enabled {
			beforeAllow, _, beforeDec := func() (bool, string, Decision) {
				h, g, _ := sc.build(rt, t)
				h.SetHello(hello)
				rapidNGSetAttention(h, attn)
				return g.EvaluatePhoneNotify(ctx, sc.machine, sc.session, space, sc.rawLevel, sc.ownerQuote, now)
			}()
			level := beforeDec.CappedLevel
			cur := actionOf(hello.PushGrading.Effective, level)
			curRank, known := strictness[cur]
			if known && curRank < 2 {
				stricter := assistantwire.PushGradingActionHold
				if cur == assistantwire.PushGradingActionHold {
					stricter = assistantwire.PushGradingActionSilence
				}
				cfg := hello.PushGrading.Effective
				cfg = setAction(cfg, level, stricter)
				strictHello := assistantwire.Hello{QuietPush: hello.QuietPush, PushGrading: &assistantwire.PushGradingSnapshot{Effective: cfg, Base: hello.PushGrading.Base}}
				h, g, _ := sc.build(rt, t)
				h.SetHello(strictHello)
				rapidNGSetAttention(h, attn)
				afterAllow, _, _ := g.EvaluatePhoneNotify(ctx, sc.machine, sc.session, space, sc.rawLevel, sc.ownerQuote, now)
				if !beforeAllow && afterAllow {
					rt.Fatalf("stricter action %q turned held into allow (session=%q level=%q hello=%+v attn=%+v)", stricter, sc.session, sc.rawLevel, hello, attn)
				}
				hits.hit("metamorphic_stricter_checked")
			}
		}
	})
	hits.require(t, "grading_off_baseline", "grading_snapshot", "grading_legacy", "grading_disabled",
		"unverified_p0_hard_held", "attention_base_hold", "attention_effective_hold", "attention_hush",
		"action_push", "action_hold", "action_silence", "phone_allow", "phone_held", "metamorphic_stricter_checked")
}

// TestRapidDecayEventStoreBoundsAndIdempotency covers attention-decay event
// filtering, pruning bounds and idempotency, and the audit/restore store.
func TestRapidDecayEventStoreBoundsAndIdempotency(t *testing.T) {
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	hits := rapidNGHits{}

	eventAt := func(offset time.Duration, outcome assistantwire.AttentionDecayOutcome) assistantwire.AttentionDecayEvent {
		return assistantwire.AttentionDecayEvent{
			SourceKey: assistantwire.AttentionDecaySourceAssistant, Kind: assistantwire.NotificationKindNotifyUser,
			Outcome: outcome, At: base.Add(offset),
		}
	}

	// Deterministic witnesses: empty store, prune boundaries, idempotent second prune.
	st := &platformtest.MemStore{}
	store := attentiondecay.NewSettingsStore(st)
	events, err := store.Events(ctx, base, base.Add(time.Hour))
	if err != nil || len(events) != 0 {
		t.Fatalf("empty Events = %v, %v", events, err)
	}
	hits.hit("events_empty")
	for _, e := range []assistantwire.AttentionDecayEvent{
		eventAt(-2*time.Hour, assistantwire.AttentionDecayDismissed),
		eventAt(-time.Hour, assistantwire.AttentionDecayActed),
		eventAt(0, assistantwire.AttentionDecayDismissed),
		eventAt(time.Hour, assistantwire.AttentionDecayActed),
	} {
		if err := store.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := store.DeleteBefore(ctx, base)
	if err != nil || removed != 2 {
		t.Fatalf("DeleteBefore(base) = %d, %v; want 2", removed, err)
	}
	puts := st.Puts()
	removed2, err := store.DeleteBefore(ctx, base)
	if err != nil || removed2 != 0 || st.Puts() != puts {
		t.Fatalf("second DeleteBefore = %d, %v, puts %d -> %d; want idempotent 0 with no write", removed2, err, puts, st.Puts())
	}
	hits.hit("delete_idempotent")
	got, err := store.Events(ctx, base, base.Add(time.Hour))
	if err != nil || len(got) != 2 || !got[0].At.Equal(base) || !got[1].At.Equal(base.Add(time.Hour)) {
		t.Fatalf("Events after prune = %+v, %v", got, err)
	}
	hits.hit("events_inclusive_bounds")

	// Audit and restore: idempotent restore, unknown audit error, nil store errors.
	auditStore := decayAuditStore{st}
	if _, err := auditStore.Restored(ctx, assistantwire.AttentionDecaySourceAssistant, assistantwire.NotificationKindNotifyUser); err != nil {
		t.Fatal(err)
	}
	audit := assistantwire.AttentionDecayAudit{
		ID: "audit-1", SourceKey: assistantwire.AttentionDecaySourceAssistant,
		Kind: assistantwire.NotificationKindNotifyUser, OriginalLevel: assistantwire.LevelP1,
		Action: assistantwire.AttentionDecayPolicyHeld,
	}
	if err := auditStore.Append(ctx, audit); err != nil {
		t.Fatal(err)
	}
	restoredAt := base.Add(time.Minute)
	r1, err := auditStore.Restore(ctx, audit.ID, restoredAt)
	if err != nil || r1.AuditID != audit.ID || r1.OriginalLevel != assistantwire.LevelP1 || !r1.RestoredAt.Equal(restoredAt) {
		t.Fatalf("Restore = %+v, %v", r1, err)
	}
	r2, err := auditStore.Restore(ctx, audit.ID, restoredAt)
	if err != nil || r2 != r1 {
		t.Fatalf("second Restore = %+v, %v; want idempotent %+v", r2, err, r1)
	}
	hits.hit("audit_restore_idempotent")
	if restored, err := auditStore.Restored(ctx, audit.SourceKey, audit.Kind); err != nil || !restored {
		t.Fatalf("Restored = %v, %v; want true", restored, err)
	}
	if _, err := auditStore.Restore(ctx, "missing", restoredAt); err == nil {
		t.Fatal("missing audit restored")
	}
	hits.hit("audit_missing_error")
	// Non-UTC restore time is normalized to UTC.
	loc := time.FixedZone("plus8", 8*3600)
	r3, err := auditStore.Restore(ctx, audit.ID, restoredAt.In(loc))
	if err != nil || !r3.RestoredAt.Equal(restoredAt) || r3.RestoredAt.Location() != time.UTC {
		t.Fatalf("Restore with zone = %+v, %v", r3, err)
	}
	hits.hit("audit_restore_utc")

	nilEvent := attentiondecay.NewSettingsStore(nil)
	if _, err := nilEvent.Events(ctx, base, base); err == nil {
		t.Fatal("nil event store read succeeded")
	}
	if err := nilEvent.Append(ctx, auditToEvent(audit)); err == nil {
		t.Fatal("nil event store append succeeded")
	}
	if _, err := nilEvent.DeleteBefore(ctx, base); err == nil {
		t.Fatal("nil event store delete succeeded")
	}
	var nilAudit decayAuditStore
	if _, err := nilAudit.Restored(ctx, audit.SourceKey, audit.Kind); err == nil {
		t.Fatal("nil audit store Restored succeeded")
	}
	if err := nilAudit.Append(ctx, audit); err == nil {
		t.Fatal("nil audit store Append succeeded")
	}
	if _, err := nilAudit.Restore(ctx, audit.ID, restoredAt); err == nil {
		t.Fatal("nil audit store Restore succeeded")
	}
	hits.hit("nil_store_errors")

	// Component.RestoreAttentionDecay validates its arguments and stays available with the policy off.
	host := newFakeHost(t)
	g := host.gate()
	if _, err := g.RestoreAttentionDecay(ctx, "", restoredAt); err == nil {
		t.Fatal("empty audit id restored")
	}
	if _, err := g.RestoreAttentionDecay(ctx, "missing", restoredAt); err == nil {
		t.Fatal("unknown audit id restored")
	}
	hits.hit("component_restore_validation")

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 10).Draw(rt, "nEvents")
		offsets := []time.Duration{-3 * time.Hour, -2 * time.Hour, -time.Hour, 0, time.Hour, 2 * time.Hour}
		events := make([]assistantwire.AttentionDecayEvent, 0, n)
		store := &platformtest.MemStore{}
		es := attentiondecay.NewSettingsStore(store)
		for i := range n {
			ev := eventAt(offsets[rapid.IntRange(0, len(offsets)-1).Draw(rt, fmt.Sprintf("offset%d", i))],
				[]assistantwire.AttentionDecayOutcome{assistantwire.AttentionDecayDismissed, assistantwire.AttentionDecayActed}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("outcome%d", i))])
			events = append(events, ev)
			if err := es.Append(ctx, ev); err != nil {
				rt.Fatalf("Append: %v", err)
			}
		}
		cutoffIdx := rapid.IntRange(0, len(offsets)-1).Draw(rt, "cutoff")
		cutoff := base.Add(offsets[cutoffIdx])
		// Oracle: Events returns every event in [since, until] in stored order.
		since, until := base.Add(-2*time.Hour), base.Add(time.Hour)
		wantKept := 0
		for _, ev := range events {
			if !ev.At.Before(since) && !ev.At.After(until) {
				wantKept++
			}
		}
		gotEvents, err := es.Events(ctx, since, until)
		if err != nil || len(gotEvents) != wantKept {
			rt.Fatalf("Events = %d, %v; want %d", len(gotEvents), err, wantKept)
		}
		wantRemoved := int64(0)
		for _, ev := range events {
			if ev.At.Before(cutoff) {
				wantRemoved++
			}
		}
		removed, err := es.DeleteBefore(ctx, cutoff)
		if err != nil || removed != wantRemoved {
			rt.Fatalf("DeleteBefore = %d, %v; want %d", removed, err, wantRemoved)
		}
		if removed > 0 {
			hits.hit("delete_removed")
		} else {
			hits.hit("delete_none")
		}
		// Idempotent: a second prune removes nothing and writes nothing.
		puts := store.Puts()
		again, err := es.DeleteBefore(ctx, cutoff)
		if err != nil || again != 0 || store.Puts() != puts {
			rt.Fatalf("second DeleteBefore = %d, %v, puts %d -> %d", again, err, puts, store.Puts())
		}
		// Monotonic prune: a later cutoff leaves a suffix of the earlier survivors.
		later := cutoff.Add(time.Hour)
		wantLater := int64(0)
		for _, ev := range events {
			if !ev.At.Before(cutoff) && ev.At.Before(later) {
				wantLater++
			}
		}
		removedLater, err := es.DeleteBefore(ctx, later)
		if err != nil || removedLater != wantLater {
			rt.Fatalf("later DeleteBefore = %d, %v; want %d", removedLater, err, wantLater)
		}
		remaining, err := es.Events(ctx, base.Add(-24*time.Hour), base.Add(24*time.Hour))
		if err != nil {
			rt.Fatalf("remaining Events: %v", err)
		}
		wantRemaining := 0
		for _, ev := range events {
			if !ev.At.Before(later) {
				wantRemaining++
			}
		}
		if len(remaining) != wantRemaining {
			rt.Fatalf("remaining = %d, want %d", len(remaining), wantRemaining)
		}
		for _, ev := range remaining {
			if ev.At.Before(later) {
				rt.Fatalf("event at %v survived cutoff %v", ev.At, later)
			}
		}
	})
	hits.require(t, "events_empty", "events_inclusive_bounds", "delete_idempotent", "delete_removed", "delete_none",
		"audit_restore_idempotent", "audit_missing_error", "audit_restore_utc", "nil_store_errors", "component_restore_validation")
}

func auditToEvent(a assistantwire.AttentionDecayAudit) assistantwire.AttentionDecayEvent {
	return assistantwire.AttentionDecayEvent{SourceKey: a.SourceKey, Kind: a.Kind, Outcome: assistantwire.AttentionDecayActed, At: time.Now()}
}

// TestRapidParkWatchBoundsAndIdempotency covers park-watch authority bounds:
// internal callers, empty session, missing port, store hit/miss/error, scoped
// read arguments and idempotent repeated checks.
func TestRapidParkWatchBoundsAndIdempotency(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	hits := rapidNGHits{}
	run := func(tb rapidNGTB, session string, parkKind int, inbox, originsUnread bool, supervisor string, nowArg time.Time) {
		tb.Helper()
		h := newFakeHost(t)
		h.mu.Lock()
		h.main, h.supervisor = rapidNGMainChat, supervisor
		if inbox {
			h.inbox[rapidNGTwinChat] = true
		}
		h.originsUnread = originsUnread
		h.mu.Unlock()
		var store *parkHitStore
		if parkKind != 0 {
			store = &parkHitStore{MemStore: &platformtest.MemStore{}, hit: parkKind == 1}
			if parkKind == 3 {
				store.err = errors.New("db down")
			}
			h.SetStore(store)
		}
		g := h.gate()
		internal := session != "" && ((inbox && !originsUnread && session == rapidNGTwinChat) || (supervisor != "" && session == supervisor && session != rapidNGMainChat))
		want := session != "" && !internal && parkKind == 1
		wantCalls := 0
		if session != "" && !internal && parkKind != 0 {
			wantCalls = 1
		}
		for i := range 2 {
			got := g.ownerSubscribedParkWatch(context.Background(), "box", session, nowArg)
			if got != want {
				tb.Fatalf("ownerSubscribedParkWatch = %v, want %v (session=%q park=%d internal=%v)", got, want, session, parkKind, internal)
			}
			if store != nil && store.calls != wantCalls*(i+1) {
				tb.Fatalf("store calls = %d, want %d", store.calls, wantCalls*(i+1))
			}
			if wantCalls > 0 && (store.gotM != "box" || store.gotS != session || store.gotAge != parkWatchHitWindow) {
				tb.Fatalf("store args = %q/%q age %v", store.gotM, store.gotS, store.gotAge)
			}
		}
		if session == "" {
			hits.hit("park_empty_session")
		} else if internal {
			hits.hit("park_internal")
		} else if parkKind == 0 {
			hits.hit("park_no_port")
		} else if parkKind == 1 {
			hits.hit("park_hit")
		} else if parkKind == 2 {
			hits.hit("park_miss")
		} else {
			hits.hit("park_error")
		}
	}

	// Deterministic witnesses.
	for _, w := range []struct {
		session string
		park    int
		inbox   bool
		sup     string
		now     time.Time
	}{
		{"", 1, false, rapidNGSupChat, now},
		{rapidNGTwinChat, 1, true, rapidNGSupChat, now},
		{rapidNGSupChat, 1, false, rapidNGSupChat, now},
		{rapidNGMainChat, 1, false, rapidNGMainChat, now},
		{"park-chat", 0, false, rapidNGSupChat, now},
		{"park-chat", 1, false, rapidNGSupChat, now},
		{"park-chat", 2, false, rapidNGSupChat, now},
		{"park-chat", 3, false, rapidNGSupChat, now},
		{"park-chat", 1, false, rapidNGSupChat, time.Time{}},
	} {
		run(t, w.session, w.park, w.inbox, false, w.sup, w.now)
	}

	rapid.Check(t, func(rt *rapid.T) {
		sessions := []string{"", "park-chat", rapidNGTwinChat, rapidNGSupChat, rapidNGMainChat}
		session := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "session")]
		parkKind := rapid.IntRange(0, 3).Draw(rt, "parkKind")
		inbox := rapid.Bool().Draw(rt, "inbox")
		originsUnread := rapid.Bool().Draw(rt, "originsUnread")
		supervisor := []string{"", rapidNGSupChat, rapidNGMainChat}[rapid.IntRange(0, 2).Draw(rt, "supervisor")]
		var nowArg time.Time
		if rapid.Bool().Draw(rt, "zeroNow") {
			nowArg = time.Time{}
		} else {
			nowArg = now
		}
		run(rt, session, parkKind, inbox, originsUnread, supervisor, nowArg)
	})
	hits.require(t, "park_empty_session", "park_internal", "park_no_port", "park_hit", "park_miss", "park_error")
}

// TestRapidTrackPushCapAndCapPush covers AnyTrackCapped, trackPushCap and CapPush:
// card pushes never lower, caps never raise a level, idempotency and lookup
// short-circuits.
func TestRapidTrackPushCapAndCapPush(t *testing.T) {
	hits := rapidNGHits{}
	kinds := []string{assistantwire.NotifyPush, assistantwire.NotifyDone, assistantwire.NotifyInput, assistantwire.NotifyDecide}
	levels := []string{"", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2}
	caps := []string{"", assistantwire.LevelP0, assistantwire.LevelP1, assistantwire.LevelP2}

	check := func(tb rapidNGTB, tracks []rapidNGTrack, session, space string, n assistantwire.Notification) {
		tb.Helper()
		h := newFakeHost(t)
		h.mu.Lock()
		for _, tr := range tracks {
			h.tracks = append(h.tracks, fakeTrack{slug: tr.slug, archived: tr.archived, pushCap: tr.cap})
		}
		if session != "" {
			switch space {
			case "unknown":
				h.spaceUnknown[session] = true
			case "missing":
				h.spaces[session] = "zz"
			default:
				h.spaces[session] = space
			}
		}
		h.mu.Unlock()
		g := h.gate()
		anyCapped := false
		for _, tr := range tracks {
			if !tr.archived && rapidNGPushLevelRank(tr.cap) > 0 {
				anyCapped = true
			}
		}
		if g.AnyTrackCapped(context.Background()) != anyCapped {
			tb.Fatalf("AnyTrackCapped = %v, want %v (tracks=%+v)", !anyCapped, anyCapped, tracks)
		}
		if anyCapped {
			hits.hit("any_capped")
		} else {
			hits.hit("none_capped")
		}
		want := n
		card := rapidNGCardPush(n)
		lookup := !card && n.SessionID != "" && anyCapped
		if card {
			hits.hit("cap_card_skip")
		} else if n.SessionID == "" {
			hits.hit("cap_empty_session")
		} else if !anyCapped {
			hits.hit("cap_no_capped_track")
		} else {
			hits.hit("cap_lookup")
		}
		if lookup {
			limit := ""
			lookupSpace, known := "", true
			if session != "" && n.SessionID == session {
				lookupSpace = space
				if space == "unknown" {
					known = false
				}
			}
			if known && lookupSpace != "" {
				sp := lookupSpace
				if sp == "missing" {
					sp = "zz"
				}
				for _, tr := range tracks {
					if tr.slug == sp {
						limit = tr.cap
						break
					}
				}
			}
			want.Level = rapidNGCappedLevel(n.Kind, n.Level, limit)
			if limit == "" {
				hits.hit("cap_unknown_track")
			} else {
				hits.hit("cap_applied_track")
			}
			if rapidNGLoudnessRank(want.Level) > rapidNGLoudnessRank(n.Level) {
				hits.hit("cap_lowered")
			}
		}
		if card {
			want.Level = n.Level
		}
		got := n
		g.CapPush(context.Background(), &got)
		if got.Level != want.Level {
			tb.Fatalf("CapPush level = %q, want %q (kind=%q session=%q space=%q card=%v tracks=%+v)", got.Level, want.Level, n.Kind, n.SessionID, space, card, tracks)
		}
		if rapidNGLoudnessRank(got.Level) < rapidNGLoudnessRank(n.Level) {
			tb.Fatalf("CapPush raised level %q -> %q", n.Level, got.Level)
		}
		// Idempotent: capping twice is the same as capping once.
		again := got
		g.CapPush(context.Background(), &again)
		if again.Level != got.Level {
			tb.Fatalf("CapPush not idempotent: %q then %q", got.Level, again.Level)
		}
		asked := h.asked()
		if lookup && len(asked) != 2 {
			tb.Fatalf("ConversationSpace asked %d times, want 2 (session=%q)", len(asked), session)
		}
		if !lookup && len(asked) != 0 {
			tb.Fatalf("ConversationSpace asked %v without a lookup", asked)
		}
	}

	// Deterministic witnesses.
	for _, cap := range caps {
		for _, kind := range kinds {
			for _, lvl := range levels {
				n := assistantwire.Notification{Kind: kind, SessionID: "s1", Level: lvl}
				check(t, []rapidNGTrack{{slug: "t0", cap: cap}}, "s1", "t0", n)
			}
		}
	}
	check(t, []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2, archived: true}}, "s1", "t0", assistantwire.Notification{Kind: assistantwire.NotifyPush, SessionID: "s1", Level: assistantwire.LevelP0})
	check(t, []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2, archived: true}, {slug: "t1", cap: assistantwire.LevelP1}}, "s1", "t0", assistantwire.Notification{Kind: assistantwire.NotifyPush, SessionID: "s1", Level: assistantwire.LevelP0})
	check(t, []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2}}, "s1", "unknown", assistantwire.Notification{Kind: assistantwire.NotifyPush, SessionID: "s1", Level: assistantwire.LevelP0})
	check(t, []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2}}, "s1", "missing", assistantwire.Notification{Kind: assistantwire.NotifyPush, SessionID: "s1", Level: assistantwire.LevelP0})
	check(t, nil, "s1", "t0", assistantwire.Notification{Kind: assistantwire.NotifyPush, SessionID: "s1", Level: assistantwire.LevelP0})
	check(t, []rapidNGTrack{{slug: "t0", cap: assistantwire.LevelP2}}, "", "t0", assistantwire.Notification{Kind: assistantwire.NotifyPush, SessionID: "", Level: assistantwire.LevelP0})

	rapid.Check(t, func(rt *rapid.T) {
		nTracks := rapid.IntRange(0, 2).Draw(rt, "nTracks")
		tracks := make([]rapidNGTrack, 0, nTracks)
		for i := range nTracks {
			tracks = append(tracks, rapidNGTrack{
				slug:     fmt.Sprintf("t%d", i),
				cap:      caps[rapid.IntRange(0, len(caps)-1).Draw(rt, fmt.Sprintf("cap%d", i))],
				archived: rapid.Bool().Draw(rt, fmt.Sprintf("archived%d", i)),
			})
		}
		spaces := []string{"", "t0", "t1", "unknown", "missing"}
		session := []string{"", "s1"}[rapid.IntRange(0, 1).Draw(rt, "session")]
		space := spaces[rapid.IntRange(0, len(spaces)-1).Draw(rt, "space")]
		n := assistantwire.Notification{
			Kind:      kinds[rapid.IntRange(0, len(kinds)-1).Draw(rt, "kind")],
			SessionID: []string{"", "s1"}[rapid.IntRange(0, 1).Draw(rt, "notifSession")],
			Level:     levels[rapid.IntRange(0, len(levels)-1).Draw(rt, "level")],
		}
		if rapid.Bool().Draw(rt, "interaction") {
			n.Interaction = &proto.Interaction{ID: "ix"}
		}
		if rapid.Bool().Draw(rt, "todo") {
			n.Todo = &assistantwire.NotifyTodo{ID: "todo_1"}
		}
		check(rt, tracks, session, space, n)
	})
	hits.require(t, "any_capped", "none_capped", "cap_card_skip", "cap_empty_session", "cap_no_capped_track",
		"cap_lookup", "cap_unknown_track", "cap_applied_track", "cap_lowered")
}

// TestRapidIsInternalScheduleCaller covers the internal-caller predicate for
// Inbox twins, background supervisors and the main conversation.
func TestRapidIsInternalScheduleCaller(t *testing.T) {
	hits := rapidNGHits{}
	check := func(tb rapidNGTB, session string, inbox, originsUnread bool, main, supervisor string) {
		tb.Helper()
		h := newFakeHost(t)
		h.mu.Lock()
		h.main, h.supervisor = main, supervisor
		if inbox {
			h.inbox[session] = true
		}
		h.originsUnread = originsUnread
		h.mu.Unlock()
		want := false
		if session != "" {
			inboxKnown := inbox && !originsUnread
			want = inboxKnown || (supervisor != "" && session == supervisor && session != main)
		}
		if got := h.gate().IsInternalScheduleCaller(context.Background(), "box", session); got != want {
			tb.Fatalf("IsInternalScheduleCaller(%q) = %v, want %v (inbox=%v originsUnread=%v main=%q sup=%q)", session, got, want, inbox, originsUnread, main, supervisor)
		}
		switch {
		case session == "":
			hits.hit("internal_empty")
		case want && inbox && !originsUnread:
			hits.hit("internal_inbox")
		case want:
			hits.hit("internal_supervisor")
		default:
			hits.hit("internal_owner")
		}
	}
	// Deterministic witnesses.
	check(t, "", true, false, "main", "sup")
	check(t, "twin", true, false, "main", "sup")
	check(t, "twin", true, true, "main", "sup")
	check(t, "sup", false, false, "main", "sup")
	check(t, "main", false, false, "main", "main")
	check(t, "user", false, false, "main", "sup")

	rapid.Check(t, func(rt *rapid.T) {
		sessions := []string{"", "twin", "sup", "main", "user"}
		session := sessions[rapid.IntRange(0, len(sessions)-1).Draw(rt, "session")]
		inbox := rapid.Bool().Draw(rt, "inbox")
		originsUnread := rapid.Bool().Draw(rt, "originsUnread")
		main := []string{"main", ""}[rapid.IntRange(0, 1).Draw(rt, "main")]
		supervisor := []string{"sup", "", "main"}[rapid.IntRange(0, 2).Draw(rt, "supervisor")]
		check(rt, session, inbox, originsUnread, main, supervisor)
	})
	hits.require(t, "internal_empty", "internal_inbox", "internal_supervisor", "internal_owner")
}

// TestRapidDecodeDecayEventsAndAugmentPhoneNotifyTools covers decay event JSON
// decoding bounds and phone_notify schema augmentation invariants.
func TestRapidDecodeDecayEventsAndAugmentPhoneNotifyTools(t *testing.T) {
	hits := rapidNGHits{}
	if got, err := attentiondecay.DecodeEvents(nil); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("attentiondecay.DecodeEvents(nil) = %v, %v; want empty non-nil", got, err)
	}
	hits.hit("decode_empty")
	if _, err := attentiondecay.DecodeEvents(json.RawMessage("{")); err == nil {
		t.Fatal("invalid decay JSON decoded")
	}
	hits.hit("decode_invalid")
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 4).Draw(rt, "nEvents")
		events := make([]assistantwire.AttentionDecayEvent, 0, n)
		for i := range n {
			events = append(events, assistantwire.AttentionDecayEvent{
				SourceKey: assistantwire.AttentionDecaySourceAssistant, Kind: assistantwire.NotificationKindNotifyUser,
				Outcome: []assistantwire.AttentionDecayOutcome{assistantwire.AttentionDecayDismissed, assistantwire.AttentionDecayActed}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("outcome%d", i))],
				At:      base.Add(time.Duration(rapid.IntRange(-4, 4).Draw(rt, fmt.Sprintf("minute%d", i))) * time.Minute),
			})
		}
		raw, err := json.Marshal(events)
		if err != nil {
			rt.Fatalf("marshal: %v", err)
		}
		got, err := attentiondecay.DecodeEvents(raw)
		if err != nil || len(got) != len(events) {
			rt.Fatalf("decodeDecayEvents = %d, %v; want %d", len(got), err, len(events))
		}
		for i := range events {
			if got[i] != events[i] {
				rt.Fatalf("event %d = %+v, want %+v", i, got[i], events[i])
			}
		}
	})

	// AugmentPhoneNotifyTools: adds missing gate args once, preserves originals
	// and unrelated tools, never mutates the input slice.
	toolKinds := []int{0, 1, 2, 3}
	for _, kind := range toolKinds {
		switch kind {
		case 0:
			in := []proto.Tool{{Name: "phone_notify", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`)}}
			orig := slices.Clone(in[0].InputSchema)
			got := AugmentPhoneNotifyTools(in)
			var schema map[string]any
			if err := json.Unmarshal(got[0].InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			props, _ := schema["properties"].(map[string]any)
			if props["push_level"] == nil || props["owner_quote"] == nil || props["title"] == nil {
				t.Fatalf("augmented schema = %s", got[0].InputSchema)
			}
			if string(in[0].InputSchema) != string(orig) {
				t.Fatal("input schema mutated")
			}
			hits.hit("augment_added")
			// Idempotent: augmenting the output again changes nothing.
			again := AugmentPhoneNotifyTools(got)
			if string(again[0].InputSchema) != string(got[0].InputSchema) {
				t.Fatalf("augment not idempotent: %s vs %s", again[0].InputSchema, got[0].InputSchema)
			}
			hits.hit("augment_idempotent")
		case 1:
			in := []proto.Tool{{Name: "other", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)}}
			got := AugmentPhoneNotifyTools(in)
			if len(got) != 1 || string(got[0].InputSchema) != string(in[0].InputSchema) {
				t.Fatalf("unrelated tool changed: %+v", got)
			}
			hits.hit("augment_unrelated")
		case 2:
			in := []proto.Tool{{Name: "phone_notify", InputSchema: json.RawMessage(`{bad`)}, {Name: "phone_notify", InputSchema: json.RawMessage(`{"type":"object","properties":[]}`)}, {Name: "phone_notify", InputSchema: json.RawMessage(`{"type":"object","properties":{"push_level":{"type":"string"},"owner_quote":{"type":"string"}}}`)}}
			got := AugmentPhoneNotifyTools(in)
			for i := range in {
				if string(got[i].InputSchema) != string(in[i].InputSchema) {
					t.Fatalf("tool %d changed: %s vs %s", i, got[i].InputSchema, in[i].InputSchema)
				}
			}
			hits.hit("augment_skipped")
		case 3:
			if got := AugmentPhoneNotifyTools(nil); got != nil {
				t.Fatalf("nil tools = %v", got)
			}
			hits.hit("augment_empty")
		}
	}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 4).Draw(rt, "nTools")
		in := make([]proto.Tool, 0, n)
		for i := range n {
			switch rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("toolKind%d", i)) {
			case 0:
				in = append(in, proto.Tool{Name: "phone_notify", InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}}}`)})
			case 1:
				in = append(in, proto.Tool{Name: "phone_device_info", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)})
			case 2:
				in = append(in, proto.Tool{Name: "phone_notify", InputSchema: json.RawMessage(`{bad`)})
			case 3:
				in = append(in, proto.Tool{Name: "phone_notify", InputSchema: json.RawMessage(`{"type":"object","properties":[]}`)})
			}
		}
		orig := make([]string, len(in))
		for i := range in {
			orig[i] = string(in[i].InputSchema)
		}
		got := AugmentPhoneNotifyTools(in)
		if len(got) != len(in) {
			rt.Fatalf("len = %d, want %d", len(got), len(in))
		}
		for i := range in {
			if string(in[i].InputSchema) != orig[i] {
				rt.Fatalf("input %d mutated", i)
			}
			if in[i].Name != "phone_notify" || in[i].InputSchema == nil {
				if string(got[i].InputSchema) != orig[i] {
					rt.Fatalf("tool %d changed", i)
				}
				continue
			}
			var before, after map[string]any
			if json.Unmarshal(in[i].InputSchema, &before) != nil {
				if string(got[i].InputSchema) != orig[i] {
					rt.Fatalf("invalid tool %d changed", i)
				}
				continue
			}
			props, ok := before["properties"].(map[string]any)
			if !ok {
				if string(got[i].InputSchema) != orig[i] {
					rt.Fatalf("tool %d without properties changed", i)
				}
				continue
			}
			if err := json.Unmarshal(got[i].InputSchema, &after); err != nil {
				rt.Fatalf("augmented tool %d invalid JSON: %v", i, err)
			}
			afterProps, _ := after["properties"].(map[string]any)
			if afterProps["push_level"] == nil || afterProps["owner_quote"] == nil {
				rt.Fatalf("tool %d missing gate args: %s", i, got[i].InputSchema)
			}
			for k, v := range props {
				if afterProps[k] == nil {
					rt.Fatalf("tool %d lost property %q", i, k)
				}
				_ = v
			}
		}
	})
	hits.require(t, "decode_empty", "decode_invalid", "augment_added", "augment_idempotent", "augment_unrelated", "augment_skipped", "augment_empty")
}
