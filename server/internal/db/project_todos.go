package db

// Project-scoped integration to-dos: the store side of the scope, credentials, key gates, mappings, operation
// terminals, projections and follow-ups. Every integration transaction here is owned by one function, opens with the
// writer fence, takes its locks in one order (the to-do rows first, by id) and reads and writes only through its own tx
// (never d.pool, GetTodo or fencedWrite inside it).

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Project-todo roles and scope states.
const (
	ProjectTodoWriter = "writer"
	ProjectTodoReader = "reader"

	ProjectTodoPending  = "pending"
	ProjectTodoEnabled  = "enabled"
	ProjectTodoStopped  = "stopped"
	ProjectTodoDisabled = "disabled"
)

// The integration routes, as the route arguments below and the audit rows name them.
const (
	RouteScope   = "R1"
	RouteCreate  = "R2"
	RouteUpdate  = "R3"
	RouteGet     = "R4"
	RouteOp      = "R5"
	RouteList    = "R6"
	RoutePreview = "R7"
)

// ProjectTodoError is a refusal with an HTTP status and a stable code. Layer says which layer refused: "route" (who
// may call: never discloses targets), "target" (mapping, instance, project, existence, visibility) or "attempt".
type ProjectTodoError struct {
	Status    int
	Code      string
	Layer     string
	Retryable bool
	Detail    map[string]any
}

func (e *ProjectTodoError) Error() string { return "project todo: " + e.Code }

func routeErr(status int, code string) *ProjectTodoError {
	return &ProjectTodoError{Status: status, Code: code, Layer: "route"}
}

func targetErr(status int, code string) *ProjectTodoError {
	return &ProjectTodoError{Status: status, Code: code, Layer: "target"}
}

// AsProjectTodoError unwraps err to a *ProjectTodoError.
func AsProjectTodoError(err error) (*ProjectTodoError, bool) {
	var pe *ProjectTodoError
	ok := errors.As(err, &pe)
	return pe, ok
}

// ProjectTodoScope is one scope row.
type ProjectTodoScope struct {
	ID, Project, Namespace, Status, Gate, Phase string
	Generation                                  int64
	ActiveBinding, ManagerID, Digest            string
	EnabledOnce                                 bool
	FreezeFSha, FreezeSSha                      string
	FreezeItems                                 json.RawMessage
	EntryEvidenceSha                            string
}

// ProjectTodoPrincipal is who the hub says calls: the manager rebuilt these from the ptc_ credential it verified.
type ProjectTodoPrincipal struct {
	CredentialID string
	Generation   int64
	Role         string
	BindingID    string
	ManagerID    string
}

// ProjectTodoCredential is one credential row (never the token).
type ProjectTodoCredential struct {
	ID, ScopeID, BindingID, Role string
	Generation                   int64
	Revoked                      bool
}

var (
	reSourceKey = lazyre.New(`^ledger-issue:[1-9][0-9]{0,8}$`)
	reHex64     = lazyre.New(`^[0-9a-f]{64}$`)
	reOpID      = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	reInstance  = lazyre.New(`^pti_[0-9a-f]{16,64}$`)
)

// ValidSourceKey says whether k is ledger-issue:<n> with n in ^[1-9][0-9]{0,8}$.
func ValidSourceKey(k string) bool { return reSourceKey.MatchString(k) }

// ValidOpID says whether id is a lowercase UUID.
func ValidOpID(id string) bool { return reOpID.MatchString(id) }

// ValidHex64 says whether s is a lowercase sha256 hex.
func ValidHex64(s string) bool { return reHex64.MatchString(s) }

// CanonicalJSON is the one serialization every digest in the contract uses: keys sorted, no whitespace, no HTML
// escaping, UTF-8 (Go encoding/json of map[string]any with SetEscapeHTML(false)).
func CanonicalJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(normalizeJSON(v)); err != nil {
		panic(err)
	}
	return bytes.TrimRight(b.Bytes(), "\n")
}

// normalizeJSON round-trips v through a generic value so struct field order never matters.
func normalizeJSON(v any) any {
	raw, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil {
		panic(err)
	}
	return out
}

// Sha256Hex is the lowercase hex sha256 of b.
func Sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// DigestOf is Sha256Hex(CanonicalJSON(v)).
func DigestOf(v any) string { return Sha256Hex(CanonicalJSON(v)) }

// ScopeDigest is sha256(project ‖ namespace ‖ active_binding_id ‖ manager_id), with ‖ a 0x1f separator.
func ScopeDigest(project, namespace, binding, manager string) string {
	return Sha256Hex([]byte(strings.Join([]string{project, namespace, binding, manager}, "\x1f")))
}

// FinalizeGenesis is GENESIS(scope) = sha256("project-todo-finalize-genesis:v1" ‖ scope_digest).
func FinalizeGenesis(scopeDigest string) string {
	return Sha256Hex([]byte("project-todo-finalize-genesis:v1" + scopeDigest))
}

// ApprovalGenesis is the previous-approval value of the first approval: sha256("project-todo-approval-genesis:v1" ‖ scope_digest).
func ApprovalGenesis(scopeDigest string) string {
	return Sha256Hex([]byte("project-todo-approval-genesis:v1" + scopeDigest))
}

// AttemptID is sha256(scope_digest ‖ r ‖ a ‖ fd) with decimal r and a and 0x1f separators.
func AttemptID(scopeDigest string, r, a int64, fd string) string {
	return Sha256Hex([]byte(strings.Join([]string{scopeDigest, strconv.FormatInt(r, 10), strconv.FormatInt(a, 10), fd}, "\x1f")))
}

// OriginRefOfLedgerIssue is sha256("ledger-issue:<n>"), the origin_ref of a ledger-native entry.
func OriginRefOfLedgerIssue(key string) string { return Sha256Hex([]byte(key)) }

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// NewProjectTodoToken makes a ptc_ token and its stored hash.
func NewProjectTodoToken() (token, hash string) {
	token = "ptc_" + randomHex(32)
	return token, Sha256Hex([]byte(token))
}

// --- locks ---

// projectTodoFence is the first statement of every integration transaction.
func projectTodoFence(ctx context.Context, tx pgx.Tx) error {
	return checkFencedWriterTx(ctx, tx, "project_todo_scopes")
}

const scopeCols = `scope_id, project, namespace, status, delivery_gate, phase, generation, active_binding_id, manager_id,
	scope_digest, enabled_once, coalesce(freeze_f_sha,''), coalesce(freeze_s_sha,''), freeze_items, coalesce(entry_evidence_sha,'')`

func scanScope(row pgx.Row) (*ProjectTodoScope, error) {
	var s ProjectTodoScope
	err := row.Scan(&s.ID, &s.Project, &s.Namespace, &s.Status, &s.Gate, &s.Phase, &s.Generation, &s.ActiveBinding,
		&s.ManagerID, &s.Digest, &s.EnabledOnce, &s.FreezeFSha, &s.FreezeSSha, &s.FreezeItems, &s.EntryEvidenceSha)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, routeErr(404, "scope_unknown")
	}
	return &s, err
}

// lockScope reads the scope row FOR SHARE or FOR UPDATE.
func lockScope(ctx context.Context, tx pgx.Tx, scopeID string, update bool) (*ProjectTodoScope, error) {
	mode := "FOR SHARE"
	if update {
		mode = "FOR UPDATE"
	}
	return scanScope(tx.QueryRow(ctx, `SELECT `+scopeCols+` FROM project_todo_scopes WHERE scope_id = $1 `+mode, scopeID))
}

func lockCredential(ctx context.Context, tx pgx.Tx, credentialID string) (*ProjectTodoCredential, error) {
	var c ProjectTodoCredential
	err := tx.QueryRow(ctx, `SELECT credential_id, scope_id, binding_id, role, generation, revoked_at IS NOT NULL
		FROM project_todo_credentials WHERE credential_id = $1 FOR SHARE`, credentialID).
		Scan(&c.ID, &c.ScopeID, &c.BindingID, &c.Role, &c.Generation, &c.Revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, routeErr(401, "credential_unknown")
	}
	return &c, err
}

