package updateprogram

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// The upgrade check refuses a hub.json the hub's own start cannot decode, though the package reads only a few of its
// fields: the caller's checkConfig decodes the whole file (#35613 had dropped that and answered direct_start).
func TestInspectUpgradeRefusesAHubJSONTheHubCannotRead(t *testing.T) {
	t.Setenv("PERSONA_DATABASE_URL", "")
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"listen": 18660}`), 0o600); err != nil {
		t.Fatal(err)
	}
	declaration := func() (json.RawMessage, error) { return json.RawMessage(`{}`), nil }
	compatibility := func(track db.MigrationTrack) db.CompatibilityPolicy { return db.CompatibilityPolicy{Track: track} }
	noViolations := func(db.Sets) ([]db.MigrationContractViolation, error) { return nil, nil }
	refuse := func([]byte) error { return errors.New("listen: want a string") }
	if verdict, err := InspectUpgradeWithContract(t.Context(), home, declaration, compatibility, noViolations, refuse); verdict != UnknownStart || err == nil {
		t.Fatalf("a hub.json the hub refuses: %s, %v; want %s with check_config", verdict.Code, err, UnknownStart.Code)
	}
	accept := func([]byte) error { return nil }
	if verdict, err := InspectUpgradeWithContract(t.Context(), home, declaration, compatibility, noViolations, accept); verdict != DirectStart || err != nil {
		t.Fatalf("a first install whose hub.json the hub reads: %s, %v; want %s", verdict.Code, err, DirectStart.Code)
	}
}
