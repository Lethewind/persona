package personaltodos

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// dueCase is one of spec/fixtures/due-groups/cases.json, the cases the To-dos board's buckets pass too
// (assistant/todo/duegroups): the same items at the same moment land in the same bucket in both.
type dueCase struct {
	Name  string `json:"name"`
	Now   string `json:"now"`
	Zone  string `json:"zone"`
	Items []struct {
		ID      string `json:"id"`
		DueAt   string `json:"due_at"`
		DueDate string `json:"due_date"`
		Open    *bool  `json:"open"`
	} `json:"items"`
	Overdue      []string `json:"overdue"`
	DueToday     []string `json:"due_today"`
	Later        []string `json:"later"`
	NextBoundary string   `json:"next_boundary"`
	OutZone      string   `json:"out_zone"`
	JSON         string   `json:"json"`
}

func parseTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

func TestDueGroupsPassTheBoardsCases(t *testing.T) {
	raw, err := os.ReadFile("../../../../spec/fixtures/due-groups/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Cases []dueCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Cases) == 0 {
		t.Fatal("no cases")
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			loc := time.FixedZone("Local", 0) // what the manager reads days in while the owner's zone is unknown
			if c.Zone != "Local" {
				if loc, err = time.LoadLocation(c.Zone); err != nil {
					t.Skip("no zone data:", err)
				}
			}
			now := parseTime(t, c.Now)
			items := make([]modapi.PersonalTodo, len(c.Items))
			for i, it := range c.Items {
				items[i] = modapi.PersonalTodo{ID: modapi.PersonalTodoID(it.ID), DueDate: it.DueDate}
				if it.DueAt != "" {
					at := parseTime(t, it.DueAt)
					items[i].DueAt = modapi.PersonalTodoTimeOf(&at)
				}
				if it.Open != nil && !*it.Open {
					done := now.Add(-time.Hour)
					items[i].DoneAt = modapi.PersonalTodoTimeOf(&done)
				}
			}
			due := dueGroups(items, now, loc)
			want := [][]string{c.Overdue, c.DueToday, c.Later}
			var keys []string
			for i, g := range due.Groups {
				keys = append(keys, string(g.Key))
				got := make([]string, len(g.TodoIds))
				for j, id := range g.TodoIds {
					got[j] = string(id)
				}
				if i < len(want) && !slices.Equal(got, want[i]) {
					t.Errorf("%s = %v, want %v", g.Key, got, want[i])
				}
				if g.TotalCount != len(g.TodoIds) || g.VisibleCount != len(g.TodoIds) {
					t.Errorf("%s: total %d visible %d for %d rows", g.Key, g.TotalCount, g.VisibleCount, len(g.TodoIds))
				}
			}
			if !slices.Equal(keys, []string{"overdue", "due_today", "later"}) {
				t.Errorf("bucket order %v", keys)
			}
			out, err := json.Marshal(due)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				NextBoundary string `json:"next_boundary"`
				Zone         string `json:"zone"`
			}
			if err := json.Unmarshal(out, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.NextBoundary != c.NextBoundary || wire.Zone != c.OutZone {
				t.Errorf("next_boundary %q zone %q, want %q %q", wire.NextBoundary, wire.Zone, c.NextBoundary, c.OutZone)
			}
			if c.JSON != "" && string(out) != c.JSON {
				t.Errorf("answer\n got %s\nwant %s", out, c.JSON)
			}
		})
	}
}

// An item set aside for Someday is not active until its day comes, and then it is in a bucket again.
func TestDueGroupsLeaveSomedayOut(t *testing.T) {
	now := parseTime(t, "2026-12-08T09:00:00Z")
	until := func(s string) modapi.PersonalTodoTime {
		at := parseTime(t, s)
		return modapi.PersonalTodoTimeOf(&at)
	}
	items := []modapi.PersonalTodo{
		{ID: "aside", DueDate: "2026-12-08", SomedayUntil: until("2026-12-20T00:00:00Z")},
		{ID: "back", DueDate: "2026-12-08", SomedayUntil: until("2026-12-08T08:00:00Z")},
	}
	due := dueGroups(items, now, time.UTC)
	if got := due.Groups[1].TodoIds; !slices.Equal(got, []modapi.PersonalTodoID{"back"}) || due.Groups[0].TotalCount+due.Groups[2].TotalCount != 0 {
		t.Errorf("buckets %+v, want only back, due today", due.Groups)
	}
}

