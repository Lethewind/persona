package codexgoal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// A legacy reader can return escaped NUL keys that JSONB cannot represent.
// Only the initial read is supplied here. Migration writes go through PutSetting.
type legacyReader struct {
	Store
	raw []byte
}

func (l legacyReader) Setting(_ context.Context, _ string, out any) (bool, error) {
	return true, json.Unmarshal(l.raw, out)
}

func TestTerminalSuppressionPostgres(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := t.Context()
	url, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	st, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	testTerminalSuppressionRoundTrip(t, st)
}

func TestTerminalSuppressionSettingsJSONB(t *testing.T) {
	// The overlay runs PutSetting's JSONB validation without a PostgreSQL server.
	// Seed the first read so it never falls through to the connection pool.
	st := new(db.DB)
	st.EnableProbationOverlay(SettingsKey)
	if err := st.PutSetting(t.Context(), SettingsKey, doc{}); err != nil {
		t.Fatal(err)
	}
	testTerminalSuppressionRoundTrip(t, st)
}

func testTerminalSuppressionRoundTrip(t *testing.T, st *db.DB) {
	t.Helper()
	ctx := t.Context()

	key := Key("worker.\x00β", "tab./\x00\"")
	if !new(Book).Remember(ctx, st, t.Errorf, key, assistantwire.GoalSyncErrorNoGoal, "missing", "generation", "first") {
		t.Fatal("missing initial alert")
	}
	if !new(Book).Suppressed(ctx, st, t.Errorf, key, "first") {
		t.Fatal("lost suppression on restart")
	}
	var original doc
	if ok, err := st.Setting(ctx, SettingsKey, &original); err != nil || !ok || original[key].incarnation != "first" {
		t.Fatalf("stored document = %v, %v", original, err)
	}

	legacy := "other.node\x00previous.session"
	canonical := Key("other.node", "previous.session")
	original[legacy] = record{code: assistantwire.GoalSyncErrorThreadMissing, incarnation: "second"}
	if err := st.PutSetting(ctx, SettingsKey, original); !errors.Is(err, db.ErrSettingJSONBNULKey) {
		t.Fatalf("expected rejection of raw legacy key, got %v", err)
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	if !new(Book).Suppressed(ctx, legacyReader{st, raw}, t.Errorf, canonical, "second") {
		t.Fatal("failed to migrate the old key")
	}
	restarted := new(Book)
	if !restarted.Suppressed(ctx, st, t.Errorf, canonical, "second") || !restarted.Suppressed(ctx, st, t.Errorf, key, "first") {
		t.Fatal("migration did not persist both sessions")
	}
	restarted.Clear(ctx, st, t.Errorf, legacy)
	after := new(Book)
	if after.Suppressed(ctx, st, t.Errorf, canonical, "second") || !after.Suppressed(ctx, st, t.Errorf, key, "first") {
		t.Fatal("clear did not persist for exactly one session")
	}
}
