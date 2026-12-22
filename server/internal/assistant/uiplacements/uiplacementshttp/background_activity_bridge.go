package uiplacementshttp

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Background activity is the unified non-user message fold toggle (#36137). The product decision (Plan A) treats
// every non-user message without an active owner-action requirement as background activity, folded by default.
//
// There is exactly one mapping between the governed placement visibility and the legacy
// assistant.main_background_folded boolean. The boolean remains the single authoritative stored result: it is the
// field every existing client and the server fold request already read, and its unset/nil value means folded. The
// placement leaf is a governed view of that same result, so neither side owns a second state machine.
var errUnsupportedBackgroundVisibility = errors.New("core/message.background-activity only accepts hidden or pinned")

// backgroundActivityChoice declares the two-state toggle contract for every scope. A global choice is inherited by
// every form factor and host scope, so a PATCH can only choose hidden (fold) or pinned (expand); "more" is rejected.
func backgroundActivityChoice() assistantwire.UIPlacementEntryChoices {
	return assistantwire.UIPlacementEntryChoices{
		Scope:        "global",
		RegionID:     messageProcessBlocks,
		ID:           messageBackgroundActivity,
		Visibilities: []assistantwire.UIPlacementVisibility{hidden, pinned},
	}
}

// BackgroundActivityFolded maps a placement visibility to the canonical fold boolean. hidden means folded (true);
// pinned means expanded (false). Any other visibility (including the three-state "more") is not a valid toggle value.
func BackgroundActivityFolded(visibility assistantwire.UIPlacementVisibility) (folded bool, supported bool) {
	switch visibility {
	case hidden:
		return true, true
	case pinned:
		return false, true
	default:
		return false, false
	}
}

// BackgroundActivityVisibility maps the canonical fold boolean to the placement visibility. The default (folded) is
// hidden, which matches Core UI Governance's default for a newly supported entry.
func BackgroundActivityVisibility(folded bool) assistantwire.UIPlacementVisibility {
	if folded {
		return hidden
	}
	return pinned
}

// BackgroundFoldedFromProfileJSON resolves the canonical fold value from a stored assistant profile JSON blob. It is
// tolerant of historical storage: a missing key, null, unknown sibling fields, or an unreadable blob all resolve to
// the documented default of folded (true), identical to quietOn(nil) on the live Settings pointer.
func BackgroundFoldedFromProfileJSON(raw json.RawMessage) bool {
	var profile struct {
		MainBackgroundFolded *bool `json:"main_background_folded"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &profile) != nil {
		return true
	}
	return profile.MainBackgroundFolded == nil || *profile.MainBackgroundFolded
}

// BackgroundActivityBridge is the thin synchronization seam between the placement resource and the canonical
// profile fold setting. The canonical read/write functions are supplied by the assistant composition root (the Service
// owns the revision-fenced profile update and its change events); this type only owns the mapping and serializes
// concurrent placement toggles so two workbench edits cannot interleave a read-modify-write of the canonical value.
type BackgroundActivityBridge struct {
	mu    sync.Mutex
	read  func(context.Context) (bool, error)
	write func(context.Context, bool) error
	// profileRow is set by the settings-row composition. It lets the HTTP route merge the fold field into the same
	// checked transaction as the layout row instead of calling write after the layout commit.
	profileRow  bool
	afterChange func(context.Context)
}

// NewBackgroundActivityBridge builds the bridge from the Service's canonical accessors.
func NewBackgroundActivityBridge(read func(context.Context) (bool, error), write func(context.Context, bool) error) *BackgroundActivityBridge {
	return &BackgroundActivityBridge{read: read, write: write}
}

// commitsProfileRow reports whether the route can stage the profile fold update itself. The function-ported seam keeps
// the legacy post-commit write for alternate compositions and tests.
func (b *BackgroundActivityBridge) commitsProfileRow() bool {
	return b != nil && b.profileRow
}

// profileCommitted runs the composition root's cache-invalidation and change notification after a transaction that
// already wrote the profile row.
func (b *BackgroundActivityBridge) profileCommitted(ctx context.Context) {
	if b != nil && b.afterChange != nil {
		b.afterChange(ctx)
	}
}

// Folded returns the authoritative fold state.
func (b *BackgroundActivityBridge) Folded(ctx context.Context) (bool, error) {
	if b == nil || b.read == nil {
		return true, nil
	}
	return b.read(ctx)
}

// SetVisibility maps a placement toggle and persists the canonical fold result.
func (b *BackgroundActivityBridge) SetVisibility(ctx context.Context, visibility assistantwire.UIPlacementVisibility) error {
	folded, ok := BackgroundActivityFolded(visibility)
	if !ok {
		return errUnsupportedBackgroundVisibility
	}
	if b == nil || b.write == nil {
		return nil
	}
	b.mu.Lock()
	err := b.write(ctx, folded)
	b.mu.Unlock()
	if err != nil {
		return err
	}
	b.profileCommitted(ctx)
	return nil
}

// Reconcile overlays the canonical fold result onto a placement read so every client readback agrees, including
// historical placement rows that predate the bridge and manager rows that never received a mirrored override.
func (b *BackgroundActivityBridge) Reconcile(ctx context.Context, state *assistantwire.UIPlacementState) error {
	if b == nil || b.read == nil || state == nil {
		return nil
	}
	folded, err := b.read(ctx)
	if err != nil {
		return err
	}
	ReconcileBackgroundActivityState(state, folded)
	return nil
}

// ReconcileBackgroundActivityState projects the canonical fold value onto both the server-projected effective buckets
// and the layout override view the Web client projects itself. It mutates only the response, never the stored row.
func ReconcileBackgroundActivityState(state *assistantwire.UIPlacementState, folded bool) {
	if state == nil {
		return
	}
	visibility := BackgroundActivityVisibility(folded)
	// Effective is already host-filtered by the adapter: rewrite the leaf where the region is projected but never
	// append it, since an absent leaf means this host does not bind it.
	for i := range state.Effective {
		setExistingWireEntryVisibility(&state.Effective[i], messageProcessBlocks, messageBackgroundActivity, visibility)
	}
	// The fold toggle is one global product decision, so every scope sheet carrying a stored leaf must agree with
	// the canonical value. Track whether the global sheet itself carries the leaf: a legacy narrower-only override
	// (e.g. ios:compact=pinned with no global leaf) must not count as carrying the global decision, otherwise an
	// expanded canonical value would leave the global override absent and the global projection stuck at baseline
	// hidden while the narrower sheet reads pinned.
	globalCarried := false
	for i := range state.Layout.Overrides {
		bucket := &state.Layout.Overrides[i]
		if bucket.RegionID != messageProcessBlocks {
			continue
		}
		for j := range bucket.Entries {
			if bucket.Entries[j].ID == messageBackgroundActivity {
				bucket.Entries[j].Visibility = visibility
				if bucket.Scope == "global" {
					globalCarried = true
				}
			}
		}
	}
	// No global leaf means the baseline default (hidden = folded) already matches canonical. Only synthesize a global
	// override when canonical expands (pinned), so default reads stay byte-identical to the stored projection.
	if !globalCarried && visibility == pinned {
		state.Layout.Overrides = upsertGlobalOverride(state.Layout.Overrides, messageProcessBlocks, messageBackgroundActivity, visibility)
	}
}

func setExistingWireEntryVisibility(bucket *assistantwire.UIPlacementBucket, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) {
	if bucket == nil || bucket.RegionID != region {
		return
	}
	for i := range bucket.Entries {
		if bucket.Entries[i].ID == id {
			bucket.Entries[i].Visibility = visibility
			return
		}
	}
}

func setWireEntryVisibility(bucket *assistantwire.UIPlacementBucket, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) {
	if bucket == nil || bucket.RegionID != region {
		return
	}
	for i := range bucket.Entries {
		if bucket.Entries[i].ID == id {
			bucket.Entries[i].Visibility = visibility
			return
		}
	}
	// The region is projected but this host's entry is absent (older catalog); append it so the toggle is readable.
	bucket.Entries = append(bucket.Entries, assistantwire.UIPlacementEntry{ID: id, Visibility: visibility})
}

func upsertGlobalOverride(buckets []assistantwire.UIPlacementBucket, region assistantwire.UIPlacementRegionID, id assistantwire.UIPlacementID, visibility assistantwire.UIPlacementVisibility) []assistantwire.UIPlacementBucket {
	for i := range buckets {
		if buckets[i].Scope == "global" && buckets[i].RegionID == region {
			setWireEntryVisibility(&buckets[i], region, id, visibility)
			return buckets
		}
	}
	return append(buckets, assistantwire.UIPlacementBucket{
		Scope:    "global",
		RegionID: region,
		Entries:  []assistantwire.UIPlacementEntry{{ID: id, Visibility: visibility}},
	})
}

// validateBackgroundActivityOps enforces the closed hidden/pinned set at the HTTP boundary. The negotiated
// presentation recommendation already rejects other values through EntryChoices; the legacy public recommendation
// advertises no choices, so this check keeps both views equally fail-closed for the managed leaf.
func validateBackgroundActivityOps(ops []assistantwire.UIPlacementOp) bool {
	for _, op := range ops {
		if op.Op != assistantwire.UIPlacementOpSetVisibility || op.Target == nil || op.Target.ID != messageBackgroundActivity {
			continue
		}
		if _, supported := BackgroundActivityFolded(op.Visibility); !supported {
			return false
		}
	}
	return true
}

// backgroundActivityVisibility returns the visibility assigned to the managed leaf by a PATCH batch. The workbench
// sends one edit per batch; if several target the leaf, the last one wins, matching sequential adapter application.
// ok is false when the batch does not touch the leaf or carries a visibility outside the closed hidden/pinned set.
func backgroundActivityVisibility(ops []assistantwire.UIPlacementOp) (assistantwire.UIPlacementVisibility, bool) {
	var visibility assistantwire.UIPlacementVisibility
	found := false
	for _, op := range ops {
		if op.Op != assistantwire.UIPlacementOpSetVisibility || op.Target == nil || op.Target.ID != messageBackgroundActivity {
			continue
		}
		if _, supported := BackgroundActivityFolded(op.Visibility); !supported {
			return "", false
		}
		visibility = op.Visibility
		found = true
	}
	return visibility, found
}

// backgroundActivityVisibilityTouched reports whether a batch expresses an explicit
// visibility choice for the managed leaf: a set_visibility, a clear_override of the
// visibility leaf (or of the whole override), or a visibility adoption confirmation.
//
// A mere target on the leaf is not enough: move_before (reorder) and clear_override of
// order/slot/variant do not change visibility. Treating those as intent would overwrite a
// canonical fold value changed out of band with the stale stored visibility. Target-less
// grouped undo is not detected here; callers compare the committed before/after visibility.
func backgroundActivityVisibilityTouched(ops []assistantwire.UIPlacementOp) bool {
	for _, op := range ops {
		switch op.Op {
		case assistantwire.UIPlacementOpSetVisibility:
			if op.Target != nil && op.Target.ID == messageBackgroundActivity {
				return true
			}
		case assistantwire.UIPlacementOpClearOverride:
			if op.Target != nil && op.Target.ID == messageBackgroundActivity &&
				(op.Leaf == "" || op.Leaf == assistantwire.UIPlacementLeafVisibility) {
				return true
			}
		case assistantwire.UIPlacementOpAdoptRecommendation:
			for _, confirmation := range op.Confirmed {
				if confirmation.Target.ID == messageBackgroundActivity &&
					confirmation.Leaf == assistantwire.UIPlacementLeafVisibility {
					return true
				}
			}
		}
	}
	return false
}