// lockKeyGate locks a key gate: create inserts it first (new-key create paths only); otherwise a missing gate is
// source_mismatch (an update).
func lockKeyGate(ctx context.Context, tx pgx.Tx, scopeID, key string, create bool) error {
	if create {
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_key_gates (scope_id, source_key) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, scopeID, key); err != nil {
			return err
		}
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM project_todo_key_gates WHERE scope_id = $1 AND source_key = $2 FOR UPDATE`,
		scopeID, key).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return targetErr(404, "source_mismatch")
	}
	return err
}

func lockAdvisory(ctx context.Context, tx pgx.Tx, binding, op string) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "project_todo:"+binding+"/"+op)
	return err
}

// --- routes: who may call ---

// routeRoles and routeStates say who may call each integration route, and in which scope state.
var routeRoles = map[string][]string{
	RouteScope: {ProjectTodoWriter, ProjectTodoReader}, RouteCreate: {ProjectTodoWriter}, RouteUpdate: {ProjectTodoWriter},
	RouteGet: {ProjectTodoWriter}, RouteOp: {ProjectTodoWriter}, RouteList: {ProjectTodoReader}, RoutePreview: {ProjectTodoReader},
}

func routeStateErr(route string, s *ProjectTodoScope) *ProjectTodoError {
	switch route {
	case RouteScope, RouteOp:
		if s.Status == ProjectTodoDisabled {
			return routeErr(403, "scope_disabled")
		}
	case RouteCreate, RouteUpdate:
		switch s.Status {
		case ProjectTodoEnabled:
			if s.Gate != "open" {
				e := routeErr(503, "delivery_gate_closed")
				e.Retryable = true
				return e
			}
		case ProjectTodoStopped:
			e := routeErr(409, "stopped")
			e.Detail = map[string]any{"status": "stopped", "generation": s.Generation}
			return e
		case ProjectTodoDisabled:
			return routeErr(403, "scope_disabled")
		default:
			return routeErr(409, "scope_not_enabled")
		}
	case RouteGet, RouteList:
		if s.Status != ProjectTodoEnabled && s.Status != ProjectTodoStopped {
			return routeErr(409, "scope_not_readable")
		}
	case RoutePreview:
		if s.Status != ProjectTodoPending || (s.Phase != "frozen" && s.Phase != "previewed") {
			return routeErr(409, "preview_unavailable")
		}
	}
	return nil
}

// checkPrincipal is the route-layer check against rows already read (or locked): credential not revoked, its
// generation, this manager, binding = path = active, role, scope state, and (for writes) the envelope generation. It
// never reads a target.
func checkPrincipal(p ProjectTodoPrincipal, pathBinding, manager string, route string, c *ProjectTodoCredential, s *ProjectTodoScope) *ProjectTodoError {
	switch {
	case c.Revoked:
		return routeErr(401, "credential_revoked")
	case c.Generation != p.Generation || c.Role != p.Role || c.BindingID != p.BindingID:
		return routeErr(401, "stale_credential")
	case p.ManagerID != manager || s.ManagerID != manager:
		return routeErr(401, "wrong_manager")
	case pathBinding != p.BindingID || s.ActiveBinding != p.BindingID || c.ScopeID != s.ID:
		return routeErr(403, "binding_inactive")
	case !slices.Contains(routeRoles[route], c.Role):
		return routeErr(403, "role_forbidden")
	}
	if e := routeStateErr(route, s); e != nil {
		return e
	}
	return nil
}

// scopeOfCredential reads the credential's scope id without locks (handler entry, before any target read).
func (d *DB) scopeOfCredential(ctx context.Context, credentialID string) (string, error) {
	var id string
	err := d.pool.QueryRow(ctx, `SELECT scope_id FROM project_todo_credentials WHERE credential_id = $1`, credentialID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", routeErr(401, "credential_unknown")
	}
	return id, err
}

// AuthorizeProjectTodo is the handler-entry check: it reads the credential and its scope, no target, and returns the
// scope. A failure is a route-layer refusal; the in-transaction recheck repeats it under locks.
func (d *DB) AuthorizeProjectTodo(ctx context.Context, p ProjectTodoPrincipal, pathBinding, manager string, route string) (*ProjectTodoScope, error) {
	var scope *ProjectTodoScope
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		c, err := lockCredential(ctx, tx, p.CredentialID)
		if err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, c.ScopeID, false)
		if err != nil {
			return err
		}
		if e := checkPrincipal(p, pathBinding, manager, route, c, s); e != nil {
			return e
		}
		scope = s
		return nil
	})
	return scope, err
}

// MappedTodoID is the to-do source key maps to in the credential's scope, read without locks: the hint the caller
// snapshots under the writer before its transaction binds to it ("" when none).
func (d *DB) MappedTodoID(ctx context.Context, credentialID, key string) (string, error) {
	var id string
	err := d.pool.QueryRow(ctx, `SELECT m.todo_id FROM project_todo_mappings m JOIN project_todo_credentials c ON c.scope_id = m.scope_id
		WHERE c.credential_id = $1 AND m.source_key = $2`, credentialID, key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ScopeTodoIDs are the credential's scope's mapped to-do ids, read without locks (the list's snapshot hint).
func (d *DB) ScopeTodoIDs(ctx context.Context, credentialID string) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT m.todo_id FROM project_todo_mappings m JOIN project_todo_credentials c ON c.scope_id = m.scope_id
		WHERE c.credential_id = $1 ORDER BY m.todo_id`, credentialID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// LookupProjectTodoCredential is the manager's verdict on a token hash the hub passes: the principal it opens, or ok
// false when the hash is not a live credential of this manager.
func (d *DB) LookupProjectTodoCredential(ctx context.Context, hash, manager string) (ProjectTodoPrincipal, bool, error) {
	var p ProjectTodoPrincipal
	var revoked bool
	var scopeManager string
	err := d.pool.QueryRow(ctx, `SELECT c.credential_id, c.generation, c.role, c.binding_id, c.revoked_at IS NOT NULL, s.manager_id
		FROM project_todo_credentials c JOIN project_todo_scopes s ON s.scope_id = c.scope_id WHERE c.token_hash = $1`, hash).
		Scan(&p.CredentialID, &p.Generation, &p.Role, &p.BindingID, &revoked, &scopeManager)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, err
	}
	if revoked || scopeManager != manager {
		return ProjectTodoPrincipal{}, false, nil
	}
	p.ManagerID = manager
	return p, true, nil
}

// --- audit ---

func auditTx(ctx context.Context, tx pgx.Tx, scope, kind, actor string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	var scopeArg any
	if scope != "" {
		scopeArg = scope
	}
	_, err := tx.Exec(ctx, `INSERT INTO project_todo_audit (scope_id, kind, actor, detail) VALUES ($1, $2, $3, $4)`,
		scopeArg, kind, actor, CanonicalJSON(detail))
	return err
}

// AuditProjectTodoRefusal writes a route-layer refusal (or an out-of-list ptc_ request) in its own transaction. A
// failure is only counted by the caller and never changes the refusal. No request body is stored.
func (d *DB) AuditProjectTodoRefusal(ctx context.Context, scope, kind string, detail map[string]any) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error { return auditTx(ctx, tx, scope, kind, "", detail) })
}

// --- operations: identity, decision, recorded result ---

// ProjectTodoOp is one terminal row.
type ProjectTodoOp struct {
	BindingID, OpID, ScopeID, Identity, Type, SourceKey, Outcome string
	Result                                                       map[string]any
}

// OpKey is "<binding_id>/<op_id>".
func OpKey(binding, op string) string { return binding + "/" + op }

// decideOp's answers.
const (
	opAbsent = iota
	opSame
	opReused
)

func readOp(ctx context.Context, tx pgx.Tx, binding, op string) (*ProjectTodoOp, error) {
	var o ProjectTodoOp
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT binding_id, op_id, scope_id, op_identity, op_type, source_key, outcome, result
		FROM project_todo_ops WHERE binding_id = $1 AND op_id = $2`, binding, op).
		Scan(&o.BindingID, &o.OpID, &o.ScopeID, &o.Identity, &o.Type, &o.SourceKey, &o.Outcome, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &o.Result); err != nil {
		return nil, err
	}
	return &o, nil
}

// decideOp is the one decision on an op key: no row -> continue (or absent), same identity -> the original terminal,
// another identity -> the attempt is refused (op_id_reused).
func decideOp(ctx context.Context, tx pgx.Tx, binding, op, identity string) (int, *ProjectTodoOp, error) {
	o, err := readOp(ctx, tx, binding, op)
	if err != nil || o == nil {
		return opAbsent, nil, err
	}
	if o.Identity == identity {
		return opSame, o, nil
	}
	return opReused, nil, nil
}

func writeOpTx(ctx context.Context, tx pgx.Tx, o ProjectTodoOp) error {
	_, err := tx.Exec(ctx, `INSERT INTO project_todo_ops (binding_id, op_id, scope_id, op_identity, op_type, source_key, outcome, result)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, o.BindingID, o.OpID, o.ScopeID, o.Identity, o.Type, o.SourceKey, o.Outcome,
		CanonicalJSON(o.Result))
	if err != nil {
		return err
	}
	return auditTx(ctx, tx, o.ScopeID, "op_terminal", "", map[string]any{"op_key": OpKey(o.BindingID, o.OpID),
		"outcome": o.Outcome, "op_identity": o.Identity})
}

