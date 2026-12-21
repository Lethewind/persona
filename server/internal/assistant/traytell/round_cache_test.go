package traytell

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/tray"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestRoundStampCacheHitAndImmediateInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	todos, sessions, interactions := buildBenchFixture(t, now)
	rows := trayRowsJSON(t, todos)

	var tl Teller
	in := assistantwire.TrayInput{
		Main:                 "main-chat",
		BackgroundSupervisor: "bg-sup",
		Interactions:         interactions,
		Now:                  now,
	}

	assertMatchesFresh := func(cur assistantwire.TrayInput, curTodos []assistantwire.TrayTodo, curSessions []*proto.Session, loc *time.Location) {
		t.Helper()
		freshAnalysis := tray.Analyze(curTodos, cur.Now)
		for _, c := range tl.conversations(cur.Main, cur.Now) {
			freshIn := cur
			freshIn.SideFold = true
			freshIn.Conversation = c
			freshIn.Todos = curTodos
			want := entriesJSON(t, tray.SortWithAnalysis(freshIn, curSessions, loc, freshAnalysis))
			got, ok := tl.Of(c)
			if !ok {
				t.Fatalf("Of(%s) not known", c)
			}
			if entriesJSON(t, got.Entries) != want {
				t.Fatalf("conversation %s: cached teller entries differ from fresh sort", c)
			}
		}
	}

	// 1. Cold round emits initial trays and populates stamp.
	firstEvents := tl.Round(1, rows, nil, in, sessions, time.UTC)
	if len(firstEvents) == 0 {
		t.Fatal("first round emitted no events")
	}
	if tl.stamp == nil {
		t.Fatal("first round did not record a RoundStamp")
	}
	firstStamp := tl.stamp
	assertMatchesFresh(in, todos, sessions, time.UTC)

	// 2. Unchanged round 100ms later hits the stamp and emits nothing.
	in.Now = now.Add(100 * time.Millisecond)
	if evs := tl.Round(1, rows, nil, in, sessions, time.UTC); len(evs) != 0 {
		t.Fatalf("unchanged round emitted %d events", len(evs))
	}
	if tl.stamp != firstStamp {
		t.Fatal("unchanged round rebuilt stamp instead of reusing cache")
	}

	// 3. Irrelevant session churn (including UpdatedAt on an active working session) still hits cache.
	sessions[0].Rev++
	sessions[0].LastText = "new streaming chunk"
	sessions[0].ContextTokens = 99999
	sessions[0].Activity = "running tests"
	sessions[0].UpdatedAt = in.Now
	in.Now = now.Add(200 * time.Millisecond)
	if evs := tl.Round(1, rows, nil, in, sessions, time.UTC); len(evs) != 0 {
		t.Fatalf("irrelevant churn emitted %d events", len(evs))
	}
	if tl.stamp != firstStamp {
		t.Fatal("irrelevant churn on working session should hit cached stamp")
	}
	assertMatchesFresh(in, todos, sessions, time.UTC)

	// 4. Session state change is immediately visible.
	sessions[0].State, sessions[0].Status = "idle", "idle"
	in.Now = now.Add(300 * time.Millisecond)
	stateEvents := tl.Round(1, rows, nil, in, sessions, time.UTC)
	if len(stateEvents) == 0 {
		t.Fatal("session state change emitted no tray events")
	}
	if tl.stamp == firstStamp {
		t.Fatal("session state change reused stale stamp")
	}
	afterStateStamp := tl.stamp
	assertMatchesFresh(in, todos, sessions, time.UTC)

	// 5. Interaction change is immediately visible.
	newIx := proto.Interaction{
		ID:        "ix-new-urgent",
		MachineID: sessions[5].MachineID,
		SessionID: sessions[5].SessionID,
		Kind:      "question",
		CreatedAt: in.Now,
	}
	in.Interactions = append(in.Interactions, newIx)
	in.Now = now.Add(400 * time.Millisecond)
	ixEvents := tl.Round(1, rows, nil, in, sessions, time.UTC)
	if len(ixEvents) == 0 {
		t.Fatal("new interaction emitted no tray events")
	}
	if tl.stamp == afterStateStamp {
		t.Fatal("new interaction reused stale stamp")
	}
	assertMatchesFresh(in, todos, sessions, time.UTC)

	// 6. Todo generation bump is immediately visible.
	newTodo := assistantwire.TrayTodo{
		ID:        "todo_brand_new",
		Title:     "Brand new task",
		Origin:    "conv-fresh",
		CreatedAt: in.Now,
		UpdatedAt: in.Now,
		Agents: []assistantwire.TrayAgent{{
			MachineID: wireids.MachineID(sessions[10].MachineID),
			SessionID: wireids.SessionID(sessions[10].SessionID),
		}},
	}
	todos = append(todos, newTodo)
	rows2 := trayRowsJSON(t, todos)
	in.Now = now.Add(500 * time.Millisecond)
	genEvents := tl.Round(2, rows2, nil, in, sessions, time.UTC)
	var sawFresh bool
	for _, ev := range genEvents {
		if ev.Conversation == "conv-fresh" {
			sawFresh = true
		}
	}
	if !sawFresh {
		t.Fatalf("new generation did not emit event for conv-fresh: %+v", genEvents)
	}
	assertMatchesFresh(in, todos, sessions, time.UTC)

	// 7. Time window expiry (24h Finished drop) fires on exact millisecond even with unchanged gen/sessions.
	// Find the earliest recent finished to-do's 24h expiry.
	var soonestDone time.Time
	for i := range todos {
		td := &todos[i]
		if !td.DoneAt.IsZero() && in.Now.Sub(td.DoneAt) < 24*time.Hour {
			if soonestDone.IsZero() || td.DoneAt.Before(soonestDone) {
				soonestDone = td.DoneAt
			}
		}
	}
	if soonestDone.IsZero() {
		t.Fatal("fixture has no recently finished to-do")
	}
	expiry := soonestDone.Add(24 * time.Hour)
	in.Now = expiry
	expEvents := tl.Round(2, rows2, nil, in, sessions, time.UTC)
	if len(expEvents) == 0 {
		t.Fatal("24h finished expiry emitted no tray update")
	}
	assertMatchesFresh(in, todos, sessions, time.UTC)
}

