package db

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

var (
	ErrDecisionRecorded = errors.New("the decision round already has an answer")
	ErrDecisionNotFound = errors.New("decision not found")
	// ErrDecisionSupersede: the decision named as superseded is not an earlier one of the same todo.
	ErrDecisionSupersede = errors.New("a decision can only supersede an earlier decision of the same todo")
)

// Decision sources: written in the todo by hand, from the user's answer to an agent's question card, what a task
// came to when it was finished (its outcome, decisions and pitfalls, #2820), or noted by an agent on it as it worked
// (todo_decision_add, #5279: the agent's call, not the user's), or said by the user in the chat thread the todo is bound
// to (#5279: kept as said; never posted back into that thread).
const (
	DecisionManual  = "manual"
	DecisionCard    = "card"
	DecisionOutcome = "outcome"
	DecisionAgent   = "agent"
	DecisionThread  = "thread"
	// DecisionReported: the main conversation told the owner the outcome of a concern (#3561); Choice is what it told
	// them. Written only by ReportConcern, which closes the concern with it.
	DecisionReported = "reported"
)

// ErrNotConcern: the todo is not a concern (only a concern's outcome is reported).
var ErrNotConcern = errors.New("the todo is not a concern")

// TodoDecisionRow is one call the user made on a todo (#1618). SupersedesID names the earlier decision this one
// replaces; SupersededBy is filled in when listing: the newest decision that supersedes this one, empty while it is
// in effect.
type TodoDecisionRow struct {
	ID            string `json:"id"`
	TodoID        string `json:"todo_id"`
	Question      string `json:"question"`
	Choice        string `json:"choice"`
	Reason        string `json:"reason"`
	Source        string `json:"source"`
	SourceMachine string `json:"source_machine"`
	SourceSession string `json:"source_session"`
	SourceMessage string `json:"source_message"`
	// AskID binds an owner's card answer to its exact ask round. Unlike SourceMessage it is unique even for
	// recommended options, which have no conversation message to dedupe on. Empty for other decision writers.
	AskID              string    `json:"ask_id,omitempty"`
	GrantsExecute      bool      `json:"grants_execute,omitempty"`
	ExecutionMode      string    `json:"execution_mode,omitempty"`
	ExecutionSource    string    `json:"execution_source,omitempty"`
	ExecutionRole      string    `json:"execution_role_id,omitempty"`
	ExecutionLauncher  string    `json:"execution_launcher,omitempty"`
	ExecutionHost      string    `json:"execution_host,omitempty"`
	ExecutionAgent     string    `json:"execution_agent,omitempty"`
	ExecutionWorkspace string    `json:"execution_workspace,omitempty"`
	SupersedesID       string    `json:"supersedes_id"`
	SupersededBy       string    `json:"superseded_by"`
	CreatedAt          time.Time `json:"created_at"`
}

// ListTodoDecisions returns a todo's decisions, oldest first: only those in effect, or all of them with all.
func (d *DB) ListTodoDecisions(ctx context.Context, todoID string, all bool) ([]TodoDecisionRow, error) {
	return listTodoDecisions(ctx, d.pool, todoID, all)
}

// ListTodoDecisionsTx reads the decisions in the caller's transaction.
func ListTodoDecisionsTx(ctx context.Context, tx pgx.Tx, todoID string) ([]TodoDecisionRow, error) {
	return listTodoDecisions(ctx, tx, todoID, false)
}