// SuccessOutcome says whether outcome is a success terminal.
func SuccessOutcome(outcome string) bool {
	return outcome == "created" || outcome == "replayed" || outcome == "updated"
}

// OpIdentity is sha256 of the canonical {binding_id, role, op_type, scope_digest, source_key, todo_id?, instance_id?,
// base_version?, body_digest, v:1}.
func OpIdentity(binding, role, opType, scopeDigest, sourceKey, todoID, instanceID string, baseVersion int64, bodyDigest string) string {
	m := map[string]any{"binding_id": binding, "role": role, "op_type": opType, "scope_digest": scopeDigest,
		"source_key": sourceKey, "body_digest": bodyDigest, "v": 1}
	if todoID != "" {
		m["todo_id"] = todoID
	}
	if instanceID != "" {
		m["instance_id"] = instanceID
	}
	if baseVersion > 0 {
		m["base_version"] = baseVersion
	}
	return DigestOf(m)
}

// CreateBodyDigest is sha256 of the canonical {origin_ref, title, notes, v:1}; notes absent, null and "" are null.
func CreateBodyDigest(originRef, title string, notes *string) string {
	var n any
	if notes != nil && *notes != "" {
		n = *notes
	}
	return DigestOf(map[string]any{"origin_ref": originRef, "title": title, "notes": n, "v": 1})
}

// ProjectTodoSet is an update's set: nil = unchanged; Notes "" clears; Status only "done".
type ProjectTodoSet struct {
	Title  *string `json:"title,omitempty"`
	Notes  *string `json:"notes,omitempty"`
	Status *string `json:"status,omitempty"`
	// NotesClear is set when the request carried notes: null.
	NotesClear bool `json:"-"`
}

// UpdateBodyDigest is sha256 of the canonical {set:{…}, v:1}: a field absent is not changed; notes null or "" clears
// and is written as null.
func UpdateBodyDigest(s ProjectTodoSet) string {
	set := map[string]any{}
	if s.Title != nil {
		set["title"] = *s.Title
	}
	if s.NotesClear || s.Notes != nil && *s.Notes == "" {
		set["notes"] = nil
	} else if s.Notes != nil {
		set["notes"] = *s.Notes
	}
	if s.Status != nil {
		set["status"] = *s.Status
	}
	return DigestOf(map[string]any{"set": set, "v": 1})
}

// --- instances and mappings ---

// ProjectTodoMapping is one mapping row with its instance's state.
type ProjectTodoMapping struct {
	ScopeID, SourceKey, TodoID, InstanceID, OriginRef, BodyDigest, Via string
	Revision                                                           int64
	Closed                                                             bool
}

func readMapping(ctx context.Context, tx pgx.Tx, scope, key string, share bool) (*ProjectTodoMapping, error) {
	lock := ""
	if share {
		lock = " FOR SHARE OF m"
	}
	var m ProjectTodoMapping
	err := tx.QueryRow(ctx, `SELECT m.scope_id, m.source_key, m.todo_id, m.instance_id, m.origin_ref, m.body_digest, m.via,
		i.revision, i.closed FROM project_todo_mappings m JOIN project_todo_instances i ON i.instance_id = m.instance_id
		WHERE m.scope_id = $1 AND m.source_key = $2`+lock, scope, key).
		Scan(&m.ScopeID, &m.SourceKey, &m.TodoID, &m.InstanceID, &m.OriginRef, &m.BodyDigest, &m.Via, &m.Revision, &m.Closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &m, err
}

func readMappingByTodo(ctx context.Context, tx pgx.Tx, scope, todoID string, share bool) (*ProjectTodoMapping, error) {
	lock := ""
	if share {
		lock = " FOR SHARE OF m"
	}
	var m ProjectTodoMapping
	err := tx.QueryRow(ctx, `SELECT m.scope_id, m.source_key, m.todo_id, m.instance_id, m.origin_ref, m.body_digest, m.via,
		i.revision, i.closed FROM project_todo_mappings m JOIN project_todo_instances i ON i.instance_id = m.instance_id
		WHERE m.scope_id = $1 AND m.todo_id = $2`+lock, scope, todoID).
		Scan(&m.ScopeID, &m.SourceKey, &m.TodoID, &m.InstanceID, &m.OriginRef, &m.BodyDigest, &m.Via, &m.Revision, &m.Closed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &m, err
}

// ProjectTodoSnap is the in-memory snapshot the assistant took holding the to-do writer and before the transaction:
// whether its visibility verdict was shown, and the fields it is bound to the locked row by.
type ProjectTodoSnap struct {
	Present bool
	Shown   bool
	Fields  string // SnapFieldsDigest of the in-memory to-do
}

// SnapFieldsDigest binds a memory snapshot to a row: title, notes, done_at, start_error, project and updated_at.
func SnapFieldsDigest(title, notes string, doneAt *time.Time, startError, project string, updatedAt time.Time) string {
	// Postgres keeps microseconds: both sides are compared at that precision.
	var done any
	if doneAt != nil {
		done = doneAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	return DigestOf(map[string]any{"title": title, "notes": notes, "done_at": done, "start_error": startError,
		"project": project, "updated_at": updatedAt.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)})
}

func rowSnapDigest(r *TodoRow) string {
	return SnapFieldsDigest(r.Title, r.Notes, r.DoneAt, r.StartError, r.Project, r.UpdatedAt)
}

// ProjectTodoStatus is the integration status of a row: failed (a start error, even with a completion time), done, open.
func ProjectTodoStatus(r *TodoRow) string {
	switch {
	case r.StartError != "":
		return "failed"
	case r.DoneAt != nil:
		return "done"
	}
	return "open"
}

// ProjectTodoFields are the current content fields a reply may carry once every check of ReturnVerify passed.
type ProjectTodoFields struct {
	Title        string  `json:"title"`
	Notes        *string `json:"notes"`
	Status       string  `json:"status"`
	FailureCause string  `json:"failure_cause,omitempty"`
	Revision     int64   `json:"version"`
}

func fieldsOf(r *TodoRow, revision int64) ProjectTodoFields {
	f := ProjectTodoFields{Title: r.Title, Status: ProjectTodoStatus(r), Revision: revision}
	if r.Notes != "" {
		n := r.Notes
		f.Notes = &n
	}
	if f.Status == "failed" {
		f.FailureCause = "unconfirmed" // the cause is not proven: always the neutral one
	}
	return f
}

// --- return verification: what a reply may show ---

// RVInput is what one return verification checks.
type RVInput struct {
	Principal   ProjectTodoPrincipal
	PathBinding string
	Manager     string
	Route       string
	TodoID      string // the op result's (or request's) to-do
	InstanceID  string // the op result's instance; "" for a get (the mapping's)
	SourceKey   string // "" for a get: found by todo id
	Snap        ProjectTodoSnap
}

// RVResult is one return verification: RouteErr set -> refuse the attempt (no terminal); TargetErr set -> return the
// terminal without fields (or, for a get, the target error); otherwise Fields are the current ones.
type RVResult struct {
	RouteErr  *ProjectTodoError
	TargetErr *ProjectTodoError
	Fields    *ProjectTodoFields
	Mapping   *ProjectTodoMapping
	Moved     bool // revision differs from the snapshot: the caller retries once, then 503 snapshot_moved
}

// ReturnVerify is the check before a reply: one locking transaction (it writes only a change syncTrackedTx finds):
// fence → todos row FOR SHARE → scope FOR SHARE → credential FOR SHARE → mapping FOR SHARE; then checks ① current
// permission ② mapping ③ instance ④ existence ⑤ project ⑥ visibility. The caller holds the to-do writer and took Snap
// before this transaction.
func (d *DB) ReturnVerify(ctx context.Context, in RVInput) (RVResult, error) {
	var out RVResult
	scopeID, err := d.scopeOfCredential(ctx, in.Principal.CredentialID) // immutable: read before the locks
	if pe, ok := AsProjectTodoError(err); ok {
		out.RouteErr = pe
		return out, nil
	} else if err != nil {
		return out, err
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		row, err := lockSyncedTodo(ctx, tx, in.TodoID)
		if err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, false)
		if err != nil {
			return err
		}
		c, err := lockCredential(ctx, tx, in.Principal.CredentialID)
		if err != nil {
			return err
		}
		if e := checkPrincipal(in.Principal, in.PathBinding, in.Manager, in.Route, c, s); e != nil {
			out.RouteErr = e // ①
			return nil
		}
		var m *ProjectTodoMapping
		if in.SourceKey != "" {
			m, err = readMapping(ctx, tx, s.ID, in.SourceKey, true)
		} else {
			m, err = readMappingByTodo(ctx, tx, s.ID, in.TodoID, true)
		}
		if err != nil {
			return err
		}
		out.Mapping = m
		switch {
		case m == nil || m.TodoID != in.TodoID: // ②
			out.TargetErr = targetErr(404, "source_mismatch")
		case in.InstanceID != "" && m.InstanceID != in.InstanceID: // ③
			out.TargetErr = targetErr(404, "source_mismatch")
		case m.Closed || row == nil: // ④
			out.TargetErr = targetErr(410, "source_key_retired")
		case row.Project != s.Project: // ⑤
			out.TargetErr = targetErr(409, "source_key_unavailable")
		case !in.Snap.Present || in.Snap.Fields != rowSnapDigest(row): // ⑥ snapshot bound to the locked row
			out.Moved = true
		case !in.Snap.Shown:
			out.TargetErr = targetErr(409, "source_key_unavailable")
		default:
			f := fieldsOf(row, m.Revision)
			out.Fields = &f
		}
		return nil
	})
	return out, err
}

