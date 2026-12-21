package traytell

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// benchRow is one list row as GET /api/v1/todos writes it: the fields the tray reads and some it skips.
type benchRow struct {
	assistantwire.TrayTodo
	Notes string         `json:"notes"`
	View  map[string]any `json:"view"`
}

// benchList is n list rows, nearly all finished long ago, each naming a plan of its own, with the plans' JSON as the
// manager's loader answers it: the scale of #34657 (about 90 open and 5,200 closed to-dos).
func benchList(n int, round int) ([]byte, []byte) {
	base := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	rows := make([]benchRow, n)
	plans := make(map[string]assistantwire.TrayPlan, n)
	for i := range rows {
		id, plan := wireids.TodoID(fmt.Sprintf("todo_%06d", i)), fmt.Sprintf("plan_%06d", i)
		at := base.Add(time.Duration(i) * time.Minute)
		row := assistantwire.TrayTodo{ID: id, Title: fmt.Sprintf("fix the login crash %d", i), Origin: fmt.Sprintf("chat_%d", i%40),
			PlanID: assistantwire.TrayPlanID(plan), CreatedAt: at, UpdatedAt: at, PrerequisiteBlockers: []string{},
			Agents:      []assistantwire.TrayAgent{{MachineID: "box", SessionID: wireids.SessionID(fmt.Sprintf("s%06d", i))}},
			Supervision: &assistantwire.TraySupervision{Supervisor: fmt.Sprintf("chat_%d", i%40), State: "accepted", UpdatedAt: at},
			Check:       &assistantwire.TrayCheck{Verdict: "done"}, PRURL: fmt.Sprintf("https://example.com/o/r/pull/%d", i)}
		if i >= 90 {
			row.DoneAt = at.Add(40 * time.Minute)
		}
		if i == 0 {
			row.Title = fmt.Sprintf("fix the login crash, round %d", round)
		}
		rows[i] = benchRow{TrayTodo: row, Notes: "the login page crashes in landscape",
			View: map[string]any{"phase": "done", "section": "done", "line": map[string]any{"text": "merged and covered by a UI test"}}}
		plans[plan] = assistantwire.TrayPlan{ID: assistantwire.TrayPlanID(plan), Conversation: row.Origin, State: "started", CreatedAt: at,
			Tasks: []assistantwire.TrayPlanTask{{TodoID: id}, {}}}
	}
	rawRows, _ := json.Marshal(rows)
	rawPlans, _ := json.Marshal(plans)
	return rawRows, rawPlans
}

// BenchmarkRoundNewList: a live round under a new to-do list generation, which reads the list rows and the plans
// again (#34657, item 1). same: nothing changed since the round before; one: one row's title changed.
func BenchmarkRoundNewList(b *testing.B) {
	for _, n := range []int{1000, 5000} {
		for _, change := range []string{"same", "one"} {
			b.Run(fmt.Sprintf("todos=%d/%s", n, change), func(b *testing.B) {
				lists := [2][]byte{}
				lists[0], _ = benchList(n, 0)
				lists[1], _ = benchList(n, 1)
				_, plans := benchList(n, 0)
				in := assistantwire.TrayInput{Main: "chat_0", Now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
				var tl Teller
				gen := uint64(1)
				load := func([]string) []byte { return plans }
				tl.Round(gen, func() []byte { return lists[0] }, load, in, nil, time.UTC)
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					gen++
					rows := lists[0]
					if change == "one" {
						rows = lists[i%2]
					}
					tl.Round(gen, func() []byte { return rows }, load, in, nil, time.UTC)
				}
			})
		}
	}
}

const (
	benchTotalTodos       = 5244
	benchClosedHistorical = 5103
	benchOpenAndRecent    = benchTotalTodos - benchClosedHistorical // 141
	benchMachines         = 10
	benchSessionsPerHost  = 20
	benchConversations    = 24 // plus main-chat = 25
)

