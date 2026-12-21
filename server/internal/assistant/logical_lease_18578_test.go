//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func countLiveExecutionLeases(t *testing.T, ctx context.Context, obs *pgx.Conn, machine, session string) int {
	t.Helper()
	var n int
	err := obs.QueryRow(ctx, `SELECT count(*) FROM conversation_execution_leases
		WHERE ($1 = '' OR logical_machine = $1)
		  AND ($2 = '' OR logical_session = $2)
		  AND expires_at > clock_timestamp()`, machine, session).Scan(&n)
	if err != nil {
		t.Fatalf("observer conversation_execution_leases: %v", err)
	}
	return n
}

func setupLeaseService(t *testing.T, database *db.DB, epoch string, onCall func(context.Context, DeviceCall) (json.RawMessage, bool, error), sessions ...string) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	var hub Hub = f
	if onCall != nil {
		// onCall answers the calls it handles outside fakeHub.mu, so concurrent ones do not serialize on it.
		hub = &hubOver{Hub: f, deviceCall: func(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
			if out, handled, err := onCall(ctx, p); handled {
				return out, err
			}
			return f.DeviceCall(ctx, p)
		}}
	}
	s := withSettings(t, f, New(Options{Hub: hub, Store: func() Store { return database }, Logf: func(string, ...any) {}}))
	s.epoch = epoch
	for _, method := range []string{"assistant.segment.restore", "assistant.segment.retire"} {
		f.answerNode(method, func(string, json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil })
	}
	var listed []proto.Session
	f.mu.Lock()
	for _, id := range sessions {
		f.known[id] = true
		listed = append(listed, proto.Session{SessionID: id, MachineID: "server", Assistant: true, Agent: "claude", Status: proto.StatusIdle, Rev: 100})
	}
	f.mu.Unlock()
	f.setSessions("server", listed...)
	return s, f
}

