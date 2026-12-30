package db

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	ErrTodoNotFound      = errors.New("todo not found")
	ErrTodoCompleted     = errors.New("todo is already completed")
	ErrTodoImageNotFound = errors.New("todo image not found")
	// ErrTodoExternalRunLinked means the same source + run_id is already bound to another to-do.
	ErrTodoExternalRunLinked = errors.New("external run is linked to another todo")
)

// TodoImage is one picture attached to a to-do. Data is present when it is being created or explicitly read as
// content; ListTodos fills only the metadata and Size, so listing to-dos never reads every image's bytes.
type TodoImage struct {
	TodoID string `json:"-"`
	ID     string `json:"id"`
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Name   string `json:"name,omitempty"`
	Size   int    `json:"size,omitempty"`
	Data   []byte `json:"-"`
}

type TodoRow struct {
	Terminal *TodoTerminalHeader `json:"-"`

	Appointment *TodoAppointment `json:"-"`
	ID          string           `json:"id"`
	Title       string           `json:"title"`
	Notes       string           `json:"notes"`
	DoneAt      *time.Time       `json:"done_at"`
	CreatedAt   time.Time        `json:"created_at"`
	UpdatedAt   time.Time        `json:"updated_at"`
	// Origin is the assistant conversation that opened it as a task, PlanID the plan it came from (#930); empty
	// for a todo made by hand.
	Origin string `json:"origin"`
	PlanID string `json:"plan_id"`
	// StartError describes a failed launch. The v1 completion columns carry its failure time (#1077).
	StartError string `json:"start_error"`
	// DoneBy is who marked it done: "" the user (or a failed start), DoneByAuto the hub's judge (#1092),
	// DoneByReview an accepted review, or DoneByCancelled a cancellation, with DoneReason.
	// ReopenedAt: when the user last reopened it after it was done.
	DoneBy     string     `json:"done_by"`
	DoneReason string     `json:"done_reason"`
	ReopenedAt *time.Time `json:"reopened_at"`
	// Quiet: a task from the main conversation while assistant.main_tasks_quiet was on (#1731): no pushes, Live
	// Activity or task badges; the main conversation hears about it instead. Set once, when it is made.
	Quiet bool `json:"quiet"`
	// DueAt is the moment it is due, DueDate the day (midnight UTC: a calendar day, read in the user's time zone);
	// at most one is set (#1683). RemindAt is when the phone is pushed about it, RemindedAt when that was done;
	// Priority is "" (normal), PriorityHigh or PriorityLow.
	DueAt      *time.Time `json:"due_at"`
	DueDate    *time.Time `json:"due_date"`
	RemindAt   *time.Time `json:"remind_at"`
	RemindedAt *time.Time `json:"reminded_at"`
	Priority   string     `json:"priority"`
	// OwnerRequested records hub-verified owner-request provenance set at creation time (#26979).
	// OwnerPriorityOverride records that the owner explicitly demoted or deferred this to-do so the system never re-elevates it.
	OwnerRequested        bool `json:"owner_requested,omitempty"`
	OwnerPriorityOverride bool `json:"owner_priority_override,omitempty"`
	// Project is the slug of the knowledge-base project the todo belongs to (#2581), "" for none.
	Project string `json:"project"`
	// Kind is "" for a to-do or a task, or KindConcern (#3561). Set when it is made, never changed.
	Kind string `json:"kind"`
	// SeenAt is when the owner last looked at it in Just finished (#5707): Got it, or opening it; nil when never, or
	// after an Undo. Only SeeTodo / AutoSeeTodo writes it.
	SeenAt *time.Time `json:"seen_at"`
	// AutoSeenUndone records that the owner explicitly called Undo (DELETE /api/v1/todos/{id}/seen) so background
	// supervision / re-acceptance never silently re-applies auto-seen (#14639).
	AutoSeenUndone bool `json:"auto_seen_undone,omitempty"`
	// InboxItem is the id of the Inbox row it was made from (#6480), "" for any other to-do. Set when it is made.
	InboxItem string `json:"inbox_item"`
	// PartOf is the to-do whose request this one is a piece of, "" for none; After the pieces of that request it waits
	// for, never nil (docs/assistant/todos.md "Requests in pieces"). The manager checks them before they are written.
	PartOf               string   `json:"part_of"`
	After                []string `json:"after"`
	RequireAcceptedAfter bool     `json:"require_accepted_after"`
	// RestoredAt is when the owner last brought it back from Inactive (#10226): activity for its status only, never an
	// edit (updated_at stays). Nil when never. Only RestoreTodo writes it.
	RestoredAt *time.Time `json:"restored_at"`
	// SomedayUntil is when a to-do the owner put off to Someday comes back (#10226), SomedayNoDate for Someday with no
	// date; nil while it is not put off. SetTodoSomeday writes it; reopening (TodoEdit.Apply), RetryTodo, a started
	// plan that takes the to-do over (TakeTodoRun) and a hand-over to an Agent (LinkTodoAgentHandedOver) clear it.
	SomedayUntil *time.Time `json:"someday_until"`
	// Responsible is an external responsible party that is not a Persona-started agent (#12712): a long-running
	// external session or a person, with optional machine_id / session_id hints; nil while none is set.
	Responsible *TodoResponsible `json:"responsible,omitempty"`
	// Audience distinguishes human-facing deliverables ("human") from autonomous engineering tasks ("autonomous"),
	// or "" for unset/legacy to-dos (#14619).
	Audience string `json:"audience,omitempty"`
	// DirectionID is the optional organizational direction this to-do belongs to (#14660), decoupled from runtime
	// supervision (supervision.supervisor) and origin. Empty for ungrouped/legacy to-dos.
	DirectionID     string `json:"direction_id,omitempty"`
	DirectionStored bool   `json:"-"`
	// ConversationID is the optional originating conversation linked to this to-do (1:N, supporting cross-direction
	// rooms), decoupled from origin, direction_id, supervision, and todo_agents (#21058).
	ConversationID string `json:"conversation_id,omitempty"`
	// WaitingKind and WaitingOn record optional structured waiting-on state on the to-do, distinct from
	// interaction-card execution_wait_actor and automated dependency blockers (#21058).
	WaitingKind string `json:"waiting_kind,omitempty"`
	WaitingOn   string `json:"waiting_on,omitempty"`
	SplitFrom   string `json:"split_from,omitempty"`
	MergedInto  string `json:"merged_into,omitempty"`
	// CoveredBy names the open task already carrying this task's remaining work (#31238); "" when not registered.
	// Unlike MergedInto it does not close or merge the source; the hub records it via SetTodoCoveredBy.
	CoveredBy string `json:"covered_by,omitempty"`
	// ItemType is the optional explicit 2-type classification ("personal" or "task"), or "" (SQL NULL) when unset (#15758).
	ItemType string `json:"item_type,omitempty"`
	// Images are the to-do's pictures, in the order the client supplied them. CreateTodo stores Data atomically with
	// the row; ListTodos reconstructs only their metadata.
	Images []TodoImage `json:"images,omitempty"`
	// StateRevision is the monotonic server-owned state revision (todos.state_revision), advanced on every committed
	// edit or lifecycle transition (#39867).
	StateRevision int64 `json:"state_revision,omitempty"`
	// ExternalRun is the opt-in generic workflow-run binding (#16160); nil unless one is linked.
	ExternalRun *assistantwire.TodoExternalRun `json:"external_run,omitempty"`
	// ReviewAt and ExpiresAt are lifecycle clocks, independent of the owner's business DueAt and SomedayUntil.
	// ReviewIntervalSec is the interval used to renew a review; LifecycleState records observation only.
	ReviewAt          *time.Time `json:"review_at,omitempty"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	ReviewIntervalSec int        `json:"review_interval_sec,omitempty"`
	LifecycleState    string     `json:"lifecycle_state,omitempty"`
	LastReviewedAt    *time.Time `json:"last_reviewed_at,omitempty"`
	ReviewCount       int        `json:"review_count,omitempty"`
	// Thread and Source are raw provenance/binding JSON used by the material visual hash.
	// They stay server-only; their public typed projections have separate readers.
	Thread json.RawMessage `json:"-"`
	Source json.RawMessage `json:"-"`
	// LifecycleProtected is a creation-only hint that an ask is irreversible or outward-facing, so its lifecycle
	// default leaves expires_at unset. It is not a column: todoDest and the INSERT/UPDATE column lists ignore it.
	LifecycleProtected bool `json:"-"`
}

// TodoResponsible is an external responsible party for a to-do (#12712, docs/assistant/todos.md): either a
// long-running external session ("session") or a person ("person"). Name is a stable label; MachineID and SessionID
// are optional hints.
type TodoResponsible struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	MachineID string `json:"machine_id,omitempty"`
	SessionID string `json:"session_id,omitempty"`
}

const (
	ResponsibleSession = "session"
	ResponsiblePerson  = "person"
)

func responsibleParam(r *TodoResponsible) (any, error) {
	if r == nil {
		return nil, nil
	}
	return json.Marshal(r)
}

// SomedayNoDate is the someday_until of a to-do put off to Someday with no date to come back on: a far date, so that
// "put off until" is the one rule for both (docs/assistant/todos.md "Restores and Someday").
var SomedayNoDate = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// KindConcern is a todo for something the owner raised in the main conversation and wants an answer to (#3561,
// docs/assistant/todos.md "Concerns"): it closes only through ReportConcern, once the main conversation told the owner
// the outcome; no other close (by hand, the hub's judge, a review, a failed start) applies to it.
const KindConcern = "concern"

// DoneByReported marks a concern closed by the report of its outcome to the owner (ReportConcern), with the report as
// DoneReason.
const DoneByReported = "reported"

// DoneByAskerClosed marks a question-to-do retired by the conversation that asked it, after it verified the
// question was answered or overtaken. It is not a user decision: no todo_decisions row is written and the
// owner can reopen it. DoneReason holds the asker's evidence.
const DoneByAskerClosed = "asker_closed"

// ErrConcernUnreported: a concern can only be closed by reporting its outcome to the owner (ReportConcern).
var ErrConcernUnreported = errors.New("a concern closes only once its outcome was reported to the owner")

// A todo's priorities besides normal ("").
const (
	PriorityHigh = "high"
	PriorityLow  = "low"
)

// A todo's audience besides unset ("") (#14619).
const (
	AudienceHuman      = "human"
	AudienceAutonomous = "autonomous"
)

// ErrInvalidTodoAudience is returned when a to-do's audience is not "", AudienceHuman, or AudienceAutonomous.
var ErrInvalidTodoAudience = errors.New(`audience must be "", "human", or "autonomous"`)

// ValidateTodoAudience reports whether audience is "", AudienceHuman, or AudienceAutonomous.
func ValidateTodoAudience(audience string) error {
	switch audience {
	case "", AudienceHuman, AudienceAutonomous:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTodoAudience, audience)
	}
}

// A todo's explicit item type besides unset ("") (#15758).
const (
	ItemTypePersonal = "personal"
	ItemTypeTask     = "task"
)

// ErrInvalidTodoItemType is returned when a to-do's item_type is not "", ItemTypePersonal, or ItemTypeTask.
var ErrInvalidTodoItemType = errors.New(`item_type must be "", "personal", or "task"`)

// ValidateTodoItemType reports whether itemType is "", ItemTypePersonal, or ItemTypeTask.
func ValidateTodoItemType(itemType string) error {
	switch itemType {
	case "", ItemTypePersonal, ItemTypeTask:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTodoItemType, itemType)
	}
}

func nullableItemType(itemType string) any {
	if itemType == "" {
		return nil
	}
	return itemType
}

// A todo's structured waiting-on kind besides unset ("") (#21058).
const (
	WaitingKindOwnerDecision = "owner_decision"
	WaitingKindOwnerAction   = "owner_action"
	WaitingKindExternal      = "external"
	MaxTodoWaitingOnLen      = 500
)

var (
	// ErrInvalidTodoWaitingKind is returned when waiting_kind is not "", "owner_decision", "owner_action", or "external".
	ErrInvalidTodoWaitingKind = errors.New(`waiting_kind must be "", "owner_decision", "owner_action", or "external"`)
	// ErrTodoWaitingOnTooLong is returned when waiting_on exceeds MaxTodoWaitingOnLen characters.
	ErrTodoWaitingOnTooLong = errors.New("waiting_on must be at most 500 characters")
	// ErrTodoWaitingOnRequiresKind is returned when waiting_on is non-empty while waiting_kind is empty.
	ErrTodoWaitingOnRequiresKind = errors.New("waiting_on requires waiting_kind")
)

// ValidateTodoWaitingKind reports whether kind is "", WaitingKindOwnerDecision, WaitingKindOwnerAction, or WaitingKindExternal.
func ValidateTodoWaitingKind(kind string) error {
	switch kind {
	case "", WaitingKindOwnerDecision, WaitingKindOwnerAction, WaitingKindExternal:
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTodoWaitingKind, kind)
	}
}

// ValidateTodoWaiting validates waiting_kind and waiting_on together.
func ValidateTodoWaiting(kind, on string) error {
	if err := ValidateTodoWaitingKind(kind); err != nil {
		return err
	}
	if utf8.RuneCountInString(on) > MaxTodoWaitingOnLen {
		return ErrTodoWaitingOnTooLong
	}
	if kind == "" && on != "" {
		return ErrTodoWaitingOnRequiresKind
	}
	return nil
}

// DoneByAuto marks a todo the hub closed because its task's work was judged finished (docs/assistant/todos.md "Automatic completion").
const DoneByAuto = "auto"

// DoneByReview marks a todo its supervisor (the main conversation's assistant) accepted after reviewing the work, with
// DoneReason (#3124).
const DoneByReview = "review"

// DoneByCancelled marks a cancelled task; further agent work cannot reopen it (#1851).
const DoneByCancelled = "cancelled"

// TodoSpaceKey computes the unified machine/space key used by stored todo-space links.
func TodoSpaceKey(machineID, space string) string {
	if machineID == "" || space == "" {
		return ""
	}
	return machineID + "/" + space
}

// SessionSpaceKey applies the session's display-name/ID preference before forming its todo-space key.
func SessionSpaceKey(machineID string, c proto.Session) string {
	return TodoSpaceKey(machineID, cmp.Or(c.SpaceName, c.SpaceID))
}

type TodoSpaceRow struct {
	TodoID    string    `json:"todo_id"`
	MachineID string    `json:"machine_id"`
	Space     string    `json:"space"`
	LinkedAt  time.Time `json:"linked_at"`
}

type TodoAgentRow struct {
	TodoID      string     `json:"todo_id"`
	MachineID   string     `json:"machine_id"`
	SessionID   string     `json:"session_id"`
	LinkedAt    time.Time  `json:"linked_at"`
	ReleasedAt  *time.Time `json:"released_at"`
	Title       string     `json:"title"`
	Cwd         string     `json:"cwd"`
	Agent       string     `json:"agent"`
	StartError  string     `json:"start_error"`
	Source      string     `json:"source"`
	Via         string     `json:"via"`
	DismissedAt *time.Time `json:"dismissed_at"`
}

const todoColumns = `id, title, notes, done_at, created_at, updated_at, origin, plan_id, start_error, done_by, done_reason, reopened_at, quiet,
	due_at, due_date, remind_at, reminded_at, priority, owner_requested, owner_priority_override, project, kind, seen_at, auto_seen_undone, inbox_item, part_of, after_ids, restored_at, someday_until, require_accepted_after, responsible, audience, direction_id, direction_stored, conversation_id, waiting_kind, waiting_on, COALESCE(item_type, ''), split_from, merged_into, covered_by, external_run, review_at, expires_at, review_interval_sec, lifecycle_state, last_reviewed_at, review_count, thread, source, state_revision`

// todoDest is where a row of todoColumns is scanned to.
func todoDest(r *TodoRow) []any {
	dest := []any{&r.ID, &r.Title, &r.Notes, &r.DoneAt, &r.CreatedAt, &r.UpdatedAt, &r.Origin, &r.PlanID, &r.StartError, &r.DoneBy,
		&r.DoneReason, &r.ReopenedAt, &r.Quiet, &r.DueAt, &r.DueDate, &r.RemindAt, &r.RemindedAt, &r.Priority, &r.OwnerRequested, &r.OwnerPriorityOverride, &r.Project, &r.Kind,
		&r.SeenAt, &r.AutoSeenUndone, &r.InboxItem, &r.PartOf, &r.After, &r.RestoredAt, &r.SomedayUntil, &r.RequireAcceptedAfter, &r.Responsible, &r.Audience, &r.DirectionID, &r.DirectionStored, &r.ConversationID, &r.WaitingKind, &r.WaitingOn, &r.ItemType, &r.SplitFrom, &r.MergedInto, &r.CoveredBy}
	return append(dest, &r.ExternalRun, &r.ReviewAt, &r.ExpiresAt, &r.ReviewIntervalSec, &r.LifecycleState, &r.LastReviewedAt, &r.ReviewCount, &r.Thread, &r.Source, &r.StateRevision)
}

// ListTodos returns all todos ordered by created_at DESC, with image metadata but without image bytes.
func (d *DB) ListTodos(ctx context.Context) ([]TodoRow, error) {
	sel := selectedTodos(ctx)
	columns, from := todoColumns, todosTable
	terminal := sel.headers && ctx.Value(terminalHeadersKey{}) == true
	if terminal {
		columns += terminalHeaderColumns
		from += terminalHeaderJoin
	}
	if sel.headers {
		columns = strings.Replace(columns, ", notes,", ", '' AS notes,", 1)
	}
	rows, err := d.pool.Query(ctx, `SELECT `+columns+` FROM `+from+` WHERE `+selectedTodoFilter+` ORDER BY created_at DESC`, sel.ids)
	if err != nil {
		return nil, err
	}
	var out []TodoRow
	byID := map[string]int{}
	for rows.Next() {
		var r TodoRow
		dest := todoDest(&r)
		var h *TodoTerminalHeader
		if terminal {
			h = new(TodoTerminalHeader)
			dest = append(dest, &h.Lifecycle, &h.CloseReason, &h.ExecutionState)
		}
		if err := rows.Scan(dest...); err != nil {
			rows.Close()
			return nil, err
		}
		if terminal && ((h.Lifecycle == "" && h.ExecutionState == "") ||
			((h.Lifecycle == "closed" || h.Lifecycle == "cancelled") && h.ExecutionState == "idle")) {
			r.Terminal = h
		}
		byID[r.ID] = len(out)
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	images, err := d.pool.Query(ctx, `SELECT todo_id, id, mime, width, height, name, octet_length(data)
		FROM todo_images WHERE `+selectedTodoLinkFilter+` ORDER BY todo_id, position`, selectedTodos(ctx).ids)
	if err != nil {
		return nil, err
	}
	defer images.Close()
	for images.Next() {
		var img TodoImage
		if err := images.Scan(&img.TodoID, &img.ID, &img.Mime, &img.Width, &img.Height, &img.Name, &img.Size); err != nil {
			return nil, err
		}
		if i, ok := byID[img.TodoID]; ok {
			out[i].Images = append(out[i].Images, img)
		}
	}
	return out, images.Err()
}

// ListAllTodoSpaces returns all space links.
func (d *DB) ListAllTodoSpaces(ctx context.Context) ([]TodoSpaceRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, machine_id, space, linked_at FROM todo_spaces WHERE `+selectedTodoLinkFilter, selectedTodos(ctx).ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TodoSpaceRow
	for rows.Next() {
		var r TodoSpaceRow
		if err := rows.Scan(&r.TodoID, &r.MachineID, &r.Space, &r.LinkedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAllTodoAgents returns all agent links.
func (d *DB) ListAllTodoAgents(ctx context.Context) ([]TodoAgentRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, machine_id, session_id, linked_at, released_at, title, cwd, agent, start_error, source, via, dismissed_at FROM todo_agents WHERE `+selectedTodoLinkFilter, selectedTodos(ctx).ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TodoAgentRow
	for rows.Next() {
		var r TodoAgentRow
		if err := rows.Scan(&r.TodoID, &r.MachineID, &r.SessionID, &r.LinkedAt, &r.ReleasedAt, &r.Title, &r.Cwd, &r.Agent, &r.StartError, &r.Source, &r.Via, &r.DismissedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetTodo returns one todo by id, or ErrTodoNotFound.
func (d *DB) GetTodo(ctx context.Context, id string) (*TodoRow, error) {
	return getTodo(ctx, d.pool, id, false)
}

// LockTodoTx locks any appointment before its to-do, including for callers that prelock a set of rows.
func LockTodoTx(ctx context.Context, tx pgx.Tx, id string) (*TodoRow, error) {
	if _, err := lockTodoAppointmentTx(ctx, tx, id); err != nil {
		return nil, err
	}
	return getTodo(ctx, tx, id, true)
}

func getTodo(ctx context.Context, q queryRower, id string, lock bool) (*TodoRow, error) {
	query := `SELECT ` + todoColumns + ` FROM ` + todosTable + ` WHERE id = $1`
	if lock {
		query += ` FOR UPDATE`
	}
	var r TodoRow
	err := q.QueryRow(ctx, query, id).
		Scan(todoDest(&r)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// TodoImageContent reads one to-do image's exact stored bytes. It is deliberately separate from ListTodos.
func (d *DB) TodoImageContent(ctx context.Context, todoID, imageID string) (TodoImage, error) {
	var img TodoImage
	err := d.pool.QueryRow(ctx, `SELECT todo_id, id, mime, width, height, name, data FROM todo_images
		WHERE todo_id = $1 AND id = $2`, todoID, imageID).
		Scan(&img.TodoID, &img.ID, &img.Mime, &img.Width, &img.Height, &img.Name, &img.Data)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoImage{}, ErrTodoImageNotFound
	}
	if err != nil {
		return TodoImage{}, err
	}
	img.Size = len(img.Data)
	return img, nil
}

// TodoImageContents reads all of a to-do's image bytes in their display order for an Agent handoff.
func (d *DB) TodoImageContents(ctx context.Context, todoID string) ([]TodoImage, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id, id, mime, width, height, name, data FROM todo_images
		WHERE todo_id = $1 ORDER BY position`, todoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TodoImage
	for rows.Next() {
		var img TodoImage
		if err := rows.Scan(&img.TodoID, &img.ID, &img.Mime, &img.Width, &img.Height, &img.Name, &img.Data); err != nil {
			return nil, err
		}
		img.Size = len(img.Data)
		out = append(out, img)
	}
	return out, rows.Err()
}

// CreateTodo inserts a new todo and all of its images atomically.
func (d *DB) CreateTodo(ctx context.Context, t TodoRow) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error { return CreateTodoTx(ctx, tx, t) })
}

// CreateTodoTx inserts a new todo and its images in a caller's transaction.
func CreateTodoTx(ctx context.Context, tx pgx.Tx, t TodoRow) error {
	if t.Appointment == nil {
		if err := createTodo(ctx, tx, t); err != nil {
			return err
		}
		return projectMatterTx(ctx, tx, t, true)
	}
	if t.ItemType != ItemTypePersonal || t.Origin != "" || t.DueAt == nil || t.DoneAt != nil {
		return ErrAppointmentChanged
	}
	appointment := *t.Appointment
	appointment.Title, appointment.DueAt, appointment.UpdatedAt = t.Title, t.DueAt, t.UpdatedAt
	if err := CreateAppointmentTx(ctx, tx, appointment); err != nil {
		return err
	}
	if err := createTodo(ctx, tx, t); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE todo_appointments SET todo_id=$2, projected_todo_id=$2 WHERE binding=$1`, appointment.Binding, t.ID); err != nil {
		return err
	}
	return checkAppointmentCaller(ctx, appointment.Owner)
}

func createTodo(ctx context.Context, executor interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, t TodoRow) error {
	if err := ValidateTodoAudience(t.Audience); err != nil {
		return err
	}
	if err := ValidateTodoItemType(t.ItemType); err != nil {
		return err
	}
	if err := ValidateTodoWaiting(t.WaitingKind, strings.TrimSpace(t.WaitingOn)); err != nil {
		return err
	}
	resp, err := responsibleParam(t.Responsible)
	if err != nil {
		return err
	}
	externalRun, err := externalRunParam(t.ExternalRun)
	if err != nil {
		return err
	}
	_, err = executor.Exec(ctx, `INSERT INTO `+todosTable+` (id, title, notes, done_at, created_at, updated_at, origin, plan_id, start_error, done_by,
		done_reason, reopened_at, quiet, due_at, due_date, remind_at, reminded_at, priority, owner_requested, owner_priority_override, project, kind, inbox_item, part_of, after_ids, require_accepted_after, responsible, audience, direction_id, conversation_id, waiting_kind, waiting_on, item_type, split_from, external_run, direction_stored,
		review_at, expires_at, review_interval_sec, lifecycle_state, last_reviewed_at, review_count)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28, $29, $30, $31, $32, $33, $34, $35, true,
		$36, $37, $38, $39, $40, $41)`,
		t.ID, t.Title, t.Notes, t.DoneAt, t.CreatedAt, t.UpdatedAt, t.Origin, t.PlanID, t.StartError, t.DoneBy, t.DoneReason, t.ReopenedAt, t.Quiet,
		t.DueAt, t.DueDate, t.RemindAt, t.RemindedAt, t.Priority, t.OwnerRequested, t.OwnerPriorityOverride, t.Project, t.Kind, t.InboxItem, t.PartOf, nonNilIDs(t.After), t.RequireAcceptedAfter, resp, t.Audience, strings.TrimSpace(t.DirectionID), strings.TrimSpace(t.ConversationID), t.WaitingKind, strings.TrimSpace(t.WaitingOn), nullableItemType(t.ItemType), t.SplitFrom, externalRun,
		t.ReviewAt, t.ExpiresAt, t.ReviewIntervalSec, t.LifecycleState, t.LastReviewedAt, t.ReviewCount)
	if err != nil {
		return err
	}
	for i, img := range t.Images {
		if _, err := executor.Exec(ctx, `INSERT INTO todo_images (todo_id, id, position, mime, width, height, name, data)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, t.ID, img.ID, i, img.Mime, img.Width, img.Height, img.Name, img.Data); err != nil {
			return err
		}
	}
	return nil
}

