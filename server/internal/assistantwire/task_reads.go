package assistantwire

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// CapabilityTaskReadRoutes distinguishes a Manager that serves the read routes
	// from one that only understands the Task Kernel wire contract.
	CapabilityTaskReadRoutes = "tasks_read_routes_v1"
	// CapabilityTaskSearch: the manager filters GET /api/v1/tasks by `q`, the words in a task's title or notes, before
	// it pages, with the counts kept whole (#24893). The hub lists tasks_search_v1 only while every manager whose tasks
	// it merges names it, and passes `q` on as it is.
	CapabilityTaskSearch = "tasks_search_v1"
	// CapabilityTaskSummaryV2: the manager's Core TaskSummary carries the additive task scalars quiet and priority
	// (#34745, Wave 2 strict domain separation). The hub lists tasks_summary_v2 only while every manager whose tasks it
	// merges names it; absent fields stay omitted, so older managers keep their narrower summaries.
	CapabilityTaskSummaryV2 = "tasks_summary_v2"
	// CapabilityTaskConversationFilter: the manager filters GET /api/v1/tasks by related_conversation_id before
	// pagination and counts. The hub publishes it only when every manager asked supports the query.
	CapabilityTaskConversationFilter = "tasks_conversation_filter_v1"

	RouteTaskList     = "GET /api/v1/tasks"
	RouteTaskRevision = "GET /api/v1/tasks/revision"
	RouteTaskDetail   = "GET /api/v1/tasks/{id}"
	RouteTaskTimeline = "GET /api/v1/tasks/{id}/timeline"
	RouteTaskImage    = "GET /api/v1/tasks/{id}/images/{image}"

	TaskRevisionHeader = "X-Persona-Tasks-Revision"
	// TaskOwnerRowsHeader marks a GET /api/v1/tasks answer that honored include=owner_rows and therefore contains the
	// standalone concern and ask/question rows the default strict projection omits. A peer that ignores the parameter
	// (an N-1 hub) returns 200 without this header, so a cross-domain reader can tell an incomplete answer from a
	// complete one and fall back to the full /todos ledger.
	TaskOwnerRowsHeader = "X-Persona-Tasks-Owner-Rows"
	// TaskCloseGuardHeader marks a GET /api/v1/tasks answer whose summaries authoritatively carry close_guard
	// (omitting close_guard means no server close blocker). Older hubs aggregating /tasks omit this header.
	TaskCloseGuardHeader = "X-Persona-Tasks-Close-Guard"
	// TaskIncludeOwnerRows is the closed value of the `include` query parameter that adds owner-only interaction rows
	// (standalone concerns and expired ask questions) to the Core Task list. The default list stays pure.
	TaskIncludeOwnerRows = "owner_rows"
	// TaskIncludePlanning adds planning data without changing list membership.
	TaskIncludePlanning   = "planning"
	TaskPlanningPageBytes = 3 << 20

	CodeTaskNotFound             = "task_not_found"
	CodeTaskContractsUnavailable = "tasks_contracts_unavailable"
	CodeTaskRevisionUnavailable  = "task_revision_unavailable"
	// CodeTaskSearchUnavailable: the hub refused a list read with `q` because a manager it would ask does not search
	// (#24893); its rows would come back unfiltered. The client searches the rows it has loaded instead.
	CodeTaskSearchUnavailable = "task_search_unavailable"
	// CodeTaskConversationUnavailable reports a mixed fleet whose manager cannot scope a conversation read.
	CodeTaskConversationUnavailable = "task_conversation_filter_unavailable"
)

func init() {
	Routes = append(Routes, RouteTaskList, RouteTaskRevision, RouteTaskDetail, RouteTaskTimeline, RouteTaskImage)
}

type TaskRevision struct {
	Revision string `json:"revision"`
}

type TaskLinkID string
type TaskLinkKind string
type TaskLinkDeliveryState string
type TaskLinkRole string