// #18578 case 1: with MaxConns=1 and an independent observer connection, logical send, tool, and interaction
// paths keep idle in transaction == 0 while blocked in node RPCs or human approval, never deadlock the single
// connection pool, and still fence concurrent switches via durable leases or pending interactions.
func TestLogicalLeaseMaxConns1ZeroIdleInTransaction(t *testing.T) {
	d, obs, _ := openObservedTestDB(t)
	ctx := t.Context()
	if err := d.LimitPoolForTest(ctx, 1); err != nil {
		t.Fatalf("LimitPoolForTest(1): %v", err)
	}
	s, f := setupLeaseService(t, d, "mgr-max1", nil, "side-chat")
	if err := d.AdoptConversation(ctx, "server", "side-chat", "seg-1", "claude", "h1"); err != nil {
		t.Fatal(err)
	}

	t.Run("send_blocks_at_node_rpc", func(t *testing.T) {
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		f.answerNode(DeviceAssistantSend, func(_ string, raw json.RawMessage) (any, error) {
			var p map[string]any
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if got, _ := p["segment_epoch"].(float64); got != 1 {
				return nil, fmt.Errorf("segment_epoch = %v, want 1", p["segment_epoch"])
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			return map[string]bool{"ok": true}, nil
		})

		done := make(chan error, 1)
		go func() {
			_, handled, err := s.logicalCall(ctx, "server", DeviceAssistantSend, json.RawMessage(`{"session_id":"side-chat","text":"hello"}`))
			if !handled && err == nil {
				err = errors.New("logicalCall did not handle send")
			}
			done <- err
		}()

		select {
		case <-entered:
		case err := <-done:
			t.Fatalf("send exited before reaching node: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for send to reach node")
		}

		if idle := countIdleInTx(t, ctx, obs, d.BackendPIDs()); idle != 0 {
			close(release)
			<-done
			t.Fatalf("idle in transaction during blocked send RPC = %d, want 0", idle)
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", "side-chat"); live != 1 {
			close(release)
			<-done
			t.Fatalf("live leases during blocked send RPC = %d, want 1", live)
		}

		// With MaxConns=1, a concurrent DB read on the same pool must succeed immediately without deadlocking.
		if c, err := d.LogicalConversation(ctx, "server", "side-chat"); err != nil || c == nil {
			close(release)
			<-done
			t.Fatalf("same-pool read during blocked send failed: c=%v err=%v", c, err)
		}

		// The live durable execution lease must still fence a concurrent switch.
		swErr := d.BeginConversationSwitch(ctx, "server", "side-chat", db.ConversationSwitch{
			OperationID: "fenced-switch", ExpectedEpoch: 1, SourceSegment: "seg-1", Request: json.RawMessage(`{}`),
		})
		if !errors.Is(swErr, db.ErrConversationSwitchBusy) {
			close(release)
			<-done
			t.Fatalf("BeginConversationSwitch under live lease = %v, want ErrConversationSwitchBusy", swErr)
		}

		close(release)
		if err := <-done; err != nil {
			t.Fatalf("blocked send failed: %v", err)
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", "side-chat"); live != 0 {
			t.Fatalf("live leases after send finished = %d, want 0", live)
		}
	})

	t.Run("tool_call_and_mcp_node_request", func(t *testing.T) {
		res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "side-chat", Name: "todo_list", Arguments: json.RawMessage(`{}`)})
		if res.IsError {
			t.Fatalf("Service.Tool(todo_list) under MaxConns=1 failed: %+v", res)
		}

		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		done := make(chan error, 1)
		raw := json.RawMessage(`{"session_id":"side-chat","name":"todo_list","args":{}}`)
		go func() {
			_, handled, err := s.logicalHistory().LogicalNodeRequest(ctx, "server", "mcp.call", raw, func(nctx context.Context, machine, _ string, _ json.RawMessage) (any, bool, error) {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				// Re-enter the single-connection store and Service.Tool from inside the blocked handler.
				if c, err := d.LogicalConversation(nctx, machine, "side-chat"); err != nil || c == nil {
					return nil, true, fmt.Errorf("re-entrant read failed: %v", err)
				}
				tr := s.Tool(nctx, ToolCall{MachineID: machine, SessionID: "side-chat", Name: "todo_list", Arguments: json.RawMessage(`{}`)})
				if tr.IsError {
					return nil, true, fmt.Errorf("nested Service.Tool failed: %v", tr)
				}
				return tr, true, nil
			})
			if !handled && err == nil {
				err = errors.New("logicalNodeRequest did not handle mcp.call")
			}
			done <- err
		}()

		select {
		case <-entered:
		case err := <-done:
			t.Fatalf("mcp.call exited before blocking: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for mcp.call")
		}
		if idle := countIdleInTx(t, ctx, obs, d.BackendPIDs()); idle != 0 {
			close(release)
			<-done
			t.Fatalf("idle in transaction during blocked mcp.call = %d, want 0", idle)
		}
		close(release)
		if err := <-done; err != nil {
			t.Fatalf("mcp.call failed: %v", err)
		}
	})

	t.Run("interaction_approval_and_answer", func(t *testing.T) {
		ix := proto.Interaction{
			ID:        "ix-max1-18578",
			MachineID: "server",
			SessionID: "side-chat",
			Kind:      proto.IxPermission,
			Summary:   "allow test command",
			CreatedAt: time.Now(),
		}
		raw, err := json.Marshal(map[string]any{"interaction": ix})
		if err != nil {
			t.Fatal(err)
		}
		approvalWaiting := make(chan struct{}, 1)
		approvalDone := make(chan struct{})
		createDone := make(chan error, 1)

		go func() {
			_, handled, err := s.logicalHistory().LogicalNodeRequest(ctx, "server", "interaction.create", raw, func(nctx context.Context, _ string, _ string, projected json.RawMessage) (any, bool, error) {
				var env struct {
					Interaction proto.Interaction `json:"interaction"`
				}
				if err := json.Unmarshal(projected, &env); err != nil {
					return nil, true, err
				}
				if _, err := s.logicalHistory().LogicalPublishInteraction(nctx, env.Interaction); err != nil {
					return nil, true, err
				}
				select {
				case approvalWaiting <- struct{}{}:
				default:
				}
				<-approvalDone
				return map[string]bool{"ok": true}, true, nil
			})
			if !handled && err == nil {
				err = errors.New("logicalNodeRequest did not handle interaction.create")
			}
			createDone <- err
		}()

		select {
		case <-approvalWaiting:
		case err := <-createDone:
			t.Fatalf("interaction.create failed before waiting for approval: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for interaction.create")
		}

		// During human approval wait: 0 idle in transaction, 0 execution leases, MaxConns=1 stays free,
		// and the pending interaction row fences switches in SQL.
		if idle := countIdleInTx(t, ctx, obs, d.BackendPIDs()); idle != 0 {
			close(approvalDone)
			<-createDone
			t.Fatalf("idle in transaction during human approval wait = %d, want 0", idle)
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", "side-chat"); live != 0 {
			close(approvalDone)
			<-createDone
			t.Fatalf("live leases during human approval wait = %d, want 0", live)
		}
		if _, err := d.LogicalConversation(ctx, "server", "side-chat"); err != nil {
			close(approvalDone)
			<-createDone
			t.Fatalf("same-pool read during approval wait failed: %v", err)
		}
		swErr := d.BeginConversationSwitch(ctx, "server", "side-chat", db.ConversationSwitch{
			OperationID: "fenced-by-pending-card", ExpectedEpoch: 1, SourceSegment: "seg-1", Request: json.RawMessage(`{}`),
		})
		if !errors.Is(swErr, db.ErrConversationSwitchBusy) {
			close(approvalDone)
			<-createDone
			t.Fatalf("BeginConversationSwitch during pending interaction = %v, want ErrConversationSwitchBusy", swErr)
		}

		// Answer delivery takes a short control lease, holds 0 open transactions while talking to the node.
		answerEntered := make(chan struct{}, 1)
		answerRelease := make(chan struct{})
		answerDone := make(chan error, 1)
		allow := true
		go func() {
			answerDone <- s.logicalHistory().LogicalInteractionAnswer(ctx, ix.ID, proto.Resolution{Allow: &allow}, func() error {
				select {
				case answerEntered <- struct{}{}:
				default:
				}
				<-answerRelease
				return nil
			})
		}()

		select {
		case <-answerEntered:
		case err := <-answerDone:
			close(approvalDone)
			<-createDone
			t.Fatalf("logicalInteractionAnswer returned early: %v", err)
		case <-time.After(10 * time.Second):
			close(approvalDone)
			<-createDone
			t.Fatal("timed out waiting for logicalInteractionAnswer")
		}
		if idle := countIdleInTx(t, ctx, obs, d.BackendPIDs()); idle != 0 {
			close(answerRelease)
			<-answerDone
			close(approvalDone)
			<-createDone
			t.Fatalf("idle in transaction during blocked interaction answer = %d, want 0", idle)
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", "side-chat"); live != 1 {
			close(answerRelease)
			<-answerDone
			close(approvalDone)
			<-createDone
			t.Fatalf("live leases during blocked interaction answer = %d, want 1", live)
		}
		if _, err := d.LogicalConversation(ctx, "server", "side-chat"); err != nil {
			close(answerRelease)
			<-answerDone
			close(approvalDone)
			<-createDone
			t.Fatalf("same-pool read during interaction answer failed: %v", err)
		}

		close(answerRelease)
		if err := <-answerDone; err != nil {
			close(approvalDone)
			<-createDone
			t.Fatalf("logicalInteractionAnswer failed: %v", err)
		}
		close(approvalDone)
		if err := <-createDone; err != nil {
			t.Fatalf("interaction.create failed: %v", err)
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", "side-chat"); live != 0 {
			t.Fatalf("live leases after interaction finished = %d, want 0", live)
		}
	})

	if st := d.PoolStats(); st.ReentrantAcquireTotal != 0 {
		t.Fatalf("ReentrantAcquireTotal = %d, want 0", st.ReentrantAcquireTotal)
	}
}