func TestRoundStampZoneHandling(t *testing.T) {
	now := time.Date(2026, 12, 16, 15, 59, 55, 0, time.UTC) // 23:59:55 UTC+8, 09:59:55 UTC-6
	todos := []assistantwire.TrayTodo{{
		ID:        "todo_due_tz",
		Title:     "Due today in UTC+8",
		Origin:    "main-chat",
		CreatedAt: now.Add(-72 * time.Hour),
		UpdatedAt: now.Add(-72 * time.Hour),
		DueDate:   "2026-12-16",
	}}
	rows := trayRowsJSON(t, todos)
	in := assistantwire.TrayInput{Main: "main-chat", Now: now}
	var tl Teller

	locA := time.FixedZone("LocalZone", 8*3600)
	locACopy := time.FixedZone("LocalZone", 8*3600)
	locB := time.FixedZone("LocalZone", -6*3600)

	evs := tl.Round(1, rows, nil, in, nil, locA)
	if len(evs) != 1 || evs[0].Tray.Entries.Running.N != 1 {
		t.Fatalf("initial UTC+8 round: %+v", evs)
	}
	stamp1 := tl.stamp

	// Distinct pointer with identical zone name & offsets hits cache.
	in.Now = now.Add(time.Second)
	if evs := tl.Round(1, rows, nil, in, nil, locACopy); len(evs) != 0 {
		t.Fatalf("equivalent zone emitted %+v", evs)
	}
	if tl.stamp != stamp1 {
		t.Fatal("equivalent zone pointer rebuilt stamp")
	}

	// Past 23:59:59 UTC+8 (15:59:59 UTC): task becomes shelvable and moves to Shelved immediately.
	in.Now = time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	shelveEvs := tl.Round(1, rows, nil, in, nil, locA)
	if len(shelveEvs) != 1 || shelveEvs[0].Tray.Entries.Running.N != 0 || len(shelveEvs[0].Tray.Entries.Running.Shelved) != 1 {
		t.Fatalf("expected task to shelve at UTC+8 midnight: %+v", shelveEvs)
	}

	// Switching to UTC-6 (10:00:00 local, still before end of 2026-12-16) unshelves it immediately.
	unshelveEvs := tl.Round(1, rows, nil, in, nil, locB)
	if len(unshelveEvs) != 1 || unshelveEvs[0].Tray.Entries.Running.N != 1 || len(unshelveEvs[0].Tray.Entries.Running.Shelved) != 0 {
		t.Fatalf("expected task to unshelve in UTC-6: %+v", unshelveEvs)
	}
}

func TestTellerLiveConversationCacheUsesWallClock(t *testing.T) {
	now := time.Now()
	doneAt := time.UnixMilli(now.Add(-26 * time.Hour).UnixMilli())
	todos := []assistantwire.TrayTodo{{
		ID:        "recent-after-rollback",
		Title:     "Closed task",
		Origin:    "rollback-conv",
		CreatedAt: doneAt.Add(-time.Hour),
		UpdatedAt: doneAt,
		DoneAt:    doneAt,
	}}
	rows := trayRowsJSON(t, todos)
	var tl Teller
	tl.Round(1, rows, nil, assistantwire.TrayInput{Main: "main-chat", Now: now}, nil, time.UTC)
	if tl.liveConvAt != tl.liveConvAt.Round(0) {
		t.Fatal("live conversation cache must not retain a monotonic clock reading")
	}

	rollback := time.UnixMilli(now.Add(-3 * time.Hour).UnixMilli())
	events := tl.Round(1, rows, nil, assistantwire.TrayInput{Main: "main-chat", Now: rollback}, nil, time.UTC)
	found := false
	for _, ev := range events {
		if ev.Conversation == "rollback-conv" {
			found = true
		}
	}
	if !found {
		t.Fatal("wall-clock rollback dropped a conversation whose task is live again")
	}
}

