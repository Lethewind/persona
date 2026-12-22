package curate

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestStableK(t *testing.T) {
	for n, want := range map[int]int{0: 2, 1: 2, 4: 2, 5: 3, 20: 3, 21: 4, 40: 6, 100: 15} {
		if got := StableK(n); got != want {
			t.Errorf("StableK(%d) = %d, want %d", n, got, want)
		}
	}
}

// days returns n active days from 2026-01-01.
func days(n int) []string {
	var out []string
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("2026-%02d-%02d", 1+i/28, 1+i%28))
	}
	return out
}

func occ(ds ...string) []occurrence {
	var out []occurrence
	for i, d := range ds {
		out = append(out, occurrence{fmt.Sprintf("chats/%d", i), d})
	}
	return out
}

// A user with little data: two consistent occurrences on two active days are enough; one is not; two on one day
// are not.
func TestSettleLittleData(t *testing.T) {
	s := &store.State{ActiveDays: days(3)}
	e := &entry.Entry{Grain: entry.Class, Origin: entry.Behavior, Status: entry.Candidate, Last: s.ActiveDays[2]}
	today := s.ActiveDays[2]
	ds := s.ActiveDays
	if d, _ := Settle(s, e, Tally{For: occ(ds[0]), Days: ds[:1]}, today); d.Status != entry.Candidate {
		t.Errorf("one occurrence: %s", d.Status)
	}
	if d, _ := Settle(s, e, Tally{For: occ(ds[0], ds[0]), Days: ds[:1]}, today); d.Status != entry.Candidate {
		t.Errorf("one active day: %s", d.Status)
	}
	if d, _ := Settle(s, e, Tally{For: occ(ds[0], ds[2]), Days: []string{ds[0], ds[2]}}, today); d.Status != entry.Stable {
		t.Errorf("two on two days: %s", d.Status)
	}
	// the user's own words and the hand-written memory start stable
	own := &entry.Entry{Grain: entry.Action, Origin: entry.SelfReport, Last: today}
	if d, _ := Settle(s, own, Tally{For: occ(ds[0]), Days: ds[:1]}, today); d.Status != entry.Stable {
		t.Errorf("self-report: %s", d.Status)
	}
}

// A user with much data: 40 chances need 6 consistent ones; a counter-example in the last 20 active days keeps it
// from stable, and ≥25% of them make it shifting; one long ago does not.
func TestSettleMuchData(t *testing.T) {
	s := &store.State{ActiveDays: days(60)}
	ds := s.ActiveDays
	today := ds[59]
	e := &entry.Entry{Grain: entry.Class, Origin: entry.Behavior, Status: entry.Candidate, Last: today}
	var five, six []occurrence
	for i := 0; i < 6; i++ {
		six = append(six, occurrence{fmt.Sprintf("chats/%d", i), ds[50+i]})
	}
	five = six[:5]
	against := func(n int, from int) []occurrence {
		var out []occurrence
		for i := 0; i < n; i++ {
			out = append(out, occurrence{fmt.Sprintf("chats/x%d", i), ds[from+i]})
		}
		return out
	}
	// 40 chances: 34 against long ago (outside the last 20 active days)
	if d, _ := Settle(s, e, Tally{For: five, Against: against(35, 0), Days: ds}, today); d.Status != entry.Candidate {
		t.Errorf("5 of 40: %s", d.Status)
	}
	if d, _ := Settle(s, e, Tally{For: six, Against: against(34, 0), Days: ds}, today); d.Status != entry.Stable {
		t.Errorf("6 of 40, counters long ago: %s", d.Status)
	}
	if d, _ := Settle(s, e, Tally{For: six, Against: against(1, 45), Days: ds}, today); d.Status != entry.Candidate {
		t.Errorf("a recent counter keeps it from stable: %s", d.Status)
	}
	if d, _ := Settle(s, e, Tally{For: six, Against: against(2, 45), Days: ds}, today); d.Status != entry.Shifting {
		t.Errorf("2 of 8 recent against: %s", d.Status)
	}
	// quiet for 180 active days (established class): dormant; a confirmed one is asked about instead
	longDays := days(200)
	longState := &store.State{ActiveDays: longDays}
	quiet := &entry.Entry{Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable, Last: longDays[10]}
	if d, _ := Settle(longState, quiet, Tally{For: occ(longDays[9], longDays[10]), Days: longDays[9:11]}, longDays[199]); d.Status != entry.Dormant {
		t.Errorf("quiet established: %s", d.Status)
	}
	quiet.Verdicts = []entry.Verdict{{Mark: "right", By: "user"}}
	if d, ask := Settle(longState, quiet, Tally{For: occ(longDays[9], longDays[10]), Days: longDays[9:11]}, longDays[199]); d.Status != entry.Stable || !ask {
		t.Errorf("confirmed and quiet: %s ask %v", d.Status, ask)
	}
	// calendar gaps do not count: 3 active days spread over months are 3 active days
	sparse := &store.State{ActiveDays: []string{"2026-01-01", "2026-03-01", "2026-06-01"}}
	se := &entry.Entry{Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable, Last: "2026-01-01"}
	if d, _ := Settle(sparse, se, Tally{For: occ("2026-01-01", "2026-01-01")}, "2026-06-01"); d.Status == entry.Dormant {
		t.Error("dormant by the calendar")
	}
}