// #18578 case 2: reproduces pool saturation on a MaxConns=8 pool (1 blocked human
// approval + 7 blocked logical send RPCs). None hold transactions across I/O, so concurrent re-entrant reads and
// lightweight settings reads never deadlock and complete well under 200ms.
func TestLogicalLeaseIncident1Plus7NoDeadlockAndFastRead(t *testing.T) {
	d, obs, _ := openObservedTestDB(t, db.WithMaxConns(8))
	ctx := t.Context()
	sessions := make([]string, 8)
	for i := range sessions {
		sessions[i] = fmt.Sprintf("incident-chat-%d", i)
	}
	var blockedSends atomic.Int32
	allSendsEntered := make(chan struct{})
	releaseAll := make(chan struct{})
	s, _ := setupLeaseService(t, d, "mgr-1plus7", func(ctx context.Context, p DeviceCall) (json.RawMessage, bool, error) {
		if p.Method != DeviceAssistantSend {
			return nil, false, nil
		}
		if blockedSends.Add(1) == 7 {
			close(allSendsEntered)
		}
		select {
		case <-releaseAll:
			return json.RawMessage(`{"ok":true}`), true, nil
		case <-ctx.Done():
			return nil, true, ctx.Err()
		}
	}, sessions...)
	for i, sid := range sessions {
		if err := d.AdoptConversation(ctx, "server", sid, fmt.Sprintf("seg-%d", i), "claude", fmt.Sprintf("h-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.PutSetting(ctx, "test.fast_read", map[string]string{"status": "ok"}); err != nil {
		t.Fatal(err)
	}

	// 1 blocked human approval on incident-chat-0.
	ix := proto.Interaction{
		ID:        "ix-incident-0",
		MachineID: "server",
		SessionID: sessions[0],
		Kind:      proto.IxPermission,
		Summary:   "approval card",
		CreatedAt: time.Now(),
	}
	ixRaw, _ := json.Marshal(map[string]any{"interaction": ix})
	approvalEntered := make(chan struct{})
	errs := make(chan error, 8)

	go func() {
		_, handled, err := s.logicalHistory().LogicalNodeRequest(ctx, "server", "interaction.create", ixRaw, func(nctx context.Context, _ string, _ string, projected json.RawMessage) (any, bool, error) {
			var env struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			if err := json.Unmarshal(projected, &env); err != nil {
				return nil, true, err
			}
			if _, err := s.logicalHistory().LogicalPublishInteraction(nctx, env.Interaction); err != nil {
				return nil, true, err
			}
			close(approvalEntered)
			<-releaseAll
			return map[string]bool{"ok": true}, true, nil
		})
		if !handled && err == nil {
			err = errors.New("interaction.create not handled")
		}
		errs <- err
	}()

	// 7 blocked logical sends on incident-chat-1..7.
	for i := 1; i < 8; i++ {
		sid := sessions[i]
		go func() {
			raw, _ := json.Marshal(map[string]any{"session_id": sid, "text": "blocked turn"})
			_, handled, err := s.logicalCall(ctx, "server", DeviceAssistantSend, raw)
			if !handled && err == nil {
				err = errors.New("send not handled")
			}
			errs <- err
		}()
	}

	select {
	case <-approvalEntered:
	case <-time.After(10 * time.Second):
		close(releaseAll)
		t.Fatal("timed out waiting for approval card to block")
	}
	select {
	case <-allSendsEntered:
	case <-time.After(10 * time.Second):
		close(releaseAll)
		t.Fatalf("timed out waiting for 7 sends to block (got %d)", blockedSends.Load())
	}

	if idle := countIdleInTx(t, ctx, obs, d.BackendPIDs()); idle != 0 {
		close(releaseAll)
		t.Fatalf("idle in transaction under 1+7 blocked requests = %d, want 0", idle)
	}
	if live := countLiveExecutionLeases(t, ctx, obs, "server", ""); live != 7 {
		close(releaseAll)
		t.Fatalf("live execution leases under 1+7 = %d, want 7", live)
	}

	// Lightweight settings and logical reads must complete without deadlock and in <200ms each.
	for i := 0; i < 10; i++ {
		start := time.Now()
		var val map[string]string
		ok, err := d.Setting(ctx, "test.fast_read", &val)
		if err != nil || !ok || val["status"] != "ok" {
			close(releaseAll)
			t.Fatalf("settings read #%d failed: ok=%v val=%v err=%v", i, ok, val, err)
		}
		if c, err := d.LogicalConversation(ctx, "server", sessions[i%len(sessions)]); err != nil || c == nil {
			close(releaseAll)
			t.Fatalf("logical read #%d failed: c=%v err=%v", i, c, err)
		}
		if took := time.Since(start); took >= 200*time.Millisecond {
			close(releaseAll)
			t.Fatalf("lightweight settings+logical read #%d took %s, want <200ms", i, took)
		}
	}

	// Concurrent re-entrant Service.Tool calls while 1+7 are blocked must also succeed without deadlock.
	var toolWG sync.WaitGroup
	toolErrs := make(chan error, 4)
	for i := 1; i <= 4; i++ {
		sid := sessions[i]
		toolWG.Add(1)
		go func() {
			defer toolWG.Done()
			res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: sid, Name: "todo_list", Arguments: json.RawMessage(`{}`)})
			if res.IsError {
				toolErrs <- fmt.Errorf("tool on %s failed: %+v", sid, res)
			}
		}()
	}
	toolWG.Wait()
	close(toolErrs)
	for err := range toolErrs {
		close(releaseAll)
		t.Fatal(err)
	}

	close(releaseAll)
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("1+7 request #%d failed: %v", i, err)
		}
	}
	if live := countLiveExecutionLeases(t, ctx, obs, "server", ""); live != 0 {
		t.Fatalf("live leases after 1+7 finished = %d, want 0", live)
	}
	if st := d.PoolStats(); st.ReentrantAcquireTotal != 0 || st.SaturatedTotal != 0 {
		t.Fatalf("pool stats unexpected: reentrant=%d saturated=%d", st.ReentrantAcquireTotal, st.SaturatedTotal)
	}
}

