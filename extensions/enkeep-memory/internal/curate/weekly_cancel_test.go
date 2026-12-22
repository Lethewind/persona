package curate

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
)

type blockingWeeklyCardModel struct {
	cardCalls atomic.Int32
	onCard2   func(ctx context.Context) error
}

func (m *blockingWeeklyCardModel) Complete(ctx context.Context, req model.Request) (model.Response, error) {
	if req.Step == "cards" {
		n := m.cardCalls.Add(1)
		if n == 1 {
			var in map[string]any
			_ = json.Unmarshal([]byte(req.User), &in)
			it, _ := cardIDs(in)
			var firstItem string
			for _, id := range it {
				firstItem = id
				break
			}
			var lines []any
			if firstItem != "" {
				lines = append(lines, map[string]any{
					"line":  "",
					"part":  "fact",
					"dim":   "role",
					"text":  "Synthetic project lead",
					"items": []string{firstItem},
				})
			}
			b, _ := json.Marshal(map[string]any{"lines": lines, "skip": []string{}, "advice": ""})
			return model.Response{Text: string(b)}, nil
		}
		if m.onCard2 != nil {
			if err := m.onCard2(ctx); err != nil {
				return model.Response{}, err
			}
		}
		<-ctx.Done()
		return model.Response{}, ctx.Err()
	}
	return model.Response{Text: `{}`}, nil
}

// TestWeeklyCardsCancelNoErrorAndPersistsCheckpointAndGuardsRetier verifies:
//  1. Canceling a blocked S10 cards call does not increment cards_errors.
//  2. RunWeekly persists WeeklyCheckpoint with completed stages and people cursor before exiting.
//  3. defer releaseCold() -> retierLocked("") executes with Store.InFlightSaves() > 0.
func TestWeeklyCardsCancelNoErrorAndPersistsCheckpointAndGuardsRetier(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "force")
	c := cardCurator(t)
	// Add a second focus contact so S10 processes two people sequentially.
	c.St.S.Contacts[pB] = &entry.Contact{
		Person: pB,
		Name:   "Contact Bravo",
		Ties:   map[string]int{people.TieDM: 3},
		Score:  8,
		First:  "2026-11-01",
		Last:   "2026-11-05",
	}
	cardAct(c, pA, entry.PartFact, "role", "role-alpha", "chats/g1", "2026-11-02", pA, false)
	cardAct(c, pB, entry.PartFact, "role", "role-bravo", "chats/g2", "2026-11-03", pB, false)
	if err := c.St.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}
	c.St.Unlock()

	var retierSawInFlight atomic.Int32
	c.St.ColdRetierHook = func() {
		if n := c.St.InFlightSaves(); n > 0 {
			retierSawInFlight.Store(n)
		}
	}
	defer func() { c.St.ColdRetierHook = nil }()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := &blockingWeeklyCardModel{
		onCard2: func(callCtx context.Context) error {
			cancel()
			<-callCtx.Done()
			return callCtx.Err()
		},
	}
	c.Model = m

	_, err := c.RunWeekly(ctx, "2026-W45", false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("RunWeekly err = %v, want context.Canceled", err)
	}

	// Verify WeeklyCheckpoint was persisted on cancel with cards_errors == 0 and first person saved.
	cp, lerr := LoadWeeklyCheckpoint(c.St.Dir)
	if lerr != nil || cp == nil {
		t.Fatalf("LoadWeeklyCheckpoint = %+v, %v; want persisted checkpoint", cp, lerr)
	}
	if cp.Stage != StageS10WeeklyPeople {
		t.Fatalf("checkpoint stage = %q, want %q", cp.Stage, StageS10WeeklyPeople)
	}
	if cp.Counts["cards_errors"] != 0 {
		t.Fatalf("checkpoint cards_errors = %d, want 0", cp.Counts["cards_errors"])
	}
	if cp.Counts["cards_people"] != 1 {
		t.Fatalf("checkpoint cards_people = %d, want 1", cp.Counts["cards_people"])
	}
	if len(cp.StageCursor.PeopleDonePersons) != 1 {
		t.Fatalf("checkpoint PeopleDonePersons = %v, want 1 completed person", cp.StageCursor.PeopleDonePersons)
	}
	if retierSawInFlight.Load() <= 0 {
		t.Fatalf("retierLocked observed InFlightSaves = %d, want > 0", retierSawInFlight.Load())
	}
	if got := c.St.InFlightSaves(); got != 0 {
		t.Fatalf("InFlightSaves after RunWeekly exit = %d, want 0", got)
	}
	c.St.Lock() // match cardCurator cleanup convention
}

// TestWeeklyCardsSingleCallTimeoutDoesNotAbortRun verifies that a single adapter-level
// context.DeadlineExceeded while the parent run ctx is still live counts as a card error
// rather than aborting the entire Weekly pass.
func TestWeeklyCardsSingleCallTimeoutDoesNotAbortRun(t *testing.T) {
	c := cardCurator(t)
	c.St.S.Contacts[pB] = &entry.Contact{
		Person: pB,
		Name:   "Contact Bravo",
		Ties:   map[string]int{people.TieDM: 3},
		Score:  8,
		First:  "2026-11-01",
		Last:   "2026-11-05",
	}
	cardAct(c, pA, entry.PartFact, "role", "role-alpha", "chats/g1", "2026-11-02", pA, false)
	cardAct(c, pB, entry.PartFact, "role", "role-bravo", "chats/g2", "2026-11-03", pB, false)
	if err := c.St.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}
	c.St.Unlock()

	m := &blockingWeeklyCardModel{
		onCard2: func(context.Context) error {
			return context.DeadlineExceeded
		},
	}
	c.Model = m

	run, err := c.RunWeekly(context.Background(), "2026-W45", false)
	if err != nil {
		t.Fatalf("RunWeekly with single-call timeout err = %v, want nil", err)
	}
	if run == nil {
		t.Fatal("RunWeekly returned nil run")
	}
	if run.Counts["cards_people"] != 1 {
		t.Fatalf("cards_people = %d, want 1", run.Counts["cards_people"])
	}
	if run.Counts["cards_errors"] != 1 {
		t.Fatalf("cards_errors = %d, want 1", run.Counts["cards_errors"])
	}
	c.St.Lock() // match cardCurator cleanup convention
}

