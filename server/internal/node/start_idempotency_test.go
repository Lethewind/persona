package node

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordtest"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartIdempotencyDeduplicatesLiveAndRestartedRPCs(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = t.TempDir()
	assistantHub(hub)
	rt := dialRuntime(t, n, dshHello())
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		if method != "session.start" {
			return map[string]any{"ok": true}, nil
		}
		call := calls.Add(1)
		if call == 1 {
			close(entered)
			<-release
		}
		return map[string]any{"session": proto.Session{SessionID: fmt.Sprintf("runtime-%d", call),
			Cwd: n.home, Launcher: "dsh", Status: proto.StatusIdle}}, nil
	}
	start := func(n *Node, key proto.StartIdempotencyKey) (string, error) {
		out, err := nodeCall(t, n, "session.start", map[string]any{
			"idempotency_key": key, "cwd": n.home, "launcher": "dsh", "prompt": "hello",
		})
		if err != nil {
			return "", err
		}
		var res struct{ Session proto.Session }
		err = json.Unmarshal(out, &res)
		return res.Session.SessionID, err
	}
	type reply struct {
		sid string
		err error
	}
	key := proto.NewStartIdempotencyKey(time.Now())
	replies := make(chan reply, 2)
	call := func() {
		sid, err := start(n, key)
		replies <- reply{sid, err}
	}
	go call()
	select {
	case <-entered:
	case got := <-replies:
		t.Fatalf("first start did not reach the runtime: session=%q err=%v", got.sid, got.err)
	case <-time.After(5 * time.Second):
		t.Fatal("runtime did not receive start")
	}
	go call()
	close(release)
	for range 2 {
		if r := <-replies; r.sid != "runtime-1" || r.err != nil {
			t.Fatalf("same key returned %+v", r)
		}
	}
	if got, err := start(n, proto.NewStartIdempotencyKey(time.Now())); err != nil || got != "runtime-2" {
		t.Fatalf("new key: session=%q, err=%v", got, err)
	}
	// A fresh Node does not need visibility of the original runtime or the
	// session state to return the committed receipt.
	restarted := &Node{dir: n.dir, home: n.home}
	if got, err := start(restarted, key); err != nil || got != "runtime-1" {
		t.Fatalf("key after restart: session=%q, err=%v", got, err)
	}
	status, err := nodeCall(t, restarted, proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(key)})
	var result proto.StartStatus
	if err != nil || json.Unmarshal(status, &result) != nil || result.State != proto.StartStatusStarted || result.SessionID != "runtime-1" {
		t.Fatalf("legacy status after restart: %s, %v", status, err)
	}
	legacy, err := nodeCall(t, restarted, "session.start", map[string]any{"op_id": key, "cwd": n.home, "launcher": "dsh"})
	if err != nil || !json.Valid(legacy) {
		t.Fatalf("legacy replay after restart: %s, %v", legacy, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("runtime starts = %d, want two distinct keys", calls.Load())
	}
	// A replacement connection shares the resident waiter table: a live key stays pending there.
	next := &Node{dir: n.dir}
	next.carriedBooks = n.books()
	live := proto.NewStartIdempotencyKey(time.Now())
	if _, finish, err := n.books().Starts().Begin(t.Context(), n.dir, live); err != nil || finish == nil {
		t.Fatalf("live key: begin replayed or failed: %v", err)
	}
	if st, err := next.startRequestStatus(t.Context(), live); err != nil || st.State != proto.StartStatusPending {
		t.Fatalf("the next connection did not share the live waiter: %+v err=%v", st, err)
	}
}

