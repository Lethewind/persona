package lifecycleapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// DecisionRefMax bounds an extension's idempotency ref on POST /decisions.
	DecisionRefMax = 200
)

var (
	errOwnerCancelRequiresDevice         = errors.New("owner_cancel_decision_id requires one of the owner's signed-in full devices")
	errOwnerCancelRequiresDone           = errors.New("owner_cancel_decision_id requires done=true")
	errOwnerCancelConflictingEdits       = errors.New("owner_cancel_decision_id cannot be combined with other edits")
	errOwnerCancelIntentRequiresDevice   = errors.New("owner_cancel_intent requires one of the owner's signed-in full devices")
	errOwnerCancelIntentSource           = errors.New("owner_cancel_intent only supports manual source")
	errOwnerCancelIntentIdempotencyKey   = errors.New("idempotency_key must be at most 200 characters without control characters")
	errExpectedVersionNeedsCancelIntent  = errors.New("expected_version requires owner_cancel_intent")
	errIdempotencyKeyNeedsCancelIntent   = errors.New("idempotency_key requires owner_cancel_intent")
	errOwnerCancelIntentStoreUnsupported = errors.New("to-do store does not support atomic owner-cancel intent issuance")
)

type ownerCancelDecisionKey struct{}
type ownerCancelExpectedVersionKey struct{}

// OwnerCancelIntentStore is the narrow atomic persistence seam satisfied by *db.DB for
// full-device owner_cancel_intent issuance with optimistic version checking and idempotency.
type OwnerCancelIntentStore interface {
	IssueOwnerCancelIntent(
		ctx context.Context,
		id string,
		version *int64,
		plan func(db.TodoRow, []db.TodoDecisionRow, []db.TodoSupervisionRow) (db.TodoDecisionRow, bool, error),
	) (db.TodoDecisionRow, bool, error)
}

// OwnerCancelRecoveryStore is the narrow atomic persistence seam satisfied by *db.DB for
// direct App/HTTP explicit owner-cancellation recovery (cancel or delete with source audit).
type OwnerCancelRecoveryStore interface {
	RecoverTodoCancellation(
		ctx context.Context,
		id, reason string,
		version *int64,
		at time.Time,
		remove bool,
		verify func(db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow) (db.TodoDecisionRow, map[string][]int, error),
	) (*db.TodoRow, []db.TodoSupervisionRow, error)
}

// OwnPersonFullDevice reports whether r was relayed by the hub for one of the owner's own
// signed-in full devices (matching the hub's PersonHeader contract: never a hub master token,
// pairing code, extension, read-only/answer-only device, duplicated headers, or absent headers).
func OwnPersonFullDevice(r *http.Request) bool {
	if r == nil {
		return false
	}
	role, present, valid := assistantwire.SingleRoleHeader(r)
	if !present || !valid || role != "full" {
		return false
	}
	personCount := 0
	for k, vals := range r.Header {
		switch {
		case strings.EqualFold(k, assistantwire.ExtensionHeader):
			for _, v := range vals {
				if strings.TrimSpace(v) != "" {
					return false
				}
			}
		case strings.EqualFold(k, assistantwire.PersonHeader):
			for _, v := range vals {
				if strings.TrimSpace(v) != "1" {
					return false
				}
				personCount++
			}
		}
	}
	return personCount == 1
}

// DecisionOrigin sets row's source and provenance from the caller's role and extension identity:
// a device writes manual (default) or outcome; an extension writes outcome only with optional ref.
func DecisionOrigin(r *http.Request, row *db.TodoDecisionRow, source, ref string) error {
	ext := strings.TrimSpace(r.Header.Get(assistantwire.ExtensionHeader))
	if r.Header.Get(assistantwire.RoleHeader) == "extension" {
		if ext == "" {
			return errors.New("extension unknown")
		}
	} else if ext != "" {
		return errors.New("extension identity requires extension role")
	}
	switch {
	case source == "" && ext != "", source == db.DecisionOutcome:
		row.Source = db.DecisionOutcome
	case source == "" || source == db.DecisionManual:
		if ext != "" {
			return errors.New("an extension writes outcomes only")
		}
	default:
		return errors.New("source must be manual or outcome")
	}
	if ext == "" {
		if ref != "" {
			return errors.New("ref is an extension's")
		}
		return nil
	}
	if row.SupersedesID != "" {
		return errors.New("an extension cannot supersede a decision")
	}
	if strings.Contains(ref, "#") || utf8.RuneCountInString(ref) > DecisionRefMax {
		return fmt.Errorf("ref must be at most %d characters without '#'", DecisionRefMax)
	}
	row.SourceMachine = "extension:" + ext
	if ref != "" {
		row.SourceMessage = "ext:" + ext + ":" + ref
	}
	return nil
}