// #18578 case 3: two independent *Service instances sharing one Postgres database concurrently run logical
// sends, segment switches, and deletions. Durable leases and DB triggers enforce mutual exclusion against switches
// without deadlocks or corruption, while deletion always wins and cascades leases away.
func TestLogicalLeaseDualServiceConcurrentStress(t *testing.T) {
	d1, obs, url := openObservedTestDB(t, db.WithMaxConns(4))
	ctx := t.Context()
	d2, err := db.Open(ctx, url, db.ManagerSet, db.WithMaxConns(4), db.WithStrictReentrant(), db.WithLogf(t.Logf))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d2.Close)

	t.Run("concurrent_send_and_switch_with_trigger_fence", func(t *testing.T) {
		const sid = "dual-switch-chat"
		if err := d1.AdoptConversation(ctx, "server", sid, "seg-1", "claude", "h1"); err != nil {
			t.Fatal(err)
		}
		nodeCall := func(_ context.Context, p DeviceCall) (json.RawMessage, bool, error) {
			if p.Method == DeviceAssistantSend || p.Method == "session.modes" {
				time.Sleep(2 * time.Millisecond) // sleep-ok: simulated 2ms node RPC latency in the dual-service stress mock to overlap concurrent lease calls
				return json.RawMessage(`{"ok":true}`), true, nil
			}
			return nil, false, nil
		}
		s1, _ := setupLeaseService(t, d1, "mgr-a", nodeCall, sid)
		s2, _ := setupLeaseService(t, d2, "mgr-b", nodeCall, sid)

		// First verify the DB-level triggers directly block raw epoch bump and switch insert under a live lease
		// with SQLSTATE 55P03 (protecting against older manager binaries during rolling upgrades).
		lease, _, err := d1.AcquireConversationLease(ctx, db.ConversationLeaseRequest{
			Machine: "server", Session: sid, Epoch: 1, Kind: db.LeaseSend, Holder: "mgr-a", Purpose: "trigger-check", TTL: time.Minute,
		})
		if err != nil {
			t.Fatalf("AcquireConversationLease: %v", err)
		}
		var pgErr *pgconn.PgError
		_, err = obs.Exec(ctx, `UPDATE logical_conversations SET epoch = epoch + 1 WHERE machine_id=$1 AND session_id=$2`, "server", sid)
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			_ = d1.ReleaseConversationLease(ctx, lease)
			t.Fatalf("raw epoch update under live lease = %v, want SQLSTATE 55P03", err)
		}
		pgErr = nil
		_, err = obs.Exec(ctx, `INSERT INTO conversation_switches(logical_machine,logical_session,operation_id,expected_epoch,source_segment,request,phase) VALUES($1,$2,'raw-op',1,'seg-1','{}','preparing')`, "server", sid)
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			_ = d1.ReleaseConversationLease(ctx, lease)
			t.Fatalf("raw switch insert under live lease = %v, want SQLSTATE 55P03", err)
		}
		if err := d1.ReleaseConversationLease(ctx, lease); err != nil {
			t.Fatalf("ReleaseConversationLease: %v", err)
		}

		// Concurrent stress: s1 and s2 send/control while s2 drives full switch lifecycles.
		var wg sync.WaitGroup
		var unexpected atomic.Value
		recordErr := func(err error) {
			if err != nil {
				unexpected.CompareAndSwap(nil, err)
			}
		}

		var sendOK, switchesCompleted atomic.Int32
		stopSenders := make(chan struct{})
		for worker := 0; worker < 4; worker++ {
			svc := s1
			if worker%2 == 1 {
				svc = s2
			}
			id := worker
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; ; i++ {
					select {
					case <-stopSenders:
						return
					default:
					}
					method := DeviceAssistantSend
					raw := json.RawMessage(fmt.Sprintf(`{"session_id":%q,"text":"msg-%d-%d","client_msg_id":"w%d-m%d"}`, sid, id, i, id, i))
					if i%3 == 2 {
						method = "session.modes"
						raw = json.RawMessage(fmt.Sprintf(`{"session_id":%q,"effort":"medium"}`, sid))
					}
					_, handled, err := svc.logicalCall(ctx, "server", method, raw)
					if !handled {
						recordErr(fmt.Errorf("worker %d call %s not handled", id, method))
						return
					}
					if err == nil {
						sendOK.Add(1)
					} else if code := codeOf(err); code != "busy" && !errors.Is(err, db.ErrConversationEpoch) && !errors.Is(err, db.ErrConversationSwitchBusy) {
						recordErr(fmt.Errorf("worker %d unexpected err on %s: %v", id, method, err))
						return
					}
					select {
					case <-stopSenders:
						return
					case <-time.After(15 * time.Millisecond):
					}
				}
			}()
		}

		// Switch driver on d2: perform 3 full segment activations while senders contend.
		for sw := 1; sw <= 3; sw++ {
			opID := fmt.Sprintf("dual-sw-%d", sw)
			targetSegID := fmt.Sprintf("seg-sw-%d", sw)
			targetSessID := fmt.Sprintf("target-sw-%d", sw)
			deadline := time.Now().Add(15 * time.Second)
			for {
				if time.Now().After(deadline) {
					close(stopSenders)
					wg.Wait()
					t.Fatalf("switch %d could not acquire clear window in 15s", sw)
				}
				c, err := d2.LogicalConversation(ctx, "server", sid)
				if err != nil || c == nil {
					close(stopSenders)
					wg.Wait()
					t.Fatalf("read logical conversation: c=%v err=%v", c, err)
				}
				active, ok := c.Active()
				if !ok {
					close(stopSenders)
					wg.Wait()
					t.Fatalf("no active segment on %+v", c)
				}
				err = d2.BeginConversationSwitch(ctx, "server", sid, db.ConversationSwitch{
					OperationID: opID, ExpectedEpoch: c.Epoch, SourceSegment: active.ID, Request: json.RawMessage(`{}`),
				})
				if errors.Is(err, db.ErrConversationSwitchBusy) || errors.Is(err, db.ErrConversationEpoch) {
					time.Sleep(2 * time.Millisecond) // sleep-ok: bounded 2ms poll backoff after a busy/epoch conflict; the switch loop enforces an explicit deadline
					continue
				}
				if err != nil {
					close(stopSenders)
					wg.Wait()
					t.Fatalf("BeginConversationSwitch(%s): %v", opID, err)
				}
				var target logwire.Segment
				target.ID = targetSegID
				target.MachineID = "server"
				target.SessionID = targetSessID
				target.Engine = "codex"
				target.SourceHistory = fmt.Sprintf("h-sw-%d", sw)
				target.Launcher = "codex"
				// Prepare, Activate, and Resolve use FOR UPDATE NOWAIT and may transiently see 55P03 while a
				// concurrent sender holds a short FOR SHARE transaction or a live execution lease.
				for {
					perr := d2.PrepareConversationSegment(ctx, "server", sid, opID, target, db.SegmentRoute{}, 1)
					if errors.Is(perr, db.ErrConversationSwitchBusy) {
						if time.Now().After(deadline) {
							close(stopSenders)
							wg.Wait()
							t.Fatalf("PrepareConversationSegment(%s) timed out waiting for lock", opID)
						}
						time.Sleep(2 * time.Millisecond) // sleep-ok: bounded 2ms poll interval while waiting for the Postgres lock/lease; each retry loop enforces its deadline
						continue
					}
					if perr != nil {
						close(stopSenders)
						wg.Wait()
						t.Fatalf("PrepareConversationSegment(%s): %v", opID, perr)
					}
					break
				}
				for {
					aerr := d2.ActivateConversationSegment(ctx, "server", sid, opID, c.Epoch)
					if errors.Is(aerr, db.ErrConversationSwitchBusy) {
						if time.Now().After(deadline) {
							close(stopSenders)
							wg.Wait()
							t.Fatalf("ActivateConversationSegment(%s) timed out waiting for lease", opID)
						}
						time.Sleep(2 * time.Millisecond) // sleep-ok: bounded 2ms poll interval while waiting for the Postgres lock/lease; each retry loop enforces its deadline
						continue
					}
					if aerr != nil {
						close(stopSenders)
						wg.Wait()
						t.Fatalf("ActivateConversationSegment(%s): %v", opID, aerr)
					}
					break
				}
				for {
					rerr := d2.ResolveConversationSwitch(ctx, "server", sid, opID, "accepted", "")
					if errors.Is(rerr, db.ErrConversationSwitchBusy) {
						if time.Now().After(deadline) {
							close(stopSenders)
							wg.Wait()
							t.Fatalf("ResolveConversationSwitch(%s) timed out waiting for lock", opID)
						}
						time.Sleep(2 * time.Millisecond) // sleep-ok: bounded 2ms poll interval while waiting for the Postgres lock/lease; each retry loop enforces its deadline
						continue
					}
					if rerr != nil {
						close(stopSenders)
						wg.Wait()
						t.Fatalf("ResolveConversationSwitch(%s): %v", opID, rerr)
					}
					break
				}
				switchesCompleted.Add(1)
				break
			}
		}

		close(stopSenders)
		wg.Wait()

		if v := unexpected.Load(); v != nil {
			t.Fatal(v.(error))
		}
		if switchesCompleted.Load() != 3 {
			t.Fatalf("switchesCompleted = %d, want 3", switchesCompleted.Load())
		}
		if sendOK.Load() == 0 {
			t.Fatal("expected at least one concurrent send/control call to succeed")
		}
		c, err := d1.LogicalConversation(ctx, "server", sid)
		if err != nil || c == nil {
			t.Fatalf("final LogicalConversation: c=%v err=%v", c, err)
		}
		if c.Epoch != 4 {
			t.Fatalf("final epoch = %d, want 4", c.Epoch)
		}
		activeCount := 0
		for _, seg := range c.Segments {
			if seg.State == "active" {
				activeCount++
			}
		}
		if activeCount != 1 {
			t.Fatalf("active segment count = %d, want 1 (%+v)", activeCount, c.Segments)
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", sid); live != 0 {
			t.Fatalf("leaked live leases after dual-service stress = %d, want 0", live)
		}
	})

	t.Run("delete_wins_under_live_lease_and_concurrent_ops", func(t *testing.T) {
		const sid = "dual-delete-chat"
		if err := d1.AdoptConversation(ctx, "server", sid, "del-seg-1", "claude", "h-del-1"); err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		s1, _ := setupLeaseService(t, d1, "mgr-a", func(ctx context.Context, p DeviceCall) (json.RawMessage, bool, error) {
			if p.Method != DeviceAssistantSend {
				return nil, false, nil
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return json.RawMessage(`{"ok":true}`), true, nil
			case <-ctx.Done():
				return nil, true, ctx.Err()
			}
		}, sid)

		// Service 1 enters a blocked node RPC holding a durable execution lease.
		sendDone := make(chan error, 1)
		go func() {
			_, _, err := s1.logicalCall(ctx, "server", DeviceAssistantSend, json.RawMessage(fmt.Sprintf(`{"session_id":%q,"text":"before delete"}`, sid)))
			sendDone <- err
		}()
		select {
		case <-entered:
		case err := <-sendDone:
			t.Fatalf("send exited before entering node: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for s1 send")
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", sid); live != 1 {
			close(release)
			<-sendDone
			t.Fatalf("expected 1 live lease before delete, got %d", live)
		}

		// Service 2 deletes the conversation while Service 1's lease is live: delete must win immediately
		// without waiting on Service 1's RPC, and cascade the lease away.
		delStart := time.Now()
		if err := d2.PutConversationDeletion(ctx, "server", sid, json.RawMessage(fmt.Sprintf(`{"machine_id":"server","session_id":%q}`, sid))); err != nil {
			close(release)
			<-sendDone
			t.Fatalf("PutConversationDeletion under live lease failed: %v", err)
		}
		if took := time.Since(delStart); took > 2*time.Second {
			close(release)
			<-sendDone
			t.Fatalf("delete waited %s under live lease, should win immediately", took)
		}
		if live := countLiveExecutionLeases(t, ctx, obs, "server", sid); live != 0 {
			close(release)
			<-sendDone
			t.Fatalf("live leases after delete cascade = %d, want 0", live)
		}
		if c, err := d1.LogicalConversation(ctx, "server", sid); err != nil || c != nil {
			close(release)
			<-sendDone
			t.Fatalf("LogicalConversation after delete = (%+v, %v), want (nil, nil)", c, err)
		}
		if _, _, err := d1.AcquireConversationLease(ctx, db.ConversationLeaseRequest{
			Machine: "server", Session: sid, Epoch: 1, Kind: db.LeaseSend, Holder: "mgr-a", TTL: time.Minute,
		}); err == nil {
			close(release)
			<-sendDone
			t.Fatal("AcquireConversationLease succeeded on a deleted conversation")
		}

		close(release)
		<-sendDone

		// Subsequent sends across both services see deletion cleanly (no panic/corruption/re-adoption).
		if err := d1.AdoptConversation(ctx, "server", sid, "del-seg-2", "claude", "h-del-2"); !errors.Is(err, db.ErrConversationDeleted) {
			t.Fatalf("re-adopt after delete = %v, want ErrConversationDeleted", err)
		}
	})

	if st1, st2 := d1.PoolStats(), d2.PoolStats(); st1.ReentrantAcquireTotal != 0 || st2.ReentrantAcquireTotal != 0 {
		t.Fatalf("reentrant acquires: d1=%d d2=%d, want 0", st1.ReentrantAcquireTotal, st2.ReentrantAcquireTotal)
	}
}

// #18578 compile-time gate: PhysicalCtx composite literals may only live in physical_ctx.go so no caller
// can mint an unleased PhysicalCtx to bypass logicalPhysical's boundary checks.
func TestPhysicalCtxIsTheOnlyRouteToANode(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || name == "physical_ctx.go" {
			continue
		}
		src, err := os.ReadFile(name)
		if err == nil && !bytes.Contains(src, []byte("PhysicalCtx")) {
			continue // a PhysicalCtx composite literal names its type: a file without the word has none
		}
		file, err := parser.ParseFile(fset, filepath.Clean(name), src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := cl.Type.(*ast.Ident); ok && id.Name == "PhysicalCtx" {
				pos := fset.Position(cl.Pos())
				t.Errorf("%s:%d: PhysicalCtx composite literal is only allowed in physical_ctx.go", pos.Filename, pos.Line)
			}
			return true
		})
	}
}