const (
	TaskLinkRoleDelivery  TaskLinkRole = "delivery"
	TaskLinkRoleReference TaskLinkRole = "reference"
	TaskLinkRoleContext   TaskLinkRole = "context"
)

type TaskGateKind string

const (
	TaskGateTodoDone   TaskGateKind = "todo_done"
	TaskGatePRMerged   TaskGateKind = "pr_merged"
	TaskGateManualWait TaskGateKind = "manual_wait"
)

// TaskListFilter selects Core task phases. The zero value includes every phase.
type TaskListFilter string

const (
	TaskListFilterAll      TaskListFilter = ""
	TaskListFilterActive   TaskListFilter = "active"
	TaskListFilterNeedsYou TaskListFilter = "needs_you"
	TaskListFilterClosed   TaskListFilter = "closed"
)

// Valid reports whether f is a supported filter.
func (f TaskListFilter) Valid() bool {
	switch f {
	case TaskListFilterAll, TaskListFilterActive, TaskListFilterNeedsYou, TaskListFilterClosed:
		return true
	default:
		return false
	}
}

// Matches reports whether phase belongs to f.
func (f TaskListFilter) Matches(phase CoreTaskPhase) bool {
	closed := phase == CoreTaskPhaseDone || phase == CoreTaskPhaseCancelled
	switch f {
	case TaskListFilterAll:
		return true
	case TaskListFilterActive:
		return !closed
	case TaskListFilterNeedsYou:
		return phase == CoreTaskPhaseNeedsYou || phase == CoreTaskPhasePendingReview
	case TaskListFilterClosed:
		return closed
	default:
		return false
	}
}

// TaskPage is the shared filter and keyset for single-manager and merged reads.
type TaskPage struct {
	limit  int
	after  *taskPageKey
	filter TaskListFilter
	// words is the search, trimmed and lowercased; "" is none.
	words string
	// conversation restricts the list to tasks related to this conversation; "" is no restriction.
	conversation string
	// ownerRows is the include=owner_rows opt-in for standalone concern/ask rows.
	ownerRows bool
	planning  bool
	through   *taskPageKey
	// cards is the cards=waiting opt-in (TaskCardsQuery). It adds to the answer and never changes the page's rows, so a
	// cursor does not name it.
	cards bool
	// snapshot is an opaque server-side pagination snapshot token carried into the next cursor.
	snapshot string
}

// Cards reports whether the reader asked for the cards of the tasks that wait on the owner.
func (p TaskPage) Cards() bool { return p.cards }

// OwnerRows reports whether the page explicitly opts into owner-only interaction rows.
func (p TaskPage) OwnerRows() bool { return p.ownerRows }

// Planning reports whether each returned summary must carry planning data.
func (p TaskPage) Planning() bool { return p.planning }

// HasCursor reports whether the page continues from a caller-supplied cursor.
func (p TaskPage) HasCursor() bool { return p.after != nil }

// CursorSnapshot returns the opaque snapshot token carried by the caller's cursor, if any.
func (p TaskPage) CursorSnapshot() string {
	if p.after == nil {
		return ""
	}
	return p.after.Snapshot
}

// WithSnapshot returns a copy of p that embeds token into any NextCursor emitted by Slice.
func (p TaskPage) WithSnapshot(token string) TaskPage {
	p.snapshot = token
	return p
}

// RelatedConversationID reports the requested related-conversation scope.
func (p TaskPage) RelatedConversationID() string { return p.conversation }

// BaseCacheKey separates cached snapshots of conversation scopes and include options
// without splitting search queries that can share a full-notes snapshot.
func (p TaskPage) BaseCacheKey() string {
	keys := make([]string, 0, 3)
	if p.conversation != "" {
		keys = append(keys, "conversation:"+taskSearchKey(p.conversation))
	}
	if p.ownerRows {
		keys = append(keys, TaskIncludeOwnerRows)
	}
	if p.planning {
		keys = append(keys, TaskIncludePlanning)
	}
	return strings.Join(keys, "/")
}