// lockTodoShare locks the to-do row FOR SHARE and reads it; nil when there is none (or id is "").
func lockTodoShare(ctx context.Context, tx pgx.Tx, id string) (*TodoRow, error) {
	if id == "" {
		return nil, nil
	}
	var one int
	err := tx.QueryRow(ctx, `SELECT 1 FROM `+todosTable+` WHERE id = $1 FOR SHARE`, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return getTodo(ctx, tx, id, false)
}

// --- operation query ---

// StopProof is the scope state an operation query's "absent" answer carries.
type StopProof struct {
	ScopeDigest string    `json:"scope_digest"`
	Status      string    `json:"status"`
	Phase       string    `json:"phase"`
	Generation  int64     `json:"generation"`
	AsOf        time.Time `json:"as_of"`
}

// OpQueryResult is the operation query's answer.
type OpQueryResult struct {
	RouteErr  *ProjectTodoError
	Outcome   string // a terminal, "absent" or "identity_mismatch"
	Op        *ProjectTodoOp
	StopProof *StopProof
}

// QueryProjectTodoOp looks one operation up: one zero-write locking transaction: fence → scope FOR SHARE → credential
// FOR SHARE → auth → the ops row by (binding_id, op_id). It takes no key gate and needs no row to exist.
func (d *DB) QueryProjectTodoOp(ctx context.Context, p ProjectTodoPrincipal, pathBinding, manager, opID, identity string) (OpQueryResult, error) {
	var out OpQueryResult
	scopeID, err := d.scopeOfCredential(ctx, p.CredentialID)
	if pe, ok := AsProjectTodoError(err); ok {
		out.RouteErr = pe
		return out, nil
	} else if err != nil {
		return out, err
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, false)
		if err != nil {
			return err
		}
		c, err := lockCredential(ctx, tx, p.CredentialID)
		if err != nil {
			return err
		}
		if e := checkPrincipal(p, pathBinding, manager, RouteOp, c, s); e != nil {
			out.RouteErr = e
			return nil
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		o, err := readOp(ctx, tx, p.BindingID, opID)
		if err != nil {
			return err
		}
		switch {
		case o == nil:
			out.Outcome = "absent"
			out.StopProof = &StopProof{ScopeDigest: s.Digest, Status: s.Status, Phase: s.Phase, Generation: s.Generation, AsOf: now.UTC()}
		case o.Identity != identity:
			out.Outcome = "identity_mismatch"
		default:
			out.Outcome, out.Op = o.Outcome, o
		}
		return nil
	})
	return out, err
}

// --- create and adopt: CreateProjectTodo ---

// ProjectTodoCreate is one create or adopt.
type ProjectTodoCreate struct {
	Principal   ProjectTodoPrincipal
	PathBinding string
	Manager     string
	OpID        string
	Generation  int64
	SourceKey   string
	OriginRef   string
	Title       string
	Notes       *string
	Row         TodoRow // the to-do to make: id, project, times; title and notes are taken from the request
	// Adopt is set for an admin adopt: no principal or op; judged against the freeze record.
	Adopt *ProjectTodoAdopt
	// SnapTodoID and Snap are the to-do the key mapped to when the writer was taken (MappedTodoID) and its memory
	// snapshot: a replay is bound to them, and a hidden or moved target is source_key_unavailable.
	SnapTodoID string
	Snap       ProjectTodoSnap
}

// ProjectTodoAdopt is the freeze evidence an adopt names.
type ProjectTodoAdopt struct {
	ScopeID, FSha, SSha, Actor string
}

// ProjectTodoCreateResult is what CreateProjectTodo decided.
type ProjectTodoCreateResult struct {
	Attempt    *ProjectTodoError // refused attempt (op_id_reused, route layer): no terminal written
	Same       *ProjectTodoOp    // same identity already terminal: the caller runs ReturnVerify
	Op         *ProjectTodoOp    // the terminal this call wrote
	Created    *TodoRow          // the to-do made (created only)
	Moved      bool              // the replay target changed since the snapshot: retry once, then snapshot_moved
	Identity   string
	EvidenceID string // adopt evidence
}

// errOpSentinel rolls a transaction back after decideOp found the same identity.
var errOpSentinel = errors.New("project todo: same op, roll back")