// ServeTodoDecisionCreate handles POST /api/v1/todos/{id}/decisions and POST /api/v1/tasks/{id}/decisions,
// supporting manual/outcome/reported entries as well as full-device owner_cancel_intent issuance.
func ServeTodoDecisionCreate(
	writer func(*http.Request) bool,
	prepare func(context.Context, http.ResponseWriter) (store any, ok bool),
	exists func(string) bool,
	reportConcern func(http.ResponseWriter, *http.Request, string, string),
	newID func() string,
	now func() time.Time,
	clipText func(string) string,
	saveRegular func(context.Context, any, db.TodoDecisionRow) (bool, error),
	onIntentInserted func(context.Context, db.TodoDecisionRow),
	writeErr func(http.ResponseWriter, error),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		store, ok := prepare(r.Context(), w)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if !exists(id) {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		var in struct {
			Question          string `json:"question"`
			Choice            string `json:"choice"`
			Reason            string `json:"reason"`
			SupersedesID      string `json:"supersedes_id"`
			Source            string `json:"source"`
			Ref               string `json:"ref"`
			OwnerCancelIntent bool   `json:"owner_cancel_intent"`
			ExpectedVersion   *int64 `json:"expected_version"`
			IdempotencyKey    string `json:"idempotency_key"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		idempotencyKey := strings.TrimSpace(in.IdempotencyKey)
		if in.OwnerCancelIntent {
			if !OwnPersonFullDevice(r) {
				apierr.Write(w, http.StatusForbidden, errOwnerCancelIntentRequiresDevice)
				return
			}
			if in.ExpectedVersion != nil && *in.ExpectedVersion < 0 {
				apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
				return
			}
			if src := strings.TrimSpace(in.Source); src != "" && src != db.DecisionManual {
				apierr.Write(w, http.StatusBadRequest, errOwnerCancelIntentSource)
				return
			}
			if strings.TrimSpace(in.Ref) != "" {
				apierr.Write(w, http.StatusBadRequest, errors.New("ref is an extension's"))
				return
			}
			if !validOwnerCancelIdempotencyKey(idempotencyKey) {
				apierr.Write(w, http.StatusBadRequest, errOwnerCancelIntentIdempotencyKey)
				return
			}
			intentStore, ok := store.(OwnerCancelIntentStore)
			if !ok {
				apierr.WriteCode(w, http.StatusServiceUnavailable, "store_unavailable", errOwnerCancelIntentStoreUnsupported)
				return
			}
			supersedesID := strings.TrimSpace(in.SupersedesID)
			saved, inserted, err := intentStore.IssueOwnerCancelIntent(r.Context(), id, in.ExpectedVersion,
				func(cur db.TodoRow, decisions []db.TodoDecisionRow, sources []db.TodoSupervisionRow) (db.TodoDecisionRow, bool, error) {
					return taskapp.PlanOwnerCancelIntent(cur, decisions, sources, newID(), clipText(in.Question), clipText(in.Choice), clipText(in.Reason), supersedesID, idempotencyKey, now())
				})
			if err != nil {
				writeOwnerCancelIntentError(w, err)
				return
			}
			if inserted && onIntentInserted != nil {
				onIntentInserted(r.Context(), saved)
			}
			apierr.WriteJSON(w, map[string]any{"decision": saved, "inserted": inserted})
			return
		}
		if in.ExpectedVersion != nil {
			if *in.ExpectedVersion < 0 {
				apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
				return
			}
			apierr.Write(w, http.StatusBadRequest, errExpectedVersionNeedsCancelIntent)
			return
		}
		if idempotencyKey != "" {
			apierr.Write(w, http.StatusBadRequest, errIdempotencyKeyNeedsCancelIntent)
			return
		}
		if strings.TrimSpace(in.Source) == db.DecisionReported {
			reportConcern(w, r, id, in.Choice)
			return
		}
		row := db.TodoDecisionRow{
			ID:           newID(),
			TodoID:       id,
			Question:     clipText(in.Question),
			Choice:       clipText(in.Choice),
			Reason:       clipText(in.Reason),
			Source:       db.DecisionManual,
			SupersedesID: strings.TrimSpace(in.SupersedesID),
			CreatedAt:    now(),
		}
		if err := DecisionOrigin(r, &row, strings.TrimSpace(in.Source), strings.TrimSpace(in.Ref)); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		// This legacy manual route has no trusted card options. Never accept a scope from the request.
		if _, isDrop := taskapp.FindingDropIDs(row.Question); isDrop && OwnPersonFullDevice(r) &&
			row.Source == db.DecisionManual && row.SourceMachine == "" && row.Choice == "Drop" {
			// A model can relay an answer and write a manual decision, but this
			// provenance is minted only for a direct owner-app decision.
			row.SourceMessage = taskapp.FindingOwnerDecisionPrefix + row.ID
		}
		if row.Question == "" || row.Choice == "" {
			apierr.Write(w, http.StatusBadRequest, errors.New("question and choice cannot be empty"))
			return
		}
		inserted, err := saveRegular(r.Context(), store, row)
		if err != nil {
			writeErr(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]any{"decision": row, "inserted": inserted})
	}
}

func validOwnerCancelIdempotencyKey(key string) bool {
	if utf8.RuneCountInString(key) > DecisionRefMax {
		return false
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func writeOwnerCancelIntentError(w http.ResponseWriter, err error) {
	if WriteVersionConflict(w, err) {
		return
	}
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		apierr.Write(w, http.StatusNotFound, db.ErrTodoNotFound)
	case errors.Is(err, db.ErrInvalidExpectedVersion):
		apierr.Write(w, http.StatusBadRequest, err)
	case errors.Is(err, db.ErrConcernUnreported):
		apierr.Write(w, http.StatusConflict, err)
	case errors.Is(err, db.ErrTodoStateConflict), errors.Is(err, db.ErrTodoSupervisionChanged):
		apierr.WriteCode(w, http.StatusConflict, "state_conflict", err)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// WithOwnerCancelDecision attaches an explicit owner_cancel_decision_id to ctx.
func WithOwnerCancelDecision(ctx context.Context, decisionID string) context.Context {
	decisionID = strings.TrimSpace(decisionID)
	if decisionID == "" {
		return ctx
	}
	return context.WithValue(ctx, ownerCancelDecisionKey{}, decisionID)
}

// OwnerCancelDecision returns the explicit owner_cancel_decision_id attached to ctx, or "".
func OwnerCancelDecision(ctx context.Context) string {
	id, _ := ctx.Value(ownerCancelDecisionKey{}).(string)
	return id
}

// WithOwnerCancelExpectedVersion attaches an optional expected_version for delete recovery to ctx.
func WithOwnerCancelExpectedVersion(ctx context.Context, version *int64) context.Context {
	if version == nil {
		return ctx
	}
	v := *version
	return context.WithValue(ctx, ownerCancelExpectedVersionKey{}, &v)
}

// OwnerCancelExpectedVersion returns the optional expected_version attached for delete recovery.
func OwnerCancelExpectedVersion(ctx context.Context) *int64 {
	v, _ := ctx.Value(ownerCancelExpectedVersionKey{}).(*int64)
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func hasNonClosePatchEdits(e db.TodoEdit, project *string, partOf, after json.RawMessage, ownerRequested, ownerPriorityOverride *bool, itemType *string) bool {
	return e.Title != nil || e.Notes != nil || e.InboxItem != nil || project != nil || len(partOf) > 0 || len(after) > 0 ||
		e.RequireAcceptedAfter != nil || ownerRequested != nil || ownerPriorityOverride != nil || e.OwnerPriorityOverride != nil ||
		e.SetResponsible || e.SetDue || e.SetRemind || e.Priority != nil || e.Origin != nil || e.Quiet != nil ||
		e.PersonalFields != nil || e.RestartWorkAt != nil || e.ConversationID != nil ||
		e.WaitingKind != nil || e.WaitingOn != nil || itemType != nil || e.ItemType != nil ||
		e.Audience != nil || e.DirectionID != nil
}

func parseDeleteOwnerCancel(w http.ResponseWriter, r *http.Request) (decisionID string, expectedVersion *int64, ok bool) {
	query := r.URL.Query()
	var qDecision string
	for _, raw := range query["owner_cancel_decision_id"] {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if qDecision != "" && qDecision != id {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
			return "", nil, false
		}
		qDecision = id
	}
	var qVersion *int64
	for _, raw := range query["expected_version"] {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
			return "", nil, false
		}
		if qVersion == nil {
			qVersion = &v
		} else if *qVersion != v {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
			return "", nil, false
		}
	}
	var body struct {
		OwnerCancelDecisionID string `json:"owner_cancel_decision_id"`
		ExpectedVersion       *int64 `json:"expected_version"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxCancelBodyBytes)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			apierr.Write(w, http.StatusBadRequest, err)
			return "", nil, false
		}
	}
	bodyDecision := strings.TrimSpace(body.OwnerCancelDecisionID)
	if body.ExpectedVersion != nil && *body.ExpectedVersion < 0 {
		apierr.Write(w, http.StatusBadRequest, db.ErrInvalidExpectedVersion)
		return "", nil, false
	}
	if qDecision != "" && bodyDecision != "" && qDecision != bodyDecision {
		apierr.Write(w, http.StatusBadRequest, errors.New("conflicting owner_cancel_decision_id in query and body"))
		return "", nil, false
	}
	if qVersion != nil && body.ExpectedVersion != nil && *qVersion != *body.ExpectedVersion {
		apierr.Write(w, http.StatusBadRequest, errors.New("conflicting expected_version in query and body"))
		return "", nil, false
	}
	decisionID = qDecision
	if decisionID == "" {
		decisionID = bodyDecision
	}
	expectedVersion = qVersion
	if expectedVersion == nil {
		expectedVersion = body.ExpectedVersion
	}
	if decisionID != "" {
		if !OwnPersonFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, errOwnerCancelRequiresDevice)
			return "", nil, false
		}
		return decisionID, expectedVersion, true
	}
	if expectedVersion != nil {
		apierr.Write(w, http.StatusBadRequest, errors.New("expected_version on delete requires owner_cancel_decision_id"))
		return "", nil, false
	}
	return "", nil, true
}

