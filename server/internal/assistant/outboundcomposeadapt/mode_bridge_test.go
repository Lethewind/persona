package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/outboundcompose"
)

// bridgePut records one conditional write.
type bridgePut struct {
	key   string
	value any
}

// bridgeKV is an in-memory modeBridgeKV with ON CONFLICT DO NOTHING semantics.
// It embeds the test MemStore only to satisfy the full platform.Store interface
// the Host.Store return type requires; the bridge path uses the overridden
// Setting and the extra PutSettingIfUnset.
type bridgeKV struct {
	*platformtest.MemStore
	mu       sync.Mutex
	settings map[string]json.RawMessage
	puts     []bridgePut
	putErr   error
	readErr  error
	putCalls int
}

func newBridgeKV() *bridgeKV {
	return &bridgeKV{
		MemStore: &platformtest.MemStore{},
		settings: map[string]json.RawMessage{},
	}
}

func (k *bridgeKV) Setting(_ context.Context, key string, out any) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.readErr != nil {
		return false, k.readErr
	}
	raw, ok := k.settings[key]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return false, err
	}
	return true, nil
}

func (k *bridgeKV) PutSettingIfUnset(_ context.Context, key string, value any) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.putCalls++
	if k.putErr != nil {
		return k.putErr
	}
	if _, exists := k.settings[key]; exists {
		// Mirror INSERT ... ON CONFLICT (key) DO NOTHING.
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	k.settings[key] = raw
	k.puts = append(k.puts, bridgePut{key: key, value: value})
	return nil
}

func (k *bridgeKV) raw(key string) json.RawMessage {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.settings[key]
}

func (k *bridgeKV) putCount() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.puts)
}

// The required default-off case: neither domain opted in, so the bridge writes
// nothing at all (not even the sentinel).
func TestModeBridgeOffDefaultWritesNothing(t *testing.T) {
	for _, modes := range []struct{ compose, doc string }{
		{"", ""},
		{"off", "off"},
		{"off", ""},
		{"bogus", "off"},
	} {
		kv := newBridgeKV()
		snap := modeBridgeSnapshot{ComposeMode: modes.compose, DocMode: modes.doc}
		n, err := applyModeBridge(context.Background(), kv, snap)
		if err != nil {
			t.Fatalf("modes=%+v unexpected error: %v", modes, err)
		}
		if n != 0 || kv.putCount() != 0 || kv.putCalls != 0 {
			t.Fatalf("modes=%+v off default must write nothing, n=%d calls=%d", modes, n, kv.putCalls)
		}
	}
}

// First run for an opted-in user with an explicit legacy model pin seeds both
// extension slots verbatim and records the sentinel.
func TestModeBridgeFirstRunAppliesModelSeedAndSentinel(t *testing.T) {
	legacy := json.RawMessage(`{"revision":3,"binding":{"provider":"launcher.home","model":"answer-pro","effort":"high"}}`)
	kv := newBridgeKV()
	snap := modeBridgeSnapshot{
		ComposeMode: "enforce",
		DocMode:     "enforce",
		LegacyRaw:   legacy,
	}
	n, err := applyModeBridge(context.Background(), kv, snap)
	if err != nil {
		t.Fatal(err)
	}
	// Two model seeds + sentinel.
	if n != 3 || kv.putCount() != 3 {
		t.Fatalf("applied=%d puts=%d, want 3", n, kv.putCount())
	}
	if got := kv.raw(styleExtensionModelKey); string(got) != string(legacy) {
		t.Fatalf("style seed=%s want legacy %s", got, legacy)
	}
	if got := kv.raw(briefExtensionModelKey); string(got) != string(legacy) {
		t.Fatalf("brief seed=%s want legacy %s", got, legacy)
	}
	if got := kv.raw(modeBridgeSentinelKey); string(got) != "true" {
		t.Fatalf("sentinel=%s, want true", got)
	}

	// The planner orders seeds before the sentinel.
	ops := planModeBridge(snap)
	if len(ops) != 3 || ops[2].Key != modeBridgeSentinelKey {
		t.Fatalf("ops order=%+v, want seeds then sentinel", ops)
	}
}

// A shadow-only user seeds only the message slot; the document slot is untouched.
func TestModeBridgeShadowComposeOnlySeedsStyle(t *testing.T) {
	legacy := json.RawMessage(`{"revision":1,"binding":{"model":"m"}}`)
	kv := newBridgeKV()
	snap := modeBridgeSnapshot{ComposeMode: "shadow", DocMode: "off", LegacyRaw: legacy}
	if _, err := applyModeBridge(context.Background(), kv, snap); err != nil {
		t.Fatal(err)
	}
	if kv.raw(styleExtensionModelKey) == nil {
		t.Fatal("shadow compose should seed the style slot")
	}
	if kv.raw(briefExtensionModelKey) != nil {
		t.Fatal("off doc domain must not seed the brief slot")
	}
}