// CreateProjectTodo is the single transaction owner of create and adopt: fence → scope FOR SHARE → credential FOR SHARE
// → key gate (created) → advisory → decision (zero business writes) → CreateTodoTx, mapping, origin_ref, instance,
// event → tail: terminal, audit, projection → commit.
func (d *DB) CreateProjectTodo(ctx context.Context, in ProjectTodoCreate) (ProjectTodoCreateResult, error) {
	var out ProjectTodoCreateResult
	if !ValidSourceKey(in.SourceKey) {
		return out, &ProjectTodoError{Status: 400, Code: "invalid_source_key", Layer: "attempt"}
	}
	adopt := in.Adopt != nil
	var scopeID string
	if adopt {
		scopeID = in.Adopt.ScopeID
		in.OriginRef = OriginRefOfLedgerIssue(in.SourceKey)
	} else {
		var err error
		if scopeID, err = d.scopeOfCredential(ctx, in.Principal.CredentialID); err != nil {
			return out, err
		}
		if !ValidHex64(in.OriginRef) {
			return out, &ProjectTodoError{Status: 400, Code: "invalid_origin_ref", Layer: "attempt"}
		}
	}
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		out = ProjectTodoCreateResult{}
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if _, err := lockSyncedTodo(ctx, tx, in.SnapTodoID); err != nil { // a replay's target, before the scope (lock order)
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, false)
		if err != nil {
			return err
		}
		role := ProjectTodoWriter
		if !adopt {
			c, err := lockCredential(ctx, tx, in.Principal.CredentialID)
			if err != nil {
				return err
			}
			if e := checkPrincipal(in.Principal, in.PathBinding, in.Manager, RouteCreate, c, s); e != nil {
				out.Attempt = e
				return errOpSentinel
			}
			if in.Generation != s.Generation {
				e := routeErr(409, "stale_generation")
				e.Detail = map[string]any{"generation": s.Generation, "status": s.Status}
				out.Attempt = e
				return errOpSentinel
			}
		} else if s.Phase != "frozen" {
			return &ProjectTodoError{Status: 409, Code: "phase_not_frozen", Layer: "admin"}
		}
		if err := lockKeyGate(ctx, tx, s.ID, in.SourceKey, true); err != nil {
			return err
		}
		body := CreateBodyDigest(in.OriginRef, in.Title, in.Notes)
		binding, opID := in.Principal.BindingID, in.OpID
		if adopt {
			binding, opID = s.ActiveBinding, "adopt:"+in.SourceKey
		}
		out.Identity = OpIdentity(binding, role, "create", s.Digest, in.SourceKey, "", "", 0, body)
		if err := lockAdvisory(ctx, tx, binding, opID); err != nil {
			return err
		}
		if !adopt {
			dec, same, err := decideOp(ctx, tx, binding, opID, out.Identity)
			if err != nil {
				return err
			}
			switch dec {
			case opSame:
				out.Same = same
				return errOpSentinel
			case opReused:
				out.Attempt = &ProjectTodoError{Status: 409, Code: "op_id_reused", Layer: "attempt"}
				return errOpSentinel
			}
		}
		// decision (zero business writes)
		m, err := readMapping(ctx, tx, s.ID, in.SourceKey, false)
		if err != nil {
			return err
		}
		reject := func(outcome, sub string) error {
			res := map[string]any{"code": outcome}
			if sub != "" {
				res["subcode"] = sub
			}
			if m != nil {
				res["todo_id"], res["instance_ref"], res["result_version"] = m.TodoID, m.InstanceID, m.Revision
			}
			o := ProjectTodoOp{BindingID: binding, OpID: opID, ScopeID: s.ID, Identity: out.Identity, Type: "create",
				SourceKey: in.SourceKey, Outcome: outcome, Result: res}
			if adopt {
				return &ProjectTodoError{Status: 409, Code: outcome, Layer: "admin"}
			}
			out.Op = &o
			return writeOpTx(ctx, tx, o)
		}
		if adopt {
			if err := checkAdoptFreeze(s, in.Adopt, in.SourceKey); err != nil {
				return err
			}
			if m != nil {
				ev, err := readAdoptEvidence(ctx, tx, s.ID, in.SourceKey)
				if err != nil {
					return err
				}
				if ev != nil && ev.FSha == in.Adopt.FSha && ev.SSha == in.Adopt.SSha && ev.TodoID == m.TodoID {
					out.EvidenceID = ev.ID // idempotent re-run
					out.Op = &ProjectTodoOp{Outcome: "replayed", Result: map[string]any{"todo_id": m.TodoID, "instance_ref": m.InstanceID}}
					return nil
				}
				return &ProjectTodoError{Status: 409, Code: "adopt_conflict", Layer: "admin"}
			}
		}
		if m != nil {
			row, err := getTodo(ctx, tx, m.TodoID, false)
			if err != nil && !errors.Is(err, ErrTodoNotFound) {
				return err
			}
			switch {
			case m.Closed:
				return reject("source_key_retired", "")
			case m.TodoID != in.SnapTodoID: // mapped after the caller looked: its row was not locked and synced here
				out.Moved = true
				return errOpSentinel
			case row == nil || row.Project != s.Project:
				return reject("source_key_unavailable", "")
			case m.OriginRef != in.OriginRef:
				return reject("source_key_reused", "different_identity")
			case m.BodyDigest != body:
				return reject("source_key_reused", "same_identity_content_changed")
			case !adopt && (!in.Snap.Present || in.Snap.Fields != rowSnapDigest(row)):
				out.Moved = true // the memory snapshot is not of this row: no decision on a mixed state
				return errOpSentinel
			case !adopt && !in.Snap.Shown:
				return reject("source_key_unavailable", "")
			}
			// A replay carries no current content: the current fields go only through ReturnVerify (visibility bound).
			o := ProjectTodoOp{BindingID: binding, OpID: opID, ScopeID: s.ID, Identity: out.Identity, Type: "create",
				SourceKey: in.SourceKey, Outcome: "replayed", Result: map[string]any{"todo_id": m.TodoID,
					"instance_ref": m.InstanceID, "result_version": m.Revision}}
			out.Op = &o
			return writeOpTx(ctx, tx, o)
		}
		var holder string
		err = tx.QueryRow(ctx, `SELECT source_key FROM project_todo_origin_refs WHERE scope_id = $1 AND origin_ref = $2`,
			s.ID, in.OriginRef).Scan(&holder)
		switch {
		case err == nil:
			hm, err := readMapping(ctx, tx, s.ID, holder, false)
			if err != nil {
				return err
			}
			gone := hm != nil && hm.Closed
			if hm != nil && !gone { // the holder's row may be gone unrecorded; its next reader closes it
				if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM `+todosTable+` t JOIN project_todo_instances i ON i.todo_id = t.id
					AND i.todo_created_at = t.created_at WHERE t.id = $1)`, hm.TodoID).Scan(&gone); err != nil {
					return err
				}
			}
			if gone {
				return reject("origin_ref_retired", "")
			}
			return reject("origin_ref_reused", "")
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
		// business
		row := in.Row
		row.Title = in.Title
		row.Notes = ""
		if in.Notes != nil {
			row.Notes = *in.Notes
		}
		row.Project = s.Project
		if err := CreateTodoTx(ctx, tx, row); err != nil {
			return err
		}
		instance := "pti_" + randomHex(16)
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_instances (todo_id, instance_id, scope_id, tracked_digest, tracked_project, todo_created_at)
			SELECT t.id, $2, $3, `+trackedDigest+`, t.project, t.created_at FROM `+todosTable+` t WHERE t.id = $1`, row.ID, instance, s.ID); err != nil {
			return err
		}
		via := "create"
		if adopt {
			via = "adopt"
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_mappings (scope_id, source_key, todo_id, instance_id, origin_ref, body_digest, via)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, s.ID, in.SourceKey, row.ID, instance, in.OriginRef, body, via); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_origin_refs (scope_id, origin_ref, source_key) VALUES ($1, $2, $3)`,
			s.ID, in.OriginRef, in.SourceKey); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO todo_instance_events (instance_id, todo_id, scope_id, kind, revision, project)
			VALUES ($1, $2, $3, 'created', 1, $4)`, instance, row.ID, s.ID, s.Project); err != nil {
			return err
		}
		// tail: terminal, audit, projection
		var revision int64
		if err := tx.QueryRow(ctx, `SELECT revision FROM project_todo_instances WHERE instance_id = $1`, instance).Scan(&revision); err != nil {
			return err
		}
		key := OpKey(binding, opID)
		if adopt {
			n, _ := strconv.Atoi(strings.TrimPrefix(in.SourceKey, "ledger-issue:"))
			out.EvidenceID = "pta_" + randomHex(16)
			entry := adoptEntrySha(s, n)
			if _, err := tx.Exec(ctx, `INSERT INTO project_todo_adopt_evidence (evidence_id, scope_id, n, source_key, origin_ref,
				todo_id, instance_id, revision, f_sha, s_sha, entry_sha) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
				out.EvidenceID, s.ID, n, in.SourceKey, in.OriginRef, row.ID, instance, revision, in.Adopt.FSha, in.Adopt.SSha, entry); err != nil {
				return err
			}
			if err := auditTx(ctx, tx, s.ID, "adopt", in.Adopt.Actor, map[string]any{"evidence_id": out.EvidenceID,
				"source_key": in.SourceKey, "todo_id": row.ID, "instance_id": instance}); err != nil {
				return err
			}
			out.Op = &ProjectTodoOp{Outcome: "created", Result: map[string]any{"todo_id": row.ID, "instance_ref": instance, "result_version": revision}}
		} else {
			o := ProjectTodoOp{BindingID: binding, OpID: opID, ScopeID: s.ID, Identity: out.Identity, Type: "create",
				SourceKey: in.SourceKey, Outcome: "created", Result: map[string]any{"todo_id": row.ID, "instance_ref": instance,
					"result_version": revision, "status": "open"}}
			if err := writeOpTx(ctx, tx, o); err != nil {
				return err
			}
			out.Op = &o
		}
		if _, err := tx.Exec(ctx, `INSERT INTO project_todo_projections (op_key, scope_id, todo_id, instance_id, revision)
			VALUES ($1, $2, $3, $4, $5)`, key, s.ID, row.ID, instance, revision); err != nil {
			return err
		}
		out.Created = &row
		return nil
	})
	if errors.Is(err, errOpSentinel) {
		err = nil
	}
	if err != nil {
		if pe, ok := AsProjectTodoError(err); ok && pe.Layer == "route" {
			out = ProjectTodoCreateResult{Attempt: pe, Identity: out.Identity, Moved: out.Moved}
			return out, nil
		}
		return ProjectTodoCreateResult{Identity: out.Identity}, err
	}
	return out, nil
}

// --- update: EditTodoWith hooks ---

// TodoEditHooks are the integration's insertion points in EditTodoTx: Before runs after the appointment lock and the
// parent row FOR UPDATE, before any business write; After runs once, after the last business write of every exit.
type TodoEditHooks struct {
	Before func(ctx context.Context, tx pgx.Tx, cur *TodoRow) error
	After  func(ctx context.Context, tx pgx.Tx, row *TodoRow) error
}

// EditTodoWith is EditTodo with hooks, in one transaction whose first statement is the writer fence.
func (d *DB) EditTodoWith(ctx context.Context, id string, e TodoEdit, updatedAt time.Time, hooks TodoEditHooks) (*TodoRow, error) {
	var row *TodoRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		var err error
		row, err = editTodoTx(ctx, tx, id, e, updatedAt, d.todoState, &hooks)
		return err
	})
	if err != nil {
		return nil, err
	}
	return row, nil
}

// ProjectTodoUpdate is one update.
type ProjectTodoUpdate struct {
	Principal   ProjectTodoPrincipal
	PathBinding string
	Manager     string
	OpID        string
	Generation  int64
	TodoID      string
	SourceKey   string
	InstanceID  string
	BaseVersion int64
	Set         ProjectTodoSet
	Snap        ProjectTodoSnap // taken holding the writer
}

// ProjectTodoUpdateResult is an update's decision.
type ProjectTodoUpdateResult struct {
	Attempt   *ProjectTodoError
	Same      *ProjectTodoOp
	Op        *ProjectTodoOp
	Reject    *ProjectTodoOp    // a deterministic refusal found in the decision step: adjudicate after the rollback
	Target    *ProjectTodoError // a target-layer error with no terminal (no key gate, other mapping or instance)
	Moved     bool
	Completed bool // a real open -> done in this write: follow-ups were registered
	Row       *TodoRow
	Identity  string
}

// UpdateIdentity is an update's op identity for in.
func UpdateIdentity(binding, scopeDigest string, in ProjectTodoUpdate) string {
	return OpIdentity(binding, ProjectTodoWriter, "update", scopeDigest, in.SourceKey, in.TodoID, in.InstanceID, in.BaseVersion, UpdateBodyDigest(in.Set))
}

// ProjectTodoPrequery runs before the writer is taken: a short zero-write locking transaction (scope, credential,
// advisory, decideOp). same -> the caller takes the writer and runs ReturnVerify; reused -> attempt refused; absent ->
// go on.
func (d *DB) ProjectTodoPrequery(ctx context.Context, p ProjectTodoPrincipal, pathBinding, manager string, route string, opID string, identityOf func(scopeDigest string) string) (opDecision2 string, op *ProjectTodoOp, identity string, attempt *ProjectTodoError, err error) {
	scopeID, err := d.scopeOfCredential(ctx, p.CredentialID)
	if pe, ok := AsProjectTodoError(err); ok {
		return "", nil, "", pe, nil
	} else if err != nil {
		return "", nil, "", nil, err
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, false)
		if err != nil {
			return err
		}
		c, err := lockCredential(ctx, tx, p.CredentialID)
		if err != nil {
			return err
		}
		if e := checkPrincipal(p, pathBinding, manager, route, c, s); e != nil {
			attempt = e
			return nil
		}
		identity = identityOf(s.Digest)
		if err := lockAdvisory(ctx, tx, p.BindingID, opID); err != nil {
			return err
		}
		dec, o, err := decideOp(ctx, tx, p.BindingID, opID, identity)
		if err != nil {
			return err
		}
		switch dec {
		case opSame:
			opDecision2, op = "same", o
		case opReused:
			opDecision2 = "reused"
			attempt = &ProjectTodoError{Status: 409, Code: "op_id_reused", Layer: "attempt"}
		default:
			opDecision2 = "absent"
		}
		return nil
	})
	return opDecision2, op, identity, attempt, err
}

// UpdateHooks builds the update's hooks: Before takes the locks after the parent row and decides, with zero business
// writes; After is the tail (revision read-back, terminal, audit, projection, follow-ups).
func (d *DB) UpdateHooks(scopeID string, in ProjectTodoUpdate, res *ProjectTodoUpdateResult) TodoEditHooks {
	var scope *ProjectTodoScope
	var mapping *ProjectTodoMapping
	return TodoEditHooks{
		Before: func(ctx context.Context, tx pgx.Tx, cur *TodoRow) error {
			if _, err := syncTrackedTx(ctx, tx, []string{cur.ID}); err != nil { // the version below is the locked row's
				return err
			}
			s, err := lockScope(ctx, tx, scopeID, false)
			if err != nil {
				return err
			}
			c, err := lockCredential(ctx, tx, in.Principal.CredentialID)
			if err != nil {
				return err
			}
			if e := checkPrincipal(in.Principal, in.PathBinding, in.Manager, RouteUpdate, c, s); e != nil {
				res.Attempt = e
				return errOpSentinel
			}
			if in.Generation != s.Generation {
				e := routeErr(409, "stale_generation")
				e.Detail = map[string]any{"generation": s.Generation, "status": s.Status}
				res.Attempt = e
				return errOpSentinel
			}
			if err := lockKeyGate(ctx, tx, s.ID, in.SourceKey, false); err != nil {
				if pe, ok := AsProjectTodoError(err); ok {
					res.Target = pe
					return errOpSentinel
				}
				return err
			}
			res.Identity = UpdateIdentity(in.Principal.BindingID, s.Digest, in)
			if err := lockAdvisory(ctx, tx, in.Principal.BindingID, in.OpID); err != nil {
				return err
			}
			dec, same, err := decideOp(ctx, tx, in.Principal.BindingID, in.OpID, res.Identity)
			if err != nil {
				return err
			}
			switch dec { // a
			case opSame:
				res.Same = same
				return errOpSentinel
			case opReused:
				res.Attempt = &ProjectTodoError{Status: 409, Code: "op_id_reused", Layer: "attempt"}
				return errOpSentinel
			}
			m, err := readMapping(ctx, tx, s.ID, in.SourceKey, false) // c
			if err != nil {
				return err
			}
			reject := func(outcome string, extra map[string]any) error {
				r := map[string]any{"code": outcome}
				for k, v := range extra {
					r[k] = v
				}
				res.Reject = &ProjectTodoOp{BindingID: in.Principal.BindingID, OpID: in.OpID, ScopeID: s.ID, Identity: res.Identity,
					Type: "update", SourceKey: in.SourceKey, Outcome: outcome, Result: r}
				return errOpSentinel
			}
			switch {
			case m == nil || m.TodoID != in.TodoID || m.InstanceID != in.InstanceID:
				res.Target = targetErr(404, "source_mismatch")
				return errOpSentinel
			case m.Closed:
				return reject("source_key_retired", nil)
			case cur.Project != s.Project:
				return reject("source_key_unavailable", nil)
			case !in.Snap.Present || in.Snap.Fields != rowSnapDigest(cur):
				res.Moved = true
				return errOpSentinel
			case !in.Snap.Shown:
				return reject("source_key_unavailable", nil)
			case in.BaseVersion != m.Revision: // d
				return reject("version_conflict", map[string]any{"current_version": m.Revision})
			case cur.StartError != "":
				return reject("system_failed", map[string]any{"status": "failed"})
			}
			if in.Set.Status != nil { // e
				switch {
				case *in.Set.Status != "done":
					return reject("reopen_unsupported", nil)
				case cur.DoneAt == nil:
					var deps bool
					if err := tx.QueryRow(ctx, `SELECT $2 <> '' OR cardinality($3::text[]) > 0 OR EXISTS (SELECT 1 FROM `+todosTable+`
						WHERE part_of = $1 OR $1 = ANY(after_ids))`, cur.ID, cur.PartOf, nonNilIDs(cur.After)).Scan(&deps); err != nil {
						return err
					}
					if deps {
						return reject("has_dependents", nil)
					}
					res.Completed = true
				}
			}
			scope, mapping = s, m
			return nil
		},
		After: func(ctx context.Context, tx pgx.Tx, row *TodoRow) error {
			var revision int64
			if err := tx.QueryRow(ctx, `SELECT revision FROM project_todo_instances WHERE instance_id = $1`, mapping.InstanceID).Scan(&revision); err != nil {
				return err
			}
			o := ProjectTodoOp{BindingID: in.Principal.BindingID, OpID: in.OpID, ScopeID: scope.ID, Identity: res.Identity,
				Type: "update", SourceKey: in.SourceKey, Outcome: "updated", Result: map[string]any{"todo_id": row.ID,
					"instance_ref": mapping.InstanceID, "result_version": revision, "status": ProjectTodoStatus(row)}}
			if err := writeOpTx(ctx, tx, o); err != nil {
				return err
			}
			key := OpKey(in.Principal.BindingID, in.OpID)
			if _, err := tx.Exec(ctx, `INSERT INTO project_todo_projections (op_key, scope_id, todo_id, instance_id, revision)
				VALUES ($1, $2, $3, $4, $5)`, key, scope.ID, row.ID, mapping.InstanceID, revision); err != nil {
				return err
			}
			if res.Completed {
				for _, f := range CompletionFollowups {
					if _, err := tx.Exec(ctx, `INSERT INTO project_todo_followups (op_key, kind, scope_id, todo_id, redoable)
						VALUES ($1, $2, $3, $4, $5)`, key, f.Kind, scope.ID, row.ID, f.Redoable); err != nil {
						return err
					}
				}
			}
			res.Op, res.Row = &o, row
			return nil
		},
	}
}

// CompletionFollowup is one of the mainline's after-completion actions (todo_plan.go after setTodoRow).
type CompletionFollowup struct {
	Kind     string
	Redoable bool
}

// CompletionFollowups are those actions: todoRowSet and the category refresh are idempotent (redoable); the task
// outcome record and the push are not proven idempotent, so they are manual when their execution is unknown.
var CompletionFollowups = []CompletionFollowup{
	{"todo_row_set", true}, {"category_refresh", true}, {"task_outcome", false}, {"push_over", false},
}

// UpdateProjectTodo runs an update's single business transaction (EditTodoWith) with the hooks. A sentinel rollback
// leaves res.Same, res.Attempt, res.Reject or res.Moved set and no write at all.
func (d *DB) UpdateProjectTodo(ctx context.Context, in ProjectTodoUpdate, e TodoEdit, at time.Time) (ProjectTodoUpdateResult, error) {
	var res ProjectTodoUpdateResult
	scopeID, err := d.scopeOfCredential(ctx, in.Principal.CredentialID)
	if pe, ok := AsProjectTodoError(err); ok {
		res.Attempt = pe
		return res, nil
	} else if err != nil {
		return res, err
	}
	_, err = d.EditTodoWith(ctx, in.TodoID, e, at, d.UpdateHooks(scopeID, in, &res))
	if errors.Is(err, errOpSentinel) {
		return res, nil
	}
	if errors.Is(err, ErrTodoNotFound) {
		res.Target = targetErr(410, "source_key_retired")
		return res, d.syncProjectTodos(ctx, []string{in.TodoID})
	}
	if err != nil {
		if pe, ok := AsProjectTodoError(err); ok && pe.Layer == "route" {
			res.Attempt = pe
			return res, nil
		}
		return ProjectTodoUpdateResult{Identity: res.Identity}, err
	}
	return res, nil
}

// AdjudicateInput is one early-exit adjudication: the refusal found while the business transaction rolled back, and
// everything it rests on, all rechecked in the adjudication's own locks.
type AdjudicateInput struct {
	Principal   ProjectTodoPrincipal
	PathBinding string
	Manager     string
	Route       string
	TodoID      string
	InstanceID  string // the request's instance (an update)
	Generation  int64  // the request envelope's generation
	Snap        ProjectTodoSnap
	Reject      ProjectTodoOp
}

// AdjudicateOp is the early-exit adjudication: after the business transaction rolled back, still holding the writer,
// one transaction: fence → to-do row FOR SHARE → scope → credential → key gate → advisory → decideOp on the full
// identity: same → ReturnVerify; other → attempt refused; none → recheck ① permission and envelope generation, ②
// mapping (key → this to-do), ③ instance, ④ existence, ⑤ project, ⑥ visibility (snapshot bound to the locked row), and
// write the refusal terminal only when they still support it; otherwise a target error and no terminal. A refusal is
// never decided from a to-do the key does not map to. It never reads memory.
func (d *DB) AdjudicateOp(ctx context.Context, in AdjudicateInput) (decided, same *ProjectTodoOp, attempt, target *ProjectTodoError, err error) {
	reject := in.Reject
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		row, err := lockSyncedTodo(ctx, tx, in.TodoID)
		if err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, reject.ScopeID, false)
		if err != nil {
			return err
		}
		c, err := lockCredential(ctx, tx, in.Principal.CredentialID)
		if err != nil {
			return err
		}
		if e := checkPrincipal(in.Principal, in.PathBinding, in.Manager, in.Route, c, s); e != nil {
			attempt = e
			return nil
		}
		if in.Generation != s.Generation {
			e := routeErr(409, "stale_generation")
			e.Detail = map[string]any{"generation": s.Generation, "status": s.Status}
			attempt = e
			return nil
		}
		if err := lockKeyGate(ctx, tx, s.ID, reject.SourceKey, in.Route == RouteCreate); err != nil {
			if pe, ok := AsProjectTodoError(err); ok {
				target = pe
				return nil
			}
			return err
		}
		if err := lockAdvisory(ctx, tx, in.Principal.BindingID, reject.OpID); err != nil {
			return err
		}
		dec, o, err := decideOp(ctx, tx, in.Principal.BindingID, reject.OpID, reject.Identity)
		if err != nil {
			return err
		}
		switch dec {
		case opSame:
			same = o
			return nil
		case opReused:
			attempt = &ProjectTodoError{Status: 409, Code: "op_id_reused", Layer: "attempt"}
			return nil
		}
		if in.Route == RouteUpdate {
			m, err := readMapping(ctx, tx, s.ID, reject.SourceKey, true)
			if err != nil {
				return err
			}
			if target = adjudicationTarget(m, row, s, in, reject.Outcome); target != nil {
				return nil
			}
			if reject.Outcome == "version_conflict" { // what the decision found is recorded by this transaction's sync
				reject.Result["current_version"] = m.Revision
			}
		}
		if err := writeOpTx(ctx, tx, reject); err != nil {
			return err
		}
		decided = &reject
		return nil
	})
	return decided, same, attempt, target, err
}

// adjudicationTarget is the target-layer error that forbids writing refusal outcome for an update, nil when the locked
// facts still support it: the key must map to this to-do and instance; retired needs the instance closed; unavailable
// needs it moved or hidden; every other refusal needs the to-do live, in the project and shown, as the decision saw it.
func adjudicationTarget(m *ProjectTodoMapping, row *TodoRow, s *ProjectTodoScope, in AdjudicateInput, outcome string) *ProjectTodoError {
	if m == nil || m.TodoID != in.TodoID || m.InstanceID != in.InstanceID {
		return targetErr(404, "source_mismatch")
	}
	switch outcome {
	case "source_key_retired":
		if !m.Closed {
			return targetErr(409, "decision_moved")
		}
		return nil
	case "source_key_unavailable":
		if m.Closed || row == nil {
			return targetErr(410, "source_key_retired")
		}
		if row.Project == s.Project && in.Snap.Present && in.Snap.Shown {
			return targetErr(409, "decision_moved")
		}
		return nil
	}
	switch {
	case m.Closed || row == nil:
		return targetErr(410, "source_key_retired")
	case row.Project != s.Project || !in.Snap.Present || !in.Snap.Shown:
		return targetErr(409, "source_key_unavailable")
	case in.Snap.Fields != rowSnapDigest(row):
		e := targetErr(503, "snapshot_moved")
		e.Retryable = true
		return e
	}
	return nil
}

// --- projections ---

// ProjectionRow is one projection registry row.
type ProjectionRow struct {
	OpKey, ScopeID, TodoID, InstanceID, State string
	Revision                                  int64
}

// PendingProjections lists projections not yet refresh_scheduled.
func (d *DB) PendingProjections(ctx context.Context) ([]ProjectionRow, error) {
	rows, err := d.pool.Query(ctx, `SELECT op_key, scope_id, todo_id, instance_id, state, revision FROM project_todo_projections
		WHERE state IN ('pending', 'projected') ORDER BY updated_at, op_key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (ProjectionRow, error) {
		var p ProjectionRow
		err := r.Scan(&p.OpKey, &p.ScopeID, &p.TodoID, &p.InstanceID, &p.State, &p.Revision)
		return p, err
	})
}