func buildBenchFixture(tb testing.TB, now time.Time) (
	todos []assistantwire.TrayTodo,
	sessions []*proto.Session,
	interactions []proto.Interaction,
) {
	tb.Helper()
	todos = make([]assistantwire.TrayTodo, 0, benchTotalTodos)
	sessions = make([]*proto.Session, 0, benchMachines*benchSessionsPerHost)

	for m := range benchMachines {
		machineID := fmt.Sprintf("host-%02d", m)
		for s := range benchSessionsPerHost {
			sessID := fmt.Sprintf("sess-%02d-%02d", m, s)
			state := "idle"
			status := "idle"
			switch s % 5 {
			case 0:
				state, status = "working", "working"
			case 1:
				state, status = "unread", "done"
			case 2:
				state, status = "needs_you", "blocked"
			}
			sess := &proto.Session{
				MachineID:  machineID,
				SessionID:  sessID,
				State:      state,
				Status:     status,
				UpdatedAt:  now.Add(-time.Duration(s) * time.Minute),
				StateSince: now.Add(-time.Duration(s+1) * time.Minute),
				LastText:   "streaming tool output...",
			}
			if s == 19 {
				sess.Hierarchy = &proto.SessionHierarchy{
					FoldedUnder: fmt.Sprintf("sess-%02d-00", m),
					FoldedAs:    "side",
				}
			}
			sessions = append(sessions, sess)
		}
	}

	// 5,103 historical closed to-dos (older than 25h).
	for i := range benchClosedHistorical {
		conv := fmt.Sprintf("conv-%02d", (i%benchConversations)+1)
		if i%5 == 0 {
			conv = "main-chat"
		}
		doneAt := now.Add(-time.Duration(30+i%720) * time.Hour)
		td := assistantwire.TrayTodo{
			ID:        wireids.TodoID(fmt.Sprintf("todo_hist_%05d", i)),
			Title:     fmt.Sprintf("Historical task %d for repo cleanup", i),
			Origin:    conv,
			CreatedAt: doneAt.Add(-2 * time.Hour),
			UpdatedAt: doneAt,
			DoneAt:    doneAt,
			SeenAt:    doneAt.Add(time.Minute),
		}
		if i%17 == 0 {
			td.CancelledAt = doneAt
			td.DoneBy = "cancelled"
		}
		if i%11 == 0 {
			td.PRURL = fmt.Sprintf("https://example.com/org/repo/pull/%d", i+1000)
		}
		if i%13 == 0 && i > 0 {
			td.PartOf = wireids.TodoID(fmt.Sprintf("todo_hist_%05d", i-1))
		}
		todos = append(todos, td)
	}

	// 141 open and recently finished to-dos (80 open + 61 finished within 24h).
	const openCount = 80
	for i := range benchOpenAndRecent {
		conv := fmt.Sprintf("conv-%02d", (i%benchConversations)+1)
		if i%4 == 0 {
			conv = "main-chat"
		}
		id := wireids.TodoID(fmt.Sprintf("todo_live_%03d", i))
		if i < openCount {
			sess := sessions[i%len(sessions)]
			td := assistantwire.TrayTodo{
				ID:        id,
				Title:     fmt.Sprintf("Active task %d in %s", i, conv),
				Origin:    conv,
				CreatedAt: now.Add(-time.Duration(i+1) * time.Hour),
				UpdatedAt: now.Add(-time.Duration(i%12) * time.Minute),
				Agents: []assistantwire.TrayAgent{{
					MachineID: wireids.MachineID(sess.MachineID),
					SessionID: wireids.SessionID(sess.SessionID),
				}},
			}
			switch i % 8 {
			case 0:
				td.Supervision = &assistantwire.TraySupervision{
					Supervisor: fmt.Sprintf("conv-%02d", ((i+1)%benchConversations)+1),
					State:      "pending_review",
					UpdatedAt:  now.Add(-5 * time.Minute),
				}
			case 1:
				td.Supervision = &assistantwire.TraySupervision{
					Supervisor: conv,
					State:      "parked",
					Parked:     &assistantwire.TrayParked{},
					UpdatedAt:  now.Add(-10 * time.Minute),
				}
			case 2:
				td.Supervision = &assistantwire.TraySupervision{
					Supervisor: conv,
					State:      "user_check",
					UpdatedAt:  now.Add(-2 * time.Minute),
				}
			case 3:
				// Shelved candidate (>48h idle).
				td.Agents = nil
				td.CreatedAt = now.Add(-72 * time.Hour)
				td.UpdatedAt = now.Add(-60 * time.Hour)
			case 4:
				// Not started parent with subtask.
				td.Agents = nil
			case 5:
				// Subtask of i-1.
				if i > 0 {
					td.PartOf = wireids.TodoID(fmt.Sprintf("todo_live_%03d", i-1))
				}
			case 6:
				// Failed start.
				td.Agents = nil
				td.StartError = "host offline"
			}
			todos = append(todos, td)
		} else {
			recentIdx := i - openCount
			doneAt := now.Add(-time.Duration(10+recentIdx*15) * time.Minute)
			td := assistantwire.TrayTodo{
				ID:        id,
				Title:     fmt.Sprintf("Recently finished task %d", recentIdx),
				Origin:    conv,
				CreatedAt: doneAt.Add(-time.Hour),
				UpdatedAt: doneAt,
				DoneAt:    doneAt,
			}
			if recentIdx%2 == 0 {
				td.SeenAt = doneAt.Add(time.Minute)
			}
			todos = append(todos, td)
		}
	}

	// 10 pending interactions across hosts.
	interactions = make([]proto.Interaction, 0, 10)
	for i := range 10 {
		sess := sessions[i*5+2]
		interactions = append(interactions, proto.Interaction{
			ID:         fmt.Sprintf("ix-%02d", i),
			MachineID:  sess.MachineID,
			SessionID:  sess.SessionID,
			Kind:       "question",
			CreatedAt:  now.Add(-time.Duration(10-i) * time.Second),
			Delegating: i%3 == 0,
		})
	}
	return todos, sessions, interactions
}

