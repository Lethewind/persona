// mode_bridge.go implements the one-time, idempotent compatibility bridge for
// the PR-4c main-route cutover (#34534).
//
// Before the cutover both outbound domains ran on the Core LLM engine bound to
// the single model purpose "outbound.compose" (which inherits the "kb" root).
// After the cutover the production enforce route calls the bundled
// outbound-style and proposal-brief extensions, whose authenticated model
// purposes are "extension.outbound-style" and "extension.proposal-brief" (each
// also inherits "kb"). Users who never overrode the legacy purpose therefore
// keep working through the shared kb root with no migration. Users who did pin
// an explicit provider/model/effort on "outbound.compose" would otherwise lose
// that pin silently; this bridge seeds the two extension slots from the legacy
// record exactly once.
//
// Safety invariants:
//   - The mode keys themselves are unchanged and keep their existing dual-read
//     resolution (saved setting over manager.json/hello fallback). The bridge
//     only reads the effective modes to decide whether the feature is active;
//     the default off mode writes nothing.
//   - A durable sentinel ("migration.outbound_route_bridge.v1") makes the bridge
//     run at most once per hub. A second run is a strict no-op, so a later user
//     change (including editing or deleting the seeded extension slot) is never
//     overwritten.
//   - Every model seed uses PutSettingIfUnset (INSERT ... ON CONFLICT DO NOTHING),
//     so even a concurrent run or a slot the user already created wins.
//   - The bridge is best-effort and never blocks or changes the compose result:
//     any store fault is logged with a fixed classification and the route still
//     fails open to the deterministic baseline.

package outboundcomposeadapt

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/outboundcompose"
)

// modeBridgeTimeout bounds the one-time settings reads/writes so a slow store
// cannot eat the compose deadline.
const modeBridgeTimeout = 5 * time.Second

const (
	// modeBridgeSentinelKey marks a completed one-time bridge. It is a plain
	// migration marker in persona_settings, not a product setting.
	modeBridgeSentinelKey = "migration.outbound_route_bridge.v1"

	// legacyComposeModelKey is the pre-cutover shared model purpose record.
	legacyComposeModelKey = "model_config.outbound.compose"

	// styleExtensionModelKey / briefExtensionModelKey are the authenticated
	// extension model purposes the providers call through hub.ModelComplete.
	styleExtensionModelKey = "model_config.extension.outbound-style"
	briefExtensionModelKey = "model_config.extension.proposal-brief"
)

// modeBridgeKV is the durable conditional-write capability the bridge needs.
// *db.DB implements it; the assistant platform.Store interface alone only
// offers unconditional PutSetting, which the bridge must not use for seeds.
type modeBridgeKV interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSettingIfUnset(ctx context.Context, key string, value any) error
}

// modeBridgeSnapshot is the pure input to the planner. All fields are value
// data so the decision logic is fully unit-testable without a database.
type modeBridgeSnapshot struct {
	// ComposeMode/DocMode are the already-resolved effective modes
	// (off | shadow | enforce) for the two domains.
	ComposeMode string
	DocMode     string

	// Sentinel reports whether the one-time marker is already stored.
	Sentinel bool

	// LegacyRaw is the raw model_config.outbound.compose JSON record.
	LegacyRaw json.RawMessage
	// StyleExists/BriefExists report whether the extension slot keys are set.
	StyleExists bool
	BriefExists bool
}

// modeBridgeOp is one idempotent key/value write. Seeds carry the raw legacy
// model record; the sentinel carries true.
type modeBridgeOp struct {
	Key   string
	Value any
}

// legacyBindingProbe reads only the explicit binding fields needed to decide
// whether the legacy purpose had a non-inherited model pin.
type legacyBindingProbe struct {
	Binding struct {
		Provider string `json:"provider"`
		Model    string `json:"model"`
	} `json:"binding"`
}

// planModeBridge returns the ordered writes for one bridge run. It is a pure
// function: no I/O, no clock, no logging. A sentinel present or both domains
// off yields zero operations, so the default off installation writes nothing.
func planModeBridge(s modeBridgeSnapshot) []modeBridgeOp {
	if s.Sentinel {
		return nil
	}
	composeOn := modeBridgeActive(s.ComposeMode)
	docOn := modeBridgeActive(s.DocMode)
	if !composeOn && !docOn {
		return nil
	}

	var ops []modeBridgeOp

	// Only a genuinely explicit legacy pin needs copying. An empty binding means
	// the legacy purpose inherited kb, and both extension purposes inherit the
	// same kb root, so there is nothing to seed.
	if legacyHasExplicitBinding(s.LegacyRaw) {
		// Copy the verbatim record (revision and all binding fields survive)
		// into the extension slots. PutSettingIfUnset protects a slot the user
		// already configured.
		if composeOn && !s.StyleExists {
			ops = append(ops, modeBridgeOp{Key: styleExtensionModelKey, Value: json.RawMessage(s.LegacyRaw)})
		}
		if docOn && !s.BriefExists {
			ops = append(ops, modeBridgeOp{Key: briefExtensionModelKey, Value: json.RawMessage(s.LegacyRaw)})
		}
	}

	// The sentinel is written last by the applier ordering (ops are applied in
	// order); seeds precede it so a crash between them simply retries idempotently.
	ops = append(ops, modeBridgeOp{Key: modeBridgeSentinelKey, Value: true})
	return ops
}