// ApplyProjectionTx is the store half of applyProjection: fence → todos row FOR SHARE → registry FOR UPDATE; it
// returns the current row (nil when gone) and the registry state.
func (d *DB) ReadProjection(ctx context.Context, opKey string) (*TodoRow, ProjectionRow, error) {
	var p ProjectionRow
	var row *TodoRow
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT op_key, scope_id, todo_id, instance_id, state, revision FROM project_todo_projections WHERE op_key = $1`,
			opKey).Scan(&p.OpKey, &p.ScopeID, &p.TodoID, &p.InstanceID, &p.State, &p.Revision); err != nil {
			return err
		}
		r, err := lockTodoShare(ctx, tx, p.TodoID) // lock, then read the locked row
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT state FROM project_todo_projections WHERE op_key = $1 FOR UPDATE`, opKey).Scan(&p.State); err != nil {
			return err
		}
		row = r
		return nil
	})
	return row, p, err
}

// AdvanceProjection moves a projection from one state to the next (pending -> projected/retired_before_publish/blocked,
// projected -> refresh_scheduled); a row already past from is left alone.
func (d *DB) AdvanceProjection(ctx context.Context, opKey, from, to string) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE project_todo_projections SET state = $3, updated_at = clock_timestamp()
			WHERE op_key = $1 AND state = $2`, opKey, from, to)
		return err
	})
}

// SetFollowup moves one follow-up from pending to fulfilled or manual.
func (d *DB) SetFollowup(ctx context.Context, opKey, kind, state, by string) error {
	if state != "fulfilled" && state != "manual" {
		return fmt.Errorf("followup state %q", state)
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE project_todo_followups SET state = $3, started_by = $4, updated_at = clock_timestamp()
			WHERE op_key = $1 AND kind = $2 AND state = 'pending'`, opKey, kind, state, by)
		return err
	})
}

