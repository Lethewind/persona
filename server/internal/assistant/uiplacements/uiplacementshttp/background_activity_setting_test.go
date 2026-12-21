package uiplacementshttp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementsadapt"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// backgroundSettingFixture wires the persona_settings Setting surface to the same canonical profile store the
// bridge writes, mirroring Service.layoutSetting without a full Assistant.
type backgroundSettingFixture struct {
	t       *testing.T
	st      *platformtest.MemStore
	owner   w.UIPlacementOwnerRef
	setting Setting
}

func newBackgroundSettingFixture(t *testing.T) *backgroundSettingFixture {
	t.Helper()
	st := &platformtest.MemStore{}
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "test-hub", ManagerID: "layouts"}
	bridge := NewStoreBackgroundActivityBridge(func() Store { return st }, func(context.Context) {})
	setting := NewSetting("layouts", func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: owner} },
		func() Store { return st }, func(context.Context, w.UIPlacementInvalidation) {}).
		WithBackgroundActivityBridge(bridge)
	return &backgroundSettingFixture{t: t, st: st, owner: owner, setting: setting}
}

func (f *backgroundSettingFixture) folded(t *testing.T) bool {
	t.Helper()
	raw, ok := f.st.Raw(backgroundActivityProfileKey)
	if !ok {
		return true // unset resolves to the documented folded default
	}
	return BackgroundFoldedFromProfileJSON(raw)
}

// effectiveLeafFromGet returns the background-activity visibility from the effective rows of the Get JSON. It must
// ignore the recommended (catalog default) rows, which stay hidden even when canonical expands the leaf.
func effectiveLeafFromGet(t *testing.T, view string) string {
	t.Helper()
	var doc struct {
		Surfaces map[string][]struct {
			Effective [][]any `json:"effective"`
		} `json:"surfaces"`
	}
	if err := json.Unmarshal([]byte(view), &doc); err != nil {
		t.Fatalf("Get produced invalid JSON: %v", err)
	}
	for _, groups := range doc.Surfaces {
		for _, group := range groups {
			for _, row := range group.Effective {
				if len(row) >= 2 {
					if id, ok := row[0].(string); ok && id == string(messageBackgroundActivity) {
						if vis, ok := row[1].(string); ok {
							return vis
						}
					}
				}
			}
		}
	}
	return ""
}

const bgSettingPinValue = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.background-activity"},"visibility":"pinned"}]}`

const bgSettingResetValue = `{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.background-activity"}`

func TestSettingBackgroundActivityReadReflectsCanonical(t *testing.T) {
	ctx := t.Context()
	f := newBackgroundSettingFixture(t)

	// Commit a layout row carrying the leaf (the workbench/first edit initializes the full baseline).
	pin, err := f.setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue))
	if err != nil || pin == nil {
		t.Fatalf("Prepare pin: p=%v err=%v", pin, err)
	}
	if _, err := pin.Apply(ctx); err != nil {
		t.Fatalf("Apply pin: %v", err)
	}
	if got := effectiveLeafFromGet(t, mustGet(t, f.setting, ctx)); got != string(pinned) {
		t.Fatalf("Get after pin = %q, want pinned", got)
	}

	// Another surface flips the canonical bool to folded without touching the placement row; the next Get must converge.
	if err := f.st.PutSetting(ctx, backgroundActivityProfileKey, json.RawMessage(`{"main_background_folded":true}`)); err != nil {
		t.Fatal(err)
	}
	if got := effectiveLeafFromGet(t, mustGet(t, f.setting, ctx)); got != string(hidden) {
		t.Fatalf("Get after canonical fold = %q, want hidden", got)
	}
}

