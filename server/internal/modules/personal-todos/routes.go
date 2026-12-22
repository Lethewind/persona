package personaltodos

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

type service struct {
	port modapi.PersonalTodoPort
	logf func(string, ...any)
	// now is the clock the list's due buckets read; nil is the machine's.
	now func() time.Time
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

func (s service) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// Only a valid extension role (readRoute already scope-checked it) gets the HideFromExtensions scope.
	if role, _, valid := assistantwire.SingleRoleHeader(r); valid && role == "extension" {
		ctx = modapi.WithPersonalTodoExtensionScope(ctx)
	}
	result, err := s.listItems(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	due := dueGroups(result.Items, s.clock(), s.port.Location(r.Context()))
	result.Due = &due
	writeJSON(w, http.StatusOK, result)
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
	item, err := s.port.Create(r.Context(), in.Title, in.Notes, in.PersonalTodoPlan)
	s.answerItem(w, http.StatusCreated, item, err)
}

func (s service) edit(w http.ResponseWriter, r *http.Request) {
	var in modapi.PersonalTodoEdit
	if err := decodeBody(w, r, &in); err != nil {
		writeDecodeError(w, err)
		return
	}
	item, err := s.port.Edit(r.Context(), itemID(r), in)
	s.answerItem(w, http.StatusOK, item, err)
}

func (s service) delegate(w http.ResponseWriter, r *http.Request) {
	result, err := s.port.Delegate(r.Context(), itemID(r))
	if err != nil {
		s.fail(w, err)
		return
	}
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
	writeJSON(w, http.StatusOK, result)
}

func (s service) delete(w http.ResponseWriter, r *http.Request) {
	if err := s.port.Delete(r.Context(), itemID(r)); err != nil {
		s.fail(w, err)
		return
	}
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
	s.answerItem(w, http.StatusOK, item, err)
}

func (s service) clearSomeday(w http.ResponseWriter, r *http.Request) {
	item, err := s.port.ClearSomeday(r.Context(), itemID(r))
	s.answerItem(w, http.StatusOK, item, err)
}

func (s service) restore(w http.ResponseWriter, r *http.Request) {
	item, err := s.port.Restore(r.Context(), itemID(r))
	s.answerItem(w, http.StatusOK, item, err)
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
	writeJSON(w, http.StatusOK, res)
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
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		if err != nil {
			return err
		}
		return modapi.ErrPersonalTodoInvalid
	}
	return nil
}

func writeDecodeError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		status = http.StatusRequestEntityTooLarge
	}
	http.Error(w, http.StatusText(status), status)
}

func writeJSON(w http.ResponseWriter, status int, out any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}
