package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestAppUpdateConfigStanceV2Mode_ZeroCacheInvalidation verifies that
// stance_v2_mode defaults to "shadow" in both persona-extension.json and
// curate.Defaults(), hot-reloads cleanly through app.UpdateConfig, and NEVER
// invalidates memory.entries caches or mutates state.json when toggling
// between off, shadow, and on.
func TestAppUpdateConfigStanceV2Mode_ZeroCacheInvalidation(t *testing.T) {
	t.Setenv(curate.StanceV2Env, "")

	var m struct {
		Configuration struct {
			Properties map[string]struct {
				Default any      `json:"default"`
				Enum    []string `json:"enum"`
			} `json:"properties"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	prop, ok := m.Configuration.Properties["stance_v2_mode"]
	if !ok {
		t.Fatalf("persona-extension.json missing configuration.properties.stance_v2_mode")
	}
	if prop.Default != curate.StanceV2Shadow {
		t.Fatalf("manifest stance_v2_mode default = %v, want %q", prop.Default, curate.StanceV2Shadow)
	}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	stateBefore, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}}
	a.c.Publish()

	if got := a.c.Config().EffectiveStanceV2Mode(); got != curate.StanceV2Shadow {
		t.Fatalf("initial stance_v2_mode = %q, want shadow", got)
	}

	gen0 := a.memCacheGeneration()

	// Toggle shadow -> off: zero memory.entries cache invalidation.
	if err := a.UpdateConfig(json.RawMessage(`{"stance_v2_mode":"off"}`)); err != nil {
		t.Fatalf("UpdateConfig(off): %v", err)
	}
	if got := a.c.Config().EffectiveStanceV2Mode(); got != curate.StanceV2Off {
		t.Fatalf("mode after off = %q, want off", got)
	}
	if got := a.memCacheGeneration(); got != gen0 {
		t.Fatalf("shadow -> off unexpectedly bumped memCache.gen: %d -> %d", gen0, got)
	}

	// Toggle off -> shadow: zero memory.entries cache invalidation.
	if err := a.UpdateConfig(json.RawMessage(`{"stance_v2_mode":"shadow"}`)); err != nil {
		t.Fatalf("UpdateConfig(shadow): %v", err)
	}
	if got := a.c.Config().EffectiveStanceV2Mode(); got != curate.StanceV2Shadow {
		t.Fatalf("mode after shadow = %q, want shadow", got)
	}
	if got := a.memCacheGeneration(); got != gen0 {
		t.Fatalf("off -> shadow unexpectedly bumped memCache.gen: %d -> %d", gen0, got)
	}

	// Toggle shadow -> on: zero memory.entries cache invalidation and zero state.json write.
	if err := a.UpdateConfig(json.RawMessage(`{"stance_v2_mode":"on"}`)); err != nil {
		t.Fatalf("UpdateConfig(on): %v", err)
	}
	if got := a.c.Config().EffectiveStanceV2Mode(); got != curate.StanceV2On {
		t.Fatalf("mode after on = %q, want on", got)
	}
	if got := a.memCacheGeneration(); got != gen0 {
		t.Fatalf("shadow -> on unexpectedly bumped memCache.gen: %d -> %d", gen0, got)
	}

	stateAfter, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(stateBefore) != string(stateAfter) {
		t.Fatalf("UpdateConfig(stance_v2_mode) mutated state.json")
	}
}