func mustGet(t *testing.T, s Setting, ctx context.Context) string {
	t.Helper()
	view, err := s.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func TestSettingBackgroundActivityChangeResetAndRestoreConverge(t *testing.T) {
	ctx := t.Context()
	f := newBackgroundSettingFixture(t)

	// Change: persona_settings set pinned propagates to the canonical fold bool.
	pin, err := f.setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue))
	if err != nil || pin == nil {
		t.Fatalf("Prepare pin: p=%v err=%v", pin, err)
	}
	if _, err := pin.Apply(ctx); err != nil {
		t.Fatalf("Apply pin: %v", err)
	}
	if f.folded(t) != false {
		t.Fatal("set pinned did not write main_background_folded=false")
	}
	view, err := f.setting.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := effectiveLeafFromGet(t, view); got != string(pinned) {
		t.Fatalf("Get after pin = %q, want pinned", got)
	}

	// Reset: clearing the leaf override returns the canonical bool to folded.
	reset, err := f.setting.Prepare(ctx, "reset", json.RawMessage(bgSettingResetValue))
	if err != nil || reset == nil {
		t.Fatalf("Prepare reset: p=%v err=%v", reset, err)
	}
	if _, err := reset.Apply(ctx); err != nil {
		t.Fatalf("Apply reset: %v", err)
	}
	if f.folded(t) != true {
		t.Fatal("reset did not restore main_background_folded=true")
	}

	// Restore: re-expand, capture the reversible undo, then restore the pre-change row and expect folded again.
	pin2, err := f.setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue))
	if err != nil || pin2 == nil {
		t.Fatalf("Prepare pin2: p=%v err=%v", pin2, err)
	}
	if _, err := pin2.Apply(ctx); err != nil {
		t.Fatalf("Apply pin2: %v", err)
	}
	if f.folded(t) != false {
		t.Fatal("second pin did not expand canonical")
	}
	_, _, undo := pin2.Audit()
	restored, err := f.setting.PrepareRestore(ctx, undo)
	if err != nil || restored == nil {
		t.Fatalf("PrepareRestore: p=%v err=%v", restored, err)
	}
	if _, err := restored.Apply(ctx); err != nil {
		t.Fatalf("Apply restore: %v", err)
	}
	if f.folded(t) != true {
		t.Fatal("restore did not revert main_background_folded to folded")
	}
}

// An unrelated persona_settings edit must not rewrite the canonical fold bool.
func TestSettingUnrelatedChangeDoesNotSyncBackground(t *testing.T) {
	ctx := t.Context()
	f := newBackgroundSettingFixture(t)
	// Canonical expanded out of band with no stored leaf override.
	if err := f.st.PutSetting(ctx, backgroundActivityProfileKey, json.RawMessage(`{"main_background_folded":false}`)); err != nil {
		t.Fatal(err)
	}
	before, _ := f.st.Raw(backgroundActivityProfileKey)

	const other = `{"operations":[{"op":"set_visibility","target":{"scope":"global","region_id":"core/message.process-blocks","id":"core/message.thinking-block"},"visibility":"hidden"}]}`
	p, err := f.setting.Prepare(ctx, "set", json.RawMessage(other))
	if err != nil || p == nil {
		t.Fatalf("Prepare unrelated: p=%v err=%v", p, err)
	}
	if _, err := p.Apply(ctx); err != nil {
		t.Fatalf("Apply unrelated: %v", err)
	}
	after, _ := f.st.Raw(backgroundActivityProfileKey)
	if string(after) != string(before) || f.folded(t) != false {
		t.Fatalf("unrelated edit rewrote canonical profile: before=%s after=%s", before, after)
	}
}

// Regression for the ma-review finding: Prepare diffed the raw stored projection while Get reconciles the canonical
// fold bool. After the canonical bool changes out of band (dedicated main_background_folded write) the stored leaf is
// stale, so an explicit toggle back to the stored value produced an empty diff and Prepare returned nil, swallowing the
// request and leaving canonical unconverged. Prepare must diff against the reconciled projection and Apply must win.
func TestSettingSameValueToggleAfterOutOfBandCanonicalChangeConverges(t *testing.T) {
	ctx := t.Context()
	f := newBackgroundSettingFixture(t)

	pin, err := f.setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue))
	if err != nil || pin == nil {
		t.Fatalf("Prepare initial pin: p=%v err=%v", pin, err)
	}
	if _, err := pin.Apply(ctx); err != nil {
		t.Fatalf("Apply initial pin: %v", err)
	}
	if f.folded(t) != false {
		t.Fatal("initial pin did not expand canonical")
	}

	// Out-of-band canonical fold to hidden; the stored leaf still records pinned.
	if err := f.st.PutSetting(ctx, backgroundActivityProfileKey, json.RawMessage(`{"main_background_folded":true}`)); err != nil {
		t.Fatal(err)
	}
	if got := effectiveLeafFromGet(t, mustGet(t, f.setting, ctx)); got != string(hidden) {
		t.Fatalf("Get after out-of-band fold = %q, want hidden", got)
	}

	// The workbench toggles to the value the stale stored row already carries (pinned). It must not be swallowed.
	again, err := f.setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue))
	if err != nil {
		t.Fatalf("Prepare same-value pin: %v", err)
	}
	if again == nil {
		t.Fatal("Prepare returned nil for an explicit toggle the reconciled projection still needs")
	}
	if _, err := again.Apply(ctx); err != nil {
		t.Fatalf("Apply same-value pin: %v", err)
	}
	if f.folded(t) != false {
		t.Fatalf("explicit same-value toggle did not converge canonical: folded=%v, want false", f.folded(t))
	}
}

