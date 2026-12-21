// Package northstarweekly computes the weekly rows of the North Star command. The assistant root keeps settings,
// feature flags and persistence reads; this package owns calendar windows and aggregation.
//
//persona:layer application
package northstarweekly

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/feedwindow"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistant/rulebooks"
	"github.com/nwverse/persona/server/internal/db"
)

const (
	sourceReview        = "review"
	autoSkipped         = "skipped"
	todoReopenedEvent   = "todo_reopened"
	reopenWithin        = 24 * time.Hour
	dispatchKeep        = 7 * 24 * time.Hour
	dispatchKeepMost    = 200
	recordingHistory    = 30 * 24 * time.Hour
	conversationMissing = "conversation_not_found"
)

// Week is one report week. Start and End return calendar dates; since and until are the query boundaries in the
// report location, with until exclusive.
type Week struct {
	start    string
	end      string
	since    time.Time
	until    time.Time
	location *time.Location
}

// Start returns the week's first calendar date.
func (w Week) Start() string { return w.start }

// End returns the week's last calendar date.
func (w Week) End() string { return w.end }

// Since returns the inclusive query start.
func (w Week) Since() time.Time { return w.since }

// Until returns the exclusive query end.
func (w Week) Until() time.Time { return w.until }

func (w Week) dayStart(offset int) time.Time {
	day, _ := time.Parse(time.DateOnly, w.start)
	day = day.AddDate(0, 0, offset)
	y, m, d := day.Date()
	return feedwindow.DayStart(time.Date(y, m, d, 12, 0, 0, 0, w.location))
}

// Row is one named report row.
type Row struct {
	id       string
	cells    []any
	snapshot any
}

// ID returns the stable row identifier.
func (r Row) ID() string { return r.id }

// Cells returns the four weekly cells, or nil for a snapshot row.
func (r Row) Cells() []any { return r.cells }

// Snapshot returns the reading-time snapshot, when the row has one.
func (r Row) Snapshot() any { return r.snapshot }

// Report contains the calendar and the standard weekly aggregations and any sampled rule audits.
type Report struct {
	readingDay string
	timeZone   string
	weeks      []Week
	rows       []Row
}

// ReadingDay returns the requested or current reading date.
func (r Report) ReadingDay() string { return r.readingDay }

// TimeZone returns the location used for calendar arithmetic.
func (r Report) TimeZone() string { return r.timeZone }

// Weeks returns the four report weeks.
func (r Report) Weeks() []Week { return r.weeks }

// Rows returns the aggregation rows.
func (r Report) Rows() []Row { return r.rows }

// Input carries the root's already-read settings and persisted records. Construct it with NewInput and add each read.
type Input struct {
	location           *time.Location
	date               string
	now                time.Time
	readingDay         string
	timeZone           string
	weeks              []Week
	finished           [][]string
	finishedReady      bool
	plans              []PlanTask
	plansReady         bool
	reviews            []json.RawMessage
	reviewsReady       bool
	agents             []db.TodoAgentRow
	agentsReady        bool
	dispatched         []time.Time
	dispatchOn         bool
	continuations      []time.Time
	continuationsReady bool
	archives           map[string]time.Time
	reviewOn           bool
	configKnown        bool
}

// NewInput starts a report for date (empty means today) at now in loc.
func NewInput(loc *time.Location, date string, now time.Time) Input {
	return Input{location: loc, date: date, now: now, configKnown: true}
}

// Weeks returns the calendar windows after Calendar.
func (in Input) Weeks() []Week { return in.weeks }

// Calendar resolves the reading day and four weekly windows without doing any IO.
func (in Input) Calendar() (Input, error) {
	loc := in.location
	y, m, d := in.now.In(loc).Date()
	today := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	reading := today
	if in.date != "" {
		parsed, err := time.Parse(time.DateOnly, in.date)
		if err != nil {
			return Input{}, err
		}
		reading = parsed
	}
	if reading.After(today) {
		return Input{}, errors.New("date in the future")
	}
	in.readingDay = reading.Format(time.DateOnly)
	in.timeZone = loc.String()
	in.weeks = make([]Week, 4)
	first := reading.AddDate(0, 0, -28)
	localStart := func(day time.Time) time.Time {
		y, m, d := day.Date()
		return feedwindow.DayStart(time.Date(y, m, d, 12, 0, 0, 0, loc))
	}
	for i := range in.weeks {
		since := first.AddDate(0, 0, i*7)
		until := since.AddDate(0, 0, 7)
		in.weeks[i] = Week{
			start:    since.Format(time.DateOnly),
			end:      until.AddDate(0, 0, -1).Format(time.DateOnly),
			since:    localStart(since),
			until:    localStart(until),
			location: loc,
		}
	}
	return in, nil
}

// Finished adds the closed-todo ids and whether their query covered the schema.
func (in Input) Finished(ids [][]string, ready bool) Input {
	in.finished, in.finishedReady = ids, ready
	return in
}

// Plans adds the persisted plan rows and their coverage flag.
func (in Input) Plans(rows []PlanTask, ready bool) Input {
	in.plans, in.plansReady = rows, ready
	return in
}