// ExecuteOwnerCancelRecovery executes atomic owner-cancellation recovery against OwnerCancelRecoveryStore
// when supported, fails closed if a DB-backed store lacks atomic recovery, or runs in-memory verification
// and patching for store-less unit tests.
func ExecuteOwnerCancelRecovery(
	ctx context.Context,
	store any,
	hasDB bool,
	id, reason string,
	expectedVersion *int64,
	at time.Time,
	remove bool,
	decisionID, askPrefix, timeLayout string,
	loadInMemory func() (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error),
) (*db.TodoRow, []db.TodoSupervisionRow, error) {
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > db.MaxTodoWaitingOnLen {
		return nil, nil, assistantwire.ErrTodoCancelReasonTooLong
	}
	verify := func(cur db.TodoRow, childSup *db.TodoSupervisionRow, decisions []db.TodoDecisionRow, askRaw json.RawMessage, sources []db.TodoSupervisionRow) (db.TodoDecisionRow, map[string][]int, error) {
		return taskapp.VerifyDirectOwnerCancelRecovery(cur, childSup, decisions, askRaw, sources, decisionID, askPrefix, timeLayout)
	}
	if st, ok := store.(OwnerCancelRecoveryStore); ok {
		return st.RecoverTodoCancellation(ctx, id, reason, expectedVersion, at, remove, verify)
	}
	if hasDB {
		return nil, nil, errors.New("to-do store does not support atomic owner-cancellation recovery")
	}
	cur, childSup, decisions, askRaw, sources, err := loadInMemory()
	if err != nil {
		return nil, nil, err
	}
	if err := db.CheckExpectedVersion(expectedVersion, cur.StateRevision); err != nil {
		return nil, nil, err
	}
	slices.SortFunc(sources, func(a, b db.TodoSupervisionRow) int { return strings.Compare(a.TodoID, b.TodoID) })
	decision, items, err := verify(cur, childSup, decisions, askRaw, sources)
	if err != nil {
		return nil, nil, err
	}
	stamp := db.MonotonicTodoRecoveryTimestamp(at, cur, decisions, decision)
	updated := make([]db.TodoSupervisionRow, 0, len(sources))
	for _, src := range sources {
		patched, err := PatchSourceSupervisionForOwnerCancel(src, items[src.TodoID], id, decision, stamp, remove)
		if err != nil {
			return nil, nil, err
		}
		updated = append(updated, patched)
	}
	if !remove && cur.DoneBy != db.DoneByCancelled {
		cur.ProjectCancelled(reason, stamp)
	}
	return &cur, updated, nil
}