// CacheKey separates cached snapshots of conversation scopes, projections, and search reads. Whether the page asks for
// cards is not in it: non-card reads reuse carded snapshots and leave cards out.
func (p TaskPage) CacheKey() string {
	base := p.BaseCacheKey()
	if p.words == "" {
		return base
	}
	if base == "" {
		return "search"
	}
	return base + "/search"
}

// ownerKey is the cursor discriminator for the owner-row opt-in.
func (p TaskPage) ownerKey() string {
	if p.ownerRows {
		return TaskIncludeOwnerRows
	}
	return ""
}

// HasSearch reports whether the request includes a non-empty search query (?q=).
func (p TaskPage) HasSearch() bool { return p.words != "" }

// NeedsColdDetails reports whether planning or a search needs stored details for historical tasks.
func (p TaskPage) NeedsColdDetails() bool {
	return p.planning || p.words != "" && (p.Matches(CoreTaskPhaseDone) || p.Matches(CoreTaskPhaseCancelled))
}

type ownerRowsCtxKey struct{}

// WithOwnerRows carries the include=owner_rows opt-in into the read projection,
// which otherwise has no request parameter threading through its cache boundary.
func WithOwnerRows(ctx context.Context, on bool) context.Context {
	if !on {
		return ctx
	}
	return context.WithValue(ctx, ownerRowsCtxKey{}, true)
}

// OwnerRowsEnabled reports whether the request opted into owner-only interaction rows.
func OwnerRowsEnabled(ctx context.Context) bool {
	on, _ := ctx.Value(ownerRowsCtxKey{}).(bool)
	return on
}

// taskSearchMax caps `q`, in characters: a title's worth.
const taskSearchMax = 200

type taskPageKey struct {
	UpdatedAt time.Time     `json:"updated_at"`
	Manager   TaskManagerID `json:"manager"`
	ID        TaskID        `json:"id"`
	// Search names the words of the read that made the cursor (taskSearchKey); absent without a search. A cursor goes
	// on only with the same words, so pages of one search never mix with another's.
	Search string `json:"q,omitempty"`
	// RelatedConversation binds the cursor to the same related-conversation scope.
	RelatedConversation string `json:"related_conversation,omitempty"`
	// OwnerRows records the include=owner_rows projection the cursor was made from; pages never mix the two set.
	OwnerRows string `json:"owner,omitempty"`
	Planning  bool   `json:"planning,omitempty"`
	// Snapshot binds continuation pages to a short-lived server-side pagination snapshot; absent on legacy cursors.
	Snapshot string `json:"snap,omitempty"`
}

// CursorSnapshotToken extracts the opaque snapshot token from an encoded cursor, or empty when absent or invalid.
func CursorSnapshotToken(cursor TaskPageCursor) string {
	raw, err := base64.RawURLEncoding.DecodeString(string(cursor))
	if err != nil {
		return ""
	}
	var key taskPageKey
	if json.Unmarshal(raw, &key) != nil || len(key.Snapshot) > 64 {
		return ""
	}
	return key.Snapshot
}

// taskSearchKey is the words' short digest for a cursor, which must stay small whatever was searched.
func taskSearchKey(words string) string {
	if words == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(words))
	return hex.EncodeToString(sum[:8])
}

func taskKey(t *TaskSummary) taskPageKey {
	return taskPageKey{UpdatedAt: t.UpdatedAt, Manager: t.Manager, ID: t.ID}
}

func compareTaskKeys(a, b taskPageKey) int {
	if newer := b.UpdatedAt.Compare(a.UpdatedAt); newer != 0 {
		return newer
	}
	return cmp.Or(cmp.Compare(a.Manager, b.Manager), cmp.Compare(a.ID, b.ID))
}

var errTaskCursor = errors.New("cursor is invalid")

var errTaskSearch = errors.New("q must be at most 200 characters")

var errTaskInclude = errors.New("include must be owner_rows, planning or both")

// The API localizes the standard status text and identifies the field in the error code.
var errTaskFilter = errors.New(http.StatusText(http.StatusBadRequest))