// Reviews adds raw review ledger rows and their coverage flag.
func (in Input) Reviews(rows []json.RawMessage, ready bool) Input {
	in.reviews, in.reviewsReady = rows, ready
	return in
}

// Agents adds todo-agent links and their coverage flag.
func (in Input) Agents(rows []db.TodoAgentRow, ready bool) Input {
	in.agents, in.agentsReady = rows, ready
	return in
}

// Dispatched adds dispatch times and the two feature flags.
func (in Input) Dispatched(at []time.Time, enabled bool) Input {
	in.dispatched, in.dispatchOn = at, enabled
	return in
}

// Continuations adds explicit continuation times and their coverage flag.
func (in Input) Continuations(at []time.Time, ready bool) Input {
	in.continuations, in.continuationsReady = at, ready
	return in
}

// Archives adds update times of archived sessions.
func (in Input) Archives(updatedAt map[string]time.Time) Input {
	in.archives = updatedAt
	return in
}

// Features records whether the root configuration read succeeded and whether independent review is enabled.
func (in Input) Features(reviewOn, known bool) Input {
	in.reviewOn, in.configKnown = reviewOn, known
	return in
}

// DailyReadouts reads the 28 daily windows in report order. The root performs this before the remaining weekly
// persistence reads, preserving the command's established failure order.
func DailyReadouts(ctx context.Context, manager, hub *db.DB, in Input) ([][]northstar.Readout, error) {
	if len(in.weeks) != 4 {
		return nil, errors.New("northstarweekly: Calendar must precede DailyReadouts")
	}
	days := make([][]northstar.Readout, len(in.weeks))
	for i, week := range in.weeks {
		days[i] = make([]northstar.Readout, 7)
		for day := range days[i] {
			start := week.dayStart(day)
			end := week.dayStart(day + 1).Add(-time.Nanosecond)
			readout, err := northstar.CommandWindow(ctx, manager, hub, start, end, time.Time{}, week.location, time.Time{})
			if err != nil {
				return nil, err
			}
			days[i][day] = readout
		}
	}
	return days, nil
}

type weeklyStore interface {
	Setting(context.Context, string, any) (bool, error)
	WorkEventsBetween(context.Context, time.Time, time.Time, []string) ([]db.WorkEvent, error)
}

// Build computes the report from the daily windows and the root's already-read records.
func Build(ctx context.Context, manager weeklyStore, in Input, days [][]northstar.Readout) (Report, error) {
	out := Report{
		readingDay: in.readingDay,
		timeZone:   in.timeZone,
		weeks:      in.weeks,
		rows:       make([]Row, 0, 8),
	}
	out.rows = []Row{
		interruptions(ctx, manager, out.weeks, days, in.finished, in.finishedReady, in.now),
		workspaces(in.finished, in.plans, in.finishedReady && in.plansReady),
		independentReview(out.weeks, in.reviews, in.agents, in.configKnown && in.reviewsReady && in.agentsReady, in.reviewOn, !in.configKnown),
		dispatched(out.weeks, in.dispatched, in.dispatchOn, !in.configKnown),
		conversationNotFound(days, in.now),
		continuations(out.weeks, in.continuations, in.continuationsReady),
		sessionsThatMayBeGone(in.agents, in.archives, in.agentsReady, in.now),
		workersAgentDifference(out.weeks, in.agents, in.agentsReady),
	}
	if manager != nil {
		// An unavailable optional ledger must not hide the standard weekly rows.
		if history, err := rulebooks.ReadAudits(ctx, manager, in.now); err == nil {
			out.addRuleAudits(history)
		}
	}
	return out, nil
}

// Leave the standard rows unchanged for installations without samples. A nil
// cell means no evidence, distinct from a week of compliant replies.
func (r *Report) addRuleAudits(history rulebooks.AuditHistory) {
	row := rowCells("rule_violations", len(r.weeks))
	anySamples := false
	for i, w := range r.weeks {
		if summary := history.Summary(w.since, w.until); summary != nil {
			row.cells[i] = summary
			anySamples = true
		}
	}
	if anySamples {
		r.rows = append(r.rows, row)
	}
}

func contains(week Week, at time.Time) bool {
	return !at.Before(week.since) && at.Before(week.until)
}

func unknownCells(n int) []any {
	cells := make([]any, n)
	for i := range cells {
		cells[i] = "unknown"
	}
	return cells
}

func rowCells(id string, weeks int) Row {
	return Row{id: id, cells: make([]any, weeks)}
}

// PlanTask is the workspace fact the root extracts from its canonical plan decoding.
type PlanTask struct {
	todoID         string
	reuseTodo      string
	reservedTodoID string
	mode           string
	resolved       string
}

// NewPlanTask names a task's bindings and resolved workspace kind. mode and resolved are empty when absent.
func NewPlanTask(todoID, reuseTodo, reservedTodoID, mode, resolved string) PlanTask {
	return PlanTask{todoID: todoID, reuseTodo: reuseTodo, reservedTodoID: reservedTodoID, mode: mode, resolved: resolved}
}

type autoReview struct {
	ID        string     `json:"id"`
	State     string     `json:"state"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
}
