//go:build !hub_shard || hub_push

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestPushGradingLayerStoreRoundTripAndOwnership(t *testing.T) {
	ctx := context.Background()
	store := &settingsStore{vals: map[string][]byte{}}
	base := parseGradingTestConfig(t, `{"version":1,"enabled":false,"actions":{"P1":"push"}}`, false)
	if err := store.PutSetting(ctx, pushGradingBaseSettingKey, base); err != nil {
		t.Fatal(err)
	}
	layer := pushGradingLayer{
		Source: "extension:one", Manager: "manager-a", UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Config: parseGradingTestConfig(t, `{"version":1,"actions":{"P2":"push"}}`, true),
	}
	stored, err := writePushGradingLayer(ctx, store, layer)
	if err != nil || stored.Revision != 1 {
		t.Fatalf("first write: stored=%+v err=%v", stored, err)
	}
	stored, err = writePushGradingLayer(ctx, store, layer)
	if err != nil || stored.Revision != 2 {
		t.Fatalf("renewal: stored=%+v err=%v", stored, err)
	}
	other := layer
	other.Source = "extension:two"
	if _, err := writePushGradingLayer(ctx, store, other); !errors.Is(err, errPushGradingLayerTaken) {
		t.Fatalf("competing write error = %v", err)
	}
	snapshot, err := readPushGradingSnapshot(ctx, store)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Base == nil || snapshot.Layer == nil || snapshot.Layer.Revision != 2 {
		t.Fatalf("snapshot did not persist: %+v", snapshot)
	}
	if snapshot.Effective.Enabled || snapshot.Effective.Actions.P1 != "push" || snapshot.Effective.Actions.P2 != "push" {
		t.Fatalf("effective config is wrong: %+v", snapshot.Effective)
	}
	if snapshot.Effective.By["actions.P1"] != "base" || snapshot.Effective.By["actions.P2"] != "extension:one" {
		t.Fatalf("effective sources are wrong: %+v", snapshot.Effective.By)
	}
	deleted, err := deletePushGradingLayer(ctx, store, "manager-a", "extension:one", 1)
	if err != nil || deleted {
		t.Fatalf("stale delete: deleted=%v err=%v", deleted, err)
	}
	deleted, err = deletePushGradingLayer(ctx, store, "manager-a", "extension:one", 2)
	if err != nil || !deleted {
		t.Fatalf("current delete: deleted=%v err=%v", deleted, err)
	}
	snapshot, err = readPushGradingSnapshot(ctx, store)
	if err != nil || snapshot.Layer != nil || snapshot.Effective.Enabled {
		t.Fatalf("layer survived physical deletion: %+v err=%v", snapshot, err)
	}
}

func TestPushGradingLayerStorePreservesLegacySwitch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial bool
	}{{"disabled", false}, {"enabled", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			raw, _ := json.Marshal(tc.initial)
			store := &settingsStore{vals: map[string][]byte{gradingSwitchSettingKey: raw}}
			layer := pushGradingLayer{
				Source: "extension:one", Manager: "manager-a", UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
				Config: parseGradingTestConfig(t, `{"version":1,"actions":{"P2":"push"}}`, true),
			}
			if _, err := writePushGradingLayer(ctx, store, layer); err != nil {
				t.Fatal(err)
			}
			if got := string(store.vals[gradingSwitchSettingKey]); got != string(raw) {
				t.Fatalf("claim changed legacy switch: got=%s want=%s", got, raw)
			}
			stored, err := writePushGradingLayer(ctx, store, layer)
			if err != nil || stored.Revision != 2 {
				t.Fatalf("renewal: stored=%+v err=%v", stored, err)
			}
			if got := string(store.vals[gradingSwitchSettingKey]); got != string(raw) {
				t.Fatalf("renewal changed legacy switch: got=%s want=%s", got, raw)
			}
			deleted, err := deletePushGradingLayer(ctx, store, "manager-a", "extension:one", 2)
			if err != nil || !deleted {
				t.Fatalf("delete: deleted=%v err=%v", deleted, err)
			}
			if got := string(store.vals[gradingSwitchSettingKey]); got != string(raw) {
				t.Fatalf("delete changed legacy switch: got=%s want=%s", got, raw)
			}
			base := parseGradingTestConfig(t, `{"version":1,"enabled":null}`, false)
			if err := writePushGradingBase(ctx, store, base); err != nil {
				t.Fatal(err)
			}
			if got := string(store.vals[gradingSwitchSettingKey]); got != string(raw) {
				t.Fatalf("null base enabled changed legacy switch: got=%s want=%s", got, raw)
			}
		})
	}
}

func TestPushGradingLayerStoreClearAndPrune(t *testing.T) {
	ctx := context.Background()
	rawSwitch, _ := json.Marshal(true)
	store := &settingsStore{vals: map[string][]byte{gradingSwitchSettingKey: rawSwitch}}
	layer := pushGradingLayer{
		Source: "extension:one", Manager: "manager-a", UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Config: parseGradingTestConfig(t, `{"version":1,"actions":{"P1":"hold"}}`, true),
	}
	if _, err := writePushGradingLayer(ctx, store, layer); err != nil {
		t.Fatal(err)
	}
	// Wrong manager or wrong source leaves layer untouched.
	if deleted, err := clearPushGradingLayer(ctx, store, "manager-b", ""); err != nil || deleted {
		t.Fatalf("clear wrong manager: deleted=%v err=%v", deleted, err)
	}
	if deleted, err := clearPushGradingLayer(ctx, store, "", "extension:two"); err != nil || deleted {
		t.Fatalf("clear wrong source: deleted=%v err=%v", deleted, err)
	}
	if deleted, err := prunePushGradingLayer(ctx, store, "manager-b", nil); err != nil || deleted {
		t.Fatalf("prune other manager: deleted=%v err=%v", deleted, err)
	}
	if deleted, err := prunePushGradingLayer(ctx, store, "manager-a", []string{"one"}); err != nil || deleted {
		t.Fatalf("prune active owner: deleted=%v err=%v", deleted, err)
	}
	// Dropping "one" prunes the layer while keeping hub.ln_mode intact.
	if deleted, err := prunePushGradingLayer(ctx, store, "manager-a", []string{"two"}); err != nil || !deleted {
		t.Fatalf("prune dropped owner: deleted=%v err=%v", deleted, err)
	}
	if snap, err := readPushGradingSnapshot(ctx, store); err != nil || snap.Layer != nil {
		t.Fatalf("layer survived prune: %+v err=%v", snap, err)
	}
	if got := string(store.vals[gradingSwitchSettingKey]); got != string(rawSwitch) {
		t.Fatalf("prune mutated legacy switch: got=%s want=%s", got, rawSwitch)
	}
	// Re-claim and verify unfiltered clear deletes it without touching hub.ln_mode.
	if _, err := writePushGradingLayer(ctx, store, layer); err != nil {
		t.Fatal(err)
	}
	if deleted, err := clearPushGradingLayer(ctx, store, "", ""); err != nil || !deleted {
		t.Fatalf("clear all: deleted=%v err=%v", deleted, err)
	}
	if got := string(store.vals[gradingSwitchSettingKey]); got != string(rawSwitch) {
		t.Fatalf("clear mutated legacy switch: got=%s want=%s", got, rawSwitch)
	}
}
