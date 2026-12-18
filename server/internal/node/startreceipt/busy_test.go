package startreceipt

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/runtimebusy"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// busyRefusal mirrors the rule the hub's runtime-busy queue retries on, which the node may not import: both must say
// the same of every refusal, or a start the hub retries is replayed again (#33341).
func TestBusyRefusalAgreesWithTheRuntimeBusyQueue(t *testing.T) {
	codes := []string{proto.CodeAgyPoolFull, proto.CodeAgyUpgrading, proto.CodeAgyColdStartTimeout,
		proto.CodeAgyStartTimeout, proto.CodeAgyMCPUnavailable, proto.CodeAgyIncompatible, proto.CodeAgyCompanionOffline,
		"runtime_busy", "codex_runtime_busy", "busy_elsewhere", "cancelled", ""}
	data := []string{``, `{}`, `{"delivered":"none"}`, `{"retryable":true}`, `{"delivered":"none","retryable":true}`,
		`{"delivered":"none","retryable":false}`, `{"delivered":"sent","retryable":true}`,
		`{"delivered":"none","retryable":true,"idempotency_recorded":true}`, `not json`}
	for _, code := range codes {
		for _, d := range data {
			refusal := &rpc.Error{Code: code, Message: "refused", Data: json.RawMessage(d)}
			_, queued := runtimebusy.Refusal(refusal)
			if dropped := busyRefusal(&startRequestReceipt{Error: refusal}); dropped != queued {
				t.Errorf("code %q, data %s: the receipt is dropped = %v, the hub queues it as busy = %v", code, d, dropped, queued)
			}
		}
	}
}
