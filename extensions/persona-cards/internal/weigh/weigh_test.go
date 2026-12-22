package weigh

import (
	"fmt"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

func item(day string, label Label, opts ...func(*Item)) Item {
	it := Item{ID: day + string(label), Date: day, Label: label, Text: "invented words " + day, Source: "persona_chat"}
	for _, o := range opts {
		o(&it)
	}
	return it
}

func longTerm(it *Item)  { it.Generalizer = true }
func emotional(it *Item) { it.Emotional = true }

func TestCountsByDayNotByMessage(t *testing.T) {
	g := Group{Rule: "shorter", Items: []Item{
		item("2026-12-01", StyleCorrection), item("2026-12-01", StyleCorrection), item("2026-12-01", StyleCorrection),
	}}
	s := Score(g, 0, DefaultPolicy(now))
	if s.Days != 1 {
		t.Fatalf("days = %d, want 1", s.Days)
	}
	if s.Score > WeightCorrection {
		t.Fatalf("three corrections on one day weigh as one day: %v", s.Score)
	}
	if len(s.Quotes) != 1 {
		t.Fatalf("one quote per day: %d", len(s.Quotes))
	}
}

func TestDecayHalvesEveryNinetyDays(t *testing.T) {
	g := Group{Rule: "x", Items: []Item{item("2026-09-11", StyleCorrection)}} // 90 days before now
	s := Score(g, 0, DefaultPolicy(now))
	if s.Score < 0.99 || s.Score > 1.01 {
		t.Fatalf("a 90-day-old correction weighs half: %v", s.Score)
	}
}

func TestAdoption(t *testing.T) {
	p := DefaultPolicy(now)
	groups := []Group{
		{Rule: "long-term once", Items: []Item{item("2026-12-01", ExplicitStyle, longTerm)}},
		{Rule: "two days of corrections", Items: []Item{item("2026-12-01", StyleCorrection), item("2026-12-03", StyleCorrection)}},
		{Rule: "one correction", Items: []Item{item("2026-12-02", StyleCorrection)}},
		{Rule: "one-day outburst", Items: []Item{item("2026-12-04", StyleCorrection, emotional), item("2026-12-04", StyleCorrection, emotional)}},
		{Rule: "praise on four days", Items: []Item{item("2026-12-01", StylePraise), item("2026-12-02", StylePraise), item("2026-12-03", StylePraise), item("2026-12-05", StylePraise)}},
		{Rule: "inferred only", Items: []Item{item("2026-12-01", Inferred), item("2026-12-02", Inferred), item("2026-12-03", Inferred)}},
	}
	out := Decide(groups, p)
	rules := map[string]bool{}
	for _, r := range out.Rules {
		rules[r.Rule] = true
	}
	watching := map[string]string{}
	for _, w := range out.Watching {
		watching[w.Rule] = w.Why
	}
	for _, want := range []string{"long-term once", "two days of corrections"} {
		if !rules[want] {
			t.Errorf("%q should be a rule; rules %v, watching %v", want, rules, watching)
		}
	}
	if watching["one correction"] != WhyNotEnough {
		t.Errorf("one correction waits: %v", watching)
	}
	if watching["one-day outburst"] != WhyOneDayEmotional {
		t.Errorf("a one-day emotional outburst goes to watching: %v", watching)
	}
	if watching["inferred only"] != WhyInferred {
		t.Errorf("inferences wait: %v", watching)
	}
	if rules["praise on four days"] {
		// 4 days × 1 point decayed a little stays under the threshold of 4.
		t.Errorf("praise alone needs more than four recent days")
	}
}

func TestOutburstThatCameBackCounts(t *testing.T) {
	g := []Group{{Rule: "stop the lists", Items: []Item{
		item("2026-11-20", StyleCorrection, emotional), item("2026-12-02", StyleCorrection),
	}}}
	out := Decide(g, DefaultPolicy(now))
	if len(out.Rules) != 1 {
		t.Fatalf("the same complaint on another day starts counting: %+v", out)
	}
}

func TestLaterExplicitInstructionOverridesEarlier(t *testing.T) {
	groups := []Group{
		{Rule: "use tables for comparisons", Opposes: []int{1}, Items: []Item{item("2026-11-01", ExplicitStyle, longTerm), item("2026-11-03", StyleCorrection)}},
		{Rule: "never use tables", Opposes: []int{0}, Items: []Item{item("2026-12-08", ExplicitStyle, longTerm)}},
	}
	out := Decide(groups, DefaultPolicy(now))
	if len(out.Rules) != 1 || out.Rules[0].Rule != "never use tables" {
		t.Fatalf("the later instruction wins: %+v", out.Rules)
	}
	if out.Rules[0].Since != "2026-12-08" || out.Rules[0].Previously != "use tables for comparisons" {
		t.Fatalf("since and previously: %+v", out.Rules[0])
	}
	if len(out.Superseded) != 1 || out.Superseded[0].Rule != "use tables for comparisons" {
		t.Fatalf("superseded: %+v", out.Superseded)
	}
}

func TestAlternatingUnclearStatementsBecomeAQuestion(t *testing.T) {
	groups := []Group{
		{Rule: "shorter in voice", Opposes: []int{1}, Question: "Is it voice versus text?", Items: []Item{
			item("2026-11-01", StyleCorrection), item("2026-11-10", StyleCorrection), item("2026-11-20", StyleCorrection)}},
		{Rule: "more detail", Opposes: []int{0}, Items: []Item{
			item("2026-11-05", StyleCorrection), item("2026-11-15", StyleCorrection)}},
	}
	out := Decide(groups, DefaultPolicy(now))
	if len(out.Rules) != 0 {
		t.Fatalf("neither is a rule while it is unclear: %+v", out.Rules)
	}
	if len(out.Conflicts) != 1 || out.Conflicts[0].Question != "Is it voice versus text?" {
		t.Fatalf("one question: %+v", out.Conflicts)
	}
}

func TestAtMostEightRules(t *testing.T) {
	var groups []Group
	for i := 0; i < 12; i++ {
		day := fmt.Sprintf("2026-12-%02d", i+1)
		groups = append(groups, Group{Rule: fmt.Sprintf("rule %d", i), Items: []Item{item(day, ExplicitStyle, longTerm)}})
	}
	out := Decide(groups, DefaultPolicy(now))
	if len(out.Rules) != 8 {
		t.Fatalf("rules = %d, want 8", len(out.Rules))
	}
	over := 0
	for _, w := range out.Watching {
		if w.Why == WhyOverLimit {
			over++
		}
	}
	if over != 4 {
		t.Fatalf("the rest wait as over the limit: %d", over)
	}
	// The newest (heaviest after decay) stay.
	if out.Rules[0].Rule != "rule 11" {
		t.Fatalf("heaviest first: %s", out.Rules[0].Rule)
	}
}

func TestQuotesComeFromDifferentDaysAndOnlyOwnWords(t *testing.T) {
	g := Group{Rule: "x", Items: []Item{
		item("2026-12-01", Inferred), item("2026-12-02", StylePraise), item("2026-12-03", StyleCorrection),
		item("2026-12-03", StyleCorrection), item("2026-12-04", ExplicitStyle, longTerm),
	}}
	s := Score(g, 0, DefaultPolicy(now))
	if len(s.Quotes) != 2 {
		t.Fatalf("two quotes: %+v", s.Quotes)
	}
	if s.Quotes[0].Date != "2026-12-04" || s.Quotes[1].Date != "2026-12-03" {
		t.Fatalf("long-term first, then the newest correction: %+v", s.Quotes)
	}
	for _, q := range s.Quotes {
		if q.Label == Inferred {
			t.Fatal("an inference is never quoted")
		}
	}
}