// One-off action entries sleep after 90 active days (not 40); established/durable entries (class, abstract, durable,
// self/person facts, or multi-day corroborated) stay awake past 90 and sleep after 180 active days.
func TestSettleDormantTiers(t *testing.T) {
	ds := days(200)
	s := &store.State{ActiveDays: ds}
	// 45 quiet days: neither one-off nor established sleeps.
	oneOff := &entry.Entry{Facet: entry.World, Grain: entry.Action, Origin: entry.Behavior, Status: entry.Candidate, Last: ds[0]}
	if d, _ := Settle(s, oneOff, Tally{For: occ(ds[0]), Days: ds[:1]}, ds[45]); d.Status == entry.Dormant {
		t.Errorf("one-off slept too early at 45 days: %+v", d)
	}
	// 95 quiet days: one-off sleeps, established class stays awake.
	if d, _ := Settle(s, oneOff, Tally{For: occ(ds[0]), Days: ds[:1]}, ds[95]); d.Status != entry.Dormant {
		t.Errorf("one-off did not sleep at 95 days: %+v", d)
	}
	cls := &entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable, Last: ds[1]}
	if d, _ := Settle(s, cls, Tally{For: occ(ds[0], ds[1]), Days: ds[:2]}, ds[95]); d.Status != entry.Stable {
		t.Errorf("established class slept too early at 94 days: %+v", d)
	}
	// 185 quiet days: established class sleeps.
	if d, _ := Settle(s, cls, Tally{For: occ(ds[0], ds[1]), Days: ds[:2]}, ds[186]); d.Status != entry.Dormant {
		t.Errorf("established class did not sleep at 185 days: %+v", d)
	}
	// Durable single-day action also gets the 180-day window.
	dur := &entry.Entry{Facet: entry.Interaction, Grain: entry.Action, Origin: entry.Behavior, Flags: []string{"durable"}, Last: ds[0],
		Evidence: []entry.Evidence{{Ref: "chats/a", Day: ds[0], Who: entry.WhoSelf}}}
	if d, _ := Settle(s, dur, Tally{For: occ(ds[0]), Days: ds[:1]}, ds[95]); d.Status != entry.Stable {
		t.Errorf("durable action slept too early at 95 days: %+v", d)
	}
}