// PatchSourceSupervisionForOwnerCancel patches only owner_abandoned_follow_ups (and
// deleted_abandoned_follow_ups when remove is true) on the specified item indexes while
// preserving all other fields and strictly advancing UpdatedAt.
func PatchSourceSupervisionForOwnerCancel(src db.TodoSupervisionRow, indexes []int, childID string, decision db.TodoDecisionRow, at time.Time, remove bool) (db.TodoSupervisionRow, error) {
	var doc map[string]any
	if err := json.Unmarshal(src.InvestigationFindings, &doc); err != nil {
		return db.TodoSupervisionRow{}, db.ErrTodoSupervisionChanged
	}
	rawItems, ok := doc["items"].([]any)
	if !ok {
		return db.TodoSupervisionRow{}, db.ErrTodoSupervisionChanged
	}
	decision.CreatedAt = decision.CreatedAt.UTC()
	decBytes, err := json.Marshal(decision)
	if err != nil {
		return db.TodoSupervisionRow{}, err
	}
	var decVal any
	if err := json.Unmarshal(decBytes, &decVal); err != nil {
		return db.TodoSupervisionRow{}, err
	}
	for _, idx := range indexes {
		if idx < 0 || idx >= len(rawItems) {
			return db.TodoSupervisionRow{}, db.ErrTodoSupervisionChanged
		}
		item, ok := rawItems[idx].(map[string]any)
		if !ok {
			return db.TodoSupervisionRow{}, db.ErrTodoSupervisionChanged
		}
		abandoned, _ := item["owner_abandoned_follow_ups"].(map[string]any)
		if abandoned == nil {
			abandoned = map[string]any{}
		}
		abandoned[childID] = decVal
		item["owner_abandoned_follow_ups"] = abandoned
		if remove {
			deleted, _ := item["deleted_abandoned_follow_ups"].(map[string]any)
			if deleted == nil {
				deleted = map[string]any{}
			}
			deleted[childID] = decision.ID
			item["deleted_abandoned_follow_ups"] = deleted
		} else if deleted, ok := item["deleted_abandoned_follow_ups"].(map[string]any); ok {
			delete(deleted, childID)
			if len(deleted) == 0 {
				delete(item, "deleted_abandoned_follow_ups")
			} else {
				item["deleted_abandoned_follow_ups"] = deleted
			}
		}
	}
	nextRaw, err := json.Marshal(doc)
	if err != nil {
		return db.TodoSupervisionRow{}, err
	}
	stamp := at.UTC().Truncate(time.Microsecond)
	if !stamp.After(src.UpdatedAt) {
		stamp = src.UpdatedAt.Add(time.Microsecond)
	}
	src.InvestigationFindings = nextRaw
	src.UpdatedAt = stamp
	return src, nil
}

