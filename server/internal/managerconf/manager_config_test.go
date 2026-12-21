package managerconf

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Joining again (a new install code into the same directory) changes who the manager is and nothing else: its
// sections of the configuration stay.
func TestWriteManagerConfigKeepsTheSections(t *testing.T) {
	dir := t.TempDir()
	c := ManagerConfig{ID: "work", Hub: "https://hub.example.com", Token: "first", Fingerprint: "fp"}
	if err := WriteManagerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ManagerFile)
	b, _ := os.ReadFile(path)
	b = []byte(strings.Replace(string(b), "{", `{"google": {"client_id": "mine"}, "moved_from_hub_json": {"keys": []},`, 1))
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	c.Token, c.Fingerprint = "second", ""
	if err := WriteManagerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	got, err := ReadManagerConfig(dir)
	if err != nil || got.Token != "second" || got.Fingerprint != "" {
		t.Fatalf("%+v %v", got, err)
	}
	var raw map[string]json.RawMessage
	b, _ = os.ReadFile(path)
	if err := json.Unmarshal(b, &raw); err != nil || string(raw["google"]) == "" || raw["moved_from_hub_json"] == nil {
		t.Fatalf("sections lost: %s", b)
	}
	if _, ok := raw["fingerprint"]; ok {
		t.Fatalf("a cleared field stayed: %s", b)
	}
}

// managerIdentity is every key of ManagerConfig: WriteManagerConfig would keep a stale one otherwise.
func TestManagerIdentityKeys(t *testing.T) {
	var keys []string
	typ := reflect.TypeFor[ManagerConfig]()
	for i := range typ.NumField() {
		keys = append(keys, strings.Split(typ.Field(i).Tag.Get("json"), ",")[0])
	}
	if !slices.Equal(keys, managerIdentity) {
		t.Fatalf("ManagerConfig's keys %v, managerIdentity %v", keys, managerIdentity)
	}
}

// Joining again over a manager.json that does not read keeps that file beside the new one (the code is spent).
func TestWriteManagerConfigOverAnUnreadableFile(t *testing.T) {
	for _, bad := range []string{`{"id":`, "", " \n"} {
		dir := t.TempDir()
		path := filepath.Join(dir, ManagerFile)
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteManagerConfig(dir, ManagerConfig{ID: "work", Hub: "https://hub.example.com", Token: "t"}); err != nil {
			t.Fatalf("%q: %v", bad, err)
		}
		if c, err := ReadManagerConfig(dir); err != nil || c.Token != "t" {
			t.Fatalf("%q: %+v %v", bad, c, err)
		}
		kept, _ := filepath.Glob(path + ".unreadable-*")
		if len(kept) != 1 {
			t.Fatalf("%q: kept %v", bad, kept)
		}
		if b, _ := os.ReadFile(kept[0]); string(b) != bad {
			t.Fatalf("kept %q", b)
		}
	}
}

func TestUpdateHubPinsPreservesSectionsAndGuardsContinuity(t *testing.T) {
	dir := t.TempDir()
	pinFor := func(label string) string {
		sum := sha256.Sum256([]byte(label))
		return base64.RawURLEncoding.EncodeToString(sum[:])
	}
	fp1 := pinFor("pin-1")
	fp2 := pinFor("pin-2")
	fpEvil := pinFor("pin-evil")
	c := ManagerConfig{ID: "work", Hub: "https://hub.example.com", Token: "jb_1", Fingerprint: fp1}
	if err := WriteManagerConfig(dir, c); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ManagerFile)
	// Missing file is a no-op without creating anything.
	if updated, err := UpdateHubPins(filepath.Join(dir, "missing.json"), c.Hub, c.Token, fp1, fp1, fp2); err != nil || updated {
		t.Fatalf("missing file update = (%v, %v)", updated, err)
	}
	// Prepare stages fp2.
	if updated, err := UpdateHubPins(path, c.Hub, c.Token, fp1, fp1, fp2); err != nil || !updated {
		t.Fatalf("prepare update = (%v, %v)", updated, err)
	}
	got, err := ReadManagerConfig(dir)
	if err != nil || got.Fingerprint != fp1 || got.FingerprintNext != fp2 {
		t.Fatalf("after prepare = %+v err=%v", got, err)
	}
	// Unknown active pin without expectedPrevFP match is rejected.
	if updated, err := UpdateHubPins(path, c.Hub, c.Token, "", fpEvil, ""); err != nil || updated {
		t.Fatalf("unknown pin update = (%v, %v)", updated, err)
	}
	// Wrong token (concurrent re-join) is rejected.
	if updated, err := UpdateHubPins(path, c.Hub, "jb_other", fp1, fp2, ""); err != nil || updated {
		t.Fatalf("wrong token update = (%v, %v)", updated, err)
	}
	// Commit promotes to fp2 and clears fingerprint_next.
	if updated, err := UpdateHubPins(path, c.Hub, c.Token, fp1, fp2, ""); err != nil || !updated {
		t.Fatalf("commit update = (%v, %v)", updated, err)
	}
	got, err = ReadManagerConfig(dir)
	if err != nil || got.Fingerprint != fp2 || got.FingerprintNext != "" {
		t.Fatalf("after commit = %+v err=%v", got, err)
	}
	// Regression back to fp1 after disk promoted to fp2 is rejected even with verifiedPrevFP=fp1.
	if updated, err := UpdateHubPins(path, c.Hub, c.Token, fp1, fp1, fp2); err != nil || updated {
		t.Fatalf("regression update = (%v, %v)", updated, err)
	}
	// Dangling symlink (e.g. unmounted volume) MUST return a non-nil error so callers do not mark pins persisted.
	dangling := filepath.Join(dir, "dangling-manager.json")
	if err := os.Symlink(filepath.Join(dir, "unmounted", "manager.json"), dangling); err != nil {
		t.Fatal(err)
	}
	if updated, err := UpdateHubPins(dangling, c.Hub, c.Token, fp1, fp1, fp2); err == nil || updated {
		t.Fatalf("dangling symlink update = (%v, %v), want non-nil error", updated, err)
	}
	// Dangling parent directory symlink also returns a non-nil error.
	danglingDir := filepath.Join(dir, "dangling-dir")
	if err := os.Symlink(filepath.Join(dir, "unmounted-dir"), danglingDir); err != nil {
		t.Fatal(err)
	}
	if updated, err := UpdateHubPins(filepath.Join(danglingDir, ManagerFile), c.Hub, c.Token, fp1, fp1, fp2); err == nil || updated {
		t.Fatalf("dangling parent dir update = (%v, %v), want non-nil error", updated, err)
	}
}