// What the user said holds from now on ("always", "remember this") is stable at once, in their own words only.
func TestSettleDurable(t *testing.T) {
	s := &store.State{ActiveDays: days(3)}
	e := &entry.Entry{Grain: entry.Action, Origin: entry.Behavior, Flags: []string{"durable"}, Last: s.ActiveDays[0],
		Evidence: []entry.Evidence{{Ref: "chats/a", Day: s.ActiveDays[0], Who: entry.WhoSelf}}}
	if d, _ := Settle(s, e, Tally{For: occ(s.ActiveDays[0])}, s.ActiveDays[2]); d.Status != entry.Stable {
		t.Errorf("durable: %s", d.Status)
	}
	e.Evidence[0].Who = "person:b"
	if d, _ := Settle(s, e, Tally{For: occ(s.ActiveDays[0])}, s.ActiveDays[2]); d.Status != entry.Candidate {
		t.Errorf("durable, not the user's words: %s", d.Status)
	}
}

// One sighting settles a fact the user states about themself, a fact or a promise on a person's or the user's own
// line, and anything from "about me"; a view, a habit, an evaluation or a reading needs a second.
func TestSettleOneSightingFacts(t *testing.T) {
	s := &store.State{ActiveDays: days(3)}
	d0, today := s.ActiveDays[0], s.ActiveDays[2]
	own := []entry.Evidence{{Ref: "chats/a", Day: d0, Who: entry.WhoSelf, Role: "user", Quote: "我负责 project-x 的数据管线"}}
	one := Tally{For: occ(d0), Days: []string{d0}}
	for _, c := range []struct {
		name string
		e    *entry.Entry
		want entry.Status
	}{
		{"self role", &entry.Entry{Facet: entry.Persona, Grain: entry.Action, Origin: entry.Behavior, Type: "responsibility", Evidence: own}, entry.Stable},
		{"self opinion", &entry.Entry{Facet: entry.Persona, Grain: entry.Action, Origin: entry.Behavior, Type: "opinion", Evidence: own}, entry.Candidate},
		{"role said by another", &entry.Entry{Facet: entry.Persona, Grain: entry.Action, Origin: entry.Behavior, Type: "role",
			Evidence: []entry.Evidence{{Ref: "chats/a", Day: d0, Who: "person:b", Role: "other", Quote: "他负责 project-x"}}}, entry.Candidate},
		{"about me", &entry.Entry{Facet: entry.Persona, Grain: entry.Action, Origin: entry.SelfReport, Type: "values", Evidence: own}, entry.Stable},
		{"person fact", &entry.Entry{Facet: entry.People, Grain: entry.Action, Origin: entry.Behavior, Part: entry.PartFact, Evidence: own}, entry.Stable},
		{"person promise", &entry.Entry{Facet: entry.People, Grain: entry.Action, Origin: entry.Behavior, Part: entry.PartCommitment, Evidence: own}, entry.Stable},
		{"person fact, reported", &entry.Entry{Facet: entry.People, Grain: entry.Action, Origin: entry.Behavior, Part: entry.PartFact, ReportedOnly: true, Evidence: own}, entry.Candidate},
		{"person evaluation", &entry.Entry{Facet: entry.People, Grain: entry.Action, Origin: entry.Behavior, Part: entry.PartUserEval, Evidence: own}, entry.Candidate},
		{"person reading", &entry.Entry{Facet: entry.People, Grain: entry.Action, Origin: entry.Behavior, Part: entry.PartInferred, Inferred: true, Evidence: own}, entry.Candidate},
	} {
		c.e.Last = d0
		if d, _ := Settle(s, c.e, one, today); d.Status != c.want {
			t.Errorf("%s: %s, want %s", c.name, d.Status, c.want)
		}
	}
}