// RunOwnerCancelRecovery executes the full direct owner-cancellation recovery flow
// (load, warm, CAS, concern check, manual-close guard, outward delete guard, outside
// withdrawal commit/rollback, atomic persistence, and publish) with narrow callbacks.
func RunOwnerCancelRecovery[T any](
	ctx context.Context,
	store any,
	hasDB bool,
	id, reason string,
	expectedVersion *int64,
	decisionID, askPrefix, timeLayout string,
	remove, checkManualClose bool,
	prepare func() (T, func(), func(context.Context) error, func(context.Context), func(context.Context), error),
	lock func() (unlockSupervise, unlockWriting func()),
	readBase func() (T, int64, bool, bool, bool),
	evalClose func(T) (string, bool, error),
	checkOutward func(T) error,
	loadInMemory func(T) (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error),
	publish func(T, *db.TodoRow, []db.TodoSupervisionRow, string, time.Time, func(), func()) (T, error),
) (T, error) {
	var zero T
	cur, releaseOW, commitOW, rollbackOW, notifyOW, err := prepare()
	if err != nil {
		return zero, err
	}
	defer releaseOW()
	unlockSupRaw, unlockWriteRaw := lock()
	supUnlocked, writeUnlocked := false, false
	unlockSup := func() {
		if !supUnlocked {
			supUnlocked = true
			unlockSupRaw()
		}
	}
	unlockWrite := func() {
		if !writeUnlocked {
			writeUnlocked = true
			unlockWriteRaw()
		}
	}
	safeUnlock := func() {
		unlockSup()
		unlockWrite()
	}
	base, rev, isConcern, open, ok := readBase()
	if !ok {
		safeUnlock()
		return zero, db.ErrTodoNotFound
	}
	if err := CheckCancelCAS(ctx, store, id, expectedVersion, rev); err != nil {
		safeUnlock()
		return zero, err
	}
	if isConcern {
		safeUnlock()
		if open {
			return zero, db.ErrConcernUnreported
		}
		return zero, db.ErrTodoStateConflict
	}
	if checkManualClose {
		forcedReason, forced, err := evalClose(base)
		if err != nil {
			safeUnlock()
			return zero, err
		}
		if forced {
			reason = forcedReason
		}
	}
	if remove {
		if err := checkOutward(base); err != nil {
			safeUnlock()
			return zero, err
		}
	}
	if err := commitOW(ctx); err != nil {
		safeUnlock()
		return zero, err
	}
	row, updatedSources, err := ExecuteOwnerCancelRecovery(ctx, store, hasDB, id, reason, expectedVersion, time.Time{}, remove, decisionID, askPrefix, timeLayout, func() (db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow, json.RawMessage, []db.TodoSupervisionRow, error) {
		return loadInMemory(base)
	})
	if err != nil {
		rollbackOW(ctx)
		safeUnlock()
		return zero, err
	}
	publishedAt := time.Now().UTC()
	if row != nil && !row.UpdatedAt.IsZero() && !publishedAt.After(row.UpdatedAt) {
		publishedAt = row.UpdatedAt.UTC()
	}
	if !remove && row != nil && row.DoneAt != nil && !row.DoneAt.IsZero() {
		publishedAt = row.DoneAt.UTC()
	}
	out, err := publish(cur, row, updatedSources, reason, publishedAt, unlockSup, unlockWrite)
	safeUnlock()
	releaseOW()
	notifyOW(ctx)
	return out, err
}

