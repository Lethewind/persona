package startreceipt

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestStartIdempotencyUnconfirmedReservationAndExpiry(t *testing.T) {
	dir := t.TempDir()
	first := &Store{}
	key := proto.NewStartIdempotencyKey(time.Now())
	if receipt, finish, err := first.begin(t.Context(), dir, key); receipt != nil || finish == nil || err != nil {
		t.Fatalf("reserve: receipt=%v finish=%v err=%v", receipt, finish != nil, err)
	}
	// The first process crashed after it could have launched and before it
	// could commit a receipt. A different process must not take its place.
	restarted := &Store{}
	for _, tc := range []struct {
		key  proto.StartIdempotencyKey
		code string
	}{
		{key, proto.CodeStartOutcomeUnknown},
		{proto.NewStartIdempotencyKey(time.Now().Add(-proto.StartIdempotencyKeep)), proto.CodeStartIdempotencyExpired},
		{"../../invalid", "invalid_params"},
	} {
		_, finish, err := restarted.begin(t.Context(), dir, tc.key)
		var coded *rpc.Error
		if finish != nil || !errors.As(err, &coded) || coded.Code != tc.code {
			t.Errorf("key %q: finish=%v err=%v, want %q", tc.key, finish != nil, err, tc.code)
		}
	}
}