// modeBridgeActive reports whether a resolved mode participates in the new
// route. Shadow and enforce both matter because shadow users also exercise the
// extension provider; off (and any invalid/empty value) does not.
func modeBridgeActive(mode string) bool {
	m := outboundcompose.ResolveMode(strPtr(mode), "")
	return m == outboundcompose.ModeShadow || m == outboundcompose.ModeEnforce
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func legacyHasExplicitBinding(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var probe legacyBindingProbe
	if err := json.Unmarshal(raw, &probe); err != nil {
		return false
	}
	return probe.Binding.Provider != "" || probe.Binding.Model != ""
}

// applyModeBridge executes the planned operations against kv. Every write is
// conditional (PutSettingIfUnset); it returns on the first store error so the
// caller can retry on a later run without having advanced the sentinel.
func applyModeBridge(ctx context.Context, kv modeBridgeKV, s modeBridgeSnapshot) (int, error) {
	if kv == nil {
		return 0, nil
	}
	ops := planModeBridge(s)
	applied := 0
	for _, op := range ops {
		if err := kv.PutSettingIfUnset(ctx, op.Key, op.Value); err != nil {
			return applied, err
		}
		applied++
	}
	return applied, nil
}

// bridgeOnceState serializes the in-process trigger. The durable sentinel is the
// cross-process and restart guard; this only avoids redundant reads/writes on
// every compose call within one process.
type modeBridgeState struct {
	once sync.Once
}

// runModeBridge performs the best-effort one-time bridge for this Component.
// It never returns an error to the caller and never affects the compose result:
// failures are logged as a fixed classification only.
func (c *Component) runModeBridge(ctx context.Context) {
	if c == nil || c.host == nil {
		return
	}
	store := c.host.Store()
	kv, ok := store.(modeBridgeKV)
	if !ok || kv == nil {
		// Test stores and core-only embeddings without conditional writes: do
		// not risk an unconditional overwrite. Production *db.DB satisfies it.
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.bridge.once.Do(func() {
		bridgeCtx, cancel := context.WithTimeout(ctx, modeBridgeTimeout)
		defer cancel()
		c.applyModeBridgeOnce(bridgeCtx, kv)
	})
}

// applyModeBridgeOnce reads the current snapshot and applies the bridge. It is
// separated from runModeBridge so tests can invoke the full read/apply path
// without sync.Once caching a failed attempt.
func (c *Component) applyModeBridgeOnce(ctx context.Context, kv modeBridgeKV) {
	var sentinel bool
	if found, err := kv.Setting(ctx, modeBridgeSentinelKey, &sentinel); err != nil {
		c.logHookClassification("mode_bridge", "sentinel_read_failed")
		return
	} else if found && sentinel {
		return
	}

	snap := modeBridgeSnapshot{
		ComposeMode: c.host.ComposeMode(ctx).String(),
		DocMode:     c.docBriefMode(ctx).String(),
		Sentinel:    sentinel,
	}

	if raw, found, err := readRawSetting(ctx, kv, legacyComposeModelKey); err != nil {
		c.logHookClassification("mode_bridge", "legacy_model_read_failed")
		return
	} else if found {
		snap.LegacyRaw = raw
	}
	if raw, found, err := readRawSetting(ctx, kv, styleExtensionModelKey); err != nil {
		c.logHookClassification("mode_bridge", "style_slot_read_failed")
		return
	} else {
		snap.StyleExists = found && len(raw) > 0
	}
	if raw, found, err := readRawSetting(ctx, kv, briefExtensionModelKey); err != nil {
		c.logHookClassification("mode_bridge", "brief_slot_read_failed")
		return
	} else {
		snap.BriefExists = found && len(raw) > 0
	}

	if _, err := applyModeBridge(ctx, kv, snap); err != nil {
		c.logHookClassification("mode_bridge", "apply_failed")
	}
}

// readRawSetting reads one setting as raw JSON. A missing key returns
// found=false with no error.
func readRawSetting(ctx context.Context, kv modeBridgeKV, key string) (json.RawMessage, bool, error) {
	var raw json.RawMessage
	found, err := kv.Setting(ctx, key, &raw)
	if err != nil {
		return nil, false, err
	}
	if !found {
		return nil, false, nil
	}
	// Some stores may hand back a quoted JSON string; Normalize via the
	// RawMessage unmarshal path already yields the raw value. Trim whitespace.
	return raw, true, nil
}
