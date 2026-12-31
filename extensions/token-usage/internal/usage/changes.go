package usage

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

const (
	DefaultChangeDays  = 7
	MaxChangeDays      = 90
	DefaultChangeLimit = 5
	MaxChangeLimit     = 20
	maxChangeGroups    = 4096
	maxChangeNameBytes = 512
)

// ChangeQuery compares complete reporting dates.
type ChangeQuery struct {
	Days    int       `json:"days"`
	Dim     string    `json:"dim"`
	Metric  string    `json:"metric"`
	N       int       `json:"n"`
	Through time.Time `json:"-"` // Inclusive reporting date. Zero ends the comparison yesterday.
	ExactFilter
}

// ExactFilter matches stored names. Nil means all names, while an explicit
// empty launcher selects only sessions started in the terminal.
type ExactFilter struct {
	Model    *string `json:"model,omitempty"`
	Machine  *string `json:"machine,omitempty"`
	Launcher *string `json:"launcher,omitempty"`
}

func ChangeDimensions() []string { return []string{"model", "machine", "launcher"} }
func ChangeMetrics() []string {
	return []string{"tokens", "in", "out", "cache_write", "cache_read", "req"}
}

func (q ChangeQuery) Validate() error {
	if !slices.Contains(ChangeDimensions(), q.Dim) {
		return errors.New("dim must be model, machine or launcher")
	}
	if !slices.Contains(ChangeMetrics(), q.Metric) {
		return errors.New("unknown usage change metric")
	}
	if q.Days < 1 || q.Days > MaxChangeDays {
		return errors.New("days must be between 1 and 90")
	}
	if q.N < 1 || q.N > MaxChangeLimit {
		return errors.New("n must be between 1 and 20")
	}
	return q.ExactFilter.Validate()
}

// ValidateEnd checks the local date, even if today's records are still empty.
func (q ChangeQuery) ValidateEnd(now time.Time, loc *time.Location) error {
	if !q.Through.IsZero() && !dateOf(q.Through, loc).Before(dateOf(now, loc)) {
		return errors.New("end_date must be before today in the reporting time zone")
	}
	return nil
}

func (q ExactFilter) Validate() error {
	for _, field := range []struct {
		value      *string
		allowEmpty bool
	}{
		{q.Machine, false}, {q.Model, false}, {q.Launcher, true},
	} {
		v := field.value
		if v == nil || (field.allowEmpty && *v == "") {
			continue
		}
		if len(*v) > maxChangeNameBytes || strings.TrimSpace(*v) == "" || strings.IndexFunc(*v, unicode.IsControl) >= 0 {
			return errors.New("use an exact name up to 512 bytes or an empty launcher for terminal sessions")
		}
	}
	return nil
}

func (q ExactFilter) keeps(machine string, b store.Bucket) bool {
	return (q.Machine == nil || *q.Machine == machine) &&
		(q.Model == nil || *q.Model == b.Model) &&
		(q.Launcher == nil || *q.Launcher == b.Launcher)
}

func (q ChangeQuery) group(machine string, b store.Bucket) string {
	switch q.Dim {
	case "machine":
		return machine
	case "launcher":
		return b.Launcher
	default:
		return b.Model
	}
}

// Counts carries the exact total alongside the familiar component fields.
// Signed changes use the same units as the two observations.
type Counts struct {
	Tokens
	TokenCount int64 `json:"token_count"`
}

func counts(t Tokens) Counts { return Counts{Tokens: t, TokenCount: t.Total()} }

func (c Counts) metric(name string) int64 {
	switch name {
	case "in":
		return c.Input
	case "out":
		return c.Output
	case "cache_write":
		return c.CacheWrite
	case "cache_read":
		return c.CacheRead
	case "req":
		return int64(c.Requests)
	default:
		return c.TokenCount
	}
}

func difference(a, b Counts) Counts {
	return counts(Tokens{
		Input: a.Input - b.Input, CacheWrite: a.CacheWrite - b.CacheWrite,
		CacheRead: a.CacheRead - b.CacheRead, Output: a.Output - b.Output, Requests: a.Requests - b.Requests,
	})
}

