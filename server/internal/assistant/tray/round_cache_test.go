package tray

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestRoundMatchesUnprunedSortOnLargeMixedHistory(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	todos, sessions, interactions, conversations := buildSortBenchData(now)

	// Append edge-case closed and relational to-dos to ensure pruning preserves every boundary:
	// 1. Old closed to-do with undelivered result report (must stay in Running).
	todos = append(todos, assistantwire.TrayTodo{
		ID:           "todo_edge_undelivered",
		Title:        "Closed with undelivered report",
		Origin:       "conv-01",
		CreatedAt:    now.Add(-96 * time.Hour),
		UpdatedAt:    now.Add(-72 * time.Hour),
		DoneAt:       now.Add(-72 * time.Hour),
		ResultReport: &assistantwire.TrayResultReport{State: "pending"},
	})
	// 2. Old closed parent bridging an open child to an open grandparent (taskRoots must walk through it).
	todos = append(todos,
		assistantwire.TrayTodo{
			ID:        "todo_edge_grandparent",
			Title:     "Open grandparent",
			Origin:    "conv-02",
			CreatedAt: now.Add(-10 * time.Hour),
			UpdatedAt: now.Add(-1 * time.Hour),
			Agents:    []assistantwire.TrayAgent{{MachineID: wireids.MachineID(sessions[0].MachineID), SessionID: wireids.SessionID(sessions[0].SessionID)}},
		},
		assistantwire.TrayTodo{
			ID:        "todo_edge_closed_bridge",
			Title:     "Old closed bridge parent",
			Origin:    "conv-02",
			PartOf:    "todo_edge_grandparent",
			CreatedAt: now.Add(-120 * time.Hour),
			UpdatedAt: now.Add(-100 * time.Hour),
			DoneAt:    now.Add(-100 * time.Hour),
		},
		assistantwire.TrayTodo{
			ID:        "todo_edge_grandchild",
			Title:     "Open grandchild",
			Origin:    "conv-02",
			PartOf:    "todo_edge_closed_bridge",
			CreatedAt: now.Add(-5 * time.Hour),
			UpdatedAt: now.Add(-30 * time.Minute),
			Agents:    []assistantwire.TrayAgent{{MachineID: wireids.MachineID(sessions[5].MachineID), SessionID: wireids.SessionID(sessions[5].SessionID)}},
		},
	)
	// 3. Old closed failed start (must not be dropped as inert).
	todos = append(todos, assistantwire.TrayTodo{
		ID:         "todo_edge_failed_done",
		Title:      "Done failed start",
		Origin:     "conv-03",
		CreatedAt:  now.Add(-40 * time.Hour),
		UpdatedAt:  now.Add(-40 * time.Hour),
		DoneAt:     now.Add(-40 * time.Hour),
		StartError: "offline",
	})
	// 4. Duplicate ID where first is old closed and second is open.
	todos = append(todos,
		assistantwire.TrayTodo{
			ID:        "todo_edge_dup",
			Title:     "Duplicate closed",
			Origin:    "conv-04",
			CreatedAt: now.Add(-90 * time.Hour),
			UpdatedAt: now.Add(-80 * time.Hour),
			DoneAt:    now.Add(-80 * time.Hour),
		},
		assistantwire.TrayTodo{
			ID:        "todo_edge_dup",
			Title:     "Duplicate open",
			Origin:    "conv-04",
			CreatedAt: now.Add(-1 * time.Hour),
			UpdatedAt: now.Add(-10 * time.Minute),
			Agents:    []assistantwire.TrayAgent{{MachineID: wireids.MachineID(sessions[10].MachineID), SessionID: wireids.SessionID(sessions[10].SessionID)}},
		},
	)
	// 5. Exactly on the 24h boundary vs 1ms inside the 24h window.
	todos = append(todos,
		assistantwire.TrayTodo{
			ID:        "todo_edge_24h_exact",
			Title:     "Expired at exact 24h",
			Origin:    "conv-05",
			CreatedAt: now.Add(-25 * time.Hour),
			UpdatedAt: now.Add(-24 * time.Hour),
			DoneAt:    now.Add(-24 * time.Hour),
		},
		assistantwire.TrayTodo{
			ID:        "todo_edge_24h_inside",
			Title:     "Inside 24h by 1ms",
			Origin:    "conv-05",
			CreatedAt: now.Add(-25 * time.Hour),
			UpdatedAt: now.Add(-24*time.Hour + time.Millisecond),
			DoneAt:    now.Add(-24*time.Hour + time.Millisecond),
		},
	)

	analysis := Analyze(todos, now)
	// Build a reference Analysis with pruning disabled (a mismatched slice base forces the full unpruned path).
	unpruned := &Analysis{
		superseded: analysis.superseded,
		at:         analysis.at,
		expires:    analysis.expires,
	}

	round := NewRound(sessions, interactions, now, true, analysis)
	in := assistantwire.TrayInput{
		Main:         "main-chat",
		SideFold:     true,
		Now:          now,
		Todos:        todos,
		Interactions: interactions,
	}
	for _, c := range conversations {
		in.Conversation = c
		got := round.Sort(in, time.UTC)
		want := SortWithAnalysis(in, sessions, time.UTC, unpruned)
		if !jsonEqual(t, got, want) {
			t.Fatalf("conversation %s: pruned round sort differs from unpruned sort", c)
		}
	}

	// Verify grandchild folded under grandparent through the old closed bridge.
	in.Conversation = "conv-02"
	gotConv2 := round.Sort(in, time.UTC)
	var foundGrandchild bool
	for _, r := range gotConv2.Running.Rows {
		if r.Key == "task:todo_edge_grandchild" {
			foundGrandchild = true
			if r.Root != "task:todo_edge_grandparent" {
				t.Fatalf("grandchild root = %q, want task:todo_edge_grandparent", r.Root)
			}
		}
	}
	if !foundGrandchild {
		t.Fatal("grandchild missing from conv-02 running rows")
	}

	// Verify 24h boundary precision.
	in.Conversation = "conv-05"
	gotConv5 := round.Sort(in, time.UTC)
	var sawExact, sawInside bool
	for _, r := range gotConv5.Finished.Rows {
		if r.Key == "task:todo_edge_24h_exact" {
			sawExact = true
		}
		if r.Key == "task:todo_edge_24h_inside" {
			sawInside = true
		}
	}
	if sawExact || !sawInside {
		t.Fatalf("24h boundary mismatch: sawExact=%v sawInside=%v", sawExact, sawInside)
	}
}