// RunDirectCancel executes the direct cancellation flow (load, outside withdrawal, CAS,
// concern check, guard, ExecuteCancelGuarded, rollback, and publish) with narrow callbacks.
func RunDirectCancel[T any](
	ctx context.Context,
	store any,
	id, reason string,
	expectedVersion *int64,
	prepare func() (T, func(), func(context.Context) error, func(context.Context), func(context.Context), error),
	lock func() func(),
	readBase func() (T, int64, bool, bool, bool, bool),
	checkReceived func(T) error,
	readRow func(T) (db.TodoRow, bool, bool),
	guard func(T) func(context.Context, db.TodoRow, *db.TodoSupervisionRow, []db.TodoDecisionRow) error,
	publish func(T, *db.TodoRow, time.Time, func()) T,
) (T, error) {
	var zero T
	cur, releaseOW, commitOW, rollbackOW, notifyOW, err := prepare()
	if err != nil {
		return zero, err
	}
	defer releaseOW()
	unlock := lock()
	unlocked := false
	safeUnlock := func() {
		if !unlocked {
			unlocked = true
			unlock()
		}
	}
	base, rev, isConcern, open, closedForGood, ok := readBase()
	if !ok {
		safeUnlock()
		return zero, db.ErrTodoNotFound
	}
	if err := CheckCancelCAS(ctx, store, id, expectedVersion, rev); err != nil {
		safeUnlock()
		return zero, err
	}
	if isConcern && open {
		safeUnlock()
		return zero, db.ErrConcernUnreported
	}
	if !closedForGood {
		if err := checkReceived(base); err != nil {
			safeUnlock()
			return zero, err
		}
	}
	if err := commitOW(ctx); err != nil {
		safeUnlock()
		return zero, err
	}
	now := time.Now().UTC()
	row, err := ExecuteCancelGuarded(ctx, store, id, reason, expectedVersion, now, func() (db.TodoRow, bool, bool) {
		return readRow(base)
	}, guard(base))
	if err != nil {
		rollbackOW(ctx)
		safeUnlock()
		return zero, err
	}
	out := publish(cur, row, now, safeUnlock)
	safeUnlock()
	releaseOW()
	notifyOW(ctx)
	return out, nil
}

// CollectUniqueSourceRows deduplicates source parent IDs and collects their supervision rows.
func CollectUniqueSourceRows(parentIDs []string, read func(string) (db.TodoSupervisionRow, bool)) []db.TodoSupervisionRow {
	seen, out := make(map[string]bool, len(parentIDs)), []db.TodoSupervisionRow(nil)
	for _, pid := range parentIDs {
		if seen[pid] {
			continue
		}
		seen[pid] = true
		if row, ok := read(pid); ok {
			out = append(out, row)
		}
	}
	return out
}