// Each group is a subset of the period. Checking the period first bounds
// every component, the sum, and all subsequent differences of disjoint subsets.
func (c *Counts) accept(b store.Bucket) error {
	left := int64(math.MaxInt64) - c.TokenCount
	for _, v := range [...]int64{b.Input, b.Output, b.CacheRead, b.CacheWrite} {
		if v < 0 || v > left {
			return errors.New("recorded token counts are negative or too large to compare")
		}
		left -= v
	}
	if b.Requests < 0 || b.Requests > math.MaxInt-c.Requests {
		return errors.New("recorded request counts are negative or too large to compare")
	}
	c.Tokens.add(b)
	c.TokenCount = c.Total()
	return nil
}

type ChangePeriod struct {
	StartDate    string `json:"start_date"`
	EndDate      string `json:"end_date"`
	RecordedDays int    `json:"recorded_days"`
	HourlyDays   int    `json:"hourly_days"`
	Total        Counts `json:"total"`
}

type Contributor struct {
	Name        string `json:"name"`
	Seen        string `json:"seen"`
	Previous    Counts `json:"previous"`
	Recent      Counts `json:"recent"`
	Delta       Counts `json:"delta"`
	MetricDelta int64  `json:"metric_delta"`
}

type ChangeSum struct {
	Groups int    `json:"groups"`
	Delta  Counts `json:"delta"`
}

func (s *ChangeSum) include(d Counts) {
	s.Groups++
	s.Delta = counts(Tokens{
		Input: s.Delta.Input + d.Input, Output: s.Delta.Output + d.Output,
		CacheRead: s.Delta.CacheRead + d.CacheRead, CacheWrite: s.Delta.CacheWrite + d.CacheWrite,
		Requests: s.Delta.Requests + d.Requests,
	})
}

type Direction struct {
	ChangeSum
	Top         []Contributor `json:"top"`
	OmittedTies int           `json:"omitted_ties,omitempty"`
	OtherGroups int           `json:"other_groups"`
	OtherDelta  Counts        `json:"other_delta"`
}

// Keep at most n names on each side, even when many changes cancel out.
// The net change can be zero, so a share of that net would be misleading.
func (d *Direction) include(row Contributor, n int) {
	d.ChangeSum.include(row.Delta)
	index, _ := slices.BinarySearchFunc(d.Top, row, func(a, b Contributor) int {
		if b.MetricDelta < 0 {
			return cmp.Or(cmp.Compare(a.MetricDelta, b.MetricDelta), cmp.Compare(a.Name, b.Name))
		}
		return cmp.Or(cmp.Compare(b.MetricDelta, a.MetricDelta), cmp.Compare(a.Name, b.Name))
	})
	if len(d.Top) < n {
		d.Top = slices.Insert(d.Top, index, row)
		return
	}
	cutoff := d.Top[n-1].MetricDelta
	if index == n {
		if row.MetricDelta == cutoff {
			d.OmittedTies++
		}
		return
	}
	// The old last row drops out. It joins the hidden ties if the cutoff
	// holds. A stronger cutoff leaves every previously hidden row behind.
	d.Top = slices.Insert(d.Top[:n-1], index, row)
	if d.Top[n-1].MetricDelta == cutoff {
		d.OmittedTies++
	} else {
		d.OmittedTies = 0
	}
}

func (d *Direction) finish() {
	d.OtherGroups = d.Groups - len(d.Top)
	d.OtherDelta = d.Delta
	for _, row := range d.Top {
		d.OtherDelta = difference(d.OtherDelta, row.Delta)
	}
}

type ChangeReport struct {
	ChangeQuery
	TimeZone    string       `json:"time_zone"`
	Previous    ChangePeriod `json:"previous"`
	Recent      ChangePeriod `json:"recent"`
	Delta       Counts       `json:"delta"`
	TotalGroups int          `json:"total_groups"`
	Increases   Direction    `json:"increases"`
	Decreases   Direction    `json:"decreases"`
	Unchanged   ChangeSum    `json:"unchanged"`
}

