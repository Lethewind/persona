package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/store"
	"github.com/nwverse/persona-extensions/extensions/personal-profile/internal/vault"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// exttest has no built-in installation secret store. Model an old grant in
// tests that exercise setup without a key.
func legacyProgram() ext.Program {
	p := program()
	initialize := p.Init
	p.Init = func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
		in.Granted.Secrets = nil
		return initialize(ctx, in, hub)
	}
	return p
}

type keyHost struct {
	key, winner string
	gets, puts  int
	unsupported bool
}

func (h *keyHost) start(t *testing.T, dir, manual string) *vaultApp {
	t.Helper()
	app := newVaultApp()
	p := programWithApp(app)
	initialize := p.Init
	// Host.Answer becomes available after the handshake. Run the real Init
	// with its original parameters once the callback handlers are installed.
	var init *ext.Init
	var hub *ext.Hub
	p.Init = func(_ context.Context, i *ext.Init, client *ext.Hub) (map[string]any, error) {
		init, hub = i, client
		return nil, nil
	}
	host := exttest.StartWith(t, manifest, exttest.Serve(t, p), func(in *wire.InitializeParams) {
		in.Extension.DataDir = dir
		in.Secrets = map[string]string{"vault_key": manual}
	})
	host.Answer("secrets.get", func(raw json.RawMessage) (any, error) {
		h.gets++
		var params wire.SecretsKeyParams
		if json.Unmarshal(raw, &params) != nil || params.Key != "vault_key" {
			t.Error("wrong secret name")
		}
		if h.unsupported {
			return nil, ext.UnknownMethod("secrets.get")
		}
		return wire.SecretsGetResult{Exists: h.key != "", Value: h.key}, nil
	})
	host.Answer("secrets.put", func(raw json.RawMessage) (any, error) {
		h.puts++
		var params wire.SecretsPutParams
		if json.Unmarshal(raw, &params) != nil || !params.IfAbsent || params.Key != "vault_key" || checkKey(params.Value) != keyReady || h.key != "" {
			t.Error("invalid conditional secret write")
		}
		h.key = params.Value
		if h.winner != "" {
			h.key = h.winner
		}
		return wire.SecretsPutResult{Created: h.winner == "", UpdatedAt: time.Now().UTC()}, nil
	})
	if _, err := initialize(t.Context(), init, hub); err != nil {
		t.Fatal(err)
	}
	return app
}

func TestHostSecretProvisionAndReopen(t *testing.T) {
	for _, winner := range []string{"", strings.Repeat("a5", 32)} {
		dir := t.TempDir()
		h := keyHost{winner: winner}
		app := h.start(t, dir, "")
		open, _ := app.snapshot()
		if open.status != vaultReady || checkKey(h.key) != keyReady || h.puts != 1 {
			t.Fatal("key not provisioned")
		}
		if _, err := open.service.Save(vault.ActorOwnerUI, 0, vault.Change{Subject: &vault.Subject{ID: "self", Kind: vault.Person, Title: "Test"}}); err != nil {
			t.Fatal(err)
		}
		reopened, _ := h.start(t, dir, "").snapshot()
		expectedGets := 2
		if winner != "" {
			expectedGets++
		}
		if reopened.status != vaultReady || h.puts != 1 || h.gets != expectedGets {
			t.Fatal("key not reused")
		}
		if _, err := store.Open(dir, h.key); err != nil {
			t.Fatal(err)
		}
	}
	managed := keyHost{key: testVaultKey}
	if open, _ := managed.start(t, t.TempDir(), "invalid").snapshot(); open.status != vaultReady || managed.gets != 1 || managed.puts != 0 {
		t.Fatal("only a valid manual key takes precedence")
	}
	h := keyHost{unsupported: true}
	if open, _ := h.start(t, t.TempDir(), "").snapshot(); open.status != vaultMissingKey || h.gets != 1 || h.puts != 0 {
		t.Fatal("expected manual setup on legacy Hub")
	}
}

func TestHostSecretPreservesExistingVault(t *testing.T) {
	const legacy = `{"schema":1,"profiles":{},"subjects":{"self":{"id":"self","kind":"person","title":"Test"}},"records":{"old":{"id":"old","template_id":"custom","subject_id":"self","title":"Legacy","fields":{"label_1":"Code","value_1":"sample"}}}}`
	dir := t.TempDir()
	st, err := store.Open(dir, testVaultKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(0, []byte(legacy)); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "vault.pv")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	h := keyHost{}
	open, _ := h.start(t, dir, "").snapshot()
	if open.status != vaultLockedMissingKey || h.puts != 0 {
		t.Fatal("must not provision a replacement key for existing ciphertext")
	}
	open, _ = h.start(t, dir, testVaultKey).snapshot()
	if open.status != vaultReady || h.gets != 1 {
		t.Fatal("manual key must bypass managed secrets")
	}
	after, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("legacy vault rewritten")
	}
	if _, err := st.EnablePassphrase("test-credential"); err != nil {
		t.Fatal(err)
	}
	app := h.start(t, dir, "")
	if open, _ = app.snapshot(); open.status != vaultLockedPassphrase || h.gets != 1 {
		t.Fatal("passphrase mode must bypass managed secrets")
	}
	open, err = app.unlock("test-credential")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := open.service.InspectOwner(vault.ActorOwnerUI, vault.View{Channel: vault.ChannelOwnerUI})
	if err != nil || len(owner.Records) != 1 || owner.Records[0].ID != "old" {
		t.Fatal("legacy record lost")
	}
}
