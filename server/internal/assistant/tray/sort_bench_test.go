package tray

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func buildSortBenchData(now time.Time) (
	todos []assistantwire.TrayTodo,
	sessions []*proto.Session,
	interactions []proto.Interaction,
	conversations []wireids.ConversationID,
) {
	const (
		totalTodos       = 5244
		closedHistorical = 5103
		openAndRecent    = totalTodos - closedHistorical
		openCount        = 80
		hosts            = 10
		perHost          = 20
		convCount        = 24
	)
	conversations = make([]wireids.ConversationID, 0, convCount+1)
	conversations = append(conversations, "main-chat")
	for c := 1; c <= convCount; c++ {
		conversations = append(conversations, wireids.ConversationID(fmt.Sprintf("conv-%02d", c)))
	}
	sessions = make([]*proto.Session, 0, hosts*perHost)
	for m := range hosts {
		machineID := fmt.Sprintf("host-%02d", m)
		for s := range perHost {
			sessID := fmt.Sprintf("sess-%02d-%02d", m, s)
			state, status := "idle", "idle"
			switch s % 5 {
			case 0:
				state, status = "working", "working"
			case 1:
				state, status = "unread", "done"
			case 2:
				state, status = "needs_you", "blocked"
			}
			sessions = append(sessions, &proto.Session{
				MachineID:  machineID,
				SessionID:  sessID,
				State:      state,
				Status:     status,
				UpdatedAt:  now.Add(-time.Duration(s) * time.Minute),
				StateSince: now.Add(-time.Duration(s+1) * time.Minute),
			})
		}
	}
	todos = make([]assistantwire.TrayTodo, 0, totalTodos)
	for i := range closedHistorical {
		conv := fmt.Sprintf("conv-%02d", (i%convCount)+1)
		if i%5 == 0 {
			conv = "main-chat"
		}
		doneAt := now.Add(-time.Duration(30+i%720) * time.Hour)
		td := assistantwire.TrayTodo{
			ID:        wireids.TodoID(fmt.Sprintf("todo_hist_%05d", i)),
			Title:     fmt.Sprintf("Historical task %d", i),
			Origin:    conv,
			CreatedAt: doneAt.Add(-2 * time.Hour),
			UpdatedAt: doneAt,
			DoneAt:    doneAt,
			SeenAt:    doneAt.Add(time.Minute),
		}
		if i%13 == 0 && i > 0 {
			td.PartOf = wireids.TodoID(fmt.Sprintf("todo_hist_%05d", i-1))
		}
		todos = append(todos, td)
	}
	for i := range openAndRecent {
		conv := fmt.Sprintf("conv-%02d", (i%convCount)+1)
		if i%4 == 0 {
			conv = "main-chat"
		}
		id := wireids.TodoID(fmt.Sprintf("todo_live_%03d", i))
		if i < openCount {
			sess := sessions[i%len(sessions)]
			td := assistantwire.TrayTodo{
				ID:        id,
				Title:     fmt.Sprintf("Active task %d", i),
				Origin:    conv,
				CreatedAt: now.Add(-time.Duration(i+1) * time.Hour),
				UpdatedAt: now.Add(-time.Duration(i%12) * time.Minute),
				Agents: []assistantwire.TrayAgent{{
					MachineID: wireids.MachineID(sess.MachineID),
					SessionID: wireids.SessionID(sess.SessionID),
				}},
			}
			if i%5 == 0 {
				td.Agents = nil
			} else if i%5 == 1 && i > 0 {
				td.PartOf = wireids.TodoID(fmt.Sprintf("todo_live_%03d", i-1))
			}
			todos = append(todos, td)
		} else {
			doneAt := now.Add(-time.Duration(10+(i-openCount)*15) * time.Minute)
			todos = append(todos, assistantwire.TrayTodo{
				ID:        id,
				Title:     fmt.Sprintf("Recent finished %d", i),
				Origin:    conv,
				CreatedAt: doneAt.Add(-time.Hour),
				UpdatedAt: doneAt,
				DoneAt:    doneAt,
			})
		}
	}
	for i := range 10 {
		sess := sessions[i*5+2]
		interactions = append(interactions, proto.Interaction{
			ID:        fmt.Sprintf("ix-%02d", i),
			MachineID: sess.MachineID,
			SessionID: sess.SessionID,
			Kind:      "question",
			CreatedAt: now.Add(-time.Duration(10-i) * time.Second),
		})
	}
	return todos, sessions, interactions, conversations
}

func BenchmarkSortWithAnalysis5244(b *testing.B) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	todos, sessions, interactions, conversations := buildSortBenchData(now)
	analysis := Analyze(todos, now)
	in := assistantwire.TrayInput{
		Main:         "main-chat",
		SideFold:     true,
		Now:          now,
		Todos:        todos,
		Interactions: interactions,
	}
	b.Run("per_conversation_sort", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			for _, c := range conversations {
				in.Conversation = c
				_ = SortWithAnalysis(in, sessions, time.UTC, analysis)
			}
		}
	})
	b.Run("shared_round_book", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			round := NewRound(sessions, interactions, now, true, analysis)
			for _, c := range conversations {
				in.Conversation = c
				_ = round.Sort(in, time.UTC)
			}
		}
	})
}
