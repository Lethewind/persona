package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// TestManagerStopStopsTheJudgmentBeingMade: a manager stops when the context of BusHub.Run ends, and its turn
// judgments stop for good before the service's own work drains, as on Close: a judgment that outlasts the drain asks
// no model and applies nothing, and the next manager judges the turn.
func TestManagerStopStopsTheJudgmentBeingMade(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	parentID, peerID := "01a27901-mgrstop-parent", "01a27901-mgrstop-peer"
	var st *ledgerStore
	s, hub, database, todoID := ledgerTask(t, `{"verdict":"done","reason":"round 1 verified"}`,
		func(d *db.DB) assistant.Store { st = &ledgerStore{DB: d}; return st }, parentID, peerID)
	manager, stopManager := context.WithCancel(t.Context())
	defer stopManager()
	b := assistant.NewBusHub(assistant.BusOptions{Hub: helloHub(t), Token: "test-only"})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = b.Run(manager, s)
	}()
	if err := b.Wait(manager); err != nil {
		t.Fatal(err)
	}
	entered, release := st.holdRun()
	defer release()
	roundEnds(t, s, hub, todoID, parentID, peerID, "mgrstop", false)
	if !pollUntil(5*time.Second, func() bool { return isClosed(entered) }) {
		t.Fatal("no judgment began")
	}
	callsAtStop := hub.judgeCalls.Load()
	stopManager()
	<-stopped // its drain gave up on the judgment held
	release()
	pollUntil(time.Second, func() bool { return hub.judgeCalls.Load() > callsAtStop }) // one not stopped asks at once
	s.Close()                                                                          // waits for the judgment to end
	if calls := hub.judgeCalls.Load() - callsAtStop; calls != 0 {
		t.Fatalf("the stopped manager asked the model %d time(s) for a judgment it applies nothing of", calls)
	}
	s = restartOnStore(t, hub, st)
	if state := readStaleTodo(t, s, todoID).Supervision.State; state == "pending_review" {
		t.Fatalf("the stopped manager's judgment asked for its review: state=%q", state)
	}
	runSupervisionSweeps(t, s, hub.settleIntegrationHub, 4)
	ok := runLoopFor(t, s, 4*time.Second, reviewPendingAgain(s, t, todoID))
	if err := acceptTask(t, s, todoID); !ok || err != nil {
		cur := readStaleTodo(t, s, todoID)
		t.Fatalf("the turn was not judged again by the next manager: state=%q judged=%d accept=%v receipts=%+v",
			cur.Supervision.State, hub.judgeCalls.Load(), err, readTodoReceipts(t, database, todoID))
	}
}

// helloHub serves a hub that says hello to a manager and answers its other calls with ok: enough for BusHub.Run to
// connect and run the service.
func helloHub(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				var hello assistantwire.Hello
				hello.Owner, hello.Locale, hello.Assistant.MachineID = "Owner", "en", "server"
				return hello, nil
			}
			return map[string]any{"ok": true}, nil
		}
		_ = peer.Serve(r.Context(), conn)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