// UpdateTodo updates only the fields that are non-nil.
func (d *DB) UpdateTodo(ctx context.Context, id string, title *string, notes *string, done *bool, updatedAt time.Time) (*TodoRow, error) {
	return d.EditTodo(ctx, id, TodoEdit{Title: title, Notes: notes, Done: done}, updatedAt)
}

// TodoEdit is a change to a todo by the user or the assistant on their behalf (#1683): the fields that are non-nil, and
// the due date and the reminder when SetDue / SetRemind (nil clears them). Project is a project's slug, "" for none
// (#2581); the caller has checked it names one.
type TodoEdit struct {
	Title, Notes *string
	InboxItem    *string
	Done         *bool
	// ExpectedRun binds a done transition to the reopen/run identity observed before an asynchronous boundary.
	ExpectedRun *TodoRun
	// ExpectedUpdatedAt binds an approved edit to the row displayed for review.
	ExpectedUpdatedAt *time.Time
	// ExpectedVersion enforces optimistic concurrency against todos.state_revision when non-nil (#39867).
	ExpectedVersion *int64
	// DoneReason optionally records the owner's evidence summary when Done is true; existing edits leave it empty.
	DoneReason *string
	// DoneBy optionally overrides the completion actor when Done is true; nil keeps the legacy "" user close.
	DoneBy *string
	Quiet  *bool
	// CloseGuard reads the caller's current in-memory close protections while the edit can still be rolled back.
	// It must not access the database.
	CloseGuard func() error
	// PersonalFields saves the personal checklist details in the same transaction as the to-do edit.
	PersonalFields *PersonalTodoFieldsEdit
	// OnPersonalFields receives the pt_items row (and whether one exists) read inside the edit transaction
	// after any PersonalFields upsert and post-write hooks.
	OnPersonalFields func(PersonalTodoFields, bool)
	// RestartWorkAt starts a new work round at this time when Done is false, even if the task was already open.
	RestartWorkAt *time.Time
	SetDue        bool
	DueAt         *time.Time
	DueDate       *time.Time
	// AutoDue marks the internal estimate-derived deadline at plan start. It is not
	// persisted; the assistant uses it to keep hub-auto provenance distinct from an
	// owner/tool due edit, which must be recorded as committed (#33589 R3-1).
	AutoDue               bool
	SetRemind             bool
	RemindAt              *time.Time
	Priority              *string
	OwnerPriorityOverride *bool
	Project               *string
	// Origin: the conversation (or agent) the task belongs to now; a task whose supervisor was handed to another
	// conversation moves with it (assistant/task_leader.go rehome).
	Origin *string
	// PartOf and After: the request it is a piece of ("" none) and the pieces it waits for (empty none); the caller has
	// checked them (assistant/todo_pieces.go).
	PartOf               *string
	After                *[]string
	RequireAcceptedAfter *bool
	// SetResponsible updates Responsible (nil clears it); the caller has validated it (assistant/todo_responsible.go).
	SetResponsible bool
	Responsible    *TodoResponsible
	// Audience updates Audience ("" clears it); validated against "", AudienceHuman, AudienceAutonomous (#14619).
	Audience *string
	// DirectionID updates organizational direction membership ("" clears it, trimmed of surrounding whitespace)
	// without touching origin, supervision, or todo_agents (#14660).
	DirectionID *string
	// ConversationID updates the originating conversation link ("" clears it, trimmed of surrounding whitespace)
	// without touching origin, direction_id, supervision, or todo_agents (#21058).
	ConversationID *string
	// WaitingKind and WaitingOn update structured waiting-on state (#21058). Clearing WaitingKind to "" also clears
	// WaitingOn unless WaitingOn is explicitly supplied in the same edit.
	WaitingKind *string
	WaitingOn   *string
	// ItemType updates explicit item_type ("" clears it to SQL NULL); validated against "", ItemTypePersonal, ItemTypeTask (#15758).
	ItemType *string
}

