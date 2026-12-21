//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/secrets"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
	"strings"
	"sync"
	"testing"
	"time"
)

type storeFake struct {
	guestExt
	*handoffSecretsFake
	err    error
	mu     sync.Mutex
	phases []string
}

func (f *storeFake) StoreSecret(_ context.Context, _ extension.SecretProvider, in wire.SecretStoreParams, by string) (wire.SecretStoreResult, error) {
	if f.err != nil {
		return wire.SecretStoreResult{}, f.err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.phases = append(f.phases, in.Phase)
	out := wire.SecretStoreResult{Target: in.Target, VaultName: "Dev"}
	if in.Phase == "prepare" {
		out.Key = "recipient-key"
		out.KeyID = "single-use"
	}
	if in.Phase == "commit" {
		refs := map[string]string{}
		for _, field := range in.Target.Fields {
			if field.Delete {
				continue
			}
			refs[field.Name] = "op://vault/item/" + field.Name
		}
		out.References = refs
	}
	return out, nil
}
func TestSecretStorageRequiresExplicitVouchedCardAndConsumesApproval(t *testing.T) {
	for _, answer := range []string{`{"allow":false}`, `{"allow":false,"always":true}`, `{"allow":true,"always":true}`, `{"allow":true}`} {
		t.Run(answer, func(t *testing.T) {
			r := newHandoffRig(t)
			r.devs.fleetDevs.setSessions("box", []proto.Session{{MachineID: "box", SessionID: "writer", Title: "Write test"}})
			f := &storeFake{handoffSecretsFake: r.secrets}
			r.s.SetExtensions(f)
			if r.s.handoffSecrets() != f || (secretsHost{s: r.s}).Refs() != f {
				t.Fatal("hand-off and storage lost the original extension provider")
			}
			target := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Test item", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
			args, _ := json.Marshal(secrets.StoreArgs{Phase: "prepare", Target: target})
			done := make(chan proto.ToolResult, 1)
			go func() { done <- r.s.toolSecretStoreFor(context.Background(), "box", "writer", args, false) }()
			ix := r.card()
			if ix.AlwaysLabel != "" || !strings.Contains(ix.Summary, "Test item") || !strings.Contains(string(ix.ToolInput), "credential") || !strings.Contains(string(ix.ToolInput), "store_operation") {
				t.Fatalf("incomplete storage card: %+v", ix)
			}
			if w := r.post(ix.ID, `{"allow":true}`, nil); w.Code == 200 {
				t.Fatal("unvouched approval accepted")
			}
			r.post(ix.ID, answer, &assistantwire.HandoffApprover{DeviceID: "phone"})
			var got proto.ToolResult
			select {
			case got = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("card did not finish")
			}
			approved := strings.HasPrefix(answer, `{"allow":true`)
			if got.IsError == approved {
				t.Fatalf("approval outcome %+v", got)
			}
			if !approved {
				f.mu.Lock()
				defer f.mu.Unlock()
				if len(f.phases) != 1 {
					t.Fatal("provider prepared without explicit one-use approval")
				}
				return
			}
			// Another identity cannot use or invalidate this operation.
			commit, _ := json.Marshal(secrets.StoreArgs{Phase: "commit", Target: target, KeyID: "single-use", Sealed: "encrypted"})
			r.devs.fleetDevs.setSessions("box", []proto.Session{{MachineID: "box", SessionID: "writer", Title: "Write test"}, {MachineID: "box", SessionID: "other", Title: "Other"}})
			if !r.s.toolSecretStoreFor(context.Background(), "box", "other", commit, false).IsError {
				t.Fatal("foreign session committed")
			}
			if result := r.s.toolSecretStoreFor(context.Background(), "box", "writer", commit, false); result.IsError || !strings.Contains(result.Content[0].Text, "op://") {
				t.Fatalf("commit %+v", result)
			}
			if !r.s.toolSecretStoreFor(context.Background(), "box", "writer", commit, false).IsError {
				t.Fatal("replay committed")
			}
		})
	}
}
func TestSecretStorageEditOTPAndDelete(t *testing.T) {
	r := newHandoffRig(t)
	r.devs.fleetDevs.setSessions("box", []proto.Session{{MachineID: "box", SessionID: "writer", Title: "Edit test"}})
	f := &storeFake{handoffSecretsFake: r.secrets}
	r.s.refs = f
	target := wire.SecretStoreTarget{
		Operation: "edit",
		Vault:     "vaultid123",
		Item:      "itemid123",
		Fields: []wire.SecretStoreField{
			{Name: "totp_secret", Type: "OTP", KeepValue: true},
			{Name: "dup_field", Delete: true},
		},
	}
	args, _ := json.Marshal(secrets.StoreArgs{Phase: "prepare", Target: target})
	done := make(chan proto.ToolResult, 1)
	go func() { done <- r.s.toolSecretStoreFor(context.Background(), "box", "writer", args, false) }()
	ix := r.card()
	if !strings.Contains(string(ix.ToolInput), "totp_secret") || !strings.Contains(string(ix.ToolInput), "dup_field") {
		t.Fatalf("incomplete edit card: %+v", ix)
	}
	r.post(ix.ID, `{"allow":true}`, &assistantwire.HandoffApprover{DeviceID: "phone"})
	var got proto.ToolResult
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("card did not finish")
	}
	if got.IsError {
		t.Fatalf("prepare failed: %+v", got)
	}
	commit, _ := json.Marshal(secrets.StoreArgs{Phase: "commit", Target: target, KeyID: "single-use", Sealed: "encrypted"})
	res := r.s.toolSecretStoreFor(context.Background(), "box", "writer", commit, false)
	if res.IsError {
		t.Fatalf("commit failed: %+v", res)
	}
	text := res.Content[0].Text
	if !strings.Contains(text, `"totp_secret":"op://vault/item/totp_secret"`) || !strings.Contains(text, `"deleted":["dup_field"]`) {
		t.Fatalf("unexpected commit result: %s", text)
	}
}
func TestSecretStorageCardDeclineReturnsDeclinedKind(t *testing.T) {
	r := newHandoffRig(t)
	r.devs.fleetDevs.setSessions("box", []proto.Session{{MachineID: "box", SessionID: "writer", Title: "Write test"}})
	r.s.refs = &storeFake{handoffSecretsFake: r.secrets}
	target := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Declined item", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	args, _ := json.Marshal(secrets.StoreArgs{Phase: "prepare", Target: target})
	done := make(chan proto.ToolResult, 1)
	go func() { done <- r.s.toolSecretStoreFor(context.Background(), "box", "writer", args, false) }()
	ix := r.card()
	r.post(ix.ID, `{"allow":false}`, &assistantwire.HandoffApprover{DeviceID: "phone"})
	select {
	case got := <-done:
		if !got.IsError || got.ErrorKind != proto.ToolErrorDeclined {
			t.Fatalf("declined card = %+v, want ErrorKind=%q", got, proto.ToolErrorDeclined)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("card did not finish")
	}
}

// A yes that reached the hand-off card around the hub, which no device vouched for, writes nothing: secretsHost's
// HandoffApprover finds no claim, so the provider only described the target.
func TestSecretStorageApprovalAroundTheHubWritesNothing(t *testing.T) {
	r := newHandoffRig(t)
	r.devs.fleetDevs.setSessions("box", []proto.Session{{MachineID: "box", SessionID: "writer", Title: "Write test"}})
	f := &storeFake{handoffSecretsFake: r.secrets}
	r.s.refs = f
	target := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Unvouched item", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	args, _ := json.Marshal(secrets.StoreArgs{Phase: "prepare", Target: target})
	done := make(chan proto.ToolResult, 1)
	go func() { done <- r.s.toolSecretStoreFor(context.Background(), "box", "writer", args, false) }()
	ix := r.card()
	if _, err := r.s.Action(context.Background(), Action{Op: "answer", InteractionID: ix.ID, Answer: json.RawMessage(`{"allow":true}`)}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		f.mu.Lock()
		defer f.mu.Unlock()
		if got.ErrorKind != proto.ToolErrorDeclined || len(f.phases) != 1 {
			t.Fatalf("approval around the hub = %+v after the provider's %v, want declined after describe only", got, f.phases)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("card did not finish")
	}
}
func TestSecretStorageVerifiedAssistantOutsideListedSessions(t *testing.T) {
	r := newHandoffRig(t)
	r.f.setHello(func(h *Hello) { h.Assistant.MachineID, h.Assistant.Machines = "server", []string{"server", "box"} })
	setSettings(t, r.s, func(v *Settings) { v.MachineID = "server" })
	r.s.refs = &storeFake{handoffSecretsFake: r.secrets}
	target := wire.SecretStoreTarget{Operation: "create", Vault: "Dev", Title: "Assistant item", Category: "API_CREDENTIAL", Fields: []wire.SecretStoreField{{Name: "credential", Type: "CONCEALED"}}}
	args, _ := json.Marshal(secrets.StoreArgs{Phase: "prepare", Target: target})
	// Non-assistant unlisted session is still rejected.
	if res := r.s.toolSecretStoreFor(context.Background(), "server", "asst-unlisted", args, false); !res.IsError {
		t.Fatalf("unlisted non-assistant accepted: %+v", res)
	}
	// Unverified assistant on another machine is still rejected.
	if res := r.s.toolSecretStoreFor(context.Background(), "box", "asst-unlisted", args, true); !res.IsError {
		t.Fatalf("unverified assistant accepted: %+v", res)
	}
	// Verified assistant conversation outside listedSession succeeds via explicit phone approval card.
	done := make(chan proto.ToolResult, 1)
	go func() { done <- r.s.toolSecretStoreFor(context.Background(), "server", "asst-unlisted", args, true) }()
	ix := r.card()
	r.post(ix.ID, `{"allow":true}`, &assistantwire.HandoffApprover{DeviceID: "phone"})
	select {
	case got := <-done:
		if got.IsError {
			t.Fatalf("verified assistant prepare failed: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("card did not finish")
	}
	commit, _ := json.Marshal(secrets.StoreArgs{Phase: "commit", Target: target, KeyID: "single-use", Sealed: "encrypted"})
	if res := r.s.toolSecretStoreFor(context.Background(), "server", "asst-unlisted", commit, true); res.IsError || !strings.Contains(res.Content[0].Text, "op://") {
		t.Fatalf("verified assistant commit failed: %+v", res)
	}
}