func TestDueGroupsNextBoundaryIncludesDatedSomedayWakeup(t *testing.T) {
	now := parseTime(t, "2026-12-08T09:00:00Z")
	ts := func(s string) modapi.PersonalTodoTime {
		at := parseTime(t, s)
		return modapi.PersonalTodoTimeOf(&at)
	}

	t.Run("dated SomedayUntil wakes earlier than active items", func(t *testing.T) {
		items := []modapi.PersonalTodo{
			{ID: "snoozed", SomedayUntil: ts("2026-12-08T14:00:00Z")},
			{ID: "tomorrow", DueDate: "2026-12-09"},
			{ID: "undated"},
		}
		loc, err := time.LoadLocation("America/New_York")
		if err != nil {
			t.Fatal(err)
		}
		due := dueGroups(items, now, loc)
		want := parseTime(t, "2026-12-08T14:00:00Z").In(loc)
		if !due.NextBoundary.Equal(want) || due.NextBoundary.Location().String() != loc.String() {
			t.Fatalf("NextBoundary = %v (%s), want %v (%s)", due.NextBoundary, due.NextBoundary.Location(), want, loc)
		}
	})

	t.Run("dated SomedayUntil sets NextBoundary when active items have no due boundary", func(t *testing.T) {
		items := []modapi.PersonalTodo{
			{ID: "snoozed", SomedayUntil: ts("2026-12-10T08:00:00Z")},
			{ID: "undated"},
		}
		due := dueGroups(items, now, time.UTC)
		want := parseTime(t, "2026-12-10T08:00:00Z")
		if !due.NextBoundary.Equal(want) {
			t.Fatalf("NextBoundary = %v, want %v", due.NextBoundary, want)
		}
	})

	t.Run("undated Someday sentinel and completed items do not set NextBoundary", func(t *testing.T) {
		items := []modapi.PersonalTodo{
			{ID: "someday-no-date", SomedayUntil: ts("9999-12-31T00:00:00Z")},
			{ID: "done-someday", DoneAt: ts("2026-12-08T08:00:00Z"), SomedayUntil: ts("2026-12-08T14:00:00Z")},
			{ID: "undated"},
		}
		due := dueGroups(items, now, time.UTC)
		if !due.NextBoundary.IsZero() {
			t.Fatalf("NextBoundary = %v, want zero", due.NextBoundary)
		}
	})
}

// listPort answers the list and the owner's zone; nothing else is called.
type listPort struct {
	modapi.PersonalTodoPort
	items []modapi.PersonalTodo
	loc   *time.Location
}

func (p listPort) List(context.Context) ([]modapi.PersonalTodo, error) {
	return slices.Clone(p.items), nil
}
func (p listPort) Location(context.Context) *time.Location { return p.loc }

// GET /items carries `due` in the owner's zone; the assistant's tool reads the same list without it.
func TestListRouteCarriesDue(t *testing.T) {
	now := parseTime(t, "2026-12-08T09:41:00Z")
	created := func(h int) time.Time { return now.Add(-time.Duration(h) * time.Hour) }
	at := func(s string) modapi.PersonalTodoTime {
		v := parseTime(t, s)
		return modapi.PersonalTodoTimeOf(&v)
	}
	port := listPort{loc: time.UTC, items: []modapi.PersonalTodo{
		{ID: "dentist", CreatedAt: created(1), DueAt: at("2026-12-08T09:30:00Z")},
		{ID: "groceries", CreatedAt: created(2), DueAt: at("2026-12-08T18:00:00Z")},
		{ID: "books", CreatedAt: created(3)},
	}}
	s := service{port: port, now: func() time.Time { return now }}
	w := httptest.NewRecorder()
	s.list(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/items", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var got struct {
		Items []json.RawMessage          `json:"items"`
		Due   assistantwire.TodoBoardDue `json:"due"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	ids := func(i int) []modapi.PersonalTodoID { return got.Due.Groups[i].TodoIds }
	if len(got.Items) != 3 || len(got.Due.Groups) != 3 || !slices.Equal(ids(0), []modapi.PersonalTodoID{"dentist"}) ||
		!slices.Equal(ids(1), []modapi.PersonalTodoID{"groceries"}) || !slices.Equal(ids(2), []modapi.PersonalTodoID{"books"}) {
		t.Fatalf("list %s", w.Body)
	}
	if !got.Due.NextBoundary.Equal(parseTime(t, "2026-12-08T18:00:00Z")) || got.Due.Zone != "UTC" {
		t.Errorf("next_boundary %v zone %q", got.Due.NextBoundary, got.Due.Zone)
	}
	tool, err := s.listItems(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(tool); strings.Contains(string(raw), `"due"`) {
		t.Errorf("the tool's list carries due: %s", raw)
	}
}