// CheckRevision rejects a planned edit if the reviewed task has since changed.
func (e TodoEdit) CheckRevision(updatedAt time.Time) error {
	if e.ExpectedUpdatedAt != nil && !updatedAt.Equal(*e.ExpectedUpdatedAt) {
		return errors.New("the to-do changed after it was reviewed")
	}
	return nil
}

// Apply makes the edit to cur at the moment at: done stamps done_at (once), not done reopens it (reopened_at, no
// longer failed); ticking a failed start done records the owner’s completion instead of the v1 failure timestamp (#3713). A reminder at another moment is to be pushed again. The store and the
// store-less memory both change a todo with it.
func (e TodoEdit) Apply(cur *TodoRow, at time.Time) {
	if e.InboxItem != nil {
		cur.InboxItem = *e.InboxItem
	}
	if e.Title != nil {
		cur.Title = *e.Title
	}
	if e.Notes != nil {
		cur.Notes = *e.Notes
	}
	if e.Quiet != nil {
		cur.Quiet = *e.Quiet
	}
	if e.Done != nil {
		if *e.Done {
			if cur.DoneAt == nil || cur.StartError != "" {
				reason, by := "", ""
				if e.DoneReason != nil {
					reason = *e.DoneReason
				}
				if e.DoneBy != nil {
					by = *e.DoneBy
				}
				cur.projectCompletion(&at, by, reason, "")
			}
		} else {
			if cur.DoneAt != nil || e.RestartWorkAt != nil {
				cur.ReopenedAt = cmp.Or(e.RestartWorkAt, &at) // the same stretch of work must not close it again
				cur.SeenAt, cur.AutoSeenUndone = nil, false
				// A reopen starts a fresh review round: clear the old count and last-review stamp, return the
				// observation state to active and arm the next review one interval out (24h when the row has no
				// interval yet). The lifecycle sweep renews from that clock; reopen is the reset the lifecycle
				// design requires so a reopened item is not immediately judged on its old review history.
				cur.ReviewCount = 0
				cur.LastReviewedAt = nil
				cur.LifecycleState = ItemLifecycleActive
				reviewInterval := time.Duration(cur.ReviewIntervalSec) * time.Second
				if reviewInterval <= 0 {
					reviewInterval = 24 * time.Hour
				}
				nextReviewAt := at.Add(reviewInterval)
				cur.ReviewAt = &nextReviewAt
				// A reopen starts a fresh round: a hard-expiry clock already in the past must not survive, or the
				// sweep's expiry branch re-marks the reopened ask as expired within a minute. A future expiry is kept.
				if cur.ExpiresAt != nil && cur.ExpiresAt.Before(at) {
					cur.ExpiresAt = nil
				}
			}
			cur.projectCompletion(nil, "", "", "")
			cur.SomedayUntil = nil // reopened: the owner is on it again, not putting it off (#10226)
		}
	}
	if e.SetDue {
		cur.DueAt, cur.DueDate = e.DueAt, e.DueDate
	}
	if e.SetRemind && !sameMoment(cur.RemindAt, e.RemindAt) {
		cur.RemindAt, cur.RemindedAt = e.RemindAt, nil
	}
	if e.Priority != nil {
		cur.Priority = *e.Priority
	}
	if e.OwnerPriorityOverride != nil {
		cur.OwnerPriorityOverride = *e.OwnerPriorityOverride
	}
	if e.Project != nil {
		cur.Project = *e.Project
	}
	if e.Origin != nil {
		cur.Origin = *e.Origin
	}
	if e.PartOf != nil {
		cur.PartOf = *e.PartOf
	}
	if e.After != nil {
		cur.After = nonNilIDs(*e.After)
	}
	if e.RequireAcceptedAfter != nil {
		cur.RequireAcceptedAfter = *e.RequireAcceptedAfter
	}
	if e.SetResponsible {
		if e.Responsible != nil {
			r := *e.Responsible
			cur.Responsible = &r
		} else {
			cur.Responsible = nil
		}
	}
	if e.Audience != nil {
		cur.Audience = *e.Audience
	}
	if e.DirectionID != nil {
		cur.DirectionID, cur.DirectionStored = strings.TrimSpace(*e.DirectionID), true
	}
	if e.ConversationID != nil {
		cur.ConversationID = strings.TrimSpace(*e.ConversationID)
	}
	if e.WaitingKind != nil {
		cur.WaitingKind = strings.TrimSpace(*e.WaitingKind)
		if cur.WaitingKind == "" && e.WaitingOn == nil {
			cur.WaitingOn = ""
		}
	}
	if e.WaitingOn != nil {
		cur.WaitingOn = strings.TrimSpace(*e.WaitingOn)
	}
	if e.ItemType != nil {
		cur.ItemType = strings.TrimSpace(*e.ItemType)
	}
	cur.UpdatedAt = at
}