const bgSettingResetNarrowValue = `{"scope":"ios:compact","region_id":"core/message.process-blocks","id":"core/message.background-activity"}`

// TestSettingBackgroundNarrowResetRestoreSyncsCanonical drives the persona_settings reset/restore path with a legacy
// row whose fold leaf exists only at ios:compact=pinned. Reset clears that narrow override and must fold the canonical
// bool; the reversible audit restore brings the narrow pre-image back and syncs the canonical bool to expanded again.
// This is the setting.go syncBackgroundActivity counterpart of the HTTP narrow-undo regression.
func TestSettingBackgroundNarrowResetRestoreSyncsCanonical(t *testing.T) {
	ctx := t.Context()
	f := newBackgroundSettingFixture(t)

	// Seed a legacy narrow-only row grounded in the full public baseline (the same shape real client rows carry),
	// then replace its overrides with the single ios:compact pinned leaf.
	init, err := uiplacementsadapt.Initialize(uiplacementsadapt.Record{}, f.owner, "seed", publicRecommendation().Baseline)
	if err != nil {
		t.Fatal(err)
	}
	var layout w.UIPlacementLayout
	if err := json.Unmarshal(init.Stored, &layout); err != nil {
		t.Fatal(err)
	}
	layout.Overrides = []w.UIPlacementBucket{{
		Scope: "ios:compact", RegionID: messageProcessBlocks,
		Entries: []w.UIPlacementEntry{{ID: messageBackgroundActivity, Visibility: pinned}},
	}}
	seeded, err := json.Marshal(layout)
	if err != nil {
		t.Fatal(err)
	}
	f.st.SetRaw(settingKey(f.owner), seeded)
	if err := f.st.PutSetting(ctx, backgroundActivityProfileKey, json.RawMessage(`{"main_background_folded":false}`)); err != nil {
		t.Fatal(err)
	}
	if f.folded(t) != false {
		t.Fatal("seed canonical must be expanded (folded=false)")
	}

	// Reset the narrow leaf: the only moved scope is ios:compact, so the canonical bool folds to true.
	reset, err := f.setting.Prepare(ctx, "reset", json.RawMessage(bgSettingResetNarrowValue))
	if err != nil || reset == nil {
		t.Fatalf("Prepare narrow reset: p=%v err=%v", reset, err)
	}
	if _, err := reset.Apply(ctx); err != nil {
		t.Fatalf("Apply narrow reset: %v", err)
	}
	if f.folded(t) != true {
		t.Fatalf("narrow reset must fold canonical to true, got folded=%v", f.folded(t))
	}

	// Restore the reversible pre-image through the same audit/PrepareRestore flow.
	_, _, undo := reset.Audit()
	restored, err := f.setting.PrepareRestore(ctx, undo)
	if err != nil || restored == nil {
		t.Fatalf("PrepareRestore narrow: p=%v err=%v", restored, err)
	}
	if _, err := restored.Apply(ctx); err != nil {
		t.Fatalf("Apply narrow restore: %v", err)
	}
	if f.folded(t) != false {
		t.Fatalf("narrow restore must expand canonical back to false, got folded=%v", f.folded(t))
	}
	if got := effectiveLeafFromGet(t, mustGet(t, f.setting, ctx)); got != string(pinned) {
		t.Fatalf("Get after narrow restore = %q, want pinned", got)
	}
}

// A canonical bridge write failure after the layout row commits must surface from Apply rather than silently diverging.
func TestSettingBackgroundBridgeFailurePropagates(t *testing.T) {
	ctx := t.Context()
	st := &platformtest.MemStore{}
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "test-hub", ManagerID: "layouts"}
	bridge := NewBackgroundActivityBridge(
		func(context.Context) (bool, error) { return true, nil },
		func(context.Context, bool) error { return errUnsupportedBackgroundVisibility },
	)
	setting := NewSetting("layouts", func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: owner} },
		func() Store { return st }, func(context.Context, w.UIPlacementInvalidation) {}).
		WithBackgroundActivityBridge(bridge)
	p, err := setting.Prepare(ctx, "set", json.RawMessage(bgSettingPinValue))
	if err != nil || p == nil {
		t.Fatalf("Prepare: p=%v err=%v", p, err)
	}
	if _, err := p.Apply(ctx); err == nil || !strings.Contains(err.Error(), "background-activity") {
		t.Fatalf("Apply bridge error = %v, want propagated background error", err)
	}
}
