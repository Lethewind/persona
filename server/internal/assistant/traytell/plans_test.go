package traytell

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// testPlan is a decoded plan as the manager's planFromRow would make it: the row's columns and its tasks.
type testPlan struct {
	ID           string            `json:"id"`
	Conversation string            `json:"conversation"`
	State        string            `json:"state"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
	Tasks        []json.RawMessage `json:"tasks"`
}

// planStore is a store's task_plans, counting what PlanJSON decodes.
type planStore struct {
	rows    map[string]db.TaskPlanRow
	fail    error
	decoded []string
}

func (s *planStore) load(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	if s.fail != nil {
		return nil, s.fail
	}
	var out []db.TaskPlanRow
	for _, id := range ids {
		if row, ok := s.rows[id]; ok {
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *planStore) decode(row db.TaskPlanRow) *testPlan {
	s.decoded = append(s.decoded, row.ID)
	p := &testPlan{ID: row.ID, Conversation: row.Conversation, State: row.State, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	_ = json.Unmarshal(row.Tasks, &p.Tasks)
	return p
}

// want is what the manager answered before PlanJSON: json.Marshal of every id's decoded plan, nil for one not there.
func (s *planStore) want(t *testing.T, ids []string) string {
	t.Helper()
	plans := map[string]*testPlan{}
	for _, id := range ids {
		plans[id] = nil
		if row, ok := s.rows[id]; ok {
			p := &testPlan{ID: row.ID, Conversation: row.Conversation, State: row.State, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
			_ = json.Unmarshal(row.Tasks, &p.Tasks)
			plans[id] = p
		}
	}
	b, err := json.Marshal(plans)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A plan is decoded again only once its row changed, in any column, and the answer is always the bytes a fresh decode
// and encode of every plan writes (#34657).
func TestPlanJSONDecodesOnlyChangedRows(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	st := &planStore{rows: map[string]db.TaskPlanRow{
		"p1": {ID: "p1", Conversation: "c1", State: "open", Tasks: json.RawMessage(`[{"todo_id":"t1"}]`), CreatedAt: at, UpdatedAt: at},
		"p2": {ID: "p2", Conversation: "c2", State: "started", Tasks: json.RawMessage(`[{"todo_id":"t2"}]`), CreatedAt: at, UpdatedAt: at},
	}}
	var tl Teller
	ids := []string{"p2", "p1", "gone"}
	read := func(step string, decoded ...string) {
		t.Helper()
		st.decoded = nil
		got := string(PlanJSON(context.Background(), &tl, ids, st.load, st.decode))
		if want := st.want(t, ids); got != want {
			t.Fatalf("%s: answered\n%s\nwant\n%s", step, got, want)
		}
		slices.Sort(st.decoded)
		if !slices.Equal(st.decoded, decoded) {
			t.Fatalf("%s: decoded %v, want %v", step, st.decoded, decoded)
		}
	}
	read("first", "p1", "p2")
	read("unchanged")
	edits := []struct {
		name string
		edit func(*db.TaskPlanRow)
	}{
		{"tasks", func(r *db.TaskPlanRow) { r.Tasks = json.RawMessage(`[{"todo_id":"t1"},{"error":"offline"}]`) }},
		{"state", func(r *db.TaskPlanRow) { r.State = "dismissed" }},
		{"conversation", func(r *db.TaskPlanRow) { r.Conversation = "c9" }},
		{"updated", func(r *db.TaskPlanRow) { r.UpdatedAt = r.UpdatedAt.Add(time.Second) }},
		{"created", func(r *db.TaskPlanRow) { r.CreatedAt = r.CreatedAt.Add(-time.Second) }},
		{"zone", func(r *db.TaskPlanRow) { r.UpdatedAt = r.UpdatedAt.In(time.FixedZone("east", 8*3600)) }},
	}
	for _, e := range edits {
		row := st.rows["p1"]
		e.edit(&row)
		st.rows["p1"] = row
		read(e.name, "p1")
		read(e.name + " again")
	}
	// A plan deleted reads null, and one made afterwards with its id is decoded.
	delete(st.rows, "p2")
	read("p2 deleted")
	st.rows["p2"] = db.TaskPlanRow{ID: "p2", Conversation: "c2", State: "open", Tasks: json.RawMessage(`[]`), CreatedAt: at, UpdatedAt: at}
	read("p2 made again", "p2")
	// A failed read answers null and keeps nothing it did not read.
	st.fail = errors.New("store down")
	if got := string(PlanJSON(context.Background(), &tl, ids, st.load, st.decode)); got != "null" {
		t.Fatalf("a failed read answered %s", got)
	}
	st.fail = nil
	read("after the failure")
}

// Each manager's teller keeps its own plans: one plan id with other rows in two tellers answers each its own.
func TestPlanJSONKeepsEachTellersOwn(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	a := &planStore{rows: map[string]db.TaskPlanRow{"p": {ID: "p", Conversation: "owner-a", State: "open", Tasks: json.RawMessage(`[]`), CreatedAt: at, UpdatedAt: at}}}
	b := &planStore{rows: map[string]db.TaskPlanRow{"p": {ID: "p", Conversation: "owner-b", State: "open", Tasks: json.RawMessage(`[]`), CreatedAt: at, UpdatedAt: at}}}
	var ta, tb Teller
	for range 2 {
		for _, c := range []struct {
			tl *Teller
			st *planStore
		}{{&ta, a}, {&tb, b}} {
			if got, want := string(PlanJSON(context.Background(), c.tl, []string{"p"}, c.st.load, c.st.decode)), c.st.want(t, []string{"p"}); got != want {
				t.Fatalf("answered %s, want %s", got, want)
			}
		}
	}
}

// Round decodes only the rows and plans whose bytes changed, and what it keeps is always what a fresh decode of the
// rows and plans reads: rows edited, added, removed and reordered, plans edited and dropped (#34657).
func TestRoundKeepsWhatAFreshDecodeReads(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	todos := []assistantwire.TrayTodo{
		{ID: "t1", Title: "Book the ferry", Origin: "main", PlanID: "p1", CreatedAt: at, PrerequisiteBlockers: []string{}},
		{ID: "t2", Title: "Renew the passport", Origin: "chat", PlanID: "p2", CreatedAt: at, PrerequisiteBlockers: []string{}},
		{ID: "t3", Title: "Pack", Origin: "chat", CreatedAt: at, PrerequisiteBlockers: []string{}},
	}
	plans := map[string]assistantwire.TrayPlan{
		"p1": {ID: "p1", Conversation: "main", State: "started", Tasks: []assistantwire.TrayPlanTask{{TodoID: "t1"}}},
		"p2": {ID: "p2", Conversation: "chat", State: "started", Tasks: []assistantwire.TrayPlanTask{{TodoID: "t2"}}},
	}
	var tl Teller
	gen := uint64(0)
	in := assistantwire.TrayInput{Main: "main", Now: at.Add(time.Hour)}
	round := func(step string) {
		t.Helper()
		gen++
		rows, _ := json.Marshal(todos)
		raw, _ := json.Marshal(plans)
		tl.Round(gen, func() []byte { return rows }, func([]string) []byte { return raw }, in, nil, time.UTC)
		var wantTodos []assistantwire.TrayTodo
		var wantPlans map[string]assistantwire.TrayPlan
		_ = json.Unmarshal(rows, &wantTodos)
		_ = json.Unmarshal(raw, &wantPlans)
		if !reflect.DeepEqual(tl.todos, wantTodos) || !reflect.DeepEqual(tl.plans, wantPlans) {
			t.Fatalf("%s: kept\n%+v\n%+v\nwant\n%+v\n%+v", step, tl.todos, tl.plans, wantTodos, wantPlans)
		}
	}
	round("first")
	analysis := tl.analysis
	round("unchanged")
	if tl.analysis != analysis {
		t.Fatal("an unchanged list worked its analysis out again")
	}
	todos[1].Title = "Renew both passports"
	round("a title")
	todos[2].DoneAt = at
	round("one done")
	todos = append(todos, assistantwire.TrayTodo{ID: "t4", Title: "Print the tickets", Origin: "main", CreatedAt: at, PrerequisiteBlockers: []string{}})
	round("one added")
	slices.Reverse(todos)
	round("reordered")
	todos = todos[1:]
	round("one removed")
	plans["p1"] = assistantwire.TrayPlan{ID: "p1", Conversation: "main", State: "dismissed", Tasks: []assistantwire.TrayPlanTask{{TodoID: "t1", Error: "offline"}}}
	round("a plan edited")
	delete(plans, "p2")
	round("a plan dropped")
	// A list this build cannot read keeps what was told; the next good list is read whole.
	gen++
	tl.Round(gen, func() []byte { return []byte(`[{"id":1}]`) }, nil, in, nil, time.UTC)
	round("after an unreadable list")
}

// Sessions are every list's sessions, in order.
func TestSessionsOfTheRound(t *testing.T) {
	a, b, c := &proto.Session{SessionID: "a"}, &proto.Session{SessionID: "b"}, &proto.Session{SessionID: "c"}
	got := Sessions([]fleetlive.Input{{Session: a}, {Session: b}}, nil, []fleetlive.Input{{Session: c}})
	if len(got) != 3 || got[0] != a || got[1] != b || got[2] != c {
		t.Fatalf("sessions %v", got)
	}
	if Sessions(nil, nil) != nil {
		t.Fatal("no agents: sessions are not nil")
	}
}

func TestRoundKeepsOnlyLivePlans(t *testing.T) {
	now := time.Date(2025, 5, 10, 8, 0, 0, 0, time.UTC)
	edge := now.Add(-liveFor)
	rows := []assistantwire.TrayTodo{
		{ID: "past", PlanID: "old", DoneAt: edge.Add(-time.Second)},
		{ID: "shared", PlanID: "active", DoneAt: edge.Add(-time.Hour)},
		{ID: "open", PlanID: "active"},
		{ID: "boundary", PlanID: "edge", DoneAt: edge},
		{ID: "closed", PlanID: "recent", DoneAt: now.Add(-time.Hour)},
	}
	var tl Teller
	st := &planStore{rows: map[string]db.TaskPlanRow{}}
	for _, id := range []string{"old", "active", "edge", "recent"} {
		st.rows[id] = db.TaskPlanRow{ID: id, Tasks: json.RawMessage("[]")}
	}
	var requested []string
	r := round{gen: 1, rows: trayRowsJSON(t, rows), in: assistantwire.TrayInput{Now: now}, plans: func(ids []string) []byte {
		requested = append(requested, ids...)
		return PlanJSON(t.Context(), &tl, ids, st.load, st.decode)
	}}
	check := func(want ...string) {
		t.Helper()
		tl.run(r)
		if len(tl.plans) != len(want) || len(tl.planSums) != len(want) || len(tl.planRows) != len(want) {
			t.Fatalf("kept %v, sums %v, rows %v, want %v", tl.plans, tl.planSums, tl.planRows, want)
		}
		for _, id := range want {
			if string(tl.plans[id].ID) != id || len(tl.planRows[id].raw) == 0 {
				t.Fatalf("missing plan %s", id)
			}
		}
	}
	check("active", "edge", "recent")
	r.in.Now = now.Add(time.Second)
	check("active", "recent")
	r.in.Now = now.Add(liveFor)
	check("active")
	r.gen++
	r.rows = trayRowsJSON(t, rows[:1])
	check()
	if !slices.Equal(requested, []string{"active", "edge", "recent"}) {
		t.Fatalf("requested %v", requested)
	}
}