// A core principle (evidence in four ISO weeks) is not put to sleep by quiet days: the user is asked once.
func TestSettleRootedAsksInsteadOfSleeping(t *testing.T) {
	ds := days(250)
	s := &store.State{ActiveDays: ds}
	e := &entry.Entry{Facet: entry.Judgement, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Stable, Last: ds[21]}
	tally := Tally{For: occ(ds[0], ds[7], ds[14], ds[21]), Days: []string{ds[0], ds[7], ds[14], ds[21]}}
	d, ask := Settle(s, e, tally, ds[230])
	if d.Status != entry.Stable || !ask {
		t.Fatalf("rooted: %+v ask %v", d, ask)
	}
	e.Flags = []string{flagAskedDormant}
	if d, ask := Settle(s, e, tally, ds[230]); d.Status != entry.Stable || ask {
		t.Errorf("asked once: %+v ask %v", d, ask)
	}
}

// Three-clock lifecycle tests (ClockGuardrail, ClockDeclaration, ClockEphemeral).
func TestSettleThreeClocks(t *testing.T) {
	// Build 400 sequential active calendar days starting from 2025-01-01.
	active400 := make([]string, 400)
	y, m, day := 2025, 1, 1
	daysInMonth := func(yr, mo int) int {
		switch mo {
		case 2:
			if yr%4 == 0 {
				return 29
			}
			return 28
		case 4, 6, 9, 11:
			return 30
		default:
			return 31
		}
	}
	for i := range active400 {
		active400[i] = fmt.Sprintf("%04d-%02d-%02d", y, m, day)
		day++
		if day > daysInMonth(y, m) {
			day = 1
			m++
			if m > 12 {
				m = 1
				y++
			}
		}
	}
	st := &store.State{ActiveDays: active400}

	// Clock A (ClockGuardrail): silent for 365+ active days MUST stay Stable (never Dormant).
	guard := &entry.Entry{
		Facet:       entry.Interaction,
		Grain:       entry.Class,
		MemoryClass: entry.ClassUniversalContract,
		Clock:       entry.ClockGuardrail,
		Status:      entry.Stable,
		Last:        active400[5],
		Evidence:    []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p1", Day: active400[5], Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, Quote: "浇水先摸盆土干湿"}},
	}
	if d, ask := Settle(st, guard, Tally{For: occ(active400[4], active400[5]), Days: []string{active400[4], active400[5]}}, active400[380]); d.Status != entry.Stable || ask {
		t.Fatalf("ClockGuardrail quiet 375 active days: got status=%s ask=%v (%s), want stable/false", d.Status, ask, d.Why)
	}
	// Clock A guardrail settles on 1 explicit direct user statement.
	singleGuard := &entry.Entry{
		Facet:           entry.Interaction,
		Grain:           entry.Action,
		Type:            entry.LedgerKindGuardrail,
		GuardrailExempt: true,
		Status:          entry.Candidate,
		Last:            active400[10],
		Evidence:        []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p1", Day: active400[10], Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement, Quote: "不要把落叶的盆栽当成枯死"}},
	}
	if d, _ := Settle(st, singleGuard, Tally{For: occ(active400[10]), Days: []string{active400[10]}}, active400[380]); d.Status != entry.Stable {
		t.Fatalf("ClockGuardrail single direct guardrail: got %s (%s), want stable", d.Status, d.Why)
	}
	// Clock A shifts only when recent counter-examples are >= 25% AND >= 3.
	if d, _ := Settle(st, guard, Tally{
		For:     occ(active400[370], active400[371]),
		Against: occ(active400[372], active400[373]), // 2 counters (< 3)
		Days:    active400[370:374],
	}, active400[380]); d.Status != entry.Stable {
		t.Errorf("ClockGuardrail with only 2 recent counters should stay stable, got %s", d.Status)
	}
	if d, _ := Settle(st, guard, Tally{
		For:     occ(active400[370], active400[371]),
		Against: occ(active400[372], active400[373], active400[374]), // 3 counters (>= 25% and >= 3)
		Days:    active400[370:375],
	}, active400[380]); d.Status != entry.Shifting {
		t.Errorf("ClockGuardrail with 3 recent counters (>=25%%) should shift, got %s", d.Status)
	}

	// Clock B (ClockDeclaration): permanent direct self-declaration stays Stable even after 365+ quiet days,
	// and is NOT killed by entry.IsUnreliableOneOff.
	decl := &entry.Entry{
		Facet:    entry.Persona,
		Grain:    entry.Action,
		Type:     "role",
		Clock:    entry.ClockDeclaration,
		Status:   entry.Stable,
		Count:    1,
		Last:     active400[5],
		Leverage: &entry.Leverage{Reach: entry.ReachOneOff},
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/m1/s1", Day: active400[5], SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Who: entry.WhoSelf, Role: "user", Quote: "负责合成职责甲方向"}},
	}
	if entry.IsUnreliableOneOff(decl) {
		t.Error("ClockDeclaration direct self-statement must NOT be filtered by IsUnreliableOneOff")
	}
	if d, _ := Settle(st, decl, Tally{For: occ(active400[5]), Days: []string{active400[5]}}, active400[380]); d.Status != entry.Stable {
		t.Fatalf("ClockDeclaration permanent self fact quiet 375d: got %s (%s), want stable", d.Status, d.Why)
	}
	// Clock B with Expiring="role" asks once after 90 active days; Expiring="recent" becomes Dormant after 30 active days.
	roleSeed := &entry.Entry{
		Facet:      entry.Persona,
		Origin:     entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		Status:     entry.Stable,
		Last:       active400[5],
		Seed:       &entry.SeedInfo{Kind: "fact", Confirmed: active400[5], Expiring: "role"},
	}
	if d, ask := Settle(st, roleSeed, Tally{}, active400[100]); d.Status != entry.Stable || !ask {
		t.Errorf("ClockDeclaration Expiring=role at 95d: got status=%s ask=%v, want stable/ask=true", d.Status, ask)
	}
	recentSeed := &entry.Entry{
		Facet:      entry.Persona,
		Origin:     entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		Status:     entry.Stable,
		Last:       active400[5],
		Seed:       &entry.SeedInfo{Kind: "fact", Confirmed: active400[5], Expiring: "recent"},
	}
	if d, _ := Settle(st, recentSeed, Tally{}, active400[40]); d.Status != entry.Dormant {
		t.Errorf("ClockDeclaration Expiring=recent at 35d: got %s, want dormant", d.Status)
	}

	// Clock C (ClockEphemeral): strict 14d recall exit (Candidate) and 30d auto-dormant (Dormant), plus 60d ops_runbook dormant.
	eph := &entry.Entry{
		Facet:  entry.World,
		Grain:  entry.Action,
		Type:   "status",
		Text:   "PR #404 正在等合并",
		Status: entry.Stable,
		Last:   active400[10],
	}
	if d, _ := Settle(st, eph, Tally{For: occ(active400[10]), Days: []string{active400[10]}}, active400[26]); d.Status != entry.Candidate {
		t.Errorf("ClockEphemeral at 16d should exit active recall (candidate), got %s (%s)", d.Status, d.Why)
	}
	if d, _ := Settle(st, eph, Tally{For: occ(active400[10]), Days: []string{active400[10]}}, active400[45]); d.Status != entry.Dormant {
		t.Errorf("ClockEphemeral at 35d should become dormant, got %s (%s)", d.Status, d.Why)
	}
	ops := &entry.Entry{
		Facet:       entry.Tools,
		Grain:       entry.Action,
		MemoryClass: entry.ClassOpsRunbook,
		Text:        "在 host-a 上执行 go test",
		Status:      entry.Stable,
		Last:        active400[10],
	}
	if d, _ := Settle(st, ops, Tally{For: occ(active400[10]), Days: []string{active400[10]}}, active400[75]); d.Status != entry.Dormant {
		t.Errorf("ClockEphemeral ops_runbook at 65d should become dormant, got %s (%s)", d.Status, d.Why)
	}
}