// ReadTaskPage parses the filter, the search and bounds of a page of the flat list.
func ReadTaskPage(q url.Values) (TaskPage, error) {
	page := TaskPage{limit: 50, filter: TaskListFilter(q.Get("filter"))}
	if !page.filter.Valid() {
		return TaskPage{}, errTaskFilter
	}
	if raw := strings.TrimSpace(q.Get("include")); raw != "" {
		for _, token := range strings.Split(raw, ",") {
			switch strings.TrimSpace(token) {
			case TaskIncludeOwnerRows:
				page.ownerRows = true
			case TaskIncludePlanning:
				page.planning = true
			case "":
			default:
				return TaskPage{}, errTaskInclude
			}
		}
	}
	page.cards = strings.TrimSpace(q.Get(TaskCardsQuery)) == TaskCardsWaiting
	page.words = strings.ToLower(strings.TrimSpace(q.Get("q")))
	page.conversation = strings.TrimSpace(q.Get("related_conversation_id"))
	if utf8.RuneCountInString(page.words) > taskSearchMax {
		return TaskPage{}, errTaskSearch
	}
	if q.Has("limit") {
		limit, err := strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 200 {
			return TaskPage{}, errors.New("limit must be an integer from 1 to 200")
		}
		page.limit = limit
	}
	if q.Has("cursor") {
		cursor := q.Get("cursor")
		if len(cursor) > 1024 {
			return TaskPage{}, errTaskCursor
		}
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		var key taskPageKey
		if err != nil || json.Unmarshal(raw, &key) != nil || key.ID == "" || key.Manager == "" || key.UpdatedAt.IsZero() ||
			len(key.Snapshot) > 64 ||
			key.Search != taskSearchKey(page.words) || key.RelatedConversation != taskSearchKey(page.conversation) ||
			key.OwnerRows != page.ownerKey() || key.Planning != page.planning {
			return TaskPage{}, errTaskCursor
		}
		page.after = &key
	}
	return page, nil
}

func TaskPageErrorCode(err error) string {
	switch {
	case errors.Is(err, errTaskFilter):
		return "invalid_task_filter"
	case errors.Is(err, errTaskCursor):
		return "invalid_task_cursor"
	case errors.Is(err, errTaskSearch):
		return "invalid_task_search"
	case errors.Is(err, errTaskInclude):
		return "invalid_task_include"
	default:
		return "invalid_task_limit"
	}
}

// Matches reports whether a row belongs in the page candidates.
func (p TaskPage) Matches(phase CoreTaskPhase) bool {
	return p.filter.Matches(phase)
}

// Shows reports whether a task belongs in the page candidates: its phase in the filter and, under a search, the words
// in its title or notes, case ignored. The manager asks it of every row before it pages; counts take every row.
func (p TaskPage) Shows(phase CoreTaskPhase, title, notes string) bool {
	return p.Matches(phase) && (p.words == "" ||
		strings.Contains(strings.ToLower(title), p.words) || strings.Contains(strings.ToLower(notes), p.words))
}

// Slice orders the candidates by most recent update, then by manager and task ID.
// For merged pages, more means one or more managers have additional candidates.
func (p TaskPage) Slice(rows []TaskSummary, more bool) ([]TaskSummary, TaskPageCursor) {
	sort.Slice(rows, func(i, j int) bool { return compareTaskKeys(taskKey(&rows[i]), taskKey(&rows[j])) < 0 })
	if p.after != nil {
		rows = rows[sort.Search(len(rows), func(i int) bool { return compareTaskKeys(taskKey(&rows[i]), *p.after) > 0 }):]
	}
	more = more || len(rows) > p.limit
	rows = rows[:min(len(rows), p.limit)]
	if more && len(rows) != 0 {
		return rows, p.cursor(rows[len(rows)-1])
	}
	return rows, ""
}

