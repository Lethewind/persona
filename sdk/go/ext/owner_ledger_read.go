package ext

import (
	"context"
	"errors"
)

// OwnerLedgerOptions configures ReadOwnerLedger.
type OwnerLedgerOptions struct {
	// ActiveOnly sends filter=active on every Tasks page (the bounded default
	// list). The zero value reads every phase.
	ActiveOnly bool
	// PageLimit is the Tasks page size; zero defaults to 200, the hub maximum.
	PageLimit int
	// LegacyFallback lets the read perform the strict N-1 GET /todos fallback
	// itself when the owner_rows twin is absent pre-handler, its capability
	// gate answered, or a 200 omitted the honoring marker. When false the
	// result reports Dual=false with nil Rows and the caller runs its fallback.
	LegacyFallback bool
	// LegacyClosedLimit is the closed_limit bound for that legacy /todos read
	// (1 keeps the single newest closed row; 0 requests the full ledger).
	LegacyClosedLimit int
}

// OwnerLedgerResult is the reconciled read. Dual is true for the owner_rows
// dual-domain path; otherwise Rows come from the strict legacy /todos fallback
// and Legacy carries the raw page for completeness guards.
type OwnerLedgerResult struct {
	Rows   []OwnerLedgerRow
	Dual   bool
	Legacy *TodoListResult
}

// OwnerLedgerSource is the minimal set of ledger reads a domain adapts its own
// client to. Wiring the three methods explicitly keeps the two strict domains
// visible at the call site; the shared paging, marker and fallback rules live
// in ReadOwnerLedger (#34745 W2-S4).
type OwnerLedgerSource struct {
	Tasks    func(context.Context, ListTasksOptions) (TaskListResult, error)
	Personal func(context.Context) (PersonalTodoListResult, error)
	Todos    func(context.Context, ListTodosOptions) (TodoListResult, error)
}

// ReadOwnerLedger pages Core Tasks with include=owner_rows, verifies the
// honoring marker on every page, fetches the optional personal-todos items and
// merges the two by ID. A pre-handler-absent /tasks route or a marker-less
// answer is the strict N-1 condition. With LegacyFallback set the helper reads
// /todos and converts it; otherwise it returns Dual=false for the caller to
// handle. A pre-handler-absent personal-todos route degrades to Tasks-only; any
// other error is returned.
func ReadOwnerLedger(ctx context.Context, src OwnerLedgerSource, opts OwnerLedgerOptions) (OwnerLedgerResult, error) {
	limit := opts.PageLimit
	if limit <= 0 {
		limit = 200
	}
	var filter TaskListFilter
	if opts.ActiveOnly {
		filter = TaskListFilterActive
	}
	tasks := make([]TaskSummary, 0)
	cursor := ""
	seenCursors := map[string]struct{}{}
	for {
		page, err := src.Tasks(ctx, ListTasksOptions{OwnerRows: true, Filter: filter, Limit: limit, Cursor: cursor})
		if err != nil {
			if IsPreHandlerRouteAbsent(err) {
				return legacyOwnerLedger(ctx, src, opts)
			}
			return OwnerLedgerResult{}, err
		}
		if !page.OwnerRowsIncluded {
			return legacyOwnerLedger(ctx, src, opts)
		}
		tasks = append(tasks, page.Tasks...)
		if page.NextCursor == "" {
			break
		}
		if _, dup := seenCursors[page.NextCursor]; dup {
			return OwnerLedgerResult{}, errors.New("ext: owner ledger tasks pagination cursor repeated")
		}
		seenCursors[page.NextCursor] = struct{}{}
		cursor = page.NextCursor
	}
	personal, err := src.Personal(ctx)
	if err != nil {
		if !IsPreHandlerRouteAbsent(err) {
			return OwnerLedgerResult{}, err
		}
		return OwnerLedgerResult{Rows: MergeOwnerLedger(tasks, nil), Dual: true}, nil
	}
	return OwnerLedgerResult{Rows: MergeOwnerLedger(tasks, personal.Items), Dual: true}, nil
}

// legacyOwnerLedger runs the strict /todos fallback, or reports Dual=false when
// the caller owns the fallback itself.
func legacyOwnerLedger(ctx context.Context, src OwnerLedgerSource, opts OwnerLedgerOptions) (OwnerLedgerResult, error) {
	if !opts.LegacyFallback {
		return OwnerLedgerResult{}, nil
	}
	page, err := src.Todos(ctx, ListTodosOptions{ClosedLimit: opts.LegacyClosedLimit})
	if err != nil {
		return OwnerLedgerResult{}, err
	}
	rows := make([]OwnerLedgerRow, 0, len(page.Todos))
	for _, todo := range page.Todos {
		rows = append(rows, ownerRowFromLegacyTodo(todo))
	}
	return OwnerLedgerResult{Rows: rows, Legacy: &page}, nil
}