// FollowupStates are the states of opKey's completion follow-ups (none: it was not a completion).
func (d *DB) FollowupStates(ctx context.Context, opKey string) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT state FROM project_todo_followups WHERE op_key = $1 ORDER BY kind`, opKey)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ProjectTodoIDsOfScope are the scope's mapped to-do ids, read without locks (an admin snapshot hint).
func (d *DB) ProjectTodoIDsOfScope(ctx context.Context, scopeID string) ([]string, error) {
	rows, err := d.pool.Query(ctx, `SELECT todo_id FROM project_todo_mappings WHERE scope_id = $1 ORDER BY todo_id`, scopeID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ManualPendingFollowups turns every pending follow-up into manual: run once at start, before anything this process
// did, since a follow-up pending from before the start cannot be told executed or not.
func (d *DB) ManualPendingFollowups(ctx context.Context) (int64, error) {
	var n int64
	err := d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE project_todo_followups SET state = 'manual', started_by = 'restart', updated_at = clock_timestamp()
			WHERE state = 'pending'`)
		n = tag.RowsAffected()
		return err
	})
	return n, err
}

// --- reads for the list and the preview ---

// ScopeMember is one mapped to-do of a scope as the list or the preview reads it, before the visibility filter.
type ScopeMember struct {
	SourceKey, TodoID, InstanceID, OriginRef string
	Revision                                 int64
	Closed                                   bool
	Row                                      *TodoRow
}