func listTodoDecisions(ctx context.Context, q rowQuerier, todoID string, all bool) ([]TodoDecisionRow, error) {
	rows, err := q.Query(ctx, `SELECT d.id, d.todo_id, d.question, d.choice, d.reason, d.source, d.source_machine,
			d.source_session, d.source_message, COALESCE(d.ask_id, ''), COALESCE(d.supersedes_id, ''),
			COALESCE((SELECT n.id FROM todo_decisions n WHERE n.supersedes_id = d.id ORDER BY n.created_at DESC, n.id DESC LIMIT 1), ''),
			d.created_at, d.grants_execute, d.execution_mode, d.execution_source, d.execution_workspace, d.execution_role_id, d.execution_launcher, d.execution_host, d.execution_agent
		FROM todo_decisions d WHERE d.todo_id = $1
		ORDER BY d.created_at, d.id`, todoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoDecisionRow{}
	for rows.Next() {
		var r TodoDecisionRow
		if err := rows.Scan(&r.ID, &r.TodoID, &r.Question, &r.Choice, &r.Reason, &r.Source, &r.SourceMachine,
			&r.SourceSession, &r.SourceMessage, &r.AskID, &r.SupersedesID, &r.SupersededBy, &r.CreatedAt, &r.GrantsExecute,
			&r.ExecutionMode, &r.ExecutionSource, &r.ExecutionWorkspace, &r.ExecutionRole, &r.ExecutionLauncher, &r.ExecutionHost, &r.ExecutionAgent); err != nil {
			return nil, err
		}
		if all || r.SupersededBy == "" {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

// TodoDecisionsSince returns the decisions in effect of every todo written at or after since, oldest first: what the
// owner answered lately, counted when a standing rule is suggested (assistant/rule_suggest.go, #4929).
func (d *DB) TodoDecisionsSince(ctx context.Context, since time.Time) ([]TodoDecisionRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT d.id, d.todo_id, d.question, d.choice, d.reason, d.source, d.source_machine,
			d.source_session, d.source_message, COALESCE(d.supersedes_id, ''), d.created_at, d.grants_execute,
			d.execution_mode, d.execution_source, d.execution_workspace, d.execution_role_id, d.execution_launcher, d.execution_host, d.execution_agent
		FROM todo_decisions d
		WHERE d.created_at >= $1 AND NOT EXISTS (SELECT 1 FROM todo_decisions n WHERE n.supersedes_id = d.id)
		ORDER BY d.created_at, d.id`, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TodoDecisionRow{}
	for rows.Next() {
		var r TodoDecisionRow
		if err := rows.Scan(&r.ID, &r.TodoID, &r.Question, &r.Choice, &r.Reason, &r.Source, &r.SourceMachine,
			&r.SourceSession, &r.SourceMessage, &r.SupersedesID, &r.CreatedAt, &r.GrantsExecute,
			&r.ExecutionMode, &r.ExecutionSource, &r.ExecutionWorkspace, &r.ExecutionRole, &r.ExecutionLauncher, &r.ExecutionHost, &r.ExecutionAgent); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// InsertTodoDecision writes a decision. ErrTodoNotFound when the todo is gone, ErrDecisionSupersede when SupersedesID
// is not an earlier decision of the same todo. A card's answer already written (same todo, interaction and question)
// is not written again: inserted is false then.
func (d *DB) InsertTodoDecision(ctx context.Context, r TodoDecisionRow) (bool, error) {
	var inserted bool
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		var err error
		inserted, err = InsertTodoDecisionTx(ctx, tx, r)
		return err
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" {
		return false, ErrTodoNotFound
	}
	return inserted && err == nil, err
}

// CommitTodoDecisionAnswer commits a decision and the corresponding answered card together.
// Lock the task before the acceptance book, as in ReadTodoReconcileProtectionTx. Edit only
// this task's entry and retain the settings writer lease check.
func (d *DB) CommitTodoDecisionAnswer(ctx context.Context, row TodoDecisionRow, answer any) (TodoDecisionRow, bool, error) {
	const key = "assistant.acceptance"
	updated, err := marshalSettingJSONB(key, answer)
	if err != nil {
		return row, false, err
	}
	var next struct {
		AskedAt    time.Time `json:"asked_at"`
		AcceptedAt time.Time `json:"accepted_at"`
		Chosen     string    `json:"chosen"`
		Receipt    struct {
			Choice    string `json:"choice"`
			Answer    string `json:"answer"`
			RelayText string `json:"relay_text"`
			Delivery  string `json:"delivery"`
		} `json:"answer_receipt"`
	}
	if json.Unmarshal(updated, &next) != nil || next.AskedAt.IsZero() || next.AcceptedAt.IsZero() ||
		row.AskID != decisionAskPrefix+next.AskedAt.UTC().Format(time.RFC3339Nano) || row.Choice == "" ||
		next.Chosen != row.Choice || next.Receipt.Choice != row.Choice || next.Receipt.Delivery != "pending" {
		return row, false, ErrTodoStateConflict
	}
	payload := next.Receipt.Answer
	if payload == "" {
		payload = strings.TrimSpace(next.Receipt.RelayText)
	}
	if payload != row.Choice || next.Receipt.RelayText == "" {
		return row, false, ErrTodoStateConflict
	}
	saved := row
	var inserted bool
	err = d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		inserted, err = InsertTodoDecisionTx(ctx, tx, row)
		if err != nil {
			return err
		}
		if !inserted {
			// An older manager could commit the decision before the receipt. Another unique
			// constraint may also have rejected the insert without recording this round.
			rows, err := listTodoDecisions(ctx, tx, row.TodoID, true)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(rows, func(r TodoDecisionRow) bool { return r.AskID == row.AskID })
			if i < 0 {
				return ErrDecisionNotFound
			}
			saved = rows[i]
			if saved.Choice != row.Choice || saved.SupersededBy != "" || saved.GrantsExecute != row.GrantsExecute ||
				saved.ExecutionMode != row.ExecutionMode || saved.ExecutionSource != row.ExecutionSource || saved.ExecutionWorkspace != row.ExecutionWorkspace || saved.ExecutionRole != row.ExecutionRole ||
				saved.ExecutionLauncher != row.ExecutionLauncher || saved.ExecutionHost != row.ExecutionHost || saved.ExecutionAgent != row.ExecutionAgent ||
				saved.Source != row.Source || saved.SourceSession != row.SourceSession || saved.SourceMachine != row.SourceMachine ||
				saved.SourceMessage != row.SourceMessage || saved.Reason != row.Reason {
				return ErrDecisionRecorded
			}
		}
		if err := lockAcceptanceTx(ctx, tx); err != nil {
			return err
		}
		if err := d.checkWriterLeaseTx(ctx, tx, d.writerLease.Load()); err != nil {
			return err
		}
		var raw json.RawMessage
		if err := settingmap.LockedEntry(ctx, tx, key, row.TodoID, false, &raw); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTodoStateConflict
			}
			return err
		}
		var cur struct {
			AskedAt    time.Time       `json:"asked_at"`
			AcceptedAt time.Time       `json:"accepted_at"`
			Receipt    json.RawMessage `json:"answer_receipt"`
		}
		if json.Unmarshal(raw, &cur) != nil || !cur.AskedAt.Equal(next.AskedAt) ||
			!cur.AcceptedAt.IsZero() || len(cur.Receipt) != 0 {
			return ErrTodoStateConflict
		}
		return settingmap.ReplaceEntry(ctx, tx, key, row.TodoID, updated)
	})
	return saved, inserted && err == nil, err
}

// InsertTodoDecisionTx writes a decision as part of the caller's transaction.
func InsertTodoDecisionTx(ctx context.Context, tx pgx.Tx, r TodoDecisionRow) (bool, error) {
	if r.Source == DecisionReported {
		return false, errors.New("a report is written by ReportConcern")
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM todos WHERE id = $1 FOR UPDATE`, r.TodoID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrTodoNotFound
	}
	if err != nil {
		return false, err
	}
	if r.SupersedesID != "" {
		if err := checkSupersede(ctx, tx, r.TodoID, r.SupersedesID, r.ID, r.CreatedAt); err != nil {
			return false, err
		}
	}
	inserted, err := insertDecisionRow(ctx, tx, r, true)
	if err != nil || !inserted {
		return false, err
	}
	_, err = tx.Exec(ctx, `UPDATE todos SET updated_at = $2 WHERE id = $1`, r.TodoID, r.CreatedAt)
	return err == nil, err
}

// All writers lock the to-do first. Take the card lock in a separate statement so
// the insert sees the previous writer's commit under READ COMMITTED. The digest
// narrows the search. Only an exact match of the original question skips a row.
func insertDecisionRow(ctx context.Context, tx pgx.Tx, r TodoDecisionRow, ignoreConflicts bool) (bool, error) {
	if r.SourceMessage != "" {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1), hashtext($2))`, r.TodoID, r.SourceMessage); err != nil {
			return false, err
		}
	}
	query := `INSERT INTO todo_decisions (id, todo_id, question, choice, reason, source, source_machine,
			source_session, source_message, ask_id, supersedes_id, created_at, grants_execute, execution_mode, execution_source, execution_workspace, execution_role_id, execution_launcher, execution_host, execution_agent)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, $9, $12, NULLIF($10, ''), $11, $13, $14, $15, $16, $17, $18, $19, $20
		WHERE $9 = '' OR NOT EXISTS (
			SELECT 1 FROM todo_decisions
			WHERE todo_id = $2 AND source_message = $9 AND source_message <> ''
				AND md5(question) = md5($3) AND question = $3
		)`
	if ignoreConflicts {
		query += " ON CONFLICT DO NOTHING"
	}
	tag, err := tx.Exec(ctx, query, r.ID, r.TodoID, r.Question, r.Choice, r.Reason, r.Source,
		r.SourceMachine, r.SourceSession, r.SourceMessage, r.SupersedesID, r.CreatedAt, r.AskID, r.GrantsExecute,
		r.ExecutionMode, r.ExecutionSource, r.ExecutionWorkspace, r.ExecutionRole, r.ExecutionLauncher, r.ExecutionHost, r.ExecutionAgent)
	return tag.RowsAffected() != 0, err
}

// A feed edit, authorization or concern report must roll back without a new audit row.
func insertDecisionAudit(ctx context.Context, tx pgx.Tx, r TodoDecisionRow) error {
	r.AskID, r.GrantsExecute = "", false
	inserted, err := insertDecisionRow(ctx, tx, r, false)
	if err != nil {
		return err
	}
	if !inserted {
		return ErrDecisionRecorded
	}
	return nil
}

// ReportConcern writes r, the report of a concern's outcome to the owner (Source DecisionReported), and closes the
// concern with it (DoneByReported, reason the report) in one transaction: a concern is never closed without its report,
// and a report is never written on one left open. A concern already closed keeps its close and gains the report
// (closed is false then). ErrTodoNotFound when it is gone, ErrNotConcern when it is not a concern.
func (d *DB) ReportConcern(ctx context.Context, r TodoDecisionRow, reason string) (row *TodoRow, closed bool, err error) {
	if r.Source != DecisionReported {
		return nil, false, errors.New("a concern's report has source reported")
	}
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	defer conn.Release()
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, r.TodoID, d.todoState)
		if err != nil {
			return err
		}
		if cur.Kind != KindConcern {
			return ErrNotConcern
		}
		r.SupersedesID = ""
		if err := insertDecisionAudit(ctx, tx, r); err != nil {
			return err
		}
		at := r.CreatedAt
		closed = !edit.completed()
		if closed {
			if err := writeTodoCompletion(ctx, tx, cur, edit, DoneByReported, reason, at, nil); err != nil {
				return err
			}
		} else {
			cur.UpdatedAt = at
			if _, err := tx.Exec(ctx, `UPDATE todos SET updated_at = $2 WHERE id = $1`, cur.ID, at); err != nil {
				return err
			}
		}
		row = cur
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return row, closed, nil
}

// SetTodoDecisionSupersedes marks decision id of todoID as superseding the earlier decision supersedesID ("" clears
// it), and returns it as listed. ErrDecisionNotFound when id is not the todo's, ErrDecisionSupersede as for
// InsertTodoDecision.
func (d *DB) SetTodoDecisionSupersedes(ctx context.Context, todoID, id, supersedesID string, at time.Time) (*TodoDecisionRow, error) {
	err := d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var createdAt time.Time
		err := tx.QueryRow(ctx, `SELECT created_at FROM todo_decisions WHERE id = $1 AND todo_id = $2 FOR UPDATE`, id, todoID).Scan(&createdAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrDecisionNotFound
		}
		if err != nil {
			return err
		}
		if supersedesID != "" {
			if supersedesID == id {
				return ErrDecisionSupersede
			}
			if err := checkSupersede(ctx, tx, todoID, supersedesID, id, createdAt); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE todo_decisions SET supersedes_id = NULLIF($2, '') WHERE id = $1`, id, supersedesID); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE todos SET updated_at = $2 WHERE id = $1`, todoID, at)
		return err
	})
	if err != nil {
		return nil, err
	}
	all, err := d.ListTodoDecisions(ctx, todoID, true)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].ID == id {
			return &all[i], nil
		}
	}
	return nil, ErrDecisionNotFound
}

// checkSupersede: old is a decision of todoID that comes before the decision (id, at) in the list order (created_at,
// then id), so supersession never goes in a circle.
func checkSupersede(ctx context.Context, tx pgx.Tx, todoID, old, id string, at time.Time) error {
	var oldAt time.Time
	err := tx.QueryRow(ctx, `SELECT created_at FROM todo_decisions WHERE id = $1 AND todo_id = $2`, old, todoID).Scan(&oldAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrDecisionSupersede
	}
	if err != nil {
		return err
	}
	if oldAt.After(at) || oldAt.Equal(at) && old >= id {
		return ErrDecisionSupersede
	}
	return nil
}