// nonNilIDs is ids as the after_ids column takes them: pgx sends a nil slice as NULL, which the column refuses.
func nonNilIDs(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

func sameMoment(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

// EditTodo makes edit e to todo id at updatedAt (TodoEdit.Apply) and returns the row as it is now; ErrTodoNotFound when
// it is not there.
func (d *DB) EditTodo(ctx context.Context, id string, e TodoEdit, updatedAt time.Time) (*TodoRow, error) {
	var row *TodoRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		var err error
		row, err = EditTodoTx(ctx, tx, id, e, updatedAt, d.todoState)
		return err
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}

// EditTodoTx makes the ordinary to-do edit in a caller's transaction.
func EditTodoTx(ctx context.Context, tx pgx.Tx, id string, e TodoEdit, updatedAt time.Time, machine TodoStateMachine) (*TodoRow, error) {
	return editTodoTx(ctx, tx, id, e, updatedAt, machine, nil)
}

// editTodoTx is EditTodoTx with the integration's hooks (EditTodoWith, project_todos.go): hooks.Before runs after the
// appointment lock and the parent row FOR UPDATE, before any business write; hooks.After runs once, after the last
// business write of whichever exit is taken. nil hooks is EditTodoTx exactly.
func editTodoTx(ctx context.Context, tx pgx.Tx, id string, e TodoEdit, updatedAt time.Time, machine TodoStateMachine, hooks *TodoEditHooks) (*TodoRow, error) {
	if e.Audience != nil {
		if err := ValidateTodoAudience(*e.Audience); err != nil {
			return nil, err
		}
	}
	if e.ItemType != nil {
		if err := ValidateTodoItemType(strings.TrimSpace(*e.ItemType)); err != nil {
			return nil, err
		}
	}
	if e.WaitingKind != nil {
		if err := ValidateTodoWaitingKind(strings.TrimSpace(*e.WaitingKind)); err != nil {
			return nil, err
		}
	}
	if e.WaitingOn != nil && utf8.RuneCountInString(strings.TrimSpace(*e.WaitingOn)) > MaxTodoWaitingOnLen {
		return nil, ErrTodoWaitingOnTooLong
	}
	linked, err := lockTodoAppointmentTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	cur, err := getTodo(ctx, tx, id, true)
	if err != nil {
		return nil, err
	}
	if err := checkAppointment(ctx, cur); err != nil {
		return nil, err
	}
	// The caller may still hold the creation time in nanoseconds. Match pgx's
	// timestamptz encoding only here, against the locked PostgreSQL row.
	if e.ExpectedUpdatedAt != nil {
		expected := e.ExpectedUpdatedAt.Truncate(time.Microsecond)
		e.ExpectedUpdatedAt = &expected
	}
	if err := e.CheckRevision(cur.UpdatedAt); err != nil {
		return nil, err
	}
	if err := CheckExpectedVersion(e.ExpectedVersion, cur.StateRevision); err != nil {
		return nil, err
	}
	if cur.Kind == KindConcern && cur.DoneAt == nil && e.Done != nil && *e.Done {
		return nil, ErrConcernUnreported // only ReportConcern closes it
	}
	if hooks != nil && hooks.Before != nil {
		if err := hooks.Before(ctx, tx, cur); err != nil {
			return nil, err
		}
	}
	reopening := e.Done != nil && !*e.Done && (cur.DoneAt != nil || e.RestartWorkAt != nil)
	e.Apply(cur, updatedAt)
	if err := ValidateTodoWaiting(cur.WaitingKind, cur.WaitingOn); err != nil {
		return nil, err
	}
	resp, err := responsibleParam(cur.Responsible)
	if err != nil {
		return nil, err
	}
	if e.Done != nil {
		if err := writeTodoDoneEdit(ctx, tx, cur, *e.Done, reopening, machine, e.ExpectedRun); err != nil {
			return nil, err
		}
	}
	err = tx.QueryRow(ctx, `UPDATE `+todosTable+` SET title = $2, notes = $3, updated_at = $4,
		due_at = $5, due_date = $6, remind_at = $7, reminded_at = $8,
		priority = $9, owner_priority_override = $10, project = $11, origin = $12, part_of = $13, after_ids = $14, inbox_item = $15,
		require_accepted_after = $16, responsible = $17, audience = $18, direction_id = $19, item_type = $20,
		direction_stored = direction_stored OR $21, quiet = $22,
		conversation_id = $23, waiting_kind = $24, waiting_on = $25,
		review_at = $26, expires_at = $27, review_interval_sec = $28, lifecycle_state = $29,
		last_reviewed_at = $30, review_count = $31,
		state_revision = state_revision + CASE WHEN $32 THEN 0 ELSE 1 END
		WHERE id = $1 RETURNING state_revision`,
		cur.ID, cur.Title, cur.Notes, cur.UpdatedAt, cur.DueAt, cur.DueDate, cur.RemindAt, cur.RemindedAt,
		cur.Priority, cur.OwnerPriorityOverride, cur.Project, cur.Origin, cur.PartOf, nonNilIDs(cur.After), cur.InboxItem,
		cur.RequireAcceptedAfter, resp, cur.Audience, cur.DirectionID, nullableItemType(cur.ItemType), e.DirectionID != nil, cur.Quiet,
		cur.ConversationID, cur.WaitingKind, cur.WaitingOn,
		cur.ReviewAt, cur.ExpiresAt, cur.ReviewIntervalSec, cur.LifecycleState, cur.LastReviewedAt, cur.ReviewCount,
		e.Done != nil).Scan(&cur.StateRevision)
	if err != nil {
		return nil, err
	}
	if err := trackTodoWriteTx(ctx, tx, id); err != nil {
		return nil, err
	}
	if e.PartOf != nil || e.ItemType != nil || e.Origin != nil || e.Done != nil || e.After != nil || e.WaitingKind != nil {
		if err := projectMatterTx(ctx, tx, *cur, false); err != nil {
			return nil, err
		}
	}
	if cur.DoneAt != nil && e.Done != nil && *e.Done && e.CloseGuard != nil {
		if err := e.CloseGuard(); err != nil {
			return nil, err
		}
	}
	if e.PersonalFields != nil {
		if err := upsertPersonalTodoFieldsTx(ctx, tx, id, *e.PersonalFields); err != nil {
			return nil, err
		}
	}
	var exit error
	switch {
	case linked && (cur.ItemType != ItemTypePersonal || cur.Origin != ""):
		exit = cancelTodoAppointmentTx(ctx, tx, id)
	case linked:
		exit = syncTodoAppointmentTx(ctx, tx, cur)
	}
	if exit != nil {
		return cur, exit
	}
	if hooks != nil && hooks.After != nil { // the three exits' last business write is behind
		if err := hooks.After(ctx, tx, cur); err != nil {
			return cur, err
		}
	}
	if e.OnPersonalFields != nil {
		fields, ok, err := personalTodoDetailsTx(ctx, tx, id)
		if err != nil {
			return cur, err
		}
		e.OnPersonalFields(fields, ok)
	}
	return cur, nil
}

func writeTodoDoneEdit(ctx context.Context, tx pgx.Tx, row *TodoRow, done, reopening bool, machine TodoStateMachine, expectedRun *TodoRun) error {
	edit, err := readTodoStateEdit(ctx, tx, row.ID, machine)
	if err != nil {
		return err
	}
	if err := edit.checkRun(expectedRun); err != nil {
		return err
	}
	var change TodoStateRecord
	resetUserCheck := reopening && edit.row.SupervisionState == "user_check"
	if done {
		if !edit.completed() {
			change.Lifecycle, change.CloseReason = "closed", "user_done"
		}
	} else {
		if edit.record.Lifecycle != "open" {
			change.Lifecycle = "open"
		}
		if edit.record.ExecutionState == "start_failed" {
			change.ExecutionState = "idle"
		}
		if resetUserCheck {
			change.ExecutionState = "running"
		}
	}
	if err := edit.write(ctx, tx, change, "", TodoStateProjection{Todo: legacyTodo(row), resetUserCheck: resetUserCheck}); err != nil {
		return err
	}
	row.StateRevision = edit.row.revision
	return nil
}

// SeeTodo sets or undoes the owner's acknowledgement. Seen does not change updated_at.
func (d *DB) SeeTodo(ctx context.Context, id string, at *time.Time) (row *TodoRow, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		cur.SeenAt = at
		cur.AutoSeenUndone = cur.AutoSeenUndone || at == nil
		if err := writeTodoSeen(ctx, tx, cur, edit); err != nil {
			return err
		}
		row = cur
		return nil
	})
	return row, err
}

// AutoSeeTodo marks the specified completion round seen unless the owner undid it.
// A reopen, a different completion, or Undo makes the conditional write a no-op.
func (d *DB) AutoSeeTodo(ctx context.Context, id string, doneAt time.Time, reopenedAt *time.Time, at time.Time) (row *TodoRow, updated bool, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if cur.AutoSeenUndone || !sameMoment(cur.DoneAt, &doneAt) || !sameMoment(cur.ReopenedAt, reopenedAt) {
			return nil
		}
		cur.SeenAt = &at
		if err := writeTodoSeen(ctx, tx, cur, edit); err != nil {
			return err
		}
		row = cur
		return nil
	})
	return row, row != nil && err == nil, err
}

func writeTodoSeen(ctx context.Context, tx pgx.Tx, row *TodoRow, edit todoStateEdit) error {
	var change TodoStateRecord
	seen := row.DoneAt != nil && row.SeenAt != nil && !row.SeenAt.Before(*row.DoneAt)
	switch {
	case edit.record.Lifecycle == "delivered" && seen:
		change.Lifecycle, change.CloseReason = "closed", "accepted"
	case edit.record.CloseReason == "accepted" && !seen:
		change.Lifecycle = "delivered"
	}
	if err := edit.write(ctx, tx, change, "", TodoStateProjection{Todo: legacyTodo(row)}); err != nil {
		return err
	}
	row.StateRevision = edit.row.revision
	return nil
}

// RestoreTodo records that the owner brought todo id back from Inactive at at (#10226). Like SeeTodo it is not an edit:
// updated_at stays; restored_at is activity for the to-do's status only.
func (d *DB) RestoreTodo(ctx context.Context, id string, at time.Time) (*TodoRow, error) {
	var r TodoRow
	err := d.pool.QueryRow(ctx, `UPDATE `+todosTable+` SET restored_at = $2, state_revision = state_revision + 1 WHERE id = $1 RETURNING `+todoColumns, id, at).
		Scan(todoDest(&r)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrTodoNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// SetTodoSomeday puts todo id off to Someday until until (SomedayNoDate: no date), or with nil takes it out of Someday
// (#10226). Only an open to-do is put off: ErrTodoCompleted when it is closed, though not for a failed start, which
// waits on the owner to retry or close it. Taking it out applies to any. Not an edit: updated_at stays.
func (d *DB) SetTodoSomeday(ctx context.Context, id string, until *time.Time) (row *TodoRow, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		var change TodoStateRecord
		if until != nil && edit.completed() {
			return ErrTodoCompleted
		}
		active := until != nil && until.After(time.Now())
		switch {
		case active && edit.record.Lifecycle == "open":
			change.Lifecycle = "someday"
		case !active && edit.record.Lifecycle == "someday":
			change.Lifecycle = "open"
		}
		if active && edit.record.ExecutionState == "queued" {
			change.ExecutionState = "idle" // a put-off start is cancelled: it must not read queued while in Someday
		}
		cur.SomedayUntil = until
		setOwnerOverride := until != nil && cur.OwnerRequested && !cur.OwnerPriorityOverride
		if setOwnerOverride {
			cur.OwnerPriorityOverride = true
		}
		if err := edit.write(ctx, tx, change, "", TodoStateProjection{Todo: legacyTodo(cur)}); err != nil {
			return err
		}
		cur.StateRevision = edit.row.revision
		// Write the flag after the state write: a separate UPDATE before WriteTodoStateTx changes the row xmin and
		// trips its optimistic lockTodoState check (ErrTodoStateConflict, #27974).
		if setOwnerOverride {
			if _, err := tx.Exec(ctx, `UPDATE `+todosTable+` SET owner_priority_override = true WHERE id = $1`, id); err != nil {
				return err
			}
		}
		if active {
			if err := clearTodoQueuedPlansTx(ctx, tx, id); err != nil {
				return err
			}
		}
		row = cur
		return nil
	})
	return row, err
}

