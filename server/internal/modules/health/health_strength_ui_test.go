package health

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func strengthPageHTTP(t *testing.T, s *Service, p strengthPageState, action string, values map[string]string, version int) wire.ActionResult {
	t.Helper()
	raw, _ := json.Marshal(p)
	return intakePageResult(t, intakePageHTTP(s, "", action, values, string(raw), version, "full"))
}
func strengthState(t *testing.T, r wire.ActionResult) strengthPageState {
	t.Helper()
	p, ok := readStrengthPage(r.View.State)
	if !ok {
		t.Fatal(r.View.State)
	}
	return p
}
func TestStrengthPageInvalidStates(t *testing.T) {
	for _, raw := range []string{`{"page":"strength.bad"}`, `{"page":"strength.exercise","exercise":"bad"}`, `{"page":"strength.edit","draft":"bad"}`, `{"page":"strength.home","days":1}`, `{"page":"strength.home","offset":-1}`} {
		if _, ok := readStrengthPage(raw); ok {
			t.Fatal("invalid state accepted", raw)
		}
	}
}

func TestStrengthPageManagePagination(t *testing.T) {
	// More than one page of managed exercises must still fit the shared 300-item protocol bound.
	var es []assistantwire.StrengthExercise
	rows := []assistantwire.StrengthSet{}
	now := time.Now()
	for i := range 80 {
		id := healthIntakeUUID(fmt.Sprintf("many-%d", i))
		es = append(es, assistantwire.StrengthExercise{ID: id, Name: fmt.Sprintf("Exercise %d", i), WeightRule: "stack", Primary: []string{fmt.Sprintf("Muscle %d", i)}})
		rows = append(rows, assistantwire.StrengthSet{ExerciseID: id, At: now, Weight: 40, Reps: 10})
	}
	p := strengthPageState{Page: "strength.overview", Manage: true, Days: 30, Metric: "weight"}
	for _, offset := range []int{0, 30, 60, 10000} {
		p.ExercisesOffset = offset
		view := drawStrengthPage(p, es, rows, nil, nil, now, time.UTC, "en", 11, false)
		if err := wire.CheckView(&view); err != nil {
			t.Fatal(offset, err)
		}
	}
}

type memStrengthStore struct {
	*memStore
	smu       sync.Mutex
	exercises map[string]assistantwire.StrengthExercise
	drafts    map[string]assistantwire.StrengthDraft
	cards     map[string]assistantwire.StrengthCard
}