// A legacy record with no explicit binding inherits kb, exactly like both
// extension purposes, so only the sentinel is written.
func TestModeBridgeInheritedLegacyBindingOnlySentinel(t *testing.T) {
	legacy := json.RawMessage(`{"revision":2,"binding":{}}`)
	kv := newBridgeKV()
	snap := modeBridgeSnapshot{ComposeMode: "enforce", DocMode: "enforce", LegacyRaw: legacy}
	if n, _ := applyModeBridge(context.Background(), kv, snap); n != 1 {
		t.Fatalf("n=%d, want only sentinel", n)
	}
	if kv.raw(styleExtensionModelKey) != nil || kv.raw(briefExtensionModelKey) != nil {
		t.Fatal("an inherited legacy binding must not be copied")
	}
}

// The second run is a strict no-op once the sentinel exists, so a user's later
// value (for example an edited extension model slot or a disabled extension) is
// preserved.
func TestModeBridgeSecondRunPreservesUserValue(t *testing.T) {
	legacy := json.RawMessage(`{"revision":3,"binding":{"provider":"launcher.home","model":"answer-pro"}}`)
	kv := newBridgeKV()
	snap := modeBridgeSnapshot{ComposeMode: "enforce", DocMode: "enforce", LegacyRaw: legacy}
	if _, err := applyModeBridge(context.Background(), kv, snap); err != nil {
		t.Fatal(err)
	}

	// The user later replaces the seeded style slot with their own choice.
	userValue := json.RawMessage(`{"revision":9,"binding":{"provider":"launcher.work","model":"user-model"}}`)
	kv.settings[styleExtensionModelKey] = userValue
	// The user also switched the mode off after migration.
	second := modeBridgeSnapshot{
		ComposeMode: "off",
		DocMode:     "off",
		Sentinel:    true,
		LegacyRaw:   legacy,
	}
	putsBefore := kv.putCalls
	n, err := applyModeBridge(context.Background(), kv, second)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || kv.putCalls != putsBefore {
		t.Fatalf("second run must be a no-op, n=%d calls=%d", n, kv.putCalls-putsBefore)
	}
	if got := kv.raw(styleExtensionModelKey); string(got) != string(userValue) {
		t.Fatalf("user value overwritten: got %s want %s", got, userValue)
	}
}

// Even without the sentinel, PutSettingIfUnset never overwrites a slot the user
// already created (race / first-config ordering).
func TestModeBridgeConditionalWriteNeverOverwritesExistingSlot(t *testing.T) {
	legacy := json.RawMessage(`{"revision":1,"binding":{"model":"legacy"}}`)
	userValue := json.RawMessage(`{"revision":5,"binding":{"model":"user"}}`)
	kv := newBridgeKV()
	kv.settings[styleExtensionModelKey] = userValue
	snap := modeBridgeSnapshot{
		ComposeMode: "enforce",
		DocMode:     "off",
		LegacyRaw:   legacy,
		StyleExists: true, // planner also skips it
	}
	if _, err := applyModeBridge(context.Background(), kv, snap); err != nil {
		t.Fatal(err)
	}
	if got := kv.raw(styleExtensionModelKey); string(got) != string(userValue) {
		t.Fatalf("existing slot must win, got %s", got)
	}
}

// A store error on a seed aborts before the sentinel, so a later run retries.
func TestModeBridgeStoreErrorLeavesSentinelUnwritten(t *testing.T) {
	kv := newBridgeKV()
	kv.putErr = errors.New("db down")
	snap := modeBridgeSnapshot{
		ComposeMode: "enforce",
		DocMode:     "enforce",
		LegacyRaw:   json.RawMessage(`{"binding":{"model":"m"}}`),
	}
	if _, err := applyModeBridge(context.Background(), kv, snap); err == nil {
		t.Fatal("expected store error to propagate")
	}
	if kv.raw(modeBridgeSentinelKey) != nil {
		t.Fatal("sentinel must not be written when a seed fails")
	}
}

// bridgeHost overrides Store to return the conditional-write fake while
// retaining the stub host's ComposeMode/Knowledge/Logf behavior.
type bridgeHost struct {
	*stubHost
	kv *bridgeKV
}

func (h *bridgeHost) Store() platform.Store { return h.kv }

// The Component read/apply path wires host modes and raw settings into the
// planner end to end.
func TestComponentApplyModeBridgeFromHostSnapshot(t *testing.T) {
	kv := newBridgeKV()
	legacy := json.RawMessage(`{"revision":1,"binding":{"provider":"launcher.x","model":"m-x"}}`)
	if err := kv.PutSettingIfUnset(context.Background(), legacyComposeModelKey, legacy); err != nil {
		t.Fatal(err)
	}
	sh := newStubHost(t)
	sh.mode = outboundcompose.ModeEnforce
	host := &bridgeHost{stubHost: sh, kv: kv}
	comp := NewWithCompleter(host, nil)

	comp.applyModeBridgeOnce(context.Background(), kv)
	if kv.raw(styleExtensionModelKey) == nil {
		t.Fatal("component bridge should seed the style extension slot")
	}
	if kv.raw(modeBridgeSentinelKey) == nil {
		t.Fatal("component bridge should write the sentinel")
	}

	// runModeBridge's sync.Once path is safe and idempotent; the stub host's
	// default MemStore lacks PutSettingIfUnset and is a no-op too.
	comp.runModeBridge(context.Background())
	comp.runModeBridge(context.Background())
}
