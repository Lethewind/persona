package personaltodos

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/reqbody"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

type service struct {
	port   modapi.PersonalTodoPort
	source personalTodoSource
	rev    personalTodoListRevision
	etags  *listETagState
	logf   func(string, ...any)
	// now is the clock the list's due buckets read; nil is the machine's.
	now func() time.Time
}

func (s service) listRevision(ctx context.Context) (string, bool) {
	if s.rev != nil {
		return s.rev.ListRevision(ctx)
	}
	if rev, ok := s.port.(personalTodoListRevision); ok {
		return rev.ListRevision(ctx)
	}
	return "", false
}

// personalTodoSource is the optional idempotent source command the same ledger implements. It stays a module-local
// capability assertion because the public module port only grows through the extension SDK's own review.
type personalTodoSource interface {
	CreateFromSource(ctx context.Context, scope string, in assistantwire.SourceTodoRequest) (assistantwire.SourceTodoReply, error)
}

func (s service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

type createItemRequest struct {
	modapi.PersonalTodoPlan
	Title string `json:"title"`
	Notes string `json:"notes"`
}

type itemResponse struct {
	Item modapi.PersonalTodo `json:"item"`
}

type listResponse struct {
	Items []modapi.PersonalTodo `json:"items"`
	// Due is the active items by when they are due (dueGroups), on the list route; the assistant's tool reads no due.
	Due *assistantwire.TodoBoardDue `json:"due,omitempty"`
}

// roleAllowed admits an absent in-process role or a single role in roles.
func roleAllowed(r *http.Request, roles ...string) bool {
	role, present, valid := assistantwire.SingleRoleHeader(r)
	return valid && (!present || slices.Contains(roles, role))
}

func (s service) roleRoute(next http.HandlerFunc, allow func(*http.Request) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !allow(r) {
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		if s.port == nil {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		next(w, r)
	}
}

func (s service) ownerRoute(next http.HandlerFunc) http.HandlerFunc {
	return s.roleRoute(next, func(r *http.Request) bool { return roleAllowed(r, "full") })
}

// readRoute additionally admits the single canonical "extension" role for the
// items collection; the hub has already checked the todos.read scope.
func (s service) readRoute(next http.HandlerFunc) http.HandlerFunc {
	return s.roleRoute(next, func(r *http.Request) bool { return roleAllowed(r, "full", "extension") })
}

// writeRoute admits the owner and a scoped extension for source creation and item content writes.
func (s service) writeRoute(next http.HandlerFunc) http.HandlerFunc {
	return s.roleRoute(next, func(r *http.Request) bool { return roleAllowed(r, "full", "extension") })
}

func (s service) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope := "full"
	// Only a valid extension role (readRoute already scope-checked it) gets the HideFromExtensions scope.
	if role, _, valid := assistantwire.SingleRoleHeader(r); valid && role == "extension" {
		scope = "extension"
		ctx = modapi.WithPersonalTodoExtensionScope(ctx)
	}
	now := s.clock()
	loc := s.port.Location(r.Context())
	dayBucket := listDayBucket(now, loc)

	portRev, hasRev := s.listRevision(ctx)
	writeRev := s.etags.WriteRev()
	var baseKey string
	if hasRev && portRev != "" {
		baseKey = reqbody.ListETagBaseKey(scope, portRev, writeRev, dayBucket)
		if tag, ok := s.etags.Match(scope, baseKey, now); ok &&
			assistantwire.WeakETagMatches(r.Header.Values("If-None-Match"), tag) {
			writeNotModified(w, tag)
			return
		}
	}

	result, err := s.listItems(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	due := modapi.PersonalTodoDueGroups(result.Items, now, loc)
	result.Due = &due

	var tag string
	if hasRev && portRev != "" {
		if afterRev, afterOK := s.listRevision(ctx); afterOK && afterRev == portRev && s.etags.WriteRev() == writeRev {
			tag = listRevisionETag(baseKey, due.NextBoundary)
			s.etags.Store(scope, baseKey, due.NextBoundary, tag)
			if assistantwire.WeakETagMatches(r.Header.Values("If-None-Match"), tag) {
				writeNotModified(w, tag)
				return
			}
		}
	}

	raw, err := reqbody.MarshalJSONLine(result)
	if err != nil {
		s.fail(w, err)
		return
	}
	if tag == "" {
		tag = listBodyETag(scope, dayBucket, raw)
	}
	writeTaggedJSON(w, r, tag, raw)
}

func (s service) listItems(ctx context.Context) (listResponse, error) {
	items, err := s.port.List(ctx)
	if err != nil {
		return listResponse{}, err
	}
	items = slices.DeleteFunc(items, func(item modapi.PersonalTodo) bool { return item.ScheduleOnly })
	slices.SortFunc(items, func(a, b modapi.PersonalTodo) int {
		if byTime := b.CreatedAt.Compare(a.CreatedAt); byTime != 0 {
			return byTime
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return listResponse{Items: items}, nil
}

func itemID(r *http.Request) modapi.PersonalTodoID { return modapi.PersonalTodoID(r.PathValue("id")) }

func (s service) get(w http.ResponseWriter, r *http.Request) {
	item, err := s.port.Get(r.Context(), itemID(r))
	s.answerItem(w, http.StatusOK, item, err)
}

func (s service) create(w http.ResponseWriter, r *http.Request) {
	var in createItemRequest
	if err := decodeBody(w, r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	ctx := r.Context()
	if role, _, valid := assistantwire.SingleRoleHeader(r); valid && role == "extension" {
		ctx = modapi.WithPersonalTodoExtensionScope(ctx)
	}
	item, err := s.port.Create(ctx, in.Title, in.Notes, in.PersonalTodoPlan)
	s.answerMutation(w, http.StatusCreated, item, err)
}

func (s service) fromSource(w http.ResponseWriter, r *http.Request) {
	scope, ok := sourceScope(r)
	if !ok {
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	if s.source == nil {
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	var in assistantwire.SourceTodoRequest
	if err := decodeBody(w, r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	reply, err := s.source.CreateFromSource(r.Context(), scope, in)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.etags.BumpWrite()
	writeJSON(w, http.StatusOK, reply)
}

func sourceScope(r *http.Request) (string, bool) { return reqbody.SourceScope(r) }

func (s service) edit(w http.ResponseWriter, r *http.Request) {
	var patch struct {
		modapi.PersonalTodoEdit
		Version reqbody.ExpectedVersion `json:"expected_version"`
	}
	if err := decodeBody(w, r, &patch); err != nil {
		writeDecodeError(w, err)
		return
	}
	in := patch.PersonalTodoEdit
	in.ExpectedVersion = patch.Version.Value()
	ctx := r.Context()
	if role, _, valid := assistantwire.SingleRoleHeader(r); valid && role == "extension" {
		ctx = modapi.WithPersonalTodoExtensionScope(ctx)
	}
	item, err := s.port.Edit(ctx, itemID(r), in)
	s.answerMutation(w, http.StatusOK, item, err)
}

func (s service) delegate(w http.ResponseWriter, r *http.Request) {
	result, err := s.port.Delegate(r.Context(), itemID(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	s.etags.BumpWrite()
	writeJSON(w, http.StatusOK, result)
}

func (s service) handoffOffers(w http.ResponseWriter, r *http.Request) {
	ctx := i18n.With(r.Context(), i18n.FromRequest(r))
	result, err := s.port.HandoffOffers(ctx, itemID(r), r.URL.Query().Get("handoff_conversations") == "all")
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s service) handoff(w http.ResponseWriter, r *http.Request) {
	var in modapi.PersonalTodoHandoffRequest
	if err := decodeBody(w, r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(i18n.With(r.Context(), i18n.FromRequest(r)), 110*time.Second)
	defer cancel()
	result, err := s.port.Handoff(ctx, itemID(r), in)
	if err != nil {
		if errors.Is(err, modapi.ErrPersonalTodoDelivery) {
			apierr.Call(w, err)
			return
		}
		s.fail(w, err)
		return
	}
	s.etags.BumpWrite()
	writeJSON(w, http.StatusOK, result)
}

func (s service) delete(w http.ResponseWriter, r *http.Request) {
	if err := s.port.Delete(r.Context(), itemID(r)); err != nil {
		s.fail(w, err)
		return
	}
	s.etags.BumpWrite()
	w.WriteHeader(http.StatusNoContent)
}

func (s service) someday(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Until modapi.PersonalTodoTime `json:"until"`
	}
	if err := decodeBody(w, r, &in); err != nil && !errors.Is(err, io.EOF) {
		writeDecodeError(w, err)
		return
	}
	item, err := s.port.Someday(r.Context(), itemID(r), in.Until)
	s.answerMutation(w, http.StatusOK, item, err)
}

func (s service) clearSomeday(w http.ResponseWriter, r *http.Request) {
	item, err := s.port.ClearSomeday(r.Context(), itemID(r))
	s.answerMutation(w, http.StatusOK, item, err)
}

func (s service) restore(w http.ResponseWriter, r *http.Request) {
	item, err := s.port.Restore(r.Context(), itemID(r))
	s.answerMutation(w, http.StatusOK, item, err)
}

func (s service) importReminders(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Items []modapi.ImportedReminder `json:"items"`
	}
	if err := decodeBody(w, r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	res, err := s.port.ImportReminders(r.Context(), in.Items)
	if err != nil {
		s.fail(w, err)
		return
	}
	s.etags.BumpWrite()
	writeJSON(w, http.StatusOK, res)
}

func (s service) answerMutation(w http.ResponseWriter, status int, item modapi.PersonalTodo, err error) {
	if err == nil {
		s.etags.BumpWrite()
	}
	s.answerItem(w, status, item, err)
}

func (s service) answerItem(w http.ResponseWriter, status int, item modapi.PersonalTodo, err error) {
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, status, itemResponse{Item: item})
}

func (s service) fail(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, modapi.ErrPersonalTodoNotFound):
		status = http.StatusNotFound
	case errors.Is(err, modapi.ErrPersonalTodoSourceGone):
		status = http.StatusGone
	case errors.Is(err, modapi.ErrPersonalTodoInvalid):
		status = http.StatusBadRequest
	case errors.Is(err, modapi.ErrPersonalTodoConflict):
		status = http.StatusConflict
	case errors.Is(err, modapi.ErrPersonalTodoUnavailable):
		status = http.StatusServiceUnavailable
	}
	if status >= http.StatusInternalServerError {
		s.logf("personal to-dos request: %v", err)
	}
	http.Error(w, http.StatusText(status), status)
}

func decodeBody(w http.ResponseWriter, r *http.Request, out any) error {
	return reqbody.DecodeStrict(w, r, out, 4<<20, modapi.ErrPersonalTodoInvalid)
}

func writeDecodeError(w http.ResponseWriter, err error) { reqbody.WriteDecodeStatus(w, err) }

func writeJSON(w http.ResponseWriter, status int, out any) { reqbody.WriteJSONStatus(w, status, out) }