func newMemStrengthStore(t *testing.T) *memStrengthStore {
	t.Helper()
	st := &memStrengthStore{
		memStore:  &memStore{},
		exercises: map[string]assistantwire.StrengthExercise{},
		drafts:    map[string]assistantwire.StrengthDraft{},
		cards:     map[string]assistantwire.StrengthCard{},
	}
	if err := st.PutSetting(context.Background(), healthItemsKey, healthItemsSetting{Items: []string{"strength"}, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	return st
}

func (m *memStrengthStore) HealthStrengthExercises(_ context.Context, includeDeleted bool) ([]assistantwire.StrengthExercise, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	out := make([]assistantwire.StrengthExercise, 0, len(m.exercises))
	for _, e := range m.exercises {
		if !includeDeleted && e.DeletedAt != nil {
			continue
		}
		e.Aliases = slices.Clone(e.Aliases)
		e.Primary = slices.Clone(e.Primary)
		e.Secondary = slices.Clone(e.Secondary)
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b assistantwire.StrengthExercise) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (m *memStrengthStore) HealthStrengthExerciseSave(_ context.Context, e assistantwire.StrengthExercise) (assistantwire.StrengthExercise, bool, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	// Mirror the database unique index on lower(name) only.
	for _, other := range m.exercises {
		if other.ID != e.ID && strings.EqualFold(other.Name, e.Name) {
			return assistantwire.StrengthExercise{}, false, assistantwire.ErrHealthStrengthName
		}
	}
	previous, exists := m.exercises[e.ID]
	e.CatalogKey = previous.CatalogKey
	e.Aliases = slices.Clone(e.Aliases)
	e.Primary = slices.Clone(e.Primary)
	e.Secondary = slices.Clone(e.Secondary)
	m.exercises[e.ID] = e
	return e, !exists, nil
}

func (m *memStrengthStore) HealthStrengthExerciseLink(_ context.Context, id, expected, key string) (bool, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	e, ok := m.exercises[id]
	if !ok || e.CatalogKey != expected {
		return false, nil
	}
	e.CatalogKey = key
	m.exercises[id] = e
	return true, nil
}

func (m *memStrengthStore) HealthStrengthExerciseDelete(_ context.Context, id string) (bool, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	e, ok := m.exercises[id]
	if !ok || e.DeletedAt != nil {
		return false, nil
	}
	now := time.Now().UTC()
	e.DeletedAt = &now
	m.exercises[id] = e
	return true, nil
}

func (m *memStrengthStore) HealthStrengthSetAdd(_ context.Context, sets []assistantwire.StrengthSet) ([]assistantwire.StrengthSet, error) {
	return sets, nil
}
func (m *memStrengthStore) HealthStrengthSetUndo(_ context.Context, _ string) (*assistantwire.StrengthSet, bool, error) {
	return nil, false, nil
}
func (m *memStrengthStore) HealthStrengthSets(_ context.Context, _ assistantwire.StrengthSetFilter) ([]assistantwire.StrengthSet, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthWorkoutAdd(_ context.Context, _ assistantwire.StrengthWorkout) (int, error) {
	return 0, nil
}
func (m *memStrengthStore) HealthStrengthWorkout(_ context.Context, _ string) (*assistantwire.StrengthWorkout, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthWorkoutLatest(_ context.Context, _, _ time.Time) (*assistantwire.StrengthWorkout, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthDraftCreate(_ context.Context, d assistantwire.StrengthDraft, c assistantwire.StrengthCard) error {
	m.smu.Lock()
	defer m.smu.Unlock()
	m.drafts[d.ID] = d
	m.cards[c.ID] = c
	return nil
}
func (m *memStrengthStore) HealthStrengthDraft(_ context.Context, id string) (*assistantwire.StrengthDraft, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	d, ok := m.drafts[id]
	if !ok {
		return nil, nil
	}
	copyDraft := d
	return &copyDraft, nil
}
func (m *memStrengthStore) HealthStrengthDraftByCard(_ context.Context, _ string) (*assistantwire.StrengthDraft, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthDrafts(_ context.Context, status string) ([]assistantwire.StrengthDraft, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	var out []assistantwire.StrengthDraft
	for _, d := range m.drafts {
		if status == "" || d.Status == status {
			out = append(out, d)
		}
	}
	return out, nil
}
func (m *memStrengthStore) HealthStrengthDraftEdit(_ context.Context, id string, rev int64, body, view json.RawMessage, at time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	d, ok := m.drafts[id]
	if !ok {
		return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, assistantwire.ErrHealthStrengthDraftSettled
	}
	if d.Status != "open" {
		return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, assistantwire.ErrHealthStrengthDraftSettled
	}
	if d.Revision != rev {
		return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, assistantwire.ErrHealthStrengthDraftStale
	}
	d.Revision++
	d.CardVersion++
	d.Body = slices.Clone(body)
	d.UpdatedAt = at
	m.drafts[id] = d
	c := m.cards[d.CardID]
	c.ID = d.CardID
	c.Conversation = d.Conversation
	c.MachineID = d.MachineID
	c.View = slices.Clone(view)
	c.Version = d.CardVersion
	c.At = at
	m.cards[c.ID] = c
	return d, c, nil
}
func (m *memStrengthStore) HealthStrengthDraftConfirm(_ context.Context, _ string, _ int64, _ []assistantwire.StrengthSet, _, _ json.RawMessage, _ time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, []assistantwire.StrengthSet, error) {
	return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, nil, nil
}
func (m *memStrengthStore) HealthStrengthDraftDiscard(_ context.Context, _ string, _ int64, _, _ json.RawMessage, _ time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, error) {
	return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, nil
}
func (m *memStrengthStore) HealthStrengthDraftMove(_ context.Context, _ string, _ int64, _ json.RawMessage, _ assistantwire.StrengthCard) (assistantwire.StrengthDraft, error) {
	return assistantwire.StrengthDraft{}, nil
}

func TestStrengthPageRenameChecksCollisionsSelfAliasAndSerialization(t *testing.T) {
	ctx := context.Background()
	st := newMemStrengthStore(t)
	s := newServiceOn(t, newFakeHub(), st)

	pressID := healthIntakeUUID("rename-press")
	rowID := healthIntakeUUID("rename-row")
	if _, _, err := st.HealthStrengthExerciseSave(ctx, assistantwire.StrengthExercise{
		ID:         pressID,
		Name:       "Bench Press",
		Aliases:    []string{"Seat press", "Chest press"},
		WeightRule: "stack",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.HealthStrengthExerciseSave(ctx, assistantwire.StrengthExercise{
		ID:         rowID,
		Name:       "Row",
		WeightRule: "stack",
	}); err != nil {
		t.Fatal(err)
	}

	// Renaming Row to another exercise's alias or whitespace-variant name must be rejected
	// instead of writing a collision that breaks future health_strength tool updates.
	for _, colliding := range []string{"Seat press", "seat   press", "Bench  Press"} {
		p := strengthPageState{Page: "strength.overview", Manage: true, Exercise: rowID, Field: "rename", Days: 30, Metric: "weight"}
		res := strengthPageHTTP(t, s, p, "update", map[string]string{"value": colliding}, 11)
		if res.Toast == "" {
			t.Fatalf("rename to %q succeeded without collision toast", colliding)
		}
		gotState := strengthState(t, res)
		if gotState.Field != "rename" || gotState.EditValue == nil || *gotState.EditValue != colliding {
			t.Fatalf("rename collision to %q did not preserve edit state: %+v", colliding, gotState)
		}
		if got := st.exercises[rowID].Name; got != "Row" {
			t.Fatalf("rename collision to %q mutated stored name to %q", colliding, got)
		}
		// Tool updates must continue working on both exercises.
		if _, err := strengthCall(s, ctx, fmt.Sprintf(`{"action":"update","id":%q,"setting":"Seat 2"}`, rowID)); err != nil {
			t.Fatalf("tool update after rejected rename %q failed: %v", colliding, err)
		}
	}

	// Renaming an exercise to one of its own aliases must strip that duplicate alias.
	p := strengthPageState{Page: "strength.overview", Manage: true, Exercise: pressID, Field: "rename", Days: 30, Metric: "weight"}
	res := strengthPageHTTP(t, s, p, "update", map[string]string{"value": "Seat   Press"}, 11)
	if res.Toast != "" {
		t.Fatalf("rename to own alias failed with toast %q", res.Toast)
	}
	updated := st.exercises[pressID]
	if updated.Name != "Seat   Press" {
		t.Fatalf("updated name = %q, want %q", updated.Name, "Seat   Press")
	}
	if !slices.Equal(updated.Aliases, []string{"Chest press"}) {
		t.Fatalf("rename to own alias left duplicate self-alias: %v", updated.Aliases)
	}
}

func TestStrengthEditAllowsRemovingAndReassigningDeletedExerciseSets(t *testing.T) {
	ctx := context.Background()
	st := newMemStrengthStore(t)
	s := newServiceOn(t, newFakeHub(), st)

	benchID := healthIntakeUUID("edit-bench")
	flyID := healthIntakeUUID("edit-fly")
	for _, ex := range []assistantwire.StrengthExercise{
		{ID: benchID, Name: "Bench Press", WeightRule: "stack"},
		{ID: flyID, Name: "Machine Fly", WeightRule: "stack"},
	} {
		if _, _, err := st.HealthStrengthExerciseSave(ctx, ex); err != nil {
			t.Fatal(err)
		}
	}

	w60, w40, w45 := 60.0, 40.0, 45.0
	now := time.Now().UTC()
	draftID := healthIntakeUUID("edit-draft-deleted-ex")
	bodyRaw, err := json.Marshal(strengthDraftBody{
		Sets: []draftSet{
			{Exercise: benchID, Weight: &w60, Reps: 8, At: &now},
			{Exercise: flyID, Weight: &w40, Reps: 12, At: &now},
			{Exercise: flyID, Weight: &w45, Reps: 10, At: &now},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	draft := assistantwire.StrengthDraft{
		ID:           draftID,
		Kind:         "sets",
		Status:       "open",
		Revision:     1,
		Body:         bodyRaw,
		Conversation: "sess-1",
		MachineID:    "m-1",
		CardID:       strengthCardPrefix + draftID,
		CardVersion:  1,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := st.HealthStrengthDraftCreate(ctx, draft, assistantwire.StrengthCard{
		ID:           draft.CardID,
		Conversation: draft.Conversation,
		MachineID:    draft.MachineID,
		Version:      1,
		At:           now,
	}); err != nil {
		t.Fatal(err)
	}

	// Delete an exercise still referenced by rows 1 and 2 of the open draft.
	if deleted, err := st.HealthStrengthExerciseDelete(ctx, flyID); err != nil || !deleted {
		t.Fatalf("delete exercise = %v, %v", deleted, err)
	}

	// Opening strength.edit loads all 3 sets into the working copy.
	openRes := strengthPageHTTP(t, s, strengthPageState{Page: "strength.edit", Draft: draftID, Rev: 1}, "", nil, 11)
	p := strengthState(t, openRes)
	if len(p.Work) != 3 {
		t.Fatalf("initial work len = %d, want 3", len(p.Work))
	}

	formValues := func(work []draftSet) map[string]string {
		vals := map[string]string{}
		for i, set := range work {
			vals[fmt.Sprintf("exercise_%d", i)] = set.Exercise
			vals[fmt.Sprintf("weight_%d", i)] = fmt.Sprintf("%g", *set.Weight)
			vals[fmt.Sprintf("reps_%d", i)] = fmt.Sprintf("%d", set.Reps)
			vals[fmt.Sprintf("warmup_%d", i)] = fmt.Sprintf("%t", set.Warmup)
		}
		return vals
	}
	rawCall := func(state strengthPageState, action string, vals map[string]string) int {
		raw, _ := json.Marshal(state)
		return intakePageHTTP(s, "", action, vals, string(raw), 11, "full").Code
	}

	// Save must still fail while any row references the deleted exercise.
	if code := rawCall(p, "save", formValues(p.Work)); code != 400 {
		t.Fatalf("save with deleted exercise = %d, want 400", code)
	}
	// Add must refuse duplicating a trailing row whose exercise was deleted.
	if code := rawCall(p, "add", formValues(p.Work)); code != 400 {
		t.Fatalf("add duplicating deleted exercise = %d, want 400", code)
	}
	// Switching a valid row to a deleted exercise must still be rejected.
	badSwitch := formValues(p.Work)
	badSwitch["exercise_0"] = flyID
	if code := rawCall(p, "set:0", badSwitch); code != 400 {
		t.Fatalf("set switching to deleted exercise = %d, want 400", code)
	}

	// Reassign row 1 to an active exercise while row 2 still references the deleted exercise.
	reassignVals := formValues(p.Work)
	reassignVals["exercise_1"] = benchID
	reassigned := strengthPageHTTP(t, s, p, "set:1", reassignVals, 11)
	p = strengthState(t, reassigned)
	if len(p.Work) != 3 || p.Work[1].Exercise != benchID || p.Work[2].Exercise != flyID {
		t.Fatalf("after reassign work = %+v", p.Work)
	}

	// Remove the remaining deleted-exercise row (row 2).
	removed := strengthPageHTTP(t, s, p, "remove:2", formValues(p.Work), 11)
	p = strengthState(t, removed)
	if len(p.Work) != 2 || p.Work[0].Exercise != benchID || p.Work[1].Exercise != benchID {
		t.Fatalf("after remove work = %+v", p.Work)
	}

	// Once all deleted exercises are cleared, save succeeds and persists the recovered draft.
	saved := strengthPageHTTP(t, s, p, "save", formValues(p.Work), 11)
	if !saved.Pop {
		t.Fatalf("expected save to pop editor after cleanup, got %+v", saved)
	}
	gotDraft, err := st.HealthStrengthDraft(ctx, draftID)
	if err != nil || gotDraft == nil || gotDraft.Revision != 2 {
		t.Fatalf("saved draft = %+v, err = %v", gotDraft, err)
	}
	var savedBody strengthDraftBody
	if err := json.Unmarshal(gotDraft.Body, &savedBody); err != nil {
		t.Fatal(err)
	}
	if len(savedBody.Sets) != 2 || savedBody.Sets[0].Exercise != benchID || savedBody.Sets[1].Exercise != benchID {
		t.Fatalf("saved draft sets = %+v", savedBody.Sets)
	}
}