// MarshalOptionalJSON marshals v to JSON when ok is true, or returns nil otherwise.
func MarshalOptionalJSON(v any, ok bool) (json.RawMessage, error) {
	if !ok {
		return nil, nil
	}
	raw, err := json.Marshal(v)
	return raw, err
}

// ArchiveDeletedFollowUpAbandonments deduplicates parent IDs and marks (mark=true) or clears
// (mark=false) deleted owner abandonment entries across every source parent in order.
func ArchiveDeletedFollowUpAbandonments(parents []string, apply func(parentID string, now time.Time) (bool, error)) ([]string, error) {
	slices.Sort(parents)
	parents = slices.Compact(parents)
	now, done := time.Now().UTC(), []string(nil)
	for _, pid := range parents {
		changed, err := apply(pid, now)
		if err != nil {
			return done, err
		}
		if changed {
			done = append(done, pid)
		}
	}
	return done, nil
}

// ServePatch handles the HTTP request/error boundary for PATCH /api/v1/todos/{id} and PATCH /api/v1/tasks/{id}.
func ServePatch(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	readMeta func(string) (ownerRequested bool, waitingKind, waitingOn string, ok bool),
	apply func(ctx context.Context, w http.ResponseWriter, r *http.Request, id string, e db.TodoEdit, project *string, partOf, after json.RawMessage, ownerCancelID string, closeWarnings *[]assistantwire.TodoCloseBlocker) (handled bool, err error),
	isStoreErr, isOutsidePending, isCloseHold, isPieceErr func(error) bool,
	notifyBlocked func(context.Context, *http.Request, string, *bool, error),
	sanitizePiece func(context.Context, http.ResponseWriter, *http.Request, string, json.RawMessage, json.RawMessage) (error, bool),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		id := r.PathValue("id")
		ownerReq, waitKind, waitOn, ok := readMeta(id)
		if !ok {
			routes.WriteTaskItemNotFound(w, r)
			return
		}
		e, inProject, inPartOf, inAfter, inForce, inForceReason, ownerCancelID, inRequireGuard, parsed := ParsePatchRequest(
			w, r, requestrole.Full(r), ownerReq, waitKind, waitOn)
		if !parsed {
			return
		}
		ctx := r.Context()
		var closeWarnings []assistantwire.TodoCloseBlocker
		if e.Done != nil && *e.Done {
			ext := r.Header.Get(assistantwire.RoleHeader) == "extension"
			var err error
			ctx, err = WithManualClose(ctx, requestrole.Full(r) && !ext, inRequireGuard, inForce, inForceReason, func(warnings []assistantwire.TodoCloseBlocker) {
				closeWarnings = warnings
			})
			if err != nil {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		} else if err := ValidateNonCloseForce(inForce, inForceReason); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		handled, err := apply(ctx, w, r, id, e, inProject, inPartOf, inAfter, ownerCancelID, &closeWarnings)
		if handled || err == nil {
			return
		}
		WritePatchError(w, r, err, isStoreErr, isOutsidePending, isCloseHold, isPieceErr,
			func() { notifyBlocked(ctx, r, id, e.Done, err) },
			func() (error, bool) { return sanitizePiece(ctx, w, r, id, inPartOf, inAfter) })
	}
}

// ServeCreate handles the shared role/readability/error shell for POST /api/v1/todos and POST /api/v1/tasks.
func ServeCreate(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	create func(ctx context.Context, w http.ResponseWriter, r *http.Request, core bool) error,
	errConcernNoStore error,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		err := create(r.Context(), w, r, r.Pattern == assistantwire.RouteTaskCreate)
		if err == nil {
			return
		}
		if errors.Is(err, errConcernNoStore) {
			apierr.Write(w, http.StatusServiceUnavailable, err)
			return
		}
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}

// FormatReminderText formats a reminder title and body for push and channel delivery.
func FormatReminderText(l i18n.Lang, loc *time.Location, title, due string, overdue bool, notes, sep string, at, now time.Time, lateThreshold time.Duration) (string, string) {
	var parts []string
	if due != "" {
		key := "assistant-todos.remind_due"
		if overdue {
			key = "assistant-todos.remind_overdue"
		}
		parts = append(parts, i18n.T(l, key, i18n.Args{"when": due}))
	}
	if strings.TrimSpace(notes) != "" {
		parts = append(parts, notes)
	}
	if now.Sub(at) > lateThreshold {
		parts = append(parts, i18n.T(l, "assistant-todos.remind_late", i18n.Args{"when": at.In(loc).Format("01-02 15:04")}))
	}
	if len(parts) == 0 {
		parts = append(parts, i18n.T(l, "assistant-todos.remind_body"))
	}
	return textfmt.Clip(title, 120), strings.Join(parts, sep)
}