func BenchmarkTellerRound5244(b *testing.B) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	todos, sessions, interactions := buildBenchFixture(b, now)
	rows := trayRowsJSON(b, todos)
	in := assistantwire.TrayInput{
		Main:                 "main-chat",
		BackgroundSupervisor: "bg-sup",
		Interactions:         interactions,
		Now:                  now,
	}

	b.Run("steady_state_unchanged", func(b *testing.B) {
		var tl Teller
		tl.Round(1, rows, nil, in, sessions, time.UTC)
		cur := in
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			cur.Now = now.Add(time.Duration(i+1) * time.Millisecond)
			_ = tl.Round(1, rows, nil, cur, sessions, time.UTC)
		}
	})

	b.Run("steady_state_irrelevant_session_churn", func(b *testing.B) {
		var tl Teller
		tl.Round(1, rows, nil, in, sessions, time.UTC)
		cur := in
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			sessions[0].Rev = int64(i + 1)
			sessions[0].LastText = "streaming..."
			sessions[0].ContextTokens = int32(i % 100000)
			sessions[0].UpdatedAt = now.Add(time.Duration(i+1) * time.Millisecond)
			cur.Now = now.Add(time.Duration(i+1) * time.Millisecond)
			_ = tl.Round(1, rows, nil, cur, sessions, time.UTC)
		}
	})

	b.Run("session_state_changed", func(b *testing.B) {
		var tl Teller
		tl.Round(1, rows, nil, in, sessions, time.UTC)
		cur := in
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if i%2 == 0 {
				sessions[0].State, sessions[0].Status = "idle", "idle"
			} else {
				sessions[0].State, sessions[0].Status = "working", "working"
			}
			cur.Now = now.Add(time.Duration(i+1) * time.Millisecond)
			_ = tl.Round(1, rows, nil, cur, sessions, time.UTC)
		}
	})
}