func TestTellerConcurrentRoundOfAndRunningOf(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	baseTodos := make([]assistantwire.TrayTodo, 0, 260)
	for i := range 220 {
		doneAt := now.Add(-time.Duration(30+i) * time.Hour)
		baseTodos = append(baseTodos, assistantwire.TrayTodo{
			ID:        wireids.TodoID(fmt.Sprintf("hist_%03d", i)),
			Title:     fmt.Sprintf("Old task %d", i),
			Origin:    fmt.Sprintf("conv-%02d", (i%6)+1),
			CreatedAt: doneAt.Add(-time.Hour),
			UpdatedAt: doneAt,
			DoneAt:    doneAt,
		})
	}
	sessions := make([]*proto.Session, 12)
	for i := range sessions {
		sessions[i] = &proto.Session{
			MachineID:  fmt.Sprintf("host-%02d", i%3),
			SessionID:  fmt.Sprintf("sess-%02d", i),
			State:      "working",
			Status:     "working",
			UpdatedAt:  now,
			StateSince: now.Add(-time.Minute),
		}
	}
	for i := range 40 {
		sess := sessions[i%len(sessions)]
		baseTodos = append(baseTodos, assistantwire.TrayTodo{
			ID:        wireids.TodoID(fmt.Sprintf("live_%03d", i)),
			Title:     fmt.Sprintf("Live task %d", i),
			Origin:    fmt.Sprintf("conv-%02d", (i%6)+1),
			CreatedAt: now.Add(-time.Duration(i+1) * time.Minute),
			UpdatedAt: now,
			Agents:    []assistantwire.TrayAgent{{MachineID: wireids.MachineID(sess.MachineID), SessionID: wireids.SessionID(sess.SessionID)}},
		})
	}
	rows1 := trayRowsJSON(t, baseTodos)
	todos2 := append(append([]assistantwire.TrayTodo(nil), baseTodos...), assistantwire.TrayTodo{
		ID:        "live_extra",
		Title:     "Extra live task",
		Origin:    "conv-01",
		CreatedAt: now,
		UpdatedAt: now,
		Agents:    []assistantwire.TrayAgent{{MachineID: "host-00", SessionID: "sess-00"}},
	})
	rows2 := trayRowsJSON(t, todos2)

	var tl Teller
	in := assistantwire.TrayInput{Main: "main-chat", Now: now}
	if evs := tl.Round(1, rows1, nil, in, sessions, time.UTC); len(evs) == 0 {
		t.Fatal("initial round emitted no events")
	}
	initTray, ok := tl.Of("main-chat")
	if !ok || initTray.Epoch == "" {
		t.Fatalf("initial Of(main-chat) = %+v, %v", initTray, ok)
	}

	var wg sync.WaitGroup
	// Concurrent readers calling Of and RunningOf while Round runs concurrently.
	for r := range 6 {
		conv := wireids.ConversationID(fmt.Sprintf("conv-%02d", (r%6)+1))
		wg.Go(func() {
			lastRev := 0
			for range 80 {
				tr, ok := tl.Of("main-chat")
				if !ok || tr.Epoch != initTray.Epoch || tr.Entries.Running == nil {
					t.Errorf("invalid main-chat tray: %+v, ok=%v", tr, ok)
					return
				}
				if tr.Rev < lastRev {
					t.Errorf("main-chat rev regressed: %d < %d", tr.Rev, lastRev)
					return
				}
				lastRev = tr.Rev
				if running := tl.RunningOf("main-chat"); running == nil {
					t.Errorf("RunningOf(main-chat) returned nil")
					return
				}
				if ctr, ok := tl.Of(conv); !ok || ctr.Epoch != initTray.Epoch {
					t.Errorf("invalid %s tray: %+v, ok=%v", conv, ctr, ok)
					return
				}
			}
		})
	}

	// Two concurrent Round callers using independent session copies (matching live loop's snapshot isolation).
	for w := range 2 {
		wg.Go(func() {
			localSessions := make([]*proto.Session, len(sessions))
			for i, s := range sessions {
				cp := *s
				localSessions[i] = &cp
			}
			for step := range 40 {
				cur := in
				cur.Now = now.Add(time.Duration(step*100+w*50) * time.Millisecond)
				if step%5 == 0 {
					if step%10 == 0 {
						localSessions[0].State, localSessions[0].Status = "idle", "idle"
					} else {
						localSessions[0].State, localSessions[0].Status = "working", "working"
					}
				}
				if step%7 == 0 {
					tl.Round(2, rows2, nil, cur, localSessions, time.UTC)
				} else {
					tl.Round(1, rows1, nil, cur, localSessions, time.UTC)
				}
			}
		})
	}
	wg.Wait()
}
