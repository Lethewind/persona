package mcpdedup

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestSecretStoreCallerAttestationIsScopedToSessionAndRole(t *testing.T) {
	raw := json.RawMessage(`{"name":"secret_store","session_id":"agent-1","assistant":false,` +
		`"verified_secret_store_caller":true}`)
	req, err := DecodeRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !req.VerifiedSecretStoreCaller() {
		t.Fatal("valid node attestation was not accepted")
	}
	ctx := req.WithSchema(context.Background(), "mac", toolfold.Scene{}, nil, nil, nil)
	if !assistantwire.VerifiedSecretStoreCaller(ctx, "agent-1") {
		t.Fatal("WithSchema did not install the attestation for the verified session")
	}
	if assistantwire.VerifiedSecretStoreCaller(ctx, "agent-2") {
		t.Fatal("attestation authorized another session id")
	}

	for name, body := range map[string]string{
		"other tool":    `{"name":"task_plan","session_id":"agent-1","verified_secret_store_caller":true}`,
		"assistant":     `{"name":"secret_store","session_id":"agent-1","assistant":true,"verified_secret_store_caller":true}`,
		"guest":         `{"name":"secret_store","session_id":"agent-1","guest":true,"verified_secret_store_caller":true}`,
		"unattributed":  `{"name":"secret_store","session_id":"agent-1","visibility_unattributed":true,"verified_secret_store_caller":true}`,
		"missing proof": `{"name":"secret_store","session_id":"agent-1"}`,
	} {
		t.Run(name, func(t *testing.T) {
			r, err := DecodeRequest(json.RawMessage(body))
			if err != nil {
				t.Fatal(err)
			}
			if r.VerifiedSecretStoreCaller() {
				t.Fatal("out-of-scope attestation accepted")
			}
		})
	}
}
