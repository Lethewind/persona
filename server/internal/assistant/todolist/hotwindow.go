// Hot-window selection keeps active work and recently closed history while retaining every
// ancestor or leader needed to interpret and authorize the selected rows.
package todolist

import (
	"context"
	"fmt"
	"slices"
	"time"
)

const (
	// Days is the default closed-history window requested by closed_window=30d.
	Days = 30
	// bucket bounds cache-key churn while keeping the cutoff at most one hour older than exact now.
	bucket = time.Hour
)

// Parse validates the additive closed_window query value. The empty value and all preserve
// the complete legacy response; 30d opts into the hot window.
func Parse(raw string) (bool, error) {
	switch raw {
	case "", "all":
		return false, nil
	case "30d":
		return true, nil
	default:
		return false, fmt.Errorf("closed_window must be 30d or all")
	}
}

// ParseQuery is Parse for the to-do list, where the window cannot combine with paging or closed_limit.
func ParseQuery(raw string, combined bool) (bool, error) {
	hot, err := Parse(raw)
	if err == nil && hot && combined {
		err = fmt.Errorf("closed_window cannot combine with limit, cursor or closed_limit")
	}
	return hot, err
}

// ParseContext validates closed_window and, for 30d, marks ctx with the current hourly cutoff.
// It returns the original context and clock for a complete read.
func ParseContext(ctx context.Context, now time.Time, raw string) (context.Context, time.Time, bool, error) {
	hot, err := Parse(raw)
	if err != nil || !hot {
		return ctx, now, hot, err
	}
	now = now.UTC().Round(0)
	return WithCutoff(ctx, Cutoff(now)), now, true, nil
}

// Cold reports whether created is before the hot window, so work created then may bind a record the window omits.
func Cold(created time.Time) bool { return created.Round(0).Before(Cutoff(time.Now())) }

// Cutoff returns the 30-day boundary for the current hourly bucket. Round(0) removes the
// monotonic reading before storage in a comparable query key or a time comparison.
func Cutoff(now time.Time) time.Time {
	return now.UTC().Round(0).Truncate(bucket).Add(-Days * 24 * time.Hour).Round(0)
}

// ActivityTime returns the later of creation and update, so legacy rows without an update still count their creation.
func ActivityTime(created, updated time.Time) time.Time {
	if updated.After(created) {
		return updated
	}
	return created
}

type cutoffKey struct{}

// WithCutoff marks one direction-tree build as windowed. A missing value means a full build.
func WithCutoff(ctx context.Context, cutoff time.Time) context.Context {
	return context.WithValue(ctx, cutoffKey{}, cutoff.Round(0))
}

// FromContext returns the build cutoff, or the zero time for the complete legacy tree.
func FromContext(ctx context.Context) time.Time {
	cutoff, _ := ctx.Value(cutoffKey{}).(time.Time)
	return cutoff.Round(0)
}

// Meta is the read-only topology needed to retain a row's full interpretation chain.
// Leader requirements and providers match opaque session tokens.
type Meta struct {
	id       string
	active   bool
	doneAt   *time.Time
	parents  []string
	requires []string
	provides []string
}

// NewMeta constructs one row's selection metadata.
func NewMeta(id string, active bool, doneAt *time.Time, parents []string) Meta {
	return Meta{id: id, active: active, doneAt: doneAt, parents: slices.Clone(parents)}
}

// AddParent retains id as a to-do dependency of this row.
func (m *Meta) AddParent(id string) { m.parents = append(m.parents, id) }

// RequireLeader retains every row that provides the same leader session token.
func (m *Meta) RequireLeader(session string) { m.requires = append(m.requires, session) }

// ProvideLeader marks this row as a candidate owner for the leader session token.
func (m *Meta) ProvideLeader(session string) { m.provides = append(m.provides, session) }

// Select keeps every active row, rows closed at or after cutoff, and the transitive parents and
// leader providers of every kept row. It is cycle-safe and preserves input order. boundary is the
// kept row just before the first omitted row, so a cursor after it still reaches every omitted row; it
// is the zero value when the first row is omitted, meaning continue from the start. A zero cutoff
// explicitly selects the complete input.
func Select[T any](rows []T, cutoff time.Time, describe func(T) Meta) (selected []T, boundary T, more bool) {
	if cutoff.IsZero() || len(rows) == 0 {
		return rows, boundary, false
	}
	cutoff = cutoff.Round(0)
	meta := make(map[string]Meta, len(rows))
	providers := make(map[string][]string)
	keep := make(map[string]bool, len(rows))
	queue := make([]string, 0)
	for _, row := range rows {
		m := describe(row)
		meta[m.id] = m
		for _, token := range m.provides {
			providers[token] = append(providers[token], m.id)
		}
		if m.active || m.doneAt != nil && !m.doneAt.Round(0).Before(cutoff) {
			keep[m.id] = true
			queue = append(queue, m.id)
		}
	}
	include := func(id string) {
		if _, ok := meta[id]; !ok || keep[id] {
			return
		}
		keep[id] = true
		queue = append(queue, id)
	}
	for len(queue) > 0 {
		id := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		m := meta[id]
		for _, parent := range m.parents {
			include(parent)
		}
		for _, token := range m.requires {
			for _, provider := range providers[token] {
				include(provider)
			}
		}
	}
	selected = make([]T, 0, len(keep))
	var last T
	for _, row := range rows {
		if !keep[describe(row).id] {
			if !more {
				more, boundary = true, last
			}
			continue
		}
		selected = append(selected, row)
		last = row
	}
	if !more {
		return rows, boundary, false
	}
	return selected, boundary, true
}
