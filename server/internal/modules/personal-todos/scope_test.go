package personaltodos

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// scopeProbePort records the context the list route passes to the port and can answer with an error.
type scopeProbePort struct {
	modapi.PersonalTodoPort
	seenCtx context.Context
	err     error
	items   []modapi.PersonalTodo
}

func (p *scopeProbePort) List(ctx context.Context) ([]modapi.PersonalTodo, error) {
	p.seenCtx = ctx
	if p.err != nil {
		return nil, p.err
	}
	return p.items, nil
}

func (p *scopeProbePort) Location(context.Context) *time.Location { return time.UTC }

func newScopeProbeHost(t *testing.T, port modapi.PersonalTodoPort) (*manifestHost, *http.ServeMux) {
	t.Helper()
	h := &manifestHost{mux: http.NewServeMux(), todos: stubTodoPort{personal: port}}
	if err := (Module{}).Register(h); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return h, h.mux
}

func getItems(t *testing.T, mux *http.ServeMux, role string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, modapi.PersonalTodosPath+"/items", nil)
	if role != "" {
		req.Header.Set(assistantwire.RoleHeader, role)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestListMarksExtensionScopeOnly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		role   string
		scoped bool
	}{
		{"extension", "extension", true},
		{"full", "full", false},
		{"absent_in_process", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := &scopeProbePort{items: []modapi.PersonalTodo{{ID: "t1", Title: "one"}}}
			_, mux := newScopeProbeHost(t, port)
			rec := getItems(t, mux, tc.role)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
			}
			if port.seenCtx == nil {
				t.Fatal("List was not called")
			}
			if got := modapi.PersonalTodoExtensionScope(port.seenCtx); got != tc.scoped {
				t.Fatalf("extension scope=%v, want %v", got, tc.scoped)
			}
		})
	}
}

func TestListExtensionFailClosedMapsTo503(t *testing.T) {
	port := &scopeProbePort{err: modapi.ErrPersonalTodoUnavailable}
	_, mux := newScopeProbeHost(t, port)
	rec := getItems(t, mux, "extension")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s, want 503", rec.Code, rec.Body.String())
	}
}

func TestListFullUnavailableAlsoMapsTo503(t *testing.T) {
	port := &scopeProbePort{err: errors.New("boom")}
	_, mux := newScopeProbeHost(t, port)
	rec := getItems(t, mux, "full")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500 for an unmapped error", rec.Code)
	}
}

// The in-process MCP tool and direct listItems call carry no extension marker: only the HTTP
// extension route injects it, so assistant-tool reads keep seeing every item.
func TestListItemsWithoutMarkerStaysOwnerScope(t *testing.T) {
	port := &scopeProbePort{items: []modapi.PersonalTodo{{ID: "t1"}}}
	s := service{port: port}
	if _, err := s.listItems(context.Background()); err != nil {
		t.Fatal(err)
	}
	if modapi.PersonalTodoExtensionScope(port.seenCtx) {
		t.Fatal("listItems must not mark its own context; the HTTP route owns the extension marker")
	}
}

// P2: the list projection drops ScheduleOnly rows before responding, for every role. The
// extension verdict path already excludes them too, so an undecidable schedule row cannot 503 the
// collection and the row itself never reaches the caller.
func TestListItemsDropsScheduleOnlyRows(t *testing.T) {
	port := &scopeProbePort{items: []modapi.PersonalTodo{
		{ID: "real", Title: "Real"},
		{ID: "schedule", Title: "Scheduled task", ScheduleOnly: true},
	}}
	s := service{port: port, now: func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) }}
	out, err := s.listItems(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Items[0].ID != "real" {
		t.Fatalf("items = %+v, want only the non-schedule row", out.Items)
	}
}

// Full role keeps the raw port payload (linked tasks and hand-off receipts included); the privacy
// filters are owned by the extension-scoped assistant path, not the module route.
func TestListFullRolePassesPortPayloadUnfiltered(t *testing.T) {
	port := &scopeProbePort{items: []modapi.PersonalTodo{{
		ID: "t1", Title: "one",
		LinkedTasks: []modapi.PersonalTodoLinkedTask{{ID: "task-1", Title: "linked"}},
		Handoffs:    []modapi.PersonalTodoHandoff{{Kind: modapi.PersonalTodoHandoffConversation, Title: "handoff"}},
	}}}
	_, mux := newScopeProbeHost(t, port)
	rec := getItems(t, mux, "full")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Items []modapi.PersonalTodo `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 1 || len(body.Items[0].LinkedTasks) != 1 || len(body.Items[0].Handoffs) != 1 {
		t.Fatalf("full-role payload was filtered: %+v", body.Items)
	}
}