// clearTodoQueuedPlansTx removes a to-do's queued start from its started task plans in the same transaction as
// the state change: the plan queue and the to-do change together or not at all (#39660). The affected plans are
// locked in id order before they are read and rewritten, so a sibling task another transaction edits and commits
// while this one waits on the row lock is kept rather than overwritten by a stale snapshot.
func clearTodoQueuedPlansTx(ctx context.Context, tx pgx.Tx, todoID string) error {
	rows, err := tx.Query(ctx, `SELECT id FROM task_plans
		WHERE state = 'started' AND has_queue IS NOT FALSE AND jsonb_typeof(tasks) = 'array'
		  AND tasks @> jsonb_build_array(jsonb_build_object('todo_id', $1::text))
		  AND jsonb_path_exists(tasks, '$[*] ? (@.todo_id == $id && @.queue.type() == "object")', jsonb_build_object('id', $1::text))
		ORDER BY id FOR UPDATE`, todoID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE task_plans p SET tasks = next.tasks,
			has_queue = COALESCE(jsonb_path_exists(next.tasks, '$[*].queue ? (@.type() == "object")'), false),
			updated_at = clock_timestamp()
		FROM (
			SELECT p2.id, jsonb_agg(CASE WHEN e->>'todo_id' = $1 AND jsonb_typeof(e->'queue') = 'object' THEN e - 'queue' ELSE e END ORDER BY o) AS tasks
			FROM task_plans p2
			JOIN LATERAL jsonb_array_elements(p2.tasks) WITH ORDINALITY AS a(e, o) ON true
			WHERE p2.id = ANY($2::text[])
			GROUP BY p2.id
		) next WHERE p.id = next.id`, todoID, ids)
	return err
}

// ClaimTodoReminder marks todo id reminded at now, but only while its reminder is still the one at remindAt, not yet
// pushed and the todo not done: true when this call claimed it (the caller pushes it), false when it is gone, done,
// moved or already claimed. Claimed before the push, so a push is never made twice (a lost one is not retried).
func (d *DB) ClaimTodoReminder(ctx context.Context, id string, remindAt, now time.Time) (bool, error) {
	tag, err := d.pool.Exec(ctx, `UPDATE `+todosTable+` SET reminded_at = $3
		WHERE id = $1 AND remind_at = $2 AND reminded_at IS NULL AND done_at IS NULL`, id, remindAt, now)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RetitleTodo replaces a todo's title with to only while it is still from: an automatic title (#2775) never writes
// over one the user gave meanwhile. False (and no error) when the title had changed or the todo is gone.
func (d *DB) RetitleTodo(ctx context.Context, id, from, to string, at time.Time) (*TodoRow, bool, error) {
	var r TodoRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		linked, err := lockTodoAppointmentTx(ctx, tx, id)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `UPDATE `+todosTable+` SET title = $3, updated_at = $4, state_revision = state_revision + 1 WHERE id = $1 AND title = $2
			RETURNING `+todoColumns, id, from, to, at).Scan(todoDest(&r)...)
		if err == nil {
			err = trackTodoWriteTx(ctx, tx, id)
		}
		if err != nil || !linked {
			return err
		}
		return syncTodoAppointmentTx(ctx, tx, &r)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &r, true, nil
}

// ErrStartAttemptSuperseded reports that the persisted plan task moved to another attempt before settlement.
var ErrStartAttemptSuperseded = errors.New("start attempt superseded")

type planTaskSettlement struct {
	planID     string
	index      int
	attemptKey string
}

// FailTodo records a launch failure. Concerns keep their own lifecycle and can only close with a report.
func (d *DB) FailTodo(ctx context.Context, id, startError string, at time.Time, runs ...*TodoRun) (row *TodoRow, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		row, err = d.failTodoTx(ctx, tx, id, startError, at, nil, runs...)
		return err
	})
	return row, err
}

// FailTodoWithoutRound records a launch failure for a to-do on which no agent round ever ran (such as an adoption
// whose initial send was refused and whose delete also failed), atomically releasing/dismissing its todo_agents links
// with startError so restart recovery never treats the task as having a prior round or re-attaches session ownership.
func (d *DB) FailTodoWithoutRound(ctx context.Context, id, startError string, at time.Time, runs ...*TodoRun) (row *TodoRow, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		row, err = d.failTodoTx(ctx, tx, id, startError, at, nil, runs...)
		if err != nil || row == nil || row.Kind == KindConcern {
			return err
		}
		atUTC := at.UTC().Truncate(time.Microsecond)
		_, err = tx.Exec(ctx, `UPDATE todo_agents
			SET released_at = COALESCE(released_at, $2),
				dismissed_at = COALESCE(dismissed_at, $2),
				start_error = CASE WHEN start_error = '' THEN $3 ELSE start_error END
			WHERE todo_id = $1 AND (released_at IS NULL OR dismissed_at IS NULL)`,
			id, atUTC, startError)
		return err
	})
	return row, err
}

// FailTodoForPlanTask verifies the persisted plan task attempt key and fails the to-do in one transaction.
func (d *DB) FailTodoForPlanTask(ctx context.Context, id, startError string, at time.Time, planID string, index int, attemptKey string, runs ...*TodoRun) (row *TodoRow, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		row, err = d.failTodoTx(ctx, tx, id, startError, at, &planTaskSettlement{planID: planID, index: index, attemptKey: attemptKey}, runs...)
		return err
	})
	// A concurrent link won. Commit its queue cleanup before suppressing the failure.
	if err == nil && row == nil {
		return nil, ErrStartAttemptSuperseded
	}
	return row, err
}

type planClaimCheckKey struct{}

type planClaimCheck struct {
	matches func(json.RawMessage) bool
	machine string
	since   time.Time
}

// WithPlanClaimCheck adds a pure comparison against the locked plan task.
// A retry can acquire a different queue claim within the same to-do run.
func WithPlanClaimCheck(ctx context.Context, machine string, since time.Time, check func(json.RawMessage) bool) context.Context {
	return context.WithValue(ctx, planClaimCheckKey{}, planClaimCheck{check, machine, since})
}

func checkPlanTaskSettlementTx(ctx context.Context, tx pgx.Tx, planID string, index int, todoID, attemptKey string, run *TodoRun) (bool, error) {
	if planID == "" {
		return false, nil
	}
	claim, _ := ctx.Value(planClaimCheckKey{}).(planClaimCheck)
	check := claim.matches
	var state string
	var raw json.RawMessage
	err := tx.QueryRow(ctx, `SELECT state, tasks->$2::integer FROM task_plans WHERE id = $1 FOR UPDATE`, planID, index).Scan(&state, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		// A missing plan supersedes only a keyed attempt (startAttemptSuperseded): an unkeyed start has no newer
		// attempt that could settle its to-do, so its definite failure or its link must still land.
		if attemptKey == "" && check == nil {
			return false, nil
		}
		return false, ErrStartAttemptSuperseded
	}
	if err != nil {
		return false, err
	}
	if err := checkPlanTaskSettlementRaw(state, index, raw, todoID, attemptKey, run); err != nil {
		return false, err
	}
	if check != nil && !check(raw) {
		return false, ErrStartAttemptSuperseded
	}
	return true, nil
}

// rebindPlanTaskRunTx persists the advanced TodoRun on the already-locked started plan task in the
// same transaction as start_failed -> running recovery so follow-up settlement guards stay aligned.
func rebindPlanTaskRunTx(ctx context.Context, tx pgx.Tx, planID string, index int, todoID string, run TodoRun) error {
	raw, err := json.Marshal(run)
	if err != nil {
		return err
	}
	// Only the verified admission operation can retire its interruption markers.
	var clear []string
	if claim, ok := ctx.Value(planClaimCheckKey{}).(planClaimCheck); ok && claim.machine != "" {
		clear = []string{"queue", "start_op_id", "dispatch_action_key", "error", "error_code", "error_args", "retry_with"}
	}
	tag, err := tx.Exec(ctx, `WITH updated AS (
		SELECT id, jsonb_set(tasks, ARRAY[$2::integer::text],
			((tasks->$2::integer) - COALESCE($5::text[], ARRAY[]::text[])) || jsonb_build_object('todo_run', $3::jsonb)) AS tasks
		FROM task_plans WHERE id = $1 AND state = 'started' AND tasks->$2::integer->>'todo_id' = $4
	)
	UPDATE task_plans p SET tasks = updated.tasks,
		has_queue = jsonb_path_exists(updated.tasks, '$[*].queue ? (@.type() == "object")'),
		updated_at = clock_timestamp() FROM updated WHERE p.id = updated.id`,
		planID, index, raw, todoID, clear)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrStartAttemptSuperseded
	}
	return nil
}

// settleRecoveredTodoPlansTx aligns started task plans referencing todoID at priorRun in the same
// transaction as delayed creation-id start_failed -> running recovery. Matching entries rebind to
// committedRun and drop stale launch-attempt, queue, and error fields so a late RPC return or
// queue sweep never observes a run/attempt mismatch.
func settleRecoveredTodoPlansTx(ctx context.Context, tx pgx.Tx, todoID string, priorRun, committedRun TodoRun) error {
	priorRaw, err := json.Marshal(priorRun)
	if err != nil {
		return err
	}
	nextRaw, err := json.Marshal(committedRun)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT id FROM task_plans
		WHERE state = 'started' AND jsonb_typeof(tasks) = 'array'
		  AND tasks @> jsonb_build_array(jsonb_build_object('todo_id', $1::text))
		ORDER BY id FOR UPDATE`, todoID)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE task_plans p SET tasks = next.tasks,
			has_queue = COALESCE(jsonb_path_exists(next.tasks, '$[*].queue ? (@.type() == "object")'), false),
			updated_at = clock_timestamp()
		FROM (
			SELECT p2.id, jsonb_agg(
				CASE
					WHEN e->>'todo_id' = $1 AND e->'todo_run' = $2::jsonb THEN
						(e - ARRAY['queue','start_attempt','start_op_id','dispatch_action_key','error','error_code','error_args','retry_with','workspace_error'])
						|| jsonb_build_object('todo_run', $3::jsonb)
					ELSE e
				END ORDER BY o
			) AS tasks
			FROM task_plans p2
			JOIN LATERAL jsonb_array_elements(p2.tasks) WITH ORDINALITY AS a(e, o) ON true
			WHERE p2.id = ANY($4::text[])
			GROUP BY p2.id
		) next WHERE p.id = next.id AND p.tasks IS DISTINCT FROM next.tasks`,
		todoID, priorRaw, nextRaw, ids)
	return err
}

func checkPlanTaskSettlementRaw(state string, index int, raw json.RawMessage, todoID, attemptKey string, run *TodoRun) error {
	if state != "started" || index < 0 || len(raw) == 0 {
		return ErrStartAttemptSuperseded
	}
	var pt struct {
		TodoID       string   `json:"todo_id"`
		Run          *TodoRun `json:"todo_run,omitempty"`
		StartAttempt *struct {
			Key string `json:"idempotency_key"`
		} `json:"start_attempt,omitempty"`
	}
	if err := json.Unmarshal(raw, &pt); err != nil {
		return err
	}
	ptKey := ""
	if pt.StartAttempt != nil {
		ptKey = pt.StartAttempt.Key
	}
	if pt.TodoID != todoID || (pt.Run != nil && (run == nil || *pt.Run != *run)) || ptKey != attemptKey {
		return ErrStartAttemptSuperseded
	}
	return nil
}

func (d *DB) failTodoTx(ctx context.Context, tx pgx.Tx, id, startError string, at time.Time, settlement *planTaskSettlement, runs ...*TodoRun) (*TodoRow, error) {
	// Lock todos before task_plans so settlement matches CompareTaskQueue and ClaimUnstartedTaskQueue.
	cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
	if err != nil {
		return nil, err
	}
	var run *TodoRun
	if len(runs) > 0 {
		run = runs[0]
		if err := edit.checkRun(run); err != nil {
			return nil, err
		}
	}
	if settlement != nil {
		if _, err := checkPlanTaskSettlementTx(ctx, tx, settlement.planID, settlement.index, id, settlement.attemptKey, run); err != nil {
			return nil, err
		}
		// The link transaction takes the same todo lock. A plan snapshot alone
		// cannot distinguish a running launch from one awaiting its reply.
		claim, _ := ctx.Value(planClaimCheckKey{}).(planClaimCheck)
		if claim.machine != "" && edit.record.ExecutionState == "running" {
			var linked bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todo_agents
				WHERE todo_id = $1 AND machine_id = $2 AND linked_at >= $3
				AND released_at IS NULL AND dismissed_at IS NULL AND start_error = '')`,
				id, claim.machine, claim.since.UTC().Truncate(time.Microsecond)).Scan(&linked); err != nil {
				return nil, err
			}
			if linked {
				return nil, rebindPlanTaskRunTx(ctx, tx, settlement.planID, settlement.index, id, edit.run())
			}
		}
	}
	if edit.completed() {
		return nil, ErrTodoCompleted
	}
	if cur.Kind != KindConcern {
		cur.ProjectStartFailure(startError, at.Truncate(time.Microsecond))
		change := TodoStateRecord{ExecutionState: "start_failed"}
		if edit.record.Lifecycle == "someday" {
			change.Lifecycle = "open"
		}
		// The failure answers no question: name the one the to-do waits on, if any, so the write may leave it.
		if err := edit.write(ctx, tx, change, edit.record.AskID, TodoStateProjection{Todo: legacyTodo(cur)}); err != nil {
			return nil, err
		}
		cur.StateRevision = edit.row.revision
		if err := syncTodoAppointmentTx(ctx, tx, cur); err != nil {
			return nil, err
		}
	}
	return cur, nil
}

// EndExternalWait drops a wait on something outside Persona that was recorded before the to-do was dispatched, and
// reports whether there was one. Left in place, it would park the to-do again while its Agent starts.
func (r *TodoRow) EndExternalWait() bool {
	if r.WaitingKind != WaitingKindExternal {
		return false
	}
	r.WaitingKind, r.WaitingOn = "", ""
	return true
}

// endExternalWaitTx is EndExternalWait on the stored row, in the transaction that dispatches the to-do. It follows the
// state write, whose guard holds the row's version. counted: that write already advanced the revision for this dispatch.
func endExternalWaitTx(ctx context.Context, tx pgx.Tx, cur *TodoRow, counted bool) error {
	if !cur.EndExternalWait() {
		return nil
	}
	if err := tx.QueryRow(ctx, `UPDATE `+todosTable+` SET waiting_kind = '', waiting_on = '',
		state_revision = state_revision + CASE WHEN $2 THEN 0 ELSE 1 END
		WHERE id = $1 RETURNING state_revision`, cur.ID, counted).Scan(&cur.StateRevision); err != nil {
		return err
	}
	return projectMatterTx(ctx, tx, *cur, false)
}

// ProjectStartFailure supplies the v1 timestamp for a failed launch.
func (r *TodoRow) ProjectStartFailure(reason string, at time.Time) {
	done := r.DoneAt
	if done == nil {
		done = &at
	}
	r.projectCompletion(done, "", "", reason)
	r.UpdatedAt = at
	r.StateRevision++
}

// ClearStartFailure clears the v1 failed-start completion fields when a failed start is resolved without closing.
func (r *TodoRow) ClearStartFailure(at time.Time) {
	r.projectCompletion(nil, "", "", "")
	r.UpdatedAt = at
}

func (r *TodoRow) projectCompletion(at *time.Time, by, reason, startError string) {
	r.DoneAt, r.DoneBy, r.DoneReason, r.StartError = at, by, reason, startError
}

// RetryTodo clears the v1 failure, ends an older external wait and returns the queued run. A nil row means the failure
// no longer matches.
func (d *DB) RetryTodo(ctx context.Context, id string, at time.Time, failureAt ...time.Time) (row *TodoRow, run *TodoRun, err error) {
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if edit.record.ExecutionState != "start_failed" || len(failureAt) > 0 && !sameMoment(cur.DoneAt, &failureAt[0]) {
			return nil
		}
		var change TodoStateRecord
		if edit.record.Lifecycle == "someday" {
			change.Lifecycle = "open"
		}
		done := false
		TodoEdit{Done: &done}.Apply(cur, at)
		change.ExecutionState = "queued"
		if err := edit.write(ctx, tx, change, "", TodoStateProjection{Todo: legacyTodo(cur), resetUserCheck: edit.row.SupervisionState == "user_check"}); err != nil {
			return err
		}
		cur.StateRevision = edit.row.revision
		queued := edit.run()
		run = &queued
		row = cur
		if err := endExternalWaitTx(ctx, tx, cur, true); err != nil {
			return err
		}
		return syncTodoAppointmentTx(ctx, tx, cur)
	})
	if err != nil {
		return nil, nil, err
	}
	return row, run, nil
}

