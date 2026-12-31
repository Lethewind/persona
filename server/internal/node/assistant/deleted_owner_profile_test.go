package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/machineops"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAssistantProfileSelectionDeletedOwnerIsolation(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona")
	profileOld := filepath.Join(dir, "profiles", "gw-deleted")
	id := "a5500000-0000-4000-8000-000000000999"
	transcript := filepath.Join(profileOld, "projects", "-assistant", id+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"user"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	managed := machineops.NewManagedLaunchers()
	managed.SetManaged([]proto.ManagedLauncher{{Name: "gw-new", Kind: "api", API: "messages", BaseURL: "https://gw-new.example", APIKey: "sk-new"}})
	profiles := NewProfiles(home, dir, "", filepath.Join(home, ".claude"), nil, nil, managed, nil)
	session := NewProfileSession(profileOld, transcript, nil, nil)
	signedIn := func(_ context.Context, _, _, selected string) string { return selected }
	var refusal *rpc.Error
	// Clean API-key profile whose owner was deleted can resume on a replacement launcher.
	got, err := profiles.Select(context.Background(), id, "gw-new", "", true, session, signedIn)
	if err != nil || filepath.Clean(got) != filepath.Clean(profileOld) {
		t.Fatalf("clean deleted owner profile: got %q (%v), want %q", got, err, profileOld)
	}

	// OAuth-tainted profile remains isolated even after its owning launcher is deleted from the catalog.
	if err := os.WriteFile(filepath.Join(profileOld, ".credentials.json"), []byte(`{"oauth":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := profiles.Select(context.Background(), id, "gw-new", "", true, session, signedIn); !errors.As(err, &refusal) || refusal.Code != "assistant_launcher_profile_switch" {
		t.Fatalf("oauth-tainted deleted owner profile: got %v, want %v", err, "assistant_launcher_profile_switch")
	}
}
