// Package weigh decides which grouped statements become a card's rules, which stay on the watching list and which
// become questions for the owner. A model groups what the owner said into candidate rules; the counting is done
// here, the same way every time:
//
//   - by day, not by message: saying "too long" ten times in one day is one day;
//   - an explicit long-term instruction ("from now on", "always", "remember", "never again") weighs 3, a correction 2,
//     praise 1, an inference 0.5, each day decaying with a 90-day half-life;
//   - a group is adopted when it has a long-term instruction, corrections on two different days, or enough weight;
//   - a one-day emotional outburst without a long-term word goes to the watching list, as do inferences;
//   - a later explicit instruction overrides an earlier opposite one; opposite groups that neither settles become a
//     question;
//   - at most MaxRules rules, by weight; the rest wait on the watching list.
package weigh

import (
	"math"
	"slices"
	"sort"
	"time"
)

// Label is what a statement says about style.
type Label string

// The labels a statement can have.
const (
	ExplicitStyle    Label = "explicit_style"
	StyleCorrection  Label = "style_correction"
	StylePraise      Label = "style_praise"
	ContentComplaint Label = "content_complaint"
	None             Label = "none"
	// Inferred is evidence that is not the owner's own words (an earlier memory note, a statistic).
	Inferred Label = "inferred"
)

// Weights of one day's strongest statement.
const (
	WeightLongTerm   = 3.0
	WeightCorrection = 2.0
	WeightPraise     = 1.0
	WeightInferred   = 0.5
)

// Item is one statement with what the classifier said about it. Date is YYYY-MM-DD in the owner's time zone.
type Item struct {
	ID          string `json:"id"`
	Date        string `json:"date"`
	Label       Label  `json:"label"`
	Generalizer bool   `json:"generalizer,omitempty"`
	Emotional   bool   `json:"emotional,omitempty"`
	Text        string `json:"text"`
	Source      string `json:"source"`
	Surface     string `json:"surface,omitempty"`
	Language    string `json:"language,omitempty"`
	Dimension   string `json:"dimension,omitempty"`
	// New marks an item read since the last scan (weekly proposals need new evidence).
	New bool `json:"new,omitempty"`
}

// Weight is the item's weight before decay.
func (it Item) Weight() float64 {
	switch it.Label {
	case ExplicitStyle:
		if it.Generalizer {
			return WeightLongTerm
		}
		return WeightCorrection
	case StyleCorrection:
		if it.Generalizer {
			return WeightLongTerm
		}
		return WeightCorrection
	case StylePraise:
		return WeightPraise
	case Inferred:
		return WeightInferred
	}
	return 0
}

// LongTerm says whether the item is an explicit long-term instruction.
func (it Item) LongTerm() bool {
	return it.Generalizer && (it.Label == ExplicitStyle || it.Label == StyleCorrection)
}

// Quotable says whether the item is the owner's own words about style (memory notes and statistics are not).
func (it Item) Quotable() bool {
	return it.Label == ExplicitStyle || it.Label == StyleCorrection || it.Label == StylePraise
}

// Group is a candidate rule and the statements behind it, as the model grouped them.
type Group struct {
	Rule      string
	Dimension string
	Surface   string
	Language  string
	Items     []Item
	// Opposes are the indexes of groups that say the opposite.
	Opposes []int
	// Question is the model's question for the owner when this group and one it opposes cannot both hold.
	Question string
	// Existing is the index of an existing rule this group restates (weekly proposals), -1 for none.
	Existing int
	// Against is the index of an existing rule this group contradicts, -1 for none.
	Against int
}

// Why a group is not a rule.
const (
	WhyOneDayEmotional = "one_day_emotional"
	WhyInferred        = "inferred"
	WhyNotEnough       = "not_enough"
	WhyOverLimit       = "over_limit"
	WhyNoQuote         = "no_quote"
)