// TodoProtectionGuard rechecks reconcile protection under AutoDoneTodo's locked parent transaction.
type TodoProtectionGuard func(context.Context, pgx.Tx, TodoRow) error

// TodoProtectionReader supplies only transaction-scoped reads; no same-pool reentry is possible during a close.
type TodoProtectionReader interface {
	ReadTodoReconcileProtectionTx(context.Context, pgx.Tx, string) (assistantwire.ReconcileTodoSnapshot, []TodoBlockerRow, error)
}

// TodoProtectionStore is the production AutoDoneTodo path with its transaction-scoped protection fence.
type TodoProtectionStore interface {
	AutoDoneTodoProtected(context.Context, string, string, time.Time, time.Time, func() error, TodoProtectionGuard, ...*TodoRun) (*TodoRow, bool, error)
}

// TodoAutoDoneStore is the existing automatic-close method used by the root.
type TodoAutoDoneStore interface {
	AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*TodoRun) (*TodoRow, bool, error)
}

// AutoDoneTodoWithProtection selects the protected production path without adding dispatch plumbing to the assistant root.
func AutoDoneTodoWithProtection(ctx context.Context, store TodoAutoDoneStore, id, reason string, at, workSince time.Time,
	guard func() error, protectionGuard TodoProtectionGuard, runs ...*TodoRun) (*TodoRow, bool, error) {
	if protectionGuard == nil {
		return store.AutoDoneTodo(ctx, id, reason, at, workSince, guard, runs...)
	}
	protected, ok := store.(TodoProtectionStore)
	if !ok {
		return nil, false, errors.New("todo store lacks reconcile protection fence")
	}
	return protected.AutoDoneTodoProtected(ctx, id, reason, at, workSince, guard, protectionGuard, runs...)
}

// AutoDoneTodo delivers a task while the judged work still belongs to the open round. A final guard can roll back
// activity arriving during the write.
func (d *DB) AutoDoneTodo(ctx context.Context, id, reason string, at, workSince time.Time, guard func() error, runs ...*TodoRun) (row *TodoRow, closed bool, err error) {
	return d.AutoDoneTodoProtected(ctx, id, reason, at, workSince, guard, nil, runs...)
}

// AutoDoneTodoProtected adds a transaction-scoped dynamic-protection guard after the parent row lock.
func (d *DB) AutoDoneTodoProtected(ctx context.Context, id, reason string, at, workSince time.Time, guard func() error, protectionGuard TodoProtectionGuard, runs ...*TodoRun) (row *TodoRow, closed bool, err error) {
	err = d.TransactionContext(ctx, func(ctx context.Context, tx pgx.Tx) error {
		cur, edit, err := lockTodoStateEdit(ctx, tx, id, d.todoState)
		if err != nil {
			return err
		}
		if len(runs) > 0 {
			if err := edit.checkRun(runs[0]); err != nil {
				return err
			}
		}
		if edit.completed() || cur.StartError != "" || cur.Kind == KindConcern ||
			cur.ReopenedAt != nil && !cur.ReopenedAt.Before(workSince) {
			return nil
		}
		if protectionGuard != nil {
			if err := protectionGuard(ctx, tx, *cur); err != nil {
				return err
			}
		}
		if err := writeTodoCompletion(ctx, tx, cur, edit, DoneByAuto, reason, at, nil); err != nil {
			return err
		}
		if guard != nil {
			if err := guard(); err != nil {
				return err
			}
		}
		row = cur
		return nil
	})
	return row, row != nil && err == nil, err
}

func writeTodoCompletion(ctx context.Context, tx pgx.Tx, cur *TodoRow, edit todoStateEdit, by, reason string, at time.Time, ledger *TodoSupervisionRow) error {
	var change TodoStateRecord
	switch by {
	case DoneByCancelled:
		change.Lifecycle = "cancelled"
	case DoneByReported:
		change.Lifecycle, change.CloseReason = "closed", "concern_reported"
	default:
		change.Lifecycle = "delivered"
		if cur.SeenAt != nil && !cur.SeenAt.Before(at.Truncate(time.Microsecond)) {
			change.Lifecycle, change.CloseReason = "closed", "accepted"
		}
	}
	at = at.Truncate(time.Microsecond)
	cur.projectCompletion(&at, by, reason, "")
	cur.UpdatedAt = at
	if err := edit.write(ctx, tx, change, "", TodoStateProjection{Todo: legacyTodo(cur), Supervision: ledger}); err != nil {
		return err
	}
	cur.StateRevision = edit.row.revision
	return syncTodoAppointmentTx(ctx, tx, cur)
}

// CancelTodo transitions a to-do directly into the FSM cancelled lifecycle state with an optional reason and
// expected_version optimistic concurrency guard (#39867). Concerns still close only via ReportConcern.
func (d *DB) CancelTodo(ctx context.Context, id, reason string, expectedVersion *int64, updatedAt time.Time) (*TodoRow, error) {
	return d.CancelTodoGuarded(ctx, id, reason, expectedVersion, updatedAt, nil)
}

// CancelTodoGuarded cancels id inside a transaction and runs guard after locking the todo row and checking
// expectedVersion and concern state, passing the locked row, its live supervision row, and its live decisions.
func (d *DB) CancelTodoGuarded(ctx context.Context, id, reason string, expectedVersion *int64, updatedAt time.Time, guard func(ctx context.Context, cur TodoRow, sup *TodoSupervisionRow, decisions []TodoDecisionRow) error) (*TodoRow, error) {
	var row *TodoRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		var err error
		row, err = CancelTodoTxGuarded(ctx, tx, id, reason, expectedVersion, updatedAt, d.todoState, guard)
		return err
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}

// CancelTodoTx performs a guarded FSM cancellation inside the caller's transaction.
func CancelTodoTx(ctx context.Context, tx pgx.Tx, id, reason string, expectedVersion *int64, updatedAt time.Time, machine TodoStateMachine) (*TodoRow, error) {
	return CancelTodoTxGuarded(ctx, tx, id, reason, expectedVersion, updatedAt, machine, nil)
}

// CancelTodoTxGuarded performs a guarded FSM cancellation inside tx, invoking guard after the row lock and CAS check.
func CancelTodoTxGuarded(ctx context.Context, tx pgx.Tx, id, reason string, expectedVersion *int64, updatedAt time.Time, machine TodoStateMachine, guard func(ctx context.Context, cur TodoRow, sup *TodoSupervisionRow, decisions []TodoDecisionRow) error) (*TodoRow, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxTodoWaitingOnLen {
		return nil, assistantwire.ErrTodoCancelReasonTooLong
	}
	linked, err := lockTodoAppointmentTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	cur, err := getTodo(ctx, tx, id, true)
	if err != nil {
		return nil, err
	}
	if err := checkAppointment(ctx, cur); err != nil {
		return nil, err
	}
	if err := CheckExpectedVersion(expectedVersion, cur.StateRevision); err != nil {
		return nil, err
	}
	if cur.Kind == KindConcern && cur.DoneAt == nil {
		return nil, ErrConcernUnreported
	}
	edit, err := readTodoStateEdit(ctx, tx, id, machine)
	if err != nil {
		return nil, err
	}
	if guard != nil {
		supRow, hasSup, supXmin, err := getTodoSupervisionLockedTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		if supXmin != edit.row.supervisionVersion {
			return nil, ErrTodoStateConflict
		}
		decisions, err := ListTodoDecisionsTx(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		var sup *TodoSupervisionRow
		if hasSup {
			sup = &supRow
		}
		if err := guard(ctx, *cur, sup, decisions); err != nil {
			return nil, err
		}
	}
	if err := writeTodoCompletion(ctx, tx, cur, edit, DoneByCancelled, reason, updatedAt, nil); err != nil {
		return nil, err
	}
	if err := projectMatterTx(ctx, tx, *cur, false); err != nil {
		return nil, err
	}
	if linked {
		return cur, cancelTodoAppointmentTx(ctx, tx, id)
	}
	return cur, nil
}

// SetTodoCoveredBy records the forward "covered by another running task" relation (#31238). An empty target clears it.
// It only updates the relation column and timestamp; it never closes or topology-merges the source, unlike
// ProjectMerged. The caller validates the target and the feature gate.
func (d *DB) SetTodoCoveredBy(ctx context.Context, id, target string, at time.Time) (*TodoRow, error) {
	return d.SetTodoCoveredByGuarded(ctx, id, target, at, "", false)
}

// SetTodoCoveredByGuarded is SetTodoCoveredBy with the same in-transaction scope fingerprint and active-agent
// re-check used by ReviewTodo, so a target that drifted after the assistant precheck cannot absorb the edge.
func (d *DB) SetTodoCoveredByGuarded(ctx context.Context, id, target string, at time.Time, fingerprint string, requireActiveAgent bool) (*TodoRow, error) {
	at = at.UTC()
	id = strings.TrimSpace(id)
	target = strings.TrimSpace(target)
	var row TodoRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if target != "" {
			if target == id {
				return fmt.Errorf("%w: task %q cannot cover itself", ErrTodoCoveredByInvalid, target)
			}
			coveredTarget, err := lockReviewTodos(ctx, tx, id, target)
			if err != nil {
				return err
			}
			if err := reviewCoveredByTargetError(coveredTarget, target); err != nil {
				return err
			}
			if err := checkCoveredByScopeTx(ctx, tx, coveredTarget, &CoveredByScopeGuard{
				Fingerprint: fingerprint, RequireActiveAgent: requireActiveAgent,
			}); err != nil {
				return err
			}
		} else if _, err := LockTodoTx(ctx, tx, id); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `UPDATE `+todosTable+` SET covered_by = $2, updated_at = $3, state_revision = state_revision + 1 WHERE id = $1 RETURNING `+todoColumns,
			id, target, at).Scan(todoDest(&row)...); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTodoNotFound
			}
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &row, nil
}

// ProjectMerged records the legacy representation of a merged source.
func (r *TodoRow) ProjectMerged(target string, at time.Time) {
	r.projectCompletion(&at, DoneByCancelled, "merged into "+target, "")
	r.UpdatedAt, r.MergedInto = at, target
}

// ProjectCancelled records a direct cancellation in store-less memory mode matching CancelTodoTx (#39867).
func (r *TodoRow) ProjectCancelled(reason string, at time.Time) {
	at = at.UTC().Truncate(time.Microsecond)
	r.projectCompletion(&at, DoneByCancelled, strings.TrimSpace(reason), "")
	r.UpdatedAt = at
	r.StateRevision++
}

// CloseMergedTodoTx records a merged source through the lifecycle machine.
// The legacy projection files it under closed/cancelled without fabricating a review.
func CloseMergedTodoTx(ctx context.Context, tx pgx.Tx, source, target string, at time.Time, machine TodoStateMachine) (*TodoRow, error) {
	row, edit, err := lockTodoStateEdit(ctx, tx, source, machine)
	if err != nil {
		return nil, err
	}
	if edit.completed() {
		return nil, ErrTodoCompleted
	}
	row.ProjectMerged(target, at)
	if err := edit.write(ctx, tx, TodoStateRecord{Lifecycle: "closed", CloseReason: "merged_into"}, "", TodoStateProjection{Todo: legacyTodo(row)}); err != nil {
		return nil, err
	}
	row.StateRevision = edit.row.revision
	_, err = tx.Exec(ctx, `UPDATE `+todosTable+` SET merged_into = $2 WHERE id = $1`, source, target)
	if err != nil {
		return nil, err
	}
	return row, syncTodoAppointmentTx(ctx, tx, row)
}

// DeleteTodo removes a todo and its owned rows. Incoming prerequisite edges keep
// their target_ref, and prior settlements for waiting dependents become invalid.
func (d *DB) DeleteTodo(ctx context.Context, id string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		return d.deleteTodoTx(ctx, tx, id)
	})
}

func (d *DB) deleteTodoTx(ctx context.Context, tx pgx.Tx, id string) error {
	if expected, guarded := ctx.Value(appointmentGuardKey{}).(TodoAppointment); guarded {
		if expected.TodoID != id {
			return ErrAppointmentChanged
		}
		if err := LockAppointmentTx(ctx, tx, expected); err != nil {
			return err
		}
	}
	if err := cancelTodoAppointmentTx(ctx, tx, id); err != nil {
		return err
	}
	// Keep the appointment -> todo -> plan order used by state transitions and
	// queue claims. Lock the row before queue cleanup; deleting it only after
	// locking plans would otherwise form a plan -> todo cycle.
	var lockedID string
	if err := tx.QueryRow(ctx, `SELECT id FROM `+todosTable+` WHERE id = $1 FOR UPDATE`, id).Scan(&lockedID); errors.Is(err, pgx.ErrNoRows) {
		return ErrTodoNotFound
	} else if err != nil {
		return err
	}
	if err := clearTodoQueuedPlansTx(ctx, tx, id); err != nil {
		return err
	}
	if err := d.closeTrackedTodoTx(ctx, tx, id); err != nil {
		return err
	}
	var deleted bool
	err := tx.QueryRow(ctx, `WITH removed AS (DELETE FROM `+todosTable+` WHERE id = $1 RETURNING id, require_accepted_after),
			remembered AS (INSERT INTO deleted_request_gates (id) SELECT id FROM removed WHERE require_accepted_after
				UNION ALL SELECT $2 || id FROM removed ON CONFLICT DO NOTHING)
			SELECT EXISTS (SELECT 1 FROM removed)`, id, UntoldTodo("")).Scan(&deleted)
	if err != nil {
		return err
	}
	if !deleted {
		return ErrTodoNotFound
	}
	_, err = reactivateSatisfiedTodoDoneDependentsTx(ctx, tx, id, nil, time.Now().UTC())
	return err
}