// ServeBindAgent handles the shared role/readability/target-state shell for PUT /api/v1/{todos,tasks}/{id}/agents/{mid}/{sid}.
func ServeBindAgent(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	readState func(id string) (done, ok bool),
	bind func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		todoID, mid, sid := r.PathValue("id"), r.PathValue("mid"), r.PathValue("sid")
		done, ok := readState(todoID)
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		if done {
			apierr.Write(w, http.StatusConflict, errors.New("todo is already completed"))
			return
		}
		bind(w, r, todoID, mid, sid)
	}
}

// ServeUnbindAgent handles the shared role/readability/target-lookup shell for DELETE /api/v1/{todos,tasks}/{id}/agents/{mid}/{sid}.
func ServeUnbindAgent(
	writer func(*http.Request) bool,
	readable func(context.Context, http.ResponseWriter) bool,
	hasAgent func(todoID, mid, sid string) (todoOK, agentOK bool),
	loadWork func(context.Context) bool,
	unbind func(w http.ResponseWriter, r *http.Request, todoID, mid, sid string),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writer(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !readable(r.Context(), w) {
			return
		}
		todoID, mid, sid := r.PathValue("id"), r.PathValue("mid"), r.PathValue("sid")
		todoOK, agentOK := hasAgent(todoID, mid, sid)
		if !todoOK {
			apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
			return
		}
		if !agentOK {
			apierr.Write(w, http.StatusNotFound, errors.New("agent link not found"))
			return
		}
		if !loadWork(r.Context()) {
			apierr.Write(w, http.StatusServiceUnavailable, errors.New("the agents' work could not be read yet"))
			return
		}
		unbind(w, r, todoID, mid, sid)
	}
}

// EvalManualClose evaluates manual close blockers and fallback activity checks for PATCH close and recovery.
func EvalManualClose[W any](
	ctx context.Context,
	id string,
	checkActivity bool,
	snapshot func(time.Time) (W, []assistantwire.TodoCloseBlocker),
	recordWork func(W),
	snapshotErr func(time.Time) error,
	unconfirmedErr func() error,
) (string, bool, error) {
	at := time.Now()
	work, blockers := snapshot(at)
	active, forced, forcedReason, err := CheckManualCloseContext(ctx, id, blockers)
	if err != nil {
		return "", false, err
	}
	if active {
		if recordWork != nil {
			recordWork(work)
		}
		return forcedReason, forced, nil
	}
	if checkActivity {
		return "", false, snapshotErr(at)
	}
	return "", false, unconfirmedErr()
}

// RunReminderLoop runs a wakeable polling loop that sleeps up to idle between due checks.
func RunReminderLoop(ctx context.Context, wake <-chan struct{}, idle time.Duration, ready func() bool, nextDue func(time.Time) time.Time) {
	for ctx.Err() == nil {
		wait := idle
		if ready() {
			if next := nextDue(time.Now()); !next.IsZero() {
				wait = min(wait, max(time.Until(next), 50*time.Millisecond))
			}
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// DispatchDueReminders scans reminder candidates, returns the earliest future reminder time,
// and invokes fire in chronological order for all due items unless standby is true.
func DispatchDueReminders(now time.Time, scan func(visit func(id string, remindAt, remindedAt, doneAt *time.Time)), standby func() bool, fire func(id string, at time.Time)) time.Time {
	type due struct {
		id string
		at time.Time
	}
	var dues []due
	var next time.Time
	scan(func(id string, remindAt, remindedAt, doneAt *time.Time) {
		if remindAt == nil || remindedAt != nil || doneAt != nil {
			return
		}
		if !remindAt.After(now) {
			dues = append(dues, due{id, *remindAt})
		} else if next.IsZero() || remindAt.Before(next) {
			next = *remindAt
		}
	})
	if len(dues) == 0 || standby() {
		return next
	}
	slices.SortFunc(dues, func(a, b due) int { return a.at.Compare(b.at) })
	for _, d := range dues {
		fire(d.id, d.at)
	}
	return next
}