// Scored is a group with its count.
type Scored struct {
	Group
	Index     int
	Days      int
	Score     float64
	Strength  string // explicit, repeated or inferred
	FirstSeen string
	LastSeen  string
	// Since is the date of the instruction that overrode an earlier opposite rule; Previously is that rule.
	Since      string
	Previously string
	// Why says why a watching group is not a rule.
	Why string
	// Quotes are up to two items quoted on the card: the owner's own words, from different days, newest first.
	Quotes []Item
}

// Conflict is two opposite groups neither of which settles the other: a question for the owner.
type Conflict struct {
	A, B     Scored
	Question string
}

// Policy is how statements are counted.
type Policy struct {
	Now          time.Time
	HalfLifeDays float64
	Threshold    float64
	MaxRules     int
}

// DefaultPolicy is the design's counting: a 90-day half-life, adoption at 4 points, at most 8 rules.
func DefaultPolicy(now time.Time) Policy {
	return Policy{Now: now, HalfLifeDays: 90, Threshold: 4, MaxRules: 8}
}

// Outcome is where every group went.
type Outcome struct {
	Rules      []Scored
	Watching   []Scored
	Superseded []Scored
	Conflicts  []Conflict
}

// Score counts one group: its distinct days, its decayed weight (each day's strongest statement once), its strength.
func Score(g Group, index int, p Policy) Scored {
	s := Scored{Group: g, Index: index}
	byDay := map[string]float64{}
	longTerm, corrections, quotable := false, map[string]bool{}, false
	for _, it := range g.Items {
		w := it.Weight()
		if w > byDay[it.Date] {
			byDay[it.Date] = w
		}
		if it.LongTerm() {
			longTerm = true
		}
		if it.Label == StyleCorrection || it.Label == ExplicitStyle {
			corrections[it.Date] = true
		}
		if it.Quotable() {
			quotable = true
		}
	}
	days := make([]string, 0, len(byDay))
	for d, w := range byDay {
		if w > 0 {
			days = append(days, d)
		}
	}
	sort.Strings(days)
	s.Days = len(days)
	if len(days) > 0 {
		s.FirstSeen, s.LastSeen = days[0], days[len(days)-1]
	}
	for _, d := range days {
		s.Score += byDay[d] * decay(d, p)
	}
	s.Score = math.Round(s.Score*100) / 100
	switch {
	case longTerm:
		s.Strength = "explicit"
	case len(corrections) >= 2 || s.Days >= 2 && quotable:
		s.Strength = "repeated"
	default:
		s.Strength = "inferred"
	}
	s.Quotes = quotes(g.Items)
	return s
}

func decay(day string, p Policy) float64 {
	t, err := time.Parse(time.DateOnly, day)
	if err != nil || p.HalfLifeDays <= 0 {
		return 1
	}
	age := p.Now.Sub(t).Hours() / 24
	if age < 0 {
		age = 0
	}
	return math.Pow(0.5, age/p.HalfLifeDays)
}