// The post-dispatch agy_start_timeout refusal is a definitive after-dispatch reply: finishStartRequest records it in
// the idempotency receipt (with the replay marker) so a same-key redelivery replays it instead of opening a second tab.
func TestFinishStartRequestAgyStartTimeoutRecordsReceipt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "start-receipt-test")
	// The start-request reservation receipt exists before dispatch finishes, as in the real flow.
	if err := os.WriteFile(path, []byte(`{"idempotency_key":"test"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var postErr error = &rpc.Error{Code: proto.CodeAgyStartTimeout, Message: "registration timed out",
		Data: json.RawMessage(`{"delivered":"none","last_error":"carries no Antigravity runtime package"}`)}
	if err := finishStartRequest(path, nil, &postErr); err != nil {
		t.Fatalf("finish: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("receipt should be kept for replay: %v", err)
	}
	var receipt startRequestReceipt
	if err := json.Unmarshal(body, &receipt); err != nil {
		t.Fatalf("receipt unmarshal: %v", err)
	}
	if receipt.Error == nil || receipt.Error.Code != proto.CodeAgyStartTimeout {
		t.Fatalf("recorded receipt error = %+v", receipt.Error)
	}
	if !strings.Contains(string(receipt.Error.Data), `"idempotency_recorded":true`) {
		t.Fatalf("receipt error must carry the replay marker: %s", receipt.Error.Data)
	}
	if !strings.Contains(string(receipt.Error.Data), "carries no Antigravity runtime package") {
		t.Fatalf("bridge reason must survive in the receipt: %s", receipt.Error.Data)
	}
	if coded, ok := postErr.(*rpc.Error); !ok || coded.Code != proto.CodeAgyStartTimeout {
		t.Fatalf("startErr should be rewritten to the recorded coded error, got %v", postErr)
	}
}

// The pre-dispatch agy_companion_offline refusal (no tab opened) still removes the reservation receipt so an adjusted
// resend runs; the new post-dispatch code must not join that delete list.
func TestFinishStartRequestAgyCompanionOfflineRemovesReceipt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), DirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "start-receipt-test")
	if err := os.WriteFile(path, []byte(`{"idempotency_key":"test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var preErr error = &rpc.Error{Code: proto.CodeAgyCompanionOffline, Message: "companion not connected",
		Data: json.RawMessage(`{"delivered":"none"}`)}
	if err := finishStartRequest(path, nil, &preErr); err != nil {
		t.Fatalf("pre-dispatch finish: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("pre-dispatch receipt should be removed for an adjusted resend, stat err=%v", err)
	}
}

// A pre-dispatch stoploss_blocked refusal (e.g. active drain) must delete the reservation receipt so retrying with
// the exact same IdempotencyKey succeeds cleanly once the drain clears.
func TestFinishStartRequestStopLossBlockedRemovesReceiptAndAllowsRetry(t *testing.T) {
	dir := t.TempDir()
	key := proto.NewStartIdempotencyKey(time.Now())
	st := &Store{}

	receipt, finish, err := st.begin(t.Context(), dir, key)
	if receipt != nil || finish == nil || err != nil {
		t.Fatalf("first begin: receipt=%v finish=%v err=%v", receipt, finish != nil, err)
	}
	drainErr := error(&rpc.Error{Code: proto.CodeStopLossBlocked, Message: "stop-loss drain active"})
	if err := finish(nil, &drainErr); err != nil {
		t.Fatalf("finish under drain: %v", err)
	}

	// Same key retried after drain clears must NOT replay a stale stoploss_blocked error.
	receipt2, finish2, err := (&Store{}).begin(t.Context(), dir, key)
	if receipt2 != nil || finish2 == nil || err != nil {
		t.Fatalf("retry after drain cleared: receipt=%+v finish=%v err=%v (want fresh start)", receipt2, finish2 != nil, err)
	}
	var okErr error
	if err := finish2(map[string]any{"session": map[string]any{"session_id": "sess-ok"}}, &okErr); err != nil {
		t.Fatalf("finish2 success: %v", err)
	}
	// Subsequent redelivery of the now-succeeded key replays the recorded session result.
	replayed, finish3, err := (&Store{}).begin(t.Context(), dir, key)
	if err != nil || finish3 != nil || replayed == nil || replayed.Error != nil || !strings.Contains(string(replayed.Result), "sess-ok") {
		t.Fatalf("post-success replay mismatch: receipt=%+v finish=%v err=%v", replayed, finish3 != nil, err)
	}
}

// Only a refusal that ran nothing and invites a retry is dropped; every other recorded refusal is replayed as before.
// The receipts are read by a Store other than the one that wrote them, as by a node process after an update, which
// also covers the receipts nodes kept before #33341: their format is the same.
func TestStartIdempotencyReplaysOnlyRefusalsThatMayHaveRun(t *testing.T) {
	busy := json.RawMessage(`{"delivered":"none","retryable":true}`)
	for _, tc := range []struct {
		name   string
		err    *rpc.Error
		replay bool
	}{
		{"pool full", &rpc.Error{Code: proto.CodeAgyPoolFull, Message: "full (8/8 busy)", Data: busy}, false},
		{"upgrading", &rpc.Error{Code: proto.CodeAgyUpgrading, Message: "upgrading", Data: busy}, false},
		{"cold start timeout", &rpc.Error{Code: proto.CodeAgyColdStartTimeout, Message: "settling", Data: busy}, false},
		{"pool full without data", &rpc.Error{Code: proto.CodeAgyPoolFull, Message: "full"}, false},
		{"pool full but delivered", &rpc.Error{Code: proto.CodeAgyPoolFull, Message: "full",
			Data: json.RawMessage(`{"delivered":"sent","retryable":true}`)}, true},
		{"pool full but not retryable", &rpc.Error{Code: proto.CodeAgyPoolFull, Message: "full",
			Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}, true},
		{"start timeout after dispatch", &rpc.Error{Code: proto.CodeAgyStartTimeout, Message: "timed out"}, true},
		{"uncoded failure", &rpc.Error{Message: "engine failed"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			key := proto.NewStartIdempotencyKey(time.Now())
			_, finish, err := (&Store{}).begin(t.Context(), dir, key)
			if err != nil || finish == nil {
				t.Fatalf("reserve: finish=%v err=%v", finish != nil, err)
			}
			startErr := error(tc.err)
			if err := finish(nil, &startErr); err != nil {
				t.Fatalf("record: %v", err)
			}
			receipt, again, err := (&Store{}).begin(t.Context(), dir, key)
			switch {
			case err != nil:
				t.Fatalf("same key: %v", err)
			case tc.replay && (receipt == nil || receipt.Error == nil || receipt.Error.Code != tc.err.Code || again != nil):
				t.Fatalf("same key: receipt=%+v start=%v, want the recorded %q refusal replayed", receipt, again != nil, tc.err.Code)
			case !tc.replay && (receipt != nil || again == nil):
				t.Fatalf("same key: receipt=%+v start=%v, want a new start", receipt, again != nil)
			}
		})
	}
}