func (p TaskPage) cursor(row TaskSummary) TaskPageCursor {
	last := taskKey(&row)
	last.Search = taskSearchKey(p.words)
	last.RelatedConversation = taskSearchKey(p.conversation)
	last.OwnerRows = p.ownerKey()
	last.Planning = p.planning
	last.Snapshot = p.snapshot
	key, _ := json.Marshal(last)
	return TaskPageCursor(base64.RawURLEncoding.EncodeToString(key))
}

// Through limits a merge to the earliest last row of any unfinished manager.
// The next row from that manager could sort before every later candidate.
func (p TaskPage) Through(last TaskSummary) TaskPage {
	key := taskKey(&last)
	if p.through == nil || compareTaskKeys(key, *p.through) < 0 {
		p.through = &key
	}
	return p
}

var ErrTaskPlanningTooLarge = errors.New("one task planning row exceeds 3 MiB")

// ListPage applies the same encoded row budget at the manager and after merging.
// The cursor always identifies the last whole row sent to the reader.
func (p TaskPage) ListPage(rows []TaskSummary, more bool) ([]TaskSummary, TaskPageCursor, error) {
	if !p.planning {
		rows, next := p.SliceFiltered(rows, more)
		return rows, next, nil
	}
	rows, next := p.Slice(rows, more)
	remaining := TaskPlanningPageBytes
	for i := range rows {
		if p.through != nil && compareTaskKeys(taskKey(&rows[i]), *p.through) > 0 {
			if i == 0 {
				return nil, "", errTaskCursor
			}
			return rows[:i], p.cursor(rows[i-1]), nil
		}
		raw, err := json.Marshal(&rows[i])
		if err != nil {
			return nil, "", err
		}
		if len(raw) > TaskPlanningPageBytes {
			return nil, "", ErrTaskPlanningTooLarge
		}
		if len(raw) > remaining {
			return rows[:i], p.cursor(rows[i-1]), nil
		}
		remaining -= len(raw) + 1 // reserve the separator before another row
	}
	return rows, next, nil
}

// UnmarshalJSON keeps a manager's missing or null required fields from
// becoming empty strings or false when the hub re-encodes the merged page.
func (p *TaskPlanning) UnmarshalJSON(data []byte) error {
	type fields TaskPlanning
	var in struct {
		fields
		Notes    *string `json:"notes"`
		Accepted *bool   `json:"require_accepted_after"`
		Complete *bool   `json:"dependencies_complete"`
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	if in.Notes == nil || in.Accepted == nil || in.Complete == nil || in.After == nil || in.Agents == nil || in.PrerequisiteBlockers == nil {
		return errors.New("incomplete task planning data")
	}
	*p = TaskPlanning(in.fields)
	p.Notes, p.RequireAcceptedAfter, p.DependenciesComplete = *in.Notes, *in.Accepted, *in.Complete
	return nil
}

// AttachCursorSnapshot returns cursor with its opaque snapshot token set to token.
func AttachCursorSnapshot(cursor TaskPageCursor, token string) TaskPageCursor {
	if cursor == "" || token == "" || len(token) > 64 {
		return cursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(string(cursor))
	if err != nil {
		return cursor
	}
	var key taskPageKey
	if json.Unmarshal(raw, &key) != nil {
		return cursor
	}
	key.Snapshot = token
	updated, err := json.Marshal(key)
	if err != nil {
		return cursor
	}
	return TaskPageCursor(base64.RawURLEncoding.EncodeToString(updated))
}

// SliceFiltered advances the cursor over the merged page window before filtering it.
// This preserves pagination when an older Manager returns unfiltered rows.
func (p TaskPage) SliceFiltered(rows []TaskSummary, more bool) ([]TaskSummary, TaskPageCursor) {
	rows, next := p.Slice(rows, more)
	if p.filter != TaskListFilterAll {
		rows = slices.DeleteFunc(rows, func(row TaskSummary) bool { return !p.Matches(row.Phase) })
	}
	return rows, next
}

func TaskListETag(body []byte) string {
	sum := sha256.Sum256(body)
	return `W/"tasks-v1-` + hex.EncodeToString(sum[:16]) + `"`
}