// An observation belongs to a stored calendar date, even for historical
// hourly rollups. Several computers can contribute to the same date.
type observationDate struct {
	period           *ChangePeriod
	recorded, hourly bool
}

func (d *observationDate) observe(hourly bool) {
	if !d.recorded {
		d.period.RecordedDays++
		d.recorded = true
	}
	if hourly && !d.hourly {
		d.period.HourlyDays++
		d.hourly = true
	}
}

func changeDates(r *ChangeReport, endExclusive time.Time) map[string]*observationDate {
	dates := make(map[string]*observationDate, 2*r.Days)
	for i, period := range []*ChangePeriod{&r.Previous, &r.Recent} {
		start := endExclusive.AddDate(0, 0, (i-2)*r.Days)
		period.StartDate = start.Format(time.DateOnly)
		period.EndDate = start.AddDate(0, 0, r.Days-1).Format(time.DateOnly)
		for j := 0; j < r.Days; j++ {
			dates[start.AddDate(0, 0, j).Format(time.DateOnly)] = &observationDate{period: period}
		}
	}
	return dates
}

type pair struct {
	previous, recent       Tokens
	hadPrevious, hadRecent bool
}

func (p *pair) record(b store.Bucket, recent bool) {
	if recent {
		p.hadRecent = true
		p.recent.add(b)
	} else {
		p.hadPrevious = true
		p.previous.add(b)
	}
}

func (p *pair) contributor(name, metric string) Contributor {
	row := Contributor{Name: name, Seen: "both", Previous: counts(p.previous), Recent: counts(p.recent)}
	if !p.hadPrevious {
		row.Seen = "recent_only"
	}
	if !p.hadRecent {
		row.Seen = "previous_only"
	}
	row.Delta = difference(row.Recent, row.Previous)
	row.MetricDelta = row.Delta.metric(metric)
	return row
}

// Compare reads one snapshot once. A day with no matching buckets contributes
// no observations and makes no assertion about whether synchronization ran.
func Compare(st *store.State, now time.Time, loc *time.Location, q ChangeQuery) (ChangeReport, error) {
	if err := q.Validate(); err != nil {
		return ChangeReport{}, err
	}
	if err := q.ValidateEnd(now, loc); err != nil {
		return ChangeReport{}, err
	}
	r := ChangeReport{ChangeQuery: q, TimeZone: loc.String()}
	endExclusive := dateOf(now, loc)
	if !q.Through.IsZero() {
		// Advance the calendar label, not the local instant, even across a skipped date.
		endExclusive = dateOf(q.Through, loc).AddDate(0, 0, 1)
	}
	dates := changeDates(&r, endExclusive)
	groups := make(map[string]*pair)
	for _, day := range st.Days {
		date := dates[day.Date]
		if date == nil {
			continue
		}
		for _, bucket := range day.Buckets {
			if !q.keeps(day.Machine, bucket) {
				continue
			}
			name := q.group(day.Machine, bucket)
			if len(name) > maxChangeNameBytes {
				return ChangeReport{}, errors.New("a group name exceeds the comparison limit")
			}
			group := groups[name]
			if group == nil {
				if len(groups) >= maxChangeGroups {
					return ChangeReport{}, errors.New("too many usage groups to compare, narrow the filters or period")
				}
				group = &pair{}
				groups[name] = group
			}
			if err := date.period.Total.accept(bucket); err != nil {
				return ChangeReport{}, err
			}
			date.observe(day.Hourly)
			group.record(bucket, date.period == &r.Recent)
		}
	}
	r.Delta = difference(r.Recent.Total, r.Previous.Total)
	r.TotalGroups = len(groups)
	r.Increases.Top = make([]Contributor, 0, min(q.N, len(groups)))
	r.Decreases.Top = make([]Contributor, 0, min(q.N, len(groups)))
	for name, group := range groups {
		row := group.contributor(name, q.Metric)
		switch {
		case row.MetricDelta > 0:
			r.Increases.include(row, q.N)
		case row.MetricDelta < 0:
			r.Decreases.include(row, q.N)
		default:
			r.Unchanged.include(row.Delta)
		}
	}
	r.Increases.finish()
	r.Decreases.finish()
	return r, nil
}