func TestStartIdempotencyPruningPreservesUncertaintyAndSessionIdentity(t *testing.T) {
	n := &Node{dir: t.TempDir(), state: newRecords()}
	now := time.Now()
	old := proto.NewStartIdempotencyKey(now.Add(-proto.StartIdempotencyKeep - 2*time.Hour))
	unseen := proto.NewStartIdempotencyKey(now.Add(-proto.StartIdempotencyKeep - time.Hour))
	oldPath := filepath.Join(n.dir, startreceipt.DirName, string(old))
	writeFile(t, oldPath, "")
	if _, _, err := n.books().Starts().Begin(t.Context(), n.dir, proto.NewStartIdempotencyKey(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired reservation still exists: %v", err)
	}
	restarted := &Node{dir: n.dir, state: newRecords()}
	_, err := nodeCall(t, restarted, proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: old})
	var coded *rpc.Error
	if !errors.As(err, &coded) || coded.Code != proto.CodeStartOutcomeUnknown {
		t.Fatalf("pruned reservation no longer proves absence: %v", err)
	}
	raw, err := nodeCall(t, restarted, proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: unseen})
	var status proto.StartStatus
	if err != nil || json.Unmarshal(raw, &status) != nil || status.State != proto.StartStatusUnknown || !status.RetrySafe {
		t.Fatalf("unseen key should still be distinguishable from the pruned key: %s, %v", raw, err)
	}
	fresh := proto.NewStartIdempotencyKey(now)
	raw, err = nodeCall(t, restarted, proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: fresh})
	status = proto.StartStatus{}
	if err != nil || json.Unmarshal(raw, &status) != nil || status.State != proto.StartStatusUnknown || status.RetrySafe {
		t.Fatalf("a fresh key can still dispatch: %s, %v", raw, err)
	}
	recordtest.Put(restarted.state, "original-session", recordtest.Row{StartOpID: string(old)})
	raw, err = nodeCall(t, restarted, proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: old})
	if err != nil || json.Unmarshal(raw, &status) != nil || status.State != proto.StartStatusStarted || status.SessionID != "original-session" {
		t.Fatalf("persisted session no longer identifies the pruned operation: %s, %v", raw, err)
	}
}

// A runtime that refuses a start for want of room ran nothing, and the hub starts the task again with the same key
// until there is room (#33341). The node keeps the refusal on record, so its reply still says idempotency_recorded,
// but a later start with that key reaches the runtime instead of getting the old refusal back.
func TestStartIdempotencyRetriesARuntimeBusyRefusal(t *testing.T) {
	n, hub := runtimeNode(t)
	n.dir = t.TempDir()
	assistantHub(hub)
	rt := dialRuntime(t, n, dshHello())
	var calls atomic.Int32
	rt.answer = func(method string, _ json.RawMessage) (any, error) {
		if method != "session.start" {
			return map[string]any{"ok": true}, nil
		}
		if calls.Add(1) == 1 {
			return nil, &rpc.Error{Code: proto.CodeAgyPoolFull, Message: "Antigravity shared worker pool is full (8/8 busy)",
				Data: json.RawMessage(`{"delivered":"none","retryable":true}`)}
		}
		return map[string]any{"session": proto.Session{SessionID: "runtime-2", Cwd: n.home, Launcher: "dsh",
			Status: proto.StatusIdle}}, nil
	}
	key := proto.NewStartIdempotencyKey(time.Now())
	params := map[string]any{"idempotency_key": key, "cwd": n.home, "launcher": "dsh", "prompt": "hello"}
	_, err := nodeCall(t, n, "session.start", params)
	var coded *rpc.Error
	var data struct {
		Recorded bool `json:"idempotency_recorded"`
	}
	if !errors.As(err, &coded) || coded.Code != proto.CodeAgyPoolFull || json.Unmarshal(coded.Data, &data) != nil || !data.Recorded {
		t.Fatalf("first start: %v, want the runtime's recorded %s refusal", err, proto.CodeAgyPoolFull)
	}
	out, err := nodeCall(t, n, "session.start", params)
	var res struct{ Session proto.Session }
	if err != nil || json.Unmarshal(out, &res) != nil || res.Session.SessionID != "runtime-2" {
		t.Fatalf("same key after a busy refusal: %s, %v; want the runtime's new session", out, err)
	}
	if calls.Load() != 2 {
		t.Fatalf("runtime starts = %d, want the retry to reach the runtime", calls.Load())
	}
	// The started session is now the key's receipt.
	if out, err := nodeCall(t, n, "session.start", params); err != nil || json.Unmarshal(out, &res) != nil || res.Session.SessionID != "runtime-2" || calls.Load() != 2 {
		t.Fatalf("same key after the start: %s, %v, runtime starts = %d", out, err, calls.Load())
	}
}
