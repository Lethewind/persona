package ext

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// OwnerLedgerRow is one reconciled row of the complete owner ledger after the
// two strict domains are combined (#34745, W2-S4): Core Tasks requested with
// include=owner_rows (AI execution/supervision plus standalone concerns and ask
// questions) and the personal-todos checklist items. It is the shared shape the
// cutover consumers map from; the merge itself is pure wire-contract
// reconciliation, not business logic.
type OwnerLedgerRow struct {
	ID            string
	Title         string
	Notes         string
	Project       string
	Manager       string
	Section       string
	DirectionID   string
	DirectionName string
	Priority      string

	CreatedAt   time.Time
	UpdatedAt   time.Time
	DoneAt      *time.Time
	CancelledAt *time.Time
	DueAt       *time.Time

	// AskPending reports an open owner question (ask row or ask_pending flag).
	AskPending bool
	// ScheduleOnly marks a personal-domain row whose real home is Core Task
	// scheduling. Such a row is the same logical entry as the task-side row and
	// must never appear twice.
	ScheduleOnly bool
}

// MergeOwnerLedger unions paged Core Task rows and personal-todos items by ID.
// Task rows are the first and authoritative side for lifecycle and direction
// fields; personal rows add checklist-only fields and stand alone for pure
// personal items. Overlapping IDs collapse to one row, including schedule_only
// entries the personal domain represents through a Core task. The task order is
// preserved, followed by personal-only rows in their order.
func MergeOwnerLedger(tasks []TaskSummary, personal []PersonalTodo) []OwnerLedgerRow {
	rows := make([]OwnerLedgerRow, 0, len(tasks)+len(personal))
	index := make(map[string]int, len(tasks)+len(personal))
	for _, task := range tasks {
		if strings.TrimSpace(task.ID) == "" {
			continue
		}
		row := ownerRowFromTask(task)
		if at, ok := index[task.ID]; ok {
			if !row.UpdatedAt.Before(rows[at].UpdatedAt) {
				rows[at] = row
			}
			continue
		}
		index[task.ID] = len(rows)
		rows = append(rows, row)
	}
	for _, item := range personal {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		if at, ok := index[item.ID]; ok {
			rows[at] = mergePersonalIntoOwnerRow(rows[at], item)
			continue
		}
		row := ownerRowFromPersonal(item)
		index[item.ID] = len(rows)
		rows = append(rows, row)
	}
	return rows
}

func ownerRowFromTask(task TaskSummary) OwnerLedgerRow {
	row := OwnerLedgerRow{
		ID:            task.ID,
		Title:         task.Title,
		Project:       task.Project,
		Manager:       task.Manager,
		DirectionID:   task.EffectiveDirectionID,
		DirectionName: task.EffectiveDirectionName,
		CreatedAt:     task.CreatedAt,
		UpdatedAt:     task.UpdatedAt,
		AskPending:    task.AskPending || isAskOwnerID(task.ID),
	}
	if !task.DoneAt.IsZero() {
		done := task.DoneAt
		row.DoneAt = &done
	}
	if !task.CancelledAt.IsZero() {
		cancelled := task.CancelledAt
		row.CancelledAt = &cancelled
	}
	if !task.DueAt.IsZero() {
		due := task.DueAt
		row.DueAt = &due
	}
	return row
}

// ownerRowFromLegacyTodo maps an N-1 GET /todos row onto the ledger shape. The
// legacy route is the fallback contract, so its ask object is the authority for
// AskPending in addition to the shared ID conventions.
func ownerRowFromLegacyTodo(todo Todo) OwnerLedgerRow {
	row := OwnerLedgerRow{
		ID:            todo.ID,
		Title:         todo.Title,
		Notes:         todo.Notes,
		Project:       todo.Project,
		DirectionID:   todo.EffectiveDirectionID,
		DirectionName: todo.EffectiveDirectionName,
		CreatedAt:     todo.CreatedAt,
		UpdatedAt:     todo.UpdatedAt,
		DoneAt:        todo.DoneAt,
		CancelledAt:   todo.CancelledAt,
		DueAt:         todo.DueAt,
		AskPending:    isAskOwnerID(todo.ID) || askObjectPresent(todo.Ask),
	}
	return row
}

// askObjectPresent reports whether a raw ask field carries a non-null object.
func askObjectPresent(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && string(trimmed) != "null"
}

func ownerRowFromPersonal(item PersonalTodo) OwnerLedgerRow {
	return OwnerLedgerRow{
		ID:           item.ID,
		Title:        item.Title,
		Notes:        item.Notes,
		Section:      item.Section,
		Priority:     item.Priority,
		CreatedAt:    item.CreatedAt,
		UpdatedAt:    item.UpdatedAt,
		DoneAt:       item.DoneAt,
		CancelledAt:  nil,
		DueAt:        item.DueAt,
		AskPending:   isAskOwnerID(item.ID),
		ScheduleOnly: item.ScheduleOnly,
	}
}

// mergePersonalIntoOwnerRow fills checklist-only fields the task projection does
// not carry without replacing lifecycle values the Core side owns.
func mergePersonalIntoOwnerRow(row OwnerLedgerRow, item PersonalTodo) OwnerLedgerRow {
	row.ScheduleOnly = row.ScheduleOnly || item.ScheduleOnly
	if row.Notes == "" {
		row.Notes = item.Notes
	}
	if row.Section == "" {
		row.Section = item.Section
	}
	if row.Priority == "" {
		row.Priority = item.Priority
	}
	if row.DoneAt == nil {
		row.DoneAt = item.DoneAt
	}
	if row.DueAt == nil {
		row.DueAt = item.DueAt
	}
	if row.CreatedAt.IsZero() {
		row.CreatedAt = item.CreatedAt
	}
	if row.UpdatedAt.IsZero() {
		row.UpdatedAt = item.UpdatedAt
	}
	if row.Title == "" {
		row.Title = item.Title
	}
	return row
}

// isAskOwnerID recognizes the two ask-row ID conventions the ledger uses:
// askround.Prefix ("todo_ask_") and the "ask:" standalone prefix.
func isAskOwnerID(id string) bool {
	return strings.HasPrefix(id, "todo_ask_") || strings.HasPrefix(id, "ask:")
}

// OwnerOpenTodo is the narrow open-to-do projection a model-facing consumer
// needs: identity, title, lifecycle times and the waiting-ask marker. It is the
// shared shape behind the legacy GET /todos row the voice prompt already used.
type OwnerOpenTodo struct {
	ID     string     `json:"id"`
	Title  string     `json:"title"`
	DoneAt *time.Time `json:"done_at"`
	DueAt  *time.Time `json:"due_at"`
	Ask    *struct{}  `json:"ask"` // present while the row waits on the owner's decision
}

// OpenOwnerTodos projects merged ledger rows to open, titled to-dos, marking
// ask rows with the same non-nil Ask shape the legacy /todos decoder produced.
func OpenOwnerTodos(rows []OwnerLedgerRow) []OwnerOpenTodo {
	out := make([]OwnerOpenTodo, 0, len(rows))
	for _, row := range rows {
		if row.DoneAt != nil || row.CancelledAt != nil || strings.TrimSpace(row.Title) == "" {
			continue
		}
		item := OwnerOpenTodo{ID: row.ID, Title: row.Title, DoneAt: row.DoneAt, DueAt: row.DueAt}
		if row.AskPending {
			item.Ask = &struct{}{}
		}
		out = append(out, item)
	}
	return out
}