func TestRoundStampTimeBoundariesAndUpdatedAtSensitivity(t *testing.T) {
	baseNow := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	makeStamp := func(todos []assistantwire.TrayTodo, sessions []*proto.Session, loc *time.Location, now time.Time) (*RoundStamp, []byte) {
		analysis := Analyze(todos, now)
		in := assistantwire.TrayInput{
			Main:     "main-chat",
			SideFold: true,
			Now:      now,
			Todos:    todos,
		}
		round := NewRound(sessions, nil, now, true, analysis)
		in.Conversation = "main-chat"
		_ = round.Sort(in, loc)
		return round.Stamp(nil, in, sessions, loc)
	}

	t.Run("someday_until_expiry", func(t *testing.T) {
		until := baseNow.Add(5 * time.Second)
		todos := []assistantwire.TrayTodo{
			{ID: "t-failed", Title: "Rebuild shared index", Origin: "main-chat", CreatedAt: baseNow, UpdatedAt: baseNow, StartError: "offline"},
			{ID: "t-retry", Title: "Rebuild shared index", Origin: "main-chat", CreatedAt: baseNow, UpdatedAt: baseNow, SomedayUntil: until},
		}
		stamp, _ := makeStamp(todos, nil, time.UTC, baseNow)
		if !stamp.ValidAt(until.Add(-time.Nanosecond)) {
			t.Fatal("stamp expired before SomedayUntil boundary")
		}
		if stamp.ValidAt(until) {
			t.Fatal("stamp stayed valid at exact SomedayUntil boundary")
		}
	})

	t.Run("failed_start_48h_expiry", func(t *testing.T) {
		updatedAt := baseNow.Add(-48*time.Hour + 3*time.Second)
		todos := []assistantwire.TrayTodo{{
			ID:         "t-failed-start",
			Title:      "Failed start",
			Origin:     "main-chat",
			CreatedAt:  updatedAt,
			UpdatedAt:  updatedAt,
			StartError: "offline",
		}}
		stamp, _ := makeStamp(todos, nil, time.UTC, baseNow)
		expiry := updatedAt.Add(48 * time.Hour)
		if !stamp.ValidAt(expiry.Add(-time.Nanosecond)) {
			t.Fatal("stamp expired before failed-start 48h boundary")
		}
		if stamp.ValidAt(expiry) {
			t.Fatal("stamp stayed valid at exact failed-start 48h boundary")
		}
	})

	t.Run("finished_24h_expiry", func(t *testing.T) {
		doneAt := baseNow.Add(-24*time.Hour + 5*time.Second)
		todos := []assistantwire.TrayTodo{{
			ID:        "t-fin",
			Title:     "Done recently",
			Origin:    "main-chat",
			CreatedAt: doneAt.Add(-time.Hour),
			UpdatedAt: doneAt,
			DoneAt:    doneAt,
		}}
		stamp, _ := makeStamp(todos, nil, time.UTC, baseNow)
		expiry := doneAt.Add(24 * time.Hour)
		if !stamp.ValidAt(expiry.Add(-time.Nanosecond)) {
			t.Fatal("stamp expired before 24h boundary")
		}
		if stamp.ValidAt(expiry) {
			t.Fatal("stamp stayed valid at exact 24h expiry")
		}
	})

	t.Run("shelve_48h_expiry", func(t *testing.T) {
		updatedAt := baseNow.Add(-48*time.Hour + 3*time.Second)
		todos := []assistantwire.TrayTodo{{
			ID:        "t-stale",
			Title:     "Idle task",
			Origin:    "main-chat",
			CreatedAt: updatedAt,
			UpdatedAt: updatedAt,
		}}
		stamp, _ := makeStamp(todos, nil, time.UTC, baseNow)
		expiry := updatedAt.Add(48 * time.Hour)
		if !stamp.ValidAt(expiry.Add(-time.Nanosecond)) {
			t.Fatal("stamp expired before 48h shelve boundary")
		}
		if stamp.ValidAt(expiry) {
			t.Fatal("stamp stayed valid at exact 48h shelve boundary")
		}
	})

	t.Run("pr_freshness_15m_expiry", func(t *testing.T) {
		checkedAt := baseNow.Add(-15*time.Minute + 2*time.Second)
		todos := []assistantwire.TrayTodo{{
			ID:        "t-pr",
			Title:     "PR waiting merge",
			Origin:    "main-chat",
			CreatedAt: baseNow.Add(-time.Hour),
			UpdatedAt: baseNow.Add(-time.Hour),
			PRURL:     "https://example.com/org/repo/pull/42",
			PRStatus: &assistantwire.TrayPR{
				URL:       "https://example.com/org/repo/pull/42",
				State:     "open",
				CheckedAt: checkedAt,
			},
		}}
		stamp, _ := makeStamp(todos, nil, time.UTC, baseNow)
		expiry := checkedAt.Add(15*time.Minute + time.Millisecond)
		if !stamp.ValidAt(expiry.Add(-time.Nanosecond)) {
			t.Fatal("stamp expired before PR freshness boundary")
		}
		if stamp.ValidAt(expiry) {
			t.Fatal("stamp stayed valid past PR freshness boundary")
		}
	})

	t.Run("usage_limit_grace_expiry", func(t *testing.T) {
		resetAt := baseNow.Add(-10*time.Minute + 4*time.Second)
		sess := &proto.Session{
			MachineID:         "m1",
			SessionID:         "s1",
			State:             "idle",
			Status:            "idle",
			TurnError:         "usage limit reached",
			TurnErrorKind:     "usage_limit",
			TurnErrorResetsAt: &resetAt,
		}
		todos := []assistantwire.TrayTodo{{
			ID:        "t-limit",
			Title:     "Rate limited task",
			Origin:    "main-chat",
			CreatedAt: baseNow.Add(-time.Hour),
			UpdatedAt: baseNow.Add(-time.Hour),
			Agents:    []assistantwire.TrayAgent{{MachineID: "m1", SessionID: "s1"}},
		}}
		stamp, _ := makeStamp(todos, []*proto.Session{sess}, time.UTC, baseNow)
		expiry := resetAt.Add(10*time.Minute + time.Millisecond)
		if !stamp.ValidAt(expiry.Add(-time.Nanosecond)) {
			t.Fatal("stamp expired before usage limit grace boundary")
		}
		if stamp.ValidAt(expiry) {
			t.Fatal("stamp stayed valid past usage limit grace boundary")
		}
	})

	t.Run("due_date_zone_boundary_and_zone_change", func(t *testing.T) {
		east8 := time.FixedZone("CST", 8*3600)
		west6 := time.FixedZone("CST", -6*3600)
		east8Copy := time.FixedZone("CST", 8*3600)
		now := time.Date(2026, 12, 16, 15, 59, 55, 0, time.UTC) // 23:59:55 in UTC+8
		todos := []assistantwire.TrayTodo{{
			ID:        "t-due",
			Title:     "Due today",
			Origin:    "main-chat",
			CreatedAt: now.Add(-72 * time.Hour),
			UpdatedAt: now.Add(-72 * time.Hour),
			DueDate:   "2026-12-16",
		}}
		stamp, buf := makeStamp(todos, nil, east8, now)
		in := assistantwire.TrayInput{Main: "main-chat", SideFold: true, Now: now, Todos: todos}
		if ok, _ := stamp.Matches(buf, in, nil, east8Copy); !ok {
			t.Fatal("equivalent zone value should match stamp")
		}
		if ok, _ := stamp.Matches(buf, in, nil, west6); ok {
			t.Fatal("same-name zone with different offset must not match stamp")
		}
		dueEnd := time.Date(2026, 12, 16, 23, 59, 59, 0, east8)
		if !stamp.ValidAt(dueEnd) {
			t.Fatal("stamp expired before due date end")
		}
		if stamp.ValidAt(dueEnd.Add(time.Millisecond)) {
			t.Fatal("stamp stayed valid past due date end")
		}
	})

	t.Run("same_pointer_zone_mutation", func(t *testing.T) {
		now := time.Date(2026, 12, 16, 15, 59, 55, 0, time.UTC)
		todos := []assistantwire.TrayTodo{{
			ID:        "t-zone-pointer",
			Title:     "Due today",
			Origin:    "main-chat",
			CreatedAt: now.Add(-72 * time.Hour),
			UpdatedAt: now.Add(-72 * time.Hour),
			DueDate:   "2026-12-16",
		}}
		loc := time.FixedZone("Mutable", 8*3600)
		stamp, buf := makeStamp(todos, nil, loc, now)
		*loc = *time.FixedZone("Mutable", -6*3600)
		in := assistantwire.TrayInput{Main: "main-chat", SideFold: true, Now: now, Todos: todos}
		if ok, _ := stamp.Matches(buf, in, nil, loc); ok {
			t.Fatal("same-pointer zone mutation must invalidate stamp")
		}
	})

	t.Run("working_vs_idle_updated_at_sensitivity", func(t *testing.T) {
		working := &proto.Session{
			MachineID: "m1", SessionID: "s-work", State: "working", Status: "working",
			UpdatedAt: baseNow.Add(-time.Minute), StateSince: baseNow.Add(-2 * time.Minute),
		}
		idle := &proto.Session{
			MachineID: "m1", SessionID: "s-idle", State: "idle", Status: "idle",
			UpdatedAt: baseNow.Add(-47 * time.Hour), StateSince: baseNow.Add(-48 * time.Hour),
		}
		todos := []assistantwire.TrayTodo{
			{
				ID: "t-work", Title: "Working", Origin: "main-chat",
				CreatedAt: baseNow.Add(-2 * time.Hour), UpdatedAt: baseNow.Add(-2 * time.Hour),
				Agents: []assistantwire.TrayAgent{{MachineID: "m1", SessionID: "s-work"}},
			},
			{
				ID: "t-idle", Title: "Idle", Origin: "main-chat",
				CreatedAt: baseNow.Add(-72 * time.Hour), UpdatedAt: baseNow.Add(-72 * time.Hour),
				Agents: []assistantwire.TrayAgent{{MachineID: "m1", SessionID: "s-idle"}},
			},
		}
		sessions := []*proto.Session{working, idle}
		stamp, buf := makeStamp(todos, sessions, time.UTC, baseNow)
		in := assistantwire.TrayInput{Main: "main-chat", SideFold: true, Now: baseNow, Todos: todos}

		// Mutating UpdatedAt on a working session keeps the stamp valid.
		working.UpdatedAt = baseNow.Add(500 * time.Millisecond)
		var ok bool
		ok, buf = stamp.Matches(buf, in, sessions, time.UTC)
		if !ok {
			t.Fatal("working session UpdatedAt churn should still hit stamp")
		}

		// Mutating UpdatedAt on an idle shelvable session must miss the stamp.
		idle.UpdatedAt = baseNow.Add(-49 * time.Hour)
		ok, _ = stamp.Matches(buf, in, sessions, time.UTC)
		if ok {
			t.Fatal("idle shelvable session UpdatedAt change must invalidate stamp")
		}
	})

	t.Run("rollback_and_uncacheable_inputs", func(t *testing.T) {
		todos := []assistantwire.TrayTodo{{ID: "t1", Title: "Open", Origin: "main-chat", CreatedAt: baseNow, UpdatedAt: baseNow}}
		stamp, _ := makeStamp(todos, nil, time.UTC, baseNow)
		if stamp.ValidAt(baseNow.Add(-time.Nanosecond)) {
			t.Fatal("clock rollback must invalidate stamp")
		}
		// Zero Now produces nil stamp.
		zeroStamp, _ := makeStamp(todos, nil, time.UTC, time.Time{})
		if zeroStamp != nil {
			t.Fatal("zero Now must not produce a reusable stamp")
		}
		// Non-empty Feed or Cards produces nil stamp.
		analysis := Analyze(todos, baseNow)
		in := assistantwire.TrayInput{
			Main: "main-chat", SideFold: true, Now: baseNow, Todos: todos,
			Feed: []assistantwire.FeedItem{{ID: "f1", Kind: "message", At: baseNow}},
		}
		round := NewRound(nil, nil, baseNow, true, analysis)
		if s, _ := round.Stamp(nil, in, nil, time.UTC); s != nil {
			t.Fatalf("non-empty feed must not produce a stamp: %+v", s)
		}
		in.Feed = nil
		in.Cards = []assistantwire.TaskCard{{ID: "c1", TodoID: "t1", At: baseNow, UpdatedAt: baseNow}}
		if s, _ := round.Stamp(nil, in, nil, time.UTC); s != nil {
			t.Fatalf("non-empty cards must not produce a stamp: %+v", s)
		}
	})

	// Ensure helper builds expected fixture size.
	all, _, _, convs := buildSortBenchData(baseNow)
	if len(all) != 5244 || len(convs) != 25 {
		t.Fatalf("unexpected fixture size: todos=%d convs=%d", len(all), len(convs))
	}
	_ = fmt.Sprint(len(all))
}
