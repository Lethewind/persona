package hubcli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/clitext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func setupClientCompatDB(t *testing.T, seed func(*db.DB)) (string, *db.DB) {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if seed != nil {
		seed(store)
	}
	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	config, err := json.Marshal(map[string]string{"token": "fixture", "database_url": url})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), config, 0o644); err != nil {
		t.Fatal(err)
	}
	return url, store
}

func tokenHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TestUpgradeClientCompatWiring drives the real `personad upgrade check` argument handler against a migrated Hub
// database: the default verdict blocks with the device inventory, and the explicit flag allows direct_start while
// still printing the warning list. The check must not write the database.
func TestUpgradeClientCompatWiring(t *testing.T) {
	_, store := setupClientCompatDB(t, func(d *db.DB) {
		now := time.Now().UTC()
		if err := d.CreateDeviceToken(t.Context(), db.DeviceToken{
			ID: "dev-old", Name: "Old Phone", Kind: "phone", Role: "full",
		}, tokenHash("dev-old-token")); err != nil {
			t.Fatal(err)
		}
		if err := d.PutSetting(t.Context(), installupgrade.ClientAppsSetting, map[string]assistantwire.ClientApp{
			"dev-old": {Platform: "ios", Version: "0.9", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
		}); err != nil {
			t.Fatal(err)
		}
	})

	ctx := context.Background()
	var blocked strings.Builder
	err := Upgrade(ctx, []string{"check"}, &blocked)
	if err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("default upgrade err = %v, want ErrUpgradeCheck", err)
	}
	out := blocked.String()
	if !strings.HasPrefix(out, "client_compat_warning\n") || !strings.Contains(out, "Old Phone") ||
		!strings.Contains(out, "--allow-client-incompat") {
		t.Fatalf("blocked output missing verdict/inventory/guidance:\n%s", out)
	}

	var allowed strings.Builder
	if err := Upgrade(ctx, []string{"check", "--allow-client-incompat"}, &allowed); err != nil {
		t.Fatalf("override upgrade: %v", err)
	}
	out = allowed.String()
	if !strings.HasPrefix(out, "direct_start\n") || !strings.Contains(out, "Old Phone") {
		t.Fatalf("override must allow direct_start and keep the inventory:\n%s", out)
	}

	// Read-only: the seeded inventory and token survive both checks untouched.
	var stored map[string]assistantwire.ClientApp
	if _, err := store.Setting(ctx, installupgrade.ClientAppsSetting, &stored); err != nil || len(stored) != 1 {
		t.Fatalf("check mutated the client inventory: %v %d", err, len(stored))
	}
	tokens, err := store.DeviceTokens(ctx)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("check mutated device tokens: %v %+v", err, tokens)
	}
}

// TestUpgradeCorruptClientInventoryFailsClosed through the CLI handler.
func TestUpgradeCorruptClientInventoryFailsClosed(t *testing.T) {
	setupClientCompatDB(t, func(d *db.DB) {
		if err := d.PutSetting(t.Context(), installupgrade.ClientAppsSetting, "corrupt-not-an-app-map"); err != nil {
			t.Fatal(err)
		}
	})
	var out strings.Builder
	err := Upgrade(context.Background(), []string{"check"}, &out)
	if err == nil {
		t.Fatal("corrupt inventory must refuse the check")
	}
	if !strings.HasPrefix(out.String(), "unknown:") {
		t.Fatalf("corrupt inventory output = %q, want unknown verdict", out.String())
	}
}

// TestUpgradeClientCompatUsageKeepsBareContract pins the exact usage string the stray-args child test asserts.
func TestUpgradeClientCompatUsageKeepsBareContract(t *testing.T) {
	var out strings.Builder
	err := Upgrade(context.Background(), []string{"check", "unexpected"}, &out)
	usage, ok := err.(clitext.UsageError)
	if !ok || string(usage) != "usage: personad upgrade check" {
		t.Fatalf("err = %v (%T), want bare clitext.UsageError", err, err)
	}
}