// KeptLinks are the links through a space that its unlink, move or void keeps rather than deletes (#10941: those whose
// directory is in the health space, since they tell the to-do's history as the space's): those to Sessions of the
// space's computer, taken off the space, released and dismissed at At as UnlinkTodoAgent leaves a link, in the same
// transaction as the space's write.
type KeptLinks struct {
	Sessions []string
	At       time.Time
}

// keepTodoAgentsTx keeps todoID's links through via (machineID's space) that keep names, before the links through it
// are deleted, and reports how many rows were transitioned.
func keepTodoAgentsTx(ctx context.Context, tx pgx.Tx, todoID, machineID, via string, keep KeptLinks) (int64, error) {
	if len(keep.Sessions) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `UPDATE todo_agents SET source = 'manual', via = '',
			released_at = COALESCE(released_at, $5), dismissed_at = COALESCE(dismissed_at, $5)
		WHERE todo_id = $1 AND machine_id = $2 AND source = 'space' AND via = $3 AND session_id = ANY($4)`,
		todoID, machineID, via, keep.Sessions, keep.At.UTC())
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// LinkTodoSpace links a project space to a todo.
// If the space is already linked to another todo, that link is removed and its space-sourced agents are removed, but
// for those keep names (KeptLinks).
// Returns the old todo ID if one was unlinked.
func (d *DB) LinkTodoSpace(ctx context.Context, todoID, machineID, space string, linkedAt time.Time, keep KeptLinks) (string, error) {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()

	var oldTodoID string
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// Serialize one space's ownership and lock any affected todos in ID order so concurrent transfers cannot deadlock.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
			jsonb_build_array('todo-space', $1::text, $2::text)::text, 0))`, machineID, space); err != nil {
			return err
		}
		var curTodoID string
		err := tx.QueryRow(ctx, `SELECT todo_id FROM todo_spaces WHERE machine_id = $1 AND space = $2`, machineID, space).Scan(&curTodoID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		lockRows, err := tx.Query(ctx, `SELECT id, done_at FROM `+todosTable+` WHERE id = $1 OR id = $2 ORDER BY id FOR UPDATE`, todoID, curTodoID)
		if err != nil {
			return err
		}
		foundTarget := false
		var targetDoneAt *time.Time
		for lockRows.Next() {
			var id string
			var doneAt *time.Time
			if err := lockRows.Scan(&id, &doneAt); err != nil {
				lockRows.Close()
				return err
			}
			if id == todoID {
				foundTarget, targetDoneAt = true, doneAt
			}
		}
		lockRows.Close()
		if err := lockRows.Err(); err != nil {
			return err
		}
		if !foundTarget {
			return ErrTodoNotFound
		}
		if targetDoneAt != nil {
			return ErrTodoCompleted
		}

		// Check if space was linked to another todo
		curTodoID = ""
		err = tx.QueryRow(ctx, `SELECT todo_id FROM todo_spaces WHERE machine_id = $1 AND space = $2 FOR UPDATE`, machineID, space).Scan(&curTodoID)
		if err == nil {
			if curTodoID != todoID {
				oldTodoID = curTodoID
				if _, err := tx.Exec(ctx, `DELETE FROM todo_spaces WHERE machine_id = $1 AND space = $2`, machineID, space); err != nil {
					return err
				}
				viaKey := machineID + "/" + space
				keptRows, err := keepTodoAgentsTx(ctx, tx, oldTodoID, machineID, viaKey, keep)
				if err != nil {
					return err
				}
				tag, err := tx.Exec(ctx, `DELETE FROM todo_agents WHERE todo_id = $1 AND source = 'space' AND via = $2`, oldTodoID, viaKey)
				if err != nil {
					return err
				}
				if keptRows > 0 || tag.RowsAffected() > 0 {
					if err := d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, oldTodoID, linkedAt); err != nil {
						return err
					}
				} else {
					if _, err := tx.Exec(ctx, `UPDATE `+todosTable+` SET updated_at = $2 WHERE id = $1`, oldTodoID, linkedAt); err != nil {
						return err
					}
				}
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// Insert or update space link
		_, err = tx.Exec(ctx, `INSERT INTO todo_spaces (todo_id, machine_id, space, linked_at)
			VALUES ($1, $2, $3, $4)
			ON CONFLICT (machine_id, space) DO UPDATE SET
				todo_id = $1,
				linked_at = $4`,
			todoID, machineID, space, linkedAt)
		if err != nil {
			return err
		}

		_, err = tx.Exec(ctx, `UPDATE `+todosTable+` SET updated_at = $2 WHERE id = $1`, todoID, linkedAt)
		return err
	})
	if err != nil {
		return "", err
	}
	return oldTodoID, nil
}

// UnlinkTodoSpace removes a space link and physically deletes source=space agents linked via this space, but for those
// keep names (KeptLinks).
func (d *DB) UnlinkTodoSpace(ctx context.Context, todoID, machineID, space string, keep KeptLinks) error {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
			jsonb_build_array('todo-space', $1::text, $2::text)::text, 0))`, machineID, space); err != nil {
			return err
		}
		var exists string
		err := tx.QueryRow(ctx, `SELECT id FROM `+todosTable+` WHERE id = $1 FOR UPDATE`, todoID).Scan(&exists)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrTodoNotFound
		}
		if err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `DELETE FROM todo_spaces WHERE todo_id = $1 AND machine_id = $2 AND space = $3`, todoID, machineID, space)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrTodoNotFound
		}

		viaKey := machineID + "/" + space
		keptRows, err := keepTodoAgentsTx(ctx, tx, todoID, machineID, viaKey, keep)
		if err != nil {
			return err
		}
		delTag, err := tx.Exec(ctx, `DELETE FROM todo_agents WHERE todo_id = $1 AND source = 'space' AND via = $2`, todoID, viaKey)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if keptRows > 0 || delTag.RowsAffected() > 0 {
			return d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, todoID, now)
		}
		_, err = tx.Exec(ctx, `UPDATE `+todosTable+` SET updated_at = $2 WHERE id = $1`, todoID, now)
		return err
	})
}

// RenameTodoSpace migrates todo_spaces and todo_agents via when a space is renamed via hub.
// If newSpace is already linked to another todo (unique constraint conflict), the old space's
// link is voided (deleted) rather than migrating, returning (voided: true, err: nil); its holder's links keep names
// stay (KeptLinks).
func (d *DB) RenameTodoSpace(ctx context.Context, machineID, oldSpace, newSpace string, keep KeptLinks) (bool, error) {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()

	var voided bool
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		// Serialize both space names in sorted order so concurrent Link/Unlink/Rename transactions cannot invert locks.
		first, second := oldSpace, newSpace
		if second < first {
			first, second = second, first
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
			jsonb_build_array('todo-space', $1::text, $2::text)::text, 0))`, machineID, first); err != nil {
			return err
		}
		if second != first {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
				jsonb_build_array('todo-space', $1::text, $2::text)::text, 0))`, machineID, second); err != nil {
				return err
			}
		}
		// Check if newSpace already exists in todo_spaces for this machine.
		var existingTodoID string
		err := tx.QueryRow(ctx, `SELECT todo_id FROM todo_spaces WHERE machine_id = $1 AND space = $2`, machineID, newSpace).Scan(&existingTodoID)
		if err == nil {
			// Conflict: newSpace is already linked to existingTodoID.
			// Void old link to avoid violating unique constraint.
			voided = true
			oldVia := machineID + "/" + oldSpace
			var holder string
			err := tx.QueryRow(ctx, `SELECT todo_id FROM todo_spaces WHERE machine_id = $1 AND space = $2`, machineID, oldSpace).Scan(&holder)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			var keptRows int64
			if holder != "" {
				var locked string
				if err := tx.QueryRow(ctx, `SELECT id FROM `+todosTable+` WHERE id = $1 FOR UPDATE`, holder).Scan(&locked); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				keptRows, err = keepTodoAgentsTx(ctx, tx, holder, machineID, oldVia, keep)
				if err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, `DELETE FROM todo_spaces WHERE machine_id = $1 AND space = $2`, machineID, oldSpace); err != nil {
				return err
			}
			delTag, err := tx.Exec(ctx, `DELETE FROM todo_agents WHERE source = 'space' AND via = $1`, oldVia)
			if err != nil {
				return err
			}
			if holder != "" && (keptRows > 0 || delTag.RowsAffected() > 0) {
				if err := d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, holder, time.Now().UTC()); err != nil {
					return err
				}
			}
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		if _, err := tx.Exec(ctx, `UPDATE todo_spaces SET space = $3 WHERE machine_id = $1 AND space = $2`, machineID, oldSpace, newSpace); err != nil {
			return err
		}
		oldVia := machineID + "/" + oldSpace
		newVia := machineID + "/" + newSpace
		if _, err := tx.Exec(ctx, `UPDATE todo_agents SET via = $2 WHERE source = 'space' AND via = $1`, oldVia, newVia); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return voided, nil
}

// lockTodoAgentMembership serializes one session's membership, then locks every affected parent in ID order.
func lockTodoAgentMembership(ctx context.Context, tx pgx.Tx, todoID, machineID, sessionID string) (*time.Time, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		jsonb_build_array('todo-agent', $1::text, $2::text)::text, 0))`, machineID, sessionID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT id, done_at FROM `+todosTable+`
		WHERE id = $1 OR id IN (SELECT todo_id FROM todo_agents
			WHERE machine_id = $2 AND session_id = $3 AND released_at IS NULL)
		ORDER BY id FOR UPDATE`, todoID, machineID, sessionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	found := false
	var targetDoneAt *time.Time
	for rows.Next() {
		var id string
		var doneAt *time.Time
		if err := rows.Scan(&id, &doneAt); err != nil {
			return nil, err
		}
		if id == todoID {
			found, targetDoneAt = true, doneAt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrTodoNotFound
	}
	return targetDoneAt, nil
}

// AutoLinkTodoAgent links an agent automatically if not already present.
// Unlike LinkTodoAgentWithSource, it uses INSERT ... ON CONFLICT DO NOTHING so that
// any existing row (such as a dismissed link from an immediate unlink) is NOT overwritten.
// Returns (inserted bool, releasedTodoIDs []string, err error).
func (d *DB) AutoLinkTodoAgent(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time) (bool, []string, error) {
	return d.autoLinkTodoAgent(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, nil, false, false)
}

// AutoLinkUnlinkedTodoAgent is AutoLinkTodoAgent for an agent that worked for no todo when the link was decided (the
// assistant's automatic links): it links nothing when the agent works for another open todo by the time it is
// written, or was linked to any todo after linkedAt, so a link by hand committed in between is never moved (#2704).
// A done todo it was on before took part only: that link is released, as a link by hand releases it (#2904).
func (d *DB) AutoLinkUnlinkedTodoAgent(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *TodoRun) (bool, []string, error) {
	return d.autoLinkTodoAgent(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, run, true, false)
}

// AutoLinkUnlinkedTodoAgentOfDoneTask is the delayed creation-id variant for a card closed after an unknown start.
// It permits that done target while retaining every automatic-link guard: the membership lock, linkedAt decision time,
// no release of a newer manual membership, and INSERT ... ON CONFLICT DO NOTHING on the target.
func (d *DB) AutoLinkUnlinkedTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *TodoRun) (bool, []string, error) {
	return d.autoLinkTodoAgent(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, linkedAt, run, true, true)
}