// quotes are up to two of the owner's own statements from different days: long-term instructions and corrections
// first, then the newest.
func quotes(items []Item) []Item {
	var cands []Item
	for _, it := range items {
		if it.Quotable() && it.Text != "" {
			cands = append(cands, it)
		}
	}
	rank := func(it Item) int {
		switch {
		case it.LongTerm():
			return 0
		case it.Label == StyleCorrection || it.Label == ExplicitStyle:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(cands, func(a, b Item) int {
		if ra, rb := rank(a), rank(b); ra != rb {
			return ra - rb
		}
		if a.Date != b.Date {
			if a.Date > b.Date {
				return -1
			}
			return 1
		}
		return len([]rune(a.Text)) - len([]rune(b.Text))
	})
	var out []Item
	days := map[string]bool{}
	for _, it := range cands {
		if days[it.Date] {
			continue
		}
		days[it.Date] = true
		out = append(out, it)
		if len(out) == 2 {
			break
		}
	}
	return out
}

// adopted says whether a scored group is a rule on its own, or why not.
func adopted(s Scored, p Policy) (bool, string) {
	longTerm, emotional := false, false
	corrections := map[string]bool{}
	allInferred := true
	for _, it := range s.Items {
		if it.LongTerm() {
			longTerm = true
		}
		if it.Emotional {
			emotional = true
		}
		if it.Label == StyleCorrection || it.Label == ExplicitStyle {
			corrections[it.Date] = true
		}
		if it.Label != Inferred {
			allInferred = false
		}
	}
	switch {
	case len(s.Quotes) == 0 && allInferred:
		return false, WhyInferred
	case len(s.Quotes) == 0:
		return false, WhyNoQuote
	case s.Days <= 1 && emotional && !longTerm:
		return false, WhyOneDayEmotional
	case longTerm, len(corrections) >= 2, s.Score >= p.Threshold:
		return true, ""
	}
	return false, WhyNotEnough
}

// lastLongTerm is the date of the group's newest long-term instruction, "" without one.
func lastLongTerm(g Group) string {
	last := ""
	for _, it := range g.Items {
		if it.LongTerm() && it.Date > last {
			last = it.Date
		}
	}
	return last
}

// lastDate is the group's newest statement's date.
func lastDate(g Group) string {
	last := ""
	for _, it := range g.Items {
		if it.Date > last {
			last = it.Date
		}
	}
	return last
}

// Decide places every group: rules, watching, superseded by a later instruction, or a conflict to ask about.
func Decide(groups []Group, p Policy) Outcome {
	if p.MaxRules <= 0 {
		p.MaxRules = 8
	}
	scored := make([]Scored, len(groups))
	ok := make([]bool, len(groups))
	why := make([]string, len(groups))
	for i, g := range groups {
		scored[i] = Score(g, i, p)
		ok[i], why[i] = adopted(scored[i], p)
	}
	out := Outcome{}
	gone := make([]bool, len(groups))
	seen := map[[2]int]bool{}
	for i, g := range groups {
		for _, j := range g.Opposes {
			if j < 0 || j >= len(groups) || j == i {
				continue
			}
			key := [2]int{min(i, j), max(i, j)}
			if seen[key] {
				continue
			}
			seen[key] = true
			if gone[i] || gone[j] {
				continue
			}
			a, b := i, j
			la, lb := lastLongTerm(groups[a]), lastLongTerm(groups[b])
			switch {
			case la != "" && la > lastDate(groups[b]):
				// a's explicit instruction came after everything b said: a wins.
				supersede(&out, scored, ok, gone, a, b, la)
			case lb != "" && lb > lastDate(groups[a]):
				supersede(&out, scored, ok, gone, b, a, lb)
			case ok[a] && ok[b]:
				q := groups[a].Question
				if q == "" {
					q = groups[b].Question
				}
				out.Conflicts = append(out.Conflicts, Conflict{A: scored[a], B: scored[b], Question: q})
				gone[a], gone[b] = true, true
			case ok[a]:
				scored[b].Why = WhyNotEnough
			case ok[b]:
				scored[a].Why = WhyNotEnough
			}
		}
	}
	var rules []Scored
	for i := range scored {
		if gone[i] {
			continue
		}
		if ok[i] {
			rules = append(rules, scored[i])
			continue
		}
		if scored[i].Why == "" {
			scored[i].Why = why[i]
		}
		out.Watching = append(out.Watching, scored[i])
	}
	slices.SortStableFunc(rules, func(a, b Scored) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		if a.LastSeen > b.LastSeen {
			return -1
		}
		if a.LastSeen < b.LastSeen {
			return 1
		}
		return 0
	})
	if len(rules) > p.MaxRules {
		for _, r := range rules[p.MaxRules:] {
			r.Why = WhyOverLimit
			out.Watching = append(out.Watching, r)
		}
		rules = rules[:p.MaxRules]
	}
	out.Rules = rules
	slices.SortStableFunc(out.Watching, func(a, b Scored) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		return 0
	})
	return out
}

// supersede makes winner a rule that replaced loser since the date of winner's instruction.
func supersede(out *Outcome, scored []Scored, ok, gone []bool, winner, loser int, since string) {
	scored[winner].Since = since
	scored[winner].Previously = scored[loser].Rule
	ok[winner] = len(scored[winner].Quotes) > 0
	gone[loser] = true
	out.Superseded = append(out.Superseded, scored[loser])
}