type cancelAfterValidCardModel struct {
	cardCalls atomic.Int32
	onCard1   func()
}

func (m *cancelAfterValidCardModel) Complete(_ context.Context, req model.Request) (model.Response, error) {
	if req.Step != "cards" {
		return model.Response{Text: `{}`}, nil
	}
	n := m.cardCalls.Add(1)
	if n == 1 && m.onCard1 != nil {
		m.onCard1()
	}
	var in map[string]any
	_ = json.Unmarshal([]byte(req.User), &in)
	it, _ := cardIDs(in)
	var firstItem string
	for _, id := range it {
		firstItem = id
		break
	}
	var lines []any
	if firstItem != "" {
		lines = append(lines, map[string]any{
			"line":  "",
			"part":  "fact",
			"dim":   "role",
			"text":  "Synthetic project lead",
			"items": []string{firstItem},
		})
	}
	b, _ := json.Marshal(map[string]any{"lines": lines, "skip": []string{}, "advice": ""})
	return model.Response{Text: string(b)}, nil
}

// TestWeeklyCardsCancelAfterValidResponsePreservesProgressAndResumes verifies that when the
// parent ctx is canceled just before a card model call returns a valid response (err == nil &&
// ctx.Err() == context.Canceled), RunWeekly credits the completed person in WeeklyCheckpoint,
// returns context.Canceled without marking StageS10WeeklyPeople completed, and resumes cleanly
// on the next run to process the remaining contact.
func TestWeeklyCardsCancelAfterValidResponsePreservesProgressAndResumes(t *testing.T) {
	c := cardCurator(t)
	c.St.S.Contacts[pB] = &entry.Contact{
		Person: pB,
		Name:   "Contact Bravo",
		Ties:   map[string]int{people.TieDM: 3},
		Score:  8,
		First:  "2026-11-01",
		Last:   "2026-11-05",
	}
	cardAct(c, pA, entry.PartFact, "role", "role-alpha", "chats/g1", "2026-11-02", pA, false)
	cardAct(c, pB, entry.PartFact, "role", "role-bravo", "chats/g2", "2026-11-03", pB, false)
	if err := c.St.Save(); err != nil {
		t.Fatalf("Save seed: %v", err)
	}
	c.St.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m := &cancelAfterValidCardModel{
		onCard1: cancel,
	}
	c.Model = m

	_, err := c.RunWeekly(ctx, "2026-W45", false)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("first RunWeekly err = %v, want context.Canceled", err)
	}
	if got := m.cardCalls.Load(); got != 1 {
		t.Fatalf("first RunWeekly cardCalls = %d, want 1 (must stop after pA)", got)
	}

	cp, lerr := LoadWeeklyCheckpoint(c.St.Dir)
	if lerr != nil || cp == nil {
		t.Fatalf("LoadWeeklyCheckpoint = %+v, %v; want persisted checkpoint", cp, lerr)
	}
	if cp.Stage != StageS10WeeklyPeople {
		t.Fatalf("checkpoint stage = %q, want %q", cp.Stage, StageS10WeeklyPeople)
	}
	if cp.HasCompleted(StageS10WeeklyPeople) {
		t.Fatalf("checkpoint unexpectedly marked %q completed", StageS10WeeklyPeople)
	}
	if cp.Counts["cards_people"] != 1 {
		t.Fatalf("checkpoint cards_people = %d, want 1", cp.Counts["cards_people"])
	}
	if cp.Counts["cards_errors"] != 0 {
		t.Fatalf("checkpoint cards_errors = %d, want 0", cp.Counts["cards_errors"])
	}
	if !cp.HasPeoplePerson(pA) {
		t.Fatalf("checkpoint PeopleDonePersons = %v, want %q recorded", cp.StageCursor.PeopleDonePersons, pA)
	}
	if cp.HasPeoplePerson(pB) {
		t.Fatalf("checkpoint PeopleDonePersons = %v, did not expect %q yet", cp.StageCursor.PeopleDonePersons, pB)
	}

	// Resume on a fresh live context: pA must be skipped via checkpoint and pB processed.
	run, err := c.RunWeekly(context.Background(), "2026-W45", false)
	if err != nil {
		t.Fatalf("resumed RunWeekly err = %v, want nil", err)
	}
	if run == nil {
		t.Fatal("resumed RunWeekly returned nil run")
	}
	if got := m.cardCalls.Load(); got != 2 {
		t.Fatalf("total cardCalls after resume = %d, want 2 (1 for pA + 1 for pB)", got)
	}
	if run.Counts["cards_people"] != 2 {
		t.Fatalf("resumed cards_people = %d, want 2", run.Counts["cards_people"])
	}
	if run.Counts["cards_errors"] != 0 {
		t.Fatalf("resumed cards_errors = %d, want 0", run.Counts["cards_errors"])
	}
	c.St.Lock() // match cardCurator cleanup convention
}