func (d *DB) autoLinkTodoAgent(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, run *TodoRun, onlyUnlinked, allowDone bool) (bool, []string, error) {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return false, nil, err
	}
	defer conn.Release()

	var inserted bool
	var releasedTodoIDs []string
	alreadyLinked := errors.New("todo agent link already exists")
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		inserted = false
		releasedTodoIDs = nil
		targetDoneAt, err := lockTodoAgentMembership(ctx, tx, todoID, machineID, sessionID)
		if err != nil {
			return err
		}
		if targetDoneAt != nil && !allowDone {
			return ErrTodoCompleted
		}

		// An existing or dismissed target must not release another active membership.
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM todo_agents
			WHERE todo_id = $1 AND machine_id = $2 AND session_id = $3)`, todoID, machineID, sessionID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}

		// Find other active links for this agent and release them. held: one on an open todo, or made after linkedAt.
		rows, err := tx.Query(ctx, `SELECT a.todo_id, t.done_at IS NULL OR a.linked_at > $4 FROM todo_agents a JOIN `+todosTable+` t ON t.id = a.todo_id
			WHERE a.machine_id = $1 AND a.session_id = $2 AND a.released_at IS NULL AND a.todo_id != $3`,
			machineID, sessionID, todoID, linkedAt)
		if err != nil {
			return err
		}
		heldElsewhere := false
		for rows.Next() {
			var oid string
			var held bool
			if err := rows.Scan(&oid, &held); err != nil {
				rows.Close()
				return err
			}
			releasedTodoIDs = append(releasedTodoIDs, oid)
			heldElsewhere = heldElsewhere || held
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if onlyUnlinked && heldElsewhere {
			releasedTodoIDs = nil // it works for another todo now (under the membership lock): leave it there
			return nil
		}

		if len(releasedTodoIDs) > 0 {
			_, err = tx.Exec(ctx, `UPDATE todo_agents SET released_at = $3 WHERE machine_id = $1 AND session_id = $2 AND released_at IS NULL AND todo_id != $4`,
				machineID, sessionID, linkedAt, todoID)
			if err != nil {
				return err
			}
			for _, oid := range releasedTodoIDs {
				if err := d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, oid, linkedAt); err != nil {
					return err
				}
			}
		}

		// Release the old active row before inserting: the partial unique index is immediate.
		tag, err := tx.Exec(ctx, `INSERT INTO todo_agents (todo_id, machine_id, session_id, linked_at, released_at, title, cwd, agent, start_error, source, via, dismissed_at)
			VALUES ($1, $2, $3, $4, NULL, $5, $6, $7, $8, $9, $10, NULL)
			ON CONFLICT (todo_id, machine_id, session_id) DO NOTHING`,
			todoID, machineID, sessionID, linkedAt, title, cwd, agent, startError, source, via)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return alreadyLinked // Roll back any releases if an unexpected target appeared.
		}
		inserted = true
		if err := checkDispatchLink(ctx, tx, todoID, machineID, sessionID); err != nil {
			return err
		}
		committedRun, err := d.linkTodoRunTx(ctx, tx, todoID, startError, linkedAt, run, source == "assistant_start", false, allowDone && source == "assistant_start" && startError == "")
		if err != nil {
			return err
		}
		if committedRun != nil {
			priorRun := TodoRun{ReopenEpoch: committedRun.ReopenEpoch, RunEpoch: committedRun.RunEpoch - 1}
			if err := settleRecoveredTodoPlansTx(ctx, tx, todoID, priorRun, *committedRun); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, alreadyLinked) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return inserted, releasedTodoIDs, nil
}

// LinkTodoAgent links an agent manually to a todo.
func (d *DB) LinkTodoAgent(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError string, linkedAt time.Time) ([]string, error) {
	return d.LinkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, "manual", "", linkedAt)
}

// LinkTodoAgentWithSource links an agent with a specific source ("manual", "space", "spawned") and via.
func (d *DB) LinkTodoAgentWithSource(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*TodoRun) ([]string, error) {
	return d.linkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, false, false, linkedAt, nil, runs...)
}

// LinkTodoAgentHandedOver is LinkTodoAgentWithSource for a to-do that somebody hands to the Agent without a plan: an
// Agent that starts one on it, the app, or a link by hand. The same write takes it out of Someday, as a started plan
// that takes it over does (TakeTodoRun). A link nobody asked for goes through the others, which leave the mark.
func (d *DB) LinkTodoAgentHandedOver(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*TodoRun) ([]string, error) {
	return d.linkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, false, true, linkedAt, nil, runs...)
}

// LinkTodoAgentOfDoneTask links an agent to a todo that is already done (see linkTodoAgentWithSource's allowDone):
// the agent of a task the user finished while it was still starting. Linking by hand stays refused (#2954).
func (d *DB) LinkTodoAgentOfDoneTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, linkedAt time.Time, runs ...*TodoRun) ([]string, error) {
	return d.linkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, true, false, linkedAt, nil, runs...)
}

// LinkTodoAgentForPlanTask verifies the persisted plan task attempt key and links the agent in one transaction.
func (d *DB) LinkTodoAgentForPlanTask(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, allowDone bool, linkedAt time.Time, planID string, index int, attemptKey string, runs ...*TodoRun) ([]string, error) {
	return d.linkTodoAgentWithSource(ctx, todoID, machineID, sessionID, title, cwd, agent, startError, source, via, allowDone, false, linkedAt, &planTaskSettlement{planID: planID, index: index, attemptKey: attemptKey}, runs...)
}

// linkTodoAgentWithSource links an agent to a todo, refusing a todo that is done (ErrTodoCompleted) unless allowDone:
// a done todo keeps the agents started for it (tasks_close.go retires them), it just gets no new ones by hand.
func (d *DB) linkTodoAgentWithSource(ctx context.Context, todoID, machineID, sessionID, title, cwd, agent, startError, source, via string, allowDone, handedOver bool, linkedAt time.Time, settlement *planTaskSettlement, runs ...*TodoRun) ([]string, error) {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()

	var expected *TodoRun
	if len(runs) > 0 {
		expected = runs[0]
	}
	var releasedTodoIDs []string
	var committedRun *TodoRun
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		releasedTodoIDs = nil
		committedRun = nil
		targetDoneAt, err := lockTodoAgentMembership(ctx, tx, todoID, machineID, sessionID)
		if err != nil {
			return err
		}
		var planLocked bool
		if settlement != nil {
			planLocked, err = checkPlanTaskSettlementTx(ctx, tx, settlement.planID, settlement.index, todoID, settlement.attemptKey, expected)
			if err != nil {
				return err
			}
		}
		recoverStartFailed := settlement != nil && !allowDone && startError == ""
		if targetDoneAt != nil && !allowDone {
			if !recoverStartFailed {
				return ErrTodoCompleted
			}
			edit, err := readTodoStateEdit(ctx, tx, todoID, d.todoState)
			if err != nil {
				return err
			}
			cancelled, err := edit.row.cancelledFailedStart()
			if err != nil {
				return err
			}
			if edit.completed() || edit.record.ExecutionState != "start_failed" || cancelled {
				return ErrTodoCompleted
			}
		}

		// Find other active links for this agent and release them.
		rows, err := tx.Query(ctx, `SELECT todo_id FROM todo_agents WHERE machine_id = $1 AND session_id = $2 AND released_at IS NULL AND todo_id != $3`,
			machineID, sessionID, todoID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var oid string
			if err := rows.Scan(&oid); err != nil {
				rows.Close()
				return err
			}
			releasedTodoIDs = append(releasedTodoIDs, oid)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}

		if len(releasedTodoIDs) > 0 {
			_, err = tx.Exec(ctx, `UPDATE todo_agents SET released_at = $3 WHERE machine_id = $1 AND session_id = $2 AND released_at IS NULL AND todo_id != $4`,
				machineID, sessionID, linkedAt, todoID)
			if err != nil {
				return err
			}
			for _, oid := range releasedTodoIDs {
				if err := d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, oid, linkedAt); err != nil {
					return err
				}
			}
		}

		// Upsert link on target todo. Clears dismissed_at and sets source/via.
		_, err = tx.Exec(ctx, `INSERT INTO todo_agents (todo_id, machine_id, session_id, linked_at, released_at, title, cwd, agent, start_error, source, via, dismissed_at)
			VALUES ($1, $2, $3, $4, NULL, $5, $6, $7, $8, $9, $10, NULL)
			ON CONFLICT (todo_id, machine_id, session_id) DO UPDATE SET
				linked_at = $4,
				released_at = NULL,
				dismissed_at = NULL,
				source = $9,
				via = $10,
				title = CASE WHEN $5 != '' THEN $5 ELSE todo_agents.title END,
				cwd = CASE WHEN $6 != '' THEN $6 ELSE todo_agents.cwd END,
				agent = CASE WHEN $7 != '' THEN $7 ELSE todo_agents.agent END,
				start_error = $8`,
			todoID, machineID, sessionID, linkedAt, title, cwd, agent, startError, source, via)
		if err != nil {
			return err
		}

		if err := checkDispatchLink(ctx, tx, todoID, machineID, sessionID); err != nil {
			return err
		}
		committedRun, err = d.linkTodoRunTx(ctx, tx, todoID, startError, linkedAt, expected, false, handedOver, recoverStartFailed)
		if err != nil {
			return err
		}
		if committedRun != nil && expected != nil && planLocked {
			if err := rebindPlanTaskRunTx(ctx, tx, settlement.planID, settlement.index, todoID, *committedRun); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if expected != nil && committedRun != nil {
		*expected = *committedRun
	}
	return releasedTodoIDs, nil
}

// ReleaseTodoAgent lets go of an agent still linked to a todo (released_at only: it stays in the todo's history, unlike
// UnlinkTodoAgent's dismissal). A link already let go is left as it is. A new agent taking over the todo after this one
// stopped does it (#6427).
func (d *DB) ReleaseTodoAgent(ctx context.Context, todoID, machineID, sessionID string, at time.Time) error {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := lockTodoAgentMembership(ctx, tx, todoID, machineID, sessionID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE todo_agents SET released_at = $4
			WHERE todo_id = $1 AND machine_id = $2 AND session_id = $3 AND released_at IS NULL`,
			todoID, machineID, sessionID, at.UTC())
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, todoID, at.UTC())
	})
}

// UnlinkTodoAgent marks the agent as released and dismissed on a todo (soft unlink, #762).
func (d *DB) UnlinkTodoAgent(ctx context.Context, todoID, machineID, sessionID string) error {
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := lockTodoAgentMembership(ctx, tx, todoID, machineID, sessionID); err != nil {
			return err
		}

		now := time.Now().UTC()
		_, err := tx.Exec(ctx, `INSERT INTO todo_agents (todo_id, machine_id, session_id, linked_at, released_at, dismissed_at)
			VALUES ($1, $2, $3, $4, $4, $4)
			ON CONFLICT (todo_id, machine_id, session_id) DO UPDATE SET
				released_at = $4,
				dismissed_at = $4`,
			todoID, machineID, sessionID, now)
		if err != nil {
			return err
		}
		return d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, todoID, now)
	})
}

// UpdateTodoAgentSnapshot updates the title and start_error snapshot of an active agent link. A link already holding
// them is not rewritten (no dead tuple, no WAL). When start_error transitions from empty to non-empty and leaves the
// owning open running todo with no remaining active agents, the todo's canonical execution settles back to idle inside
// the same membership-locked transaction.
func (d *DB) UpdateTodoAgentSnapshot(ctx context.Context, machineID, sessionID, title, startError string) error {
	if startError == "" {
		_, err := d.pool.Exec(ctx, `UPDATE todo_agents SET
			title = CASE WHEN $3 != '' THEN $3 ELSE title END,
			start_error = $4
			WHERE machine_id = $1 AND session_id = $2 AND released_at IS NULL
			AND (title, start_error) IS DISTINCT FROM (CASE WHEN $3 != '' THEN $3 ELSE title END, $4)`,
			machineID, sessionID, title, startError)
		return err
	}
	conn, err := d.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
			jsonb_build_array('todo-agent', $1::text, $2::text)::text, 0))`, machineID, sessionID); err != nil {
			return err
		}
		var ownerID string
		err := tx.QueryRow(ctx, `SELECT id FROM `+todosTable+`
			WHERE id IN (SELECT todo_id FROM todo_agents WHERE machine_id = $1 AND session_id = $2 AND released_at IS NULL)
			ORDER BY id FOR UPDATE`, machineID, sessionID).Scan(&ownerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var prevStartError string
		err = tx.QueryRow(ctx, `SELECT start_error FROM todo_agents
			WHERE todo_id = $1 AND machine_id = $2 AND session_id = $3 AND released_at IS NULL AND dismissed_at IS NULL`,
			ownerID, machineID, sessionID).Scan(&prevStartError)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE todo_agents SET
			title = CASE WHEN $3 != '' THEN $3 ELSE title END,
			start_error = $4
			WHERE todo_id = $5 AND machine_id = $1 AND session_id = $2 AND released_at IS NULL AND dismissed_at IS NULL
			AND (title, start_error) IS DISTINCT FROM (CASE WHEN $3 != '' THEN $3 ELSE title END, $4)`,
			machineID, sessionID, title, startError, ownerID)
		if err != nil || tag.RowsAffected() == 0 || prevStartError != "" {
			return err
		}
		return d.settleTodoWorkIfNoActiveAgentsTx(ctx, tx, ownerID, time.Now().UTC())
	})
}
