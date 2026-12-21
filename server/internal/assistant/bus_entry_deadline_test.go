package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// slowBusDevices keeps a session.send in flight until release or ctx ends, signalling entered once.
type slowBusDevices struct {
	*resourceDevs
	entered, release chan struct{}
}

func (d *slowBusDevices) Request(ctx context.Context, method string, _ json.RawMessage) (any, bool, error) {
	if method != devicewire.MethodCall {
		return nil, false, nil
	}
	select {
	case d.entered <- struct{}{}:
	default:
	}
	select {
	case <-d.release:
		return json.RawMessage(`{}`), true, nil
	case <-ctx.Done():
		return nil, true, ctx.Err()
	}
}

// entryDeadlineHub is a migrated one-connection database behind a bus whose node is slowBusDevices.
func entryDeadlineHub(t *testing.T) (*Service, *BusHub, *slowBusDevices, *db.DB) {
	t.Helper()
	database, err := db.Open(context.Background(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet, db.WithPoolRole(db.PoolForeground), db.WithMaxConns(1), db.WithRolePool(db.PoolBackground, 2), db.WithRolePool(db.PoolControl, 1), db.WithLogf(t.Logf))
	mustDo(t, err)
	t.Cleanup(database.Close)
	s, _, d := admissionHubOn(t, database)
	devices := &slowBusDevices{resourceDevs: d, entered: make(chan struct{}, 1), release: make(chan struct{})}
	b := NewBusHub(BusOptions{Devices: devices})
	b.svc = s
	close(b.helloed)
	return s, b, devices, database
}
func sendCall(t *testing.T, timeoutMS int64) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(devicewire.NodeCall{MachineID: "busy", Method: "session.send", Params: json.RawMessage(`{"session_id":"work-0000-0001","text":"hi"}`), TimeoutMS: timeoutMS})
	mustDo(t, err)
	return raw
}

// #18578: timeout_ms bounds the checks before the node when the foreground pool is full.
func TestBusCallTimeoutBoundsTheChecksBeforeTheNode(t *testing.T) {
	_, b, devices, database := entryDeadlineHub(t)
	held, release := make(chan struct{}), make(chan struct{})
	holding := make(chan error, 1)
	go func() {
		holding <- database.Transaction(context.Background(), func(pgx.Tx) error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	defer func() { close(release); <-holding }()
	start := time.Now()
	_, err := b.request(context.Background(), devicewire.MethodCall, sendCall(t, 200))
	if took := time.Since(start); took > time.Second {
		t.Fatalf("call with timeout_ms=200 answered after %s (err %v)", took, err)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != devicewire.CodeDeadline {
		t.Fatalf("err = %v, want %s", err, devicewire.CodeDeadline)
	}
	select {
	case <-devices.entered:
		t.Fatal("the call reached the node after its checks ran out of time")
	default:
	}
}

// #18578: the guard read side is not held across the node call; deleting the conversation answers conversation_busy.
func TestBusCallHoldsNoWriteLockAcrossTheNodeCall(t *testing.T) {
	shorten(t, &conversationDeleteDrain, 50*time.Millisecond, 2*time.Second)
	s, b, devices, _ := entryDeadlineHub(t)
	done := make(chan error, 1)
	go func() {
		_, err := b.request(context.Background(), devicewire.MethodCall, sendCall(t, 0))
		done <- err
	}()
	select {
	case <-devices.entered:
	case err := <-done:
		t.Fatalf("the send never reached the node: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the send never reached the node")
	}
	releaseExclusive, held := s.conversationGuard.TryExclusive()
	if !held {
		close(devices.release)
		<-done
		t.Fatal("write barrier held across the node call: deletion would wait on the node")
	}
	releaseExclusive()
	err := s.deleteConversation(context.Background(), "busy", "work-0000-0001")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "conversation_busy" {
		t.Fatalf("deleting a conversation with a write out = %v, want conversation_busy", err)
	}
	close(devices.release)
	mustDo(t, <-done)
	if s.conversationGuard.busy("work-0000-0001") {
		t.Fatal("the write is still counted after it came back")
	}
}

// TestConversationGuardInflightBlocksDeletion: an entered write is busy and keeps drain waiting until leave closes the wake channel; channel-synced with a watchdog, no sleep.
func TestConversationGuardInflightBlocksDeletion(t *testing.T) {
	g := &conversationWriteGuard{}
	id := "work-0000-0001"
	leave, ok := g.enter([3]string{id, "", ""})
	if !ok || !g.busy(id) {
		t.Fatal("enter did not register a busy write")
	}
	done := make(chan struct{})
	go func() { g.drain(context.Background(), id, time.Minute); close(done) }()
	leave()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("drain did not return after leave")
	}
}