// PreviewMember is one member as the list and the preview return it (and as the enable preview digest is computed).
type PreviewMember struct {
	SourceKey    string  `json:"source_key"`
	TodoID       string  `json:"todo_id"`
	InstanceID   string  `json:"instance_id"`
	Version      int64   `json:"version"`
	Title        string  `json:"title"`
	Notes        *string `json:"notes"`
	Status       string  `json:"status"`
	FailureCause *string `json:"failure_cause,omitempty"`
}

// PreviewDigest is sha256 of the canonical {members:[…]}, members in source_key order (the list's visible_digest, the
// preview's snapshot_digest, the enable preview check).
func PreviewDigest(members []PreviewMember) string {
	if members == nil {
		members = []PreviewMember{}
	}
	return DigestOf(map[string]any{"members": members})
}

func previewMember(key, todoID, instance string, revision int64, row *TodoRow) PreviewMember {
	f := fieldsOf(row, revision)
	pm := PreviewMember{SourceKey: key, TodoID: todoID, InstanceID: instance, Version: f.Revision, Title: f.Title, Notes: f.Notes, Status: f.Status}
	if f.FailureCause != "" {
		c := f.FailureCause
		pm.FailureCause = &c
	}
	return pm
}

// MembersResult is one read of the list or the preview: the visible members, or why there are none.
type MembersResult struct {
	Scope   *ProjectTodoScope
	Members []PreviewMember
	Refused *ProjectTodoError
	Moved   bool // a member's memory snapshot is not of its locked row: retry once, then snapshot_moved
}

// ScopeMembers is the read of the list and the preview, bound to the memory snapshots snaps (by to-do id) the caller
// took holding the writer: one locking transaction: the scope's to-do rows FOR SHARE (id order) and their sync → scope
// → credential → mappings; then each live member in the project is checked against its snapshot (same row, same fields)
// and kept only when shown. Any member without a matching snapshot makes the whole read Moved: no mixed list is
// returned.
func (d *DB) ScopeMembers(ctx context.Context, p ProjectTodoPrincipal, pathBinding, manager, route string, snaps map[string]ProjectTodoSnap) (MembersResult, error) {
	var out MembersResult
	scopeID, err := d.scopeOfCredential(ctx, p.CredentialID)
	if pe, ok := AsProjectTodoError(err); ok {
		out.Refused = pe
		return out, nil
	} else if err != nil {
		return out, err
	}
	err = d.Transaction(ctx, func(tx pgx.Tx) error {
		out = MembersResult{}
		if err := projectTodoFence(ctx, tx); err != nil {
			return err
		}
		ids, err := scopeTodoIDs(ctx, tx, scopeID)
		if err != nil {
			return err
		}
		if err := lockTodosTx(ctx, tx, ids); err != nil {
			return err
		}
		s, err := lockScope(ctx, tx, scopeID, false)
		if err != nil {
			return err
		}
		c, err := lockCredential(ctx, tx, p.CredentialID)
		if err != nil {
			return err
		}
		if e := checkPrincipal(p, pathBinding, manager, route, c, s); e != nil {
			out.Refused = e
			return nil
		}
		out.Scope = s
		members, err := scopeMembersTx(ctx, tx, s.ID)
		if err != nil {
			return err
		}
		out.Members = []PreviewMember{}
		for _, m := range members {
			if m.Row == nil || m.Closed || m.Row.Project != s.Project {
				continue
			}
			snap := snaps[m.TodoID]
			if !snap.Present || snap.Fields != rowSnapDigest(m.Row) {
				out.Moved, out.Members = true, nil
				return nil
			}
			if snap.Shown {
				out.Members = append(out.Members, previewMember(m.SourceKey, m.TodoID, m.InstanceID, m.Revision, m.Row))
			}
		}
		return nil
	})
	return out, err
}

func scopeMembersTx(ctx context.Context, tx pgx.Tx, scopeID string) ([]ScopeMember, error) {
	rows, err := tx.Query(ctx, `SELECT m.source_key, m.todo_id, m.instance_id, m.origin_ref, i.revision, i.closed
		FROM project_todo_mappings m JOIN project_todo_instances i ON i.instance_id = m.instance_id
		WHERE m.scope_id = $1 ORDER BY m.source_key FOR SHARE OF m`, scopeID)
	if err != nil {
		return nil, err
	}
	members, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ScopeMember, error) {
		var m ScopeMember
		err := r.Scan(&m.SourceKey, &m.TodoID, &m.InstanceID, &m.OriginRef, &m.Revision, &m.Closed)
		return m, err
	})
	if err != nil {
		return nil, err
	}
	var live []string
	for _, m := range members {
		if !m.Closed {
			live = append(live, m.TodoID)
		}
	}
	rows, err = tx.Query(ctx, `SELECT `+todoColumns+` FROM `+todosTable+` WHERE id = ANY($1)`, live)
	if err != nil {
		return nil, err
	}
	todos, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*TodoRow, error) {
		var t TodoRow
		err := r.Scan(todoDest(&t)...)
		return &t, err
	})
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*TodoRow, len(todos))
	for _, t := range todos {
		byID[t.ID] = t
	}
	for i := range members {
		members[i].Row = byID[members[i].TodoID]
	}
	return members, nil
}

// ProjectTodoProjectionsOpen counts the scope's projections not yet refresh_scheduled (the list and the preview refuse
// while any is open, so no partial publication is shown).
func (d *DB) ProjectTodoProjectionsOpen(ctx context.Context, scope string) (int, error) {
	var n int
	err := d.pool.QueryRow(ctx, `SELECT count(*) FROM project_todo_projections WHERE scope_id = $1 AND state IN ('pending', 'projected', 'blocked')`, scope).Scan(&n)
	return n, err
}

// MemberFields are a member's current fields.
func MemberFields(m ScopeMember) ProjectTodoFields { return fieldsOf(m.Row, m.Revision) }

// ValidInstanceRef says whether s looks like an instance id.
func ValidInstanceRef(s string) bool { return reInstance.MatchString(s) }
